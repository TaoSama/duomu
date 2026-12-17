package duomu

import (
	"database/sql"
	"errors"
)

// Partial summaries persist across worker restarts and newer source hashes.
// Project refresh consumes them directly, so wait while any eligible linked
// archive is still catching up. A current skip lifts the wait without
// dropping the backlog marker, so changing the rules can rearm it.
var errKBProjectCompressPending = errors.New("linked archive is still compressing")

const kbProjectPartialSummary = `SELECT 1 FROM kb_links l
	JOIN kb_objects c ON c.object_id=l.to_id
	JOIN kb_entity_meta m ON m.object_id=c.object_id
	WHERE m.compress_partial=1 AND l.relation='derived_from' AND l.state='active'
		AND c.kind IN ('chat','doc') AND c.status IN ('active','fading') AND c.sensitive=0
		AND (c.expire_at=0 OR c.expire_at>unixepoch())
		AND COALESCE((SELECT j.status FROM kb_jobs j
			WHERE j.object_id=c.object_id AND j.input_hash=c.input_hash AND j.lane='compress'
			ORDER BY j.rowid DESC LIMIT 1),'')<>'skipped'`

// repairKBCompressBacklogTx reopens current legacy completions that still
// have archived input after their watermark. Use the owned receipt check
// before changing a job because a source/ref may also belong to split archives.
func repairKBCompressBacklogTx(tx *sql.Tx) error {
	var hasColumn bool
	if err := tx.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM pragma_table_info('kb_entity_meta') WHERE name='compress_partial')`).Scan(&hasColumn); err != nil {
		return err
	}
	if !hasColumn {
		if _, err := tx.Exec(`ALTER TABLE kb_entity_meta ADD COLUMN compress_partial INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	rows, err := tx.Query(`SELECT j.job_id, o.object_id, j.input_hash, m.covered_ts, m.covered_event_id
		FROM kb_objects o
		JOIN kb_entity_meta m ON m.object_id=o.object_id
		JOIN kb_jobs j ON j.rowid=(
			SELECT latest.rowid FROM kb_jobs latest
			WHERE latest.object_id=o.object_id AND latest.input_hash=o.input_hash AND latest.lane='compress'
			ORDER BY latest.rowid DESC LIMIT 1)
		WHERE o.kind IN ('chat','doc') AND o.status IN ('active','fading') AND o.sensitive=0
			AND (o.expire_at=0 OR o.expire_at>unixepoch())
			AND m.covered_event_id<>'' AND j.status='done'
			AND EXISTS (SELECT 1 FROM kb_receipts r
				JOIN kb_outbox p ON p.source=r.source AND p.ref=r.ref
				WHERE r.object_id=o.object_id AND p.` + storedOutboxClause + `
					AND (p.created_at,p.event_id)>(m.covered_ts,m.covered_event_id))`)
	if err != nil {
		return err
	}
	type candidate struct {
		jobID, objectID, inputHash string
		ts                         int64
		eventID                    string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.jobID, &c.objectID, &c.inputHash, &c.ts, &c.eventID); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range candidates {
		messages, err := storedKBOutboxRowsForObject(tx, c.objectID)
		if err != nil {
			return err
		}
		if len(messages) == 0 {
			continue
		}
		last := messages[len(messages)-1]
		if last.CreatedAt < c.ts || (last.CreatedAt == c.ts && last.EventID <= c.eventID) {
			continue
		}
		if _, err := tx.Exec(`UPDATE kb_jobs SET status='pending', attempt=0, next_run_at=0, lease_until=0, last_error=''
			WHERE job_id=? AND NOT EXISTS (SELECT 1 FROM kb_jobs live WHERE live.object_id=? AND live.input_hash=?
				AND live.lane='compress' AND live.status IN ('pending','running'))`, c.jobID, c.objectID, c.inputHash); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE kb_entity_meta SET compress_partial=1 WHERE object_id=?`, c.objectID); err != nil {
			return err
		}
		// The scheduler will rebuild raw downstream jobs from the final summary.
		// Keep already materialized timeline entries and topic points.
		if _, err := tx.Exec(`DELETE FROM kb_jobs WHERE object_id=? AND input_hash=? AND lane IN ('topic','project')`,
			c.objectID, c.inputHash); err != nil {
			return err
		}
	}
	return nil
}
