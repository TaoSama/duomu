package duomu

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type claudeQueueItem struct {
	id, text string
}

func (t *transcript) updateClaudeQueue(op, id, text string) {
	switch op {
	case "enqueue":
		t.claudeQueue = append(t.claudeQueue, claudeQueueItem{id: id, text: text})
	case "dequeue":
		if len(t.claudeQueue) != 0 {
			t.claudeQueue = slices.Delete(t.claudeQueue, 0, 1)
		}
	case "popAll":
		t.claudeQueue = nil
	case "remove":
		i := -1
		if id != "" {
			i = slices.IndexFunc(t.claudeQueue, func(item claudeQueueItem) bool { return item.id == id })
		}
		if i < 0 && text != "" {
			i = slices.IndexFunc(t.claudeQueue, func(item claudeQueueItem) bool {
				return (id == "" || item.id == "") && item.text == text
			})
		}
		if i >= 0 {
			t.claudeQueue = slices.Delete(t.claudeQueue, i, i+1)
		}
	}
}

func (t *transcript) claudeQueuePreview() []string {
	var queue []string
	for _, item := range t.claudeQueue {
		if text := visibleQueuedText(item.text); text != "" {
			queue = append(queue, text)
		}
	}
	return queue
}

func visibleQueuedText(text string) string {
	if isWBAskPrompt(text) {
		return ""
	}
	if body, ok := collieBody(text); ok {
		text = body
	}
	if noise(text) {
		return ""
	}
	return strings.TrimSpace(text)
}

// Antigravity displays queue previews immediately above or below the active
// composer. Scope the rows to that composer so scrollback lines are ignored.
func agyQueuePreview(screen string) []string {
	raw := agyQueuedRaw(screen)
	if len(raw) == 0 {
		return nil
	}
	var queue []string
	for _, text := range raw {
		if text = visibleQueuedText(text); text != "" {
			queue = append(queue, text)
		}
	}
	return queue
}

const codexChatSubmitHint = " (press esc to interrupt and send immediately)"

var (
	codexChatEditHintRe = regexp.MustCompile(
		`^(?:(?:alt|option|⌥)\s*\+\s*(?:↑|up)|↑)\s+edit(?:\s+(?:last\s+)?queued(?:\s+messages?)?)?$` +
			`|^press\s+\S+\s+to\s+edit\s+(?:last\s+)?queued(?:\s+messages?)?$` +
			`|^tab\s+to\s+queue(?:\s+messages?)?$`,
	)
	codexInternalCollieRe = regexp.MustCompile(
		`(?i)^\[collie\](?:` +
			`\s+\d+\s+new\s+events?(?:\b|$|\s|…|\.\.\.)` +
			`|\s*(?:…|\.\.\.)$` +
			`|\s+(?:session\s+start\.|handover\.|dream\.|your\s+last\s+turn\s+stopped\b)` +
			`|\s+继续\s*\(` +
			`)`,
	)
)

type codexChatHeaderKind int

const (
	codexChatHeaderNone codexChatHeaderKind = iota
	codexChatHeaderFollowUp
	codexChatHeaderSubmit
)

func codexChatHeaderKindOf(raw string) codexChatHeaderKind {
	t := strings.TrimRight(raw, " \t")
	if t == "" || t[0] == ' ' || t[0] == '\t' {
		return codexChatHeaderNone
	}
	low := strings.ToLower(t)
	bulleted := false
	if rest, ok := strings.CutPrefix(low, "• "); ok {
		low = rest
		bulleted = true
	}
	if bulleted && low == "queued follow-up inputs" {
		return codexChatHeaderFollowUp
	}
	for _, prefix := range []string{
		"messages to be submitted after next tool call",
		"messages to be submitted at end of turn",
	} {
		rest, ok := strings.CutPrefix(low, prefix)
		if !ok {
			continue
		}
		if rest == "" || (strings.HasPrefix(rest, " (") && strings.HasPrefix(codexChatSubmitHint, rest)) {
			return codexChatHeaderSubmit
		}
	}
	return codexChatHeaderNone
}

func isCodexChatEditHint(raw string) bool {
	return codexChatEditHintRe.MatchString(strings.ToLower(strings.TrimSpace(raw)))
}

