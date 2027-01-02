package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"
)

const (
	kbTopicRepairBaseline = "kb_topic_repair_baseline"
	kbTopicRepairsPerTick = 2
	kbTopicRepairsPerDay  = 20
	kbTopicRepairPrefix   = "repair:"
)

// Automatic expiry runs before normal reconciliation. An already expired
// source on first upgrade must not bypass the historical backfill opt-in.
func kbShouldRepairForgottenPoint(tx *sql.Tx, topicID string, refs []kbMapSourceRef, removed map[string]bool, sibling string) (bool, error) {
	var excluded bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM kb_links WHERE state='excluded' AND "+kbLinkPair+")", topicID, sibling, sibling, topicID).Scan(&excluded); err != nil || excluded {
		return false, err
	}
	for _, s := range refs {
		if !removed[s.ID] {
			continue
		}
		var old bool
		err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM kv,json_each(kv.v) WHERE kv.k=? AND json_each.key=?)", kbTopicRepairBaseline, kbHash(topicID, s.ID)).Scan(&old)
		if err != nil {
			return false, err
		}
		if !old {
			return true, nil
		}
	}
	return false, nil
}

// A separate, stable job identity leaves all historic terminal jobs intact.
// The existing partial unique index prevents a duplicate live extraction.
func kbResetSourceTopicDistillTx(tx *sql.Tx, srcID string, now int64) error {
	var hash string
	err := tx.QueryRow(`SELECT CASE WHEN kind='project' THEN 'log:'||(SELECT count(*) FROM kb_project_log WHERE project_id=o.object_id)
  ELSE input_hash END FROM kb_objects o WHERE object_id=? AND status IN ('active','fading')
  AND sensitive=0 AND (expire_at=0 OR expire_at>?) AND (
   (kind IN ('chat','doc') AND input_hash<>'' AND EXISTS(SELECT 1 FROM kb_receipts WHERE object_id=o.object_id)
    AND (EXISTS(SELECT 1 FROM kb_jobs WHERE object_id=o.object_id AND lane='topic'
        AND input_hash=o.input_hash AND status IN ('done','failed'))
      OR (o.output_hash<>'' AND o.output_hash<>? AND EXISTS(SELECT 1 FROM kb_jobs WHERE object_id=o.object_id AND lane='compress'
        AND input_hash=o.input_hash AND status='done')
        AND EXISTS(SELECT 1 FROM kb_entity_meta m WHERE m.object_id=o.object_id
        AND m.distill_mark=o.output_hash))))
   OR (kind='project' AND EXISTS(SELECT 1 FROM kb_project_log WHERE project_id=o.object_id))
  )`, srcID, now, kbSummaryInvalidated).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	id := kbTopicRepairPrefix + kbHash(srcID, hash)
	_, err = tx.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
  VALUES(?,?,?,?,'pending',?,?,?) ON CONFLICT DO NOTHING`, id, kbLaneTopic, srcID, kbTopicRepairPrefix+srcID+":"+hash, hash, now, now)
	return err
}

// Snapshot the already hidden edges once, before maintenance can purge them.
// Only opaque hashes are kept. An empty snapshot still records first startup.
func (in *kbIngest) initTopicRepairBaseline() error {
	raw, err := kbKVString(in.engine.db, kbTopicRepairBaseline)
	if err != nil || (raw != "" && !in.engine.currentSettings().BackfillHiddenTopics) {
		return err
	}
	return in.reconcileTopicRepairs(in.engine.clock().Unix())
}

func (in *kbIngest) reconcileTopicRepairs(now int64) error {
	backfill := in.engine.currentSettings().BackfillHiddenTopics
	tx, err := in.engine.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := kbTrackTopicRepairsTx(tx, nil, now, backfill); err != nil {
		return err
	}
	return tx.Commit()
}

// The baseline records hidden edges, not jobs. True means present on upgrade
// and awaiting opt-in. Restoring an edge removes it from the baseline.
// Without topicIDs every topic is checked.
func kbTrackTopicRepairsTx(tx *sql.Tx, topicIDs []string, now int64, backfill bool) error {
	var raw string
	err := tx.QueryRow("SELECT v FROM kv WHERE k=?", kbTopicRepairBaseline).Scan(&raw)
	first := errors.Is(err, sql.ErrNoRows)
	if err != nil && !first {
		return err
	}
	old := map[string]bool{}
	if !first {
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			return err
		}
	}
	next := map[string]bool{}
	if topicIDs != nil {
		maps.Copy(next, old)
	}
	q := `SELECT DISTINCT p.topic_id FROM kb_topic_points p JOIN kb_objects o ON o.object_id=p.topic_id
  WHERE json_array_length(p.sources_json)>1 AND o.status IN ('active','fading') AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>?)`
	args := []any{now}
	if topicIDs != nil {
		data, err := json.Marshal(topicIDs)
		if err != nil {
			return err
		}
		q += " AND p.topic_id IN (SELECT value FROM json_each(?))"
		args = append(args, string(data))
	}
	ids, err := kbStringColumn(kbQuery(tx, q, args...))
	if err != nil {
		return err
	}
	repairs := map[string]bool{}
	for _, tid := range ids {
		pts, err := loadKBTopicPoints(tx, tid)
		if err != nil {
			return err
		}
		access, err := kbTopicSourceAccess(tx, tid, now)
		if err != nil {
			return err
		}
		usable := access.refs(tid)
		for _, p := range pts {
			if len(p.Sources) < 2 {
				continue
			}
			needs := false
			for _, r := range p.Sources {
				k := kbHash(tid, r.ID)
				if usable(r) {
					delete(next, k)
					continue
				}
				held, seen := old[k]
				if first && !backfill {
					next[k] = true
					continue
				}
				next[k] = held && !backfill
				if !seen || held && backfill {
					needs = true
				}
			}
			if !needs {
				continue
			}
			for _, r := range p.Sources {
				if usable(r) && !r.hasEvidence() {
					repairs[r.ID] = true
				}
			}
		}
	}
	for id := range repairs {
		if err := kbResetSourceTopicDistillTx(tx, id, now); err != nil {
			return err
		}
	}
	if first || !maps.Equal(old, next) {
		return kbPutKV(tx, kbTopicRepairBaseline, next)
	}
	return nil
}

// Reserve an attempt immediately before generation, including retry attempts.
// The UPSERT is atomic across concurrent schedulers and survives restarts.
func (in *kbIngest) reserveTopicRepair() (bool, error) {
	day := in.engine.clock().UTC().Format(time.DateOnly)
	key := "kb_topic_repair_attempts:" + day
	res, err := in.engine.db.Exec(`INSERT INTO kv(k,v) VALUES(?,1)
 ON CONFLICT(k) DO UPDATE SET v=CAST(v AS INTEGER)+1 WHERE CAST(v AS INTEGER)<?`, key, kbTopicRepairsPerDay)
	if err != nil {
		return false, fmt.Errorf("reserve topic repair: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
