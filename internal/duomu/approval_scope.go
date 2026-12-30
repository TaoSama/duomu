package duomu

import (
	"regexp"
	"strings"
)

var (
	approvalWorkingLineRe         = regexp.MustCompile(`(?i)^\s*[•●]\s+Working\s*\([^\n]*(?:esc to interrupt|•|\d+[smh])`)
	approvalCodexQuestionHeaderRe = regexp.MustCompile(`(?i)^\s{0,2}Question\s+\d+\s*/\s*\d+(?:\s*\(\s*\d+\s+unanswered\s*\))?\s*$`)
	approvalAgyQuestionHeaderRe   = regexp.MustCompile(`(?i)^\s{0,2}Question\s+\d+\s*/\s*\d+\s*:\s*\S`)
	approvalCodexFooterRe         = regexp.MustCompile(`(?i)(?:\benter\s+(?:to\s+)?submit\b|[⌃^]\]\s*skip\b|(?:⇧|shift\+)→\s*main prompt\b|(?:⇧|shift\+)←\s*to answer\b|enter\s*提交|[⌃^]\]\s*跳过|主输入框)`)
	approvalCommandFooterRe       = regexp.MustCompile(`(?i)(?:^\s*(?:Do you want to proceed\??|Run this command\??)\s*$|\btab to amend\b|\bpress enter to confirm or esc to cancel\b|\bctrl\+e to explain\b|\bctrl\+g edit/expand command\b)`)
	approvalHintSplitRe           = regexp.MustCompile(`\s*[·•|,，]\s*|\s{2,}`)
	approvalEnglishHintSegRe      = regexp.MustCompile(`(?i)^(?:(?:press\s+)?(?:enter|return|esc|escape|tab|space|shift\+tab|shift\+[←→↑↓]|ctrl\+[a-z0-9]|[⌃^]\]|⇧[←→↑↓]|[↑↓←→⇧](?:/[↑↓←→])*|y/n)\s+(?:to\s+)?(?:confirm|cancel|select(?:\s+reasoning\s+effort)?|navigate|continue|back|go\s+back|skip|close|review|amend|dismiss|submit|toggle|explain|save|quit|retry|interrupt|disable|main\s+prompt|edit/expand(?:\s+command)?)(?:,?\s+or\s+(?:press\s+)?(?:enter|return|esc|escape|ctrl\+c|tab)\s+(?:to\s+)?(?:confirm|cancel|skip|back|go\s+back|quit|close|dismiss|interrupt|disable))?\.?|f\s+full\s+diff)$`)
	approvalChineseHintSegRe      = regexp.MustCompile(`(?i)^(?:(?:按\s*)?(?:enter|return|esc|escape|tab|space|shift\+[←→↑↓]|[⌃^]\]|⇧[←→↑↓]|[↑↓←→⇧](?:/[↑↓←→])*|回车|空格|方向键|上下键)\s*(?:确认|取消|选择|切换|继续|返回|跳过|关闭|提交|修改|导航|主输入框)|(?:确认|取消|选择|切换|继续|返回|跳过|关闭|提交|修改|导航)\s*[（(]\s*(?:enter|return|esc|escape|tab|space|⇧[←→↑↓]|[↑↓←→⇧](?:/[↑↓←→])*|回车|空格)\s*[）)])$`)
	approvalStatusFooterRe        = regexp.MustCompile(`(?i)(?:^esc to (?:cancel|interrupt)\b|⚠\s*\d+\s+warnings?|\bf2 to view\b|\bweekly\s+\d+%\s+left\b|\b\d+%\s+left\b.*·|^[⏸⏵])`)
	approvalProxyFooterRe         = regexp.MustCompile(`(?i)^(?:(?:api\s+)?error:\s*)?(?:(?:http(?:/\d(?:\.\d)?)?\s+)?407\s+proxy\s+authentication\s+required|proxy\s+authentication\s+required(?:\s*\(\s*(?:http(?:/\d(?:\.\d)?)?\s+)?407\s*\))?)\.?$`)
	approvalStatusSegRe           = regexp.MustCompile(`(?i)^(?:(?:auto|plan|normal|bypass|自动|规划|普通|跳过)|(?:minimal|low|medium|high|xhigh|max)|思考\s*(?:极低|低|中|高|极高|最大)|context\s+\S+\s+used|\S+\s+used|used|\S+\s+window|weekly\s+\d+%\s+left|\d+%\s+left|\?\s*for\s+shortcuts|←\s*for\s+agents|f2\s+to\s+view|⚠\s*\d+\s+warnings?|esc\s+to\s+(?:cancel|interrupt)|shift\+tab\s+to\s+cycle|⏎\s*send)$`)
	approvalFreeformPlaceholderRe = regexp.MustCompile(`(?i)^(?:type your answer|enter your answer|请输入你的回答)`)
)

