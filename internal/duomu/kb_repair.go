package duomu

import (
	"log"
)

const kbRepairAuditV1Key = "kb_repair_audit_v1"

// repairAuditV1Once runs a one-time deterministic repair on existing KB
// archives during bringUp (no model calls):
//   - purges non-human/bot accounts previously stored as people,
//   - rebuilds materialized chat archives so every line carries its timestamp,
//   - rewrites person summaries to canonical people/<id>/summary.md without
//     internal paths and removes legacy people/<id>.md copies,
//   - rewrites Feishu doc item summaries without internal paths.
func (e *kbEngine) repairAuditV1Once() error {
	if e == nil || e.db == nil || e.ingest == nil {
		return nil
	}
	done, err := kbKVString(e.db, kbRepairAuditV1Key)
	if err != nil || done != "" {
		return err
	}
	if _, err := e.ingest.purgeNonHumanPeople(); err != nil {
		log.Printf("knowledge-base: repair purge bots: %v", err)
	}
	if err := e.ingest.reconcileMaterializedFiles(); err != nil {
		log.Printf("knowledge-base: repair materialize timestamps: %v", err)
	}
	if err := e.ingest.rewriteAllPersonSummaries(); err != nil {
		log.Printf("knowledge-base: repair person summaries: %v", err)
	}
	if err := e.ingest.rewriteAllItemSummaries(); err != nil {
		log.Printf("knowledge-base: repair item summaries: %v", err)
	}
	return kbPutKV(e.db, kbRepairAuditV1Key, e.clock().Unix())
}

func (in *kbIngest) rewriteAllPersonSummaries() error {
	rows, err := in.engine.db.Query(`SELECT object_id, path FROM kb_objects WHERE kind=? AND status IN ('active','fading')`, kbKindPerson)
	if err != nil {
		return err
	}
	type personRow struct{ id, path string }
	var people []personRow
	for rows.Next() {
		var r personRow
		if err := rows.Scan(&r.id, &r.path); err != nil {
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
		if err := in.writePersonSummary(p.id); err != nil {
			continue
		}
		canonical := summaryPathFor(&kbObject{ID: p.id, Kind: kbKindPerson, Path: p.path})
		if p.path != "" && p.path != canonical {
			_ = in.engine.store.remove(p.path)
		}
	}
	return nil
}

func (in *kbIngest) rewriteAllItemSummaries() error {
	rows, err := in.engine.db.Query(`SELECT object_id FROM kb_items`)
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
		_ = in.writeItemSummary(id)
	}
	return nil
}
