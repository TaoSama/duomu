package duomu

import "database/sql"

// kbSchema is created lazily, only when the experiment is switched on, so a
// closed install never grows KB tables. Append-only migrations are tracked in
// kv[kb_schema_version].
const kbSchema = `
CREATE TABLE IF NOT EXISTS kb_objects (
  object_id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  path TEXT NOT NULL UNIQUE,
  title TEXT NOT NULL DEFAULT '',
  parent_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active',
  revision INTEGER NOT NULL DEFAULT 1,
  hash TEXT NOT NULL DEFAULT '',
  pinned INTEGER NOT NULL DEFAULT 0,
  private INTEGER NOT NULL DEFAULT 0,
  sensitive INTEGER NOT NULL DEFAULT 0,
  last_seen_at INTEGER NOT NULL DEFAULT 0,
  last_confirmed_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  deleted_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS kb_objects_kind ON kb_objects(kind, status, updated_at);
CREATE INDEX IF NOT EXISTS kb_objects_parent ON kb_objects(parent_id);

CREATE TABLE IF NOT EXISTS kb_receipts (
  source TEXT NOT NULL,
  ref TEXT NOT NULL,
  object_id TEXT NOT NULL,
  path TEXT NOT NULL,
  line_hash TEXT NOT NULL,
  body_hash TEXT NOT NULL,
  rule_set TEXT NOT NULL DEFAULT '',
  ts INTEGER NOT NULL,
  PRIMARY KEY(source, ref, line_hash)
);
CREATE INDEX IF NOT EXISTS kb_receipts_object ON kb_receipts(object_id, ts);

CREATE TABLE IF NOT EXISTS kb_provenance (
  object_id TEXT NOT NULL,
  source TEXT NOT NULL,
  ref TEXT NOT NULL,
  locator TEXT NOT NULL DEFAULT '',
  first_seen_at INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  PRIMARY KEY(object_id, source, ref, locator)
);

CREATE TABLE IF NOT EXISTS kb_links (
  from_id TEXT NOT NULL,
  to_id TEXT NOT NULL,
  relation TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'active',
  holder TEXT NOT NULL DEFAULT 'pipeline',
  evidence TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(from_id, to_id, relation)
);

CREATE TABLE IF NOT EXISTS kb_merges (
  merge_id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  primary_id TEXT NOT NULL,
  merged_id TEXT NOT NULL DEFAULT '',
  manifest_path TEXT NOT NULL,
  split INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  undone_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS kb_outbox (
  event_id TEXT PRIMARY KEY,
  source TEXT NOT NULL,
  ref TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  attempt INTEGER NOT NULL DEFAULT 0,
  next_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS kb_outbox_status ON kb_outbox(status, next_at);
CREATE INDEX IF NOT EXISTS kb_outbox_source_ref_status ON kb_outbox(source, ref, status);

CREATE TABLE IF NOT EXISTS kb_jobs (
  job_id TEXT PRIMARY KEY,
  lane TEXT NOT NULL,
  object_id TEXT NOT NULL,
  dedupe_key TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  attempt INTEGER NOT NULL DEFAULT 0,
  next_run_at INTEGER NOT NULL DEFAULT 0,
  lease_until INTEGER NOT NULL DEFAULT 0,
  input_hash TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS kb_jobs_live_dedupe
  ON kb_jobs(lane, object_id, input_hash) WHERE status IN ('pending','running');
CREATE INDEX IF NOT EXISTS kb_jobs_due ON kb_jobs(status, next_run_at);

CREATE TABLE IF NOT EXISTS kb_compress_projects (
  object_id TEXT PRIMARY KEY,
  input_hash TEXT NOT NULL,
  projects TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS kb_generated (
  node_id TEXT NOT NULL,
  source_id TEXT NOT NULL,
  input_hash TEXT NOT NULL,
  body TEXT NOT NULL,
  points TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(node_id, source_id)
);
CREATE INDEX IF NOT EXISTS kb_generated_source ON kb_generated(source_id);
CREATE INDEX IF NOT EXISTS kb_generated_doc_key ON kb_generated(source_id || ':' || node_id);
CREATE TRIGGER IF NOT EXISTS kb_delete_generated AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_compress_projects WHERE object_id=OLD.object_id;
  DELETE FROM kb_generated WHERE source_id=OLD.object_id OR node_id=OLD.object_id;
  DELETE FROM kb_links WHERE holder='pipeline' AND relation='derived_from'
    AND (from_id=OLD.object_id OR to_id=OLD.object_id);
END;
CREATE TABLE IF NOT EXISTS kb_note_owners (object_id TEXT PRIMARY KEY);
CREATE TRIGGER IF NOT EXISTS kb_delete_note_owner AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_note_owners WHERE object_id=OLD.object_id;
END;
CREATE TABLE IF NOT EXISTS kb_entity_meta (
  object_id TEXT PRIMARY KEY,
  aliases_json TEXT NOT NULL DEFAULT '[]',
  one_line TEXT NOT NULL DEFAULT '',
  goal TEXT NOT NULL DEFAULT '',
  my_role TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  project_kind TEXT NOT NULL DEFAULT '',
  project_status TEXT NOT NULL DEFAULT '',
  importance TEXT NOT NULL DEFAULT '',
  relevance INTEGER NOT NULL DEFAULT 0,
  tags_json TEXT NOT NULL DEFAULT '[]',
  keywords_json TEXT NOT NULL DEFAULT '[]',
  locked_fields_json TEXT NOT NULL DEFAULT '[]',
  dirty INTEGER NOT NULL DEFAULT 0,
  covered_ts INTEGER NOT NULL DEFAULT 0,
  covered_event_id TEXT NOT NULL DEFAULT '',
  covered_offset INTEGER NOT NULL DEFAULT 0,
  compressed_at INTEGER NOT NULL DEFAULT 0,
  compress_partial INTEGER NOT NULL DEFAULT 0,
  compress_mode TEXT NOT NULL DEFAULT '',
  next_point_seq INTEGER NOT NULL DEFAULT 1,
  distill_mark TEXT NOT NULL DEFAULT '',
  distill_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TRIGGER IF NOT EXISTS kb_delete_entity_meta AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_entity_meta WHERE object_id=OLD.object_id;
END;
CREATE TABLE IF NOT EXISTS kb_project_log (
  log_id INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id TEXT NOT NULL,
  source_id TEXT NOT NULL DEFAULT '',
  source_name TEXT NOT NULL DEFAULT '',
  input_hash TEXT NOT NULL DEFAULT '',
  entry_text TEXT NOT NULL,
  distilled INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS kb_project_log_project ON kb_project_log(project_id, created_at, log_id);
CREATE INDEX IF NOT EXISTS kb_project_log_source ON kb_project_log(source_id);
CREATE TRIGGER IF NOT EXISTS kb_delete_project_log AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_project_log WHERE project_id=OLD.object_id;
END;
CREATE TABLE IF NOT EXISTS kb_topic_points (
  topic_id TEXT NOT NULL,
  point_id TEXT NOT NULL,
  path_json TEXT NOT NULL DEFAULT '[]',
  kind TEXT NOT NULL,
  text TEXT NOT NULL,
  why TEXT NOT NULL DEFAULT '',
  when_day TEXT NOT NULL DEFAULT '',
  sources_json TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(topic_id, point_id)
);
CREATE INDEX IF NOT EXISTS kb_topic_points_topic ON kb_topic_points(topic_id, updated_at);
CREATE TRIGGER IF NOT EXISTS kb_delete_topic_points AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_topic_points WHERE topic_id=OLD.object_id;
END;
CREATE TABLE IF NOT EXISTS kb_topic_pending (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  topic_id TEXT NOT NULL,
  path_json TEXT NOT NULL DEFAULT '[]',
  kind TEXT NOT NULL,
  text TEXT NOT NULL,
  why TEXT NOT NULL DEFAULT '',
  when_day TEXT NOT NULL DEFAULT '',
  source_kind TEXT NOT NULL DEFAULT '',
  source_id TEXT NOT NULL DEFAULT '',
  source_day TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS kb_topic_pending_topic ON kb_topic_pending(topic_id, id);
CREATE INDEX IF NOT EXISTS kb_topic_pending_source ON kb_topic_pending(source_id);
CREATE TRIGGER IF NOT EXISTS kb_delete_topic_pending AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_topic_pending WHERE topic_id=OLD.object_id OR source_id=OLD.object_id;
END;
CREATE TABLE IF NOT EXISTS kb_point_rejections (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  batch_hash TEXT NOT NULL,
  object_id TEXT NOT NULL,
  lane TEXT NOT NULL,
  accepted_count INTEGER NOT NULL DEFAULT 0,
  rejected_count INTEGER NOT NULL DEFAULT 0,
  reasons_json TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS kb_point_rejections_object ON kb_point_rejections(object_id, created_at);
CREATE TRIGGER IF NOT EXISTS kb_delete_point_rejections AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_point_rejections WHERE object_id=OLD.object_id;
END;
CREATE TABLE IF NOT EXISTS kb_dedupe_verdicts (
  pair_key TEXT PRIMARY KEY,
  same INTEGER NOT NULL DEFAULT 0,
  split INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT '',
  judged_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS kb_items (
  object_id TEXT PRIMARY KEY,
  item_kind TEXT NOT NULL,
  canonical_url TEXT NOT NULL UNIQUE,
  source TEXT NOT NULL,
  source_chat_id TEXT NOT NULL DEFAULT '',
  where_name TEXT NOT NULL DEFAULT '',
  item_at INTEGER NOT NULL DEFAULT 0,
  tagged_at INTEGER NOT NULL DEFAULT 0,
  tag_attempts INTEGER NOT NULL DEFAULT 0,
  next_tag_at INTEGER NOT NULL DEFAULT 0,
  content_hash TEXT NOT NULL DEFAULT ''
);
-- What the model said about an entry colleagues may ask for; reason '' allows it.
CREATE TABLE IF NOT EXISTS kb_group_marks (
  ref TEXT PRIMARY KEY,
  digest TEXT NOT NULL,
  reason TEXT NOT NULL,
  marked_at INTEGER NOT NULL
);
-- The same about a part of a document or file a colleague's assistant read.
CREATE TABLE IF NOT EXISTS kb_group_read_marks (
  digest TEXT PRIMARY KEY,
  reason TEXT NOT NULL,
  marked_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS kb_items_untagged ON kb_items(tagged_at, next_tag_at);
CREATE TRIGGER IF NOT EXISTS kb_delete_items AFTER DELETE ON kb_objects BEGIN
  DELETE FROM kb_items WHERE object_id=OLD.object_id;
  DELETE FROM kb_links WHERE holder='pipeline' AND relation IN ('participates','member','item')
    AND (from_id=OLD.object_id OR to_id=OLD.object_id);
END;
`

