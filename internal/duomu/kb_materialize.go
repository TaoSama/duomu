package duomu

import (
	"database/sql"
	"errors"
	"strings"
)

// Materialization is the derived, rebuildable file tree under the KB root.
// Every render reads only stored outbox generations that still belong to a
// live object, so blocked, failed, expired or merged-away lines can never be
// rebuilt onto disk.

// renderObjectFileForObject renders the authoritative materialized content
// for one object from every stored outbox generation its receipts cover — a
// merge can fold several source/ref pairs into one object — and reports the
// object's current materialization path. A vanished object owns no file, so
// the empty path tells callers there is nothing to write.
func (in *kbIngest) renderObjectFileForObject(objectID string) (path, content string, err error) {
	if err = in.engine.db.QueryRow(`SELECT path FROM kb_objects WHERE object_id=?`, objectID).Scan(&path); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
		return "", "", err
	}
	rows, err := storedKBOutboxRowsForObject(in.engine.db, objectID)
	if err != nil {
		return "", "", err
	}
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(kbLineWithFallback(r.Event, r.CreatedAt))
	}
	return path, b.String(), nil
}

// rebuildObjectFileForObject materializes one object's authoritative file
// from its stored outbox generations only.
func (in *kbIngest) rebuildObjectFileForObject(objectID string) error {
	rel, content, err := in.renderObjectFileForObject(objectID)
	if err != nil || rel == "" {
		return err
	}
	return in.engine.store.writeText(rel, content)
}

// ensureObjectFileCurrent repairs one object's materialized file by content
// generation, not by existence alone: a missing file, a truncated older
// generation or any drift from the stored payload set triggers an idempotent
// rebuild. Equality means no write, so healthy files keep their mtime.
func (in *kbIngest) ensureObjectFileCurrent(objectID string) error {
	rel, want, err := in.renderObjectFileForObject(objectID)
	if err != nil || rel == "" {
		return err
	}
	if in.engine.store.exists(rel) {
		got, err := in.engine.store.readText(rel)
		if err != nil {
			return err
		}
		if string(got) == want {
			return nil
		}
	}
	return in.engine.store.writeText(rel, want)
}

// rollbackOutboxToPending reverses the committed ingest bookkeeping after a
// post-commit file materialization fault: the outbox row returns to pending
// and its idempotency receipt is removed, so the backoff retry reprocesses
// the event from the full insert path instead of short-circuiting on a
// receipt whose payload is not yet part of the stored generation.
func (in *kbIngest) rollbackOutboxToPending(ev kbEvent, lineHash string) error {
	tx, err := in.engine.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE kb_outbox SET status=? WHERE event_id=? AND status=?`,
		kbOutboxPending, ev.Source+":"+ev.Ref+":"+ev.MsgID, kbOutboxStored); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_receipts WHERE source=? AND ref=? AND line_hash=?`,
		ev.Source, ev.Ref, lineHash); err != nil {
		return err
	}
	return tx.Commit()
}

// reconcileMaterializedFiles is the nightly safety net for the file tree.
// Only receipts whose owning object still exists and whose stored path still
// equals that object's current path are authoritative: receipts left behind
// by a merge or retention purge reference older generations whose files must
// never be rebuilt. Every surviving target is verified by content generation
// rather than mere existence.
func (in *kbIngest) reconcileMaterializedFiles() error {
	rows, err := in.engine.db.Query(`SELECT DISTINCT r.object_id
		FROM kb_receipts r
		JOIN kb_objects o ON o.object_id = r.object_id AND o.path = r.path`)
	if err != nil {
		return err
	}
	var objectIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		objectIDs = append(objectIDs, id)
	}
	rows.Close()
	for _, id := range objectIDs {
		if err := in.ensureObjectFileCurrent(id); err != nil {
			return err
		}
	}
	return in.reconcileDerivedTopics()
}
