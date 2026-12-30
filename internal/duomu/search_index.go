package duomu

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Doc kinds stored in search_docs.kind.
const (
	searchKindEntry       = "entry"
	searchKindWorker      = "worker"
	searchKindTopic       = "topic"
	searchKindMemory      = "memory"
	searchKindDream       = "dream"
	searchKindFile        = "file"
	searchKindSessionTurn = "session_turn"

	// Cap indexed body text for ended/gone workers so large historical fleets
	// cannot bloat search_docs or the FTS5 inverted index.
	searchGoneWorkerMaxBodyBytes = 4096

	searchDeleteGenKey = "search_delete_gen"
)

var errSearchStaleSnapshot = errors.New("search snapshot superseded by delete")

func readSearchDeleteGen(ex sqlExecer) uint64 {
	n, _ := readSearchDeleteGenValue(ex)
	return n
}

func readSearchDeleteGenValue(ex sqlExecer) (uint64, error) {
	if ex == nil {
		return 0, nil
	}
	var raw string
	err := ex.QueryRow(`SELECT v FROM kv WHERE k=?`, searchDeleteGenKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
}

func bumpSearchDeleteGenTx(tx *sql.Tx) (uint64, error) {
	gen, err := readSearchDeleteGenValue(tx)
	if err != nil {
		return 0, err
	}
	next := gen + 1
	if next == 0 {
		return 0, errors.New("search generation overflow")
	}
	_, err = tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		searchDeleteGenKey, strconv.FormatUint(next, 10))
	return next, err
}

func isGoneWorkerStatus(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "gone")
}

func searchRouteStatus(routeJSON string) string {
	if strings.TrimSpace(routeJSON) == "" {
		return ""
	}
	var route struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(routeJSON), &route); err != nil {
		return ""
	}
	return route.Status
}

// truncateUTF8Bytes clips s to at most maxBytes bytes without splitting a
// multi-byte UTF-8 rune.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return trimUTF8(s, maxBytes)
}

// searchDoc is one indexed unit. Title, Meta, and Body hold the raw text used
// for snippets; search_fts stores only their tokenized inverted index.
type searchDoc struct {
	DocID     string
	Kind      string
	Title     string
	Body      string
	Meta      string
	RouteJSON string
	Project   string
	TS        int64
	Boost     float64
	Hash      string
}

func (d searchDoc) withHash() searchDoc {
	h := sha256.New()
	for _, s := range []string{d.Kind, d.Title, d.Meta, d.Body, d.RouteJSON, d.Project} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	h.Write([]byte(strconv.FormatFloat(d.Boost, 'g', -1, 64)))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatInt(d.TS, 10)))
	d.Hash = hex.EncodeToString(h.Sum(nil))[:32]
	return d
}

// sqlExecer is satisfied by *sql.DB and *sql.Tx.
type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// upsertSearchDoc writes the metadata row and refreshes its contentless FTS5
// entry inside the caller's transaction (or autocommit when given a *sql.DB).
// Unchanged hashes return immediately without touching search_fts.
func upsertSearchDoc(ex sqlExecer, d searchDoc) error {
	_, err := upsertSearchDocCounted(ex, d)
	return err
}

var testOnSearchFTSRewrite func(docID string)

