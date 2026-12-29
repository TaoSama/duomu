package duomu

import (
	"log"
	"math"
	"path"
	"sort"
	"strings"
)

// Document frequency is local to eligible memory. Shared FTS scores include
// other kinds, so tiny indexes can have near-zero BM25 even for exact matches.
const (
	recallHitLimit       = 2
	recallCandidateLimit = 12
	recallMaxBigramDF    = 0.15
	recallMaxWordDF      = 0.25
	recallRareDF         = 0.05
	recallSmallCorpus    = 10
	recallNoteTitleScore = 4.0
	recallNoteRareScore  = 6.0
	recallTaskScore      = 6.5
	recallNoteWeight     = 3.0 // sum of natural-log inverse document frequencies
	recallTaskWeight     = 4.5
	recallMinMatches     = 2
	recallBoostScale     = 4.0 // +0.8 for notes, -1 for archived tasks
	recallPool           = `d.kind='memory' AND ((d.doc_id GLOB 'memory:memory/notes/*.md' AND d.doc_id!='memory:memory/notes/index.md') OR d.doc_id GLOB 'memory:memory/tasks/done/*.md')`
)

type recallTerm struct {
	word   string
	weight float64
	rare   bool
}

func (sp *Super) recallTerms(keywords []string, where string, args []any) ([]recallTerm, string, bool, error) {
	var n int
	if err := sp.db.QueryRow("SELECT count(*) FROM search_docs d WHERE "+where, args...).Scan(&n); err != nil || n == 0 {
		return nil, "", false, err
	}
	stmt, err := sp.db.Prepare(`SELECT count(*) FROM search_fts JOIN search_docs d NOT INDEXED ON d.id=search_fts.rowid WHERE search_fts MATCH ? AND ` + where)
	if err != nil {
		return nil, "", false, err
	}
	defer stmt.Close()
	var terms []recallTerm
	var clauses []string
	for _, word := range keywords {
		expr, groups := buildFTSQuery(word)
		if expr == "" {
			continue
		}
		var df int
		if err := stmt.QueryRow(append([]any{expr}, args...)...).Scan(&df); err != nil {
			return nil, "", false, err
		}
		bigram := groups[0].cjk && len([]rune(word)) == 2
		ceiling := recallMaxWordDF
		if bigram {
			ceiling = recallMaxBigramDF
		}
		if df == 0 || df > max(1, int(float64(n)*ceiling)) {
			continue
		}
		weight := math.Log(float64(max(n, recallSmallCorpus)) / float64(df))
		rare := !bigram && df <= max(1, int(float64(n)*recallRareDF)) && len([]rune(word)) >= 3
		terms = append(terms, recallTerm{word, weight, rare})
		clauses = append(clauses, "("+expr+")")
	}
	sort.SliceStable(terms, func(i, j int) bool { return terms[i].weight > terms[j].weight })
	return terms, strings.Join(clauses, " OR "), n < recallSmallCorpus, nil
}

// Choose the rarest body match as the excerpt anchor.
func recallAnchor(terms []recallTerm, rel, title, body string, score float64, small bool) string {
	stem := strings.TrimSuffix(path.Base(rel), ".md")
	heading := title + " " + stem
	var anchor, first string
	var count int
	var weight float64
	var headed, rare, identifier bool
	for _, term := range terms {
		h := wholeWordContains(heading, term.word)
		b := wholeWordContains(body, term.word)
		if !h && !b {
			continue
		}
		if first == "" {
			first = term.word
		}
		if b && anchor == "" {
			anchor = term.word
		}
		count++
		weight += term.weight
		headed = headed || h
		rare = rare || term.rare
		identifier = identifier || term.rare && (strings.EqualFold(stem, term.word) || h && strings.ContainsAny(term.word, "-_"))
	}
	if anchor == "" {
		anchor = first
	}
	if strings.HasPrefix(rel, "tasks/done/") {
		if identifier || count >= recallMinMatches && (headed || rare) && score >= recallTaskScore && weight >= recallTaskWeight {
			return anchor
		}
	} else if count >= recallMinMatches && weight >= recallNoteWeight || headed && score >= recallNoteTitleScore || rare && (small || score >= recallNoteRareScore) {
		return anchor
	}
	return ""
}

func (sp *Super) recallMemoryByKeywords(keywords []string, project string, strict bool, skipRel string, budget int) []AutoRecallHit {
	if sp == nil || sp.db == nil || len(keywords) == 0 || budget <= 0 || (strict && project == "") {
		return nil
	}
	where := recallPool
	var args []any
	if strict {
		where += " AND LOWER(d.project)=LOWER(?)"
		args = append(args, project)
	}
	terms, expr, small, err := sp.recallTerms(keywords, where, args)
	if err != nil {
		log.Printf("memory recall frequencies: %v", err)
		return nil
	}
	if len(terms) == 0 {
		return nil
	}
	qSQL := `SELECT d.doc_id,d.title,d.body,-bm25(search_fts,0.0,0.0,3.0,2.0,1.0) AS score
 FROM search_fts JOIN search_docs d NOT INDEXED ON d.id=search_fts.rowid
 WHERE search_fts MATCH ? AND ` + where + `
 ORDER BY (score + d.boost * ?) DESC,d.ts DESC,d.doc_id LIMIT ?`
	args = append(append([]any{expr}, args...), recallBoostScale, recallCandidateLimit)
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
		var docID, title, body string
		var score float64
		if err := rows.Scan(&docID, &title, &body, &score); err != nil {
			log.Printf("memory recall scan: %v", err)
			return nil
		}
		relPath := strings.TrimPrefix(docID, "memory:memory/")
		if relPath == "" || seenPath[strings.ToLower(relPath)] {
			continue
		}
		candProject := projectFromMemoryRoutePath(relPath)
		if strict && !strings.EqualFold(candProject, project) {
			continue
		}
		matchedTerm := recallAnchor(terms, relPath, title, body, score, small)
		if matchedTerm == "" {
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
		if len(hits) >= recallHitLimit {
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