// isStandaloneApprovalHintLine reports whether line consists solely of CLI
// key-hint segments (e.g. "Enter to confirm · Esc to cancel" or "Esc 取消").
// Natural-language questions or prose that happen to mention key names return
// false so stale menus above them are never kept.
func isStandaloneApprovalHintLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || cells(trimmed) > 120 || approvalRunningBarRe.MatchString(line) {
		return false
	}
	if approvalEndsWithQuestion(trimmed) ||
		strings.HasSuffix(trimmed, "。") || strings.HasSuffix(trimmed, "！") ||
		strings.HasSuffix(trimmed, "!") || strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") {
		return false
	}
	// Strip a trailing separator when a hint bar wraps onto the next line.
	body := strings.TrimSpace(strings.TrimRight(trimmed, "·•|,，"))
	if body == "" {
		return false
	}
	parts := approvalHintSplitRe.Split(body, -1)
	matched := 0
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if matched > 0 {
			low := strings.ToLower(p)
			if strings.HasPrefix(low, "or ") {
				p = strings.TrimSpace(p[3:])
			}
		}
		if !approvalEnglishHintSegRe.MatchString(p) && !approvalChineseHintSegRe.MatchString(p) {
			return false
		}
		matched++
	}
	return matched > 0
}

func isApprovalCommandHeading(line string) bool {
	return approvalHeadingRe.MatchString(line) && !numberedRe.MatchString(line) && !cursorRe.MatchString(line)
}

func isApprovalQuestionHeader(line string) bool {
	if numberedRe.MatchString(line) || cursorRe.MatchString(line) {
		return false
	}
	return approvalCodexQuestionHeaderRe.MatchString(line) || approvalAgyQuestionHeaderRe.MatchString(line)
}

func approvalTailNonEmpty(lines []string, n int) []string {
	var out []string
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		out = append(out, lines[i])
	}
	return out
}

func hasCodexQuestionFooter(lines []string) bool {
	for _, l := range approvalTailNonEmpty(lines, 6) {
		if approvalCodexFooterRe.MatchString(l) {
			return true
		}
	}
	return false
}

func hasMultiSelectFooter(lines []string) bool {
	for _, l := range approvalTailNonEmpty(lines, 6) {
		if strings.Contains(l, " · space Toggle · ") {
			return true
		}
	}
	return false
}

func hasCommandPromptFooter(lines []string) bool {
	for _, l := range approvalTailNonEmpty(lines, 8) {
		if approvalCommandFooterRe.MatchString(l) {
			return true
		}
	}
	return false
}

func approvalHasRuleAt(rules []approvalRule, idx int) bool {
	for _, r := range rules {
		if r.idx == idx {
			return true
		}
	}
	return false
}

func lastApprovalRuleAtOrBefore(rules []approvalRule, idx int) (approvalRule, bool) {
	for j := len(rules) - 1; j >= 0; j-- {
		if rules[j].idx <= idx {
			return rules[j], true
		}
	}
	return approvalRule{}, false
}

func isApprovalBlockStart(lines []string, rules []approvalRule, idx int) bool {
	if idx == 0 || approvalHasRuleAt(rules, idx) {
		return true
	}
	prev := strings.TrimSpace(lines[idx-1])
	return prev == "" || prev == "• Queued follow-up inputs" || approvalWorkingLineRe.MatchString(lines[idx-1])
}

