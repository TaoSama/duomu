package duomu

// Recheck the archive's visibility even when the public index has a row.
const kbPublicVisibility = `o.private=0 AND o.sensitive=0 AND o.kind NOT IN ('chat','doc')
	AND d.doc_id='kbpub:' || o.kind || ':' || o.object_id
	AND json_extract(d.route_json,'$.kind')=o.kind AND d.title=o.title AND d.body='' AND d.meta=''
	AND o.status IN ('active','fading') AND (o.expire_at=0 OR o.expire_at>unixepoch())`

const kbPublicSelect = `SELECT o.object_id, o.kind, d.title, d.ts FROM search_docs d
	JOIN kb_objects o ON o.object_id=json_extract(d.route_json, '$.id')
	WHERE d.kind=? AND ` + kbPublicVisibility

type kbPublicEntry struct {
	ID        string `json:"object_id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	UpdatedAt int64  `json:"updated_at"`
}

func (store *kbObjectStore) getPublic(id string) (kbPublicEntry, error) {
	var entry kbPublicEntry
	err := store.db.QueryRow(kbPublicSelect+` AND o.object_id=?`, searchKindKBPublic, id).
		Scan(&entry.ID, &entry.Kind, &entry.Title, &entry.UpdatedAt)
	return entry, err
}

func (store *kbObjectStore) listPublic(kinds []string, limit int) ([]kbPublicEntry, error) {
	q := kbPublicSelect + ` AND o.status=?`
	args := []any{searchKindKBPublic, kbObjectActive}
	if len(kinds) > 0 {
		q += ` AND o.kind IN (` + placeholders(len(kinds)) + `)`
		for _, kind := range kinds {
			args = append(args, kind)
		}
	}
	rows, err := store.db.Query(q+` ORDER BY o.updated_at DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []kbPublicEntry{}
	for rows.Next() {
		var entry kbPublicEntry
		if err := rows.Scan(&entry.ID, &entry.Kind, &entry.Title, &entry.UpdatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
