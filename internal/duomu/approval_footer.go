package duomu

import (
	"regexp"
	"strings"
)

type approvalStatusSegKind int

const (
	statusSegUnknown approvalStatusSegKind = iota
	statusSegStandalone
	statusSegMultiOnly
	statusSegMode
	statusSegEffort
	statusSegModel
)

var (
	// Whitelisted whole-line proxy authentication status formats observed in
	// CLI output below dialogs. Must match the entire line; prose or questions
	// mentioning HTTP 407 are never accepted.
	approvalProxyFooterRe = regexp.MustCompile(`(?i)^(?:(?:api\s+)?error:\s*)?(?:(?:http(?:/\d(?:\.\d)?)?\s+)?407\s+proxy\s+authentication\s+required|proxy\s+authentication\s+required(?:\s*\(\s*(?:http(?:/\d(?:\.\d)?)?\s+)?407\s*\))?)(?:\s+via\s+https?://(?:[^\s/@?？]+@)?[a-z0-9._\[\]-]+(?::\d{1,5})?(?:/[^\s?？]*)?)?\.?$`)

	// Explicit continuation prefixes allowed to extend an already-complete
	// footer line when wrapped onto a following line.
	approvalFooterViaContRe       = regexp.MustCompile(`(?i)^via\s+https?://`)
	approvalFooterProxyCodeContRe = regexp.MustCompile(`(?i)^\(\s*(?:http(?:/\d(?:\.\d)?)?\s+)?407\s*\)\.?$`)

	approvalStatusBarSplitRe = regexp.MustCompile(`\s*·\s*|\s{2,}`)

	// Whitelisted standalone status bar segments from Claude Code, Codex, and
	// Antigravity terminal captures. Every segment is full-string anchored.
	approvalStatusStandaloneSegRe = regexp.MustCompile(`(?i)^(?:` +
		`esc\s+to\s+(?:cancel|interrupt)|` +
		`\?\s*for\s+shortcuts|` +
		`←\s*for\s+agents|` +
		`f2\s+to\s+view|` +
		`⚠\x{FE0F}?\s*\d+\s+warnings?|` +
		`context\s+\d+(?:\.\d+)?%\s+used|` +
		`weekly\s+\d+(?:\.\d+)?%\s+left|` +
		`\d+(?:\.\d+)?%\s+left|` +
		`⏎\s*send|` +
		`shift\+tab\s+to\s+cycle|` +
		`\d+\s+background\s+(?:terminals?|tasks?)\s+running|` +
		`[⏸⏵]+\s*(?:auto\s+mode|bypass\s+permissions|accept\s+edits|plan\s+mode|manual\s+mode)\s+on(?:\s*\(shift\+tab\s+to\s+cycle\))?` +
		`)$`)

	// Segments that only belong inside a multi-segment CLI status bar (never as
	// an isolated single line, and numeric metrics require explicit digits+units).
	approvalStatusMultiOnlySegRe = regexp.MustCompile(`(?i)^(?:` +
		`\d+(?:\.\d+)?[kmg]\s+used|` +
		`\d+(?:\.\d+)?[kmg]\s+window|` +
		`\d+\s+subagent(?:\(s\)|s?)|` +
		`\d+\s+(?:shells?|background\s+(?:terminals?|tasks?))|` +
		`/ps\s+to\s+view|` +
		`/stop\s+to\s+close|` +
		`↓\s+to\s+manage` +
		`)$`)

	approvalStatusModeSegRe   = regexp.MustCompile(`(?i)^(?:auto|plan|normal|bypass|accept-edits|自动|规划|普通|跳过|手动)$`)
	approvalStatusEffortSegRe = regexp.MustCompile(`(?i)^(?:minimal|low|medium|high|xhigh|max|思考\s*(?:极低|低|中|高|极高|最大))$`)
	approvalStatusModelSegRe  = regexp.MustCompile(`(?i)^(?:(?:claude\s+)?(?:opus|sonnet|haiku)|gemini|gpt-[\d.]+|o[134](?:-(?:mini|pro|high))?|codex(?:-mini)?)(?:\s+(?:[0-9]+(?:\.[0-9]+)?|pro|flash|lite|mini|nano|max|ultra|fast|low|medium|high|xhigh|minimal|turbo|thinking|preview|latest|exp|neon|carbon|helium|hydrogen|argon|astra|sol|spark|codex|orchestrator)){0,5}$`)
)

