package duomu

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	searchScopeSession            = "session"
	searchSessionTurnMaxBodyBytes = 8192
	searchSessionSmallRescanBytes = 2 << 20 // 2 MiB: cheap to rescan cleanly on update
	searchSessionBgInterval       = 20 * time.Second
	searchSessionBgSliceBudget    = 40 * time.Millisecond
	searchSessionQuickSyncBudget  = 250 * time.Millisecond
	searchSessionCandCacheTTL     = 5 * time.Second
	searchSessionRefreshCooldown  = 2 * time.Second
	searchSessionBatchSize        = 100
	searchSessionDefaultLimit     = 40
	searchSessionMaxLimit         = 100
	searchSessionDocPrefix        = "st:"
	searchSessionDeletedGrace     = 10 * time.Minute
	paneEarlierRoute              = "GET /api/panes/{id}/earlier"
	externalChatRoute             = "GET /api/external/{id}/chat"
	externalEarlierRoute          = "GET /api/external/{id}/earlier"
)

var (
	// Bound for single-pass streaming cross-session search (case-sensitive or
	// large runtime blocklists) so high-frequency terms never run full-table
	// COUNT(*) + COUNT(DISTINCT) + OFFSET loops on the sole SQLite connection.
	searchSessionFilterMatchCap = 1000
)

type sessionIndexCandidate struct {
	SessionKey string
	Machine    string
	Kind       string // claude | codex | agy
	SessionID  string
	SourceType string // pane | external | history
	PaneID     string
	ExtID      string
	HistoryID  string
	Title      string
	Cwd        string
	Path       string
	Format     string
	Ordinary   bool
	Archived   bool
	LastAt     int64 // unix ms
}

type sessionSearchRoute struct {
	Scope      string `json:"scope"`
	SessionKey string `json:"session_key"`
	SessionRef string `json:"session_ref"`
	SourceType string `json:"source_type"`
	PaneID     string `json:"pane_id,omitempty"`
	ExtID      string `json:"ext_id,omitempty"`
	HistoryID  string `json:"history_id,omitempty"`
	Machine    string `json:"machine,omitempty"`
	Kind       string `json:"kind"`
	Session    string `json:"session,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title,omitempty"`
	At         int64  `json:"at"`
	Part       int    `json:"part,omitempty"`
	Slot       string `json:"slot,omitempty"`
	Role       string `json:"role"`
	ToolName   string `json:"tool_name,omitempty"`
	Turn       int    `json:"turn,omitempty"`
	Generation string `json:"generation,omitempty"`
	Archived   bool   `json:"archived,omitempty"`
}

type sessionSearchRequest struct {
	Browse        bool   `json:"browse,omitempty"`
	Query         string `json:"query"`
	Engine        string `json:"engine,omitempty"`  // "" | claude | codex | agy
	Role          string `json:"role,omitempty"`    // "" | user | assistant | tool
	Since         string `json:"since,omitempty"`   // "" | all | today | 7d | 30d
	Session       string `json:"session,omitempty"` // optional session_key filter
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
}

type sessionSearchHit struct {
	DocID      string        `json:"doc_id"`
	SessionKey string        `json:"session_key"`
	SessionRef string        `json:"session_ref"`
	SourceType string        `json:"source_type"`
	PaneID     string        `json:"pane_id,omitempty"`
	ExtID      string        `json:"ext_id,omitempty"`
	HistoryID  string        `json:"history_id,omitempty"`
	Machine    string        `json:"machine,omitempty"`
	Kind       string        `json:"kind"`
	Session    string        `json:"session,omitempty"`
	Cwd        string        `json:"cwd,omitempty"`
	Title      string        `json:"title"`
	Role       string        `json:"role"`
	ToolName   string        `json:"tool_name,omitempty"`
	Turn       int           `json:"turn"`
	At         int64         `json:"at"`
	Loc        TranscriptLoc `json:"loc"`
	Generation string        `json:"generation,omitempty"`
	Archived   bool          `json:"archived,omitempty"`
	Snippet    string        `json:"snippet"`
	Score      float64       `json:"score,omitempty"`
}

type sessionSearchOption struct {
	SessionKey string `json:"session_key"`
	SessionRef string `json:"session_ref"`
	SourceType string `json:"source_type"`
	PaneID     string `json:"pane_id,omitempty"`
	ExtID      string `json:"ext_id,omitempty"`
	HistoryID  string `json:"history_id,omitempty"`
	Machine    string `json:"machine,omitempty"`
	Kind       string `json:"kind"`
	Session    string `json:"session,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title"`
	LastMsgAt  int64  `json:"last_msg_at,omitempty"`
	DocCount   int    `json:"doc_count,omitempty"`
	Archived   bool   `json:"archived,omitempty"`
}

type sessionSearchCoverage struct {
	IndexedSessions       int      `json:"indexed_sessions"`
	MatchedSessions       int      `json:"matched_sessions"`
	OfflineMachines       int      `json:"offline_machines"`
	OfflineCachedMachines int      `json:"offline_cached_machines,omitempty"`
	OfflineMachineNames   []string `json:"offline_machine_names,omitempty"`
	TimedOutMachines      int      `json:"timed_out_machines,omitempty"`
	TimedOutMachineNames  []string `json:"timed_out_machine_names,omitempty"`
	FailedMachines        int      `json:"failed_machines,omitempty"`
	FailedMachineNames    []string `json:"failed_machine_names,omitempty"`
	Indexing              bool     `json:"indexing,omitempty"`
}

type sessionSearchResponse struct {
	Query       string                `json:"query"`
	Total       int                   `json:"total"`
	TotalCapped bool                  `json:"total_capped,omitempty"`
	HasMore     bool                  `json:"has_more"`
	NextCursor  string                `json:"next_cursor,omitempty"`
	Results     []sessionSearchHit    `json:"results"`
	Sessions    []sessionSearchOption `json:"sessions"`
	Coverage    sessionSearchCoverage `json:"coverage"`
}

const (
	searchSessionEOFUnset    = 0 // uncompressed or legacy pre-indexed_eof row
	searchSessionEOFPartial  = 1 // compressed source yielded mid-scan with resumable decompressed offset
	searchSessionEOFComplete = 2 // compressed source indexed completely to EOF
)

type sessionSearchStateRow struct {
	SessionKey    string
	Machine       string
	Kind          string
	SessionID     string
	SourceType    string
	PaneID        string
	ExtID         string
	HistoryID     string
	Title         string
	Cwd           string
	PathHash      string
	Format        string
	Generation    string
	IndexedOffset int64
	LastTurn      int
	DocCount      int
	LastMsgAt     int64
	UpdatedAt     int64
	PendingTools  string
	IndexedEOF    int
	Archived      bool
}

type sessionSearchIndexer struct {
	mu            sync.Mutex
	fgActive      atomic.Int32
	indexing      atomic.Bool
	started       sync.Once
	stopOnce      sync.Once
	stopCh        chan struct{}
	bgWG          sync.WaitGroup
	deletedMu     sync.Mutex
	deleted       map[string]time.Time
	candCacheMu   sync.Mutex
	candCacheAt   time.Time
	candCache     []sessionIndexCandidate
	diskCacheMu   sync.Mutex
	diskCacheAt   time.Time
	diskCache     []sessionIndexCandidate
	refreshMu     sync.Mutex
	refreshLastAt time.Time
	refreshInFly  bool
	refreshWG     sync.WaitGroup
}

func (idx *sessionSearchIndexer) stop() {
	if idx == nil {
		return
	}
	idx.stopOnce.Do(func() {
		if idx.stopCh != nil {
			close(idx.stopCh)
		}
	})
}

func (idx *sessionSearchIndexer) stopped() bool {
	if idx == nil || idx.stopCh == nil {
		return false
	}
	select {
	case <-idx.stopCh:
		return true
	default:
		return false
	}
}

func (idx *sessionSearchIndexer) waitStop() {
	if idx == nil {
		return
	}
	idx.stop()
	idx.bgWG.Wait()
	idx.refreshWG.Wait()
}

func (s *Server) getSessionIndexer() *sessionSearchIndexer {
	s.sessionIndexerOnce.Do(func() {
		if s.sessionIndexer == nil {
			s.sessionIndexer = &sessionSearchIndexer{stopCh: make(chan struct{})}
		} else if s.sessionIndexer.stopCh == nil {
			s.sessionIndexer.stopCh = make(chan struct{})
		}
	})
	return s.sessionIndexer
}

func (s *Server) searchSessionStopped() bool {
	if s == nil {
		return true
	}
	if s.sup != nil && s.sup.searchStopped() {
		return true
	}
	if s.sessionIndexer != nil && s.sessionIndexer.stopped() {
		return true
	}
	return false
}

func (idx *sessionSearchIndexer) beginForeground() func() {
	idx.fgActive.Add(1)
	return func() { idx.fgActive.Add(-1) }
}

func (idx *sessionSearchIndexer) fgBusy() bool {
	return idx.fgActive.Load() > 0
}

func (s *Server) markSessionSearchDeleted(key string) {
	if s == nil || strings.TrimSpace(key) == "" {
		return
	}
	idx := s.getSessionIndexer()
	now := time.Now()
	idx.deletedMu.Lock()
	defer idx.deletedMu.Unlock()
	if idx.deleted == nil {
		idx.deleted = map[string]time.Time{}
	}
	for k, until := range idx.deleted {
		if !now.Before(until) {
			delete(idx.deleted, k)
		}
	}
	idx.deleted[key] = now.Add(searchSessionDeletedGrace)
}

// isDeletedLeaf checks only the pure leaf deletedMu map (never acquires DB or
// any other lock), so it is safe to call inside SQLite transactions.
func (idx *sessionSearchIndexer) isDeletedLeaf(key string) bool {
	if idx == nil || strings.TrimSpace(key) == "" {
		return false
	}
	now := time.Now()
	idx.deletedMu.Lock()
	until, ok := idx.deleted[key]
	if ok && !now.Before(until) {
		delete(idx.deleted, key)
		ok = false
	}
	idx.deletedMu.Unlock()
	return ok
}

func (s *Server) isSessionSearchDeleted(key string) bool {
	if s == nil || strings.TrimSpace(key) == "" {
		return false
	}
	if s.sessionIndexer != nil && s.sessionIndexer.isDeletedLeaf(key) {
		return true
	}
	now := time.Now()
	ok := false
	s.archiveEndingsMu.Lock()
	if until, found := s.archiveEndings[key]; found && now.Before(until) {
		ok = true
	}
	s.archiveEndingsMu.Unlock()
	return ok
}

func hashTranscriptPath(p string) string {
	h := sha256.Sum256([]byte(p))
	return hex.EncodeToString(h[:12])
}

func canonicalSessionRef(sourceType, paneID, extID, historyID string) string {
	switch sourceType {
	case "pane":
		if paneID != "" {
			return "#/p/" + url.PathEscape(paneID)
		}
	case "external":
		if extID != "" {
			return "#/x/" + url.PathEscape(extID)
		}
	case "history":
		if historyID != "" {
			return "#/h/" + url.PathEscape(historyID)
		}
	}
	if paneID != "" {
		return "#/p/" + url.PathEscape(paneID)
	}
	if extID != "" {
		return "#/x/" + url.PathEscape(extID)
	}
	if historyID != "" {
		return "#/h/" + url.PathEscape(historyID)
	}
	return ""
}

