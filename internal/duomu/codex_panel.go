package duomu

import (
	"context"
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

	codexPanelDismissMaxEsc = 3
	codexPanelVisibleLines  = 50
)

var (
	codexPanelEscWait  = 150 * time.Millisecond
	codexPanelPollWait = 450 * time.Millisecond
	codexPanelPollStep = 100 * time.Millisecond
)

var (
	codexResumeEnterRe = regexp.MustCompile(`\benter\s+(?:to\s+)?resume\b`)
	codexResumeHintRe  = regexp.MustCompile(`\b(?:esc\s+(?:to\s+)?(?:exit|new)|ctrl\+c\s+(?:exit|quit)|tab\s+focus)\b|↑/↓\s+browse`)

	codexPanelCloseFooterRe = regexp.MustCompile(
		`(?:\bpress\s+esc\s+to\s+(?:close|go\s+back|dismiss)\.?$` +
			`|(?:^|[;·•|,/]\s*|\bor\s+|\s{2,})esc\s+(?:to\s+)?close\.?$` +
			`|^press\s+enter\s+to\s+confirm\s+or\s+esc\s+to\s+go\s+back\.?$` +
			`|^enter\s+select\s*[·•]\s*esc\s+back\.?$)`,
	)
	codexPanelExperimentalFooterRe = regexp.MustCompile(`^press\s+space\s+to\s+select\s+or\s+enter\s+to\s+save\s+for\s+next\s+conversation\.?$`)
	codexPagerScrollRe             = regexp.MustCompile(`↑/↓\s+to\s+scroll\b.*(?:\bpgup/pgdn\s+to\s+page\b|\bhome/end\s+to\s+jump\b)`)
	codexPagerQuitRe               = regexp.MustCompile(`^q\s+to\s+quit(?:\s*[·•]\s*esc\s+(?:to\s+)?(?:close|quit))?\.?$`)
	codexRuleLineRe                = regexp.MustCompile(`^[─━═\-]+(?:\s+[\d /·%]+)?\s*[─━═\-]*$`)
)

func isCodexPanelBlockedCode(code string) bool {
	return code == codexResumePickerCode || code == codexPanelOpenCode ||
		code == codexPanelManualCode || code == codexDraftPresentCode
}

func codexPanelManualMessage(panel string) string {
	if panel != "" {
		return fmt.Sprintf("Codex 终端正打开 %s 面板，未自动关闭，请先在终端关闭后再发", panel)
	}
	return "Codex 终端正打开输入面板，未自动关闭，请先在终端关闭后再发"
}