func isCodexChatHeaderContinuation(raw string) bool {
	t := strings.TrimRight(raw, " \t")
	if t == "" || (t[0] != ' ' && t[0] != '\t') {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(t))
	if !strings.HasSuffix(low, ")") || len(low) < 4 {
		return false
	}
	return strings.HasSuffix(strings.TrimSpace(codexChatSubmitHint), low)
}

type codexChatQueueLine struct {
	raw    string
	text   string
	marker bool
}

func codexChatRowsHaveMarker(rows []codexChatQueueLine) bool {
	for _, r := range rows {
		if r.marker {
			return true
		}
	}
	return false
}

func scanCodexChatQueueSection(lines []string, start int) (rows []codexChatQueueLine, secStart, secEnd, next int, sawEditHint, sawArrow, sawMarkedTri bool, header codexChatHeaderKind) {
	secStart, secEnd = -1, -1
	blanks := 0
	mark := func(i int) {
		if secEnd < 0 {
			secEnd = i + 1
		}
		secStart = i
	}
	for i := start; i >= 0; i-- {
		raw := strings.TrimRight(lines[i], " \t")
		line := strings.TrimSpace(raw)
		if line == "" {
			if secEnd < 0 && blanks == 0 {
				blanks++
				continue
			}
			return rows, secStart, secEnd, i - 1, sawEditHint, sawArrow, sawMarkedTri, header
		}
		if h := codexChatHeaderKindOf(raw); h != codexChatHeaderNone {
			mark(i)
			header = h
			return rows, secStart, secEnd, i - 1, sawEditHint, sawArrow, sawMarkedTri, header
		}
		if isCodexChatEditHint(raw) {
			mark(i)
			sawEditHint = true
			continue
		}
		if isCodexChatHeaderContinuation(raw) && i > 0 && codexChatHeaderKindOf(lines[i-1]) == codexChatHeaderSubmit {
			mark(i)
			continue
		}
		if line == "⇧← to answer" || line == "shift+← to answer" || queuedQuestionRe.MatchString(line) {
			mark(i)
			continue
		}
		if !strings.HasPrefix(raw, "   ") {
			if rest, ok := strings.CutPrefix(line, "↳ "); ok {
				mark(i)
				sawArrow = true
				if cleaned, _ := trimQueuedSuffix(rest); cleaned != "" {
					rows = append(rows, codexChatQueueLine{raw: raw, text: cleaned, marker: true})
				}
				continue
			}
			if rest, ok := strings.CutPrefix(line, "▸ "); ok {
				mark(i)
				if cleaned, marked := trimQueuedSuffix(rest); cleaned != "" {
					sawMarkedTri = sawMarkedTri || marked
					rows = append(rows, codexChatQueueLine{raw: raw, text: cleaned, marker: true})
				}
				continue
			}
		}
		if strings.HasPrefix(raw, "    ") ||
			(strings.HasPrefix(raw, "  ") && !strings.HasPrefix(line, "• ") && !strings.HasPrefix(line, "◦ ")) {
			if cleaned, _ := trimQueuedSuffix(line); cleaned != "" {
				mark(i)
				rows = append(rows, codexChatQueueLine{raw: raw, text: cleaned})
				continue
			}
		}
		return rows, secStart, secEnd, i, sawEditHint, sawArrow, sawMarkedTri, header
	}
	return rows, secStart, secEnd, -1, sawEditHint, sawArrow, sawMarkedTri, header
}

func codexChatJoinSoftWrap(prev, cur string) string {
	lastRune, _ := utf8.DecodeLastRuneInString(prev)
	firstRune, _ := utf8.DecodeRuneInString(cur)
	if cells(string(lastRune)) == 2 || cells(string(firstRune)) == 2 {
		return prev + cur
	}
	return prev + " " + cur
}