func hasCommandHeadingInRange(lines []string, from, to int) bool {
	for i := max(0, from); i < min(to, len(lines)); i++ {
		if isApprovalCommandHeading(lines[i]) {
			return true
		}
	}
	return false
}

func hasProtectedDialogAbove(lines []string, rules []approvalRule, idx int) bool {
	if hasCommandHeadingInRange(lines, 0, idx) {
		return true
	}
	if r, ok := lastApprovalRuleAtOrBefore(rules, idx); ok {
		return len(trimBlank(lines[r.idx:idx])) > 0
	}
	return false
}

func findCommandHeadingScope(lines []string, rules []approvalRule) (int, bool) {
	for i := range lines {
		// The first heading: a later one may be quoted by the command itself.
		if !isApprovalCommandHeading(lines[i]) {
			continue
		}
		floor := i
		if r, ok := lastApprovalRuleAtOrBefore(rules, i); ok && len(trimBlank(lines[r.idx:i])) == 0 {
			floor = r.idx
		}
		return floor, true
	}
	return 0, false
}

func sliceApprovalScope(lines []string, rules []approvalRule, floor int, bounded, explicitBoundary bool) ([]string, []approvalRule, bool, bool) {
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

// approvalDialogScope isolates the current dialog from earlier history on the
// same screen before scanning for options or question text. Recognized command
// approval dialogs are protected first so heredocs or quoted code containing
// question headers or prompt chrome cannot truncate the command being approved.
// bounded reports whether an explicit dialog start was found; explicitBoundary
// reports whether that boundary already excluded prior tool output (so
// approvalQuestion must not cut again on summary-like prose inside the body).
func approvalDialogScope(lines []string, rules []approvalRule) ([]string, []approvalRule, bool, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "• Queued follow-up inputs" && approvalIndent(lines[i]) == 0 {
			if hasCommandPromptFooter(lines[i+1:]) ||
				((hasProtectedDialogAbove(lines, rules, i) || !isApprovalBlockStart(lines, rules, i)) && !hasCodexQuestionFooter(lines[i+1:])) {
				continue
			}
			return sliceApprovalScope(lines, rules, i+1, true, true)
		}
		if approvalWorkingLineRe.MatchString(lines[i]) && approvalIndent(lines[i]) == 0 {
			if hasCommandPromptFooter(lines[i+1:]) ||
				((hasProtectedDialogAbove(lines, rules, i) || !isApprovalBlockStart(lines, rules, i)) && !hasCodexQuestionFooter(lines[i+1:])) {
				continue
			}
			return sliceApprovalScope(lines, rules, i+1, true, true)
		}
		if approvalTabLineRe.MatchString(lines[i]) {
			tabStart := i
			for tabStart > 0 && approvalTabLineRe.MatchString(lines[tabStart-1]) {
				tabStart--
			}
			if !isApprovalBlockStart(lines, rules, tabStart) || approvalIndent(lines[tabStart]) > 2 {
				i = tabStart
				continue
			}
			ruleFloor := 0
			if r, ok := lastApprovalRuleAtOrBefore(rules, tabStart); ok {
				ruleFloor = r.idx
			}
			if hasCommandHeadingInRange(lines, ruleFloor, tabStart) || hasCommandPromptFooter(lines[i+1:]) {
				i = tabStart
				continue
			}
			return sliceApprovalScope(lines, rules, tabStart, true, true)
		}
		if strings.HasPrefix(trimmed, "Welcome to Codex") && approvalIndent(lines[i]) == 0 {
			if hasProtectedDialogAbove(lines, rules, i) || hasCommandPromptFooter(lines[i+1:]) {
				continue
			}
			return sliceApprovalScope(lines, rules, i, true, true)
		}
	}

	if floor, ok := findCommandHeadingScope(lines, rules); ok {
		return sliceApprovalScope(lines, rules, floor, true, false)
	}

	for i := len(lines) - 1; i >= 0; i-- {
		if !isApprovalQuestionHeader(lines[i]) || !isApprovalBlockStart(lines, rules, i) {
			continue
		}
		if hasCommandPromptFooter(lines[i+1:]) {
			continue
		}
		if r, ok := lastApprovalRuleAtOrBefore(rules, i); ok {
			above := trimBlank(lines[r.idx:i])
			if len(above) > 0 && !isApprovalQuestionHeader(above[0]) && !strings.EqualFold(strings.TrimSpace(above[0]), "Question") {
				continue
			}
		}
		hasPriorQuestion := false
		for j := 0; j < i; j++ {
			if isApprovalQuestionHeader(lines[j]) && isApprovalBlockStart(lines, rules, j) {
				hasPriorQuestion = true
				break
			}
		}
		if i == 0 || hasPriorQuestion || hasCodexQuestionFooter(lines[i+1:]) || hasMultiSelectFooter(lines[i+1:]) {
			return sliceApprovalScope(lines, rules, i, true, true)
		}
	}

	return lines, rules, false, false
}

func isApprovalFooterLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || approvalEndsWithQuestion(trimmed) ||
		strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") {
		return false
	}
	return agyDialogFooterRe.MatchString(trimmed) ||
		approvalStatusFooterRe.MatchString(trimmed) ||
		claudeApprovalCountdown.MatchString(line) ||
		approvalProxyFooterRe.MatchString(trimmed)
}

func isApprovalFooterContinuation(prev, cur string) bool {
	prev = strings.TrimSpace(prev)
	cur = strings.TrimSpace(cur)
	if prev == "" || cur == "" || approvalEndsWithQuestion(cur) ||
		strings.HasSuffix(cur, ":") || strings.HasSuffix(cur, "：") ||
		strings.HasSuffix(cur, "。") || strings.HasSuffix(cur, "！") || strings.HasSuffix(cur, "!") {
		return false
	}
	joined := prev + " " + cur
	if approvalProxyFooterRe.MatchString(joined) {
		return true
	}
	if approvalProxyFooterRe.MatchString(prev) {
		return false
	}
	if !agyDialogFooterRe.MatchString(prev) && !approvalStatusFooterRe.MatchString(prev) {
		return false
	}
	body := strings.TrimSpace(strings.TrimRight(cur, "·•|"))
	if body == "" {
		return false
	}
	parts := approvalHintSplitRe.Split(body, -1)
	matched := 0
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !approvalStatusSegRe.MatchString(p) {
			return false
		}
		matched++
	}
	return matched > 0 && (agyDialogFooterRe.MatchString(joined) || approvalStatusFooterRe.MatchString(joined))
}

func claudeCountdownSpan(lines []string, idx int) int {
	for span := 1; span <= 3 && idx+span <= len(lines); span++ {
		if strings.TrimSpace(lines[idx+span-1]) == "" {
			break
		}
		if claudeApprovalCountdown.MatchString(strings.Join(lines[idx:idx+span], "\n")) {
			return span
		}
	}
	return 0
}

func approvalEndsWithQuestion(s string) bool {
	return strings.HasSuffix(s, "?") || strings.HasSuffix(s, "？")
}

func firstWrapUnit(s string) (unitCells int, needsSpace bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return 0, false
	}
	for idx, r := range trimmed {
		if idx == 0 && cells(string(r)) == 2 {
			return 2, false
		}
		if idx > 0 && (r == ' ' || r == '\t' || cells(string(r)) == 2) {
			return cells(trimmed[:idx]), true
		}
	}
	return cells(trimmed), true
}

func wrappedFromPrevLine(prev, cur string, width int) bool {
	if strings.TrimSpace(prev) == "" || strings.TrimSpace(cur) == "" || width <= 0 {
		return false
	}
	unit, needsSpace := firstWrapUnit(cur)
	if unit == 0 {
		return false
	}
	gap := 0
	if needsSpace {
		gap = 1
	}
	return cells(prev)+gap+unit > width
}

func numberedOptionTextIndent(line string) int {
	loc := numberedRe.FindStringSubmatchIndex(line)
	if len(loc) < 8 || loc[6] < 0 {
		return approvalIndent(line) + 3
	}
	return cells(line[:loc[6]])
}

