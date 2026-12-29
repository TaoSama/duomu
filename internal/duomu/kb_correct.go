package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"time"
)

// kbCorrect holds the human-directed mutations: links, trash, the project
// tree, fading and the private flag. Every operation is short-transaction and
// leaves an auditable trail.
type kbCorrect struct {
	db     *sql.DB
	engine *kbEngine
}

func (e *kbEngine) correct() *kbCorrect {
	return &kbCorrect{db: e.db, engine: e}
}

// The pipeline stores lineage, membership and reciprocal edges for the
// same relationship. User corrections must keep those edges in sync.
const kbLinkPair = `((from_id=? AND to_id=?) OR (from_id=? AND to_id=?))`
const kbCoupledRelations = "('" + kbDerivedLinkRelation + "','" + kbLinkItem + "','" + kbLinkMember + "','" + kbLinkParticipates + "')"

func kbIsCoupledRelation(relation string) bool {
	switch relation {
	case kbDerivedLinkRelation, kbLinkItem, kbLinkMember, kbLinkParticipates:
		return true
	default:
		return false
	}
}

func (c *kbCorrect) excludeLink(fromID, toID, relation, holder, evidence string) error {
	return c.setLinkState(fromID, toID, relation, kbLinkExcluded, holder, evidence)
}

// reallowLink only undoes an exclusion. Creating a link here would let an
// unrelated visible archive vouch for a topic whose own sources are hidden.
func (c *kbCorrect) reallowLink(fromID, toID, relation string) error {
	return c.setLinkState(fromID, toID, relation, kbLinkActive, kbWriterPipeline, "")
}

func (c *kbCorrect) setLinkState(fromID, toID, relation, state, holder, evidence string) error {
	if fromID == "" || toID == "" || relation == "" {
		return errors.New("link requires from, to and relation")
	}
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if c.engine != nil && c.engine.clock != nil {
		now = c.engine.clock().Unix()
	}
	if state == kbLinkActive {
		var excluded bool
		if kbIsCoupledRelation(relation) {
			excluded, err = kbLinkPairExcluded(tx, fromID, toID)
		} else {
			err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND state=?)`,
				fromID, toID, relation, kbLinkExcluded).Scan(&excluded)
		}
		if err != nil {
			return err
		}
		if !excluded {
			return errKBLinkNotExcluded
		}
	}
	if err := kbUpsertLink(tx, fromID, toID, relation, state, holder, evidence, now); err != nil {
		return err
	}
	if kbIsCoupledRelation(relation) {
		if _, err := tx.Exec(`UPDATE kb_links SET state=?,holder=?,evidence=?,updated_at=?
			WHERE state<>? AND relation IN `+kbCoupledRelations+` AND `+kbLinkPair,
			state, holder, evidence, now, state, fromID, toID, toID, fromID); err != nil {
			return err
		}
	}
	summaries, err := kbRefreshTopicsForPairTx(tx, fromID, toID, now)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.engine.writeTopicSummaries(summaries)
	return nil
}

func (c *kbCorrect) upsertLink(fromID, toID, relation, state, holder, evidence string) error {
	if fromID == "" || toID == "" || relation == "" {
		return errors.New("link requires from, to and relation")
	}
	return kbUpsertLink(c.db, fromID, toID, relation, state, holder, evidence, time.Now().Unix())
}

func kbUpsertLink(q kbTxExecer, fromID, toID, relation, state, holder, evidence string, at int64) error {
	_, err := q.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(from_id,to_id,relation) DO UPDATE SET state=excluded.state,holder=excluded.holder,evidence=excluded.evidence,updated_at=excluded.updated_at`,
		fromID, toID, relation, state, holder, evidence, at)
	return err
}

