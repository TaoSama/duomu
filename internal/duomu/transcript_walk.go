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

const (
	walkReadBufSize          = 64 << 10 // 64 KiB fixed bufio.Reader buffer
	maxWalkDetachedTools     = 256      // bounded in-flight detached unresolved tool calls per walk
	maxPersistedPendingTools = 64       // bounded unresolved tool stubs persisted across incremental batches
)

// maxWalkLineBytes caps memory allocated for any single JSONL line during
// streaming walks. Lines exceeding this limit keep a bounded head + tail slice
// (total <= maxWalkLineBytes) so valid oversized records stay searchable and
// subsequent line byte offsets remain exact without risking OOM.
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
		if len(chunk) == 0 {
			return
		}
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
					// Freeze head up to headCap and seed rolling tail from remainder
					// AND the current crossing chunk so tail bytes right past
					// maxBytes are never dropped.
					if len(buf) > headCap {
						res.head = make([]byte, headCap)
						copy(res.head, buf[:headCap])
						appendTail(buf[headCap:])
						appendTail(chunk)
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

// decodePartialJSONStringWithEnd decodes JSON string content starting right
// after the opening quote up to either an unescaped closing quote or the end of
// src. Returns the decoded text, the byte offset right after the closing quote
// (or len(src)), and whether an unescaped closing quote was found.
func decodePartialJSONStringWithEnd(src []byte, maxDecoded int) (string, int, bool) {
	var out strings.Builder
	growCap := min(len(src), 4096)
	if maxDecoded > 0 && growCap > maxDecoded {
		growCap = maxDecoded
	}
	out.Grow(growCap)
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '"' {
			return out.String(), i + 1, true
		}
		if c == '\\' {
			if i+1 >= len(src) {
				return out.String(), len(src), false
			}
			i++
			if maxDecoded <= 0 || out.Len() < maxDecoded {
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
			} else if src[i] == 'u' && i+4 < len(src) {
				i += 4
			}
			continue
		}
		if maxDecoded <= 0 || out.Len() < maxDecoded {
			out.WriteByte(c)
		}
	}
	return out.String(), len(src), false
}

// splitOversizedTail separates the decoded tail of the truncated giant JSON
// string from any trailing JSON metadata that follows its closing quote.
func splitOversizedTail(tail []byte) (tailText string, trailingJSON []byte) {
	start := 0
	for start < len(tail) && !utf8.RuneStart(tail[start]) {
		start++
	}
	s := tail[start:]
	// If the rolling tail starts on a backslash, skip the full 2-byte escape
	// sequence so an escaped quote \" is never misread as the closing quote.
	if len(s) >= 2 && s[0] == '\\' {
		s = s[2:]
	}
	decoded, endIdx, foundQuote := decodePartialJSONStringWithEnd(s, 0)
	if foundQuote && endIdx < len(s) {
		return decoded, s[endIdx:]
	}
	return decoded, nil
}

func skipJSONWS(src []byte, i int) int {
	for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n') {
		i++
	}
	return i
}

// scanJSONStringRaw advances past a JSON string starting at the opening quote
// src[i] == '"', returning the index right after the closing quote (or len(src))
// and whether the closing quote was reached.
func scanJSONStringRaw(src []byte, i int) (int, bool) {
	if i >= len(src) || src[i] != '"' {
		return i, false
	}
	i++
	for i < len(src) {
		c := src[i]
		if c == '\\' {
			i += 2
			continue
		}
		if c == '"' {
			return i + 1, true
		}
		i++
	}
	return len(src), false
}

// scanJSONValueOutsideStrings scans a JSON fragment (such as trailingJSON after
// a closing quote) skipping quoted string values, and reports matching key/value
// pairs for bool or string keys without false positives from message contents.
func scanTrailingJSONMeta(trailing []byte) (bools map[string]bool, strs map[string]string) {
	if len(trailing) == 0 {
		return nil, nil
	}
	for i := 0; i < len(trailing); {
		if trailing[i] != '"' {
			i++
			continue
		}
		key, afterKey, closed := decodePartialJSONStringWithEnd(trailing[i+1:], 64)
		if !closed {
			break
		}
		j := skipJSONWS(trailing, i+1+afterKey)
		if j >= len(trailing) || trailing[j] != ':' {
			i = j
			continue
		}
		j = skipJSONWS(trailing, j+1)
		if j >= len(trailing) {
			break
		}
		switch trailing[j] {
		case '"':
			val, afterVal, valClosed := decodePartialJSONStringWithEnd(trailing[j+1:], 256)
			if strs == nil {
				strs = map[string]string{}
			}
			if _, exists := strs[key]; !exists {
				strs[key] = val
			}
			if !valClosed {
				return bools, strs
			}
			i = j + 1 + afterVal
		case 't':
			if bytes.HasPrefix(trailing[j:], []byte("true")) {
				end := j + 4
				if end == len(trailing) || trailing[end] == ',' || trailing[end] == '}' || trailing[end] == ']' || trailing[end] == ' ' || trailing[end] == '\t' || trailing[end] == '\r' || trailing[end] == '\n' {
					if bools == nil {
						bools = map[string]bool{}
					}
					bools[key] = true
					i = end
					continue
				}
			}
			i = j + 1
		case 'f':
			if bytes.HasPrefix(trailing[j:], []byte("false")) {
				i = j + 5
				continue
			}
			i = j + 1
		default:
			i = j + 1
		}
	}
	return bools, strs
}

