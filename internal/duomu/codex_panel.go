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
	codexZeroCustomizedRe          = regexp.MustCompile(`\b0\s+customized\b`)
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

// lockCodexPane serializes Codex /model switches and guarded prompt sends on
// the same pane so neither can interleave Esc or writes with the other. Callers
// hold it only across screen inspection, panel dismissal and write submission,
// never across receipt read-back polling. waited reports whether the caller had
// to wait for another holder (so it should refresh any pre-lock screen read).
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

// detectCodexPanel positively recognises Codex UI panels covering the composer
// input by matching each panel's own title, structure and footer together:
//   - codexPanelResume: the resume-session list (do not send, do not press Esc).
//   - codexPanelManual: a recognised panel where the human may have typed text
//     or unsaved selections (/feedback, /rename, custom /review, /statusline,
//     /experimental, edited/filtered /keymap, /theme, /plugins, /skills).
//     Do not press Esc; fail and name the panel to close.
//   - codexPanelClosable: a positively proven read-only or untouched picker
//     panel safe to close with Esc (/diff, /status modal, /hooks browser,
//     /model, /model effort, /permissions, /review presets, untouched
//     /keymap, /theme, /plugins, /skills).
//   - codexPanelNone: questions, approvals, hooks review, folder trust, sign-in
//     walls, update prompts, transcript viewer (Esc edits prev), active
//     composers, and any unrecognised screen (never presses Esc from a footer
//     alone).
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

	return classifyCodexPanel(last, footerLines, footerFlat, visible, visibleLow)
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

// classifyCodexPanel requires both a known panel's own heading/structure and
// its expected footer. Footers alone never classify a screen as closable so
// questions, quoted output and unknown editors are never touched.
func classifyCodexPanel(last string, footerLines []string, footerFlat, visible, visibleLow string) (codexPanelKind, string) {
	hasCloseFooter := codexPanelCloseFooterRe.MatchString(last) || codexPanelCloseFooterRe.MatchString(footerFlat)
	hasExpFooter := codexPanelExperimentalFooterRe.MatchString(last) || codexPanelExperimentalFooterRe.MatchString(footerFlat)
	hasPagerFooter := len(footerLines) >= 2 &&
		codexPagerScrollRe.MatchString(strings.ToLower(footerLines[len(footerLines)-2])) &&
		codexPagerQuitRe.MatchString(last)

	if !hasCloseFooter && !hasExpFooter && !hasPagerFooter {
		return codexPanelNone, ""
	}

	// 1. Recognised panels that may hold typed text or unsaved selections:
	// never press Esc; fail naming the panel to close.
	if hasCloseFooter {
		if barTitle := codexPromptBarTitle(visible); barTitle != "" {
			low := strings.ToLower(barTitle)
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
		if (strings.Contains(visibleLow, "how was this?") && strings.Contains(visibleLow, "safety check")) ||
			(strings.Contains(visibleLow, "upload logs?") && strings.Contains(visibleLow, "codex-logs.log")) {
			return codexPanelManual, "/feedback"
		}
		if strings.Contains(visibleLow, "configure status line") {
			return codexPanelManual, "/statusline"
		}
		if strings.Contains(visibleLow, "edit shortcut") && strings.Contains(footerFlat, "enter select") && strings.Contains(footerFlat, "esc back") {
			return codexPanelManual, "/keymap"
		}
	}
	if (hasExpFooter || hasCloseFooter) && strings.Contains(visibleLow, "experimental features") {
		return codexPanelManual, "/experimental"
	}

	// 2. Positively proven read-only panels and pickers with nothing changed.
	if hasPagerFooter && strings.Contains(visibleLow, "/ d i f f /") {
		return codexPanelClosable, "/diff"
	}
	if (hasCloseFooter || hasPagerFooter) &&
		(strings.Contains(visibleLow, "session status") ||
			(strings.Contains(visibleLow, "openai codex") && strings.Contains(visibleLow, "model:"))) {
		return codexPanelClosable, "/status"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "lifecycle hooks from config") &&
		strings.Contains(footerFlat, "press enter to view hooks; esc to close") {
		return codexPanelClosable, "/hooks"
	}
	if hasCloseFooter && (strings.Contains(visibleLow, "select model and effort") ||
		strings.Contains(visibleLow, "select reasoning level for ")) {
		return codexPanelClosable, "/model"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "update model permissions") {
		return codexPanelClosable, "/permissions"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "select a review preset") {
		return codexPanelClosable, "/review"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "all configurable shortcuts.") && strings.Contains(footerFlat, "enter edit shortcut") {
		if codexZeroCustomizedRe.MatchString(visibleLow) && strings.Contains(visibleLow, "type to search shortcuts") {
			return codexPanelClosable, "/keymap"
		}
		return codexPanelManual, "/keymap"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "select syntax theme") {
		if strings.Contains(visibleLow, "type to filter themes...") {
			return codexPanelClosable, "/theme"
		}
		return codexPanelManual, "/theme"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "browse plugins from available marketplaces.") {
		if strings.Contains(visibleLow, "type to search plugins") {
			return codexPanelClosable, "/plugins"
		}
		return codexPanelManual, "/plugins"
	}
	if hasCloseFooter && strings.Contains(visibleLow, "enable/disable skills") && strings.Contains(visibleLow, "turn skills on or off.") {
		if strings.Contains(visibleLow, "type to search skills") {
			return codexPanelClosable, "/skills"
		}
		return codexPanelManual, "/skills"
	}
	return codexPanelNone, ""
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

func stripCodexComposerChrome(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "│")
	t = strings.TrimPrefix(t, "┃")
	t = strings.TrimSuffix(t, "│")
	t = strings.TrimSuffix(t, "┃")
	return strings.TrimSpace(t)
}

func isCodexComposerPlaceholder(draft string) bool {
	if strings.Contains(draft, "\n") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(draft)) {
	case "", "ask codex to do anything":
		return true
	}
	return false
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
	first := stripCodexComposerChrome(lines[box])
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
		if t := stripCodexComposerChrome(lines[i]); t != "" {
			parts = append(parts, t)
		}
	}
	draft := strings.TrimSpace(strings.Join(parts, "\n"))
	if isCodexComposerPlaceholder(draft) {
		return true, false
	}
	return true, true
}

