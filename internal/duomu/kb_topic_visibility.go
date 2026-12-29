package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
)

type kbDBQuerier interface {
	kbQuerier
	kbRowQuerier
}

// kbPointSourcesAllVisible is the single canonical visibility rule for a stored
// topic point: every source backing the point must be currently live (active or
// fading, non-sensitive, non-expired) and not excluded on kb_links for the
// topic. Mixed-source points whose provenance cannot be cleanly split are
// hidden as a whole until all backing sources are visible again or visible
// sources re-extract cleanly.
func kbPointSourcesAllVisible(sources []kbMapSourceRef, live, excluded map[string]bool) bool {
	if len(sources) == 0 {
		return true
	}
	for _, s := range sources {
		if s.ID == "" || !live[s.ID] || excluded[s.ID] {
			return false
		}
	}
	return true
}

// kbTopicDerivedStaleWith reports whether a topic's materialized summary,
// search_docs or unlocked meta.Note can no longer be trusted against the
// topic's currently visible points. Callers fail closed when true.
func kbTopicDerivedStaleWith(q kbDBQuerier, topic *kbObject, meta kbEntityMeta, allPoints, visible []kbStoredTopicPoint) (bool, error) {
	if topic == nil || topic.Kind != kbKindTopic {
		return false, nil
	}
	if topic.OutputHash == kbSummaryInvalidated {
		return true, nil
	}
	if len(allPoints) == 0 {
		if topic.OutputHash == "" {
			return false, nil
		}
		var legacyCnt int
		if err := q.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, topic.ID).Scan(&legacyCnt); err != nil {
			return true, err
		}
		if legacyCnt > 0 {
			return false, nil
		}
		rendered, err := renderKBTopicPointsSummary(topic.Title, meta.Note, nil)
		if err != nil {
			return true, err
		}
		return kbHash(rendered) != topic.OutputHash, nil
	}
	if topic.OutputHash == "" {
		return true, nil
	}
	rendered, err := renderKBTopicPointsSummary(topic.Title, meta.Note, visible)
	if err != nil {
		return true, err
	}
	return kbHash(rendered) != topic.OutputHash, nil
}

// kbTopicDerivedStale loads a topic's points and meta and evaluates whether its
// derived summary/search/note state is stale against current source visibility.
func kbTopicDerivedStale(q kbDBQuerier, topic *kbObject, now int64) (stale bool, visible, hidden []kbStoredTopicPoint, meta kbEntityMeta, err error) {
	if topic == nil || topic.Kind != kbKindTopic {
		return false, nil, nil, kbEntityMeta{}, nil
	}
	meta, err = loadKBEntityMeta(q, topic.ID)
	if err != nil {
		return true, nil, nil, kbEntityMeta{}, err
	}
	allPoints, err := loadKBTopicPoints(q, topic.ID)
	if err != nil {
		return true, nil, nil, meta, err
	}
	visible, hidden, _, _, err = kbPartitionTopicPointsByVisibility(q, topic.ID, allPoints, now)
	if err != nil {
		return true, nil, nil, meta, err
	}
	stale, err = kbTopicDerivedStaleWith(q, topic, meta, allPoints, visible)
	return stale, visible, hidden, meta, err
}

func (e *kbEngine) kbTopicDerivedStaleByID(topicID string, now int64) (bool, error) {
	topic, err := scanKBObject(e.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, topicID))
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	if topic.Status == kbObjectTrashed || topic.Sensitive || (topic.ExpireAt > 0 && topic.ExpireAt <= now) {
		return true, nil
	}
	stale, _, _, _, err := kbTopicDerivedStale(e.db, topic, now)
	return stale, err
}

func kbDeleteTopicSearchDocsTx(tx *sql.Tx, topicID string) error {
	for _, docID := range []string{"kb:" + kbKindTopic + ":" + topicID, "kbpub:" + kbKindTopic + ":" + topicID} {
		if _, err := deleteSearchDoc(tx, docID); err != nil {
			return err
		}
	}
	return nil
}

