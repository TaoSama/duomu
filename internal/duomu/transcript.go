package duomu

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// transcript incrementally parses an agent's JSONL session log.
type transcript struct {
	generation string
	transcriptPlanState
	turnScope      turnFileScope
	turnStep       int
	turnTools      []*Message
	path           string
	format         string // claude | codex | agy
	offset         int64
	sourceUpdated  time.Time
	msgs           []*Message
	tools          map[string]*Message
	pending        []*Message // agy: tool calls waiting for their output, in order
	claudeQueue    []claudeQueueItem
	claudeStop     turnState
	unknownAction  bool
	lastID         string
	dropped        int        // messages trimmed off the front, so positions stay stable
	partial        bool       // offset may be mid-line: skip to the next line first
	began          int64      // where reading started (0: the top of the log)
	lineAt         int64      // where the line being parsed starts
	linePartAt     int64      // last lineAt that assigned a part number
	linePart       int        // next part index for messages added on lineAt
	hasLinePart    bool       // whether linePartAt has been initialized
	captureFullOut bool       // keep bounded full tool output during search walks
	replyTrigger   string     // request in the latest non-compaction user message
	turnReply      *Message   // last assistant message of the current turn, independent of the page
	replyTurn      turnState  // unmarked once the log shows turnReply ended its turn
	replyLast      bool       // nothing was done after turnReply was said
	claudeReason   string     // stop reason on the last assistant line
	asked          time.Time  // agy: when the turn being read began
	limit          int64      // stop reading here (0: at the end)
	ordinary       bool       // trusted pane, history or external session metadata excludes the Router
	visibleOlder   []*Message // a private turn can push public messages out of the raw view
	visibleDropped int        // public messages trimmed from visibleOlder

	includeAgyStepErrors bool
	agyHasStep           bool
	agyStep              int // highest JSONL or DB step in this view
	agyDBNextStep        int // independent SQLite read cursor
	agyLineStep          int
	agyLineHasStep       bool
	agyErrorSteps        map[int]struct{}
	agyErrorNext         time.Time

	passed []passedTurn // turns before the current one, oldest first
}

// passedTurn is a turn that a later message has followed.
type passedTurn struct {
	trigger string   // request that began it
	answer  *Message // what it had finished on by then, or nil
}

// maxPassedTurns bounds how far past a request its answer is still looked for.
const maxPassedTurns = 32

const (
	maxMessages         = 60 // what a viewer gets first; older ones load on demand
	maxTailTurnMessages = 400
	maxTailTurnBytes    = 4 << 20
	minInitialUserTurns = 5
	maxOutput           = 1600
	maxInput            = 400
)

// Resolve the file before opening it or comparing it with a cached transcript.
// Antigravity keeps complete messages next to its truncated transcript.jsonl.
func transcriptPath(path, format string) string {
	if format == "agy" && filepath.Base(path) == "transcript.jsonl" {
		if full := filepath.Join(filepath.Dir(path), "transcript_full.jsonl"); isFile(full) {
			return full
		}
	}
	return path
}

func resolveTranscriptPath(path, format string) string {
	path = transcriptPath(path, format)
	if format == "codex" {
		if current := codexRollout(strings.TrimSuffix(path, codexZstSuffix)); current != "" {
			return current
		}
	}
	return path
}

func newTranscript(path, format string) *transcript {
	return &transcript{path: path, format: format, tools: map[string]*Message{}}
}

func (t *transcript) reset() {
	ordinary, scope, agyErrors := t.ordinary, t.turnScope, t.includeAgyStepErrors
	*t = *newTranscript(t.path, t.format)
	t.ordinary, t.turnScope, t.includeAgyStepErrors = ordinary, scope, agyErrors
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 { // stay on a UTF-8 boundary
		cut--
	}
	return s[:cut] + " …"
}

