package duomu

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type codexPanelKind int

const (
	codexPanelNone codexPanelKind = iota
	codexPanelClosable
	codexPanelManual
	codexPanelResume
)

const (
	codexResumePickerCode    = "codex_resume_picker"
	codexResumePickerMessage = "Codex 正在会话恢复列表，请先在终端里选择要恢复的会话"
	codexPanelOpenCode       = "codex_panel_open"
	codexPanelOpenMessage    = "Codex 终端当前被面板挡住且未能自动关闭，请先在终端关闭后再发"
	codexPanelManualCode     = "codex_panel_manual"
	codexDraftPresentCode    = "codex_draft_present"
	codexDraftPresentMessage = "Codex 终端输入框里已有未发送的草稿，已保留草稿未发送，请先在终端处理"

	codexPanelVisibleLines = 50
	codexModalMaxLines     = 24
)

var (
	codexPanelEscWait  = 150 * time.Millisecond
	codexPanelPollWait = 450 * time.Millisecond
	codexPanelPollStep = 100 * time.Millisecond

	codexResumeEnterRe             = regexp.MustCompile(`\benter\s+(?:to\s+)?resume\b`)
	codexResumeHintRe              = regexp.MustCompile(`\b(?:esc\s+(?:to\s+)?(?:exit|new)|(?:ctrl\+c|\^c)\s+(?:exit|quit)|tab\s+focus)\b|↑/↓\s+browse`)
	codexModalEscTailRe            = regexp.MustCompile(`(?:^|[\s;·•|,/]|\bor\s+)esc\s+(?:to\s+)?(?:(?:go\s+)?back|close|dismiss|cancel)\.?$`)
	codexKeyHintLeadRe             = regexp.MustCompile(`^(?:press\s+|enter\b|esc\b|space\b|tab\b|left/right\b|←/→|↑/↓|ctrl\+|\^[a-z]\b|s\s+session\b|q\s+(?:to\s+)?(?:quit|close)\b)`)
	codexBareEscFooterRe           = regexp.MustCompile(`^esc\s+(?:to\s+)?(?:(?:go\s+)?back|close|dismiss)\.?$`)
	codexAgentFooterRe             = regexp.MustCompile(`(?:^|\s)esc\s+(?:to\s+)?(?:(?:go\s+)?back|close|dismiss)\s{2,}.*(?:↑/↓|enter\s+open|\bn\s+new\b)`)
	codexAgentNavFooterRe          = regexp.MustCompile(`^↑/?↓\s+(?:navigate|move)\s+.*enter\s+open\b`)
	codexPanelExperimentalFooterRe = regexp.MustCompile(`^press\s+space\s+to\s+select\s+or\s+enter\s+to\s+save\s+for\s+next\s+conversation\.?$`)
	codexPagerScrollRe             = regexp.MustCompile(`↑/↓\s+(?:to\s+)?scroll\b.*(?:\bpgup/pgdn\s+(?:to\s+)?page\b|\bhome/end\s+(?:to\s+)?jump\b)`)
	codexPagerQuitRe               = regexp.MustCompile(`^q\s+(?:to\s+)?(?:quit|close)(?:\s*[·•]\s*esc\s+(?:to\s+)?(?:close|quit|back))?\.?$`)
	codexRuleLineRe                = regexp.MustCompile(`^[─━═\-]+(?:\s+[\d /·%]+)?\s*[─━═\-]*$`)
	codexStatusFooterRe            = regexp.MustCompile(`(?i)(?:context\s+\d+%\s+used|\?\s+for\s+shortcuts|shift\+tab\s+to\s+cycle|esc\s+to\s+interrupt)`)
	codexTurnFooterRe              = regexp.MustCompile(`^(?:[─━]+\s+)?Worked for \d`)
	codexHooksDetailTitleRe        = regexp.MustCompile(`^[a-z][a-z0-9_-]* hooks$`)
)

func isCodexPanelBlockedCode(code string) bool {
	return code == codexResumePickerCode || code == codexPanelOpenCode ||
		code == codexPanelManualCode || code == codexDraftPresentCode
}