func normalizeSessionRef(ref string) string {
	if rest, ok := strings.CutPrefix(ref, "#/e/"); ok {
		return "#/x/" + rest
	}
	return ref
}

func sessionDisplayTitle(title, cwd, kind string) string {
	if t := strings.TrimSpace(title); t != "" {
		return clip(t, 120)
	}
	if base := strings.TrimSpace(filepath.Base(strings.TrimRight(cwd, "/"))); base != "" && base != "." && base != "/" {
		return base
	}
	switch kind {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "agy":
		return "Antigravity"
	default:
		return "Agent"
	}
}

func normalizeSessionEngine(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claude-code", "claude code":
		return "claude"
	case "codex":
		return "codex"
	case "agy", "antigravity":
		return "agy"
	default:
		return ""
	}
}

func normalizeSessionRole(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "user", "assistant", "tool":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func sinceCutoffMS(since string, now time.Time) int64 {
	switch strings.ToLower(strings.TrimSpace(since)) {
	case "today":
		y, m, d := now.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).UnixMilli()
	case "7d":
		return now.Add(-7 * 24 * time.Hour).UnixMilli()
	case "30d":
		return now.Add(-30 * 24 * time.Hour).UnixMilli()
	default:
		return 0
	}
}

func sessionDocPrefix(sessionKey string) (low, high string) {
	p := searchSessionDocPrefix + sessionKey + ":"
	// Next prefix bound using byte increment on ':' (0x3a -> 0x3b ';') for index range scan.
	return p, searchSessionDocPrefix + sessionKey + ";"
}

// deleteSessionSearchStateTx removes all indexed turns and cursor state for a
// session inside an existing lifecycle/delete transaction so cleanup is atomic.
func deleteSessionSearchStateTx(ctx context.Context, tx *sql.Tx, sessionKey string) error {
	if tx == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	low, high := sessionDocPrefix(sessionKey)
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?)`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_session_state WHERE session_key=?`, sessionKey); err != nil {
		return err
	}
	return nil
}

// deleteSessionSearchDocs removes all indexed turns and cursor state for a
// session (e.g. when archived or deleted).
func deleteSessionSearchDocs(db *sql.DB, sessionKey string) error {
	if db == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteSessionSearchStateTx(ctx, tx, sessionKey); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteSessionSearchDocsTx(tx *sql.Tx, sessionKey string) error {
	return deleteSessionSearchDocsTxContext(context.Background(), tx, sessionKey)
}

func deleteSessionSearchDocsTxContext(ctx context.Context, tx *sql.Tx, sessionKey string) error {
	if tx == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	low, high := sessionDocPrefix(sessionKey)
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?)`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	return nil
}

func countSessionSearchDocsTx(tx *sql.Tx, sessionKey string) (int, error) {
	return countSessionSearchDocsTxContext(context.Background(), tx, sessionKey)
}

func countSessionSearchDocsTxContext(ctx context.Context, tx *sql.Tx, sessionKey string) (int, error) {
	low, high := sessionDocPrefix(sessionKey)
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?`,
		searchKindSessionTurn, low, high).Scan(&n)
	return n, err
}

func loadSessionSearchState(db *sql.DB, sessionKey string) (sessionSearchStateRow, bool, error) {
	return loadSessionSearchStateContext(context.Background(), db, sessionKey)
}

func loadSessionSearchStateContext(ctx context.Context, db *sql.DB, sessionKey string) (sessionSearchStateRow, bool, error) {
	var row sessionSearchStateRow
	var archived int
	err := db.QueryRowContext(ctx, `SELECT session_key, machine, kind, session_id, source_type, pane_id, ext_id, history_id,
		title, cwd, path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at, pending_tools, indexed_eof, archived
		FROM search_session_state WHERE session_key=?`, sessionKey).Scan(
		&row.SessionKey, &row.Machine, &row.Kind, &row.SessionID, &row.SourceType,
		&row.PaneID, &row.ExtID, &row.HistoryID, &row.Title, &row.Cwd,
		&row.PathHash, &row.Format, &row.Generation, &row.IndexedOffset,
		&row.LastTurn, &row.DocCount, &row.LastMsgAt, &row.UpdatedAt, &row.PendingTools, &row.IndexedEOF, &archived,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, err
	}
	row.Archived = archived != 0
	return row, true, nil
}

func upsertSessionSearchStateTx(tx *sql.Tx, row sessionSearchStateRow) error {
	return upsertSessionSearchStateTxContext(context.Background(), tx, row)
}

