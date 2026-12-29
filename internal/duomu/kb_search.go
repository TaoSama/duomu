package duomu

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// kbSearchHit is one sanitized search result handed to a browser or agent.
// ID is always the real kb_objects.object_id (parsed from route JSON), so the
// value can be fed straight back into `kb show`; DocID is the internal index
// id and is exposed separately for debugging only.
type kbSearchHit struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	Source    string `json:"source,omitempty"`
	DocID     string `json:"doc_id,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

// kbDocRoute is the route payload embedded in every KB search document.
type kbDocRoute struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Source string `json:"source"`
}

// kbSearch runs a full-text query against the KB index. Internal callers read
// the kb kind; external callers are forced onto the sanitized kb_public kind,
// so a word that only exists in private raw material can never match.
// Per-message documents are deduplicated to their owning object so the caller
// always receives IDs that resolve via `kb show`.
func (e *kbEngine) kbSearch(_ context.Context, query, kind string, limit int, external bool) ([]kbSearchHit, error) {
	if limit <= 0 || limit > kbSearchDefaultLimit {
		limit = kbSearchDefaultLimit
	}
	wantKind := searchKindKB
	if external {
		wantKind = searchKindKBPublic
	}
	q := strings.TrimSpace(query)
	match, _ := buildFTSQuery(q)
	if match == "" {
		return []kbSearchHit{}, nil
	}
	// Object-level dedup happens inside SQL. Two CTEs split the FTS work from
	// the window work: the first CTE owns the single MATCH and computes bm25
	// there (FTS5 only accepts bm25() in the statement that directly reads the
	// FTS table), the second CTE ranks the matched documents per route object.
	// Keeping every matched document (rather than filtering by the object's
	// global max ts) preserves older per-message hits past the 64KiB aggregate
	// cap and stops one same-second batch from consuming the whole LIMIT.
	now := e.clock().Unix()
	fetchLimit := max(limit*3, limit+20)
	sqlQ := `WITH matched AS (
			SELECT d.doc_id AS doc_id, d.kind AS kind, d.title AS title, d.body AS body,
				d.meta AS meta, d.ts AS ts, d.route_json AS route_json,
				COALESCE(json_extract(d.route_json, '$.id'), '') AS obj_id,
				bm25(search_fts, 0.0, 0.0, 3.0, 2.0, 1.0) AS score
			FROM search_fts JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid
			WHERE search_fts MATCH ? AND d.kind = ?
			AND COALESCE(json_extract(d.route_json, '$.id'), '') NOT IN (
				SELECT object_id FROM kb_objects WHERE status=?
			)
			AND (d.doc_id NOT LIKE 'kb:topic:%' AND d.doc_id NOT LIKE 'kbpub:topic:%' OR EXISTS (
				SELECT 1 FROM kb_objects t
				WHERE t.object_id = COALESCE(json_extract(d.route_json, '$.id'), '')
					AND t.kind='topic' AND t.status IN ('active','fading') AND t.sensitive=0
					AND (t.expire_at=0 OR t.expire_at>?) AND t.output_hash<>?
			))
			AND (d.doc_id NOT LIKE 'kb:generated:%' OR EXISTS (
				SELECT 1 FROM kb_generated g JOIN kb_objects o ON o.object_id=g.source_id
				JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id
					AND l.relation='derived_from' AND l.state='active'
				WHERE g.source_id || ':' || g.node_id = substr(d.doc_id, length('kb:generated:') + 1)
					AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?)
					AND NOT EXISTS (SELECT 1 FROM kb_links xl WHERE xl.state='excluded'
						AND ((xl.from_id=g.node_id AND xl.to_id=g.source_id)
							OR (xl.from_id=g.source_id AND xl.to_id=g.node_id)))
			))`
	args := []any{match, wantKind, kbObjectTrashed, now, kbSummaryInvalidated, now}
	if external {
		sqlQ += ` AND EXISTS (SELECT 1 FROM kb_objects o WHERE
			o.object_id=json_extract(d.route_json, '$.id') AND ` + kbPublicVisibility + `)`
	}
	if kind != "" {
		sqlQ += ` AND json_extract(d.route_json, '$.kind') = ?`
		args = append(args, kind)
	}
	sqlQ += `), ranked AS (
			SELECT doc_id, kind, title, body, meta, ts, route_json, obj_id, score,
				row_number() OVER (
					PARTITION BY obj_id ORDER BY score ASC, ts DESC, doc_id DESC
				) AS rn
			FROM matched
		)
		SELECT doc_id, kind, title, body, meta, ts, route_json
		FROM ranked WHERE rn = 1
		ORDER BY score ASC, ts DESC LIMIT ?`
	args = append(args, fetchLimit)
	rows, err := e.db.Query(sqlQ, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type rawHit struct {
		docID, docKind, title, body, meta string
		ts                                int64
		route                             kbDocRoute
	}
	var candidates []rawHit
	seenObjects := map[string]bool{}
	for rows.Next() {
		var docID, docKind, title, body, meta, routeJSON string
		var ts int64
		if err := rows.Scan(&docID, &docKind, &title, &body, &meta, &ts, &routeJSON); err != nil {
			return nil, err
		}
		var route kbDocRoute
		if err := json.Unmarshal([]byte(routeJSON), &route); err != nil || route.ID == "" {
			// A doc without a resolvable object cannot satisfy show; skip it
			// rather than returning an ID that 404s.
			continue
		}
		if seenObjects[route.ID] {
			continue // collapse per-message docs to one object-level hit
		}
		seenObjects[route.ID] = true
		candidates = append(candidates, rawHit{
			docID: docID, docKind: docKind, title: title, body: body, meta: meta, ts: ts, route: route,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := []kbSearchHit{}
	for _, c := range candidates {
		if c.route.Kind == kbKindTopic {
			stale, err := e.kbTopicDerivedStaleByID(c.route.ID, now)
			if err != nil {
				return nil, err
			}
			if stale {
				continue
			}
		}
		out = append(out, kbSearchHit{
			ID:        c.route.ID,
			Kind:      c.route.Kind,
			Title:     c.title,
			Snippet:   kbSnippet(c.body, q),
			Source:    c.meta,
			DocID:     c.docID,
			UpdatedAt: c.ts,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

var (
	kbSnippetParenRefRe  = regexp.MustCompile(`[（(]\s*(?:projects|chats|docs|topics|people)/(?:auto-[a-z]+-|ext-)[A-Za-z0-9_./-]+(?:[，,][^）)]*)?[）)]`)
	kbSnippetBracketIDRe = regexp.MustCompile(`\[(?:ext-[A-Za-z0-9_-]+|auto-(?:project|topic|person|item)-[A-Za-z0-9_-]+)\]`)
	kbSnippetBareIDRe    = regexp.MustCompile(`\b(?:projects|chats|docs|topics|people)/(?:auto-[a-z]+-|ext-)[A-Za-z0-9_./-]+\b|\b(?:ext-[a-z]+-[A-Za-z0-9_-]{8,}|auto-(?:project|topic|person|item)-[A-Za-z0-9_-]{6,})\b`)
	kbSnippetMDHeadingRe = regexp.MustCompile(`(?m)^\s*#{1,6}\s+`)
	kbSnippetMDBulletRe  = regexp.MustCompile(`(?m)^\s*[-*+]\s+`)
)