func clipSearchToolOutput(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	// Preserve both head and tail so errors at the end of long command output
	// remain searchable without holding unbounded buffers in memory.
	const sep = "\n…\n"
	headBytes := (maxBytes - len(sep)) * 3 / 4
	tailBytes := maxBytes - len(sep) - headBytes
	if headBytes <= 0 || tailBytes <= 0 {
		return clip(s, maxBytes)
	}
	hc := headBytes
	for hc > 0 && (s[hc]&0xC0) == 0x80 {
		hc--
	}
	ts := len(s) - tailBytes
	for ts < len(s) && (s[ts]&0xC0) == 0x80 {
		ts++
	}
	if hc >= ts {
		return s
	}
	return s[:hc] + sep + s[ts:]
}

func (m *Message) setToolResult(output string, failed bool) {
	m.Output = clip(output, maxOutput)
	if m.keepFullOut {
		// Preserve leading blank lines and exact line boundaries for 1-based match_line.
		m.fullOutput = strings.TrimRight(output, "\r\n")
	}
	m.Error = failed
	m.ToolDone = m.Kind == "tool"
}

// update reads any complete lines appended since the last call. It reports
// whether the conversation changed.
func (t *transcript) update() (changed bool) {
	changed, _ = t.updateWithError()
	return changed
}

func (t *transcript) updateWithError() (changed bool, err error) {
	defer func() { changed = t.syncAgyStepErrors() || changed }()
	if compressedCodex(t.path, t.format) {
		plain := strings.TrimSuffix(t.path, codexZstSuffix)
		if !isFile(plain) {
			return false, nil
		}
		t.path = plain
	}
	f, err := os.Open(t.path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	generation, err := transcriptGeneration(t.path, f, fi)
	if err != nil {
		return false, err
	}
	replaced := t.generation != "" && t.generation != generation || fi.Size() < t.offset
	if replaced {
		t.reset()
	}
	t.generation = generation
	t.sourceUpdated = fi.ModTime()
	if !replaced && fi.Size() == t.offset {
		return false, nil
	}
	changed, err = t.updateFile(f, fi.Size())
	return changed || replaced, err
}

func (t *transcript) updateFile(f io.ReaderAt, size int64) (changed bool, err error) {
	r := bufio.NewReaderSize(io.NewSectionReader(f, t.offset, max(0, size-t.offset)), 1<<20)
	if t.partial {
		skip, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return false, nil
			}
			return false, err
		}
		t.offset += int64(len(skip))
		t.partial = false
		t.began = t.offset
		t.wbTurn = !t.ordinary
	}
	for t.limit == 0 || t.offset < t.limit {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) { // incomplete trailing line: retry next tick
				break
			}
			return changed, err
		}
		t.lineAt = t.offset
		t.offset += int64(len(line))
		changed = t.line(line) || changed
	}
	t.trimTail()
	return changed, nil
}

func (t *transcript) trimTail() {
	if len(t.msgs) <= maxTailTurnMessages*2 || t.limit != 0 { // a bounded read keeps all it reads
		return
	}
	n := len(t.msgs) - maxTailTurnMessages
	for _, m := range t.msgs[:n] {
		if !m.wbHidden {
			t.visibleOlder = append(t.visibleOlder, m)
		}
	}
	if extra := len(t.visibleOlder) - maxTailTurnMessages; extra > 0 {
		t.visibleDropped += extra
		t.visibleOlder = append([]*Message(nil), t.visibleOlder[extra:]...)
	}
	t.dropped += n
	t.msgs = append([]*Message(nil), t.msgs[n:]...)
	oldest := t.msgs[0].at
	if len(t.visibleOlder) != 0 {
		oldest = t.visibleOlder[0].at
	}
	for id, m := range t.tools {
		if m.at < oldest {
			delete(t.tools, id)
		}
	}
}

// openTail reads only the end of a long log: enough of it to fill the view,
// growing the window when the last few megabytes hold too few messages. A
// 40 MB Claude session otherwise takes most of a second to open.
func (t *transcript) openTailFile(f *os.File, size int64) error {
	for win := int64(1 << 20); ; win *= 4 {
		t.reset()
		if win >= size {
			_, err := t.updateFile(f, size)
			return err
		}
		t.offset, t.partial = size-win, true
		if _, err := t.updateFile(f, size); err != nil {
			return err
		}
		if len(t.msgs) >= maxMessages/2 && (hasInitialUserTurns(t.msgs) || len(t.msgs) >= maxTailTurnMessages || win >= maxTailTurnBytes) {
			return nil
		}
	}
}

