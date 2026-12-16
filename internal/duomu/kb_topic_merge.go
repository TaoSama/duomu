package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// B2 two-stage topic distillation and incremental merge constants.
const (
	kbLaneTopicMerge = "topic_merge"

	kbTopicMergeBatch             = 40
	kbTopicMaxPoints              = 300
	kbTopicMergeSlack             = 50
	kbTopicPendingCap             = 200
	kbTopicDistillInputMaxBytes   = 6 << 10
	kbTopicDistillLineMaxRunes    = 600
	kbTopicMergeMaxTokens         = 12000
	kbTopicMergePerTick           = 2
	kbTopicProjectDistillMinLines = 8
	kbTopicProjectDistillQuiet    = 30 * time.Minute
	kbTopicChatDistillCooldown    = 12 * time.Hour
	kbTopicMergeLeaseSeconds      = 365
)

type kbStoredTopicPoint struct {
	ID      string           `json:"id"`
	Path    []string         `json:"path,omitempty"`
	Kind    string           `json:"kind"`
	Text    string           `json:"text"`
	Why     string           `json:"why,omitempty"`
	When    string           `json:"when,omitempty"`
	Sources []kbMapSourceRef `json:"sources,omitempty"`
}

type kbTopicPendingRow struct {
	RowID      int64
	TopicID    string
	Path       []string
	Kind       string
	Text       string
	Why        string
	When       string
	SourceKind string
	SourceID   string
	SourceDay  string
	CreatedAt  int64
}

func kbTopicSummaryPath(topicID string) string {
	return "topics/" + kbSafeID(topicID) + "/summary.md"
}

func kbMergeSourceRefs(existing []kbMapSourceRef, incoming ...kbMapSourceRef) []kbMapSourceRef {
	out := slices.Clone(existing)
	for _, ref := range incoming {
		if ref.ID == "" {
			continue
		}
		idx := slices.IndexFunc(out, func(r kbMapSourceRef) bool { return r.ID == ref.ID })
		if idx >= 0 {
			if ref.Day > out[idx].Day {
				out[idx].Day = ref.Day
			}
			if out[idx].Kind == "" {
				out[idx].Kind = ref.Kind
			}
			continue
		}
		out = append(out, ref)
	}
	return out
}

// kbDistillWhen normalizes a candidate point date against now: dates in the
// future are shifted back one year, and still-future dates are clamped to today.
func kbDistillWhen(raw string, now time.Time) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return ""
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if parsed.After(today) {
		parsed = parsed.AddDate(-1, 0, 0)
		if parsed.After(today) {
			parsed = today
		}
	}
	return parsed.Format(time.DateOnly)
}

func loadKBTopicPoints(q kbQuerier, topicID string) ([]kbStoredTopicPoint, error) {
	rows, err := q.Query(`SELECT point_id, path_json, kind, text, why, when_day, sources_json
		FROM kb_topic_points WHERE topic_id=? ORDER BY created_at ASC, point_id ASC`, topicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbStoredTopicPoint
	for rows.Next() {
		var p kbStoredTopicPoint
		var pathJSON, sourcesJSON string
		if err := rows.Scan(&p.ID, &pathJSON, &p.Kind, &p.Text, &p.Why, &p.When, &sourcesJSON); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &p.Path)
		_ = json.Unmarshal([]byte(sourcesJSON), &p.Sources)
		out = append(out, p)
	}
	return out, rows.Err()
}

