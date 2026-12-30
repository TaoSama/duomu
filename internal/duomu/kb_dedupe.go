package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Batch B3 periodic project deduplication constants.
const (
	kbLaneDedupe             = "dedupe"
	kbLastDedupeKey          = "kb_last_dedupe_at"
	kbDedupeInterval         = 30 * time.Minute
	kbDedupeMaxPairs         = 4
	kbDedupeRecheck          = 14 * 24 * time.Hour
	kbDedupeMinSharedPeople  = 3
	kbDedupeMinPeopleRatio   = 0.3
	kbDedupeMaxTokens        = 600
	kbDedupeModelTimeout     = 2 * time.Minute
	kbDedupeSummaryClipRunes = 1500
	kbDedupeChatsLimit       = 6
)

type kbDedupeVerdict struct {
	Same     bool
	Split    bool
	Reason   string
	JudgedAt int64
}

func (v kbDedupeVerdict) settled(now int64) bool {
	if v.Same || v.Split {
		return true
	}
	return now-v.JudgedAt < int64(kbDedupeRecheck.Seconds())
}

func kbDedupePairKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}

// kbDedupeGenericWords are words too common across projects to count as a
// meaningful shared-name signal during candidate scoring.
var kbDedupeGenericWords = map[string]bool{
	"项目": true, "方案": true, "需求": true, "支持": true, "优化": true, "改版": true, "上线": true,
	"迭代": true, "联调": true, "接入": true, "agent": true, "ai": true, "the": true, "and": true,
}

func kbDedupeNameWords(title string, aliases []string) []string {
	var out []string
	seen := map[string]bool{}
	names := make([]string, 0, 1+len(aliases))
	names = append(names, title)
	names = append(names, aliases...)
	for _, raw := range names {
		s := kbCompatFold(raw)
		s = kbMarkdownLinkRe.ReplaceAllString(s, "$1")
		var tok strings.Builder
		flush := func() {
			if tok.Len() == 0 {
				return
			}
			w := strings.ToLower(tok.String())
			tok.Reset()
			if len([]rune(w)) < 2 || kbDedupeGenericWords[w] || seen[w] {
				return
			}
			seen[w] = true
			out = append(out, w)
		}
		for _, r := range s {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				tok.WriteRune(r)
			} else {
				flush()
			}
		}
		flush()
	}
	return out
}

func kbOverlapCount(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	set := make(map[string]bool, len(a))
	for _, x := range a {
		set[x] = true
	}
	n := 0
	seen := map[string]bool{}
	for _, x := range b {
		if set[x] && !seen[x] {
			seen[x] = true
			n++
		}
	}
	return n
}

// kbDedupeHedgeWords mark a "same" verdict whose reason expresses uncertainty.
var kbDedupeHedgeWords = []string{
	"存疑", "不确定", "拿不准", "不一定", "待确认", "或许", "也许", "似乎", "不太像", "可能不是",
	"uncertain", "unsure", "unclear", "doubt", "not sure", "not certain", "cannot tell", "can't tell",
	"maybe", "perhaps", "might", "may be", "may not", "possibly", "probably", "seems",
	"not the same", "not same", "not identical", "different project", "different work", "distinct projects",
	"不確か", "不明", "確信でき", "判断でき", "疑問", "疑わし", "かもしれ", "おそらく", "可能性",
}

