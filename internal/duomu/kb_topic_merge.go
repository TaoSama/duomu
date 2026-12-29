package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// B2 two-stage topic distillation and incremental merge constants.
const (
	kbLaneTopicMerge = "topic_merge"

	kbTopicMergeBatch             = 40
	kbTopicMergeMinBatch          = 2
	kbTopicMergeSingleQuiet       = 10 * time.Minute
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

	kbTopicPointNearDupSameTopic   = 0.72
	kbTopicPointNearDupCrossTopic  = 0.80
	kbTopicPointNearDupMinRunes    = 8
	kbTopicPointNearDupMinLenRatio = 0.65
)

type kbStoredTopicPoint struct {
	ID        string           `json:"id"`
	Path      []string         `json:"path,omitempty"`
	Kind      string           `json:"kind"`
	Text      string           `json:"text"`
	Why       string           `json:"why,omitempty"`
	When      string           `json:"when,omitempty"`
	Sources   []kbMapSourceRef `json:"sources,omitempty"`
	CreatedAt int64            `json:"-"`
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
	rows, err := q.Query(`SELECT point_id, path_json, kind, text, why, when_day, sources_json, created_at
		FROM kb_topic_points WHERE topic_id=? ORDER BY created_at ASC, point_id ASC`, topicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbStoredTopicPoint
	for rows.Next() {
		var p kbStoredTopicPoint
		var pathJSON, sourcesJSON string
		if err := rows.Scan(&p.ID, &pathJSON, &p.Kind, &p.Text, &p.Why, &p.When, &sourcesJSON, &p.CreatedAt); err != nil {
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

var (
	kbPointNumRe   = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)*`)
	kbPointPhaseRe = regexp.MustCompile(`(?:[一二三四五六七八九十]+期|第[一二三四五六七八九十]+阶段|phase\s*[0-9]+|v[0-9]+(?:\.[0-9]+)*)`)
)

// kbNormPointText normalizes a topic point's body for exact and near-duplicate
// comparison by folding fullwidth characters, lowercasing, and removing
// punctuation and whitespace.
func kbNormPointText(s string) string {
	folded := kbCompatFold(s)
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, folded)
}

func kbPointNumberTokens(s string) []string {
	toks := kbPointNumRe.FindAllString(kbCompatFold(s), -1)
	sort.Strings(toks)
	return toks
}

func kbPointPhaseTokens(s string) []string {
	toks := kbPointPhaseRe.FindAllString(strings.ToLower(kbCompatFold(s)), -1)
	sort.Strings(toks)
	return toks
}

// kbPointPolaritySig captures negation and lifecycle status markers so fuzzy
// dedup never collapses opposite or distinct-status facts (e.g. "设计默认开" vs
// "实测16.3关", or "计划上线" vs "已上线").
func kbPointPolaritySig(s string) uint16 {
	low := strings.ToLower(kbCompatFold(s))
	var sig uint16
	hasAny := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(low, w) {
				return true
			}
		}
		return false
	}
	if hasAny("不", "未", "无", "禁", "关闭", "关掉", "停用", "跳过", "取消", "拒绝", "失败", "弃用", "否决", "not ", "no ", "disable", "reject", "skip", "fail") {
		sig |= 1 << 0
	}
	if hasAny("开启", "默认开", "启用", "允许", "保留", "支持", "成功", "enable", "keep", "allow") {
		sig |= 1 << 1
	}
	if hasAny("计划", "拟", "预计", "待上线", "暂定", "plan", "planned") {
		sig |= 1 << 2
	}
	if hasAny("设计如此", "预期", "设计默认", "by design", "expected") {
		sig |= 1 << 3
	}
	if hasAny("实测", "已上线", "线上已", "已生效", "已切", "shipped", "live", "observed") {
		sig |= 1 << 4
	}
	if hasAny("待确认", "未确认", "待评估", "存疑", "unconfirmed", "tbd") {
		sig |= 1 << 5
	}
	return sig
}

func kbRuneBigrams(rs []rune) map[string]struct{} {
	out := make(map[string]struct{}, max(len(rs)-1, 0))
	for i := 0; i+1 < len(rs); i++ {
		out[string(rs[i:i+2])] = struct{}{}
	}
	return out
}

// kbPointTextMatch returns (exact, sim) symmetrically comparing two topic point
// texts. Near-duplicate similarity requires identical numeric/version tokens,
// identical phase/stage markers, matching polarity/status signature, and
// symmetric length ratio + rune bigram Jaccard so distinct facts never merge.
func kbPointTextMatch(a, b string) (bool, float64) {
	na, nb := kbNormPointText(a), kbNormPointText(b)
	if na == "" || nb == "" {
		return false, 0
	}
	if na == nb {
		return true, 1.0
	}
	ra, rb := []rune(na), []rune(nb)
	if len(ra) < kbTopicPointNearDupMinRunes || len(rb) < kbTopicPointNearDupMinRunes {
		return false, 0
	}
	minLen, maxLen := min(len(ra), len(rb)), max(len(ra), len(rb))
	if float64(minLen)/float64(maxLen) < kbTopicPointNearDupMinLenRatio {
		return false, 0
	}
	if !slices.Equal(kbPointNumberTokens(a), kbPointNumberTokens(b)) {
		return false, 0
	}
	if !slices.Equal(kbPointPhaseTokens(a), kbPointPhaseTokens(b)) {
		return false, 0
	}
	if kbPointPolaritySig(a) != kbPointPolaritySig(b) {
		return false, 0
	}
	ba, bb := kbRuneBigrams(ra), kbRuneBigrams(rb)
	if len(ba) == 0 || len(bb) == 0 {
		return false, 0
	}
	inter := 0
	for k := range ba {
		if _, ok := bb[k]; ok {
			inter++
		}
	}
	union := len(ba) + len(bb) - inter
	if union <= 0 {
		return false, 0
	}
	return false, float64(inter) / float64(union)
}

func kbParseProjectDistillMark(mark string, allowBackfill bool) int {
	prev := 0
	if strings.HasPrefix(mark, "migrated:") {
		if !allowBackfill {
			_, _ = fmt.Sscanf(strings.TrimPrefix(mark, "migrated:"), "%d", &prev)
		}
		return prev
	}
	_, _ = fmt.Sscanf(mark, "%d", &prev)
	return prev
}

// kbProjectDistillSlice slices the next bounded batch of project timeline rows
// starting at distillMark and returns (start, formattedLines, nextMark) so the
// watermark never skips past truncated tail rows.
func kbProjectDistillSlice(logRows []kbProjectLogRow, distillMark string, allowBackfill bool) (int, []string, int) {
	start := kbParseProjectDistillMark(distillMark, allowBackfill)
	if start < 0 || start > len(logRows) {
		start = 0
	}
	var lines []string
	usedBytes := 0
	for _, r := range logRows[start:] {
		line := clip(formatKBProjectLogLine(r), kbTopicDistillLineMaxRunes)
		if usedBytes > 0 && usedBytes+len(line)+1 > kbTopicDistillInputMaxBytes {
			break
		}
		lines = append(lines, line)
		usedBytes += len(line) + 1
	}
	return start, lines, start + len(lines)
}

type kbLiveTopicPointRef struct {
	TopicID string
	Point   kbStoredTopicPoint
}

func kbLoadAllLiveTopicPointsTx(tx *sql.Tx) ([]kbLiveTopicPointRef, error) {
	rows, err := tx.Query(`SELECT p.topic_id, p.point_id, p.path_json, p.kind, p.text, p.why, p.when_day, p.sources_json, p.created_at
		FROM kb_topic_points p
		JOIN kb_objects o ON o.object_id=p.topic_id
		WHERE o.kind='topic' AND o.status IN ('active','fading') AND o.sensitive=0
		ORDER BY p.topic_id, p.created_at ASC, p.point_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbLiveTopicPointRef
	for rows.Next() {
		var r kbLiveTopicPointRef
		var pathJSON, sourcesJSON string
		if err := rows.Scan(&r.TopicID, &r.Point.ID, &pathJSON, &r.Point.Kind, &r.Point.Text, &r.Point.Why, &r.Point.When, &sourcesJSON, &r.Point.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &r.Point.Path)
		_ = json.Unmarshal([]byte(sourcesJSON), &r.Point.Sources)
		out = append(out, r)
	}
	return out, rows.Err()
}

func kbLoadAllLiveTopicPendingTx(tx *sql.Tx) ([]kbTopicPendingRow, error) {
	rows, err := tx.Query(`SELECT p.id, p.topic_id, p.path_json, p.kind, p.text, p.why, p.when_day, p.source_kind, p.source_id, p.source_day, p.created_at
		FROM kb_topic_pending p
		JOIN kb_objects o ON o.object_id=p.topic_id
		WHERE o.kind='topic' AND o.status IN ('active','fading') AND o.sensitive=0
		ORDER BY p.id ASC`)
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

// fileTopicCandidatesTx implements B2 Stage 1 for legacy kbLaneTopic jobs.
func (in *kbIngest) fileTopicCandidatesTx(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage, allowBackfill bool) (map[string]string, error) {
	points, err := parseKBTopicPoints(raw)
	if err != nil {
		return nil, err
	}
	return in.fileTopicPointListTx(ctx, tx, source, points, "", true, allowBackfill)
}

// fileTopicPointListTx files distilled candidate points (from either single-pass
// compress or legacy kbLaneTopic) into kb_topic_pending, deduplicating exact and
// guarded near-duplicate bodies across days and across topics before enqueueing.
// Returns any topics whose summaries were directly updated on exact/near-dup
// source attachment so the caller writes topics/<id>/summary.md after commit.
func (in *kbIngest) fileTopicPointListTx(ctx context.Context, tx *sql.Tx, source *kbObject, points []kbTopicPoint, fallbackDay string, updateSourceMeta, allowBackfill bool) (map[string]string, error) {
	now := in.engine.clock()
	nowUnix := now.Unix()
	totalTopics, err := kbCountLiveTopicsTx(tx)
	if err != nil {
		return nil, err
	}
	livePoints, err := kbLoadAllLiveTopicPointsTx(tx)
	if err != nil {
		return nil, err
	}
	livePending, err := kbLoadAllLiveTopicPendingTx(tx)
	if err != nil {
		return nil, err
	}

	newCreated := 0
	var batchTexts []string
	dirtyTopics := map[string]bool{}
	directTopics := map[string]bool{}

	for _, item := range points {
		normTopic := kbNormName(item.Topic)
		if normTopic == "" {
			continue
		}
		// Deduplicate exact or near-duplicate points within the same batch
		// regardless of topic/path phrasing.
		dupInBatch := false
		for _, prev := range batchTexts {
			if exact, sim := kbPointTextMatch(item.Text, prev); exact || sim >= kbTopicPointNearDupSameTopic {
				dupInBatch = true
				break
			}
		}
		if dupInBatch {
			continue
		}
		batchTexts = append(batchTexts, item.Text)

		topicID, _, exists, err := kbFindTopicByNormTx(tx, item.Topic)
		if err != nil {
			return nil, err
		}
		whenDay := kbDistillWhen(item.When, now)
		sourceDay := whenDay
		if sourceDay == "" {
			sourceDay = fallbackDay
		}

		// 1. Check against already-stored kb_topic_points (same topic and cross-topic).
		bestIdx := -1
		bestExact := false
		bestSim := 0.0
		bestSameTopic := false
		for i, lp := range livePoints {
			sameTopic := exists && lp.TopicID == topicID
			exact, sim := kbPointTextMatch(item.Text, lp.Point.Text)
			if !exact && sim < kbTopicPointNearDupSameTopic {
				continue
			}
			// Prefer exact match, then same-topic match, then highest similarity.
			better := bestIdx < 0 ||
				(exact && !bestExact) ||
				(exact == bestExact && sameTopic && !bestSameTopic) ||
				(exact == bestExact && sameTopic == bestSameTopic && sim > bestSim)
			if better {
				bestIdx, bestExact, bestSim, bestSameTopic = i, exact, sim, sameTopic
			}
		}
		if bestIdx >= 0 {
			matched := &livePoints[bestIdx]
			directAttach := bestExact ||
				(bestSameTopic && bestSim >= kbTopicPointNearDupSameTopic) ||
				(!bestSameTopic && bestSim >= kbTopicPointNearDupCrossTopic)
			if directAttach {
				matched.Point.Sources = kbMergeSourceRefs(matched.Point.Sources, kbMapSourceRef{
					Kind: source.Kind, ID: source.ID, Day: sourceDay,
				})
				if whenDay > matched.Point.When {
					matched.Point.When = whenDay
				}
				sourcesJSON, _ := json.Marshal(matched.Point.Sources)
				if len(matched.Point.Sources) == 0 {
					sourcesJSON = []byte("[]")
				}
				if _, err := tx.ExecContext(ctx, `UPDATE kb_topic_points
					SET when_day=?, sources_json=?, updated_at=?
					WHERE topic_id=? AND point_id=?`,
					matched.Point.When, string(sourcesJSON), nowUnix, matched.TopicID, matched.Point.ID); err != nil {
					return nil, err
				}
				if _, err := kbInsertGeneratedLink(ctx, tx, matched.TopicID, source.ID, ""); err != nil {
					return nil, err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET last_seen_at=?, updated_at=? WHERE object_id=?`,
					nowUnix, nowUnix, matched.TopicID); err != nil {
					return nil, err
				}
				directTopics[matched.TopicID] = true
				continue
			}
			// Cross-topic strong near-dup (0.72 <= sim < 0.80): route into the
			// existing topic so same-topic merge consolidates instead of splitting.
			topicID = matched.TopicID
			exists = true
		}

		// 2. Check against already-queued kb_topic_pending rows (same topic and cross-topic).
		skipPending := false
		for _, pend := range livePending {
			sameTopic := exists && pend.TopicID == topicID
			exact, sim := kbPointTextMatch(item.Text, pend.Text)
			if !exact && ((sameTopic && sim < kbTopicPointNearDupSameTopic) || (!sameTopic && sim < kbTopicPointNearDupCrossTopic)) {
				continue
			}
			if pend.SourceID == source.ID {
				skipPending = true
				break
			}
			// Route matching pending candidate from another source into the same topic
			// so topic_merge collapses them into one point preserving both sources.
			topicID = pend.TopicID
			exists = true
			break
		}
		if skipPending {
			continue
		}

		if !exists {
			if newCreated >= kbTopicMaxNewPerDistill || totalTopics >= kbTopicMaxTotal {
				continue
			}
			topicID = "auto-topic-" + kbHash(normTopic)
			path, err := kbDerivedObjectPath(kbKindTopic, topicID)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
				(object_id, kind, path, title, private, last_seen_at, updated_at)
				VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO NOTHING`,
				topicID, kbKindTopic, path, item.Topic, nowUnix, nowUnix); err != nil {
				return nil, err
			}
			newCreated++
			totalTopics++
		}
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT status<>'trashed' AND sensitive=0 FROM kb_objects WHERE object_id=?`, topicID).
			Scan(&eligible); err != nil || !eligible {
			if err != nil {
				return nil, err
			}
			continue
		}
		pathJSON, _ := json.Marshal(item.Path)
		if len(item.Path) == 0 {
			pathJSON = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_topic_pending
			(topic_id, path_json, kind, text, why, when_day, source_kind, source_id, source_day, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			topicID, string(pathJSON), item.Kind, item.Text, item.Why, whenDay,
			source.Kind, source.ID, sourceDay, nowUnix); err != nil {
			return nil, err
		}
		livePending = append(livePending, kbTopicPendingRow{
			TopicID: topicID, Path: item.Path, Kind: item.Kind, Text: item.Text, Why: item.Why,
			When: whenDay, SourceKind: source.Kind, SourceID: source.ID, SourceDay: sourceDay, CreatedAt: nowUnix,
		})
		dirtyTopics[topicID] = true
	}

	for topicID := range dirtyTopics {
		// Trim pending queue to the newest kbTopicPendingCap rows.
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_pending
			WHERE topic_id=? AND id NOT IN (
				SELECT id FROM kb_topic_pending WHERE topic_id=? ORDER BY id DESC LIMIT ?
			)`, topicID, topicID, kbTopicPendingCap); err != nil {
			return nil, err
		}
		meta, err := loadKBEntityMeta(tx, topicID)
		if err != nil {
			return nil, err
		}
		meta.Dirty = true
		meta.UpdatedAt = nowUnix
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, err
		}
	}

	rerender := map[string]string{}
	for topicID := range directTopics {
		topicObj, err := scanKBObject(tx.QueryRowContext(ctx, `SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topicID))
		if err != nil {
			return nil, err
		}
		meta, err := loadKBEntityMeta(tx, topicID)
		if err != nil {
			return nil, err
		}
		pts, err := loadKBTopicPoints(tx, topicID)
		if err != nil {
			return nil, err
		}
		rendered, err := saveKBTopicPointsTx(ctx, tx, topicObj, pts, meta.Note, nowUnix)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, last_seen_at=?, updated_at=? WHERE object_id=?`,
			kbHash(rendered), nowUnix, nowUnix, topicID); err != nil {
			return nil, err
		}
		rerender[topicID] = rendered
	}

	if updateSourceMeta {
		// Record source distill mark so legacy chat/project distill respects cooldown/growth
		// without skipping truncated project log tail rows.
		srcMeta, err := loadKBEntityMeta(tx, source.ID)
		if err != nil {
			return nil, err
		}
		if source.Kind == kbKindProject {
			logRows, err := kbProjectLogRows(tx, source.ID)
			if err != nil {
				return nil, err
			}
			_, _, nextMark := kbProjectDistillSlice(logRows, srcMeta.DistillMark, allowBackfill)
			srcMeta.DistillMark = fmt.Sprint(nextMark)
		} else {
			srcMeta.DistillMark = source.OutputHash
		}
		srcMeta.DistillAt = nowUnix
		srcMeta.UpdatedAt = nowUnix
		if err := saveKBEntityMetaTx(tx, srcMeta); err != nil {
			return nil, err
		}
	}
	return rerender, nil
}

// promoteSingleTopicCandidate directly commits a sole pending candidate into an
// empty topic without invoking the merge model, eliminating redundant LLM calls
// on 1-point topics while keeping disk summary, FTS, and links consistent.
func (in *kbIngest) promoteSingleTopicCandidate(topicID string, cand kbTopicPendingRow) error {
	ctx := context.Background()
	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fresh, err := scanKBObject(tx.QueryRowContext(ctx, `SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topicID))
	if err != nil {
		return err
	}
	if fresh.Status == kbObjectTrashed || fresh.Sensitive {
		return nil
	}
	pts, err := loadKBTopicPoints(tx, topicID)
	if err != nil {
		return err
	}
	batch, err := loadKBTopicPending(tx, topicID, 2)
	if err != nil {
		return err
	}
	if len(pts) != 0 || len(batch) != 1 || batch[0].RowID != cand.RowID {
		return nil
	}
	p, ok := kbValidTopicPoint(kbStoredTopicPoint{
		Path: cand.Path, Kind: cand.Kind, Text: cand.Text, Why: cand.Why, When: cand.When,
	})
	meta, err := loadKBEntityMeta(tx, topicID)
	if err != nil {
		return err
	}
	now := in.engine.clock().Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_pending WHERE id=?`, cand.RowID); err != nil {
		return err
	}
	var nextPoints []kbStoredTopicPoint
	if ok {
		if meta.NextPointSeq < 1 {
			meta.NextPointSeq = 1
		}
		p.ID = fmt.Sprintf("p%d", meta.NextPointSeq)
		meta.NextPointSeq++
		p.CreatedAt = now
		p.Sources = kbMergeSourceRefs(nil, kbMapSourceRef{Kind: cand.SourceKind, ID: cand.SourceID, Day: cand.SourceDay})
		nextPoints = []kbStoredTopicPoint{p}
	}
	meta.Dirty = false
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return err
	}
	rendered, err := saveKBTopicPointsTx(ctx, tx, fresh, nextPoints, meta.Note, now)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, last_seen_at=?, updated_at=? WHERE object_id=?`,
		kbHash(rendered), now, now, topicID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := in.engine.store.writeText(kbTopicSummaryPath(topicID), rendered); err != nil {
		log.Printf("knowledge-base: write topic summary %s: %v", topicID, err)
	}
	return nil
}

// scheduleTopicMerges enqueues kbLaneTopicMerge for up to kbTopicMergePerTick
// dirty topics with pending candidates, oldest-updated first. An empty topic
// with a single candidate is promoted directly without a model call; an
// existing topic with a single candidate waits kbTopicMergeSingleQuiet so
// bursts coalesce into one merge. Any existing job (including failed/done)
// with the exact same fingerprint blocks re-enqueue.
func (in *kbIngest) scheduleTopicMerges() error {
	now := in.engine.clock().Unix()
	singleQuietCutoff := now - int64(kbTopicMergeSingleQuiet.Seconds())
	ids, err := kbStringColumn(in.engine.db.Query(`SELECT o.object_id FROM kb_objects o
		JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='topic' AND o.status IN ('active','fading') AND o.sensitive=0
			AND m.dirty=1
			AND EXISTS (SELECT 1 FROM kb_topic_pending p WHERE p.topic_id=o.object_id)
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.lane=? AND j.status IN ('pending','running'))
		ORDER BY o.updated_at ASC, o.object_id
		LIMIT 20`, kbLaneTopicMerge))
	if err != nil {
		return err
	}
	scheduled := 0
	for _, id := range ids {
		if scheduled >= kbTopicMergePerTick {
			break
		}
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
		if len(pts) == 0 && len(batch) == 1 {
			if err := in.promoteSingleTopicCandidate(id, batch[0]); err != nil {
				return err
			}
			continue
		}
		if len(batch) < kbTopicMergeMinBatch && batch[0].CreatedAt > singleQuietCutoff {
			continue
		}
		fp := kbTopicFingerprint(pts, batch)
		var already int
		if err := in.engine.db.QueryRow(`SELECT count(*) FROM kb_jobs
			WHERE object_id=? AND lane=? AND input_hash=?`, id, kbLaneTopicMerge, fp).Scan(&already); err != nil {
			return err
		}
		if already > 0 {
			continue
		}
		if err := in.enqueueJob(kbLaneTopicMerge, id, fp); err != nil {
			return err
		}
		scheduled++
	}
	return nil
}

// scheduleProjectTopicDistill enqueues kbLaneTopic for active projects whose
// timeline has grown by >= kbTopicProjectDistillMinLines or been quiet for
// kbTopicProjectDistillQuiet since the last distill. Migrated baseline rows
// marked "migrated:<N>" do not trigger model calls until new log lines arrive
// or the user explicitly enables BackfillDistill.
func (in *kbIngest) scheduleProjectTopicDistill() error {
	now := in.engine.clock().Unix()
	quietCutoff := now - int64(kbTopicProjectDistillQuiet.Seconds())
	allowBackfill := in.engine.currentSettings().BackfillDistill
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
		LIMIT 50`, kbLaneTopic)
	if err != nil {
		return err
	}
	type candidate struct {
		id       string
		prevMark int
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
		prev := kbParseProjectDistillMark(mark, allowBackfill)
		delta := logCnt - prev
		if delta <= 0 {
			continue
		}
		if distillAt == 0 || delta >= kbTopicProjectDistillMinLines || lastLogAt <= quietCutoff || (allowBackfill && strings.HasPrefix(mark, "migrated:")) {
			due = append(due, candidate{id: id, prevMark: prev, logCount: logCnt})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	scheduled := 0
	for _, c := range due {
		if scheduled >= kbTopicMergePerTick {
			break
		}
		inputHash := fmt.Sprintf("log:%d:%d", c.prevMark, c.logCount)
		var already int
		if err := in.engine.db.QueryRow(`SELECT count(*) FROM kb_jobs
			WHERE object_id=? AND lane=? AND input_hash=?`, c.id, kbLaneTopic, inputHash).Scan(&already); err != nil {
			return err
		}
		if already > 0 {
			continue
		}
		if err := in.enqueueJob(kbLaneTopic, c.id, inputHash); err != nil {
			return err
		}
		scheduled++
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
	if !kbShortText(p.Text, kbTopicPointTextMaxRunes) || utf8.RuneCountInString(p.Why) > kbTopicPointTextMaxRunes {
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
	at := func(id string) int {
		return slices.IndexFunc(out, func(p kbStoredTopicPoint) bool { return p.ID == id })
	}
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
	addedCands := map[string]bool{}
	for _, op := range ops {
		switch op.Op {
		case "add":
			var freshIDs []string
			for _, id := range op.From {
				if !addedCands[id] {
					freshIDs = append(freshIDs, id)
				}
			}
			cs := fromCands(freshIDs)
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
			for _, id := range freshIDs {
				if _, ok := candsByID[id]; ok {
					addedCands[id] = true
				}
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
			cleaned.ID, cleaned.Sources, cleaned.When, cleaned.CreatedAt = out[i].ID, out[i].Sources, out[i].When, out[i].CreatedAt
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
		pointOrderKey := func(p kbStoredTopicPoint) string {
			if p.When != "" {
				return "0:" + p.When
			}
			// Keep dateless evergreen facts after dated points when trimming.
			return "1:" + p.ID
		}
		sort.SliceStable(oldest, func(i, j int) bool { return pointOrderKey(oldest[i]) < pointOrderKey(oldest[j]) })
		gone := map[string]bool{}
		for _, p := range oldest[:over] {
			gone[p.ID] = true
		}
		out = slices.DeleteFunc(out, func(p kbStoredTopicPoint) bool { return gone[p.ID] })
	}
	return out, nextSeq
}

// kbVisibleTopicPoints filters points whose sources are all inactive, expired,
// sensitive or explicitly excluded on kb_links, so excluded/trashed content
// cannot surface in rendered summaries or FTS search.
func kbVisibleTopicPoints(q kbQuerier, topicID string, points []kbStoredTopicPoint, now int64) ([]kbStoredTopicPoint, error) {
	if len(points) == 0 {
		return nil, nil
	}
	live := map[string]bool{}
	srcRows, err := q.Query(`SELECT object_id FROM kb_objects
		WHERE status IN (?,?) AND sensitive=0 AND (expire_at=0 OR expire_at>?)`,
		kbObjectActive, kbObjectFading, now)
	if err != nil {
		return nil, err
	}
	for srcRows.Next() {
		var id string
		if err := srcRows.Scan(&id); err != nil {
			srcRows.Close()
			return nil, err
		}
		live[id] = true
	}
	srcRows.Close()
	if err := srcRows.Err(); err != nil {
		return nil, err
	}
	excluded := map[string]bool{}
	exRows, err := q.Query(`SELECT to_id FROM kb_links WHERE from_id=? AND relation=? AND state=?`,
		topicID, kbDerivedLinkRelation, kbLinkExcluded)
	if err != nil {
		return nil, err
	}
	for exRows.Next() {
		var id string
		if err := exRows.Scan(&id); err != nil {
			exRows.Close()
			return nil, err
		}
		excluded[id] = true
	}
	exRows.Close()
	if err := exRows.Err(); err != nil {
		return nil, err
	}
	out := make([]kbStoredTopicPoint, 0, len(points))
	for _, p := range points {
		if len(p.Sources) == 0 {
			out = append(out, p)
			continue
		}
		hasVisible := false
		for _, s := range p.Sources {
			if live[s.ID] && !excluded[s.ID] {
				hasVisible = true
				break
			}
		}
		if hasVisible {
			out = append(out, p)
		}
	}
	return out, nil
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
		createdAt := p.CreatedAt
		if createdAt <= 0 {
			createdAt = now
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_topic_points
			(topic_id, point_id, path_json, kind, text, why, when_day, sources_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			topic.ID, p.ID, string(pathJSON), p.Kind, p.Text, p.Why, p.When, string(sourcesJSON), createdAt, now); err != nil {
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
		if _, err := kbInsertGeneratedLink(ctx, tx, topic.ID, srcID, ""); err != nil {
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
	visiblePoints, err := kbVisibleTopicPoints(tx, topic.ID, points, now)
	if err != nil {
		return "", err
	}
	rendered, err := renderKBTopicPointsSummary(topic.Title, note, visiblePoints)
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
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := in.engine.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
		log.Printf("knowledge-base: write topic summary %s: %v", topic.ID, err)
	}
	return nil
}

// kbForgetSourceDerivedTx removes a forgotten/expired source's contributions
// from point-level topic storage (kb_topic_points, kb_topic_pending) and
// project timelines (kb_project_log), pruning auto-nodes that lose all support
// and returning pruned objects so the caller removes their files on disk.
func kbForgetSourceDerivedTx(tx *sql.Tx, removedSourceIDs []string, now int64) (rerenderTopics map[string]string, rerenderProjects []string, prunedObjs []*kbObject, err error) {
	rerenderTopics = map[string]string{}
	if len(removedSourceIDs) == 0 {
		return rerenderTopics, nil, nil, nil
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
			return nil, nil, nil, err
		}
	}

	// 2. Strip forgotten sources from kb_topic_points; delete points whose
	// sources become empty.
	ptRows, err := tx.Query(`SELECT topic_id, point_id, path_json, kind, text, why, when_day, sources_json FROM kb_topic_points`)
	if err != nil {
		return nil, nil, nil, err
	}
	byTopic := map[string][]kbStoredTopicPoint{}
	touchedTopics := map[string]bool{}
	for ptRows.Next() {
		var topicID string
		var p kbStoredTopicPoint
		var pathJSON, sourcesJSON string
		if err := ptRows.Scan(&topicID, &p.ID, &pathJSON, &p.Kind, &p.Text, &p.Why, &p.When, &sourcesJSON); err != nil {
			ptRows.Close()
			return nil, nil, nil, err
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
		return nil, nil, nil, err
	}
	for topicID := range touchedTopics {
		topicObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topicID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		surviving := byTopic[topicID]
		if len(surviving) == 0 {
			if _, err := tx.Exec(`DELETE FROM kb_topic_points WHERE topic_id=?`, topicID); err != nil {
				return nil, nil, nil, err
			}
			var genCnt int
			if err := tx.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, topicID).Scan(&genCnt); err != nil {
				return nil, nil, nil, err
			}
			canPrune, err := kbCanAutoPruneNode(tx, topicObj)
			if err != nil {
				return nil, nil, nil, err
			}
			if genCnt == 0 && canPrune {
				if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\')`, kbSuffixPattern(topicID)); err != nil {
					return nil, nil, nil, err
				}
				if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\'`, kbSuffixPattern(topicID)); err != nil {
					return nil, nil, nil, err
				}
				if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, topicID); err != nil {
					return nil, nil, nil, err
				}
				prunedObjs = append(prunedObjs, topicObj)
				continue
			}
		}
		meta, err := loadKBEntityMeta(tx, topicID)
		if err != nil {
			return nil, nil, nil, err
		}
		rendered, err := saveKBTopicPointsTx(context.Background(), tx, topicObj, surviving, meta.Note, now)
		if err != nil {
			return nil, nil, nil, err
		}
		rerenderTopics[topicID] = rendered
	}

	// 3. Remove forgotten source lines from kb_project_log.
	affectedProj := map[string]bool{}
	for srcID := range removed {
		pRows, err := tx.Query(`SELECT DISTINCT project_id FROM kb_project_log WHERE source_id=?`, srcID)
		if err != nil {
			return nil, nil, nil, err
		}
		for pRows.Next() {
			var pid string
			if err := pRows.Scan(&pid); err != nil {
				pRows.Close()
				return nil, nil, nil, err
			}
			affectedProj[pid] = true
		}
		pRows.Close()
		if err := pRows.Err(); err != nil {
			return nil, nil, nil, err
		}
		if _, err := tx.Exec(`DELETE FROM kb_project_log WHERE source_id=?`, srcID); err != nil {
			return nil, nil, nil, err
		}
	}
	var prunedProjIDs []string
	for pid := range affectedProj {
		projObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, pid))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		var genCnt, linkCnt int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, pid).Scan(&genCnt); err != nil {
			return nil, nil, nil, err
		}
		if err := tx.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id=? AND relation=? AND state=?`, pid, kbDerivedLinkRelation, kbLinkActive).Scan(&linkCnt); err != nil {
			return nil, nil, nil, err
		}
		canPrune, err := kbCanAutoPruneNode(tx, projObj)
		if err != nil {
			return nil, nil, nil, err
		}
		if genCnt == 0 && linkCnt == 0 && canPrune {
			if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\')`, kbSuffixPattern(pid)); err != nil {
				return nil, nil, nil, err
			}
			if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\'`, kbSuffixPattern(pid)); err != nil {
				return nil, nil, nil, err
			}
			if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, pid); err != nil {
				return nil, nil, nil, err
			}
			prunedObjs = append(prunedObjs, projObj)
			prunedProjIDs = append(prunedProjIDs, pid)
			continue
		}
		meta, err := loadKBEntityMeta(tx, pid)
		if err != nil {
			return nil, nil, nil, err
		}
		meta.Dirty = true
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, nil, nil, err
		}
		rerenderProjects = append(rerenderProjects, pid)
	}
	// Clean up dedupe verdicts referencing any removed or pruned project ID so
	// forgotten project titles/reasons do not linger in kb_dedupe_verdicts.
	for _, id := range append(removedSourceIDs, prunedProjIDs...) {
		if id == "" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM kb_dedupe_verdicts WHERE pair_key LIKE ? OR pair_key LIKE ?`,
			id+"|%", "%|"+id); err != nil {
			return nil, nil, nil, err
		}
	}
	return rerenderTopics, rerenderProjects, prunedObjs, nil
}

func (e *kbEngine) finalizeForgetDerivedFiles(rerenderTopics map[string]string, rerenderProjects []string, prunedObjs []*kbObject) []string {
	var fileErrs []string
	for _, obj := range prunedObjs {
		if _, err := e.store.removeObjectProducts(obj); err != nil {
			fileErrs = append(fileErrs, obj.ID+": "+err.Error())
		}
	}
	for topicID, rendered := range rerenderTopics {
		if err := e.store.writeText(kbTopicSummaryPath(topicID), rendered); err != nil {
			log.Printf("knowledge-base: rerender topic summary %s: %v", topicID, err)
			fileErrs = append(fileErrs, topicID+": "+err.Error())
		}
	}
	for _, pid := range rerenderProjects {
		if err := e.ingest.materializeProjectLog(pid); err != nil {
			log.Printf("knowledge-base: rerender project log %s: %v", pid, err)
			fileErrs = append(fileErrs, pid+": "+err.Error())
		}
	}
	return fileErrs
}
