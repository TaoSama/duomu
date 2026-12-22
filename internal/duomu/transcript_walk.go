package duomu

import (
	"bufio"
	"context"
	"errors"
	"io"
)

const (
	walkReadBufSize          = 64 << 10 // 64 KiB fixed bufio.Reader buffer
	maxWalkDetachedTools     = 256      // bounded in-flight detached unresolved tool calls per walk
	maxPersistedPendingTools = 64       // bounded unresolved tool stubs persisted across incremental batches
)

// maxWalkLineBytes caps memory allocated for any single JSONL line during
// streaming walks. Lines exceeding this limit switch to a streaming JSON
// structural scanner (oversizedJSONStream) that inspects every metadata field
// across the entire line in O(1) memory while keeping bounded head+tail samples
// of visible content fields and exact byte offsets for subsequent lines.
var maxWalkLineBytes = 8 << 20 // 8 MiB

type walkedMessage struct {
	Msg        *Message
	Loc        TranscriptLoc
	LineAt     int64 // byte offset of the JSONL line that triggered this emission
	Turn       int
	ToolOutput string
	Update     bool // true when an earlier unresolved tool call receives a delayed result
}

// pendingWalkTool is a bounded, serializable stub for an unresolved tool call
// so delayed tool results can still pair across 64+ intervening messages and
// across incremental cross-session indexing batches.
type pendingWalkTool struct {
	CallID  string `json:"call_id,omitempty"`
	Name    string `json:"name,omitempty"`
	Input   string `json:"input,omitempty"`
	At      int64  `json:"at"`
	Part    int    `json:"part,omitempty"`
	ToolAt  int64  `json:"tool_at,omitempty"`
	Turn    int    `json:"turn,omitempty"`
	IsAsk   bool   `json:"is_ask,omitempty"`
	Pending bool   `json:"pending,omitempty"` // agy FIFO pending queue
}

type walkTranscriptState struct {
	// ReadOversizedLine records that this walk has already paid the cost of
	// reading a complete oversized record, even if it had no visible text.
	ReadOversizedLine bool
	// YieldAfterOversized can stop at a complete line with no buffered messages.
	YieldAfterOversized func() bool
	// BaseTurn seeds the starting visible turn counter when resuming from
	// startOffset > 0 so emitted turns and detached tool updates carry true
	// absolute turn numbers across incremental batches.
	BaseTurn int
	// SafeBoundary returns the earliest safe byte offset <= any currently
	// buffered unsettled message in the walker (or current file offset when empty).
	SafeBoundary func() int64
	// PendingTools seeds unresolved tools when resuming from startOffset > 0,
	// and is populated on return with unresolved tools remaining at the returned
	// resume boundary.
	PendingTools []pendingWalkTool
	// SnapshotPending returns unresolved tools whose originating byte offset is
	// strictly before maxAt (or all unresolved tools when maxAt <= 0). Safe to
	// call inside the visit callback for intermediate batch commits.
	SnapshotPending func(maxAt int64) []pendingWalkTool
	// HasUnresolvedBefore reports whether any unresolved tool call originated
	// before loc, allowing paginated search walks to keep scanning for delayed
	// tool results.
	HasUnresolvedBefore func(loc TranscriptLoc) bool
	// OnOpen runs right after openTranscript completes (including any zstd
	// decompression) so slice indexing budgets exclude replay unpack latency.
	OnOpen func()
}

type detachedWalkTool struct {
	msg           *Message
	callIDs       []string
	pending       bool
	turn          int
	lastOutLen    int
	lastErr       bool
	lastDone      bool
	committedDone bool // true ONLY after visit() accepts the final done update
}

// walkTranscript streams an agent JSONL log once using the regular transcript
// line parser so privacy boundaries (wbHidden), compaction handling, and
// message merging match the live conversation view while bounding memory.
func walkTranscript(
	ctx context.Context,
	path, format string,
	startOffset, endOffset int64,
	ordinary, includeTools bool,
	visit func(walkedMessage) bool,
	cwd ...string,
) (int64, error) {
	return walkTranscriptWithState(ctx, path, format, startOffset, endOffset, ordinary, includeTools, nil, visit, cwd...)
}

