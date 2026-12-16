package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

const kbPruneStaleV1Key = "kb_prune_stale_v1_done"

type kbPruneGeneratedBackup struct {
	NodeID    string `json:"node_id"`
	SourceID  string `json:"source_id"`
	InputHash string `json:"input_hash"`
	Body      string `json:"body"`
	Points    string `json:"points"`
}

type kbPruneLinkBackup struct {
	FromID    string `json:"from_id"`
	ToID      string `json:"to_id"`
	Relation  string `json:"relation"`
	State     string `json:"state"`
	Holder    string `json:"holder"`
	Evidence  string `json:"evidence"`
	UpdatedAt int64  `json:"updated_at"`
}

type kbPruneObjectBackup struct {
	Object kbObject `json:"object"`
}

type kbPruneStaleOp struct {
	OpID          string                   `json:"op_id"`
	Action        string                   `json:"action"`
	Status        string                   `json:"status"` // prepared | committed | rolled_back
	At            int64                    `json:"at"`
	StaleGenRows  []kbPruneGeneratedBackup `json:"stale_generated"`
	StaleLinks    []kbPruneLinkBackup      `json:"stale_links"`
	RemovedNodes  []kbPruneObjectBackup    `json:"removed_nodes"`
	RemovedCounts map[string]int           `json:"removed_counts"`
}

// kbPruneStaleReport summarizes a one-time deterministic cleanup of legacy
// contributions backed only by superseded source generations.
type kbPruneStaleReport struct {
	OpPath       string         `json:"op_path,omitempty"`
	StaleRows    int            `json:"stale_rows"`
	RemovedNodes map[string]int `json:"removed_nodes"`
	Skipped      bool           `json:"skipped,omitempty"`
}