func isCodexPanelBlockedErr(err error) bool {
	var he *HerdrError
	return errors.As(err, &he) && isCodexPanelBlockedCode(he.Code)
}

func codexPanelManualMessage(panel string) string {
	if panel != "" {
		return fmt.Sprintf("Codex 终端正打开 %s 面板，未自动关闭，请先在终端关闭后再发", panel)
	}
	return "Codex 终端正打开输入面板，未自动关闭，请先在终端关闭后再发"
}

func codexPanelOpenMessageFor(panel string) string {
	if panel != "" {
		return fmt.Sprintf("Codex 终端当前被 %s 面板挡住且未能自动关闭，请先在终端关闭后再发", panel)
	}
	return codexPanelOpenMessage
}

// lockCodexPane serializes Codex /model switches and guarded prompt sends on
// the same pane without holding the lock across receipt read-back polling.
func (h *Herdr) lockCodexPane(ctx context.Context, pane string) (release func(), waited bool, err error) {
	if h == nil || pane == "" {
		return func() {}, false, nil
	}
	for {
		h.mu.Lock()
		if inFlight := h.modelSwitching[pane]; inFlight != nil {
			h.mu.Unlock()
			waited = true
			select {
			case <-inFlight:
				continue
			case <-ctx.Done():
				return nil, waited, ctx.Err()
			}
		}
		done := make(chan struct{})
		ensureMap(&h.modelSwitching)
		h.modelSwitching[pane] = done
		h.mu.Unlock()
		return func() {
			h.mu.Lock()
			if h.modelSwitching[pane] == done {
				delete(h.modelSwitching, pane)
			}
			h.mu.Unlock()
			close(done)
		}, waited, nil
	}
}

// detectCodexPanel recognises Codex UI panels covering the composer from the
// active bottom panel structure only (never from scrollback or startup banners).
func detectCodexPanel(screen string) (codexPanelKind, string) {
	if strings.TrimSpace(screen) == "" {
		return codexPanelNone, ""
	}
	if _, ok := terminalOnlyLoginApprovalForKind(screen, "codex"); ok {
		return codexPanelNone, ""
	}
	if codexQueuedAsk(screen) || screenIdlePrompt("codex", screen) {
		return codexPanelNone, ""
	}
	tail := codexScanBottom(screen, 4, false)
	if len(tail) == 0 {
		return codexPanelNone, ""
	}
	last := strings.ToLower(tail[len(tail)-1])
	footerLines := tail
	if len(footerLines) > 2 {
		footerLines = footerLines[len(footerLines)-2:]
	}
	footer := strings.ToLower(strings.Join(footerLines, "\n"))
	footerFlat := strings.ToLower(strings.Join(footerLines, " "))
	for _, marker := range []string{
		"esc to interrupt", "esc to cancel", "esc skip", "esc to skip",
		"esc to edit", "esc/← to edit", "esc use session",
		"main prompt", "⌃] skip", "^] skip",
		"? for shortcuts", "customize shortcuts with /keymap",
	} {
		if strings.Contains(footer, marker) {
			return codexPanelNone, ""
		}
	}

	visible := tailLines(screen, codexPanelVisibleLines)
	visibleLow := strings.ToLower(visible)
	if (codexResumeEnterRe.MatchString(footer) ||
		strings.Contains(visibleLow, "resume a previous session") ||
		strings.Contains(visibleLow, "resume a session")) &&
		codexResumeHintRe.MatchString(footer) {
		return codexPanelResume, "/resume"
	}

	panelScreen, panelLines := codexActivePanel(visible, codexModalMaxLines)
	panelLow := strings.ToLower(strings.Join(panelLines, "\n"))
	if strings.Contains(panelLow, "hooks need review") ||
		strings.Contains(panelLow, "hooks can run outside the sandbox after you trust them") {
		return codexPanelNone, ""
	}
	panelApproval, hasPanelApproval := visibleApprovalForKind(panelScreen, "codex")
	if hasPanelApproval {
		if classifyApprovalForKind(panelApproval, "codex") != nil || isTrustDialog(panelApproval) || isPermissionApproval(panelApproval) {
			return codexPanelNone, ""
		}
	}
	isQuestionDialog := hasPanelApproval && screenAsks(screen) &&
		hasQuestionLine(strings.Split(strings.TrimSpace(panelApproval.Question), "\n"))
	return classifyCodexPanel(last, footerLines, footerFlat, screen, visible, panelLines, panelLow, isQuestionDialog)
}

