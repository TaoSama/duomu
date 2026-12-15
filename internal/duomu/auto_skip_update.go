package duomu

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	backtickSpanRe      = regexp.MustCompile("`[^`]*`")
	trailingEscSuffixRe = regexp.MustCompile(`\s*(?:\(esc(?:ape)?\)|\[esc(?:ape)?\])$`)
	skipActionDangerRe  = regexp.MustCompile(`\b(?:update now|install now|install update|upgrade now|trust|login|sign in|oauth|exit|quit)\b`)
	skipDescDangerRe    = regexp.MustCompile(`\b(?:exit|quit|update now|install now|install update|upgrade now)\b`)
)

// matchAutoSkipCLIUpdate returns the best skip/defer choice when a is a
// recognized CLI self-update prompt across Codex, Claude Code, and Antigravity
// (agy).
//
// Observed CLI behavior:
//   - Codex: shows an interactive startup modal ("Update available · X → Y" or
//     "Update available!") with "Update now (runs ...)", "Skip", and
//     "Skip until next version".
//   - Claude Code: currently auto-updates in the background and prints
//     non-blocking banners ("Update available ...", "New version available: ..."),
//     so this matcher safely covers any interactive update prompt that uses
//     "Update available" / "New version available" / "Install update" headings
//     while rejecting unrelated "Not now" prompts (cloud/MCP/hooks/plugins).
//   - Antigravity (agy): currently runs a background self-updater with no
//     interactive TUI update modal; safe matching is reserved here for any
//     future numbered or cursor-based update dialog.
//
// Safety invariants (fail-closed):
//  1. Must have a recognized CLI update heading at the active dialog (no
//     intervening non-update heading or user-question footer).
//  2. Must include at least one explicit update/install action choice and zero
//     trust/login choices in the same menu.
//  3. Must match a unique choice in the highest available skip tier:
//     Tier 1: "Skip until next version" / "Skip this version"
//     Tier 2: "Skip" / "Skip for now" / "Skip update"
//     Tier 3: "Not now" / "Remind me later" / "Later"
//     Bare "No", "Cancel", "Exit", or ambiguous ties fail closed so the human
//     confirmation card is preserved.
func matchAutoSkipCLIUpdate(a Approval) (Choice, bool) {
	if len(a.Choices) < 2 {
		return Choice{}, false
	}
	if _, ok := detectCLIUpdateHeading(a); !ok {
		return Choice{}, false
	}
	hasInstallAction := false
	bestTier := 0
	var bestChoice Choice
	tierCount := 0

	for _, c := range a.Choices {
		if isTrustOrLoginChoice(c) {
			return Choice{}, false
		}
		if isUpdateInstallChoice(c) {
			hasInstallAction = true
		}
		tier := cliUpdateSkipTier(c)
		if tier == 0 {
			continue
		}
		if bestTier == 0 || tier < bestTier {
			bestTier = tier
			bestChoice = c
			tierCount = 1
		} else if tier == bestTier {
			tierCount++
		}
	}
	if !hasInstallAction || bestTier == 0 || tierCount != 1 {
		return Choice{}, false
	}
	return bestChoice, true
}

func detectCLIUpdateHeading(a Approval) (string, bool) {
	labels := choiceLabels(a)
	hint := strings.ToLower(a.Hint)
	if strings.HasPrefix(hint, "enter submit") && strings.Contains(hint, "main prompt") ||
		slices.Contains(labels, "Chat about this") && strings.HasPrefix(hint, "enter to select") {
		return "", false
	}
	lines := trimBlank(strings.Split(claudeApprovalCountdown.ReplaceAllString(a.Question, ""), "\n"))
	if len(lines) == 0 {
		return "", false
	}
	bottom := normalizeUpdateHeading(lines[len(lines)-1])
	if isNonUpdateHeading(bottom) || bottom == "choose an option:" {
		return "", false
	}
	for i := len(lines) - 1; i >= 0; i-- {
		norm := normalizeUpdateHeading(lines[i])
		if isNonUpdateHeading(norm) {
			return "", false
		}
		if isCLIUpdateHeading(norm) {
			// Guard against a command approval whose command line mimics an update heading.
			if i > 0 && isCommandHeading(normalizeUpdateHeading(lines[i-1])) {
				return "", false
			}
			return strings.TrimSpace(lines[i]), true
		}
	}
	return "", false
}