// pruneStaleGenerationNodes removes stale kb_generated contributions whose
// source has moved to a newer input_hash (or disappeared), along with private
// auto-generated project/topic nodes left with zero live contributions. It
// never invokes a model, never deletes nodes with manual notes, pins, tree
// parents or live merge records, and writes a full rollback manifest to .ops/.
func (e *kbEngine) pruneStaleGenerationNodes() (kbPruneStaleReport, error) {
	report := kbPruneStaleReport{RemovedNodes: map[string]int{}}
	if e == nil || e.db == nil || e.store == nil {
		return report, errors.New("knowledge-base engine is not initialized")
	}

	// Collect stale kb_generated rows (project/topic only):
	// 1. Source object no longer exists.
	// 2. Source moved to a newer input_hash AND the same (source_id, kind) has
	//    a superseding generation (either matching s.input_hash or a newer
	//    distinct generation). A source's sole latest generation is preserved
	//    even when newer messages arrived before the next compress.
	genRows, err := e.db.Query(`SELECT g.node_id, g.source_id, g.input_hash, g.body, g.points,
			n.kind,
			COALESCE(
				(SELECT MAX(j.updated_at) FROM kb_jobs j WHERE j.object_id=g.source_id AND j.input_hash=g.input_hash AND j.status='done'),
				(SELECT MAX(l.updated_at) FROM kb_links l WHERE l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation=?),
				n.updated_at
			),
			COALESCE(s.object_id, ''), COALESCE(s.input_hash, '')
		FROM kb_generated g
		JOIN kb_objects n ON n.object_id=g.node_id
		LEFT JOIN kb_objects s ON s.object_id=g.source_id
		WHERE n.kind IN ('project','topic')
		ORDER BY g.node_id, g.source_id`, kbDerivedLinkRelation)
	if err != nil {
		return report, err
	}
	type candRow struct {
		backup      kbPruneGeneratedBackup
		kind        string
		nodeUpdated int64
		srcExists   bool
		srcHash     string
	}
	type groupKey struct{ sourceID, kind string }
	type latestGen struct {
		hash        string
		isCurrent   bool
		maxUpdated  int64
	}
	var allRows []candRow
	latestByGroup := map[groupKey]latestGen{}
	for genRows.Next() {
		var r candRow
		var srcID string
		if err := genRows.Scan(&r.backup.NodeID, &r.backup.SourceID, &r.backup.InputHash, &r.backup.Body, &r.backup.Points,
			&r.kind, &r.nodeUpdated, &srcID, &r.srcHash); err != nil {
			genRows.Close()
			return report, err
		}
		r.srcExists = srcID != ""
		allRows = append(allRows, r)
		if r.srcExists {
			gk := groupKey{sourceID: r.backup.SourceID, kind: r.kind}
			isCur := r.srcHash != "" && r.backup.InputHash == r.srcHash
			cur, ok := latestByGroup[gk]
			if !ok || (isCur && !cur.isCurrent) || (isCur == cur.isCurrent && (r.nodeUpdated > cur.maxUpdated || (r.nodeUpdated == cur.maxUpdated && r.backup.InputHash > cur.hash))) {
				latestByGroup[gk] = latestGen{hash: r.backup.InputHash, isCurrent: isCur, maxUpdated: r.nodeUpdated}
			}
		}
	}
	genRows.Close()
	if err := genRows.Err(); err != nil {
		return report, err
	}
	var staleGen []kbPruneGeneratedBackup
	for _, r := range allRows {
		if !r.srcExists {
			staleGen = append(staleGen, r.backup)
			continue
		}
		gk := groupKey{sourceID: r.backup.SourceID, kind: r.kind}
		if r.backup.InputHash != latestByGroup[gk].hash {
			staleGen = append(staleGen, r.backup)
		}
	}
	if len(staleGen) == 0 {
		report.Skipped = true
		return report, nil
	}

	// Collect pipeline active derived_from links corresponding to stale rows.
	var staleLinks []kbPruneLinkBackup
	for _, g := range staleGen {
		var lk kbPruneLinkBackup
		err := e.db.QueryRow(`SELECT from_id,to_id,relation,state,holder,evidence,updated_at
			FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND holder=? AND state=?`,
			g.NodeID, g.SourceID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive).Scan(
			&lk.FromID, &lk.ToID, &lk.Relation, &lk.State, &lk.Holder, &lk.Evidence, &lk.UpdatedAt)
		if err == nil {
			staleLinks = append(staleLinks, lk)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return report, err
		}
	}

	// Identify candidate nodes that will become empty and are safe to remove.
	// Snapshot them before the DELETE so rollback can restore every column.
	staleByNode := map[string]int{}
	for _, g := range staleGen {
		staleByNode[g.NodeID]++
	}
	var removedNodes []kbPruneObjectBackup
	for nodeID, staleCount := range staleByNode {
		var totalGen int
		if err := e.db.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, nodeID).Scan(&totalGen); err != nil {
			return report, err
		}
		if totalGen != staleCount {
			continue
		}
		obj, err := (&kbObjectStore{db: e.db}).get(nodeID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return report, err
		}
		if !kbCanAutoPruneNode(e.db, obj) {
			continue
		}
		removedNodes = append(removedNodes, kbPruneObjectBackup{Object: *obj})
		report.RemovedNodes[obj.Kind]++
	}

	opID := "prune-stale-" + randomToken()[:10]
	opPath := ".ops/" + opID + ".json"
	op := kbPruneStaleOp{
		OpID:          opID,
		Action:        "prune_stale_generation_nodes",
		Status:        "prepared",
		At:            e.clock().Unix(),
		StaleGenRows:  staleGen,
		StaleLinks:    staleLinks,
		RemovedNodes:  removedNodes,
		RemovedCounts: report.RemovedNodes,
	}
	if err := e.store.writeJSON(opPath, op); err != nil {
		return report, err
	}

	tx, err := e.db.Begin()
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	for _, g := range staleGen {
		if _, err := tx.Exec(`DELETE FROM kb_generated WHERE node_id=? AND source_id=? AND input_hash=?`,
			g.NodeID, g.SourceID, g.InputHash); err != nil {
			return report, err
		}
	}
	for _, lk := range staleLinks {
		if _, err := tx.Exec(`DELETE FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND holder=? AND state=?`,
			lk.FromID, lk.ToID, lk.Relation, lk.Holder, lk.State); err != nil {
			return report, err
		}
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return report, err
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbPruneStaleV1Key, opPath); err != nil {
		return report, err
	}
	if err := tx.Commit(); err != nil {
		return report, err
	}
	for i := range removedNodes {
		obj := removedNodes[i].Object
		if _, err := e.store.removeObjectProducts(&obj); err != nil {
			log.Printf("knowledge-base: remove pruned products for %s: %v", obj.ID, err)
		}
	}

	op.Status = "committed"
	if err := e.store.writeJSON(opPath, op); err != nil {
		log.Printf("knowledge-base: finalize prune op log %s: %v", opPath, err)
	}
	report.OpPath = opPath
	report.StaleRows = len(staleGen)
	return report, nil
}

