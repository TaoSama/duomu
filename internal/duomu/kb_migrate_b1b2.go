package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const kbMigrateB1B2V1Key = "kb_migrate_b1b2_v1_done"

type kbMigratedPointKey struct {
	TopicID     string `json:"topic_id"`
	PointID     string `json:"point_id"`
	MigratedAt  int64  `json:"migrated_at,omitempty"`
	ContentHash string `json:"content_hash,omitempty"`
}

func kbTopicPointContentHash(kind string, path []string, text, why, when string) string {
	return kbHash(kind, strings.Join(path, "\x1f"), text, why, when)
}

type kbSearchDocBackup struct {
	DocID     string `json:"doc_id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	TS        int64  `json:"ts"`
	RouteJSON string `json:"route_json"`
}

type kbMigratedTopicSnapshot struct {
	TopicID       string              `json:"topic_id"`
	NextPointSeq  int                 `json:"next_point_seq"`
	Note          string              `json:"note,omitempty"`
	DistillMark   string              `json:"distill_mark,omitempty"`
	DistillAt     int64               `json:"distill_at,omitempty"`
	Dirty         bool                `json:"dirty,omitempty"`
	HadSummary    bool                `json:"had_summary,omitempty"`
	OldSearchDoc  *kbSearchDocBackup  `json:"old_search_doc,omitempty"`
	RemovedLinks  []kbPruneLinkBackup `json:"removed_links,omitempty"`
}

type kbMigratedProjectSnapshot struct {
	ProjectID      string `json:"project_id"`
	DistillMark    string `json:"distill_mark,omitempty"`
	DistillAt      int64  `json:"distill_at,omitempty"`
	Dirty          bool   `json:"dirty,omitempty"`
	CreatedSummary bool   `json:"created_summary,omitempty"`
	CreatedLog     bool   `json:"created_log,omitempty"`
}

type kbMigrateB1B2Op struct {
	OpID             string                      `json:"op_id"`
	Action           string                      `json:"action"`
	Status           string                      `json:"status"` // committed | rolled_back
	At               int64                       `json:"at"`
	MigratedTopics   []string                    `json:"migrated_topics"`
	MigratedProjects []string                    `json:"migrated_projects"`
	InsertedPoints   []kbMigratedPointKey        `json:"inserted_points"`
	InsertedLogIDs   []int64                     `json:"inserted_log_ids"`
	TopicSnapshots   []kbMigratedTopicSnapshot   `json:"topic_snapshots,omitempty"`
	ProjectSnapshots []kbMigratedProjectSnapshot `json:"project_snapshots,omitempty"`
}

type kbMigrateB1B2Report struct {
	OpPath           string `json:"op_path,omitempty"`
	MigratedTopics   int    `json:"migrated_topics"`
	MigratedPoints   int    `json:"migrated_points"`
	MigratedProjects int    `json:"migrated_projects"`
	MigratedLogs     int    `json:"migrated_logs"`
	Skipped          bool   `json:"skipped,omitempty"`
}

// migrateLegacyContributionsToB1B2 converts pre-B1/B2 per-source kb_generated
// rows for topics and projects into point-level kb_topic_points (with source
// attribution) and project timeline kb_project_log entries. Only active,
// unexcluded, non-expired, non-sensitive sources are migrated (matching
// kbContributionWindow). The full reversal manifest is written to .ops/ BEFORE
// tx.Commit so a crash can never leave an empty manifest. Legacy kb_generated
// rows, manual notes (kb_note_owners), merge manifests (kb_merges) and user
// links are preserved untouched.
func (e *kbEngine) migrateLegacyContributionsToB1B2() (kbMigrateB1B2Report, error) {
	var rep kbMigrateB1B2Report
	if e == nil || e.db == nil || e.store == nil {
		return rep, errors.New("knowledge-base engine is not initialized")
	}
	now := e.clock().Unix()
	rows, err := e.db.Query(`SELECT g.node_id, g.source_id, g.input_hash, g.body, g.points,
			o.kind, o.title, s.kind, s.title, s.updated_at, l.evidence
		FROM kb_generated g
		JOIN kb_objects o ON o.object_id=g.node_id
		JOIN kb_objects s ON s.object_id=g.source_id
		JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation=?
		WHERE o.kind IN ('topic','project') AND o.status IN ('active','fading')
			AND s.status IN ('active','fading') AND s.sensitive=0 AND (s.expire_at=0 OR s.expire_at>?)
			AND l.state=?
		ORDER BY o.kind, g.node_id, s.updated_at ASC, g.source_id`,
		kbDerivedLinkRelation, now, kbLinkActive)
	if err != nil {
		return rep, err
	}
	type legacyRow struct {
		nodeID     string
		sourceID   string
		inputHash  string
		body       string
		points     string
		nodeKind   string
		nodeTitle  string
		sourceKind string
		sourceName string
		sourceAt   int64
		evidence   string
	}
	var all []legacyRow
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.nodeID, &r.sourceID, &r.inputHash, &r.body, &r.points,
			&r.nodeKind, &r.nodeTitle, &r.sourceKind, &r.sourceName, &r.sourceAt, &r.evidence); err != nil {
			rows.Close()
			return rep, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	if len(all) == 0 {
		rep.Skipped = true
		return rep, nil
	}

	opID := "migrate-b1b2-" + randomToken()[:10]
	opPath := ".ops/" + opID + ".json"
	op := kbMigrateB1B2Op{
		OpID:   opID,
		Action: "migrate_legacy_to_b1b2",
		Status: "committed",
		At:     now,
	}

	byTopic := map[string][]legacyRow{}
	var topicOrder []string
	byProject := map[string][]legacyRow{}
	var projectOrder []string
	for _, r := range all {
		if r.nodeKind == kbKindTopic {
			if _, seen := byTopic[r.nodeID]; !seen {
				topicOrder = append(topicOrder, r.nodeID)
			}
			byTopic[r.nodeID] = append(byTopic[r.nodeID], r)
		} else if r.nodeKind == kbKindProject {
			if _, seen := byProject[r.nodeID]; !seen {
				projectOrder = append(projectOrder, r.nodeID)
			}
			byProject[r.nodeID] = append(byProject[r.nodeID], r)
		}
	}

	tx, err := e.db.Begin()
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()

	renderedTopics := map[string]string{}
	renderedProjects := map[string]string{}

	// Migrate topics -> kb_topic_points (deduplicating identical (path,text)
	// across sources while preserving every point's sources_json).
	for _, topicID := range topicOrder {
		list := byTopic[topicID]
		var existingCnt int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE topic_id=?`, topicID).Scan(&existingCnt); err != nil {
			return rep, err
		}
		if existingCnt > 0 {
			continue
		}
		topicObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topicID))
		if err != nil {
			continue
		}
		meta, err := loadKBEntityMeta(tx, topicID)
		if err != nil {
			return rep, err
		}
		snap := kbMigratedTopicSnapshot{
			TopicID:      topicID,
			NextPointSeq: meta.NextPointSeq,
			Note:         meta.Note,
			DistillMark:  meta.DistillMark,
			DistillAt:    meta.DistillAt,
			Dirty:        meta.Dirty,
			HadSummary:   e.store.exists(kbTopicSummaryPath(topicID)),
		}
		// Snapshot pre-migration kb:topic:<id> search_doc if present.
		var oldDoc kbSearchDocBackup
		if err := tx.QueryRow(`SELECT doc_id, title, body, ts, route_json FROM search_docs WHERE doc_id=?`,
			"kb:"+kbKindTopic+":"+topicID).Scan(&oldDoc.DocID, &oldDoc.Title, &oldDoc.Body, &oldDoc.TS, &oldDoc.RouteJSON); err == nil {
			snap.OldSearchDoc = &oldDoc
		} else if !errors.Is(err, sql.ErrNoRows) {
			return rep, err
		}
		// Snapshot pipeline-active derived_from links before saveKBTopicPointsTx
		// trims any links that don't have parsed points.
		lkRows, err := tx.Query(`SELECT from_id, to_id, relation, state, holder, evidence, updated_at
			FROM kb_links WHERE from_id=? AND relation=? AND holder=? AND state=?`,
			topicID, kbDerivedLinkRelation, kbWriterPipeline, kbLinkActive)
		if err != nil {
			return rep, err
		}
		var preLinks []kbPruneLinkBackup
		for lkRows.Next() {
			var lk kbPruneLinkBackup
			if err := lkRows.Scan(&lk.FromID, &lk.ToID, &lk.Relation, &lk.State, &lk.Holder, &lk.Evidence, &lk.UpdatedAt); err != nil {
				lkRows.Close()
				return rep, err
			}
			preLinks = append(preLinks, lk)
		}
		lkRows.Close()
		if err := lkRows.Err(); err != nil {
			return rep, err
		}

		var pts []kbStoredTopicPoint
		byKey := map[string]int{}
		keptSources := map[string]bool{}
		seq := max(meta.NextPointSeq, 1)
		for _, r := range list {
			contrib, cErr := kbContributionPoints(r.body, r.points)
			if cErr != nil {
				continue
			}
			for _, p := range contrib.points {
				key := strings.Join(p.Path, "/") + "\x00" + kbNormName(p.Text)
				ref := kbMapSourceRef{Kind: r.sourceKind, ID: r.sourceID, Day: p.When, Evidence: &p}
				keptSources[r.sourceID] = true
				if idx, ok := byKey[key]; ok {
					pts[idx].Sources = kbMergeSourceRefs(pts[idx].Sources, ref)
					if p.When > pts[idx].When {
						pts[idx].When = p.When
					}
					if pts[idx].Why == "" && p.Why != "" {
						pts[idx].Why = p.Why
					}
					continue
				}
				byKey[key] = len(pts)
				pts = append(pts, kbStoredTopicPoint{
					ID:      fmt.Sprintf("p%d", seq),
					Path:    p.Path,
					Kind:    p.Kind,
					Text:    p.Text,
					Why:     p.Why,
					When:    p.When,
					Sources: []kbMapSourceRef{ref},
				})
				seq++
			}
		}
		if len(pts) == 0 {
			continue
		}
		for _, lk := range preLinks {
			if !keptSources[lk.ToID] {
				snap.RemovedLinks = append(snap.RemovedLinks, lk)
			}
		}
		meta.NextPointSeq = seq
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return rep, err
		}
		rendered, err := saveKBTopicPointsTx(context.Background(), tx, topicObj, pts, meta.Note, now)
		if err != nil {
			return rep, err
		}
		for _, p := range pts {
			op.InsertedPoints = append(op.InsertedPoints, kbMigratedPointKey{
				TopicID:     topicID,
				PointID:     p.ID,
				MigratedAt:  now,
				ContentHash: kbTopicPointContentHash(p.Kind, p.Path, p.Text, p.Why, p.When),
			})
		}
		renderedTopics[topicID] = rendered
		op.MigratedTopics = append(op.MigratedTopics, topicID)
		op.TopicSnapshots = append(op.TopicSnapshots, snap)
		rep.MigratedTopics++
		rep.MigratedPoints += len(pts)
	}

	// Migrate projects -> kb_project_log + projects/<id>/summary.md.
	// Stamp distill_mark="migrated:<N>" so deploying does not immediately fire
	// model distillation for all migrated projects until new log lines arrive
	// or the user explicitly enables BackfillDistill.
	for _, projID := range projectOrder {
		list := byProject[projID]
		var existingCnt int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id=?`, projID).Scan(&existingCnt); err != nil {
			return rep, err
		}
		if existingCnt > 0 {
			continue
		}
		meta, err := loadKBEntityMeta(tx, projID)
		if err != nil {
			return rep, err
		}
		snap := kbMigratedProjectSnapshot{
			ProjectID:      projID,
			DistillMark:    meta.DistillMark,
			DistillAt:      meta.DistillAt,
			Dirty:          meta.Dirty,
			CreatedSummary: !e.store.exists(summaryPathFor(&kbObject{ID: projID, Kind: kbKindProject})),
			CreatedLog:     !e.store.exists(kbProjectLogPath(projID)),
		}
		var bodies []string
		insertedLogs := 0
		for _, r := range list {
			entry := kbOneLine(r.evidence)
			if entry == "" {
				firstLine, _, _ := strings.Cut(strings.TrimSpace(r.body), "\n")
				entry = kbOneLine(strings.TrimLeft(firstLine, "# "))
			}
			at := r.sourceAt
			if at == 0 {
				at = now
			}
			if entry != "" {
				res, err := tx.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,distilled,created_at)
					VALUES(?,?,?,?,?,?,?)`, projID, r.sourceID, kbOneLine(r.sourceName), r.inputHash, entry, kbProjectLogDistilledMigrated, at)
				if err != nil {
					return rep, err
				}
				if logID, idErr := res.LastInsertId(); idErr == nil {
					op.InsertedLogIDs = append(op.InsertedLogIDs, logID)
				}
				insertedLogs++
				rep.MigratedLogs++
			}
			if trimmed := strings.TrimSpace(r.body); trimmed != "" {
				bodies = append(bodies, trimmed)
			}
		}
		if meta.DistillMark == "" && insertedLogs > 0 {
			meta.DistillMark = fmt.Sprintf("migrated:%d", insertedLogs)
			meta.DistillAt = now
			meta.Dirty = false
			meta.UpdatedAt = now
			if err := saveKBEntityMetaTx(tx, meta); err != nil {
				return rep, err
			}
		}
		if len(bodies) > 0 {
			renderedProjects[projID] = bodies[len(bodies)-1]
		}
		op.MigratedProjects = append(op.MigratedProjects, projID)
		op.ProjectSnapshots = append(op.ProjectSnapshots, snap)
		rep.MigratedProjects++
	}

	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbMigrateB1B2V1Key, opPath); err != nil {
		return rep, err
	}
	// Persist the complete reversal manifest BEFORE committing the transaction
	// so a crash after commit can never leave an incomplete recovery file.
	if err := e.store.writeJSON(opPath, op); err != nil {
		return rep, err
	}
	if err := tx.Commit(); err != nil {
		_ = e.store.remove(opPath)
		return rep, err
	}

	for topicID, rendered := range renderedTopics {
		if err := e.store.writeText(kbTopicSummaryPath(topicID), rendered); err != nil {
			log.Printf("knowledge-base: write migrated topic summary %s: %v", topicID, err)
		}
	}
	for projID, summary := range renderedProjects {
		if !e.store.exists(summaryPathFor(&kbObject{ID: projID, Kind: kbKindProject})) {
			if err := e.store.writeText(summaryPathFor(&kbObject{ID: projID, Kind: kbKindProject}), summary); err != nil {
				log.Printf("knowledge-base: write migrated project summary %s: %v", projID, err)
			}
		}
		if err := e.ingest.materializeProjectLog(projID); err != nil {
			log.Printf("knowledge-base: materialize migrated project log %s: %v", projID, err)
		}
	}

	rep.OpPath = opPath
	return rep, nil
}