func (t *transcript) add(m *Message) {
	if m.Kind == "user" && isSystemRetryPrompt(m.Text) {
		m.Kind = "retry"
		m.Text = strings.TrimSpace(m.Text)
	}
	if m.Kind == "user" {
		m.Text = hideConvPriorWorkNote(m.Text)
	}
	if m.Kind == "user" && !m.compact {
		t.clearTurnTools()
		t.wbTurn = isWBAskPrompt(m.Text)
		t.wbBoundary = true
		t.wbSeen = t.wbSeen || t.wbTurn
		t.passTurn()
		if !t.wbTurn {
			const marker = singleEventMark
			header, found := strings.CutPrefix(m.Text, marker)
			if !found {
				_, header, found = strings.Cut(m.Text, "\n"+marker)
			}
			if found {
				line, _, _ := strings.Cut(header, "\n")
				if id, _, matched := strings.Cut(line, " · "); matched {
					t.replyTrigger = strings.Clone(id)
				}
			}
		}
	}
	if m.compact && !t.wbBoundary && !t.ordinary {
		t.wbTurn = true
	}
	m.at = t.lineAt
	if !t.hasLinePart || t.linePartAt != t.lineAt {
		t.linePartAt = t.lineAt
		t.linePart = 0
		t.hasLinePart = true
	}
	m.part = t.linePart
	t.linePart++
	m.Location = &TranscriptLoc{At: m.at, Part: m.part}
	m.keepFullOut = t.captureFullOut
	if t.format == "agy" && t.includeAgyStepErrors && t.agyLineHasStep {
		m.agyStep, m.agyHasStep = t.agyLineStep, true
	}
	m.wbHidden = t.wbTurn || m.compact && (t.wbSeen || !t.ordinary)
	t.msgs = append(t.msgs, m)
	if !m.compact && m.Kind != "user" && !m.Error {
		t.replyTurn = turnOpen
		t.replyLast = !m.wbHidden && m.Kind == "assistant" && m.Phase != codexCommentary && m.Text != ""
		if t.replyLast {
			t.turnReply = m
		}
	}
}

// passTurn puts the current turn aside for the message that follows it.
func (t *transcript) passTurn() {
	turn := passedTurn{trigger: t.replyTrigger}
	if t.turnReply != nil && t.replyTurn == turnUnmarked {
		turn.answer = t.turnReply
	}
	if turn.trigger != "" || turn.answer != nil && len(t.passed) != 0 { // lookups start at a request
		if len(t.passed) == maxPassedTurns {
			t.passed = t.passed[1:]
		}
		t.passed = append(t.passed, turn)
	}
	t.replyTrigger, t.turnReply, t.replyLast = "", nil, false
	t.replyTurn, t.claudeStop = turnUnmarked, turnUnmarked
}

// cutReply records that the turn is over without an answer.
func (t *transcript) cutReply() {
	if t.replyTurn == turnOpen {
		t.replyTurn = turnCut
	}
}

// turnAnswer is the reply to send for a request. text is an answer only when
// turn is unmarked.
type turnAnswer struct {
	text    string
	at      int64 // where the log has it
	noReply bool
	turn    turnState
	past    bool // another message has followed its turn, so the screen no longer shows it
}

// passedAnswer is what a request's turn finished on when another message has
// followed it; ok is false when there is none. With trigger, only that
// request's own turn counts. The number in after only marks where a request
// without that check was delivered: its answer is the first one finished from
// there on.
func (t *transcript) passedAnswer(trigger, after string) (answer *Message, ok bool) {
	start := cmp.Or(trigger, after)
	if start == "" || t.replyTrigger == start {
		return nil, false
	}
	i := len(t.passed) - 1
	for i >= 0 && t.passed[i].trigger != start {
		i--
	}
	if i < 0 {
		return nil, false
	}
	for _, turn := range t.passed[i:] {
		if trigger != "" || turn.answer != nil {
			return turn.answer, turn.answer != nil
		}
	}
	return nil, false
}

