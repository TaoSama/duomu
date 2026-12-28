package duomu

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
)

// AutoRecallHit describes one memory file injected or recalled for a delivery turn.
type AutoRecallHit struct {
	Path    string `json:"path"`
	Title   string `json:"title,omitempty"`
	Kind    string `json:"kind"` // "direct" | "same_project" | "cross_project" | "memory"
	Project string `json:"project,omitempty"`
	Snippet string `json:"snippet,omitempty"`
	Size    int64  `json:"size,omitempty"`
}

// AutoRecallMeta records the memory auto-recall outcome attached to a delivery
// turn and its resulting assistant reply.
type AutoRecallMeta struct {
	Project   string          `json:"project,omitempty"`
	Scope     string          `json:"scope,omitempty"`
	Strict    bool            `json:"strict,omitempty"`
	Mode      string          `json:"mode"` // "direct" | "fts" | "direct+fts"
	CiteLabel string          `json:"cite_label,omitempty"`
	Hits      []AutoRecallHit `json:"hits,omitempty"`
	Excerpt   string          `json:"excerpt,omitempty"`
	Bytes     int             `json:"bytes,omitempty"`
	At        time.Time       `json:"at,omitzero"`
}

func cloneAutoRecallMeta(m *AutoRecallMeta) *AutoRecallMeta {
	if m == nil {
		return nil
	}
	cp := *m
	if len(m.Hits) > 0 {
		cp.Hits = append([]AutoRecallHit(nil), m.Hits...)
	}
	return &cp
}

var recallStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "that": true, "this": true,
	"from": true, "have": true, "will": true, "your": true, "what": true, "when": true,
	"where": true, "into": true, "only": true, "just": true, "also": true, "about": true,
	"please": true, "check": true, "make": true, "does": true, "been": true, "were": true,
	"一下": true, "一个": true, "这个": true, "那个": true, "我们": true, "你们": true,
	"帮我": true, "帮忙": true, "请问": true, "看看": true, "是否": true, "已经": true,
	"可以": true, "需要": true, "现在": true, "目前": true, "然后": true, "继续": true,
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// extractRecallKeywords splits a user message into meaningful ASCII whole-word
// terms (len >= 2) and CJK terms (len >= 2 runes), deduplicated in order.
func extractRecallKeywords(query string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		low := strings.ToLower(tok)
		if recallStopWords[low] || seen[low] {
			return
		}
		seen[low] = true
		out = append(out, tok)
	}
	rs := []rune(query)
	for i := 0; i < len(rs); {
		r := rs[i]
		if isASCIIWordRune(r) {
			j := i + 1
			for j < len(rs) && (isASCIIWordRune(rs[j]) || rs[j] == '_' || rs[j] == '-') {
				j++
			}
			word := strings.Trim(string(rs[i:j]), "_-")
			if len(word) >= 2 {
				add(word)
			}
			i = j
			continue
		}
		if isCJKRune(r) {
			j := i + 1
			for j < len(rs) && isCJKRune(rs[j]) {
				j++
			}
			run := rs[i:j]
			if len(run) >= 2 {
				add(string(run))
				if len(run) > 4 {
					// Also extract sliding 2-char bigrams for long unsegmented Chinese phrases
					// so natural prose can match concise headings/notes.
					for k := 0; k+2 <= len(run) && k < 12; k++ {
						add(string(run[k : k+2]))
					}
				}
			}
			i = j
			continue
		}
		i++
	}
	if len(out) > 16 {
		out = out[:16]
	}
	return out
}

