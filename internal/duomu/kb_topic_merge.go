package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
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
	projected bool             // read-only view of a separately preserved mixed-source point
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
			if ref.hasEvidence() && (!out[idx].hasEvidence() || ref.Day >= out[idx].Day) {
				out[idx].Evidence = ref.Evidence
			}
			if ref.Day > out[idx].Day {
				out[idx].Day = ref.Day
			}
			if out[idx].Kind == "" {
				out[idx].Kind = ref.Kind
			}
			// The wording now rests on both extractions.
			out[idx].Since, out[idx].Until = min(out[idx].Since, ref.Since), max(out[idx].Until, ref.Until)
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

// kbDecodeSourceRefs reads a point's sources. Rows written before sources were
// dated are at most as young as the row, whose own date moves on every save.
func kbDecodeSourceRefs(raw string, createdAt int64) ([]kbMapSourceRef, error) {
	var refs []kbMapSourceRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil, err
	}
	for i := range refs {
		if refs[i].Until == 0 {
			refs[i].Until = createdAt
		}
	}
	return refs, nil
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
		if p.Sources, err = kbDecodeSourceRefs(sourcesJSON, p.CreatedAt); err != nil {
			return nil, err
		}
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
	points = slices.Clone(points)
	for i := range points {
		points[i].Sources = slices.Clone(points[i].Sources)
		for j := range points[i].Sources {
			points[i].Sources[j].Since, points[i].Sources[j].Until = 0, 0
		}
	}
	b1, _ := json.Marshal(points)
	b2, _ := json.Marshal(batch)
	return kbHash(string(b1), string(b2))
}

