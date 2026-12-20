package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	searchScopeSession               = "session"
	searchSessionTurnMaxBodyBytes    = 8192
	searchSessionSmallRescanBytes    = 2 << 20 // 2 MiB: cheap to rescan cleanly on update
	searchSessionLookback            = 30 * 24 * time.Hour
	searchSessionBgInterval          = 20 * time.Second
	searchSessionBgSliceBudget       = 40 * time.Millisecond
	searchSessionQuickSyncBudget     = 250 * time.Millisecond
	searchSessionBatchSize           = 100
	searchSessionDefaultLimit        = 40
	searchSessionMaxLimit            = 100
	searchSessionDocPrefix           = "st:"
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
}

type sessionSearchRequest struct {
	Query         string `json:"query"`
	Engine        string `json:"engine,omitempty"`        // "" | claude | codex | agy
	Role          string `json:"role,omitempty"`          // "" | user | assistant | tool
	Since         string `json:"since,omitempty"`         // "" | all | today | 7d | 30d
	Session       string `json:"session,omitempty"`       // optional session_key filter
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
}

type sessionSearchCoverage struct {
	IndexedSessions     int      `json:"indexed_sessions"`
	MatchedSessions     int      `json:"matched_sessions"`
	OfflineMachines     int      `json:"offline_machines"`
	OfflineMachineNames []string `json:"offline_machine_names,omitempty"`
	Indexing            bool     `json:"indexing,omitempty"`
}

type sessionSearchResponse struct {
	Query      string                `json:"query"`
	Total      int                   `json:"total"`
	HasMore    bool                  `json:"has_more"`
	NextCursor string                `json:"next_cursor,omitempty"`
	Results    []sessionSearchHit    `json:"results"`
	Sessions   []sessionSearchOption `json:"sessions"`
	Coverage   sessionSearchCoverage `json:"coverage"`
}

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
}

type sessionSearchIndexer struct {
	mu       sync.Mutex
	fgActive atomic.Int32
	indexing atomic.Bool
	started  sync.Once
}

func (s *Server) getSessionIndexer() *sessionSearchIndexer {
	if s.sessionIndexer == nil {
		s.sessionIndexer = &sessionSearchIndexer{}
	}
	return s.sessionIndexer
}

func (idx *sessionSearchIndexer) beginForeground() func() {
	idx.fgActive.Add(1)
	return func() { idx.fgActive.Add(-1) }
}

func (idx *sessionSearchIndexer) fgBusy() bool {
	return idx.fgActive.Load() > 0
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
			return "#/e/" + url.PathEscape(extID)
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
		return "#/e/" + url.PathEscape(extID)
	}
	if historyID != "" {
		return "#/h/" + url.PathEscape(historyID)
	}
	return "#/collie"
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

// deleteSessionSearchDocs removes all indexed turns and cursor state for a
// session (e.g. when archived or deleted).
func deleteSessionSearchDocs(db *sql.DB, sessionKey string) error {
	if db == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	low, high := sessionDocPrefix(sessionKey)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?)`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM search_session_state WHERE session_key=?`, sessionKey); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteSessionSearchDocsTx(tx *sql.Tx, sessionKey string) error {
	if tx == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	low, high := sessionDocPrefix(sessionKey)
	if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?)`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM search_docs WHERE kind=? AND doc_id >= ? AND doc_id < ?`,
		searchKindSessionTurn, low, high); err != nil {
		return err
	}
	return nil
}

func loadSessionSearchState(db *sql.DB, sessionKey string) (sessionSearchStateRow, bool, error) {
	var row sessionSearchStateRow
	err := db.QueryRow(`SELECT session_key, machine, kind, session_id, source_type, pane_id, ext_id, history_id,
		title, cwd, path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at
		FROM search_session_state WHERE session_key=?`, sessionKey).Scan(
		&row.SessionKey, &row.Machine, &row.Kind, &row.SessionID, &row.SourceType,
		&row.PaneID, &row.ExtID, &row.HistoryID, &row.Title, &row.Cwd,
		&row.PathHash, &row.Format, &row.Generation, &row.IndexedOffset,
		&row.LastTurn, &row.DocCount, &row.LastMsgAt, &row.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, err
	}
	return row, true, nil
}

