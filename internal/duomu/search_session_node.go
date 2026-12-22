package duomu

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	nodeSessionSearchPath        = "/api/node/search/sessions"
	nodeSessionSearchDeletePath  = "/api/node/search/sessions/delete"
	nodeSessionSearchHeader      = "X-Duomu-Session-Search"
	nodeSessionSearchDBFilename  = "session_search.db"
	searchSessionDiskCacheTTL    = 60 * time.Second
	searchSessionDiskMetaMaxRead = 256 << 10
	searchSessionBgPacingDelay   = 5 * time.Millisecond
	searchSessionBgCatchupDelay  = 250 * time.Millisecond
	searchSessionBgCatchupBatch  = 25
)

var (
	nodeSessionSearchTimeout        = 2500 * time.Millisecond
	nodeSessionSearchFanoutMaxLimit = 1000
)

type nodeSessionSearchRequest struct {
	sessionSearchRequest
	ExcludeKeys []string `json:"exclude_keys,omitempty"`
}

type nodeSessionSearchDeleteRequest struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
}

// openNodeSearchDB opens a standalone lightweight SQLite FTS5 database on a
// Node so each computer indexes and searches its own transcripts locally
// without shipping transcript bodies to the Hub.
func openNodeSearchDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var initPages int64
	if err := db.QueryRow(`PRAGMA page_count`).Scan(&initPages); err == nil && initPages == 0 {
		_, _ = db.Exec(`PRAGMA auto_vacuum=INCREMENTAL`)
	}
	pragmas := `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA journal_size_limit=16777216;`
	if _, err := db.Exec(pragmas + searchDocumentSchema); err != nil {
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
	return db, nil
}

func (s *Server) sessionSearchIndexDB() *sql.DB {
	if s == nil {
		return nil
	}
	if s.sessionSearchDB != nil {
		return s.sessionSearchDB
	}
	if s.sup != nil {
		return s.sup.db
	}
	return nil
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
	idx := s.getSessionIndexer()
	idx.stop()
	idx.waitStop()
}

func (s *Server) deleteLocalSessionSearchIndex(kind, session string) {
	if s == nil || session == "" {
		return
	}
	if k := externalKinds[kind]; k != "" {
		kind = k
	}
	if kind == "" {
		return
	}
	key := sessionKey("", kind, session)
	s.markSessionSearchDeleted(key)
	idx := s.getSessionIndexer()
	idx.candCacheMu.Lock()
	idx.candCacheAt = time.Time{}
	idx.candCacheMu.Unlock()
	idx.diskCacheMu.Lock()
	idx.diskCacheAt = time.Time{}
	idx.diskCacheMu.Unlock()
	db := s.sessionSearchIndexDB()
	if db == nil {
		return
	}
	if err := deleteSessionSearchDocs(db, key); err != nil {
		log.Printf("search: delete local session index %s: %v", key, err)
	}
}

func (s *Server) notifyNodeDeleteSessionSearch(machine, kind, session string) {
	if s == nil || s.herdr == nil || machine == "" || session == "" {
		return
	}
	m, err := s.herdr.machine(machine)
	if err != nil || m == nil || !m.sessionSearch || m.client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = nodeJSON(ctx, m.client, http.MethodPost, nodeSessionSearchDeletePath, nodeSessionSearchDeleteRequest{
		Kind:    kind,
		Session: session,
	}, nil)
}

func (s *Server) nodeSearchSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req nodeSessionSearchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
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
	resp, err := s.searchLocalSessionIndex(r.Context(), req.sessionSearchRequest, extraBlocked, nil, true)
	if err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		log.Printf("node search sessions: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索失败"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) nodeSearchSessionsDelete(w http.ResponseWriter, r *http.Request) {
	var req nodeSessionSearchDeleteRequest
	if !decode(w, r, &req) {
		return
	}
	s.deleteLocalSessionSearchIndex(req.Kind, req.Session)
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
		clean := filepath.Clean(cwd)
		for _, legacy := range []string{
			filepath.Join(s.home, ".duomu", "router"),
			filepath.Join(s.home, ".collie", "router"),
		} {
			if clean == filepath.Clean(legacy) {
				return true
			}
		}
	}
	return false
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