// kbResetSourceTopicDistillTx marks a surviving live source eligible to
// re-extract topic candidates cleanly after a mixed-source point containing it
// was hidden or dropped.
func kbResetSourceTopicDistillTx(tx *sql.Tx, srcID string, now int64) error {
	if srcID == "" {
		return nil
	}
	var kind string
	err := tx.QueryRow(`SELECT kind FROM kb_objects WHERE object_id=?
		AND status IN (?,?) AND sensitive=0 AND (expire_at=0 OR expire_at>?)`,
		srcID, kbObjectActive, kbObjectFading, now).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !kbRawKinds[kind] && kind != kbKindProject {
		return nil
	}
	if _, err := tx.Exec(`UPDATE kb_entity_meta SET distill_mark='', distill_at=0, updated_at=? WHERE object_id=?`,
		now, srcID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_jobs WHERE object_id=? AND lane=? AND status IN ('done','failed')`,
		srcID, kbLaneTopic); err != nil {
		return err
	}
	return nil
}

// kbInvalidateTopicsForSourceTx marks every topic referencing any source in
// sourceIDs as stale, clears unlocked topic notes and removes stale search_docs
// so hidden content cannot leak before rebuild completes. When hiding is true,
// live sibling sources from mixed-source points are reset so they can
// re-extract cleanly without the hidden source's text.
func kbInvalidateTopicsForSourceTx(tx *sql.Tx, sourceIDs []string, hiding bool, now int64) ([]string, error) {
	if len(sourceIDs) == 0 {
		return nil, nil
	}
	srcSet := make(map[string]bool, len(sourceIDs))
	for _, id := range sourceIDs {
		if id != "" {
			srcSet[id] = true
		}
	}
	if len(srcSet) == 0 {
		return nil, nil
	}

	affected := map[string]bool{}
	reextractSiblings := map[string]bool{}

	// 1. Points referencing any of sourceIDs (and detect mixed-source siblings).
	ptRows, err := tx.Query(`SELECT topic_id, sources_json FROM kb_topic_points`)
	if err != nil {
		return nil, err
	}
	for ptRows.Next() {
		var tid, sourcesJSON string
		if err := ptRows.Scan(&tid, &sourcesJSON); err != nil {
			ptRows.Close()
			return nil, err
		}
		var refs []kbMapSourceRef
		if err := json.Unmarshal([]byte(sourcesJSON), &refs); err != nil {
			continue
		}
		touches := false
		for _, r := range refs {
			if srcSet[r.ID] {
				touches = true
				break
			}
		}
		if !touches {
			continue
		}
		affected[tid] = true
		if hiding && len(refs) > 1 {
			for _, r := range refs {
				if r.ID != "" && !srcSet[r.ID] {
					reextractSiblings[r.ID] = true
				}
			}
		}
	}
	ptRows.Close()
	if err := ptRows.Err(); err != nil {
		return nil, err
	}

	// 2. Pending candidates, links, and legacy kb_generated rows.
	for srcID := range srcSet {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`SELECT DISTINCT topic_id FROM kb_topic_pending WHERE source_id=?`, []any{srcID}},
			{`SELECT DISTINCT node_id FROM kb_generated WHERE source_id=?`, []any{srcID}},
			{`SELECT DISTINCT CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
				FROM kb_links l
				JOIN kb_objects t ON t.object_id = CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
				WHERE t.kind=? AND (l.from_id=? OR l.to_id=?)`,
				[]any{srcID, srcID, kbKindTopic, srcID, srcID}},
		} {
			ids, err := kbStringColumn(tx.Query(q.sql, q.args...))
			if err != nil {
				return nil, err
			}
			for _, tid := range ids {
				affected[tid] = true
			}
		}
	}

	if len(affected) == 0 {
		return nil, nil
	}

	out := make([]string, 0, len(affected))
	for tid := range affected {
		var kind string
		if err := tx.QueryRow(`SELECT kind FROM kb_objects WHERE object_id=?`, tid).Scan(&kind); errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return nil, err
		}
		if kind != kbKindTopic {
			continue
		}
		if _, err := tx.Exec(`UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`,
			kbSummaryInvalidated, now, tid); err != nil {
			return nil, err
		}
		meta, err := loadKBEntityMeta(tx, tid)
		if err != nil {
			return nil, err
		}
		meta.Dirty = true
		if !meta.isLocked("note") {
			meta.Note = ""
		}
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, err
		}
		if err := kbDeleteTopicSearchDocsTx(tx, tid); err != nil {
			return nil, err
		}
		out = append(out, tid)
	}
	if hiding {
		for sibID := range reextractSiblings {
			if err := kbResetSourceTopicDistillTx(tx, sibID, now); err != nil {
				return nil, err
			}
		}
	}
	if len(out) > 0 {
		if _, err := bumpSearchDeleteGenTx(tx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// kbInvalidateTopicPairTx invalidates the topic side of a link state change
// (excludeLink / reallowLink) when either endpoint is a topic.
func kbInvalidateTopicPairTx(tx *sql.Tx, idA, idB string, hiding bool, now int64) error {
	var kindA, kindB string
	_ = tx.QueryRow(`SELECT kind FROM kb_objects WHERE object_id=?`, idA).Scan(&kindA)
	_ = tx.QueryRow(`SELECT kind FROM kb_objects WHERE object_id=?`, idB).Scan(&kindB)
	var topicID, sourceID string
	switch {
	case kindA == kbKindTopic && kindB != kbKindTopic:
		topicID, sourceID = idA, idB
	case kindB == kbKindTopic && kindA != kbKindTopic:
		topicID, sourceID = idB, idA
	default:
		return nil
	}
	if _, err := tx.Exec(`UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`,
		kbSummaryInvalidated, now, topicID); err != nil {
		return err
	}
	meta, err := loadKBEntityMeta(tx, topicID)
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
	if err := kbDeleteTopicSearchDocsTx(tx, topicID); err != nil {
		return err
	}
	if hiding && sourceID != "" {
		pts, err := loadKBTopicPoints(tx, topicID)
		if err != nil {
			return err
		}
		for _, p := range pts {
			if len(p.Sources) <= 1 {
				continue
			}
			hasHidden := false
			for _, s := range p.Sources {
				if s.ID == sourceID {
					hasHidden = true
					break
				}
			}
			if !hasHidden {
				continue
			}
			for _, s := range p.Sources {
				if s.ID != "" && s.ID != sourceID {
					if err := kbResetSourceTopicDistillTx(tx, s.ID, now); err != nil {
						return err
					}
				}
			}
		}
	}
	_, err = bumpSearchDeleteGenTx(tx)
	return err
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
	visiblePts, _, live, excluded, err := kbPartitionTopicPointsByVisibility(tx, topic.ID, allPoints, now)
	if err != nil {
		return "", false, err
	}
	stale, err := kbTopicDerivedStaleWith(tx, topic, meta, allPoints, visiblePts)
	if err != nil {
		return "", false, err
	}
	if len(allPoints) == 0 {
		var legacyCnt int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM kb_generated WHERE node_id=?`, topic.ID).Scan(&legacyCnt); err != nil {
			return "", false, err
		}
		if legacyCnt > 0 {
			if err := kbDeleteTopicSearchDocsTx(tx, topic.ID); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
	}
	if !meta.isLocked("note") && stale {
		meta.Note = ""
	}
	visPend := kbFilterVisibleTopicPending(allPending, live, excluded, 0)
	meta.Dirty = len(visPend) > 0
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return "", false, err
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
	rows, err := in.engine.db.Query(`SELECT `+kbObjectColumns+` FROM kb_objects
		WHERE kind=? AND status IN (?,?) AND sensitive=0
			AND (output_hash=? OR EXISTS (SELECT 1 FROM kb_topic_points p WHERE p.topic_id=kb_objects.object_id))`,
		kbKindTopic, kbObjectActive, kbObjectFading, kbSummaryInvalidated)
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
		stale, visiblePts, _, meta, err := kbTopicDerivedStale(in.engine.db, topic, now)
		if err != nil {
			return err
		}
		needRebuild := stale
		if !needRebuild {
			sumPath := kbTopicSummaryPath(topic.ID)
			b, rErr := in.engine.store.readText(sumPath)
			if errors.Is(rErr, os.ErrNotExist) || (rErr == nil && topic.OutputHash != "" && kbHash(string(b)) != topic.OutputHash) {
				needRebuild = true
			} else if rErr != nil {
				return rErr
			}
		}
		if !needRebuild && (len(visiblePts) > 0 || strings.TrimSpace(meta.Note) != "") {
			var docBody string
			dErr := in.engine.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`,
				"kb:"+kbKindTopic+":"+topic.ID).Scan(&docBody)
			if errors.Is(dErr, sql.ErrNoRows) || (dErr == nil && topic.OutputHash != "" && kbHash(docBody) != topic.OutputHash) {
				needRebuild = true
			} else if dErr != nil {
				return dErr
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
	return nil
}