// answerFor finds the reply to a request. See passedAnswer for trigger and
// after, and turnState for before.
func (t *transcript) answerFor(trigger, after string, before turnState) turnAnswer {
	if m, ok := t.passedAnswer(trigger, after); ok {
		return turnAnswer{text: m.Text, at: m.at, past: true}
	}
	a := turnAnswer{turn: t.loadedTurnState(trigger, true, before)}
	if trigger != "" {
		a.text, a.noReply = t.replyStateForTrigger(trigger)
	} else {
		a.text, a.noReply = t.currentReply()
	}
	if t.turnReply != nil {
		a.at = t.turnReply.at
	}
	return a
}

// exitedAnswer is answerFor for an agent that has exited. since is where its
// log ended while background work was last seen: what it said before that was
// waiting for the work, not the answer.
func (t *transcript) exitedAnswer(trigger string, since int64, before turnState) turnAnswer {
	a := t.answerFor(trigger, "", before)
	if a.text != "" && a.at < since {
		return turnAnswer{noReply: true}
	}
	return a
}

func (t *transcript) replyForTrigger(trigger string) string {
	text, _ := t.replyStateForTrigger(trigger)
	return text
}

// replyStateForTrigger also reports a matching request turn with no assistant
// answer, which is distinct from a transcript that cannot be read or anchored.
func (t *transcript) replyStateForTrigger(trigger string) (text string, noReply bool) {
	if trigger == "" || t.replyTrigger != trigger {
		return "", false
	}
	return t.currentReply()
}

// currentReply is what the latest turn said last. It is an answer only when
// loadedTurnState leaves the turn unmarked.
func (t *transcript) currentReply() (text string, noReply bool) {
	if t.turnReply == nil {
		return "", len(t.msgs) > 0
	}
	return t.turnReply.Text, false
}

// Sample Codex before loading messages so a turn ending in between is read whole.
// Claude records its stop on the assistant message itself.
func (t *transcript) turnState() turnState {
	if t.format != "codex" {
		return turnUnmarked
	}
	return codexTurnState(t.path)
}

// loadedTurnState is how the turn that trigger started stands. With answer, the
// caller sends the reply to a chat, so one the log doesn't show to have ended
// its turn is marked too: open while the log is fresh, then cut.
func (t *transcript) loadedTurnState(trigger string, answer bool, before turnState) turnState {
	if trigger != "" && t.replyTrigger != trigger {
		return turnUnmarked
	}
	if answer && t.claudeStop != turnUnmarked {
		return t.claudeStop
	}
	if !answer || before != turnUnmarked {
		return before
	}
	if t.replyTurn == turnOpen && time.Since(t.sourceUpdated) > codexRunningAge {
		return turnCut
	}
	return t.replyTurn
}

func (t *transcript) publicMessages() []*Message {
	view := append([]*Message{}, t.visibleOlder...)
	for _, m := range t.msgs {
		if !m.wbHidden {
			view = append(view, m)
		}
	}
	return view
}

// A folded tool run can contain hundreds of entries and occupy just a few
// lines. Keep intervening tool records for rendering while budgeting by text.
func transcriptPageStart(view []*Message, want, userTurns int) int {
	floor := max(0, len(view)-max(maxTailTurnMessages, want))
	start := max(floor, len(view)-want)
	for i := len(view) - 1; i >= floor; i-- {
		m := view[i]
		if m.compact || (m.Kind != "user" && m.Kind != "assistant") || strings.TrimSpace(m.Text) == "" {
			continue
		}
		if want > 0 || (userTurns > 0 && m.Kind == "user") {
			start = min(start, i)
		}
		want--
		if m.Kind == "user" {
			userTurns--
		}
		if want <= 0 && userTurns <= 0 {
			break
		}
	}
	// If no text budget was met, retain the bounded window so intervening
	// steps remain available and the cursor can continue further back.
	if want > 0 {
		return floor
	}
	return start
}

func (t *transcript) publicPage() (transcriptPage, int) {
	view := t.publicMessages()
	skip := max(0, len(view)-maxMessages)
	if !t.wbTurn {
		skip = transcriptPageStart(view, maxMessages, minInitialUserTurns)
	}
	base := t.visibleDropped + skip
	view = view[skip:]
	earlier := int64(0)
	if base > 0 || t.began > 0 {
		earlier = t.offset
		if len(view) > 0 {
			earlier = view[0].at
		}
	}
	return transcriptPage{Messages: view, Earlier: earlier, Generation: t.generation, Plan: t.plan}, base
}

