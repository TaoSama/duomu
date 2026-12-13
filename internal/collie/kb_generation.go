package collie

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const kbTopicPointLimit = 6
const kbSummaryInvalidated = "stale"

func kbInvalidateGenerationTx(tx *sql.Tx, obj *kbObject) error {
	if !kbRawKinds[obj.Kind] {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM kb_compress_projects WHERE object_id=?`, obj.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_generated WHERE source_id=?`, obj.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE to_id=? AND relation=? AND holder=?`,
		obj.ID, kbDerivedLinkRelation, kbWriterPipeline); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE kb_objects SET input_hash=?, output_hash=? WHERE object_id=?`,
		kbHash(obj.InputHash, randomToken()), kbSummaryInvalidated, obj.ID)
	return err
}

// Reconcile only material already stored by the collection pipeline. The
// current input generation and terminal rows prevent re-enqueuing completed
// work. No connector, conversation history or import service is consulted.
func (in *kbIngest) scheduleGeneration() error {
	now := time.Now().Unix()
	_, err := in.engine.db.Exec(`INSERT OR IGNORE INTO kb_jobs
		(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		SELECT lower(hex(randomblob(16))), lanes.lane, o.object_id,
			lanes.lane || ':' || o.object_id || ':' || o.input_hash, 'pending', o.input_hash, ?, ?
		FROM kb_objects o CROSS JOIN (SELECT 'compress' AS lane UNION ALL SELECT 'topic' UNION ALL SELECT 'project') lanes
		WHERE o.kind IN ('chat','doc') AND o.status IN ('active','fading') AND o.sensitive=0
			AND (o.expire_at=0 OR o.expire_at>?) AND o.input_hash<>''
			AND EXISTS (SELECT 1 FROM kb_receipts r WHERE r.object_id=o.object_id)
			AND (lanes.lane='compress' OR EXISTS (
				SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id AND j.input_hash=o.input_hash
					AND j.lane='compress' AND j.status='done'))
			AND (lanes.lane<>'project' OR NOT EXISTS (
				SELECT 1 FROM kb_compress_projects c WHERE c.object_id=o.object_id
					AND c.input_hash=o.input_hash AND c.projects='[]'))
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.input_hash=o.input_hash AND j.lane=lanes.lane)
		LIMIT 50`, now, now, now)
	return err
}

func (in *kbIngest) retryGeneration() error {
	_, err := in.engine.db.Exec(`UPDATE kb_jobs SET status='pending', attempt=0, next_run_at=0, last_error=''
		WHERE status IN ('pending','failed') AND last_error<>''
			AND (status='pending' OR rowid=(
				SELECT MAX(other.rowid) FROM kb_jobs other
				WHERE other.object_id=kb_jobs.object_id AND other.input_hash=kb_jobs.input_hash
					AND other.lane=kb_jobs.lane AND other.status IN ('failed','pending','running')
				HAVING SUM(other.status IN ('pending','running'))=0))
			AND EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=kb_jobs.object_id AND o.input_hash=kb_jobs.input_hash
				AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?))`,
		time.Now().Unix())
	return err
}

func (in *kbIngest) generationBound() bool {
	cfg := in.engine.currentSettings()
	return in.engine.hasModel(cfg)
}

var errKBGenerationIneligible = errors.New("archive is outside the current collection scope")

// Check current selection as well as the archive receipt. A rule change cannot
// newly authorize a read from a connector through the generation scheduler.
func (in *kbIngest) generationEligible(obj *kbObject, rules kbRules) error {
	if !kbRawKinds[obj.Kind] || obj.Status == kbObjectTrashed || obj.Sensitive ||
		(obj.ExpireAt > 0 && obj.ExpireAt <= time.Now().Unix()) {
		return errKBGenerationIneligible
	}
	events, err := storedKBEventsForObject(in.engine.db, obj.ID)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return errKBGenerationIneligible
	}
	// A multi-source archive needs per-source result attribution before it
	// can be summarized without retaining material from a forgotten source.
	sel := newKBSelection(rules)
	for _, ev := range events {
		decision := sel.Evaluate(ev)
		if ev.IsDoc {
			decision = sel.EvaluateDoc(ev)
		}
		if !decision.Store || ev.Source != events[0].Source {
			return errKBGenerationIneligible
		}
	}
	return nil
}

