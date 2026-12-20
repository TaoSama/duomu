package duomu

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	walkReadBufSize           = 64 << 10 // 64 KiB fixed bufio.Reader buffer
	maxWalkDetachedTools      = 256      // bounded in-flight detached unresolved tool calls per walk
	maxPersistedPendingTools  = 64       // bounded unresolved tool stubs persisted across incremental batches
	oversizedFieldHeadCap     = 256 << 10
	oversizedFieldTailCap     = 256 << 10
	oversizedLineSampleBudget = 2 << 20 // 2 MiB total decoded sample cap across all visible fields in one >8MiB line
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
				f := stream.Finish()
				res.oversizedF = &f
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
	if len(p) >= s.tailCap {
		if cap(s.tail) < s.tailCap {
			s.tail = make([]byte, s.tailCap)
		} else {
			s.tail = s.tail[:s.tailCap]
		}
		copy(s.tail, p[len(p)-s.tailCap:])
		return
	}
	need := len(s.tail) + len(p)
	if need > s.tailCap {
		drop := need - s.tailCap
		copy(s.tail, s.tail[drop:])
		s.tail = s.tail[:len(s.tail)-drop]
	}
	s.tail = append(s.tail, p...)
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
	// Trim any split UTF-8 byte sequence at head end or tail start.
	h := s.head
	for len(h) > 0 && !utf8.Valid(h[max(0, len(h)-4):]) {
		h = h[:len(h)-1]
	}
	t := s.tail
	start := 0
	for start < len(t) && !utf8.RuneStart(t[start]) {
		start++
	}
	t = t[start:]
	hStr := strings.TrimRight(string(h), "\r\n")
	tStr := strings.TrimRight(string(t), "\r\n")
	if tStr == "" {
		return hStr
	}
	if hStr == "" {
		return tStr
	}
	return hStr + "\n…\n" + tStr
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
}

const (
	jsStValue uint8 = iota
	jsStString
	jsStPrim
)

const (
	jsEscNone uint8 = iota
	jsEscBackslash
	jsEscUnicode
)

const (
	jsStrSkip uint8 = iota
	jsStrKey
	jsStrSmall
	jsStrSample
)

const (
	jsObjExpectKeyOrEnd uint8 = iota
	jsObjExpectColon
	jsObjExpectVal
	jsObjExpectCommaOrEnd
)

const (
	jsArrExpectValOrEnd uint8 = iota
	jsArrExpectCommaOrEnd
)

type jsonStreamFrame struct {
	isObj     bool
	path      string
	state     uint8
	curKey    string
	childPath string

	// Per-block scratch for message.content[], payload.content[], attachment.prompt[].
	blockType      string
	blockText      *boundedStringSampler
	blockToolUseID string
	blockContent   *boundedStringSampler
	blockIsErr     bool
}

// oversizedJSONStream is a single-pass, bounded-memory JSON token/field
// scanner for >maxWalkLineBytes JSONL records. It parses EVERY structural key
// and metadata value across the entire line (head, middle, and tail) while
// bounding memory for large string payloads so engine visibility rules
// (isSidechain, isMeta, isCompactSummary, compaction_output, role, block type)
// can never be bypassed regardless of field ordering or line length.
type oversizedJSONStream struct {
	fields       oversizedHeadFields
	sampleBudget int

	stack []jsonStreamFrame
	state uint8

	// String decoding state
	strMode      uint8
	strPath      string
	strSmallBuf  []byte
	strSmallCap  int
	strSampler   *boundedStringSampler
	escState     uint8
	uHex         [4]byte
	uLen         int
	highSurr     rune
	hasHighSurr  bool
	primBuf      [16]byte
	primLen      int
	primPath     string
}

func newOversizedJSONStream() *oversizedJSONStream {
	return &oversizedJSONStream{
		sampleBudget: oversizedLineSampleBudget,
		state:        jsStValue,
	}
}

func (s *oversizedJSONStream) currentValuePath() string {
	if len(s.stack) == 0 {
		return ""
	}
	top := &s.stack[len(s.stack)-1]
	if top.isObj {
		return top.childPath
	}
	if top.path == "" {
		return "[]"
	}
	return top.path + "[]"
}

