package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const sessionLifecyclePath = "/api/session-lifecycle"
const sessionPageSize = 20

type sessionLifecycle struct {
	Ended
	StoppedAt  time.Time `json:"stopped_at,omitzero"`
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	NativeAt   time.Time `json:"native_at,omitzero"`
	Surface    string    `json:"surface,omitempty"`
	AutoReason string    `json:"auto_reason,omitempty"`
	Owned      bool      `json:"owned,omitempty"`
	Version    int64     `json:"version"`
}

const sessionLifecycleSchema = `
CREATE TABLE IF NOT EXISTS session_lifecycle (
	key TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE, machine TEXT NOT NULL, kind TEXT NOT NULL,
	session TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '', surface TEXT NOT NULL DEFAULT '',
	stopped INTEGER NOT NULL DEFAULT 0, archived INTEGER NOT NULL DEFAULT 0,
	native INTEGER NOT NULL DEFAULT 0, owned INTEGER NOT NULL DEFAULT 0,
	version INTEGER NOT NULL DEFAULT 0, stop_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS session_lifecycle_stopped ON session_lifecycle(stopped DESC, id DESC)
	WHERE stopped > 0 AND archived = 0 AND native = 0;
CREATE INDEX IF NOT EXISTS session_lifecycle_archive ON session_lifecycle(max(archived, native) DESC, id DESC)
	WHERE archived > 0 OR native > 0;
`

func sessionKey(machine, kind, session string) string { return machine + "|" + kind + "|" + session }

func splitSessionKey(key string) (machine, kind, session string, ok bool) {
	parts := strings.SplitN(key, "|", 3)
	if len(parts) != 3 || externalKinds[parts[1]] == "" || !validLifecycleSession(parts[2]) {
		return "", "", "", false
	}
	return parts[0], externalKinds[parts[1]], parts[2], true
}

func validLifecycleSession(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsAny(id, "/\\*?[]|@!\x00")
}

func lifecycleID(key string) string {
	hash := sha256.Sum256([]byte(key))
	return "s-" + hex.EncodeToString(hash[:16])
}

type lifecycleExec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func writeLocalArchive(ctx context.Context, db lifecycleExec, key string, archive *sessionArchive, at int64) error {
	machine, kind, session, ok := splitSessionKey(key)
	if !ok {
		return errors.New("无法识别这个会话")
	}
	var info sessionArchive
	if archive != nil {
		info = *archive
	}
	_, err := db.ExecContext(ctx, `INSERT INTO session_lifecycle
		(key,id,machine,kind,session,title,cwd,surface,archived,version)
		VALUES (?,?,?,?,?,?,?,?,?,1)
		ON CONFLICT(key) DO UPDATE SET archived=excluded.archived, version=version+1,
			title=COALESCE(NULLIF(excluded.title,''),title), cwd=COALESCE(NULLIF(excluded.cwd,''),cwd),
			surface=COALESCE(NULLIF(excluded.surface,''),surface)`,
		key, lifecycleID(key), machine, kind, session, info.Name, info.Cwd, info.Surface, at)
	return err
}