func groupCodexChatQueueRows(rows []codexChatQueueLine, wrapWidth int) []string {
	if len(rows) == 0 || !codexChatRowsHaveMarker(rows) {
		return nil
	}
	slices.Reverse(rows)
	var out []string
	var cur strings.Builder
	prevRaw := ""
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
			prevRaw = ""
		}
	}
	for _, r := range rows {
		if r.marker {
			flush()
			cur.WriteString(r.text)
			prevRaw = r.raw
			continue
		}
		if cur.Len() == 0 {
			continue
		}
		if r.text == "…" || r.text == "..." {
			if cells(prevRaw) >= wrapWidth-2 {
				cur.WriteString(r.text)
			} else {
				cur.WriteByte('\n')
				cur.WriteString(r.text)
			}
			prevRaw = r.raw
			continue
		}
		if wrappedFromPrevLine(prevRaw, r.text, wrapWidth) {
			joined := codexChatJoinSoftWrap(cur.String(), r.text)
			cur.Reset()
			cur.WriteString(joined)
		} else {
			cur.WriteByte('\n')
			cur.WriteString(r.text)
		}
		prevRaw = r.raw
	}
	flush()
	return out
}

func codexChatHasDirectInterrupt(lines []string, idx int) bool {
	blanks := 0
	for i := idx; i >= 0; i-- {
		raw := strings.TrimRight(lines[i], " \t")
		l := strings.TrimSpace(raw)
		if l == "" {
			if blanks == 0 {
				blanks++
				continue
			}
			return false
		}
		if raw[0] == ' ' || raw[0] == '\t' {
			return false
		}
		return strings.Contains(strings.ToLower(l), "esc to interrupt")
	}
	return false
}

// codexChatQueuedRawWithRange extracts raw queued previews for the web chat
// display from Codex's queue section(s) immediately above the active composer,
// separate from delivery/resend parsing in prompt_queue.go. It also returns
// the recognized [start, end) line range so activityLine can ignore Codex's
// own queue chrome without affecting other agents.
func codexChatQueuedRawWithRange(screen string) (items []string, blockStart, blockEnd int) {
	blockStart, blockEnd = -1, -1
	lines := strings.Split(screen, "\n")
	top, _, _, ok := composerBounds(lines, "codex")
	if !ok {
		return nil, -1, -1
	}
	maxWidth := 0
	for _, l := range lines {
		maxWidth = max(maxWidth, cells(strings.TrimRight(l, " ")))
	}
	wrapWidth := max(maxWidth-4, 72)

	rows, secStart, secEnd, next, sawEditHint, sawArrow, sawMarkedTri, header := scanCodexChatQueueSection(lines, top-1)
	validFirst := false
	switch header {
	case codexChatHeaderSubmit, codexChatHeaderFollowUp:
		validFirst = codexChatRowsHaveMarker(rows)
	default:
		validFirst = codexChatRowsHaveMarker(rows) && ((sawArrow && (sawEditHint || codexChatHasDirectInterrupt(lines, next))) || sawMarkedTri)
	}
	var sections [][]string
	if validFirst {
		sections = append(sections, groupCodexChatQueueRows(rows, wrapWidth))
		blockStart, blockEnd = secStart, secEnd
	}
	if header == codexChatHeaderFollowUp && next >= 0 {
		prevRows, prevStart, prevEnd, _, _, _, _, prevHeader := scanCodexChatQueueSection(lines, next)
		if prevHeader == codexChatHeaderSubmit && codexChatRowsHaveMarker(prevRows) {
			sections = append(sections, groupCodexChatQueueRows(prevRows, wrapWidth))
			if blockStart < 0 || prevStart < blockStart {
				blockStart = prevStart
			}
			if secEnd > blockEnd {
				blockEnd = secEnd
			}
			if prevEnd > blockEnd {
				blockEnd = prevEnd
			}
		}
	}
	if len(sections) == 0 {
		return nil, -1, -1
	}
	slices.Reverse(sections)
	for _, sec := range sections {
		items = append(items, sec...)
	}
	return items, blockStart, blockEnd
}

func codexChatQueuedRaw(screen string) []string {
	items, _, _ := codexChatQueuedRawWithRange(screen)
	return items
}

func stripCodexQueueBlock(screen string) string {
	_, start, end := codexChatQueuedRawWithRange(screen)
	if start < 0 || end <= start {
		return screen
	}
	lines := strings.Split(screen, "\n")
	if end > len(lines) {
		end = len(lines)
	}
	out := make([]string, 0, len(lines)-(end-start))
	out = append(out, lines[:start]...)
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n")
}

