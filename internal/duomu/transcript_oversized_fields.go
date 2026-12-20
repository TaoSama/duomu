package duomu

import (
	"strings"
	"unicode/utf8"
)

const (
	jsStrSkip uint8 = iota
	jsStrKey
	jsStrSmall
	jsStrSample
)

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

type jsonStreamFrame struct {
	isObj     bool
	path      string
	state     uint8
	childPath string

	// Per-block scratch for message.content[], payload.content[], attachment.prompt[].
	blockType      string
	blockText      *boundedStringSampler
	blockToolUseID string
	blockContent   *boundedStringSampler
	blockIsErr     bool
}

func (s *oversizedJSONStream) currentValuePath() string {
	if len(s.stack) == 0 {
		return ""
	}
	top := &s.stack[len(s.stack)-1]
	if top.isObj {
		return top.childPath
	}
	if top.path == "*" {
		return "*"
	}
	return top.path + "[]"
}

func (s *oversizedJSONStream) exitContainer() {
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
	s.strKey = isKey
	s.strOverCap = false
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
		rem := s.strSmallCap - len(s.strSmallBuf)
		if len(p) > rem {
			s.strOverCap = true
			p = p[:rem]
		}
		s.strSmallBuf = append(s.strSmallBuf, p...)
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
	if s.strKey {
		top := &s.stack[len(s.stack)-1]
		top.childPath = "*"
		if !s.strOverCap && top.path != "*" {
			key := foldOversizedKey(string(s.strSmallBuf))
			if key != "" {
				top.childPath = key
				if top.path != "" {
					top.childPath = top.path + "." + key
				}
			}
		}
		top.state = jsExpectColon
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
	if s.primLiteral == "true" {
		switch s.primPath {
		case "issidechain":
			s.fields.isSidechain = true
		case "ismeta":
			s.fields.isMeta = true
		case "iscompactsummary":
			s.fields.isCompactSummary = true
		case "metadata.compaction_output":
			s.fields.compactionOutput = true
		case "message.content[].is_error":
			if len(s.stack) > 0 {
				s.stack[len(s.stack)-1].blockIsErr = true
			}
		}
	}
	s.state = jsStValue
	s.valueCompleted()
}

// foldOversizedKey matches the case folding of encoding/json struct field
// names. The tracked keys are ASCII, so only two non-ASCII runes can match.
func foldOversizedKey(key string) string {
	for _, r := range key {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9',
			r == '_', r == 'ſ', r == 'K':
		default:
			// A literal dot or bracket is never a path separator in a key.
			return ""
		}
	}
	return strings.Map(func(r rune) rune {
		switch {
		case 'A' <= r && r <= 'Z':
			return r + ('a' - 'A')
		case r == 'ſ':
			return 's'
		case r == 'K':
			return 'k'
		}
		return r
	}, key)
}
