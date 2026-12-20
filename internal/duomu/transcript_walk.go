package duomu

import (
	"bufio"
	"context"
	"errors"
	"io"
)

const walkReadBufSize = 64 << 10 // 64 KiB fixed bufio.Reader buffer

// maxWalkLineBytes caps memory allocated for any single JSONL line during
// streaming walks. Lines exceeding this limit are drained in fixed chunks so
// subsequent line byte offsets remain exact without risking OOM.
var maxWalkLineBytes = 8 << 20 // 8 MiB

type walkedMessage struct {
	Msg        *Message
	Loc        TranscriptLoc
	Turn       int
	ToolOutput string
}

// readBoundedLine reads one newline-terminated line using fixed-size ReadSlice
// chunks so a single giant record never causes unbounded allocation.
// When complete is false (EOF reached without '\n'), the caller must not
// advance its committed file offset past the incomplete trailing line.
func readBoundedLine(r *bufio.Reader, maxBytes int) (line []byte, totalBytes int64, complete bool, oversized bool, err error) {
	var buf []byte
	for {
		chunk, sliceErr := r.ReadSlice('\n')
		n := len(chunk)
		if n > 0 {
			totalBytes += int64(n)
			if !oversized {
				if maxBytes > 0 && len(buf)+n > maxBytes {
					oversized = true
					buf = nil
				} else if sliceErr == nil && len(buf) == 0 {
					// Fast path: full line fit in one ReadSlice chunk.
					// Copy so the next ReadSlice cannot overwrite it.
					line = make([]byte, n)
					copy(line, chunk)
					return line, totalBytes, true, false, nil
				} else {
					buf = append(buf, chunk...)
				}
			}
		}
		if sliceErr == nil {
			// Found '\n'.
			return buf, totalBytes, true, oversized, nil
		}
		if errors.Is(sliceErr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(sliceErr, io.EOF) {
			if totalBytes == 0 {
				return nil, 0, false, false, io.EOF
			}
			// Incomplete trailing line without '\n'.
			return nil, totalBytes, false, oversized, io.EOF
		}
		return nil, totalBytes, false, oversized, sliceErr
	}
}

// walkTranscript streams an agent JSONL log once using the regular transcript
// line parser so privacy boundaries (wbHidden), compaction handling, and
// message merging match the live conversation view while bounding memory.
//
// The returned int64 is always a safe committed resume boundary:
//   - On normal EOF, it is the exact end of the last complete '\n'-terminated
//     line (never advancing past an incomplete trailing line).
//   - When visit returns false (stop/yield), it is the byte offset of that
//     uncommitted message (never skipping buffered or unvisited messages).
//   - On context cancellation or read error, it is the earliest buffered
//     unemitted message offset (or the last complete line offset if none).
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

	r := bufio.NewReaderSize(io.NewSectionReader(f, startOffset, endOffset-startOffset), walkReadBufSize)

	const maxBufferedWalkMsgs = 64
	addedUserTurn := map[*Message]int{}
	userTurns := 0
	visibleSeq := 0
	stopped := false
	stoppedAt := startOffset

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
			stoppedAt = max(startOffset, m.at)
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
				return safeBufferedBoundary(), err
			}
		}
		line, totalBytes, complete, oversized, readErr := readBoundedLine(r, maxWalkLineBytes)
		if !complete {
			if errors.Is(readErr, io.EOF) {
				// Normal EOF or incomplete trailing line being written by a live agent:
				// do NOT advance t.offset into the incomplete trailing line.
				break
			}
			if readErr != nil {
				return safeBufferedBoundary(), readErr
			}
			break
		}
		t.lineAt = t.offset
		t.offset += totalBytes

		if !oversized && len(line) > 0 {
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
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return safeBufferedBoundary(), readErr
		}
	}

	if !stopped {
		flush(true)
	}
	if stopped {
		return stoppedAt, nil
	}
	return t.offset, nil
}
