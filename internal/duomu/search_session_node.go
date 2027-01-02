package duomu

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
)

const (
	nodeSessionSearchPath        = "/api/node/search/sessions"
	nodeSessionSearchDeletePath  = "/api/node/search/sessions/delete"
	nodeSessionSearchHeader      = "X-Duomu-Session-Search"
	nodeSessionSearchErrorHeader = "X-Duomu-Session-Search-Error"
	nodeSessionSearchDBFilename  = "session_search.db"
	searchSessionDiskCacheTTL    = 60 * time.Second
	searchSessionDiskMetaMaxRead = 256 << 10
	searchSessionBgPacingDelay   = 5 * time.Millisecond
	nodeSearchBusyTimeoutMS      = 5000
	nodeSearchOpenMaxAttempts    = 12
	nodeSearchOpenRetryBase      = 15 * time.Millisecond
	nodeSearchOpenRetryMaxWait   = 200 * time.Millisecond
	nodeSearchOpenRetryBudget    = 5 * time.Second
	searchSessionBgCatchupDelay  = 250 * time.Millisecond
	searchSessionBgCatchupBatch  = 25
	searchSessionColdReadPaceN   = 16
	searchSessionColdReadDelay   = 2 * time.Millisecond
)

var (
	nodeSessionSearchTimeout        = 2500 * time.Millisecond
	nodeSessionSearchFanoutMaxLimit = 1000
)

type nodeSessionSearchRequest struct {
	sessionSearchRequest
	ExcludeKeys     []string           `json:"exclude_keys,omitempty"`
	NowMS           int64              `json:"now_ms,omitempty"`
	After           *searchKeysetBound `json:"after,omitempty"`
	IncludeMeta     bool               `json:"include_meta,omitempty"`
	KeysOnly        bool               `json:"keys_only,omitempty"`
	SessionsFilter  []string           `json:"sessions_filter,omitempty"`
	ExcludeSessions []string           `json:"exclude_sessions,omitempty"`
	MatchTier       string             `json:"match_tier,omitempty"`
}

type nodeSessionSearchDeleteRequest struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
}

func sanitizeSingleLineHeader(s string, maxLen int) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(strings.TrimSpace(s))
	if maxLen > 0 && len(s) > maxLen {
		s = s[:maxLen]
	}
	return s
}

func isSQLiteBusyOrLocked(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	primary := se.Code() & 0xff
	return primary == kbSQLiteCodeBusy || primary == kbSQLiteCodeLocked
}

func retryNodeSearchOpenBusy(fn func() error) error {
	deadline := time.Now().Add(nodeSearchOpenRetryBudget)
	delay := nodeSearchOpenRetryBase
	var lastErr error
	for attempt := 0; attempt < nodeSearchOpenMaxAttempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		if !isSQLiteBusyOrLocked(err) {
			return err
		}
		lastErr = err
		remaining := time.Until(deadline)
		if remaining <= 0 || attempt+1 >= nodeSearchOpenMaxAttempts {
			break
		}
		wait := delay + time.Duration(rand.Int64N(int64(delay/2)+1))
		if wait > nodeSearchOpenRetryMaxWait {
			wait = nodeSearchOpenRetryMaxWait
		}
		if wait > remaining {
			wait = remaining
		}
		time.Sleep(wait)
		delay *= 2
		if delay > nodeSearchOpenRetryMaxWait {
			delay = nodeSearchOpenRetryMaxWait
		}
	}
	return lastErr
}

