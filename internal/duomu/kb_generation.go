package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	kbTopicPointLimit        = 8
	kbTopicPointTextMaxRunes = 160

	kbCompressModeLegacy             = "legacy"
	kbCompressModeSinglePass         = "single_pass"
	kbCompressModeLegacyNeedsDistill = "legacy_needs_distill"
)
const kbSummaryInvalidated = "stale"

// kbInvalidateGenerationTx retires everything generated from an archive that
// has lost some of its lines, by a split or by forgetting a source. The old
// summary file stays, but usableSummary no longer hands it out.
func kbInvalidateGenerationTx(tx *sql.Tx, obj *kbObject, now int64) error {
	if !kbRawKinds[obj.Kind] {
		return nil
	}
	if err := kbRestartGenerationTx(tx, obj); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE kb_objects SET output_hash=? WHERE object_id=?`, kbSummaryInvalidated, obj.ID); err != nil {
		return err
	}
	if _, err := kbSanitizeStoredMetaTx(tx, obj.ID, now); err != nil {
		return err
	}
	// A shared link got its labels from tagging, which has to run again.
	_, err := tx.Exec(`UPDATE kb_items SET tagged_at=0,tag_attempts=0,next_tag_at=0 WHERE object_id=? AND tagged_at>0`, obj.ID)
	return err
}

// kbRestartGenerationTx has an archive generated again from its first line. Its
// present summary remains true if lines were only added, by a merge, so it
// serves until then and as the basis of the next one. One that was already
// retired stays so.
func kbRestartGenerationTx(tx *sql.Tx, obj *kbObject) error {
	if !kbRawKinds[obj.Kind] {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM kb_compress_projects WHERE object_id=?`, obj.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_generated WHERE source_id=?`, obj.ID); err != nil {
		return err
	}
	// Text generated from this archive outlives the reset, so the record of where
	// it came from has to as well: a person's cached profile and the title of a
	// topic without points are only hidden along with a source they still link to,
	// and a document's link to its chat dates it. A candidate from outside every
	// merge proves that the title is the archive's own, which date 1 records:
	// it is earlier than any merge.
	if _, err := tx.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		SELECT DISTINCT p.topic_id,p.source_id,?1,?2,?3,'',CASE WHEN EXISTS (SELECT 1 FROM kb_past_merges WHERE src=?4 AND p.created_at BETWEEN since AND until)
				OR EXISTS (SELECT 1 FROM kb_merges WHERE primary_id=?4 AND split=0 AND created_at<=p.created_at) THEN p.created_at ELSE 1 END
			FROM kb_topic_pending p WHERE p.source_id=?4 AND NOT EXISTS (SELECT 1 FROM kb_topic_points WHERE topic_id=p.topic_id)
		ON CONFLICT(from_id,to_id,relation) DO UPDATE SET updated_at=1 WHERE excluded.updated_at=1 AND state=?2 AND holder=?3`,
		kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, obj.ID); err != nil {
		return err
	}
	// A project is tied to it by its timeline. Retire older ones that have none.
	if _, err := tx.Exec(`UPDATE kb_objects SET output_hash=? WHERE kind='project' AND object_id IN (
		SELECT from_id FROM kb_links WHERE to_id=? AND relation=? AND holder=?)
		AND NOT EXISTS (SELECT 1 FROM kb_project_log WHERE project_id=kb_objects.object_id AND source_id=?)`,
		kbSummaryInvalidated, obj.ID, kbDerivedLinkRelation, kbWriterPipeline, obj.ID); err != nil {
		return err
	}
	const keepsLineage = `EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=kb_links.from_id AND (o.kind IN ('person','doc')
		OR (o.kind='topic' AND NOT EXISTS (SELECT 1 FROM kb_topic_points WHERE topic_id=o.object_id))))`
	for _, q := range []string{
		`UPDATE kb_links SET evidence='' WHERE to_id=? AND relation=? AND holder=? AND evidence<>'' AND ` + keepsLineage +
			` AND NOT EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=kb_links.from_id AND o.kind='doc')`, // its evidence is the URL
		`DELETE FROM kb_links WHERE to_id=? AND relation=? AND holder=? AND NOT ` + keepsLineage,
	} {
		if _, err := tx.Exec(q, obj.ID, kbDerivedLinkRelation, kbWriterPipeline); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE kb_entity_meta SET covered_ts=0, covered_event_id='', covered_offset=0, compress_mode='', distill_mark='', distill_at=0 WHERE object_id=?`, obj.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_topic_pending WHERE source_id=?`, obj.ID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE kb_objects SET input_hash=?, output_hash=CASE output_hash WHEN ? THEN output_hash ELSE '' END WHERE object_id=?`,
		kbHash(obj.InputHash, randomToken()), kbSummaryInvalidated, obj.ID)
	return err
}

// Reconcile only material already stored by the collection pipeline. The
// current input generation and terminal rows prevent re-enqueuing completed
// work. A partial compress keeps its job pending, withholding raw distillation
// and project discovery until that generation's final batch. Chat compress jobs
// are debounced until the conversation is quiet for kbCompressQuietWindow or
// has accumulated kbCompressBatchThreshold new receipts. Doc objects schedule
// immediately. No connector, conversation history or import service is consulted.
func (in *kbIngest) scheduleGeneration() error {
	now := in.engine.clock().Unix()
	quietCutoff := now - int64(kbCompressQuietWindow.Seconds())
	topicCooldownCutoff := now - int64(kbTopicChatDistillCooldown.Seconds())
	singlePass := in.engine.singlePassExtract()
	// Always include 'topic' in the candidate lane list. In legacy mode keep the
	// standard cooldown guard; in single-pass mode restrict it strictly to
	// archives whose pending legacy summary needs its one-time topic distill
	// (compress_mode='legacy_needs_distill'), honoring the same 12h cooldown so
	// upgrades never cause startup spikes and never lose cooldown summaries.
	topicGuard := `COALESCE(em.distill_at,0)=0 OR (COALESCE(em.distill_mark,'')<>o.output_hash AND em.distill_at<=?)`
	if singlePass {
		topicGuard = `COALESCE(em.compress_mode,'')='` + kbCompressModeLegacyNeedsDistill + `' AND COALESCE(em.distill_mark,'')<>o.output_hash AND (COALESCE(em.distill_at,0)=0 OR em.distill_at<=?)`
	}
	_, err := in.engine.db.Exec(`INSERT OR IGNORE INTO kb_jobs
		(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		SELECT lower(hex(randomblob(16))), lanes.lane, o.object_id,
			lanes.lane || ':' || o.object_id || ':' || o.input_hash, 'pending', o.input_hash, ?, ?
		FROM kb_objects o CROSS JOIN (SELECT 'compress' AS lane UNION ALL SELECT 'topic' UNION ALL SELECT 'project') lanes
		LEFT JOIN kb_entity_meta em ON em.object_id=o.object_id
		WHERE o.kind IN ('chat','doc') AND o.status IN ('active','fading') AND o.sensitive=0
			AND (o.expire_at=0 OR o.expire_at>?) AND o.input_hash<>''
			AND EXISTS (SELECT 1 FROM kb_receipts r WHERE r.object_id=o.object_id)
			AND (lanes.lane<>'compress' OR o.kind='doc' OR o.last_seen_at<=? OR (
				SELECT count(*) FROM kb_receipts r WHERE r.object_id=o.object_id
					AND r.ts > COALESCE((SELECT MAX(j.updated_at) FROM kb_jobs j
						WHERE j.object_id=o.object_id AND j.lane='compress' AND j.status='done'), 0)
			) >= ?)
			AND (lanes.lane='compress' OR (
				SELECT j.status FROM kb_jobs j WHERE j.object_id=o.object_id AND j.input_hash=o.input_hash
					AND j.lane='compress' ORDER BY j.rowid DESC LIMIT 1)='done')
			AND (lanes.lane<>'topic' OR (`+topicGuard+`))
			AND (lanes.lane<>'project' OR NOT EXISTS (
				SELECT 1 FROM kb_compress_projects c WHERE c.object_id=o.object_id
					AND c.input_hash=o.input_hash))
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.input_hash=o.input_hash AND j.lane=lanes.lane)
		LIMIT 50`, now, now, now, quietCutoff, kbCompressBatchThreshold, topicCooldownCutoff)
	if err != nil {
		return err
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		return err
	}
	// Drain undistilled legacy project log rows (distilled=0) under the standard
	// quiet/min-lines gate without touching single-pass rows (distilled=1) or
	// migrated history (distilled=2).
	if err := in.scheduleProjectTopicDistill(); err != nil {
		return err
	}
	return in.scheduleTopicMerges()
}

func (in *kbIngest) retryGeneration() error {
	_, err := in.engine.db.Exec(`UPDATE kb_jobs AS j
		SET status='pending', attempt=0, next_run_at=0, last_error=''
		WHERE status IN ('pending','failed') AND last_error<>''
			AND EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=j.object_id
				AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?1)
				AND (
					(o.kind NOT IN ('chat','doc') AND `+kbLatestDerivedJob+`)
					OR (o.kind IN ('chat','doc') AND o.input_hash=j.input_hash AND (j.status='pending' OR j.rowid=(
						SELECT MAX(other.rowid) FROM kb_jobs other
						WHERE other.object_id=j.object_id AND other.input_hash=j.input_hash
							AND other.lane=j.lane AND other.status IN ('failed','pending','running')
						HAVING SUM(other.status IN ('pending','running'))=0)))
				))`,
		time.Now().Unix())
	return err
}

func (in *kbIngest) generationBound() bool {
	cfg := in.engine.currentSettings()
	return !in.engine.recoveryBudgetSpent() && in.engine.hasModel(cfg)
}

var errKBGenerationIneligible = errors.New("archive is outside the current collection scope")

// Check current selection as well as the archive receipt. A rule change cannot
// newly authorize a read from a connector through the generation scheduler.
func (in *kbIngest) generationEligible(obj *kbObject, rules kbRules) error {
	if !kbRawKinds[obj.Kind] || obj.Status == kbObjectTrashed || obj.Sensitive ||
		(obj.ExpireAt > 0 && obj.ExpireAt <= time.Now().Unix()) {
		return errKBGenerationIneligible
	}
	if obj.Kind == kbKindDoc {
		if _, err := kbVisibleObject(in.engine.db, obj.ID); errors.Is(err, sql.ErrNoRows) {
			return errKBGenerationIneligible
		} else if err != nil {
			return err
		}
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
	return in.renderTopicInput(obj, false)
}

func (in *kbIngest) renderTopicInput(obj *kbObject, repair bool) (string, string, int, error) {
	return in.renderTopicInputWith(in.engine.db, obj, repair, in.engine.currentSettings().BackfillDistill)
}

func (in *kbIngest) renderTopicInputWith(q kbDBQuerier, obj *kbObject, repair, allowBackfill bool) (string, string, int, error) {
	system, err := RenderKBTopicDistillSystem(kbLangChinese, kbTopicPointLimit)
	if err != nil {
		return "", "", 0, err
	}
	topics, err := kbKnownTopics(q, kbTopicKnownLimit)
	if err != nil {
		return "", "", 0, err
	}
	if obj.Kind == kbKindProject {
		input, err := kbProjectDistillInputMode(q, obj, repair, allowBackfill)
		if err != nil {
			return "", "", 0, err
		}
		if len(input.Lines) == 0 {
			return system, "", 0, nil
		}
		input.Topics = topics
		user, err := RenderKBTopicDistillInput(input)
		return system, user, 1000, err
	}
	summary, err := in.engine.usableSummary(q, obj)
	if err != nil {
		return "", "", 0, err
	}
	if summary == "" {
		return "", "", 0, errKBGenerationIneligible // it has to be compressed again first
	}
	user, err := RenderKBTopicDistillInput(KBDistillInput{
		Language: kbLangChinese, Name: obj.Title,
		Summary: truncateUTF8Bytes(summary, kbTopicDistillInputMaxBytes), Topics: topics,
	})
	return system, user, 1000, err
}

type kbTopicPoint struct {
	Topic string `json:"topic"`
	KBPoint
}

type kbPointsParseReport struct {
	Accepted      []kbTopicPoint
	RejectedCount int
	Reasons       map[string]int
}

func (r *kbPointsParseReport) reject(reason string) {
	if r.Reasons == nil {
		r.Reasons = map[string]int{}
	}
	r.RejectedCount++
	r.Reasons[reason]++
}

// kbRecordPointRejectionsTx stores anonymous rejection metrics (zero raw text)
// in kb_point_rejections and logs an anonymous summary line.
func kbRecordPointRejectionsTx(ex kbTxExecer, batchHash, objectID, lane string, acceptedCount, rejectedCount int, reasons map[string]int, now int64) error {
	if rejectedCount <= 0 {
		return nil
	}
	reasonsBytes, err := json.Marshal(reasons)
	if err != nil || len(reasonsBytes) == 0 {
		reasonsBytes = []byte("{}")
	}
	log.Printf("knowledge-base: point rejections lane=%s batch=%s accepted=%d rejected=%d reasons=%s",
		lane, batchHash, acceptedCount, rejectedCount, string(reasonsBytes))
	_, err = ex.Exec(`INSERT INTO kb_point_rejections
		(batch_hash, object_id, lane, accepted_count, rejected_count, reasons_json, created_at)
		VALUES(?,?,?,?,?,?,?)`,
		batchHash, objectID, lane, acceptedCount, rejectedCount, string(reasonsBytes), now)
	return err
}

func kbTopicPointReason(item *kbTopicPoint) string {
	item.Topic = strings.TrimSpace(item.Topic)
	item.ID = "" // the model's ids are not kept
	item.Text, item.Why = strings.TrimSpace(item.Text), strings.TrimSpace(item.Why)
	item.When = strings.TrimSpace(item.When)
	if item.Topic == "" || strings.ContainsAny(item.Topic, "\r\n") || utf8.RuneCountInString(item.Topic) > 60 {
		return "invalid_topic"
	}
	if !slices.Contains([]string{"concept", "decision", "practice", "pitfall", "fact", "question"}, item.Kind) {
		return "invalid_kind"
	}
	if len(item.Path) > 2 {
		return "invalid_path"
	}
	for i, path := range item.Path {
		path = strings.TrimSpace(path)
		item.Path[i] = path
		if !kbShortText(path, 60) {
			return "invalid_path"
		}
	}
	if item.When != "" {
		if _, err := time.Parse(time.DateOnly, item.When); err != nil {
			return "invalid_date"
		}
	}
	if strings.ContainsAny(item.Why, "\r\n") || utf8.RuneCountInString(item.Why) > kbTopicPointTextMaxRunes {
		return "why_too_long"
	}
	if item.Text == "" {
		return "empty_text"
	}
	if strings.ContainsAny(item.Text, "\r\n") {
		return "multiline_text"
	}
	if utf8.RuneCountInString(item.Text) > kbTopicPointTextMaxRunes {
		return "text_too_long"
	}
	return ""
}

// kbSplitPointClauses splits an overlong compound point text into clauses on
// sentence/clause boundaries without breaking decimal numbers (e.g. 1.5).
func kbSplitPointClauses(text string) []string {
	rs := []rune(text)
	var clauses []string
	start := 0
	for i, r := range rs {
		isBreak := r == '；' || r == ';' || r == '。' || r == '\n'
		if !isBreak && r == '.' {
			prevDigit := i > 0 && unicode.IsDigit(rs[i-1])
			nextDigit := i+1 < len(rs) && unicode.IsDigit(rs[i+1])
			if !(prevDigit && nextDigit) && (i+1 == len(rs) || unicode.IsSpace(rs[i+1])) {
				isBreak = true
			}
		}
		if isBreak {
			seg := strings.TrimSpace(string(rs[start : i+1]))
			seg = strings.TrimRight(seg, "；;。\n")
			seg = strings.TrimSpace(seg)
			if seg != "" {
				clauses = append(clauses, seg)
			}
			start = i + 1
		}
	}
	if start < len(rs) {
		seg := strings.TrimSpace(string(rs[start:]))
		if seg != "" {
			clauses = append(clauses, seg)
		}
	}
	return clauses
}

// kbSplitOverlongPoint attempts to split a compound point whose text exceeds
// kbTopicPointTextMaxRunes into 2+ self-contained sub-points each <= maxRunes.
// Returns (nil, false) when the text cannot be cleanly split without truncation.
func kbSplitOverlongPoint(pt kbTopicPoint) ([]kbTopicPoint, bool) {
	clauses := kbSplitPointClauses(pt.Text)
	if len(clauses) < 2 {
		return nil, false
	}
	var chunks []string
	var cur strings.Builder
	curRunes := 0
	for _, cl := range clauses {
		clRunes := utf8.RuneCountInString(cl)
		if clRunes == 0 {
			continue
		}
		if clRunes > kbTopicPointTextMaxRunes {
			return nil, false
		}
		if curRunes == 0 {
			cur.WriteString(cl)
			curRunes = clRunes
			continue
		}
		if curRunes+1+clRunes <= kbTopicPointTextMaxRunes {
			cur.WriteRune('；')
			cur.WriteString(cl)
			curRunes += 1 + clRunes
			continue
		}
		chunks = append(chunks, cur.String())
		cur.Reset()
		cur.WriteString(cl)
		curRunes = clRunes
	}
	if curRunes > 0 {
		chunks = append(chunks, cur.String())
	}
	if len(chunks) < 2 || len(chunks) > 4 {
		return nil, false
	}
	out := make([]kbTopicPoint, 0, len(chunks))
	for _, ch := range chunks {
		sub := pt
		sub.Path = slices.Clone(pt.Path)
		sub.Text = ch
		if kbTopicPointReason(&sub) != "" {
			return nil, false
		}
		out = append(out, sub)
	}
	return out, true
}

func kbValidateAndExpandTopicPoints(rawPoints []kbTopicPoint) kbPointsParseReport {
	var rep kbPointsParseReport
	limit := len(rawPoints)
	if limit > kbTopicPointLimit {
		for i := kbTopicPointLimit; i < limit; i++ {
			rep.reject("over_limit")
		}
		limit = kbTopicPointLimit
	}
	for i := 0; i < limit; i++ {
		pt := rawPoints[i]
		reason := kbTopicPointReason(&pt)
		if reason == "" {
			rep.Accepted = append(rep.Accepted, pt)
			continue
		}
		if reason == "text_too_long" {
			if splitPts, ok := kbSplitOverlongPoint(pt); ok {
				rep.Accepted = append(rep.Accepted, splitPts...)
				continue
			}
		}
		rep.reject(reason)
	}
	return rep
}

func validateKBTopicPoint(item *kbTopicPoint) error {
	if reason := kbTopicPointReason(item); reason != "" {
		return kbInvalidResult{fmt.Errorf("invalid topic point: %s", reason)}
	}
	return nil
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
		if err := validateKBTopicPoint(&(*result.Points)[i]); err != nil {
			return nil, err
		}
	}
	return *result.Points, nil
}

func kbFindTopicByNormTx(tx *sql.Tx, name string) (id, canonical string, found bool, err error) {
	want := kbNormName(name)
	if want == "" {
		return "", "", false, nil
	}
	rows, err := tx.Query(`SELECT o.object_id, o.title, COALESCE(m.aliases_json,'[]')
		FROM kb_objects o
		LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='topic' AND ` + kbLiveLinkTarget + `
		ORDER BY o.updated_at DESC, o.object_id`)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	var matches []struct{ id, title string }
	for rows.Next() {
		var oid, title, aliasesJSON string
		if err := rows.Scan(&oid, &title, &aliasesJSON); err != nil {
			return "", "", false, err
		}
		if kbNormName(title) == want {
			return oid, title, true, nil
		}
		if aliasesJSON != "" && aliasesJSON != "[]" {
			var aliases []string
			if json.Unmarshal([]byte(aliasesJSON), &aliases) == nil {
				for _, a := range aliases {
					if kbNormName(a) == want {
						matches = append(matches, struct{ id, title string }{oid, title})
						break
					}
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", false, err
	}
	// Matching a visible alias must not import a hidden canonical title.
	for _, match := range matches {
		visible, err := kbTopicTitleAllowed(tx, match.id)
		if err != nil {
			return "", "", false, err
		}
		if visible {
			return match.id, match.title, true, nil
		}
	}
	return "", "", false, nil
}

func kbCountLiveTopicsTx(tx *sql.Tx) (int, error) {
	var n int
	err := tx.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='topic' AND status IN ('active','fading') AND sensitive=0`).Scan(&n)
	return n, err
}

