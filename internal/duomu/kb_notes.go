package duomu

import (
	"database/sql"
	"errors"
	"os"
	"strconv"
)

func kbNotePath(id string) string {
	return "projects/" + kbSafeID(id) + "/notes.md"
}

func (s *kbStore) readNote(id string) (string, error) {
	data, err := s.readText(kbNotePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// Claim the node before writing its file, so concurrent contribution cleanup
// cannot remove the node after the note was written. A note also makes a topic
// human-owned, which reveals its title: only a visible object may be claimed.
func (e *kbEngine) appendNote(id, line string) error {
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	obj, err := kbVisibleObject(tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO kb_note_owners(object_id) VALUES(?) ON CONFLICT DO NOTHING`, obj.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := e.store.appendText(kbNotePath(obj.ID), line); err != nil {
		return err
	}
	e.publishArchiveChange()
	return nil
}

// Used by both contribution cleanup and its stale-prune backup manifest.
const kbAutoPruneGuards = `
    AND kind<>'person'
    AND NOT EXISTS (SELECT 1 FROM kb_note_owners WHERE object_id=kb_objects.object_id)
    AND NOT EXISTS (SELECT 1 FROM kb_merges WHERE (primary_id=kb_objects.object_id OR merged_id=kb_objects.object_id) AND split=0)
    AND NOT EXISTS (SELECT 1 FROM kb_objects child WHERE child.parent_id=kb_objects.object_id)
    AND NOT EXISTS (SELECT 1 FROM kb_topic_points WHERE topic_id=kb_objects.object_id)
    AND NOT EXISTS (SELECT 1 FROM kb_topic_pending WHERE topic_id=kb_objects.object_id OR source_id=kb_objects.object_id)
    AND NOT EXISTS (SELECT 1 FROM kb_project_log WHERE project_id=kb_objects.object_id)
    AND NOT EXISTS (SELECT 1 FROM kb_items WHERE object_id=kb_objects.object_id)
    AND NOT EXISTS (SELECT 1 FROM kb_links WHERE (from_id=kb_objects.object_id OR to_id=kb_objects.object_id)
      AND (holder='user' OR relation IN ('participates','member','item')))`

func migrateKBNoteRetention(db *sql.DB, store *kbStore) error {
	version, err := kbKVString(db, kbSchemaKey)
	if err != nil {
		return err
	}
	if version == strconv.Itoa(kbSchemaVersion) {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT DISTINCT node_id FROM kb_generated
		UNION SELECT object_id FROM kb_objects WHERE kind IN ('project','topic','person')`)
	if err != nil {
		return err
	}
	var owners []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if _, err := os.Stat(store.path(kbNotePath(id))); err == nil {
			owners = append(owners, id)
		} else if !errors.Is(err, os.ErrNotExist) {
			rows.Close()
			return err
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range owners {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_note_owners(object_id) VALUES(?)`, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DROP TRIGGER IF EXISTS kb_delete_contribution;
CREATE TRIGGER kb_delete_contribution AFTER DELETE ON kb_generated BEGIN
  DELETE FROM search_fts WHERE rowid IN (
    SELECT id FROM search_docs WHERE doc_id='kb:generated:' || OLD.source_id || ':' || OLD.node_id
  );
  DELETE FROM search_docs WHERE doc_id='kb:generated:' || OLD.source_id || ':' || OLD.node_id;
  DELETE FROM kb_objects WHERE object_id=OLD.node_id AND private=1 AND pinned=0
    AND parent_id='' AND deleted_at=0
    AND NOT EXISTS (SELECT 1 FROM kb_generated WHERE node_id=OLD.node_id)` + kbAutoPruneGuards + `;
END;`); err != nil {
		return err
	}
	// Old skips did not record which rules excluded them. Reconsider them
	// once on upgrade with the same eligibility check as any queued job.
	if version != "9" {
		if _, err := tx.Exec(`DELETE FROM kb_jobs WHERE status=?`, kbJobSkipped); err != nil {
			return err
		}
	}
	if err := migrateKBLinkExclusions(tx); err != nil {
		return err
	}
	if err := repairKBCompressBacklogTx(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbSchemaKey, strconv.Itoa(kbSchemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}