// openNodeSearchDB opens a standalone lightweight SQLite FTS5 database on a
// Node so each computer indexes and searches its own transcripts locally
// without shipping transcript bodies to the Hub.
func openNodeSearchDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	dsn, err := sqliteFileDSN(path, fmt.Sprintf("_pragma=busy_timeout(%d)&_txlock=immediate", nodeSearchBusyTimeoutMS))
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var initPages int64
	if err := db.QueryRow(`PRAGMA page_count`).Scan(&initPages); err == nil && initPages == 0 {
		_, _ = db.Exec(`PRAGMA auto_vacuum=INCREMENTAL`)
	}
	if err := retryNodeSearchOpenBusy(func() error {
		var mode string
		if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
			return err
		}
		if strings.EqualFold(mode, "wal") {
			return nil
		}
		return db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode)
	}); err != nil {
		db.Close()
		return nil, err
	}
	if err := retryNodeSearchOpenBusy(func() error {
		_, err := db.Exec(`PRAGMA synchronous=NORMAL; PRAGMA journal_size_limit=16777216;`)
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	if err := retryNodeSearchOpenBusy(func() error {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(searchDocumentSchema); err != nil {
			return err
		}
		return tx.Commit()
	}); err != nil {
		db.Close()
		return nil, err
	}
	for _, migrate := range []func(*sql.DB) error{
		migrateSearchDocsRowID,
		migrateSearchFTSContentless,
		migrateSearchSessionState,
		migrateSearchDocsProject,
	} {
		if err := retryNodeSearchOpenBusy(func() error {
			return migrate(db)
		}); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

func (s *Server) sessionSearchIndexDB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.sessionIndexDB(s.getSessionIndexer())
}

func (s *Server) startNodeSessionSearchIndexer(ctx context.Context) {
	if s == nil || s.sessionSearchIndexDB() == nil {
		return
	}
	idx := s.getSessionIndexer()
	go func() {
		<-ctx.Done()
		idx.stop()
	}()
	s.startSessionSearchIndexer()
}

func (s *Server) stopSessionSearchIndexer() {
	if s == nil {
		return
	}
	<-s.getSessionIndexer().stop()
}

// deleteLocalSessionSearchIndex persistently tombstones a session and removes
// its local FTS5 docs and state inside one atomic SQLite transaction so it
// cannot resurrect on restart or background backfill even if raw files remain.
func (s *Server) deleteLocalSessionSearchIndex(kind, session string) error {
	if s == nil || session == "" {
		return nil
	}
	if k := externalKinds[kind]; k != "" {
		kind = k
	}
	if kind == "" {
		return nil
	}
	key := sessionKey("", kind, session)
	db := s.sessionSearchIndexDB()
	if db == nil {
		if s.node && s.sessionSearchInitErr != "" {
			return errSessionSearchUnavailable
		}
		return nil
	}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO search_session_deleted(session_key, deleted_at) VALUES (?, ?)`, key, time.Now().UnixMilli()); err != nil {
		return err
	}
	if err := deleteSessionSearchStateTx(ctx, tx, key); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.markSessionSearchDeleted(key)
	idx := s.getSessionIndexer()
	idx.candCacheMu.Lock()
	idx.candCacheAt = time.Time{}
	idx.candCacheMu.Unlock()
	idx.diskCacheMu.Lock()
	idx.diskCacheAt = time.Time{}
	idx.diskCacheMu.Unlock()
	idx.invalidateStatsCache()
	return nil
}

// recordSessionSearchDeleteTx writes the deletion tombstone, removes any local
// search docs/state/refs, and enqueues a remote delete outbox entry inside the
// caller's SQLite transaction so history deletion and search deletion commit
// or roll back atomically together.
func recordSessionSearchDeleteTx(ctx context.Context, tx *sql.Tx, machine, kind, session string, nowMS int64) (string, error) {
	if tx == nil || session == "" {
		return "", nil
	}
	if k := externalKinds[kind]; k != "" {
		kind = k
	}
	if kind == "" {
		return "", nil
	}
	key := sessionKey(machine, kind, session)
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO search_session_deleted(session_key, deleted_at) VALUES (?, ?)`, key, nowMS); err != nil {
		return "", err
	}
	if err := deleteSessionSearchStateTx(ctx, tx, key); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_session_refs WHERE session_key = ?`, key); err != nil {
		return "", err
	}
	if machine != "" {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO search_session_delete_outbox(session_key, machine, kind, session, created_at) VALUES (?, ?, ?, ?, ?)`,
			key, machine, kind, session, nowMS); err != nil {
			return "", err
		}
	}
	return key, nil
}

func (s *Server) afterSessionSearchDeleteCommitted(ctx context.Context, machine, kind, session, key string) {
	curSup := s.currentSuper()
	if s == nil || key == "" {
		return
	}
	if k := externalKinds[kind]; k != "" {
		kind = k
	}
	s.markSessionSearchDeleted(key)
	idx := s.getSessionIndexer()
	idx.candCacheMu.Lock()
	idx.candCacheAt = time.Time{}
	idx.candCacheMu.Unlock()
	idx.diskCacheMu.Lock()
	idx.diskCacheAt = time.Time{}
	idx.diskCacheMu.Unlock()
	idx.invalidateStatsCache()
	s.lifecycleVersion.Add(1)

	if machine != "" && curSup != nil && s.currentSuper().db != nil {
		rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := s.deliverNodeDeleteSessionSearch(rpcCtx, machine, kind, session); err == nil {
			_, _ = curSup.db.Exec(`DELETE FROM search_session_delete_outbox WHERE session_key = ?`, key)
		} else {
			log.Printf("search: remote delete queued in outbox for %s (%s): %v", machine, key, err)
		}
	}
}