func (in *kbIngest) applyTopics(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage, allowBackfill bool) (map[string]string, error) {
	return in.fileTopicCandidatesWithMetaTx(ctx, tx, source, raw, true, allowBackfill)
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
func (in *kbIngest) storeGeneratedWithID(ctx context.Context, tx *sql.Tx, source *kbObject, kind, existingID, title, body, evidence string, points []KBPoint) (string, error) {
	stored := ""
	if points != nil {
		raw, err := json.Marshal(points)
		if err != nil {
			return "", err
		}
		stored = string(raw)
	}
	id := existingID
	if id == "" {
		key := kbNormName(title)
		if key == "" {
			key = strings.ToLower(strings.Join(strings.Fields(title), " "))
		}
		id = "auto-" + kind + "-" + kbHash(key)
	}
	path, err := kbDerivedObjectPath(kind, id)
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
		(object_id, kind, path, title, private, last_seen_at, updated_at)
		VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO NOTHING`,
		id, kind, path, title, now, now); err != nil {
		return "", err
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT `+kbLiveLinkTarget+` AND private=1
		FROM kb_objects o WHERE object_id=?`, id).Scan(&eligible); err != nil || !eligible {
		return "", err
	}
	active, err := kbInsertGeneratedLink(ctx, tx, id, source.ID, evidence)
	if err != nil || !active {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET last_seen_at=?,updated_at=? WHERE object_id=?`, now, now, id); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO kb_generated(node_id, source_id, input_hash, body, points)
		VALUES(?,?,?,?,?) ON CONFLICT(node_id, source_id) DO UPDATE SET
		input_hash=excluded.input_hash,body=excluded.body,points=excluded.points`,
		id, source.ID, source.InputHash, body, stored); err != nil {
		return "", err
	}
	doc := searchDoc{
		DocID: "kb:generated:" + source.ID + ":" + id, Kind: searchKindKB, Title: title, Body: body, TS: now,
		RouteJSON: kbRouteJSON(&kbObject{ID: id, Kind: kind}, kbEvent{}),
	}.withHash()
	if err := upsertSearchDoc(tx, doc); err != nil {
		return "", err
	}
	return id, nil
}