// rollbackLegacyContributionsB1B2 reverses ONLY the rows inserted by a B1/B2
// migration from its .ops/ manifest, preserving any post-migration merged
// topic points or log entries, restoring pre-migration metadata/links/search
// docs, skipping any sources forgotten since migration, and recording a
// "rolled_back" sentinel in kv so startup does not automatically re-migrate.
func (e *kbEngine) rollbackLegacyContributionsB1B2(opPath string) error {
	if e == nil || e.db == nil || e.store == nil {
		return errors.New("knowledge-base engine is not initialized")
	}
	var op kbMigrateB1B2Op
	if err := e.store.readJSON(opPath, &op); err != nil {
		return fmt.Errorf("read b1b2 migrate op %s: %w", opPath, err)
	}
	if op.Status == "rolled_back" {
		return nil
	}
	// Refuse to roll back an orphan manifest left behind by a crash between
	// writeJSON and tx.Commit; its AUTOINCREMENT log IDs could collide with a
	// subsequent migration.
	if cur, err := kbKVString(e.db, kbMigrateB1B2V1Key); err != nil {
		return err
	} else if cur != opPath {
		return fmt.Errorf("b1b2 migrate op %s is not the active committed migration (%q)", opPath, cur)
	}
	now := e.clock().Unix()
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, pk := range op.InsertedPoints {
		if pk.ContentHash != "" || pk.MigratedAt != 0 {
			var kind, pathJSON, text, why, whenDay string
			var updatedAt int64
			err := tx.QueryRow(`SELECT kind, path_json, text, why, when_day, updated_at
				FROM kb_topic_points WHERE topic_id=? AND point_id=?`, pk.TopicID, pk.PointID).
				Scan(&kind, &pathJSON, &text, &why, &whenDay, &updatedAt)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			var path []string
			_ = json.Unmarshal([]byte(pathJSON), &path)
			if (pk.ContentHash != "" && kbTopicPointContentHash(kind, path, text, why, whenDay) != pk.ContentHash) ||
				(pk.MigratedAt != 0 && updatedAt != pk.MigratedAt) {
				// Point was updated by a post-migration topic merge; preserve it.
				continue
			}
		}
		if _, err := tx.Exec(`DELETE FROM kb_topic_points WHERE topic_id=? AND point_id=?`, pk.TopicID, pk.PointID); err != nil {
			return err
		}
	}
	for _, logID := range op.InsertedLogIDs {
		if _, err := tx.Exec(`DELETE FROM kb_project_log WHERE log_id=?`, logID); err != nil {
			return err
		}
	}

	// Restore per-topic state: if post-migration points survive, re-render from
	// those surviving points; otherwise restore pre-migration meta, links and
	// search_docs exactly.
	rerenderTopics := map[string]string{}
	removeTopicSummaries := []string{}
	for _, snap := range op.TopicSnapshots {
		topicObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, snap.TopicID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		for _, lk := range snap.RemovedLinks {
			// Never restore links pointing to sources forgotten since migration.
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
		remaining, err := loadKBTopicPoints(tx, snap.TopicID)
		if err != nil {
			return err
		}
		if len(remaining) > 0 {
			meta, err := loadKBEntityMeta(tx, snap.TopicID)
			if err != nil {
				return err
			}
			rendered, err := saveKBTopicPointsTx(context.Background(), tx, topicObj, remaining, meta.Note, now)
			if err != nil {
				return err
			}
			rerenderTopics[snap.TopicID] = rendered
			continue
		}
		meta, err := loadKBEntityMeta(tx, snap.TopicID)
		if err != nil {
			return err
		}
		meta.NextPointSeq = max(snap.NextPointSeq, 1)
		if !meta.isLocked("note") {
			meta.Note = snap.Note
		}
		meta.DistillMark = snap.DistillMark
		meta.DistillAt = snap.DistillAt
		meta.Dirty = snap.Dirty
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return err
		}
		docID := "kb:" + kbKindTopic + ":" + snap.TopicID
		if snap.OldSearchDoc != nil {
			doc := searchDoc{
				DocID: snap.OldSearchDoc.DocID, Kind: searchKindKB,
				Title: snap.OldSearchDoc.Title, Body: snap.OldSearchDoc.Body,
				TS: snap.OldSearchDoc.TS, RouteJSON: snap.OldSearchDoc.RouteJSON,
			}.withHash()
			if err := upsertSearchDoc(tx, doc); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id=?)`, docID); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id=?`, docID); err != nil {
				return err
			}
		}
		if !snap.HadSummary {
			removeTopicSummaries = append(removeTopicSummaries, snap.TopicID)
		}
	}

	rerenderProjects := []string{}
	removeProjectSummaries := []string{}
	for _, snap := range op.ProjectSnapshots {
		var exists int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id=?`, snap.ProjectID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			continue
		}
		meta, err := loadKBEntityMeta(tx, snap.ProjectID)
		if err != nil {
			return err
		}
		meta.DistillMark = snap.DistillMark
		meta.DistillAt = snap.DistillAt
		meta.Dirty = snap.Dirty
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return err
		}
		rerenderProjects = append(rerenderProjects, snap.ProjectID)
		if snap.CreatedSummary {
			removeProjectSummaries = append(removeProjectSummaries, snap.ProjectID)
		}
	}

	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbMigrateB1B2V1Key, "rolled_back"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	for topicID, rendered := range rerenderTopics {
		if err := e.store.writeText(kbTopicSummaryPath(topicID), rendered); err != nil {
			log.Printf("knowledge-base: rewrite topic summary after rollback %s: %v", topicID, err)
		}
	}
	for _, topicID := range removeTopicSummaries {
		if err := e.store.remove(kbTopicSummaryPath(topicID)); err != nil {
			log.Printf("knowledge-base: remove topic summary after rollback %s: %v", topicID, err)
		}
	}
	for _, projID := range rerenderProjects {
		if err := e.ingest.materializeProjectLog(projID); err != nil {
			log.Printf("knowledge-base: materialize project log after rollback %s: %v", projID, err)
		}
	}
	for _, projID := range removeProjectSummaries {
		if err := e.store.remove(summaryPathFor(&kbObject{ID: projID, Kind: kbKindProject})); err != nil {
			log.Printf("knowledge-base: remove project summary after rollback %s: %v", projID, err)
		}
	}
	op.Status = "rolled_back"
	return e.store.writeJSON(opPath, op)
}

func (e *kbEngine) migrateB1B2Once() error {
	done, err := kbKVString(e.db, kbMigrateB1B2V1Key)
	if err != nil || done != "" {
		return err
	}
	_, err = e.migrateLegacyContributionsToB1B2()
	return err
}

// scrubOpsForForgottenSource strips entries referencing forgotten source IDs
// from .ops/prune-stale-*.json and .ops/migrate-b1b2-*.json so forgotten
// content never lingers in backup manifests or gets restored by a rollback.
// rewrittenTopics survive but quoted a forgotten source, so their pre-migration
// text cannot be split by source and is dropped as a whole.
func (e *kbEngine) scrubOpsForForgottenSource(removedObjectIDs []string, rewrittenTopics ...string) {
	if e == nil || e.store == nil || len(removedObjectIDs) == 0 {
		return
	}
	removed := make(map[string]bool, len(removedObjectIDs))
	for _, id := range removedObjectIDs {
		if id != "" {
			removed[id] = true
		}
	}
	opsDir := filepath.Join(e.store.root, ".ops")
	entries, err := os.ReadDir(opsDir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		rel := ".ops/" + ent.Name()
		switch {
		case strings.HasPrefix(ent.Name(), "prune-stale-"):
			var op kbPruneStaleOp
			if err := e.store.readJSON(rel, &op); err != nil {
				continue
			}
			changed := false
			keptGen := op.StaleGenRows[:0]
			for _, g := range op.StaleGenRows {
				if removed[g.SourceID] || removed[g.NodeID] {
					changed = true
					continue
				}
				keptGen = append(keptGen, g)
			}
			op.StaleGenRows = keptGen
			keptLinks := op.StaleLinks[:0]
			for _, lk := range op.StaleLinks {
				if removed[lk.FromID] || removed[lk.ToID] {
					changed = true
					continue
				}
				keptLinks = append(keptLinks, lk)
			}
			op.StaleLinks = keptLinks
			keptNodes := op.RemovedNodes[:0]
			for _, nb := range op.RemovedNodes {
				if removed[nb.Object.ID] {
					changed = true
					continue
				}
				keptNodes = append(keptNodes, nb)
			}
			op.RemovedNodes = keptNodes
			if changed {
				if err := e.store.writeJSON(rel, op); err != nil {
					log.Printf("knowledge-base: scrub %s: %v", rel, err)
				}
			}
		case strings.HasPrefix(ent.Name(), "migrate-b1b2-"):
			var op kbMigrateB1B2Op
			if err := e.store.readJSON(rel, &op); err != nil {
				continue
			}
			changed := false
			for i := range op.TopicSnapshots {
				snap := &op.TopicSnapshots[i]
				if removed[snap.TopicID] {
					snap.OldSearchDoc, snap.Note = nil, ""
					snap.RemovedLinks = nil
					changed = true
					continue
				}
				keptLinks := snap.RemovedLinks[:0]
				for _, lk := range snap.RemovedLinks {
					if removed[lk.FromID] || removed[lk.ToID] {
						changed = true
						continue
					}
					keptLinks = append(keptLinks, lk)
				}
				snap.RemovedLinks = keptLinks
				if slices.Contains(rewrittenTopics, snap.TopicID) && (snap.OldSearchDoc != nil || snap.Note != "") {
					snap.OldSearchDoc, snap.Note = nil, ""
					changed = true
				}
				if snap.OldSearchDoc != nil {
					// If any removed link came from this snapshot, avoid retaining stale body text.
					for id := range removed {
						if strings.Contains(snap.OldSearchDoc.RouteJSON, id) {
							snap.OldSearchDoc = nil
							changed = true
							break
						}
					}
				}
			}
			if changed {
				if err := e.store.writeJSON(rel, op); err != nil {
					log.Printf("knowledge-base: scrub %s: %v", rel, err)
				}
			}
		}
	}
}