func upsertSessionSearchStateTx(tx *sql.Tx, row sessionSearchStateRow) error {
	_, err := tx.Exec(`INSERT INTO search_session_state(
			session_key, machine, kind, session_id, source_type, pane_id, ext_id, history_id,
			title, cwd, path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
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
			updated_at=excluded.updated_at`,
		row.SessionKey, row.Machine, row.Kind, row.SessionID, row.SourceType,
		row.PaneID, row.ExtID, row.HistoryID, row.Title, row.Cwd,
		row.PathHash, row.Format, row.Generation, row.IndexedOffset,
		row.LastTurn, row.DocCount, row.LastMsgAt, row.UpdatedAt,
	)
	return err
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
		body = truncateUTF8Bytes(body, searchSessionTurnMaxBodyBytes)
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

var errSessionIndexYielded = errors.New("session index yielded to foreground")

// indexSessionCandidate incrementally indexes one session transcript into
// search_docs + search_fts and updates search_session_state.
func (idx *sessionSearchIndexer) indexSessionCandidate(
	ctx context.Context,
	db *sql.DB,
	cand sessionIndexCandidate,
	budget time.Duration,
	respectFG bool,
) (int, error) {
	if db == nil || cand.Path == "" || cand.SessionKey == "" {
		return 0, nil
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
		// For compressed Codex rollouts, fileGeneration covers the .zst file;
		// index via openTranscript when generation changes.
		size = -1
	}
	pathHash := hashTranscriptPath(resolved)
	title := sessionDisplayTitle(cand.Title, cand.Cwd, cand.Kind)
	fallbackTS := cand.LastAt
	if fallbackTS <= 0 {
		fallbackTS = fi.ModTime().UnixMilli()
	}

	existing, hasExisting, err := loadSessionSearchState(db, cand.SessionKey)
	if err != nil {
		return 0, err
	}

	upToDate := hasExisting && existing.PathHash == pathHash && existing.Generation == generation &&
		((size >= 0 && existing.IndexedOffset >= size) || (size < 0 && existing.IndexedOffset > 0))
	if upToDate {
		// Keep display metadata fresh if a pane title or lifecycle type changed.
		if existing.Title != title || existing.SourceType != cand.SourceType ||
			existing.PaneID != cand.PaneID || existing.ExtID != cand.ExtID || existing.HistoryID != cand.HistoryID {
			existing.Title = title
			existing.SourceType = cand.SourceType
			existing.PaneID = cand.PaneID
			existing.ExtID = cand.ExtID
			existing.HistoryID = cand.HistoryID
			existing.UpdatedAt = time.Now().UnixMilli()
			if tx, err := db.Begin(); err == nil {
				if upsertSessionSearchStateTx(tx, existing) == nil {
					_ = tx.Commit()
				} else {
					tx.Rollback()
				}
			}
		}
		return 0, nil
	}

	fullRebuild := !hasExisting || existing.PathHash != pathHash || existing.Generation != generation ||
		(size >= 0 && size < existing.IndexedOffset) || size < 0
	startOffset := int64(0)
	baseTurn := 0
	docCount := 0
	lastMsgAt := existing.LastMsgAt
	if !fullRebuild {
		if size <= searchSessionSmallRescanBytes {
			// Rescan small logs from byte 0 so updated tool outputs or merged
			// assistant blocks are guaranteed accurate without stale docs.
			startOffset = 0
			baseTurn = 0
			docCount = 0
		} else {
			startOffset = existing.IndexedOffset
			baseTurn = existing.LastTurn
			docCount = existing.DocCount
		}
	}

	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}

	var batch []searchDoc
	indexedDocs := 0
	yielded := false
	needClean := fullRebuild && hasExisting
	lastTurn := baseTurn

	flushBatch := func(reachedOffset int64) error {
		if !needClean && len(batch) == 0 && reachedOffset == existing.IndexedOffset {
			return nil
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if needClean {
			if err := deleteSessionSearchDocsTx(tx, cand.SessionKey); err != nil {
				return err
			}
			needClean = false
			docCount = 0
			lastMsgAt = 0
		}
		for _, d := range batch {
			if err := upsertSearchDoc(tx, d); err != nil {
				return err
			}
			indexedDocs++
		}
		docCount += len(batch)
		batch = batch[:0]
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
			IndexedOffset: reachedOffset,
			LastTurn:      lastTurn,
			DocCount:      docCount,
			LastMsgAt:     max(lastMsgAt, fallbackTS),
			UpdatedAt:     time.Now().UnixMilli(),
		}
		if err := upsertSessionSearchStateTx(tx, stateRow); err != nil {
			return err
		}
		return tx.Commit()
	}

	var flushErr error
	reachedOffset, walkErr := walkTranscript(ctx, cand.Path, cand.Format, startOffset, 0, cand.Ordinary, true, func(wm walkedMessage) bool {
		if respectFG && idx.fgBusy() {
			yielded = true
			return false
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			yielded = true
			return false
		}
		turn := baseTurn + wm.Turn
		if turn > lastTurn {
			lastTurn = turn
		}
		doc, ts := buildSessionTurnDoc(cand, generation, wm, turn, fallbackTS)
		if doc.DocID != "" {
			if ts > lastMsgAt {
				lastMsgAt = ts
			}
			batch = append(batch, doc)
			if len(batch) >= searchSessionBatchSize {
				if err := flushBatch(wm.Loc.At); err != nil {
					flushErr = err
					return false
				}
			}
		}
		return true
	}, cand.Cwd)
	if flushErr != nil {
		return indexedDocs, flushErr
	}
	if walkErr != nil {
		return indexedDocs, walkErr
	}
	// When the walk ran to completion on an uncompressed file, advance offset to
	// the exact size read so the next pass skips in O(1).
	finalOffset := reachedOffset
	if !yielded && size >= 0 && finalOffset < size {
		finalOffset = size
	}
	if err := flushBatch(finalOffset); err != nil {
		return indexedDocs, err
	}
	if yielded {
		return indexedDocs, errSessionIndexYielded
	}
	return indexedDocs, nil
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

// collectLocalSessionCandidates gathers active local panes, local external
// sessions, and recent local ended sessions eligible for cross-session search.
func (s *Server) collectLocalSessionCandidates(ctx context.Context) []sessionIndexCandidate {
	byKey := map[string]sessionIndexCandidate{}
	add := func(c sessionIndexCandidate) {
		if c.SessionKey == "" || c.Path == "" {
			return
		}
		if prev, exists := byKey[c.SessionKey]; exists {
			// Prefer pane > external > history.
			rank := func(st string) int {
				switch st {
				case "pane":
					return 3
				case "external":
					return 2
				default:
					return 1
				}
			}
			if rank(c.SourceType) <= rank(prev.SourceType) {
				return
			}
		}
		byKey[c.SessionKey] = c
	}

	// 1. Active local panes from herdr.
	if s.herdr != nil {
		callCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		var resp struct {
			Agents []Agent `json:"agents"`
		}
		err := s.herdr.Call(callCtx, "agent.list", nil, &resp)
		cancel()
		if err == nil {
			cache := map[string]*transcript{}
			for _, a := range resp.Agents {
				kind := deref(a.Agent)
				if kind == "" {
					continue
				}
				name := deref(a.Name)
				cwd := deref(a.Cwd)
				if name == routerName || s.isWorkbenchRouterDir(cwd) {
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
				})
			}
		}
	}

	// 2. Local external sessions.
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
		})
	}

	// 3. Recent local ended history sessions (within lookback window).
	history.Lock()
	s.loadHistory()
	endedList := append([]*Ended(nil), history.list...)
	history.Unlock()
	endedList = s.withoutArchived(endedList)
	cutoff := time.Now().Add(-searchSessionLookback)
	for _, e := range endedList {
		if e == nil || e.Machine != "" || e.Session == "" || e.isRouter() {
			continue
		}
		if !e.Ended.IsZero() && e.Ended.Before(cutoff) {
			continue
		}
		cwd := s.expand(e.Cwd)
		if s.isWorkbenchRouterDir(cwd) {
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
			LastAt:     ts.UnixMilli(),
		})
	}

	out := make([]sessionIndexCandidate, 0, len(byKey))
	for _, c := range byKey {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastAt > out[j].LastAt
	})
	return out
}