func isInternalQueuedEvent(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" || s == "…" || s == "..." {
		return true
	}
	if isWBAskPrompt(s) || noise(s) {
		return true
	}
	if codexInternalCollieRe.MatchString(s) {
		return true
	}
	if _, ok := queuedEventID(s); ok {
		return true
	}
	return strings.HasPrefix(s, workerBriefStart)
}

// compactQueueCompare normalizes whitespace and drops wrap spaces adjacent to
// wide (CJK) runes so wrapped terminal previews match their transcript text.
func compactQueueCompare(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pendingSpace := false
	lastWide := false
	wrote := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if wrote {
				pendingSpace = true
			}
			continue
		}
		curWide := cells(string(r)) == 2
		if pendingSpace && !lastWide && !curWide {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		pendingSpace = false
		lastWide = curWide
		wrote = true
	}
	return b.String()
}

func visibleCodexQueued(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	for _, item := range raw {
		if isInternalQueuedEvent(item) {
			continue
		}
		text := visibleQueuedText(item)
		if text == "" || text == "…" || text == "..." {
			continue
		}
		out = append(out, text)
	}
	return out
}

type codexQueueTracker struct {
	initialized   bool
	seenMsgs      int
	prevCounts    map[string]int
	pendingDeduct map[string]int
}

func (q *codexQueueTracker) reset() {
	*q = codexQueueTracker{}
}

// preview returns human-visible Codex queued items for the current tick.
// Each newly recorded transcript user message is counted at most once and adds
// a pending deduction only when an exact matching entry was already waiting on
// the previous screen and has not dropped yet. Pending deductions stay active
// until matching entries actually leave the screen (or reset clears them on
// session change / loss of visibility). First-frame history and cut-off
// previews are never deducted.
func (q *codexQueueTracker) preview(raw []string, tr *transcript) []string {
	items := visibleCodexQueued(raw)
	curLen := 0
	if tr != nil {
		curLen = len(tr.msgs)
	}
	curKeys := make([]string, len(items))
	var curCounts map[string]int
	if len(items) > 0 {
		curCounts = make(map[string]int, len(items))
		for i, p := range items {
			k := compactQueueCompare(p)
			curKeys[i] = k
			if k != "" {
				curCounts[k]++
			}
		}
	}
	if !q.initialized || curLen < q.seenMsgs {
		q.initialized = true
		q.seenMsgs = curLen
		q.prevCounts = curCounts
		q.pendingDeduct = nil
		return items
	}
	var newCounts map[string]int
	if tr != nil && curLen > q.seenMsgs {
		for _, m := range tr.msgs[q.seenMsgs:curLen] {
			if m.Kind != "user" {
				continue
			}
			if k := compactQueueCompare(m.Text); k != "" {
				if newCounts == nil {
					newCounts = make(map[string]int)
				}
				newCounts[k]++
			}
		}
	}
	q.seenMsgs = curLen

	oldPend := q.pendingDeduct
	var nextPend map[string]int
	updateKey := func(k string) {
		nPrev := q.prevCounts[k]
		nCur := curCounts[k]
		p := oldPend[k]
		dropped := max(0, nPrev-nCur)
		retired := min(p, dropped)
		remDrop := dropped - retired
		pend := min(p-retired, nCur)
		if nNew := newCounts[k]; nNew > 0 && nPrev > 0 && nCur > 0 && nCur <= nPrev {
			if remNew := nNew - remDrop; remNew > 0 {
				pend += min(remNew, nCur-pend)
			}
		}
		if pend > 0 {
			if nextPend == nil {
				nextPend = make(map[string]int)
			}
			nextPend[k] = pend
		}
	}
	for k := range oldPend {
		updateKey(k)
	}
	for k := range newCounts {
		if _, done := oldPend[k]; !done {
			updateKey(k)
		}
	}
	q.pendingDeduct = nextPend
	q.prevCounts = curCounts

	if len(items) == 0 || len(q.pendingDeduct) == 0 {
		return items
	}
	rem := make(map[string]int, len(q.pendingDeduct))
	for k, n := range q.pendingDeduct {
		rem[k] = n
	}
	var out []string
	for i, p := range items {
		if k := curKeys[i]; rem[k] > 0 {
			rem[k]--
			continue
		}
		out = append(out, p)
	}
	return out
}