const kbSchemaVersion = 10

const kbDropResponseDiagnosticTriggers = `
DROP TRIGGER IF EXISTS kb_delete_response_diagnostics;
DROP TRIGGER IF EXISTS kb_invalidate_response_diagnostics;`

// Schema and existing on-disk notes are reconciled before the worker starts.
func ensureKBSchema(db *sql.DB, store *kbStore) error {
	if _, err := db.Exec(kbSchema); err != nil {
		return err
	}
	if err := migrateKBObjectsColumns(db); err != nil {
		return err
	}
	if err := migrateKBMergesMergedID(db); err != nil {
		return err
	}
	if err := ensureKBPastMerges(db, store); err != nil {
		return err
	}
	if err := migrateKBGeneratedPoints(db); err != nil {
		return err
	}
	if err := migrateKBJobsDedupe(db); err != nil {
		return err
	}
	if err := migrateKBEntityMetaCoveredOffset(db); err != nil {
		return err
	}
	if err := migrateKBEntityMetaCompressMode(db); err != nil {
		return err
	}
	if err := migrateKBProjectLogDistilled(db); err != nil {
		return err
	}
	// A failed response can quote archived text. Discard its private suffix when
	// the archive is deleted or its generation input is invalidated.
	if _, err := db.Exec(`
CREATE INDEX IF NOT EXISTS kb_jobs_generation ON kb_jobs(object_id, input_hash, lane);
CREATE TRIGGER IF NOT EXISTS kb_delete_response_diagnostics AFTER DELETE ON kb_objects BEGIN
  UPDATE kb_jobs SET last_error=substr(last_error,1,instr(last_error,':{')-1)
    WHERE object_id=OLD.object_id AND last_error GLOB 'kb1:*' AND instr(last_error,':{')>0;
END;
CREATE TRIGGER IF NOT EXISTS kb_invalidate_response_diagnostics
AFTER UPDATE OF input_hash, status, sensitive ON kb_objects
WHEN NEW.input_hash<>OLD.input_hash OR NEW.status='trashed' OR NEW.sensitive<>0 BEGIN
  UPDATE kb_jobs SET last_error=substr(last_error,1,instr(last_error,':{')-1)
    WHERE object_id=OLD.object_id AND last_error GLOB 'kb1:*' AND instr(last_error,':{')>0;
END;`); err != nil {
		return err
	}
	return migrateKBNoteRetention(db, store)
}

