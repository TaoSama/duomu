package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const kbProjectCandidateLimit = 3

type kbProjectCandidate struct {
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Aliases      []string `json:"aliases,omitempty"`
	MyRole       string   `json:"my_role,omitempty"`
	Evidence     string   `json:"evidence"`
	Summary      string   `json:"summary,omitempty"`
	MatchedID    string   `json:"matched_id,omitempty"`
	FromCompress bool     `json:"from_compress,omitempty"`
}

type kbCompressedProject struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Aliases []string `json:"aliases,omitempty"`
	Update  string   `json:"update"`
	MyRole  string   `json:"my_role,omitempty"`
}

func storeKBCompressedProjects(tx *sql.Tx, obj *kbObject, inputHash string, payload json.RawMessage) error {
	var candidates []kbCompressedProject
	if json.Unmarshal(payload, &candidates) != nil || candidates == nil {
		_, err := tx.Exec(`DELETE FROM kb_compress_projects WHERE object_id=?`, obj.ID)
		return err
	}
	raw, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kb_compress_projects(object_id,input_hash,projects)
		VALUES(?,?,?) ON CONFLICT(object_id) DO UPDATE SET input_hash=excluded.input_hash,projects=excluded.projects`,
		obj.ID, inputHash, string(raw))
	return err
}

// projectCandidates resolves project candidates for the legacy kbLaneProject
// lane. For new B1 compress commits, evolveCompressedProjectsTx handles
// compress projects directly and scheduleGeneration skips kbLaneProject once
// kb_compress_projects holds the current input_hash; the compress-cache branch
// below remains as a compatibility path for pre-upgrade queued project jobs.
func (in *kbIngest) projectCandidates(ctx context.Context, obj *kbObject, body string, known *kbProjectIndex) ([]kbProjectCandidate, error) {
	var compressed string
	err := in.engine.db.QueryRow(`SELECT projects FROM kb_compress_projects WHERE object_id=? AND input_hash=?`,
		obj.ID, obj.InputHash).Scan(&compressed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var established []kbProjectCandidate
	discover := errors.Is(err, sql.ErrNoRows)
	if !discover {
		var candidates []kbCompressedProject
		if err := json.Unmarshal([]byte(compressed), &candidates); err != nil {
			return nil, err
		}
		meta, err := kbReadMeta(in.engine.db, obj)
		if err != nil {
			return nil, err
		}
		casual := kbIsCasualChat(meta.Importance, meta.Tags)
		for _, hit := range candidates {
			name := kbShownProjectName(hit.Name)
			if !kbShortText(name, 100) || kbProjectNameKey(name) == "" {
				continue
			}
			update := strings.TrimSpace(hit.Update)
			if update == "" {
				discover = true
				continue
			}
			kind := hit.Kind
			if kind != "short" && kind != "long" {
				kind = "short"
			}
			candidate := kbProjectCandidate{
				Name:         name,
				Kind:         kind,
				Aliases:      hit.Aliases,
				MyRole:       kbOneLine(hit.MyRole),
				Evidence:     update,
				FromCompress: true,
			}
			if match, ok := known.find(name, hit.Aliases); ok {
				candidate.Name = match.Title
				candidate.MatchedID = match.ID
				established = append(established, candidate)
				continue
			}
			if casual || kbIsSinglePRorIssueFragment(name) {
				continue
			}
			established = append(established, candidate)
		}
	}
	if !discover {
		return established, nil
	}
	system, err := kbAssembleSystem(kbLangChinese, "project_discover.md", KBLanguageInput{Language: kbLangChinese})
	if err != nil {
		return nil, err
	}
	userPrompt := body
	if knownList, kErr := kbKnownProjects(in.engine.db, in.engine.store); kErr == nil && len(knownList) > 0 {
		if rendered, rErr := RenderKBKnownProjectsLocalized(kbLangChinese, knownList); rErr == nil {
			userPrompt = "已知项目：" + rendered + "\n" + body
		}
	}
	var details smallModelResponseDetails
	raw, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{
		Lane: kbLaneProject, System: system, User: userPrompt, MaxTokens: 1500,
		responsesOutput: kbProjectDiscoveryResponsesOutput, responseDetails: &details,
	})
	if err != nil {
		return nil, err
	}
	var response struct {
		Projects *[]kbProjectCandidate `json:"projects"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, withKBModelResponse(kbInvalidResult{err}, &details)
	}
	if response.Projects == nil || len(*response.Projects) > kbProjectCandidateLimit {
		return nil, withKBModelResponse(kbInvalidResult{errors.New("invalid project candidates")}, &details)
	}
	return append(established, (*response.Projects)...), nil
}

