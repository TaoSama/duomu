package duomu

import (
	"context"
	"database/sql"
	"strings"
)

// Matching text cannot prove that a merged note is still safe. An independent
// projection can have exactly the same text and count as the original.
func kbTopicHasHiddenPoints(all, visible []kbStoredTopicPoint) bool {
	if len(all) != len(visible) {
		return true
	}
	for _, p := range visible {
		if p.projected {
			return true
		}
	}
	return false
}

func kbTopicNoteHidden(meta kbEntityMeta, all, visible []kbStoredTopicPoint, legacy bool) bool {
	return meta.Note != "" && !meta.isLocked("note") && (legacy || kbTopicHasHiddenPoints(all, visible))
}

// kbTopicCurrentBody renders from current evidence, never from summary.md or FTS.
// Before point-level storage, each kb_generated contribution owned a distinct
// source. Use the same filtered window as the map and keep its links intact.
func kbTopicCurrentBody(q kbDBQuerier, topic *kbObject, meta kbEntityMeta, all, visible []kbStoredTopicPoint) (body string, legacy bool, err error) {
	if len(all) == 0 {
		if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM kb_generated WHERE node_id=?)", topic.ID).Scan(&legacy); err != nil {
			return "", false, err
		}
		if legacy {
			body, err = kbGeneratedSummaryWith(q, topic.ID)
			if err == nil && meta.isLocked("note") && strings.TrimSpace(meta.Note) != "" {
				body = strings.TrimSpace(meta.Note + "\n\n" + body)
			}
			return body, true, err
		}
	}
	if kbTopicNoteHidden(meta, all, visible, false) {
		meta.Note = ""
	}
	body, err = renderKBTopicPointsSummary(topic.Title, meta.Note, visible)
	return body, false, err
}

// kbTopicSummary returns the summary and note from the same visibility decision.
// An unverified automatic note must never be added back to a clean rendering.
func kbTopicSummary(q kbDBQuerier, topic *kbObject, now int64) (string, kbEntityMeta, error) {
	if topic.Sensitive || (topic.Status != kbObjectActive && topic.Status != kbObjectFading) || (topic.ExpireAt > 0 && topic.ExpireAt <= now) {
		return "", kbEntityMeta{}, nil
	}
	meta, err := kbReadMeta(q, topic)
	if err != nil {
		return "", kbEntityMeta{}, err
	}
	views, err := kbLoadTopicViews(q, []string{topic.ID}, now)
	if err != nil {
		return "", kbEntityMeta{}, err
	}
	view := views[topic.ID]
	body, legacy, err := kbTopicCurrentBody(q, topic, meta, view.All, view.Visible)
	if err != nil {
		return "", kbEntityMeta{}, err
	}
	if kbTopicNoteHidden(meta, view.All, view.Visible, legacy) {
		meta.Note = ""
	} else if !meta.isLocked("note") && meta.Note != "" && topic.OutputHash != kbHash(body) {
		meta.Note = ""
		if !legacy {
			body, err = renderKBTopicPointsSummary(topic.Title, "", view.Visible)
		}
	}
	if !legacy && len(view.Visible) == 0 && strings.TrimSpace(meta.Note) == "" {
		return "", meta, nil
	}
	return body, meta, err
}

func kbIndexTopicBodyTx(ctx context.Context, tx *sql.Tx, topic *kbObject, body string, index bool, now int64) error {
	if !index {
		removed, err := deleteSearchDoc(tx, "kb:topic:"+topic.ID)
		if err != nil {
			return err
		}
		if removed {
			if _, err := bumpSearchDeleteGenTx(tx); err != nil {
				return err
			}
		}
	} else {
		doc := searchDoc{DocID: "kb:topic:" + topic.ID, Kind: searchKindKB, Title: topic.Title, Body: body, TS: now, RouteJSON: kbRouteJSON(topic, kbEvent{})}.withHash()
		if err := upsertSearchDoc(tx, doc); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE kb_objects SET output_hash=? WHERE object_id=?", kbHash(body), topic.ID)
	return err
}

// Older merges reassigned route_json.id without changing the doc ID or text.
// Reject those documents before ranking, including when their owner is trashed.
const kbTopicDocIdentity = `(json_extract(d.route_json,'$.kind')='topic' AND
 ((d.doc_id='kb:topic:' || json_extract(d.route_json,'$.id') AND d.kind='kb')
 OR (d.doc_id='kbpub:topic:' || json_extract(d.route_json,'$.id') AND d.kind='kb_public')))`

// kbDocIdentity ties a search document to the archive it is filed under. Only
// lines of folded chats and documents may be answered by another archive: a
// profile's text belongs to the inputs it was generated from. Contributions are
// checked against their own row.
const kbDocIdentity = `(d.doc_id GLOB 'kb:generated:*'
 OR d.doc_id=CASE d.kind WHEN 'kb' THEN 'kb:' ELSE 'kbpub:' END||json_extract(d.route_json,'$.kind')||':'||json_extract(d.route_json,'$.id')
 OR (d.kind='kb' AND json_extract(d.route_json,'$.kind') IN ('chat','doc') AND d.doc_id GLOB 'kb:'||json_extract(d.route_json,'$.kind')||':*'))`

func (in *kbIngest) removeMisroutedTopicDocs() error {
	tx, err := in.engine.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := kbStringColumn(tx.Query(`SELECT d.doc_id FROM search_docs d
 WHERE (d.doc_id GLOB 'kb:topic:*' OR d.doc_id GLOB 'kbpub:topic:*')
 AND NOT COALESCE(` + kbTopicDocIdentity + `,0)`))
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := deleteSearchDoc(tx, id); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		if _, err := bumpSearchDeleteGenTx(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}