func (s *oversizedJSONStream) isTrackedContainerPath(path string) bool {
	switch path {
	case "origin", "attachment", "attachment.origin", "message", "metadata", "payload",
		"message.content", "message.content[]", "message.content[].content", "message.content[].content[]",
		"payload.content", "payload.content[]",
		"attachment.prompt", "attachment.prompt[]":
		return true
	}
	return false
}

func (s *oversizedJSONStream) enterObject() {
	path := s.currentValuePath()
	if len(s.stack) > 0 && !s.isTrackedContainerPath(path) {
		path = "*"
	}
	s.stack = append(s.stack, jsonStreamFrame{
		isObj: true,
		path:  path,
		state: jsObjExpectKeyOrEnd,
	})
}

func (s *oversizedJSONStream) enterArray() {
	path := s.currentValuePath()
	if len(s.stack) > 0 && !s.isTrackedContainerPath(path) {
		path = "*"
	}
	s.stack = append(s.stack, jsonStreamFrame{
		isObj: false,
		path:  path,
		state: jsArrExpectValOrEnd,
	})
}

func (s *oversizedJSONStream) valueCompleted() {
	if len(s.stack) == 0 {
		return
	}
	top := &s.stack[len(s.stack)-1]
	if top.isObj {
		top.state = jsObjExpectCommaOrEnd
	} else {
		top.state = jsArrExpectCommaOrEnd
	}
}

func (s *oversizedJSONStream) exitContainer() {
	if len(s.stack) == 0 {
		return
	}
	fr := s.stack[len(s.stack)-1]
	s.stack = s.stack[:len(s.stack)-1]

	if fr.isObj {
		switch fr.path {
		case "message.content[]":
			switch fr.blockType {
			case "text":
				if txt := fr.blockText.String(); txt != "" {
					s.fields.claudeBlockTexts = append(s.fields.claudeBlockTexts, txt)
				}
			case "tool_result":
				if fr.blockToolUseID != "" {
					s.fields.claudeToolResultID = fr.blockToolUseID
					if c := fr.blockContent.String(); c != "" {
						s.fields.claudeToolContent = c
					}
					s.fields.claudeToolIsErr = fr.blockIsErr
				}
			}
		case "message.content[].content[]":
			if txt := fr.blockText.String(); txt != "" {
				// Attach to enclosing message.content[] block's tool_result content.
				for i := len(s.stack) - 1; i >= 0; i-- {
					if s.stack[i].path == "message.content[]" {
						if s.stack[i].blockContent == nil {
							s.stack[i].blockContent = newBoundedStringSampler(&s.sampleBudget)
						}
						if s.stack[i].blockContent != nil {
							if len(s.stack[i].blockContent.head) > 0 {
								s.stack[i].blockContent.writeByte('\n')
							}
							s.stack[i].blockContent.writeBytes([]byte(txt))
						}
						break
					}
				}
			}
		case "payload.content[]":
			if txt := fr.blockText.String(); txt != "" {
				s.fields.payloadTexts = append(s.fields.payloadTexts, txt)
			}
		case "attachment.prompt[]":
			if fr.blockType == "text" {
				if txt := fr.blockText.String(); txt != "" {
					if s.fields.attachPrompt != "" {
						s.fields.attachPrompt += "\n"
					}
					s.fields.attachPrompt += txt
				}
			}
		}
	}
	s.valueCompleted()
}

func (s *oversizedJSONStream) beginString(isKey bool) {
	s.state = jsStString
	s.escState = jsEscNone
	s.uLen = 0
	s.hasHighSurr = false
	s.strSampler = nil
	s.strSmallBuf = s.strSmallBuf[:0]

	if isKey {
		s.strMode = jsStrKey
		s.strSmallCap = 64
		return
	}

	path := s.currentValuePath()
	s.strPath = path
	switch path {
	case "type", "timestamp", "created_at", "subtype",
		"origin.kind", "origin.name",
		"attachment.type", "attachment.origin.kind",
		"message.id", "message.content[].type", "message.content[].tool_use_id",
		"payload.type", "payload.role", "payload.call_id",
		"attachment.prompt[].type":
		s.strMode = jsStrSmall
		s.strSmallCap = 512
	case "content", "error", "origin.body", "attachment.prompt", "message.content",
		"message.content[].text", "message.content[].content", "message.content[].content[].text",
		"payload.content[].text", "payload.output", "attachment.prompt[].text":
		s.strSampler = newBoundedStringSampler(&s.sampleBudget)
		if s.strSampler != nil {
			s.strMode = jsStrSample
		} else {
			s.strMode = jsStrSkip
		}
	default:
		s.strMode = jsStrSkip
	}
}

