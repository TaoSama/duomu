package duomu

import (
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	postReportToolSkew     = 1500 * time.Millisecond
	postReportToolLookback = 5 * time.Second
	postReportLongTool     = 5 * time.Second
	postReportCloseGrace   = 20 * time.Second
)

// workerReportTrack follows the latest report in one worker generation. A
// pointer identifies the generation so a same-name replacement cannot inherit
// activity observed for its predecessor.
type workerReportTrack struct {
	owner             *Worker
	reportAt          time.Time
	lifecycleWorked   bool
	screenWorked      bool
	screenInitialized bool
	sawReport         bool
	lastHash          string
	lastTool          string
	screenChanges     int
}

var (
	screenNamedToolRe  = regexp.MustCompile(`^[•●⏺✓✔✗✘✖]\s+([A-Za-z_][A-Za-z0-9_]*)\s*[:(]`)
	screenToolStartRe  = regexp.MustCompile(`^(?:[⏺●✓✔✗✘✖]\s+(?:[[:alpha:]][[:alnum:]_]*\(|(?:Ran|Explored|Called)\b)|•\s+(?:Ran|Explored|Called)\b)`)
	screenToolDigitsRe = regexp.MustCompile(`\d+`)
)

func isPlanToolName(name string) bool {
	switch strings.ToLower(name) {
	case "update_plan", "todowrite", "todo_write", "update_steps":
		return true
	}
	return false
}

func isCollieReportTool(m *Message) bool {
	return m != nil && m.Kind == "tool" && isCollieReportCommand(m.Input)
}

// isCollieReportCommand matches an invocation rather than prose or a search
// pattern containing the same words. The alias parser handles quoting,
// assignments, wrappers and compound shell commands after report-specific
// handling for heredoc bodies and truncated display input.
func isCollieReportCommand(input string) bool {
	lower := strings.ToLower(input)
	if !strings.Contains(lower, "duomu") && !strings.Contains(lower, "collie") {
		return false
	}
	words, err := shellSplitForReport(input)
	if err != nil {
		return false
	}
	for _, seg := range segments(words) {
		if isCollieReportSegment(seg) {
			return true
		}
	}
	return false
}

// shellSplitForReport ignores heredoc bodies, whose prose is not shell syntax.
// Transcript summaries and terminal cells can cut off the final quote, so try
// closing that one quote rather than discarding an otherwise complete command.
func shellSplitForReport(input string) ([]shWord, error) {
	input = withoutHeredocBodies(input)
	words, err := shellSplit(input)
	if err == nil {
		return words, nil
	}
	for _, quote := range []string{"'", `"`} {
		if words, closeErr := shellSplit(input + quote); closeErr == nil {
			return words, nil
		}
	}
	return nil, err
}

func withoutHeredocBodies(input string) string {
	if !strings.Contains(input, "\n") {
		return input
	}
	lines := strings.Split(input, "\n")
	out := make([]string, 0, len(lines))
	var delimiter string
	stripTabs := false
	for _, line := range lines {
		if delimiter != "" {
			end := line
			if stripTabs {
				end = strings.TrimLeft(end, "\t")
			}
			if end == delimiter {
				delimiter = ""
			}
			continue
		}
		out = append(out, line)
		delimiter, stripTabs = heredocDelimiter(line)
	}
	return strings.Join(out, "\n")
}

func heredocDelimiter(line string) (delimiter string, stripTabs bool) {
	if !hasUnquotedHeredoc(line) {
		return "", false
	}
	words, err := shellSplit(line)
	if err != nil {
		return "", false
	}
	for _, seg := range segments(words) {
		for i, token := range seg {
			var found bool
			switch {
			case token == "<<" || token == "<<-":
				if i+1 < len(seg) {
					delimiter, stripTabs, found = seg[i+1], token == "<<-", true
				}
			case strings.HasPrefix(token, "<<-") && len(token) > 3:
				delimiter, stripTabs, found = token[3:], true, true
			case strings.HasPrefix(token, "<<") && len(token) > 2 && token[2] != '<':
				delimiter, found = token[2:], true
			}
			if !found {
				continue
			}
			if at := commandAt(seg, func(string) {}); at >= 0 && isShellInterpreterCommand(seg[at]) {
				// A shell executes its heredoc as commands, not inert prose.
				return "", false
			}
			return delimiter, stripTabs
		}
	}
	return "", false
}

func hasUnquotedHeredoc(line string) bool {
	var quote byte
	for i := 0; i+1 < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' {
				i++
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '\\':
			i++
		case '<':
			if line[i+1] == '<' {
				return true
			}
		}
	}
	return false
}