func kbLinkPairExcluded(q kbRowQuerier, fromID, toID string) (bool, error) {
	var excluded bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM kb_links WHERE state=? AND relation IN `+kbCoupledRelations+` AND `+kbLinkPair+`)`,
		kbLinkExcluded, fromID, toID, toID, fromID).Scan(&excluded)
	return excluded, err
}

// Before v10 a correction could leave another edge of the pair active.
func migrateKBLinkExclusions(tx *sql.Tx) error {
	_, err := tx.Exec(`UPDATE kb_links AS live SET state=?, holder=?
		WHERE live.state=? AND live.relation IN `+kbCoupledRelations+` AND EXISTS (
			SELECT 1 FROM kb_links AS blocked WHERE blocked.state=? AND blocked.holder=? AND blocked.relation IN `+kbCoupledRelations+`
				AND ((blocked.from_id=live.from_id AND blocked.to_id=live.to_id)
					OR (blocked.from_id=live.to_id AND blocked.to_id=live.from_id)))`,
		kbLinkExcluded, kbWriterUser, kbLinkActive, kbLinkExcluded, kbWriterUser)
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

// kbLinkView is one relationship row enriched with the linked entity's true
// kind, title and summary metadata so the UI never has to guess from a partial
// list cache.
type kbLinkView struct {
	From          string `json:"from"`
	To            string `json:"to"`
	TargetID      string `json:"target_id"`
	Direction     string `json:"direction"`
	Relation      string `json:"relation"`
	State         string `json:"state"`
	Holder        string `json:"holder"`
	Evidence      string `json:"evidence,omitempty"`
	Kind          string `json:"kind"`
	Title         string `json:"title"`
	OneLine       string `json:"one_line,omitempty"`
	ProjectStatus string `json:"project_status,omitempty"`
	Importance    string `json:"importance,omitempty"`
	Source        string `json:"source,omitempty"`
	ChatKind      string `json:"chat_kind,omitempty"`
}

// detailedLinks returns both outgoing and incoming links for objectID, joined
// with the linked object's true kind, title and metadata, excluding trashed or
// expired targets. Collapse coupled edges to one entry per target, preferring
// exclusion and then the outgoing direction. Keep distinct custom relations.
func (c *kbCorrect) detailedLinks(objectID string) ([]kbLinkView, error) {
	// Excluded rows provide only the identifiers needed to undo a
	// correction. Active rows must pass the full object and pair checks.
	q := `WITH edges AS (
        SELECT *, 'out' AS dir, to_id AS target FROM kb_links WHERE from_id=?
        UNION ALL
        SELECT *, 'in' AS dir, from_id AS target FROM kb_links WHERE to_id=?
    )
    SELECT l.from_id,l.to_id,l.dir,l.relation,l.state,l.holder,l.evidence,
        o.object_id,o.kind,o.title,o.path,COALESCE(m.one_line,''),
        COALESCE(m.project_status,''),COALESCE(m.importance,''),o.updated_at
    FROM edges l JOIN kb_objects o ON o.object_id=l.target
    LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id AND ` + kbDerivedVisibleSQL("o.object_id") + `
    WHERE (l.state='excluded' AND ` + kbLiveLinkTarget + `) OR
        (l.state='active' AND ` + kbVisibleObjectSQL + ` AND ` + kbUnblockedLink + `)
    ORDER BY l.dir DESC,o.updated_at DESC,o.object_id ASC,l.relation ASC`
	rows, err := c.db.Query(q, objectID, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type linkKey struct{ target, relation, state string }
	indexByLink := map[linkKey]int{}
	out := []kbLinkView{}
	for rows.Next() {
		var lv kbLinkView
		var path string
		var updatedAt int64
		if err := rows.Scan(&lv.From, &lv.To, &lv.Direction, &lv.Relation, &lv.State, &lv.Holder, &lv.Evidence,
			&lv.TargetID, &lv.Kind, &lv.Title, &path, &lv.OneLine, &lv.ProjectStatus, &lv.Importance, &updatedAt); err != nil {
			return nil, err
		}
		if lv.State == kbLinkExcluded {
			// Keep the correction handle, never its hidden display fields.
			lv.Title, lv.OneLine, lv.ProjectStatus, lv.Importance, lv.Evidence, path = "", "", "", "", "", ""
		}
		lv.Source = kbInferSourceFromPath(path)
		key := linkKey{lv.TargetID, lv.Relation, lv.State}
		if kbIsCoupledRelation(lv.Relation) {
			key = linkKey{target: lv.TargetID}
		}
		if idx, ok := indexByLink[key]; ok {
			if lv.State == kbLinkExcluded && out[idx].State != kbLinkExcluded {
				out[idx] = lv
			}
			continue
		}
		indexByLink[key] = len(out)
		out = append(out, lv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var chatIDs []any
	for _, link := range out {
		if link.Kind == kbKindChat && link.State == kbLinkActive {
			chatIDs = append(chatIDs, link.TargetID)
		}
	}
	kinds, err := kbLookupChatKinds(c.db, chatIDs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].State == kbLinkActive {
			out[i].ChatKind = kinds[out[i].TargetID]
		}
	}
	return out, nil
}

// setParent assigns the project tree parent while rejecting cycles.
func (c *kbCorrect) setParent(objectID, parentID string) error {
	if objectID == parentID {
		return errors.New("an object cannot be its own parent")
	}
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := kbVisibleObject(tx, objectID); err != nil {
		return err
	}
	if parentID != "" {
		parent, err := kbVisibleObject(tx, parentID)
		if err != nil {
			return err
		}
		if parent.Kind != kbKindProject {
			return errors.New("parent must be a project")
		}
	}
	// Traverse the actual chain for cycle detection. A hidden ancestor must
	// not truncate it. Never put these IDs in a response or copy their data.
	seen := map[string]bool{objectID: true}
	for cursor := parentID; cursor != ""; {
		if seen[cursor] {
			return errors.New("refusing to create a cycle in the project tree")
		}
		seen[cursor] = true
		if err := tx.QueryRow(`SELECT parent_id FROM kb_objects WHERE object_id=?`, cursor).Scan(&cursor); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE kb_objects SET parent_id=?,updated_at=? WHERE object_id=?`, parentID, time.Now().Unix(), objectID); err != nil {
		return err
	}
	return tx.Commit()
}