type oversizedHeadFields struct {
	topType          string
	timestamp        string
	createdAt        string
	subtype          string
	topContent       string
	topError         string
	isSidechain      bool
	isMeta           bool
	isCompactSummary bool

	originKind string
	originName string
	originBody string

	attachType       string
	attachOriginKind string
	attachPrompt     string

	// Claude message fields
	msgID              string
	msgContentStr      string
	claudeBlockTexts   []string
	claudeToolResultID string
	claudeToolContent  string
	claudeToolIsErr    bool

	// Codex fields
	compactionOutput bool
	payloadType      string
	payloadRole      string
	payloadCallID    string
	payloadOutput    string
	payloadTexts     []string

	// Which JSON path (and block type) was truncated by headCap, so tailText
	// is only appended to the field that actually overflowed into tail.
	truncatedPath      string
	truncatedBlockType string
}

// scanOversizedHead parses structural metadata and bounded text fields from the
// truncated head of an oversized JSONL object while strictly tracking JSON
// nesting depth so inner message text never mimics top-level metadata.
func scanOversizedHead(head []byte) oversizedHeadFields {
	var f oversizedHeadFields
	const maxHeadFieldText = 1 << 20 // 1 MiB cap per extracted head text field

	i := skipJSONWS(head, 0)
	if i >= len(head) || head[i] != '{' {
		return f
	}

	var parseObject func(pos int, path string) int
	var parseArray func(pos int, path string) int
	var skipValue func(pos int) int

	skipValue = func(pos int) int {
		pos = skipJSONWS(head, pos)
		if pos >= len(head) {
			return len(head)
		}
		switch head[pos] {
		case '"':
			next, _ := scanJSONStringRaw(head, pos)
			return next
		case '{':
			depth := 0
			for pos < len(head) {
				switch head[pos] {
				case '"':
					pos, _ = scanJSONStringRaw(head, pos)
					continue
				case '{':
					depth++
				case '}':
					depth--
					if depth == 0 {
						return pos + 1
					}
				}
				pos++
			}
			return len(head)
		case '[':
			depth := 0
			for pos < len(head) {
				switch head[pos] {
				case '"':
					pos, _ = scanJSONStringRaw(head, pos)
					continue
				case '[':
					depth++
				case ']':
					depth--
					if depth == 0 {
						return pos + 1
					}
				}
				pos++
			}
			return len(head)
		default:
			for pos < len(head) {
				c := head[pos]
				if c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\r' || c == '\n' {
					return pos
				}
				pos++
			}
			return len(head)
		}
	}

	parseArray = func(pos int, path string) int {
		pos++ // skip '['
		for pos < len(head) {
			pos = skipJSONWS(head, pos)
			if pos >= len(head) {
				return len(head)
			}
			if head[pos] == ']' {
				return pos + 1
			}
			if head[pos] == ',' {
				pos++
				continue
			}
			if head[pos] == '{' && (path == "message.content" || path == "message.content[].content" || path == "payload.content" || path == "attachment.prompt") {
				pos = parseObject(pos, path+"[]")
			} else {
				pos = skipValue(pos)
			}
		}
		return len(head)
	}

	parseObject = func(pos int, path string) int {
		pos++ // skip '{'
		var blockType, blockText, blockToolUseID, blockContent string
		var blockIsErr bool
		flushBlock := func() {
			switch path {
			case "message.content[]":
				switch blockType {
				case "text":
					if blockText != "" {
						f.claudeBlockTexts = append(f.claudeBlockTexts, blockText)
					}
				case "tool_result":
					if blockToolUseID != "" {
						f.claudeToolResultID = blockToolUseID
						f.claudeToolContent = blockContent
						f.claudeToolIsErr = blockIsErr
					}
				}
			case "payload.content[]":
				if blockText != "" {
					f.payloadTexts = append(f.payloadTexts, blockText)
				}
			case "attachment.prompt[]":
				if blockType == "text" && blockText != "" {
					if f.attachPrompt != "" {
						f.attachPrompt += "\n"
					}
					f.attachPrompt += blockText
				}
			}
		}
		defer flushBlock()

		for pos < len(head) {
			pos = skipJSONWS(head, pos)
			if pos >= len(head) {
				return len(head)
			}
			if head[pos] == '}' {
				return pos + 1
			}
			if head[pos] == ',' {
				pos++
				continue
			}
			if head[pos] != '"' {
				pos++
				continue
			}
			key, afterKey, keyClosed := decodePartialJSONStringWithEnd(head[pos+1:], 64)
			if !keyClosed {
				return len(head)
			}
			pos = skipJSONWS(head, pos+1+afterKey)
			if pos >= len(head) || head[pos] != ':' {
				return len(head)
			}
			pos = skipJSONWS(head, pos+1)
			if pos >= len(head) {
				return len(head)
			}

			childPath := key
			if path != "" {
				childPath = path + "." + key
			}

			switch head[pos] {
			case '"':
				val, afterVal, valClosed := decodePartialJSONStringWithEnd(head[pos+1:], maxHeadFieldText)
				switch childPath {
				case "type":
					f.topType = val
				case "timestamp":
					f.timestamp = val
				case "created_at":
					f.createdAt = val
				case "subtype":
					f.subtype = val
				case "content":
					f.topContent = val
				case "error":
					f.topError = val
				case "origin.kind":
					f.originKind = val
				case "origin.name":
					f.originName = val
				case "origin.body":
					f.originBody = val
				case "attachment.type":
					f.attachType = val
				case "attachment.origin.kind":
					f.attachOriginKind = val
				case "attachment.prompt":
					f.attachPrompt = val
				case "message.id":
					f.msgID = val
				case "message.content":
					f.msgContentStr = val
				case "message.content[].type":
					blockType = val
				case "message.content[].text":
					blockText = val
				case "message.content[].tool_use_id":
					blockToolUseID = val
				case "message.content[].content":
					blockContent = val
				case "message.content[].content[].text":
					if f.claudeToolContent != "" {
						f.claudeToolContent += "\n"
					}
					f.claudeToolContent += val
				case "payload.type":
					f.payloadType = val
				case "payload.role":
					f.payloadRole = val
				case "payload.call_id":
					f.payloadCallID = val
				case "payload.output":
					f.payloadOutput = val
				case "payload.content[].text":
					blockText = val
				case "attachment.prompt[].type":
					blockType = val
				case "attachment.prompt[].text":
					blockText = val
				}
				if !valClosed {
					f.truncatedPath = childPath
					f.truncatedBlockType = blockType
					return len(head)
				}
				pos = pos + 1 + afterVal
			case '{':
				switch childPath {
				case "origin", "attachment", "attachment.origin", "message", "metadata", "payload":
					pos = parseObject(pos, childPath)
				default:
					pos = skipValue(pos)
				}
			case '[':
				switch childPath {
				case "message.content", "message.content[].content", "payload.content", "attachment.prompt":
					pos = parseArray(pos, childPath)
				default:
					pos = skipValue(pos)
				}
			case 't':
				if bytes.HasPrefix(head[pos:], []byte("true")) {
					switch childPath {
					case "isSidechain":
						f.isSidechain = true
					case "isMeta":
						f.isMeta = true
					case "isCompactSummary":
						f.isCompactSummary = true
					case "metadata.compaction_output":
						f.compactionOutput = true
					case "message.content[].is_error":
						blockIsErr = true
					}
					pos += 4
				} else {
					pos = skipValue(pos)
				}
			default:
				pos = skipValue(pos)
			}
		}
		return len(head)
	}

	parseObject(i, "")
	return f
}