func isShellInterpreterCommand(cmd string) bool {
	switch strings.ToLower(path.Base(strings.ReplaceAll(cmd, `\`, "/"))) {
	case "sh", "bash", "zsh", "dash", "ksh":
		return true
	}
	return false
}

func isCollieReportSegment(seg []string) bool {
	i := commandAt(seg, func(string) {})
	if i < 0 {
		return false
	}
	cmd := strings.ToLower(path.Base(strings.ReplaceAll(seg[i], `\`, "/")))
	if isShellInterpreterCommand(cmd) {
		for j := i + 1; j+1 < len(seg); j++ {
			if strings.HasPrefix(seg[j], "-") && strings.Contains(seg[j][1:], "c") {
				return isCollieReportCommand(seg[j+1])
			}
		}
		return false
	}
	switch cmd {
	case "duomu", "duomu.exe", "collie", "collie.exe":
		return isCollieReportArgs(seg[i+1:])
	case "wsl", "wsl.exe":
		for j := i + 1; j < len(seg); j++ {
			nested := strings.ToLower(path.Base(strings.ReplaceAll(seg[j], `\`, "/")))
			if nested == "duomu" || nested == "duomu.exe" || nested == "collie" || nested == "collie.exe" {
				return isCollieReportArgs(seg[j+1:])
			}
		}
	}
	return false
}

func isCollieReportArgs(args []string) bool {
	for i := 0; i < len(args); i++ {
		if args[i] == "report" {
			return true
		}
		if !strings.HasPrefix(args[i], "-") {
			return false
		}
		if !strings.Contains(args[i], "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return false
}

// transcriptHasPostReportWork tells a closing report from a progress report.
// Thinking, plan bookkeeping and the final assistant reply may follow a closing
// report; another tool, question or human turn means the worker kept going.
func transcriptHasPostReportWork(msgs []*Message, reportAt time.Time) bool {
	if len(msgs) == 0 || reportAt.IsZero() {
		return false
	}
	reportMs := reportAt.UnixMilli()
	reportIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if !isCollieReportTool(m) {
			continue
		}
		if m.ToolAt > reportMs+postReportToolLookback.Milliseconds() {
			continue
		}
		reportIdx = i
		break
	}
	if reportIdx >= 0 {
		report := msgs[reportIdx]
		if report.ToolEndAt > reportMs+postReportLongTool.Milliseconds() {
			return true
		}
		turnStart := 0
		for i := reportIdx - 1; i >= 0; i-- {
			if msgs[i] != nil && (msgs[i].Kind == "user" || msgs[i].Kind == "retry") {
				turnStart = i + 1
				break
			}
		}
		// A parallel tool from the same turn may still be running after the
		// report command returns.
		for _, m := range msgs[turnStart:reportIdx] {
			if m != nil && m.Kind == "tool" && !isPlanToolName(m.Name) && !isCollieReportTool(m) &&
				m.ToolEndAt > reportMs+postReportLongTool.Milliseconds() {
				return true
			}
		}
		for _, m := range msgs[reportIdx+1:] {
			if m == nil {
				continue
			}
			switch m.Kind {
			case "user", "retry", "ask":
				return true
			case "tool":
				if !isPlanToolName(m.Name) && !isCollieReportTool(m) {
					return true
				}
			}
		}
		return false
	}
	// Wrapper scripts and indirect invocations do not leave a recognizable
	// report tool. Tool timestamps still provide a conservative fallback.
	for _, m := range msgs {
		if m == nil || m.Kind != "tool" || isPlanToolName(m.Name) {
			continue
		}
		if m.ToolAt > reportMs+postReportToolSkew.Milliseconds() ||
			m.ToolEndAt > reportMs+postReportLongTool.Milliseconds() {
			return true
		}
	}
	return false
}

func screenLineIsPlanTool(line string) bool {
	m := screenNamedToolRe.FindStringSubmatch(strings.TrimSpace(line))
	return m != nil && isPlanToolName(m[1])
}

func screenToolBody(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if !screenToolStartRe.MatchString(t) {
		return "", false
	}
	if idx := strings.IndexByte(t, '('); idx >= 0 {
		return strings.TrimSuffix(strings.TrimSpace(t[idx+1:]), ")"), true
	}
	for _, marker := range []string{"Ran", "Explored", "Called"} {
		if idx := strings.Index(t, marker); idx >= 0 {
			return strings.TrimSpace(t[idx+len(marker):]), true
		}
	}
	return "", false
}

func screenLineIsCollieReport(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if isCollieReportCommand(t) {
		return true
	}
	body, ok := screenToolBody(t)
	return ok && body != "" && isCollieReportCommand(body)
}

func normalizeScreenToolHeader(line string) string {
	return strings.TrimSpace(screenToolDigitsRe.ReplaceAllString(strings.TrimSpace(line), ""))
}

// inspectScreenPostReportTools finds a report command and substantive tool
// headers in one terminal frame. The last tool also detects a new tool after
// the report command has scrolled out of the visible frame.
func inspectScreenPostReportTools(screen string) (sawReport, hasToolAfter bool, lastNonReportTool string) {
	lines := splitScreenLines(screen)
	lastReportIdx := -1
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if screenLineIsCollieReport(t) {
			lastReportIdx = i
			sawReport = true
			continue
		}
		if _, ok := screenToolBody(t); ok && !screenLineIsPlanTool(t) {
			lastNonReportTool = normalizeScreenToolHeader(t)
		}
	}
	if lastReportIdx >= 0 {
		for _, raw := range lines[lastReportIdx+1:] {
			t := strings.TrimSpace(raw)
			if t == "" || screenLineIsCollieReport(t) || screenLineIsPlanTool(t) {
				continue
			}
			if _, ok := screenToolBody(t); ok {
				hasToolAfter = true
				break
			}
		}
	}
	return sawReport, hasToolAfter, lastNonReportTool
}

func (sp *Super) trackWorkerReportLocked(w *Worker, at time.Time) {
	if sp.workerReportState == nil {
		sp.workerReportState = map[string]workerReportTrack{}
	}
	sp.workerReportState[w.Name] = workerReportTrack{
		owner: w, reportAt: at, lifecycleWorked: w.Background != nil,
	}
}

func (sp *Super) markWorkerPostReportWorkLocked(name string) {
	if name == "" {
		return
	}
	if rt, ok := sp.workerReportState[name]; ok {
		rt.lifecycleWorked = true
		sp.workerReportState[name] = rt
		return
	}
	w := sp.st.Workers[name]
	if w == nil || w.ReportAt.IsZero() {
		return
	}
	sp.trackWorkerReportLocked(w, w.ReportAt)
	rt := sp.workerReportState[name]
	rt.lifecycleWorked = true
	sp.workerReportState[name] = rt
}

// observeWorkerPostReportScreenLocked is the fallback for remote workers and
// agents without a readable transcript. Brief closing output stays quiet;
// repeated progress or a new substantive tool clears report deduplication.
func (sp *Super) observeWorkerPostReportScreenLocked(name, screen, hash string, now time.Time) {
	rt, ok := sp.workerReportState[name]
	if !ok || rt.screenWorked || rt.owner != sp.st.Workers[name] {
		return
	}
	if rt.screenInitialized && hash == rt.lastHash {
		return
	}
	sawReport, hasToolAfter, lastTool := inspectScreenPostReportTools(screen)
	rt.sawReport = rt.sawReport || sawReport
	if hasToolAfter {
		rt.screenWorked = true
	} else if !rt.screenInitialized {
		rt.screenInitialized = true
	} else if (lastTool != "" && lastTool != rt.lastTool) || (rt.sawReport && !sawReport && lastTool != "") {
		rt.screenWorked = true
	} else if hash != rt.lastHash {
		rt.screenChanges++
		if rt.screenChanges >= 2 || now.Sub(rt.reportAt) >= postReportCloseGrace {
			rt.screenWorked = true
		}
	}
	rt.lastHash, rt.lastTool = hash, lastTool
	sp.workerReportState[name] = rt
}

type screenReportEvidence struct {
	sawReport bool
	toolAfter bool
}

func (sp *Super) shouldSuppressSettledByReportLocked(w *Worker, checkedReportAt time.Time, reply workerReplyDetails, screen screenReportEvidence) bool {
	if w == nil || checkedReportAt.IsZero() || (!w.TurnAt.IsZero() && checkedReportAt.Before(w.TurnAt)) {
		return false
	}
	rt, tracked := sp.workerReportState[w.Name]
	tracked = tracked && rt.owner == w
	if !tracked {
		if reply.hasTranscript {
			return !reply.postReportWork
		}
		// Without an in-memory observation history, require visible evidence of
		// the closing report. Otherwise fail open rather than losing a turn.
		return screen.sawReport && !screen.toolAfter
	}
	if rt.reportAt.After(checkedReportAt) {
		// A report arrived while transcript/screen IO was unlocked. Those reads
		// belong to the previous report and must not invalidate this one.
		reply.postReportWork, screen.toolAfter = false, false
	}
	if rt.lifecycleWorked {
		return false
	}
	if reply.hasTranscript {
		return !reply.postReportWork
	}
	return !rt.screenWorked && !screen.toolAfter
}
