package duomu

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// Use the same predicate for the target of a link in both directions, the
// source picker and the archives used to resolve citations (aliases l and o).
const kbLiveLinkTarget = `o.status IN ('active','fading') AND o.sensitive=0
 AND (o.expire_at=0 OR o.expire_at>unixepoch())`

// kbUnblockedLink accepts a kb_links row l nobody removed.
var kbUnblockedLink = kbNotRemoved("l.from_id", "l.to_id") + kbLinkCitation.unmixed(kbLevelArchive)

// kbReadableArchive is kb_objects o on its own, kbReadableEvidence also
// covers what a project or person was generated from.
var kbReadableArchive = kbLiveLinkTarget + " AND " + kbDocumentOriginVisible
var kbReadableEvidence = kbLiveLinkTarget + " AND " + kbVisibleEvidence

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
	rows, err := q.Query(`SELECT topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at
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
		var at int64
		if err := rows.Scan(&id, &p.ID, &path, &p.Kind, &p.Text, &p.Why, &p.When, &src, &at); err != nil {
			return nil, err
		}
		if p.Sources, err = kbDecodeSourceRefs(src, at); err != nil {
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
	access, err := kbLoadSourceAccess(q, ids, refs, now)
	if err != nil {
		return nil, err
	}
	for id, v := range views {
		usable := access.refs(id)
		for _, p := range v.All {
			v.Visible = append(v.Visible, kbProjectTopicPoint(p, usable)...)
		}
		views[id] = v
	}
	return views, nil
}

// Beyond this many pairs one scan of the links is cheaper than looking each up.
const kbExcludedEdgeProbes = 2000

// kbExcludedEdges looks both directions up by primary key when the sources are
// known. Only from_id leads that key, so matching to_id alone scans the table.
// It may return unrelated edges as well.
func kbExcludedEdges(q kbQuerier, ids, refs []string) (*sql.Rows, error) {
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	if refs == nil {
		return q.Query(`WITH topic AS MATERIALIZED (SELECT value FROM json_each(?))
			SELECT from_id,to_id FROM kb_links WHERE state='excluded' AND (from_id IN topic OR to_id IN topic)`, string(idsJSON))
	}
	if len(ids)*len(refs) > kbExcludedEdgeProbes {
		return q.Query(`SELECT from_id,to_id FROM kb_links WHERE state='excluded'`)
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

// kbExcludedPairs maps each end of an excluded edge to the other. With nil refs
// it returns every exclusion of ids.
func kbExcludedPairs(q kbQuerier, ids, refs []string) (map[string]map[string]bool, error) {
	rows, err := kbExcludedEdges(q, ids, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	blocked := map[string]map[string]bool{}
	block := func(a, b string) {
		if blocked[a] == nil {
			blocked[a] = map[string]bool{}
		}
		blocked[a][b] = true
	}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		block(a, b)
		block(b, a)
	}
	return blocked, rows.Err()
}

// A contribution cannot have stronger visibility than its own upstream
// archives, including original conversations behind documents and projects.
var kbVisibleEvidence = kbDocumentOriginVisible + " AND (o.kind NOT IN ('project','person') OR " + kbDerivedVisibleSQL("o.object_id") + ")"

// A single live chat is sufficient proof. Use the actual owner row and
// both directions of the exclusion edge, never the JSON kind or a global
// “no hidden objects” flag. Everything else takes the complete check below.
var kbSingleChatProof = `(json_array_length(p.sources_json)=1 AND EXISTS (
 SELECT 1 FROM kb_objects o WHERE o.object_id=json_extract(p.sources_json,'$[0].id')
 AND o.kind='chat' AND ` + kbLiveLinkTarget + `` + kbMixBegin + ` AND o.object_id NOT IN (SELECT src FROM kb_past_merges)` + kbMixEnd + `
 AND NOT EXISTS (SELECT 1 FROM kb_links b WHERE b.from_id=p.topic_id AND b.to_id=o.object_id AND b.state='excluded')
 AND NOT EXISTS (SELECT 1 FROM kb_links b WHERE b.to_id=p.topic_id AND b.from_id=o.object_id AND b.state='excluded')))`

// Read only as far as the first supported point when deciding whether to
// show a title. Ranking uses all supported points. A point without references
// cannot be traced and stays hidden. For mixed points one visible independent candidate suffices.
// MIN picks independent evidence (-1) before a hidden source (0), then
// dependent evidence (1) when every source is visible.
var kbSupportedPoint = ` FROM kb_topic_points p WHERE p.topic_id=o.object_id
 AND (` + kbSingleChatProof + ` OR COALESCE((SELECT MIN(CASE
  WHEN ` + kbPointCitation.visible(kbLevelEvidence) + `
  THEN CASE WHEN COALESCE(r.value->>'$.evidence.text','')<>'' THEN -1 ELSE 1 END
  ELSE 0 END)
 FROM json_each(p.sources_json) r LEFT JOIN kb_objects o ON o.object_id=r.value->>'$.id'),0)<>0)`

// kbPointCitation is source r of the stored point p, as kbDecodeSourceRefs
// reads it: rows are rewritten together, so created_at is only an upper bound.
var kbPointCitation = kbCitation{"p.topic_id", "r.value->>'$.id'",
	"COALESCE(r.value->>'$.since',0)", "COALESCE(r.value->>'$.until',p.created_at)"}

const kbHasPoints = `EXISTS (SELECT 1 FROM kb_topic_points p WHERE p.topic_id=o.object_id)`

const kbHumanTopic = `(EXISTS (SELECT 1 FROM kb_note_owners WHERE object_id=o.object_id)
 OR EXISTS (SELECT 1 FROM kb_entity_meta m, json_each(m.locked_fields_json) locked
            WHERE m.object_id=o.object_id AND m.note<>'' AND locked.value='note')
 OR (o.private=0 AND EXISTS (SELECT 1 FROM search_docs d WHERE d.doc_id='kbpub:topic:'||o.object_id
       AND d.kind='kb_public' AND d.title=o.title)))`

// Older contributions, pending extractions and promoted archives do not
// require a stored point. Distinguish no lineage (NULL) from hidden lineage
// (zero); neither may show a title. Only a live contribution or pending candidate
// enters the prompt. Bare promotion links are for browsing only.
var kbTopicFallback = `(SELECT SUM(CASE WHEN refs.active AND ` + kbTopicCitation.visible(kbLevelEvidence) + `
 THEN 1 ELSE 0 END) FROM (` + kbTopicRefsSQL("o.object_id", ` AND NOT EXISTS (SELECT 1 FROM kb_generated WHERE node_id=o.object_id)
 AND NOT EXISTS (SELECT 1 FROM kb_topic_pending WHERE topic_id=o.object_id)`) + `
 ) refs LEFT JOIN kb_objects o ON o.object_id=refs.src)`

// kbTopicCitation is a row of kbTopicRefsSQL.
var kbTopicCitation = kbCitation{"refs.tid", "refs.src",
	"CASE WHEN refs.hash IS NOT NULL THEN CASE WHEN " + kbRefFresh + " THEN 9223372036854775806 ELSE 0 END ELSE refs.since END",
	"CASE WHEN refs.hash IS NULL OR NOT " + kbRefFresh + " THEN refs.until ELSE 9223372036854775806 END"}

const kbRefFresh = `EXISTS (SELECT 1 FROM kb_objects fresh WHERE fresh.object_id=refs.src AND fresh.kind IN ('chat','doc') AND fresh.input_hash=refs.hash)`

// kbTopicRefsSQL lists what a topic took from its sources apart from points,
// and what tells when. A link is refreshed without new text, so it only bounds
// the period above; hash is explained at kbGeneratedCitation.
func kbTopicRefsSQL(topic, onlyLinks string) string {
	return strings.ReplaceAll(` SELECT topic_id tid,source_id src,1 active,created_at since,created_at until,NULL hash FROM kb_topic_pending WHERE topic_id=$topic
 UNION ALL SELECT g.node_id,g.source_id,l.state='active',0,l.updated_at,g.input_hash
 FROM kb_generated g LEFT JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation='derived_from' WHERE g.node_id=$topic
 UNION ALL SELECT from_id,to_id,state='active',0,updated_at,NULL FROM kb_links WHERE from_id=$topic AND relation='derived_from'`, "$topic", topic) + onlyLinks
}

// kbGeneratedCitation is a contribution g with its link l and its source o.
// Splitting a chat replaces its input hash, so a matching one is proof that the
// text was generated afterwards. Otherwise the link bounds its age.
var kbGeneratedCitation = kbCitation{"g.node_id", "g.source_id",
	"CASE WHEN o.kind IN ('chat','doc') AND g.input_hash=o.input_hash THEN 9223372036854775806 ELSE 0 END",
	"CASE WHEN o.kind IN ('chat','doc') AND g.input_hash=o.input_hash THEN 9223372036854775806 ELSE l.updated_at END"}

var kbTopicSupport = `CASE WHEN ` + kbHasPoints + ` THEN (SELECT COUNT(*)` + kbSupportedPoint + `)
 WHEN EXISTS (SELECT 1 FROM kb_topic_pending WHERE topic_id=o.object_id)
 OR EXISTS (SELECT 1 FROM kb_generated WHERE node_id=o.object_id) THEN ` + kbTopicFallback + ` END`

var kbPointTitle = "EXISTS (SELECT 1" + kbSupportedPoint + ")"
var kbEmptyTitle = "COALESCE(" + kbTopicFallback + ",0)"
var kbTopicTitleVisible = `(o.kind<>'topic' OR CASE WHEN ` + kbHasPoints + `
 THEN ` + kbPointTitle + ` ELSE ` + kbEmptyTitle + ` END OR ` + kbHumanTopic + `)`

func kbTopicTitleAllowed(q kbDBQuerier, id string) (bool, error) {
	// A topic without points can still return partial details if point payload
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
	err := kbQueryValue(q, "SELECT "+predicate+" FROM kb_objects o WHERE o.object_id=?", []any{id}, &allowed)
	return allowed, err
}
