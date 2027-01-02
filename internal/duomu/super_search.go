package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	defaultSearchLimit = 30
	maxSearchLimit     = 50
	searchSnippetRunes = 140
	searchLeadRunes    = 36

	searchScopeChat   = "chat"
	searchScopeAll    = "all"
	searchScopeWorker = "worker"
	searchScopeTopic  = "topic"
	searchScopeMemory = "memory"
	searchScopeFile   = "file"

	searchRecencyWeight   = 0.35
	searchRecencyWindowMS = int64(180 * 24 * 60 * 60 * 1000)
)

var (
	searchCodeFenceRe   = regexp.MustCompile("(?s)```[^\\n`]*\\n?(.*?)(?:```|$)")
	searchLinkKeepURLRe = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\n]+)\)`)
	searchQuoteLeadRe   = regexp.MustCompile(`^\s*[#>*•]+\s+`)
	searchBulletRe      = regexp.MustCompile(`^\s*-\s+`)
)

func toLowerRunes(s string) []rune {
	rs := []rune(s)
	out := make([]rune, len(rs))
	for i, r := range rs {
		out[i] = unicode.ToLower(r)
	}
	return out
}

func runesIndexFold(hayLow, needleLow []rune) int {
	n, m := len(hayLow), len(needleLow)
	if m == 0 {
		return 0
	}
	if m > n {
		return -1
	}
	first := needleLow[0]
	limit := n - m
	for i := 0; i <= limit; i++ {
		if hayLow[i] != first {
			continue
		}
		ok := true
		for j := 1; j < m; j++ {
			if hayLow[i+j] != needleLow[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

// cleanSearchText turns raw Markdown entry text into clean single-line plain text
// while preserving code block bodies, numbers, paths, and (when includeURLs is set)
// link target URLs and quick-reply options.
func cleanSearchText(e *Entry, includeURLs bool) string {
	t := e.Text
	if e.Role == "user" {
		if i := strings.Index(t, "\n\n[The human picked"); i >= 0 {
			t = t[:i]
		}
		if i := strings.LastIndex(t, "附件：\n"); i >= 0 {
			head := strings.TrimSpace(t[:i])
			att := oneLine(t[i+len("附件：\n"):])
			if att != "" {
				t = strings.TrimSpace(head + " 📎 " + att)
			} else {
				t = head
			}
		}
	}
	t = searchCodeFenceRe.ReplaceAllString(t, " $1 ")
	if !includeURLs {
		t = pendingImgRe.ReplaceAllString(t, " ")
		t = pendingLinkRe.ReplaceAllString(t, "$1")
	} else {
		t = searchLinkKeepURLRe.ReplaceAllString(t, "$1 ($2)")
	}
	var parts []string
	for _, l := range strings.Split(t, "\n") {
		l = searchQuoteLeadRe.ReplaceAllString(l, "")
		l = searchBulletRe.ReplaceAllString(l, "")
		l = strings.TrimSpace(mdMarks.Replace(l))
		if l != "" {
			parts = append(parts, l)
		}
	}
	if includeURLs && len(e.Options) > 0 {
		parts = append(parts, strings.Join(e.Options, " / "))
	}
	out := oneLine(strings.Join(parts, " "))
	if out == "" {
		out = oneLine(e.Text)
	}
	return out
}

func matchTermsSnippet(text string, terms [][]rune) (string, bool) {
	if text == "" {
		return "", false
	}
	orig := []rune(text)
	low := make([]rune, len(orig))
	for i, r := range orig {
		low[i] = unicode.ToLower(r)
	}
	firstIdx := -1
	for ti, tr := range terms {
		idx := runesIndexFold(low, tr)
		if idx < 0 {
			return "", false
		}
		if ti == 0 {
			firstIdx = idx
		}
	}
	if len(orig) <= searchSnippetRunes {
		return text, true
	}
	start := max(0, firstIdx-searchLeadRunes)
	end := start + searchSnippetRunes
	if end > len(orig) {
		end = len(orig)
		start = max(0, end-searchSnippetRunes)
	}
	if termEnd := firstIdx + len(terms[0]); termEnd > end && termEnd <= len(orig) {
		if len(terms[0]) >= searchSnippetRunes {
			start = firstIdx
			end = min(len(orig), firstIdx+searchSnippetRunes)
		} else {
			end = termEnd
			start = max(0, end-searchSnippetRunes)
		}
	}
	out := string(orig[start:end])
	if start > 0 {
		out = "…" + strings.TrimLeft(out, " ")
	}
	if end < len(orig) {
		out = strings.TrimRight(out, " ") + "…"
	}
	return out, true
}

func normalizeSearchScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", searchScopeChat:
		return searchScopeChat
	case searchScopeAll, searchScopeWorker, searchScopeTopic, searchScopeMemory, searchScopeFile, searchScopeSession:
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return searchScopeChat
}

func encodeSearchCursor(offset int) string {
	if offset <= 0 {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset)))
}

func encodeChatSearchCursor(ts, ns, n int64, docID string) string {
	if docID == "" {
		return ""
	}
	raw := "cn:" + strconv.FormatInt(ts, 10) + ":" + strconv.FormatInt(ns, 10) + ":" + strconv.FormatInt(n, 10) + ":" + docID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeChatSearchCursor(raw string) (int64, int64, int64, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0, 0, "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, 0, 0, "", false
	}
	rest, ok := strings.CutPrefix(string(b), "cn:")
	if !ok {
		return 0, 0, 0, "", false
	}
	parts := strings.SplitN(rest, ":", 4)
	if len(parts) != 4 || parts[3] == "" {
		return 0, 0, 0, "", false
	}
	ts, err1 := strconv.ParseInt(parts[0], 10, 64)
	ns, err2 := strconv.ParseInt(parts[1], 10, 64)
	n, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, "", false
	}
	return ts, ns, n, parts[3], true
}

func decodeSearchCursor(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if b, err := base64.RawURLEncoding.DecodeString(raw); err == nil {
		if s := strings.TrimPrefix(string(b), "o:"); s != string(b) {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				return n
			}
		}
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return 0
}

// searchRankExpr combines weighted BM25 (title=3, meta=2, body=1) with a
// bounded recency decay and the document's boost.
func searchRankExpr() string {
	return `(-bm25(search_fts,0.0,0.0,3.0,2.0,1.0) + ` +
		strconv.FormatFloat(searchRecencyWeight, 'f', 2, 64) +
		` * (1.0 - MIN(1.0, MAX(0.0, (? - d.ts) / ` + strconv.FormatInt(searchRecencyWindowMS, 10) + `.0))) + d.boost)`
}

