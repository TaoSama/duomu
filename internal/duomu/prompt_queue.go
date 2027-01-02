package duomu

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	queuedCollieEnvelopeRe = regexp.MustCompile(`^\[collie\](?:\s+\d+\s+new\s+events?)?\s+`)
	queuedLeadingEventRe   = regexp.MustCompile(`^(#t\d+)\s*·(?:\s|$)`)
)

// promptQueueFlushWait bounds read-back after sending a queue-flush shortcut.
var promptQueueFlushWait = 1500 * time.Millisecond

func claudeQueueFooterLine(line string) bool {
	low := strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(low, "edit queued") ||
		strings.Contains(low, "queued message") ||
		strings.Contains(low, "ctrl+x ctrl+s")
}

func stripDedicatedQueuedPrefix(line string) (string, bool) {
	for _, p := range []string{"▸ ", "↳ "} {
		if rest, ok := strings.CutPrefix(line, p); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

func stripPromptEchoPrefix(line string) (string, bool) {
	for _, p := range []string{"❯ ", "> ", "› "} {
		if rest, ok := strings.CutPrefix(line, p); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

func isClaudeQueueSectionHeader(line string) bool {
	low := strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(low, "queued") &&
		(strings.HasSuffix(low, ":") || strings.Contains(low, "message") || strings.Contains(low, "("))
}

func trimQueuedSuffix(text string) (string, bool) {
	t := strings.TrimSpace(text)
	low := strings.ToLower(t)
	for _, suf := range []string{" (queued)", " [queued]", " · queued"} {
		if strings.HasSuffix(low, suf) {
			return strings.TrimSpace(t[:len(t)-len(suf)]), true
		}
	}
	if cleaned, ok := stripAgyQueueShortcut(t); ok {
		return cleaned, true
	}
	return t, false
}

// claudeQueuedRaw extracts queued prompt previews adjacent to the active Claude
// Code composer when a queue hint/marker is present.
func claudeQueuedRaw(screen string) []string {
	lines := strings.Split(screen, "\n")
	top, box, bottom, ok := composerBounds(lines, "claude")
	if !ok {
		return nil
	}
	belowStart := bottom + 1
	if bottom == len(lines) {
		belowStart = box + 1
	}
	hasFooter := false
	for i := belowStart; i < len(lines); i++ {
		if claudeQueueFooterLine(lines[i]) {
			hasFooter = true
			break
		}
	}

	type queuedCandidate struct {
		text      string
		dedicated bool
		marked    bool
	}
	var candidates []queuedCandidate
	sawHeader := false
	sawAboveFooter := false
	blanks := 0
	for i := top - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			if len(candidates) == 0 && blanks == 0 {
				blanks++
				continue
			}
			break
		}
		if isClaudeQueueSectionHeader(line) {
			sawHeader = true
			break
		}
		if claudeQueueFooterLine(line) {
			sawAboveFooter = true
			continue
		}
		if rest, ok := stripDedicatedQueuedPrefix(line); ok {
			cleaned, marked := trimQueuedSuffix(rest)
			if cleaned != "" {
				candidates = append(candidates, queuedCandidate{text: cleaned, dedicated: true, marked: marked})
			}
			continue
		}
		if rest, ok := stripPromptEchoPrefix(line); ok {
			cleaned, marked := trimQueuedSuffix(rest)
			if cleaned != "" {
				candidates = append(candidates, queuedCandidate{text: cleaned, marked: marked})
			}
			continue
		}
		break
	}
	slices.Reverse(candidates)
	var above []string
	for _, c := range candidates {
		if c.marked || sawHeader || (c.dedicated && (hasFooter || sawAboveFooter)) {
			above = append(above, c.text)
		}
	}

	var below []string
	belowMarker := false
	for i := belowStart; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			if len(below) == 0 {
				continue
			}
			break
		}
		if claudeQueueFooterLine(line) {
			break
		}
		rest, prefixed := stripDedicatedQueuedPrefix(line)
		if !prefixed {
			break
		}
		cleaned, marked := trimQueuedSuffix(rest)
		belowMarker = belowMarker || marked
		if cleaned != "" {
			below = append(below, cleaned)
		}
	}
	if !hasFooter && !belowMarker {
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

func isCodexQueueEditHint(line string) bool {
	low := strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(low, "edit queued") ||
		strings.Contains(low, "edit last queued") ||
		strings.Contains(low, "tab to queue") ||
		((strings.Contains(low, "alt") || strings.Contains(low, "⌥") || strings.Contains(low, "↑")) && strings.Contains(low, "edit"))
}

func isCodexQueueHeader(line string) bool {
	low := strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(low, "queued follow-up") ||
		strings.Contains(low, "messages to be submitted") ||
		strings.HasPrefix(low, "• queued") ||
		strings.HasPrefix(low, "queued:")
}

func isCodexQueueHeaderContinuation(line string) bool {
	low := strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(low, "interrupt and send immediately")
}

// queueSendKeys returns the native key sequence to flush a queued message
// immediately for the given agent kind. Codex treats mid-turn Enter as steering
// and injects the queued prompt after the active tool call completes; Esc would
// cancel the running tool, so Codex needs no extra key.
func queueSendKeys(kind string) []string {
	switch externalKinds[kind] {
	case "agy":
		return []string{"alt+m"}
	case "claude":
		return []string{"ctrl+x", "ctrl+s"}
	default:
		return nil
	}
}

type codexQueueLine struct {
	raw    string
	text   string
	marker bool
}

func scanCodexQueueSection(lines []string, start int) (rows []codexQueueLine, next int, sawHint, sawArrow, sawHeader bool) {
	blanks := 0
	for i := start; i >= 0; i-- {
		raw := strings.TrimRight(lines[i], " ")
		line := strings.TrimSpace(raw)
		if line == "" {
			if len(rows) == 0 && blanks == 0 {
				blanks++
				continue
			}
			return rows, i - 1, sawHint, sawArrow, sawHeader
		}
		if isCodexQueueHeader(line) {
			sawHint = true
			sawHeader = true
			return rows, i - 1, sawHint, sawArrow, sawHeader
		}
		if isCodexQueueEditHint(line) {
			sawHint = true
			continue
		}
		if isCodexQueueHeaderContinuation(line) {
			sawHint = true
			continue
		}
		if line == "⇧← to answer" || line == "shift+← to answer" || queuedQuestionRe.MatchString(line) {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "↳ "); ok {
			sawArrow = true
			if cleaned, _ := trimQueuedSuffix(rest); cleaned != "" {
				rows = append(rows, codexQueueLine{raw: raw, text: cleaned, marker: true})
			}
			continue
		}
		if rest, ok := strings.CutPrefix(line, "▸ "); ok {
			if cleaned, marked := trimQueuedSuffix(rest); cleaned != "" {
				sawHint = sawHint || marked
				rows = append(rows, codexQueueLine{raw: raw, text: cleaned, marker: true})
			}
			continue
		}
		if strings.HasPrefix(lines[i], "    ") ||
			(strings.HasPrefix(lines[i], "  ") && !strings.HasPrefix(line, "• ") && !strings.HasPrefix(line, "◦ ")) {
			if cleaned, _ := trimQueuedSuffix(line); cleaned != "" {
				rows = append(rows, codexQueueLine{raw: raw, text: cleaned})
				continue
			}
		}
		return rows, i, sawHint, sawArrow, sawHeader
	}
	return rows, -1, sawHint, sawArrow, sawHeader
}

func codexJoinSoftWrap(prev, cur string) string {
	lastRune, _ := utf8.DecodeLastRuneInString(prev)
	firstRune, _ := utf8.DecodeRuneInString(cur)
	if cells(string(lastRune)) == 2 || cells(string(firstRune)) == 2 {
		return prev + cur
	}
	return prev + " " + cur
}

func groupCodexQueueRows(rows []codexQueueLine, wrapWidth int) []string {
	if len(rows) == 0 {
		return nil
	}
	slices.Reverse(rows)
	hasMarker := false
	for _, r := range rows {
		if r.marker {
			hasMarker = true
			break
		}
	}
	if !hasMarker {
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.text)
		}
		return out
	}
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
			joined := codexJoinSoftWrap(cur.String(), r.text)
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

// codexQueuedRaw extracts queued user prompt previews immediately above the
// active Codex composer (e.g. "↳ <text>" with "alt + ↑ edit" or under
// "• Queued follow-up inputs" / "• Messages to be submitted ..."), ignoring
// queued approval questions and grouping wrapped/multi-line continuations.
func codexQueuedRaw(screen string) []string {
	lines := strings.Split(screen, "\n")
	top, _, _, ok := composerBounds(lines, "codex")
	if !ok {
		return nil
	}
	maxWidth := 0
	for _, l := range lines {
		maxWidth = max(maxWidth, cells(strings.TrimRight(l, " ")))
	}
	wrapWidth := max(maxWidth-4, 72)

	rows, next, sawHint, sawArrow, sawHeader := scanCodexQueueSection(lines, top-1)
	validFirst := len(rows) > 0 && (sawHint || sawArrow && codexHasNearbyInterrupt(lines, top-1))
	var sections [][]string
	if validFirst {
		sections = append(sections, groupCodexQueueRows(rows, wrapWidth))
	}
	// Codex can show both "Messages to be submitted..." (steering) and
	// "Queued follow-up inputs" stacked above the composer, separated by a
	// blank line. Only accept a preceding section if it carries its own header.
	for sawHeader && next >= 0 {
		prevRows, prevNext, _, _, prevHeader := scanCodexQueueSection(lines, next)
		if !prevHeader {
			break
		}
		if len(prevRows) > 0 {
			sections = append(sections, groupCodexQueueRows(prevRows, wrapWidth))
		}
		next = prevNext
	}
	if len(sections) == 0 {
		return nil
	}
	slices.Reverse(sections)
	var items []string
	for _, sec := range sections {
		items = append(items, sec...)
	}
	return items
}

func codexHasNearbyInterrupt(lines []string, start int) bool {
	for i, seen := start, 0; i >= 0 && seen < 8; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		seen++
		if strings.Contains(strings.ToLower(l), "esc to interrupt") {
			return true
		}
	}
	return false
}