// kbSanitizeSnippet removes raw internal paths/IDs and Markdown syntax so
// search previews read as plain text.
func kbSanitizeSnippet(body string) string {
	s := kbSnippetParenRefRe.ReplaceAllString(body, "")
	s = kbSnippetBracketIDRe.ReplaceAllString(s, "")
	s = kbSnippetBareIDRe.ReplaceAllString(s, "")
	s = kbSnippetMDHeadingRe.ReplaceAllString(s, "")
	s = kbSnippetMDBulletRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.Join(strings.Fields(s), " ")
}

// kbSnippet clips a body around the first matched term for a quiet preview.
// All positioning happens in rune space: strings.Index returns a byte offset,
// and feeding it straight into a []rune slice panics on multi-byte text.
func kbSnippet(body, query string) string {
	body = kbSanitizeSnippet(body)
	const maxRunes = 140
	runes := []rune(body)
	if len(runes) <= maxRunes {
		return body
	}
	start := 0
	if fields := strings.Fields(query); len(fields) > 0 {
		low := strings.ToLower(body)
		if byteIdx := strings.Index(low, strings.ToLower(fields[0])); byteIdx >= 0 {
			runeIdx := utf8.RuneCountInString(low[:byteIdx])
			start = max(0, runeIdx-30)
		}
	}
	end := min(len(runes), start+maxRunes)
	return string(runes[start:end])
}
