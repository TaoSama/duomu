package duomu

import (
	"log"
	"math"
	"sort"
	"strings"
)

const (
	recallHitLimit       = 2
	recallCandidateLimit = 24   // rerank a wider shortlist before applying the output cap
	recallMaxBigramDF    = 0.03 // two-rune words are particularly prone to accidental matches
	recallMaxWordDF      = 0.10
	recallRareDF         = 0.02 // single-term exception only for rare, intact names
	recallSmallCorpus    = 10   // floor for inverse frequency on tiny indexes
	recallBoostScale     = 4.0  // prefer notes to archived tasks in the FTS shortlist
	recallPool           = `d.kind='memory' AND ((d.doc_id GLOB 'memory:memory/notes/*.md' AND d.doc_id!='memory:memory/notes/index.md') OR d.doc_id GLOB 'memory:memory/tasks/done/*.md')`
)

type recallTerm struct {
	recallKeyword
	weight float64
	rare   bool
}

func (sp *Super) recallTerms(keywords []recallKeyword, where string, args []any) ([]recallTerm, string, error) {
	var n int
	if err := sp.db.QueryRow("SELECT count(*) FROM search_docs d WHERE "+where, args...).Scan(&n); err != nil || n == 0 {
		return nil, "", err
	}
	stmt, err := sp.db.Prepare(`SELECT count(*) FROM search_fts JOIN search_docs d NOT INDEXED ON d.id=search_fts.rowid WHERE search_fts MATCH ? AND ` + where)
	if err != nil {
		return nil, "", err
	}
	defer stmt.Close()
	var terms []recallTerm
	var clauses []string
	for _, keyword := range keywords {
		word := keyword.word
		expr, groups := buildFTSQuery(word)
		if expr == "" {
			continue
		}
		var df int
		if err := stmt.QueryRow(append([]any{expr}, args...)...).Scan(&df); err != nil {
			return nil, "", err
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
		rare := !keyword.fragment && df <= max(1, int(float64(n)*recallRareDF)) && len([]rune(word)) >= recallMinEntityRunes
		terms = append(terms, recallTerm{keyword, weight, rare})
		clauses = append(clauses, "("+expr+")")
	}
	sort.SliceStable(terms, func(i, j int) bool { return terms[i].weight > terms[j].weight })
	return terms, strings.Join(clauses, " OR "), nil
}

func (sp *Super) recallMemoryByKeywords(q recallQuery, project string, strict bool, skipRel string, budget int) []AutoRecallHit {
	if sp == nil || sp.db == nil || len(q.terms) == 0 || budget <= 0 || (strict && project == "") {
		return nil
	}
	where := recallPool
	var args []any
	if strict {
		where += " AND LOWER(d.project)=LOWER(?)"
		args = append(args, project)
	}
	terms, expr, err := sp.recallTerms(q.terms, where, args)
	if err != nil {
		log.Printf("memory recall frequencies: %v", err)
		return nil
	}
	if len(terms) == 0 {
		return nil
	}
	qSQL := `SELECT d.doc_id,d.title,d.body,d.ts,d.boost,-bm25(search_fts,0.0,0.0,3.0,2.0,1.0) AS score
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

	var candidates []recallCandidate
	seenPath := map[string]bool{}
	if skipRel != "" {
		seenPath[strings.ToLower(skipRel)] = true
	}
	for rows.Next() {
		var docID, title, body string
		var score, boost float64
		var ts int64
		if err := rows.Scan(&docID, &title, &body, &ts, &boost, &score); err != nil {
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
		c := rankRecallTopic(terms, relPath, title, body)
		if c.anchor == "" {
			continue
		}
		c.mtime = ts
		c.boost = boost
		c.body = body
		seenPath[strings.ToLower(relPath)] = true
		kind := "memory"
		switch {
		case candProject != "" && project != "" && strings.EqualFold(candProject, project):
			kind = "same_project"
		case candProject != "" && project != "":
			kind = "cross_project"
		}
		c.hit = AutoRecallHit{Path: relPath, Title: title, Kind: kind, Project: candProject, Size: int64(len(body))}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		log.Printf("memory recall rows: %v", err)
		return nil
	}
	return sp.selectRecall(q, candidates, budget)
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
			// Preserve a date already present in the source when the matching
			// paragraph does not include it. Do not synthesize a timestamp.
			if stamp := recallDocDate.FindString(clean); stamp != "" && !recallDocDate.MatchString(block) {
				block = stamp + "\n" + block
			}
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
