package duomu

import (
	"slices"
	"strings"
	"unicode"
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

func isInternalQueuedEvent(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" || s == "…" || s == "..." {
		return true
	}
	if isWBAskPrompt(s) || noise(s) {
		return true
	}
	if len(s) >= len("[collie]") && strings.EqualFold(s[:len("[collie]")], "[collie]") {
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

func codexQueuedMatchesUser(preview, userText string) bool {
	p := strings.TrimSpace(preview)
	if p == "" {
		return false
	}
	truncated := false
	for _, suf := range []string{"...", "…"} {
		if cut, ok := strings.CutSuffix(p, suf); ok {
			p = strings.TrimSpace(cut)
			truncated = true
			break
		}
	}
	if p == "" {
		return false
	}
	np := compactQueueCompare(p)
	nu := compactQueueCompare(userText)
	if np == "" || nu == "" {
		return false
	}
	if !truncated {
		return np == nu
	}
	return strings.HasPrefix(nu, np)
}

// recentCodexTurnUsers returns user messages from the current open turn that
// may already hold a freshly dequeued follow-up: trailing user messages at the
// end of the transcript plus any mid-turn user messages after the turn's first.
func recentCodexTurnUsers(tr *transcript) []string {
	if tr == nil || len(tr.msgs) == 0 {
		return nil
	}
	start := len(tr.msgs)
	for i := len(tr.msgs) - 1; i >= 0; i-- {
		if tr.msgs[i].TurnDone {
			break
		}
		start = i
	}
	open := tr.msgs[start:]
	if len(open) == 0 {
		return nil
	}
	tailStart := len(open)
	for tailStart > 0 && open[tailStart-1].Kind == "user" {
		tailStart--
	}
	var users []string
	seenFirstUser := false
	for i, m := range open {
		if m.Kind != "user" {
			continue
		}
		if i >= tailStart || seenFirstUser {
			users = append(users, m.Text)
		}
		seenFirstUser = true
	}
	return users
}

func codexQueuePreview(screen string, tr *transcript) []string {
	return codexQueuePreviewFromRaw(codexQueuedRaw(screen), tr)
}

func codexQueuePreviewFromRaw(raw []string, tr *transcript) []string {
	if len(raw) == 0 {
		return nil
	}
	recorded := recentCodexTurnUsers(tr)
	var queue []string
	for _, item := range raw {
		if isInternalQueuedEvent(item) {
			continue
		}
		text := visibleQueuedText(item)
		if text == "" || text == "…" || text == "..." {
			continue
		}
		if idx := slices.IndexFunc(recorded, func(u string) bool {
			return codexQueuedMatchesUser(text, u)
		}); idx >= 0 {
			recorded = slices.Delete(recorded, idx, idx+1)
			continue
		}
		queue = append(queue, text)
	}
	return queue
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