func (s *Server) startSessionSearchIndexer() {
	if s == nil || s.node || s.sup == nil || s.sup.db == nil {
		return
	}
	idx := s.getSessionIndexer()
	idx.started.Do(func() {
		go func() {
			// Wait briefly after boot so initial backfill finishes first.
			select {
			case <-s.sup.searchStopNotify():
				return
			case <-time.After(2 * time.Second):
			}
			s.runSessionSearchIndexPass(searchSessionBgSliceBudget, true)
			tick := time.NewTicker(searchSessionBgInterval)
			defer tick.Stop()
			for {
				select {
				case <-s.sup.searchStopNotify():
					return
				case <-tick.C:
					s.runSessionSearchIndexPass(searchSessionBgSliceBudget, true)
				}
			}
		}()
	})
}

func (s *Server) runSessionSearchIndexPass(sliceBudget time.Duration, respectFG bool) {
	if s == nil || s.sup == nil || s.sup.db == nil || s.sup.searchStopped() {
		return
	}
	idx := s.getSessionIndexer()
	if !idx.mu.TryLock() {
		return
	}
	defer idx.mu.Unlock()
	idx.indexing.Store(true)
	defer idx.indexing.Store(false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.sup.searchStopNotify():
			cancel()
		case <-ctx.Done():
		}
	}()

	candidates := s.collectLocalSessionCandidates(ctx)
	for _, cand := range candidates {
		if ctx.Err() != nil || s.sup.searchStopped() {
			return
		}
		if respectFG && idx.fgBusy() {
			return
		}
		_, err := idx.indexSessionCandidate(ctx, s.sup.db, cand, sliceBudget, respectFG)
		if errors.Is(err, errSessionIndexYielded) {
			if respectFG && idx.fgBusy() {
				return
			}
			// Brief pause between slices so background indexing stays gentle.
			select {
			case <-s.sup.searchStopNotify():
				return
			case <-time.After(15 * time.Millisecond):
			}
		} else if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("search: session index %s: %v", cand.SessionKey, err)
		}
	}
}