func loadKBTopicPending(q kbQuerier, topicID string, limit int) ([]kbTopicPendingRow, error) {
	if limit <= 0 {
		limit = kbTopicMergeBatch
	}
	rows, err := q.Query(`SELECT id, topic_id, path_json, kind, text, why, when_day, source_kind, source_id, source_day, created_at
		FROM kb_topic_pending WHERE topic_id=? ORDER BY id ASC LIMIT ?`, topicID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbTopicPendingRow
	for rows.Next() {
		var r kbTopicPendingRow
		var pathJSON string
		if err := rows.Scan(&r.RowID, &r.TopicID, &pathJSON, &r.Kind, &r.Text, &r.Why, &r.When,
			&r.SourceKind, &r.SourceID, &r.SourceDay, &r.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &r.Path)
		out = append(out, r)
	}
	return out, rows.Err()
}

func kbTopicFingerprint(points []kbStoredTopicPoint, batch []kbTopicPendingRow) string {
	b1, _ := json.Marshal(points)
	b2, _ := json.Marshal(batch)
	return kbHash(string(b1), string(b2))
}

// fileTopicCandidatesTx implements B2 Stage 1: distilled points are filed into
// kb_topic_pending (creating at most kbTopicMaxNewPerDistill topics up to
// kbTopicMaxTotal), marking each touched topic dirty for kbLaneTopicMerge.
func (in *kbIngest) fileTopicCandidatesTx(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage) error {
	points, err := parseKBTopicPoints(raw)
	if err != nil {
		return err
	}
	now := in.engine.clock()
	nowUnix := now.Unix()
	totalTopics, err := kbCountLiveTopicsTx(tx)
	if err != nil {
		return err
	}
	newCreated := 0
	seen := map[string]bool{}
	dirtyTopics := map[string]bool{}
	for _, item := range points {
		normTopic := kbNormName(item.Topic)
		if normTopic == "" {
			continue
		}
		dedupeKey := kbHash(normTopic, strings.Join(item.Path, "/"), item.Text)
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true

		topicID, _, exists, err := kbFindTopicByNormTx(tx, item.Topic)
		if err != nil {
			return err
		}
		if !exists {
			if newCreated >= kbTopicMaxNewPerDistill || totalTopics >= kbTopicMaxTotal {
				continue
			}
			topicID = "auto-topic-" + kbHash(normTopic)
			path, err := kbDerivedObjectPath(kbKindTopic, topicID)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
				(object_id, kind, path, title, private, last_seen_at, updated_at)
				VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO NOTHING`,
				topicID, kbKindTopic, path, item.Topic, nowUnix, nowUnix); err != nil {
				return err
			}
			newCreated++
			totalTopics++
		}
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT status<>'trashed' AND sensitive=0 FROM kb_objects WHERE object_id=?`, topicID).
			Scan(&eligible); err != nil || !eligible {
			if err != nil {
				return err
			}
			continue
		}
		whenDay := kbDistillWhen(item.When, now)
		pathJSON, _ := json.Marshal(item.Path)
		if len(item.Path) == 0 {
			pathJSON = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_topic_pending
			(topic_id, path_json, kind, text, why, when_day, source_kind, source_id, source_day, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			topicID, string(pathJSON), item.Kind, item.Text, item.Why, whenDay,
			source.Kind, source.ID, whenDay, nowUnix); err != nil {
			return err
		}
		dirtyTopics[topicID] = true
	}

	for topicID := range dirtyTopics {
		// Trim pending queue to the newest kbTopicPendingCap rows.
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_pending
			WHERE topic_id=? AND id NOT IN (
				SELECT id FROM kb_topic_pending WHERE topic_id=? ORDER BY id DESC LIMIT ?
			)`, topicID, topicID, kbTopicPendingCap); err != nil {
			return err
		}
		meta, err := loadKBEntityMeta(tx, topicID)
		if err != nil {
			return err
		}
		meta.Dirty = true
		meta.UpdatedAt = nowUnix
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return err
		}
	}

	// Record source distill mark so chat/project distill respects cooldown/growth.
	srcMeta, err := loadKBEntityMeta(tx, source.ID)
	if err != nil {
		return err
	}
	if source.Kind == kbKindProject {
		var logCount int
		_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM kb_project_log WHERE project_id=?`, source.ID).Scan(&logCount)
		srcMeta.DistillMark = fmt.Sprint(logCount)
	} else {
		srcMeta.DistillMark = source.OutputHash
	}
	srcMeta.DistillAt = nowUnix
	srcMeta.UpdatedAt = nowUnix
	return saveKBEntityMetaTx(tx, srcMeta)
}

// scheduleTopicMerges enqueues kbLaneTopicMerge for up to kbTopicMergePerTick
// dirty topics with pending candidates, oldest-updated first.
func (in *kbIngest) scheduleTopicMerges() error {
	rows, err := in.engine.db.Query(`SELECT o.object_id FROM kb_objects o
		JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='topic' AND o.status IN ('active','fading') AND o.sensitive=0
			AND m.dirty=1
			AND EXISTS (SELECT 1 FROM kb_topic_pending p WHERE p.topic_id=o.object_id)
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.lane=? AND j.status IN ('pending','running'))
		ORDER BY o.updated_at ASC, o.object_id
		LIMIT ?`, kbLaneTopicMerge, kbTopicMergePerTick)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		pts, err := loadKBTopicPoints(in.engine.db, id)
		if err != nil {
			return err
		}
		batch, err := loadKBTopicPending(in.engine.db, id, kbTopicMergeBatch)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			continue
		}
		fp := kbTopicFingerprint(pts, batch)
		if err := in.enqueueJob(kbLaneTopicMerge, id, fp); err != nil {
			return err
		}
	}
	return nil
}