func (q *codexQueueTracker) previewScreen(screen string, tr *transcript) []string {
	return q.preview(codexChatQueuedRaw(screen), tr)
}

func codexQueuePreview(screen string) []string {
	return visibleCodexQueued(codexChatQueuedRaw(screen))
}

const (
	agyQueueFooter   = "press up to edit queued messages"
	agyQueueShortcut = " (alt+m to send immediately)"
)

func isComposerTopRule(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "╭") {
		return true
	}
	return len([]rune(t)) >= 4 && strings.Trim(t, "─━") == ""
}

// composerBounds locates the active composer's top rule (or prompt line),
// prompt line, and closing rule (or len(lines) when unclosed).
func composerBounds(lines []string, kind string) (top, box, bottom int, ok bool) {
	box = -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isPromptLine(lines[i]) {
			box = i
			break
		}
	}
	if box < 0 {
		return -1, -1, -1, false
	}
	if externalKinds[kind] == "claude" {
		if ct, cb, ruled := claudePromptRules(lines); ruled && ct < box && box < cb &&
			isPromptLine(lines[ct+1]) && strings.HasPrefix(strings.TrimSpace(lines[ct+1]), "❯") {
			return ct, ct + 1, cb, true
		}
	}
	top = box
	if box > 0 && isComposerTopRule(lines[box-1]) {
		top = box - 1
	}
	bottom = len(lines)
	for i := box + 1; i < len(lines); i++ {
		if isComposerBottomRule(lines[i]) {
			bottom = i
			break
		}
	}
	return top, box, bottom, true
}

func isAgySendingLine(line string) bool {
	status, marked := strings.CutPrefix(strings.TrimSpace(line), "⎿")
	return marked && strings.TrimSpace(status) == "Sending to agent..."
}

func stripAgyQueueShortcut(text string) (string, bool) {
	low := strings.ToLower(text)
	if strings.HasSuffix(low, agyQueueShortcut) {
		return strings.TrimSpace(text[:len(text)-len(agyQueueShortcut)]), true
	}
	return strings.TrimSpace(text), false
}

// agyQueuedRaw extracts raw queued message previews immediately above or below
// the active Antigravity composer, preserving order.
func agyQueuedRaw(screen string) []string {
	lines := strings.Split(screen, "\n")
	top, box, bottom, ok := composerBounds(lines, "agy")
	if !ok {
		return nil
	}
	belowStart := bottom + 1
	if bottom == len(lines) {
		belowStart = box + 1
	}
	hasFooter := false
	for i := belowStart; i < len(lines); i++ {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lines[i])), agyQueueFooter) {
			hasFooter = true
			break
		}
	}

	var above []string
	aboveShortcut := false
	if top > 0 && isComposerTopRule(lines[top]) {
		for i := top - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if i == top-1 && isAgySendingLine(line) {
				continue
			}
			text, prefixed := strings.CutPrefix(line, "▸ ")
			if !prefixed {
				break
			}
			cleaned, hasShort := stripAgyQueueShortcut(text)
			aboveShortcut = aboveShortcut || hasShort
			if cleaned != "" {
				above = append(above, cleaned)
			}
		}
		slices.Reverse(above)
	}
	if !hasFooter && !aboveShortcut {
		above = nil
	}

	var below []string
	belowShortcut := false
	for i := belowStart; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			if len(below) == 0 {
				continue
			}
			break
		}
		if len(below) == 0 && isAgySendingLine(line) {
			continue
		}
		text, prefixed := strings.CutPrefix(line, "▸ ")
		if !prefixed {
			break
		}
		cleaned, hasShort := stripAgyQueueShortcut(text)
		belowShortcut = belowShortcut || hasShort
		if cleaned != "" {
			below = append(below, cleaned)
		}
	}
	if !hasFooter && !belowShortcut {
		below = nil
	}
	if len(above) > 0 && len(below) > 0 {
		return append(above, below...)
	}
	if len(below) > 0 {
		return below
	}
	return above
}