func isCodexHistoryBoundary(rawLine, trimmed string, collected int) bool {
	if strings.HasPrefix(trimmed, "╭") || strings.HasPrefix(trimmed, "╰") ||
		strings.HasPrefix(rawLine, "│") ||
		strings.HasPrefix(rawLine, "• ") ||
		strings.HasPrefix(rawLine, "⚠ ") ||
		strings.HasPrefix(trimmed, ">_ OpenAI Codex") ||
		codexTurnFooterRe.MatchString(trimmed) {
		return true
	}
	if collected > 0 && strings.HasPrefix(rawLine, "? ") {
		return true
	}
	return false
}

// codexActivePanel extracts the active bottom modal panel from visible screen
// text, stopping before startup banners and earlier conversation turns so
// previous answers cannot interfere with panel recognition.
func codexActivePanel(visible string, limit int) (string, []string) {
	raw := strings.Split(visible, "\n")
	out := make([]string, 0, limit)
	start := len(raw)
	for i := len(raw) - 1; i >= 0 && len(out) < limit; i-- {
		t := strings.TrimSpace(raw[i])
		if t == "" || t == "│" {
			continue
		}
		if isCodexHistoryBoundary(raw[i], t, len(out)) {
			break
		}
		out = append(out, t)
		start = i
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if start >= len(raw) {
		return "", out
	}
	return strings.Join(raw[start:], "\n"), out
}

// codexScanBottom collects up to limit non-empty trimmed lines from the bottom
// upward. When stopAtBox is true it stops before startup banner borders (╭╰│);
// otherwise it skips decorative rule lines for footer extraction.
func codexScanBottom(text string, limit int, stopAtBox bool) []string {
	raw := strings.Split(text, "\n")
	out := make([]string, 0, limit)
	for i := len(raw) - 1; i >= 0 && len(out) < limit; i-- {
		t := strings.TrimSpace(raw[i])
		if t == "" {
			continue
		}
		if stopAtBox {
			if strings.HasPrefix(t, "╭") || strings.HasPrefix(t, "╰") || strings.HasPrefix(t, "│") {
				break
			}
		} else if codexRuleLineRe.MatchString(t) {
			continue
		}
		out = append(out, t)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func hasTrimmedLine(lines []string, exact string) bool {
	for _, l := range lines {
		if strings.ToLower(l) == exact {
			return true
		}
	}
	return false
}

func hasTrimmedPrefix(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(strings.ToLower(l), prefix) {
			return true
		}
	}
	return false
}

func lastTrimmedLineIdx(lines []string, exact string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.ToLower(lines[i]) == exact {
			return i
		}
	}
	return -1
}

func hasQuestionLine(lines []string) bool {
	for _, l := range lines {
		if strings.HasSuffix(strings.TrimSpace(l), "?") {
			return true
		}
	}
	return false
}

func isCodexHooksDetailPanel(panelLines []string) bool {
	for i := 0; i+1 < len(panelLines); i++ {
		if codexHooksDetailTitleRe.MatchString(strings.ToLower(panelLines[i])) &&
			strings.HasPrefix(strings.ToLower(panelLines[i+1]), "turn hooks on or off.") {
			return true
		}
	}
	return hasTrimmedLine(panelLines, "turn hooks on or off. your changes are saved automatically.")
}

func isCodexAgentFooter(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 120 || strings.ContainsAny(s, `"':`) || strings.HasSuffix(s, "?") {
		return false
	}
	if codexAgentFooterRe.MatchString(s) && (strings.HasPrefix(s, "? help") || strings.HasPrefix(s, "esc ")) {
		return true
	}
	return codexAgentNavFooterRe.MatchString(s)
}

func isCodexModalFooterLine(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 120 || strings.ContainsAny(s, `"'?:`) {
		return false
	}
	if codexPanelExperimentalFooterRe.MatchString(s) || codexBareEscFooterRe.MatchString(s) {
		return true
	}
	if !codexModalEscTailRe.MatchString(s) || !codexKeyHintLeadRe.MatchString(s) {
		return false
	}
	return strings.HasPrefix(s, "press ") ||
		strings.ContainsAny(s, "·•;|") ||
		strings.Contains(s, "  ")
}

func looksLikeUnknownCodexPanel(panelLines []string, last, footerFlat string, hasPagerFooter, hasAgentFooter, isQuestionDialog bool) bool {
	if isQuestionDialog {
		return false
	}
	if hasPagerFooter || hasAgentFooter {
		return true
	}
	if len(panelLines) < 2 {
		return false
	}
	prev := panelLines[len(panelLines)-2]
	if strings.HasPrefix(prev, "• ") {
		return false
	}
	multiKeyFooter := strings.ContainsAny(footerFlat, "·•;") ||
		strings.HasPrefix(footerFlat, "press enter") ||
		strings.HasPrefix(footerFlat, "press space") ||
		strings.HasPrefix(last, "press enter") ||
		strings.HasPrefix(last, "press space")
	if multiKeyFooter {
		return true
	}
	for _, l := range panelLines[:len(panelLines)-1] {
		low := strings.ToLower(l)
		if strings.HasPrefix(l, "› ") || strings.HasPrefix(l, "▌") ||
			strings.HasPrefix(l, "[x] ") || strings.HasPrefix(l, "[ ] ") || strings.HasPrefix(l, "[-] ") ||
			low == "no matches" || strings.HasPrefix(low, "type to search") || strings.HasPrefix(low, "type to filter") {
			return true
		}
	}
	return false
}

func classifyCodexPanel(last string, footerLines []string, footerFlat, screen, visible string, panelLines []string, panelLow string, isQuestionDialog bool) (codexPanelKind, string) {
	hasCloseFooter := isCodexModalFooterLine(last) || isCodexModalFooterLine(footerFlat)
	hasExpFooter := codexPanelExperimentalFooterRe.MatchString(last) || codexPanelExperimentalFooterRe.MatchString(footerFlat)
	hasAgentFooter := isCodexAgentFooter(last) || isCodexAgentFooter(footerFlat)
	hasAgentNewTaskRow := len(footerLines) >= 2 &&
		strings.HasPrefix(strings.ToLower(footerLines[len(footerLines)-2]), "new task ›") &&
		strings.HasPrefix(last, "↑")
	hasPagerFooter := len(footerLines) >= 2 &&
		codexPagerScrollRe.MatchString(strings.ToLower(footerLines[len(footerLines)-2])) &&
		codexPagerQuitRe.MatchString(last)
	if !hasCloseFooter && !hasExpFooter && !hasAgentFooter && !hasAgentNewTaskRow && !hasPagerFooter {
		return codexPanelNone, ""
	}

	if hasAgentFooter || hasAgentNewTaskRow {
		agentPanelScreen, _ := codexActivePanel(tailLines(screen, 80), 80)
		if strings.Contains(strings.ToLower(agentPanelScreen), "agent command center") {
			return codexPanelManual, "/agent"
		}
	}

	// Interactive / editable / nested panels: refuse by name, 0 Esc.
	if hasCloseFooter {
		if bar := codexPromptBarTitle(panelLines); bar != "" {
			low := strings.ToLower(bar)
			switch {
			case strings.Contains(low, "name thread") || strings.Contains(low, "rename"):
				return codexPanelManual, "/rename"
			case strings.Contains(low, "review"):
				return codexPanelManual, "/review"
			case strings.Contains(low, "feedback"):
				return codexPanelManual, "/feedback"
			default:
				return codexPanelManual, ""
			}
		}
		if hasTrimmedLine(panelLines, "rename thread") || hasTrimmedLine(panelLines, "name thread") {
			return codexPanelManual, "/rename"
		}
		if (hasTrimmedLine(panelLines, "how was this?") && strings.Contains(panelLow, "safety check")) ||
			(hasTrimmedLine(panelLines, "upload logs?") && strings.Contains(panelLow, "codex-logs.log")) {
			return codexPanelManual, "/feedback"
		}
		if hasTrimmedLine(panelLines, "configure status line") {
			return codexPanelManual, "/statusline"
		}
		if (hasTrimmedLine(panelLines, "edit shortcut") && strings.Contains(footerFlat, "enter select") && strings.Contains(footerFlat, "esc back")) ||
			hasTrimmedLine(panelLines, "all configurable shortcuts.") ||
			strings.Contains(footerFlat, "enter edit shortcut") {
			return codexPanelManual, "/keymap"
		}
		if hasTrimmedLine(panelLines, "select syntax theme") ||
			(hasTrimmedPrefix(panelLines, "select syntax theme") && hasTrimmedPrefix(panelLines, "move up/down to live preview themes")) {
			return codexPanelManual, "/theme"
		}
		if hasTrimmedPrefix(panelLines, "select reasoning level for ") {
			return codexPanelManual, "/model"
		}
		if isCodexHooksDetailPanel(panelLines) {
			return codexPanelManual, "/hooks"
		}
		if hasTrimmedPrefix(panelLines, "browse plugins from available") ||
			(hasTrimmedLine(panelLines, "plugins") && strings.Contains(panelLow, "available plugins")) {
			return codexPanelManual, "/plugins"
		}
		if (hasTrimmedLine(panelLines, "enable/disable skills") && hasTrimmedLine(panelLines, "turn skills on or off.")) ||
			(hasTrimmedLine(panelLines, "skills") && hasTrimmedLine(panelLines, "choose an action") && strings.Contains(panelLow, "enable/disable skills")) {
			return codexPanelManual, "/skills"
		}
		if hasTrimmedLine(panelLines, "select a review preset") {
			return codexPanelManual, "/review"
		}
	}
	if (hasExpFooter || hasCloseFooter) && hasTrimmedLine(panelLines, "experimental features") {
		return codexPanelManual, "/experimental"
	}

	// First-level read-only panels covering input: closed with one Esc (or q for /diff).
	if hasPagerFooter && hasTrimmedPrefix(codexScanBottom(visible, codexPanelVisibleLines, true), "/ d i f f /") {
		return codexPanelClosable, "/diff"
	}
	if hasCloseFooter {
		if idx := lastTrimmedLineIdx(panelLines, "hooks"); idx >= 0 &&
			hasTrimmedPrefix(panelLines[idx+1:], "lifecycle hooks from config") &&
			!hasQuestionLine(panelLines[idx:]) {
			return codexPanelClosable, "/hooks"
		}
		if idx := lastTrimmedLineIdx(panelLines, "select model and effort"); idx >= 0 &&
			!hasQuestionLine(panelLines[idx:]) {
			return codexPanelClosable, "/model"
		}
		if idx := lastTrimmedLineIdx(panelLines, "update model permissions"); idx >= 0 &&
			!hasQuestionLine(panelLines[idx:]) {
			return codexPanelClosable, "/permissions"
		}
	}
	// Screen clearly looks like a modal panel but is not recognised: refuse
	// without pressing Esc so a message is never typed into an open panel.
	if looksLikeUnknownCodexPanel(panelLines, last, footerFlat, hasPagerFooter, hasAgentFooter, isQuestionDialog) {
		return codexPanelManual, ""
	}
	return codexPanelNone, ""
}

func codexPromptBarTitle(panelLines []string) string {
	start := max(0, len(panelLines)-12)
	for i := len(panelLines) - 1; i >= start; i-- {
		if rest, ok := strings.CutPrefix(panelLines[i], "▌"); ok {
			title := strings.TrimSpace(rest)
			if title == "" {
				continue
			}
			for j := i - 1; j >= 0; j-- {
				pRest, ok := strings.CutPrefix(panelLines[j], "▌")
				if !ok {
					break
				}
				if pt := strings.TrimSpace(pRest); pt != "" {
					title = pt
				}
			}
			return title
		}
	}
	return ""
}

func normalizeCodexPanelScreen(screen string) string {
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t\r")
	}
	return strings.Join(lines, "\n")
}

