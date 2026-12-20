package duomu

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	oversizedFieldHeadCap     = 256 << 10
	oversizedFieldTailCap     = 256 << 10
	oversizedLineSampleBudget = 2 << 20 // Maximum decoded sample bytes across visible fields.
)

type boundedLineResult struct {
	line       []byte               // full line when !oversized
	oversizedF *oversizedHeadFields // complete streaming parse when oversized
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
	var stream *oversizedJSONStream

	for {
		chunk, sliceErr := r.ReadSlice('\n')
		n := len(chunk)
		if n > 0 {
			res.totalBytes += int64(n)
			if !res.oversized {
				if maxBytes > 0 && len(buf)+n > maxBytes {
					res.oversized = true
					stream = newOversizedJSONStream()
					if len(buf) > 0 {
						stream.Write(buf)
						buf = nil
					}
					stream.Write(chunk)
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
				stream.Write(chunk)
			}
		}
		if sliceErr == nil {
			res.complete = true
			if res.oversized {
				res.oversizedF = stream.Finish()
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

// boundedStringSampler keeps a bounded head + rolling tail of a streamed JSON
// string value so both head and tail content remain searchable in O(1) memory.
type boundedStringSampler struct {
	headCap  int
	tailCap  int
	head     []byte
	tail     []byte
	tailNext int // oldest byte when the ring is full
	overflow bool
}

func newBoundedStringSampler(budget *int) *boundedStringSampler {
	if budget == nil || *budget <= 0 {
		return nil
	}
	hCap := min(oversizedFieldHeadCap, *budget/2)
	tCap := min(oversizedFieldTailCap, *budget-hCap)
	if hCap <= 0 && tCap <= 0 {
		return nil
	}
	*budget -= hCap + tCap
	return &boundedStringSampler{headCap: hCap, tailCap: tCap}
}

func (s *boundedStringSampler) writeBytes(p []byte) {
	if s == nil || len(p) == 0 {
		return
	}
	if !s.overflow {
		rem := s.headCap - len(s.head)
		if len(p) <= rem {
			s.head = append(s.head, p...)
			return
		}
		if rem > 0 {
			s.head = append(s.head, p[:rem]...)
			p = p[rem:]
		}
		s.overflow = true
	}
	if s.tailCap <= 0 || len(p) == 0 {
		return
	}
	if cap(s.tail) == 0 {
		s.tail = make([]byte, 0, s.tailCap)
	}
	if len(p) >= s.tailCap {
		s.tail = s.tail[:s.tailCap]
		copy(s.tail, p[len(p)-s.tailCap:])
		s.tailNext = 0
		return
	}
	fill := min(s.tailCap-len(s.tail), len(p))
	s.tail = append(s.tail, p[:fill]...)
	p = p[fill:]
	n := copy(s.tail[s.tailNext:], p)
	copy(s.tail, p[n:])
	s.tailNext = (s.tailNext + len(p)) % s.tailCap
}

func (s *boundedStringSampler) writeByte(b byte) {
	if s == nil {
		return
	}
	var tmp [1]byte
	tmp[0] = b
	s.writeBytes(tmp[:])
}

func (s *boundedStringSampler) String() string {
	if s == nil {
		return ""
	}
	if !s.overflow {
		return string(s.head)
	}
	// The head's last rune can be split by the byte cap. Only inspect that
	// rune, since a fixed-width suffix can begin inside the preceding rune.
	h := s.head
	if len(h) != 0 {
		start := len(h) - 1
		for start > 0 && len(h)-start < utf8.UTFMax && !utf8.RuneStart(h[start]) {
			start--
		}
		if !utf8.FullRune(h[start:]) {
			h = h[:start]
		}
	}
	t := string(s.tail[s.tailNext:]) + string(s.tail[:s.tailNext])
	start := 0
	for start < len(t) && !utf8.RuneStart(t[start]) {
		start++
	}
	hStr := strings.TrimRight(string(h), "\r\n")
	tStr := strings.TrimRight(t[start:], "\r\n")
	if tStr == "" {
		return hStr
	}
	if hStr == "" {
		return tStr
	}
	return hStr + "\n…\n" + tStr
}

// parseOversizedJSONLLine applies the exact engine-specific record-type and
// visibility rules of claudeLine, codexLine, and agyLine to the streaming-parsed
// fields of a >maxWalkLineBytes JSONL record.
func parseOversizedJSONLLine(t *transcript, hf *oversizedHeadFields) bool {
	if hf == nil {
		return false
	}
	topType := hf.topType
	tsStr := hf.timestamp
	if tsStr == "" {
		tsStr = hf.createdAt
	}
	ts := timestampMillis(tsStr)

	switch t.format {
	case "claude":
		// Enforce the exact visibility rules of claudeLine (chat.go:333):
		// sidechains, compact summaries, queue-operations, system lines, and
		// non-peer meta records never enter visible transcript search.
		if hf.isSidechain || hf.isCompactSummary {
			return false
		}
		if hf.isMeta {
			if topType != "user" || hf.originKind != "peer" || (hf.originName != "Duomu" && hf.originName != "Collie") {
				return false
			}
			body := stripPeerHead(strings.TrimRight(hf.originBody, "\r\n"))
			if strings.TrimSpace(body) == "" {
				return false
			}
			t.add(&Message{Kind: "user", Text: body, LoggedAt: ts})
			t.lastID = ""
			return true
		}
		switch topType {
		case "attachment":
			if hf.attachType != "queued_command" {
				return false
			}
			kind := hf.attachOriginKind
			text := strings.TrimRight(hf.attachPrompt, "\r\n")
			if body, ok := collieBody(text); ok {
				text, kind = body, "human"
			}
			if kind != "human" || strings.TrimSpace(text) == "" || noise(text) {
				return false
			}
			t.add(&Message{Kind: "user", Text: strings.TrimSpace(text), LoggedAt: ts})
			t.lastID = ""
			return true
		case "user":
			if hf.claudeToolResultID != "" {
				combined := strings.TrimRight(hf.claudeToolContent, "\r\n")
				if m := t.tools[hf.claudeToolResultID]; m != nil {
					m.ToolEndAt = ts
					m.setToolResult(combined, hf.claudeToolIsErr)
					return true
				}
				return false
			}
			rawText := hf.msgContentStr
			if rawText == "" && len(hf.claudeBlockTexts) > 0 {
				rawText = strings.Join(hf.claudeBlockTexts, "\n")
			}
			combined := unwrapPastedContent(strings.TrimRight(rawText, "\r\n"))
			if body, ok := collieBody(combined); ok {
				combined = body
			}
			if strings.TrimSpace(combined) == "" || noise(combined) || isClaudeCompactContinuation(combined) {
				return false
			}
			return t.addClaudeUser(combined, false, ts)
		case "assistant":
			if len(hf.claudeBlockTexts) == 0 {
				return false
			}
			combined := strings.TrimRight(strings.Join(hf.claudeBlockTexts, "\n"), "\r\n")
			if strings.TrimSpace(combined) == "" {
				return false
			}
			if n := len(t.msgs); n > 0 && hf.msgID != "" && t.lastID == hf.msgID && t.msgs[n-1].Kind == "assistant" {
				t.msgs[n-1].Text += "\n\n" + combined
				if t.msgs[n-1].LoggedAt == 0 {
					t.msgs[n-1].LoggedAt = ts
				}
			} else {
				t.add(&Message{Kind: "assistant", Text: combined, LoggedAt: ts})
			}
			if hf.msgID != "" {
				t.lastID = hf.msgID
			}
			return true
		default:
			return false
		}

	case "codex":
		// Enforce codexLine visibility rules (chat.go:487):
		// only response_item messages (user/assistant) and paired tool outputs.
		if hf.compactionOutput || topType != "response_item" {
			return false
		}
		switch hf.payloadType {
		case "message":
			if hf.payloadRole != "user" && hf.payloadRole != "assistant" {
				return false
			}
			combined := strings.TrimRight(strings.Join(hf.payloadTexts, "\n\n"), "\r\n")
			if strings.TrimSpace(combined) == "" {
				return false
			}
			if hf.payloadRole == "user" && noise(combined) {
				return false
			}
			t.add(&Message{Kind: hf.payloadRole, Text: combined, LoggedAt: ts})
			return true
		case "function_call_output", "custom_tool_call_output":
			if hf.payloadCallID == "" {
				return false
			}
			m := t.tools[hf.payloadCallID]
			if m == nil {
				return false
			}
			combined := strings.TrimRight(hf.payloadOutput, "\r\n")
			if m.ToolEndAt == 0 && ts != 0 {
				m.ToolEndAt = ts
			}
			m.ToolRunning = false
			m.setToolResult(combined, false)
			return true
		default:
			return false
		}

	case "agy":
		// Enforce agyLine visibility rules (chat.go:646).
		switch topType {
		case "USER_INPUT":
			combined := strings.TrimRight(hf.topContent, "\r\n")
			if m := agyRequestRe.FindStringSubmatch(combined); m != nil {
				combined = m[1]
			} else if noise(combined) {
				return false
			}
			if strings.TrimSpace(combined) == "" {
				return false
			}
			t.add(&Message{Kind: "user", Text: combined, LoggedAt: ts})
			t.asked = agyTime(tsStr)
			return true
		case "PLANNER_RESPONSE":
			combined := strings.TrimRight(hf.topContent, "\r\n")
			if strings.TrimSpace(combined) == "" {
				return false
			}
			t.add(&Message{Kind: "assistant", Text: combined, LoggedAt: ts})
			return true
		case "GENERIC":
			if len(t.pending) == 0 {
				return false
			}
			m := t.pending[0]
			t.pending = t.pending[1:]
			m.ToolEndAt = ts
			output := agyOutput(strings.TrimRight(hf.topContent, "\r\n"))
			m.finishTurnTool(output, false, agyTurnFailure(m.Name, output))
			return true
		case "ERROR_MESSAGE":
			raw := hf.topContent
			if strings.TrimSpace(raw) == "" {
				raw = hf.topError
			}
			return t.addAgyError(strings.TrimRight(raw, "\r\n"), agyTime(tsStr))
		default:
			return false
		}

	default:
		return false
	}
}