func screenQueuedRaw(kind, screen string) []string {
	switch externalKinds[kind] {
	case "agy":
		return agyQueuedRaw(screen)
	case "claude":
		return claudeQueuedRaw(screen)
	case "codex":
		return codexQueuedRaw(screen)
	default:
		return nil
	}
}

// screenHasQueued reports whether screen shows signs of a queued prompt waiting
// in the agent's composer queue (either a parsed queued entry or an active
// queue-edit footer below the composer).
func screenHasQueued(kind, screen string) bool {
	k := externalKinds[kind]
	if k == "" || screen == "" || screenAsks(screen) {
		return false
	}
	if len(screenQueuedRaw(k, screen)) > 0 {
		return true
	}
	lines := strings.Split(screen, "\n")
	_, box, bottom, ok := composerBounds(lines, k)
	if !ok {
		return false
	}
	if k == "claude" {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(lines[box]), "❯"); ok &&
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(rest)), agyQueueFooter) {
			return true
		}
	}
	belowStart := bottom + 1
	if bottom == len(lines) {
		belowStart = box + 1
	}
	for i := belowStart; i < len(lines); i++ {
		low := strings.ToLower(strings.TrimSpace(lines[i]))
		switch k {
		case "agy":
			if strings.HasPrefix(low, agyQueueFooter) {
				return true
			}
		case "claude":
			if claudeQueueFooterLine(lines[i]) {
				return true
			}
		}
	}
	return false
}

