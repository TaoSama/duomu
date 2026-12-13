package collie

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const kbProjectCandidateLimit = 3

type kbProjectCandidate struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Evidence string `json:"evidence"`
	Summary  string `json:"summary,omitempty"`
}

type kbCompressedProject struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Update string `json:"update"`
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

func (in *kbIngest) projectCandidates(ctx context.Context, obj *kbObject, body string, known map[string]kbGenerationProject) ([]kbProjectCandidate, error) {
	var compressed string
	err := in.engine.sp.db.QueryRow(`SELECT projects FROM kb_compress_projects WHERE object_id=? AND input_hash=?`,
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
		for _, hit := range candidates {
			candidate := kbProjectCandidate{Name: hit.Name, Kind: hit.Kind, Evidence: hit.Update}
			if _, matches := known[kbProjectNameKey(candidate.Name)]; matches && candidate.supportedBy(body) {
				established = append(established, candidate)
			} else {
				discover = true
			}
		}
	}
	if !discover {
		return established, nil
	}
	system, err := kbAssembleSystem(kbLangChinese, "project_discover.md", KBLanguageInput{Language: kbLangChinese})
	if err != nil {
		return nil, err
	}
	var details smallModelResponseDetails
	raw, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{
		Lane: kbLaneProject, System: system, User: body, MaxTokens: 1500,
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

func (candidate kbProjectCandidate) supportedBy(body string) bool {
	key := kbProjectNameKey(candidate.Name)
	return kbShortText(candidate.Name, 100) && key != "" &&
		(candidate.Kind == "short" || candidate.Kind == "long") &&
		strings.Contains(body, candidate.Evidence) && strings.Contains(candidate.Evidence, candidate.Name) &&
		kbProjectNameKey(candidate.Evidence) != key
}

func (in *kbIngest) generateProjects(ctx context.Context, obj *kbObject) (json.RawMessage, error) {
	body, err := in.objectBody(obj)
	if err != nil {
		return nil, err
	}
	known, err := kbGenerationProjects(in.engine.sp.db)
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
		key := kbProjectNameKey(candidate.Name)
		if seen[key] || !candidate.supportedBy(body) {
			continue
		}
		seen[key] = true
		if obj, exists := known[key]; !exists || strings.HasPrefix(obj.ID, "auto-project-") {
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
		Language: kbLangChinese, Name: candidate.Name, Kind: candidate.Kind, Log: []string{candidate.Evidence},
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
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, name)
}

type kbGenerationProject struct {
	ID    string
	Title string
}

func kbGenerationProjects(q kbQuerier) (map[string]kbGenerationProject, error) {
	rows, err := q.Query(`SELECT object_id,title FROM kb_objects
		WHERE kind='project' AND status IN ('active','fading') AND sensitive=0
		ORDER BY object_id LIKE 'auto-project-%', updated_at DESC, object_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := make(map[string]kbGenerationProject)
	for rows.Next() {
		var obj kbGenerationProject
		if err := rows.Scan(&obj.ID, &obj.Title); err != nil {
			return nil, err
		}
		key := kbProjectNameKey(obj.Title)
		if _, exists := known[key]; !exists {
			known[key] = obj
		}
	}
	return known, rows.Err()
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
	for _, candidate := range projects {
		match, exists := known[kbProjectNameKey(candidate.Name)]
		if exists && !strings.HasPrefix(match.ID, "auto-project-") {
			if err := kbInsertGeneratedLink(ctx, tx, match.ID, source.ID, candidate.Evidence); err != nil {
				return err
			}
			continue
		}
		if candidate.Summary == "" {
			return errors.New("project changed before generation commit")
		}
		title := candidate.Name
		if exists {
			title = match.Title
		}
		if err := in.storeGenerated(ctx, tx, source, kbKindProject, title, candidate.Summary, candidate.Evidence, nil); err != nil {
			return err
		}
	}
	return nil
}