var (
	kbPointNumRe   = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)*`)
	kbPointPhaseRe = regexp.MustCompile(`(?:[一二三四五六七八九十]+期|第[一二三四五六七八九十]+阶段|phase\s*[0-9]+|v[0-9]+(?:\.[0-9]+)*)`)
	kbPointOpRepl  = strings.NewReplacer(
		">=", "≥", "<=", "≤", "!=", "≠", "<>", "≠", "->", "→", "=>", "→", "<-", "←",
	)
)

func kbIsPointSemanticOp(r rune) bool {
	switch r {
	case '≥', '≤', '>', '<', '=', '≠', '→', '←', '+', '-', '%', '~', '≈', '/', '×':
		return true
	}
	return false
}

// kbNormPointText normalizes a topic point's body for exact and near-duplicate
// comparison by folding fullwidth characters and lowercasing while PRESERVING
// comparison/direction/range/unit symbols (≥/≤/>/</=/≠/→/+/-/%/~), decimal
// points between digits (so 1.5 != 15), and entities.
func kbNormPointText(s string) string {
	folded := kbPointOpRepl.Replace(kbCompatFold(s))
	rs := []rune(folded)
	var b strings.Builder
	b.Grow(len(folded))
	for i, r := range rs {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(unicode.ToLower(r))
		case kbIsPointSemanticOp(r):
			b.WriteRune(r)
		case r == '.':
			// Preserve decimal/version dots between digits (e.g. 1.5, 16.3.1).
			if i > 0 && i+1 < len(rs) && unicode.IsDigit(rs[i-1]) && unicode.IsDigit(rs[i+1]) {
				b.WriteRune('.')
			}
		}
	}
	return b.String()
}

func kbPointNumberTokens(s string) []string {
	toks := kbPointNumRe.FindAllString(kbCompatFold(s), -1)
	sort.Strings(toks)
	return toks
}

func kbPointOpTokens(s string) []string {
	folded := kbPointOpRepl.Replace(kbCompatFold(s))
	var toks []string
	for _, r := range folded {
		if kbIsPointSemanticOp(r) {
			toks = append(toks, string(r))
		}
	}
	sort.Strings(toks)
	return toks
}

// kbPointWhyEquivalent reports whether candWhy adds no new or conflicting
// reason/owner/scope relative to existWhy. Only strictly equivalent facts with
// no new/conflicting why may direct-attach without topic_merge.
func kbPointWhyEquivalent(candWhy, existWhy string) bool {
	nc, ne := kbNormPointText(candWhy), kbNormPointText(existWhy)
	if nc == ne {
		return true
	}
	// If candidate adds no reason at all while existing visible point already
	// carries one, attaching the source is safe; if candidate carries a new or
	// differing reason, route through topic_merge instead of silently dropping.
	return nc == "" && ne != ""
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
	if !slices.Equal(kbPointOpTokens(a), kbPointOpTokens(b)) {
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

// kbProjectDistillSlicePositions slices the next bounded batch of undistilled
// project timeline rows (distilled=0, or also distilled=2 when allowBackfill is
// true), using physical Position offsets when populated so hidden rows never
// shift the watermark.
func kbProjectDistillSlicePositions(logRows []kbProjectLogRow, distillMark string, allowBackfill bool) (fromPos, toPos int, lines []string, logIDs []int64) {
	skipPos := 0
	if strings.HasPrefix(distillMark, "migrated:") {
		if !allowBackfill {
			skipPos = kbParseProjectDistillMark(distillMark, false)
		}
	} else {
		skipPos = kbParseProjectDistillMark(distillMark, false)
	}
	usedBytes := 0
	for i, r := range logRows {
		pos := r.Position
		if pos <= 0 {
			pos = i + 1
		}
		if pos <= skipPos {
			continue
		}
		if r.Distilled == kbProjectLogDistilledDone {
			continue
		}
		if r.Distilled == kbProjectLogDistilledMigrated && !allowBackfill {
			continue
		}
		line := clip(formatKBProjectLogLine(r), kbTopicDistillLineMaxRunes)
		if usedBytes > 0 && usedBytes+len(line)+1 > kbTopicDistillInputMaxBytes {
			break
		}
		if fromPos == 0 {
			fromPos = pos
		}
		toPos = pos
		lines = append(lines, line)
		logIDs = append(logIDs, r.LogID)
		usedBytes += len(line) + 1
	}
	return fromPos, toPos, lines, logIDs
}

// kbProjectDistillSlice slices the next bounded batch of undistilled project
// timeline rows and returns (startDisplayIdx, formattedLines, logIDs).
func kbProjectDistillSlice(logRows []kbProjectLogRow, distillMark string, allowBackfill bool) (int, []string, []int64) {
	fromPos, _, lines, logIDs := kbProjectDistillSlicePositions(logRows, distillMark, allowBackfill)
	if len(lines) == 0 {
		return len(logRows), nil, nil
	}
	return max(fromPos-1, 0), lines, logIDs
}

type kbLiveTopicPointRef struct {
	TopicID string
	Point   kbStoredTopicPoint
}

// kbLoadAllLiveTopicPointsTx loads only fully visible, non-mixed points across
// live topics using kbLoadSourceAccess so hidden, expired, excluded, or
// mixed-source points can never be matched or revived by new sources.
func kbLoadAllLiveTopicPointsTx(tx *sql.Tx, incomingSourceID string, now int64) ([]kbLiveTopicPointRef, *kbSourceAccess, error) {
	rows, err := tx.Query(`SELECT p.topic_id, p.point_id, p.path_json, p.kind, p.text, p.why, p.when_day, p.sources_json, p.created_at
		FROM kb_topic_points p
		JOIN kb_objects o ON o.object_id=p.topic_id
		WHERE o.kind='topic' AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?)
		ORDER BY p.topic_id, p.created_at ASC, p.point_id ASC`, now)
	if err != nil {
		return nil, nil, err
	}
	var all []kbLiveTopicPointRef
	topicSet := map[string]bool{}
	refSet := map[string]bool{}
	if incomingSourceID != "" {
		refSet[incomingSourceID] = true
	}
	for rows.Next() {
		var r kbLiveTopicPointRef
		var pathJSON, sourcesJSON string
		if err := rows.Scan(&r.TopicID, &r.Point.ID, &pathJSON, &r.Point.Kind, &r.Point.Text, &r.Point.Why, &r.Point.When, &sourcesJSON, &r.Point.CreatedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &r.Point.Path)
		if r.Point.Sources, err = kbDecodeSourceRefs(sourcesJSON, r.Point.CreatedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		topicSet[r.TopicID] = true
		for _, s := range r.Point.Sources {
			if s.ID != "" {
				refSet[s.ID] = true
			}
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	topicIDs := slices.Collect(maps.Keys(topicSet))
	access, err := kbLoadSourceAccess(tx, topicIDs, refSet, now)
	if err != nil {
		return nil, nil, err
	}
	out := make([]kbLiveTopicPointRef, 0, len(all))
	for _, r := range all {
		if !kbPointSourcesAllVisible(r.Point.Sources, access.refs(r.TopicID)) {
			continue
		}
		out = append(out, r)
	}
	return out, access, nil
}

func kbLoadAllLiveTopicPendingTx(tx *sql.Tx, incomingSourceID string, now int64) ([]kbTopicPendingRow, *kbSourceAccess, error) {
	rows, err := tx.Query(`SELECT p.id, p.topic_id, p.path_json, p.kind, p.text, p.why, p.when_day, p.source_kind, p.source_id, p.source_day, p.created_at
		FROM kb_topic_pending p
		JOIN kb_objects o ON o.object_id=p.topic_id
		WHERE o.kind='topic' AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?)
		ORDER BY p.id ASC`, now)
	if err != nil {
		return nil, nil, err
	}
	var all []kbTopicPendingRow
	topicSet := map[string]bool{}
	refSet := map[string]bool{}
	if incomingSourceID != "" {
		refSet[incomingSourceID] = true
	}
	for rows.Next() {
		var r kbTopicPendingRow
		var pathJSON string
		if err := rows.Scan(&r.RowID, &r.TopicID, &pathJSON, &r.Kind, &r.Text, &r.Why, &r.When,
			&r.SourceKind, &r.SourceID, &r.SourceDay, &r.CreatedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &r.Path)
		topicSet[r.TopicID] = true
		if r.SourceID != "" {
			refSet[r.SourceID] = true
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	topicIDs := slices.Collect(maps.Keys(topicSet))
	access, err := kbLoadSourceAccess(tx, topicIDs, refSet, now)
	if err != nil {
		return nil, nil, err
	}
	out := make([]kbTopicPendingRow, 0, len(all))
	for _, r := range all {
		if !access.allows(r.TopicID, r.SourceID, r.CreatedAt, r.CreatedAt) {
			continue
		}
		out = append(out, r)
	}
	return out, access, nil
}

// fileTopicCandidatesTx implements B2 Stage 1 for legacy kbLaneTopic jobs.
func (in *kbIngest) fileTopicCandidatesTx(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage) error {
	_, err := in.fileTopicCandidatesWithMetaTx(ctx, tx, source, raw, true, false)
	return err
}

func (in *kbIngest) fileTopicCandidatesWithMetaTx(ctx context.Context, tx *sql.Tx, source *kbObject, raw json.RawMessage, updateSourceMeta, allowBackfill bool) (map[string]string, error) {
	points, err := parseKBTopicPoints(raw)
	if err != nil {
		return nil, err
	}
	return in.fileTopicPointListTx(ctx, tx, source, points, "", updateSourceMeta, allowBackfill)
}

// fileTopicPointListTx files distilled candidate points (from either single-pass
// compress or legacy kbLaneTopic) into kb_topic_pending, direct-attaching ONLY
// strictly equivalent visible points with compatible why across days/topics and
// routing near-duplicates or differing-why items to topic_merge.
func (in *kbIngest) fileTopicPointListTx(ctx context.Context, tx *sql.Tx, source *kbObject, points []kbTopicPoint, fallbackDay string, updateSourceMeta, allowBackfill bool) (map[string]string, error) {
	now := in.engine.clock()
	nowUnix := now.Unix()
	totalTopics, err := kbCountLiveTopicsTx(tx)
	if err != nil {
		return nil, err
	}
	livePoints, ptsAccess, err := kbLoadAllLiveTopicPointsTx(tx, source.ID, nowUnix)
	if err != nil {
		return nil, err
	}
	livePending, pendAccess, err := kbLoadAllLiveTopicPendingTx(tx, source.ID, nowUnix)
	if err != nil {
		return nil, err
	}

	newCreated := 0
	type batchEntry struct{ text, why string }
	var batchEntries []batchEntry
	dirtyTopics := map[string]bool{}
	directTopics := map[string]bool{}

	for _, item := range points {
		normTopic := kbNormName(item.Topic)
		if normTopic == "" {
			continue
		}
		// Deduplicate strictly equivalent points within the same batch only
		// when text AND why carry no distinct/additional information.
		dupInBatch := false
		for _, prev := range batchEntries {
			if exact, _ := kbPointTextMatch(item.Text, prev.text); exact && kbPointWhyEquivalent(item.Why, prev.why) {
				dupInBatch = true
				break
			}
		}
		if dupInBatch {
			continue
		}
		batchEntries = append(batchEntries, batchEntry{text: item.Text, why: item.Why})

		topicID, _, exists, err := kbFindTopicByNormTx(tx, item.Topic)
		if err != nil {
			return nil, err
		}
		whenDay := kbDistillWhen(item.When, now)
		sourceDay := whenDay
		if sourceDay == "" {
			sourceDay = fallbackDay
		}

		// 1. Check against already-stored VISIBLE kb_topic_points (same topic and cross-topic).
		bestIdx := -1
		bestExact := false
		bestWhyEq := false
		bestSim := 0.0
		bestSameTopic := false
		for i, lp := range livePoints {
			if !ptsAccess.allows(lp.TopicID, source.ID, nowUnix, nowUnix) {
				continue
			}
			sameTopic := exists && lp.TopicID == topicID
			exact, sim := kbPointTextMatch(item.Text, lp.Point.Text)
			if !exact && sim < kbTopicPointNearDupSameTopic {
				continue
			}
			whyEq := exact && kbPointWhyEquivalent(item.Why, lp.Point.Why)
			better := bestIdx < 0 ||
				(whyEq && !bestWhyEq) ||
				(whyEq == bestWhyEq && exact && !bestExact) ||
				(whyEq == bestWhyEq && exact == bestExact && sameTopic && !bestSameTopic) ||
				(whyEq == bestWhyEq && exact == bestExact && sameTopic == bestSameTopic && sim > bestSim)
			if better {
				bestIdx, bestExact, bestWhyEq, bestSim, bestSameTopic = i, exact, whyEq, sim, sameTopic
			}
		}
		if bestIdx >= 0 {
			matched := &livePoints[bestIdx]
			// Direct-attach ONLY on strict text equivalence AND compatible why.
			// Near-duplicates or differing reasons/owners/scopes route to
			// topic_merge on the matched topic so model judgment preserves facts.
			if bestExact && bestWhyEq {
				if len(matched.Point.Sources) == 1 && !matched.Point.Sources[0].hasEvidence() {
					matched.Point.Sources = slices.Clone(matched.Point.Sources)
					matched.Point.Sources[0].Evidence = &KBPoint{
						Kind: matched.Point.Kind, Path: matched.Point.Path,
						Text: matched.Point.Text, Why: matched.Point.Why, When: matched.Point.When,
					}
				}
				matched.Point.Sources = kbMergeSourceRefs(matched.Point.Sources, kbMapSourceRef{
					Kind: source.Kind, ID: source.ID, Day: sourceDay, Since: nowUnix, Until: nowUnix,
					Evidence: &KBPoint{Kind: item.Kind, Path: item.Path, Text: item.Text, Why: item.Why, When: whenDay},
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
			// Route matching near-dup or differing-why point into the matched
			// topic's pending queue so topic_merge consolidates or separates cleanly.
			topicID = matched.TopicID
			exists = true
		}

		// 2. Check against already-queued VISIBLE kb_topic_pending rows.
		skipPending := false
		for _, pend := range livePending {
			if !pendAccess.allows(pend.TopicID, source.ID, nowUnix, nowUnix) {
				continue
			}
			sameTopic := exists && pend.TopicID == topicID
			exact, sim := kbPointTextMatch(item.Text, pend.Text)
			if !exact && ((sameTopic && sim < kbTopicPointNearDupSameTopic) || (!sameTopic && sim < kbTopicPointNearDupCrossTopic)) {
				continue
			}
			if pend.SourceID == source.ID {
				// Idempotent retry skip ONLY on strict equivalence + compatible why.
				if exact && kbPointWhyEquivalent(item.Why, pend.Why) {
					skipPending = true
					break
				}
				continue
			}
			// Route matching pending candidate from another source into the same topic
			// so topic_merge consolidates them while preserving both sources.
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
		if err := tx.QueryRowContext(ctx, `SELECT `+kbLiveLinkTarget+` FROM kb_objects o WHERE object_id=?`, topicID).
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
		// Record per-row distillation for projects (so truncated slices and
		// single-pass/legacy mode switches never skip or double-extract rows)
		// and clear legacy_needs_distill on chat/doc archives.
		srcMeta, err := loadKBEntityMeta(tx, source.ID)
		if err != nil {
			return nil, err
		}
		if source.Kind == kbKindProject {
			logRows, err := kbProjectLogRows(tx, source.ID)
			if err != nil {
				return nil, err
			}
			_, _, _, sliceLogIDs := kbProjectDistillSlicePositions(logRows, srcMeta.DistillMark, allowBackfill)
			for _, logID := range sliceLogIDs {
				if _, err := tx.ExecContext(ctx, `UPDATE kb_project_log SET distilled=? WHERE log_id=?`,
					kbProjectLogDistilledDone, logID); err != nil {
					return nil, err
				}
			}
			if !(!allowBackfill && strings.HasPrefix(srcMeta.DistillMark, "migrated:")) {
				stateRows, err := tx.QueryContext(ctx, `SELECT distilled FROM kb_project_log WHERE project_id=? ORDER BY created_at ASC, log_id ASC`, source.ID)
				if err != nil {
					return nil, err
				}
				prefixDone := 0
				for stateRows.Next() {
					var st int
					if err := stateRows.Scan(&st); err != nil {
						stateRows.Close()
						return nil, err
					}
					if st != kbProjectLogDistilledDone {
						break
					}
					prefixDone++
				}
				stateRows.Close()
				if err := stateRows.Err(); err != nil {
					return nil, err
				}
				srcMeta.DistillMark = fmt.Sprint(prefixDone)
			}
		} else {
			srcMeta.DistillMark = source.OutputHash
			srcMeta.CompressMode = ""
		}
		srcMeta.DistillAt = nowUnix
		srcMeta.UpdatedAt = nowUnix
		if err := saveKBEntityMetaTx(tx, srcMeta); err != nil {
			return nil, err
		}
	}
	return rerender, nil
}

// promoteSingleTopicCandidate directly commits a sole visible pending candidate
// into a topic with zero visible points without invoking the merge model,
// preserving any hidden points untouched and keeping IDs collision-free.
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
	if !fresh.readable() {
		return nil
	}
	now := in.engine.clock().Unix()
	pts, err := loadKBTopicPoints(tx, topicID)
	if err != nil {
		return err
	}
	visiblePts, hiddenPts, access, err := kbPartitionTopicPointsByVisibility(tx, topicID, pts, now)
	if err != nil {
		return err
	}
	allBatch, err := loadKBTopicPending(tx, topicID, kbTopicPendingCap)
	if err != nil {
		return err
	}
	visibleBatch := kbFilterVisibleTopicPending(allBatch, access, 2)
	if len(visiblePts) != 0 || len(visibleBatch) != 1 || visibleBatch[0].RowID != cand.RowID {
		return nil
	}
	p, ok := kbValidTopicPoint(kbStoredTopicPoint{
		Path: cand.Path, Kind: cand.Kind, Text: cand.Text, Why: cand.Why, When: cand.When,
	})
	meta, err := loadKBEntityMeta(tx, topicID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_pending WHERE id=?`, cand.RowID); err != nil {
		return err
	}
	nextPoints := slices.Clone(hiddenPts)
	if ok {
		baseNextSeq := meta.NextPointSeq
		if baseNextSeq < 1 {
			baseNextSeq = 1
		}
		for _, ep := range pts {
			var k int
			if _, err := fmt.Sscanf(ep.ID, "p%d", &k); err == nil && k >= baseNextSeq {
				baseNextSeq = k + 1
			}
		}
		p.ID = fmt.Sprintf("p%d", baseNextSeq)
		meta.NextPointSeq = baseNextSeq + 1
		p.CreatedAt = now
		p.Sources = kbMergeSourceRefs(nil, kbMapSourceRef{
			Kind: cand.SourceKind, ID: cand.SourceID, Day: cand.SourceDay,
			Since: cand.CreatedAt, Until: cand.CreatedAt,
			Evidence: &KBPoint{Kind: cand.Kind, Path: cand.Path, Text: cand.Text, Why: cand.Why, When: cand.When},
		})
		nextPoints = append(nextPoints, p)
	}
	if len(hiddenPts) > 0 && !meta.isLocked("note") {
		meta.Note = ""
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
	in.flushTopicSummaries(map[string]string{topicID: rendered})
	return nil
}