// migrateKBObjectsColumns adds the generation-hash and retention columns
// introduced after the first shipped schema. Each ALTER is guarded by a
// PRAGMA check so the migration is idempotent.
func migrateKBObjectsColumns(db *sql.DB) error {
	columns := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(kb_objects)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range []string{"input_hash", "output_hash"} {
		if columns[col] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE kb_objects ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !columns["expire_at"] {
		if _, err := db.Exec(`ALTER TABLE kb_objects ADD COLUMN expire_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

// migrateKBMergesMergedID adds the queryable forward edge used by ingest.
// The manifest remains the authoritative record for reversing a merge.
func migrateKBMergesMergedID(db *sql.DB) error {
	found, err := tableHasColumn(db, "kb_merges", "merged_id")
	if err != nil {
		return err
	}
	if !found {
		if _, err := db.Exec(`ALTER TABLE kb_merges ADD COLUMN merged_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS kb_merges_merged ON kb_merges(merged_id, split)`)
	return err
}

// migrateKBGeneratedPoints adds the structured points of a topic
// contribution. Contributions stored before keep ” and are read back from
// their rendering.
func migrateKBGeneratedPoints(db *sql.DB) error {
	found, err := tableHasColumn(db, "kb_generated", "points")
	if err != nil || found {
		return err
	}
	_, err = db.Exec(`ALTER TABLE kb_generated ADD COLUMN points TEXT NOT NULL DEFAULT ''`)
	return err
}

func migrateKBEntityMetaCoveredOffset(db *sql.DB) error {
	found, err := tableHasColumn(db, "kb_entity_meta", "covered_offset")
	if err != nil || found {
		return err
	}
	_, err = db.Exec(`ALTER TABLE kb_entity_meta ADD COLUMN covered_offset INTEGER NOT NULL DEFAULT 0`)
	return err
}

func migrateKBEntityMetaCompressMode(db *sql.DB) error {
	found, err := tableHasColumn(db, "kb_entity_meta", "compress_mode")
	if err != nil || found {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE kb_entity_meta ADD COLUMN compress_mode TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// Pin any pre-upgrade half-finished multi-chunk compress job to legacy mode
	// so remaining chunks finish in legacy mode and drain via legacy_needs_distill
	// instead of losing chunk 1's points.
	if _, err := tx.Exec(`UPDATE kb_entity_meta SET compress_mode=? WHERE compress_partial=1 AND compress_mode=''`, kbCompressModeLegacy); err != nil {
		return err
	}
	// Preserve pending legacy topic distill state for archives whose current
	// summary still has an unfinished (pending/running) or stale-invalidated
	// non-repair kbLaneTopic job linked to a finished compress job since the
	// last completed non-repair topic distillation. Linking via the finished
	// compress job's input_hash (rather than o.input_hash) handles every
	// ordering with new incoming messages arriving before or after upgrade,
	// while never triggering startup calls for settled archives, repair jobs,
	// or genuinely failed legacy topic jobs.
	const repairGlob = kbTopicRepairPrefix + "*"
	if _, err := tx.Exec(`UPDATE kb_entity_meta SET compress_mode=?
		WHERE compress_partial=0 AND compress_mode=''
			AND EXISTS (
				SELECT 1 FROM kb_objects o
				WHERE o.object_id=kb_entity_meta.object_id
					AND o.kind IN ('chat','doc')
					AND o.output_hash<>'' AND o.output_hash<>?
					AND COALESCE(kb_entity_meta.distill_mark,'')<>o.output_hash
					AND EXISTS (
						SELECT 1 FROM kb_jobs c
						JOIN kb_jobs j ON j.object_id=c.object_id AND j.input_hash=c.input_hash
						WHERE c.object_id=o.object_id
							AND c.lane=? AND c.status=?
							AND c.rowid > COALESCE((
								SELECT MAX(d.rowid) FROM kb_jobs d
								WHERE d.object_id=o.object_id AND d.lane=? AND d.job_id NOT GLOB ? AND d.status IN ('done','skipped')
							), 0)
							AND j.lane=? AND j.job_id NOT GLOB ?
							AND (j.status IN ('pending','running') OR (j.status=? AND j.last_error='stale input'))
					)
					AND NOT EXISTS (
						SELECT 1 FROM kb_jobs f
						WHERE f.object_id=o.object_id
							AND f.lane=? AND f.job_id NOT GLOB ?
							AND f.input_hash=(
								SELECT c2.input_hash FROM kb_jobs c2
								WHERE c2.object_id=o.object_id AND c2.lane=? AND c2.status=?
								ORDER BY c2.rowid DESC LIMIT 1
							)
							AND (f.status IN ('done','skipped') OR (f.status=? AND f.last_error<>'stale input'))
					)
			)`, kbCompressModeLegacyNeedsDistill, kbSummaryInvalidated,
		kbLaneCompress, kbJobDone, kbLaneTopic, repairGlob, kbLaneTopic, repairGlob, kbJobFailed,
		kbLaneTopic, repairGlob, kbLaneCompress, kbJobDone, kbJobFailed); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateKBProjectLogDistilled adds per-row distillation state to kb_project_log:
// 0 = pending legacy distill, 1 = distilled (legacy or single-pass), 2 = migrated baseline.
// Existing rows within a project's legacy distill_mark are backfilled once in
// the same transaction so upgrades never re-distill or backfill historical logs.
func migrateKBProjectLogDistilled(db *sql.DB) error {
	found, err := tableHasColumn(db, "kb_project_log", "distilled")
	if err != nil || found {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE kb_project_log ADD COLUMN distilled INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT object_id, distill_mark FROM kb_entity_meta WHERE distill_mark<>''`)
	if err != nil {
		return err
	}
	type markEntry struct {
		projectID string
		mark      string
	}
	var entries []markEntry
	for rows.Next() {
		var e markEntry
		if err := rows.Scan(&e.projectID, &e.mark); err != nil {
			rows.Close()
			return err
		}
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, e := range entries {
		state := kbProjectLogDistilledDone
		count := kbParseProjectDistillMark(e.mark, false)
		if count <= 0 {
			continue
		}
		if len(e.mark) > 9 && e.mark[:9] == "migrated:" {
			state = kbProjectLogDistilledMigrated
		}
		if _, err := tx.Exec(`UPDATE kb_project_log SET distilled=?
			WHERE log_id IN (
				SELECT log_id FROM kb_project_log WHERE project_id=?
				ORDER BY created_at ASC, log_id ASC LIMIT ?
			)`, state, e.projectID, count); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// migrateKBJobsDedupe replaces the permanent lane:object unique constraint with
// a partial unique index covering only live (pending/running) jobs, so a
// finished job no longer blocks fresh work on the same object. Detection looks
// at the actual indexed columns, not the mere presence of an autoindex: every
// PRIMARY KEY also creates an autoindex that must stay untouched. The swap is
// crash-aware: if a previous attempt died between DROP TABLE and RENAME, the
// surviving kb_jobs_new holds the only job copy and is completed instead of
// being deleted; the DROP/CREATE/RENAME sequence itself runs in one
// transaction.
func migrateKBJobsDedupe(db *sql.DB) error {
	mainExists, err := kbTableExists(db, "kb_jobs")
	if err != nil {
		return err
	}
	newExists, err := kbTableExists(db, "kb_jobs_new")
	if err != nil {
		return err
	}
	if !mainExists {
		if !newExists {
			// Fresh install: the lazy schema creates kb_jobs directly.
			return nil
		}
		if _, err := db.Exec(kbDropResponseDiagnosticTriggers + `ALTER TABLE kb_jobs_new RENAME TO kb_jobs`); err != nil {
			return err
		}
		_, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS kb_jobs_live_dedupe
			ON kb_jobs(lane, object_id, input_hash) WHERE status IN ('pending','running')`)
		return err
	}
	// The main table survived any earlier crash, so a leftover _new is a
	// stale partial copy and safe to remove.
	if newExists {
		if _, err := db.Exec(`DROP TABLE kb_jobs_new`); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS kb_jobs_live_dedupe
		ON kb_jobs(lane, object_id, input_hash) WHERE status IN ('pending','running')`); err != nil {
		return err
	}
	legacy, err := hasLegacyJobsDedupeIndex(db)
	if err != nil {
		return err
	}
	if !legacy {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE kb_jobs_new (
		job_id TEXT PRIMARY KEY,
		lane TEXT NOT NULL,
		object_id TEXT NOT NULL,
		dedupe_key TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending',
		attempt INTEGER NOT NULL DEFAULT 0,
		next_run_at INTEGER NOT NULL DEFAULT 0,
		lease_until INTEGER NOT NULL DEFAULT 0,
		input_hash TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO kb_jobs_new
		SELECT job_id,lane,object_id,dedupe_key,status,attempt,next_run_at,lease_until,input_hash,last_error,created_at,updated_at FROM kb_jobs`); err != nil {
		return err
	}
	if _, err := tx.Exec(kbDropResponseDiagnosticTriggers + `DROP TABLE kb_jobs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE kb_jobs_new RENAME TO kb_jobs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS kb_jobs_live_dedupe
		ON kb_jobs(lane, object_id, input_hash) WHERE status IN ('pending','running')`); err != nil {
		return err
	}
	return tx.Commit()
}

// kbTableExists reports whether a table is present in the main schema.
func kbTableExists(db *sql.DB, name string) (bool, error) {
	var found string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&found)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func kbCollectRows[T any](rows *sql.Rows, err error, scan func(*sql.Rows) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func kbStringColumn(rows *sql.Rows, err error) ([]string, error) {
	return kbCollectRows(rows, err, func(r *sql.Rows) (string, error) {
		var s string
		return s, r.Scan(&s)
	})
}

// hasLegacyJobsDedupeIndex reports whether kb_jobs still carries the original
// UNIQUE(dedupe_key) constraint. It inspects each unique index's columns so
// the job_id PRIMARY KEY autoindex cannot be mistaken for that constraint.
func hasLegacyJobsDedupeIndex(db *sql.DB) (bool, error) {
	names, err := kbStringColumn(db.Query(`SELECT name FROM pragma_index_list('kb_jobs') WHERE origin='u'`))
	if err != nil {
		return false, err
	}
	for _, name := range names {
		cols, err := kbStringColumn(db.Query(`SELECT name FROM pragma_index_info('` + name + `')`))
		if err != nil {
			return false, err
		}
		if len(cols) == 1 && cols[0] == "dedupe_key" {
			return true, nil
		}
	}
	return false, nil
}

// kbTablesCreated reports whether the lazy schema has ever been initialized,
// which lets tests prove a closed install has no KB tables.
func kbTablesCreated(db *sql.DB) (bool, error) {
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='kb_objects'`).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}