func (s *oversizedJSONStream) emitStrBytes(p []byte) {
	switch s.strMode {
	case jsStrKey, jsStrSmall:
		if rem := s.strSmallCap - len(s.strSmallBuf); rem > 0 {
			if len(p) > rem {
				p = p[:rem]
			}
			s.strSmallBuf = append(s.strSmallBuf, p...)
		}
	case jsStrSample:
		s.strSampler.writeBytes(p)
	}
}

func (s *oversizedJSONStream) emitStrRune(r rune) {
	if s.strMode == jsStrSkip {
		return
	}
	var buf [utf8.UTFMax]byte
	n := utf8.EncodeRune(buf[:], r)
	s.emitStrBytes(buf[:n])
}

func (s *oversizedJSONStream) flushPendingSurrogate() {
	if s.hasHighSurr {
		s.emitStrRune(utf8.RuneError)
		s.hasHighSurr = false
	}
}

func (s *oversizedJSONStream) finishString() {
	s.flushPendingSurrogate()
	if s.strMode == jsStrKey {
		if len(s.stack) > 0 {
			top := &s.stack[len(s.stack)-1]
			key := string(s.strSmallBuf)
			top.curKey = key
			if top.path == "" {
				top.childPath = key
			} else if top.path == "*" {
				top.childPath = "*"
			} else {
				top.childPath = top.path + "." + key
			}
			top.state = jsObjExpectColon
		}
		s.state = jsStValue
		return
	}

	switch s.strPath {
	case "type":
		s.fields.topType = string(s.strSmallBuf)
	case "timestamp":
		s.fields.timestamp = string(s.strSmallBuf)
	case "created_at":
		s.fields.createdAt = string(s.strSmallBuf)
	case "subtype":
		s.fields.subtype = string(s.strSmallBuf)
	case "origin.kind":
		s.fields.originKind = string(s.strSmallBuf)
	case "origin.name":
		s.fields.originName = string(s.strSmallBuf)
	case "attachment.type":
		s.fields.attachType = string(s.strSmallBuf)
	case "attachment.origin.kind":
		s.fields.attachOriginKind = string(s.strSmallBuf)
	case "message.id":
		s.fields.msgID = string(s.strSmallBuf)
	case "message.content[].type", "attachment.prompt[].type":
		if len(s.stack) > 0 {
			s.stack[len(s.stack)-1].blockType = string(s.strSmallBuf)
		}
	case "message.content[].tool_use_id":
		if len(s.stack) > 0 {
			s.stack[len(s.stack)-1].blockToolUseID = string(s.strSmallBuf)
		}
	case "payload.type":
		s.fields.payloadType = string(s.strSmallBuf)
	case "payload.role":
		s.fields.payloadRole = string(s.strSmallBuf)
	case "payload.call_id":
		s.fields.payloadCallID = string(s.strSmallBuf)

	case "content":
		s.fields.topContent = s.strSampler.String()
	case "error":
		s.fields.topError = s.strSampler.String()
	case "origin.body":
		s.fields.originBody = s.strSampler.String()
	case "attachment.prompt":
		s.fields.attachPrompt = s.strSampler.String()
	case "message.content":
		s.fields.msgContentStr = s.strSampler.String()
	case "message.content[].text", "message.content[].content[].text", "payload.content[].text", "attachment.prompt[].text":
		if len(s.stack) > 0 {
			s.stack[len(s.stack)-1].blockText = s.strSampler
		}
	case "message.content[].content":
		if len(s.stack) > 0 {
			s.stack[len(s.stack)-1].blockContent = s.strSampler
		}
	case "payload.output":
		s.fields.payloadOutput = s.strSampler.String()
	}

	if s.strSampler != nil {
		// Refund unused sample budget from short strings so later large fields
		// in the same line still receive their full head+tail sample window.
		reserved := s.strSampler.headCap + s.strSampler.tailCap
		used := len(s.strSampler.head) + len(s.strSampler.tail)
		if reserved > used {
			s.sampleBudget += reserved - used
		}
	}
	s.strSampler = nil
	s.state = jsStValue
	s.valueCompleted()
}