// queuedEventID extracts the leading Duomu event ID ("#tN") from a queued
// preview's envelope, ignoring any event IDs mentioned later in the body text.
func queuedEventID(item string) (string, bool) {
	s := strings.TrimSpace(item)
	if loc := queuedCollieEnvelopeRe.FindStringIndex(s); loc != nil {
		s = strings.TrimSpace(s[loc[1]:])
	}
	m := queuedLeadingEventRe.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// queuedPromptCount counts only queue previews whose leading identity can be
// attributed to probe. Truncated anonymous "[collie] ..." previews and body
// references to another event ID never match.
func queuedPromptCount(items []string, probe string) int {
	if len(items) == 0 || probe == "" {
		return 0
	}
	isEvent := strings.HasPrefix(probe, "#t") && strings.HasSuffix(probe, " · ")
	wantID := strings.TrimSuffix(probe, " · ")
	count := 0
	for _, raw := range items {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		evID, hasEv := queuedEventID(item)
		if isEvent {
			if hasEv && evID == wantID {
				count++
			}
			continue
		}
		if hasEv || strings.HasPrefix(item, "[collie]") {
			continue
		}
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(item, "..."), "…"))
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, probe) {
			count++
			continue
		}
		minRunes := min(len([]rune(probe)), 6)
		if len([]rune(trimmed)) >= minRunes && strings.HasPrefix(probe, trimmed) {
			count++
		}
	}
	return count
}

// flushQueuedPrompt triggers an agent's native "send immediately" shortcut only
// after a fresh pane read and fresh detection read succeed with no approval
// visible and an attributable queued entry belonging to probe.
func (h *Herdr) flushQueuedPrompt(ctx context.Context, pane, probe string, before promptLook) error {
	keys := queueSendKeys(before.kind)
	if len(keys) == 0 {
		return nil
	}
	fresh, freshScreen, ok := h.lookPrompt(ctx, pane, probe)
	if !ok {
		return nil
	}
	if keys = queueSendKeys(fresh.kind); len(keys) == 0 {
		return nil
	}
	if fresh.status == "blocked" || screenAsks(freshScreen) || fresh.queued <= before.queued {
		return nil
	}
	asking, detOK := h.screenAsksChecked(ctx, pane)
	if !detOK || asking {
		return nil
	}
	if err := h.SendKeys(ctx, pane, keys...); err != nil {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, promptQueueFlushWait)
	defer cancel()
	for sleepCtx(waitCtx, promptPoll) == nil {
		after, _, ok := h.lookPrompt(waitCtx, pane, probe)
		if !ok {
			continue
		}
		if after.rejectedAfter(before) {
			return &HerdrError{Code: promptRejectedCode, Message: after.sendError}
		}
		if after.queued <= before.queued && !after.awaitingSendError() {
			return nil
		}
	}
	return nil
}
