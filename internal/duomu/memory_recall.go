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
	effProject := resolved.Project
	if effProject == "" {
		effProject = normalizeProjectName(project)
	}
	strict := resolved.StrictProjectScope

	var sections []string
	var hits []AutoRecallHit
	usedBytes := 0
	directRel := ""
	hasDirect := false
	hasFTS := false

	// Stage 1: direct injection for small project notes (<= 2048 B).
	if effProject != "" {
		if rel, ok := projectNoteRelPath(effProject); ok {
			if body, size, ok := sp.readDirectProjectNote(rel); ok {
				directRel = rel
				trimmed := strings.TrimSpace(body)
				if len(trimmed) > autoRecallBudgetBytes {
					trimmed = strings.TrimSpace(truncateUTF8Bytes(trimmed, autoRecallBudgetBytes-3)) + "…"
				}
				if trimmed != "" {
					sections = append(sections, fmt.Sprintf("[项目小档案 · memory/%s]\n%s", rel, trimmed))
					usedBytes += len(trimmed)
					hasDirect = true
					hits = append(hits, AutoRecallHit{
						Path:    rel,
						Title:   effProject,
						Kind:    "direct",
						Project: effProject,
						Snippet: clip(oneLine(trimmed), 140),
						Size:    size,
					})
				}
			}
		}
	}

	// Stage 2: FTS5 keyword recall with whole-word filter & strict isolation.
	remaining := autoRecallBudgetBytes - usedBytes
	keywords := extractRecallKeywords(query)
	if remaining >= 96 && len(keywords) > 0 && sp.db != nil {
		sp.syncMemorySearchDocs()
		ftsHits := sp.recallMemoryByKeywords(keywords, effProject, strict, directRel, remaining)
		for _, fh := range ftsHits {
			snippet := strings.TrimSpace(fh.Snippet)
			if snippet == "" {
				continue
			}
			if len(snippet) > remaining {
				if remaining < 64 {
					break
				}
				snippet = strings.TrimSpace(truncateUTF8Bytes(snippet, remaining-3)) + "…"
			}
			sections = append(sections, fmt.Sprintf("[记忆召回 · memory/%s]\n%s", fh.Path, snippet))
			usedBytes += len(snippet)
			remaining = autoRecallBudgetBytes - usedBytes
			hasFTS = true
			fh.Snippet = clip(oneLine(snippet), 140)
			hits = append(hits, fh)
			if remaining < 64 {
				break
			}
		}
	}

	if len(hits) == 0 {
		return "", nil
	}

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
		Bytes:     usedBytes,
		At:        sp.now(),
	}
	return strings.Join(sections, "\n\n") + "\n", meta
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

func (sp *Super) recordAutoRecall(list []*Trigger, meta *AutoRecallMeta) {
	if sp == nil || meta == nil {
		return
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	cp := cloneAutoRecallMeta(meta)
	sp.lastAutoRecall = cp
	if sp.recallByTrig == nil {
		sp.recallByTrig = map[string]*AutoRecallMeta{}
	}
	if len(sp.recallByTrig) > maxTrackedRecallTriggers {
		// Evict oldest half by timestamp.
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
	for _, t := range list {
		if t != nil && t.ID != "" {
			sp.recallByTrig[t.ID] = cloneAutoRecallMeta(cp)
		}
	}
}

// LastAutoRecallMeta returns a copy of the most recent auto-recall metadata.
func (sp *Super) LastAutoRecallMeta() *AutoRecallMeta {
	if sp == nil {
		return nil
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	return cloneAutoRecallMeta(sp.lastAutoRecall)
}

func (sp *Super) consumeAutoRecallForReply(reID, topic string) *AutoRecallMeta {
	if sp == nil {
		return nil
	}
	sp.autoRecallMu.Lock()
	defer sp.autoRecallMu.Unlock()
	if reID != "" && sp.recallByTrig != nil {
		if m := sp.recallByTrig[reID]; m != nil {
			delete(sp.recallByTrig, reID)
			return cloneAutoRecallMeta(m)
		}
	}
	if sp.lastAutoRecall == nil {
		return nil
	}
	if sp.now().Sub(sp.lastAutoRecall.At) > 10*time.Minute {
		return nil
	}
	// If topic is specified, ensure the latest recall matches the topic or project.
	if t := cleanTopic(topic); t != "" && sp.lastAutoRecall.Scope != "" {
		wantTopicKey := "topic:" + strings.ToLower(t)
		if sp.lastAutoRecall.Scope != wantTopicKey && !strings.HasPrefix(sp.lastAutoRecall.Scope, "project:") {
			return nil
		}
	}
	m := cloneAutoRecallMeta(sp.lastAutoRecall)
	sp.lastAutoRecall = nil
	return m
}

// deliveryScopeContext determines the primary (scope, project, queryText) for
// a Router delivery batch so standing instructions and auto-recall can be
// injected without altering unrelated deliveries.
func (sp *Super) deliveryScopeContext(list []*Trigger, topics map[string]string) (scope, project, queryText string) {
	if sp == nil || len(list) == 0 {
		return "", "", ""
	}
	var queryParts []string
	var topic string
	for _, t := range list {
		if t == nil {
			continue
		}
		if t.Source == "chat" || t.Source == "system" || t.Source == "timer" {
			if txt := strings.TrimSpace(t.Text); txt != "" {
				queryParts = append(queryParts, txt)
			}
		}
		if topic == "" && topics != nil {
			if tp := cleanTopic(topics[t.ID]); tp != "" {
				topic = tp
			}
		}
	}
	queryText = strings.Join(queryParts, "\n")

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if topic != "" {
		scope = "topic:" + strings.ToLower(topic)
		project = sp.inferTopicProjectLocked(topic)
		return scope, project, queryText
	}
	// If no topic is set, check whether a single configured project matches
	// the only active project or explicit project reference.
	return "", "", queryText
}