// codexComposerAfterDismiss verifies the composer is visible after closing a
// panel and reports whether an earlier unsent draft is sitting in it.
func codexComposerAfterDismiss(screen string) (ready bool, hasDraft bool) {
	lines := strings.Split(screen, "\n")
	_, box, bottom, ok := composerBounds(lines, "codex")
	if !ok {
		return false, false
	}
	strip := func(s string) string {
		s = strings.TrimSpace(s)
		s = strings.TrimPrefix(strings.TrimPrefix(s, "│"), "┃")
		s = strings.TrimSuffix(strings.TrimSuffix(s, "│"), "┃")
		return strings.TrimSpace(s)
	}
	first := strip(lines[box])
	if !strings.HasPrefix(first, "›") {
		return false, false
	}
	end := bottom
	if end == len(lines) {
		for i := box + 1; i < len(lines); i++ {
			if t := strings.TrimSpace(lines[i]); t != "" && (codexStatusFooterRe.MatchString(t) || hintRe.MatchString(t)) {
				end = i
				break
			}
		}
	}
	for i, below := end, 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || frameRe.MatchString(t) {
			continue
		}
		if hintRe.MatchString(t) || below+1 > maxBelowMenu {
			return false, false
		}
		below++
	}
	var parts []string
	if head := strings.TrimSpace(strings.TrimPrefix(first, "›")); head != "" {
		parts = append(parts, head)
	}
	for i := box + 1; i < end && i < len(lines); i++ {
		if t := strip(lines[i]); t != "" {
			parts = append(parts, t)
		}
	}
	draft := strings.TrimSpace(strings.Join(parts, "\n"))
	if !strings.Contains(draft, "\n") && (draft == "" || strings.EqualFold(draft, "ask codex to do anything")) {
		return true, false
	}
	return true, true
}

