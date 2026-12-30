package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"slices"
	"strconv"
)

// kbReturnArrivalsTx hands lines that reached a folded archive while it was
// merged back to it. They were filed under the holder, and the manifest only
// lists what had been there before.
func (in *kbIngest) kbReturnArrivalsTx(tx *sql.Tx, holders []*kbObject, merged *kbObject, since, until int64) error {
	if !kbRawKinds[merged.Kind] {
		return nil
	}
	holder := holders[len(holders)-1]
	// An archive folded further on has no lines of its own to rebuild its search
	// entry from. The entry still quotes everything and returns with the archive.
	for _, inner := range holders[:len(holders)-1] {
		if _, err := deleteSearchDoc(tx, "kb:"+inner.Kind+":"+inner.ID); err != nil {
			return err
		}
	}
	events, err := storedKBEventsForObject(tx, holder.ID)
	if err != nil {
		return err
	}
	var arrivals []kbEvent
	refs := map[[2]string]bool{}
	owners := map[string]string{}
	for _, ev := range events {
		id := kbObjectIDFor(ev)
		if _, ok := owners[id]; !ok {
			if owners[id], err = kbCurrentObjectID(tx, id); err != nil {
				return err
			}
		}
		if owners[id] == merged.ID {
			arrivals = append(arrivals, ev)
			refs[[2]string{ev.Source, ev.Ref}] = true
		}
	}
	for _, ev := range arrivals {
		if _, err := tx.Exec(`UPDATE kb_receipts SET object_id=?,path=? WHERE source=? AND ref=? AND line_hash=?`,
			merged.ID, merged.Path, ev.Source, ev.Ref, kbHash(ev.Source, ev.Ref, ev.MsgID, ev.Text)); err != nil {
			return err
		}
		// It was indexed under whichever archive held it when it arrived.
		for _, h := range holders {
			if _, err := deleteSearchDoc(tx, kbMessageDocID(h, ev)); err != nil {
				return err
			}
		}
		if err := upsertSearchDoc(tx, kbMessageDoc(merged, ev)); err != nil {
			return err
		}
	}
	if len(arrivals) > 0 {
		// The new lines keep the retention they were stored with.
		if _, err := tx.Exec(`UPDATE kb_objects SET last_seen_at=MAX(last_seen_at,?),
			expire_at=CASE WHEN expire_at=0 OR ?=0 THEN 0 ELSE MAX(expire_at,?) END WHERE object_id=?`,
			holder.LastSeenAt, holder.ExpireAt, holder.ExpireAt, merged.ID); err != nil {
			return err
		}
	}
	for ref := range refs {
		if _, err := tx.Exec(`UPDATE OR IGNORE kb_provenance SET object_id=? WHERE object_id=? AND source=? AND ref=?`, merged.ID, holder.ID, ref[0], ref[1]); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM kb_provenance WHERE object_id=? AND source=? AND ref=?`, holder.ID, ref[0], ref[1]); err != nil {
			return err
		}
	}
	return kbReattributeArrivalsTx(tx, holder, merged, since, until)
}

// kbReattributeArrivalsTx sorts out documents and senders first seen during the
// merge. Their own provenance names the conversation, so nothing is guessed.
func kbReattributeArrivalsTx(tx *sql.Tx, holder, merged *kbObject, since, until int64) error {
	type finding struct {
		id, kind               string
		fromHolder, fromMerged bool
	}
	rows, err := tx.Query(`SELECT o.object_id,o.kind,
		EXISTS (SELECT 1 FROM kb_provenance p JOIN kb_provenance c ON c.source=p.source AND c.ref=p.ref WHERE p.object_id=o.object_id AND c.object_id=?1),
		EXISTS (SELECT 1 FROM kb_provenance p JOIN kb_provenance c ON c.source=p.source AND c.ref=p.ref WHERE p.object_id=o.object_id AND c.object_id=?2)
		FROM kb_objects o WHERE o.kind IN ('doc','person') AND o.object_id IN (
			SELECT from_id FROM kb_links WHERE to_id=?1 AND holder='pipeline' AND abs(updated_at) BETWEEN ?3 AND ?4
			UNION SELECT to_id FROM kb_links WHERE from_id=?1 AND holder='pipeline' AND abs(updated_at) BETWEEN ?3 AND ?4)`,
		holder.ID, merged.ID, since, until)
	found, err := kbCollectRows(rows, err, func(r *sql.Rows) (f finding, err error) {
		return f, r.Scan(&f.id, &f.kind, &f.fromHolder, &f.fromMerged)
	})
	if err != nil {
		return err
	}
	const between = ` AND holder='pipeline' AND abs(updated_at) BETWEEN ? AND ? AND ` + kbLinkPair
	for _, f := range found {
		pair := []any{since, until, f.id, holder.ID, holder.ID, f.id}
		if f.fromMerged {
			if _, err := kbInsertGeneratedLink(context.Background(), tx, f.id, merged.ID, ""); err != nil {
				return err
			}
			if f.kind == kbKindPerson {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES(?,?,?,?,?,'',?)`,
					merged.ID, f.id, kbLinkParticipates, kbLinkActive, kbWriterPipeline, until); err != nil {
					return err
				}
			}
		}
		switch {
		case f.fromHolder:
			// The holder's own lines mention it as well. Date the link past the
			// merge, so that it no longer depends on the other archive.
			if _, err := tx.Exec(`UPDATE kb_links SET updated_at=CASE WHEN updated_at<0 THEN -1 ELSE 1 END*? WHERE state='active'`+between, append([]any{until + 1}, pair...)...); err != nil {
				return err
			}
		case f.fromMerged:
			if _, err := tx.Exec(`DELETE FROM kb_links WHERE state='active'`+between, pair...); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE kb_items SET source_chat_id=? WHERE object_id=? AND source_chat_id=?`, merged.ID, f.id, holder.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// kbMergeHolders lists the primary of a merge and every archive it has been
// folded into since. All of them generated text from the combined lines.
func kbMergeHolders(tx *sql.Tx, primaryID string) ([]*kbObject, error) {
	ids, err := kbStringColumn(tx.Query(`WITH RECURSIVE held(id,depth) AS (VALUES(?,0)
		UNION SELECT m.primary_id,held.depth+1 FROM held JOIN kb_merges m ON m.merged_id=held.id AND m.split=0 WHERE held.depth<100)
		SELECT id FROM held GROUP BY id ORDER BY MIN(depth)`, primaryID))
	if err != nil {
		return nil, err
	}
	var out []*kbObject
	for _, id := range ids {
		obj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

// foldedProfiles names people and projects inside a live merge that drew on any
// of the archives. Their links and timeline moved to the primary, so only the
// manifest still tells.
func (e *kbEngine) foldedProfiles(q kbQuerier, ids []string) ([]string, error) {
	type merge struct{ merged, path string }
	rows, err := q.Query(`SELECT merged_id,manifest_path FROM kb_merges WHERE split=0 AND kind IN ('person','project')`)
	merges, err := kbCollectRows(rows, err, func(r *sql.Rows) (m merge, err error) { return m, r.Scan(&m.merged, &m.path) })
	if err != nil || len(merges) == 0 {
		return nil, err
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	logs, err := kbStringColumn(q.Query(`SELECT log_id FROM kb_project_log WHERE source_id IN (SELECT value FROM json_each(?))`, string(data)))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, merge := range merges {
		var m kbMergeManifest
		if err := e.store.readJSON(merge.path, &m); err != nil {
			// Forgetting must not stop here, so assume the profile drew on them.
			log.Printf("knowledge-base: read merge manifest %s: %v", merge.path, err)
			if merge.merged != "" {
				out = append(out, merge.merged)
			}
			continue
		}
		if slices.ContainsFunc(m.Links, func(l kbLinkKey) bool { return slices.Contains(ids, l.FromID) || slices.Contains(ids, l.ToID) }) ||
			slices.ContainsFunc(m.MovedLogIDs, func(id int64) bool { return slices.Contains(logs, strconv.FormatInt(id, 10)) }) {
			out = append(out, m.Merged)
		}
	}
	return out, nil
}
