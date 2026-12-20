package duomu

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
)

type walkedMessage struct {
	Msg        *Message
	Loc        TranscriptLoc
	Turn       int
	ToolOutput string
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
	resolved := resolveTranscriptPath(path, format)
	f, release, err := openTranscript(ctx, resolved, format, nil)
	if err != nil {
		return startOffset, err
	}
	defer release()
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

	r := bufio.NewReaderSize(io.NewSectionReader(f, startOffset, endOffset-startOffset), 1<<20)

	const maxBufferedWalkMsgs = 64
	addedUserTurn := map[*Message]int{}
	userTurns := 0
	visibleSeq := 0
	stopped := false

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

	emitOne := func(m *Message) {
		forgetToolRefs(m)
		if stopped || m == nil || m.wbHidden || m.compact || m.Kind == "retry" {
			return
		}
		if m.Kind == "tool" && !includeTools {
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
			Turn:       visibleSeq,
			ToolOutput: out,
		}) {
			stopped = true
		}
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
			// result, then release it so memory stays bounded on large logs.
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
				return t.offset, err
			}
		}
		line, readErr := r.ReadBytes('\n')
		if len(line) == 0 {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				return t.offset, readErr
			}
			continue
		}
		if errors.Is(readErr, io.EOF) && !strings.HasSuffix(string(line), "\n") {
			// Incomplete trailing line being written by a live agent.
			break
		}
		t.lineAt = t.offset
		t.offset += int64(len(line))

		prevLen := len(t.msgs)
		t.line(line)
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
		flush(false)
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return t.offset, readErr
		}
	}

	if !stopped {
		flush(true)
	}
	return t.offset, nil
}