func isCodexWorking(look promptLook, screen string) bool {
	return look.status == "working" || screenActiveTurn("codex", screen) || screenWorking("codex", screen)
}

func codexPanelNotClosableError(panel string) *HerdrError {
	if panel != "" {
		return &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(panel)}
	}
	return &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
}

// guardCodexScreen ensures a Codex pane is not sitting in its resume-session
// list or covered by a known panel before any prompt, paste, or Enter.
// Caller must hold lockCodexPane(pane). escLeft bounds total Esc presses across
// initial send and any fallback/retry pastes.
func (h *Herdr) guardCodexScreen(ctx context.Context, pane string, before promptLook, screen string, escLeft *int, allowDismiss, checkDraft bool) (promptLook, string, error) {
	if externalKinds[before.kind] != "codex" {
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
	case codexPanelClosable:
		if !allowDismiss || isCodexWorking(before, screen) {
			return before, screen, codexPanelNotClosableError(panel)
		}
	}

	for escLeft != nil && *escLeft > 0 {
		prev := normalizeCodexPanelScreen(screen)
		if err := h.SendKeys(ctx, pane, "esc"); err != nil {
			return before, screen, err
		}
		*escLeft--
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
		nextKind, nextPanel := detectCodexPanel(screen)
		switch nextKind {
		case codexPanelNone:
			if screenAsks(screen) || codexQueuedAsk(screen) {
				return before, screen, nil
			}
			if checkDraft {
				ready, hasDraft := codexComposerAfterDismiss(screen)
				if !ready {
					return before, screen, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
				}
				if hasDraft {
					return before, screen, &HerdrError{Code: codexDraftPresentCode, Message: codexDraftPresentMessage}
				}
			}
			return before, screen, nil
		case codexPanelResume:
			return before, screen, &HerdrError{Code: codexResumePickerCode, Message: codexResumePickerMessage}
		case codexPanelManual:
			return before, screen, &HerdrError{Code: codexPanelManualCode, Message: codexPanelManualMessage(nextPanel)}
		case codexPanelClosable:
			if isCodexWorking(before, screen) {
				return before, screen, codexPanelNotClosableError(nextPanel)
			}
		}
	}
	return before, screen, &HerdrError{Code: codexPanelOpenCode, Message: codexPanelOpenMessage}
}

// prepareCodexSendLocked reads the live screen, guards/dismisses any Codex
// panel, and checks for blocking questions/approvals. Caller must hold
// lockCodexPane(pane).
func (h *Herdr) prepareCodexSendLocked(ctx context.Context, pane, probe string, escLeft *int, allowDismiss, checkDraft bool) (promptLook, string, bool, error) {
	before, screen, seen := h.lookPrompt(ctx, pane, probe)
	if seen && externalKinds[before.kind] == "codex" {
		var err error
		before, screen, err = h.guardCodexScreen(ctx, pane, before, screen, escLeft, allowDismiss, checkDraft)
		if err != nil {
			return before, screen, seen, err
		}
	}
	if screenAsks(screen) || (!seen && pane != "" && h.ScreenAsks(ctx, pane)) {
		return before, screen, seen, &HerdrError{Code: "agent_blocked", Message: "agent is showing a question"}
	}
	return before, screen, seen, nil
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
