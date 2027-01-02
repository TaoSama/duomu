package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Bookmarks are the human's saved messages and text excerpts from the main
// conversation. They live in herd.db for multi-device sync, keep a snapshot of
// the saved body so bookmarks remain readable after pruning or archiving, and
// are private to human Web/PWA clients (never exposed to agents or FTS search).
const bookmarksSchema = `
CREATE TABLE IF NOT EXISTS bookmarks (
    id                    TEXT PRIMARY KEY,
    title                 TEXT NOT NULL,
    content               TEXT NOT NULL,
    excerpt_anchor        TEXT NOT NULL DEFAULT '',
    note                  TEXT NOT NULL DEFAULT '',
    tags_json             TEXT NOT NULL DEFAULT '[]',
    source_entry_id       TEXT NOT NULL DEFAULT '',
    source_topic          TEXT NOT NULL DEFAULT '',
    source_role           TEXT NOT NULL DEFAULT 'collie',
    source_at             INTEGER NOT NULL DEFAULT 0,
    source_query          TEXT NOT NULL DEFAULT '',
    source_query_entry_id TEXT NOT NULL DEFAULT '',
    source_query_who      TEXT NOT NULL DEFAULT '',
    selection_mode        TEXT NOT NULL DEFAULT 'full',
    pinned                INTEGER NOT NULL DEFAULT 0,
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_bookmarks_pin_created ON bookmarks(pinned DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_bookmarks_source_entry ON bookmarks(source_entry_id) WHERE source_entry_id != '';
`

const (
	bookmarkMaxTitleRunes   = 120
	bookmarkMaxContentRunes = 100000
	bookmarkMaxAnchorRunes  = 200
	bookmarkMaxNoteRunes    = 2000
	bookmarkMaxTags         = 20
	bookmarkMaxTagRunes     = 40
	bookmarkMaxQueryRunes   = 1000
	bookmarkAutoTitleRunes  = 34
)

// Bookmark is one persisted bookmark row plus computed source availability.
type Bookmark struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Content            string   `json:"content"`
	ExcerptAnchor      string   `json:"excerpt_anchor"`
	Note               string   `json:"note"`
	Tags               []string `json:"tags"`
	SourceEntryID      string   `json:"source_entry_id"`
	SourceTopic        string   `json:"source_topic"`
	SourceRole         string   `json:"source_role"`
	SourceAt           int64    `json:"source_at"`
	SourceQuery        string   `json:"source_query"`
	SourceQueryEntryID string   `json:"source_query_entry_id"`
	SourceQueryWho     string   `json:"source_query_who"`
	SelectionMode      string   `json:"selection_mode"`
	Pinned             bool     `json:"pinned"`
	CreatedAt          int64    `json:"created_at"`
	UpdatedAt          int64    `json:"updated_at"`
	SourceStatus       string   `json:"source_status,omitempty"`       // "ok" | "archived" | "missing"
	SourceQueryStatus  string   `json:"source_query_status,omitempty"` // "ok" | "missing"
	Project            string   `json:"project,omitempty"`
}

var (
	bmCodeFenceRe  = regexp.MustCompile("(?s)```[^\\n`]*\\n?(.*?)(?:```|$)")
	bmImgTokenRe   = regexp.MustCompile(`\[image:[^\]]+\]`)
	bmMdLinkRe     = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\n]+\)`)
	bmCiteTagRe    = regexp.MustCompile(`(?is)<oai-mem-citation>.*?</oai-mem-citation>`)
	bmMdPunctRe    = regexp.MustCompile("[*`#>]+")
	bmUnderscoreRe = regexp.MustCompile(`(^|\s)_+|_+(\s|$)`)
	bmSpaceRe      = regexp.MustCompile(`\s+`)
	bmPrefixLeadRe = regexp.MustCompile(`^结论[:：]\s*`)
)

