package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	transcriptSearchDefaultLimit = 40
	transcriptSearchMaxLimit     = 100
	transcriptContextDefaultWin  = 3
	transcriptContextMaxWin      = 20
	transcriptContextFullLimit   = 128 << 10 // 128 KiB: return full target text to preserve Markdown
	transcriptContextChunkBytes  = 12 << 10  // 12 KiB window for oversized messages
	transcriptNeighborTextCap    = 16 << 10
	transcriptNeighborToolCap    = 4 << 10
	transcriptSearchSlotCap      = 2
	transcriptSearchSnippetRunes = 160
	transcriptSearchLeadRunes    = 44
)

type transcriptSearchRequest struct {
	Browse        bool           `json:"browse,omitempty"`
	Generation    string         `json:"generation,omitempty"`
	Query         string         `json:"query,omitempty"`
	Roles         []string       `json:"roles,omitempty"` // user | assistant | tool
	CaseSensitive bool           `json:"case_sensitive,omitempty"`
	Before        *TranscriptLoc `json:"before,omitempty"`
	Limit         int            `json:"limit,omitempty"`
	Around        *TranscriptLoc `json:"around,omitempty"`
	ContextBefore *int           `json:"context_before,omitempty"`
	ContextAfter  *int           `json:"context_after,omitempty"`
	Start         *int           `json:"start,omitempty"`
}

type transcriptSearchHit struct {
	Loc      TranscriptLoc `json:"loc"`
	Role     string        `json:"role"` // user | assistant | tool
	ToolName string        `json:"tool_name,omitempty"`
	ToolErr  bool          `json:"tool_error,omitempty"`
	Turn     int           `json:"turn"`
	At       int64         `json:"at,omitempty"`
	Snippet  string        `json:"snippet"`
}

type transcriptSearchResponse struct {
	Query      string                `json:"query"`
	Generation string                `json:"generation,omitempty"`
	Hits       []transcriptSearchHit `json:"hits"`
	Total      int                   `json:"total"`
	HasMore    bool                  `json:"has_more"`
}

type transcriptContentChunk struct {
	Start     int  `json:"start"`
	End       int  `json:"end"`
	Length    int  `json:"length"`
	StartLine int  `json:"start_line,omitempty"`
	HasPrev   bool `json:"has_prev"`
	HasNext   bool `json:"has_next"`
	PrevStart int  `json:"prev_start"`
	NextStart int  `json:"next_start"`
}

type transcriptContextItem struct {
	Loc       TranscriptLoc           `json:"loc"`
	Role      string                  `json:"role"`
	Turn      int                     `json:"turn"`
	At        int64                   `json:"at,omitempty"`
	Target    bool                    `json:"target,omitempty"`
	Text      string                  `json:"text,omitempty"`
	ToolName  string                  `json:"tool_name,omitempty"`
	ToolInput string                  `json:"tool_input,omitempty"`
	ToolOut   string                  `json:"tool_output,omitempty"`
	ToolErr   bool                    `json:"tool_error,omitempty"`
	MatchLine int                     `json:"match_line,omitempty"`
	Chunk     *transcriptContentChunk `json:"chunk,omitempty"`
}

type transcriptContextResponse struct {
	Generation string                  `json:"generation,omitempty"`
	Around     TranscriptLoc           `json:"around"`
	Items      []transcriptContextItem `json:"items"`
	MoreBefore bool                    `json:"more_before"`
	MoreAfter  bool                    `json:"more_after"`
	BeforeLoc  *TranscriptLoc          `json:"before_loc,omitempty"`
	AfterLoc   *TranscriptLoc          `json:"after_loc,omitempty"`
}

func (s *Server) acquireTranscriptSearchSlot(ctx context.Context) (func(), bool) {
	s.transcriptSearchOnce.Do(func() {
		s.transcriptSearchSlots = make(chan struct{}, transcriptSearchSlotCap)
	})
	select {
	case s.transcriptSearchSlots <- struct{}{}:
		return func() { <-s.transcriptSearchSlots }, true
	default:
	}
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case s.transcriptSearchSlots <- struct{}{}:
		return func() { <-s.transcriptSearchSlots }, true
	case <-timer.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

func (s *Server) authorizeTranscriptSearch(w http.ResponseWriter, r *http.Request) bool {
	if s.node {
		return true
	}
	return s.authorizeSuperSearch(w, r)
}

func normalizeTranscriptRoles(raw []string) map[string]bool {
	if len(raw) == 0 {
		return map[string]bool{"user": true, "assistant": true, "tool": true}
	}
	out := make(map[string]bool, len(raw))
	for _, r := range raw {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "user", "assistant", "tool":
			out[strings.ToLower(strings.TrimSpace(r))] = true
		}
	}
	if len(out) == 0 {
		return map[string]bool{"user": true, "assistant": true, "tool": true}
	}
	return out
}