func upsertSessionSearchStateTxContext(ctx context.Context, tx *sql.Tx, row sessionSearchStateRow) error {
	archived := 0
	if row.Archived {
		archived = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO search_session_state(
			session_key, machine, kind, session_id, source_type, pane_id, ext_id, history_id,
			title, cwd, path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at, pending_tools, indexed_eof, archived
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(session_key) DO UPDATE SET
			machine=excluded.machine,
			kind=excluded.kind,
			session_id=excluded.session_id,
			source_type=excluded.source_type,
			pane_id=excluded.pane_id,
			ext_id=excluded.ext_id,
			history_id=excluded.history_id,
			title=excluded.title,
			cwd=excluded.cwd,
			path_hash=excluded.path_hash,
			format=excluded.format,
			generation=excluded.generation,
			indexed_offset=excluded.indexed_offset,
			last_turn=excluded.last_turn,
			doc_count=excluded.doc_count,
			last_msg_at=excluded.last_msg_at,
			updated_at=excluded.updated_at,
			pending_tools=excluded.pending_tools,
			indexed_eof=excluded.indexed_eof,
			archived=excluded.archived`,
		row.SessionKey, row.Machine, row.Kind, row.SessionID, row.SourceType,
		row.PaneID, row.ExtID, row.HistoryID, row.Title, row.Cwd,
		row.PathHash, row.Format, row.Generation, row.IndexedOffset,
		row.LastTurn, row.DocCount, row.LastMsgAt, row.UpdatedAt, row.PendingTools, row.IndexedEOF, archived,
	)
	return err
}

func encodePendingWalkTools(tools []pendingWalkTool) string {
	if len(tools) == 0 {
		return ""
	}
	b, err := json.Marshal(tools)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodePendingWalkTools(raw string) []pendingWalkTool {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []pendingWalkTool
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func buildSessionTurnDoc(cand sessionIndexCandidate, generation string, wm walkedMessage, turn int, fallbackTS int64) (searchDoc, int64) {
	m := wm.Msg
	role := m.Kind
	if role == "ask" {
		role = "assistant"
	}
	var body, slot, toolName string
	switch role {
	case "user", "assistant":
		body = strings.TrimSpace(m.Text)
		if m.Kind == "ask" && m.Input != "" {
			body = strings.TrimSpace(body + "\n" + m.Input)
		}
		body = clipSearchToolOutput(body, searchSessionTurnMaxBodyBytes)
	case "tool":
		toolName = strings.TrimSpace(m.Name)
		inText := strings.TrimSpace(m.Input)
		outText := strings.TrimSpace(wm.ToolOutput)
		if outText != "" {
			slot = "tool_out"
			if inText != "" {
				body = clipSearchToolOutput(toolName+" "+inText+"\n"+outText, searchSessionTurnMaxBodyBytes)
			} else {
				body = clipSearchToolOutput(outText, searchSessionTurnMaxBodyBytes)
			}
		} else {
			slot = "tool_in"
			body = truncateUTF8Bytes(strings.TrimSpace(toolName+" "+inText), searchSessionTurnMaxBodyBytes)
		}
	default:
		return searchDoc{}, 0
	}
	if strings.TrimSpace(body) == "" {
		return searchDoc{}, 0
	}

	ts := m.LoggedAt
	if role == "tool" && m.ToolAt != 0 {
		ts = m.ToolAt
	}
	if ts <= 0 {
		ts = fallbackTS
	}

	title := sessionDisplayTitle(cand.Title, cand.Cwd, cand.Kind)
	cwdBase := filepath.Base(strings.TrimRight(cand.Cwd, "/"))
	titleField := title
	if cwdBase != "" && cwdBase != "." && cwdBase != "/" && !strings.Contains(strings.ToLower(title), strings.ToLower(cwdBase)) {
		titleField = title + " " + cwdBase
	}
	meta := strings.Join(searchNonEmpty([]string{cand.Kind, cand.Machine, role, toolName}), " ")
	route, _ := json.Marshal(sessionSearchRoute{
		Scope:      searchScopeSession,
		SessionKey: cand.SessionKey,
		SessionRef: canonicalSessionRef(cand.SourceType, cand.PaneID, cand.ExtID, cand.HistoryID),
		SourceType: cand.SourceType,
		PaneID:     cand.PaneID,
		ExtID:      cand.ExtID,
		HistoryID:  cand.HistoryID,
		Machine:    cand.Machine,
		Kind:       cand.Kind,
		Session:    cand.SessionID,
		Cwd:        cand.Cwd,
		Title:      title,
		At:         wm.Loc.At,
		Part:       wm.Loc.Part,
		Slot:       slot,
		Role:       role,
		ToolName:   toolName,
		Turn:       turn,
		Generation: generation,
		Archived:   cand.Archived,
	})

	boost := 0.0
	if role == "user" {
		boost = 0.08
	} else if role == "assistant" {
		boost = 0.05
	}
	doc := searchDoc{
		DocID:     fmt.Sprintf("%s%s:%d:%d", searchSessionDocPrefix, cand.SessionKey, wm.Loc.At, wm.Loc.Part),
		Kind:      searchKindSessionTurn,
		Title:     titleField,
		Body:      body,
		Meta:      meta,
		RouteJSON: string(route),
		TS:        ts,
		Boost:     boost,
	}.withHash()
	return doc, ts
}

var (
	errSessionIndexYielded    = errors.New("session index yielded to foreground")
	errSessionIndexIneligible = errors.New("session no longer eligible for indexing")
	errSessionIndexRetryCheck = errors.New("session lifecycle version changed; re-check")
)

func sessionArchivedInTx(ctx context.Context, tx *sql.Tx, key string) (bool, error) {
	if tx == nil || strings.TrimSpace(key) == "" {
		return false, nil
	}
	var archived, native int64
	err := tx.QueryRowContext(ctx, `SELECT archived, native FROM session_lifecycle WHERE key=?`, key).Scan(&archived, &native)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return archived > 0 || native > 0, nil
}

// isSessionSearchEligiblePreTx checks in-memory state (Super.mu, archiveEndings,
// filesystem) STRICTLY BEFORE opening a SQLite transaction so we never invert
// lock order with callers that hold memory locks before DB. Archived sessions
// remain eligible so historical archived sessions stay searchable.
func (s *Server) isSessionSearchEligiblePreTx(cand sessionIndexCandidate, resolvedPath string) (bool, uint64) {
	if cand.SessionKey == "" {
		return false, 0
	}
	var ver uint64
	if s != nil {
		ver = s.lifecycleVersion.Load()
		if s.isSessionSearchDeleted(cand.SessionKey) {
			return false, ver
		}
		if s.isRouterSessionDir(cand.Cwd) || s.workerBlockedForSessionIndex("", cand.PaneID, cand.SessionID) {
			return false, ver
		}
	}
	if resolvedPath != "" && cand.Machine == "" {
		if _, err := os.Stat(resolvedPath); errors.Is(err, os.ErrNotExist) {
			return false, ver
		}
	}
	return true, ver
}

// isSessionSearchEligibleTx verifies deletion state inside the SQLite commit
// transaction without acquiring any outer mutex (no Super.mu, no marks.Lock,
// no archiveEndingsMu), eliminating AB-BA lock-order deadlocks.
func (s *Server) isSessionSearchEligibleTx(ctx context.Context, tx *sql.Tx, cand sessionIndexCandidate, preVer uint64) (bool, error) {
	if cand.SessionKey == "" {
		return false, nil
	}
	if s != nil {
		if s.sessionIndexer != nil && s.sessionIndexer.isDeletedLeaf(cand.SessionKey) {
			return false, nil
		}
		if s.lifecycleVersion.Load() != preVer {
			return false, errSessionIndexRetryCheck
		}
	}
	return true, nil
}

// indexSessionCandidate incrementally indexes one session transcript into
// search_docs + search_fts and updates search_session_state.
func (idx *sessionSearchIndexer) indexSessionCandidate(
	ctx context.Context,
	db *sql.DB,
	cand sessionIndexCandidate,
	budget time.Duration,
	respectFG bool,
	srv ...*Server,
) (int, error) {
	var owner *Server
	if len(srv) > 0 {
		owner = srv[0]
	}
	if db == nil || cand.Path == "" || cand.SessionKey == "" {
		return 0, nil
	}
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	resolved := resolveTranscriptPath(cand.Path, cand.Format)
	fi, err := os.Stat(resolved)
	if err != nil || fi.IsDir() {
		return 0, nil
	}
	generation, err := sourceGeneration(cand.Path, cand.Format)
	if err != nil {
		return 0, nil
	}
	size := fi.Size()
	if compressedCodex(resolved, cand.Format) {
		size = -1
	}
	pathHash := hashTranscriptPath(resolved)
	title := sessionDisplayTitle(cand.Title, cand.Cwd, cand.Kind)
	fallbackTS := cand.LastAt
	if fallbackTS <= 0 {
		fallbackTS = fi.ModTime().UnixMilli()
	}

	existing, hasExisting, err := loadSessionSearchStateContext(ctx, db, cand.SessionKey)
	if err != nil {
		return 0, err
	}

	compressed := size < 0
	upToDate := hasExisting && existing.PathHash == pathHash && existing.Generation == generation &&
		((!compressed && existing.IndexedOffset >= size) || (compressed && existing.IndexedEOF == searchSessionEOFComplete))
	if upToDate {
		// Verify lifecycle fence before opening tx (never invert lock order).
		preOK, preVer := owner.isSessionSearchEligiblePreTx(cand, resolved)
		needsMetaUpdate := existing.Title != title || existing.SourceType != cand.SourceType ||
			existing.PaneID != cand.PaneID || existing.ExtID != cand.ExtID || existing.HistoryID != cand.HistoryID ||
			existing.Archived != cand.Archived
		if preOK && !needsMetaUpdate {
			return 0, nil
		}
		if tx, err := db.BeginTx(ctx, nil); err == nil {
			eligible := preOK
			var eligErr error
			if eligible {
				eligible, eligErr = owner.isSessionSearchEligibleTx(ctx, tx, cand, preVer)
			}
			if eligErr == nil && !eligible {
				_ = deleteSessionSearchStateTx(ctx, tx, cand.SessionKey)
				_ = tx.Commit()
				return 0, nil
			}
			if eligErr == nil && needsMetaUpdate {
				existing.Title = title
				existing.SourceType = cand.SourceType
				existing.PaneID = cand.PaneID
				existing.ExtID = cand.ExtID
				existing.HistoryID = cand.HistoryID
				existing.Archived = cand.Archived
				existing.UpdatedAt = time.Now().UnixMilli()
				if upsertSessionSearchStateTxContext(ctx, tx, existing) == nil {
					_ = tx.Commit()
				} else {
					tx.Rollback()
				}
			} else {
				tx.Rollback()
			}
		}
		return 0, nil
	}

	// For compressed Codex sources (which openCodexReplay decodes to a seekable
	// decompressed replay file), resume incrementally when an in-progress
	// checkpoint (searchSessionEOFPartial) exists for the same generation;
	// rebuild cleanly for legacy rows (searchSessionEOFUnset) or new generations.
	// When migrating a legacy row of the exact same path & generation, preserve
	// existing searchable FTS prefix docs in place (needClean=false) until
	// replacement records cover them instead of wiping searchable hits first.
	legacyCompressedRebuild := compressed && hasExisting &&
		existing.PathHash == pathHash && existing.Generation == generation &&
		existing.IndexedEOF == searchSessionEOFUnset
	fullRebuild := !hasExisting || existing.PathHash != pathHash || existing.Generation != generation ||
		(!compressed && size < existing.IndexedOffset) ||
		(compressed && existing.IndexedEOF != searchSessionEOFPartial)
	startOffset := int64(0)
	baseTurn := 0
	lastMsgAt := existing.LastMsgAt
	if !fullRebuild {
		if !compressed && size <= searchSessionSmallRescanBytes && existing.IndexedOffset == 0 {
			startOffset = 0
			baseTurn = 0
		} else if !compressed && size <= searchSessionSmallRescanBytes && existing.IndexedOffset > 0 && existing.IndexedOffset >= size {
			startOffset = 0
			baseTurn = 0
		} else {
			// Continue incrementally from the exact last committed boundary so
			// yielding mid-scan makes monotonic forward progress and never
			// loses uncommitted records.
			startOffset = existing.IndexedOffset
			baseTurn = existing.LastTurn
		}
	}

	var batch []searchDoc
	indexedDocs := 0
	docCount := existing.DocCount
	if (fullRebuild && !legacyCompressedRebuild) || !hasExisting {
		docCount = 0
	}
	yielded := false
	needClean := fullRebuild && hasExisting && !legacyCompressedRebuild
	lastTurn := baseTurn
	committedOffset := startOffset

	walkState := &walkTranscriptState{}
	if !fullRebuild && startOffset > 0 && existing.PendingTools != "" {
		walkState.PendingTools = decodePendingWalkTools(existing.PendingTools)
	}

	flushBatch := func(safeOffset int64, pending []pendingWalkTool, complete bool) error {
		if safeOffset < committedOffset {
			safeOffset = committedOffset
		}
		nextEOF := searchSessionEOFUnset
		if compressed {
			if complete {
				nextEOF = searchSessionEOFComplete
			} else {
				nextEOF = searchSessionEOFPartial
			}
		}
		pendingJSON := encodePendingWalkTools(pending)
		if !needClean && len(batch) == 0 && hasExisting && safeOffset == existing.IndexedOffset &&
			existing.IndexedEOF == nextEOF &&
			existing.PathHash == pathHash && existing.Generation == generation && existing.PendingTools == pendingJSON {
			return nil
		}
		for attempt := 0; attempt < 2; attempt++ {
			preOK, preVer := owner.isSessionSearchEligiblePreTx(cand, resolved)
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			eligible := preOK
			if eligible {
				eligible, err = owner.isSessionSearchEligibleTx(ctx, tx, cand, preVer)
			}
			if errors.Is(err, errSessionIndexRetryCheck) {
				tx.Rollback()
				continue
			}
			if err != nil {
				tx.Rollback()
				return err
			}
			if !eligible {
				if err := deleteSessionSearchStateTx(ctx, tx, cand.SessionKey); err != nil {
					tx.Rollback()
					return err
				}
				if err := tx.Commit(); err != nil {
					return err
				}
				return errSessionIndexIneligible
			}
			nextCount := docCount
			nextLastMsgAt := lastMsgAt
			cleaned := needClean
			if cleaned {
				if err := deleteSessionSearchDocsTxContext(ctx, tx, cand.SessionKey); err != nil {
					tx.Rollback()
					return err
				}
				nextCount = 0
				nextLastMsgAt = 0
			}
			insertedInBatch := 0
			for _, d := range batch {
				inserted, err := upsertSearchDocCounted(tx, d)
				if err != nil {
					tx.Rollback()
					return err
				}
				if inserted {
					insertedInBatch++
				}
			}
			if legacyCompressedRebuild {
				counted, err := countSessionSearchDocsTxContext(ctx, tx, cand.SessionKey)
				if err != nil {
					tx.Rollback()
					return err
				}
				nextCount = counted
			} else {
				nextCount += insertedInBatch
			}
			stateRow := sessionSearchStateRow{
				SessionKey:    cand.SessionKey,
				Machine:       cand.Machine,
				Kind:          cand.Kind,
				SessionID:     cand.SessionID,
				SourceType:    cand.SourceType,
				PaneID:        cand.PaneID,
				ExtID:         cand.ExtID,
				HistoryID:     cand.HistoryID,
				Title:         title,
				Cwd:           cand.Cwd,
				PathHash:      pathHash,
				Format:        cand.Format,
				Generation:    generation,
				IndexedOffset: safeOffset,
				LastTurn:      lastTurn,
				DocCount:      nextCount,
				LastMsgAt:     max(nextLastMsgAt, fallbackTS),
				UpdatedAt:     time.Now().UnixMilli(),
				PendingTools:  pendingJSON,
				IndexedEOF:    nextEOF,
				Archived:      cand.Archived,
			}
			if err := upsertSessionSearchStateTxContext(ctx, tx, stateRow); err != nil {
				tx.Rollback()
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			indexedDocs += len(batch)
			batch = batch[:0]
			needClean = false
			docCount = nextCount
			lastMsgAt = nextLastMsgAt
			committedOffset = safeOffset
			hasExisting = true
			existing = stateRow
			return nil
		}
		return errSessionIndexIneligible
	}

	deadlinePassed := func() bool {
		return !deadline.IsZero() && time.Now().After(deadline)
	}
	// Start the slice indexing budget after openTranscript finishes (including
	// any uncached >256 MiB zstd replay decode) so decompression latency cannot
	// prevent a normal slice from indexing records.
	walkState.OnOpen = func() {
		if budget > 0 {
			deadline = time.Now().Add(budget)
		}
	}
	walkState.YieldAfterOversized = func() bool {
		yielded = deadlinePassed() || (respectFG && idx.fgBusy())
		return yielded
	}
	acceptedMessage := false
	var flushErr error
	reachedOffset, walkErr := walkTranscriptWithState(ctx, cand.Path, cand.Format, startOffset, 0, cand.Ordinary, true, walkState, func(wm walkedMessage) bool {
		if respectFG && idx.fgBusy() {
			yielded = true
			return false
		}
		// Allow the first delivery if an oversized record was already read, or
		// during any real slice budget (>= 1ms) so slow I/O never stalls at 0
		// progress; foreground activity still takes priority.
		if deadlinePassed() && (acceptedMessage || (!walkState.ReadOversizedLine && budget < time.Millisecond)) {
			yielded = true
			return false
		}
		acceptedMessage = true
		turn := wm.Turn
		if !wm.Update {
			turn = baseTurn + wm.Turn
			if turn > lastTurn {
				lastTurn = turn
			}
		} else if turn <= 0 {
			turn = lastTurn
		}
		doc, ts := buildSessionTurnDoc(cand, generation, wm, turn, fallbackTS)
		if doc.DocID != "" {
			if ts > lastMsgAt {
				lastMsgAt = ts
			}
			batch = append(batch, doc)
			if len(batch) >= searchSessionBatchSize {
				// Commit boundary is wm.LineAt (the current JSONL line offset)
				// so subsequent parts on the same line are still safely
				// re-visited if interrupted, while pending tool stubs before
				// commitAt are persisted alongside it.
				commitAt := wm.LineAt
				if commitAt < committedOffset {
					commitAt = committedOffset
				}
				var snap []pendingWalkTool
				if walkState.SnapshotPending != nil {
					snap = walkState.SnapshotPending(commitAt)
				}
				if err := flushBatch(commitAt, snap, false); err != nil {
					flushErr = err
					return false
				}
			}
		}
		return true
	}, cand.Cwd)
	if errors.Is(flushErr, errSessionIndexIneligible) {
		return 0, nil
	}
	if flushErr != nil {
		return indexedDocs, flushErr
	}
	if walkErr != nil {
		// On context cancel/read error, commit only what was already accepted
		// up to reachedOffset (which walkTranscript guarantees <= earliest
		// unemitted message) if we have buffered docs.
		if len(batch) > 0 {
			_ = flushBatch(reachedOffset, walkState.PendingTools, false)
		}
		return indexedDocs, walkErr
	}
	// Never advance past reachedOffset:
	// - When yielded, reachedOffset is the exact byte offset of the first
	//   uncommitted message.
	// - When completed normally, reachedOffset is the exact end of the last
	//   complete '\n'-terminated line, so an incomplete trailing line being
	//   written by a live agent is never skipped, and walkState.PendingTools
	//   preserves bounded pairing state for any still-unresolved tool calls.
	if yielded && len(batch) == 0 && indexedDocs == 0 && reachedOffset <= startOffset {
		// Zero forward progress on this slice (no docs indexed and byte offset
		// did not advance past startOffset): keep any existing FTS docs and
		// checkpoint untouched rather than wiping searchable prefix on yield.
		return 0, errSessionIndexYielded
	}
	finalOffset := reachedOffset
	if err := flushBatch(finalOffset, walkState.PendingTools, !yielded); err != nil {
		if errors.Is(err, errSessionIndexIneligible) {
			return 0, nil
		}
		return indexedDocs, err
	}
	if yielded {
		return indexedDocs, errSessionIndexYielded
	}
	return indexedDocs, nil
}

// remoteSessionMeta identifies a remote session observed through Hub proxying
// (live SSE chat stream, /earlier paging, or /api/transcript reads).
type remoteSessionMeta struct {
	Machine    string
	Kind       string
	SessionID  string
	SourceType string // pane | external | history
	PaneID     string
	ExtID      string
	HistoryID  string
	Title      string
	Cwd        string
}

// indexRemoteSessionPage ingests messages observed from an opened or recently
// read remote node session into the Hub's cross-session FTS5 index, applying
// the exact same privacy and lifecycle fences as local indexing.
func (s *Server) indexRemoteSessionPage(ctx context.Context, meta remoteSessionMeta, generation string, msgs []*Message) int {
	if s == nil || s.node || s.sup == nil || s.sup.db == nil || len(msgs) == 0 {
		return 0
	}
	if meta.Machine == "" {
		return 0
	}
	kind := meta.Kind
	if kind == "antigravity" {
		kind = "agy"
	}
	if kind == "" {
		return 0
	}
	if s.isWorkbenchRouterDir(meta.Cwd) || s.workerBlockedForSessionIndex(meta.Title, meta.PaneID, meta.SessionID) {
		return 0
	}
	key := ""
	if meta.SessionID != "" {
		key = sessionKey(meta.Machine, kind, meta.SessionID)
	} else if meta.PaneID != "" {
		key = "pane:" + meta.PaneID
	} else if meta.ExtID != "" {
		key = "ext:" + meta.ExtID
	}
	if key == "" || s.isSessionSearchDeleted(key) {
		return 0
	}
	cand := sessionIndexCandidate{
		SessionKey: key,
		Machine:    meta.Machine,
		Kind:       kind,
		SessionID:  meta.SessionID,
		SourceType: meta.SourceType,
		PaneID:     meta.PaneID,
		ExtID:      meta.ExtID,
		HistoryID:  meta.HistoryID,
		Title:      meta.Title,
		Cwd:        meta.Cwd,
		Ordinary:   true,
	}
	fallbackTS := time.Now().UnixMilli()
	docs := make([]searchDoc, 0, len(msgs))
	var maxAt int64
	var lastMsgAt int64
	turn := 0
	for i, m := range msgs {
		if m == nil || m.wbHidden || m.compact || m.Kind == "retry" {
			continue
		}
		turn++
		var loc TranscriptLoc
		if m.Location != nil {
			// Preserve exact real coordinates, including valid byte offset 0.
			loc = *m.Location
		} else if m.at > 0 || m.part > 0 {
			loc = TranscriptLoc{At: m.at, Part: m.part}
		} else {
			loc = TranscriptLoc{At: int64(i)}
		}
		if loc.At > maxAt {
			maxAt = loc.At
		}
		out := m.Output
		if m.fullOutput != "" {
			out = m.fullOutput
		}
		doc, ts := buildSessionTurnDoc(cand, generation, walkedMessage{
			Msg:        m,
			Loc:        loc,
			Turn:       turn,
			ToolOutput: out,
		}, turn, fallbackTS)
		if doc.DocID == "" {
			continue
		}
		if ts > lastMsgAt {
			lastMsgAt = ts
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		return 0
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	for attempt := 0; attempt < 2; attempt++ {
		preOK, preVer := s.isSessionSearchEligiblePreTx(cand, "")
		tx, err := s.sup.db.BeginTx(writeCtx, nil)
		if err != nil {
			return 0
		}
		eligible := preOK
		if eligible {
			eligible, err = s.isSessionSearchEligibleTx(writeCtx, tx, cand, preVer)
		}
		if errors.Is(err, errSessionIndexRetryCheck) {
			tx.Rollback()
			continue
		}
		if err != nil {
			tx.Rollback()
			return 0
		}
		if !eligible {
			_ = deleteSessionSearchStateTx(writeCtx, tx, cand.SessionKey)
			_ = tx.Commit()
			return 0
		}
		// If generation changed for this remote session, drop stale docs first.
		var prevGen string
		var prevOffset, prevLastMsg int64
		var prevTurn, prevDocCount int
		err = tx.QueryRowContext(writeCtx, `SELECT generation, indexed_offset, last_turn, last_msg_at, doc_count FROM search_session_state WHERE session_key=?`,
			cand.SessionKey).Scan(&prevGen, &prevOffset, &prevLastMsg, &prevTurn, &prevDocCount)
		if err == nil && generation != "" && prevGen != "" && prevGen != generation {
			if err := deleteSessionSearchDocsTxContext(writeCtx, tx, cand.SessionKey); err != nil {
				tx.Rollback()
				return 0
			}
			prevOffset, prevLastMsg, prevTurn, prevDocCount = 0, 0, 0, 0
		}
		docCount := prevDocCount
		for _, d := range docs {
			inserted, err := upsertSearchDocCounted(tx, d)
			if err != nil {
				tx.Rollback()
				return 0
			}
			if inserted {
				docCount++
			}
		}
		stateRow := sessionSearchStateRow{
			SessionKey:    cand.SessionKey,
			Machine:       cand.Machine,
			Kind:          cand.Kind,
			SessionID:     cand.SessionID,
			SourceType:    cand.SourceType,
			PaneID:        cand.PaneID,
			ExtID:         cand.ExtID,
			HistoryID:     cand.HistoryID,
			Title:         sessionDisplayTitle(cand.Title, cand.Cwd, cand.Kind),
			Cwd:           cand.Cwd,
			PathHash:      "remote:" + cand.Machine,
			Format:        cand.Kind,
			Generation:    firstNonEmpty(generation, prevGen),
			IndexedOffset: max(maxAt, prevOffset),
			LastTurn:      max(turn, prevTurn),
			DocCount:      docCount,
			LastMsgAt:     max(max(lastMsgAt, prevLastMsg), fallbackTS),
			UpdatedAt:     time.Now().UnixMilli(),
		}
		if err := upsertSessionSearchStateTxContext(writeCtx, tx, stateRow); err != nil {
			tx.Rollback()
			return 0
		}
		if err := tx.Commit(); err != nil {
			return 0
		}
		return len(docs)
	}
	return 0
}

func (s *Server) resolveRemoteSessionMeta(r *http.Request, machine string) (remoteSessionMeta, bool) {
	if s == nil || machine == "" || r == nil {
		return remoteSessionMeta{}, false
	}
	switch r.Pattern {
	case paneChatRoute, paneEarlierRoute:
		paneID := r.PathValue("id")
		if paneID == "" {
			return remoteSessionMeta{}, false
		}
		meta := remoteSessionMeta{
			Machine:    machine,
			SourceType: "pane",
			PaneID:     paneID,
		}
		if s.herdr != nil {
			callCtx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
			var resp struct {
				Agents []Agent `json:"agents"`
			}
			err := s.herdr.Call(callCtx, "agent.list", nil, &resp)
			cancel()
			if err == nil {
				for _, a := range resp.Agents {
					if a.PaneID != paneID {
						continue
					}
					if deref(a.Name) == routerName {
						return remoteSessionMeta{}, false
					}
					meta.Kind = deref(a.Agent)
					meta.Cwd = deref(a.Cwd)
					meta.Title = firstNonEmpty(a.TerminalTitle, deref(a.Name))
					if a.Session != nil {
						meta.SessionID = a.Session.Value
					}
					break
				}
			}
		}
		return meta, meta.Kind != ""
	case externalChatRoute, externalEarlierRoute:
		extID := r.PathValue("id")
		if extID == "" {
			return remoteSessionMeta{}, false
		}
		rawID, _ := split(extID)
		if cached, _ := remoteExternal.get(machine); cached != nil {
			for _, e := range cached {
				if e == nil {
					continue
				}
				if e.ID == extID || e.ID == rawID {
					return remoteSessionMeta{
						Machine:    machine,
						Kind:       e.Kind,
						SessionID:  e.Session,
						SourceType: "external",
						ExtID:      extID,
						Title:      e.Title,
						Cwd:        e.Cwd,
					}, true
				}
			}
		}
		return remoteSessionMeta{}, false
	}
	if r.URL.Path == "/api/transcript" {
		q := r.URL.Query()
		kind := q.Get("kind")
		session := q.Get("session")
		if kind == "" || session == "" {
			return remoteSessionMeta{}, false
		}
		meta := remoteSessionMeta{
			Machine:    machine,
			Kind:       kind,
			SessionID:  session,
			SourceType: "history",
			Cwd:        q.Get("cwd"),
		}
		history.Lock()
		s.loadHistory()
		for _, e := range history.list {
			if e != nil && e.Machine == machine && e.Session == session && externalKinds[e.Kind] == externalKinds[kind] {
				if e.isRouter() {
					history.Unlock()
					return remoteSessionMeta{}, false
				}
				meta.HistoryID = e.ID
				meta.Title = firstNonEmpty(e.Title, e.Name)
				if meta.Cwd == "" {
					meta.Cwd = e.Cwd
				}
				break
			}
		}
		history.Unlock()
		return meta, true
	}
	return remoteSessionMeta{}, false
}

func (s *Server) indexRemoteTranscriptJSON(ctx context.Context, r *http.Request, machine string, rawJSON []byte) {
	if s == nil || s.node || s.sup == nil || s.sup.db == nil || len(rawJSON) == 0 {
		return
	}
	if s.machineHasLocalSessionSearch(machine) {
		return
	}
	meta, ok := s.resolveRemoteSessionMeta(r, machine)
	if !ok {
		return
	}
	var page transcriptPage
	if err := json.Unmarshal(rawJSON, &page); err != nil || len(page.Messages) == 0 {
		return
	}
	s.indexRemoteSessionPage(ctx, meta, page.Generation, page.Messages)
}

// tapRemoteChatSearchIndex transparently forwards a remote node's SSE chat
// stream while ingesting "event: patch" (and legacy "event: messages") frames
// into the Hub search index for legacy nodes that lack local FTS5 indexing.
func (s *Server) tapRemoteChatSearchIndex(ctx context.Context, body io.ReadCloser, r *http.Request, machine string) io.ReadCloser {
	if s == nil || s.node || s.sup == nil || s.sup.db == nil {
		return body
	}
	if s.machineHasLocalSessionSearch(machine) {
		return body
	}
	meta, ok := s.resolveRemoteSessionMeta(r, machine)
	if !ok {
		return body
	}
	return s.newRemoteChatSearchTap(ctx, body, meta)
}

type remoteIndexBatch struct {
	gen  string
	msgs []*Message
}

func remoteMsgLocKey(m *Message, fallbackIdx int) TranscriptLoc {
	if m.Location != nil {
		return *m.Location
	}
	if m.at > 0 || m.part > 0 {
		return TranscriptLoc{At: m.at, Part: m.part}
	}
	return TranscriptLoc{At: int64(fallbackIdx)}
}

// coalesceRemoteIndexBatches collapses consecutive same-generation batches in
// strict FIFO order so the latest snapshot (including append_text deltas) wins
// at each coordinate while preserving generation transitions in exact order.
func coalesceRemoteIndexBatches(batches []remoteIndexBatch) []remoteIndexBatch {
	if len(batches) <= 1 {
		return batches
	}
	out := make([]remoteIndexBatch, 0, len(batches))
	for _, b := range batches {
		if len(b.msgs) == 0 {
			continue
		}
		if len(out) == 0 || out[len(out)-1].gen != b.gen {
			cp := make([]*Message, len(b.msgs))
			copy(cp, b.msgs)
			out = append(out, remoteIndexBatch{gen: b.gen, msgs: cp})
			continue
		}
		last := &out[len(out)-1]
		idxByLoc := make(map[TranscriptLoc]int, len(last.msgs))
		for i, m := range last.msgs {
			idxByLoc[remoteMsgLocKey(m, i)] = i
		}
		for i, m := range b.msgs {
			key := remoteMsgLocKey(m, i)
			if pos, exists := idxByLoc[key]; exists {
				last.msgs[pos] = m
			} else {
				idxByLoc[key] = len(last.msgs)
				last.msgs = append(last.msgs, m)
			}
		}
	}
	return out
}

func (s *Server) newRemoteChatSearchTap(ctx context.Context, body io.ReadCloser, meta remoteSessionMeta) io.ReadCloser {
	var stateMu sync.Mutex
	window := map[int]*Message{}
	curGen := ""
	tap := &remoteChatSearchTap{
		ReadCloser: body,
		input:      bufio.NewReader(body),
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
	}
	// Single ordered background writer goroutine guarantees SSE frames (e.g.
	// initial patch followed by append_text delta or generation switch) commit
	// in exact causal order and an older frame can never overwrite newer text.
	go func() {
		defer close(tap.done)
		for {
			tap.qMu.Lock()
			if len(tap.queue) == 0 {
				if tap.closed {
					tap.qMu.Unlock()
					return
				}
				tap.qMu.Unlock()
				<-tap.wake
				continue
			}
			batches := tap.queue
			tap.queue = nil
			tap.qMu.Unlock()

			for _, b := range coalesceRemoteIndexBatches(batches) {
				s.indexRemoteSessionPage(ctx, meta, b.gen, b.msgs)
			}
		}
	}()

	tap.onEvent = func(eventName string, payload []byte) {
		if eventName == "patch" {
			var patch msgPatch
			if err := json.Unmarshal(payload, &patch); err != nil {
				return
			}
			stateMu.Lock()
			if patch.Generation != "" && curGen != "" && patch.Generation != curGen {
				clear(window)
			}
			if patch.Generation != "" {
				curGen = patch.Generation
			}
			var toIndex []*Message
			if patch.AppendText != "" && patch.From > 0 {
				if prev := window[patch.From-1]; prev != nil {
					cp := *prev
					cp.Text += patch.AppendText
					window[patch.From-1] = &cp
					toIndex = append(toIndex, &cp)
				}
			}
			for i, m := range patch.Msgs {
				if m == nil {
					continue
				}
				cp := *m
				window[patch.From+i] = &cp
				toIndex = append(toIndex, &cp)
			}
			gen := curGen
			stateMu.Unlock()
			if len(toIndex) > 0 {
				tap.enqueue(gen, toIndex)
			}
			return
		}
		if eventName == "messages" {
			var page transcriptPage
			if err := json.Unmarshal(payload, &page); err != nil || len(page.Messages) == 0 {
				return
			}
			cp := make([]*Message, 0, len(page.Messages))
			for _, m := range page.Messages {
				if m == nil {
					continue
				}
				mc := *m
				cp = append(cp, &mc)
			}
			if len(cp) > 0 {
				tap.enqueue(page.Generation, cp)
			}
		}
	}
	return tap
}

type remoteChatSearchTap struct {
	io.ReadCloser
	input     *bufio.Reader
	onEvent   func(eventName string, payload []byte)
	output    []byte
	eventName string

	qMu    sync.Mutex
	queue  []remoteIndexBatch
	closed bool
	wake   chan struct{}
	done   chan struct{}
}

func (t *remoteChatSearchTap) enqueue(gen string, msgs []*Message) {
	t.qMu.Lock()
	if !t.closed {
		t.queue = append(t.queue, remoteIndexBatch{gen: gen, msgs: msgs})
		if len(t.queue) > 128 {
			t.queue = coalesceRemoteIndexBatches(t.queue)
		}
	}
	t.qMu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *remoteChatSearchTap) finishQueue() {
	t.qMu.Lock()
	t.closed = true
	t.qMu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *remoteChatSearchTap) waitIndexed(timeout time.Duration) bool {
	if t == nil || t.done == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-t.done:
		return true
	case <-timer.C:
		return false
	}
}

func (t *remoteChatSearchTap) Close() error {
	t.finishQueue()
	return t.ReadCloser.Close()
}

func (t *remoteChatSearchTap) Read(p []byte) (int, error) {
	for len(t.output) == 0 {
		line, err := t.input.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimRight(line, "\r\n")
			if bytes.HasPrefix(trimmed, []byte("event:")) {
				t.eventName = strings.TrimSpace(string(bytes.TrimPrefix(trimmed, []byte("event:"))))
			} else if (t.eventName == "patch" || t.eventName == "messages") && bytes.HasPrefix(trimmed, []byte("data:")) {
				payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
				if len(payload) > 0 && t.onEvent != nil {
					cp := append([]byte(nil), payload...)
					ev := t.eventName
					t.onEvent(ev, cp)
				}
				t.eventName = ""
			} else if len(trimmed) == 0 {
				t.eventName = ""
			}
			t.output = line
		}
		if err != nil {
			t.finishQueue()
			if len(t.output) > 0 {
				break
			}
			return 0, err
		}
	}
	n := copy(p, t.output)
	t.output = t.output[n:]
	return n, nil
}

func (s *Server) workerBlockedForSessionIndex(name, paneID, sessionID string) bool {
	if s.sup == nil {
		return false
	}
	s.sup.mu.Lock()
	defer s.sup.mu.Unlock()
	if s.sup.st == nil {
		return false
	}
	if name != "" {
		if w := s.sup.st.Workers[name]; w != nil {
			return s.sup.workerSearchBlockedLocked(w)
		}
	}
	for _, w := range s.sup.st.Workers {
		if w == nil {
			continue
		}
		if (paneID != "" && w.PaneID == paneID) || (sessionID != "" && w.Session == sessionID) {
			if w.Restricted || w.Conv != "" || w.LarkRequestTrigger != "" || w.DraftTrigger != "" ||
				strings.HasPrefix(w.Thread, extThreadPrefix) || strings.HasPrefix(w.Thread, draftThreadPrefix) {
				return true
			}
		}
	}
	return false
}

// collectSearchBlockedKeys returns session keys that are currently deleted or
// associated with restricted/external workers. Archived sessions remain searchable.
func (s *Server) collectSearchBlockedKeys() map[string]bool {
	blocked := map[string]bool{}
	if s == nil {
		return blocked
	}
	now := time.Now()
	if s.sessionIndexer != nil {
		s.sessionIndexer.deletedMu.Lock()
		for k, until := range s.sessionIndexer.deleted {
			if now.Before(until) {
				blocked[k] = true
			} else {
				delete(s.sessionIndexer.deleted, k)
			}
		}
		s.sessionIndexer.deletedMu.Unlock()
	}
	s.archiveEndingsMu.Lock()
	for k, until := range s.archiveEndings {
		if now.Before(until) {
			blocked[k] = true
		}
	}
	s.archiveEndingsMu.Unlock()
	if s.sup != nil {
		s.sup.mu.Lock()
		if s.sup.st != nil {
			for _, w := range s.sup.st.Workers {
				if w == nil || !s.sup.workerSearchBlockedLocked(w) {
					continue
				}
				if w.PaneID != "" {
					blocked["pane:"+w.PaneID] = true
				}
				if w.Session != "" {
					if kind := externalKinds[w.Kind]; kind != "" {
						blocked[sessionKey(w.Machine, kind, w.Session)] = true
					}
					for _, k := range []string{"claude", "codex", "agy"} {
						blocked[sessionKey(w.Machine, k, w.Session)] = true
					}
				}
			}
		}
		s.sup.mu.Unlock()
	}
	return blocked
}

// collectLocalSessionCandidates gathers active local panes, local external
// sessions, local history/session_lifecycle records, and local on-disk
// transcripts across Claude, Codex, and Antigravity (including >40, >30d, and
// archived sessions).
func (s *Server) collectLocalSessionCandidates(ctx context.Context) []sessionIndexCandidate {
	type rankedCand struct {
		cand sessionIndexCandidate
		rank int
	}
	byKey := map[string]rankedCand{}
	add := func(c sessionIndexCandidate, rank int) {
		if c.SessionKey == "" || c.Path == "" {
			return
		}
		if prev, exists := byKey[c.SessionKey]; exists {
			if rank < prev.rank {
				// Preserve archive flag and missing metadata from lower-priority
				// sources (e.g. session_lifecycle / disk archive flags) without
				// demoting pane/external/history priority.
				if c.Archived && !prev.cand.Archived && prev.rank <= 2 {
					prev.cand.Archived = true
				}
				if prev.cand.Title == "" && c.Title != "" {
					prev.cand.Title = c.Title
				}
				if prev.cand.Cwd == "" && c.Cwd != "" {
					prev.cand.Cwd = c.Cwd
				}
				if prev.cand.HistoryID == "" && c.HistoryID != "" {
					prev.cand.HistoryID = c.HistoryID
				}
				if c.LastAt > prev.cand.LastAt {
					prev.cand.LastAt = c.LastAt
				}
				byKey[c.SessionKey] = prev
				return
			}
			if rank == prev.rank {
				if c.Archived {
					prev.cand.Archived = true
				}
				if prev.cand.HistoryID == "" && c.HistoryID != "" {
					prev.cand.HistoryID = c.HistoryID
				}
				if prev.cand.Title == "" && c.Title != "" {
					prev.cand.Title = c.Title
				}
				if prev.cand.Cwd == "" && c.Cwd != "" {
					prev.cand.Cwd = c.Cwd
				}
				if c.LastAt > prev.cand.LastAt {
					prev.cand.LastAt = c.LastAt
				}
				byKey[c.SessionKey] = prev
				return
			}
			if prev.cand.Archived && !c.Archived && rank <= 2 {
				c.Archived = true
			}
			if c.HistoryID == "" && prev.cand.HistoryID != "" {
				c.HistoryID = prev.cand.HistoryID
			}
		}
		byKey[c.SessionKey] = rankedCand{cand: c, rank: rank}
	}

	// 1. Active local panes from herdr (scoped strictly to local machine "" so
	// unrelated or slow remote nodes are never dialed).
	if s.herdr != nil && ctx.Err() == nil {
		callCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		localAgents, _, _, _, err := s.herdr.agentsListedDetailed(withScopedAgentRoutes(withCachedLists(callCtx)), "")
		cancel()
		if err == nil {
			cache := map[string]*transcript{}
			for _, a := range localAgents {
				kind := deref(a.Agent)
				if kind == "" {
					continue
				}
				name := deref(a.Name)
				cwd := deref(a.Cwd)
				if name == routerName || s.isRouterSessionDir(cwd) {
					continue
				}
				sessID := ""
				if a.Session != nil {
					sessID = a.Session.Value
				}
				if s.workerBlockedForSessionIndex(name, a.PaneID, sessID) {
					continue
				}
				detail := agentDetail{
					Agent:                 a.Agent,
					Name:                  name,
					Status:                a.AgentStatus,
					Cwd:                   a.Cwd,
					Session:               a.Session,
					TerminalTitle:         a.TerminalTitle,
					TerminalTitleStripped: a.TerminalTitle,
				}
				tr := s.transcriptFor(a.PaneID, a.PaneID, detail, cache)
				if tr == nil || tr.path == "" || !tr.ordinary {
					continue
				}
				key := sessionKey("", kind, sessID)
				if sessID == "" {
					key = "pane:" + a.PaneID
				}
				title := firstNonEmpty(a.TerminalTitle, name)
				add(sessionIndexCandidate{
					SessionKey: key,
					Kind:       kind,
					SessionID:  sessID,
					SourceType: "pane",
					PaneID:     a.PaneID,
					Title:      title,
					Cwd:        cwd,
					Path:       tr.path,
					Format:     tr.format,
					Ordinary:   tr.ordinary,
					LastAt:     time.Now().UnixMilli(),
				}, 4)
			}
		}
	}

	// 2. Local external sessions.
	if ctx.Err() == nil {
		for _, e := range s.externalSessions() {
			if e == nil || e.path == "" || !s.ordinaryExternalTranscript(e) {
				continue
			}
			if s.workerBlockedForSessionIndex("", "", e.Session) {
				continue
			}
			kind := e.Kind
			if kind == "antigravity" {
				kind = "agy"
			}
			key := sessionKey("", kind, e.Session)
			if e.Session == "" {
				key = "ext:" + e.ID
			}
			ts := e.Updated
			if ts.IsZero() {
				ts = e.SourceUpdated
			}
			if ts.IsZero() {
				ts = e.HumanAt
			}
			if ts.IsZero() {
				ts = e.Started
			}
			add(sessionIndexCandidate{
				SessionKey: key,
				Kind:       kind,
				SessionID:  e.Session,
				SourceType: "external",
				ExtID:      e.ID,
				Title:      e.Title,
				Cwd:        s.expand(e.Cwd),
				Path:       e.path,
				Format:     e.format,
				Ordinary:   true,
				LastAt:     ts.UnixMilli(),
			}, 3)
		}
	}

	// 3. Local ended history sessions (no 30-day cap and no archive drop).
	if ctx.Err() == nil && !s.node {
		history.Lock()
		s.loadHistory()
		endedList := append([]*Ended(nil), history.list...)
		history.Unlock()
		nativeArchived := s.archivedIDs()
		for _, e := range endedList {
			if ctx.Err() != nil {
				break
			}
			if e == nil || e.Machine != "" || e.Session == "" || e.isRouter() {
				continue
			}
			cwd := s.expand(e.Cwd)
			if s.isRouterSessionDir(cwd) {
				continue
			}
			if s.workerBlockedForSessionIndex(e.Name, "", e.Session) {
				continue
			}
			kind := e.Kind
			if kind == "antigravity" {
				kind = "agy"
			}
			path, format := s.findTranscript(kind, "id", e.Session, "", cwd)
			if path == "" {
				continue
			}
			ts := e.HumanAt
			if ts.IsZero() {
				ts = e.Ended
			}
			add(sessionIndexCandidate{
				SessionKey: sessionKey("", kind, e.Session),
				Kind:       kind,
				SessionID:  e.Session,
				SourceType: "history",
				HistoryID:  e.ID,
				Title:      firstNonEmpty(e.Title, e.Name),
				Cwd:        cwd,
				Path:       path,
				Format:     format,
				Ordinary:   true,
				Archived:   hasOwnArchive(kind) && nativeArchived[e.Session],
				LastAt:     ts.UnixMilli(),
			}, 2)
		}
	}

	// 4. Local session_lifecycle records (unbounded beyond 40 history.list rows,
	// no 30-day cutoff, includes archived sessions with Archived=true).
	if ctx.Err() == nil && !s.node && s.sup != nil && s.sup.db != nil {
		rows, err := s.sup.db.QueryContext(ctx, `SELECT id, kind, session, name, title, cwd, stopped, archived, native
			FROM session_lifecycle WHERE machine = '' ORDER BY max(stopped, archived, native) DESC`)
		if err == nil {
			for rows.Next() {
				if ctx.Err() != nil {
					break
				}
				var id, kind, sess, name, title, cwd string
				var stopped, archived, native int64
				if rows.Scan(&id, &kind, &sess, &name, &title, &cwd, &stopped, &archived, &native) != nil {
					continue
				}
				if sess == "" || name == routerName {
					continue
				}
				if k := externalKinds[kind]; k != "" {
					kind = k
				}
				if kind == "" {
					continue
				}
				expCwd := s.expand(cwd)
				if s.isRouterSessionDir(expCwd) || s.workerBlockedForSessionIndex(name, "", sess) {
					continue
				}
				path, format := s.findTranscript(kind, "id", sess, "", expCwd)
				if path == "" {
					continue
				}
				add(sessionIndexCandidate{
					SessionKey: sessionKey("", kind, sess),
					Kind:       kind,
					SessionID:  sess,
					SourceType: "history",
					HistoryID:  id,
					Title:      firstNonEmpty(title, name),
					Cwd:        expCwd,
					Path:       path,
					Format:     format,
					Ordinary:   true,
					Archived:   archived > 0 || native > 0,
					LastAt:     max(stopped, archived, native),
				}, 2)
			}
			rows.Close()
		}
	}

	// 5. Local disk transcript sources across Claude, Codex, and Antigravity
	// (covers all historical and archived sessions on both Nodes and Hub).
	if ctx.Err() == nil {
		for _, dc := range s.collectLocalDiskSessionCandidatesCached(ctx) {
			if ctx.Err() != nil {
				break
			}
			add(dc, 1)
		}
	}

	out := make([]sessionIndexCandidate, 0, len(byKey))
	for _, rc := range byKey {
		out = append(out, rc.cand)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastAt != out[j].LastAt {
			return out[i].LastAt > out[j].LastAt
		}
		return out[i].SessionKey < out[j].SessionKey
	})
	return out
}

func (s *Server) startSessionSearchIndexer() {
	if s == nil || s.sessionSearchIndexDB() == nil {
		return
	}
	idx := s.getSessionIndexer()
	idx.started.Do(func() {
		idx.bgWG.Add(1)
		go func() {
			defer idx.bgWG.Done()
			stopCh := idx.stopCh
			var supStop <-chan struct{}
			if s.sup != nil {
				supStop = s.sup.searchStopNotify()
			}
			wait := func(d time.Duration) bool {
				timer := time.NewTimer(d)
				defer timer.Stop()
				select {
				case <-stopCh:
					return false
				case <-supStop:
					return false
				case <-timer.C:
					return true
				}
			}
			if !wait(2 * time.Second) {
				return
			}
			for {
				if s.searchSessionStopped() {
					return
				}
				more := s.runSessionSearchIndexPassBatch(searchSessionBgSliceBudget, true, searchSessionBgCatchupBatch)
				delay := searchSessionBgInterval
				if more {
					delay = searchSessionBgCatchupDelay
				}
				if !wait(delay) {
					return
				}
			}
		}()
	})
}

func (s *Server) runSessionSearchIndexPass(sliceBudget time.Duration, respectFG bool) {
	s.runSessionSearchIndexPassBatch(sliceBudget, respectFG, 0)
}

// runSessionSearchIndexPassBatch runs one paced indexing pass over local
// candidates. When maxIndexed > 0, it caps the number of newly indexed/updated
// sessions per pass and returns true if more unindexed historical sessions
// remain for low-priority background catch-up.
func (s *Server) runSessionSearchIndexPassBatch(sliceBudget time.Duration, respectFG bool, maxIndexed int) bool {
	db := s.sessionSearchIndexDB()
	if s == nil || db == nil || s.searchSessionStopped() {
		return false
	}
	idx := s.getSessionIndexer()
	if !idx.mu.TryLock() {
		return false
	}
	defer idx.mu.Unlock()
	idx.indexing.Store(true)
	defer idx.indexing.Store(false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopCh := idx.stopCh
	var supStop <-chan struct{}
	if s.sup != nil {
		supStop = s.sup.searchStopNotify()
	}
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-supStop:
			cancel()
		case <-ctx.Done():
		}
	}()

	candidates := s.collectLocalSessionCandidatesCached(ctx)
	progressed := 0
	yieldedAny := false
	for i, cand := range candidates {
		if ctx.Err() != nil || s.searchSessionStopped() {
			return false
		}
		if respectFG && idx.fgBusy() {
			return true
		}
		n, err := idx.indexSessionCandidate(ctx, db, cand, sliceBudget, respectFG, s)
		if errors.Is(err, errSessionIndexYielded) {
			yieldedAny = true
			if respectFG && idx.fgBusy() {
				return true
			}
			progressed++
			if maxIndexed > 0 && progressed >= maxIndexed {
				return true
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(15 * time.Millisecond):
			}
			continue
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("search: session index %s: %v", cand.SessionKey, err)
			continue
		}
		if n > 0 {
			progressed++
			if maxIndexed > 0 && progressed >= maxIndexed && i+1 < len(candidates) {
				return true
			}
			if respectFG {
				select {
				case <-ctx.Done():
					return false
				case <-time.After(searchSessionBgPacingDelay):
				}
			}
		}
	}
	return yieldedAny
}

func (s *Server) collectLocalSessionCandidatesCached(ctx context.Context) []sessionIndexCandidate {
	idx := s.getSessionIndexer()
	now := time.Now()
	idx.candCacheMu.Lock()
	if len(idx.candCache) > 0 && now.Sub(idx.candCacheAt) < searchSessionCandCacheTTL {
		cached := append([]sessionIndexCandidate(nil), idx.candCache...)
		idx.candCacheMu.Unlock()
		return cached
	}
	idx.candCacheMu.Unlock()

	cands := s.collectLocalSessionCandidates(ctx)
	if ctx.Err() == nil {
		idx.candCacheMu.Lock()
		idx.candCache = append([]sessionIndexCandidate(nil), cands...)
		idx.candCacheAt = time.Now()
		idx.candCacheMu.Unlock()
	}
	return cands
}

// triggerSessionSearchRefresh kicks off a bounded, coalesced background index
// refresh without blocking foreground SearchSessions queries.
func (s *Server) triggerSessionSearchRefresh() {
	if s == nil || s.sessionSearchIndexDB() == nil || s.searchSessionStopped() {
		return
	}
	idx := s.getSessionIndexer()
	now := time.Now()
	idx.refreshMu.Lock()
	if idx.refreshInFly || (!idx.refreshLastAt.IsZero() && now.Sub(idx.refreshLastAt) < searchSessionRefreshCooldown) {
		idx.refreshMu.Unlock()
		return
	}
	idx.refreshInFly = true
	idx.refreshLastAt = now
	idx.refreshWG.Add(1)
	idx.refreshMu.Unlock()

	go func() {
		defer idx.refreshWG.Done()
		defer func() {
			idx.refreshMu.Lock()
			idx.refreshInFly = false
			idx.refreshMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		stopDone := make(chan struct{})
		defer close(stopDone)
		stopCh := idx.stopCh
		var supStop <-chan struct{}
		if s.sup != nil {
			supStop = s.sup.searchStopNotify()
		}
		go func() {
			select {
			case <-stopCh:
				cancel()
			case <-supStop:
				cancel()
			case <-stopDone:
			}
		}()
		s.syncSessionSearchQuick(ctx, searchSessionQuickSyncBudget)
	}()
}

// syncSessionSearchQuick performs a bounded pass over local sessions so recent
// messages become searchable promptly.
func (s *Server) syncSessionSearchQuick(ctx context.Context, budget time.Duration) {
	db := s.sessionSearchIndexDB()
	if s == nil || db == nil || s.searchSessionStopped() {
		return
	}
	idx := s.getSessionIndexer()
	if !idx.mu.TryLock() {
		return
	}
	defer idx.mu.Unlock()
	idx.indexing.Store(true)
	defer idx.indexing.Store(false)

	passCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline := time.Now().Add(budget)
	candidates := s.collectLocalSessionCandidatesCached(passCtx)
	for _, cand := range candidates {
		rem := time.Until(deadline)
		if rem <= 10*time.Millisecond || passCtx.Err() != nil || s.searchSessionStopped() {
			return
		}
		_, _ = idx.indexSessionCandidate(passCtx, db, cand, rem, false, s)
	}
}

func (s *Server) loadLocalArchivedSessionKeys(ctx context.Context, db *sql.DB) map[string]bool {
	out := map[string]bool{}
	if db == nil {
		return out
	}
	if rows, err := db.QueryContext(ctx, `SELECT session_key FROM search_session_state WHERE archived > 0`); err == nil {
		for rows.Next() {
			var key string
			if rows.Scan(&key) == nil && key != "" {
				out[key] = true
			}
		}
		rows.Close()
	}
	if s != nil && !s.node && s.sup != nil && s.sup.db != nil {
		if rows, err := s.sup.db.QueryContext(ctx, `SELECT key FROM session_lifecycle WHERE archived > 0 OR native > 0`); err == nil {
			for rows.Next() {
				var key string
				if rows.Scan(&key) == nil && key != "" {
					out[key] = true
				}
			}
			rows.Close()
		}
	}
	return out
}

// countIndexedSessions returns the exact total number of searchable indexed
// sessions (including archived sessions) without a 200-row cap.
func (s *Server) countIndexedSessions(ctx context.Context, db *sql.DB, blocked map[string]bool, excludeMachines map[string]bool) (int, error) {
	if db == nil {
		return 0, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT st.session_key, st.machine FROM search_session_state st WHERE st.doc_count > 0`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var key, machine string
		if err := rows.Scan(&key, &machine); err != nil {
			return 0, err
		}
		if blocked[key] || (machine != "" && excludeMachines[machine]) {
			continue
		}
		total++
	}
	return total, rows.Err()
}

func (s *Server) listIndexedSessions(ctx context.Context, db *sql.DB, blocked map[string]bool, excludeMachines map[string]bool, archivedKeys map[string]bool) ([]sessionSearchOption, error) {
	if db == nil {
		return []sessionSearchOption{}, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT st.session_key, st.machine, st.kind, st.session_id, st.source_type, st.pane_id, st.ext_id, st.history_id, st.title, st.cwd, st.last_msg_at, st.doc_count, st.archived
		FROM search_session_state st
		WHERE st.doc_count > 0
		ORDER BY st.last_msg_at DESC, st.updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sessionSearchOption{}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var o sessionSearchOption
		var archived int
		if err := rows.Scan(&o.SessionKey, &o.Machine, &o.Kind, &o.Session, &o.SourceType, &o.PaneID, &o.ExtID, &o.HistoryID, &o.Title, &o.Cwd, &o.LastMsgAt, &o.DocCount, &archived); err != nil {
			return nil, err
		}
		if blocked[o.SessionKey] || (o.Machine != "" && excludeMachines[o.Machine]) {
			continue
		}
		o.Archived = archived != 0 || archivedKeys[o.SessionKey]
		o.SessionRef = canonicalSessionRef(o.SourceType, o.PaneID, o.ExtID, o.HistoryID)
		o.Title = sessionDisplayTitle(o.Title, o.Cwd, o.Kind)
		out = append(out, o)
		if len(out) >= 200 {
			break
		}
	}
	return out, rows.Err()
}

func (s *Server) cachedMachinesMap(ctx context.Context, db *sql.DB, blocked map[string]bool) map[string]bool {
	out := map[string]bool{}
	if db == nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT st.session_key, st.machine FROM search_session_state st WHERE st.machine != '' AND st.doc_count > 0`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		if ctx.Err() != nil {
			break
		}
		var key, machine string
		if err := rows.Scan(&key, &machine); err != nil {
			break
		}
		if blocked[key] || machine == "" {
			continue
		}
		out[machine] = true
	}
	return out
}

func (s *Server) sessionSearchCoverageInfo(indexedCount, matchedSessions int, cachedMachines map[string]bool) sessionSearchCoverage {
	cov := sessionSearchCoverage{
		IndexedSessions: indexedCount,
		MatchedSessions: matchedSessions,
		Indexing:        s.sessionIndexer != nil && s.sessionIndexer.indexing.Load(),
	}
	if !s.node && s.herdr != nil {
		for _, m := range s.herdr.Machines() {
			if m.Local || m.Online {
				continue
			}
			cov.OfflineMachines++
			if cachedMachines[m.ID] || (m.Name != "" && cachedMachines[m.Name]) {
				cov.OfflineCachedMachines++
			}
			name := firstNonEmpty(m.Name, m.ID)
			if name != "" {
				cov.OfflineMachineNames = append(cov.OfflineMachineNames, name)
			}
		}
	}
	return cov
}

// searchLocalSessionIndex queries this process's local SQLite FTS5 session
// index (herd.db on Hub or session_search.db on Node).
func (s *Server) searchLocalSessionIndex(
	ctx context.Context,
	req sessionSearchRequest,
	extraBlocked map[string]bool,
	excludeMachines map[string]bool,
	triggerRefresh bool,
) (sessionSearchResponse, error) {
	q := strings.TrimSpace(req.Query)
	resp := sessionSearchResponse{
		Query:    q,
		Results:  []sessionSearchHit{},
		Sessions: []sessionSearchOption{},
	}
	db := s.sessionSearchIndexDB()
	if s == nil || db == nil {
		return resp, nil
	}
	if err := ctx.Err(); err != nil {
		return resp, err
	}
	if triggerRefresh {
		idx := s.getSessionIndexer()
		doneFG := idx.beginForeground()
		defer doneFG()
		s.triggerSessionSearchRefresh()
		if err := ctx.Err(); err != nil {
			return resp, err
		}
	}

	blocked := s.collectSearchBlockedKeys()
	for k := range extraBlocked {
		blocked[k] = true
	}
	archivedKeys := s.loadLocalArchivedSessionKeys(ctx, db)
	cachedMachines := s.cachedMachinesMap(ctx, db, blocked)
	indexedCount, err := s.countIndexedSessions(ctx, db, blocked, excludeMachines)
	if err != nil {
		return resp, fmt.Errorf("count indexed sessions: %w", err)
	}
	sessions, err := s.listIndexedSessions(ctx, db, blocked, excludeMachines, archivedKeys)
	if err != nil {
		return resp, fmt.Errorf("list indexed sessions: %w", err)
	}
	resp.Sessions = sessions
	resp.Coverage = s.sessionSearchCoverageInfo(indexedCount, 0, cachedMachines)
	if q == "" && !req.Browse {
		return resp, nil
	}

	maxLim := searchSessionMaxLimit
	if s.node || len(excludeMachines) > 0 {
		maxLim = nodeSessionSearchFanoutMaxLimit
	}
	limit := req.Limit
	if limit <= 0 {
		limit = searchSessionDefaultLimit
	} else if limit > maxLim {
		limit = maxLim
	}

	engine := normalizeSessionEngine(req.Engine)
	role := normalizeSessionRole(req.Role)
	cutoff := sinceCutoffMS(req.Since, time.Now())
	sessionFilter := strings.TrimSpace(req.Session)

	where := []string{
		"d.kind = 'session_turn'",
	}
	var filterArgs []any
	if len(excludeMachines) > 0 {
		ms := make([]string, 0, len(excludeMachines))
		for m := range excludeMachines {
			if m != "" {
				ms = append(ms, m)
			}
		}
		sort.Strings(ms)
		if len(ms) > 0 {
			marks := strings.TrimSuffix(strings.Repeat("?,", len(ms)), ",")
			where = append(where, "COALESCE(json_extract(d.route_json, '$.machine'), '') NOT IN ("+marks+")")
			for _, m := range ms {
				filterArgs = append(filterArgs, m)
			}
		}
	}
	if engine != "" {
		where = append(where, "json_extract(d.route_json, '$.kind') = ?")
		filterArgs = append(filterArgs, engine)
	}
	if role != "" {
		where = append(where, "json_extract(d.route_json, '$.role') = ?")
		filterArgs = append(filterArgs, role)
	}
	if cutoff > 0 {
		where = append(where, "d.ts >= ?")
		filterArgs = append(filterArgs, cutoff)
	}
	if sessionFilter != "" {
		if blocked[sessionFilter] {
			return resp, nil
		}
		where = append(where, "json_extract(d.route_json, '$.session_key') = ?")
		filterArgs = append(filterArgs, sessionFilter)
	}
	// Apply runtime blocked keys in SQL before ORDER BY and LIMIT so sparse
	// unblocked hits are never truncated by a candidate cap.
	if len(blocked) > 0 {
		keys := make([]string, 0, len(blocked))
		for k := range blocked {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) <= 400 {
			marks := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
			where = append(where, "json_extract(d.route_json, '$.session_key') NOT IN ("+marks+")")
			for _, k := range keys {
				filterArgs = append(filterArgs, k)
			}
		} else {
			blockedJSON, err := json.Marshal(keys)
			if err != nil {
				return resp, fmt.Errorf("marshal blocked session keys: %w", err)
			}
			where = append(where, "json_extract(d.route_json, '$.session_key') NOT IN (SELECT value FROM json_each(?))")
			filterArgs = append(filterArgs, string(blockedJSON))
		}
	}

	match, groups := buildFTSQuery(q)
	subTerms := substringSearchTerms(q)
	if q != "" && match == "" && len(subTerms) == 0 {
		return resp, nil
	}
	terms := splitTranscriptTerms(q, req.CaseSensitive)
	// Push exact case-sensitive predicates into SQLite WHERE before ORDER BY
	// and LIMIT so sparse exact matches past thousands of case-folded FTS
	// candidates remain reachable without scanning or truncating non-matches.
	if req.CaseSensitive {
		for _, term := range terms {
			where = append(where, `instr(coalesce(d.title,'') || char(10) || coalesce(d.meta,'') || char(10) || coalesce(d.body,''), ?) > 0`)
			filterArgs = append(filterArgs, string(term))
		}
	}
	whereSQL := " AND " + strings.Join(where, " AND ")
	nowMS := time.Now().UnixMilli()

	makeFTSPlan := func(m string, loose bool) searchQueryPlan {
		return searchQueryPlan{
			fromWhere: `FROM search_fts JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid WHERE search_fts MATCH ?` + whereSQL,
			args:      append([]any{m}, filterArgs...),
			rankExpr:  `(-bm25(search_fts,0.0,0.0,3.0,2.0,1.0))`,
			orderSQL:  searchRankExpr() + " DESC, d.ts DESC, d.id DESC",
			orderArgs: []any{nowMS},
			loose:     loose,
		}
	}
	makeSubstringPlan := func() searchQueryPlan {
		conds := make([]string, len(subTerms))
		args := make([]any, 0, len(filterArgs)+len(subTerms))
		args = append(args, filterArgs...)
		for i, t := range subTerms {
			conds[i] = `instr(lower(d.title || char(10) || d.meta || char(10) || d.body), ?) > 0`
			args = append(args, t)
		}
		orderArgs := make([]any, 0, len(subTerms)*2+1)
		for _, t := range subTerms {
			orderArgs = append(orderArgs, t, t)
		}
		orderArgs = append(orderArgs, nowMS)
		return searchQueryPlan{
			fromWhere: `FROM search_docs d WHERE 1=1` + whereSQL + ` AND ` + strings.Join(conds, ` AND `),
			args:      args,
			rankExpr:  `1.0`,
			orderSQL:  substringRankExpr(len(subTerms)) + " DESC, d.ts DESC, d.id DESC",
			orderArgs: orderArgs,
		}
	}

	needGoFilter := req.CaseSensitive || len(blocked) > 400
	var plan searchQueryPlan
	count := 0
	tryPlan := func(p searchQueryPlan) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if needGoFilter {
			ok, err := searchExistsDB(ctx, db, `SELECT 1 `+p.fromWhere+` LIMIT 1`, p.args)
			if err != nil {
				return false, fmt.Errorf("session search exists: %w", err)
			}
			if ok {
				plan, count = p, 1
				return true, nil
			}
			return false, nil
		}
		n, err := searchCountDB(ctx, db, `SELECT COUNT(*) `+p.fromWhere, p.args)
		if err != nil {
			return false, fmt.Errorf("session search count: %w", err)
		}
		if n > 0 {
			plan, count = p, n
			return true, nil
		}
		return false, nil
	}

	if q == "" {
		if _, err := tryPlan(searchQueryPlan{
			fromWhere: "FROM search_docs d WHERE 1=1" + whereSQL,
			args:      filterArgs,
			rankExpr:  "0.0",
			orderSQL:  "d.ts DESC, d.id DESC",
		}); err != nil {
			return resp, err
		}
	}
	if match != "" {
		if _, err := tryPlan(makeFTSPlan(match, false)); err != nil {
			return resp, err
		}
	}
	if count == 0 && len(groups) > 0 {
		if pm := ftsPrefixQuery(groups); pm != "" && pm != match {
			if _, err := tryPlan(makeFTSPlan(pm, false)); err != nil {
				return resp, err
			}
		}
	}
	var looseFallbacks []ftsFallback
	if count == 0 && len(groups) > 0 {
		for _, fb := range ftsFallbackQueries(groups) {
			if fb.query == "" || fb.query == match {
				continue
			}
			if fb.loose {
				looseFallbacks = append(looseFallbacks, fb)
				continue
			}
			ok, err := tryPlan(makeFTSPlan(fb.query, false))
			if err != nil {
				return resp, err
			}
			if ok {
				break
			}
		}
	}
	if count == 0 && len(subTerms) > 0 {
		if _, err := tryPlan(makeSubstringPlan()); err != nil {
			return resp, err
		}
	}
	if count == 0 {
		for _, fb := range looseFallbacks {
			ok, err := tryPlan(makeFTSPlan(fb.query, true))
			if err != nil {
				return resp, err
			}
			if ok {
				break
			}
		}
	}
	if count == 0 {
		return resp, nil
	}

	offset := decodeSearchCursor(req.Cursor)
	baseArgs := append(append([]any{}, plan.args...), plan.orderArgs...)
	selectSQL := `SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,` +
		plan.rankExpr + ` AS rank ` + plan.fromWhere + ` ORDER BY ` + plan.orderSQL
	pageSQL := selectSQL + ` LIMIT ? OFFSET ?`

	toHit := func(r searchRawRow, rt sessionSearchRoute) sessionSearchHit {
		flatIdx, _ := matchTranscriptTerms(oneLine(r.body), terms, req.CaseSensitive)
		snip := snippetAroundRune(r.body, flatIdx, terms)
		return sessionSearchHit{
			DocID:      r.docID,
			SessionKey: rt.SessionKey,
			SessionRef: normalizeSessionRef(rt.SessionRef),
			SourceType: rt.SourceType,
			PaneID:     rt.PaneID,
			ExtID:      rt.ExtID,
			HistoryID:  rt.HistoryID,
			Machine:    rt.Machine,
			Kind:       rt.Kind,
			Session:    rt.Session,
			Cwd:        rt.Cwd,
			Title:      sessionDisplayTitle(rt.Title, rt.Cwd, rt.Kind),
			Role:       rt.Role,
			ToolName:   rt.ToolName,
			Turn:       rt.Turn,
			At:         r.ts,
			Loc:        TranscriptLoc{At: rt.At, Part: rt.Part, Slot: rt.Slot},
			Generation: rt.Generation,
			Archived:   rt.Archived || archivedKeys[rt.SessionKey],
			Snippet:    snip,
			Score:      r.rank + r.boost + searchRecencyBonus(nowMS, r.ts),
		}
	}

	var hits []sessionSearchHit
	var total int
	var matchedSessions int
	totalCapped := false
	hasMore := false
	nextOffset := 0

	if !needGoFilter {
		args := append(append([]any{}, baseArgs...), limit+1, offset)
		rows, err := searchRowsDB(ctx, db, pageSQL, args)
		if err != nil {
			return resp, fmt.Errorf("session search rows: %w", err)
		}
		if len(rows) > limit {
			hasMore = true
			nextOffset = offset + limit
			rows = rows[:limit]
		}
		hits = make([]sessionSearchHit, 0, len(rows))
		for _, r := range rows {
			var rt sessionSearchRoute
			_ = json.Unmarshal([]byte(r.routeJSON), &rt)
			hits = append(hits, toHit(r, rt))
		}
		total = count
		nSess, err := searchCountDB(ctx, db, `SELECT COUNT(DISTINCT json_extract(d.route_json, '$.session_key')) `+plan.fromWhere, plan.args)
		if err != nil {
			return resp, fmt.Errorf("session search distinct sessions: %w", err)
		}
		matchedSessions = nSess
	} else {
		matchLimit := max(searchSessionFilterMatchCap, offset+limit)
		streamSQL := selectSQL + ` LIMIT ?`
		streamArgs := append(append([]any{}, baseArgs...), matchLimit+1)

		allMatchedSess := map[string]bool{}
		exactTotal := 0
		foundBeyondMatchLimit := false

		err := scanSearchRowsDB(ctx, db, streamSQL, streamArgs, func(r searchRawRow) (bool, error) {
			var rt sessionSearchRoute
			_ = json.Unmarshal([]byte(r.routeJSON), &rt)
			if exactTotal >= matchLimit {
				totalCapped = true
				foundBeyondMatchLimit = true
				return false, nil
			}
			if rt.SessionKey != "" {
				allMatchedSess[rt.SessionKey] = true
			}
			if exactTotal >= offset && len(hits) < limit {
				hits = append(hits, toHit(r, rt))
			}
			exactTotal++
			return true, nil
		})
		if err != nil {
			return resp, fmt.Errorf("session search rows: %w", err)
		}
		total = exactTotal
		matchedSessions = len(allMatchedSess)
		if offset+len(hits) < exactTotal || foundBeyondMatchLimit {
			hasMore = true
			nextOffset = offset + len(hits)
		}
	}

	if hits == nil {
		hits = []sessionSearchHit{}
	}
	resp.Results = hits
	resp.Total = total
	resp.TotalCapped = totalCapped
	resp.HasMore = hasMore
	if hasMore {
		resp.NextCursor = encodeSearchCursor(nextOffset)
	}
	resp.Coverage = s.sessionSearchCoverageInfo(indexedCount, matchedSessions, cachedMachines)
	return resp, nil
}

// searchSessionsAuth enforces hub auth + leader capability rejection (403) +
// authorizeSuperSearch for POST /api/search/sessions.
func (s *Server) searchSessionsAuth(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		if s.sup != nil {
			s.sup.mu.Lock()
			isLeader := s.sup.isLeaderCapabilityLocked(r)
			s.sup.mu.Unlock()
			if isLeader {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "此命令超出当前任务的范围"})
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	if !s.node {
		setDualHeader(w.Header(), "X-Duomu-Web", s.webBuild())
	}
	if !s.authorizeSuperSearch(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var req sessionSearchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的搜索请求"})
		return
	}
	resp, err := s.SearchSessions(r.Context(), req)
	if err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		log.Printf("search sessions: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索失败，请稍后重试"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
