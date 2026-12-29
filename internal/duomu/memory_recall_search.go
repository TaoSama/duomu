package duomu

import (
	"encoding/json"
	"log"
	"strings"
)

// Exclude only the startup reading set, before applying the candidate limit.
const recallPool = `d.kind IN ('memory','dream')
 AND d.doc_id NOT IN ('memory:memory/instructions.md','memory:memory/messages.md','memory:memory/notes/index.md')
 AND (d.doc_id NOT GLOB 'memory:memory/tasks/*' OR d.doc_id GLOB 'memory:memory/tasks/done/*')`

func (sp *Super) recallMemoryByKeywords(keywords []string, project string, strict bool, skipRel string, budget int) []AutoRecallHit {
	if sp == nil || sp.db == nil || len(keywords) == 0 || budget <= 0 || (strict && project == "") {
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
	where := recallPool
	args := []any{matchExpr}
	if strict {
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
		log.Printf("memory recall query: %v", err)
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
			log.Printf("memory recall scan: %v", err)
			continue
		}
		var route struct {
			Path string `json:"path"`
			Rel  string `json:"rel"`
		}
		if err := json.Unmarshal([]byte(routeJSON), &route); err != nil {
			log.Printf("memory recall route: %v", err)
			continue
		}
		relPath := strings.TrimSpace(route.Path)
		if relPath == "" {
			relPath = strings.TrimPrefix(strings.TrimSpace(route.Rel), "memory/")
		}
		if relPath == "" || seenPath[strings.ToLower(relPath)] {
			continue
		}
		candProject := projectFromMemoryRoutePath(relPath)
		if strict && !strings.EqualFold(candProject, project) {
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
	if err := rows.Err(); err != nil {
		log.Printf("memory recall rows: %v", err)
		return nil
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
