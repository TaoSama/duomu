package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SQLite (WAL) is the source of truth for the super-agent: the trigger inbox,
// threads, workers, conversation, timers and settings (in ~/.duomu/herd.db). The process keeps a
// recent working set in memory and upserts it back; history stays in the DB.

const schema = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
PRAGMA journal_size_limit=16777216;
CREATE TABLE IF NOT EXISTS kv       (k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS resource_alert_dismissals (id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS triggers (id TEXT PRIMARY KEY, n INTEGER NOT NULL, at INTEGER NOT NULL,
                                     status TEXT NOT NULL, source TEXT NOT NULL, thread TEXT NOT NULL, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS triggers_status ON triggers(status);
CREATE INDEX IF NOT EXISTS triggers_thread ON triggers(thread, n);
CREATE INDEX IF NOT EXISTS idx_triggers_status_source_at ON triggers(status, source, at);
CREATE INDEX IF NOT EXISTS triggers_watch_delivery_group ON triggers(` + watchTriggerGroupExpr + `)
    WHERE ` + watchTriggerGroupWhere + `;
CREATE TABLE IF NOT EXISTS threads  (id TEXT PRIMARY KEY, last_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS workers  (name TEXT PRIMARY KEY, created_at INTEGER NOT NULL, data TEXT NOT NULL, topic_key TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS entries  (id TEXT PRIMARY KEY, n INTEGER NOT NULL, at INTEGER NOT NULL, thread TEXT NOT NULL, data TEXT NOT NULL, topic_key TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS entries_thread ON entries(thread, n);
CREATE INDEX IF NOT EXISTS idx_entries_at ON entries(at);
CREATE INDEX IF NOT EXISTS entries_client_id ON entries(data->>'client_id')
    WHERE data->>'client_id' IS NOT NULL;
CREATE INDEX IF NOT EXISTS entries_topic ON entries(data->>'topic', n)
    WHERE data->>'topic' IS NOT NULL;
CREATE INDEX IF NOT EXISTS entries_reply_at ON entries(at)
    WHERE data->>'role' = 'user' AND data->>'$.re.entry' IS NOT NULL;
CREATE INDEX IF NOT EXISTS entries_re_entry ON entries(data->>'$.re.entry', n)
    WHERE data->>'$.re.entry' IS NOT NULL;
CREATE INDEX IF NOT EXISTS entries_untagged_quote ON entries(n)
    WHERE json_valid(data)
      AND data->>'role' = 'user'
      AND COALESCE(data->>'topic', '') = ''
      AND COALESCE(json_extract(data, '$.removed'), 0) = 0
      AND thread != 'workbench:asks'
      AND substr(COALESCE(data->>'text', ''), 1, 4) = '[引用 ';
CREATE INDEX IF NOT EXISTS entries_decision_done_at ON entries(unixepoch(data->>'$.ask.done.at'))
    WHERE unixepoch(data->>'$.ask.done.at') IS NOT NULL;
CREATE INDEX IF NOT EXISTS entries_attention_at ON entries(at)
    WHERE ` + attentionCreatedWhere + `;
CREATE INDEX IF NOT EXISTS entries_conv_n ON entries(n)
    WHERE json_valid(data)
      AND data->>'role' IN ('user', 'collie')
      AND COALESCE(json_extract(data, '$.removed'), 0) = 0
      AND thread != 'workbench:asks'
      AND trim(COALESCE(data->>'text', '')) != '';
CREATE INDEX IF NOT EXISTS entries_search_thread_n ON entries(thread, n)
    WHERE json_valid(data)
      AND data->>'role' IN ('user', 'collie')
      AND COALESCE(json_extract(data, '$.removed'), 0) = 0;
CREATE INDEX IF NOT EXISTS entries_search_thread_at_n ON entries(thread, at, n)
    WHERE json_valid(data)
      AND data->>'role' IN ('user', 'collie')
      AND COALESCE(json_extract(data, '$.removed'), 0) = 0;
CREATE INDEX IF NOT EXISTS entries_auto_pick_receipts ON entries(data->>'$.auto_pick.receipt_seq')
    WHERE ` + autoPickFiredWhere + ` AND data->>'$.auto_pick.receipt_seq' IS NOT NULL;
CREATE INDEX IF NOT EXISTS entries_watch_batch ON entries(` + watchEntryBatchExpr + `)
    WHERE ` + watchEntryBatchWhere + `;
CREATE INDEX IF NOT EXISTS entries_watch_delivery_group ON entries(` + watchEntryGroupExpr + `)
    WHERE ` + watchEntryGroupWhere + `;
CREATE INDEX IF NOT EXISTS entries_retry_trigger ON entries(json_extract(data, '$.retry_trigger'))
    WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != '';
CREATE TABLE IF NOT EXISTS task_followups (path TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS timers   (id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS push_subs (endpoint TEXT PRIMARY KEY, device TEXT NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS apns_tokens (id TEXT PRIMARY KEY, device TEXT NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS ext_convs  (id TEXT PRIMARY KEY, ext TEXT NOT NULL, last_at INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS ext_msgs   (conv TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY (conv, id));
CREATE TABLE IF NOT EXISTS ext_msg_recalls (conv TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (conv, id));
CREATE INDEX IF NOT EXISTS ext_msg_recalls_at ON ext_msg_recalls(at);
CREATE TABLE IF NOT EXISTS lark_doc_floors (
 doc TEXT NOT NULL, comment TEXT NOT NULL, reply TEXT NOT NULL,
 trigger TEXT NOT NULL DEFAULT '', outref TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(doc, comment, reply)
);
CREATE INDEX IF NOT EXISTS lark_doc_floor_trigger ON lark_doc_floors(trigger) WHERE trigger != '';
CREATE TABLE IF NOT EXISTS ext_outbox (ref TEXT PRIMARY KEY, conv TEXT NOT NULL, at INTEGER NOT NULL, state TEXT NOT NULL, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS ext_outbox_conv ON ext_outbox(conv, at);
CREATE INDEX IF NOT EXISTS ext_outbox_state ON ext_outbox(state, at);
CREATE INDEX IF NOT EXISTS ext_outbox_watch_rule ON ext_outbox(json_extract(data, '$.watch_rule_id'), at) WHERE json_extract(data, '$.watch_rule_id') IS NOT NULL;
CREATE TABLE IF NOT EXISTS ext_action_echo_holds (
    id      TEXT PRIMARY KEY,
    conv    TEXT NOT NULL,
    msg_id  TEXT NOT NULL,
    held_at INTEGER NOT NULL,
    data    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS ext_action_echo_holds_at ON ext_action_echo_holds(held_at);
CREATE TABLE IF NOT EXISTS ext_progress_recalls (
    conv       TEXT NOT NULL,
    msg_id     TEXT NOT NULL,
    ref        TEXT NOT NULL DEFAULT '',
    trigger_id TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    state      TEXT NOT NULL DEFAULT 'recall',
    checks     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (conv, msg_id)
);
CREATE INDEX IF NOT EXISTS ext_progress_recalls_at ON ext_progress_recalls(created_at);
CREATE TABLE IF NOT EXISTS ext_progress_receipts (
    ref        TEXT PRIMARY KEY,
    conv       TEXT NOT NULL,
    trigger_id TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS ext_progress_receipts_at ON ext_progress_receipts(created_at);
CREATE INDEX IF NOT EXISTS ext_msgs_at ON ext_msgs(conv, at);
` + inboxSearchChangeSchema + inboxListChangeSchema + inboxUnreadChangeSchema + `
CREATE TABLE IF NOT EXISTS inbox_drafts (
  id TEXT PRIMARY KEY, created_at INTEGER NOT NULL, status TEXT NOT NULL,
  receipt TEXT NOT NULL, data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS inbox_drafts_pending ON inbox_drafts(created_at) WHERE status = 'pending';
CREATE TABLE IF NOT EXISTS ext_audit  (at INTEGER NOT NULL, ext TEXT NOT NULL, action TEXT NOT NULL, ms INTEGER NOT NULL, ok INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS wb_asks (
    id TEXT PRIMARY KEY, owner BLOB NOT NULL, client_id TEXT NOT NULL, trigger_id TEXT NOT NULL UNIQUE,
    reply_ref TEXT NOT NULL UNIQUE, question TEXT NOT NULL, module_title TEXT NOT NULL, summary TEXT NOT NULL,
    UNIQUE (owner, client_id)
);
CREATE TABLE IF NOT EXISTS wb_ask_replies (
    seq INTEGER PRIMARY KEY, ask_id TEXT NOT NULL, at INTEGER NOT NULL, text TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS wb_ask_replies_ask_seq ON wb_ask_replies(ask_id, seq);
CREATE TABLE IF NOT EXISTS pane_seen (
    pane TEXT PRIMARY KEY,
    session TEXT NOT NULL DEFAULT '',
    completion_seq INTEGER NOT NULL DEFAULT 0,
    done INTEGER NOT NULL DEFAULT 0,
    done_since INTEGER NOT NULL DEFAULT 0,
    seen INTEGER NOT NULL DEFAULT 0,
    seen_at INTEGER NOT NULL DEFAULT 0,
    first_seen_at INTEGER NOT NULL DEFAULT 0,
    used_at INTEGER NOT NULL DEFAULT 0,
    user_created INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS topic_colors (
    topic TEXT PRIMARY KEY,
    color INTEGER NOT NULL,
    created_at INTEGER NOT NULL DEFAULT 0
);
` + searchDocumentSchema + `
CREATE TABLE IF NOT EXISTS search_files (
    rel      TEXT PRIMARY KEY,
    size     INTEGER NOT NULL DEFAULT 0,
    mtime_ns INTEGER NOT NULL DEFAULT 0,
    hash     TEXT NOT NULL DEFAULT '',
    doc_id   TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS terminal_tails (
    session_key TEXT PRIMARY KEY,
    text        TEXT NOT NULL,
    captured_at INTEGER NOT NULL,
    reason      TEXT NOT NULL DEFAULT '',
    lines       INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS search_session_refs (
    id          TEXT PRIMARY KEY,
    session_key TEXT NOT NULL,
    machine     TEXT NOT NULL DEFAULT '',
    kind        TEXT NOT NULL DEFAULT '',
    session     TEXT NOT NULL DEFAULT '',
    title       TEXT NOT NULL DEFAULT '',
    cwd         TEXT NOT NULL DEFAULT '',
    archived    INTEGER NOT NULL DEFAULT 0,
    last_msg_at INTEGER NOT NULL DEFAULT 0,
    updated_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS search_session_refs_key ON search_session_refs(session_key);
CREATE TABLE IF NOT EXISTS search_session_delete_outbox (
    session_key TEXT PRIMARY KEY,
    machine     TEXT NOT NULL,
    kind        TEXT NOT NULL,
    session     TEXT NOT NULL,
    created_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS search_session_delete_outbox_machine ON search_session_delete_outbox(machine);
CREATE TABLE IF NOT EXISTS search_session_excluded (
    session_key TEXT PRIMARY KEY,
    created_at  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS lark_perm_requests (
    canonical  TEXT PRIMARY KEY,
    perm       TEXT NOT NULL,
    remark     TEXT NOT NULL DEFAULT '',
    applied_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS ext_trigger_answers (
    conv       TEXT NOT NULL,
    trigger_id TEXT NOT NULL,
    ref        TEXT NOT NULL DEFAULT '',
    state      TEXT NOT NULL DEFAULT '',
    at         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (conv, trigger_id)
);
CREATE TABLE IF NOT EXISTS trigger_actions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    trigger_id TEXT NOT NULL,
    action     TEXT NOT NULL,
    at         INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS trigger_actions_trigger ON trigger_actions(trigger_id);
`

const searchDocumentSchema = `
CREATE TABLE IF NOT EXISTS search_docs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    doc_id     TEXT NOT NULL UNIQUE,
    kind       TEXT NOT NULL,
    title      TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL DEFAULT '',
    meta       TEXT NOT NULL DEFAULT '',
    route_json TEXT NOT NULL DEFAULT '{}',
    project    TEXT NOT NULL DEFAULT '',
    ts         INTEGER NOT NULL DEFAULT 0,
    boost      REAL NOT NULL DEFAULT 0,
    hash       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS search_docs_kind ON search_docs(kind);
CREATE INDEX IF NOT EXISTS search_docs_ts ON search_docs(ts);
CREATE INDEX IF NOT EXISTS search_docs_kind_ts_doc ON search_docs(kind, ts DESC, doc_id DESC);
CREATE INDEX IF NOT EXISTS search_docs_session_browse ON search_docs(
    kind,
    COALESCE(json_extract(route_json, '$.machine'), ''),
    COALESCE(json_extract(route_json, '$.kind'), ''),
    COALESCE(json_extract(route_json, '$.session'), ''),
    COALESCE(json_extract(route_json, '$.session_key'), '')
) WHERE kind = 'session_turn';
CREATE TABLE IF NOT EXISTS search_session_state (
    session_key    TEXT PRIMARY KEY,
    machine        TEXT NOT NULL DEFAULT '',
    kind           TEXT NOT NULL DEFAULT '',
    session_id     TEXT NOT NULL DEFAULT '',
    source_type    TEXT NOT NULL DEFAULT '',
    pane_id        TEXT NOT NULL DEFAULT '',
    ext_id         TEXT NOT NULL DEFAULT '',
    history_id     TEXT NOT NULL DEFAULT '',
    title          TEXT NOT NULL DEFAULT '',
    cwd            TEXT NOT NULL DEFAULT '',
    path_hash      TEXT NOT NULL DEFAULT '',
    format         TEXT NOT NULL DEFAULT '',
    generation     TEXT NOT NULL DEFAULT '',
    indexed_offset INTEGER NOT NULL DEFAULT 0,
    last_turn      INTEGER NOT NULL DEFAULT 0,
    doc_count      INTEGER NOT NULL DEFAULT 0,
    last_msg_at    INTEGER NOT NULL DEFAULT 0,
    updated_at     INTEGER NOT NULL DEFAULT 0,
    pending_tools  TEXT NOT NULL DEFAULT '',
    indexed_eof    INTEGER NOT NULL DEFAULT 0,
    archived       INTEGER NOT NULL DEFAULT 0,
    turn_id_ver    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS search_session_state_updated ON search_session_state(updated_at);
CREATE TABLE IF NOT EXISTS search_session_deleted (
    session_key TEXT PRIMARY KEY,
    deleted_at  INTEGER NOT NULL DEFAULT 0
);
CREATE VIRTUAL TABLE IF NOT EXISTS search_fts USING fts5(
    doc_id UNINDEXED,
    kind UNINDEXED,
    title,
    meta,
    body,
    content='',
    contentless_delete=1,
    tokenize='unicode61 remove_diacritics 2'
);
`

func openDB(path string) (*sql.DB, error) {
	base, err := registeredSQLiteDriver()
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(leaseConnector{&leaseDriver{Driver: base, dsn: "file:" + path + "?_pragma=busy_timeout(5000)"}})
	db.SetMaxOpenConns(1)
	// Brand-new databases opt into incremental auto_vacuum before any table is
	// created, so later pruning can reclaim dead pages without a full VACUUM.
	// Existing databases switch mode during low-peak maintenance.
	var initPages int64
	if err := db.QueryRow(`PRAGMA page_count`).Scan(&initPages); err == nil && initPages == 0 {
		_, _ = db.Exec(`PRAGMA auto_vacuum=INCREMENTAL`)
	}
	if _, err := db.Exec(schema + sessionLifecycleSchema + autoArchiveSchema + leaderSchema + managedWorktreeSchema + extWatchSchema + activityLogSchema + reportReceiptSchema + reportInstanceSchema + dreamSkillSchema + bookmarksSchema + timerHistorySchema + daySummarySchema + wbSnoozeSchema); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateAutoPickReceipts(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateWbSnoozes(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateActivityOnlyTriggers(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateSessionLifecycle(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migratePaneSeen(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateWorkerInstanceCallerToken(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateSearchDocsRowID(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateSearchFTSContentless(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateSearchSessionState(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateSearchDocsProject(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateTopicKey(db); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := purgeRemoteSessionSearchDocs(db); err != nil {
		log.Printf("search: deferred remote session index purge during openDB (will retry in background): %v", err)
	}
	if err := migrateExtWatchHits(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateExtWatchBatches(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateExtOutboxAutoProgress(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Legacy clients saved entry.n cursors; entries and triggers share one
// increasing sequence, so later receipt IDs remain greater than every backfill.
func migrateAutoPickReceipts(db *sql.DB) error {
	_, err := db.Exec(`UPDATE entries SET data=json_set(data,'$.auto_pick.receipt_seq',n)
		WHERE ` + autoPickFiredWhere + `
		  AND data->>'$.auto_pick.receipt_seq' IS NULL`)
	return err
}

func migrateSearchSessionState(db *sql.DB) error {
	var has int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('search_session_state') WHERE name='pending_tools'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := db.Exec(`ALTER TABLE search_session_state ADD COLUMN pending_tools TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('search_session_state') WHERE name='indexed_eof'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := db.Exec(`ALTER TABLE search_session_state ADD COLUMN indexed_eof INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('search_session_state') WHERE name='archived'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := db.Exec(`ALTER TABLE search_session_state ADD COLUMN archived INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('search_session_state') WHERE name='turn_id_ver'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := db.Exec(`ALTER TABLE search_session_state ADD COLUMN turn_id_ver INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

func migrateSearchDocsProject(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()

	var has int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('search_docs') WHERE name='project'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE search_docs ADD COLUMN project TEXT NOT NULL DEFAULT ''`); err != nil {
			var existsNow int
			if checkErr := conn.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('search_docs') WHERE name='project'`).Scan(&existsNow); checkErr != nil || existsNow == 0 {
				return err
			}
		}
	}
	if _, err := conn.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS search_docs_project ON search_docs(project) WHERE project != ''`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

const topicKeyMigratedKVKey = "topic_key_migrated_v1"

// migrateTopicKey adds Go-normalized Unicode topic_key columns to entries and
// workers, backfills existing rows once, and creates covering indexes used by
// topic-scoped project inference so SQLite never relies on ASCII-only LOWER().
func migrateTopicKey(db *sql.DB) error {
	for _, table := range []string{"entries", "workers"} {
		var has int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('` + table + `') WHERE name='topic_key'`).Scan(&has); err != nil {
			return err
		}
		if has == 0 {
			if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN topic_key TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}

	var migrated string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, topicKeyMigratedKVKey).Scan(&migrated); err != nil && err != sql.ErrNoRows {
		return err
	}
	if migrated != "1" {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		type keyRow struct {
			id  string
			key string
		}
		for _, spec := range []struct {
			table string
			pk    string
		}{
			{"entries", "id"},
			{"workers", "name"},
		} {
			rows, err := tx.Query(`SELECT ` + spec.pk + `, COALESCE(json_extract(data,'$.topic'),'') FROM ` + spec.table + ` WHERE CASE WHEN json_valid(data) THEN COALESCE(json_extract(data,'$.topic'),'') != '' ELSE 0 END AND topic_key = ''`)
			if err != nil {
				return err
			}
			var updates []keyRow
			for rows.Next() {
				var id, rawTopic string
				if err := rows.Scan(&id, &rawTopic); err != nil {
					rows.Close()
					return err
				}
				if k := topicKey(rawTopic); k != "" {
					updates = append(updates, keyRow{id: id, key: k})
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, u := range updates {
				if _, err := tx.Exec(`UPDATE `+spec.table+` SET topic_key=? WHERE `+spec.pk+`=?`, u.key, u.id); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, topicKeyMigratedKVKey, "1"); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	for _, idx := range []struct {
		name string
		ddl  string
	}{
		{
			name: "entries_topic_cwd",
			ddl: `CREATE INDEX IF NOT EXISTS entries_topic_cwd ON entries(` +
				topicKeySQLExpr + `, COALESCE(json_extract(data,'$.cwd'),'')) WHERE ` + entriesTopicCwdWhere,
		},
		{
			name: "workers_topic_cwd",
			ddl: `CREATE INDEX IF NOT EXISTS workers_topic_cwd ON workers(` +
				topicKeySQLExpr + `, COALESCE(json_extract(data,'$.cwd'),'')) WHERE ` + workersTopicCwdWhere,
		},
	} {
		var existingSQL string
		err := db.QueryRow(`SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='index' AND name=?`, idx.name).Scan(&existingSQL)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if existingSQL != "" && !strings.Contains(existingSQL, "topic_key") {
			if _, err := db.Exec(`DROP INDEX IF EXISTS ` + idx.name); err != nil {
				return err
			}
		}
		if _, err := db.Exec(idx.ddl); err != nil {
			return err
		}
	}
	return nil
}

// purgeRemoteSessionSearchDocs removes any pre-existing remote-machine
// transcript bodies and FTS5 entries from the Hub's herd.db so transcript text
// stays strictly on the machine that owns the session (data-stays-local).
// It returns (true, nil) if remote rows were found and purged, (false, nil) if
// already clean, or (false, err) with the transaction rolled back so callers
// can retry without blocking startup.
func purgeRemoteSessionSearchDocs(db *sql.DB) (bool, error) {
	var hasRemote int
	if err := db.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM search_session_state WHERE machine != ''
		UNION ALL
		SELECT 1 FROM search_docs WHERE kind = 'session_turn' AND COALESCE(json_extract(route_json, '$.machine'), '') != ''
	)`).Scan(&hasRemote); err != nil {
		return false, err
	}
	if hasRemote == 0 {
		return false, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := deleteRemoteSessionSearchDocsTx(tx); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func migratePaneSeen(db *sql.DB) error {
	var has int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('pane_seen') WHERE name='first_seen_at'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := db.Exec(`ALTER TABLE pane_seen ADD COLUMN first_seen_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('pane_seen') WHERE name='used_at'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		// Panes recorded before this column existed are taken as used: none of
		// them should come back as fresh.
		if _, err := db.Exec(`ALTER TABLE pane_seen ADD COLUMN used_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		if _, err := db.Exec(`UPDATE pane_seen SET used_at = CASE WHEN updated_at > 0 THEN updated_at ELSE 1 END`); err != nil {
			return err
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('pane_seen') WHERE name='user_created'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		// Panes recorded before this column existed were not tracked as
		// user-created new sessions, so none of them come back as fresh.
		if _, err := db.Exec(`ALTER TABLE pane_seen ADD COLUMN user_created INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

func tableHasColumn(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// migrateSearchDocsRowID upgrades legacy search_docs tables lacking an explicit
// INTEGER PRIMARY KEY so rowids stay stable across VACUUM.
func migrateSearchDocsRowID(db *sql.DB) error {
	hasID, err := tableHasColumn(db, "search_docs", "id")
	if err != nil || hasID {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE search_docs RENAME TO search_docs_legacy`,
		`CREATE TABLE search_docs (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			doc_id     TEXT NOT NULL UNIQUE,
			kind       TEXT NOT NULL,
			title      TEXT NOT NULL DEFAULT '',
			body       TEXT NOT NULL DEFAULT '',
			meta       TEXT NOT NULL DEFAULT '',
			route_json TEXT NOT NULL DEFAULT '{}',
			ts         INTEGER NOT NULL DEFAULT 0,
			boost      REAL NOT NULL DEFAULT 0,
			hash       TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO search_docs(id,doc_id,kind,title,body,meta,route_json,ts,boost,hash)
			SELECT rowid,doc_id,kind,title,body,meta,route_json,ts,boost,hash FROM search_docs_legacy`,
		`DROP TABLE search_docs_legacy`,
		`CREATE INDEX IF NOT EXISTS search_docs_kind ON search_docs(kind)`,
		`CREATE INDEX IF NOT EXISTS search_docs_ts ON search_docs(ts)`,
		`CREATE INDEX IF NOT EXISTS search_docs_kind_ts_doc ON search_docs(kind, ts DESC, doc_id DESC)`,
		`CREATE INDEX IF NOT EXISTS search_docs_session_browse ON search_docs(
			kind,
			COALESCE(json_extract(route_json, '$.machine'), ''),
			COALESCE(json_extract(route_json, '$.kind'), ''),
			COALESCE(json_extract(route_json, '$.session'), ''),
			COALESCE(json_extract(route_json, '$.session_key'), '')
		) WHERE kind = 'session_turn'`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func isContentlessSearchFTS(createSQL string) bool {
	low := strings.ToLower(strings.ReplaceAll(createSQL, " ", ""))
	hasContentless := strings.Contains(low, "content=''") || strings.Contains(low, `content=""`)
	return hasContentless && strings.Contains(low, "contentless_delete=1")
}

// migrateSearchFTSContentless upgrades legacy content-storing search_fts tables
// to a contentless FTS5 index and repopulates the inverted index from
// search_docs while keeping rowids aligned and trimming oversized gone-worker
// bodies to the 4 KB cap.
func migrateSearchFTSContentless(db *sql.DB) error {
	var createSQL string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='search_fts'`).Scan(&createSQL)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && isContentlessSearchFTS(createSQL) {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DROP TABLE IF EXISTS search_fts`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE VIRTUAL TABLE search_fts USING fts5(
		doc_id UNINDEXED,
		kind UNINDEXED,
		title,
		meta,
		body,
		content='',
		contentless_delete=1,
		tokenize='unicode61 remove_diacritics 2'
	)`); err != nil {
		return err
	}

	insStmt, err := tx.Prepare(`INSERT INTO search_fts(rowid,doc_id,kind,title,meta,body) VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insStmt.Close()

	updStmt, err := tx.Prepare(`UPDATE search_docs SET body=?, hash=? WHERE id=?`)
	if err != nil {
		return err
	}
	defer updStmt.Close()

	type docRow struct {
		id        int64
		docID     string
		kind      string
		title     string
		meta      string
		body      string
		routeJSON string
		ts        int64
		boost     float64
	}
	var lastID int64
	for {
		rows, err := tx.Query(`SELECT id, doc_id, kind, title, meta, body, route_json, ts, boost
			FROM search_docs WHERE id > ? ORDER BY id ASC LIMIT 500`, lastID)
		if err != nil {
			return err
		}
		batch := make([]docRow, 0, 500)
		for rows.Next() {
			var r docRow
			if err := rows.Scan(&r.id, &r.docID, &r.kind, &r.title, &r.meta, &r.body, &r.routeJSON, &r.ts, &r.boost); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(batch) == 0 {
			break
		}
		for _, r := range batch {
			lastID = r.id
			body := r.body
			if r.kind == searchKindWorker && len(body) > searchGoneWorkerMaxBodyBytes && isGoneWorkerStatus(searchRouteStatus(r.routeJSON)) {
				body = truncateUTF8Bytes(body, searchGoneWorkerMaxBodyBytes)
				updated := searchDoc{
					DocID:     r.docID,
					Kind:      r.kind,
					Title:     r.title,
					Body:      body,
					Meta:      r.meta,
					RouteJSON: r.routeJSON,
					TS:        r.ts,
					Boost:     r.boost,
				}.withHash()
				if _, err := updStmt.Exec(body, updated.Hash, r.id); err != nil {
					return err
				}
			}
			if _, err := insStmt.Exec(r.id, r.docID, r.kind, searchIndexText(r.title), searchIndexText(r.meta), searchIndexText(body)); err != nil {
				return err
			}
		}
	}
	_ = insStmt.Close()
	_ = updStmt.Close()
	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = walCheckpoint(db, "TRUNCATE")
	return nil
}

type walCheckpointResult struct {
	Busy         int
	Log          int
	Checkpointed int
}

const (
	walPassiveInterval     = 5 * time.Minute
	walTruncateInterval    = 30 * time.Minute
	walTruncateMinBytes    = 4 << 20
	walTruncateUrgentBytes = 16 << 20
)

func walCheckpoint(db *sql.DB, mode string) (walCheckpointResult, error) {
	return walCheckpointCtx(context.Background(), db, mode)
}

func walCheckpointCtx(ctx context.Context, db *sql.DB, mode string) (walCheckpointResult, error) {
	if db == nil {
		return walCheckpointResult{}, nil
	}
	switch mode {
	case "PASSIVE", "FULL", "RESTART", "TRUNCATE":
	default:
		return walCheckpointResult{}, fmt.Errorf("invalid wal_checkpoint mode: %q", mode)
	}
	var res walCheckpointResult
	if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(`+mode+`)`).Scan(&res.Busy, &res.Log, &res.Checkpointed); err != nil {
		return walCheckpointResult{}, err
	}
	return res, nil
}

// mergeWAL never starts the log over while a copy for a switch needs it. SQLite
// would wait for that, and keep every write waiting too.
func (sp *Super) mergeWAL(mode string) (walCheckpointResult, error) {
	if sp.copiedForSwitch() {
		mode = "PASSIVE"
	}
	return walCheckpoint(sp.db, mode)
}

func (sp *Super) copiedForSwitch() bool {
	return sp.s != nil && sp.s.copyingForSwitch.Load()
}

func walFileSize(dbPath string) int64 {
	if dbPath == "" {
		return 0
	}
	fi, err := os.Stat(dbPath + "-wal")
	if err != nil {
		return 0
	}
	return fi.Size()
}

func (sp *Super) searchBackfillIdle() bool {
	done, _ := sp.searchBackfillChans()
	return chanClosed(done)
}

func (sp *Super) maybeCheckpointWAL(now time.Time) (string, walCheckpointResult, bool) {
	return sp.maybeCheckpointWALWith(now, walTruncateMinBytes, walTruncateUrgentBytes)
}

func (sp *Super) maybeCheckpointWALWith(now time.Time, minTruncateBytes, urgentTruncateBytes int64) (string, walCheckpointResult, bool) {
	if sp == nil || sp.db == nil || sp.dbMaintRunning.Load() {
		return "", walCheckpointResult{}, false
	}
	if !sp.walCheckpointMu.TryLock() {
		return "", walCheckpointResult{}, false
	}
	defer sp.walCheckpointMu.Unlock()

	dbPath := ""
	if sp.dir != "" {
		dbPath = filepath.Join(sp.dir, "herd.db")
	}
	walBytes := walFileSize(dbPath)

	sp.mu.Lock()
	idle := !sp.dirty && !sp.routerLaunching && sp.handover == nil && sp.dream == nil && sp.searchBackfillIdle()
	lastPassive := sp.lastWALPassive
	lastTruncate := sp.lastWALTruncate
	sp.mu.Unlock()

	mode := ""
	idle = idle && !sp.copiedForSwitch() // else it would be tried at every tick
	switch {
	case idle && now.Sub(lastTruncate) >= walTruncateInterval && (walBytes >= minTruncateBytes || dbPath == ""):
		mode = "TRUNCATE"
	case idle && walBytes >= urgentTruncateBytes && now.Sub(lastTruncate) >= walPassiveInterval:
		mode = "TRUNCATE"
	case now.Sub(lastPassive) >= walPassiveInterval && (walBytes > 0 || dbPath == ""):
		mode = "PASSIVE"
	default:
		return "", walCheckpointResult{}, false
	}

	res, err := sp.mergeWAL(mode)
	if err != nil {
		log.Printf("db: wal_checkpoint(%s): %v", mode, err)
		return mode, res, false
	}

	sp.mu.Lock()
	sp.lastWALPassive = now
	if mode == "TRUNCATE" && res.Busy == 0 {
		sp.lastWALTruncate = now
	}
	sp.mu.Unlock()
	return mode, res, true
}

func idNum(id string) int64 {
	n, _ := strconv.ParseInt(strings.TrimLeft(id, "abcdefghijklmnopqrstuvwxyz"), 10, 64)
	return n
}

type rowQuerier interface {
	Query(string, ...any) (*sql.Rows, error)
}

type rowContextQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadRows[T any](db rowQuerier, q string, into func(*T), args ...any) error {
	return loadRowsWithMode(db, q, false, into, args...)
}

func loadRowsWithMode[T any](db rowQuerier, q string, strictDecode bool, into func(*T), args ...any) error {
	rows, err := db.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return err
		}
		v := new(T)
		if err := json.Unmarshal([]byte(data), v); err != nil {
			log.Printf("db: skip unreadable row (%s): %v", q, err)
			if strictDecode {
				return fmt.Errorf("decode row (%s): %w", q, err)
			}
			continue
		}
		into(v)
	}
	return rows.Err()
}

func loadRowsContext[T any](ctx context.Context, db rowContextQuerier, q string, into func(*T), args ...any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return err
		}
		v := new(T)
		if err := json.Unmarshal([]byte(data), v); err != nil {
			log.Printf("db: skip unreadable row (%s): %v", q, err)
			continue
		}
		into(v)
	}
	return rows.Err()
}

func loadTimersStrict(db rowQuerier, into func(*Timer)) error {
	rows, err := db.Query(`SELECT id, data FROM timers`)
	if err != nil {
		return fmt.Errorf("load timers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return fmt.Errorf("scan timer: %w", err)
		}
		timer := new(Timer)
		if err := json.Unmarshal([]byte(data), timer); err != nil {
			return fmt.Errorf("decode timer %s: %w", id, err)
		}
		into(timer)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate timers: %w", err)
	}
	return nil
}

func loadState(db *sql.DB) (*State, error) {
	return loadStateWithMode(db, false)
}

func loadStateWithMode(db *sql.DB, strictDecode bool) (*State, error) {
	st := defaultState()
	kv := map[string]string{}
	rows, err := db.Query(`SELECT k, v FROM kv`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan kv: %w", err)
		}
		kv[k] = v
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate kv: %w", err)
	}
	rows.Close()
	if v, ok := kv["seq"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil && strictDecode {
			return nil, fmt.Errorf("decode kv \"seq\": %w", err)
		}
		st.Seq = n
	}
	if v, ok := kv["chat_revision"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil && strictDecode {
			return nil, fmt.Errorf("decode kv \"chat_revision\": %w", err)
		}
		st.ChatRevision = n
	}
	if v, ok := kv["settings"]; ok {
		if err := json.Unmarshal([]byte(v), &st.Settings); err != nil {
			log.Printf("load settings: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"settings\": %w", err)
			}
		}
		var rawFields map[string]json.RawMessage
		if json.Unmarshal([]byte(v), &rawFields) == nil {
			if _, hasDispatch := rawFields["dispatch_failover"]; !hasDispatch {
				if backup := kv[dispatchFailoverPolicyKVKey]; backup != "" {
					if err := json.Unmarshal([]byte(backup), &st.Settings.DispatchFailover); err != nil && strictDecode {
						return nil, fmt.Errorf("decode kv %q: %w", dispatchFailoverPolicyKVKey, err)
					}
				}
			}
		}
		st.Settings.migrateReply()
		st.Settings.WorkerTitle = normalizeWorkerTitle(st.Settings.WorkerTitle)
	}
	if raw := kv["retired_routers"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &st.retiredRouters); err != nil {
			return nil, fmt.Errorf("load retired Routers: %w", err)
		}
	}
	if v, ok := kv["policies"]; ok {
		if err := json.Unmarshal([]byte(v), &st.Policies); err != nil {
			log.Printf("load policies: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"policies\": %w", err)
			}
		}
	}
	if v, ok := kv["dismissed"]; ok {
		var ids []string
		if err := json.Unmarshal([]byte(v), &ids); err != nil {
			log.Printf("load dismissed: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"dismissed\": %w", err)
			}
		} else {
			for _, id := range ids {
				if id != "" {
					st.Dismissed[id] = true
				}
			}
		}
	}
	if v, ok := kv["muted_asks"]; ok {
		var muted map[string]MutedAsk
		if err := json.Unmarshal([]byte(v), &muted); err != nil {
			log.Printf("load muted_asks: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"muted_asks\": %w", err)
			}
		} else {
			for pane, m := range muted {
				pane = strings.TrimSpace(pane)
				if pane != "" {
					st.MutedAsks[pane] = m
				}
			}
		}
	}
	if v, ok := kv["pinned"]; ok {
		var ids []string
		if err := json.Unmarshal([]byte(v), &ids); err != nil {
			log.Printf("load pinned: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"pinned\": %w", err)
			}
		} else {
			seenPin := map[string]bool{}
			for _, id := range ids {
				id = strings.TrimSpace(id)
				if id != "" && !seenPin[id] {
					seenPin[id] = true
					st.Pinned = append(st.Pinned, id)
				}
			}
			if n := len(st.Pinned); n > maxPinned {
				st.Pinned = append([]string(nil), st.Pinned[n-maxPinned:]...)
			}
		}
	}
	if v, ok := kv["pin_auto"]; ok {
		var auto map[string]bool
		if err := json.Unmarshal([]byte(v), &auto); err != nil {
			log.Printf("load pin_auto: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"pin_auto\": %w", err)
			}
		} else {
			pinnedSet := make(map[string]bool, len(st.Pinned))
			for _, id := range st.Pinned {
				pinnedSet[id] = true
			}
			for id, on := range auto {
				if on && pinnedSet[id] {
					ensureMap(&st.PinAuto)
					st.PinAuto[id] = true
				}
			}
		}
	}

	if v := kv[deferredPendingKey]; v != "" {
		if err := json.Unmarshal([]byte(v), &st.Deferred); err != nil {
			return nil, fmt.Errorf("load deferred pending: %w", err)
		}
	}
	if v, ok := kv["held"]; ok {
		if err := json.Unmarshal([]byte(v), &st.Held); err != nil {
			log.Printf("load held pending: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"held\": %w", err)
			}
		}
	}
	if v, ok := kv["reminded_at"]; ok {
		if err := json.Unmarshal([]byte(v), &st.RemindedAt); err != nil {
			log.Printf("load reminder time: %v", err)
			if strictDecode {
				return nil, fmt.Errorf("decode kv \"reminded_at\": %w", err)
			}
		}
	}

	// Keep the pending queue and the receipts attached to recent chat entries.
	// Held self @-mention wakes (status 'held', see triggerStatusHeld) must also
	// load so startup recovery can release them after an interrupted verdict.
	if err := loadRowsWithMode(db, `SELECT data FROM triggers
		WHERE status = 'queued' OR status = 'held' OR id IN (SELECT id FROM triggers ORDER BY n DESC LIMIT ?)
        OR id IN (
            SELECT COALESCE(data->>'trigger_id', CASE WHEN data->>'role' = 'user' THEN 't' || (n + 1) END)
            FROM (SELECT data, n FROM entries ORDER BY n DESC LIMIT ?)
        )
		ORDER BY n`, strictDecode, func(t *Trigger) { st.Triggers = append(st.Triggers, t) }, keepTriggers, superSnapshotEntries); err != nil {
		return nil, err
	}
	if err := loadRowsWithMode(db, `SELECT data FROM (SELECT data, n FROM entries ORDER BY n DESC LIMIT ?) ORDER BY n`, strictDecode, func(e *Entry) { st.Entries = append(st.Entries, e) }, keepEntries); err != nil {
		return nil, err
	}
	// A subscribed thread still affects routing after its recent activity ages out.
	const keepThreads = 500
	if err := loadRowsWithMode(db, `SELECT data FROM threads
		WHERE id IN (SELECT id FROM threads ORDER BY last_at DESC LIMIT ?)
		OR CASE WHEN json_valid(data) THEN json_array_length(data, '$.subscribers') > 0 END`,
		strictDecode, func(t *Thread) { st.Threads[t.ID] = t }, keepThreads); err != nil {
		return nil, err
	}
	if err := loadRowsWithMode(db, `SELECT data FROM workers`, strictDecode, func(w *Worker) { st.Workers[w.Name] = w }); err != nil {
		return nil, err
	}
	if err := loadTimersStrict(db, func(t *Timer) {
		if t.WakeOn != nil && t.WakeOn.Regex != "" {
			if re, err := regexp.Compile(t.WakeOn.Regex); err == nil {
				t.wakeOnRe = re
			}
		}
		st.Timers = append(st.Timers, t)
	}); err != nil {
		return nil, err
	}
	st.TaskFollowups = map[string]*TaskFollowup{}
	if err := loadRowsWithMode(db, `SELECT data FROM task_followups`, strictDecode, func(task *TaskFollowup) {
		st.TaskFollowups[task.Path] = task
	}); err != nil {
		return nil, err
	}
	if st.ManagedWorktrees, err = loadManagedWorktrees(db); err != nil {
		return nil, err
	}
	if err := loadSearchExcludedSessions(db, st, kv); err != nil {
		log.Printf("search excluded backfill: %v", err)
		if strictDecode {
			return nil, fmt.Errorf("load search excluded sessions: %w", err)
		}
	}
	return st, nil
}

const searchExcludedBackfillKVKey = "search_excluded_backfill_v1"

func writeSearchExcludedSessionKeysTx(tx *sql.Tx, keys []string, nowMS int64) error {
	if tx == nil || len(keys) == 0 {
		return nil
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO search_session_excluded(session_key, created_at) VALUES(?, ?)`, k, nowMS); err != nil {
			return err
		}
	}
	return nil
}

// externalTriggerEventMeta returns the authoritative delivery/report time,
// pane, machine, and delivery status for associating an external/draft trigger
// with a worker generation during upgrade backfill.
func externalTriggerEventMeta(t *Trigger, target string, fromReport bool) (eventAt time.Time, pane string, machine string, hasMachine bool, delivered bool) {
	if t == nil {
		return time.Time{}, "", "", false, false
	}
	if fromReport {
		return t.At, "", "", false, !t.At.IsZero()
	}
	att, hasAttempt := t.Deliveries[target]
	if hasAttempt {
		if att.Pane != "" {
			pane = att.Pane
			machine = machineOf(att.Pane)
			hasMachine = true
			delivered = true
		}
		if att.ReadBack != nil && att.ReadBack.Submitted != nil && !att.ReadBack.Submitted.IsZero() {
			eventAt = *att.ReadBack.Submitted
			delivered = true
		} else if !att.At.IsZero() {
			eventAt = att.At
			delivered = true
		}
	}
	if r := t.Receipt; r != nil && r.Target == target {
		if pane == "" && r.PaneID != "" {
			pane = r.PaneID
		}
		if !hasMachine && (r.Machine != "" || r.PaneID != "") {
			if r.Machine != "" {
				machine = r.Machine
				hasMachine = true
			} else if r.PaneID != "" {
				machine = machineOf(r.PaneID)
				hasMachine = true
			}
		}
		if eventAt.IsZero() {
			// Confirmation and settlement can arrive after the session stops.
			for _, ts := range []*time.Time{r.Submitted, r.Started} {
				if ts != nil && !ts.IsZero() {
					eventAt = *ts
					break
				}
			}
		}
		if r.Confirmed != nil || r.Submitted != nil || r.Started != nil || r.PaneID != "" {
			delivered = true
		}
	}
	if eventAt.IsZero() && !t.FirstDeliveryAttemptAt.IsZero() {
		eventAt = t.FirstDeliveryAttemptAt
		delivered = true
	}
	if eventAt.IsZero() {
		eventAt = t.At
	}
	if !delivered && t.Status == "delivered" {
		delivered = true
	}
	if t.Status == "ignored" && !hasAttempt && t.FirstDeliveryAttemptAt.IsZero() {
		delivered = false
	}
	return eventAt, pane, machine, hasMachine, delivered
}

// externalTriggerMatchesWorkerGeneration reports whether an external/draft
// trigger can be attributed to the specific worker instance w (rather than an
// earlier generation that happened to share the same worker name).
func externalTriggerMatchesWorkerGeneration(t *Trigger, target string, w *Worker, fromReport bool) bool {
	if t == nil || w == nil {
		return false
	}
	eventAt, pane, machine, hasMachine, delivered := externalTriggerEventMeta(t, target, fromReport)
	if !delivered {
		return false
	}
	if hasMachine && machine != w.Machine {
		return false
	}
	if pane != "" && w.PaneID != "" && pane != w.PaneID {
		return false
	}
	if !w.CreatedAt.IsZero() {
		if eventAt.IsZero() {
			return pane != "" && w.PaneID != "" && pane == w.PaneID
		}
		if eventAt.Before(w.CreatedAt) {
			return false
		}
	} else if eventAt.IsZero() {
		return false
	}
	if !w.EndedAt.IsZero() && !eventAt.IsZero() && eventAt.After(w.EndedAt.Add(time.Minute)) {
		return false
	}
	return true
}

// resolveHistoricalLifecycleKeyForExternalTrigger attempts to resolve an
// unambiguous historical owned session in session_lifecycle for an older
// generation of target whose worker row has been replaced or removed.
func resolveHistoricalLifecycleKeyForExternalTrigger(db *sql.DB, history map[string]*Ended, target string, eventAt time.Time, machine string, hasMachine bool, currentWorker *Worker) string {
	if len(history) == 0 || eventAt.IsZero() {
		return ""
	}
	rows, err := db.Query(`SELECT key, machine, stopped FROM session_lifecycle WHERE owned = 1 AND name = ? AND stopped >= ?`,
		target, eventAt.UnixMilli())
	if err != nil {
		return ""
	}
	defer rows.Close()

	currentKeys := map[string]bool{}
	var upperBoundMS int64
	if currentWorker != nil {
		for _, k := range workerSearchSessionKeys(currentWorker) {
			currentKeys[k] = true
		}
		if !currentWorker.CreatedAt.IsZero() {
			upperBoundMS = currentWorker.CreatedAt.UnixMilli()
		}
	}

	var matched string
	for rows.Next() {
		var key, rowMachine string
		var stopped int64
		if rows.Scan(&key, &rowMachine, &stopped) != nil || key == "" {
			continue
		}
		if hasMachine && rowMachine != machine {
			continue
		}
		if upperBoundMS > 0 && stopped > upperBoundMS {
			continue
		}
		if currentKeys[key] {
			continue
		}
		// A stop time alone cannot establish that the session existed at delivery.
		ended := history[key]
		if ended == nil || ended.Name != target || ended.WorkerCreatedAt.IsZero() || eventAt.Before(ended.WorkerCreatedAt) {
			continue
		}
		if matched != "" && matched != key {
			return "" // ambiguous across multiple older generations
		}
		matched = key
	}
	return matched
}

func externalSubscribedWorkers(st *State) map[string]bool {
	if st == nil || len(st.Threads) == 0 {
		return nil
	}
	var out map[string]bool
	for id, th := range st.Threads {
		if th == nil || !isExternalOrDraftThread(id) || len(th.Subscribers) == 0 {
			continue
		}
		ensureMap(&out)
		for _, sub := range th.Subscribers {
			if sub != "" {
				out[sub] = true
			}
		}
	}
	return out
}

// loadSearchExcludedSessions loads durable session-level search exclusions and,
// on upgrade from older DBs (before searchExcludedBackfillKVKey is recorded),
// backfills SearchExcluded and search_session_excluded from live external
// subscriptions, inherent worker flags, and generation-matched historical
// external/draft triggers. Errors are non-fatal so Hub startup is never blocked.
func loadSearchExcludedSessions(db *sql.DB, st *State, kv map[string]string) error {
	ensureMap(&st.ExcludedSessions)
	persisted := map[string]bool{}
	if rows, err := db.Query(`SELECT session_key FROM search_session_excluded`); err == nil {
		for rows.Next() {
			var k string
			if rows.Scan(&k) == nil && k != "" {
				st.ExcludedSessions[k] = true
				persisted[k] = true
			}
		}
		rows.Close()
	} else {
		return err
	}

	dirtyWorkers := map[string]*Worker{}
	newKeys := map[string]bool{}
	recordKey := func(k string) {
		if k == "" {
			return
		}
		st.ExcludedSessions[k] = true
		if !persisted[k] {
			newKeys[k] = true
		}
	}
	markExcluded := func(w *Worker) {
		if w == nil {
			return
		}
		if !w.SearchExcluded {
			w.SearchExcluded = true
			dirtyWorkers[w.Name] = w
		}
		for _, k := range workerSearchSessionKeys(w) {
			recordKey(k)
		}
	}

	for id, th := range st.Threads {
		if th == nil || !isExternalOrDraftThread(id) {
			continue
		}
		for _, sub := range th.Subscribers {
			markExcluded(st.Workers[sub])
		}
	}
	for _, w := range st.Workers {
		if w == nil {
			continue
		}
		if workerInherentlySearchExcluded(w) {
			markExcluded(w)
			continue
		}
		for _, k := range workerSearchSessionKeys(w) {
			if st.ExcludedSessions[k] {
				markExcluded(w)
				break
			}
		}
	}

	needBackfill := kv[searchExcludedBackfillKVKey] != "1"
	if needBackfill {
		var endedSessions []*Ended
		if raw := kv["ended_sessions"]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &endedSessions); err != nil {
				return fmt.Errorf("read ended sessions for search exclusion backfill: %w", err)
			}
		}
		history := make(map[string]*Ended, len(endedSessions))
		for _, ended := range endedSessions {
			if ended != nil {
				history[sessionKey(ended.Machine, externalKinds[ended.Kind], ended.Session)] = ended
			}
		}

		rows, err := db.Query(`SELECT data FROM triggers
			WHERE thread LIKE 'ext:%'
			   OR thread LIKE 'draft:%'
			   OR source LIKE 'ext:%'
			   OR source IN ('inbox:draft', 'inbox:draft_result')
			   OR (json_valid(data) AND (
			       COALESCE(data->>'$.watch_origin_thread', '') LIKE 'ext:%'
			    OR COALESCE(data->>'$.watch_origin_source', '') LIKE 'ext:%'
			    OR COALESCE(data->>'$.lark_request_trigger', '') != ''
			   ))`)
		if err != nil {
			return err
		}
		var histTriggers []Trigger
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) != nil {
				continue
			}
			var t Trigger
			if json.Unmarshal([]byte(raw), &t) != nil {
				continue
			}
			if !isExternalOrDraftTrigger(&t) {
				continue
			}
			histTriggers = append(histTriggers, t)
		}
		rows.Close()

		attributeTarget := func(t *Trigger, target string, fromReport bool) {
			if target == "" || target == routerName {
				return
			}
			w := st.Workers[target]
			if externalTriggerMatchesWorkerGeneration(t, target, w, fromReport) {
				markExcluded(w)
				return
			}
			eventAt, _, machine, hasMachine, delivered := externalTriggerEventMeta(t, target, fromReport)
			if !delivered {
				return
			}
			if histKey := resolveHistoricalLifecycleKeyForExternalTrigger(db, history, target, eventAt, machine, hasMachine, w); histKey != "" {
				recordKey(histKey)
			}
		}

		for i := range histTriggers {
			t := &histTriggers[i]
			targets := map[string]bool{}
			for _, target := range t.Targets {
				targets[target] = true
			}
			for target := range t.Deliveries {
				targets[target] = true
			}
			if r := t.Receipt; r != nil && (r.Submitted != nil || r.Started != nil || r.PaneID != "") {
				targets[r.Target] = true
			}
			for target := range targets {
				attributeTarget(t, target, false)
			}
			if t.Source == "worker" && t.LarkRequestTrigger != "" && t.From != "" && t.From != routerName {
				attributeTarget(t, t.From, true)
			}
		}
	}

	if !needBackfill && len(dirtyWorkers) == 0 && len(newKeys) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nowMS := time.Now().UnixMilli()
	for _, w := range dirtyWorkers {
		if err := writeWorker(tx, w); err != nil {
			return err
		}
	}
	if len(newKeys) > 0 {
		keys := make([]string, 0, len(newKeys))
		for k := range newKeys {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if err := writeSearchExcludedSessionKeysTx(tx, keys, nowMS); err != nil {
			return err
		}
	}
	if needBackfill {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, searchExcludedBackfillKVKey, "1"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// saveState upserts the in-memory working set in one transaction.
func saveState(db *sql.DB, st *State, deletedTimers []string) error {
	return saveStateWithKV(db, st, deletedTimers, nil)
}

// saveStateWithKV upserts state and any extra kv entries in one atomic transaction.
func saveStateWithKV(db *sql.DB, st *State, deletedTimers []string, extraKV map[string]string) error {
	return saveStateWithKVAndSearchCache(db, st, deletedTimers, extraKV, nil)
}

func saveStateWithKVAndSearchCache(db *sql.DB, st *State, deletedTimers []string, extraKV map[string]string, searchHashes map[string]string, autoChanges ...*autoPickChanges) error {
	return saveStateTransaction(db, st, deletedTimers, extraKV, searchHashes, nil, autoChanges...)
}

func saveStateTransaction(db *sql.DB, st *State, deletedTimers []string, extraKV map[string]string, searchHashes map[string]string, delta *stateSaveDelta, autoChanges ...*autoPickChanges) error {
	if len(autoChanges) > 1 {
		return fmt.Errorf("save state accepts at most one auto-pick change set")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := delta.observeDatabaseWrites(tx); err != nil {
		return err
	}
	put := func(q string, args ...any) {
		if err == nil {
			_, err = tx.Exec(q, args...)
		}
	}
	putKV := func(k, v string) {
		put(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v WHERE kv.v IS NOT excluded.v`, k, v)
	}
	js := func(v any) string {
		if err != nil {
			return ""
		}
		var b []byte
		b, err = json.Marshal(v)
		return string(b)
	}

	pinnedSet := make(map[string]bool, len(st.Pinned))
	for _, id := range st.Pinned {
		if id != "" {
			pinnedSet[id] = true
		}
	}
	var nextSearch map[string]string
	var deletedSearch []string
	if searchHashes != nil {
		nextSearch = map[string]string{}
	}
	indexDoc := func(d searchDoc) {
		if err != nil || d.DocID == "" {
			return
		}
		if searchHashes != nil && searchHashes[d.DocID] == d.Hash {
			return
		}
		if err = upsertSearchDoc(tx, d); err == nil && nextSearch != nil {
			nextSearch[d.DocID] = d.Hash
		}
	}
	dropDoc := func(docID string) bool {
		if err != nil || docID == "" {
			return false
		}
		var deleted bool
		deleted, err = deleteSearchDoc(tx, docID)
		if err == nil && searchHashes != nil {
			deletedSearch = append(deletedSearch, docID)
		}
		return err == nil && deleted
	}

	err = writeStateSeq(tx, st.Seq)
	putKV("chat_revision", strconv.Itoa(st.ChatRevision))
	putKV("settings", js(st.Settings))
	putKV(dispatchFailoverPolicyKVKey, js(st.Settings.DispatchFailover))
	putKV("retired_routers", js(st.retiredRouters))
	putKV("policies", js(st.Policies))
	dismissed := make([]string, 0, len(st.Dismissed))
	for id, on := range st.Dismissed {
		if on && id != "" {
			dismissed = append(dismissed, id)
		}
	}
	sort.Slice(dismissed, func(i, j int) bool {
		ni, nj := idNum(dismissed[i]), idNum(dismissed[j])
		if ni != nj {
			return ni < nj
		}
		return dismissed[i] < dismissed[j]
	})
	putKV("dismissed", js(dismissed))
	mutedAsks := st.MutedAsks
	ensureMap(&mutedAsks)
	putKV("muted_asks", js(mutedAsks))
	pinned := st.Pinned
	if pinned == nil {
		pinned = []string{}
	}
	if len(pinned) > maxPinned {
		pinned = pinned[len(pinned)-maxPinned:]
	}
	putKV("pinned", js(pinned))
	pinAuto := map[string]bool{}
	for _, id := range pinned {
		if st.PinAuto[id] {
			pinAuto[id] = true
		}
	}
	putKV("pin_auto", js(pinAuto))
	putKV(deferredPendingKey, js(st.Deferred))
	held := st.Held
	if held == nil {
		held = []string{}
	}
	putKV("held", js(held))
	putKV("reminded_at", js(st.RemindedAt))
	if len(extraKV) > 0 {
		keys := make([]string, 0, len(extraKV))
		for k := range extraKV {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if extraKV[k] == "" {
				put(`DELETE FROM kv WHERE k=?`, k)
			} else {
				putKV(k, extraKV[k])
			}
		}
	}
	for _, t := range st.Triggers {
		if err == nil && delta.writes("triggers", t.ID) {
			err = writeTrigger(tx, t)
		}
	}
	for _, th := range st.Threads {
		if err == nil && delta.writes("threads", th.ID) {
			err = writeThread(tx, th)
		}
	}
	extSubs := externalSubscribedWorkers(st)
	var writtenExcluded []string
	for _, w := range st.Workers {
		if err == nil && delta.writes("workers", w.Name) {
			err = writeWorker(tx, w)
			if err == nil && (workerInherentlySearchExcluded(w) || extSubs[w.Name]) {
				keys := workerSearchSessionKeys(w)
				if !workerInherentlySearchExcluded(w) && len(keys) > 0 {
					err = writeSearchExcludedSessionKeysTx(tx, keys, time.Now().UnixMilli())
				}
				if err == nil && len(keys) > 0 {
					writtenExcluded = append(writtenExcluded, keys...)
				}
			}
		}
	}
	for key, wt := range st.ManagedWorktrees {
		if err == nil && delta.writes("managed_worktrees", key) {
			err = writeManagedWorktree(tx, wt)
		}
	}
	for _, e := range st.Entries {
		if err == nil && delta.writes("entries", e.ID) {
			err = writeEntry(tx, e)
		}
	}

	reconcileTopics := map[string]bool{}
	reconcileFiles := map[string]bool{}
	// reconcileTopicRaw holds the unmodified topic strings paired with the
	// cleaned keys above, letting the reconcile query filter on exact stored
	// values instead of scanning every entry.
	reconcileTopicRaw := []string{}
	for _, e := range st.Entries {
		if err == nil && e.ID != "" && !searchEntryIndexable(e) {
			write := delta.writes("entries", e.ID)
			if e.Removed && (write || searchHashes["entry:"+e.ID] != "") && dropDoc("entry:"+e.ID) {
				// A removed entry stays in the in-memory working set until
				// pruned. Only the flush that actually deletes its search
				// doc may trigger aggregate reconciliation; later flushes
				// have nothing to reconcile and must not rescan history.
				if key := strings.ToLower(cleanTopic(e.Topic)); key != "" {
					reconcileTopics[key] = true
					reconcileTopicRaw = append(reconcileTopicRaw, e.Topic)
				}
				for _, p := range entryFilePaths(e) {
					reconcileFiles[p] = true
				}
			}
		}
	}

	fullIndex := delta == nil || searchHashes == nil
	topicDocs := searchDocsForTopics(st)
	neededTopics := map[string]bool{}
	addTopic := func(t string) {
		if k := strings.ToLower(cleanTopic(t)); k != "" {
			neededTopics[k] = true
		}
	}
	for k := range reconcileTopics {
		neededTopics[k] = true
	}
	touchedFiles := map[string]bool{}
	if fullIndex {
		for _, d := range topicDocs {
			addTopic(d.Title)
		}
		for _, w := range st.Workers {
			if w != nil {
				addTopic(w.Topic)
			}
		}
		for _, e := range st.Entries {
			if searchEntryIndexable(e) {
				addTopic(e.Topic)
			}
		}
	} else {
		for _, d := range topicDocs {
			if searchHashes[d.DocID] == "" {
				addTopic(d.Title)
			}
		}
		for _, w := range st.Workers {
			if w == nil {
				continue
			}
			write := delta.writes("workers", w.Name)
			if write {
				if prev, ok := delta.previous.rows[stateRowKey{"workers", w.Name}]; ok {
					if pw, ok := prev.value.(*Worker); ok && pw != nil {
						addTopic(pw.Topic)
					}
				}
			}
			if write || searchHashes["worker:"+w.Name] == "" {
				addTopic(w.Topic)
			}
		}
		sources := searchEntryFiles{}
		for _, e := range st.Entries {
			if e == nil || e.ID == "" {
				continue
			}
			write := delta.writes("entries", e.ID)
			if write {
				if prev, ok := delta.previous.rows[stateRowKey{"entries", e.ID}]; ok {
					if pe, ok := prev.value.(*Entry); ok && pe != nil {
						addTopic(pe.Topic)
					}
				}
			}
			if !searchEntryIndexable(e) {
				continue
			}
			pinChanged := delta.previous.pinned[e.ID] != delta.next.pinned[e.ID]
			entryUncached := searchHashes["entry:"+e.ID] == ""
			fileUncached := false
			files := delta.entryFiles(e)
			if len(files) > 0 {
				sources[e] = files
			}
			for _, fd := range files {
				if searchHashes[fd.DocID] == "" {
					fileUncached = true
					break
				}
			}
			if write || pinChanged || entryUncached || fileUncached {
				addTopic(e.Topic)
				for _, fd := range files {
					touchedFiles[fd.DocID] = true
				}
			}
		}
		sources.expand(neededTopics, touchedFiles)
	}

	var projResolver searchProjectResolver
	if err == nil && (len(neededTopics) > 0 || len(reconcileFiles) > 0) {
		projResolver, err = loadSearchProjectResolverTopicsTx(tx, st, neededTopics)
	}
	if err == nil {
		for _, d := range topicDocs {
			k := topicKey(d.Title)
			if !fullIndex && k != "" && !neededTopics[k] && searchHashes[d.DocID] != "" {
				continue
			}
			p := projResolver.forTopic(d.Title)
			if d.Project != p {
				d.Project = p
				d = d.withHash()
			}
			indexDoc(d)
		}
	}
	for _, th := range st.Threads {
		if err == nil {
			indexDoc(delta.searchDoc("threads", th.ID, func() searchDoc { return searchDocForThread(th) }))
		}
	}
	for _, w := range st.Workers {
		if err == nil {
			k := topicKey(w.Topic)
			if !fullIndex && k != "" && !neededTopics[k] && !delta.writes("workers", w.Name) && searchHashes["worker:"+w.Name] != "" {
				continue
			}
			wd := delta.searchDoc("workers", w.Name, func() searchDoc { return searchDocForWorker(w) })
			if wd.DocID != "" {
				p := projResolver.forWorker(w)
				if wd.Project != p {
					wd.Project = p
					wd = wd.withHash()
				}
			}
			indexDoc(wd)
		}
	}
	latestFiles := map[string]searchDoc{}
	for _, e := range st.Entries {
		if err == nil && searchEntryIndexable(e) {
			files := delta.entryFiles(e)
			if !fullIndex {
				k := topicKey(e.Topic)
				if !sharesSearchFile(files, touchedFiles) && !(k != "" && neededTopics[k]) && !delta.writes("entries", e.ID) && delta.previous.pinned[e.ID] == delta.next.pinned[e.ID] && searchHashes["entry:"+e.ID] != "" {
					continue
				}
			}
			proj := projResolver.forEntry(e)
			ed := delta.searchDoc("entries", e.ID, func() searchDoc { return searchDocForEntry(e, pinnedSet) })
			if ed.DocID != "" && ed.Project != proj {
				ed.Project = proj
				ed = ed.withHash()
			}
			indexDoc(ed)
			for _, fd := range files {
				if fd.Project != proj {
					fd.Project = proj
					fd = fd.withHash()
				}
				if cur, ok := latestFiles[fd.DocID]; !ok || fd.TS >= cur.TS {
					latestFiles[fd.DocID] = fd
				}
			}
		}
	}
	for _, fd := range latestFiles {
		indexDoc(fd)
	}
	if err == nil && (len(reconcileTopics) > 0 || len(reconcileFiles) > 0) {
		var reconciled map[string]string
		reconciled, err = reconcileDeletedSearchDocsTx(tx, reconcileTopics, reconcileFiles, reconcileTopicRaw, &projResolver)
		if err == nil && searchHashes != nil {
			for id, h := range reconciled {
				if h == "" {
					deletedSearch = append(deletedSearch, id)
					delete(nextSearch, id)
				} else {
					nextSearch[id] = h
				}
			}
		}
	}
	for _, t := range st.Timers {
		if err == nil && delta.writes("timers", t.ID) {
			err = writeTimerRow(tx, t)
		}
	}
	for _, id := range deletedTimers {
		put(`DELETE FROM timers WHERE id=?`, id)
	}
	var flushedExcluded []string
	if err == nil && len(st.pendingExcludedSessions) > 0 {
		flushedExcluded = make([]string, 0, len(st.pendingExcludedSessions))
		for k := range st.pendingExcludedSessions {
			flushedExcluded = append(flushedExcluded, k)
		}
		sort.Strings(flushedExcluded)
		err = writeSearchExcludedSessionKeysTx(tx, flushedExcluded, time.Now().UnixMilli())
	}
	if err != nil {
		return err
	}
	if delta != nil {
		if _, err := tx.Exec(`DELETE FROM state_save_changes`); err != nil {
			return err
		}
	}
	if len(autoChanges) == 1 {
		if err := autoChanges[0].writeTx(tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(writtenExcluded) > 0 || len(flushedExcluded) > 0 {
		ensureMap(&st.ExcludedSessions)
		for _, k := range writtenExcluded {
			if k != "" {
				st.ExcludedSessions[k] = true
			}
		}
		for _, k := range flushedExcluded {
			if k != "" {
				st.ExcludedSessions[k] = true
			}
			delete(st.pendingExcludedSessions, k)
		}
	}
	if searchHashes != nil {
		for _, id := range deletedSearch {
			delete(searchHashes, id)
		}
		for k, v := range nextSearch {
			searchHashes[k] = v
		}
	}
	return nil
}

func loadEntryByID(db *sql.DB, id string) *Entry {
	if db == nil || id == "" {
		return nil
	}
	var raw string
	if err := db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw); err != nil {
		return nil
	}
	var e Entry
	if json.Unmarshal([]byte(raw), &e) != nil {
		return nil
	}
	return &e
}

// threadHistory reads older triggers of a thread straight from the DB, for
// recall beyond the in-memory working set.
func threadHistory(db *sql.DB, thread string, before int64, limit int) ([]*Trigger, error) {
	var out []*Trigger
	err := loadRows(db, `SELECT data FROM triggers WHERE thread = ? AND n < ? ORDER BY n DESC LIMIT ?`,
		func(t *Trigger) { out = append(out, t) }, thread, before, limit)
	return out, err
}

// mainEntryPage seeks directly into each main-chat index range. The empty
// thread is the legacy representation of chat:main.
func mainEntryPage(db *sql.DB, cursor int64, newer, inclusive bool, limit int) ([]*Entry, error) {
	direction := "DESC"
	op := "<"
	if newer {
		direction, op = "ASC", ">"
		if inclusive {
			op = ">="
		}
	}
	seek := "SELECT data, n FROM entries WHERE thread = ? AND n " + op + " ? ORDER BY n " + direction + " LIMIT ?"
	query := "SELECT data FROM (SELECT * FROM (" + seek + ") UNION ALL SELECT * FROM (" + seek + ")) ORDER BY n " + direction + " LIMIT ?"
	entries := make([]*Entry, 0, limit)
	err := loadRows(db, query, func(e *Entry) { entries = append(entries, e) }, mainThread, cursor, limit, "", cursor, limit, limit)
	return entries, err
}

// threadEntries reads all stored entries of a thread from SQLite, newest first.
func threadEntries(db *sql.DB, thread string) []*Entry {
	var out []*Entry
	loadRows(db, `SELECT data FROM entries WHERE (thread = ? OR (? = 'chat:main' AND thread = '')) ORDER BY n DESC`,
		func(e *Entry) { out = append(out, e) }, thread, thread)
	return out
}

// loadAgentRuns restores the models agents were started with (Herdr.runs) and
// explicit in-session switch timestamps, persisting both atomically inside a
// single SQLite transaction so a write failure or crash cannot leave torn state.
func loadAgentRuns(db *sql.DB, h *Herdr) {
	if _, err := loadAgentRunsWithErr(db, h); err != nil {
		log.Printf("load agent runs: %v", err)
	}
}

func loadAgentRunsWithErr(db *sql.DB, h *Herdr) ([]string, error) {
	m := map[string][2]string{}
	runsUnreadable := false
	var warnings []string
	var raw string
	switch err := db.QueryRow(`SELECT v FROM kv WHERE k='agent_runs'`).Scan(&raw); {
	case err == nil:
		if decErr := json.Unmarshal([]byte(raw), &m); decErr != nil {
			log.Printf("db: unreadable kv \"agent_runs\" (preserving on disk): %v", decErr)
			runsUnreadable = true
			warnings = append(warnings, "kv:agent_runs")
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return nil, fmt.Errorf("read kv \"agent_runs\": %w", err)
	}

	sw := map[string][2]time.Time{}
	swUnreadable := false
	var rawSw string
	switch err := db.QueryRow(`SELECT v FROM kv WHERE k='agent_run_switches'`).Scan(&rawSw); {
	case err == nil:
		rawNanos := map[string][2]int64{}
		if decErr := json.Unmarshal([]byte(rawSw), &rawNanos); decErr != nil {
			log.Printf("db: unreadable kv \"agent_run_switches\" (preserving on disk): %v", decErr)
			swUnreadable = true
			warnings = append(warnings, "kv:agent_run_switches")
		} else {
			for k, ns := range rawNanos {
				var ts [2]time.Time
				if ns[0] > 0 {
					ts[0] = time.Unix(0, ns[0])
				}
				if ns[1] > 0 {
					ts[1] = time.Unix(0, ns[1])
				}
				if !ts[0].IsZero() || !ts[1].IsZero() {
					sw[k] = ts
				}
			}
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return nil, fmt.Errorf("read kv \"agent_run_switches\": %w", err)
	}

	h.LoadRunsWithSwitches(m, sw, func(runs map[string][2]string, switches map[string][2]time.Time) {
		if runsUnreadable || swUnreadable {
			log.Printf("save agent runs: refusing to overwrite unreadable kv")
			return
		}
		runsJSON, _ := json.Marshal(runs)
		out := make(map[string][2]int64, len(switches))
		for k, ts := range switches {
			var ns [2]int64
			if !ts[0].IsZero() {
				ns[0] = ts[0].UnixNano()
			}
			if !ts[1].IsZero() {
				ns[1] = ts[1].UnixNano()
			}
			if ns[0] > 0 || ns[1] > 0 {
				out[k] = ns
			}
		}
		swJSON, _ := json.Marshal(out)
		tx, err := db.Begin()
		if err != nil {
			log.Printf("save agent runs begin: %v", err)
			return
		}
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('agent_runs',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(runsJSON)); err != nil {
			_ = tx.Rollback()
			log.Printf("save agent runs: %v", err)
			return
		}
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('agent_run_switches',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(swJSON)); err != nil {
			_ = tx.Rollback()
			log.Printf("save agent run switches: %v", err)
			return
		}
		if err := tx.Commit(); err != nil {
			log.Printf("save agent runs commit: %v", err)
		}
	})
	return warnings, nil
}

// loadAgentNames restores the names Duomu gave its agents (see Herdr.named)
// and keeps them saved in the kv table.
func loadAgentNames(db *sql.DB, h *Herdr) {
	if _, err := loadAgentNamesWithErr(db, h); err != nil {
		log.Printf("load agent names: %v", err)
	}
}

func loadAgentNamesWithErr(db *sql.DB, h *Herdr) ([]string, error) {
	m := map[string]string{}
	namesUnreadable := false
	var warnings []string
	var raw string
	switch err := db.QueryRow(`SELECT v FROM kv WHERE k='agent_names'`).Scan(&raw); {
	case err == nil:
		if decErr := json.Unmarshal([]byte(raw), &m); decErr != nil {
			log.Printf("db: unreadable kv \"agent_names\" (preserving on disk): %v", decErr)
			namesUnreadable = true
			warnings = append(warnings, "kv:agent_names")
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return nil, fmt.Errorf("read kv \"agent_names\": %w", err)
	}
	h.LoadNames(m, func(m map[string]string) {
		if namesUnreadable {
			log.Printf("save agent names: refusing to overwrite unreadable kv \"agent_names\"")
			return
		}
		b, _ := json.Marshal(m)
		if _, err := db.Exec(`INSERT INTO kv(k,v) VALUES('agent_names',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b)); err != nil {
			log.Printf("save agent names: %v", err)
		}
	})
	return warnings, nil
}