func (in *kbIngest) renderTopic(obj *kbObject) (string, string, int, error) {
	system, err := RenderKBTopicDistillSystem(kbLangChinese, kbTopicPointLimit)
	if err != nil {
		return "", "", 0, err
	}
	summary, err := in.engine.store.readText(summaryPathFor(obj))
	if err != nil {
		return "", "", 0, err
	}
	rows, err := in.engine.db.Query(`SELECT DISTINCT title FROM kb_objects
		WHERE kind='topic' AND object_id LIKE 'auto-topic-%' AND status IN ('active','fading') AND sensitive=0
			AND EXISTS (SELECT 1 FROM kb_generated g WHERE g.node_id=kb_objects.object_id AND g.source_id=?)
		ORDER BY updated_at DESC LIMIT 30`, obj.ID)
	if err != nil {
		return "", "", 0, err
	}
	defer rows.Close()
	var topics []KBTopicRef
	for rows.Next() {
		var topic KBTopicRef
		if err := rows.Scan(&topic.Name); err != nil {
			return "", "", 0, err
		}
		topics = append(topics, topic)
	}
	if err := rows.Err(); err != nil {
		return "", "", 0, err
	}
	user, err := RenderKBTopicDistillInput(KBDistillInput{
		Language: kbLangChinese, Name: obj.Title,
		Summary: truncateUTF8Bytes(string(summary), kbJobInputMaxBytes), Topics: topics,
	})
	return system, user, 1000, err
}

type kbTopicPoint struct {
	Topic string `json:"topic"`
	KBPoint
}