// claimCodexModelSwitch serializes Codex /model switches with concurrent
// Prompt sends on the same pane so a send never presses Esc on the model
// picker that pane_model.go opened itself.
func (h *Herdr) claimCodexModelSwitch(ctx context.Context, pane string) (func(), error) {
	if h == nil || pane == "" {
		return func() {}, nil
	}
	for {
		h.mu.Lock()
		if inFlight := h.modelSwitching[pane]; inFlight != nil {
			h.mu.Unlock()
			select {
			case <-inFlight:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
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
		}, nil
	}
}

func (h *Herdr) waitCodexModelSwitch(ctx context.Context, pane string) error {
	if h == nil || pane == "" {
		return nil
	}
	for {
		h.mu.RLock()
		inFlight := h.modelSwitching[pane]
		h.mu.RUnlock()
		if inFlight == nil {
			return nil
		}
		select {
		case <-inFlight:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// detectCodexPanel positively recognises Codex UI panels covering the composer
// input:
//   - codexPanelResume: the resume-session list (do not send, do not press Esc).
//   - codexPanelManual: a panel where the human may have typed text or unsaved
//     choices (/feedback, /rename, custom /review prompt, /statusline,
//     /experimental, changed/filtered /keymap, /theme, /plugins, /skills).
//     Do not press Esc; fail and name the panel to close.
//   - codexPanelClosable: a read-only or non-destructive panel safe to close
//     with Esc (/diff, /model, /model effort, /permissions, /hooks browser,
//     /review presets, untouched /theme, /plugins, /skills, /keymap, /status modal).
//   - codexPanelNone: running turns, questions, approvals, hooks review, folder
//     trust, sign-in walls, update prompts, transcript viewer (Esc edits prev),
//     active composers, and any unrecognised screen.
func detectCodexPanel(screen string) (codexPanelKind, string) {
	if strings.TrimSpace(screen) == "" {
		return codexPanelNone, ""
	}
	if screenActiveTurn("codex", screen) || screenWorking("codex", screen) {
		return codexPanelNone, ""
	}
	if _, ok := terminalOnlyLoginApprovalForKind(screen, "codex"); ok {
		return codexPanelNone, ""
	}
	if codexQueuedAsk(screen) || screenIdlePrompt("codex", screen) {
		return codexPanelNone, ""
	}

	tail := codexPanelTailLines(screen, 4)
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

	if hasCodexNonClosableFooter(footer) {
		return codexPanelNone, ""
	}

	visible := tailLines(screen, codexPanelVisibleLines)
	visibleLow := strings.ToLower(visible)
	if isCodexResumePicker(footer, visibleLow) {
		return codexPanelResume, "/resume"
	}

	// Keep pending Hooks review strictly apart from the /hooks viewer.
	if isCodexHooksReviewScreen(visibleLow) {
		return codexPanelNone, ""
	}

	if a, ok := visibleApprovalForKind(screen, "codex"); ok {
		if classifyApprovalForKind(a, "codex") != nil || isTrustDialog(a) || isPermissionApproval(a) {
			return codexPanelNone, ""
		}
	}

	if panel, manual := detectCodexManualPanel(last, footerFlat, visible, visibleLow); manual {
		return codexPanelManual, panel
	}

	if a, ok := visibleApprovalForKind(screen, "codex"); ok && hasCodexProtectedChoice(a) {
		return codexPanelNone, ""
	}

	if isCodexClosablePanel(last, footerLines, footerFlat, visibleLow) {
		return codexPanelClosable, ""
	}
	return codexPanelNone, ""
}

func hasCodexNonClosableFooter(footer string) bool {
	for _, marker := range []string{
		"esc to interrupt",
		"esc to cancel",
		"esc cancel",
		"esc skip",
		"esc to skip",
		"esc to edit",
		"esc/← to edit",
		"enter submit",
		"main prompt",
		"⌃] skip",
		"? for shortcuts",
		"customize shortcuts with /keymap",
	} {
		if strings.Contains(footer, marker) {
			return true
		}
	}
	return false
}

func isCodexHooksReviewScreen(visibleLow string) bool {
	return strings.Contains(visibleLow, "hooks need review") ||
		strings.Contains(visibleLow, "hooks can run outside the sandbox after you trust them")
}

func isCodexResumePicker(footer, visibleLow string) bool {
	if codexResumeEnterRe.MatchString(footer) && codexResumeHintRe.MatchString(footer) {
		return true
	}
	if (strings.Contains(visibleLow, "resume a previous session") || strings.Contains(visibleLow, "resume a session")) &&
		codexResumeHintRe.MatchString(footer) {
		return true
	}
	return false
}

// detectCodexManualPanel identifies known Codex panels that may hold typed
// input or unsaved selections; pressing Esc there would discard human work.
func detectCodexManualPanel(last, footerFlat, visible, visibleLow string) (string, bool) {
	hasCloseFooter := codexPanelCloseFooterRe.MatchString(last) || codexPanelCloseFooterRe.MatchString(footerFlat)
	hasExpFooter := codexPanelExperimentalFooterRe.MatchString(last) || codexPanelExperimentalFooterRe.MatchString(footerFlat)
	if !hasCloseFooter && !hasExpFooter {
		return "", false
	}

	// Inline text-input panels drawn with Codex's left-bar prefix ("▌ ...").
	if barTitle := codexPromptBarTitle(visible); barTitle != "" {
		low := strings.ToLower(barTitle)
		switch {
		case strings.Contains(low, "name thread") || strings.Contains(low, "rename"):
			return "/rename", true
		case strings.Contains(low, "review"):
			return "/review", true
		case strings.Contains(low, "feedback"):
			return "/feedback", true
		default:
			return "", true
		}
	}

	switch {
	case strings.Contains(visibleLow, "how was this?") && strings.Contains(visibleLow, "safety check"),
		strings.Contains(visibleLow, "upload logs?") && strings.Contains(visibleLow, "codex-logs.log"):
		return "/feedback", true
	case strings.Contains(visibleLow, "configure status line"):
		return "/statusline", true
	case hasExpFooter && strings.Contains(visibleLow, "experimental features"):
		return "/experimental", true
	case strings.Contains(visibleLow, "edit shortcut") && strings.Contains(footerFlat, "enter select") && strings.Contains(footerFlat, "esc back"):
		return "/keymap", true
	case strings.Contains(visibleLow, "all configurable shortcuts.") && strings.Contains(footerFlat, "enter edit shortcut"):
		if !strings.Contains(visibleLow, "0 customized") || !strings.Contains(visibleLow, "type to search shortcuts") {
			return "/keymap", true
		}
	case strings.Contains(visibleLow, "select syntax theme"):
		if !strings.Contains(visibleLow, "type to filter themes...") {
			return "/theme", true
		}
	case strings.Contains(visibleLow, "browse plugins from available marketplaces."):
		if !strings.Contains(visibleLow, "type to search plugins") {
			return "/plugins", true
		}
	case strings.Contains(visibleLow, "enable/disable skills") && strings.Contains(visibleLow, "turn skills on or off."):
		if !strings.Contains(visibleLow, "type to search skills") {
			return "/skills", true
		}
	}
	return "", false
}

func codexPromptBarTitle(visible string) string {
	lines := strings.Split(visible, "\n")
	// Scan upward from the bottom past the footer so old scrollback bars don't match.
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 12; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		seen++
		if rest, ok := strings.CutPrefix(t, "▌"); ok {
			title := strings.TrimSpace(rest)
			if title != "" {
				// Keep walking upward while consecutive "▌" lines continue to get the heading line.
				for j := i - 1; j >= 0; j-- {
					prev := strings.TrimSpace(lines[j])
					if prev == "" {
						break
					}
					if pRest, ok := strings.CutPrefix(prev, "▌"); ok {
						if pt := strings.TrimSpace(pRest); pt != "" {
							title = pt
						}
					} else {
						break
					}
				}
				return title
			}
		}
	}
	return ""
}

func isCodexClosablePanel(last string, footerLines []string, footerFlat, visibleLow string) bool {
	// Positive recognition for /hooks browsing (kept distinct from Hooks need review).
	if strings.Contains(visibleLow, "lifecycle hooks from config") &&
		strings.Contains(footerFlat, "press enter to view hooks; esc to close") {
		return true
	}
	if codexPanelCloseFooterRe.MatchString(last) || codexPanelCloseFooterRe.MatchString(footerFlat) {
		return true
	}
	if len(footerLines) >= 2 &&
		codexPagerScrollRe.MatchString(strings.ToLower(footerLines[len(footerLines)-2])) &&
		codexPagerQuitRe.MatchString(last) {
		return true
	}
	return false
}

func hasCodexProtectedChoice(a Approval) bool {
	for _, c := range a.Choices {
		l := strings.ToLower(strings.TrimSpace(c.Label))
		if isNonLoginPermissionChoice(l) || isTrustChoice(c.Label) || isCodexLoginChoice(l) ||
			strings.HasPrefix(l, "trust all") || strings.HasPrefix(l, "continue without trusting") {
			return true
		}
	}
	return false
}

func codexPanelTailLines(screen string, limit int) []string {
	raw := strings.Split(screen, "\n")
	out := make([]string, 0, limit)
	for i := len(raw) - 1; i >= 0 && len(out) < limit; i-- {
		t := strings.TrimSpace(raw[i])
		if t == "" || codexRuleLineRe.MatchString(t) {
			continue
		}
		out = append(out, t)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func normalizeCodexPanelScreen(screen string) string {
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t\r")
	}
	return strings.Join(lines, "\n")
}

// codexComposerAfterDismiss verifies that after closing a panel, the Codex
// composer input is visible and ready, and checks whether an earlier unsent
// draft is sitting in the input box so submitting cannot overwrite or merge it.
func codexComposerAfterDismiss(screen string) (ready bool, hasDraft bool) {
	lines := strings.Split(screen, "\n")
	_, box, bottom, ok := composerBounds(lines, "codex")
	if !ok {
		return false, false
	}
	first := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[box]), "│┃|"))
	if !strings.HasPrefix(first, "›") {
		return false, false
	}
	end := bottom
	if end == len(lines) {
		for i := box + 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "" {
				end = i
				break
			}
		}
	}
	nonEmptyBelow := 0
	for i := end; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || frameRe.MatchString(t) {
			continue
		}
		if hintRe.MatchString(t) {
			return false, false
		}
		nonEmptyBelow++
		if nonEmptyBelow > maxBelowMenu {
			return false, false
		}
	}
	var parts []string
	if head := strings.TrimSpace(strings.TrimPrefix(first, "›")); head != "" {
		parts = append(parts, head)
	}
	for i := box + 1; i < end && i < len(lines); i++ {
		if t := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[i]), "│┃|")); t != "" {
			parts = append(parts, t)
		}
	}
	draft := strings.TrimSpace(strings.Join(parts, "\n"))
	if draft == "" || strings.HasPrefix(strings.ToLower(draft), "ask codex") {
		return true, false
	}
	return true, true
}

