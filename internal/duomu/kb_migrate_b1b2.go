package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
)

const kbMigrateB1B2V1Key = "kb_migrate_b1b2_v1_done"

type kbMigrateB1B2Op struct {
	OpID             string                   `json:"op_id"`
	Action           string                   `json:"action"`
	Status           string                   `json:"status"` // prepared | committed | rolled_back
	At               int64                    `json:"at"`
	BackedUpGenRows  []kbPruneGeneratedBackup `json:"backed_up_generated"`
	MigratedTopics   []string                 `json:"migrated_topics"`
	MigratedProjects []string                 `json:"migrated_projects"`
	InsertedLogIDs   []int64                  `json:"inserted_log_ids"`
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
// attribution) and project timeline kb_project_log entries, writing a full
// rollback backup manifest to .ops/ before any mutation. Manual notes
// (kb_note_owners), merge manifests (kb_merges) and links are preserved.
func (e *kbEngine) migrateLegacyContributionsToB1B2() (kbMigrateB1B2Report, error) {
	var rep kbMigrateB1B2Report
	if e == nil || e.db == nil || e.store == nil {
		return rep, errors.New("knowledge-base engine is not initialized")
	}
	rows, err := e.db.Query(`SELECT g.node_id, g.source_id, g.input_hash, g.body, g.points,
			o.kind, o.title, COALESCE(s.kind,'chat'), COALESCE(s.title,''), COALESCE(s.updated_at,0),
			COALESCE((SELECT l.evidence FROM kb_links l WHERE l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation=? LIMIT 1), '')
		FROM kb_generated g
		JOIN kb_objects o ON o.object_id=g.node_id
		LEFT JOIN kb_objects s ON s.object_id=g.source_id
		WHERE o.kind IN ('topic','project') AND o.status IN ('active','fading')
		ORDER BY o.kind, g.node_id, COALESCE(s.updated_at,0) ASC, g.source_id`, kbDerivedLinkRelation)
	if err != nil {
		return rep, err
	}
	type legacyRow struct {
		backup     kbPruneGeneratedBackup
		nodeKind   string
		nodeTitle  string
		sourceKind string
		sourceName string
		sourceAt   int64
		evidence   string
	}
	var all []legacyRow
	var backups []kbPruneGeneratedBackup
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.backup.NodeID, &r.backup.SourceID, &r.backup.InputHash, &r.backup.Body, &r.backup.Points,
			&r.nodeKind, &r.nodeTitle, &r.sourceKind, &r.sourceName, &r.sourceAt, &r.evidence); err != nil {
			rows.Close()
			return rep, err
		}
		all = append(all, r)
		backups = append(backups, r.backup)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	if len(all) == 0 {
		rep.Skipped = true
		return rep, nil
	}

	now := e.clock().Unix()
	opID := "migrate-b1b2-" + randomToken()[:10]
	opPath := ".ops/" + opID + ".json"
	op := kbMigrateB1B2Op{
		OpID:            opID,
		Action:          "migrate_legacy_to_b1b2",
		Status:          "prepared",
		At:              now,
		BackedUpGenRows: backups,
	}
	if err := e.store.writeJSON(opPath, op); err != nil {
		return rep, err
	}

	byTopic := map[string][]legacyRow{}
	byProject := map[string][]legacyRow{}
	for _, r := range all {
		if r.nodeKind == kbKindTopic {
			byTopic[r.backup.NodeID] = append(byTopic[r.backup.NodeID], r)
		} else if r.nodeKind == kbKindProject {
			byProject[r.backup.NodeID] = append(byProject[r.backup.NodeID], r)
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
	for topicID, list := range byTopic {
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
		var pts []kbStoredTopicPoint
		byKey := map[string]int{}
		seq := max(meta.NextPointSeq, 1)
		for _, r := range list {
			contrib, cErr := kbContributionPoints(r.backup.Body, r.backup.Points)
			if cErr != nil {
				continue
			}
			for _, p := range contrib.points {
				key := strings.Join(p.Path, "/") + "\x00" + kbNormName(p.Text)
				ref := kbMapSourceRef{Kind: r.sourceKind, ID: r.backup.SourceID, Day: p.When}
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
		meta.NextPointSeq = seq
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return rep, err
		}
		rendered, err := saveKBTopicPointsTx(context.Background(), tx, topicObj, pts, meta.Note, now)
		if err != nil {
			return rep, err
		}
		renderedTopics[topicID] = rendered
		op.MigratedTopics = append(op.MigratedTopics, topicID)
		rep.MigratedTopics++
		rep.MigratedPoints += len(pts)
	}

	// Migrate projects -> kb_project_log + projects/<id>/summary.md.
	for projID, list := range byProject {
		var existingCnt int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id=?`, projID).Scan(&existingCnt); err != nil {
			return rep, err
		}
		if existingCnt > 0 {
			continue
		}
		var bodies []string
		for _, r := range list {
			entry := kbOneLine(r.evidence)
			if entry == "" {
				firstLine, _, _ := strings.Cut(strings.TrimSpace(r.backup.Body), "\n")
				entry = kbOneLine(strings.TrimLeft(firstLine, "# "))
			}
			at := r.sourceAt
			if at == 0 {
				at = now
			}
			if entry != "" {
				res, err := tx.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
					VALUES(?,?,?,?,?,?)`, projID, r.backup.SourceID, kbOneLine(r.sourceName), r.backup.InputHash, entry, at)
				if err != nil {
					return rep, err
				}
				if logID, idErr := res.LastInsertId(); idErr == nil {
					op.InsertedLogIDs = append(op.InsertedLogIDs, logID)
				}
				rep.MigratedLogs++
			}
			if trimmed := strings.TrimSpace(r.backup.Body); trimmed != "" {
				bodies = append(bodies, trimmed)
			}
		}
		if len(bodies) > 0 {
			// Keep the newest contribution body as the baseline summary.md.
			renderedProjects[projID] = bodies[len(bodies)-1]
		}
		op.MigratedProjects = append(op.MigratedProjects, projID)
		rep.MigratedProjects++
	}

	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbMigrateB1B2V1Key, opPath); err != nil {
		return rep, err
	}
	if err := tx.Commit(); err != nil {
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

	op.Status = "committed"
	if err := e.store.writeJSON(opPath, op); err != nil {
		log.Printf("knowledge-base: finalize b1b2 migrate op %s: %v", opPath, err)
	}
	rep.OpPath = opPath
	return rep, nil
}

// rollbackLegacyContributionsB1B2 reverses a B1/B2 migration from its .ops/
// backup manifest, restoring the pre-migration state without touching user
// notes or merge records.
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
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, topicID := range op.MigratedTopics {
		if _, err := tx.Exec(`DELETE FROM kb_topic_points WHERE topic_id=?`, topicID); err != nil {
			return err
		}
	}
	for _, logID := range op.InsertedLogIDs {
		if _, err := tx.Exec(`DELETE FROM kb_project_log WHERE log_id=?`, logID); err != nil {
			return err
		}
	}
	for _, g := range op.BackedUpGenRows {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_generated(node_id,source_id,input_hash,body,points)
			VALUES(?,?,?,?,?)`, g.NodeID, g.SourceID, g.InputHash, g.Body, g.Points); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM kv WHERE k=?`, kbMigrateB1B2V1Key); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, topicID := range op.MigratedTopics {
		_ = e.store.remove(kbTopicSummaryPath(topicID))
	}
	for _, projID := range op.MigratedProjects {
		_ = e.store.remove(kbProjectLogPath(projID))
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