func cliUpdateSummary(a Approval) string {
	heading, ok := detectCLIUpdateHeading(a)
	if !ok {
		return ""
	}
	return clip(oneLine(heading), 80)
}

func normalizeUpdateHeading(line string) string {
	s := strings.TrimSpace(line)
	s = strings.TrimLeftFunc(s, func(r rune) bool {
		switch r {
		case ' ', '\t', '✨', '⬆', '↑', '•', '●', 'ℹ', '⚡', '🎉', '🚀', '📦', '⚠', '\uFE0F':
			return true
		}
		return false
	})
	return strings.ToLower(strings.TrimSpace(s))
}

func hasHeadingPrefix(h, prefix string) bool {
	if h == prefix {
		return true
	}
	if !strings.HasPrefix(h, prefix) {
		return false
	}
	rest := h[len(prefix):]
	switch rest[0] {
	case ' ', '!', ':', '-', '(', '?':
		return true
	}
	return strings.HasPrefix(rest, "·") || strings.HasPrefix(rest, "—") || strings.HasPrefix(rest, "–")
}

func isCLIUpdateHeading(h string) bool {
	if h == "" {
		return false
	}
	for _, prefix := range []string{
		"update available",
		"cli update available",
		"codex update available",
		"claude update available",
		"claude code update available",
		"antigravity update available",
		"antigravity cli update available",
		"agy update available",
		"new version available",
		"new cli version available",
		"install update",
		"install cli update",
	} {
		if hasHeadingPrefix(h, prefix) {
			return true
		}
	}
	switch h {
	case "install this update?", "install the update?", "install new version?",
		"update now?", "would you like to update?", "would you like to update now?",
		"would you like to install this update?", "would you like to install the update?",
		"do you want to update?", "do you want to update now?",
		"do you want to install this update?", "do you want to install the update?",
		"update codex?", "update claude?", "update claude code?",
		"update antigravity?", "update agy?":
		return true
	}
	return strings.HasPrefix(h, "a new version ") && strings.Contains(h, "available")
}

func isCommandHeading(h string) bool {
	switch h {
	case "bash command",
		"would you like to run the following command?",
		"would you like to run the following command outside the sandbox?",
		"run command?", "run this command?", "allow this command?":
		return true
	}
	return false
}

func isNonUpdateHeading(h string) bool {
	return isPermissionHeading(h) ||
		h == "hooks need review" ||
		h == "managed settings require approval" ||
		h == "allow administrator elevation?" ||
		h == "allow remote debugging?" ||
		h == "this computer was removed from your devices" ||
		isTrustHeading(h) || isLoginHeading(h)
}

func isTrustOrLoginChoice(c Choice) bool {
	if isTrustChoice(c.Label) {
		return true
	}
	text := strings.ToLower(oneLine(strings.TrimSpace(c.Label)))
	return text == "google oauth" ||
		strings.Contains(text, "trust this folder") ||
		strings.Contains(text, "trust this project") ||
		strings.Contains(text, "trust all") ||
		strings.Contains(text, "google cloud project") ||
		strings.HasPrefix(text, "sign in") ||
		strings.HasPrefix(text, "log in")
}