// kbCanAutoPruneNode checks all preservation guards so manual notes, pins,
// hierarchy placements, public items, user links and merge participants are
// never auto-removed.
func kbCanAutoPruneNode(q kbRowQuerier, obj *kbObject) bool {
	if obj == nil || !obj.Private || obj.Pinned || obj.ParentID != "" || obj.DeletedAt != 0 {
		return false
	}
	var protected int
	err := q.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM kb_note_owners WHERE object_id=?)
		OR EXISTS(SELECT 1 FROM kb_merges WHERE (primary_id=? OR merged_id=?) AND split=0)
		OR EXISTS(SELECT 1 FROM kb_links WHERE (from_id=? OR to_id=?) AND holder='user')`,
		obj.ID, obj.ID, obj.ID, obj.ID, obj.ID).Scan(&protected)
	return err == nil && protected == 0
}

// rollbackPruneStaleNodes reverses a committed prune-stale operation from its
// .ops/ backup manifest inside one atomic transaction.
func (e *kbEngine) rollbackPruneStaleNodes(opPath string) error {
	if e == nil || e.db == nil || e.store == nil {
		return errors.New("knowledge-base engine is not initialized")
	}
	var op kbPruneStaleOp
	if err := e.store.readJSON(opPath, &op); err != nil {
		return fmt.Errorf("read prune op %s: %w", opPath, err)
	}
	if op.Status == "rolled_back" {
		return nil
	}
	if cur, err := kbKVString(e.db, kbPruneStaleV1Key); err != nil {
		return err
	} else if cur != opPath {
		return fmt.Errorf("prune op %s is not the active committed prune (%q)", opPath, cur)
	}
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	store := &kbObjectStore{db: e.db}
	for _, nb := range op.RemovedNodes {
		obj := nb.Object
		if err := store.upsertTx(tx, &obj); err != nil {
			return err
		}
	}
	for _, lk := range op.StaleLinks {
		var srcExists int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id=?`, lk.ToID).Scan(&srcExists); err != nil {
			return err
		}
		if srcExists == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES(?,?,?,?,?,?,?)`,
			lk.FromID, lk.ToID, lk.Relation, lk.State, lk.Holder, lk.Evidence, lk.UpdatedAt); err != nil {
			return err
		}
	}
	now := time.Now().Unix()
	for _, g := range op.StaleGenRows {
		var srcExists int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id=?`, g.SourceID).Scan(&srcExists); err != nil {
			return err
		}
		if srcExists == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_generated(node_id,source_id,input_hash,body,points)
			VALUES(?,?,?,?,?)`, g.NodeID, g.SourceID, g.InputHash, g.Body, g.Points); err != nil {
			return err
		}
		var title, kind string
		if err := tx.QueryRow(`SELECT title,kind FROM kb_objects WHERE object_id=?`, g.NodeID).Scan(&title, &kind); err == nil {
			doc := searchDoc{
				DocID: "kb:generated:" + g.SourceID + ":" + g.NodeID, Kind: searchKindKB,
				Title: title, Body: g.Body, TS: now,
				RouteJSON: kbRouteJSON(&kbObject{ID: g.NodeID, Kind: kind}, kbEvent{}),
			}.withHash()
			if err := upsertSearchDoc(tx, doc); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbPruneStaleV1Key, "rolled_back"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	op.Status = "rolled_back"
	return e.store.writeJSON(opPath, op)
}

func (e *kbEngine) pruneStaleOnce() error {
	done, err := kbKVString(e.db, kbPruneStaleV1Key)
	if err != nil || done != "" {
		return err
	}
	_, err = e.pruneStaleGenerationNodes()
	return err
}