// dismissCodexPanel ensures a Codex pane is not sitting in its resume-session
// list or covered by a known panel before sending a prompt.
// Returns updated (before, screen, nil) once ready to send.
func (h *Herdr) dismissCodexPanel(ctx context.Context, pane string, before promptLook, screen string) (promptLook, string, error) {
	if externalKinds[before.kind] != "codex" || before.status == "working" {
		return before, screen, nil
	}
	kind, panel := detectCodexPanel(screen)
	switch kind {
	case codexPanelNone:
		return before, screen, nil
	case codexPanelResume:
		return before, screen, &HerdrError{Code: codexResumePickerCode, Message: codexResumePickerMessage}
	case codexPanelManual:
		return before, screen, &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(panel)}
	}

	for attempt := 0; attempt < codexPanelDismissMaxEsc; attempt++ {
		prev := normalizeCodexPanelScreen(screen)
		if err := h.SendKeys(ctx, pane, "esc"); err != nil {
			return before, screen, err
		}
		next, nextScreen, ok := h.rereadAfterCodexEsc(ctx, pane, prev)
		if !ok {
			if ctx.Err() != nil {
				return before, screen, ctx.Err()
			}
			return before, screen, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
		}
		before, screen = next, nextScreen
		if normalizeCodexPanelScreen(screen) == prev {
			return before, screen, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
		}
		if before.status == "working" {
			return before, screen, nil
		}
		nextKind, nextPanel := detectCodexPanel(screen)
		switch nextKind {
		case codexPanelNone:
			if screenAsks(screen) || codexQueuedAsk(screen) {
				return before, screen, nil
			}
			ready, hasDraft := codexComposerAfterDismiss(screen)
			if !ready {
				return before, screen, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
			}
			if hasDraft {
				return before, screen, &HerdrError{Code: codexDraftPresentCode, Message: codexDraftPresentMessage}
			}
			return before, screen, nil
		case codexPanelResume:
			return before, screen, &HerdrError{Code: codexResumePickerCode, Message: codexResumePickerMessage}
		case codexPanelManual:
			return before, screen, &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(nextPanel)}
		}
	}
	return before, screen, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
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
		if time.Now().After(deadline) {
			return lastLook, lastScreen, got
		}
		if err := sleepCtx(ctx, codexPanelPollStep); err != nil {
			return lastLook, lastScreen, got
		}
	}
}