// recordAndDeleteSessionSearch durably records a Hub-initiated history/session
// deletion (tombstone + local cleanup + remote outbox) and attempts immediate
// synchronous delivery to the owning node, retaining the outbox entry for retry
// on reconnect if the node is offline or fails to confirm.
func (s *Server) recordAndDeleteSessionSearch(ctx context.Context, machine, kind, session string) error {
	curSup := s.currentSuper()
	if s == nil || session == "" {
		return nil
	}
	if k := externalKinds[kind]; k != "" {
		kind = k
	}
	if kind == "" {
		return nil
	}
	if curSup == nil || s.currentSuper().db == nil {
		return nil
	}
	tx, err := curSup.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key, err := recordSessionSearchDeleteTx(ctx, tx, machine, kind, session, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.afterSessionSearchDeleteCommitted(ctx, machine, kind, session, key)
	return nil
}

func (s *Server) deliverNodeDeleteSessionSearch(ctx context.Context, machine, kind, session string) error {
	if s == nil || s.herdr == nil || machine == "" || session == "" {
		return errors.New("node unavailable")
	}
	m, err := s.herdr.machine(machine)
	if err != nil || m == nil || !m.Online || !m.sessionSearch || m.client == nil {
		return errors.New("node offline or unsupported")
	}
	return nodeJSON(ctx, m.client, http.MethodPost, nodeSessionSearchDeletePath, nodeSessionSearchDeleteRequest{
		Kind:    kind,
		Session: session,
	}, nil)
}

// drainNodeSearchDeleteOutbox delivers any durable remote session search
// deletions queued while machine was offline or unreachable, clearing each
// outbox row only after the node confirms HTTP 200.
func (s *Server) drainNodeSearchDeleteOutbox(machine string) {
	curSup := s.currentSuper()
	if s == nil || s.node || curSup == nil || s.currentSuper().db == nil || machine == "" {
		return
	}
	type pendingDel struct {
		key, kind, session string
	}
	rows, err := curSup.db.Query(`SELECT session_key, kind, session FROM search_session_delete_outbox WHERE machine = ?`, machine)
	if err != nil {
		return
	}
	var list []pendingDel
	for rows.Next() {
		var d pendingDel
		if rows.Scan(&d.key, &d.kind, &d.session) == nil && d.key != "" {
			list = append(list, d)
		}
	}
	rows.Close()
	for _, d := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := s.deliverNodeDeleteSessionSearch(ctx, machine, d.kind, d.session)
		cancel()
		if err != nil {
			log.Printf("search: outbox retry %s on %s failed: %v", d.key, machine, err)
			continue
		}
		_, _ = curSup.db.Exec(`DELETE FROM search_session_delete_outbox WHERE session_key = ?`, d.key)
	}
}

