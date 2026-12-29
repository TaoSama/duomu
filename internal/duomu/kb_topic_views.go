package duomu

import (
	"database/sql"
	"encoding/json"
	"slices"
)

// Use the same predicate for the target of a link in both directions, the
// source picker and the archives used to resolve citations (aliases l and o).
const kbLiveLinkTarget = `o.status IN ('active','fading') AND o.sensitive=0
 AND (o.expire_at=0 OR o.expire_at>unixepoch())`
const kbUnblockedLink = `NOT EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded'
 AND ((x.from_id=l.from_id AND x.to_id=l.to_id) OR (x.from_id=l.to_id AND x.to_id=l.from_id)))`

type kbTopicView struct {
	All, Visible []kbStoredTopicPoint
}

// kbLoadTopicViews reads only the page's points and their cited archives.
// Point order is part of the summary hash, including ties within a batch.
func kbLoadTopicViews(q kbDBQuerier, ids []string, now int64) (map[string]kbTopicView, error) {
	views := make(map[string]kbTopicView, len(ids))
	if len(ids) == 0 {
		return views, nil
	}
	rows, err := q.Query(`SELECT topic_id,point_id,path_json,kind,text,why,when_day,sources_json
 FROM kb_topic_points WHERE topic_id IN (`+placeholders(len(ids))+`)
 ORDER BY topic_id,created_at,point_id`, idsToAny(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[string]bool{}
	for rows.Next() {
		var id, path, src string
		var p kbStoredTopicPoint
		if err := rows.Scan(&id, &p.ID, &path, &p.Kind, &p.Text, &p.Why, &p.When, &src); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(src), &p.Sources); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(path), &p.Path); err != nil {
			return nil, err
		}
		v := views[id]
		v.All = append(v.All, p)
		views[id] = v
		for _, s := range p.Sources {
			refs[s.ID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	live, blocked, err := kbSourceSets(q, ids, refs, now)
	if err != nil {
		return nil, err
	}
	for id, v := range views {
		for _, p := range v.All {
			v.Visible = append(v.Visible, kbProjectTopicPoint(p, live, blocked[id])...)
		}
		views[id] = v
	}
	return views, nil
}

// kbExcludedEdges looks both directions up by primary key when the sources are
// known. Only from_id leads that key, so matching to_id alone scans the table.
func kbExcludedEdges(q kbQuerier, ids, refs []string) (*sql.Rows, error) {
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	if refs == nil {
		return q.Query(`WITH topic AS MATERIALIZED (SELECT value FROM json_each(?))
			SELECT from_id,to_id FROM kb_links WHERE state='excluded' AND (from_id IN topic OR to_id IN topic)`, string(idsJSON))
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return nil, err
	}
	return q.Query(`WITH topic AS MATERIALIZED (SELECT value FROM json_each(?)), src AS MATERIALIZED (SELECT value FROM json_each(?))
		SELECT from_id,to_id FROM kb_links WHERE state='excluded' AND from_id IN topic AND to_id IN src
		UNION ALL SELECT from_id,to_id FROM kb_links WHERE state='excluded' AND from_id IN src AND to_id IN topic`,
		string(idsJSON), string(refsJSON))
}

// kbSourceSets reports which refs are readable and which edges are excluded.
// With nil refs it returns every exclusion of ids.
func kbSourceSets(q kbQuerier, ids []string, refs map[string]bool, now int64) (map[string]bool, map[string]map[string]bool, error) {
	live := make(map[string]bool, len(refs))
	blocked := make(map[string]map[string]bool)
	var keys []string
	if refs != nil {
		keys = make([]string, 0, len(refs))
	}
	for id := range refs {
		keys = append(keys, id)
	}
	for chunk := range slices.Chunk(keys, 500) {
		rows, err := q.Query(`SELECT object_id FROM kb_objects o WHERE object_id IN (`+placeholders(len(chunk))+`)
 AND status IN ('active','fading') AND sensitive=0 AND (expire_at=0 OR expire_at>?) AND `+kbVisibleEvidence, idsToAny(chunk, now)...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, err
			}
			live[id] = true
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	rows, err := kbExcludedEdges(q, ids, keys)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	block := func(a, b string) {
		if blocked[a] == nil {
			blocked[a] = map[string]bool{}
		}
		blocked[a][b] = true
	}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, nil, err
		}
		block(a, b)
		block(b, a)
	}
	return live, blocked, rows.Err()
}

// A contribution cannot have stronger visibility than its own upstream
// archives, including original conversations behind documents and projects.
var kbVisibleEvidence = kbDocumentOriginVisible + " AND (o.kind NOT IN ('project','person') OR " + kbDerivedVisibleSQL("o.object_id") + ")"

// A single live chat is sufficient proof. Use the actual owner row and
// both directions of the exclusion edge, never the JSON kind or a global
// “no hidden objects” flag. Everything else takes the complete check below.
const kbSingleChatProof = `(json_array_length(p.sources_json)=1 AND EXISTS (
 SELECT 1 FROM kb_objects o WHERE o.object_id=json_extract(p.sources_json,'$[0].id')
 AND o.kind='chat' AND ` + kbLiveLinkTarget + `
 AND NOT EXISTS (SELECT 1 FROM kb_links b WHERE b.from_id=p.topic_id AND b.to_id=o.object_id AND b.state='excluded')
 AND NOT EXISTS (SELECT 1 FROM kb_links b WHERE b.to_id=p.topic_id AND b.from_id=o.object_id AND b.state='excluded')))`

// Read only as far as the first supported point when deciding whether to
// show a title. Ranking uses all supported points. A manual point has no
// references. For mixed points one visible independent candidate suffices.
// MIN picks independent evidence (-1) before a hidden source (0), then
// dependent evidence (1) when every source is visible.
var kbSupportedPoint = ` FROM kb_topic_points p WHERE p.topic_id=o.object_id
 AND (` + kbSingleChatProof + ` OR COALESCE((SELECT MIN(CASE
  WHEN ` + kbLiveLinkTarget + ` AND ` + kbVisibleEvidence + `
   AND NOT EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded'
     AND ((x.from_id=p.topic_id AND x.to_id=o.object_id)
       OR (x.from_id=o.object_id AND x.to_id=p.topic_id)))
  THEN CASE WHEN COALESCE(r.value->>'$.evidence.text','')<>'' THEN -1 ELSE 1 END
  ELSE 0 END)
 FROM json_each(p.sources_json) r LEFT JOIN kb_objects o ON o.object_id=r.value->>'$.id'),1)<>0)`

const kbHasPoints = `EXISTS (SELECT 1 FROM kb_topic_points p WHERE p.topic_id=o.object_id)`

const kbHumanTopic = `(EXISTS (SELECT 1 FROM kb_note_owners WHERE object_id=o.object_id)
 OR EXISTS (SELECT 1 FROM kb_entity_meta m, json_each(m.locked_fields_json) locked
            WHERE m.object_id=o.object_id AND m.note<>'' AND locked.value='note')
 OR (o.private=0 AND EXISTS (SELECT 1 FROM search_docs d WHERE d.doc_id='kbpub:topic:'||o.object_id
       AND d.kind='kb_public' AND d.title=o.title)))`

// Older contributions, pending extractions and promoted archives do not
// require a stored point. Distinguish no lineage (an empty folder) from
// hidden lineage (zero). Only a live contribution or pending candidate
// enters the prompt. Bare promotion links are for browsing only.
var kbTopicFallback = `(SELECT SUM(CASE WHEN refs.active AND ` + kbLiveLinkTarget + `
 AND ` + kbVisibleEvidence + ` AND NOT EXISTS (
 SELECT 1 FROM kb_links b WHERE b.state='excluded'
 AND ((b.from_id=refs.tid AND b.to_id=refs.src) OR (b.from_id=refs.src AND b.to_id=refs.tid)))
 THEN 1 ELSE 0 END) FROM (
 SELECT topic_id tid,source_id src,1 active FROM kb_topic_pending WHERE topic_id=o.object_id
 UNION ALL SELECT g.node_id,g.source_id,EXISTS (SELECT 1 FROM kb_links l
 WHERE l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation='derived_from' AND l.state='active')
 FROM kb_generated g WHERE g.node_id=o.object_id
 UNION ALL SELECT from_id,to_id,state='active' FROM kb_links WHERE from_id=o.object_id AND relation='derived_from'
 AND NOT EXISTS (SELECT 1 FROM kb_generated WHERE node_id=o.object_id)
 AND NOT EXISTS (SELECT 1 FROM kb_topic_pending WHERE topic_id=o.object_id)
 ) refs LEFT JOIN kb_objects o ON o.object_id=refs.src)`

var kbTopicSupport = `CASE WHEN ` + kbHasPoints + ` THEN (SELECT COUNT(*)` + kbSupportedPoint + `)
 WHEN EXISTS (SELECT 1 FROM kb_topic_pending WHERE topic_id=o.object_id)
 OR EXISTS (SELECT 1 FROM kb_generated WHERE node_id=o.object_id) THEN ` + kbTopicFallback + ` END`

var kbPointTitle = "EXISTS (SELECT 1" + kbSupportedPoint + ")"
var kbEmptyTitle = "COALESCE(" + kbTopicFallback + ",1)"
var kbTopicTitleVisible = `(o.kind<>'topic' OR CASE WHEN ` + kbHasPoints + `
 THEN ` + kbPointTitle + ` ELSE ` + kbEmptyTitle + ` END OR ` + kbHumanTopic + `)`

func kbTopicTitleAllowed(q kbDBQuerier, id string) (bool, error) {
	// An empty folder can still return partial details if point payload
	// columns are unavailable. Recheck the branch inside the final query
	// so a concurrent first insertion cannot authorize a hidden title.
	var hasPoints bool
	if err := q.QueryRow("SELECT EXISTS (SELECT 1 FROM kb_topic_points WHERE topic_id=?)", id).Scan(&hasPoints); err != nil {
		return false, err
	}
	predicate := kbTopicTitleVisible
	if !hasPoints {
		predicate = "(NOT " + kbHasPoints + " AND (" + kbEmptyTitle + " OR " + kbHumanTopic + "))"
	}
	var allowed bool
	err := q.QueryRow("SELECT "+predicate+" FROM kb_objects o WHERE o.object_id=?", id).Scan(&allowed)
	return allowed, err
}
