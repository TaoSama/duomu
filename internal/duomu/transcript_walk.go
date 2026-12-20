package duomu

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const walkReadBufSize = 64 << 10 // 64 KiB fixed bufio.Reader buffer

// maxWalkLineBytes caps memory allocated for any single JSONL line during
// streaming walks. Lines exceeding this limit keep a bounded head + tail slice
// (total <= maxWalkLineBytes) so valid oversized records stay searchable and
// subsequent line byte offsets remain exact without risking OOM.
var maxWalkLineBytes = 8 << 20 // 8 MiB

type walkedMessage struct {
	Msg        *Message
	Loc        TranscriptLoc
	Turn       int
	ToolOutput string
}

type boundedLineResult struct {
	line       []byte // full line when !oversized
	head       []byte // bounded head when oversized
	tail       []byte // bounded rolling tail when oversized
	totalBytes int64
	complete   bool
	oversized  bool
}

// readBoundedLine reads one newline-terminated line using fixed-size ReadSlice
// chunks so a single giant record never causes unbounded allocation.
// When complete is false (EOF reached without '\n'), the caller must not
// advance its committed file offset past the incomplete trailing line.
func readBoundedLine(r *bufio.Reader, maxBytes int) (boundedLineResult, error) {
	var res boundedLineResult
	var buf []byte
	var tailBuf []byte
	headCap := max(256, maxBytes*3/4)
	tailCap := max(128, maxBytes-headCap)

	appendTail := func(chunk []byte) {
		if len(chunk) >= tailCap {
			if cap(tailBuf) < tailCap {
				tailBuf = make([]byte, tailCap)
			} else {
				tailBuf = tailBuf[:tailCap]
			}
			copy(tailBuf, chunk[len(chunk)-tailCap:])
			return
		}
		need := len(tailBuf) + len(chunk)
		if need > tailCap {
			drop := need - tailCap
			copy(tailBuf, tailBuf[drop:])
			tailBuf = tailBuf[:len(tailBuf)-drop]
		}
		tailBuf = append(tailBuf, chunk...)
	}

	for {
		chunk, sliceErr := r.ReadSlice('\n')
		n := len(chunk)
		if n > 0 {
			res.totalBytes += int64(n)
			if !res.oversized {
				if maxBytes > 0 && len(buf)+n > maxBytes {
					res.oversized = true
					// Freeze head up to headCap and seed rolling tail from remainder.
					if len(buf) > headCap {
						res.head = make([]byte, headCap)
						copy(res.head, buf[:headCap])
						appendTail(buf[headCap:])
					} else {
						rem := headCap - len(buf)
						take := min(rem, n)
						res.head = make([]byte, len(buf)+take)
						copy(res.head, buf)
						copy(res.head[len(buf):], chunk[:take])
						if take < n {
							appendTail(chunk[take:])
						}
					}
					buf = nil
				} else if sliceErr == nil && len(buf) == 0 {
					// Fast path: full line fit in one ReadSlice chunk.
					res.line = make([]byte, n)
					copy(res.line, chunk)
					res.complete = true
					return res, nil
				} else {
					buf = append(buf, chunk...)
				}
			} else {
				appendTail(chunk)
			}
		}
		if sliceErr == nil {
			res.complete = true
			if res.oversized {
				res.tail = tailBuf
			} else {
				res.line = buf
			}
			return res, nil
		}
		if errors.Is(sliceErr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(sliceErr, io.EOF) {
			if res.totalBytes == 0 {
				return res, io.EOF
			}
			// Incomplete trailing line without '\n'.
			return res, io.EOF
		}
		return res, sliceErr
	}
}

// decodePartialJSONString decodes JSON string content starting right after the
// opening quote up to either an unescaped closing quote or the end of src.
func decodePartialJSONString(src []byte) string {
	var out strings.Builder
	out.Grow(min(len(src), 4096))
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '"' {
			break
		}
		if c == '\\' {
			if i+1 >= len(src) {
				break
			}
			i++
			switch src[i] {
			case '"', '\\', '/':
				out.WriteByte(src[i])
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case 'b':
				out.WriteByte('\b')
			case 'f':
				out.WriteByte('\f')
			case 'u':
				if i+4 < len(src) {
					if v, err := strconv.ParseUint(string(src[i+1:i+5]), 16, 32); err == nil {
						out.WriteRune(rune(v))
						i += 4
					}
				}
			default:
				out.WriteByte(src[i])
			}
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

func extractJSONStringField(src []byte, key string) (string, bool) {
	pat := []byte(`"` + key + `"`)
	pos := 0
	for {
		idx := bytes.Index(src[pos:], pat)
		if idx < 0 {
			return "", false
		}
		j := pos + idx + len(pat)
		for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
			j++
		}
		if j < len(src) && src[j] == ':' {
			j++
			for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
				j++
			}
			if j < len(src) && src[j] == '"' {
				return decodePartialJSONString(src[j+1:]), true
			}
		}
		pos += idx + len(pat)
	}
}

func decodeOversizedTailFragment(tail []byte) string {
	// Skip leading UTF-8 continuation bytes if the rolling buffer split a rune.
	start := 0
	for start < len(tail) && !utf8.RuneStart(tail[start]) {
		start++
	}
	// If the buffer started in the middle of a JSON escape sequence, skip one char.
	s := tail[start:]
	if len(s) > 0 && s[0] == '\\' && len(s) > 1 {
		s = s[1:]
	}
	return decodePartialJSONString(s)
}

// parseOversizedJSONLLine synthesizes a bounded searchable message or tool
// result from a >maxWalkLineBytes JSONL record instead of silently dropping it.
func parseOversizedJSONLLine(t *transcript, head, tail []byte) bool {
	tsStr, _ := extractJSONStringField(head, "timestamp")
	ts := timestampMillis(tsStr)

	tailFrag := strings.TrimRight(decodeOversizedTailFragment(tail), "\r\n")
	combine := func(headText string) string {
		headText = strings.TrimRight(headText, "\r\n")
		if tailFrag == "" {
			return headText
		}
		if headText == "" {
			return tailFrag
		}
		return headText + "\n…\n" + tailFrag
	}

	// 1. Claude tool_result or Codex function_call_output pairing.
	if callID, ok := extractJSONStringField(head, "tool_use_id"); ok && callID != "" {
		headContent, _ := extractJSONStringField(head, "content")
		combined := combine(headContent)
		isErr := bytes.Contains(head, []byte(`"is_error":true`)) || bytes.Contains(head, []byte(`"is_error": true`))
		if m := t.tools[callID]; m != nil {
			m.setToolResult(combined, isErr)
			if ts != 0 {
				m.ToolEndAt = ts
			}
			return true
		}
		if combined != "" {
			m := &Message{Kind: "tool", Name: "Tool", LoggedAt: ts, ToolAt: ts, keepFullOut: t.captureFullOut}
			m.setToolResult(combined, isErr)
			t.add(m)
			return true
		}
		return false
	}
	if callID, ok := extractJSONStringField(head, "call_id"); ok && callID != "" {
		if headOut, hasOut := extractJSONStringField(head, "output"); hasOut {
			combined := combine(headOut)
			if m := t.tools[callID]; m != nil {
				m.setToolResult(combined, false)
				if ts != 0 {
					m.ToolEndAt = ts
				}
				return true
			}
			if combined != "" {
				m := &Message{Kind: "tool", Name: "Tool", LoggedAt: ts, ToolAt: ts, keepFullOut: t.captureFullOut}
				m.setToolResult(combined, false)
				t.add(m)
				return true
			}
			return false
		}
	}

	// 2. Regular user / assistant message.
	typ, _ := extractJSONStringField(head, "type")
	role, _ := extractJSONStringField(head, "role")
	kind := "assistant"
	if typ == "user" || role == "user" {
		kind = "user"
	}
	headText, ok := extractJSONStringField(head, "text")
	if !ok || headText == "" {
		headText, _ = extractJSONStringField(head, "content")
	}
	combined := combine(headText)
	if strings.TrimSpace(combined) == "" {
		return false
	}
	if kind == "user" {
		if isWBAskPrompt(combined) {
			t.wbTurn = true
			return false
		}
		t.wbTurn = false
	}
	t.add(&Message{
		Kind:     kind,
		Text:     combined,
		LoggedAt: ts,
		wbHidden: t.wbTurn,
	})
	return true
}

// walkTranscript streams an agent JSONL log once using the regular transcript
// line parser so privacy boundaries (wbHidden), compaction handling, and
// message merging match the live conversation view while bounding memory.
//
// The returned int64 is always a safe committed resume boundary:
//   - On normal EOF with all tool calls settled, it is the exact end of the
//     last complete '\n'-terminated line (never advancing past an incomplete
//     trailing line).
//   - On normal EOF with an unresolved tool call still awaiting its result, it
//     holds back at the earliest unresolved tool call's byte offset so the next
//     incremental pass re-populates tool pairing state and never drops a
//     cross-batch tool_result.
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
		lr, readErr := readBoundedLine(r, maxWalkLineBytes)
		if !lr.complete {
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
		t.offset += lr.totalBytes

		prevLen := len(t.msgs)
		if lr.oversized {
			parseOversizedJSONLLine(t, lr.head, lr.tail)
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
		flush(false)
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return safeBufferedBoundary(), readErr
		}
	}

	// Before force-flushing remaining buffered messages at EOF, check if any
	// unresolved tool call is still awaiting its tool_result. Holding the
	// resume boundary back to that tool call guarantees a cross-batch
	// tool_result appended later still pairs cleanly.
	hasUnsettledTool := false
	unsettledToolAt := t.offset
	if !stopped && includeTools {
		for _, m := range t.msgs {
			if m == nil {
				continue
			}
			if (m.Kind == "tool" || (m.Kind == "ask" && m.Name == "AskUserQuestion")) && (!m.ToolDone || m.ToolRunning) {
				if !hasUnsettledTool || m.at < unsettledToolAt {
					hasUnsettledTool = true
					unsettledToolAt = max(startOffset, m.at)
				}
			}
		}
	}

	if !stopped {
		flush(true)
	}
	if stopped {
		return stoppedAt, nil
	}
	if hasUnsettledTool {
		return unsettledToolAt, nil
	}
	return t.offset, nil
}