func (s *Server) nodeSearchSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.sessionSearchIndexDB() == nil {
		msg := "本地搜索索引未初始化"
		if s.sessionSearchInitErr != "" {
			msg = s.sessionSearchInitErr
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": msg,
			"code":  "session_search_unavailable",
		})
		return
	}
	var req nodeSessionSearchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的搜索请求"})
		return
	}
	var extraBlocked map[string]bool
	if len(req.ExcludeKeys) > 0 {
		extraBlocked = make(map[string]bool, len(req.ExcludeKeys))
		for _, k := range req.ExcludeKeys {
			if k != "" {
				extraBlocked[k] = true
			}
		}
	}
	resp, err := s.searchLocalSessionIndex(r.Context(), req.sessionSearchRequest, localSearchOptions{
		ExtraBlocked:    extraBlocked,
		TriggerRefresh:  !req.KeysOnly,
		NowMS:           req.NowMS,
		After:           req.After,
		IncludeMeta:     req.IncludeMeta,
		KeysOnly:        req.KeysOnly,
		SessionsFilter:  req.SessionsFilter,
		ExcludeSessions: req.ExcludeSessions,
		MatchTier:       req.MatchTier,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		if errors.Is(err, errSessionSearchUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "本地搜索索引不可用",
				"code":  "session_search_unavailable",
			})
			return
		}
		log.Printf("node search sessions: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索失败"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) nodeSearchSessionsDelete(w http.ResponseWriter, r *http.Request) {
	if s.sessionSearchIndexDB() == nil {
		msg := "本地搜索索引未初始化"
		if s.sessionSearchInitErr != "" {
			msg = s.sessionSearchInitErr
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": msg,
			"code":  "session_search_unavailable",
		})
		return
	}
	var req nodeSessionSearchDeleteRequest
	if !decode(w, r, &req) {
		return
	}
	if err := s.deleteLocalSessionSearchIndex(req.Kind, req.Session); err != nil {
		log.Printf("node delete session search index %s/%s: %v", req.Kind, req.Session, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "删除本地搜索索引失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) isRouterSessionDir(cwd string) bool {
	if cwd == "" {
		return false
	}
	if s.isWorkbenchRouterDir(cwd) {
		return true
	}
	if s.home != "" {
		for _, legacy := range []string{
			filepath.Join(s.home, ".duomu", "router"),
			filepath.Join(s.home, ".collie", "router"),
		} {
			if s.herdr.samePath("", cwd, legacy) {
				return true
			}
		}
	}
	return false
}

func (s *Server) claudeAliasRoots() []string {
	if s == nil {
		return nil
	}
	primary := filepath.Clean(claudeRoot(s.home))
	seen := map[string]bool{primary: true}
	var extra []string
	if snap, ok := s.aliases.get(""); ok {
		for _, a := range snap.rep.Aliases {
			if a.Kind != "claude" {
				continue
			}
			if raw := a.rawEnv["CLAUDE_CONFIG_DIR"]; raw != "" && !shellOnly(raw) {
				dir := filepath.Clean(expandTilde(raw, s.home))
				if !seen[dir] {
					seen[dir] = true
					extra = append(extra, dir)
				}
			}
		}
	}
	return extra
}

// findTranscriptFresh checks disk directly (bypassing the 10s negative/positive
// sessionLogCache) so reconciliation never misclassifies a recently deleted or
// moved transcript file.
func (s *Server) findTranscriptFresh(kind, session, cwd string) string {
	if s == nil || session == "" {
		return ""
	}
	if k := externalKinds[kind]; k != "" {
		kind = k
	}
	switch kind {
	case "claude":
		if !validSessionLogID(session) {
			return ""
		}
		roots := append([]string{filepath.Clean(claudeRoot(s.home))}, s.claudeAliasRoots()...)
		for _, root := range roots {
			if paths, _ := filepath.Glob(filepath.Join(root, "projects", "*", session+".jsonl")); len(paths) > 0 {
				if isFile(paths[0]) {
					return paths[0]
				}
			}
		}
		return ""
	case "codex":
		if !validSessionLogID(session) {
			return ""
		}
		for _, root := range s.codexRoots() {
			if p := findCodexSessionLog(root, session, time.Time{}); p != "" && isFile(p) {
				return p
			}
		}
		return ""
	case "agy":
		if p := s.agyLog(session); p != "" && isFile(p) {
			return p
		}
		return ""
	}
	return ""
}

// ---------------------------------------------------------------- local disk transcript discovery

type claudeDiskMeta struct {
	mod            time.Time
	size           int64
	cwd            string
	title          string
	created        time.Time
	nonInteractive bool
}

var claudeDiskMetaCache = struct {
	sync.Mutex
	m map[string]claudeDiskMeta
}{m: map[string]claudeDiskMeta{}}

func readClaudeDiskSessionMeta(path string, mod time.Time, size int64) (claudeDiskMeta, bool) {
	claudeDiskMetaCache.Lock()
	if m, ok := claudeDiskMetaCache.m[path]; ok && m.mod.Equal(mod) && m.size == size {
		claudeDiskMetaCache.Unlock()
		return m, false
	}
	claudeDiskMetaCache.Unlock()

	m := claudeDiskMeta{mod: mod, size: size}
	f, err := os.Open(path)
	if err != nil {
		return m, true
	}
	defer f.Close()
	tr := newTranscript(path, "claude")
	// LimitReader caps single-line allocation even on huge JSONL records.
	lr := io.LimitReader(f, searchSessionDiskMetaMaxRead)
	r := bufio.NewReaderSize(lr, 64<<10)
	for !m.nonInteractive && (m.cwd == "" || m.title == "") {
		line, err := r.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			break
		}
		if m.cwd == "" || m.created.IsZero() {
			var h struct {
				Cwd       string `json:"cwd"`
				Timestamp string `json:"timestamp"`
			}
			if json.Unmarshal(line, &h) == nil {
				if m.cwd == "" && h.Cwd != "" {
					m.cwd = h.Cwd
				}
				if m.created.IsZero() && h.Timestamp != "" {
					if t, perr := time.Parse(time.RFC3339Nano, h.Timestamp); perr == nil {
						m.created = t
					}
				}
			}
		}
		if m.title == "" && !m.nonInteractive {
			tr.line(line)
			for _, msg := range tr.msgs {
				if msg.Kind == "user" && strings.TrimSpace(msg.Text) != "" {
					var ep struct {
						Entrypoint string `json:"entrypoint"`
					}
					if json.Unmarshal(line, &ep) == nil && isNonInteractiveClaudeEntrypoint(ep.Entrypoint) {
						m.nonInteractive = true
					} else {
						m.title = messageTitle(msg.Text)
					}
					break
				}
			}
			tr.msgs = tr.msgs[:0]
		}
		if err != nil {
			break
		}
	}

	claudeDiskMetaCache.Lock()
	if len(claudeDiskMetaCache.m) > 4000 {
		claudeDiskMetaCache.m = map[string]claudeDiskMeta{}
	}
	claudeDiskMetaCache.m[path] = m
	claudeDiskMetaCache.Unlock()
	return m, true
}

type codexDiskMeta struct {
	mod   time.Time
	size  int64
	cwd   string
	title string
}