func searchQueryTerms(q string) [][]rune {
	terms := make([][]rune, 0, 4)
	seen := map[string]bool{}
	for _, f := range strings.Fields(q) {
		f = strings.TrimRight(f, "*")
		lr := toLowerRunes(f)
		key := string(lr)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		terms = append(terms, lr)
	}
	return terms
}

// Search is the default chat-scope entry point.
func (sp *Super) Search(thread, query string, limit int) (SearchResult, error) {
	return sp.SearchScoped(thread, query, limit, searchScopeChat, "")
}

type searchRawRow struct {
	docID     string
	kind      string
	title     string
	body      string
	meta      string
	routeJSON string
	ts        int64
	boost     float64
	rank      float64
}

func substringSearchTerms(q string) []string {
	terms := searchQueryTerms(q)
	if len(terms) == 0 {
		return nil
	}
	out := make([]string, 0, len(terms))
	for _, lr := range terms {
		var b strings.Builder
		for _, r := range lr {
			b.WriteRune(unicode.ToLower(asciiFold(r)))
		}
		if s := b.String(); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func substringRankExpr(termCount int) string {
	parts := make([]string, 0, termCount+2)
	for i := 0; i < termCount; i++ {
		parts = append(parts, `(CASE WHEN instr(lower(d.title), ?) > 0 THEN 2.0 ELSE 0.0 END + CASE WHEN instr(lower(d.meta), ?) > 0 THEN 1.0 ELSE 0.0 END)`)
	}
	parts = append(parts,
		strconv.FormatFloat(searchRecencyWeight, 'f', 2, 64)+
			` * (1.0 - MIN(1.0, MAX(0.0, (? - d.ts) / `+strconv.FormatInt(searchRecencyWindowMS, 10)+`.0)))`,
		`d.boost`,
	)
	return `(` + strings.Join(parts, ` + `) + `)`
}

type searchQueryPlan struct {
	fromWhere string
	args      []any
	rankExpr  string
	orderSQL  string
	orderArgs []any
	loose     bool
}

const browseEntriesThreadSQL = `SELECT data, at, n FROM entries
	WHERE thread = ?
	  AND (at, n) < (?, ?)
	  AND json_valid(data)
	  AND data->>'role' IN ('user', 'collie')
	  AND COALESCE(json_extract(data, '$.removed'), 0) = 0
	ORDER BY at DESC, n DESC
	LIMIT ?`

type browseCursorBound struct {
	hasCursor bool
	atSec     int64
	atNsec    int64
	n         int64
}

func encodeBrowseCursor(atSec, atNsec, n int64) string {
	if n <= 0 {
		return ""
	}
	raw := "tn:" + strconv.FormatInt(atSec, 10) + ":" + strconv.FormatInt(atNsec, 10) + ":" + strconv.FormatInt(n, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeBrowseCursor(raw string) browseCursorBound {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return browseCursorBound{atSec: math.MaxInt64, atNsec: math.MaxInt64, n: math.MaxInt64}
	}
	if b, err := base64.RawURLEncoding.DecodeString(raw); err == nil {
		s := string(b)
		if rest, ok := strings.CutPrefix(s, "tn:"); ok {
			parts := strings.Split(rest, ":")
			if len(parts) == 3 {
				atSec, err1 := strconv.ParseInt(parts[0], 10, 64)
				atNsec, err2 := strconv.ParseInt(parts[1], 10, 64)
				n, err3 := strconv.ParseInt(parts[2], 10, 64)
				if err1 == nil && err2 == nil && err3 == nil && n > 0 {
					return browseCursorBound{hasCursor: true, atSec: atSec, atNsec: atNsec, n: n}
				}
			}
		}
	}
	return browseCursorBound{atSec: math.MaxInt64, atNsec: math.MaxInt64, n: math.MaxInt64}
}

func entryTimeNanos(e *Entry) int64 {
	if e == nil || e.At.IsZero() {
		return 0
	}
	return int64(e.At.Nanosecond())
}

type browseEntryItem struct {
	entry  *Entry
	atSec  int64
	atNsec int64
	n      int64
}

func browseThreadMatch(entryThread, wantThread string) bool {
	if wantThread == mainThread {
		return entryThread == mainThread || entryThread == ""
	}
	return entryThread == wantThread
}

type searchOptions struct {
	Project            string
	StrictProjectScope bool
}

// BrowseChat returns recent indexable messages in one conversation thread,
// ordered strictly by (at DESC, n DESC, id DESC) via reverse index seeks on
// partial index entries_search_thread_at_n(thread, at, n) merged with in-memory
// entries (skipping timeline events and removed rows without full-table scan,
// temp B-tree, or COUNT(*)).
func (sp *Super) BrowseChat(thread string, limit int, cursor string) (SearchResult, error) {
	return sp.BrowseChatWithOptions(thread, limit, cursor, searchOptions{})
}

func (sp *Super) BrowseChatWithOptions(thread string, limit int, cursor string, opts searchOptions) (SearchResult, error) {
	rawThread := strings.TrimSpace(thread)
	if rawThread == "" {
		rawThread = mainThread
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	} else if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	strictProject := ""
	if opts.StrictProjectScope {
		strictProject = normalizeProjectName(opts.Project)
		if strictProject == "" {
			return SearchResult{Results: []SearchHit{}, Scope: searchScopeChat}, errInvalidStrictProject
		}
	}
	out := SearchResult{Results: []SearchHit{}, Scope: searchScopeChat, Project: strictProject, StrictProjectScope: strictProject != ""}
	if sp == nil || sp.db == nil {
		return out, nil
	}
	var projResolver searchProjectResolver
	if strictProject != "" {
		sp.mu.Lock()
		projResolver = sp.snapshotSearchProjectResolverLocked()
		sp.mu.Unlock()
	}
	entryMatchesProject := func(e *Entry) bool {
		if strictProject == "" {
			return true
		}
		return strings.EqualFold(projResolver.forEntry(e), strictProject)
	}
	bound := decodeBrowseCursor(cursor)
	memByID := sp.searchMemEntries()
	memItems := make([]browseEntryItem, 0, len(memByID))
	for _, e := range memByID {
		if e == nil || e.ID == "" || !browseThreadMatch(e.Thread, rawThread) {
			continue
		}
		n := idNum(e.ID)
		if n <= 0 {
			continue
		}
		atSec := e.At.Unix()
		if bound.hasCursor && atSec > bound.atSec {
			continue
		}
		memItems = append(memItems, browseEntryItem{entry: e, atSec: atSec, atNsec: entryTimeNanos(e), n: n})
	}
	slices.SortFunc(memItems, func(a, b browseEntryItem) int {
		if order := cmp.Compare(b.atSec, a.atSec); order != 0 {
			return order
		}
		if order := cmp.Compare(b.atNsec, a.atNsec); order != 0 {
			return order
		}
		if order := cmp.Compare(b.n, a.n); order != 0 {
			return order
		}
		return cmp.Compare(b.entry.ID, a.entry.ID)
	})
	memIdx := 0

	type dbArm struct {
		thread   string
		beforeAt int64
		beforeN  int64
		buf      []browseEntryItem
		idx      int
		done     bool
	}
	armThreads := []string{rawThread}
	if rawThread == mainThread {
		armThreads = append(armThreads, "")
	}
	arms := make([]dbArm, len(armThreads))
	for i, th := range armThreads {
		arms[i] = dbArm{thread: th, beforeAt: bound.atSec, beforeN: math.MaxInt64}
	}
	batchSize := max(limit*2, 16)
	refill := func(arm *dbArm) error {
		if arm.done || arm.idx < len(arm.buf) {
			return nil
		}
		rows, err := sp.db.Query(browseEntriesThreadSQL, arm.thread, arm.beforeAt, arm.beforeN, batchSize)
		if err != nil {
			return err
		}
		defer rows.Close()
		arm.buf = arm.buf[:0]
		arm.idx = 0
		var lastAt, lastN int64
		count := 0
		for rows.Next() {
			var raw string
			var dbAt, n int64
			if err := rows.Scan(&raw, &dbAt, &n); err != nil {
				return err
			}
			count++
			lastAt, lastN = dbAt, n
			var e Entry
			if json.Unmarshal([]byte(raw), &e) == nil && e.ID != "" {
				arm.buf = append(arm.buf, browseEntryItem{entry: &e, atSec: dbAt, atNsec: entryTimeNanos(&e), n: n})
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if count < batchSize {
			arm.done = true
		} else {
			arm.beforeAt = lastAt
			arm.beforeN = lastN
		}
		return nil
	}

	seen := make(map[string]bool, limit+1)
	collected := make([]browseEntryItem, 0, limit+1)
	target := limit + 1
	for len(collected) < target {
		hasNext := false
		var curAtSec int64
		if memIdx < len(memItems) {
			hasNext = true
			curAtSec = memItems[memIdx].atSec
		}
		for i := range arms {
			if err := refill(&arms[i]); err != nil {
				return out, fmt.Errorf("browse entries: %w", err)
			}
			if arms[i].idx >= len(arms[i].buf) {
				continue
			}
			candAt := arms[i].buf[arms[i].idx].atSec
			if !hasNext || candAt > curAtSec {
				hasNext = true
				curAtSec = candAt
			}
		}
		if !hasNext {
			break
		}

		// Drain all entries sharing curAtSec so sub-second timestamps within one
		// second sort strictly by (atNsec DESC, n DESC, id DESC) across page edges.
		var bucket []browseEntryItem
		for memIdx < len(memItems) && memItems[memIdx].atSec == curAtSec {
			item := memItems[memIdx]
			memIdx++
			if seen[item.entry.ID] {
				continue
			}
			seen[item.entry.ID] = true
			if !searchEntryIndexable(item.entry) || !browseThreadMatch(item.entry.Thread, rawThread) || !entryMatchesProject(item.entry) {
				continue
			}
			bucket = append(bucket, item)
		}
		for i := range arms {
			for {
				if err := refill(&arms[i]); err != nil {
					return out, fmt.Errorf("browse entries: %w", err)
				}
				if arms[i].idx >= len(arms[i].buf) || arms[i].buf[arms[i].idx].atSec != curAtSec {
					break
				}
				item := arms[i].buf[arms[i].idx]
				arms[i].idx++
				if seen[item.entry.ID] {
					continue
				}
				seen[item.entry.ID] = true
				e := item.entry
				if mem := memByID[e.ID]; mem != nil {
					e = mem
					item.entry = e
					item.atNsec = entryTimeNanos(e)
				}
				if !searchEntryIndexable(e) || !browseThreadMatch(e.Thread, rawThread) || !entryMatchesProject(e) {
					continue
				}
				bucket = append(bucket, item)
			}
		}
		if len(bucket) == 0 {
			continue
		}
		slices.SortFunc(bucket, func(a, b browseEntryItem) int {
			if order := cmp.Compare(b.atNsec, a.atNsec); order != 0 {
				return order
			}
			if order := cmp.Compare(b.n, a.n); order != 0 {
				return order
			}
			return cmp.Compare(b.entry.ID, a.entry.ID)
		})
		for _, item := range bucket {
			if bound.hasCursor && curAtSec == bound.atSec {
				if item.atNsec > bound.atNsec || (item.atNsec == bound.atNsec && item.n >= bound.n) {
					continue
				}
			}
			collected = append(collected, item)
			if len(collected) >= target {
				break
			}
		}
	}

	hasMore := false
	if len(collected) > limit {
		hasMore = true
		collected = collected[:limit]
	}
	hits := make([]SearchHit, 0, len(collected))
	for _, item := range collected {
		e := item.entry
		hits = append(hits, SearchHit{
			ID:      e.ID,
			Role:    e.Role,
			At:      e.At,
			Snippet: entrySearchSnippet(e, nil),
			Topic:   strings.TrimSpace(e.Topic),
			Kind:    searchKindEntry,
			Title:   strings.TrimSpace(e.Topic),
			Thread:  e.Thread,
		})
	}
	out.Results = hits
	out.Total = len(hits)
	out.HasMore = hasMore
	if hasMore && len(collected) > 0 {
		last := collected[len(collected)-1]
		out.NextCursor = encodeBrowseCursor(last.atSec, last.atNsec, last.n)
	}
	return out, nil
}

// SearchScoped runs one FTS5 query over search_docs. scope=chat (or empty)
// queries one conversation thread newest-first; scope=all/worker/topic/memory/file
// rank by BM25 + recency + boost. An explicit non-empty thread under scope=all
// restricts entry hits to that thread. DB/FTS query failures are returned to
// the caller instead of being swallowed as an empty result.
func (sp *Super) SearchScoped(thread, query string, limit int, scope, cursor string) (SearchResult, error) {
	return sp.SearchScopedWithOptions(thread, query, limit, scope, cursor, searchOptions{})
}

func (sp *Super) SearchScopedWithOptions(thread, query string, limit int, scope, cursor string, opts searchOptions) (SearchResult, error) {
	scope = normalizeSearchScope(scope)
	rawThread := strings.TrimSpace(thread)
	if scope == searchScopeChat && rawThread == "" {
		rawThread = mainThread
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	} else if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	q := strings.TrimSpace(query)
	strictProject := ""
	if opts.StrictProjectScope && scope != searchScopeSession {
		strictProject = normalizeProjectName(opts.Project)
		if strictProject == "" {
			return SearchResult{Query: q, Results: []SearchHit{}, Scope: scope}, errInvalidStrictProject
		}
	}
	out := SearchResult{
		Query:              q,
		Results:            []SearchHit{},
		Scope:              scope,
		Project:            strictProject,
		StrictProjectScope: strictProject != "",
	}
	if q == "" || sp == nil || sp.db == nil {
		return out, nil
	}
	match, groups := buildFTSQuery(q)
	subTerms := substringSearchTerms(q)
	if match == "" && len(subTerms) == 0 {
		return out, nil
	}
	terms := searchQueryTerms(q)
	sp.waitForSearchBackfillMax(100 * time.Millisecond)

	if scope == searchScopeAll || scope == searchScopeMemory {
		sp.syncMemorySearchDocs()
	}
	sp.syncPendingSearchDocs()

	var where []string
	var filterArgs []any
	switch scope {
	case searchScopeChat:
		where = append(where, "d.kind = 'entry'")
		where = append(where, "json_extract(d.route_json,'$.role') IN ('user','collie')")
		if rawThread == mainThread {
			where = append(where, "(COALESCE(json_extract(d.route_json,'$.thread'),'') = ? OR COALESCE(json_extract(d.route_json,'$.thread'),'') = '')")
			filterArgs = append(filterArgs, mainThread)
		} else {
			where = append(where, "COALESCE(json_extract(d.route_json,'$.thread'),'') = ?")
			filterArgs = append(filterArgs, rawThread)
		}
	case searchScopeAll:
		where = append(where, "d.kind IN ('entry','worker','topic','memory','dream','file')")
		where = append(where, "(d.kind != 'entry' OR json_extract(d.route_json,'$.role') IN ('user','collie'))")
		if rawThread != "" {
			if rawThread == mainThread {
				where = append(where, "(d.kind != 'entry' OR COALESCE(json_extract(d.route_json,'$.thread'),'') = ? OR COALESCE(json_extract(d.route_json,'$.thread'),'') = '')")
				filterArgs = append(filterArgs, mainThread)
			} else {
				where = append(where, "(d.kind != 'entry' OR COALESCE(json_extract(d.route_json,'$.thread'),'') = ?)")
				filterArgs = append(filterArgs, rawThread)
			}
		}
	case searchScopeWorker:
		where = append(where, "d.kind = 'worker'")
	case searchScopeTopic:
		where = append(where, "d.kind = 'topic'")
	case searchScopeMemory:
		where = append(where, "d.kind IN ('memory','dream')")
	case searchScopeFile:
		where = append(where, "d.kind = 'file'")
	case searchScopeSession:
		where = append(where, "d.kind = 'session_turn'")
	}
	if strictProject != "" {
		where = append(where, "LOWER(d.project) = LOWER(?)")
		filterArgs = append(filterArgs, strictProject)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " AND " + strings.Join(where, " AND ")
	}

	nowMS := time.Now().UnixMilli()
	chatOrderSQL := "d.ts DESC, CAST(COALESCE(json_extract(d.route_json,'$.ns'), 0) AS INTEGER) DESC, CAST(COALESCE(json_extract(d.route_json,'$.n'), 0) AS INTEGER) DESC, d.doc_id DESC"
	makeFTSPlan := func(m string, loose bool) searchQueryPlan {
		p := searchQueryPlan{
			fromWhere: `FROM search_fts JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid WHERE search_fts MATCH ?` + whereSQL,
			args:      append([]any{m}, filterArgs...),
			rankExpr:  `(-bm25(search_fts,0.0,0.0,3.0,2.0,1.0))`,
			orderSQL:  chatOrderSQL,
			loose:     loose,
		}
		if scope != searchScopeChat {
			p.orderSQL = searchRankExpr() + " DESC, d.ts DESC, d.id DESC"
			p.orderArgs = []any{nowMS}
		}
		return p
	}
	makeSubstringPlan := func() searchQueryPlan {
		conds := make([]string, len(subTerms))
		args := make([]any, 0, len(filterArgs)+len(subTerms))
		args = append(args, filterArgs...)
		for i, t := range subTerms {
			conds[i] = `instr(lower(d.title || char(10) || d.meta || char(10) || d.body), ?) > 0`
			args = append(args, t)
		}
		p := searchQueryPlan{
			fromWhere: `FROM search_docs d WHERE 1=1` + whereSQL + ` AND ` + strings.Join(conds, ` AND `),
			args:      args,
			rankExpr:  `1.0`,
			orderSQL:  chatOrderSQL,
		}
		if scope != searchScopeChat {
			orderArgs := make([]any, 0, len(subTerms)*2+1)
			for _, t := range subTerms {
				orderArgs = append(orderArgs, t, t)
			}
			orderArgs = append(orderArgs, nowMS)
			p.orderSQL = substringRankExpr(len(subTerms)) + " DESC, d.ts DESC, d.id DESC"
			p.orderArgs = orderArgs
		}
		return p
	}

	var plan searchQueryPlan
	count := 0
	tryPlan := func(p searchQueryPlan) (bool, error) {
		n, err := sp.searchCount(`SELECT COUNT(*) `+p.fromWhere, p.args)
		if err != nil {
			return false, fmt.Errorf("search count: %w", err)
		}
		if n > 0 {
			plan, count = p, n
			return true, nil
		}
		return false, nil
	}

	// Tier 1: strict FTS5 match.
	if match != "" {
		if _, err := tryPlan(makeFTSPlan(match, false)); err != nil {
			return out, err
		}
	}
	// Tier 2: FTS5 prefix fallback for partial Latin/camel queries (e.g. "coll", "getUs").
	if count == 0 && len(groups) > 0 {
		if pm := ftsPrefixQuery(groups); pm != "" && pm != match {
			if _, err := tryPlan(makeFTSPlan(pm, false)); err != nil {
				return out, err
			}
		}
	}
	// Tier 3: non-loose CJK bigram AND fallback.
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
				return out, err
			}
			if ok {
				break
			}
		}
	}
	// Tier 4: case-insensitive substring AND fallback (e.g. infix "ollie").
	if count == 0 && len(subTerms) > 0 {
		if _, err := tryPlan(makeSubstringPlan()); err != nil {
			return out, err
		}
	}
	// Tier 5: loose CJK bigram OR fallback.
	if count == 0 {
		for _, fb := range looseFallbacks {
			ok, err := tryPlan(makeFTSPlan(fb.query, true))
			if err != nil {
				return out, err
			}
			if ok {
				break
			}
		}
	}
	if count == 0 {
		return out, nil
	}

	memByID := map[string]*Entry{}
	var suppressed map[string]bool
	if scope == searchScopeChat || scope == searchScopeAll {
		memByID = sp.searchMemEntries()
		sup, err := sp.suppressedQuoteEntryDocs(plan, terms, memByID)
		if err != nil {
			return out, fmt.Errorf("search quote suppression: %w", err)
		}
		suppressed = sup
	}
	effectiveTotal := count - len(suppressed)
	if effectiveTotal <= 0 {
		return out, nil
	}

	target := limit + 1
	fetchSize := limit + 1
	if fetchSize < 8 {
		fetchSize = 8
	}
	const maxSearchFetchBatch = 256

	if scope == searchScopeChat {
		boundTS, boundNS, boundN, boundDocID, hasKeyset := decodeChatSearchCursor(cursor)
		if strings.TrimSpace(cursor) == "" || hasKeyset {
			type chatRowKey struct {
				ts    int64
				ns    int64
				n     int64
				docID string
			}
			rowKey := func(r searchRawRow) chatRowKey {
				var route struct {
					NS int64 `json:"ns"`
					N  int64 `json:"n"`
				}
				_ = json.Unmarshal([]byte(r.routeJSON), &route)
				return chatRowKey{ts: r.ts, ns: route.NS, n: route.N, docID: r.docID}
			}
			baseSelect := `SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,` + plan.rankExpr + ` AS rank ` + plan.fromWhere
			keysetPredicate := ` AND (d.ts, CAST(COALESCE(json_extract(d.route_json,'$.ns'), 0) AS INTEGER), CAST(COALESCE(json_extract(d.route_json,'$.n'), 0) AS INTEGER), d.doc_id) < (?, ?, ?, ?)`
			var hits []SearchHit
			var hitKeys []chatRowKey
			hasBound := hasKeyset
			curTS, curNS, curN, curDocID := boundTS, boundNS, boundN, boundDocID
			for len(hits) < target {
				var qSQL string
				var args []any
				if hasBound {
					qSQL = baseSelect + keysetPredicate + ` ORDER BY ` + plan.orderSQL + ` LIMIT ?`
					args = make([]any, 0, len(plan.args)+5)
					args = append(args, plan.args...)
					args = append(args, curTS, curNS, curN, curDocID, fetchSize)
				} else {
					qSQL = baseSelect + ` ORDER BY ` + plan.orderSQL + ` LIMIT ?`
					args = make([]any, 0, len(plan.args)+1)
					args = append(args, plan.args...)
					args = append(args, fetchSize)
				}
				rows, err := sp.searchRows(qSQL, args)
				if err != nil {
					return out, fmt.Errorf("search rows: %w", err)
				}
				if len(rows) == 0 {
					break
				}
				batch, srcRows := sp.hydrateSearchRows(rows, terms, memByID, suppressed)
				for i, h := range batch {
					hits = append(hits, h)
					hitKeys = append(hitKeys, rowKey(rows[srcRows[i]]))
					if len(hits) >= target {
						break
					}
				}
				lastRaw := rowKey(rows[len(rows)-1])
				hasBound = true
				curTS, curNS, curN, curDocID = lastRaw.ts, lastRaw.ns, lastRaw.n, lastRaw.docID
				if len(rows) < fetchSize {
					break
				}
				if len(batch) == 0 && fetchSize < maxSearchFetchBatch {
					fetchSize = min(fetchSize*2, maxSearchFetchBatch)
				}
			}
			hasMore := false
			if len(hits) > limit {
				hasMore = true
				hits = hits[:limit]
				hitKeys = hitKeys[:limit]
			}
			total := effectiveTotal
			if !hasKeyset && !hasMore {
				total = len(hits)
			}
			out.Results = hits
			out.Total = total
			out.HasMore = hasMore
			if hasMore && len(hitKeys) > 0 {
				last := hitKeys[len(hitKeys)-1]
				out.NextCursor = encodeChatSearchCursor(last.ts, last.ns, last.n, last.docID)
			}
			return out, nil
		}
	}

	offset := decodeSearchCursor(cursor)
	baseArgs := append(append([]any{}, plan.args...), plan.orderArgs...)
	pageSQL := `SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,` +
		plan.rankExpr + ` AS rank ` + plan.fromWhere + ` ORDER BY ` + plan.orderSQL + ` LIMIT ? OFFSET ?`

	var hits []SearchHit
	var hitOffsets []int
	cur := offset
	for len(hits) < target && cur < count {
		args := append(append([]any{}, baseArgs...), fetchSize, cur)
		rows, err := sp.searchRows(pageSQL, args)
		if err != nil {
			return out, fmt.Errorf("search rows: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		batch, srcRows := sp.hydrateSearchRows(rows, terms, memByID, suppressed)
		for i, h := range batch {
			hits = append(hits, h)
			hitOffsets = append(hitOffsets, cur+srcRows[i])
			if len(hits) >= target {
				break
			}
		}
		cur += len(rows)
		if len(rows) < fetchSize {
			break
		}
		if len(batch) == 0 && fetchSize < maxSearchFetchBatch {
			fetchSize *= 2
			if fetchSize > maxSearchFetchBatch {
				fetchSize = maxSearchFetchBatch
			}
		}
	}

	hasMore := false
	nextOffset := cur
	if len(hits) > limit {
		hasMore = true
		nextOffset = hitOffsets[limit-1] + 1
		hits = hits[:limit]
	}
	total := effectiveTotal
	if offset == 0 && !hasMore {
		total = len(hits)
	}
	out.Results = hits
	out.Total = total
	out.HasMore = hasMore
	if hasMore {
		out.NextCursor = encodeSearchCursor(nextOffset)
	}
	return out, nil
}

func (sp *Super) searchDocMatches(plan searchQueryPlan, docID string) (bool, error) {
	var one int
	qSQL := `SELECT 1 ` + plan.fromWhere + ` AND d.doc_id = ? LIMIT 1`
	args := make([]any, 0, len(plan.args)+1)
	args = append(args, plan.args...)
	args = append(args, docID)
	err := sp.db.QueryRow(qSQL, args...).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// suppressedQuoteEntryDocs identifies matched entry docs that only matched via
// quoted text (Re.Text) while their quoted parent entry also matches the same
// query and filter. Computing this globally before pagination keeps hit sets,
// totals, and cursors consistent across all page sizes.
func (sp *Super) suppressedQuoteEntryDocs(plan searchQueryPlan, terms [][]rune, mem map[string]*Entry) (map[string]bool, error) {
	candidates := map[string]bool{}
	qSQL := `SELECT d.doc_id ` + plan.fromWhere + `
		AND d.kind = 'entry'
		AND EXISTS (
			SELECT 1 FROM entries en
			WHERE en.id = substr(d.doc_id, 7)
				AND CASE WHEN json_valid(en.data) THEN en.data->>'$.re.entry' IS NOT NULL ELSE 0 END
		)`
	rows, err := sp.db.Query(qSQL, plan.args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var docID string
		if err := rows.Scan(&docID); err != nil {
			rows.Close()
			return nil, err
		}
		if strings.HasPrefix(docID, "entry:") {
			candidates[docID] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for id, e := range mem {
		if e == nil || e.Re == nil || e.Re.Entry == "" {
			continue
		}
		docID := "entry:" + id
		if candidates[docID] {
			continue
		}
		matched, err := sp.searchDocMatches(plan, docID)
		if err != nil {
			return nil, err
		}
		if matched {
			candidates[docID] = true
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	type quoteCheck struct {
		docID    string
		parentID string
	}
	var checks []quoteCheck
	parentIDs := map[string]bool{}
	for docID := range candidates {
		id := strings.TrimPrefix(docID, "entry:")
		e := sp.searchLoadEntry(id, mem)
		if !searchEntryIndexable(e) || e.Re == nil || e.Re.Entry == "" || entrySelfMatches(e, terms) {
			continue
		}
		parentID := e.Re.Entry
		checks = append(checks, quoteCheck{docID: docID, parentID: parentID})
		parentIDs[parentID] = true
	}
	if len(checks) == 0 {
		return nil, nil
	}
	// Pre-filter parents that self-match in memory/DB, then batch-verify FTS
	// matches in chunks of 400 to avoid O(N) individual FTS queries on common terms.
	var toQuery []string
	for parentID := range parentIDs {
		parent := sp.searchLoadEntry(parentID, mem)
		if searchEntryIndexable(parent) && entrySelfMatches(parent, terms) {
			toQuery = append(toQuery, "entry:"+parentID)
		}
	}
	parentMatched := map[string]bool{}
	const batchSize = 400
	for start := 0; start < len(toQuery); start += batchSize {
		end := min(len(toQuery), start+batchSize)
		chunk := toQuery[start:end]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		qParent := `SELECT d.doc_id ` + plan.fromWhere + ` AND d.doc_id IN (` + marks + `)`
		args := make([]any, 0, len(plan.args)+len(chunk))
		args = append(args, plan.args...)
		for _, docID := range chunk {
			args = append(args, docID)
		}
		pRows, err := sp.db.Query(qParent, args...)
		if err != nil {
			return nil, err
		}
		for pRows.Next() {
			var docID string
			if err := pRows.Scan(&docID); err != nil {
				pRows.Close()
				return nil, err
			}
			parentMatched[strings.TrimPrefix(docID, "entry:")] = true
		}
		if err := pRows.Err(); err != nil {
			pRows.Close()
			return nil, err
		}
		pRows.Close()
	}
	var suppressed map[string]bool
	for _, c := range checks {
		if parentMatched[c.parentID] {
			ensureMap(&suppressed)
			suppressed[c.docID] = true
		}
	}
	return suppressed, nil
}

func searchCountDB(ctx context.Context, db *sql.DB, query string, args []any) (int, error) {
	var n int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func searchExistsDB(ctx context.Context, db *sql.DB, query string, args []any) (bool, error) {
	var one int
	err := db.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func searchRowsDB(ctx context.Context, db *sql.DB, query string, args []any) ([]searchRawRow, error) {
	var out []searchRawRow
	err := scanSearchRowsDB(ctx, db, query, args, func(r searchRawRow) (bool, error) {
		out = append(out, r)
		return true, nil
	})
	return out, err
}

func scanSearchRowsDB(ctx context.Context, db *sql.DB, query string, args []any, fn func(searchRawRow) (bool, error)) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var r searchRawRow
		if err := rows.Scan(&r.docID, &r.kind, &r.title, &r.body, &r.meta, &r.routeJSON, &r.ts, &r.boost, &r.rank); err != nil {
			return err
		}
		more, err := fn(r)
		if err != nil {
			return err
		}
		if !more {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return rows.Err()
}

func (sp *Super) searchCount(query string, args []any) (int, error) {
	return searchCountDB(context.Background(), sp.db, query, args)
}

func (sp *Super) searchRows(query string, args []any) ([]searchRawRow, error) {
	return searchRowsDB(context.Background(), sp.db, query, args)
}

func (sp *Super) scanSearchRowsContext(ctx context.Context, query string, args []any, fn func(searchRawRow) (bool, error)) error {
	return scanSearchRowsDB(ctx, sp.db, query, args, fn)
}

func (sp *Super) searchMemEntries() map[string]*Entry {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return map[string]*Entry{}
	}
	out := make(map[string]*Entry, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e == nil || e.ID == "" {
			continue
		}
		cp := *e
		out[e.ID] = &cp
	}
	return out
}

func (sp *Super) searchLoadEntry(id string, mem map[string]*Entry) *Entry {
	if e := mem[id]; e != nil {
		return e
	}
	return loadEntryByID(sp.db, id)
}

func entrySearchSnippet(e *Entry, terms [][]rune) string {
	clean := cleanSearchText(e, false)
	if len(terms) == 0 {
		return clipSearchRunes(oneLine(clean), searchSnippetRunes)
	}
	if snip, ok := matchTermsSnippet(clean, terms); ok {
		return snip
	}
	full := cleanSearchText(e, true)
	if full != clean {
		if snip, ok := matchTermsSnippet(full, terms); ok {
			return snip
		}
	}
	if snip, ok := matchTermsSnippet(oneLine(e.Text), terms); ok {
		return snip
	}
	return clipSearchRunes(oneLine(clean), searchSnippetRunes)
}

func entrySelfMatches(e *Entry, terms [][]rune) bool {
	candidates := []string{cleanSearchText(e, false), cleanSearchText(e, true), oneLine(e.Text), e.Topic}
	for _, f := range e.Files {
		if f.Path != "" {
			candidates = append(candidates, f.Path)
		}
		if f.Name != "" {
			candidates = append(candidates, f.Name)
		}
	}
	for _, s := range candidates {
		if s == "" {
			continue
		}
		if _, ok := matchTermsSnippet(s, terms); ok {
			return true
		}
		if termsBigramMatch(s, terms) {
			return true
		}
	}
	return false
}

func cjkRuns(rs []rune) [][]rune {
	var out [][]rune
	for i := 0; i < len(rs); {
		if !isCJKRune(rs[i]) {
			i++
			continue
		}
		j := i
		for j < len(rs) && isCJKRune(rs[j]) {
			j++
		}
		out = append(out, rs[i:j])
		i = j
	}
	return out
}

func termsBigramMatch(text string, terms [][]rune) bool {
	low := toLowerRunes(text)
	sawCJK := false
	for _, term := range terms {
		runs := cjkRuns(term)
		if len(runs) == 0 {
			continue
		}
		sawCJK = true
		matched := false
		for _, run := range runs {
			if len(run) == 1 {
				if runesIndexFold(low, run) >= 0 {
					matched = true
					break
				}
				continue
			}
			for i := 0; i+1 < len(run); i++ {
				if runesIndexFold(low, run[i:i+2]) >= 0 {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return false
		}
	}
	return sawCJK
}

func bodySearchSnippet(body string, terms [][]rune) string {
	clean := oneLine(body)
	if len(terms) == 0 {
		return clipSearchRunes(clean, searchSnippetRunes)
	}
	if snip, ok := matchTermsSnippet(clean, terms); ok {
		return snip
	}
	return clipSearchRunes(clean, searchSnippetRunes)
}

func (sp *Super) hydrateSearchRows(rows []searchRawRow, terms [][]rune, mem map[string]*Entry, suppressed map[string]bool) ([]SearchHit, []int) {
	out := make([]SearchHit, 0, len(rows))
	srcRows := make([]int, 0, len(rows))
	for rowIdx, r := range rows {
		if suppressed[r.docID] {
			continue
		}
		var route map[string]any
		_ = json.Unmarshal([]byte(r.routeJSON), &route)
		at := time.UnixMilli(r.ts)
		switch r.kind {
		case searchKindEntry:
			id := strings.TrimPrefix(r.docID, "entry:")
			e := sp.searchLoadEntry(id, mem)
			if !searchEntryIndexable(e) {
				continue
			}
			hit := SearchHit{
				ID:      e.ID,
				Role:    e.Role,
				At:      e.At,
				Snippet: entrySearchSnippet(e, terms),
				Topic:   strings.TrimSpace(e.Topic),
				Kind:    searchKindEntry,
				Title:   strings.TrimSpace(e.Topic),
				Thread:  e.Thread,
				Score:   r.rank + r.boost,
			}
			if r.routeJSON != "" && json.Valid([]byte(r.routeJSON)) {
				hit.Route = json.RawMessage(r.routeJSON)
			}
			out = append(out, hit)
			srcRows = append(srcRows, rowIdx)
		case searchKindWorker, searchKindTopic, searchKindMemory, searchKindDream, searchKindFile, searchKindSessionTurn:
			hit := SearchHit{
				ID:      r.docID,
				At:      at,
				Snippet: bodySearchSnippet(r.body, terms),
				Kind:    r.kind,
				Title:   r.title,
				Score:   r.rank + r.boost,
			}
			if route != nil {
				if v, ok := route["role"].(string); ok && r.kind == searchKindSessionTurn {
					hit.Role = v
				}
				if v, ok := route["title"].(string); ok && v != "" && r.kind == searchKindSessionTurn {
					hit.Title = v
				}
				if v, ok := route["worker"].(string); ok && v != "" {
					hit.ID = v
				}
				if v, ok := route["thread"].(string); ok {
					hit.Thread = v
				}
				if r.kind == searchKindTopic {
					if v, ok := route["topic"].(string); ok && v != "" {
						hit.ID = v
					} else if v, ok := route["thread"].(string); ok && v != "" {
						hit.ID = v
					}
				}
				if v, ok := route["path"].(string); ok && (r.kind == searchKindMemory || r.kind == searchKindDream || r.kind == searchKindFile) {
					hit.ID = v
					if r.kind == searchKindFile {
						hit.Snippet = bodySearchSnippet(v, terms)
					}
				}
			}
			if r.routeJSON != "" && json.Valid([]byte(r.routeJSON)) {
				hit.Route = json.RawMessage(r.routeJSON)
			}
			out = append(out, hit)
			srcRows = append(srcRows, rowIdx)
		}
	}
	return out, srcRows
}

// ---------------------------------------------------------------- access isolation

// authorizeSuperSearch enforces caller isolation on GET /api/super/search:
// browsers and local hub sessions are allowed; paired nodes must identify a
// live Router or trusted main-chat worker pane; external, restricted, ended,
// or unrecognized panes are rejected with 403.
func (s *Server) authorizeSuperSearch(w http.ResponseWriter, r *http.Request) bool {
	curSup := s.currentSuper()
	if bc, isBound, valid := s.boundCaller(r); isBound {
		if !valid {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return false
		}
		sp := curSup
		if sp == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前会话无权检索历史与记忆"})
			return false
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if bc.Kind == "router" {
			if sp.routerSearchBlockedLocked() {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前外部会话回合无权检索私人历史与记忆"})
				return false
			}
			return true
		}
		if bc.Kind == "worker" {
			wk := sp.st.Workers[bc.WorkerName]
			if wk == nil || wk.Ended || wk.InstanceID != bc.InstanceID || workerGeneration(wk) != bc.Generation || sp.workerSearchBlockedLocked(wk) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "受限或外部会话无权检索历史与记忆"})
				return false
			}
			return true
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前会话无权检索历史与记忆"})
		return false
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	if pane == "" {
		pane = strings.TrimSpace(getDualHeader(r.Header, watchPaneHeader))
	}
	master, device := s.identity(r)
	if pane == "" {
		if master || (device != nil && device.Kind == "browser") {
			return true
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "需要受信任的会话上下文才能检索历史与记忆"})
		return false
	}
	who, external, isWorker := s.classifyPaneCaller(r, pane, false)
	if who == "" || external {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前会话无权检索历史与记忆"})
		return false
	}
	sp := curSup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if isWorker {
		if sp.workerSearchBlockedLocked(sp.st.Workers[who]) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "受限或外部会话无权检索历史与记忆"})
			return false
		}
		return true
	}
	if who == routerName && sp.routerSearchBlockedLocked() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前外部会话回合无权检索私人历史与记忆"})
		return false
	}
	return true
}

func isExternalOrDraftThread(thread string) bool {
	return strings.HasPrefix(thread, extThreadPrefix) || strings.HasPrefix(thread, draftThreadPrefix)
}

func isExternalOrDraftTrigger(t *Trigger) bool {
	if t == nil {
		return false
	}
	if isExternalOrDraftThread(t.Thread) || isExternalOrDraftThread(t.WatchOriginThread) {
		return true
	}
	return strings.HasPrefix(t.Source, extThreadPrefix) ||
		strings.HasPrefix(t.WatchOriginSource, extThreadPrefix) ||
		t.Source == inboxDraftSource || t.Source == inboxDraftResultSource ||
		t.LarkRequestTrigger != "" || t.LarkRequest != nil || t.DraftRequest != nil
}

func workerInherentlySearchExcluded(w *Worker) bool {
	if w == nil {
		return false
	}
	if w.SearchExcluded || w.Restricted || w.Conv != "" || w.LarkRequestTrigger != "" || w.DraftTrigger != "" {
		return true
	}
	return isExternalOrDraftThread(w.Thread)
}

func workerSearchSessionKeys(w *Worker) []string {
	if w == nil {
		return nil
	}
	var sessions []string
	if w.Session != "" {
		sessions = append(sessions, w.Session)
	}
	if w.StopSession != "" && w.StopSession != w.Session {
		sessions = append(sessions, w.StopSession)
	}
	if len(sessions) == 0 {
		return nil
	}
	kindsList := []string{"claude", "codex", "agy"}
	if kind := externalKinds[w.Kind]; kind != "" {
		kindsList = []string{kind}
	}
	keys := make([]string, 0, len(sessions)*len(kindsList))
	for _, sess := range sessions {
		for _, k := range kindsList {
			keys = append(keys, sessionKey(w.Machine, k, sess))
		}
	}
	return keys
}

func (sp *Super) publishExcludedSessionKeysLocked(keys []string) {
	if sp == nil || sp.st == nil || len(keys) == 0 {
		return
	}
	ensureMap(&sp.st.ExcludedSessions)
	for _, k := range keys {
		if k != "" {
			sp.st.ExcludedSessions[k] = true
		}
	}
}

func (sp *Super) recordExcludedSessionKeysLocked(keys []string) {
	if sp == nil || sp.st == nil || len(keys) == 0 {
		return
	}
	ensureMap(&sp.st.pendingExcludedSessions)
	for _, k := range keys {
		if k == "" {
			continue
		}
		sp.st.pendingExcludedSessions[k] = true
		if sp.db == nil {
			ensureMap(&sp.st.ExcludedSessions)
			sp.st.ExcludedSessions[k] = true
		}
	}
}

func (sp *Super) setWorkerSessionLocked(w *Worker, session string) {
	if w == nil {
		return
	}
	excluded := sp != nil && sp.workerContentSearchExcludedLocked(w)
	if excluded {
		if !w.SearchExcluded {
			w.SearchExcluded = true
		}
		sp.recordExcludedSessionKeysLocked(workerSearchSessionKeys(w))
	}
	w.setSession(session)
	if excluded {
		sp.recordExcludedSessionKeysLocked(workerSearchSessionKeys(w))
	}
}

func (sp *Super) markWorkerSearchExcludedLocked(w *Worker) bool {
	if w == nil {
		return false
	}
	changed := false
	if !w.SearchExcluded {
		w.SearchExcluded = true
		changed = true
	}
	if keys := workerSearchSessionKeys(w); len(keys) > 0 {
		sp.recordExcludedSessionKeysLocked(keys)
	}
	return changed
}

func (sp *Super) sessionSearchExcludedLocked(machine, kind, session string) bool {
	if sp == nil || sp.st == nil || session == "" || (len(sp.st.ExcludedSessions) == 0 && len(sp.st.pendingExcludedSessions) == 0) {
		return false
	}
	hasKey := func(k string) bool {
		return sp.st.ExcludedSessions[k] || sp.st.pendingExcludedSessions[k]
	}
	if k := externalKinds[kind]; k != "" {
		return hasKey(sessionKey(machine, k, session))
	}
	for _, k := range []string{"claude", "codex", "agy"} {
		if hasKey(sessionKey(machine, k, session)) {
			return true
		}
	}
	return false
}

func (sp *Super) sessionIDSearchExcludedLocked(sessionID string) bool {
	return sp.sessionSearchExcludedLocked("", "", sessionID)
}

// workerContentSearchExcludedLocked reports whether a worker's session content
// belongs to a restricted, external, or draft context that must be excluded
// from private session search results. Unlike workerSearchBlockedLocked (which
// also denies ended workers from calling search APIs), ordinary ended workers
// remain searchable.
func (sp *Super) workerContentSearchExcludedLocked(w *Worker) bool {
	if w == nil {
		return false
	}
	if workerInherentlySearchExcluded(w) {
		return true
	}
	if w.Session != "" && sp.sessionSearchExcludedLocked(w.Machine, w.Kind, w.Session) {
		return true
	}
	if w.StopSession != "" && w.StopSession != w.Session && sp.sessionSearchExcludedLocked(w.Machine, w.Kind, w.StopSession) {
		return true
	}
	return sp.workerOnExternalLocked(w, false)
}

func (sp *Super) workerSearchBlockedLocked(w *Worker) bool {
	if w == nil || w.Ended {
		return true
	}
	if sp.ownerFeishuRequestLocked(w) != nil {
		return false
	}
	return sp.workerContentSearchExcludedLocked(w)
}

func (sp *Super) routerSearchBlockedLocked() bool {
	if sp.routerOnExternalLocked(false) {
		return true
	}
	triggers := sp.routerScopeTriggersLocked()
	if len(triggers) == 0 {
		return false
	}
	for _, id := range triggers {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			return true
		}
		if t == nil {
			continue
		}
		if strings.HasPrefix(t.Thread, draftThreadPrefix) || isLarkSource(t.Source) || t.LarkRequestTrigger != "" {
			return true
		}
	}
	return false
}