func isUpdateInstallChoice(c Choice) bool {
	if cliUpdateSkipTier(c) > 0 {
		return false
	}
	text := strings.ToLower(oneLine(strings.TrimSpace(c.Label)))
	if text == "" {
		return false
	}
	// Strip "(runs ...)" details and backtick-quoted install commands before
	// checking framing words so shell commands inside options cannot interfere.
	framing := text
	if idx := strings.Index(framing, "(runs "); idx >= 0 {
		framing = framing[:idx]
	}
	framing = strings.TrimSpace(backtickSpanRe.ReplaceAllString(framing, ""))
	if negativeActionWordRe.MatchString(framing) ||
		strings.Contains(framing, "trust") ||
		strings.Contains(framing, "login") ||
		strings.Contains(framing, "sign in") ||
		strings.Contains(framing, "oauth") ||
		strings.Contains(framing, "mcp") ||
		strings.Contains(framing, "hook") {
		return false
	}
	for _, exact := range []string{
		"update", "upgrade", "install",
		"update now", "upgrade now", "install now",
		"install update", "install the update", "install this update",
		"download and install", "download & install",
		"yes, update", "yes, update now",
		"yes, install", "yes, install update", "yes, install now",
		"yes, upgrade", "yes, upgrade now",
		"立即更新", "现在更新", "安装更新", "立即升级",
	} {
		if text == exact {
			return true
		}
	}
	for _, prefix := range []string{
		"update now ", "update now(", "update to ",
		"update codex", "update claude", "update antigravity", "update agy", "update cli",
		"install update ", "install update(", "install now ", "install v", "install version ",
		"upgrade now ", "upgrade now(", "upgrade to ",
		"upgrade codex", "upgrade claude", "upgrade antigravity", "upgrade agy",
		"download and install ", "download & install ",
		"yes, update ", "yes, install update", "yes, install now", "yes, upgrade ",
	} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func normalizeSkipChoiceLabel(label string) string {
	text := strings.ToLower(oneLine(strings.TrimSpace(label)))
	text = trailingEscSuffixRe.ReplaceAllString(text, "")
	text = strings.TrimRight(strings.TrimSpace(text), ".!")
	return strings.TrimSpace(text)
}

// cliUpdateSkipTier classifies a CLI update choice into skip priority tiers
// (1 highest -> 3 lowest, 0 = not a recognized skip/defer choice).
func cliUpdateSkipTier(c Choice) int {
	text := normalizeSkipChoiceLabel(c.Label)
	if text == "" || skipActionDangerRe.MatchString(text) {
		return 0
	}
	desc := strings.ToLower(oneLine(strings.TrimSpace(c.Desc)))
	if desc != "" && skipDescDangerRe.MatchString(desc) {
		return 0
	}
	switch text {
	case "skip until next version",
		"skip until next release",
		"skip until the next version",
		"skip this version",
		"skip version",
		"ignore this version",
		"no, skip until next version",
		"no, skip this version",
		"don't ask again for this version",
		"do not ask again for this version",
		"跳过直到下个版本",
		"跳过此版本":
		return 1
	case "skip",
		"skip for now",
		"skip now",
		"skip update",
		"skip this update",
		"no, skip",
		"no, skip for now",
		"跳过",
		"跳过更新",
		"暂不升级":
		return 2
	case "not now",
		"no, not now",
		"remind me later",
		"no, remind me later",
		"later",
		"maybe later",
		"ask me later",
		"update later",
		"install later",
		"no, later",
		"稍后再说",
		"以后再说",
		"暂不":
		return 3
	}
	return 0
}

// autoSkipRouterUpdate probes a blocked Router pane (read-only, no unfold) and
// auto-skips recognized CLI update prompts when AutoApproveCommand is enabled.
// A lark-cli command is automated only by its own explicit Collie family grant;
// other command approvals, folder trust, and login remain manual.
func (sp *Super) autoSkipRouterUpdate(ctx context.Context, pane string) {
	if pane == "" {
		return
	}
	now := sp.now()
	sp.mu.Lock()
	if !sp.canScanAutoDialogsLocked() || pane == sp.privateAskPane || sp.answering[pane] || now.Sub(sp.lastAnswer[pane]) < dialogRedraw {
		sp.mu.Unlock()
		return
	}
	prev := sp.lastAutoApprove[pane]
	if prev.probing || prev.inFlight {
		sp.mu.Unlock()
		return
	}
	if sp.lastAutoApprove == nil {
		sp.lastAutoApprove = map[string]autoApproveAttempt{}
	}
	prev.probing = true
	sp.lastAutoApprove[pane] = prev
	sp.mu.Unlock()

	defer func() {
		sp.mu.Lock()
		if cur, ok := sp.lastAutoApprove[pane]; ok && cur.probing {
			cur.probing = false
			if cur.sig == "" && !cur.inFlight && !cur.approved {
				delete(sp.lastAutoApprove, pane)
			} else {
				sp.lastAutoApprove[pane] = cur
			}
		}
		sp.mu.Unlock()
	}()

	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sp.s.herdr.Read(pctx, pane, "detection", "text", 0)
	if err != nil || codexQueuedAsk(res.Text) {
		return
	}
	dlg, visible := visibleApproval(res.Text)
	if !visible {
		return
	}
	choice, ok := matchAutoSkipCLIUpdate(dlg)
	if ok {
		sp.tryAutoDialog(pctx, pane, routerName, nil, dlg, autoDialogMatch{
			Action: autoDialogSkipUpdate,
			Choice: choice,
		})
		return
	}
	match, ok := sp.matchDialogWithGrants(dlg)
	if !ok || match.Action != autoDialogCommandFamily {
		return
	}
	sp.tryAutoDialog(pctx, pane, routerName, nil, dlg, match)
}
