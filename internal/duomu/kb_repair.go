package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

const kbRepairAuditV1Key = "kb_repair_audit_v1"

// repairAuditV1Once runs a one-time deterministic repair on existing KB
// archives during bringUp (no model or network calls):
//   - soft-deletes (moves to trash) non-human/bot accounts previously stored
//     as people, skipping pinned/noted/user-linked entries,
//   - rebuilds materialized chat archives so every line carries its timestamp,
//   - rewrites person summaries to canonical people/<id>/summary.md without
//     internal paths and removes legacy people/<id>.md copies,
//   - rewrites Feishu doc item summaries without internal paths.
//
// Any step failure returns an error without setting the completion key so the
// repair retries cleanly on the next startup.
func (e *kbEngine) repairAuditV1Once() error {
	if e == nil || e.db == nil || e.ingest == nil {
		return nil
	}
	done, err := kbKVString(e.db, kbRepairAuditV1Key)
	if err != nil || done != "" {
		return err
	}
	if _, err := e.ingest.purgeNonHumanPeople(); err != nil {
		return fmt.Errorf("repair purge bots: %w", err)
	}
	if err := e.ingest.reconcileMaterializedFiles(); err != nil {
		return fmt.Errorf("repair materialize timestamps: %w", err)
	}
	if err := e.ingest.rewriteAllPersonSummaries(); err != nil {
		return fmt.Errorf("repair person summaries: %w", err)
	}
	if err := e.ingest.rewriteAllItemSummaries(); err != nil {
		return fmt.Errorf("repair item summaries: %w", err)
	}
	return kbPutKV(e.db, kbRepairAuditV1Key, e.clock().Unix())
}

func (in *kbIngest) rewriteAllPersonSummaries() error {
	rows, err := in.engine.db.Query(`SELECT object_id, path, status FROM kb_objects WHERE kind=?`, kbKindPerson)
	if err != nil {
		return err
	}
	type personRow struct{ id, path, status string }
	var people []personRow
	for rows.Next() {
		var r personRow
		if err := rows.Scan(&r.id, &r.path, &r.status); err != nil {
			rows.Close()
			return err
		}
		people = append(people, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range people {
		canonical := summaryPathFor(&kbObject{ID: p.id, Kind: kbKindPerson, Path: p.path})
		if p.status == kbObjectActive || p.status == kbObjectFading {
			if err := in.writePersonSummary(p.id); err != nil {
				return fmt.Errorf("write person summary %s: %w", p.id, err)
			}
		}
		if p.path != "" && p.path != canonical && strings.HasSuffix(p.path, ".md") {
			if err := in.engine.store.remove(p.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove legacy person summary %s: %w", p.path, err)
			}
		}
	}
	// Clean any orphaned legacy flat people/auto-person-*.md files left behind
	// by earlier releases or hard-deleted records.
	if entries, err := os.ReadDir(in.engine.store.path("people")); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if strings.HasPrefix(name, "auto-person-") && strings.HasSuffix(name, ".md") {
				if err := in.engine.store.remove("people/" + name); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("remove orphaned person summary %s: %w", name, err)
				}
			}
		}
	}
	return nil
}

func (in *kbIngest) rewriteAllItemSummaries() error {
	rows, err := in.engine.db.Query(`SELECT i.object_id FROM kb_items i
		JOIN kb_objects o ON o.object_id=i.object_id
		WHERE o.status IN ('active','fading')`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := in.writeItemSummary(id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("write item summary %s: %w", id, err)
		}
	}
	return nil
}
