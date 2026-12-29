package duomu

import (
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

func kbSourceSets(q kbQuerier, ids []string, refs map[string]bool, now int64) (map[string]bool, map[string]map[string]bool, error) {
	live := make(map[string]bool, len(refs))
	blocked := make(map[string]map[string]bool)
	keys := make([]string, 0, len(refs))
	for id := range refs {
		keys = append(keys, id)
	}
	for chunk := range slices.Chunk(keys, 500) {
		rows, err := q.Query(`SELECT object_id FROM kb_objects WHERE object_id IN (`+placeholders(len(chunk))+`)
 AND status IN ('active','fading') AND sensitive=0 AND (expire_at=0 OR expire_at>?)`, idsToAny(chunk, now)...)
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
	in := placeholders(len(ids))
	rows, err := q.Query(`SELECT from_id,to_id FROM kb_links WHERE state='excluded'
 AND (from_id IN (`+in+`) OR to_id IN (`+in+`))`, append(idsToAny(ids), idsToAny(ids)...)...)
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