// tree returns the active objects as parent → children adjacency.
func (c *kbCorrect) tree() (map[string][]string, error) {
	rows, err := c.db.Query(`SELECT o.object_id,`+kbVisibleParentSQL+` FROM kb_objects o WHERE o.status=? AND o.parent_id<>'' AND `+kbVisibleObjectSQL, kbObjectActive)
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
		if parent != "" {
			out[parent] = append(out[parent], id)
		}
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
	rows, err := c.db.Query(`SELECT o.object_id,o.kind,o.title,`+kbVisibleParentSQL+` FROM kb_objects o
        WHERE `+kbVisibleObjectSQL+` ORDER BY o.updated_at DESC LIMIT ?`, kbFolderMaxEntries)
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
	now := time.Now().Unix()
	if c.engine != nil && c.engine.clock != nil {
		now = c.engine.clock().Unix()
	}
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := kbVisibleObject(tx, objectID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE kb_objects SET status=?, deleted_at=?, updated_at=? WHERE object_id=?`,
		kbObjectTrashed, now, now, objectID); err != nil {
		return err
	}
	summaries, err := kbRefreshTopicsForSourceTx(tx, objectID, now)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.engine.writeTopicSummaries(summaries)
	return nil
}

// kbRecoverableSQL is kbVisibleObjectSQL for the recycle bin (kb_objects AS o):
// sensitive, expired and hidden-source archives stay out of it as well.
var kbRecoverableSQL = `o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>unixepoch())
 AND ` + kbDocumentOriginVisible + ` AND (` + kbTopicTitleVisible + `)`

var errKBLinkNotExcluded = errors.New("这条关联没有被移除，无需恢复")
var errKBMergedRestore = errors.New("该档案已合并到其他档案，请通过撤销合并恢复")

func (c *kbCorrect) restore(objectID string) error {
	now := time.Now().Unix()
	if c.engine != nil && c.engine.clock != nil {
		now = c.engine.clock().Unix()
	}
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
	var objKind, objTitle string
	if err := tx.QueryRow(`SELECT o.kind, o.title FROM kb_objects o WHERE o.object_id=? AND `+kbRecoverableSQL, objectID).Scan(&objKind, &objTitle); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE kb_objects SET status=?, deleted_at=0, updated_at=? WHERE object_id=?`,
		kbObjectActive, now, objectID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.Exec(`UPDATE kb_entity_meta SET note='', updated_at=? WHERE object_id=? AND trim(note)='非人物'`,
		now, objectID); err != nil {
		return err
	}
	summaries, err := kbRefreshTopicsForSourceTx(tx, objectID, now)
	if err != nil {
		return err
	}
	if objKind == kbKindPerson && (c.engine == nil || c.engine.ingest == nil) {
		docID := "kb:" + kbKindPerson + ":" + objectID
		var exists int
		if err := tx.QueryRow(`SELECT 1 FROM search_docs WHERE doc_id=? LIMIT 1`, docID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			doc := searchDoc{
				DocID:     docID,
				Kind:      searchKindKB,
				Title:     objTitle,
				Body:      "# " + objTitle,
				TS:        now,
				RouteJSON: kbRouteJSON(&kbObject{ID: objectID, Kind: kbKindPerson}, kbEvent{}),
			}.withHash()
			if err := upsertSearchDoc(tx, doc); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.engine.writeTopicSummaries(summaries)
	if objKind == kbKindPerson && c.engine != nil && c.engine.ingest != nil {
		if err := c.engine.ingest.writePersonSummary(objectID); err != nil {
			return err
		}
	}
	return nil
}

// trash lists soft-deleted objects, excluding live merged shells (which can
// only be restored by unmerging).
func (c *kbCorrect) trash() ([]kbObject, error) {
	rows, err := c.db.Query(`SELECT `+kbObjectColumnsO+`
		FROM kb_objects o
		WHERE o.status=? AND `+kbRecoverableSQL+`
		  AND NOT EXISTS (SELECT 1 FROM kb_merges m WHERE m.merged_id=o.object_id AND m.split=0)
		ORDER BY o.deleted_at DESC LIMIT 100`, kbObjectTrashed)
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
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Revocation must remain possible even after a source was hidden.
	var obj *kbObject
	if private {
		obj, err = scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, objectID))
	} else {
		obj, err = kbVisibleObject(tx, objectID)
	}
	if err != nil {
		return err
	}
	if kbRawKinds[obj.Kind] && !private {
		return errors.New("raw material cannot be made public")
	}
	obj.Private = private
	obj.UpdatedAt = time.Now().Unix()
	if _, err := tx.Exec(`UPDATE kb_objects SET private=?,updated_at=? WHERE object_id=?`, private, obj.UpdatedAt, objectID); err != nil {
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
	expiredIDs := make([]string, 0, len(due))
	for _, t := range due {
		expiredIDs = append(expiredIDs, t.id)
	}
	profiles, err := e.kbForgetProfilesTx(tx, expiredIDs, now.Unix())
	if err != nil {
		return err
	}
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
	rerenderTopics, rerenderProjects, prunedObjs, err := kbForgetSourceDerivedTx(tx, expiredIDs, now.Unix(), profiles)
	if err != nil {
		return err
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, fe := range append(e.finalizeForgetDerivedFiles(rerenderTopics, rerenderProjects, prunedObjs), e.purgeForgottenProfiles(profiles)...) {
		log.Printf("knowledge-base: expired derived cleanup: %s", fe)
	}
	allRemoved := append([]string(nil), expiredIDs...)
	for _, p := range prunedObjs {
		allRemoved = append(allRemoved, p.ID)
	}
	e.scrubOpsForForgottenSource(allRemoved, slices.Collect(maps.Keys(rerenderTopics))...)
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