// syncSessionSearchQuick performs a bounded synchronous pass over local
// sessions right before a user query so recent messages are immediately hit.
func (s *Server) syncSessionSearchQuick(ctx context.Context, budget time.Duration) {
	if s == nil || s.sup == nil || s.sup.db == nil {
		return
	}
	idx := s.getSessionIndexer()
	if !idx.mu.TryLock() {
		return
	}
	defer idx.mu.Unlock()
	idx.indexing.Store(true)
	defer idx.indexing.Store(false)

	deadline := time.Now().Add(budget)
	candidates := s.collectLocalSessionCandidates(ctx)
	for _, cand := range candidates {
		rem := time.Until(deadline)
		if rem <= 10*time.Millisecond || ctx.Err() != nil {
			return
		}
		_, _ = idx.indexSessionCandidate(ctx, s.sup.db, cand, rem, false)
	}
}

func (s *Server) listIndexedSessions(db *sql.DB) ([]sessionSearchOption, error) {
	if db == nil {
		return []sessionSearchOption{}, nil
	}
	rows, err := db.Query(`SELECT session_key, machine, kind, session_id, source_type, pane_id, ext_id, history_id, title, cwd, last_msg_at, doc_count
		FROM search_session_state WHERE doc_count > 0 ORDER BY last_msg_at DESC, updated_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sessionSearchOption{}
	for rows.Next() {
		var o sessionSearchOption
		if err := rows.Scan(&o.SessionKey, &o.Machine, &o.Kind, &o.Session, &o.SourceType, &o.PaneID, &o.ExtID, &o.HistoryID, &o.Title, &o.Cwd, &o.LastMsgAt, &o.DocCount); err != nil {
			return nil, err
		}
		o.SessionRef = canonicalSessionRef(o.SourceType, o.PaneID, o.ExtID, o.HistoryID)
		o.Title = sessionDisplayTitle(o.Title, o.Cwd, o.Kind)
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Server) sessionSearchCoverageInfo(indexedCount, matchedSessions int) sessionSearchCoverage {
	cov := sessionSearchCoverage{
		IndexedSessions: indexedCount,
		MatchedSessions: matchedSessions,
		Indexing:        s.sessionIndexer != nil && s.sessionIndexer.indexing.Load(),
	}
	if s.herdr != nil {
		for _, m := range s.herdr.Machines() {
			if m.Local || m.Online {
				continue
			}
			cov.OfflineMachines++
			name := firstNonEmpty(m.Name, m.ID)
			if name != "" {
				cov.OfflineMachineNames = append(cov.OfflineMachineNames, name)
			}
		}
	}
	return cov
}

// SearchSessions queries cross-session Agent transcript turns in search_docs/search_fts.
func (s *Server) SearchSessions(ctx context.Context, req sessionSearchRequest) (sessionSearchResponse, error) {
	q := strings.TrimSpace(req.Query)
	resp := sessionSearchResponse{
		Query:    q,
		Results:  []sessionSearchHit{},
		Sessions: []sessionSearchOption{},
	}
	if s == nil || s.sup == nil || s.sup.db == nil {
		return resp, nil
	}
	idx := s.getSessionIndexer()
	doneFG := idx.beginForeground()
	defer doneFG()

	// Fast bounded sync so newly appended local turns are searchable immediately.
	s.syncSessionSearchQuick(ctx, searchSessionQuickSyncBudget)

	sessions, err := s.listIndexedSessions(s.sup.db)
	if err != nil {
		return resp, fmt.Errorf("list indexed sessions: %w", err)
	}
	resp.Sessions = sessions
	resp.Coverage = s.sessionSearchCoverageInfo(len(sessions), 0)
	if q == "" {
		return resp, nil
	}

	limit := req.Limit
	if limit <= 0 {
		limit = searchSessionDefaultLimit
	} else if limit > searchSessionMaxLimit {
		limit = searchSessionMaxLimit
	}

	engine := normalizeSessionEngine(req.Engine)
	role := normalizeSessionRole(req.Role)
	cutoff := sinceCutoffMS(req.Since, time.Now())
	sessionFilter := strings.TrimSpace(req.Session)

	where := []string{"d.kind = 'session_turn'"}
	var filterArgs []any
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
		where = append(where, "json_extract(d.route_json, '$.session_key') = ?")
		filterArgs = append(filterArgs, sessionFilter)
	}
	whereSQL := " AND " + strings.Join(where, " AND ")

	match, groups := buildFTSQuery(q)
	subTerms := substringSearchTerms(q)
	if match == "" && len(subTerms) == 0 {
		return resp, nil
	}
	terms := splitTranscriptTerms(q, req.CaseSensitive)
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

	var plan searchQueryPlan
	count := 0
	tryPlan := func(p searchQueryPlan) (bool, error) {
		n, err := s.sup.searchCount(`SELECT COUNT(*) `+p.fromWhere, p.args)
		if err != nil {
			return false, fmt.Errorf("session search count: %w", err)
		}
		if n > 0 {
			plan, count = p, n
			return true, nil
		}
		return false, nil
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
	pageSQL := `SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,` +
		plan.rankExpr + ` AS rank ` + plan.fromWhere + ` ORDER BY ` + plan.orderSQL + ` LIMIT ? OFFSET ?`

	matchedSessKeys := map[string]bool{}
	var hits []sessionSearchHit
	var hitOffsets []int
	cur := offset
	target := limit + 1
	fetchSize := max(limit+1, 16)
	const maxFetch = 256

	for len(hits) < target && cur < count {
		args := append(append([]any{}, baseArgs...), fetchSize, cur)
		rows, err := s.sup.searchRows(pageSQL, args)
		if err != nil {
			return resp, fmt.Errorf("session search rows: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		for i, r := range rows {
			if req.CaseSensitive {
				combined := r.title + "\n" + r.meta + "\n" + r.body
				if _, ok := matchTranscriptTerms(combined, terms, true); !ok {
					continue
				}
			}
			var rt sessionSearchRoute
			_ = json.Unmarshal([]byte(r.routeJSON), &rt)
			if rt.SessionKey != "" {
				matchedSessKeys[rt.SessionKey] = true
			}
			flatIdx, _ := matchTranscriptTerms(oneLine(r.body), terms, req.CaseSensitive)
			snip := snippetAroundRune(r.body, flatIdx, terms)
			hit := sessionSearchHit{
				DocID:      r.docID,
				SessionKey: rt.SessionKey,
				SessionRef: rt.SessionRef,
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
				Snippet:    snip,
				Score:      r.rank + r.boost,
			}
			hits = append(hits, hit)
			hitOffsets = append(hitOffsets, cur+i)
			if len(hits) >= target {
				break
			}
		}
		cur += len(rows)
		if len(rows) < fetchSize {
			break
		}
		if fetchSize < maxFetch {
			fetchSize = min(maxFetch, fetchSize*2)
		}
	}

	hasMore := false
	nextOffset := cur
	if len(hits) > limit {
		hasMore = true
		nextOffset = hitOffsets[limit-1] + 1
		hits = hits[:limit]
	}

	// Count total distinct matched sessions accurately across the whole match set
	// (when not case-sensitive post-filtered).
	matchedSessions := len(matchedSessKeys)
	if !req.CaseSensitive && hasMore {
		if n, err := s.sup.searchCount(`SELECT COUNT(DISTINCT json_extract(d.route_json, '$.session_key')) `+plan.fromWhere, plan.args); err == nil && n > matchedSessions {
			matchedSessions = n
		}
	}

	total := count
	if req.CaseSensitive {
		if offset == 0 && !hasMore {
			total = len(hits)
		}
	} else if offset == 0 && !hasMore {
		total = len(hits)
	}

	resp.Results = hits
	resp.Total = total
	resp.HasMore = hasMore
	if hasMore {
		resp.NextCursor = encodeSearchCursor(nextOffset)
	}
	resp.Coverage = s.sessionSearchCoverageInfo(len(sessions), matchedSessions)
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
		log.Printf("search sessions: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索失败，请稍后重试"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