func classifyApprovalStatusSeg(seg string) approvalStatusSegKind {
	switch {
	case approvalStatusStandaloneSegRe.MatchString(seg):
		return statusSegStandalone
	case approvalStatusMultiOnlySegRe.MatchString(seg):
		return statusSegMultiOnly
	case approvalStatusModeSegRe.MatchString(seg):
		return statusSegMode
	case approvalStatusEffortSegRe.MatchString(seg):
		return statusSegEffort
	case approvalStatusModelSegRe.MatchString(seg):
		return statusSegModel
	default:
		return statusSegUnknown
	}
}

func isWhitelistedCLIStatusBar(trimmed string) bool {
	if trimmed == "" || cells(trimmed) > 200 {
		return false
	}
	if strings.HasPrefix(trimmed, "·") || strings.HasSuffix(trimmed, "·") ||
		strings.HasPrefix(trimmed, "•") || strings.HasSuffix(trimmed, "•") ||
		strings.HasPrefix(trimmed, "|") || strings.HasSuffix(trimmed, "|") {
		return false
	}
	parts := approvalStatusBarSplitRe.Split(trimmed, -1)
	if len(parts) == 0 {
		return false
	}
	var standalone, mode, effort, model int
	for _, raw := range parts {
		seg := strings.TrimSpace(raw)
		if seg == "" {
			return false
		}
		switch classifyApprovalStatusSeg(seg) {
		case statusSegStandalone:
			standalone++
		case statusSegMultiOnly:
		case statusSegMode:
			mode++
		case statusSegEffort:
			effort++
		case statusSegModel:
			model++
		default:
			return false
		}
	}
	if len(parts) == 1 {
		return standalone == 1
	}
	if standalone > 0 {
		return true
	}
	return model > 0 && (mode > 0 || effort > 0)
}

func isWhitelistedApprovalFooterLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || approvalEndsWithQuestion(trimmed) ||
		strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") {
		return false
	}
	if loc := claudeApprovalCountdown.FindStringIndex(line); loc != nil && loc[0] == 0 && loc[1] == len(line) {
		return true
	}
	if approvalProxyFooterRe.MatchString(trimmed) {
		return true
	}
	return isWhitelistedCLIStatusBar(trimmed)
}

func isExplicitFooterContinuationStart(trimmed string) bool {
	return strings.HasPrefix(trimmed, "·") ||
		approvalFooterViaContRe.MatchString(trimmed) ||
		approvalFooterProxyCodeContRe.MatchString(trimmed)
}

// approvalFooterSpan returns how many consecutive non-blank lines starting at
// idx (1..3) form a single complete whitelisted CLI status or proxy footer.
// Questions, colon-ending prompts, and any unknown text always return 0 so
// stale choices above them are dropped rather than left clickable.
func approvalFooterSpan(lines []string, idx int) int {
	if idx < 0 || idx >= len(lines) {
		return 0
	}
	first := strings.TrimSpace(lines[idx])
	if first == "" || approvalEndsWithQuestion(first) ||
		strings.HasSuffix(first, ":") || strings.HasSuffix(first, "：") {
		return 0
	}
	singleOK := isWhitelistedApprovalFooterLine(lines[idx])
	for span := 3; span >= 2; span-- {
		if idx+span > len(lines) {
			continue
		}
		parts := make([]string, 0, span)
		validRun := true
		for k := 0; k < span; k++ {
			raw := lines[idx+k]
			t := strings.TrimSpace(raw)
			if t == "" || approvalEndsWithQuestion(t) ||
				strings.HasSuffix(t, ":") || strings.HasSuffix(t, "：") ||
				(k > 0 && isStandaloneApprovalHintLine(raw)) ||
				(k > 0 && idleRe.MatchString(raw)) ||
				(k > 0 && claudeCountdownSpan(lines, idx+k) > 0) {
				validRun = false
				break
			}
			parts = append(parts, t)
		}
		if !validRun {
			continue
		}
		if singleOK && !isExplicitFooterContinuationStart(parts[1]) {
			continue
		}
		if isWhitelistedApprovalFooterLine(strings.Join(parts, " ")) {
			return span
		}
	}
	if singleOK {
		return 1
	}
	return 0
}