// guardCodexScreen guards a Codex pane under lockCodexPane before any prompt,
// paste, or Enter. First-level closable panels receive at most one Esc; if
// anything still covers the input box after reading back, it refuses by name.
func (h *Herdr) guardCodexScreen(ctx context.Context, pane string, before promptLook, screen string, allowDismiss, checkDraft bool) (promptLook, string, bool, error) {
	if externalKinds[before.kind] != "codex" {
		return before, screen, false, nil
	}
	kind, panel := detectCodexPanel(screen)
	switch kind {
	case codexPanelNone:
		return before, screen, false, nil
	case codexPanelResume:
		return before, screen, false, &HerdrError{Code: codexResumePickerCode, Message: codexResumePickerMessage}
	case codexPanelManual:
		return before, screen, false, &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(panel)}
	case codexPanelClosable:
		if !allowDismiss || before.status == "working" || screenActiveTurn("codex", screen) || screenWorking("codex", screen) {
			return before, screen, false, &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(panel)}
		}
	}

	prev := normalizeCodexPanelScreen(screen)
	closeKey := "esc"
	if panel == "/diff" {
		closeKey = "q"
	}
	if err := h.SendKeys(ctx, pane, closeKey); err != nil {
		return before, screen, false, err
	}
	next, nextScreen, ok := h.rereadAfterCodexEsc(ctx, pane, prev)
	if !ok {
		if ctx.Err() != nil {
			return before, screen, false, ctx.Err()
		}
		return before, screen, false, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessageFor(panel)}
	}
	before, screen = next, nextScreen
	if normalizeCodexPanelScreen(screen) == prev {
		return before, screen, false, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessageFor(panel)}
	}
	nextKind, nextPanel := detectCodexPanel(screen)
	switch nextKind {
	case codexPanelNone:
		if screenAsks(screen) || codexQueuedAsk(screen) {
			return before, screen, true, nil
		}
		if checkDraft {
			ready, hasDraft := codexComposerAfterDismiss(screen)
			if !ready {
				return before, screen, true, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessageFor(panel)}
			}
			if hasDraft {
				return before, screen, true, &HerdrError{Code: codexDraftPresentCode, Message: codexDraftPresentMessage}
			}
		}
		return before, screen, true, nil
	case codexPanelResume:
		return before, screen, false, &HerdrError{Code: codexResumePickerCode, Message: codexResumePickerMessage}
	case codexPanelManual:
		return before, screen, false, &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(nextPanel)}
	default:
		if nextPanel != "" {
			panel = nextPanel
		}
		return before, screen, false, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessageFor(panel)}
	}
}