func splitTranscriptTerms(q string, caseSensitive bool) [][]rune {
	seen := map[string]bool{}
	var out [][]rune
	for _, field := range strings.Fields(q) {
		if field == "" {
			continue
		}
		var rs []rune
		if caseSensitive {
			rs = []rune(field)
		} else {
			rs = toLowerRunes(field)
		}
		key := string(rs)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, rs)
	}
	return out
}

func runesIndexExact(hay, needle []rune) int {
	n, m := len(hay), len(needle)
	if m == 0 {
		return 0
	}
	if m > n {
		return -1
	}
	first := needle[0]
	limit := n - m
	for i := 0; i <= limit; i++ {
		if hay[i] != first {
			continue
		}
		ok := true
		for j := 1; j < m; j++ {
			if hay[i+j] != needle[j] {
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

func matchTranscriptTerms(text string, terms [][]rune, caseSensitive bool) (int, bool) {
	if text == "" || len(terms) == 0 {
		return -1, false
	}
	hay := []rune(text)
	if !caseSensitive {
		for i, r := range hay {
			hay[i] = unicode.ToLower(r)
		}
	}
	firstIdx := -1
	for i, term := range terms {
		var idx int
		if caseSensitive {
			idx = runesIndexExact(hay, term)
		} else {
			idx = runesIndexFold(hay, term)
		}
		if idx < 0 {
			return -1, false
		}
		if i == 0 || (idx >= 0 && idx < firstIdx) {
			firstIdx = idx
		}
	}
	return firstIdx, true
}

func snippetAroundRune(text string, firstIdx int, terms [][]rune) string {
	clean := strings.TrimSpace(text)
	if clean == "" {
		return ""
	}
	// Collapse newlines and tabs into single spaces for compact list snippets
	// while keeping index position accurate by matching again on the flattened line.
	flat := oneLine(clean)
	orig := []rune(flat)
	if len(orig) <= transcriptSearchSnippetRunes {
		return strings.Clone(flat)
	}
	idx := firstIdx
	if idx < 0 || idx >= len(orig) {
		low := toLowerRunes(flat)
		if len(terms) > 0 {
			if found := runesIndexFold(low, toLowerRunes(string(terms[0]))); found >= 0 {
				idx = found
			} else {
				idx = 0
			}
		} else {
			idx = 0
		}
	}
	start := max(0, idx-transcriptSearchLeadRunes)
	end := start + transcriptSearchSnippetRunes
	if end > len(orig) {
		end = len(orig)
		start = max(0, end-transcriptSearchSnippetRunes)
	}
	out := string(orig[start:end])
	if start > 0 {
		out = "…" + strings.TrimLeft(out, " ")
	}
	if end < len(orig) {
		out = strings.TrimRight(out, " ") + "…"
	}
	return strings.Clone(out)
}

func locBefore(a, b TranscriptLoc) bool {
	return a.At < b.At || (a.At == b.At && a.Part < b.Part)
}

func searchTranscriptFile(ctx context.Context, path, format string, ordinary bool, req transcriptSearchRequest, cwd ...string) (transcriptSearchResponse, error) {
	q := strings.TrimSpace(req.Query)
	resp := transcriptSearchResponse{
		Query: q,
		Hits:  []transcriptSearchHit{},
	}
	if q == "" && !req.Browse {
		return resp, nil
	}
	terms := splitTranscriptTerms(q, req.CaseSensitive)
	if len(terms) == 0 && q != "" {
		return resp, nil
	}
	match := func(text string) (int, bool) {
		if q == "" {
			return 0, strings.TrimSpace(text) != ""
		}
		return matchTranscriptTerms(text, terms, req.CaseSensitive)
	}
	roles := normalizeTranscriptRoles(req.Roles)
	includeTools := roles["tool"]
	limit := req.Limit
	if limit <= 0 {
		limit = transcriptSearchDefaultLimit
	} else if limit > transcriptSearchMaxLimit {
		limit = transcriptSearchMaxLimit
	}

	ring := make([]transcriptSearchHit, 0, limit)
	total := 0

	pushHit := func(hit transcriptSearchHit, isUpdate bool) {
		for i := range ring {
			if ring[i].Loc.At == hit.Loc.At && ring[i].Loc.Part == hit.Loc.Part {
				ring[i] = hit
				return
			}
		}
		total++
		if len(ring) < limit {
			ring = append(ring, hit)
			return
		}
		// Keep the newest `limit` hits by TranscriptLoc even when a delayed
		// tool_result update arrives after later messages.
		oldestIdx := 0
		for i := 1; i < len(ring); i++ {
			if locBefore(ring[i].Loc, ring[oldestIdx].Loc) {
				oldestIdx = i
			}
		}
		if !isUpdate || locBefore(ring[oldestIdx].Loc, hit.Loc) {
			ring[oldestIdx] = hit
		}
	}

	walkState := &walkTranscriptState{}
	_, err := walkTranscriptWithState(ctx, path, format, 0, 0, ordinary, includeTools, walkState, func(wm walkedMessage) bool {
		if req.Before != nil && !locBefore(wm.Loc, *req.Before) {
			if wm.Update {
				return true
			}
			if walkState.HasUnresolvedBefore != nil && walkState.HasUnresolvedBefore(*req.Before) {
				return true
			}
			return false
		}
		m := wm.Msg
		role := m.Kind
		if role == "ask" {
			role = "assistant"
		}
		if !roles[role] {
			return true
		}
		switch role {
		case "user", "assistant":
			text := m.Text
			if m.Kind == "ask" && m.Input != "" {
				text = strings.TrimSpace(text + "\n" + m.Input)
			}
			idx, ok := match(text)
			if !ok {
				return true
			}
			flatIdx, _ := match(oneLine(text))
			if flatIdx >= 0 {
				idx = flatIdx
			}
			pushHit(transcriptSearchHit{
				Loc:     TranscriptLoc{At: wm.Loc.At, Part: wm.Loc.Part},
				Role:    role,
				Turn:    wm.Turn,
				At:      m.LoggedAt,
				Snippet: snippetAroundRune(text, idx, terms),
			}, wm.Update)
		case "tool":
			var slot, snippetSrc string
			var idx int
			var matched bool
			if wm.ToolOutput != "" {
				if i, ok := match(wm.ToolOutput); ok {
					slot, snippetSrc, idx, matched = "tool_out", wm.ToolOutput, i, true
				}
			}
			if !matched {
				inText := strings.TrimSpace(m.Name + " " + m.Input)
				if i, ok := match(inText); ok {
					slot, snippetSrc, idx, matched = "tool_in", inText, i, true
				}
			}
			if !matched && wm.ToolOutput != "" {
				combined := strings.TrimSpace(m.Name+" "+m.Input) + "\n" + wm.ToolOutput
				if i, ok := match(combined); ok {
					slot, snippetSrc, idx, matched = "tool_out", combined, i, true
				}
			}
			if !matched {
				return true
			}
			flatIdx, _ := match(oneLine(snippetSrc))
			if flatIdx >= 0 {
				idx = flatIdx
			}
			at := m.ToolAt
			if at == 0 {
				at = m.LoggedAt
			}
			pushHit(transcriptSearchHit{
				Loc:      TranscriptLoc{At: wm.Loc.At, Part: wm.Loc.Part, Slot: slot},
				Role:     "tool",
				ToolName: strings.Clone(m.Name),
				ToolErr:  m.Error,
				Turn:     wm.Turn,
				At:       at,
				Snippet:  snippetAroundRune(snippetSrc, idx, terms),
			}, wm.Update)
		}
		return true
	}, cwd...)
	if err != nil {
		return resp, err
	}

	// Sort retained hits newest-first by TranscriptLoc.
	slices.SortFunc(ring, func(a, b transcriptSearchHit) int {
		if a.Loc.At != b.Loc.At {
			if a.Loc.At > b.Loc.At {
				return -1
			}
			return 1
		}
		if a.Loc.Part != b.Loc.Part {
			if a.Loc.Part > b.Loc.Part {
				return -1
			}
			return 1
		}
		return 0
	})
	resp.Hits = ring
	resp.Total = total
	resp.HasMore = total > limit
	return resp, nil
}

func alignUTF8Start(s string, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos >= len(s) {
		return len(s)
	}
	for pos < len(s) && !utf8.RuneStart(s[pos]) {
		pos++
	}
	return pos
}

func alignUTF8End(s string, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos >= len(s) {
		return len(s)
	}
	for pos > 0 && !utf8.RuneStart(s[pos]) {
		pos--
	}
	return pos
}

func findFirstTermByteOffset(text string, terms [][]rune, caseSensitive bool) int {
	if text == "" || len(terms) == 0 {
		return -1
	}
	runeIdx, ok := matchTranscriptTerms(text, terms, caseSensitive)
	if !ok || runeIdx < 0 {
		// Fall back to first individual term match so partial hits still center nicely.
		for _, term := range terms {
			if idx, ok := matchTranscriptTerms(text, [][]rune{term}, caseSensitive); ok && idx >= 0 {
				runeIdx = idx
				break
			}
		}
	}
	if runeIdx <= 0 {
		return 0
	}
	count := 0
	for byteOff := range text {
		if count == runeIdx {
			return byteOff
		}
		count++
	}
	return 0
}

func findMatchLine(text string, terms [][]rune, caseSensitive bool) int {
	if text == "" || len(terms) == 0 {
		return 0
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	// Prefer a line containing all query terms.
	for i, line := range lines {
		if _, ok := matchTranscriptTerms(line, terms, caseSensitive); ok {
			return i + 1
		}
	}
	// Otherwise return the first line matching any query term.
	for i, line := range lines {
		for _, term := range terms {
			if _, ok := matchTranscriptTerms(line, [][]rune{term}, caseSensitive); ok {
				return i + 1
			}
		}
	}
	return 0
}

func sliceTargetText(text string, startReq *int, terms [][]rune, caseSensitive bool) (string, *transcriptContentChunk) {
	if len(text) <= transcriptContextFullLimit {
		return strings.Clone(text), nil
	}
	length := len(text)
	win := transcriptContextChunkBytes
	start := 0
	if startReq != nil {
		start = *startReq
		if start < 0 {
			start = 0
		}
		if start >= length {
			start = max(0, length-win)
		}
	} else {
		if off := findFirstTermByteOffset(text, terms, caseSensitive); off > 0 {
			start = max(0, off-win/3)
		}
		if start < 0 {
			start = 0
		}
		if start > length-win {
			start = max(0, length-win)
		}
	}
	start = alignUTF8Start(text, start)
	end := alignUTF8End(text, min(length, start+win))
	if end <= start && start < length {
		_, size := utf8.DecodeRuneInString(text[start:])
		end = min(length, start+size)
	}
	startLine := 1 + strings.Count(text[:start], "\n")
	chunk := &transcriptContentChunk{
		Start:     start,
		End:       end,
		Length:    length,
		StartLine: startLine,
		HasPrev:   start > 0,
		HasNext:   end < length,
		PrevStart: max(0, start-win),
		NextStart: min(length, end),
	}
	return strings.Clone(text[start:end]), chunk
}

var errTranscriptLocNotFound = errors.New("transcript location not found")

func readTranscriptContext(ctx context.Context, path, format string, ordinary bool, req transcriptSearchRequest, cwd ...string) (transcriptContextResponse, error) {
	around := *req.Around
	resp := transcriptContextResponse{
		Around: around,
		Items:  []transcriptContextItem{},
	}
	ctxBefore := transcriptContextDefaultWin
	if req.ContextBefore != nil {
		ctxBefore = max(0, min(*req.ContextBefore, transcriptContextMaxWin))
	}
	ctxAfter := transcriptContextDefaultWin
	if req.ContextAfter != nil {
		ctxAfter = max(0, min(*req.ContextAfter, transcriptContextMaxWin))
	}
	terms := splitTranscriptTerms(strings.TrimSpace(req.Query), req.CaseSensitive)

	type rawEntry struct {
		loc       TranscriptLoc
		role      string
		turn      int
		at        int64
		text      string
		toolName  string
		toolInput string
		toolOut   string
		toolErr   bool
	}
	snapshotEntry := func(wm walkedMessage, isTarget bool) rawEntry {
		m := wm.Msg
		role := m.Kind
		at := m.LoggedAt
		if role == "tool" && m.ToolAt != 0 {
			at = m.ToolAt
		}
		text := m.Text
		if role == "ask" && m.Input != "" && text == "" {
			text = m.Input
		}
		toolOut := wm.ToolOutput
		if !isTarget {
			text = clip(text, transcriptNeighborTextCap)
			toolOut = clipSearchToolOutput(toolOut, transcriptNeighborToolCap)
		}
		return rawEntry{
			loc:       wm.Loc,
			role:      role,
			turn:      wm.Turn,
			at:        at,
			text:      strings.Clone(text),
			toolName:  strings.Clone(m.Name),
			toolInput: strings.Clone(m.Input),
			toolOut:   strings.Clone(toolOut),
			toolErr:   m.Error,
		}
	}

	beforeRing := make([]rawEntry, 0, max(1, ctxBefore))
	beforeCount := 0
	var target *rawEntry
	targetToolDone := false
	afterList := make([]rawEntry, 0, ctxAfter)
	moreAfter := false

	_, err := walkTranscript(ctx, path, format, 0, 0, ordinary, true, func(wm walkedMessage) bool {
		if wm.Update {
			if target != nil && wm.Loc.At == target.loc.At && wm.Loc.Part == target.loc.Part {
				target.toolOut = strings.Clone(wm.ToolOutput)
				target.toolErr = wm.Msg.Error
				targetToolDone = wm.Msg.ToolDone && !wm.Msg.ToolRunning
				if len(afterList) >= ctxAfter && targetToolDone {
					return false
				}
				return true
			}
			for i := range beforeRing {
				if beforeRing[i].loc.At == wm.Loc.At && beforeRing[i].loc.Part == wm.Loc.Part {
					beforeRing[i].toolOut = strings.Clone(clipSearchToolOutput(wm.ToolOutput, transcriptNeighborToolCap))
					beforeRing[i].toolErr = wm.Msg.Error
				}
			}
			for i := range afterList {
				if afterList[i].loc.At == wm.Loc.At && afterList[i].loc.Part == wm.Loc.Part {
					afterList[i].toolOut = strings.Clone(clipSearchToolOutput(wm.ToolOutput, transcriptNeighborToolCap))
					afterList[i].toolErr = wm.Msg.Error
				}
			}
			return true
		}
		if target == nil {
			if wm.Loc.At == around.At && wm.Loc.Part == around.Part {
				e := snapshotEntry(wm, true)
				e.loc.Slot = around.Slot
				target = &e
				targetToolDone = wm.Msg.Kind != "tool" || (wm.Msg.ToolDone && !wm.Msg.ToolRunning)
				return true
			}
			if ctxBefore > 0 {
				e := snapshotEntry(wm, false)
				if len(beforeRing) < ctxBefore {
					beforeRing = append(beforeRing, e)
				} else {
					copy(beforeRing, beforeRing[1:])
					beforeRing[len(beforeRing)-1] = e
				}
			}
			beforeCount++
			return true
		}
		if len(afterList) < ctxAfter {
			afterList = append(afterList, snapshotEntry(wm, false))
			return true
		}
		moreAfter = true
		if targetToolDone {
			return false
		}
		return true
	}, cwd...)
	if err != nil {
		return resp, err
	}
	if target == nil {
		return resp, errTranscriptLocNotFound
	}

	toItem := func(e rawEntry, isTarget bool) transcriptContextItem {
		item := transcriptContextItem{
			Loc:       e.loc,
			Role:      e.role,
			Turn:      e.turn,
			At:        e.at,
			Target:    isTarget,
			ToolName:  e.toolName,
			ToolInput: e.toolInput,
			ToolErr:   e.toolErr,
		}
		if isTarget {
			if e.role == "tool" {
				out, chunk := sliceTargetText(e.toolOut, req.Start, terms, req.CaseSensitive)
				item.ToolOut = out
				item.Chunk = chunk
				relLine := findMatchLine(out, terms, req.CaseSensitive)
				if relLine > 0 && chunk != nil && chunk.StartLine > 1 {
					item.MatchLine = chunk.StartLine + relLine - 1
				} else {
					item.MatchLine = relLine
				}
			} else {
				text, chunk := sliceTargetText(e.text, req.Start, terms, req.CaseSensitive)
				item.Text = text
				item.Chunk = chunk
				relLine := findMatchLine(text, terms, req.CaseSensitive)
				if relLine > 0 && chunk != nil && chunk.StartLine > 1 {
					item.MatchLine = chunk.StartLine + relLine - 1
				} else {
					item.MatchLine = relLine
				}
			}
		} else {
			item.Text = e.text
			item.ToolOut = e.toolOut
		}
		return item
	}

	items := make([]transcriptContextItem, 0, len(beforeRing)+1+len(afterList))
	for _, e := range beforeRing {
		items = append(items, toItem(e, false))
	}
	items = append(items, toItem(*target, true))
	for _, e := range afterList {
		items = append(items, toItem(e, false))
	}

	resp.Items = items
	resp.MoreBefore = beforeCount > len(beforeRing)
	resp.MoreAfter = moreAfter
	if len(items) > 0 {
		first := items[0].Loc
		last := items[len(items)-1].Loc
		resp.BeforeLoc = &first
		resp.AfterLoc = &last
	}
	return resp, nil
}

func (s *Server) serveTranscriptSearch(w http.ResponseWriter, r *http.Request, path, format string, ordinary bool, cwd ...string) {
	w.Header().Set("Cache-Control", "no-store")
	var req transcriptSearchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的搜索请求"})
		return
	}

	generation, ok := earlierGeneration(w, path, format, "读取会话记录失败")
	if !ok {
		return
	}
	if req.Generation != "" && req.Generation != generation {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":      "会话记录已更新，请刷新重试",
			"code":       "generation_changed",
			"generation": generation,
		})
		return
	}

	release, acquired := s.acquireTranscriptSearchSlot(r.Context())
	if !acquired {
		if r.Context().Err() != nil {
			return
		}
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "当前检索任务较多，请稍后再试"})
		return
	}
	defer release()

	if req.Around != nil {
		resp, err := readTranscriptContext(r.Context(), path, format, ordinary, req, cwd...)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			if errors.Is(err, errTranscriptLocNotFound) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "在当前会话记录中未找到对应位置"})
				return
			}
			if errors.Is(err, fs.ErrNotExist) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "会话记录文件不存在"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取原文上下文失败"})
			return
		}
		current, ok := earlierGeneration(w, path, format, "读取会话记录失败")
		if !ok {
			return
		}
		if current != generation {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":      "会话记录已更新，请刷新重试",
				"code":       "generation_changed",
				"generation": current,
			})
			return
		}
		resp.Generation = generation
		writeJSON(w, http.StatusOK, resp)
		return
	}

	resp, err := searchTranscriptFile(r.Context(), path, format, ordinary, req, cwd...)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		if errors.Is(err, fs.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "会话记录文件不存在"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索会话记录失败"})
		return
	}
	current, ok := earlierGeneration(w, path, format, "读取会话记录失败")
	if !ok {
		return
	}
	if current != generation {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":      "会话记录已更新，请刷新重试",
			"code":       "generation_changed",
			"generation": current,
		})
		return
	}
	resp.Generation = generation
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) paneTranscriptSearch(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTranscriptSearch(w, r) {
		return
	}
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": id}, &info); err != nil && !notFound(err) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "暂时无法读取这个窗格"})
		return
	}
	if info.Agent.Agent == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "这个窗格里没有 agent", "code": "pane_agent_gone"})
		return
	}
	tr := s.transcriptFor(id, id, info.Agent, map[string]*transcript{})
	if tr == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "这个 agent 没有会话记录"})
		return
	}
	s.serveTranscriptSearch(w, r, tr.path, tr.format, tr.ordinary, tr.turnScope.cwd)
}

func (s *Server) externalTranscriptSearch(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTranscriptSearch(w, r) {
		return
	}
	e := s.viewableByID(r.PathValue("id"))
	if e == nil || e.path == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "这个会话没有记录"})
		return
	}
	s.serveTranscriptSearch(w, r, e.path, e.format, s.ordinaryExternalTranscript(e), s.expand(e.Cwd))
}

func (s *Server) historyTranscriptSearch(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTranscriptSearch(w, r) {
		return
	}
	q := r.URL.Query()
	kind, session := q.Get("kind"), q.Get("session")
	if kind == "antigravity" {
		kind = "agy"
	}
	if session == "" || strings.ContainsAny(session, "/\\*?[") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad session"})
		return
	}
	cwd := s.expand(q.Get("cwd"))
	path, format := s.findTranscript(kind, "id", session, "", cwd)
	if path == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "这台电脑上找不到这个会话的记录了"})
		return
	}
	role := s.endedTranscriptRole(kind, session, "")
	if s.node {
		role = getDualHeader(r.Header, endedTranscriptRoleHeader)
	}
	ordinary := role == endedTranscriptOrdinary
	s.serveTranscriptSearch(w, r, path, format, ordinary, cwd)
}