// scheduleProjectTopicDistill enqueues kbLaneTopic for active projects whose
// timeline has grown by >= kbTopicProjectDistillMinLines or been quiet for
// kbTopicProjectDistillQuiet since the last distill.
func (in *kbIngest) scheduleProjectTopicDistill() error {
	now := in.engine.clock().Unix()
	quietCutoff := now - int64(kbTopicProjectDistillQuiet.Seconds())
	rows, err := in.engine.db.Query(`SELECT o.object_id,
			COALESCE(m.distill_mark,''), COALESCE(m.distill_at,0),
			(SELECT count(*) FROM kb_project_log l WHERE l.project_id=o.object_id) AS log_cnt,
			COALESCE((SELECT MAX(l.created_at) FROM kb_project_log l WHERE l.project_id=o.object_id), 0) AS last_log_at
		FROM kb_objects o
		LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='project' AND o.status IN ('active','fading') AND o.sensitive=0
			AND COALESCE(m.project_status,'active') NOT IN ('ignored','merged')
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.lane=? AND j.status IN ('pending','running'))
		ORDER BY COALESCE(m.relevance,0) DESC, o.updated_at DESC
		LIMIT 20`, kbLaneTopic)
	if err != nil {
		return err
	}
	type candidate struct {
		id       string
		logCount int
	}
	var due []candidate
	for rows.Next() {
		var id, mark string
		var distillAt, lastLogAt int64
		var logCnt int
		if err := rows.Scan(&id, &mark, &distillAt, &logCnt, &lastLogAt); err != nil {
			rows.Close()
			return err
		}
		if logCnt == 0 {
			continue
		}
		prev := 0
		_, _ = fmt.Sscanf(mark, "%d", &prev)
		delta := logCnt - prev
		if delta <= 0 {
			continue
		}
		if distillAt == 0 || delta >= kbTopicProjectDistillMinLines || lastLogAt <= quietCutoff {
			due = append(due, candidate{id: id, logCount: logCnt})
			if len(due) >= kbTopicMergePerTick {
				break
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range due {
		if err := in.enqueueJob(kbLaneTopic, c.id, fmt.Sprintf("log:%d", c.logCount)); err != nil {
			return err
		}
	}
	return nil
}

type kbTopicMergeOp struct {
	Op   string          `json:"op"` // add | update | drop
	ID   string          `json:"id"`
	From []string        `json:"from"`
	Path json.RawMessage `json:"path"`
	Kind string          `json:"kind"`
	Text string          `json:"text"`
	Why  string          `json:"why"`
}

type kbTopicMergeResponse struct {
	Note string           `json:"note"`
	Ops  []kbTopicMergeOp `json:"ops"`
}

type kbTopicMergeEnvelope struct {
	Fingerprint string               `json:"fingerprint"`
	BatchIDs    []int64              `json:"batch_ids"`
	Result      kbTopicMergeResponse `json:"result"`
}

func (in *kbIngest) generateTopicMerge(ctx context.Context, topic *kbObject) (json.RawMessage, error) {
	points, err := loadKBTopicPoints(in.engine.db, topic.ID)
	if err != nil {
		return nil, err
	}
	batch, err := loadKBTopicPending(in.engine.db, topic.ID, kbTopicMergeBatch)
	if err != nil {
		return nil, err
	}
	if len(batch) == 0 {
		return json.Marshal(kbTopicMergeEnvelope{Fingerprint: kbTopicFingerprint(points, nil)})
	}
	fp := kbTopicFingerprint(points, batch)
	meta, err := loadKBEntityMeta(in.engine.db, topic.ID)
	if err != nil {
		return nil, err
	}
	pinned := ""
	if note, nErr := in.engine.store.readNote(topic.ID); nErr == nil {
		pinned = strings.TrimSpace(note)
	}
	existingPromptPts := make([]KBPoint, len(points))
	for i, p := range points {
		existingPromptPts[i] = KBPoint{ID: p.ID, Path: p.Path, Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When}
	}
	candPromptPts := make([]KBPoint, len(batch))
	batchIDs := make([]int64, len(batch))
	for i, c := range batch {
		batchIDs[i] = c.RowID
		candPromptPts[i] = KBPoint{
			ID: fmt.Sprintf("c%d", i+1), Path: c.Path, Kind: c.Kind, Text: c.Text, Why: c.Why, When: c.When,
		}
	}
	system, err := RenderKBTopicMergeSystem(kbLangChinese, kbTopicMaxPoints)
	if err != nil {
		return nil, err
	}
	user, err := RenderKBTopicMergeInput(KBMergeInput{
		Language:   kbLangChinese,
		Name:       topic.Title,
		Aliases:    meta.Aliases,
		Note:       meta.Note,
		Pinned:     pinned,
		Points:     existingPromptPts,
		Candidates: candPromptPts,
		MaxPoints:  kbTopicMaxPoints,
	})
	if err != nil {
		return nil, err
	}
	var details smallModelResponseDetails
	raw, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{
		Lane: kbLaneTopicMerge, System: system, User: user, MaxTokens: kbTopicMergeMaxTokens,
		responsesOutput: kbTopicMergeResponsesOutput, responseDetails: &details,
	})
	if err != nil {
		return nil, err
	}
	var parsed kbTopicMergeResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, withKBModelResponse(kbInvalidResult{err}, &details)
	}
	return json.Marshal(kbTopicMergeEnvelope{
		Fingerprint: fp,
		BatchIDs:    batchIDs,
		Result:      parsed,
	})
}

func kbHasMergePath(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return len(s) > 0 && s != "null"
}

func kbDecodeMergePath(raw json.RawMessage) []string {
	var parts []string
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && kbShortText(p, 60) {
			out = append(out, p)
		}
		if len(out) >= 2 {
			break
		}
	}
	return out
}