func readClaudeDiskSessionMeta(path string, mod time.Time, size int64) claudeDiskMeta {
	claudeDiskMetaCache.Lock()
	if m, ok := claudeDiskMetaCache.m[path]; ok && m.mod.Equal(mod) && m.size == size {
		claudeDiskMetaCache.Unlock()
		return m
	}
	claudeDiskMetaCache.Unlock()

	m := claudeDiskMeta{mod: mod, size: size}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	tr := newTranscript(path, "claude")
	r := bufio.NewReaderSize(f, 64<<10)
	read := 0
	for read < searchSessionDiskMetaMaxRead && !m.nonInteractive && (m.cwd == "" || m.title == "") {
		line, err := r.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			break
		}
		read += len(line)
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
	return m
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

func readCodexDiskSessionMeta(path string, mod time.Time, size int64) codexDiskMeta {
	if compressedCodex(path, "codex") {
		return codexDiskMeta{mod: mod, size: size}
	}
	codexDiskMetaCache.Lock()
	if m, ok := codexDiskMetaCache.m[path]; ok && m.mod.Equal(mod) && m.size == size {
		codexDiskMetaCache.Unlock()
		return m
	}
	codexDiskMetaCache.Unlock()

	m := codexDiskMeta{mod: mod, size: size}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	tr := newTranscript(path, "codex")
	r := bufio.NewReaderSize(f, 64<<10)
	read := 0
	for read < 64<<10 && (m.cwd == "" || m.title == "") {
		line, err := r.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			break
		}
		read += len(line)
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
	return m
}

func (s *Server) collectLocalDiskSessionCandidatesCached(ctx context.Context) []sessionIndexCandidate {
	idx := s.getSessionIndexer()
	now := time.Now()
	idx.diskCacheMu.Lock()
	if idx.diskCache != nil && now.Sub(idx.diskCacheAt) < searchSessionDiskCacheTTL {
		cached := append([]sessionIndexCandidate(nil), idx.diskCache...)
		idx.diskCacheMu.Unlock()
		return cached
	}
	idx.diskCacheMu.Unlock()

	cands := s.collectLocalDiskSessionCandidates(ctx)
	if ctx.Err() == nil {
		idx.diskCacheMu.Lock()
		idx.diskCache = append([]sessionIndexCandidate(nil), cands...)
		idx.diskCacheAt = time.Now()
		idx.diskCacheMu.Unlock()
	}
	return cands
}

// collectLocalDiskSessionCandidates enumerates all historical and archived
// transcripts on this computer across Claude Code, Codex, and Antigravity
// without 40-item or 30-day caps.
func (s *Server) collectLocalDiskSessionCandidates(ctx context.Context) []sessionIndexCandidate {
	var out []sessionIndexCandidate
	if ctx.Err() == nil {
		out = append(out, s.discoverClaudeDiskCandidates(ctx)...)
	}
	if ctx.Err() == nil {
		out = append(out, s.discoverCodexDiskCandidates(ctx)...)
	}
	if ctx.Err() == nil {
		out = append(out, s.discoverAgyDiskCandidates(ctx)...)
	}
	return out
}

func (s *Server) discoverClaudeDiskCandidates(ctx context.Context) []sessionIndexCandidate {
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
				return nil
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

	roots := []string{filepath.Clean(claudeRoot(s.home))}
	seenDir := map[string]bool{roots[0]: true}
	if snap, ok := s.aliases.get(""); ok {
		for _, a := range snap.rep.Aliases {
			if a.Kind != "claude" {
				continue
			}
			if raw := a.rawEnv["CLAUDE_CONFIG_DIR"]; raw != "" && !shellOnly(raw) {
				dir := filepath.Clean(expandTilde(raw, s.home))
				if !seenDir[dir] {
					seenDir[dir] = true
					roots = append(roots, dir)
				}
			}
		}
	}

	seen := map[string]bool{}
	var out []sessionIndexCandidate
	for _, root := range roots {
		files, _ := filepath.Glob(filepath.Join(root, "projects", "*", "*.jsonl"))
		for _, f := range files {
			if ctx.Err() != nil {
				return out
			}
			id := strings.TrimSuffix(filepath.Base(f), ".jsonl")
			if !conversationRe.MatchString(id) || seen[id] {
				continue
			}
			fi, err := os.Stat(f)
			if err != nil || fi.IsDir() || fi.Size() == 0 {
				continue
			}
			meta := readClaudeDiskSessionMeta(f, fi.ModTime(), fi.Size())
			if meta.nonInteractive {
				continue
			}
			dm := deskBySession[id]
			cwd := firstNonEmpty(meta.cwd, dm.cwd)
			title := firstNonEmpty(dm.title, meta.title)
			if s.isRouterSessionDir(cwd) || isWBAskPrompt(title) {
				continue
			}
			if s.workerBlockedForSessionIndex("", "", id) {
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
	return out
}

func (s *Server) discoverCodexDiskCandidates(ctx context.Context) []sessionIndexCandidate {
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
	addRollout := func(id, path string, mod time.Time, size int64, fromArchiveDir bool) {
		if id == "" || seen[id] || !validLifecycleSession(id) {
			return
		}
		if s.workerBlockedForSessionIndex("", "", id) {
			return
		}
		tr, hasDB := byID[id]
		cwd := tr.cwd
		title := tr.title
		archived := tr.archived || fromArchiveDir
		if (!hasDB || cwd == "" || title == "") && !compressedCodex(path, "codex") {
			meta := readCodexDiskSessionMeta(path, mod, size)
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
			return out
		}
		walkCodexDatedLogs(filepath.Join(root, "sessions"), time.Time{}, func(path string, entry os.DirEntry) bool {
			if ctx.Err() != nil {
				return false
			}
			m := archivedRolloutName.FindStringSubmatch(entry.Name())
			if len(m) == 0 {
				return true
			}
			fi, err := entry.Info()
			if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
				return true
			}
			addRollout(m[1], path, fi.ModTime(), fi.Size(), false)
			return true
		})

		// 2. Walk archived_sessions trees across all codex roots.
		archiveRoot := filepath.Join(root, "archived_sessions")
		_ = filepath.WalkDir(archiveRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			m := archivedRolloutName.FindStringSubmatch(d.Name())
			if len(m) == 0 {
				return nil
			}
			fi, ierr := d.Info()
			if ierr != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
				return nil
			}
			addRollout(m[1], path, fi.ModTime(), fi.Size(), true)
			return nil
		})
	}

	// 3. Include any threads listed in state_*.sqlite whose rollout lives elsewhere.
	for id, tr := range byID {
		if ctx.Err() != nil {
			break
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
	return out
}

func (s *Server) discoverAgyDiskCandidates(ctx context.Context) []sessionIndexCandidate {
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
			return nil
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
	for _, root := range roots {
		if ctx.Err() != nil {
			return out
		}
		files, _ := filepath.Glob(filepath.Join(root, "brain", "*", agyTranscriptRelPath))
		for _, f := range files {
			if ctx.Err() != nil {
				return out
			}
			id := agyLogID(f)
			if !agyValidLogID(id) || seen[id] {
				continue
			}
			fi, err := os.Stat(f)
			if err != nil || fi.IsDir() || fi.Size() == 0 {
				continue
			}
			meta := metaByID[id]
			if meta.print {
				continue
			}
			title := meta.title
			if title == "" {
				title = firstUserLine(f, "agy")
			}
			if s.isRouterSessionDir(meta.cwd) || isWBAskPrompt(title) {
				continue
			}
			if s.workerBlockedForSessionIndex("", "", id) {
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
	return out
}
