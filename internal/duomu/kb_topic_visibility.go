package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
)

type kbDBQuerier interface {
	kbQuerier
	kbRowQuerier
}

// kbPointSourcesAllVisible is the single canonical visibility rule for a stored
// topic point: every source backing the point must be usable. Mixed-source points
// whose provenance cannot be cleanly split are hidden as a whole until all backing
// sources are visible again or visible sources re-extract cleanly. A point that
// names no source cannot be traced and is hidden as well.
func kbPointSourcesAllVisible(sources []kbMapSourceRef, usable func(kbMapSourceRef) bool) bool {
	return len(sources) > 0 && !slices.ContainsFunc(sources, func(s kbMapSourceRef) bool { return s.ID == "" || !usable(s) })
}

// kbTopicDerivedStaleWith reports whether a topic's materialized summary,
// search_docs or unlocked meta.Note can no longer be trusted against the
// topic's currently visible points. Callers fail closed when true.
func kbTopicDerivedStaleWith(q kbDBQuerier, topic *kbObject, meta kbEntityMeta, allPoints, visible []kbStoredTopicPoint) (bool, error) {
	if topic == nil || topic.Kind != kbKindTopic {
		return false, nil
	}
	body, legacy, err := kbTopicCurrentBody(q, topic, meta, allPoints, visible)
	if err != nil {
		return true, err
	}
	if kbTopicNoteHidden(meta, allPoints, visible, legacy) {
		return true, nil
	}
	if len(allPoints) == 0 && !legacy && topic.OutputHash == "" {
		return false, nil
	}
	return kbHash(body) != topic.OutputHash, nil
}

// Content invalidation never revokes a human's explicit title-only publication.
// Only setPrivate grants/revokes it. Public reads recheck the owner and title.
func kbDeleteTopicSearchDocsTx(tx *sql.Tx, topicID string) error {
	_, err := deleteSearchDoc(tx, "kb:topic:"+topicID)
	return err
}

// kbTopicsCiting lists every topic referencing any of the sources, directly or
// through an archive that depends on them.
func kbTopicsCiting(q kbQuerier, sourceIDs []string) ([]string, error) {
	if len(sourceIDs) == 0 {
		return nil, nil
	}
	sourceIDs, err := kbDependentSources(q, sourceIDs)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(sourceIDs)
	if err != nil {
		return nil, err
	}
	return kbStringColumn(q.Query(`WITH src(id) AS MATERIALIZED (SELECT value FROM json_each(?))
		SELECT object_id FROM kb_objects WHERE kind='topic' AND object_id IN (
			SELECT p.topic_id FROM kb_topic_points p, json_each(p.sources_json) r WHERE json_extract(r.value,'$.id') IN src
			UNION SELECT topic_id FROM kb_topic_pending WHERE source_id IN src
			UNION SELECT node_id FROM kb_generated WHERE source_id IN src
			UNION SELECT to_id FROM kb_links WHERE from_id IN src
			UNION SELECT from_id FROM kb_links WHERE to_id IN src)`, string(data)))
}

// kbInvalidateTopicsForSourceTx marks every topic citing sourceIDs as stale,
// clears unlocked topic notes and removes stale search_docs so hidden content
// cannot leak before rebuild completes. Newly hidden edges share the same repair
// scheduling logic as offline visibility changes.
func kbInvalidateTopicsForSourceTx(tx *sql.Tx, sourceIDs []string, now int64) ([]string, error) {
	topics, err := kbTopicsCiting(tx, sourceIDs)
	if err != nil || len(topics) == 0 {
		return nil, err
	}
	return topics, kbInvalidateTopicsTx(tx, topics, now)
}

func kbInvalidateTopicsTx(tx *sql.Tx, topicIDs []string, now int64) error {
	for _, id := range topicIDs {
		if _, err := tx.Exec(`UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`,
			kbSummaryInvalidated, now, id); err != nil {
			return err
		}
		meta, err := loadKBEntityMeta(tx, id)
		if err != nil {
			return err
		}
		meta.Dirty = true
		if !meta.isLocked("note") {
			meta.Note = ""
		}
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return err
		}
		if err := kbDeleteTopicSearchDocsTx(tx, id); err != nil {
			return err
		}
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	return kbTrackTopicRepairsTx(tx, topicIDs, now, false)
}

