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
func (e *kbEngine) kbSearch(ctx context.Context, query, kind string, limit int, external bool) ([]kbSearchHit, error) {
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

	sqlQ := `WITH matched AS (
			SELECT d.doc_id AS doc_id, d.kind AS kind, d.title AS title, d.body AS body,
				d.meta AS meta, d.ts AS ts, d.route_json AS route_json,
				COALESCE(json_extract(d.route_json, '$.id'), '') AS obj_id,
				bm25(search_fts, 0.0, 0.0, 3.0, 2.0, 1.0) AS score
			FROM search_fts JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid
			WHERE search_fts MATCH ? AND d.kind = ?
			AND EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=json_extract(d.route_json,'$.id')
 AND o.kind=json_extract(d.route_json,'$.kind') AND ` + kbVisibleObjectSQL + ` AND ` + kbItemIndexVisibleSQL + `
 AND (d.kind='kb_public' OR o.kind NOT IN ('person','project') OR (` + kbDerivedVisibleSQL("o.object_id") + `)))
			AND ((d.doc_id NOT LIKE 'kb:topic:%' AND d.doc_id NOT LIKE 'kbpub:topic:%')
				OR ` + kbTopicDocIdentity + `)
			AND (json_extract(d.route_json,'$.kind')<>'topic' OR EXISTS (
				SELECT 1 FROM kb_objects t
				WHERE t.object_id=json_extract(d.route_json,'$.id') AND t.kind='topic'
					AND t.title=d.title AND d.meta='' AND t.status IN ('active','fading') AND t.sensitive=0
					AND (t.expire_at=0 OR t.expire_at>?)
					AND (d.doc_id LIKE 'kb:generated:%' OR d.doc_id LIKE 'kbpub:topic:%'
						OR (d.doc_id='kb:topic:' || t.object_id AND t.output_hash NOT IN ('',?)))
			))
			AND (d.doc_id NOT LIKE 'kb:generated:%' OR EXISTS (
				SELECT 1 FROM kb_generated g JOIN kb_objects o ON o.object_id=g.source_id
				JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id
					AND l.relation='derived_from' AND l.state='active'
				WHERE g.source_id || ':' || g.node_id = substr(d.doc_id, length('kb:generated:') + 1)
					AND (json_extract(d.route_json,'$.kind')<>'topic'
						OR (g.node_id=json_extract(d.route_json,'$.id') AND g.body=d.body))
					AND ` + kbVisibleEvidence + ` AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?)
					AND NOT EXISTS (SELECT 1 FROM kb_links xl WHERE xl.state='excluded'
						AND ((xl.from_id=g.node_id AND xl.to_id=g.source_id)
							OR (xl.from_id=g.source_id AND xl.to_id=g.node_id)))
			))`
	args := []any{match, wantKind, now, kbSummaryInvalidated, now}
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
		SELECT r.doc_id, r.title, r.body, r.meta, r.ts, r.route_json, COALESCE(t.output_hash,''), COALESCE(m.note,''), COALESCE(m.locked_fields_json,'[]')
		FROM ranked r
		LEFT JOIN kb_objects t ON r.doc_id LIKE 'kb:topic:%' AND t.object_id=r.obj_id
		LEFT JOIN kb_entity_meta m ON m.object_id=t.object_id
		WHERE rn = 1 ORDER BY score ASC, ts DESC, doc_id DESC LIMIT ? OFFSET ?`
	out := []kbSearchHit{}
	// A matching document may have drifted since it was indexed. Page past
	// rejected rows so a stale prefix cannot permanently crowd out valid hits.
	for offset := 0; len(out) < limit; offset += limit {
		rows, err := e.db.QueryContext(ctx, sqlQ, append(args, limit, offset)...)
		if err != nil {
			return nil, err
		}
		type rawHit struct {
			kbSearchHit
			body, outputHash, note, locked string
		}
		var candidates []rawHit
		var topicIDs []string
		count := 0
		for rows.Next() {
			count++
			var c rawHit
			var routeJSON string
			if err := rows.Scan(&c.DocID, &c.Title, &c.body, &c.Source, &c.UpdatedAt, &routeJSON, &c.outputHash, &c.note, &c.locked); err != nil {
				rows.Close()
				return nil, err
			}
			var route kbDocRoute
			if err := json.Unmarshal([]byte(routeJSON), &route); err != nil || route.ID == "" {
				continue
			}
			c.ID, c.Kind = route.ID, route.Kind
			if c.DocID == "kb:topic:"+c.ID {
				if kbHash(c.body) != c.outputHash {
					continue
				}
				topicIDs = append(topicIDs, c.ID)
			}
			candidates = append(candidates, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		views, err := kbLoadTopicViews(e.db, topicIDs, now)
		if err != nil {
			return nil, err
		}
		for _, c := range candidates {
			if c.DocID == "kb:topic:"+c.ID {
				view := views[c.ID]
				meta := kbEntityMeta{Note: c.note}
				if c.note != "" && json.Unmarshal([]byte(c.locked), &meta.LockedFields) != nil {
					continue
				}
				body, _, err := kbTopicCurrentBody(e.db, &kbObject{ID: c.ID, Title: c.Title}, meta, view.All, view.Visible)
				if err != nil {
					return nil, err
				}
				if body != c.body {
					continue
				}
			}
			c.Snippet = kbSnippet(c.body, q)
			out = append(out, c.kbSearchHit)
			if len(out) >= limit {
				break
			}
		}
		if count < limit {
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
