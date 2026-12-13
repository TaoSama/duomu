package collie

import (
	"regexp"
	"strings"
)

// Screen heuristics for worker liveness: they decide whether a pane still
// hosts a live agent TUI when herdr temporarily reports an empty agent.

var (
	activeInterruptRe    = regexp.MustCompile(`(?i)\b(esc|ctrl\+c)\s+to\s+(interrupt|cancel)\b`)
	brailleSpinnerRe     = regexp.MustCompile(`^[⠁-⣿]`)
	activeGlyphSpinnerRe = regexp.MustCompile(`^[✻✽✢✶✳✺✹✸✷◐◓◑◒◔◕]`)
	completedSummaryRe   = regexp.MustCompile(`(?i)\bfor\s+\d+\s*[hms]\b`)
	activeWorkingVerbRe  = regexp.MustCompile(`(?i)\b(working|thinking|pondering|running|interrupting|connecting|loading|compacting|searching|reading|writing|editing|executing|fetching)\b`)
	idlePromptLineRe     = regexp.MustCompile(`(?i)^\s*[❯›>](?:\s*$|\s+(?:try\s+|ask\s+|type\s+|message\s+|what\s+|describe\s+|enter\s+|resend\s+|auto mode:))`)
	idleFooterLineRe     = regexp.MustCompile(`(?i)\?\s*for shortcuts\b|\bshift\+tab to cycle\b|⏎\s*send\b|\bbypass permissions on\b|\baccept edits on\b|\bplan mode on\b|\bauto mode on\b|\b\d{1,3}%\s+context\s+left\b|[·•|]\s*\d{1,3}%\s+left\b`)
	gcActiveFooterRe     = regexp.MustCompile(`(?i)\b(background|sub-?agent|task|shell|job)s?\b.*\b(running|active|pending)\b|\b(running|active|pending)\b.*\b(background|sub-?agent|task|shell|job)s?\b`)
	bareShellLineRe      = regexp.MustCompile(`(?i)(?:^[\w.-]+@[\w.-]+:[^$%#\n]*[$%#]\s*$|^[$%#]\s*$|\bcommand not found\b|\bsuspended\s+\(tty\b)`)
)

var shellNamesSet = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "fish": true,
	"dash": true, "ksh": true, "tcsh": true, "csh": true,
	"mksh": true, "nu": true, "elvish": true, "xonsh": true,
	"pwsh": true, "powershell": true, "cmd": true,
	"login": true, "tmux": true,
}

// bottomNonEmptyLines returns up to n trimmed, non-rule lines from the bottom
// of a screen.
func bottomNonEmptyLines(screen string, n int) []string {
	raw := strings.Split(screen, "\n")
	out := make([]string, 0, n)
	for i := len(raw) - 1; i >= 0 && len(out) < n; i-- {
		l := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw[i]), "│┃|"))
		if l == "" || strings.Trim(l, "─━═╭╮╰╯┌┐└┘╌┄┈ ") == "" {
			continue
		}
		out = append(out, l)
	}
	return out
}

// hasWorkingSpinnerTitle reports whether a terminal title starts with an
// animated working spinner (e.g. Braille frames left behind in OSC title).
// Static idle glyphs such as Claude's "✳" are intentionally excluded.
func hasWorkingSpinnerTitle(title string) bool {
	for _, r := range strings.TrimSpace(title) {
		if (r >= 0x2801 && r <= 0x28ff) || (r >= 0x25d0 && r <= 0x25d5) {
			return true
		}
		return false
	}
	return false
}

// screenLooksActivelyWorking reports whether the bottom area of a detection
// screen displays a live working/interrupt cue, rather than finished output,
// a static completed-turn summary such as "✻ Worked for 12s", or an approval
// dialog whose footer says "Esc to cancel".
func screenLooksActivelyWorking(screen string) bool {
	matched := false
	for _, l := range bottomNonEmptyLines(screen, 12) {
		if activeInterruptRe.MatchString(l) || brailleSpinnerRe.MatchString(l) {
			matched = true
			break
		}
		if activeGlyphSpinnerRe.MatchString(l) {
			if completedSummaryRe.MatchString(l) &&
				!strings.Contains(l, "…") &&
				!strings.Contains(l, "...") &&
				!strings.Contains(l, "↓") {
				continue
			}
			matched = true
			break
		}
		if strings.HasPrefix(l, "•") || strings.HasPrefix(l, "·") || strings.HasPrefix(l, "*") {
			if _, meta := splitCounters(l); meta != "" {
				matched = true
				break
			}
			if activeWorkingVerbRe.MatchString(l) && (strings.Contains(l, "…") || strings.Contains(l, "...")) {
				matched = true
				break
			}
		}
	}
	if !matched {
		return false
	}
	return !screenAsks(screen)
}

// screenHasActiveWork reports whether the screen bottom shows a background
// task, a pending dialog, or an active-work footer.
func screenHasActiveWork(screen string) bool {
	if hasBackground(screen) || screenAsks(screen) {
		return true
	}
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 5; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			seen++
			if gcActiveFooterRe.MatchString(l) {
				return true
			}
		}
	}
	return false
}

// screenHasAgentUI checks for unmistakable live agent TUI cues at the bottom
// of a pane's screen.
func screenHasAgentUI(screen string) (bool, string) {
	if strings.TrimSpace(screen) == "" {
		return false, ""
	}
	if screenLooksActivelyWorking(screen) {
		return true, "pane.screen:working"
	}
	if screenHasActiveWork(screen) {
		return true, "pane.screen:active"
	}
	for _, l := range bottomNonEmptyLines(screen, 8) {
		if idleFooterLineRe.MatchString(l) || idlePromptLineRe.MatchString(l) {
			return true, "pane.screen:footer"
		}
	}
	return false, ""
}

// screenLooksLikeBareShell reports whether a pane's screen bottom has returned
// to an ordinary shell prompt (or shell fatal error) with no live agent UI.
func screenLooksLikeBareShell(screen string) bool {
	if strings.TrimSpace(screen) == "" {
		return false
	}
	if ok, _ := screenHasAgentUI(screen); ok {
		return false
	}
	for _, l := range bottomNonEmptyLines(screen, 3) {
		if bareShellLineRe.MatchString(l) {
			return true
		}
		// Powerline/p10k shell prompts frequently use private-use glyphs
		// alongside shell exit markers or directory segments.
		if strings.ContainsAny(l, "") &&
			(strings.Contains(l, "✘") || strings.Contains(l, "/") || strings.Contains(l, "~")) {
			return true
		}
	}
	return false
}