func (candidate kbProjectCandidate) supportedBy(body string, matchedKnown bool) bool {
	key := kbProjectNameKey(candidate.Name)
	if !kbShortText(candidate.Name, 100) || key == "" || (candidate.Kind != "short" && candidate.Kind != "long") {
		return false
	}
	if strings.TrimSpace(candidate.Evidence) == "" {
		return false
	}
	if candidate.FromCompress {
		return true
	}
	// Discover candidates must still ground their evidence verbatim in the
	// archived material so hallucinated projects are rejected. Name does not
	// need to be an exact substring when it matches a known project.
	if !strings.Contains(body, candidate.Evidence) {
		return false
	}
	if !matchedKnown && !strings.Contains(candidate.Evidence, candidate.Name) {
		return false
	}
	return kbProjectNameKey(candidate.Evidence) != key
}

func (in *kbIngest) generateProjects(ctx context.Context, obj *kbObject) (json.RawMessage, error) {
	body, err := in.objectBody(obj)
	if err != nil {
		return nil, err
	}
	known, err := kbGenerationProjects(in.engine.db)
	if err != nil {
		return nil, err
	}
	candidates, err := in.projectCandidates(ctx, obj, body, known)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	projects := make([]kbProjectCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		match, exists := known.find(candidate.Name, candidate.Aliases)
		if exists {
			candidate.Name = match.Title
			candidate.MatchedID = match.ID
		} else {
			candidate.Name = kbShownProjectName(candidate.Name)
		}
		key := kbProjectNameKey(candidate.Name)
		if exists {
			key = "id:" + match.ID
		}
		if seen[key] || !candidate.supportedBy(body, exists) {
			continue
		}
		seen[key] = true
		if !exists || strings.HasPrefix(match.ID, "auto-project-") {
			summary, err := in.rewriteProject(ctx, candidate)
			if err != nil {
				return nil, err
			}
			candidate.Summary = summary
		}
		projects = append(projects, candidate)
		if len(projects) == kbProjectCandidateLimit {
			break
		}
	}
	return json.Marshal(projects)
}

func (in *kbIngest) rewriteProject(ctx context.Context, candidate kbProjectCandidate) (string, error) {
	system, err := RenderKBProjectSystem(kbLangChinese)
	if err != nil {
		return "", err
	}
	user, err := RenderKBProjectInput(KBProjectInput{
		Language: kbLangChinese, Name: candidate.Name, Kind: candidate.Kind,
		Aliases: candidate.Aliases, Log: []string{candidate.Evidence},
	})
	if err != nil {
		return "", err
	}
	var details smallModelResponseDetails
	raw, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{
		Lane: kbLaneProject, System: system, User: user, MaxTokens: 2200,
		responsesOutput: kbProjectRewriteResponsesOutput, responseDetails: &details,
	})
	if err != nil {
		return "", err
	}
	var result struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", withKBModelResponse(kbInvalidResult{err}, &details)
	}
	limit := 1500
	if candidate.Kind == "long" {
		limit = 2500
	}
	if strings.TrimSpace(result.Summary) == "" || utf8.RuneCountInString(result.Summary) > limit {
		return "", withKBModelResponse(kbInvalidResult{errors.New("invalid project summary")}, &details)
	}
	return result.Summary, nil
}