func (s *oversizedJSONStream) finishPrimitive() {
	if s.primLen == 4 && string(s.primBuf[:4]) == "true" {
		switch s.primPath {
		case "isSidechain":
			s.fields.isSidechain = true
		case "isMeta":
			s.fields.isMeta = true
		case "isCompactSummary":
			s.fields.isCompactSummary = true
		case "metadata.compaction_output":
			s.fields.compactionOutput = true
		case "message.content[].is_error":
			if len(s.stack) > 0 {
				s.stack[len(s.stack)-1].blockIsErr = true
			}
		}
	}
	s.primLen = 0
	s.state = jsStValue
	s.valueCompleted()
}

func (s *oversizedJSONStream) Write(p []byte) {
	i := 0
	n := len(p)
	for i < n {
		switch s.state {
		case jsStString:
			if s.escState == jsEscNone {
				// Fast bulk scan until next quote or backslash.
				start := i
				for i < n {
					c := p[i]
					if c == '"' || c == '\\' {
						break
					}
					i++
				}
				if i > start {
					s.flushPendingSurrogate()
					if s.strMode != jsStrSkip {
						s.emitStrBytes(p[start:i])
					}
				}
				if i >= n {
					return
				}
				if p[i] == '"' {
					i++
					s.finishString()
					continue
				}
				// p[i] == '\\'
				i++
				s.escState = jsEscBackslash
				continue
			}
			c := p[i]
			i++
			if s.escState == jsEscBackslash {
				if c == 'u' {
					s.escState = jsEscUnicode
					s.uLen = 0
					continue
				}
				s.flushPendingSurrogate()
				var out byte
				switch c {
				case '"', '\\', '/':
					out = c
				case 'n':
					out = '\n'
				case 'r':
					out = '\r'
				case 't':
					out = '\t'
				case 'b':
					out = '\b'
				case 'f':
					out = '\f'
				default:
					out = c
				}
				if s.strMode != jsStrSkip {
					var b1 [1]byte
					b1[0] = out
					s.emitStrBytes(b1[:])
				}
				s.escState = jsEscNone
				continue
			}
			// jsEscUnicode
			s.uHex[s.uLen] = c
			s.uLen++
			if s.uLen == 4 {
				s.escState = jsEscNone
				s.uLen = 0
				if v, err := strconv.ParseUint(string(s.uHex[:]), 16, 32); err == nil {
					r := rune(v)
					if s.hasHighSurr {
						if utf16.IsSurrogate(r) && r >= 0xDC00 && r <= 0xDFFF {
							s.emitStrRune(utf16.DecodeRune(s.highSurr, r))
							s.hasHighSurr = false
							continue
						}
						s.flushPendingSurrogate()
					}
					if r >= 0xD800 && r <= 0xDBFF {
						s.highSurr = r
						s.hasHighSurr = true
					} else {
						s.emitStrRune(r)
					}
				}
			}

		case jsStPrim:
			c := p[i]
			if c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				s.finishPrimitive()
				// Re-process delimiter byte in jsStValue.
				continue
			}
			if s.primLen < len(s.primBuf) {
				s.primBuf[s.primLen] = c
				s.primLen++
			}
			i++

		case jsStValue:
			c := p[i]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				i++
				continue
			}
			i++
			switch c {
			case '{':
				s.enterObject()
			case '[':
				s.enterArray()
			case '}', ']':
				s.exitContainer()
			case ':':
				if len(s.stack) > 0 && s.stack[len(s.stack)-1].isObj {
					s.stack[len(s.stack)-1].state = jsObjExpectVal
				}
			case ',':
				if len(s.stack) > 0 {
					top := &s.stack[len(s.stack)-1]
					if top.isObj {
						top.state = jsObjExpectKeyOrEnd
					} else {
						top.state = jsArrExpectValOrEnd
					}
				}
			case '"':
				isKey := len(s.stack) > 0 && s.stack[len(s.stack)-1].isObj && s.stack[len(s.stack)-1].state == jsObjExpectKeyOrEnd
				s.beginString(isKey)
			default:
				s.state = jsStPrim
				s.primPath = s.currentValuePath()
				s.primBuf[0] = c
				s.primLen = 1
			}
		}
	}
}

func (s *oversizedJSONStream) Finish() oversizedHeadFields {
	if s.state == jsStPrim {
		s.finishPrimitive()
	} else if s.state == jsStString {
		s.finishString()
	}
	for len(s.stack) > 0 {
		s.exitContainer()
	}
	return s.fields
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
