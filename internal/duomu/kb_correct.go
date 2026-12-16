package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"
)

// kbCorrect holds the human-directed mutations: links, trash, the project
// tree, fading and the private flag. Every operation is short-transaction and
// leaves an auditable trail.
type kbCorrect struct {
	db *sql.DB
}

// excludeLink marks a relationship as excluded; reallow reverses it without
// deleting the audit row.
func (c *kbCorrect) excludeLink(fromID, toID, relation, holder, evidence string) error {
	return c.upsertLink(fromID, toID, relation, kbLinkExcluded, holder, evidence)
}

func (c *kbCorrect) reallowLink(fromID, toID, relation string) error {
	return c.upsertLink(fromID, toID, relation, kbLinkActive, kbWriterPipeline, "")
}

func (c *kbCorrect) upsertLink(fromID, toID, relation, state, holder, evidence string) error {
	if fromID == "" || toID == "" || relation == "" {
		return errors.New("link requires from, to and relation")
	}
	_, err := c.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(from_id,to_id,relation) DO UPDATE SET state=excluded.state,holder=excluded.holder,evidence=excluded.evidence,updated_at=excluded.updated_at`,
		fromID, toID, relation, state, holder, evidence, time.Now().Unix())
	return err
}

func (c *kbCorrect) links(fromID string, state string) ([]map[string]string, error) {
	q := `SELECT to_id,relation,state,holder FROM kb_links WHERE from_id=?`
	args := []any{fromID}
	if state != "" {
		q += ` AND state=?`
		args = append(args, state)
	}
	rows, err := c.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]string
	for rows.Next() {
		var toID, relation, st, holder string
		if err := rows.Scan(&toID, &relation, &st, &holder); err != nil {
			return nil, err
		}
		out = append(out, map[string]string{"to": toID, "relation": relation, "state": st, "holder": holder})
	}
	return out, rows.Err()
}

// setParent assigns the project tree parent while rejecting cycles.
func (c *kbCorrect) setParent(objectID, parentID string) error {
	if objectID == parentID {
		return errors.New("an object cannot be its own parent")
	}
	store := &kbObjectStore{db: c.db}
	if parentID != "" {
		// Walk the ancestor chain; reaching objectID proves a cycle.
		seen := map[string]bool{objectID: true}
		cursor := parentID
		for cursor != "" {
			if seen[cursor] {
				return errors.New("refusing to create a cycle in the project tree")
			}
			seen[cursor] = true
			obj, err := store.get(cursor)
			if err != nil {
				return errors.New("parent object does not exist")
			}
			cursor = obj.ParentID
		}
	}
	obj, err := store.get(objectID)
	if err != nil {
		return err
	}
	obj.ParentID = parentID
	obj.UpdatedAt = time.Now().Unix()
	return store.upsert(obj)
}

// tree returns the active objects as parent → children adjacency.
func (c *kbCorrect) tree() (map[string][]string, error) {
	rows, err := c.db.Query(`SELECT object_id,parent_id FROM kb_objects WHERE status=? AND parent_id<>''`, kbObjectActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, parent string
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, err
		}
		out[parent] = append(out[parent], id)
	}
	return out, rows.Err()
}

// kbTreeNode is one bounded row of the full map snapshot.
type kbTreeNode struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	ParentID string `json:"parent_id"`
}

// treeSnapshot returns the adjacency map together with every visible node in
// one bounded read, so the browser can render the whole map instead of
// guessing at rows missing from the 40-row list window.
func (c *kbCorrect) treeSnapshot() (map[string][]string, []kbTreeNode, error) {
	rows, err := c.db.Query(`SELECT object_id,kind,title,parent_id FROM kb_objects
		WHERE status IN (?,?) ORDER BY updated_at DESC LIMIT ?`,
		kbObjectActive, kbObjectFading, kbFolderMaxEntries)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	adjacency := map[string][]string{}
	var nodes []kbTreeNode
	for rows.Next() {
		var n kbTreeNode
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.ParentID); err != nil {
			return nil, nil, err
		}
		nodes = append(nodes, n)
		if n.ParentID != "" {
			adjacency[n.ParentID] = append(adjacency[n.ParentID], n.ID)
		}
	}
	return adjacency, nodes, rows.Err()
}

// moveToTrash soft-deletes; restore reverses it.
func (c *kbCorrect) moveToTrash(objectID string) error {
	return (&kbObjectStore{db: c.db}).softDelete(objectID, time.Now().Unix())
}

var errKBMergedRestore = errors.New("该档案已合并到其他档案，请通过撤销合并恢复")

func (c *kbCorrect) restore(objectID string) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var merged int
	if err := tx.QueryRow(`SELECT 1 FROM kb_merges WHERE merged_id=? AND split=0 LIMIT 1`, objectID).Scan(&merged); err == nil {
		return errKBMergedRestore
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := tx.Exec(`UPDATE kb_objects SET status=?, deleted_at=0, updated_at=? WHERE object_id=?`,
		kbObjectActive, time.Now().Unix(), objectID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// trash lists soft-deleted objects, excluding live merged shells (which can
// only be restored by unmerging).
func (c *kbCorrect) trash() ([]kbObject, error) {
	rows, err := c.db.Query(`SELECT `+kbObjectColumns+`
		FROM kb_objects
		WHERE status=?
		  AND NOT EXISTS (SELECT 1 FROM kb_merges m WHERE m.merged_id=kb_objects.object_id AND m.split=0)
		ORDER BY deleted_at DESC LIMIT 100`, kbObjectTrashed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbObject
	for rows.Next() {
		o, err := scanKBObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

// setPrivate controls the opt-in "only me" flag on derived objects. Raw
// material is always private and cannot be exposed here. The object update and
// the sanitized public index change commit in one transaction, so a private
// object can never briefly keep an externally searchable public row (or vice
// versa) after a crash or a failed index write.
func (c *kbCorrect) setPrivate(objectID string, private bool) error {
	store := &kbObjectStore{db: c.db}
	obj, err := store.get(objectID)
	if err != nil {
		return err
	}
	if kbRawKinds[obj.Kind] && !private {
		return errors.New("raw material cannot be made public")
	}
	obj.Private = private
	obj.UpdatedAt = time.Now().Unix()

	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.upsertTx(tx, obj); err != nil {
		return err
	}
	docID := "kbpub:" + obj.Kind + ":" + obj.ID
	if obj.forcedPrivate() {
		if _, err := deleteSearchDoc(tx, docID); err != nil {
			return err
		}
	} else {
		route, _ := json.Marshal(map[string]string{"kind": obj.Kind, "id": obj.ID})
		public := searchDoc{
			DocID:     docID,
			Kind:      searchKindKBPublic,
			Title:     obj.Title,
			Body:      "", // sanitized: no raw text, only the non-revealing title
			Meta:      "",
			RouteJSON: string(route),
			TS:        obj.UpdatedAt,
		}.withHash()
		if err := upsertSearchDoc(tx, public); err != nil {
			return err
		}
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// runKBMaintenance performs upkeep under the selected owner's lease.
func (e *kbEngine) runKBMaintenance(ctx context.Context) error {
	if err := e.checkMaintenance(ctx); err != nil {
		return err
	}
	var err error
	if e.currentSettings().AutoFade {
		_, err = (&kbCorrect{db: e.db}).markFading(e.clock())
	}
	if gate := e.checkMaintenance(ctx); gate != nil {
		return errors.Join(err, gate)
	}
	err = errors.Join(err, e.purgeExpiredKBObjects(e.clock()))
	if gate := e.checkMaintenance(ctx); gate != nil {
		return errors.Join(err, gate)
	}
	_, deleteErr := e.store.runPendingDeletes()
	if gate := e.checkMaintenance(ctx); gate != nil {
		return errors.Join(err, deleteErr, gate)
	}
	return errors.Join(err, deleteErr, e.ingest.reconcileMaterializedFiles())
}

func (e *kbEngine) checkMaintenance(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !e.isOn() {
		return errKBOff
	}
	return nil
}

// purgeExpiredKBObjects deletes objects whose retention deadline elapsed,
// including their receipts, provenance, search docs, materialized files and
// generated summaries. The corresponding outbox payloads are marked expired
// so a later message cannot rebuild the purged text into a fresh aggregate.
// Inbox, task and workbench data are outside the KB root and never touched.
func (e *kbEngine) purgeExpiredKBObjects(now time.Time) error {
	db := e.db
	rows, err := db.Query(`SELECT object_id,path FROM kb_objects WHERE expire_at>0 AND expire_at<=?`, now.Unix())
	if err != nil {
		return err
	}
	type target struct {
		id, path string
		obj      *kbObject
		sources  [][2]string
	}
	var due []target
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return err
		}
		due = append(due, target{id: id, path: path})
	}
	rows.Close()
	if len(due) == 0 {
		return nil
	}
	for i := range due {
		obj, err := (&kbObjectStore{db: db}).get(due[i].id)
		if err != nil {
			return err
		}
		due[i].obj = obj
		pairs, err := db.Query(`SELECT DISTINCT source, ref FROM kb_receipts WHERE object_id=?`, due[i].id)
		if err != nil {
			return err
		}
		for pairs.Next() {
			var source, ref string
			if err := pairs.Scan(&source, &ref); err != nil {
				pairs.Close()
				return err
			}
			due[i].sources = append(due[i].sources, [2]string{source, ref})
		}
		pairs.Close()
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range due {
		if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\' OR doc_id LIKE ? ESCAPE '\')`,
			kbSuffixPattern(t.id), kbMessagePattern(t.id)); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\' OR doc_id LIKE ? ESCAPE '\'`,
			kbSuffixPattern(t.id), kbMessagePattern(t.id)); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM kb_receipts WHERE object_id=?`, t.id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM kb_provenance WHERE object_id=?`, t.id); err != nil {
			return err
		}
		// Expire every outbox generation that fed this object; expired rows
		// are excluded from aggregate/file rebuilds forever.
		for _, pair := range t.sources {
			if _, err := tx.Exec(`UPDATE kb_outbox SET status=?, next_at=0 WHERE source=? AND ref=? AND status IN (?,?)`,
				kbOutboxExpired, pair[0], pair[1], kbOutboxPending, kbOutboxStored); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, t.id); err != nil {
			return err
		}
	}
	expiredIDs := make([]string, 0, len(due))
	for _, t := range due {
		expiredIDs = append(expiredIDs, t.id)
	}
	rerenderTopics, rerenderProjects, prunedObjs, err := kbForgetSourceDerivedTx(tx, expiredIDs, now.Unix())
	if err != nil {
		return err
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, fe := range e.finalizeForgetDerivedFiles(rerenderTopics, rerenderProjects, prunedObjs) {
		log.Printf("knowledge-base: expired derived cleanup: %s", fe)
	}
	allRemoved := append([]string(nil), expiredIDs...)
	for _, p := range prunedObjs {
		allRemoved = append(allRemoved, p.ID)
	}
	e.scrubOpsForForgottenSource(allRemoved)
	for _, t := range due {
		if _, err := e.store.removeObjectProducts(t.obj); err != nil {
			log.Printf("knowledge-base: remove expired products for %s: %v", t.id, err)
		}
	}
	return nil
}

// markFading flags active, unpinned objects not seen within the fade window.
func (c *kbCorrect) markFading(now time.Time) (int, error) {
	cutoff := now.AddDate(0, 0, -kbFadeDays).Unix()
	res, err := c.db.Exec(`UPDATE kb_objects SET status=?, updated_at=?
		WHERE status=? AND pinned=0 AND last_seen_at < ?`, kbObjectFading, now.Unix(), kbObjectActive, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
