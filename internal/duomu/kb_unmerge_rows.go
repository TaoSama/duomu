package duomu

import (
	"database/sql"
	"slices"
)

func (k kbReceiptKey) rowKey() string {
	return "receipt\x00" + k.Source + "\x00" + k.Ref + "\x00" + k.LineHash
}
func (k kbProvenanceKey) rowKey() string {
	return "provenance\x00" + k.Source + "\x00" + k.Ref + "\x00" + k.Locator
}
func (k kbLinkKey) rowKey() string {
	return "link\x00" + k.FromID + "\x00" + k.ToID + "\x00" + k.Relation
}

// movedTo is the link after merged was folded into primary.
func (k kbLinkKey) movedTo(merged, primary string) kbLinkKey {
	if k.FromID == merged {
		k.FromID = primary
	}
	if k.ToID == merged {
		k.ToID = primary
	}
	return k
}

// kbSharedMergeRows lists the rows of the outermost holder (the last of ids) that somebody else
// needs too: another live merge into any of the holders, or a holder that
// already had the same row itself. A split copies these instead of moving them.
func (e *kbEngine) kbSharedMergeRows(q kbQuerier, ids []string, mergeID string) (map[string]bool, error) {
	outermost := ids[len(ids)-1]
	paths, err := kbStringColumn(q.Query(`SELECT manifest_path FROM kb_merges WHERE split=0 AND merge_id<>? AND primary_id IN (`+placeholders(len(ids))+`)`,
		append([]any{mergeID}, idsToAny(ids)...)...))
	if err != nil {
		return nil, err
	}
	shared := map[string]bool{}
	for _, path := range paths {
		var m kbMergeManifest
		if err := e.store.readJSON(path, &m); err != nil {
			return nil, err
		}
		enclosing := slices.Contains(ids, m.Merged)
		for _, p := range m.Provenance {
			if p.Collided || !enclosing {
				shared[p.rowKey()] = true
			}
		}
		for _, l := range m.Links {
			if (l.Collided || !enclosing) && (l.FromID != m.Merged || l.ToID != m.Merged) {
				shared[l.movedTo(m.Merged, outermost).rowKey()] = true
			}
		}
	}
	return shared, nil
}

// kbDropDepartedRows removes from a manifest what belonged to archives that
// were inside the merged one at the time and have been split off since. Their
// rows went home then and must not follow this split.
func (e *kbEngine) kbDropDepartedRows(tx *sql.Tx, manifest *kbMergeManifest, mergedAt int64) error {
	type inner struct {
		merged, path string
		departed     bool
	}
	rows, err := tx.Query(`WITH RECURSIVE inside(id) AS (VALUES(?1)
		UNION SELECT m.merged_id FROM inside JOIN kb_merges m ON m.primary_id=inside.id WHERE m.created_at<=?2 AND (m.split=0 OR m.undone_at>=?2))
		SELECT merged_id,manifest_path,split FROM kb_merges WHERE primary_id IN (SELECT id FROM inside) AND created_at<=?2 AND (split=0 OR undone_at>=?2)`,
		manifest.Merged, mergedAt)
	merges, err := kbCollectRows(rows, err, func(r *sql.Rows) (m inner, err error) { return m, r.Scan(&m.merged, &m.path, &m.departed) })
	if err != nil || !slices.ContainsFunc(merges, func(m inner) bool { return m.departed }) {
		return err
	}
	// A row that an archive still inside brought along as well has to stay.
	gone, kept := map[string]bool{}, map[string]bool{}
	docs := map[string]bool{} // search entries and documents
	logs := map[int64]bool{}
	for _, d := range merges {
		var m kbMergeManifest
		if err := e.store.readJSON(d.path, &m); err != nil {
			return err
		}
		if !d.departed {
			for _, k := range m.Provenance {
				kept[k.rowKey()] = true
			}
			for _, k := range m.Links {
				kept[k.movedTo(d.merged, manifest.Merged).rowKey()] = true
			}
			continue
		}
		for _, k := range m.Receipts {
			gone[k.rowKey()] = true
		}
		for _, k := range m.Provenance {
			if !k.Collided {
				gone[k.rowKey()] = true
			}
		}
		for _, k := range m.Links {
			if !k.Collided {
				gone[k.movedTo(d.merged, manifest.Merged).rowKey()] = true
			}
		}
		for _, k := range m.SearchDocs {
			docs[k.DocID] = true
		}
		for _, id := range m.Documents {
			docs[id] = true
		}
		for _, id := range m.MovedLogIDs {
			logs[id] = true
		}
	}
	for key := range kept {
		delete(gone, key)
	}
	manifest.Receipts = slices.DeleteFunc(manifest.Receipts, func(k kbReceiptKey) bool { return gone[k.rowKey()] })
	manifest.Provenance = slices.DeleteFunc(manifest.Provenance, func(k kbProvenanceKey) bool { return gone[k.rowKey()] })
	manifest.Links = slices.DeleteFunc(manifest.Links, func(k kbLinkKey) bool { return gone[k.rowKey()] })
	manifest.SearchDocs = slices.DeleteFunc(manifest.SearchDocs, func(k kbSearchRoute) bool { return docs[k.DocID] })
	manifest.Documents = slices.DeleteFunc(manifest.Documents, func(id string) bool { return docs[id] })
	manifest.MovedLogIDs = slices.DeleteFunc(manifest.MovedLogIDs, func(id int64) bool { return logs[id] })
	return nil
}