var codexDiskMetaCache = struct {
	sync.Mutex
	m map[string]codexDiskMeta
}{m: map[string]codexDiskMeta{}}

func readCodexDiskSessionMeta(path string, mod time.Time, size int64) (codexDiskMeta, bool) {
	if compressedCodex(path, "codex") {
		return codexDiskMeta{mod: mod, size: size}, false
	}
	codexDiskMetaCache.Lock()
	if m, ok := codexDiskMetaCache.m[path]; ok && m.mod.Equal(mod) && m.size == size {
		codexDiskMetaCache.Unlock()
		return m, false
	}
	codexDiskMetaCache.Unlock()

	m := codexDiskMeta{mod: mod, size: size}
	f, err := os.Open(path)
	if err != nil {
		return m, true
	}
	defer f.Close()
	tr := newTranscript(path, "codex")
	lr := io.LimitReader(f, 64<<10)
	r := bufio.NewReaderSize(lr, 64<<10)
	for m.cwd == "" || m.title == "" {
		line, err := r.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			break
		}
		if m.cwd == "" {
			var h struct {
				Type    string `json:"type"`
				Payload struct {
					Cwd string `json:"cwd"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &h) == nil && h.Type == "session_meta" && h.Payload.Cwd != "" {
				m.cwd = h.Payload.Cwd
			}
		}
		if m.title == "" {
			tr.line(line)
			for _, msg := range tr.msgs {
				if msg.Kind == "user" && strings.TrimSpace(msg.Text) != "" {
					m.title = messageTitle(msg.Text)
					break
				}
			}
			tr.msgs = tr.msgs[:0]
		}
		if err != nil {
			break
		}
	}

	codexDiskMetaCache.Lock()
	if len(codexDiskMetaCache.m) > 4000 {
		codexDiskMetaCache.m = map[string]codexDiskMeta{}
	}
	codexDiskMetaCache.m[path] = m
	codexDiskMetaCache.Unlock()
	return m, true
}

func (s *Server) paceColdDiskRead(ctx context.Context, idx *sessionSearchIndexer, coldReads *int) {
	*coldReads++
	if *coldReads%searchSessionColdReadPaceN != 0 {
		return
	}
	delay := searchSessionColdReadDelay
	if idx.fgBusy() {
		delay = 10 * time.Millisecond
	}
	select {
	case <-ctx.Done():
	case <-time.After(delay):
	}
}

func (s *Server) collectLocalDiskSessionCandidatesCached(ctx context.Context, idx *sessionSearchIndexer) ([]sessionIndexCandidate, map[string]bool) {
	now := time.Now()
	idx.diskCacheMu.Lock()
	if idx.diskCache != nil && now.Sub(idx.diskCacheAt) < searchSessionDiskCacheTTL {
		cached := append([]sessionIndexCandidate(nil), idx.diskCache...)
		inc := make(map[string]bool, len(idx.diskIncomplete))
		for k, v := range idx.diskIncomplete {
			inc[k] = v
		}
		idx.diskCacheMu.Unlock()
		return cached, inc
	}
	idx.diskCacheMu.Unlock()

	cands, inc := s.collectLocalDiskSessionCandidates(ctx, idx)
	if ctx.Err() == nil {
		idx.diskCacheMu.Lock()
		idx.diskCache = append([]sessionIndexCandidate(nil), cands...)
		idx.diskIncomplete = make(map[string]bool, len(inc))
		for k, v := range inc {
			idx.diskIncomplete[k] = v
		}
		idx.diskCacheAt = time.Now()
		idx.diskCacheMu.Unlock()
	}
	return cands, inc
}

// collectLocalDiskSessionCandidates enumerates all historical and archived
// transcripts on this computer across Claude Code, Codex, and Antigravity
// without 40-item or 30-day caps. incompleteKinds records any engine whose
// scan encountered read errors or cancellation so reconciliation skips it.
func (s *Server) collectLocalDiskSessionCandidates(ctx context.Context, idx *sessionSearchIndexer) ([]sessionIndexCandidate, map[string]bool) {
	incomplete := map[string]bool{}
	var out []sessionIndexCandidate
	if ctx.Err() == nil {
		c, ok := s.discoverClaudeDiskCandidates(ctx, idx)
		out = append(out, c...)
		if !ok {
			incomplete["claude"] = true
		}
	} else {
		incomplete["claude"] = true
	}
	if ctx.Err() == nil {
		c, ok := s.discoverCodexDiskCandidates(ctx, idx)
		out = append(out, c...)
		if !ok {
			incomplete["codex"] = true
		}
	} else {
		incomplete["codex"] = true
	}
	if ctx.Err() == nil {
		c, ok := s.discoverAgyDiskCandidates(ctx, idx)
		out = append(out, c...)
		if !ok {
			incomplete["agy"] = true
		}
	} else {
		incomplete["agy"] = true
	}
	return out, incomplete
}

func (s *Server) discoverClaudeDiskCandidates(ctx context.Context, idx *sessionSearchIndexer) ([]sessionIndexCandidate, bool) {
	complete := true
	type desktopMeta struct {
		title    string
		cwd      string
		archived bool
		activity int64
	}
	deskBySession := map[string]desktopMeta{}
	for _, dir := range s.claudeDesktopDirs() {
		files, _ := filepath.Glob(filepath.Join(dir, "claude-code-sessions", "*", "*", "local_*.json"))
		for _, f := range files {
			if ctx.Err() != nil {
				return nil, false
			}
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			var v claudeDesktopJSON
			if json.Unmarshal(b, &v) != nil || v.CliSessionID == "" {
				continue
			}
			deskBySession[v.CliSessionID] = desktopMeta{
				title:    v.Title,
				cwd:      v.Cwd,
				archived: v.Archived,
				activity: v.Activity,
			}
		}
	}

	roots := append([]string{filepath.Clean(claudeRoot(s.home))}, s.claudeAliasRoots()...)
	seen := map[string]bool{}
	var out []sessionIndexCandidate
	coldReads := 0
	for _, root := range roots {
		projectsDir := filepath.Join(root, "projects")
		projDirs, err := os.ReadDir(projectsDir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				complete = false
			}
			continue
		}
		for _, pd := range projDirs {
			if ctx.Err() != nil {
				return out, false
			}
			if !pd.IsDir() && pd.Type()&os.ModeSymlink == 0 {
				continue
			}
			subDir := filepath.Join(projectsDir, pd.Name())
			entries, err := os.ReadDir(subDir)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					complete = false
				}
				continue
			}
			for _, ent := range entries {
				if ctx.Err() != nil {
					return out, false
				}
				name := ent.Name()
				if !strings.HasSuffix(name, ".jsonl") {
					continue
				}
				id := strings.TrimSuffix(name, ".jsonl")
				if !conversationRe.MatchString(id) || seen[id] {
					continue
				}
				f := filepath.Join(subDir, name)
				fi, err := os.Stat(f)
				if err != nil {
					if !errors.Is(err, os.ErrNotExist) {
						complete = false
					}
					continue
				}
				if fi.IsDir() || fi.Size() == 0 {
					continue
				}
				meta, cold := readClaudeDiskSessionMeta(f, fi.ModTime(), fi.Size())
				if cold {
					s.paceColdDiskRead(ctx, idx, &coldReads)
				}
				if meta.nonInteractive {
					continue
				}
				dm := deskBySession[id]
				cwd := firstNonEmpty(meta.cwd, dm.cwd)
				title := firstNonEmpty(dm.title, meta.title)
				if s.isRouterSessionDir(cwd) || isWBAskPrompt(title) {
					continue
				}
				if idx.sup.blockedForSessionIndex("", "", id) {
					continue
				}
				seen[id] = true
				lastAt := fi.ModTime().UnixMilli()
				if dm.activity > lastAt {
					lastAt = dm.activity
				}
				key := sessionKey("", "claude", id)
				out = append(out, sessionIndexCandidate{
					SessionKey: key,
					Kind:       "claude",
					SessionID:  id,
					SourceType: "history",
					HistoryID:  lifecycleID(key),
					Title:      title,
					Cwd:        cwd,
					Path:       f,
					Format:     "claude",
					Ordinary:   true,
					Archived:   dm.archived,
					LastAt:     lastAt,
				})
			}
		}
	}
	return out, complete && ctx.Err() == nil
}

func (s *Server) discoverCodexDiskCandidates(ctx context.Context, idx *sessionSearchIndexer) ([]sessionIndexCandidate, bool) {
	complete := true
	type threadRow struct {
		title    string
		cwd      string
		rollout  string
		updated  int64
		archived bool
	}
	byID := map[string]threadRow{}
	if dbPath := s.codexStateDB(); dbPath != "" {
		if db, err := archiveReadDB(dbPath); err == nil {
			cols, cerr := archiveColumns(ctx, db, `SELECT name FROM pragma_table_info('threads')`)
			if cerr == nil && cols["id"] {
				titleParts := []string{}
				for _, col := range []string{"name", "title", "first_user_message"} {
					if cols[col] {
						titleParts = append(titleParts, "NULLIF("+col+",'')")
					}
				}
				titleExpr := "''"
				if len(titleParts) > 0 {
					titleExpr = "COALESCE(" + strings.Join(titleParts, ",") + ",'')"
				}
				cwdExpr := "''"
				if cols["cwd"] {
					cwdExpr = "COALESCE(cwd,'')"
				}
				rolloutExpr := "''"
				if cols["rollout_path"] {
					rolloutExpr = "COALESCE(rollout_path,'')"
				}
				archivedExpr := "0"
				if cols["archived"] {
					archivedExpr = "COALESCE(archived,0)"
				}
				updExpr := "0"
				if cols["updated_at_ms"] && cols["updated_at"] {
					updExpr = "COALESCE(updated_at_ms, updated_at*1000, 0)"
				} else if cols["updated_at_ms"] {
					updExpr = "COALESCE(updated_at_ms, 0)"
				} else if cols["updated_at"] {
					updExpr = "COALESCE(updated_at*1000, 0)"
				}
				if rows, qerr := db.QueryContext(ctx, `SELECT id,`+titleExpr+`,`+cwdExpr+`,`+rolloutExpr+`,`+updExpr+`,`+archivedExpr+` FROM threads`); qerr == nil {
					for rows.Next() {
						var id, title, cwd, rollout string
						var updated int64
						var archived int
						if rows.Scan(&id, &title, &cwd, &rollout, &updated, &archived) != nil || !validLifecycleSession(id) {
							continue
						}
						byID[id] = threadRow{
							title:    messageTitle(title),
							cwd:      cwd,
							rollout:  rollout,
							updated:  updated,
							archived: archived != 0,
						}
					}
					rows.Close()
				}
			}
			db.Close()
		}
	}

	seen := map[string]bool{}
	var out []sessionIndexCandidate
	coldReads := 0
	addRollout := func(id, path string, mod time.Time, size int64, fromArchiveDir bool) {
		if id == "" || seen[id] || !validLifecycleSession(id) {
			return
		}
		if idx.sup.blockedForSessionIndex("", "", id) {
			return
		}
		tr, hasDB := byID[id]
		cwd := tr.cwd
		title := tr.title
		archived := tr.archived || fromArchiveDir
		if (!hasDB || cwd == "" || title == "") && !compressedCodex(path, "codex") {
			meta, cold := readCodexDiskSessionMeta(path, mod, size)
			if cold {
				s.paceColdDiskRead(ctx, idx, &coldReads)
			}
			cwd = firstNonEmpty(cwd, meta.cwd)
			title = firstNonEmpty(title, meta.title)
		}
		if s.isRouterSessionDir(cwd) || isWBAskPrompt(title) {
			return
		}
		seen[id] = true
		lastAt := mod.UnixMilli()
		if tr.updated > lastAt {
			lastAt = tr.updated
		}
		key := sessionKey("", "codex", id)
		out = append(out, sessionIndexCandidate{
			SessionKey: key,
			Kind:       "codex",
			SessionID:  id,
			SourceType: "history",
			HistoryID:  lifecycleID(key),
			Title:      title,
			Cwd:        cwd,
			Path:       path,
			Format:     "codex",
			Ordinary:   true,
			Archived:   archived,
			LastAt:     lastAt,
		})
	}

	// 1. Walk active sessions trees newest-first across all codex roots.
	for _, root := range s.codexRoots() {
		if ctx.Err() != nil {
			return out, false
		}
		sessDir := filepath.Join(root, "sessions")
		if _, err := os.ReadDir(sessDir); err != nil && !errors.Is(err, os.ErrNotExist) {
			complete = false
		}
		walkCodexDatedLogs(sessDir, time.Time{}, func(path string, entry os.DirEntry) bool {
			if ctx.Err() != nil {
				return false
			}
			m := archivedRolloutName.FindStringSubmatch(entry.Name())
			if len(m) == 0 {
				return true
			}
			fi, err := entry.Info()
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					complete = false
				}
				return true
			}
			if !fi.Mode().IsRegular() || fi.Size() == 0 {
				return true
			}
			addRollout(m[1], path, fi.ModTime(), fi.Size(), false)
			return true
		})

		// 2. Walk archived_sessions trees across all codex roots.
		archiveRoot := filepath.Join(root, "archived_sessions")
		_ = filepath.WalkDir(archiveRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					complete = false
				}
				return nil
			}
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if d.IsDir() {
				return nil
			}
			m := archivedRolloutName.FindStringSubmatch(d.Name())
			if len(m) == 0 {
				return nil
			}
			fi, ierr := d.Info()
			if ierr != nil {
				if !errors.Is(ierr, os.ErrNotExist) {
					complete = false
				}
				return nil
			}
			if !fi.Mode().IsRegular() || fi.Size() == 0 {
				return nil
			}
			addRollout(m[1], path, fi.ModTime(), fi.Size(), true)
			return nil
		})
	}

	// 3. Include any threads listed in state_*.sqlite whose rollout lives elsewhere.
	for id, tr := range byID {
		if ctx.Err() != nil {
			return out, false
		}
		if seen[id] || tr.rollout == "" {
			continue
		}
		p := codexRollout(tr.rollout)
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			continue
		}
		addRollout(id, p, fi.ModTime(), fi.Size(), tr.archived)
	}
	return out, complete && ctx.Err() == nil
}

func (s *Server) discoverAgyDiskCandidates(ctx context.Context, idx *sessionSearchIndexer) ([]sessionIndexCandidate, bool) {
	complete := true
	type agyMeta struct {
		title   string
		cwd     string
		updated int64
		print   bool
	}
	metaByID := map[string]agyMeta{}
	roots := slices.Compact([]string{filepath.Join(s.home, ".gemini", "antigravity"), s.agyCLIHome()})
	for _, root := range roots {
		if ctx.Err() != nil {
			return nil, false
		}
		dbPath := filepath.Join(root, "conversation_summaries.db")
		if !isFile(dbPath) {
			continue
		}
		db, err := archiveReadDB(dbPath)
		if err != nil {
			continue
		}
		cols, cerr := archiveColumns(ctx, db, `SELECT name FROM pragma_table_info('conversation_summaries')`)
		if cerr == nil && cols["conversation_id"] {
			field := func(name string) string {
				if cols[name] {
					return "COALESCE(" + name + ",'')"
				}
				return "''"
			}
			rawCol := "NULL"
			if cols["raw_summary"] {
				rawCol = "raw_summary"
			}
			where := "1=1"
			if cols["nesting_depth"] {
				where += " AND nesting_depth = 0"
			}
			if cols["killed"] {
				where += " AND killed = 0"
			}
			if rows, qerr := db.QueryContext(ctx, `SELECT conversation_id,`+field("title")+`,`+field("preview")+`,`+field("workspace_uris")+`,`+field("last_modified_time")+`,`+rawCol+` FROM conversation_summaries WHERE `+where); qerr == nil {
				for rows.Next() {
					var id, title, preview, uris string
					var modified any
					var rawSummary []byte
					if rows.Scan(&id, &title, &preview, &uris, &modified, &rawSummary) != nil || !agyValidLogID(id) {
						continue
					}
					if agyRawSummaryPrintMode(rawSummary) {
						metaByID[id] = agyMeta{print: true}
						continue
					}
					var ws []string
					_ = json.Unmarshal([]byte(uris), &ws)
					cwd := ""
					if len(ws) > 0 {
						cwd = decodeWorkspaceURI(ws[0])
					}
					if title == "" {
						title = preview
					}
					var upd int64
					if t := sqlTime(modified); !t.IsZero() {
						upd = t.UnixMilli()
					}
					prev, exists := metaByID[id]
					if !exists || upd >= prev.updated {
						metaByID[id] = agyMeta{
							title:   messageTitle(title),
							cwd:     cwd,
							updated: upd,
						}
					}
				}
				rows.Close()
			}
		}
		db.Close()
	}

	archivedSet := s.archivedIDs()
	seen := map[string]bool{}
	var out []sessionIndexCandidate
	coldReads := 0
	for _, root := range roots {
		if ctx.Err() != nil {
			return out, false
		}
		brainDir := filepath.Join(root, "brain")
		convDirs, err := os.ReadDir(brainDir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				complete = false
			}
			continue
		}
		for _, cd := range convDirs {
			if ctx.Err() != nil {
				return out, false
			}
			if !cd.IsDir() && cd.Type()&os.ModeSymlink == 0 {
				continue
			}
			f := filepath.Join(brainDir, cd.Name(), agyTranscriptRelPath)
			id := agyLogID(f)
			if !agyValidLogID(id) || seen[id] {
				continue
			}
			fi, err := os.Stat(f)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					complete = false
				}
				continue
			}
			if fi.IsDir() || fi.Size() == 0 {
				continue
			}
			meta := metaByID[id]
			if meta.print {
				continue
			}
			title := meta.title
			if title == "" {
				title = firstUserLine(f, "agy")
				s.paceColdDiskRead(ctx, idx, &coldReads)
			}
			if s.isRouterSessionDir(meta.cwd) || isWBAskPrompt(title) {
				continue
			}
			if idx.sup.blockedForSessionIndex("", "", id) {
				continue
			}
			seen[id] = true
			lastAt := fi.ModTime().UnixMilli()
			if meta.updated > lastAt {
				lastAt = meta.updated
			}
			key := sessionKey("", "agy", id)
			out = append(out, sessionIndexCandidate{
				SessionKey: key,
				Kind:       "agy",
				SessionID:  id,
				SourceType: "history",
				HistoryID:  lifecycleID(key),
				Title:      title,
				Cwd:        meta.cwd,
				Path:       f,
				Format:     "agy",
				Ordinary:   true,
				Archived:   archivedSet[id],
				LastAt:     lastAt,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastAt > out[j].LastAt })
	return out, complete && ctx.Err() == nil
}