// readGuardedCodexLocked takes a fresh screen read under lockCodexPane,
// guards/dismisses any Codex panel from that locked read, and rejects blocking
// questions/approvals.
func (h *Herdr) readGuardedCodexLocked(ctx context.Context, pane, probe string, allowDismiss, checkDraft bool) (promptLook, string, bool, bool, error) {
	before, screen, seen := h.lookPrompt(ctx, pane, probe)
	dismissed := false
	if seen && externalKinds[before.kind] == "codex" {
		var err error
		before, screen, dismissed, err = h.guardCodexScreen(ctx, pane, before, screen, allowDismiss, checkDraft)
		if err != nil {
			return before, screen, seen, dismissed, err
		}
		if dismissed && probe != "" {
			before = before.with(screen, probe)
		}
	}
	if screenAsks(screen) || (!seen && pane != "" && h.ScreenAsks(ctx, pane)) {
		return before, screen, seen, dismissed, &HerdrError{Code: "agent_blocked", Message: "agent is showing a question"}
	}
	return before, screen, seen, dismissed, nil
}

// pasteCodexLocked pastes text into a Codex pane and re-reads under
// lockCodexPane immediately before Enter.
func (h *Herdr) pasteCodexLocked(ctx context.Context, pane, text, probe string, before promptLook) error {
	ctx = forAgent(ctx, pane)
	if err := h.SendText(ctx, pane, "\x1b[200~"+text+"\x1b[201~"); err != nil {
		return err
	}
	if err := sleepCtx(ctx, 300*time.Millisecond); err != nil {
		return err
	}
	fresh, freshScreen, seen, _, err := h.readGuardedCodexLocked(ctx, pane, probe, false, false)
	if err != nil {
		return err
	}
	if !seen {
		return &HerdrError{Code: "prompt_unconfirmed", Message: promptUnknown.why()}
	}
	if fresh.status == "blocked" {
		return &HerdrError{Code: "agent_blocked", Message: "agent is showing a question"}
	}
	if fresh.seen > before.seen || fresh.queued > before.queued {
		return nil
	}
	if !fresh.probeTyped && fresh.typed <= before.typed && !screenHasUnsentPrompt(freshScreen, text, "codex") {
		return &HerdrError{Code: "prompt_unconfirmed", Message: promptMissing.why()}
	}
	return h.SendKeys(ctx, pane, "enter")
}

func (h *Herdr) rereadAfterCodexEsc(ctx context.Context, pane, prev string) (promptLook, string, bool) {
	if err := sleepCtx(ctx, codexPanelEscWait); err != nil {
		return promptLook{}, "", false
	}
	deadline := time.Now().Add(codexPanelPollWait)
	var lastLook promptLook
	var lastScreen string
	var got bool
	for {
		if look, screen, ok := h.lookPrompt(ctx, pane, ""); ok {
			lastLook, lastScreen, got = look, screen, true
			if normalizeCodexPanelScreen(screen) != prev {
				return look, screen, true
			}
		}
		if time.Now().After(deadline) || sleepCtx(ctx, codexPanelPollStep) != nil {
			return lastLook, lastScreen, got
		}
	}
}