func kbProjectNameKey(name string) string {
	return kbNormName(name)
}

type kbGenerationProject struct {
	ID      string
	Title   string
	Aliases []string
}

type kbProjectIndex struct {
	byID    map[string]kbGenerationProject
	byName  map[string]kbGenerationProject
	byAlias map[string]kbGenerationProject
	merged  map[string]string // normalized name/alias of merged project -> live primary ID
}

func (idx *kbProjectIndex) find(name string, aliases []string) (kbGenerationProject, bool) {
	if idx == nil {
		return kbGenerationProject{}, false
	}
	if p, ok := idx.findOne(name); ok {
		return p, true
	}
	for _, base := range kbDisplayBases(name) {
		if kbTooGenericAlias(kbNormName(base)) {
			break
		}
		if p, ok := idx.findOne(base); ok {
			return p, true
		}
	}
	for _, a := range aliases {
		if p, ok := idx.findOne(a); ok {
			return p, true
		}
	}
	return kbGenerationProject{}, false
}

func (idx *kbProjectIndex) findOne(name string) (kbGenerationProject, bool) {
	key := kbProjectNameKey(name)
	if key == "" {
		return kbGenerationProject{}, false
	}
	if p, ok := idx.byName[key]; ok {
		return p, true
	}
	if p, ok := idx.byAlias[key]; ok {
		return p, true
	}
	if primaryID, ok := idx.merged[key]; ok {
		if p, ok := idx.byID[primaryID]; ok {
			return p, true
		}
	}
	return kbGenerationProject{}, false
}

func (idx *kbProjectIndex) takenNames(skipID string) map[string]bool {
	taken := map[string]bool{}
	if idx == nil {
		return taken
	}
	for id, p := range idx.byID {
		if id == skipID {
			continue
		}
		if n := kbNormName(p.Title); n != "" {
			taken[n] = true
		}
		for _, a := range p.Aliases {
			if n := kbNormName(a); n != "" {
				taken[n] = true
			}
		}
	}
	return taken
}