func kbValidTopicPoint(p kbStoredTopicPoint) (kbStoredTopicPoint, bool) {
	p.Text = strings.TrimSpace(p.Text)
	p.Why = strings.TrimSpace(p.Why)
	if !kbShortText(p.Text, 60) || utf8.RuneCountInString(p.Why) > 60 {
		return p, false
	}
	if !slices.Contains([]string{"concept", "decision", "practice", "pitfall", "fact", "question"}, p.Kind) {
		return p, false
	}
	if len(p.Path) > 2 {
		p.Path = p.Path[:2]
	}
	return p, true
}

// applyKBTopicMergeOps applies model add/update/drop edits against existing
// points and numbered candidates c1..cN, preserving point-level sources and
// trimming oldest points if the topic exceeds kbTopicMaxPoints+kbTopicMergeSlack.
func applyKBTopicMergeOps(points []kbStoredTopicPoint, batch []kbTopicPendingRow, ops []kbTopicMergeOp, nextSeq int) ([]kbStoredTopicPoint, int) {
	if nextSeq <= len(points) {
		nextSeq = len(points) + 1
	}
	for _, p := range points {
		var k int
		if _, err := fmt.Sscanf(p.ID, "p%d", &k); err == nil && k >= nextSeq {
			nextSeq = k + 1
		}
	}
	candsByID := make(map[string]kbTopicPendingRow, len(batch))
	for i, c := range batch {
		candsByID[fmt.Sprintf("c%d", i+1)] = c
	}
	out := slices.Clone(points)
	at := func(id string) int { return slices.IndexFunc(out, func(p kbStoredTopicPoint) bool { return p.ID == id }) }
	fromCands := func(ids []string) []kbTopicPendingRow {
		var got []kbTopicPendingRow
		for _, id := range ids {
			if c, ok := candsByID[id]; ok {
				got = append(got, c)
			}
		}
		return got
	}
	attach := func(p *kbStoredTopicPoint, cs []kbTopicPendingRow) {
		for _, c := range cs {
			p.Sources = kbMergeSourceRefs(p.Sources, kbMapSourceRef{Kind: c.SourceKind, ID: c.SourceID, Day: c.SourceDay})
			if c.When > p.When {
				p.When = c.When
			}
		}
	}
	dropped := map[string]bool{}
	for _, op := range ops {
		switch op.Op {
		case "add":
			cs := fromCands(op.From)
			if len(cs) == 0 {
				continue
			}
			p := kbStoredTopicPoint{Path: cs[0].Path, Kind: cs[0].Kind, Text: cs[0].Text, Why: cs[0].Why}
			if kbHasMergePath(op.Path) {
				p.Path = kbDecodeMergePath(op.Path)
			}
			if op.Kind != "" {
				p.Kind = op.Kind
			}
			if op.Text != "" {
				p.Text, p.Why = op.Text, op.Why
			}
			cleaned, ok := kbValidTopicPoint(p)
			if !ok {
				continue
			}
			attach(&cleaned, cs)
			cleaned.ID = fmt.Sprintf("p%d", nextSeq)
			nextSeq++
			out = append(out, cleaned)
		case "update":
			i := at(op.ID)
			if i < 0 || dropped[op.ID] {
				continue
			}
			p := out[i]
			if op.Kind != "" {
				p.Kind = op.Kind
			}
			if op.Text != "" {
				p.Text = op.Text
			}
			if op.Why != "" {
				p.Why = op.Why
			}
			if kbHasMergePath(op.Path) {
				p.Path = kbDecodeMergePath(op.Path)
			}
			cleaned, ok := kbValidTopicPoint(p)
			if !ok {
				cleaned = out[i]
			}
			cleaned.ID, cleaned.Sources, cleaned.When = out[i].ID, out[i].Sources, out[i].When
			attach(&cleaned, fromCands(op.From))
			out[i] = cleaned
		case "drop":
			if at(op.ID) >= 0 {
				dropped[op.ID] = true
			}
		}
	}
	out = slices.DeleteFunc(out, func(p kbStoredTopicPoint) bool { return dropped[p.ID] })
	if over := len(out) - (kbTopicMaxPoints + kbTopicMergeSlack); over > 0 {
		oldest := slices.Clone(out)
		sort.SliceStable(oldest, func(i, j int) bool { return oldest[i].When < oldest[j].When })
		gone := map[string]bool{}
		for _, p := range oldest[:over] {
			gone[p.ID] = true
		}
		out = slices.DeleteFunc(out, func(p kbStoredTopicPoint) bool { return gone[p.ID] })
	}
	return out, nextSeq
}