func (in *kbIngest) flushTopicSummaries(summaries map[string]string) {
	for topicID, rendered := range summaries {
		if len(in.engine.writeTopicSummaries(map[string]string{topicID: rendered})) > 0 {
			in.markTopicDirtyAfterWriteError(topicID)
		}
	}
}

// scheduleTopicMerges enqueues kbLaneTopicMerge for up to kbTopicMergePerTick
// topics that currently have visible pending candidates, oldest-updated first.
// Limit successful enqueues, not candidate IDs: the oldest topics may all have
// exhausted their retries. A restored candidate need not have a dirty flag.
// A topic with zero visible points and a single visible candidate promotes
// directly without a model call; an existing topic with a single candidate
// waits kbTopicMergeSingleQuiet so bursts coalesce into one merge.
func (in *kbIngest) scheduleTopicMerges() error {
	now := in.engine.clock().Unix()
	singleQuietCutoff := now - int64(kbTopicMergeSingleQuiet.Seconds())
	ids, err := kbStringColumn(kbQuery(in.engine.db, `SELECT t.object_id FROM kb_objects t
		WHERE t.kind='topic' AND t.status IN ('active','fading') AND t.sensitive=0
			AND (t.expire_at=0 OR t.expire_at>?)
			AND EXISTS (
				SELECT 1 FROM kb_topic_pending p JOIN kb_objects o ON o.object_id=p.source_id
				WHERE p.topic_id=t.object_id
					AND `+kbCitation{"p.topic_id", "p.source_id", "p.created_at", "p.created_at"}.visible(kbLevelEvidence)+`
			)
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=t.object_id
				AND j.lane=? AND j.status IN ('pending','running'))
		ORDER BY t.updated_at ASC, t.object_id`, now, kbLaneTopicMerge))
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
		allPending, err := loadKBTopicPending(in.engine.db, id, kbTopicPendingCap)
		if err != nil {
			return err
		}
		visiblePts, _, access, err := kbPartitionTopicPointsByVisibility(in.engine.db, id, pts, now)
		if err != nil {
			return err
		}
		batch := kbFilterVisibleTopicPending(allPending, access, kbTopicMergeBatch)
		if len(batch) == 0 {
			continue
		}
		fp := kbTopicFingerprint(visiblePts, batch)
		// A successful merge deletes these unique pending IDs atomically. A done
		// row with the same IDs still pending is an obsolete pre-upgrade claim.
		// Only exhausted failures must wait for explicit retry or changed input.
		// Check this before single-candidate promotion so pre-existing failed
		// merge jobs are never silently promoted or altered on upgrade.
		var already bool
		if err := in.engine.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM kb_jobs
			WHERE object_id=? AND lane=? AND input_hash=? AND status='failed')`, id, kbLaneTopicMerge, fp).Scan(&already); err != nil {
			return err
		}
		if already {
			continue
		}
		if len(visiblePts) == 0 && len(batch) == 1 {
			if err := in.promoteSingleTopicCandidate(id, batch[0]); err != nil {
				return err
			}
			continue
		}
		if len(batch) < kbTopicMergeMinBatch && batch[0].CreatedAt > singleQuietCutoff {
			continue
		}
		if err := in.enqueueJob(kbLaneTopicMerge, id, fp); err != nil {
			return err
		}
		scheduled++
	}
	return nil
}

// scheduleProjectTopicDistill enqueues kbLaneTopic for active projects that
// still have undistilled kb_project_log rows. Single-pass rows (distilled=1)
// and migrated baselines (distilled=2) are never backfilled unless
// BackfillDistill is enabled.
func (in *kbIngest) scheduleProjectTopicDistill() error {
	now := in.engine.clock().Unix()
	quietCutoff := now - int64(kbTopicProjectDistillQuiet.Seconds())
	allowBackfill := in.engine.currentSettings().BackfillDistill
	stateClause := fmt.Sprintf("l.distilled=%d", kbProjectLogDistilledPending)
	if allowBackfill {
		stateClause = fmt.Sprintf("l.distilled IN (%d,%d)", kbProjectLogDistilledPending, kbProjectLogDistilledMigrated)
	}
	rows, err := in.engine.db.Query(`SELECT o.object_id,
			COALESCE(m.distill_mark,''), COALESCE(m.distill_at,0),
			(SELECT count(*) FROM kb_project_log l WHERE l.project_id=o.object_id AND `+stateClause+`) AS pending_cnt,
			COALESCE((SELECT MAX(l.created_at) FROM kb_project_log l WHERE l.project_id=o.object_id AND `+stateClause+`), 0) AS last_log_at
		FROM kb_objects o
		LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='project' AND o.status IN ('active','fading') AND o.sensitive=0
			AND COALESCE(m.project_status,'active') NOT IN ('ignored','merged')
			AND EXISTS (SELECT 1 FROM kb_project_log l WHERE l.project_id=o.object_id AND `+stateClause+`)
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.lane=? AND j.status IN ('pending','running'))
		ORDER BY COALESCE(m.relevance,0) DESC, o.updated_at DESC
		LIMIT 50`, kbLaneTopic)
	if err != nil {
		return err
	}
	type dueProj struct {
		id         string
		mark       string
		distillAt  int64
		lastLogAt  int64
		pendingCnt int
	}
	var due []dueProj
	for rows.Next() {
		var p dueProj
		if err := rows.Scan(&p.id, &p.mark, &p.distillAt, &p.pendingCnt, &p.lastLogAt); err != nil {
			rows.Close()
			return err
		}
		if p.pendingCnt <= 0 {
			continue
		}
		due = append(due, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	scheduled := 0
	for _, p := range due {
		if scheduled >= kbTopicMergePerTick {
			break
		}
		logRows, err := kbProjectLogRows(in.engine.db, p.id)
		if err != nil {
			return err
		}
		_, _, sliceIDs := kbProjectDistillSlice(logRows, p.mark, allowBackfill)
		if len(sliceIDs) == 0 {
			continue
		}
		if p.distillAt != 0 && len(sliceIDs) < kbTopicProjectDistillMinLines && p.lastLogAt > quietCutoff && !(allowBackfill && strings.HasPrefix(p.mark, "migrated:")) {
			continue
		}
		idStrs := make([]string, len(sliceIDs))
		for i, lid := range sliceIDs {
			idStrs[i] = fmt.Sprint(lid)
		}
		inputHash := "logs:" + kbHash(idStrs...)
		legacyInputHash := fmt.Sprintf("log:%d", logRows[0].Total)
		var already int
		if err := in.engine.db.QueryRow(`SELECT count(*) FROM kb_jobs
			WHERE object_id=? AND lane=? AND (
				input_hash=? OR (input_hash=? AND status IN ('failed','skipped'))
			)`, p.id, kbLaneTopic, inputHash, legacyInputHash).Scan(&already); err != nil {
			return err
		}
		if already > 0 {
			continue
		}
		if err := in.enqueueJob(kbLaneTopic, p.id, inputHash); err != nil {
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
	if !topic.readable() {
		return nil, errKBGenerationIneligible
	}
	now := in.engine.clock().Unix()
	allPoints, err := loadKBTopicPoints(in.engine.db, topic.ID)
	if err != nil {
		return nil, err
	}
	allPending, err := loadKBTopicPending(in.engine.db, topic.ID, kbTopicPendingCap)
	if err != nil {
		return nil, err
	}
	points, _, access, err := kbPartitionTopicPointsByVisibility(in.engine.db, topic.ID, allPoints, now)
	if err != nil {
		return nil, err
	}
	batch := kbFilterVisibleTopicPending(allPending, access, kbTopicMergeBatch)
	if len(batch) == 0 {
		return json.Marshal(kbTopicMergeEnvelope{Fingerprint: kbTopicFingerprint(points, nil)})
	}
	fp := kbTopicFingerprint(points, batch)
	meta, err := kbReadMeta(in.engine.db, topic)
	if err != nil {
		return nil, err
	}
	pinned := ""
	if note, nErr := in.engine.store.readNote(topic.ID); nErr == nil {
		pinned = strings.TrimSpace(note)
	}
	stale, err := kbTopicDerivedStaleWith(in.engine.db, topic, meta, allPoints, points)
	if err != nil {
		return nil, err
	}
	promptNote := meta.Note
	if !meta.isLocked("note") && stale {
		promptNote = ""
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
		Note:       promptNote,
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

// applyKBTopicMergeOpsWithRejections applies model add/update/drop edits
// against existing points and numbered candidates c1..cN, tracking any
// candidate RowIDs whose model op failed point validation so applyTopicMerge
// keeps those candidates pending for retry instead of silently deleting them.
func applyKBTopicMergeOpsWithRejections(points []kbStoredTopicPoint, batch []kbTopicPendingRow, ops []kbTopicMergeOp, nextSeq int) ([]kbStoredTopicPoint, int, map[int64]bool, map[string]int) {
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
	// Mixed originals are retained separately. Their temporary views must
	// never become editable copies or replace those originals on a model drop.
	projections := map[string]bool{}
	out := slices.DeleteFunc(slices.Clone(points), func(p kbStoredTopicPoint) bool {
		if p.projected {
			projections[p.ID] = true
		}
		return p.projected
	})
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
			ref := kbMapSourceRef{Kind: c.SourceKind, ID: c.SourceID, Day: c.SourceDay, Since: c.CreatedAt, Until: c.CreatedAt,
				Evidence: &KBPoint{Kind: c.Kind, Path: c.Path, Text: c.Text, Why: c.Why, When: c.When}}
			p.Sources = kbMergeSourceRefs(p.Sources, ref)
			if c.When > p.When {
				p.When = c.When
			}
		}
	}
	dropped := map[string]bool{}
	addedCands := map[string]bool{}
	storedRowIDs := map[int64]bool{}
	failedRowIDs := map[int64]bool{}
	rejectReasons := map[string]int{}
	recordFailed := func(cs []kbTopicPendingRow, reason string) {
		for _, c := range cs {
			failedRowIDs[c.RowID] = true
		}
		rejectReasons[reason]++
	}
	markStored := func(cs []kbTopicPendingRow) {
		for _, c := range cs {
			storedRowIDs[c.RowID] = true
		}
	}
	for _, op := range ops {
		fromProjection := false
		if op.Op == "update" && projections[op.ID] {
			// Retain new material independently of the temporary target.
			op = kbTopicMergeOp{Op: "add", From: op.From}
			fromProjection = true
		}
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
			p := kbStoredTopicPoint{Path: cs[0].Path, Kind: cs[0].Kind, Text: cs[0].Text, Why: op.Why}
			if fromProjection {
				p.Why = cs[0].Why
			}
			if kbHasMergePath(op.Path) {
				p.Path = kbDecodeMergePath(op.Path)
			}
			if op.Kind != "" {
				p.Kind = op.Kind
			}
			if op.Text != "" {
				p.Text = op.Text
			}
			cleaned, ok := kbValidTopicPoint(p)
			if !ok {
				recordFailed(cs, "invalid_merge_add")
				continue
			}
			for _, id := range freshIDs {
				if _, ok := candsByID[id]; ok {
					addedCands[id] = true
				}
			}
			attach(&cleaned, cs)
			markStored(cs)
			cleaned.ID = fmt.Sprintf("p%d", nextSeq)
			nextSeq++
			out = append(out, cleaned)
		case "update":
			cs := fromCands(op.From)
			i := at(op.ID)
			if i < 0 || dropped[op.ID] {
				if len(cs) > 0 {
					recordFailed(cs, "invalid_merge_update_target")
				}
				continue
			}
			p := out[i]
			if len(p.Sources) == 1 && !p.Sources[0].hasEvidence() {
				// An older single-source point still has unambiguous attribution.
				p.Sources = slices.Clone(p.Sources)
				p.Sources[0].Evidence = &KBPoint{Kind: p.Kind, Path: p.Path, Text: p.Text, Why: p.Why, When: p.When}
			}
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
				recordFailed(cs, "invalid_merge_update")
				continue
			}
			cleaned.ID, cleaned.Sources, cleaned.When, cleaned.CreatedAt = out[i].ID, p.Sources, out[i].When, out[i].CreatedAt
			attach(&cleaned, cs)
			markStored(cs)
			out[i] = cleaned
		case "drop":
			if at(op.ID) >= 0 {
				dropped[op.ID] = true
			}
		default:
			if cs := fromCands(op.From); len(cs) > 0 {
				recordFailed(cs, "invalid_merge_op")
			}
		}
	}
	for rowID := range storedRowIDs {
		delete(failedRowIDs, rowID)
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
	return out, nextSeq, failedRowIDs, rejectReasons
}

func applyKBTopicMergeOps(points []kbStoredTopicPoint, batch []kbTopicPendingRow, ops []kbTopicMergeOp, nextSeq int) ([]kbStoredTopicPoint, int) {
	out, next, _, _ := applyKBTopicMergeOpsWithRejections(points, batch, ops, nextSeq)
	return out, next
}

// Include pending-only sources even before the first point is accepted.
func kbTopicSourceAccess(q kbQuerier, topicID string, now int64) (*kbSourceAccess, error) {
	ids, err := kbStringColumn(q.Query(`SELECT source_id FROM kb_topic_pending WHERE topic_id=?
 UNION SELECT COALESCE(json_extract(r.value,'$.id'),'') FROM kb_topic_points p,json_each(p.sources_json) r WHERE p.topic_id=?`, topicID, topicID))
	if err != nil {
		return nil, err
	}
	refs := make(map[string]bool, len(ids))
	for _, id := range ids {
		refs[id] = true
	}
	return kbLoadSourceAccess(q, []string{topicID}, refs, now)
}

// Keep mixed originals out of the editable set while exposing independently
// supported projections for reads. Restoration uses the preserved originals.
func kbPartitionTopicPointsByVisibility(q kbQuerier, topicID string, points []kbStoredTopicPoint, now int64) (visible, hidden []kbStoredTopicPoint, access *kbSourceAccess, err error) {
	access, err = kbTopicSourceAccess(q, topicID, now)
	if err != nil {
		return nil, nil, nil, err
	}
	usable := access.refs(topicID)
	visible = make([]kbStoredTopicPoint, 0, len(points))
	for _, p := range points {
		views := kbProjectTopicPoint(p, usable)
		visible = append(visible, views...)
		if len(views) == 0 || views[0].projected {
			hidden = append(hidden, p)
		}
	}
	return visible, hidden, access, nil
}

func kbFilterVisibleTopicPending(batch []kbTopicPendingRow, access *kbSourceAccess, limit int) []kbTopicPendingRow {
	if len(batch) == 0 {
		return nil
	}
	out := make([]kbTopicPendingRow, 0, len(batch))
	for _, c := range batch {
		if !access.allows(c.TopicID, c.SourceID, c.CreatedAt, c.CreatedAt) {
			continue
		}
		out = append(out, c)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// kbVisibleTopicPoints filters points whose sources are all inactive, expired,
// sensitive or explicitly excluded on kb_links, so excluded/trashed content
// cannot surface in rendered summaries or FTS search.
func kbVisibleTopicPoints(q kbQuerier, topicID string, points []kbStoredTopicPoint, now int64) ([]kbStoredTopicPoint, error) {
	if len(points) == 0 {
		return nil, nil
	}
	visible, _, _, err := kbPartitionTopicPointsByVisibility(q, topicID, points, now)
	return visible, err
}

func renderKBTopicPointsSummary(name, note string, points []kbStoredTopicPoint) (string, error) {
	kbPts := make([]KBPoint, len(points))
	for i, p := range points {
		kbPts[i] = KBPoint{ID: p.ID, Path: p.Path, Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When}
	}
	groups := kbTopicSummaryGroups(kbPts)
	return RenderKBTopicSummary(KBSummaryInput{Name: name, Note: note, Groups: groups})
}

func insertKBTopicPointTx(ctx context.Context, tx *sql.Tx, topicID string, pt kbStoredTopicPoint, now int64) error {
	if len(pt.Path) == 0 {
		pt.Path = []string{}
	}
	if len(pt.Sources) == 0 {
		pt.Sources = []kbMapSourceRef{}
	}
	path, err := json.Marshal(pt.Path)
	if err != nil {
		return err
	}
	pt.Sources = slices.Clone(pt.Sources)
	for i := range pt.Sources {
		if pt.Sources[i].Until == 0 {
			pt.Sources[i].Until = now
		}
	}
	refs, err := json.Marshal(pt.Sources)
	if err != nil {
		return err
	}
	createdAt := pt.CreatedAt
	if createdAt <= 0 {
		createdAt = now
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO kb_topic_points
		(topic_id, point_id, path_json, kind, text, why, when_day, sources_json, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, topicID, pt.ID, string(path), pt.Kind, pt.Text, pt.Why, pt.When, string(refs), createdAt, now)
	return err
}

func saveKBTopicPointsTx(ctx context.Context, tx *sql.Tx, topic *kbObject, points []kbStoredTopicPoint, note string, now int64) (string, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_points WHERE topic_id=?`, topic.ID); err != nil {
		return "", err
	}
	for _, p := range points {
		if err := insertKBTopicPointTx(ctx, tx, topic.ID, p, now); err != nil {
			return "", err
		}
	}
	// Match the SQL ORDER BY created_at ASC, point_id ASC so the freshly
	// rendered index has the same digest after a read.
	points = slices.Clone(points)
	for i := range points {
		if points[i].CreatedAt <= 0 {
			points[i].CreatedAt = now
		}
		for j := range points[i].Sources {
			if points[i].Sources[j].Until == 0 {
				points[i].Sources[j].Until = now
			}
		}
	}
	slices.SortFunc(points, func(a, b kbStoredTopicPoint) int {
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt < b.CreatedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	visiblePoints, hiddenPoints, access, err := kbPartitionTopicPointsByVisibility(tx, topic.ID, points, now)
	if err != nil {
		return "", err
	}
	if len(hiddenPoints) > 0 && note != "" {
		meta, err := loadKBEntityMeta(tx, topic.ID)
		if err != nil {
			return "", err
		}
		if !meta.isLocked("note") {
			note = ""
		}
	}
	activeSources := map[string]bool{}
	usable := access.refs(topic.ID)
	for _, p := range visiblePoints {
		for _, src := range p.Sources {
			if src.ID != "" && usable(src) {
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
	// A source keeps its link while any point cites it, even a hidden one, and a
	// topic without points keeps them all: they are the only record that its
	// title came from an archive.
	var dropLinks []string
	if len(points) > 0 {
		linked, err := kbStringColumn(kbQuery(tx, `SELECT l.to_id FROM kb_links l LEFT JOIN kb_objects o ON o.object_id=l.to_id
			WHERE l.from_id=? AND l.relation=? AND l.holder=? AND l.state=?
				AND (o.object_id IS NULL OR `+kbLiveLinkTarget+` AND `+kbVisibleEvidence+`)`,
			topic.ID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive))
		if err != nil {
			return "", err
		}
		cited := map[string]bool{}
		for _, p := range points {
			for _, src := range p.Sources {
				cited[src.ID] = true
			}
		}
		dropLinks = slices.DeleteFunc(linked, func(id string) bool { return cited[id] })
	}
	for _, toID := range dropLinks {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_links
			WHERE from_id=? AND to_id=? AND relation=? AND holder=? AND state=?`,
			topic.ID, toID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive); err != nil {
			return "", err
		}
	}
	rendered, err := renderKBTopicPointsSummary(topic.Title, note, visiblePoints)
	if err != nil {
		return "", err
	}
	return rendered, kbIndexTopicBodyTx(ctx, tx, topic, rendered, len(visiblePoints) > 0 || strings.TrimSpace(note) != "", now)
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
	if !fresh.readable() {
		return errKBGenerationIneligible
	}
	now := in.engine.clock().Unix()
	curPoints, err := loadKBTopicPoints(tx, topic.ID)
	if err != nil {
		return err
	}
	allPending, err := loadKBTopicPending(tx, topic.ID, kbTopicPendingCap)
	if err != nil {
		return err
	}
	visiblePts, hiddenPts, access, err := kbPartitionTopicPointsByVisibility(tx, topic.ID, curPoints, now)
	if err != nil {
		return err
	}
	curBatch := kbFilterVisibleTopicPending(allPending, access, 0)
	if len(env.BatchIDs) == 0 {
		meta, err := loadKBEntityMeta(tx, topic.ID)
		if err != nil {
			return err
		}
		stale, err := kbTopicDerivedStaleWith(tx, fresh, meta, curPoints, visiblePts)
		if err != nil {
			return err
		}
		var rebuiltSummary string
		wroteSummary := false
		if stale {
			if !meta.isLocked("note") {
				meta.Note = ""
			}
			rebuiltSummary, err = saveKBTopicPointsTx(ctx, tx, fresh, curPoints, meta.Note, now)
			if err != nil {
				return err
			}
			wroteSummary = true
		}
		meta.Dirty = len(curBatch) > 0
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return err
		}
		if err := settleKBClaim(tx, job, kbJobSkipped); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if wroteSummary {
			if err := in.engine.store.writeText(kbTopicSummaryPath(topic.ID), rebuiltSummary); err != nil {
				log.Printf("knowledge-base: write topic summary %s: %v", topic.ID, err)
			}
		}
		return nil
	}
	if len(curBatch) < len(env.BatchIDs) || kbTopicFingerprint(visiblePts, curBatch[:len(env.BatchIDs)]) != env.Fingerprint {
		// The model saw a different snapshot. Release the lease without
		// recording a successful merge or consuming any pending IDs.
		if err := settleKBClaim(tx, job, kbJobSkipped); err != nil {
			return err
		}
		return tx.Commit()
	}
	batch := curBatch[:len(env.BatchIDs)]
	meta, err := loadKBEntityMeta(tx, topic.ID)
	if err != nil {
		return err
	}
	stale, err := kbTopicDerivedStaleWith(tx, fresh, meta, curPoints, visiblePts)
	if err != nil {
		return err
	}
	baseNextSeq := meta.NextPointSeq
	for _, p := range curPoints {
		var k int
		if _, err := fmt.Sscanf(p.ID, "p%d", &k); err == nil && k >= baseNextSeq {
			baseNextSeq = k + 1
		}
	}
	mergedVisible, nextSeq, failedRowIDs, rejectReasons := applyKBTopicMergeOpsWithRejections(visiblePts, batch, env.Result.Ops, baseNextSeq)
	if len(failedRowIDs) > 0 {
		accepted := len(env.BatchIDs) - len(failedRowIDs)
		if err := kbRecordPointRejectionsTx(tx, env.Fingerprint, topic.ID, kbLaneTopicMerge, accepted, len(failedRowIDs), rejectReasons, now); err != nil {
			return err
		}
		// If every candidate in the batch failed validation, keep the batch
		// untouched and return a retryable error without completing the claim.
		if accepted == 0 {
			if err := tx.Commit(); err != nil {
				return err
			}
			return kbInvalidResult{fmt.Errorf("topic_merge batch %s rejected %d candidate(s)", env.Fingerprint, len(failedRowIDs))}
		}
	}
	nextPoints := make([]kbStoredTopicPoint, 0, len(hiddenPts)+len(mergedVisible))
	nextPoints = append(nextPoints, hiddenPts...)
	nextPoints = append(nextPoints, mergedVisible...)
	deletedCount := 0
	for _, rowID := range env.BatchIDs {
		if failedRowIDs[rowID] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_topic_pending WHERE id=?`, rowID); err != nil {
			return err
		}
		deletedCount++
	}
	remainingVisible := len(curBatch) - deletedCount
	if !meta.isLocked("note") {
		if len(hiddenPts) > 0 {
			meta.Note = ""
		} else if note := kbOneLine(env.Result.Note); note != "" {
			meta.Note = note
		} else if stale {
			meta.Note = ""
		}
	}
	meta.NextPointSeq = nextSeq
	meta.Dirty = remainingVisible > 0
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return err
	}
	rendered, err := saveKBTopicPointsTx(ctx, tx, fresh, nextPoints, meta.Note, now)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET last_seen_at=?, updated_at=? WHERE object_id=?`,
		now, now, topic.ID); err != nil {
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
		in.markTopicDirtyAfterWriteError(topic.ID)
	}
	return nil
}

// kbForgetSourceDerivedTx removes a forgotten/expired source's contributions
// from point-level topic storage (kb_topic_points, kb_topic_pending) and
// project timelines (kb_project_log), pruning auto-nodes that lose all support
// and returning pruned objects so the caller removes their files on disk.
func kbForgetSourceDerivedTx(tx *sql.Tx, removedSourceIDs []string, now int64, lost kbForgottenProfiles) (rerenderTopics map[string]string, rerenderProjects []string, prunedObjs []*kbObject, err error) {
	rerenderTopics = map[string]string{}
	if len(removedSourceIDs) == 0 && len(lost.projects) == 0 {
		return rerenderTopics, nil, nil, nil
	}
	removed := make(map[string]bool, len(removedSourceIDs))
	for _, id := range removedSourceIDs {
		if id != "" {
			removed[id] = true
		}
	}

	// A project can stand for several chat logs. Old extractions cannot be
	// attributed to just the surviving logs, even once the profile refreshes.
	citing := slices.Clone(lost.topics)
	for _, pid := range lost.projects {
		removed[pid] = true
		ids, err := kbStringColumn(tx.Query("DELETE FROM kb_generated WHERE source_id=? RETURNING node_id", pid))
		if err != nil {
			return nil, nil, nil, err
		}
		citing = append(citing, ids...)
	}
	// 1. Delete pending topic candidates from forgotten sources.
	for srcID := range removed {
		ids, err := kbStringColumn(tx.Query(`DELETE FROM kb_topic_pending WHERE source_id=? RETURNING topic_id`, srcID))
		if err != nil {
			return nil, nil, nil, err
		}
		citing = append(citing, ids...)
	}

	// 2. Drop the merged wording. Preserve independent candidates and request
	// extraction only for surviving sources without attributable evidence.
	ptRows, err := tx.Query(`SELECT topic_id, point_id, path_json, kind, text, why, when_day, sources_json, created_at FROM kb_topic_points`)
	if err != nil {
		return nil, nil, nil, err
	}
	isGone := func(r kbMapSourceRef) bool {
		return removed[r.ID] || slices.ContainsFunc(lost.mixed, func(m kbMixedSource) bool {
			return m.ID == r.ID && r.Since <= m.Until && r.Until >= m.Since
		})
	}
	byTopic := map[string][]kbStoredTopicPoint{}
	touchedTopics := map[string]bool{}
	reextractSiblings := map[string]bool{}
	for ptRows.Next() {
		var topicID string
		var p kbStoredTopicPoint
		var pathJSON, sourcesJSON string
		var at int64
		if err := ptRows.Scan(&topicID, &p.ID, &pathJSON, &p.Kind, &p.Text, &p.Why, &p.When, &sourcesJSON, &at); err != nil {
			ptRows.Close()
			return nil, nil, nil, err
		}
		_ = json.Unmarshal([]byte(pathJSON), &p.Path)
		if p.Sources, err = kbDecodeSourceRefs(sourcesJSON, at); err != nil {
			ptRows.Close()
			return nil, nil, nil, err
		}
		if gone := kbSourceIDs(p.Sources, isGone); len(gone) > 0 {
			touchedTopics[topicID] = true
			byTopic[topicID] = append(byTopic[topicID], kbSurvivingEvidence(p, gone)...)
			for _, s := range p.Sources {
				if s.ID == "" || gone[s.ID] || s.hasEvidence() {
					continue
				}
				repair, err := kbShouldRepairForgottenPoint(tx, topicID, p.Sources, gone, s.ID)
				if err != nil {
					ptRows.Close()
					return nil, nil, nil, err
				}
				if !repair {
					continue
				}
				reextractSiblings[s.ID] = true
			}
			continue
		}
		byTopic[topicID] = append(byTopic[topicID], p)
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
				if err := kbDeleteNodeTx(tx, topicID); err != nil {
					return nil, nil, nil, err
				}
				prunedObjs = append(prunedObjs, topicObj)
				continue
			}
		}
		meta, err := kbSanitizeStoredMetaTx(tx, topicID, now)
		if err != nil {
			return nil, nil, nil, err
		}
		rendered, err := saveKBTopicPointsTx(context.Background(), tx, topicObj, surviving, meta.Note, now)
		if err != nil {
			return nil, nil, nil, err
		}
		rerenderTopics[topicID] = rendered
		citing = append(citing, topicID)
	}
	slices.Sort(citing)
	// What is left of a removed source may be an archive that still holds other
	// lines. Its links to topics are as little attributable to those as points.
	removedJSON, err := json.Marshal(slices.Collect(maps.Keys(removed)))
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE to_id IN (SELECT value FROM json_each(?)) AND relation=? AND holder=?
		AND from_id IN (SELECT object_id FROM kb_objects WHERE kind='topic')`, string(removedJSON), kbDerivedLinkRelation, kbWriterPipeline); err != nil {
		return nil, nil, nil, err
	}
	for _, topicID := range slices.Compact(citing) {
		topicObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=? AND kind='topic'`, topicID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		orphan, err := kbTopicOrphaned(tx, topicID)
		if err != nil {
			return nil, nil, nil, err
		}
		if !orphan {
			continue
		}
		canPrune, err := kbCanAutoPruneNode(tx, topicObj)
		if err != nil {
			return nil, nil, nil, err
		}
		if canPrune {
			if err := kbDeleteNodeTx(tx, topicID); err != nil {
				return nil, nil, nil, err
			}
			delete(rerenderTopics, topicID)
			prunedObjs = append(prunedObjs, topicObj)
			continue
		}
		if rerenderTopics[topicID], err = kbForgetTopicTitleTx(tx, topicObj, now); err != nil {
			return nil, nil, nil, err
		}
	}
	for sibID := range reextractSiblings {
		if err := kbResetSourceTopicDistillTx(tx, sibID, now); err != nil {
			return nil, nil, nil, err
		}
	}

	// 3. Remove forgotten source lines from kb_project_log.
	affectedProj := map[string]bool{}
	for _, srcID := range removedSourceIDs {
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
			if err := kbDeleteNodeTx(tx, pid); err != nil {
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
	fileErrs = append(fileErrs, e.writeTopicSummaries(rerenderTopics)...)
	for _, pid := range rerenderProjects {
		if err := e.ingest.materializeProjectLog(pid); err != nil {
			log.Printf("knowledge-base: rerender project log %s: %v", pid, err)
			fileErrs = append(fileErrs, pid+": "+err.Error())
		}
	}
	return fileErrs
}