func kbGenerationProjects(q kbQuerier) (*kbProjectIndex, error) {
	idx := &kbProjectIndex{
		byID:    make(map[string]kbGenerationProject),
		byName:  make(map[string]kbGenerationProject),
		byAlias: make(map[string]kbGenerationProject),
		merged:  make(map[string]string),
	}
	rows, err := kbQuery(q, `SELECT o.object_id, o.title, COALESCE(m.aliases_json,'[]')
		FROM kb_objects o
		LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='project' AND `+kbLiveLinkTarget+` AND `+kbDerivedVisibleSQL("o.object_id")+`
		ORDER BY o.object_id LIKE 'auto-project-%', o.updated_at DESC, o.object_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var obj kbGenerationProject
		var aliasesJSON string
		if err := rows.Scan(&obj.ID, &obj.Title, &aliasesJSON); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(aliasesJSON), &obj.Aliases)
		idx.byID[obj.ID] = obj
		key := kbProjectNameKey(obj.Title)
		if key != "" {
			if _, exists := idx.byName[key]; !exists {
				idx.byName[key] = obj
			}
		}
		for _, alias := range obj.Aliases {
			akey := kbProjectNameKey(alias)
			if akey != "" {
				if _, exists := idx.byAlias[akey]; !exists {
					idx.byAlias[akey] = obj
				}
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Map live merged project names back to their surviving primary so
	// subsequent mentions fold into the primary instead of recreating duplicates.
	mergeRows, err := q.Query(`SELECT m.primary_id, o.title, COALESCE(em.aliases_json,'[]')
		FROM kb_merges m
		JOIN kb_objects o ON o.object_id=m.merged_id
		LEFT JOIN kb_entity_meta em ON em.object_id=m.merged_id
		WHERE m.split=0 AND o.kind='project' AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>unixepoch())`)
	if err != nil {
		return nil, err
	}
	defer mergeRows.Close()
	for mergeRows.Next() {
		var primaryID, mergedTitle, aliasesJSON string
		if err := mergeRows.Scan(&primaryID, &mergedTitle, &aliasesJSON); err != nil {
			return nil, err
		}
		if _, live := idx.byID[primaryID]; !live {
			continue
		}
		if key := kbProjectNameKey(mergedTitle); key != "" {
			idx.merged[key] = primaryID
		}
		var aliases []string
		_ = json.Unmarshal([]byte(aliasesJSON), &aliases)
		for _, a := range aliases {
			if key := kbProjectNameKey(a); key != "" {
				idx.merged[key] = primaryID
			}
		}
	}
	return idx, mergeRows.Err()
}

func (in *kbIngest) applyProjects(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage) error {
	var projects []kbProjectCandidate
	if err := json.Unmarshal(raw, &projects); err != nil {
		return kbInvalidResult{err}
	}
	known, err := kbGenerationProjects(tx)
	if err != nil {
		return err
	}
	var keptIDs []string
	now := in.engine.clock().Unix()
	for _, candidate := range projects {
		var match kbGenerationProject
		var exists bool
		if candidate.MatchedID != "" {
			match, exists = known.byID[candidate.MatchedID]
		}
		if !exists {
			match, exists = known.find(candidate.Name, candidate.Aliases)
		}
		if exists && !strings.HasPrefix(match.ID, "auto-project-") {
			active, err := kbInsertGeneratedLink(ctx, tx, match.ID, source.ID, candidate.Evidence)
			if err != nil {
				return err
			}
			if !active {
				continue
			}
			if _, err := kbLinkChatPeopleToProjectTx(ctx, tx, source.ID, match.ID, now); err != nil {
				return err
			}
			keptIDs = append(keptIDs, match.ID)
			continue
		}
		if candidate.Summary == "" {
			return fmt.Errorf("project changed before generation commit: %w", errKBCommitConflict)
		}
		title := kbShownProjectName(candidate.Name)
		existingID := ""
		if exists {
			title = match.Title
			existingID = match.ID
		}
		nodeID, err := in.storeGeneratedWithID(ctx, tx, source, kbKindProject, existingID, title, candidate.Summary, candidate.Evidence, nil)
		if err != nil {
			return err
		}
		if nodeID != "" {
			keptIDs = append(keptIDs, nodeID)
			meta, err := loadKBEntityMeta(tx, nodeID)
			if err != nil {
				return err
			}
			if !meta.isLocked("aliases") {
				incoming := candidate.Aliases
				if candidate.Name != "" && kbNormName(candidate.Name) != kbNormName(title) {
					incoming = append([]string{candidate.Name}, incoming...)
				}
				meta.Aliases = kbAddProjectAliases(meta.Aliases, incoming, title, known.takenNames(nodeID))
			}
			if !meta.isLocked("my_role") && candidate.MyRole != "" {
				meta.MyRole = kbOneLine(candidate.MyRole)
			}
			if candidate.Kind == "long" || (candidate.Kind == "short" && meta.ProjectKind == "") {
				meta.ProjectKind = candidate.Kind
			}
			if meta.ProjectStatus == "" {
				meta.ProjectStatus = "active"
			}
			if strings.TrimSpace(candidate.Evidence) != "" {
				if _, logErr := kbAppendProjectLogTx(tx, nodeID, source.ID, source.Title, source.InputHash, candidate.Evidence, now); logErr != nil {
					return logErr
				}
			}
			meta.UpdatedAt = now
			if err := saveKBEntityMetaTx(tx, meta); err != nil {
				return err
			}
			if _, err := kbLinkChatPeopleToProjectTx(ctx, tx, source.ID, nodeID, now); err != nil {
				return err
			}
		}
	}
	return kbReplaceLaneContributionsTx(ctx, tx, source.ID, source.InputHash, kbKindProject, keptIDs)
}