func renderKBTopicPointsSummary(name, note string, points []kbStoredTopicPoint) (string, error) {
	kbPts := make([]KBPoint, len(points))
	for i, p := range points {
		kbPts[i] = KBPoint{ID: p.ID, Path: p.Path, Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When}
	}
	groups := kbTopicSummaryGroups(kbPts)
	return RenderKBTopicSummary(KBSummaryInput{Name: name, Note: note, Groups: groups})
}

func saveKBTopicPointsTx(ctx context.Context, tx *sql.Tx, topic *kbObject, points []kbStoredTopicPoint, note string, now int64) (string, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_points WHERE topic_id=?`, topic.ID); err != nil {
		return "", err
	}
	activeSources := map[string]bool{}
	for _, p := range points {
		pathJSON, _ := json.Marshal(p.Path)
		if len(p.Path) == 0 {
			pathJSON = []byte("[]")
		}
		sourcesJSON, _ := json.Marshal(p.Sources)
		if len(p.Sources) == 0 {
			sourcesJSON = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_topic_points
			(topic_id, point_id, path_json, kind, text, why, when_day, sources_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			topic.ID, p.ID, string(pathJSON), p.Kind, p.Text, p.Why, p.When, string(sourcesJSON), now, now); err != nil {
			return "", err
		}
		for _, src := range p.Sources {
			if src.ID != "" {
				activeSources[src.ID] = true
			}
		}
	}
	// Sync pipeline-active derived_from links to the exact set of point sources
	// while never touching user links or excluded links.
	for srcID := range activeSources {
		if err := kbInsertGeneratedLink(ctx, tx, topic.ID, srcID, ""); err != nil {
			return "", err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT to_id FROM kb_links
		WHERE from_id=? AND relation=? AND holder=? AND state=?`,
		topic.ID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive)
	if err != nil {
		return "", err
	}
	var dropLinks []string
	for rows.Next() {
		var toID string
		if err := rows.Scan(&toID); err != nil {
			rows.Close()
			return "", err
		}
		if !activeSources[toID] {
			dropLinks = append(dropLinks, toID)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, toID := range dropLinks {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_links
			WHERE from_id=? AND to_id=? AND relation=? AND holder=? AND state=?`,
			topic.ID, toID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive); err != nil {
			return "", err
		}
	}
	rendered, err := renderKBTopicPointsSummary(topic.Title, note, points)
	if err != nil {
		return "", err
	}
	doc := searchDoc{
		DocID: "kb:" + kbKindTopic + ":" + topic.ID, Kind: searchKindKB,
		Title: topic.Title, Body: rendered, TS: now,
		RouteJSON: kbRouteJSON(topic, kbEvent{}),
	}.withHash()
	if err := upsertSearchDoc(tx, doc); err != nil {
		return "", err
	}
	return rendered, nil
}

func (in *kbIngest) applyTopicMerge(ctx context.Context, job kbJob, topic *kbObject, raw json.RawMessage) error {
	var env kbTopicMergeEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return kbInvalidResult{err}
	}
	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fresh, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topic.ID))
	if err != nil {
		return err
	}
	if fresh.Status == kbObjectTrashed || fresh.Sensitive {
		return errKBGenerationIneligible
	}
	curPoints, err := loadKBTopicPoints(tx, topic.ID)
	if err != nil {
		return err
	}
	curBatch, err := loadKBTopicPending(tx, topic.ID, max(len(env.BatchIDs), 1))
	if err != nil {
		return err
	}
	if len(env.BatchIDs) == 0 {
		meta, err := loadKBEntityMeta(tx, topic.ID)
		if err != nil {
			return err
		}
		meta.Dirty = len(curBatch) > 0
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return err
		}
		if err := completeKBClaim(tx, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	if len(curBatch) < len(env.BatchIDs) || kbTopicFingerprint(curPoints, curBatch[:len(env.BatchIDs)]) != env.Fingerprint {
		// Points or pending batch changed while model ran; complete claim and
		// leave dirty=1 so the next cycle merges against the latest snapshot.
		if err := completeKBClaim(tx, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	batch := curBatch[:len(env.BatchIDs)]
	meta, err := loadKBEntityMeta(tx, topic.ID)
	if err != nil {
		return err
	}
	nextPoints, nextSeq := applyKBTopicMergeOps(curPoints, batch, env.Result.Ops, meta.NextPointSeq)
	for _, rowID := range env.BatchIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_pending WHERE id=?`, rowID); err != nil {
			return err
		}
	}
	var remaining int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM kb_topic_pending WHERE topic_id=?`, topic.ID).Scan(&remaining); err != nil {
		return err
	}
	now := in.engine.clock().Unix()
	if note := kbOneLine(env.Result.Note); note != "" && !meta.isLocked("note") {
		meta.Note = note
	}
	meta.NextPointSeq = nextSeq
	meta.Dirty = remaining > 0
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return err
	}
	rendered, err := saveKBTopicPointsTx(ctx, tx, fresh, nextPoints, meta.Note, now)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, last_seen_at=?, updated_at=? WHERE object_id=?`,
		kbHash(rendered), now, now, topic.ID); err != nil {
		return err
	}
	if err := completeKBClaim(tx, job); err != nil {
		return err
	}
	if err := in.engine.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
		return err
	}
	return tx.Commit()
}