// parseOversizedJSONLLine parses a >maxWalkLineBytes JSONL record using the
// same engine-specific record-type and visibility rules as claudeLine,
// codexLine, and agyLine (rejecting sidechains, meta records, compaction
// summaries, thinking blocks, developer/system messages, and unknown types)
// while keeping bounded head + tail searchable.
func parseOversizedJSONLLine(t *transcript, head, tail []byte) bool {
	hf := scanOversizedHead(head)
	tailText, trailingJSON := splitOversizedTail(tail)
	trailBools, trailStrs := scanTrailingJSONMeta(trailingJSON)

	tailFrag := strings.TrimRight(tailText, "\r\n")
	combineFor := func(headText string, allowTail bool) string {
		headText = strings.TrimRight(headText, "\r\n")
		if !allowTail || tailFrag == "" {
			return headText
		}
		if headText == "" {
			return tailFrag
		}
		return headText + "\n…\n" + tailFrag
	}

	topType := hf.topType
	if topType == "" {
		topType = trailStrs["type"]
	}
	tsStr := hf.timestamp
	if tsStr == "" {
		tsStr = trailStrs["timestamp"]
	}
	if tsStr == "" {
		tsStr = hf.createdAt
	}
	if tsStr == "" {
		tsStr = trailStrs["created_at"]
	}
	ts := timestampMillis(tsStr)

	switch t.format {
	case "claude":
		// Enforce the exact visibility rules of claudeLine (chat.go:333):
		// sidechains, compact summaries, queue-operations, system lines, and
		// non-peer meta records never enter visible transcript search.
		if hf.isSidechain || trailBools["isSidechain"] {
			return false
		}
		if hf.isCompactSummary || trailBools["isCompactSummary"] {
			return false
		}
		isMeta := hf.isMeta || trailBools["isMeta"]
		if isMeta {
			if topType != "user" || hf.originKind != "peer" || (hf.originName != "Duomu" && hf.originName != "Collie") {
				return false
			}
			body := stripPeerHead(combineFor(hf.originBody, hf.truncatedPath == "origin.body"))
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
			allowTail := hf.truncatedPath == "attachment.prompt" || (hf.truncatedPath == "attachment.prompt[].text" && hf.truncatedBlockType == "text")
			text := combineFor(hf.attachPrompt, allowTail)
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
				allowTail := hf.truncatedPath == "message.content[].content" || hf.truncatedPath == "message.content[].content[].text"
				combined := combineFor(hf.claudeToolContent, allowTail)
				isErr := hf.claudeToolIsErr || trailBools["is_error"]
				if m := t.tools[hf.claudeToolResultID]; m != nil {
					m.ToolEndAt = ts
					m.setToolResult(combined, isErr)
					return true
				}
				return false
			}
			rawText := hf.msgContentStr
			if rawText == "" && len(hf.claudeBlockTexts) > 0 {
				rawText = strings.Join(hf.claudeBlockTexts, "\n")
			}
			allowTail := hf.truncatedPath == "message.content" || (hf.truncatedPath == "message.content[].text" && hf.truncatedBlockType == "text")
			combined := unwrapPastedContent(combineFor(rawText, allowTail))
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
			allowTail := hf.truncatedPath == "message.content[].text" && hf.truncatedBlockType == "text"
			combined := combineFor(strings.Join(hf.claudeBlockTexts, "\n"), allowTail)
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
		if hf.compactionOutput || trailBools["compaction_output"] {
			return false
		}
		if topType != "response_item" {
			return false
		}
		switch hf.payloadType {
		case "message":
			if hf.payloadRole != "user" && hf.payloadRole != "assistant" {
				return false
			}
			allowTail := hf.truncatedPath == "payload.content[].text"
			combined := combineFor(strings.Join(hf.payloadTexts, "\n\n"), allowTail)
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
			combined := combineFor(hf.payloadOutput, hf.truncatedPath == "payload.output")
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
			combined := combineFor(hf.topContent, hf.truncatedPath == "content")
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
			combined := combineFor(hf.topContent, hf.truncatedPath == "content")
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
			output := agyOutput(combineFor(hf.topContent, hf.truncatedPath == "content"))
			m.finishTurnTool(output, false, agyTurnFailure(m.Name, output))
			return true
		case "ERROR_MESSAGE":
			raw := hf.topContent
			allowTail := hf.truncatedPath == "content"
			if strings.TrimSpace(raw) == "" {
				raw = hf.topError
				allowTail = hf.truncatedPath == "error"
			}
			return t.addAgyError(combineFor(raw, allowTail), agyTime(tsStr))
		default:
			return false
		}

	default:
		return false
	}
}

type detachedWalkTool struct {
	msg        *Message
	callIDs    []string
	pending    bool
	turn       int
	lastOutLen int
	lastErr    bool
	lastDone   bool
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
			if !isUnresolvedTool(m) || seen[m] {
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
		for _, dt := range detached {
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
			if isUnresolvedTool(dt.msg) && locBefore(TranscriptLoc{At: dt.msg.at, Part: dt.msg.part}, loc) {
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

	if state != nil {
		state.SnapshotPending = snapshotPending
		state.HasUnresolvedBefore = hasUnresolvedBefore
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
				dt.lastOutLen = len(out)
				dt.lastErr = m.Error
				dt.lastDone = doneNow
				if !visit(walkedMessage{
					Msg:        m,
					Loc:        TranscriptLoc{At: m.at, Part: m.part},
					LineAt:     curLineAt,
					Turn:       dt.turn,
					ToolOutput: out,
					Update:     true,
				}) {
					stopped = true
					stoppedAt = max(startOffset, curLineAt)
				}
			}
			if doneNow {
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
		emitDetachedUpdates(t.lineAt)
		if !stopped {
			flush(false)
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