// earlierCursor: where the messages before the view end, or 0 when the view
// starts at the top of the log.
func (t *transcript) earlierCursor() int64 {
	view := t.view()
	if len(view) == 0 || (t.began == 0 && len(view) == len(t.msgs) && t.dropped == 0) {
		return 0
	}
	return view[0].at
}

// earlierFile returns the last want messages before the byte cursor. It reads
// past the cursor so a tool call immediately before it can get its output.
func earlierFile(f *os.File, format string, size, before int64, want int, ordinary bool, cwd ...string) ([]*Message, int64, error) {
	before = min(before, size)
	if before <= 0 {
		return nil, 0, nil
	}
	end := before + min(size-before, 1<<20)
	for win := int64(4 << 20); ; win *= 4 {
		t := newTranscript("", format)
		t.ordinary = ordinary
		if len(cwd) != 0 {
			t.setTurnCwd(cwd[0])
		}
		if start := before - win; start > 0 {
			t.offset, t.partial = start, true
		}
		t.limit = end
		if _, err := t.updateFile(f, size); err != nil {
			return nil, 0, err
		}
		var keep []*Message
		for _, m := range t.msgs {
			if !m.wbHidden && m.at < before {
				keep = append(keep, m)
			}
		}
		// Read from the top of the log: nothing is older than what we have.
		top := t.began == 0
		if skip := transcriptPageStart(keep, want, 0); skip > 0 {
			return keep[skip:], keep[skip].at, nil
		}
		if !top && win >= maxTailTurnBytes && len(keep) >= want {
			return keep, keep[0].at, nil
		}
		if top {
			if t.dropped > 0 && len(keep) > 0 {
				return keep, keep[0].at, nil
			}
			return keep, 0, nil
		}
	}
}

// openTranscript holds an open descriptor to the resolved log during the read.
func openTranscript(ctx context.Context, path, format string, progress func(transcriptProgress)) (*os.File, func(), error) {
	if compressedCodex(path, format) {
		return openCodexReplay(ctx, path, progress, codexCacheBudget)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return f, func() { closeCodexFile(f) }, nil
}

func (t *transcript) load(ctx context.Context, progress func(transcriptProgress), tail bool) error {
	t.path = resolveTranscriptPath(t.path, t.format)
	compressed := compressedCodex(t.path, t.format)
	var generation string
	var err error
	if compressed {
		generation, err = fileGeneration(t.path)
		if err != nil {
			return err
		}
	}
	f, release, err := openTranscript(ctx, t.path, t.format, progress)
	if err != nil {
		return err
	}
	defer release()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !compressed {
		generation, err = transcriptGeneration(t.path, f, fi)
		if err != nil {
			return err
		}
	}
	if tail {
		if err := t.openTailFile(f, fi.Size()); err != nil {
			return err
		}
		if t.began > 0 && !t.planBoundary {
			planGeneration := generation
			if compressed {
				planGeneration, err = transcriptGeneration(f.Name(), f, fi)
				if err != nil {
					return err
				}
			}
			if err := t.recoverPlan(ctx, f, fi, planGeneration); err != nil {
				return err
			}
		}
	} else {
		if _, err := t.updateFile(f, fi.Size()); err != nil {
			return err
		}
	}
	t.sourceUpdated = fi.ModTime()
	if compressed {
		sourceFi, err := os.Stat(t.path)
		if err != nil {
			return err
		}
		t.sourceUpdated = sourceFi.ModTime()
	}
	t.generation = generation
	t.syncAgyStepErrors()
	return nil
}

func readEarlier(ctx context.Context, path, format string, before int64, want int, ordinary bool, cwd ...string) ([]*Message, int64, error) {
	if before <= 0 {
		return nil, 0, nil
	}
	f, release, err := openTranscript(ctx, resolveTranscriptPath(path, format), format, nil)
	if err != nil {
		return nil, 0, err
	}
	defer release()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	return earlierFile(f, format, fi.Size(), before, want, ordinary, cwd...)
}