// kbForgetSourceDerivedTx removes a forgotten/expired source's contributions
// from point-level topic storage (kb_topic_points, kb_topic_pending) and
// project timelines (kb_project_log), pruning auto-nodes that lose all support.
func kbForgetSourceDerivedTx(tx *sql.Tx, removedSourceIDs []string, now int64) (rerenderTopics map[string]string, rerenderProjects []string, err error) {
	rerenderTopics = map[string]string{}
	if len(removedSourceIDs) == 0 {
		return rerenderTopics, nil, nil
	}
	removed := make(map[string]bool, len(removedSourceIDs))
	for _, id := range removedSourceIDs {
		if id != "" {
			removed[id] = true
		}
	}

	// 1. Delete pending topic candidates from forgotten sources.
	for srcID := range removed {
		if _, err := tx.Exec(`DELETE FROM kb_topic_pending WHERE source_id=?`, srcID); err != nil {
			return nil, nil, err
		}
	}

	// 2. Strip forgotten sources from kb_topic_points; delete points whose
	// sources become empty.
	ptRows, err := tx.Query(`SELECT topic_id, point_id, path_json, kind, text, why, when_day, sources_json FROM kb_topic_points`)
	if err != nil {
		return nil, nil, err
	}
	byTopic := map[string][]kbStoredTopicPoint{}
	touchedTopics := map[string]bool{}
	for ptRows.Next() {
		var topicID string
		var p kbStoredTopicPoint
		var pathJSON, sourcesJSON string
		if err := ptRows.Scan(&topicID, &p.ID, &pathJSON, &p.Kind, &p.Text, &p.Why, &p.When, &sourcesJSON); err != nil {
			ptRows.Close()
			return nil, nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &p.Path)
		_ = json.Unmarshal([]byte(sourcesJSON), &p.Sources)
		origLen := len(p.Sources)
		kept := p.Sources[:0]
		for _, s := range p.Sources {
			if !removed[s.ID] {
				kept = append(kept, s)
			}
		}
		p.Sources = kept
		if len(kept) != origLen {
			touchedTopics[topicID] = true
		}
		if len(kept) > 0 || origLen == 0 {
			byTopic[topicID] = append(byTopic[topicID], p)
		}
	}
	ptRows.Close()
	if err := ptRows.Err(); err != nil {
		return nil, nil, err
	}
	for topicID := range touchedTopics {
		topicObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topicID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		surviving := byTopic[topicID]
		if len(surviving) == 0 {
			if _, err := tx.Exec(`DELETE FROM kb_topic_points WHERE topic_id=?`, topicID); err != nil {
				return nil, nil, err
			}
			var pendingCnt, genCnt int
			_ = tx.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE topic_id=?`, topicID).Scan(&pendingCnt)
			_ = tx.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, topicID).Scan(&genCnt)
			if pendingCnt == 0 && genCnt == 0 && kbCanAutoPruneNode(tx, topicObj) {
				if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\')`, kbSuffixPattern(topicID)); err != nil {
					return nil, nil, err
				}
				if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\'`, kbSuffixPattern(topicID)); err != nil {
					return nil, nil, err
				}
				if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, topicID); err != nil {
					return nil, nil, err
				}
				continue
			}
		}
		meta, err := loadKBEntityMeta(tx, topicID)
		if err != nil {
			return nil, nil, err
		}
		rendered, err := saveKBTopicPointsTx(context.Background(), tx, topicObj, surviving, meta.Note, now)
		if err != nil {
			return nil, nil, err
		}
		rerenderTopics[topicID] = rendered
	}

	// 3. Remove forgotten source lines from kb_project_log.
	affectedProj := map[string]bool{}
	for srcID := range removed {
		pRows, err := tx.Query(`SELECT DISTINCT project_id FROM kb_project_log WHERE source_id=?`, srcID)
		if err != nil {
			return nil, nil, err
		}
		for pRows.Next() {
			var pid string
			if err := pRows.Scan(&pid); err != nil {
				pRows.Close()
				return nil, nil, err
			}
			affectedProj[pid] = true
		}
		pRows.Close()
		if _, err := tx.Exec(`DELETE FROM kb_project_log WHERE source_id=?`, srcID); err != nil {
			return nil, nil, err
		}
	}
	for pid := range affectedProj {
		projObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, pid))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		var logCnt, genCnt, linkCnt int
		_ = tx.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id=?`, pid).Scan(&logCnt)
		_ = tx.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, pid).Scan(&genCnt)
		_ = tx.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id=? AND relation=? AND state=?`, pid, kbDerivedLinkRelation, kbLinkActive).Scan(&linkCnt)
		if logCnt == 0 && genCnt == 0 && linkCnt == 0 && kbCanAutoPruneNode(tx, projObj) {
			if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\')`, kbSuffixPattern(pid)); err != nil {
				return nil, nil, err
			}
			if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\'`, kbSuffixPattern(pid)); err != nil {
				return nil, nil, err
			}
			if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, pid); err != nil {
				return nil, nil, err
			}
			continue
		}
		meta, err := loadKBEntityMeta(tx, pid)
		if err != nil {
			return nil, nil, err
		}
		meta.Dirty = true
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, nil, err
		}
		rerenderProjects = append(rerenderProjects, pid)
	}
	return rerenderTopics, rerenderProjects, nil
}

func (e *kbEngine) finalizeForgetDerivedFiles(rerenderTopics map[string]string, rerenderProjects []string) {
	for topicID, rendered := range rerenderTopics {
		if err := e.store.writeText(kbTopicSummaryPath(topicID), rendered); err != nil {
			log.Printf("knowledge-base: rerender topic summary %s: %v", topicID, err)
		}
	}
	for _, pid := range rerenderProjects {
		if err := e.ingest.materializeProjectLog(pid); err != nil {
			log.Printf("knowledge-base: rerender project log %s: %v", pid, err)
		}
	}
}