// wholeWordContains checks whether term appears in text. For ASCII-only terms,
// both boundaries must be non-alphanumeric so e.g. "test" does not match
// "latest" or "contest", "search" does not match "research", and "sqlite" does
// not match "sqliteish".
func wholeWordContains(text, term string) bool {
	if text == "" || term == "" {
		return false
	}
	termRunes := toLowerRunes(term)
	if len(termRunes) == 0 {
		return false
	}
	isASCII := true
	for _, r := range termRunes {
		if r > unicode.MaxASCII {
			isASCII = false
			break
		}
	}
	hay := toLowerRunes(text)
	n, m := len(hay), len(termRunes)
	if m > n {
		return false
	}
	if !isASCII {
		return runesIndexFold(hay, termRunes) >= 0
	}
	first := termRunes[0]
	for i := 0; i <= n-m; i++ {
		if hay[i] != first {
			continue
		}
		if i > 0 && isASCIIWordRune(hay[i-1]) {
			continue
		}
		if i+m < n && isASCIIWordRune(hay[i+m]) {
			continue
		}
		match := true
		for j := 1; j < m; j++ {
			if hay[i+j] != termRunes[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func wholeWordMatchAny(text string, terms []string) (string, bool) {
	for _, term := range terms {
		if wholeWordContains(text, term) {
			return term, true
		}
	}
	return "", false
}

// BuildAutoRecallBlock performs two-stage automatic memory recall:
//
//  1. Direct note injection: if memory/notes/<project>.md exists and is
//     <= directNoteMaxBytes (2048 B), inject it directly (capped at
//     autoRecallBudgetBytes = 1536 B).
//  2. FTS5 keyword recall: if remaining budget permits and query has keywords,
//     search indexed memory/dream files using whole-word verification. When
//     strict project isolation is active, cross-project and non-project memory
//     files are excluded. When 0 hits match and no direct note applies, returns
//     ("", nil) without any fallback dump.
func (sp *Super) BuildAutoRecallBlock(scope, project, query string) (string, *AutoRecallMeta) {
	if sp == nil {
		return "", nil
	}
	resolved := sp.ResolveProjectScopeConfig(scope, project)
	return sp.buildAutoRecallBlockResolved(resolved, query, false)
}

func (sp *Super) buildAutoRecallBlockResolved(resolved ResolvedProjectScopeConfig, query string, conflicted bool) (string, *AutoRecallMeta) {
	if sp == nil || conflicted {
		return "", nil
	}
	effProject := resolved.Project
	strict := resolved.StrictProjectScope

	var sections []string
	var hits []AutoRecallHit
	totalSectionBytes := 0
	directRel := ""
	hasDirect := false
	hasFTS := false

	appendSection := func(header, rawBody string) (string, bool) {
		sepLen := 0
		if len(sections) > 0 {
			sepLen = 2 // "\n\n"
		}
		// Reserve 1 byte for the final trailing "\n" of the whole serialized block.
		avail := autoRecallBudgetBytes - (totalSectionBytes + sepLen + len(header) + 1)
		if avail < 32 {
			return "", false
		}
		body := strings.TrimSpace(rawBody)
		if body == "" {
			return "", false
		}
		if len(body) > avail {
			if avail <= 3 {
				return "", false
			}
			body = strings.TrimSpace(truncateUTF8Bytes(body, avail-3)) + "…"
		}
		sec := header + body
		if totalSectionBytes+sepLen+len(sec)+1 > autoRecallBudgetBytes {
			return "", false
		}
		sections = append(sections, sec)
		totalSectionBytes += sepLen + len(sec)
		return body, true
	}

	// Stage 1: direct injection for small project notes (<= 2048 B),
	// capped so the final serialized recall block never exceeds autoRecallBudgetBytes (1536 B).
	if effProject != "" {
		if rel, ok := projectNoteRelPath(effProject); ok {
			if body, size, ok := sp.readDirectProjectNote(rel); ok {
				directRel = rel
				header := fmt.Sprintf("[项目小档案 · memory/%s]\n", rel)
				if usedBody, added := appendSection(header, body); added {
					hasDirect = true
					hits = append(hits, AutoRecallHit{
						Path:    rel,
						Title:   effProject,
						Kind:    "direct",
						Project: effProject,
						Snippet: clip(oneLine(usedBody), 140),
						Size:    size,
					})
				}
			}
		}
	}

	// Stage 2: FTS5 keyword recall with whole-word filter & strict isolation.
	remainingForNext := func() int {
		sepLen := 0
		if len(sections) > 0 {
			sepLen = 2
		}
		return autoRecallBudgetBytes - (totalSectionBytes + sepLen + 1)
	}
	keywords := extractRecallKeywords(query)
	if rem := remainingForNext(); rem >= 96 && len(keywords) > 0 && sp.db != nil {
		sp.syncMemorySearchDocs()
		ftsHits := sp.recallMemoryByKeywords(keywords, effProject, strict, directRel, rem)
		for _, fh := range ftsHits {
			header := fmt.Sprintf("[记忆召回 · memory/%s]\n", fh.Path)
			usedBody, added := appendSection(header, fh.Snippet)
			if !added {
				break
			}
			hasFTS = true
			fh.Snippet = clip(oneLine(usedBody), 140)
			hits = append(hits, fh)
			if remainingForNext() < 96 {
				break
			}
		}
	}

	if len(hits) == 0 {
		return "", nil
	}

	out := strings.Join(sections, "\n\n") + "\n"
	mode := "fts"
	switch {
	case hasDirect && hasFTS:
		mode = "direct+fts"
	case hasDirect:
		mode = "direct"
	}
	citeLabel := buildAutoRecallCiteLabel(effProject, mode, len(hits))
	meta := &AutoRecallMeta{
		Project:   effProject,
		Scope:     resolved.Key,
		Strict:    strict,
		Mode:      mode,
		CiteLabel: citeLabel,
		Hits:      hits,
		Excerpt:   hits[0].Snippet,
		Bytes:     len(out),
		At:        sp.now(),
	}
	return out, meta
}

func buildAutoRecallCiteLabel(project, mode string, count int) string {
	switch mode {
	case "direct":
		if project != "" {
			return fmt.Sprintf("小档案 · %s", project)
		}
		return "小档案直注"
	case "direct+fts":
		if project != "" {
			return fmt.Sprintf("记忆 · %s (+%d)", project, max(1, count-1))
		}
		return fmt.Sprintf("记忆 · %d 条", count)
	default:
		if project != "" && count == 1 {
			return fmt.Sprintf("记忆 · %s", project)
		}
		return fmt.Sprintf("记忆召回 · %d 条", count)
	}
}

func (sp *Super) readDirectProjectNote(rel string) (string, int64, bool) {
	root, err := os.OpenRoot(sp.memDir())
	if err != nil {
		return "", 0, false
	}
	defer root.Close()
	fi, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > directNoteMaxBytes {
		return "", 0, false
	}
	f, err := root.Open(rel)
	if err != nil {
		return "", 0, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, directNoteMaxBytes+1))
	if err != nil || len(b) == 0 || len(b) > directNoteMaxBytes {
		return "", 0, false
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
	if text == "" {
		return "", 0, false
	}
	return text, fi.Size(), true
}

func (sp *Super) recallMemoryByKeywords(keywords []string, project string, strict bool, skipRel string, budget int) []AutoRecallHit {
	if sp == nil || sp.db == nil || len(keywords) == 0 || budget <= 0 {
		return nil
	}
	// Build a broad FTS5 OR query across extracted terms, then verify strict
	// whole-word matches in Go to prevent prefix/stemming false positives.
	var clauses []string
	for _, kw := range keywords {
		m, _ := buildFTSQuery(kw)
		if m != "" {
			clauses = append(clauses, "("+m+")")
		}
	}
	if len(clauses) == 0 {
		return nil
	}
	matchExpr := strings.Join(clauses, " OR ")
	where := `d.kind IN ('memory','dream')`
	args := []any{matchExpr}
	if strict && project != "" {
		where += ` AND LOWER(d.project) = LOWER(?)`
		args = append(args, project)
	}
	qSQL := `SELECT d.doc_id, d.title, d.body, d.route_json FROM search_fts
		JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid
		WHERE search_fts MATCH ? AND ` + where + `
		ORDER BY bm25(search_fts, 0.0, 0.0, 3.0, 2.0, 1.0) ASC, d.ts DESC
		LIMIT 12`
	rows, err := sp.db.Query(qSQL, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var hits []AutoRecallHit
	seenPath := map[string]bool{}
	if skipRel != "" {
		seenPath[strings.ToLower(skipRel)] = true
	}
	for rows.Next() {
		var docID, title, body, routeJSON string
		if err := rows.Scan(&docID, &title, &body, &routeJSON); err != nil {
			continue
		}
		var route struct {
			Path string `json:"path"`
			Rel  string `json:"rel"`
		}
		_ = json.Unmarshal([]byte(routeJSON), &route)
		relPath := strings.TrimSpace(route.Path)
		if relPath == "" {
			relPath = strings.TrimPrefix(strings.TrimSpace(route.Rel), "memory/")
		}
		if relPath == "" || seenPath[strings.ToLower(relPath)] {
			continue
		}
		candProject := projectFromMemoryRoutePath(relPath)
		if strict && project != "" && !strings.EqualFold(candProject, project) {
			continue
		}
		matchedTerm, ok := wholeWordMatchAny(title+"\n"+body, keywords)
		if !ok {
			continue
		}
		seenPath[strings.ToLower(relPath)] = true
		kind := "memory"
		switch {
		case candProject != "" && project != "" && strings.EqualFold(candProject, project):
			kind = "same_project"
		case candProject != "" && project != "":
			kind = "cross_project"
		}
		snippet := extractWholeWordSnippet(body, matchedTerm, min(budget, 480))
		if snippet == "" {
			snippet = clip(oneLine(body), 200)
		}
		hits = append(hits, AutoRecallHit{
			Path:    relPath,
			Title:   title,
			Kind:    kind,
			Project: candProject,
			Snippet: snippet,
			Size:    int64(len(body)),
		})
		if len(hits) >= 3 {
			break
		}
	}
	return hits
}

func extractWholeWordSnippet(body, term string, maxBytes int) string {
	clean := strings.TrimSpace(body)
	if clean == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(clean, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if wholeWordContains(line, term) {
			start := max(0, i-1)
			end := min(len(lines), i+3)
			block := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
			if len(block) > maxBytes {
				return strings.TrimSpace(truncateUTF8Bytes(block, maxBytes-3)) + "…"
			}
			return block
		}
	}
	if len(clean) > maxBytes {
		return strings.TrimSpace(truncateUTF8Bytes(clean, maxBytes-3)) + "…"
	}
	return clean
}

// ---------------------------------------------------------------- recall metadata tracking

const maxTrackedRecallTriggers = 128

type activeRouterRecall struct {
	meta       *AutoRecallMeta
	triggerIDs map[string]bool
}

type pendingDeliveryRecall struct {
	pane string
	at   time.Time
	meta *AutoRecallMeta // nil marks a confirmed no-recall attempt that should clear activeTurnRecall
}

func (sp *Super) stagePendingAutoRecall(list []*Trigger, pane string, attemptAt time.Time, meta *AutoRecallMeta) {
	if sp == nil || len(list) == 0 || attemptAt.IsZero() {
		return
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	if sp.pendingRecallByTrig == nil {
		sp.pendingRecallByTrig = map[string]pendingDeliveryRecall{}
	}
	if len(sp.pendingRecallByTrig) > maxTrackedRecallTriggers {
		cutoff := sp.now().Add(-15 * time.Minute)
		for id, p := range sp.pendingRecallByTrig {
			if p.at.Before(cutoff) {
				delete(sp.pendingRecallByTrig, id)
			}
		}
		if len(sp.pendingRecallByTrig) > maxTrackedRecallTriggers {
			sp.pendingRecallByTrig = map[string]pendingDeliveryRecall{}
		}
	}
	for _, t := range list {
		if t == nil || t.ID == "" {
			continue
		}
		sp.pendingRecallByTrig[t.ID] = pendingDeliveryRecall{
			pane: pane,
			at:   attemptAt,
			meta: cloneAutoRecallMeta(meta),
		}
	}
}

func (sp *Super) clearPendingAutoRecall(list []*Trigger, attempts map[string]deliveryAttempt) {
	if sp == nil || len(list) == 0 {
		return
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	if len(sp.pendingRecallByTrig) == 0 {
		return
	}
	for _, t := range list {
		if t == nil || t.ID == "" {
			continue
		}
		p, ok := sp.pendingRecallByTrig[t.ID]
		if !ok {
			continue
		}
		if a, has := attempts[t.ID]; has {
			if a.Pane != "" && p.pane != a.Pane {
				continue
			}
			if !a.At.IsZero() && !p.at.Equal(a.At) {
				continue
			}
		}
		delete(sp.pendingRecallByTrig, t.ID)
	}
}

func (sp *Super) clearPendingAutoRecallForReceipt(t *Trigger) {
	if sp == nil || t == nil || t.ID == "" || t.Receipt == nil {
		return
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	p, ok := sp.pendingRecallByTrig[t.ID]
	if !ok {
		return
	}
	if t.Receipt.PaneID != "" && p.pane != t.Receipt.PaneID {
		return
	}
	if t.Receipt.Started != nil && !p.at.Equal(*t.Receipt.Started) {
		return
	}
	delete(sp.pendingRecallByTrig, t.ID)
}

func (sp *Super) commitPendingAutoRecall(list []*Trigger, attempts map[string]deliveryAttempt) {
	if sp == nil || len(list) == 0 {
		return
	}
	var matched []*Trigger
	var meta *AutoRecallMeta
	foundAny := false
	sp.autoRecallMu.Lock()
	for _, t := range list {
		if t == nil || t.ID == "" {
			continue
		}
		p, ok := sp.pendingRecallByTrig[t.ID]
		if !ok {
			continue
		}
		a, has := attempts[t.ID]
		if has {
			if a.Pane != "" && p.pane != a.Pane {
				continue
			}
			if !a.At.IsZero() && !p.at.Equal(a.At) {
				continue
			}
		}
		delete(sp.pendingRecallByTrig, t.ID)
		matched = append(matched, t)
		if !foundAny {
			foundAny = true
			meta = cloneAutoRecallMeta(p.meta)
		}
	}
	sp.autoRecallMu.Unlock()
	if foundAny {
		sp.recordConfirmedAutoRecall(matched, meta)
	}
}

func (sp *Super) commitPendingAutoRecallForReceipt(t *Trigger) {
	if sp == nil || t == nil || t.ID == "" || t.Receipt == nil {
		return
	}
	sp.autoRecallMu.Lock()
	p, ok := sp.pendingRecallByTrig[t.ID]
	if ok {
		if (t.Receipt.PaneID != "" && p.pane != t.Receipt.PaneID) ||
			(t.Receipt.Started != nil && !p.at.Equal(*t.Receipt.Started)) {
			ok = false
		} else {
			delete(sp.pendingRecallByTrig, t.ID)
		}
	}
	sp.autoRecallMu.Unlock()
	if ok {
		sp.recordConfirmedAutoRecall([]*Trigger{t}, p.meta)
	}
}

func (sp *Super) persistEntryAutoRecallLocked(e *Entry) {
	if sp == nil || sp.db == nil || e == nil || e.ID == "" {
		return
	}
	if raw, err := json.Marshal(e); err == nil {
		_, _ = sp.db.Exec(`UPDATE entries SET data=? WHERE id=?`, string(raw), e.ID)
	}
}

// recordConfirmedAutoRecall records recall metadata ONLY after a Router
// delivery has been confirmed. Passing meta == nil clears activeTurnRecall so
// an un-replied older turn's recall cannot leak onto a new no-recall turn.
func (sp *Super) recordConfirmedAutoRecall(list []*Trigger, meta *AutoRecallMeta) {
	if sp == nil {
		return
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	if meta == nil {
		sp.activeTurnRecall = nil
		return
	}
	cp := cloneAutoRecallMeta(meta)
	sp.lastAutoRecall = cp
	if sp.recallByTrig == nil {
		sp.recallByTrig = map[string]*AutoRecallMeta{}
	}
	if len(sp.recallByTrig) > maxTrackedRecallTriggers {
		cutoff := sp.now().Add(-30 * time.Minute)
		for id, m := range sp.recallByTrig {
			if m == nil || m.At.Before(cutoff) {
				delete(sp.recallByTrig, id)
			}
		}
		if len(sp.recallByTrig) > maxTrackedRecallTriggers {
			sp.recallByTrig = map[string]*AutoRecallMeta{}
		}
	}
	tids := make(map[string]bool, len(list))
	for _, t := range list {
		if t != nil && t.ID != "" {
			sp.recallByTrig[t.ID] = cloneAutoRecallMeta(cp)
			tids[t.ID] = true
		}
	}
	sp.activeTurnRecall = &activeRouterRecall{
		meta:       cloneAutoRecallMeta(cp),
		triggerIDs: tids,
	}
}

// LastAutoRecallMeta returns a copy of the most recent confirmed auto-recall
// metadata for independent status display (never used as a reply fallback).
func (sp *Super) LastAutoRecallMeta() *AutoRecallMeta {
	if sp == nil {
		return nil
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	return cloneAutoRecallMeta(sp.lastAutoRecall)
}

func recallMetaCompatibleWithReply(m *AutoRecallMeta, replyTopic, replyProject string, requireExact bool) bool {
	if m == nil {
		return false
	}
	normTopic := strings.ToLower(cleanTopic(replyTopic))
	normProj := strings.ToLower(normalizeProjectName(replyProject))
	if wantTopic, isTopic := strings.CutPrefix(m.Scope, "topic:"); isTopic {
		if requireExact {
			if normTopic == "" || normTopic != wantTopic {
				return false
			}
		} else if normTopic != "" && normTopic != wantTopic {
			return false
		}
	}
	if m.Project != "" {
		wantProj := strings.ToLower(m.Project)
		if requireExact {
			if normProj == "" || normProj != wantProj {
				return false
			}
		} else if normProj != "" && normProj != wantProj {
			return false
		}
	} else if requireExact && m.Scope == "" && (normTopic != "" || normProj != "") {
		return false
	}
	return true
}

func (sp *Super) consumeAutoRecallForReply(reID, replyTopic, replyProject string) *AutoRecallMeta {
	if sp == nil {
		return nil
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	now := sp.now()
	// Exact trigger match: never fall back to global lastAutoRecall when an
	// explicit --re ID has no confirmed recall metadata.
	if reID != "" {
		if sp.recallByTrig == nil {
			return nil
		}
		m := sp.recallByTrig[reID]
		if m == nil {
			return nil
		}
		delete(sp.recallByTrig, reID)
		if sp.activeTurnRecall != nil && sp.activeTurnRecall.triggerIDs[reID] {
			delete(sp.activeTurnRecall.triggerIDs, reID)
			if len(sp.activeTurnRecall.triggerIDs) == 0 {
				sp.activeTurnRecall = nil
			}
		}
		if now.Sub(m.At) > 10*time.Minute {
			return nil
		}
		if !recallMetaCompatibleWithReply(m, replyTopic, replyProject, false) {
			return nil
		}
		return cloneAutoRecallMeta(m)
	}
	// No --re ID: only match the single currently-active unconsumed confirmed
	// Router turn, and require strict topic/project agreement.
	cur := sp.activeTurnRecall
	if cur == nil || cur.meta == nil {
		return nil
	}
	if now.Sub(cur.meta.At) > 10*time.Minute {
		sp.activeTurnRecall = nil
		return nil
	}
	if !recallMetaCompatibleWithReply(cur.meta, replyTopic, replyProject, true) {
		return nil
	}
	m := cloneAutoRecallMeta(cur.meta)
	for id := range cur.triggerIDs {
		delete(sp.recallByTrig, id)
	}
	sp.activeTurnRecall = nil
	return m
}

// triggerDeliveryScope captures one trigger's authoritative routing scope for
// Router batch partitioning and prompt injection.
type triggerDeliveryScope struct {
	scopeKey  string
	project   string
	strict    bool
	hasConfig bool
	conflict  bool
	resolved  ResolvedProjectScopeConfig
}

func (sp *Super) triggerCwdLocked(t *Trigger) string {
	if sp == nil || t == nil {
		return ""
	}
	for _, id := range []string{t.Ref, t.From} {
		if id == "" {
			continue
		}
		if e, _ := sp.entryLocked(id); e != nil {
			if strings.TrimSpace(e.Cwd) != "" {
				return e.Cwd
			}
			if e.Re != nil && e.Re.Entry != "" {
				if parent, _ := sp.entryLocked(e.Re.Entry); parent != nil && strings.TrimSpace(parent.Cwd) != "" {
					return parent.Cwd
				}
			}
		}
		if w := sp.st.Workers[id]; w != nil && strings.TrimSpace(w.Cwd) != "" {
			return w.Cwd
		}
	}
	return ""
}

func (sp *Super) triggerEffectiveScopeLocked(t *Trigger, topics map[string]string) triggerDeliveryScope {
	if sp == nil || t == nil {
		return triggerDeliveryScope{}
	}
	var topic string
	if topics != nil {
		topic = cleanTopic(topics[t.ID])
	}
	if topic == "" {
		topic = cleanTopic(sp.triggerTopicLocked(t))
	}
	cwd := sp.triggerCwdLocked(t)
	resolver := sp.snapshotSearchProjectResolverLocked()
	cwdProj := projectNameFromCwd(cwd)
	topicProj := resolver.forTopic(topic)

	if topic != "" {
		scopeKey := "topic:" + strings.ToLower(topic)
		// If Cwd and topic attribution explicitly conflict, keep only this
		// topic's own policy (never inherit either candidate project's
		// directives, strict flag, or small profile).
		if cwdProj != "" && topicProj != "" && !strings.EqualFold(cwdProj, topicProj) {
			res := ResolvedProjectScopeConfig{
				Key:  scopeKey,
				Kind: "topic",
				Name: topic,
			}
			if tc := sp.projectScopes[scopeKey]; tc != nil {
				res.HasOwnConfig = true
				res.Cwd = tc.Cwd
				if strings.TrimSpace(tc.Instructions) != "" {
					res.Instructions = tc.Instructions
					res.InstructionsSource = "topic"
				}
				if tc.StrictProjectScope != nil {
					res.StrictProjectScope = *tc.StrictProjectScope
					res.StrictSource = "topic"
				}
			}
			return triggerDeliveryScope{
				scopeKey:  scopeKey,
				strict:    res.StrictProjectScope,
				hasConfig: res.HasOwnConfig || strings.TrimSpace(res.Instructions) != "" || res.StrictProjectScope,
				conflict:  true,
				resolved:  res,
			}
		}
		effProj := ""
		if cwdProj != "" {
			effProj = cwdProj
		} else {
			effProj = topicProj
		}
		res := sp.resolveProjectScopeConfigLocked(scopeKey, effProj)
		return triggerDeliveryScope{
			scopeKey:  scopeKey,
			project:   res.Project,
			strict:    res.StrictProjectScope,
			hasConfig: res.HasOwnConfig || strings.TrimSpace(res.Instructions) != "" || res.StrictProjectScope,
			resolved:  res,
		}
	}
	if cwdProj != "" {
		scopeKey := "project:" + strings.ToLower(cwdProj)
		res := sp.resolveProjectScopeConfigLocked(scopeKey, cwdProj)
		return triggerDeliveryScope{
			scopeKey:  scopeKey,
			project:   res.Project,
			strict:    res.StrictProjectScope,
			hasConfig: res.HasOwnConfig || strings.TrimSpace(res.Instructions) != "" || res.StrictProjectScope,
			resolved:  res,
		}
	}
	return triggerDeliveryScope{}
}

func routerScopesCompatible(a, b triggerDeliveryScope) bool {
	if a.conflict || b.conflict {
		return a.conflict && b.conflict && a.scopeKey != "" && a.scopeKey == b.scopeKey && a.strict == b.strict
	}
	if a.strict || b.strict {
		return a.strict == b.strict && a.project != "" && strings.EqualFold(a.project, b.project) && a.scopeKey == b.scopeKey
	}
	if a.project == "" && b.project == "" && !a.hasConfig && !b.hasConfig {
		return true
	}
	return strings.EqualFold(a.project, b.project) && a.scopeKey == b.scopeKey
}

// deliveryResolvedScopeContext resolves the authoritative scope for a Router
// delivery batch without re-inferring conflicted project bindings during
// rendering. Mixed incompatible triggers fail closed to an empty context.
func (sp *Super) deliveryResolvedScopeContext(list []*Trigger, topics map[string]string) (resolved ResolvedProjectScopeConfig, queryText string, conflicted bool, ok bool) {
	if sp == nil || len(list) == 0 {
		return ResolvedProjectScopeConfig{}, "", false, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()

	var queryParts []string
	var chosen triggerDeliveryScope
	hasChosen := false
	batchConflict := false

	for _, t := range list {
		if t == nil {
			continue
		}
		if t.Source == "chat" || t.Source == "system" || t.Source == "timer" {
			if txt := strings.TrimSpace(t.Text); txt != "" {
				queryParts = append(queryParts, txt)
			}
		}
		cur := sp.triggerEffectiveScopeLocked(t, topics)
		if !hasChosen {
			chosen = cur
			hasChosen = true
			continue
		}
		if !routerScopesCompatible(chosen, cur) {
			batchConflict = true
		}
	}
	queryText = strings.Join(queryParts, "\n")
	if batchConflict || !hasChosen {
		return ResolvedProjectScopeConfig{}, "", true, false
	}
	return chosen.resolved, queryText, chosen.conflict, true
}

// deliveryScopeContext resolves the authoritative (scope, project, queryText)
// for a Router delivery batch.
func (sp *Super) deliveryScopeContext(list []*Trigger, topics map[string]string) (scope, project, queryText string) {
	resolved, q, conflicted, ok := sp.deliveryResolvedScopeContext(list, topics)
	if !ok || conflicted {
		return "", "", ""
	}
	return resolved.Key, resolved.Project, q
}