func parseKBTopicPoints(raw json.RawMessage) ([]kbTopicPoint, error) {
	var result struct {
		Points *[]kbTopicPoint `json:"points"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, kbInvalidResult{err}
	}
	if result.Points == nil || len(*result.Points) > kbTopicPointLimit {
		return nil, kbInvalidResult{errors.New("invalid topic points")}
	}
	for i := range *result.Points {
		item := &(*result.Points)[i]
		item.Topic = strings.TrimSpace(item.Topic)
		item.ID = "" // the model's ids are not kept
		item.Text, item.Why = strings.TrimSpace(item.Text), strings.TrimSpace(item.Why)
		if !kbShortText(item.Topic, 60) || !kbShortText(item.Text, 60) || utf8.RuneCountInString(item.Why) > 60 ||
			len(item.Path) > 2 || !slices.Contains([]string{"concept", "decision", "practice", "pitfall", "fact", "question"}, item.Kind) {
			return nil, kbInvalidResult{errors.New("invalid topic point")}
		}
		for _, path := range item.Path {
			if !kbShortText(path, 60) {
				return nil, kbInvalidResult{errors.New("invalid topic path")}
			}
		}
		if item.When != "" {
			if _, err := time.Parse(time.DateOnly, item.When); err != nil {
				return nil, kbInvalidResult{errors.New("invalid topic date")}
			}
		}
	}
	return *result.Points, nil
}

func (in *kbIngest) applyTopics(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage) error {
	points, err := parseKBTopicPoints(raw)
	if err != nil {
		return err
	}
	grouped := make(map[string][]KBPoint)
	topics := make([]string, 0)
	seen := make(map[string]bool)
	for _, item := range points {
		topic, point := item.Topic, item.KBPoint
		key := kbHash(topic, strings.Join(point.Path, "/"), point.Text)
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, exists := grouped[topic]; !exists {
			topics = append(topics, topic)
		}
		grouped[topic] = append(grouped[topic], point)
	}
	for _, topic := range topics {
		groups := kbTopicSummaryGroups(grouped[topic])
		body, err := RenderKBTopicSummary(KBSummaryInput{Name: topic, Groups: groups})
		if err != nil {
			return err
		}
		// The rendering is ambiguous to read back (a text ending in a
		// parenthesis looks like a reason), so the points are kept as well.
		var points []KBPoint
		for _, g := range groups {
			points = append(points, g.Points...)
		}
		if err := in.storeGenerated(ctx, tx, source, kbKindTopic, topic, body, "", points); err != nil {
			return err
		}
	}
	return nil
}

// kbTopicSummaryGroups groups consecutive points by path. Points without a
// path come first: the rendering writes no heading for them, so after a
// subtopic's heading they would read back as part of that subtopic.
func kbTopicSummaryGroups(points []KBPoint) []KBSummaryGroup {
	points = slices.Clone(points)
	slices.SortStableFunc(points, func(a, b KBPoint) int {
		return cmp.Compare(min(len(a.Path), 1), min(len(b.Path), 1))
	})
	var groups []KBSummaryGroup
	for _, point := range points {
		heading := strings.Join(point.Path, kbPathSeparator)
		if len(groups) == 0 || groups[len(groups)-1].Heading != heading {
			groups = append(groups, KBSummaryGroup{Heading: heading})
		}
		groups[len(groups)-1].Points = append(groups[len(groups)-1].Points, point)
	}
	return groups
}

func kbShortText(value string, size int) bool {
	return value != "" && !strings.ContainsAny(value, "\r\n") && utf8.RuneCountInString(value) <= size
}

// Each topic or project has one stable node. A separate contribution per
// archive keeps the source and its generated text independently removable.
// points are a topic contribution's points, nil otherwise.
func (in *kbIngest) storeGenerated(ctx context.Context, tx *sql.Tx, source *kbObject, kind, title, body, evidence string, points []KBPoint) error {
	stored := ""
	if points != nil {
		raw, err := json.Marshal(points)
		if err != nil {
			return err
		}
		stored = string(raw)
	}
	key := strings.ToLower(strings.Join(strings.Fields(title), " "))
	if kind == kbKindProject {
		key = kbProjectNameKey(title)
	}
	id := "auto-" + kind + "-" + kbHash(key)
	path, err := kbDerivedObjectPath(kind, id)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
		(object_id, kind, path, title, private, last_seen_at, updated_at)
		VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO NOTHING`,
		id, kind, path, title, now, now); err != nil {
		return err
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT status<>'trashed' AND private=1 AND sensitive=0
		FROM kb_objects WHERE object_id=?`, id).Scan(&eligible); err != nil || !eligible {
		return err
	}
	if err := kbInsertGeneratedLink(ctx, tx, id, source.ID, evidence); err != nil {
		return err
	}
	var state string
	if err := tx.QueryRow(`SELECT state FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
		id, source.ID, kbDerivedLinkRelation).Scan(&state); err != nil || state != kbLinkActive {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET last_seen_at=?,updated_at=? WHERE object_id=?`, now, now, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO kb_generated(node_id, source_id, input_hash, body, points)
		VALUES(?,?,?,?,?) ON CONFLICT(node_id, source_id) DO UPDATE SET
		input_hash=excluded.input_hash,body=excluded.body,points=excluded.points`,
		id, source.ID, source.InputHash, body, stored); err != nil {
		return err
	}
	doc := searchDoc{
		DocID: "kb:generated:" + source.ID + ":" + id, Kind: searchKindKB, Title: title, Body: body, TS: now,
		RouteJSON: kbRouteJSON(&kbObject{ID: id, Kind: kind}, kbEvent{}),
	}.withHash()
	return upsertSearchDoc(tx, doc)
}

func (in *kbIngest) applyGenerated(ctx context.Context, job kbJob, obj *kbObject, raw json.RawMessage) error {
	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fresh, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, obj.ID))
	if err != nil {
		return err
	}
	if fresh.InputHash != job.InputHash || fresh.Status == kbObjectTrashed || fresh.Sensitive ||
		(fresh.ExpireAt > 0 && fresh.ExpireAt <= time.Now().Unix()) {
		return errKBGenerationIneligible
	}
	if err := completeKBClaim(tx, job); err != nil {
		return err
	}
	switch job.Lane {
	case kbLaneTopic:
		if err := in.applyTopics(ctx, tx, fresh, raw); err != nil {
			return fmt.Errorf("apply topic points: %w", err)
		}
	case kbLaneProject:
		if err := in.applyProjects(ctx, tx, fresh, raw); err != nil {
			return fmt.Errorf("apply projects: %w", err)
		}
	}
	return tx.Commit()
}

func kbInsertGeneratedLink(ctx context.Context, tx *sql.Tx, from, to, evidence string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(from_id,to_id,relation) DO UPDATE
		SET evidence=excluded.evidence,updated_at=excluded.updated_at
		WHERE kb_links.holder=excluded.holder AND kb_links.state=excluded.state`,
		from, to, kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, evidence, time.Now().Unix())
	return err
}