// kbDependentSources adds the archives whose visibility follows the given
// ones: a document inherits its chat's access, a project stands for its inputs,
// and an archive they were once merged into may still be cited for their text.
// Topics can cite any of these instead of the original conversation.
func kbDependentSources(q kbQuerier, ids []string) ([]string, error) {
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return kbStringColumn(q.Query(`WITH RECURSIVE src(id) AS (
		SELECT value FROM json_each(?)
		UNION SELECT past.src FROM src JOIN kb_past_merges past ON past.other=src.id
		UNION SELECT i.object_id FROM src JOIN kb_items i ON i.source_chat_id=src.id
		UNION SELECT g.project_id FROM src JOIN kb_project_log g ON g.source_id=src.id
		UNION SELECT l.from_id FROM src JOIN kb_links l ON l.to_id=src.id AND l.relation='derived_from'
			JOIN kb_objects o ON o.object_id=l.from_id AND o.kind IN ('doc','project')
	) SELECT id FROM src WHERE id<>''`, string(data)))
}

// kbRefreshTopicsForPairTx refreshes topics affected by excluding or allowing
// a link. The pair names a topic directly, or an archive that topics cite.
func kbRefreshTopicsForPairTx(tx *sql.Tx, idA, idB string, now int64) (map[string]string, error) {
	rows, err := tx.Query(`SELECT object_id,kind FROM kb_objects WHERE object_id IN (?,?)`, idA, idB)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var topics, derived []string
	for rows.Next() {
		var id, kind string
		if err := rows.Scan(&id, &kind); err != nil {
			return nil, err
		}
		switch kind {
		case kbKindTopic:
			topics = append(topics, id)
		case kbKindDoc, kbKindProject:
			derived = append(derived, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch {
	case len(topics) == 2:
		return nil, nil // A link between two topics carries no evidence.
	case len(topics) == 1:
		if err := kbInvalidateTopicsTx(tx, topics, now); err != nil {
			return nil, err
		}
	default:
		if topics, err = kbInvalidateTopicsForSourceTx(tx, derived, now); err != nil {
			return nil, err
		}
	}
	return kbRebuildTopicsTx(tx, topics, now)
}

// kbRefreshTopicsForSourceTx applies a source's new visibility to every topic
// citing it. Hiding keeps the remaining evidence searchable and restoring
// brings the rest back at once, instead of at the next daily reconcile.
func kbRefreshTopicsForSourceTx(tx *sql.Tx, sourceID string, now int64) (map[string]string, error) {
	topics, err := kbInvalidateTopicsForSourceTx(tx, []string{sourceID}, now)
	if err != nil {
		return nil, err
	}
	return kbRebuildTopicsTx(tx, append(topics, sourceID), now)
}

// kbRebuildTopicsTx reindexes the readable topics among ids and returns their
// rendered summaries, to be written once the transaction commits.
func kbRebuildTopicsTx(tx *sql.Tx, ids []string, now int64) (map[string]string, error) {
	summaries := map[string]string{}
	for _, id := range ids {
		topic, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumnsO+` FROM kb_objects o
			WHERE o.object_id=? AND o.kind='topic' AND `+kbLiveLinkTarget, id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rendered, wrote, err := kbRebuildTopicDerivedTx(context.Background(), tx, topic, now)
		if err != nil {
			return nil, err
		}
		if wrote {
			summaries[id] = rendered
		}
	}
	if len(summaries) > 0 {
		if _, err := bumpSearchDeleteGenTx(tx); err != nil {
			return nil, err
		}
	}
	return summaries, nil
}

// The index is authoritative. Reconcile repairs a file that could not be written.
func (e *kbEngine) writeTopicSummaries(summaries map[string]string) (failures []string) {
	if e == nil {
		return nil
	}
	for id, rendered := range summaries {
		if err := e.store.writeText(kbTopicSummaryPath(id), rendered); err != nil {
			log.Printf("knowledge-base: write topic summary %s: %v", id, err)
			failures = append(failures, id+": "+err.Error())
		}
	}
	return failures
}

// kbRebuildTopicDerivedTx rebuilds a topic's search_docs, derived_from links,
// unlocked note (cleared if stale) and output_hash strictly from currently
// visible points while preserving hidden points in kb_topic_points so restoring
// a source restores them cleanly.
func kbRebuildTopicDerivedTx(ctx context.Context, tx *sql.Tx, topic *kbObject, now int64) (rendered string, wroteSummary bool, err error) {
	if topic == nil || topic.Kind != kbKindTopic {
		return "", false, nil
	}
	allPoints, err := loadKBTopicPoints(tx, topic.ID)
	if err != nil {
		return "", false, err
	}
	meta, err := loadKBEntityMeta(tx, topic.ID)
	if err != nil {
		return "", false, err
	}
	allPending, err := loadKBTopicPending(tx, topic.ID, kbTopicPendingCap)
	if err != nil {
		return "", false, err
	}
	visiblePts, _, access, err := kbPartitionTopicPointsByVisibility(tx, topic.ID, allPoints, now)
	if err != nil {
		return "", false, err
	}
	stale, err := kbTopicDerivedStaleWith(tx, topic, meta, allPoints, visiblePts)
	if err != nil {
		return "", false, err
	}
	if !meta.isLocked("note") && stale {
		meta.Note = ""
	}
	visPend := kbFilterVisibleTopicPending(allPending, access, 0)
	meta.Dirty = len(visPend) > 0
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return "", false, err
	}
	if len(allPoints) == 0 {
		body, legacy, err := kbTopicCurrentBody(tx, topic, meta, allPoints, visiblePts)
		if err != nil {
			return "", false, err
		}
		if legacy {
			// Legacy lineage is owned by kb_generated. Saving an empty point
			// set instead would drop every derived_from link, including live ones.
			return body, true, kbIndexTopicBodyTx(ctx, tx, topic, body, body != "", now)
		}
	}
	rendered, err = saveKBTopicPointsTx(ctx, tx, topic, allPoints, meta.Note, now)
	if err != nil {
		return "", false, err
	}
	return rendered, true, nil
}

// reconcileDerivedTopics repairs stale or drifted topic summaries and
// search_docs (including topics whose sources became sensitive, excluded,
// expired or restored without a write-path trigger).
func (in *kbIngest) reconcileDerivedTopics() error {
	now := in.engine.clock().Unix()
	if err := in.removeMisroutedTopicDocs(); err != nil {
		return err
	}
	rows, err := in.engine.db.Query(`SELECT `+kbObjectColumns+` FROM kb_objects
		WHERE kind=? AND status IN (?,?) AND sensitive=0
			AND (output_hash<>'' OR EXISTS (SELECT 1 FROM kb_topic_points p WHERE p.topic_id=kb_objects.object_id)
				OR EXISTS (SELECT 1 FROM kb_generated g WHERE g.node_id=kb_objects.object_id))`,
		kbKindTopic, kbObjectActive, kbObjectFading)
	if err != nil {
		return err
	}
	var topics []*kbObject
	for rows.Next() {
		obj, err := scanKBObject(rows)
		if err != nil {
			rows.Close()
			return err
		}
		topics = append(topics, obj)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, topic := range topics {
		view, err := kbLoadTopicViews(in.engine.db, []string{topic.ID}, now)
		if err != nil {
			return err
		}
		meta, err := loadKBEntityMeta(in.engine.db, topic.ID)
		if err != nil {
			return err
		}
		pts := view[topic.ID]
		body, legacy, err := kbTopicCurrentBody(in.engine.db, topic, meta, pts.All, pts.Visible)
		if err != nil {
			return err
		}
		needRebuild := kbHash(body) != topic.OutputHash || kbTopicNoteHidden(meta, pts.All, pts.Visible, legacy)
		if !needRebuild {
			sumPath := kbTopicSummaryPath(topic.ID)
			b, rErr := in.engine.store.readText(sumPath)
			if errors.Is(rErr, os.ErrNotExist) || (rErr == nil && topic.OutputHash != "" && kbHash(string(b)) != topic.OutputHash) {
				needRebuild = true
			} else if rErr != nil {
				return rErr
			}
		}
		if !needRebuild {
			wantDoc := len(pts.Visible) > 0 || strings.TrimSpace(meta.Note) != "" || (legacy && body != "")
			var matches bool
			err := in.engine.db.QueryRow(`SELECT body=? AND title=? AND meta='' AND kind=?
				FROM search_docs WHERE doc_id=?`, body, topic.Title, searchKindKB, "kb:topic:"+topic.ID).Scan(&matches)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				needRebuild = wantDoc
			case err != nil:
				return err
			default:
				needRebuild = !wantDoc || !matches
			}
		}
		if !needRebuild {
			continue
		}
		tx, err := in.engine.db.Begin()
		if err != nil {
			return err
		}
		fresh, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topic.ID))
		if errors.Is(err, sql.ErrNoRows) {
			tx.Rollback()
			continue
		}
		if err != nil {
			tx.Rollback()
			return err
		}
		rendered, wrote, err := kbRebuildTopicDerivedTx(context.Background(), tx, fresh, now)
		if err != nil {
			tx.Rollback()
			return err
		}
		if _, err := bumpSearchDeleteGenTx(tx); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if wrote {
			if err := in.engine.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
				log.Printf("knowledge-base: reconcile topic summary %s: %v", topic.ID, err)
			}
		}
	}
	return in.reconcileTopicRepairs(now)
}