// walkTranscriptWithState extends walkTranscript with bounded detached tool
// tracking and optional cross-batch pending tool state so delayed tool results
// arriving 65+ messages later or in a subsequent incremental pass still pair
// cleanly without unbounded memory or full-file rescans.
func walkTranscriptWithState(
	ctx context.Context,
	path, format string,
	startOffset, endOffset int64,
	ordinary, includeTools bool,
	state *walkTranscriptState,
	visit func(walkedMessage) bool,
	cwd ...string,
) (int64, error) {
	resolved := resolveTranscriptPath(path, format)
	f, release, err := openTranscript(ctx, resolved, format, nil)
	if err != nil {
		return startOffset, err
	}
	defer release()
	if state != nil && state.OnOpen != nil {
		state.OnOpen()
	}
	fi, err := f.Stat()
	if err != nil {
		return startOffset, err
	}
	size := fi.Size()
	if endOffset <= 0 || endOffset > size {
		endOffset = size
	}
	if startOffset < 0 {
		startOffset = 0
	}
	if startOffset >= endOffset {
		return startOffset, nil
	}

	t := newTranscript(resolved, format)
	t.ordinary = ordinary
	t.captureFullOut = includeTools
	if len(cwd) != 0 && cwd[0] != "" {
		t.setTurnCwd(cwd[0])
	}
	t.offset = startOffset
	if startOffset > 0 {
		t.began = startOffset
		t.wbTurn = !ordinary
	}

	r := bufio.NewReaderSize(io.NewSectionReader(f, startOffset, endOffset-startOffset), walkReadBufSize)

	const maxBufferedWalkMsgs = 64
	addedUserTurn := map[*Message]int{}
	userTurns := 0
	visibleSeq := 0
	if state != nil && state.BaseTurn > 0 {
		visibleSeq = state.BaseTurn
	}
	stopped := false
	stoppedAt := startOffset

	var detached []*detachedWalkTool
	isUnresolvedTool := func(m *Message) bool {
		if !includeTools || m == nil || m.wbHidden || m.compact {
			return false
		}
		if m.Kind != "tool" && !(m.Kind == "ask" && m.Name == "AskUserQuestion") {
			return false
		}
		return !m.ToolDone || m.ToolRunning
	}

	forgetToolRefs := func(m *Message) {
		for id, tm := range t.tools {
			if tm == m {
				delete(t.tools, id)
			}
		}
		if len(t.pending) > 0 {
			kept := t.pending[:0]
			for _, pm := range t.pending {
				if pm != m {
					kept = append(kept, pm)
				}
			}
			t.pending = kept
		}
		delete(addedUserTurn, m)
	}

	// Seed cross-batch pending tool stubs when resuming from startOffset > 0.
	if includeTools && state != nil && startOffset > 0 && len(state.PendingTools) > 0 {
		for _, pt := range state.PendingTools {
			kind := "tool"
			if pt.IsAsk {
				kind = "ask"
			}
			m := &Message{
				Kind:        kind,
				Name:        pt.Name,
				Input:       pt.Input,
				at:          pt.At,
				part:        pt.Part,
				ToolAt:      pt.ToolAt,
				LoggedAt:    pt.ToolAt,
				keepFullOut: true,
			}
			dt := &detachedWalkTool{
				msg:     m,
				pending: pt.Pending,
				turn:    pt.Turn,
			}
			if pt.CallID != "" {
				t.tools[pt.CallID] = m
				dt.callIDs = []string{pt.CallID}
			}
			if pt.Pending {
				t.pending = append(t.pending, m)
			}
			if len(dt.callIDs) > 0 || dt.pending {
				detached = append(detached, dt)
			}
		}
		if len(detached) > maxWalkDetachedTools {
			drop := len(detached) - maxWalkDetachedTools
			for _, old := range detached[:drop] {
				forgetToolRefs(old.msg)
			}
			detached = detached[drop:]
		}
	}

	detachTool := func(m *Message, turn int) {
		var callIDs []string
		for id, tm := range t.tools {
			if tm == m {
				callIDs = append(callIDs, id)
			}
		}
		inPending := false
		for _, pm := range t.pending {
			if pm == m {
				inPending = true
				break
			}
		}
		delete(addedUserTurn, m)
		if len(callIDs) == 0 && !inPending {
			return
		}
		outLen := len(m.Output)
		if m.fullOutput != "" {
			outLen = len(m.fullOutput)
		}
		detached = append(detached, &detachedWalkTool{
			msg:        m,
			callIDs:    callIDs,
			pending:    inPending,
			turn:       turn,
			lastOutLen: outLen,
			lastErr:    m.Error,
			lastDone:   m.ToolDone && !m.ToolRunning,
		})
		for len(detached) > maxWalkDetachedTools {
			old := detached[0]
			detached[0] = nil
			detached = detached[1:]
			forgetToolRefs(old.msg)
		}
	}

	snapshotPending := func(maxAt int64) []pendingWalkTool {
		if !includeTools {
			return nil
		}
		var out []pendingWalkTool
		seen := map[*Message]bool{}
		appendStub := func(m *Message, callIDs []string, inPending bool, turn int) {
			if m == nil || m.wbHidden || m.compact || seen[m] {
				return
			}
			if maxAt > 0 && m.at >= maxAt {
				return
			}
			seen[m] = true
			if len(callIDs) == 0 && !inPending {
				return
			}
			if len(callIDs) > 0 {
				for _, id := range callIDs {
					out = append(out, pendingWalkTool{
						CallID:  id,
						Name:    m.Name,
						Input:   m.Input,
						At:      m.at,
						Part:    m.part,
						ToolAt:  m.ToolAt,
						Turn:    turn,
						IsAsk:   m.Kind == "ask",
						Pending: inPending,
					})
				}
				return
			}
			out = append(out, pendingWalkTool{
				Name:    m.Name,
				Input:   m.Input,
				At:      m.at,
				Part:    m.part,
				ToolAt:  m.ToolAt,
				Turn:    turn,
				IsAsk:   m.Kind == "ask",
				Pending: true,
			})
		}
		// Detached tools stay pending until visit() explicitly accepts their
		// final completed update (committedDone == true), so yielding right on
		// a delayed tool_result preserves the stub for replay on resume.
		for _, dt := range detached {
			if dt.committedDone {
				continue
			}
			appendStub(dt.msg, dt.callIDs, dt.pending, dt.turn)
		}
		for _, m := range t.msgs {
			if !isUnresolvedTool(m) {
				continue
			}
			var ids []string
			for id, tm := range t.tools {
				if tm == m {
					ids = append(ids, id)
				}
			}
			inPending := false
			for _, pm := range t.pending {
				if pm == m {
					inPending = true
					break
				}
			}
			appendStub(m, ids, inPending, 0)
		}
		if len(out) > maxPersistedPendingTools {
			out = out[len(out)-maxPersistedPendingTools:]
		}
		return out
	}

	hasUnresolvedBefore := func(loc TranscriptLoc) bool {
		if !includeTools {
			return false
		}
		for _, dt := range detached {
			if !dt.committedDone && locBefore(TranscriptLoc{At: dt.msg.at, Part: dt.msg.part}, loc) {
				return true
			}
		}
		for _, m := range t.msgs {
			if isUnresolvedTool(m) && locBefore(TranscriptLoc{At: m.at, Part: m.part}, loc) {
				return true
			}
		}
		return false
	}

	safeBufferedBoundary := func() int64 {
		if len(t.msgs) > 0 && t.msgs[0] != nil {
			if t.msgs[0].at >= startOffset {
				return t.msgs[0].at
			}
			return startOffset
		}
		if t.offset >= startOffset {
			return t.offset
		}
		return startOffset
	}

	if state != nil {
		state.ReadOversizedLine = false
		state.SnapshotPending = snapshotPending
		state.HasUnresolvedBefore = hasUnresolvedBefore
		state.SafeBoundary = safeBufferedBoundary
	}

	emitOne := func(m *Message) {
		if stopped || m == nil || m.wbHidden || m.compact || m.Kind == "retry" {
			forgetToolRefs(m)
			return
		}
		if m.Kind == "tool" && !includeTools {
			forgetToolRefs(m)
			return
		}
		visibleSeq++
		out := m.Output
		if m.fullOutput != "" {
			out = m.fullOutput
		}
		loc := TranscriptLoc{At: m.at, Part: m.part}
		if !visit(walkedMessage{
			Msg:        m,
			Loc:        loc,
			LineAt:     m.at,
			Turn:       visibleSeq,
			ToolOutput: out,
		}) {
			forgetToolRefs(m)
			stopped = true
			stoppedAt = max(startOffset, m.at)
			return
		}
		if isUnresolvedTool(m) {
			detachTool(m, visibleSeq)
		} else {
			forgetToolRefs(m)
		}
	}

	emitDetachedUpdates := func(curLineAt int64) {
		if !includeTools || len(detached) == 0 || stopped {
			return
		}
		kept := detached[:0]
		for _, dt := range detached {
			m := dt.msg
			out := m.Output
			if m.fullOutput != "" {
				out = m.fullOutput
			}
			doneNow := m.ToolDone && !m.ToolRunning
			changed := len(out) != dt.lastOutLen || m.Error != dt.lastErr || doneNow != dt.lastDone
			if changed && !stopped {
				if !visit(walkedMessage{
					Msg:        m,
					Loc:        TranscriptLoc{At: m.at, Part: m.part},
					LineAt:     curLineAt,
					Turn:       dt.turn,
					ToolOutput: out,
					Update:     true,
				}) {
					// Caller yielded/rejected this update before accepting it:
					// stop at curLineAt and keep dt uncommitted so snapshotPending
					// persists the stub and the next pass replays curLineAt cleanly.
					stopped = true
					stoppedAt = max(startOffset, curLineAt)
					kept = append(kept, dt)
					continue
				}
				dt.lastOutLen = len(out)
				dt.lastErr = m.Error
				dt.lastDone = doneNow
				dt.committedDone = doneNow
			}
			if dt.committedDone {
				forgetToolRefs(m)
				continue
			}
			kept = append(kept, dt)
		}
		detached = kept
	}

	isSettled := func(idx int, forceAll bool) bool {
		if forceAll {
			return true
		}
		m := t.msgs[idx]
		// Claude streams one assistant API message across multiple JSONL lines
		// with the same Message.ID, merging them onto the last message.
		if idx == len(t.msgs)-1 && m.Kind == "assistant" && t.lastID != "" {
			return false
		}
		if includeTools && (m.Kind == "tool" || (m.Kind == "ask" && m.Name == "AskUserQuestion")) {
			if m.ToolDone && !m.ToolRunning {
				return true
			}
			// Keep an unresolved tool call around briefly for its matching
			// result, then release it into bounded detached tracking so memory
			// stays bounded on large logs while delayed results still pair.
			if userTurns-addedUserTurn[m] < 2 && len(t.msgs) <= maxBufferedWalkMsgs {
				return false
			}
		}
		return true
	}

	flush := func(forceAll bool) {
		for len(t.msgs) > 0 {
			if !isSettled(0, forceAll) {
				break
			}
			m := t.msgs[0]
			t.msgs[0] = nil
			t.msgs = t.msgs[1:]
			emitOne(m)
			if stopped {
				break
			}
		}
		if len(t.msgs) == 0 {
			t.msgs = t.msgs[:0]
		}
	}

	linesRead := 0
	for t.offset < endOffset && !stopped {
		linesRead++
		if linesRead&31 == 0 {
			if err := ctx.Err(); err != nil {
				boundary := safeBufferedBoundary()
				if state != nil {
					state.PendingTools = snapshotPending(boundary)
				}
				return boundary, err
			}
		}
		lr, readErr := readBoundedLine(r, maxWalkLineBytes)
		if !lr.complete {
			if errors.Is(readErr, io.EOF) {
				// Normal EOF or incomplete trailing line being written by a live agent:
				// do NOT advance t.offset into the incomplete trailing line.
				break
			}
			if readErr != nil {
				boundary := safeBufferedBoundary()
				if state != nil {
					state.PendingTools = snapshotPending(boundary)
				}
				return boundary, readErr
			}
			break
		}
		t.lineAt = t.offset
		t.offset += lr.totalBytes

		prevLen := len(t.msgs)
		if lr.oversized {
			if state != nil {
				state.ReadOversizedLine = true
			}
			parseOversizedJSONLLine(t, lr.oversizedF)
		} else if len(lr.line) > 0 {
			t.line(lr.line)
		}
		for i := prevLen; i < len(t.msgs); i++ {
			m := t.msgs[i]
			if m.Kind == "user" && !m.compact {
				userTurns++
			}
			addedUserTurn[m] = userTurns
		}
		if !includeTools && len(t.tools) > 0 {
			clear(t.tools)
			t.pending = t.pending[:0]
		}
		emitDetachedUpdates(t.lineAt)
		if !stopped {
			flush(false)
		}
		if !stopped && lr.oversized && t.offset < endOffset && len(t.msgs) == 0 &&
			state != nil && state.YieldAfterOversized != nil && state.YieldAfterOversized() {
			break
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			boundary := safeBufferedBoundary()
			if state != nil {
				state.PendingTools = snapshotPending(boundary)
			}
			return boundary, readErr
		}
	}

	if !stopped {
		flush(true)
	}
	if stopped {
		if state != nil {
			state.PendingTools = snapshotPending(stoppedAt)
		}
		return stoppedAt, nil
	}
	if state != nil {
		state.PendingTools = snapshotPending(0)
	}
	return t.offset, nil
}