func kbDedupeHedged(reason string) bool {
	low := strings.ReplaceAll(strings.ToLower(reason), "’", "'")
	for _, w := range kbDedupeHedgeWords {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func kbDedupeClip(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}

type kbDedupeProject struct {
	ID        string
	Title     string
	Path      string
	Meta      kbEntityMeta
	Chats     []string
	People    []string
	Items     []string
	Words     []string
	Protected bool
}

type kbDedupeCandidate struct {
	A      kbDedupeProject
	B      kbDedupeProject
	Shared int
	Score  float64
}

// A comparison consumes the whole profile, including its cached summary.
// Unlike a browser timeline it cannot safely use a partial profile.
var kbDedupeEligible = kbLiveLinkTarget + " AND " + kbDerivedVisibleSQL("o.object_id")

func kbCheckDedupePair(q kbQuerier, a, b string) error {
	var n int
	if err := kbQueryValue(q, "SELECT count(*) FROM kb_objects o WHERE o.object_id IN (?,?) AND o.kind='project' AND "+kbDedupeEligible, []any{a, b}, &n); err != nil {
		return err
	}
	if n != 2 {
		return errKBGenerationIneligible
	}
	return nil
}

func kbLoadDedupeProjects(db *sql.DB) ([]kbDedupeProject, error) {
	rows, err := kbQuery(db, `SELECT o.object_id, o.title, o.path, o.parent_id, o.pinned,
			CASE WHEN n.object_id IS NOT NULL THEN 1 ELSE 0 END
		FROM kb_objects o
		LEFT JOIN kb_note_owners n ON n.object_id=o.object_id
		WHERE o.kind=? AND o.status=? AND `+kbDedupeEligible+`
		ORDER BY o.object_id`, kbKindProject, kbObjectActive)
	if err != nil {
		return nil, err
	}
	type rawProj struct {
		id, title, path, parentID string
		pinned, hasNote           int
	}
	var raw []rawProj
	parentIDs := map[string]bool{}
	for rows.Next() {
		var r rawProj
		if err := rows.Scan(&r.id, &r.title, &r.path, &r.parentID, &r.pinned, &r.hasNote); err != nil {
			rows.Close()
			return nil, err
		}
		if r.parentID != "" {
			parentIDs[r.parentID] = true
		}
		raw = append(raw, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]kbDedupeProject, 0, len(raw))
	byID := make(map[string]int, len(raw))
	for _, r := range raw {
		meta, err := loadKBEntityMeta(db, r.id) // checked by kbDedupeEligible above
		if err != nil {
			return nil, err
		}
		if meta.ProjectStatus == "ignored" || meta.ProjectStatus == "merged" {
			continue
		}
		protected := r.pinned != 0 ||
			r.hasNote != 0 ||
			r.parentID != "" ||
			parentIDs[r.id] ||
			!strings.HasPrefix(r.id, "auto-project-") ||
			len(meta.LockedFields) > 0
		p := kbDedupeProject{
			ID:        r.id,
			Title:     r.title,
			Path:      r.path,
			Meta:      meta,
			Words:     kbDedupeNameWords(r.title, meta.Aliases),
			Protected: protected,
		}
		byID[r.id] = len(out)
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, nil
	}

	// Collect active links between projects and chats/people/docs.
	linkRows, err := kbQuery(db, `SELECT l.from_id, l.to_id, o1.kind, o2.kind
		FROM kb_links l
		JOIN kb_objects o1 ON o1.object_id=l.from_id AND o1.status=?
		JOIN kb_objects o2 ON o2.object_id=l.to_id AND o2.status=?
		WHERE l.state=? AND (o1.kind=? OR o2.kind=?) AND `+kbUnblockedLink+`
        AND NOT EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id IN (l.from_id,l.to_id)
          AND NOT (`+kbLiveLinkTarget+` AND `+kbDocumentOriginVisible+`))`,
		kbObjectActive, kbObjectActive, kbLinkActive, kbKindProject, kbKindProject)
	if err != nil {
		return nil, err
	}
	for linkRows.Next() {
		var fromID, toID, fromKind, toKind string
		if err := linkRows.Scan(&fromID, &toID, &fromKind, &toKind); err != nil {
			linkRows.Close()
			return nil, err
		}
		attach := func(projID, otherID, otherKind string) {
			idx, ok := byID[projID]
			if !ok {
				return
			}
			switch otherKind {
			case kbKindChat:
				out[idx].Chats = kbAddUnique(out[idx].Chats, otherID)
			case kbKindPerson:
				out[idx].People = kbAddUnique(out[idx].People, otherID)
			case kbKindDoc:
				out[idx].Items = kbAddUnique(out[idx].Items, otherID)
			}
		}
		if fromKind == kbKindProject && toKind != kbKindProject {
			attach(fromID, toID, toKind)
		} else if toKind == kbKindProject && fromKind != kbKindProject {
			attach(toID, fromID, fromKind)
		}
	}
	linkRows.Close()
	if err := linkRows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func kbDedupeCandidates(db *sql.DB) ([]kbDedupeCandidate, error) {
	all, err := kbLoadDedupeProjects(db)
	if err != nil {
		return nil, err
	}
	var live []kbDedupeProject
	for _, p := range all {
		if !p.Protected {
			live = append(live, p)
		}
	}
	var out []kbDedupeCandidate
	for i := 0; i < len(live); i++ {
		for j := i + 1; j < len(live); j++ {
			a, b := live[i], live[j]
			if kbIsShownFormOf(a.Title, b.Title) || kbIsShownFormOf(b.Title, a.Title) {
				continue
			}
			shared := kbOverlapCount(a.People, b.People)
			chats := kbOverlapCount(a.Chats, b.Chats)
			items := kbOverlapCount(a.Items, b.Items)
			words := kbOverlapCount(a.Words, b.Words)
			smaller := min(len(a.People), len(b.People))
			byPeople := shared >= kbDedupeMinSharedPeople && smaller > 0 && float64(shared)/float64(smaller) >= kbDedupeMinPeopleRatio
			if !byPeople && chats == 0 && items == 0 && words < 2 {
				continue
			}
			score := float64(chats)*3 + float64(items) + float64(words)*2
			if smaller > 0 {
				score += 5 * float64(shared) / float64(smaller)
			}
			out = append(out, kbDedupeCandidate{A: a, B: b, Shared: shared, Score: score})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return kbDedupePairKey(out[i].A.ID, out[i].B.ID) < kbDedupePairKey(out[j].A.ID, out[j].B.ID)
	})
	return out, nil
}

func kbLoadDedupeVerdicts(db *sql.DB) (map[string]kbDedupeVerdict, error) {
	rows, err := db.Query(`SELECT pair_key, same, split, reason, judged_at FROM kb_dedupe_verdicts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]kbDedupeVerdict{}
	for rows.Next() {
		var key string
		var same, split int
		var v kbDedupeVerdict
		if err := rows.Scan(&key, &same, &split, &v.Reason, &v.JudgedAt); err != nil {
			return nil, err
		}
		v.Same = same != 0
		v.Split = split != 0
		out[key] = v
	}
	return out, rows.Err()
}

func kbSaveDedupeVerdict(db *sql.DB, key string, v kbDedupeVerdict) error {
	_, err := db.Exec(`INSERT INTO kb_dedupe_verdicts(pair_key,same,split,reason,judged_at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(pair_key) DO UPDATE SET
			same=excluded.same,
			reason=excluded.reason,
			judged_at=excluded.judged_at
		WHERE kb_dedupe_verdicts.split=0`,
		key, boolInt(v.Same), boolInt(v.Split), v.Reason, v.JudgedAt)
	return err
}

func (e *kbEngine) dedupeModelReady() bool {
	if e == nil || !e.isOn() || e.executor == nil || e.awaitingRoute() {
		return false
	}
	if _, isProd := e.executor.(*kbSmallModelExecutor); isProd {
		return e.ingest.generationBound()
	}
	return true
}

func (e *kbEngine) dedupeProjectsIfDue(ctx context.Context, now time.Time) (int, error) {
	if !e.dedupeModelReady() || !e.currentSettings().AutoDedupe {
		return 0, nil
	}
	raw, err := kbKVString(e.db, kbLastDedupeKey)
	if err != nil {
		return 0, err
	}
	if raw != "" {
		if last, err := strconv.ParseInt(raw, 10, 64); err == nil {
			lastTime := time.Unix(last, 0)
			if !lastTime.After(now) && now.Before(lastTime.Add(kbDedupeInterval)) {
				return 0, nil
			}
		}
	}
	merged, waiting, err := e.dedupePass(ctx, kbDedupeMaxPairs)
	if err != nil || waiting {
		return merged, err // a waiting pass resumes on the next channel
	}
	if err := kbPutKV(e.db, kbLastDedupeKey, now.Unix()); err != nil {
		return merged, err
	}
	return merged, nil
}

// dedupeProjects asks the model about at most maxPairs unsettled candidate
// pairs and merges only those where same && sure && !hedged(reason).
func (e *kbEngine) dedupeProjects(ctx context.Context, maxPairs int) (int, error) {
	merged, _, err := e.dedupePass(ctx, maxPairs)
	return merged, err
}

// dedupePass also reports a pass cut short to wait for the hub's next channel.
func (e *kbEngine) dedupePass(ctx context.Context, maxPairs int) (merged int, waiting bool, err error) {
	if !e.dedupeModelReady() || maxPairs <= 0 {
		return 0, false, nil
	}
	candidates, err := kbDedupeCandidates(e.db)
	if err != nil {
		return 0, false, err
	}
	if len(candidates) == 0 {
		return 0, false, nil
	}
	verdicts, err := kbLoadDedupeVerdicts(e.db)
	if err != nil {
		return 0, false, err
	}
	now := e.clock().Unix()
	asked := 0
	gone := map[string]bool{}
	for _, c := range candidates {
		if asked >= maxPairs || ctx.Err() != nil {
			break
		}
		if gone[c.A.ID] || gone[c.B.ID] {
			continue
		}
		key := kbDedupePairKey(c.A.ID, c.B.ID)
		if v, ok := verdicts[key]; ok && v.settled(now) {
			continue
		}
		if lost, _, err := kbMergeLostExclusions(e.db, c.A.ID, c.B.ID); err != nil {
			return merged, false, err
		} else if lost {
			continue
		}
		asked++
		same, keepA, reason, err := e.judgeDuplicateProject(ctx, c)
		if err != nil {
			if kbWaitsForChannel(err) {
				waiting = true
				break
			}
			if errors.Is(err, errKBModelUnbound) {
				break
			}
			log.Printf("knowledge-base: dedupe %s: %s", key, summarizeSmallModelErrorForNotice(err, "", ""))
			continue
		}
		// Re-check persisted verdict in case the pair was manually split while
		// the model request was in flight.
		var curSplit int
		if err := e.db.QueryRow(`SELECT split FROM kb_dedupe_verdicts WHERE pair_key=?`, key).Scan(&curSplit); err == nil && curSplit != 0 {
			continue
		}
		if !same {
			if err := kbSaveDedupeVerdict(e.db, key, kbDedupeVerdict{Same: false, Reason: reason, JudgedAt: now}); err != nil {
				log.Printf("knowledge-base: save dedupe verdict %s: %v", key, err)
			}
			verdicts[key] = kbDedupeVerdict{Same: false, Reason: reason, JudgedAt: now}
			continue
		}
		keep, drop := c.A, c.B
		if !keepA {
			keep, drop = c.B, c.A
		}
		if _, err := e.mergeObjects(keep.ID, drop.ID, kbKindProject); err != nil {
			log.Printf("knowledge-base: dedupe merge %s into %s: %v", drop.ID, keep.ID, err)
			continue
		}
		if err := kbSaveDedupeVerdict(e.db, key, kbDedupeVerdict{Same: true, Reason: reason, JudgedAt: now}); err != nil {
			log.Printf("knowledge-base: save dedupe verdict %s: %v", key, err)
		}
		verdicts[key] = kbDedupeVerdict{Same: true, Reason: reason, JudgedAt: now}
		gone[drop.ID] = true
		merged++
	}
	if merged > 0 {
		e.publishArchiveChange()
	}
	return merged, waiting, nil
}

func (e *kbEngine) judgeDuplicateProject(ctx context.Context, c kbDedupeCandidate) (same, keepA bool, reason string, err error) {
	if err := kbCheckDedupePair(e.db, c.A.ID, c.B.ID); err != nil {
		return false, false, "", err
	}
	lang := kbLangChinese
	side := func(key string, p kbDedupeProject) KBDedupeSide {
		var chatNames []string
		for _, id := range p.Chats {
			if len(chatNames) >= kbDedupeChatsLimit {
				break
			}
			var title string
			if err := e.db.QueryRow(`SELECT o.title FROM kb_objects o JOIN kb_links l ON
             ((l.from_id=? AND l.to_id=o.object_id) OR (l.from_id=o.object_id AND l.to_id=?))
             WHERE o.object_id=? AND l.state='active' AND `+kbLiveLinkTarget+` AND `+kbUnblockedLink, p.ID, p.ID, id).Scan(&title); err == nil && strings.TrimSpace(title) != "" {
				chatNames = append(chatNames, strings.TrimSpace(title))
			}
		}
		summary, err := e.usableSummary(e.db, &kbObject{ID: p.ID, Kind: kbKindProject, Path: p.Path})
		if err != nil {
			log.Printf("knowledge-base: dedupe read summary of %s: %v", p.ID, err)
		}
		return KBDedupeSide{
			Language: lang,
			Key:      key,
			Name:     p.Title,
			Aliases:  p.Meta.Aliases,
			OneLine:  p.Meta.OneLine,
			Goal:     p.Meta.Goal,
			Chats:    chatNames,
			People:   len(p.People),
			Summary:  kbDedupeClip(summary, kbDedupeSummaryClipRunes),
		}
	}
	sys, err := RenderKBDedupeSystem(lang)
	if err != nil {
		return false, false, "", err
	}
	user, err := RenderKBDedupeInput(KBDedupeInput{
		Language: lang,
		A:        side("A", c.A),
		B:        side("B", c.B),
		Shared:   c.Shared,
	})
	if err != nil {
		return false, false, "", err
	}
	cctx, cancel := context.WithTimeout(ctx, kbDedupeModelTimeout)
	defer cancel()
	raw, err := e.executor.CompleteJSON(cctx, kbModelRequest{
		Lane:            kbLaneDedupe,
		System:          sys,
		User:            user,
		MaxTokens:       kbDedupeMaxTokens,
		responsesOutput: kbDedupeResponsesOutput,
	})
	if err != nil {
		return false, false, "", err
	}
	if err := kbCheckDedupePair(e.db, c.A.ID, c.B.ID); err != nil {
		return false, false, "", err
	}
	var out struct {
		Same   bool   `json:"same"`
		Sure   bool   `json:"sure"`
		Keep   string `json:"keep"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, false, "", err
	}
	reason = kbOneLine(out.Reason)
	if out.Same && (!out.Sure || kbDedupeHedged(reason)) {
		return false, false, "存疑，不合并：" + reason, nil
	}
	return out.Same, !strings.EqualFold(strings.TrimSpace(out.Keep), "B"), reason, nil
}