func bookmarkPlainText(s string) string {
	s = bmCodeFenceRe.ReplaceAllString(s, " $1 ")
	s = bmImgTokenRe.ReplaceAllString(s, " ")
	s = bmMdLinkRe.ReplaceAllString(s, "$1")
	s = bmCiteTagRe.ReplaceAllString(s, "")
	s = bmMdPunctRe.ReplaceAllString(s, "")
	s = bmUnderscoreRe.ReplaceAllString(s, "$1$2")
	s = bmSpaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func deriveBookmarkTitle(content string) string {
	var first string
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			first = t
			break
		}
	}
	clean := bmPrefixLeadRe.ReplaceAllString(bookmarkPlainText(first), "")
	if clean == "" {
		return "未命名书签"
	}
	r := []rune(clean)
	if len(r) > bookmarkAutoTitleRunes {
		return string(r[:bookmarkAutoTitleRunes-1]) + "…"
	}
	return clean
}

func normalizeBookmarkTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
		if t == "" {
			continue
		}
		if r := []rune(t); len(r) > bookmarkMaxTagRunes {
			t = string(r[:bookmarkMaxTagRunes])
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
		if len(out) >= bookmarkMaxTags {
			break
		}
	}
	return out
}

func clipRunesExact(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func scanBookmarkRow(scan func(dest ...any) error) (Bookmark, error) {
	var b Bookmark
	var tagsJSON string
	var pinned int
	if err := scan(
		&b.ID, &b.Title, &b.Content, &b.ExcerptAnchor, &b.Note, &tagsJSON,
		&b.SourceEntryID, &b.SourceTopic, &b.SourceRole, &b.SourceAt,
		&b.SourceQuery, &b.SourceQueryEntryID, &b.SourceQueryWho,
		&b.SelectionMode, &pinned, &b.CreatedAt, &b.UpdatedAt,
	); err != nil {
		return Bookmark{}, err
	}
	b.Pinned = pinned != 0
	if tagsJSON != "" {
		if err := json.Unmarshal([]byte(tagsJSON), &b.Tags); err != nil {
			log.Printf("bookmarks: invalid tags_json for %s: %v", b.ID, err)
		}
	}
	if b.Tags == nil {
		b.Tags = []string{}
	}
	return b, nil
}

type bookmarkEntryScope struct {
	cwd   string
	topic string
}

type bookmarkSourceSnap struct {
	db           *sql.DB
	liveEntries  map[string]bool
	entryScopes  map[string]bookmarkEntryScope
	liveTopics   map[string]bool
	closedTopics map[string]bool
	projects     searchProjectResolver
}

func (sp *Super) bookmarkSourceSnapshotLocked() bookmarkSourceSnap {
	liveEntries := make(map[string]bool)
	entryScopes := make(map[string]bookmarkEntryScope)
	liveTopics := make(map[string]bool)
	for _, e := range sp.st.Entries {
		if e == nil || e.Removed || !isMainThread(e.Thread) {
			continue
		}
		liveEntries[e.ID] = true
		entryScopes[e.ID] = bookmarkEntryScope{cwd: e.Cwd, topic: e.Topic}
		if e.Topic != "" {
			liveTopics[e.Topic] = true
		}
	}
	closedTopics := make(map[string]bool, len(sp.topicManualClosed))
	for name := range sp.topicManualClosed {
		if name != "" {
			closedTopics[name] = true
		}
	}
	return bookmarkSourceSnap{
		db:           sp.db,
		liveEntries:  liveEntries,
		entryScopes:  entryScopes,
		liveTopics:   liveTopics,
		closedTopics: closedTopics,
		projects:     sp.snapshotSearchProjectResolverLocked(),
	}
}

func listBookmarksWithSnap(snap bookmarkSourceSnap) ([]Bookmark, error) {
	if snap.db == nil {
		return []Bookmark{}, nil
	}
	rows, err := snap.db.Query(`SELECT id, title, content, excerpt_anchor, note, tags_json,
		source_entry_id, source_topic, source_role, source_at,
		source_query, source_query_entry_id, source_query_who,
		selection_mode, pinned, created_at, updated_at
		FROM bookmarks
		ORDER BY pinned DESC, created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Bookmark, 0)
	for rows.Next() {
		b, err := scanBookmarkRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := enrichBookmarkStatuses(items, snap); err != nil {
		return nil, err
	}
	return items, nil
}

func (sp *Super) getBookmarkLocked(id string) (*Bookmark, error) {
	if sp.db == nil {
		return nil, sql.ErrNoRows
	}
	row := sp.db.QueryRow(`SELECT id, title, content, excerpt_anchor, note, tags_json,
		source_entry_id, source_topic, source_role, source_at,
		source_query, source_query_entry_id, source_query_who,
		selection_mode, pinned, created_at, updated_at
		FROM bookmarks WHERE id = ?`, id)
	b, err := scanBookmarkRow(row.Scan)
	if err != nil {
		return nil, err
	}
	items := []Bookmark{b}
	if err := enrichBookmarkStatuses(items, sp.bookmarkSourceSnapshotLocked()); err != nil {
		return nil, err
	}
	return &items[0], nil
}

func (sp *Super) findDuplicateBookmarkLocked(entryID, mode, content string) (*Bookmark, error) {
	if sp.db == nil || entryID == "" {
		return nil, nil
	}
	want := bookmarkPlainText(content)
	rows, err := sp.db.Query(`SELECT id, title, content, excerpt_anchor, note, tags_json,
		source_entry_id, source_topic, source_role, source_at,
		source_query, source_query_entry_id, source_query_who,
		selection_mode, pinned, created_at, updated_at
		FROM bookmarks WHERE source_entry_id = ? AND selection_mode = ?`, entryID, mode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found *Bookmark
	for rows.Next() {
		b, err := scanBookmarkRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		if bookmarkPlainText(b.Content) == want {
			cp := b
			found = &cp
			break
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || found == nil {
		return nil, err
	}
	items := []Bookmark{*found}
	if err := enrichBookmarkStatuses(items, sp.bookmarkSourceSnapshotLocked()); err != nil {
		return nil, err
	}
	return &items[0], nil
}

// enrichBookmarkStatuses resolves whether each bookmark's original entry
// (and source query entry) still exists in chat:main, or whether its topic
// is closed/archived or can still be opened in the archive reader.
func enrichBookmarkStatuses(items []Bookmark, snap bookmarkSourceSnap) error {
	if len(items) == 0 {
		return nil
	}
	liveEntries := snap.liveEntries
	liveTopics := snap.liveTopics
	closedTopics := snap.closedTopics
	needEntryIDs := make([]string, 0)
	seenEntryID := make(map[string]struct{})
	addEntry := func(id string) {
		if id == "" || liveEntries[id] {
			return
		}
		if _, ok := seenEntryID[id]; ok {
			return
		}
		seenEntryID[id] = struct{}{}
		needEntryIDs = append(needEntryIDs, id)
	}
	for i := range items {
		addEntry(items[i].SourceEntryID)
		addEntry(items[i].SourceQueryEntryID)
	}
	if snap.db != nil && len(needEntryIDs) > 0 {
		// Batch query in chunks to stay well below SQLite variable limits.
		const chunk = 200
		for start := 0; start < len(needEntryIDs); start += chunk {
			end := min(start+chunk, len(needEntryIDs))
			part := needEntryIDs[start:end]
			placeholders := strings.Repeat("?,", len(part))
			placeholders = placeholders[:len(placeholders)-1]
			args := make([]any, 0, len(part)+1)
			args = append(args, mainThread)
			for _, id := range part {
				args = append(args, id)
			}
			rows, err := snap.db.Query(`SELECT id, COALESCE(json_extract(data, '$.cwd'), ''), COALESCE(json_extract(data, '$.topic'), '') FROM entries WHERE thread = ? AND id IN (`+placeholders+`) AND COALESCE(json_extract(data, '$.removed'), 0) = 0`, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, cwd, topic string
				if err := rows.Scan(&id, &cwd, &topic); err != nil {
					rows.Close()
					return err
				}
				liveEntries[id] = true
				if snap.entryScopes != nil {
					snap.entryScopes[id] = bookmarkEntryScope{cwd: cwd, topic: topic}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
	}
	needTopics := make([]string, 0)
	seenTopic := make(map[string]struct{})
	for i := range items {
		if items[i].SourceEntryID != "" && liveEntries[items[i].SourceEntryID] {
			continue
		}
		t := items[i].SourceTopic
		if t == "" || liveTopics[t] {
			continue
		}
		if _, ok := seenTopic[t]; ok {
			continue
		}
		seenTopic[t] = struct{}{}
		needTopics = append(needTopics, t)
	}
	if snap.db != nil && len(needTopics) > 0 {
		const chunk = 200
		for start := 0; start < len(needTopics); start += chunk {
			end := min(start+chunk, len(needTopics))
			part := needTopics[start:end]
			placeholders := strings.Repeat("?,", len(part))
			placeholders = placeholders[:len(placeholders)-1]
			args := make([]any, 0, len(part)+1)
			args = append(args, mainThread)
			for _, name := range part {
				args = append(args, name)
			}
			rows, err := snap.db.Query(`SELECT DISTINCT data->>'topic' FROM entries WHERE thread = ? AND data->>'topic' IN (`+placeholders+`) AND COALESCE(json_extract(data, '$.removed'), 0) = 0`, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					rows.Close()
					return err
				}
				if name != "" {
					liveTopics[name] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
	}
	for i := range items {
		b := &items[i]
		entryLive := b.SourceEntryID != "" && liveEntries[b.SourceEntryID]
		topicLive := b.SourceTopic != "" && liveTopics[b.SourceTopic]
		topicClosed := b.SourceTopic != "" && closedTopics[b.SourceTopic]
		switch {
		case topicClosed && (entryLive || topicLive):
			b.SourceStatus = "archived"
		case entryLive:
			b.SourceStatus = "ok"
		case topicLive:
			b.SourceStatus = "archived"
		default:
			b.SourceStatus = "missing"
		}
		if b.SourceEntryID != "" {
			if sc, ok := snap.entryScopes[b.SourceEntryID]; ok {
				topic := sc.topic
				if topic == "" {
					topic = b.SourceTopic
				}
				b.Project = snap.projects.resolveEntity(sc.cwd, topic)
			}
			// When a bookmark points to a specific source entry that is now
			// missing/removed, do NOT fall back to source_topic: we can no
			// longer verify whether that entry had a conflicting directory.
		} else if b.SourceTopic != "" {
			b.Project = snap.projects.forTopic(b.SourceTopic)
		}
		if b.SourceQueryEntryID != "" {
			if liveEntries[b.SourceQueryEntryID] {
				b.SourceQueryStatus = "ok"
			} else {
				b.SourceQueryStatus = "missing"
			}
		}
	}
	return nil
}

// authorizeBookmarks enforces that bookmarks remain private to the human's
// Web/PWA clients. Requests from agent panes (Router, workers, external
// sessions), CLI Bearer tokens, or non-browser paired nodes are rejected
// with 403 Forbidden.
func (s *Server) authorizeBookmarks(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(getDualHeader(r.Header, watchPaneHeader)) != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "书签默认不对 Agent 开放"})
		return false
	}
	master, device := s.identity(r)
	if device != nil && device.Kind == "browser" {
		return true
	}
	if master {
		if _, _, ok := requestTokenCookie(r); ok && cookieAllowed(r) {
			return true
		}
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "书签默认不对 Agent 开放"})
	return false
}

// bookmarksVer returns the current monotonically increasing bookmarks version,
// lazily seeded from the current wall-clock epoch so a hub restart always
// produces a fresh version even if the prior counter was small.
func (s *Server) bookmarksVer() uint64 {
	if v := s.bookmarksVersion.Load(); v != 0 {
		return v
	}
	seed := uint64(time.Now().UnixNano())
	if seed == 0 {
		seed = 1
	}
	if s.bookmarksVersion.CompareAndSwap(0, seed) {
		return seed
	}
	return s.bookmarksVersion.Load()
}

// notifyBookmarksChangedLocked requires sp.mu to be held. It advances the
// bookmarks version and wakes SSE subscribers without marking Super state
// dirty or broadcasting an unrelated full super snapshot.
func (s *Server) notifyBookmarksChangedLocked(sp *Super) {
	s.bookmarksVer()
	s.bookmarksVersion.Add(1)
	if sp != nil {
		sp.notifyVersionSubscribersLocked()
	}
}

func (s *Server) superBookmarksList(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeBookmarks(w, r) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	snap := sp.bookmarkSourceSnapshotLocked()
	sp.mu.Unlock()
	items, err := listBookmarksWithSnap(snap)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) superBookmarkCreate(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeBookmarks(w, r) {
		return
	}
	var body struct {
		Title              string   `json:"title"`
		Content            string   `json:"content"`
		ExcerptAnchor      string   `json:"excerpt_anchor"`
		Note               string   `json:"note"`
		Tags               []string `json:"tags"`
		SourceEntryID      string   `json:"source_entry_id"`
		SourceTopic        string   `json:"source_topic"`
		SourceRole         string   `json:"source_role"`
		SourceAt           int64    `json:"source_at"`
		SourceQuery        string   `json:"source_query"`
		SourceQueryEntryID string   `json:"source_query_entry_id"`
		SourceQueryWho     string   `json:"source_query_who"`
		SelectionMode      string   `json:"selection_mode"`
		Pinned             bool     `json:"pinned"`
	}
	if !decode(w, r, &body) {
		return
	}
	content := strings.TrimSpace(body.Content)
	if content == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "content is required"})
		return
	}
	if len([]rune(content)) > bookmarkMaxContentRunes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("content exceeds %d characters", bookmarkMaxContentRunes)})
		return
	}
	mode := strings.TrimSpace(body.SelectionMode)
	if mode != "excerpt" {
		mode = "full"
	}
	role := strings.TrimSpace(body.SourceRole)
	if role != "user" {
		role = "collie"
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		title = deriveBookmarkTitle(content)
	} else {
		title = clipRunesExact(title, bookmarkMaxTitleRunes)
	}
	anchor := clipRunesExact(strings.TrimSpace(body.ExcerptAnchor), bookmarkMaxAnchorRunes)
	if anchor == "" && mode == "excerpt" {
		anchor = clipRunesExact(bookmarkPlainText(content), 48)
	}
	note := clipRunesExact(strings.TrimSpace(body.Note), bookmarkMaxNoteRunes)
	tags := normalizeBookmarkTags(body.Tags)
	entryID := clipRunesExact(strings.TrimSpace(body.SourceEntryID), 80)
	topic := clipRunesExact(strings.TrimSpace(body.SourceTopic), 120)
	queryText := clipRunesExact(strings.TrimSpace(body.SourceQuery), bookmarkMaxQueryRunes)
	queryEntryID := clipRunesExact(strings.TrimSpace(body.SourceQueryEntryID), 80)
	queryWho := clipRunesExact(strings.TrimSpace(body.SourceQueryWho), 40)

	sp := s.currentSuper()
	sp.mu.Lock()
	if dup, err := sp.findDuplicateBookmarkLocked(entryID, mode, content); err != nil {
		sp.mu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	} else if dup != nil {
		sp.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"item": dup, "duplicate": true})
		return
	}

	nowMs := sp.now().UnixMilli()
	sourceAt := body.SourceAt
	if sourceAt <= 0 {
		sourceAt = nowMs
	}
	b := Bookmark{
		ID:                 "bm-" + randomToken()[:12],
		Title:              title,
		Content:            content,
		ExcerptAnchor:      anchor,
		Note:               note,
		Tags:               tags,
		SourceEntryID:      entryID,
		SourceTopic:        topic,
		SourceRole:         role,
		SourceAt:           sourceAt,
		SourceQuery:        queryText,
		SourceQueryEntryID: queryEntryID,
		SourceQueryWho:     queryWho,
		SelectionMode:      mode,
		Pinned:             body.Pinned,
		CreatedAt:          nowMs,
		UpdatedAt:          nowMs,
	}
	tagsJSON, _ := json.Marshal(b.Tags)
	pinnedInt := 0
	if b.Pinned {
		pinnedInt = 1
	}
	if sp.db != nil {
		_, err := sp.db.Exec(`INSERT INTO bookmarks(
			id, title, content, excerpt_anchor, note, tags_json,
			source_entry_id, source_topic, source_role, source_at,
			source_query, source_query_entry_id, source_query_who,
			selection_mode, pinned, created_at, updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			b.ID, b.Title, b.Content, b.ExcerptAnchor, b.Note, string(tagsJSON),
			b.SourceEntryID, b.SourceTopic, b.SourceRole, b.SourceAt,
			b.SourceQuery, b.SourceQueryEntryID, b.SourceQueryWho,
			b.SelectionMode, pinnedInt, b.CreatedAt, b.UpdatedAt,
		)
		if err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	items := []Bookmark{b}
	if err := enrichBookmarkStatuses(items, sp.bookmarkSourceSnapshotLocked()); err != nil {
		sp.mu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	b = items[0]
	s.notifyBookmarksChangedLocked(sp)
	sp.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"item": b, "duplicate": false})
}

func (s *Server) superBookmarkUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeBookmarks(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}
	var body struct {
		Title  *string   `json:"title"`
		Note   *string   `json:"note"`
		Tags   *[]string `json:"tags"`
		Pinned *bool     `json:"pinned"`
	}
	if !decode(w, r, &body) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	cur, err := sp.getBookmarkLocked(id)
	if err != nil {
		sp.mu.Unlock()
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "bookmark not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if body.Title != nil {
		t := strings.TrimSpace(*body.Title)
		if t == "" {
			sp.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title is required"})
			return
		}
		cur.Title = clipRunesExact(t, bookmarkMaxTitleRunes)
	}
	if body.Note != nil {
		cur.Note = clipRunesExact(strings.TrimSpace(*body.Note), bookmarkMaxNoteRunes)
	}
	if body.Tags != nil {
		cur.Tags = normalizeBookmarkTags(*body.Tags)
	}
	if body.Pinned != nil {
		cur.Pinned = *body.Pinned
	}
	cur.UpdatedAt = sp.now().UnixMilli()
	tagsJSON, _ := json.Marshal(cur.Tags)
	pinnedInt := 0
	if cur.Pinned {
		pinnedInt = 1
	}
	if sp.db != nil {
		_, err = sp.db.Exec(`UPDATE bookmarks SET title=?, note=?, tags_json=?, pinned=?, updated_at=? WHERE id=?`,
			cur.Title, cur.Note, string(tagsJSON), pinnedInt, cur.UpdatedAt, cur.ID)
		if err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	items := []Bookmark{*cur}
	if err := enrichBookmarkStatuses(items, sp.bookmarkSourceSnapshotLocked()); err != nil {
		sp.mu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	updated := items[0]
	s.notifyBookmarksChangedLocked(sp)
	sp.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"item": updated})
}

func (s *Server) superBookmarkDelete(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeBookmarks(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	var affected int64
	if sp.db != nil {
		res, err := sp.db.Exec(`DELETE FROM bookmarks WHERE id = ?`, id)
		if err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		affected, err = res.RowsAffected()
		if err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	if affected == 0 {
		sp.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "bookmark not found"})
		return
	}
	s.notifyBookmarksChangedLocked(sp)
	sp.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