// kbReplaceLaneContributionsTx replaces older-generation contributions from
// sourceID for a single derived kind (project/topic/person). Existing triggers
// clean up orphaned private auto-nodes while preserving pinned nodes, manual
// notes (kb_note_owners), tree children, excluded links, user links and merges.
func kbReplaceLaneContributionsTx(ctx context.Context, tx *sql.Tx, sourceID, currentInputHash, kind string, keptIDs []string) error {
	kept := make(map[string]bool, len(keptIDs))
	for _, id := range keptIDs {
		if id != "" {
			kept[id] = true
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT g.node_id FROM kb_generated g
		JOIN kb_objects o ON o.object_id=g.node_id
		WHERE g.source_id=? AND o.kind=? AND g.input_hash<>?`,
		sourceID, kind, currentInputHash)
	if err != nil {
		return err
	}
	var staleNodes []string
	for rows.Next() {
		var nodeID string
		if err := rows.Scan(&nodeID); err != nil {
			rows.Close()
			return err
		}
		if !kept[nodeID] {
			staleNodes = append(staleNodes, nodeID)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, nodeID := range staleNodes {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_generated WHERE node_id=? AND source_id=? AND input_hash<>?`,
			nodeID, sourceID, currentInputHash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_links
			WHERE from_id=? AND to_id=? AND relation=? AND holder=? AND state=?`,
			nodeID, sourceID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive); err != nil {
			return err
		}
	}
	// Also drop stale pipeline-active derived_from links for this kind that were
	// linked without a kb_generated row (e.g. manual projects) and are no longer
	// in the current generation's result. Excluded and user links stay intact.
	linkRows, err := tx.QueryContext(ctx, `SELECT l.from_id FROM kb_links l
		JOIN kb_objects o ON o.object_id=l.from_id
		WHERE l.to_id=? AND l.relation=? AND l.holder=? AND l.state=? AND o.kind=?
			AND NOT EXISTS (SELECT 1 FROM kb_generated g WHERE g.node_id=l.from_id AND g.source_id=l.to_id AND g.input_hash=?)`,
		sourceID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive, kind, currentInputHash)
	if err != nil {
		return err
	}
	var staleLinks []string
	for linkRows.Next() {
		var fromID string
		if err := linkRows.Scan(&fromID); err != nil {
			linkRows.Close()
			return err
		}
		if !kept[fromID] {
			staleLinks = append(staleLinks, fromID)
		}
	}
	linkRows.Close()
	if err := linkRows.Err(); err != nil {
		return err
	}
	for _, fromID := range staleLinks {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_links
			WHERE from_id=? AND to_id=? AND relation=? AND holder=? AND state=?`,
			fromID, sourceID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive); err != nil {
			return err
		}
	}
	return nil
}

