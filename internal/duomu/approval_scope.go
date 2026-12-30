package duomu

import (
	"regexp"
	"strings"
)

var (
	approvalWorkingLineRe      = regexp.MustCompile(`(?i)^\s*[•●]\s+Working\s*\([^\n]*(?:esc to interrupt|•|\d+[smh])`)
	approvalQuestionProgressRe = regexp.MustCompile(`(?i)^\s*Question\s+\d+\s*/\s*\d+(?:\b|:|$)`)
	approvalLocalizedHintRe    = regexp.MustCompile(`(?i)(?:(?:enter|esc|tab)\b|↑|↓|←|→).*(?:确认|取消|选择|切换|继续|返回|跳过|关闭|提交|修改|导航)`)
	approvalStatusFooterRe     = regexp.MustCompile(`(?i)(?:^esc to (?:cancel|interrupt)\b|⚠\s*\d+\s+warnings?|\bf2 to view\b|\bweekly\s+\d+%\s+left\b|\b\d+%\s+left\b.*·|^[⏸⏵])`)
)

// approvalDialogScope isolates the current dialog from earlier history on the
// same screen before scanning for options or question text. bounded reports
// whether an explicit dialog start was found; explicitBoundary reports whether
// that boundary already excluded prior tool output (so approvalQuestion must
// not cut again on summary-like prose inside the dialog body).
func approvalDialogScope(lines []string, rules []approvalRule) ([]string, []approvalRule, bool, bool) {
	floor, bounded, explicitBoundary := 0, false, false
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "• Queued follow-up inputs" || approvalWorkingLineRe.MatchString(lines[i]) {
			floor, bounded, explicitBoundary = i+1, true, true
			break
		}
		if strings.HasPrefix(trimmed, "Welcome to Codex") {
			floor, bounded, explicitBoundary = i, true, true
			break
		}
		if approvalQuestionProgressRe.MatchString(lines[i]) &&
			!numberedRe.MatchString(lines[i]) && !cursorRe.MatchString(lines[i]) {
			floor, bounded, explicitBoundary = i, true, true
			break
		}
		if approvalTabLineRe.MatchString(lines[i]) {
			tabStart := i
			for tabStart > 0 && approvalTabLineRe.MatchString(lines[tabStart-1]) {
				tabStart--
			}
			floor, bounded, explicitBoundary = tabStart, true, true
			break
		}
	}
	if !bounded {
		for i := range lines {
			// The first heading: a later one may be quoted by the command itself.
			if approvalHeadingRe.MatchString(lines[i]) &&
				!numberedRe.MatchString(lines[i]) && !cursorRe.MatchString(lines[i]) {
				floor, bounded = i, true
				for j := len(rules) - 1; j >= 0; j-- {
					if rules[j].idx <= i {
						floor = rules[j].idx
						break
					}
				}
				break
			}
		}
	}
	if floor == 0 {
		return lines, rules, bounded, explicitBoundary
	}
	var scopedRules []approvalRule
	for _, r := range rules {
		if r.idx >= floor {
			scopedRules = append(scopedRules, approvalRule{idx: r.idx - floor, title: r.title})
		}
	}
	return lines[floor:], scopedRules, bounded, explicitBoundary
}

func isApprovalFooterLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	return agyDialogFooterRe.MatchString(trimmed) ||
		approvalStatusFooterRe.MatchString(trimmed) ||
		claudeApprovalCountdown.MatchString(line)
}

func approvalEndsWithQuestion(s string) bool {
	return strings.HasSuffix(s, "?") || strings.HasSuffix(s, "？")
}

// approvalPostMenuStart returns the index of the first line below a candidate
// menu that belongs to a newer prompt or unrelated text rather than the menu's
// own continuation, key hints, or CLI status footer.
func approvalPostMenuStart(lines []string, end int, numbered bool, width int) int {
	endIndent := approvalIndent(lines[end])
	sawBlank := false
	inOptionCont := true
	prevWasHint := false
	prevWasFooter := false
	for i := end + 1; i < len(lines); i++ {
		l := lines[i]
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			sawBlank = true
			inOptionCont = false
			prevWasHint = false
			prevWasFooter = false
			continue
		}
		if idleRe.MatchString(l) {
			inOptionCont = false
			prevWasHint = false
			prevWasFooter = true
			continue
		}
		if hintRe.MatchString(l) || approvalLocalizedHintRe.MatchString(l) {
			inOptionCont = false
			prevWasHint = true
			prevWasFooter = false
			continue
		}
		if isApprovalFooterLine(l) {
			inOptionCont = false
			prevWasHint = false
			prevWasFooter = true
			continue
		}
		words := strings.Fields(l)
		wrappedFromPrev := i > 0 && lines[i-1] != "" && len(words) > 0 &&
			cells(lines[i-1])+1+cells(words[0]) > width
		if prevWasHint && !approvalEndsWithQuestion(trimmed) &&
			(wrappedFromPrev || approvalIndent(l) > approvalIndent(lines[i-1])) {
			continue
		}
		if prevWasFooter && !approvalEndsWithQuestion(trimmed) &&
			(wrappedFromPrev || approvalIndent(l) > approvalIndent(lines[i-1]) ||
				strings.HasSuffix(strings.TrimSpace(lines[i-1]), "·")) {
			continue
		}
		if inOptionCont && !sawBlank && !approvalEndsWithQuestion(trimmed) &&
			(approvalIndent(l) > endIndent || wrappedFromPrev) {
			continue
		}
		if !numbered && !sawBlank && isApprovalToolOutputLine(l) {
			inOptionCont = false
			continue
		}
		return i
	}
	return -1
}

func approvalQuestionTail(lines []string) string {
	var keep []string
	for _, l := range trimBlank(lines) {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			if len(keep) > 0 && keep[len(keep)-1] != "" {
				keep = append(keep, "")
			}
			continue
		}
		if hintRe.MatchString(l) || approvalLocalizedHintRe.MatchString(l) || isApprovalFooterLine(l) {
			continue
		}
		keep = append(keep, l)
	}
	if len(keep) == 0 {
		return strings.Join(tailSlice(trimBlank(lines), 6), "\n")
	}
	return strings.Join(tailSlice(trimBlank(keep), 6), "\n")
}