// upsertSearchDocCounted behaves like upsertSearchDoc and reports whether a
// new search_docs row was inserted (as opposed to updated or unchanged).
// When only non-indexed metadata (route_json, ts, boost, hash) changed while
// indexed text fields (kind, title, meta, body) are identical, search_fts is
// left untouched to avoid redundant delete+re-tokenize+insert work.
func upsertSearchDocCounted(ex sqlExecer, d searchDoc) (bool, error) {
	if d.DocID == "" {
		return false, nil
	}
	var existingID int64
	var existingHash, existingKind, existingTitle, existingMeta, existingBody string
	err := ex.QueryRow(`SELECT id, hash, kind, title, meta, body FROM search_docs WHERE doc_id=?`, d.DocID).
		Scan(&existingID, &existingHash, &existingKind, &existingTitle, &existingMeta, &existingBody)
	if err == nil {
		if existingHash == d.Hash {
			return false, nil
		}
		if _, err := ex.Exec(`UPDATE search_docs SET kind=?, title=?, body=?, meta=?, route_json=?, project=?, ts=?, boost=?, hash=? WHERE id=?`,
			d.Kind, d.Title, d.Body, d.Meta, d.RouteJSON, d.Project, d.TS, d.Boost, d.Hash, existingID); err != nil {
			return false, err
		}
		if existingKind == d.Kind && existingTitle == d.Title && existingMeta == d.Meta && existingBody == d.Body {
			return false, nil
		}
		if testOnSearchFTSRewrite != nil {
			testOnSearchFTSRewrite(d.DocID)
		}
		if _, err := ex.Exec(`DELETE FROM search_fts WHERE rowid=?`, existingID); err != nil {
			return false, err
		}
		_, err = ex.Exec(`INSERT INTO search_fts(rowid,doc_id,kind,title,meta,body) VALUES(?,?,?,?,?,?)`,
			existingID, d.DocID, d.Kind, searchIndexText(d.Title), searchIndexText(d.Meta), searchIndexText(d.Body))
		return false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	res, err := ex.Exec(`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,project,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		d.DocID, d.Kind, d.Title, d.Body, d.Meta, d.RouteJSON, d.Project, d.TS, d.Boost, d.Hash)
	if err != nil {
		return false, err
	}
	id, err := res.LastInsertId()
	if err != nil || id <= 0 {
		if err := ex.QueryRow(`SELECT id FROM search_docs WHERE doc_id=?`, d.DocID).Scan(&id); err != nil {
			return false, err
		}
	}
	if testOnSearchFTSRewrite != nil {
		testOnSearchFTSRewrite(d.DocID)
	}
	_, err = ex.Exec(`INSERT INTO search_fts(rowid,doc_id,kind,title,meta,body) VALUES(?,?,?,?,?,?)`,
		id, d.DocID, d.Kind, searchIndexText(d.Title), searchIndexText(d.Meta), searchIndexText(d.Body))
	return err == nil, err
}

// deleteSearchDoc removes a search doc and its FTS row. The returned bool is
// true only when a stored doc actually existed, so callers can skip expensive
// reconciliation when there is nothing to reconcile.
func deleteSearchDoc(ex sqlExecer, docID string) (bool, error) {
	if docID == "" {
		return false, nil
	}
	var id int64
	err := ex.QueryRow(`SELECT id FROM search_docs WHERE doc_id=?`, docID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := ex.Exec(`DELETE FROM search_fts WHERE rowid=?`, id); err != nil {
		return false, err
	}
	if _, err := ex.Exec(`DELETE FROM search_docs WHERE id=?`, id); err != nil {
		return false, err
	}
	return true, nil
}

func deleteSearchDocsByThread(tx *sql.Tx, threadID string, entryIDs []string, affectedTopics, affectedFiles map[string]bool) error {
	if threadID != "" {
		if _, err := deleteSearchDoc(tx, "topic:thread:"+threadID); err != nil {
			return err
		}
	}
	for _, entryID := range entryIDs {
		if _, err := deleteSearchDoc(tx, "entry:"+entryID); err != nil {
			return err
		}
	}
	if threadID != "" {
		rows, err := tx.Query(`SELECT doc_id, kind, meta FROM search_docs WHERE kind IN (?, ?) AND json_extract(route_json, '$.thread') = ?`,
			searchKindTopic, searchKindFile, threadID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var docID, kind, meta string
			if err := rows.Scan(&docID, &kind, &meta); err != nil {
				rows.Close()
				return err
			}
			switch kind {
			case searchKindTopic:
				if strings.HasPrefix(docID, "topic:") && !strings.HasPrefix(docID, "topic:thread:") {
					if key := strings.TrimPrefix(docID, "topic:"); key != "" && affectedTopics != nil {
						affectedTopics[key] = true
					}
				}
			case searchKindFile:
				p := strings.TrimSpace(meta)
				if p == "" {
					p = strings.TrimPrefix(docID, "file:")
				}
				if p != "" && affectedFiles != nil {
					affectedFiles[p] = true
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// reconcileDeletedSearchDocsTx recomputes aggregated topic:<key> and shared
// file:<path> docs against surviving entries and workers inside tx. Docs with
// no remaining source are removed; docs with surviving sources are refreshed.
// The returned map records doc_id -> new hash (or "" when deleted). rawTopics
// optionally carries the exact stored topic values behind affectedTopics, so
// the entry scan can use an IN filter instead of a full table scan; nil falls
// back to scanning every topic-bearing entry.
func reconcileDeletedSearchDocsTx(tx *sql.Tx, affectedTopics, affectedFiles map[string]bool, rawTopics []string, projects ...*searchProjectResolver) (map[string]string, error) {
	var resolver *searchProjectResolver
	if len(projects) > 0 {
		resolver = projects[0]
	}
	updates := map[string]string{}
	if len(affectedTopics) > 0 {
		if resolver != nil {
			missingTopics := make([]string, 0, len(affectedTopics))
			for key := range affectedTopics {
				if key != "" {
					missingTopics = append(missingTopics, key)
				}
			}
			completed, err := completeSearchProjectResolverTopics(tx, nil, *resolver, missingTopics, nil)
			if err != nil {
				return nil, err
			}
			*resolver = completed
		}
		aggs := map[string]*topicAgg{}
		topicQuery := `SELECT data FROM entries WHERE CASE WHEN json_valid(data) THEN COALESCE(data->>'topic', '') != '' ELSE 0 END`
		topicArgs := []any{}
		if len(rawTopics) > 0 {
			topicQuery += ` AND data->>'topic' IN (` + strings.TrimSuffix(strings.Repeat("?,", len(rawTopics)), ",") + `)`
			for _, rt := range rawTopics {
				topicArgs = append(topicArgs, rt)
			}
		}
		if err := loadRows(tx, topicQuery, func(e *Entry) {
			if e.Removed {
				return
			}
			if key := strings.ToLower(cleanTopic(e.Topic)); affectedTopics[key] {
				addTopicAgg(aggs, e.Topic, e.At, e.Thread, e.ID)
			}
		}, topicArgs...); err != nil {
			return nil, err
		}

		if err := loadRows(tx, `SELECT data FROM workers`, func(w *Worker) {
			if key := strings.ToLower(cleanTopic(w.Topic)); affectedTopics[key] {
				addTopicAgg(aggs, w.Topic, w.CreatedAt, w.Thread, w.Name)
			}
		}); err != nil {
			return nil, err
		}

		for key := range affectedTopics {
			if key == "" {
				continue
			}
			docID := "topic:" + key
			if a := aggs[key]; a != nil {
				d := topicDocFromAgg(key, a)
				if resolver != nil {
					if proj := resolver.forTopic(a.label); proj != d.Project {
						d.Project = proj
						d = d.withHash()
					}
				}
				if err := upsertSearchDoc(tx, d); err != nil {
					return nil, err
				}
				updates[docID] = d.Hash
			} else {
				if _, err := deleteSearchDoc(tx, docID); err != nil {
					return nil, err
				}
				updates[docID] = ""
			}
		}
	}

	if len(affectedFiles) > 0 {
		best := map[string]*Entry{}
		if err := loadRows(tx, `SELECT data FROM entries WHERE CASE WHEN json_valid(data) THEN data->>'role' IN ('user','collie') AND COALESCE(json_extract(data,'$.removed'), 0) = 0 ELSE 0 END`, func(e *Entry) {
			if !searchEntryIndexable(e) {
				return
			}
			for _, p := range entryFilePaths(e) {
				if !affectedFiles[p] {
					continue
				}
				cur := best[p]
				if cur == nil || e.At.After(cur.At) || (e.At.Equal(cur.At) && e.ID > cur.ID) {
					best[p] = e
				}
			}
		}); err != nil {
			return nil, err
		}

		if resolver != nil && len(best) > 0 {
			missingTopics := make([]string, 0, len(best))
			for _, e := range best {
				if e != nil {
					if key := strings.ToLower(cleanTopic(e.Topic)); key != "" {
						missingTopics = append(missingTopics, key)
					}
				}
			}
			if len(missingTopics) > 0 {
				completed, err := completeSearchProjectResolverTopics(tx, nil, *resolver, missingTopics, nil)
				if err != nil {
					return nil, err
				}
				*resolver = completed
			}
		}

		for p := range affectedFiles {
			if p == "" {
				continue
			}
			docID := "file:" + p
			if e := best[p]; e != nil {
				d := searchDocForEntryFile(e, p)
				if resolver != nil {
					if proj := resolver.forEntry(e); proj != d.Project {
						d.Project = proj
						d = d.withHash()
					}
				}
				if err := upsertSearchDoc(tx, d); err != nil {
					return nil, err
				}
				updates[docID] = d.Hash
			} else {
				if _, err := deleteSearchDoc(tx, docID); err != nil {
					return nil, err
				}
				updates[docID] = ""
			}
		}
	}
	return updates, nil
}

func indexSearchDocsIfGen(db *sql.DB, expectedGen uint64, docs []searchDoc) error {
	if db == nil || len(docs) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	gen, err := readSearchDeleteGenValue(tx)
	if err != nil {
		return err
	}
	if gen != expectedGen {
		return errSearchStaleSnapshot
	}
	for _, d := range docs {
		if err := upsertSearchDoc(tx, d); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func applyPendingSearchDocsTx(db *sql.DB, expectedGen uint64, docs []searchDoc, stale []string, reconcileTopics, reconcileFiles map[string]bool, projects *searchProjectResolver) (map[string]string, error) {
	if db == nil {
		return nil, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	gen, err := readSearchDeleteGenValue(tx)
	if err != nil {
		return nil, err
	}
	if gen != expectedGen {
		return nil, errSearchStaleSnapshot
	}
	for _, id := range stale {
		if _, err := deleteSearchDoc(tx, id); err != nil {
			return nil, err
		}
	}
	for _, d := range docs {
		if err := upsertSearchDoc(tx, d); err != nil {
			return nil, err
		}
	}
	reconciled, err := reconcileDeletedSearchDocsTx(tx, reconcileTopics, reconcileFiles, nil, projects)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return reconciled, nil
}

// ---------------------------------------------------------------- doc builders

// searchEntryIndexable reports whether an entry belongs in the search corpus.
// Removed entries and timeline events (role=event) are excluded.
func searchEntryIndexable(e *Entry) bool {
	return e != nil && !e.Removed && e.ID != "" && (e.Role == "user" || e.Role == "collie")
}

func entryBoost(e *Entry, pinned map[string]bool) float64 {
	if e == nil {
		return 0
	}
	b := 0.05
	if pinned[e.ID] {
		b += 0.35
	}
	return b
}

func entrySubMilliNanos(e *Entry) int64 {
	if e == nil || e.At.IsZero() {
		return 0
	}
	return int64(e.At.Nanosecond()) % 1_000_000
}

// searchDocForEntry indexes cleaned message text along with quoted context
// (Re.Text) and attached deliverable paths.
func searchDocForEntry(e *Entry, pinned map[string]bool) searchDoc {
	if !searchEntryIndexable(e) {
		return searchDoc{}
	}
	var b strings.Builder
	b.WriteString(cleanSearchText(e, true))
	if e.Re != nil && strings.TrimSpace(e.Re.Text) != "" {
		b.WriteString("\n")
		b.WriteString(e.Re.Text)
	}
	for _, f := range e.Files {
		if p := strings.TrimSpace(f.Path); p != "" {
			b.WriteString("\n")
			b.WriteString(p)
		} else if n := strings.TrimSpace(f.Name); n != "" {
			b.WriteString("\n")
			b.WriteString(n)
		}
	}
	route, _ := json.Marshal(map[string]any{
		"scope":  "chat",
		"thread": e.Thread,
		"role":   e.Role,
		"n":      idNum(e.ID),
		"ns":     entrySubMilliNanos(e),
	})
	meta := strings.TrimSpace(e.Ref)
	title := strings.TrimSpace(e.Topic)
	return searchDoc{
		DocID:     "entry:" + e.ID,
		Kind:      searchKindEntry,
		Title:     title,
		Body:      b.String(),
		Meta:      meta,
		RouteJSON: string(route),
		Project:   projectNameFromCwd(e.Cwd),
		TS:        e.At.UnixMilli(),
		Boost:     entryBoost(e, pinned),
	}.withHash()
}

func searchDocForWorker(w *Worker) searchDoc {
	if w == nil || w.Name == "" {
		return searchDoc{}
	}
	body := strings.Join(searchNonEmpty([]string{
		w.Name, w.Topic, w.Task, w.Note, w.LastReport, w.Cwd, w.Model, w.Kind,
	}), "\n")
	if isGoneWorkerStatus(w.Status) || w.Ended {
		body = truncateUTF8Bytes(body, searchGoneWorkerMaxBodyBytes)
	}
	title := strings.TrimSpace(w.Name)
	meta := strings.Join(searchNonEmpty([]string{w.Kind, w.Status, w.Machine, w.CreatedBy}), " ")
	boost := 0.1
	switch strings.ToLower(w.Status) {
	case "working", "starting":
		boost += 0.3
	case "blocked":
		boost += 0.45
	case "error", "failed":
		boost += 0.2
	}
	if w.Ended || w.Stopped {
		boost -= 0.15
	}
	ts := w.CreatedAt
	if !w.ReportAt.IsZero() && w.ReportAt.After(ts) {
		ts = w.ReportAt
	}
	route, _ := json.Marshal(map[string]any{
		"scope":  "worker",
		"worker": w.Name,
		"status": w.Status,
		"thread": w.Thread,
	})
	return searchDoc{
		DocID:     "worker:" + w.Name,
		Kind:      searchKindWorker,
		Title:     title,
		Body:      body,
		Meta:      meta,
		RouteJSON: string(route),
		Project:   projectNameFromCwd(w.Cwd),
		TS:        ts.UnixMilli(),
		Boost:     boost,
	}.withHash()
}

type topicAgg struct {
	label, thread, entry string
	ts                   int64
}

func addTopicAgg(aggs map[string]*topicAgg, topic string, at time.Time, thread, entry string) {
	topic = cleanTopic(topic)
	if topic == "" {
		return
	}
	key := strings.ToLower(topic)
	a := aggs[key]
	if a == nil {
		a = &topicAgg{label: topic}
		aggs[key] = a
	}
	if ms := at.UnixMilli(); ms > a.ts {
		a.ts, a.thread, a.entry = ms, thread, entry
	}
}

func topicDocFromAgg(key string, a *topicAgg) searchDoc {
	route, _ := json.Marshal(map[string]any{
		"scope":  "topic",
		"topic":  a.label,
		"entry":  a.entry,
		"thread": a.thread,
	})
	return searchDoc{
		DocID:     "topic:" + key,
		Kind:      searchKindTopic,
		Title:     a.label,
		Body:      a.label,
		Meta:      "",
		RouteJSON: string(route),
		TS:        a.ts,
		Boost:     0.08,
	}.withHash()
}

func topicDocsFromAggs(aggs map[string]*topicAgg) []searchDoc {
	out := make([]searchDoc, 0, len(aggs))
	for key, a := range aggs {
		out = append(out, topicDocFromAgg(key, a))
	}
	return out
}

func searchDocsForTopics(st *State) []searchDoc {
	if st == nil {
		return nil
	}
	aggs := map[string]*topicAgg{}
	for _, e := range st.Entries {
		if e != nil && !e.Removed {
			addTopicAgg(aggs, e.Topic, e.At, e.Thread, e.ID)
		}
	}
	for _, w := range st.Workers {
		if w != nil {
			addTopicAgg(aggs, w.Topic, w.CreatedAt, w.Thread, w.Name)
		}
	}
	return topicDocsFromAggs(aggs)
}

func searchDocForThread(th *Thread) searchDoc {
	if th == nil || th.ID == "" {
		return searchDoc{}
	}
	body := strings.Join(searchNonEmpty(append([]string{th.ID, th.Title}, th.Subscribers...)), "\n")
	title := strings.TrimSpace(th.Title)
	if title == "" {
		title = th.ID
	}
	route, _ := json.Marshal(map[string]any{"scope": "topic", "thread": th.ID})
	return searchDoc{
		DocID:     "topic:thread:" + th.ID,
		Kind:      searchKindTopic,
		Title:     title,
		Body:      body,
		Meta:      "",
		RouteJSON: string(route),
		TS:        th.LastAt.UnixMilli(),
		Boost:     0.05,
	}.withHash()
}

var searchFilePathRe = regexp.MustCompile(`(?:^|[\s(（"'"])((?:~|/)[^\s"'()（）\[\]]+\.(?:png|jpe?g|gif|webp|svg|pdf|md|txt|csv|jsonl?|log|zip|tarball|tar|gz|bz2|xlsx?|docx?|pptx?|html?|go|py|js|ts|sh|sql|yaml|yml|toml))`)

// entryFilePaths collects explicit reply file deliverables plus file-looking
// paths embedded in the message body, de-duplicated.
func entryFilePaths(e *Entry) []string {
	if e == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, f := range e.Files {
		if f.URL != "" {
			continue // a Feishu link, not a file the file search can open
		}
		if f.Path != "" {
			add(f.Path)
		} else if f.Name != "" {
			add(f.Name)
		}
	}
	text := e.Text
	if e.Role == "user" {
		if i := strings.Index(text, "\n\n[The human picked"); i >= 0 {
			text = text[:i]
		}
	}
	for _, m := range searchFilePathRe.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	return out
}

func searchDocForEntryFile(e *Entry, p string) searchDoc {
	base := filepath.Base(strings.ReplaceAll(p, "\\", "/"))
	route, _ := json.Marshal(map[string]any{
		"scope":  "file",
		"path":   p,
		"entry":  e.ID,
		"thread": e.Thread,
	})
	return searchDoc{
		DocID:     "file:" + p,
		Kind:      searchKindFile,
		Title:     base,
		Body:      p,
		Meta:      p,
		RouteJSON: string(route),
		Project:   projectNameFromCwd(e.Cwd),
		TS:        e.At.UnixMilli(),
		Boost:     0,
	}.withHash()
}

func searchDocsForEntryFiles(e *Entry) []searchDoc {
	if !searchEntryIndexable(e) {
		return nil
	}
	paths := entryFilePaths(e)
	if len(paths) == 0 {
		return nil
	}
	out := make([]searchDoc, 0, len(paths))
	for _, p := range paths {
		out = append(out, searchDocForEntryFile(e, p))
	}
	return out
}

func searchNonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ---------------------------------------------------------------- pending sync

func (sp *Super) pinnedSetLocked() map[string]bool {
	if sp == nil || sp.st == nil || len(sp.st.Pinned) == 0 {
		return nil
	}
	out := make(map[string]bool, len(sp.st.Pinned))
	for _, id := range sp.st.Pinned {
		if id != "" {
			out[id] = true
		}
	}
	return out
}

// pruneSearchHashesLocked bounds the in-memory doc hash cache to the active
// working set after trimming old entries.
func (sp *Super) pruneSearchHashesLocked() {
	if sp == nil || sp.st == nil || len(sp.searchHashes) == 0 {
		return
	}
	limit := 3*len(sp.st.Entries) + len(sp.st.Workers) + len(sp.st.Threads) + 512
	if len(sp.searchHashes) <= limit {
		return
	}
	keep := make(map[string]string, limit)
	keepDoc := func(id string) {
		if h, ok := sp.searchHashes[id]; ok {
			keep[id] = h
		}
	}
	for _, e := range sp.st.Entries {
		if e == nil {
			continue
		}
		keepDoc("entry:" + e.ID)
		for _, fd := range searchDocsForEntryFiles(e) {
			keepDoc(fd.DocID)
		}
		if id := topicDocID(e.Topic); id != "" {
			keepDoc(id)
		}
	}
	for name, w := range sp.st.Workers {
		keepDoc("worker:" + name)
		if w != nil {
			if id := topicDocID(w.Topic); id != "" {
				keepDoc(id)
			}
		}
	}
	for id := range sp.st.Threads {
		keepDoc("topic:thread:" + id)
	}
	sp.searchHashes = keep
}

// searchStateSnapshot is the lock-free view copied under sp.mu so text
// cleaning, hashing, and SQLite writes never hold sp.mu.
type searchStateSnapshot struct {
	entries  []Entry
	files    searchEntryFiles
	workers  []Worker
	threads  []Thread
	pinned   map[string]bool
	projects searchProjectResolver
	configs  map[string]*ProjectScopeConfig
	dirty    bool
}

func snapshotSearchStateLocked(sp *Super) searchStateSnapshot {
	snap := searchStateSnapshot{
		pinned:   sp.pinnedSetLocked(),
		projects: sp.snapshotSearchProjectResolverLocked(),
		configs:  maps.Clone(sp.projectScopes),
		dirty:    sp.dirty,
	}
	snap.entries = make([]Entry, 0, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e != nil {
			cp := *e
			snap.entries = append(snap.entries, cp)
		}
	}
	snap.workers = make([]Worker, 0, len(sp.st.Workers))
	for _, w := range sp.st.Workers {
		if w != nil {
			cp := *w
			snap.workers = append(snap.workers, cp)
		}
	}
	snap.threads = make([]Thread, 0, len(sp.st.Threads))
	for _, th := range sp.st.Threads {
		if th != nil {
			cp := *th
			snap.threads = append(snap.threads, cp)
		}
	}
	return snap
}

// An incremental writer must use the same inference as the historical
// reindex. A topic can look unambiguous in the working window after unbinding.
func (snap searchStateSnapshot) needsProjectHistory(existing map[string]string) bool {
	needs := func(topic, docID string, pendingFile bool) bool {
		key := topicDocID(topic)
		if key == "" || (!snap.dirty && !pendingFile && existing[docID] != "" && existing[key] != "") {
			return false
		}
		cfg := snap.configs[key]
		return cfg == nil || cfg.Project == ""
	}
	for i := range snap.entries {
		e := &snap.entries[i]
		docID := "entry:" + e.ID
		if !searchEntryIndexable(e) {
			if existing[docID] != "" {
				if len(entryFilePaths(e)) > 0 {
					return true
				}
				if key := topicDocID(e.Topic); key != "" {
					if cfg := snap.configs[key]; cfg == nil || cfg.Project == "" {
						return true
					}
				}
			}
			continue
		}
		if needs(e.Topic, docID, len(snap.files[e]) > 0) {
			return true
		}
	}
	for i := range snap.workers {
		w := &snap.workers[i]
		if needs(w.Topic, "worker:"+w.Name, false) {
			return true
		}
	}
	return false
}

func (snap searchStateSnapshot) candidateDocIDs() []string {
	seen := make(map[string]bool, len(snap.entries)+len(snap.workers)+len(snap.threads))
	ids := make([]string, 0, len(snap.entries)+len(snap.workers)+len(snap.threads))
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for i := range snap.entries {
		e := &snap.entries[i]
		add("entry:" + e.ID)
		for _, d := range snap.files[e] {
			add(d.DocID)
		}
		add(topicDocID(e.Topic))
	}
	for i := range snap.workers {
		w := &snap.workers[i]
		add("worker:" + w.Name)
		add(topicDocID(w.Topic))
	}
	for i := range snap.threads {
		add("topic:thread:" + snap.threads[i].ID)
	}
	return ids
}

func topicDocID(topic string) string {
	if key := strings.ToLower(cleanTopic(topic)); key != "" {
		return "topic:" + key
	}
	return ""
}

func loadSearchDocHashes(db *sql.DB, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for start := 0; start < len(ids); start += 400 {
		end := min(start+400, len(ids))
		chunk := ids[start:end]
		q := `SELECT doc_id,hash FROM search_docs WHERE doc_id IN (?` + strings.Repeat(",?", len(chunk)-1) + `)`
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := db.Query(q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, hash string
			if err := rows.Scan(&id, &hash); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = hash
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// syncPendingSearchDocs indexes in-memory entries, workers, threads, and topics
// whose content differs from search_docs. All DB IO runs outside sp.mu.
func (sp *Super) syncPendingSearchDocs() {
	if sp == nil || sp.db == nil {
		return
	}
	sp.searchSyncMu.Lock()
	defer sp.searchSyncMu.Unlock()

	for attempt := 0; attempt < 4; attempt++ {
		sp.mu.Lock()
		if sp.st == nil {
			sp.mu.Unlock()
			return
		}
		ensureMap(&sp.searchHashes)
		gen := sp.searchDeleteGen
		snap := snapshotSearchStateLocked(sp)
		saved := sp.stateSaveVersions
		existing := maps.Clone(sp.searchHashes)
		needHashes := !sp.searchHashesInit
		sp.mu.Unlock()

		snap.collectEntryFiles(saved)
		if needHashes {
			loaded, err := loadSearchDocHashes(sp.db, snap.candidateDocIDs())
			sp.mu.Lock()
			if err == nil && sp.searchDeleteGen == gen {
				ensureMap(&sp.searchHashes)
				for id, h := range loaded {
					sp.searchHashes[id] = h
					existing[id] = h
				}
				sp.searchHashesInit = true
			}
			sp.mu.Unlock()
		}

		if !snap.dirty {
			snap.files.retainPending(existing)
		}
		if snap.needsProjectHistory(existing) {
			projects, err := sp.completeSearchProjectResolver(sp.db, snap.configs, snap.projects)
			if err != nil {
				log.Printf("search: pending project resolver: %v", err)
				return
			}
			snap.projects = projects
		}

		docs := make([]searchDoc, 0, len(snap.entries)+len(snap.workers)+len(snap.threads))
		seen := make(map[string]bool, cap(docs))
		add := func(d searchDoc) {
			if d.DocID == "" || seen[d.DocID] || existing[d.DocID] == d.Hash {
				return
			}
			seen[d.DocID] = true
			docs = append(docs, d)
		}
		var stale []string
		reconcileTopics := map[string]bool{}
		reconcileFiles := map[string]bool{}
		latestFiles := map[string]searchDoc{}
		for i := range snap.entries {
			e := &snap.entries[i]
			if e.ID == "" {
				continue
			}
			docID := "entry:" + e.ID
			if !searchEntryIndexable(e) {
				if existing[docID] != "" {
					stale = append(stale, docID)
					if key := strings.ToLower(cleanTopic(e.Topic)); key != "" {
						reconcileTopics[key] = true
					}
					for _, p := range entryFilePaths(e) {
						reconcileFiles[p] = true
					}
				}
				continue
			}
			if !snap.dirty && existing[docID] != "" && len(snap.files[e]) == 0 {
				continue
			}
			proj := snap.projects.forEntry(e)
			ed := searchDocForEntry(e, snap.pinned)
			if ed.DocID != "" && ed.Project != proj {
				ed.Project = proj
				ed = ed.withHash()
			}
			add(ed)
			for _, fd := range snap.files[e] {
				if fd.Project != proj {
					fd.Project = proj
					fd = fd.withHash()
				}
				if cur, ok := latestFiles[fd.DocID]; !ok || fd.TS >= cur.TS {
					latestFiles[fd.DocID] = fd
				}
			}
		}
		for _, fd := range latestFiles {
			add(fd)
		}
		for i := range snap.workers {
			w := &snap.workers[i]
			if w.Name == "" || (!snap.dirty && existing["worker:"+w.Name] != "") {
				continue
			}
			wd := searchDocForWorker(w)
			if wd.DocID != "" {
				proj := snap.projects.forWorker(w)
				if wd.Project != proj {
					wd.Project = proj
					wd = wd.withHash()
				}
			}
			add(wd)
		}
		for i := range snap.threads {
			th := &snap.threads[i]
			if th.ID == "" || (!snap.dirty && existing["topic:thread:"+th.ID] != "") {
				continue
			}
			add(searchDocForThread(th))
		}
		aggs := map[string]*topicAgg{}
		for i := range snap.entries {
			e := &snap.entries[i]
			if e.ID != "" && !e.Removed {
				addTopicAgg(aggs, e.Topic, e.At, e.Thread, e.ID)
			}
		}
		for i := range snap.workers {
			w := &snap.workers[i]
			addTopicAgg(aggs, w.Topic, w.CreatedAt, w.Thread, w.Name)
		}
		needed := make(map[string]*topicAgg, len(aggs))
		for key, a := range aggs {
			if !snap.dirty && existing["topic:"+key] != "" {
				continue
			}
			needed[key] = a
		}
		for _, d := range topicDocsFromAggs(needed) {
			proj := snap.projects.forTopic(d.Title)
			if d.Project != proj {
				d.Project = proj
				d = d.withHash()
			}
			add(d)
		}

		if len(docs) == 0 && len(stale) == 0 && len(reconcileTopics) == 0 && len(reconcileFiles) == 0 {
			return
		}
		if hook := sp.searchSyncBeforeWrite; hook != nil {
			hook()
		}
		reconciled, err := applyPendingSearchDocsTx(sp.db, gen, docs, stale, reconcileTopics, reconcileFiles, &snap.projects)
		if errors.Is(err, errSearchStaleSnapshot) {
			continue
		}
		if err != nil {
			log.Printf("search: pending index: %v", err)
			return
		}
		sp.mu.Lock()
		if sp.searchHashes != nil && sp.searchDeleteGen == gen {
			for _, id := range stale {
				delete(sp.searchHashes, id)
			}
			for _, d := range docs {
				sp.searchHashes[d.DocID] = d.Hash
			}
			for id, h := range reconciled {
				if h == "" {
					delete(sp.searchHashes, id)
				} else {
					sp.searchHashes[id] = h
				}
			}
		}
		sp.mu.Unlock()
		return
	}
}

// refreshEntrySearchDoc re-indexes one entry outside sp.mu after pin state
// changes without altering the entry JSON.
func (sp *Super) refreshEntrySearchDoc(id string) {
	if sp == nil || sp.db == nil || id == "" {
		return
	}
	sp.searchSyncMu.Lock()
	defer sp.searchSyncMu.Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		sp.mu.Lock()
		gen := sp.searchDeleteGen
		var cp *Entry
		if e := sp.memEntryLocked(id); e != nil {
			v := *e
			cp = &v
		}
		pinned := sp.pinnedSetLocked()
		configs := maps.Clone(sp.projectScopes)
		projects := sp.snapshotSearchProjectResolverLocked()
		sp.mu.Unlock()
		if cp == nil {
			cp = loadEntryByID(sp.db, id)
		}
		if cp == nil || !searchEntryIndexable(cp) {
			return
		}
		if key := topicDocID(cp.Topic); key != "" {
			if cfg := configs[key]; cfg == nil || cfg.Project == "" {
				var err error
				projects, err = completeSearchProjectResolverTopics(sp.db, configs, projects, []string{cp.Topic}, sp.searchStopped)
				if err != nil {
					log.Printf("search: refresh %s project resolver: %v", id, err)
					return
				}
			}
		}
		doc := searchDocForEntry(cp, pinned)
		if doc.DocID == "" {
			return
		}
		proj := projects.forEntry(cp)
		if doc.Project != proj {
			doc.Project = proj
			doc = doc.withHash()
		}
		err := indexSearchDocsIfGen(sp.db, gen, []searchDoc{doc})
		if errors.Is(err, errSearchStaleSnapshot) {
			continue
		}
		if err != nil {
			log.Printf("search: refresh %s: %v", id, err)
			return
		}
		sp.mu.Lock()
		if sp.searchHashes != nil && sp.searchDeleteGen == gen {
			sp.searchHashes[doc.DocID] = doc.Hash
		}
		sp.mu.Unlock()
		return
	}
}

// ---------------------------------------------------------------- memory docs

var (
	memLeadingH12Re = regexp.MustCompile(`^#{1,2}\s+(.+)$`)
	memCloseHashRe  = regexp.MustCompile(`\s+#+\s*$`)
)

func memTitleFromText(text string) string {
	text = strings.TrimPrefix(text, "\uFEFF")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	for _, raw := range strings.Split(text, "\n") {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		m := memLeadingH12Re.FindStringSubmatch(t)
		if len(m) < 2 {
			return ""
		}
		h := memCloseHashRe.ReplaceAllString(m[1], "")
		h = strings.TrimSpace(mdMarks.Replace(h))
		if h == "" {
			return ""
		}
		return clip(h, 180)
	}
	return ""
}

func formatDreamStamp(name string) string {
	base := strings.TrimSuffix(name, ".md")
	if len(base) == 15 && base[4] == '-' && base[7] == '-' && base[10] == '-' {
		return base[:10] + " " + base[11:13] + ":" + base[13:15]
	}
	return base
}

func (sp *Super) searchDreamPaths() []string {
	m, _ := filepath.Glob(filepath.Join(sp.routerDir(), "dreams", "*.md"))
	return m
}

func memoryDocFor(text, rel, routePath, kind string, mtime time.Time) searchDoc {
	title := memTitleFromText(text)
	if title == "" {
		title = filepath.Base(rel)
	}
	if kind == searchKindDream {
		base := strings.TrimSuffix(filepath.Base(rel), ".md")
		title = formatDreamStamp(base) + " " + title
	}
	boost := 0.2
	if kind == searchKindDream {
		boost = 0.05
	} else if strings.HasPrefix(rel, "memory/tasks/done/") {
		boost = -0.25
	}
	route, _ := json.Marshal(map[string]any{
		"scope": "memory",
		"kind":  kind,
		"rel":   rel,
		"path":  routePath,
	})
	meta := strings.TrimSuffix(rel, ".md")
	meta = strings.TrimPrefix(meta, "memory/")
	meta = strings.TrimPrefix(meta, "dreams/")
	proj := ""
	if kind == searchKindMemory {
		proj = projectFromMemoryRoutePath(routePath)
	}
	return searchDoc{
		DocID:     kind + ":" + rel,
		Kind:      kind,
		Title:     title,
		Body:      text,
		Meta:      meta,
		RouteJSON: string(route),
		Project:   proj,
		TS:        mtime.UnixMilli(),
		Boost:     boost,
	}.withHash()
}

type searchFileWatermark struct {
	rel     string
	size    int64
	mtimeNS int64
	hash    string
	docID   string
}

// invalidateMemorySearchFile forces the next memory sync to re-read or prune
// rel even if a rapid edit kept the same size and mtime.
func (sp *Super) invalidateMemorySearchFile(rel string) {
	if sp == nil || sp.db == nil || rel == "" {
		return
	}
	rel = "memory/" + strings.TrimPrefix(filepath.ToSlash(rel), "memory/")
	_, _ = sp.db.Exec(`UPDATE search_files SET size=-1, mtime_ns=0 WHERE rel=?`, rel)
}

// deleteMemorySearchFile removes a deleted memory file from the search index
// and watermark table immediately.
func (sp *Super) deleteMemorySearchFile(rel string) {
	if sp == nil || sp.db == nil || rel == "" {
		return
	}
	rel = "memory/" + strings.TrimPrefix(filepath.ToSlash(rel), "memory/")
	tx, err := sp.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	if _, err := deleteSearchDoc(tx, searchKindMemory+":"+rel); err != nil {
		return
	}
	if _, err := tx.Exec(`DELETE FROM search_files WHERE rel=?`, rel); err != nil {
		return
	}
	_ = tx.Commit()
}

// syncMemorySearchDocs reconciles memory/ and dreams/ on disk with search_docs,
// reading only files whose (size, mtime_ns) watermark changed.
func (sp *Super) syncMemorySearchDocs() {
	if sp == nil || sp.db == nil {
		return
	}
	sp.searchMemorySyncMu.Lock()
	defer sp.searchMemorySyncMu.Unlock()

	type scanFile struct {
		rel, kind, routePath string
		size                 int64
		mtime                time.Time
	}
	var files []scanFile
	addWalk := func(root, prefix, kind string) {
		if root == "" {
			return
		}
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
				return nil
			}
			relRaw, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			fi, serr := os.Stat(p)
			if serr != nil {
				return nil
			}
			rel := prefix + filepath.ToSlash(relRaw)
			routePath := filepath.ToSlash(relRaw)
			if kind == searchKindDream {
				routePath = rel
			}
			files = append(files, scanFile{rel: rel, kind: kind, routePath: routePath, size: fi.Size(), mtime: fi.ModTime()})
			return nil
		})
	}
	addWalk(sp.memDir(), "memory/", searchKindMemory)
	for _, name := range []string{"memory.md", "memory-archive.md"} {
		p := filepath.Join(sp.routerDir(), name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			files = append(files, scanFile{rel: name, kind: searchKindMemory, routePath: name, size: fi.Size(), mtime: fi.ModTime()})
		}
	}
	for _, p := range sp.searchDreamPaths() {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		name := filepath.Base(p)
		files = append(files, scanFile{rel: "dreams/" + name, kind: searchKindDream, routePath: "dreams/" + name, size: fi.Size(), mtime: fi.ModTime()})
	}

	known := map[string]searchFileWatermark{}
	rows, err := sp.db.Query(`SELECT rel,size,mtime_ns,hash,doc_id FROM search_files`)
	if err == nil {
		for rows.Next() {
			var w searchFileWatermark
			if rows.Scan(&w.rel, &w.size, &w.mtimeNS, &w.hash, &w.docID) == nil {
				known[w.rel] = w
			}
		}
		rows.Close()
	}

	var docs []searchDoc
	watermarks := make([]searchFileWatermark, 0, len(files))
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f.rel] {
			continue
		}
		seen[f.rel] = true
		docID := f.kind + ":" + f.rel
		if w, ok := known[f.rel]; ok && w.size == f.size && w.mtimeNS == f.mtime.UnixNano() && w.docID == docID {
			watermarks = append(watermarks, w)
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(sp.routerDir(), filepath.FromSlash(f.rel)))
		if rerr != nil {
			continue
		}
		text := string(b)
		if f.kind == searchKindMemory && isGeneratedTaskIndex(f.routePath, text) {
			delete(seen, f.rel)
			continue
		}
		d := memoryDocFor(text, f.rel, f.routePath, f.kind, f.mtime)
		docs = append(docs, d)
		h := sha256.Sum256(b)
		watermarks = append(watermarks, searchFileWatermark{
			rel: f.rel, size: f.size, mtimeNS: f.mtime.UnixNano(), hash: hex.EncodeToString(h[:])[:32], docID: d.DocID,
		})
	}

	var stale []searchFileWatermark
	for rel, w := range known {
		if seen[rel] {
			continue
		}
		if strings.HasPrefix(rel, "memory/") || strings.HasPrefix(rel, "dreams/") || rel == "memory.md" || rel == "memory-archive.md" {
			stale = append(stale, w)
		}
	}
	if len(docs) == 0 && len(stale) == 0 && len(watermarks) == len(known) {
		return
	}
	tx, err := sp.db.Begin()
	if err != nil {
		log.Printf("search: memory sync begin: %v", err)
		return
	}
	defer tx.Rollback()
	for _, d := range docs {
		if err := upsertSearchDoc(tx, d); err != nil {
			log.Printf("search: memory index: %v", err)
			return
		}
	}
	for _, w := range watermarks {
		if _, err := tx.Exec(`INSERT INTO search_files(rel,size,mtime_ns,hash,doc_id) VALUES(?,?,?,?,?)
			ON CONFLICT(rel) DO UPDATE SET size=excluded.size, mtime_ns=excluded.mtime_ns, hash=excluded.hash, doc_id=excluded.doc_id`,
			w.rel, w.size, w.mtimeNS, w.hash, w.docID); err != nil {
			log.Printf("search: watermark: %v", err)
			return
		}
	}
	for _, w := range stale {
		if _, err := deleteSearchDoc(tx, w.docID); err != nil {
			log.Printf("search: stale memory doc: %v", err)
			return
		}
		if _, err := tx.Exec(`DELETE FROM search_files WHERE rel=?`, w.rel); err != nil {
			return
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("search: memory sync commit: %v", err)
	}
}

// ---------------------------------------------------------------- backfill

const (
	searchBackfillMarker        = "search_index_v1"
	searchProjectBackfillMarker = "search_index_project_v1"

	// searchBackfillRetryDefault is the initial delay between full backfill
	// attempts after a failure; the delay doubles up to searchBackfillRetryMax.
	searchBackfillRetryDefault = 5 * time.Second
	searchBackfillRetryMax     = 5 * time.Minute
)

func searchBackfillMarkersComplete(db *sql.DB) bool {
	if db == nil {
		return true
	}
	var v1, projV1 string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, searchBackfillMarker).Scan(&v1); err != nil || v1 != "done" {
		return false
	}
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, searchProjectBackfillMarker).Scan(&projV1); err != nil || projV1 != "done" {
		return false
	}
	return true
}

func (sp *Super) startSearchBackfill() {
	if sp == nil || sp.db == nil {
		return
	}
	sp.searchBackfillOnce.Do(func() {
		done := make(chan struct{})
		firstDone := make(chan struct{})
		sp.searchRunMu.Lock()
		sp.searchBackfillDone = done
		sp.searchBackfillFirstDone = firstDone
		sp.searchRunMu.Unlock()
		if searchBackfillMarkersComplete(sp.db) {
			close(done)
			close(firstDone)
			return
		}
		// Every unfinished database — including a brand-new empty one — runs
		// the same error-returning backfill through the retry loop. The Once
		// only guards launching this coordinator; a failed attempt leaves the
		// marker unset and the loop retries with backoff instead of closing
		// done and giving up for the whole Hub lifetime.
		go func() {
			defer close(done)
			sp.runSearchBackfillLoop(firstDone)
		}()
	})
}

// runSearchBackfillLoop runs runSearchBackfill until it completes or shutdown
// is requested. Failed attempts are retried with exponential backoff that is
// interruptible by stopSearchBackfill. firstDone, if any, is closed after the
// first attempt.
func (sp *Super) runSearchBackfillLoop(firstDone chan struct{}) {
	delay := sp.searchBackfillRetryBase
	if delay <= 0 {
		delay = searchBackfillRetryDefault
	}
	defer func() {
		if firstDone != nil {
			close(firstDone)
		}
	}()
	for attempt := 1; ; attempt++ {
		if sp.searchStopped() {
			return
		}
		err := sp.runSearchBackfill()
		if firstDone != nil {
			close(firstDone)
			firstDone = nil
		}
		if err == nil || errors.Is(err, errSearchBackfillStopped) {
			return
		}
		log.Printf("search: backfill attempt %d failed: %v; retrying in %s", attempt, err, delay)
		if sp.searchBackfillRetryHook != nil {
			sp.searchBackfillRetryHook(attempt, err)
		}
		select {
		case <-sp.searchStopNotify():
			return
		case <-time.After(delay):
		}
		if delay < searchBackfillRetryMax {
			delay *= 2
			if delay > searchBackfillRetryMax {
				delay = searchBackfillRetryMax
			}
		}
	}
}

func (sp *Super) waitForSearchBackfill() {
	sp.waitForSearchBackfillMax(3 * time.Second)
}

func (sp *Super) waitForSearchBackfillMax(maxWait time.Duration) {
	done, ch := sp.searchBackfillChans()
	if ch == nil {
		ch = done
	}
	if ch == nil {
		return
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	}
}

var errSearchBackfillStopped = errors.New("search backfill stopped")

func (sp *Super) searchStopNotify() <-chan struct{} {
	if sp == nil {
		return nil
	}
	sp.searchRunMu.Lock()
	defer sp.searchRunMu.Unlock()
	return sp.searchStop
}

func (sp *Super) searchBackfillChans() (done, firstDone chan struct{}) {
	if sp == nil {
		return nil, nil
	}
	sp.searchRunMu.Lock()
	defer sp.searchRunMu.Unlock()
	return sp.searchBackfillDone, sp.searchBackfillFirstDone
}

func (sp *Super) searchStopped() bool {
	ch := sp.searchStopNotify()
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// stopSearchBackfill closes the shutdown channel once so an interrupted
// backfill exits cleanly without marking the index complete.
func (sp *Super) stopSearchBackfill() {
	if sp == nil {
		return
	}
	sp.searchRunMu.Lock()
	defer sp.searchRunMu.Unlock()
	sp.searchResume = nil // calls off a backfill that has not begun yet
	sp.searchStopOnce.Do(func() {
		if sp.searchStop != nil {
			close(sp.searchStop)
		}
	})
}

// waitSearchBackfill returns once a stopped backfill has made its last write.
func (sp *Super) waitSearchBackfill() {
	if done, _ := sp.searchBackfillChans(); done != nil {
		<-done
	}
}

// resumeSearchBackfill undoes stopSearchBackfill for a hub that becomes active
// again on the same Super; an unfinished backfill starts over. It never blocks:
// if the stopped backfill is still finishing a write, the new one waits for it
// in the background, and until then the search work stays marked as stopped so
// that the old one cannot carry on.
func (sp *Super) resumeSearchBackfill() {
	if !sp.searchStopped() {
		return
	}
	sp.searchRunMu.Lock()
	defer sp.searchRunMu.Unlock()
	if sp.searchResume != nil {
		return // already on its way
	}
	prev, done, firstDone := sp.searchBackfillDone, make(chan struct{}), make(chan struct{})
	sp.searchResume, sp.searchBackfillDone, sp.searchBackfillFirstDone = done, done, firstDone
	resumed := false
	if chanClosed(prev) {
		resumed = sp.takeSearchResumeLocked(done)
	}
	go func() {
		defer close(done)
		if !resumed {
			<-prev
			sp.searchRunMu.Lock()
			resumed = sp.takeSearchResumeLocked(done)
			sp.searchRunMu.Unlock()
		}
		if !resumed || searchBackfillMarkersComplete(sp.db) {
			close(firstDone)
			return
		}
		sp.runSearchBackfillLoop(firstDone)
	}()
}

// takeSearchResumeLocked lifts the stop for the backfill that owns done,
// unless the hub stepped down again meanwhile. Requires searchRunMu.
func (sp *Super) takeSearchResumeLocked(done chan struct{}) bool {
	if sp.searchResume != done {
		return false
	}
	sp.searchResume = nil
	sp.searchStop = make(chan struct{})
	sp.searchStopOnce = sync.Once{}
	return true
}

// chanClosed reports whether nothing is left to wait for; nil means never begun.
func chanClosed(ch chan struct{}) bool {
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (sp *Super) searchBackfillStep(name string, fn func() error) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		if sp.searchStopped() {
			return errSearchBackfillStopped
		}
		if attempt > 0 {
			delay := time.Duration(1<<uint(attempt-1)) * 150 * time.Millisecond
			select {
			case <-sp.searchStopNotify():
				return errSearchBackfillStopped
			case <-time.After(delay):
			}
		}
		err := fn()
		if err == nil {
			return nil
		}
		if errors.Is(err, errSearchBackfillStopped) || errors.Is(err, errSearchStaleSnapshot) {
			return err
		}
		if strings.Contains(err.Error(), "database is closed") {
			return errSearchBackfillStopped
		}
		lastErr = err
		log.Printf("search: backfill %s attempt %d: %v", name, attempt+1, err)
	}
	log.Printf("search: backfill %s failed after retries: %v", name, lastErr)
	return lastErr
}

// runSearchBackfill performs up to four snapshot passes over the searchable
// tables and writes the completion marker only after the index generation is
// stable. It returns nil once the marker is durable, errSearchBackfillStopped
// on shutdown, or the underlying error when an attempt cannot converge; the
// caller is responsible for retrying.
// buildBackfillProjectResolver builds the deterministic topic->project map
// across both in-memory state and all persisted DB rows so historical entries
// outside the in-memory working window receive authoritative project tags.
// Any query, scan, or row-iteration error fails the pass so incomplete
// observations never commit the backfill completion marker.
func (sp *Super) buildBackfillProjectResolver() (searchProjectResolver, error) {
	sp.mu.Lock()
	configs := make(map[string]*ProjectScopeConfig, len(sp.projectScopes))
	for k, v := range sp.projectScopes {
		configs[k] = cloneProjectScopeConfig(v)
	}
	r := buildSearchProjectResolver(sp.st, configs)
	sp.mu.Unlock()

	if sp.db == nil {
		return r, nil
	}
	return sp.completeSearchProjectResolver(sp.db, configs, r)
}

func topicKey(topic string) string {
	return strings.ToLower(cleanTopic(topic))
}

const (
	topicKeySQLExpr      = `CASE WHEN topic_key != '' THEN topic_key ELSE LOWER(COALESCE(json_extract(data,'$.topic'),'')) END`
	entriesTopicCwdWhere = `CASE WHEN json_valid(data) THEN COALESCE(json_extract(data,'$.removed'), 0) = 0 AND ` + topicKeySQLExpr + ` != '' AND COALESCE(json_extract(data,'$.cwd'),'') != '' ELSE 0 END`
	workersTopicCwdWhere = `CASE WHEN json_valid(data) THEN ` + topicKeySQLExpr + ` != '' AND COALESCE(json_extract(data,'$.cwd'),'') != '' ELSE 0 END`
	entriesTopicCwdQuery = `SELECT DISTINCT ` + topicKeySQLExpr + `, COALESCE(json_extract(data,'$.cwd'),'') FROM entries WHERE ` + entriesTopicCwdWhere
	workersTopicCwdQuery = `SELECT DISTINCT ` + topicKeySQLExpr + `, COALESCE(json_extract(data,'$.cwd'),'') FROM workers WHERE ` + workersTopicCwdWhere
)

func (sp *Super) completeSearchProjectResolver(db rowQuerier, configs map[string]*ProjectScopeConfig, r searchProjectResolver) (searchProjectResolver, error) {
	return completeSearchProjectResolverQuery(db, configs, r, sp.searchStopped)
}

func explicitTopicsFromConfigsOrResolver(configs map[string]*ProjectScopeConfig, r searchProjectResolver) map[string]string {
	explicit := map[string]string{}
	if configs != nil {
		for _, c := range configs {
			if c != nil && c.Kind == "topic" && c.Project != "" {
				explicit[strings.ToLower(c.Name)] = c.Project
			}
		}
		return explicit
	}
	for t, p := range r.explicitTopics {
		if t != "" && p != "" {
			explicit[t] = p
		}
	}
	return explicit
}

func cloneObservedProjects(src map[string]map[string]string, explicit map[string]string) map[string]map[string]string {
	observed := make(map[string]map[string]string, len(src))
	for t, projs := range src {
		if explicit[t] != "" {
			continue
		}
		cp := make(map[string]string, len(projs))
		for k, v := range projs {
			cp[k] = v
		}
		observed[t] = cp
	}
	return observed
}

func completeSearchProjectResolverTopics(db rowQuerier, configs map[string]*ProjectScopeConfig, r searchProjectResolver, topics []string, stopped func() bool) (searchProjectResolver, error) {
	explicit := explicitTopicsFromConfigsOrResolver(configs, r)
	if r.allDBResolved || db == nil {
		return r, nil
	}
	seen := map[string]bool{}
	missing := make([]string, 0, len(topics))
	for _, raw := range topics {
		t := strings.ToLower(cleanTopic(raw))
		if t == "" || explicit[t] != "" || r.resolvedTopics[t] || seen[t] {
			continue
		}
		seen[t] = true
		missing = append(missing, t)
	}
	if len(missing) == 0 {
		return r, nil
	}
	sort.Strings(missing)

	observed := cloneObservedProjects(r.observedProjects, explicit)
	observe := func(topic, cwd string) {
		t := strings.ToLower(cleanTopic(topic))
		if t == "" || explicit[t] != "" {
			return
		}
		p := projectNameFromCwd(cwd)
		if p == "" {
			return
		}
		m := observed[t]
		if m == nil {
			m = map[string]string{}
			observed[t] = m
		}
		m[strings.ToLower(p)] = p
	}

	const chunk = 200
	for _, baseQ := range []string{entriesTopicCwdQuery, workersTopicCwdQuery} {
		for start := 0; start < len(missing); start += chunk {
			if stopped != nil && stopped() {
				return searchProjectResolver{}, errSearchBackfillStopped
			}
			part := missing[start:min(start+chunk, len(missing))]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
			args := make([]any, 0, len(part))
			for _, t := range part {
				args = append(args, t)
			}
			q := baseQ + ` AND ` + topicKeySQLExpr + ` IN (` + placeholders + `)`
			rows, err := db.Query(q, args...)
			if err != nil {
				return searchProjectResolver{}, fmt.Errorf("project scan query: %w", err)
			}
			for rows.Next() {
				var topic, cwd string
				if err := rows.Scan(&topic, &cwd); err != nil {
					rows.Close()
					return searchProjectResolver{}, fmt.Errorf("project scan row: %w", err)
				}
				observe(topic, cwd)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return searchProjectResolver{}, fmt.Errorf("project scan iter: %w", err)
			}
			rows.Close()
		}
	}

	out := searchProjectResolver{
		topicToProject:   maps.Clone(r.topicToProject),
		observedProjects: observed,
		explicitTopics:   explicit,
		resolvedTopics:   maps.Clone(r.resolvedTopics),
		allDBResolved:    r.allDBResolved,
	}
	if out.topicToProject == nil {
		out.topicToProject = map[string]string{}
	}
	if out.resolvedTopics == nil {
		out.resolvedTopics = map[string]bool{}
	}
	for _, t := range missing {
		out.resolvedTopics[t] = true
		projs := observed[t]
		if len(projs) == 1 {
			for _, p := range projs {
				out.topicToProject[t] = p
			}
		} else {
			delete(out.topicToProject, t)
		}
	}
	for t, p := range explicit {
		out.topicToProject[t] = p
	}
	return out, nil
}

func completeSearchProjectResolverQuery(db rowQuerier, configs map[string]*ProjectScopeConfig, r searchProjectResolver, stopped func() bool) (searchProjectResolver, error) {
	explicit := explicitTopicsFromConfigsOrResolver(configs, r)
	observed := cloneObservedProjects(r.observedProjects, explicit)
	observe := func(topic, cwd string) {
		t := strings.ToLower(cleanTopic(topic))
		if t == "" || explicit[t] != "" {
			return
		}
		p := projectNameFromCwd(cwd)
		if p == "" {
			return
		}
		m := observed[t]
		if m == nil {
			m = map[string]string{}
			observed[t] = m
		}
		m[strings.ToLower(p)] = p
	}
	for _, q := range []string{entriesTopicCwdQuery, workersTopicCwdQuery} {
		if stopped != nil && stopped() {
			return searchProjectResolver{}, errSearchBackfillStopped
		}
		rows, err := db.Query(q)
		if err != nil {
			return searchProjectResolver{}, fmt.Errorf("project scan query: %w", err)
		}
		for rows.Next() {
			var topic, cwd string
			if err := rows.Scan(&topic, &cwd); err != nil {
				rows.Close()
				return searchProjectResolver{}, fmt.Errorf("project scan row: %w", err)
			}
			observe(topic, cwd)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return searchProjectResolver{}, fmt.Errorf("project scan iter: %w", err)
		}
		rows.Close()
	}
	out := searchProjectResolver{
		topicToProject:   map[string]string{},
		observedProjects: observed,
		explicitTopics:   explicit,
		allDBResolved:    true,
	}
	for t, projs := range observed {
		if len(projs) == 1 {
			for _, p := range projs {
				out.topicToProject[t] = p
			}
		}
	}
	for t, p := range explicit {
		out.topicToProject[t] = p
	}
	return out, nil
}

func (sp *Super) runSearchBackfill() error {
	if searchBackfillMarkersComplete(sp.db) {
		return nil
	}
	log.Printf("search: starting background index backfill")
	for pass := 0; pass < 4; pass++ {
		if sp.searchStopped() {
			return errSearchBackfillStopped
		}
		startGen := readSearchDeleteGen(sp.db)
		sp.mu.Lock()
		pinned := sp.pinnedSetLocked()
		sp.mu.Unlock()
		projects, err := sp.buildBackfillProjectResolver()
		if err != nil {
			return fmt.Errorf("project resolver: %w", err)
		}
		aggs := map[string]*topicAgg{}
		if err := sp.searchBackfillStep("entries", func() error { return sp.backfillEntries(startGen, aggs, pinned, projects) }); errors.Is(err, errSearchStaleSnapshot) {
			continue
		} else if err != nil {
			return fmt.Errorf("entries: %w", err)
		}
		if err := sp.searchBackfillStep("workers/topics", func() error { return sp.backfillWorkersAndTopics(startGen, aggs, projects) }); errors.Is(err, errSearchStaleSnapshot) {
			continue
		} else if err != nil {
			return fmt.Errorf("workers/topics: %w", err)
		}
		if err := sp.searchBackfillStep("topics", func() error { return sp.backfillTopicDocs(startGen, aggs, projects) }); errors.Is(err, errSearchStaleSnapshot) {
			continue
		} else if err != nil {
			return fmt.Errorf("topics: %w", err)
		}
		sp.syncMemorySearchDocs()
		if sp.searchStopped() {
			return errSearchBackfillStopped
		}
		tx, err := sp.db.Begin()
		if err != nil {
			log.Printf("search: backfill marker tx: %v", err)
			return fmt.Errorf("marker tx: %w", err)
		}
		if readSearchDeleteGen(tx) != startGen {
			tx.Rollback()
			continue
		}
		for _, k := range []string{searchBackfillMarker, searchProjectBackfillMarker} {
			if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?, 'done') ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k); err != nil {
				tx.Rollback()
				log.Printf("search: backfill marker: %v", err)
				return fmt.Errorf("marker write: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			log.Printf("search: backfill marker commit: %v", err)
			return fmt.Errorf("marker commit: %w", err)
		}
		sp.mu.Lock()
		sp.searchHashesInit = false
		sp.searchHashes = map[string]string{}
		sp.mu.Unlock()
		_, _ = walCheckpoint(sp.db, "TRUNCATE")
		log.Printf("search: background index backfill complete")
		return nil
	}
	return fmt.Errorf("backfill did not converge after 4 passes")
}

func (sp *Super) backfillEntries(expectedGen uint64, aggs map[string]*topicAgg, pinned map[string]bool, projects searchProjectResolver) error {
	last := int64(0)
	for {
		if sp.searchStopped() {
			return errSearchBackfillStopped
		}
		rows, err := sp.db.Query(`SELECT rowid, data FROM entries WHERE rowid > ? ORDER BY rowid ASC LIMIT 500`, last)
		if err != nil {
			return err
		}
		type row struct {
			rowid int64
			data  string
		}
		var batch []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.rowid, &r.data); err != nil {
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
			return nil
		}
		tx, err := sp.db.Begin()
		if err != nil {
			return err
		}
		if readSearchDeleteGen(tx) != expectedGen {
			tx.Rollback()
			return errSearchStaleSnapshot
		}
		for _, r := range batch {
			last = r.rowid
			var e Entry
			if json.Unmarshal([]byte(r.data), &e) != nil {
				continue
			}
			if !e.Removed {
				addTopicAgg(aggs, e.Topic, e.At, e.Thread, e.ID)
			}
			if !searchEntryIndexable(&e) {
				continue
			}
			proj := projects.forEntry(&e)
			ed := searchDocForEntry(&e, pinned)
			if ed.Project != proj {
				ed.Project = proj
				ed = ed.withHash()
			}
			if err := upsertSearchDoc(tx, ed); err != nil {
				tx.Rollback()
				return err
			}
			for _, fd := range searchDocsForEntryFiles(&e) {
				if fd.Project != proj {
					fd.Project = proj
					fd = fd.withHash()
				}
				if err := upsertSearchDoc(tx, fd); err != nil {
					tx.Rollback()
					return err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		select {
		case <-sp.searchStopNotify():
			return errSearchBackfillStopped
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (sp *Super) backfillWorkersAndTopics(expectedGen uint64, aggs map[string]*topicAgg, projects searchProjectResolver) error {
	var workers []*Worker
	if err := loadRows(sp.db, `SELECT data FROM workers`, func(w *Worker) {
		if w.Topic != "" {
			w.Topic = cleanTopic(w.Topic)
		}
		workers = append(workers, w)
	}); err != nil {
		return err
	}

	var threads []*Thread
	if err := loadRows(sp.db, `SELECT data FROM threads`, func(th *Thread) {
		threads = append(threads, th)
	}); err != nil {
		return err
	}

	docs := make([]searchDoc, 0, len(workers)+len(threads))
	for _, w := range workers {
		addTopicAgg(aggs, w.Topic, w.CreatedAt, w.Thread, w.Name)
		wd := searchDocForWorker(w)
		proj := projects.forWorker(w)
		if wd.Project != proj {
			wd.Project = proj
			wd = wd.withHash()
		}
		docs = append(docs, wd)
	}
	for _, th := range threads {
		docs = append(docs, searchDocForThread(th))
	}
	for start := 0; start < len(docs); start += 200 {
		if sp.searchStopped() {
			return errSearchBackfillStopped
		}
		end := min(start+200, len(docs))
		if err := indexSearchDocsIfGen(sp.db, expectedGen, docs[start:end]); err != nil {
			return err
		}
		select {
		case <-sp.searchStopNotify():
			return errSearchBackfillStopped
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil
}

func (sp *Super) backfillTopicDocs(expectedGen uint64, aggs map[string]*topicAgg, projects searchProjectResolver) error {
	docs := topicDocsFromAggs(aggs)
	for i := range docs {
		proj := projects.forTopic(docs[i].Title)
		if docs[i].Project != proj {
			docs[i].Project = proj
			docs[i] = docs[i].withHash()
		}
	}
	for start := 0; start < len(docs); start += 500 {
		if sp.searchStopped() {
			return errSearchBackfillStopped
		}
		end := min(start+500, len(docs))
		if err := indexSearchDocsIfGen(sp.db, expectedGen, docs[start:end]); err != nil {
			return err
		}
		select {
		case <-sp.searchStopNotify():
			return errSearchBackfillStopped
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil
}