func (in *kbIngest) applyGenerated(ctx context.Context, job kbJob, obj *kbObject, raw json.RawMessage) error {
	return in.applyGeneratedWith(ctx, job, obj, raw, in.engine.currentSettings().BackfillDistill)
}

func (in *kbIngest) applyGeneratedWith(ctx context.Context, job kbJob, obj *kbObject, raw json.RawMessage, allowBackfill bool) error {
	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fresh, err := kbVisibleObject(tx, obj.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return errKBGenerationIneligible
	}
	if err != nil {
		return err
	}
	if (kbRawKinds[fresh.Kind] && fresh.InputHash != job.InputHash) || fresh.Status == kbObjectTrashed || fresh.Sensitive ||
		(fresh.ExpireAt > 0 && fresh.ExpireAt <= time.Now().Unix()) {
		return errKBGenerationIneligible
	}
	if job.projectPromptHash != "" {
		_, user, _, err := in.renderTopicInputWith(tx, fresh, strings.HasPrefix(job.ID, kbTopicRepairPrefix), allowBackfill)
		if err != nil {
			return err
		}
		if job.projectPromptHash != kbHash(user) {
			return errKBCommitConflict
		}
	}
	if err := completeKBClaim(tx, job); err != nil {
		return err
	}
	var rerenderTopics map[string]string
	switch job.Lane {
	case kbLaneTopic:
		// Guard against stale/retrying legacy topic jobs whose scope was
		// already covered (e.g., by a single-pass compress across mode switches).
		// Repair jobs explicitly re-extract surviving evidence after a source is hidden.
		repair := strings.HasPrefix(job.ID, kbTopicRepairPrefix)
		covered := false
		if !repair {
			var covErr error
			covered, covErr = in.kbTopicSourceAlreadyCoveredTx(tx, fresh, allowBackfill)
			if covErr != nil {
				return covErr
			}
		}
		if !covered {
			rerenderTopics, err = in.fileTopicCandidatesWithMetaTx(ctx, tx, fresh, raw, !repair, allowBackfill)
			if err != nil {
				return fmt.Errorf("apply topic points: %w", err)
			}
		}
	case kbLaneProject:
		if err := in.applyProjects(ctx, tx, fresh, raw); err != nil {
			return fmt.Errorf("apply projects: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	in.flushTopicSummaries(rerenderTopics)
	return nil
}

// markTopicDirtyAfterWriteError ensures a failed summary.md disk write leaves
// the topic dirty so a subsequent tick rebuilds and flushes the file.
func (in *kbIngest) markTopicDirtyAfterWriteError(topicID string) {
	if in == nil || in.engine == nil || in.engine.db == nil || topicID == "" {
		return
	}
	if _, err := in.engine.db.Exec(`UPDATE kb_entity_meta SET dirty=1, updated_at=? WHERE object_id=?`,
		in.engine.clock().Unix(), topicID); err != nil {
		log.Printf("knowledge-base: mark topic dirty %s: %v", topicID, err)
	}
}

// kbTopicSourceAlreadyCoveredTx reports whether source already has all its
// facts distilled (for chat/doc, distill_mark matches output_hash; for project,
// zero eligible kb_project_log rows remain).
func (in *kbIngest) kbTopicSourceAlreadyCoveredTx(q kbRowAndMultiQuerier, source *kbObject, allowBackfill bool) (bool, error) {
	if source == nil {
		return true, nil
	}
	if source.Kind == kbKindProject {
		meta, err := loadKBEntityMeta(q, source.ID)
		if err != nil {
			return false, err
		}
		logRows, err := kbProjectLogRows(q, source.ID)
		if err != nil {
			return false, err
		}
		_, lines, _ := kbProjectDistillSlice(logRows, meta.DistillMark, allowBackfill)
		return len(lines) == 0, nil
	}
	meta, err := loadKBEntityMeta(q, source.ID)
	if err != nil {
		return false, err
	}
	return meta.DistillMark != "" && source.OutputHash != "" && meta.DistillMark == source.OutputHash, nil
}

func kbInsertGeneratedLink(ctx context.Context, tx *sql.Tx, from, to, evidence string) (bool, error) {
	excluded, err := kbLinkPairExcluded(tx, from, to)
	if err != nil || excluded {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(from_id,to_id,relation) DO UPDATE
		SET evidence=excluded.evidence,updated_at=excluded.updated_at
		WHERE kb_links.holder=excluded.holder AND kb_links.state=excluded.state`,
		from, to, kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, evidence, time.Now().Unix()); err != nil {
		return false, err
	}
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
		from, to, kbDerivedLinkRelation).Scan(&state); err != nil {
		return false, err
	}
	return state == kbLinkActive, nil
}