func migrateSessionLifecycle(db *sql.DB) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done string
	var hasReason int
	if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info('session_lifecycle') WHERE name='stop_reason'`).Scan(&hasReason); err != nil {
		return err
	}
	if hasReason == 0 {
		if _, err := tx.Exec(`ALTER TABLE session_lifecycle ADD COLUMN stop_reason TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	err = tx.QueryRow(`SELECT v FROM kv WHERE k='session_lifecycle_migrated'`).Scan(&done)
	if err == nil {
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var raw string
	if err := tx.QueryRow(`SELECT v FROM kv WHERE k='session_marks'`).Scan(&raw); err == nil {
		var old map[string]*sessionMark
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			log.Printf("read legacy archive marks: %v", err)
		}
		for key, mark := range old {
			_, _, _, valid := splitSessionKey(key)
			if valid && mark != nil && (mark.CollieArchived || mark.Archived) {
				if err := writeLocalArchive(ctx, tx, key, mark.Archive, max(1, mark.At.UnixMilli())); err != nil {
					return err
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.QueryRow(`SELECT v FROM kv WHERE k='ended_sessions'`).Scan(&raw); err == nil {
		var old []*Ended
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			log.Printf("read legacy stopped sessions: %v", err)
		}
		for _, ended := range old {
			if ended != nil {
				if err := writeStopped(ctx, tx, ended); err != nil {
					return err
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES ('session_lifecycle_migrated','1')`); err != nil {
		return err
	}
	return tx.Commit()
}

func writeStopped(ctx context.Context, db lifecycleExec, e *Ended) error {
	if e.isRouter() || !validLifecycleSession(e.Session) || externalKinds[e.Kind] == "" || e.Ended.IsZero() {
		return nil
	}
	key := sessionKey(e.Machine, externalKinds[e.Kind], e.Session)
	_, err := db.ExecContext(ctx, `INSERT INTO session_lifecycle
		(key,id,machine,kind,session,name,title,cwd,surface,stopped,owned,stop_reason)
		VALUES (?,?,?,?,?,?,?,?,'cli',?,?,?)
		ON CONFLICT(key) DO UPDATE SET
			stopped=CASE WHEN stopped>0 THEN min(stopped,excluded.stopped) ELSE excluded.stopped END,
			name=excluded.name,
			title=COALESCE(NULLIF(excluded.title,''),title), cwd=COALESCE(NULLIF(excluded.cwd,''),cwd),
			owned=max(owned,excluded.owned),
			stop_reason=COALESCE(NULLIF(excluded.stop_reason,''),stop_reason)`,
		key, lifecycleID(key), e.Machine, externalKinds[e.Kind], e.Session, e.Name, e.Title, e.Cwd, e.Ended.UnixMilli(), e.WorkerOwned, e.StopReason)
	return err
}

func (s *Server) recordStopped(e *Ended) {
	curSup := s.currentSuper()
	if curSup == nil {
		return
	}
	curSup.forgetCacheSession(e.Machine, e.Session)
	if err := writeStopped(context.Background(), curSup.db, e); err != nil {
		log.Printf("record stopped session: %v", err)
		return
	}
	s.lifecycleVersion.Add(1)
}

func (s *Server) recordSessionRunning(kind, machine, session string) {
	curSup := s.currentSuper()
	if curSup == nil {
		return
	}
	result, err := curSup.db.Exec(`UPDATE session_lifecycle SET stopped=0, stop_reason='' WHERE key=? AND stopped>0`, sessionKey(machine, kind, session))
	if err != nil {
		log.Printf("record running session: %v", err)
		return
	}
	if n, err := result.RowsAffected(); err == nil && n > 0 {
		// The session is live again: drop the tail from its previous stop so a
		// later non-managed exit cannot leave a stale tail behind.
		s.deleteTerminalTail(sessionKey(machine, kind, session))
		s.lifecycleVersion.Add(1)
	}
}

func lifecycleTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

const lifecycleColumns = `id,machine,kind,session,name,title,cwd,surface,stopped,archived,native,owned,version,stop_reason,
	COALESCE((SELECT a.reason FROM session_auto_archive a WHERE a.key=session_lifecycle.key
		AND a.version=session_lifecycle.version AND session_lifecycle.archived>0), ''),
	COALESCE((SELECT t.captured_at FROM terminal_tails t WHERE t.session_key=session_lifecycle.key), 0),
	COALESCE((SELECT t.reason FROM terminal_tails t WHERE t.session_key=session_lifecycle.key), ''),
	COALESCE((SELECT t.lines FROM terminal_tails t WHERE t.session_key=session_lifecycle.key), 0)`

type lifecycleScanner interface{ Scan(...any) error }

func scanLifecycle(row lifecycleScanner) (sessionLifecycle, error) {
	var entry sessionLifecycle
	var stopped, archived, native, tailCaptured int64
	err := row.Scan(&entry.ID, &entry.Machine, &entry.Kind, &entry.Session, &entry.Name, &entry.Title,
		&entry.Cwd, &entry.Surface, &stopped, &archived, &native, &entry.Owned, &entry.Version, &entry.StopReason, &entry.AutoReason,
		&tailCaptured, &entry.TailReason, &entry.TailLines)
	entry.StoppedAt, entry.ArchivedAt, entry.NativeAt = lifecycleTime(stopped), lifecycleTime(archived), lifecycleTime(native)
	entry.Ended.Ended = lifecycleTime(max(stopped, archived, native))
	entry.TailCapturedAt = lifecycleTime(tailCaptured)
	if machine, hub, found := strings.Cut(entry.Machine, "~"); found {
		entry.Machine = machine + "!" + hub
	}
	return entry, err
}

func writeLifecycleError(w http.ResponseWriter, err error) {
	log.Printf("session lifecycle: %v", err)
	writeJSON(w, 500, map[string]string{"error": "读取会话状态失败"})
}

func (s *Server) listLifecycle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var at, test string
	switch q.Get("group") {
	case "stopped":
		at, test = "stopped", "stopped > 0 AND archived = 0 AND native = 0"
	case "archived":
		at, test = "max(archived,native)", "(archived > 0 OR native > 0)"
		s.refreshNativeArchiveInventory(r.Context())
	default:
		writeJSON(w, 400, map[string]string{"error": "无法识别会话分组"})
		return
	}
	where := test
	args := []any{}
	if kind := q.Get("kind"); kind != "" {
		where += " AND kind=?"
		args = append(args, kind)
	}
	if before := q.Get("before"); before != "" {
		stamp, id, found := strings.Cut(before, ":")
		ms, err := strconv.ParseInt(stamp, 10, 64)
		if !found || err != nil || !strings.HasPrefix(id, "s-") {
			writeJSON(w, 400, map[string]string{"error": "无效的分页位置"})
			return
		}
		where += " AND (" + at + ",id)<(?,?)"
		args = append(args, ms, id)
	}
	limit := sessionPageSize
	if n, err := strconv.Atoi(q.Get("limit")); err == nil {
		limit = min(200, max(sessionPageSize, n))
	}
	rows, err := s.currentSuper().db.QueryContext(r.Context(), `SELECT `+lifecycleColumns+` FROM session_lifecycle WHERE `+where+
		` ORDER BY `+at+` DESC,id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		writeLifecycleError(w, err)
		return
	}
	defer rows.Close()
	list := make([]sessionLifecycle, 0, limit+1)
	for rows.Next() {
		entry, err := scanLifecycle(rows)
		if err != nil {
			writeLifecycleError(w, err)
			return
		}
		list = append(list, entry)
	}
	if err := rows.Err(); err != nil {
		writeLifecycleError(w, err)
		return
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		t := last.StoppedAt
		if q.Get("group") == "archived" {
			t = last.ArchivedAt
			if last.NativeAt.After(t) {
				t = last.NativeAt
			}
		}
		next = strconv.FormatInt(t.UnixMilli(), 10) + ":" + last.ID
	}
	writeJSON(w, 200, map[string]any{"sessions": list, "next": next})
}

func (s *Server) lifecycleCounts(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	var stopped, archived, all int
	err := s.currentSuper().db.QueryRowContext(r.Context(), `SELECT
		count(*) FILTER (WHERE stopped>0 AND archived=0 AND native=0 AND (?='' OR kind=?)),
		count(*) FILTER (WHERE (archived>0 OR native>0) AND (?='' OR kind=?)),
		count(*) FILTER (WHERE archived>0 OR native>0)
		FROM session_lifecycle`, kind, kind, kind, kind).Scan(&stopped, &archived, &all)
	if err != nil {
		if r.Context().Err() == nil {
			writeLifecycleError(w, err)
		}
		return
	}
	writeJSON(w, 200, map[string]int{"stopped": stopped, "archived": archived, "archived_total": all})
}

func (s *Server) getLifecycle(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	row := s.currentSuper().db.QueryRowContext(r.Context(), `SELECT `+lifecycleColumns+` FROM session_lifecycle WHERE id=?`, id)
	entry, err := scanLifecycle(row)
	if errors.Is(err, sql.ErrNoRows) {
		if fallback, ok := s.lookupSearchSessionRefLifecycle(r.Context(), id); ok {
			writeJSON(w, 200, fallback)
			return
		}
		writeJSON(w, 404, map[string]string{"error": "找不到这个会话"})
	} else if err != nil {
		writeLifecycleError(w, err)
	} else {
		writeJSON(w, 200, entry)
	}
}