// trimOptionBaseIndent strips at most baseIndent leading spaces (the column
// where the option's own label begins) while preserving any deeper indentation
// and internal spacing verbatim.
func trimOptionBaseIndent(line string, baseIndent int) string {
	s := strings.TrimRight(line, " ")
	strip := min(approvalIndent(s), max(0, baseIndent))
	return s[strip:]
}

// extendNumberedLastChoice advances end across continuation or description
// lines belonging to the final numbered choice so they are kept verbatim in
// Choice.Desc and included in dialog signatures without guessing wrap merges.
func extendNumberedLastChoice(lines []string, end, width int) int {
	textIndent := numberedOptionTextIndent(lines[end])
	curEnd := end
	for j := end + 1; j < len(lines); j++ {
		l := lines[j]
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || numberedRe.MatchString(l) || cursorRe.MatchString(l) ||
			isStandaloneApprovalHintLine(l) || idleRe.MatchString(l) ||
			isApprovalFooterLine(l) || claudeCountdownSpan(lines, j) > 0 ||
			isApprovalToolOutputLine(l) || isApprovalCommandHeading(l) ||
			isApprovalQuestionHeader(l) || approvalTabLineRe.MatchString(l) ||
			approvalWorkingLineRe.MatchString(l) || trimmed == "• Queued follow-up inputs" ||
			approvalFreeformPlaceholderRe.MatchString(trimmed) {
			break
		}
		if wrappedFromPrevLine(lines[j-1], l, width) {
			curEnd = j
			continue
		}
		if approvalIndent(l) >= textIndent &&
			!strings.HasSuffix(trimmed, ":") && !strings.HasSuffix(trimmed, "：") {
			curEnd = j
			continue
		}
		break
	}
	return curEnd
}

// approvalPostMenuStart returns the index of the first line below a candidate
// menu that belongs to a newer prompt or unrelated text rather than standalone
// key hints or CLI status footers.
func approvalPostMenuStart(lines []string, end int, numbered bool, _ int) int {
	sawBlank := false
	prevHint := ""
	prevFooter := ""
	for i := end + 1; i < len(lines); i++ {
		l := lines[i]
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			sawBlank = true
			prevHint = ""
			prevFooter = ""
			continue
		}
		if span := claudeCountdownSpan(lines, i); span > 0 {
			prevHint = ""
			prevFooter = ""
			i += span - 1
			continue
		}
		if idleRe.MatchString(l) {
			prevHint = ""
			prevFooter = ""
			continue
		}
		if isStandaloneApprovalHintLine(l) {
			prevHint = trimmed
			prevFooter = ""
			continue
		}
		if isApprovalFooterLine(l) {
			prevHint = ""
			prevFooter = trimmed
			continue
		}
		endsWithColon := strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：")
		if prevHint != "" && !approvalEndsWithQuestion(trimmed) && !endsWithColon &&
			isStandaloneApprovalHintLine(prevHint+" "+trimmed) {
			prevHint = prevHint + " " + trimmed
			continue
		}
		if prevFooter != "" && isApprovalFooterContinuation(prevFooter, trimmed) {
			prevFooter = prevFooter + " " + trimmed
			continue
		}
		if !numbered && !sawBlank && isApprovalToolOutputLine(l) {
			continue
		}
		return i
	}
	return -1
}

func approvalQuestionTail(lines []string) string {
	var keep []string
	trimmedLines := trimBlank(lines)
	for i := 0; i < len(trimmedLines); i++ {
		l := trimmedLines[i]
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			if len(keep) > 0 && keep[len(keep)-1] != "" {
				keep = append(keep, "")
			}
			continue
		}
		if span := claudeCountdownSpan(trimmedLines, i); span > 0 {
			i += span - 1
			continue
		}
		if isStandaloneApprovalHintLine(l) || isApprovalFooterLine(l) {
			continue
		}
		keep = append(keep, l)
	}
	if len(keep) == 0 {
		return strings.Join(tailSlice(trimmedLines, 6), "\n")
	}
	return strings.Join(tailSlice(trimBlank(keep), 6), "\n")
}
