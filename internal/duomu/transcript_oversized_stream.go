package duomu

import (
	"unicode/utf16"
)

// Match the maximum nesting depth accepted by encoding/json.
const maxOversizedJSONDepth = 10000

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
	jsExpectKeyOrEnd uint8 = iota
	jsExpectKey
	jsExpectColon
	jsExpectValueOrEnd
	jsExpectValue
	jsExpectCommaOrEnd
)

const (
	jsNumSign uint8 = iota
	jsNumZero
	jsNumDigits
	jsNumDot
	jsNumFraction
	jsNumExponent
	jsNumExponentSign
	jsNumExponentDigits
)

// oversizedJSONStream validates an entire JSON object while keeping bounded
// samples of its searchable strings and collecting metadata at any offset.
type oversizedJSONStream struct {
	fields       oversizedHeadFields
	sampleBudget int
	stack        []jsonStreamFrame
	state        uint8
	done         bool
	invalid      bool

	strMode      uint8
	strPath      string
	strKey       bool
	strSmallBuf  []byte
	strSmallCap  int
	strOverCap   bool
	strSampler   *boundedStringSampler
	escState     uint8
	uLen         int
	unicodeValue rune
	highSurr     rune
	hasHighSurr  bool

	primPath    string
	primLiteral string
	primLen     int
	numberState uint8
}

func newOversizedJSONStream() *oversizedJSONStream {
	return &oversizedJSONStream{sampleBudget: oversizedLineSampleBudget}
}

func (s *oversizedJSONStream) Write(p []byte) {
	for len(p) > 0 && !s.invalid {
		c := p[0]
		switch s.state {
		case jsStString:
			p = s.readString(p)
		case jsStPrim:
			if jsonSpace(c) || c == ',' || c == '}' || c == ']' {
				if s.primitiveComplete() {
					s.finishPrimitive()
					continue // The container still needs to consume the delimiter.
				}
				s.invalid = true
			} else {
				s.invalid = !s.readPrimitiveByte(c)
			}
			p = p[1:]
		default:
			if !jsonSpace(c) {
				s.invalid = !s.readStructure(c)
			}
			p = p[1:]
		}
	}
}

func (s *oversizedJSONStream) Finish() *oversizedHeadFields {
	if s.invalid || !s.done {
		return nil
	}
	return &s.fields
}

func jsonSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func (s *oversizedJSONStream) readStructure(c byte) bool {
	if len(s.stack) == 0 {
		if s.done || c != '{' {
			return false
		}
		return s.enterContainer(true)
	}
	top := &s.stack[len(s.stack)-1]
	switch top.state {
	case jsExpectKeyOrEnd, jsExpectKey:
		if c == '}' && top.state == jsExpectKeyOrEnd {
			s.exitContainer()
			return true
		}
		if c != '"' {
			return false
		}
		s.beginString(true)
	case jsExpectColon:
		if c != ':' {
			return false
		}
		top.state = jsExpectValue
	case jsExpectValueOrEnd, jsExpectValue:
		if c == ']' && top.state == jsExpectValueOrEnd {
			s.exitContainer()
			return true
		}
		switch c {
		case '{', '[':
			return s.enterContainer(c == '{')
		case '"':
			s.beginString(false)
		default:
			return s.beginPrimitive(c)
		}
	case jsExpectCommaOrEnd:
		if (top.isObj && c == '}') || (!top.isObj && c == ']') {
			s.exitContainer()
			return true
		}
		if c != ',' {
			return false
		}
		top.state = jsExpectValue
		if top.isObj {
			top.state = jsExpectKey
		}
	}
	return true
}

func (s *oversizedJSONStream) enterContainer(isObj bool) bool {
	if len(s.stack) >= maxOversizedJSONDepth {
		return false
	}
	path := s.currentValuePath()
	state := jsExpectValueOrEnd
	if isObj {
		state = jsExpectKeyOrEnd
		switch path {
		case "", "origin", "attachment", "attachment.origin", "message", "metadata", "payload",
			"message.content[]", "message.content[].content[]", "payload.content[]", "attachment.prompt[]":
		default:
			path = "*"
		}
	} else {
		switch path {
		case "message.content", "message.content[].content", "payload.content", "attachment.prompt":
		default:
			path = "*"
		}
	}
	s.stack = append(s.stack, jsonStreamFrame{isObj: isObj, path: path, state: state})
	return true
}

func (s *oversizedJSONStream) valueCompleted() {
	if len(s.stack) == 0 {
		s.done = true
		return
	}
	s.stack[len(s.stack)-1].state = jsExpectCommaOrEnd
}

func (s *oversizedJSONStream) readString(p []byte) []byte {
	if s.escState == jsEscNone {
		i := 0
		for i < len(p) {
			if c := p[i]; c == '"' || c == '\\' || c < 0x20 {
				break
			}
			i++
		}
		if i > 0 {
			s.flushPendingSurrogate()
			s.emitStrBytes(p[:i])
		}
		if i == len(p) {
			return nil
		}
		switch p[i] {
		case '"':
			s.finishString()
		case '\\':
			s.escState = jsEscBackslash
		default:
			s.invalid = true
		}
		return p[i+1:]
	}
	c := p[0]
	if s.escState == jsEscBackslash {
		s.readEscape(c)
	} else {
		s.readUnicodeEscape(c)
	}
	return p[1:]
}

func (s *oversizedJSONStream) readEscape(c byte) {
	if c == 'u' {
		s.escState = jsEscUnicode
		s.unicodeValue = 0
		s.uLen = 0
		return
	}
	s.flushPendingSurrogate()
	s.escState = jsEscNone
	switch c {
	case '"', '\\', '/':
	case 'n':
		c = '\n'
	case 'r':
		c = '\r'
	case 't':
		c = '\t'
	case 'b':
		c = '\b'
	case 'f':
		c = '\f'
	default:
		s.invalid = true
		return
	}
	s.emitStrBytes([]byte{c})
}

func (s *oversizedJSONStream) readUnicodeEscape(c byte) {
	switch {
	case '0' <= c && c <= '9':
		c -= '0'
	case 'a' <= c && c <= 'f':
		c = c - 'a' + 10
	case 'A' <= c && c <= 'F':
		c = c - 'A' + 10
	default:
		s.invalid = true
		return
	}
	s.unicodeValue = s.unicodeValue*16 + rune(c)
	s.uLen++
	if s.uLen < 4 {
		return
	}
	s.escState = jsEscNone
	r := s.unicodeValue
	if s.hasHighSurr && 0xDC00 <= r && r <= 0xDFFF {
		s.emitStrRune(utf16.DecodeRune(s.highSurr, r))
		s.hasHighSurr = false
		return
	}
	s.flushPendingSurrogate()
	if 0xD800 <= r && r <= 0xDBFF {
		s.highSurr = r
		s.hasHighSurr = true
		return
	}
	s.emitStrRune(r)
}

func (s *oversizedJSONStream) beginPrimitive(c byte) bool {
	s.primPath = s.currentValuePath()
	s.primLiteral = ""
	s.primLen = 1
	s.state = jsStPrim
	switch c {
	case 't':
		s.primLiteral = "true"
	case 'f':
		s.primLiteral = "false"
	case 'n':
		s.primLiteral = "null"
	case '-':
		s.numberState = jsNumSign
	case '0':
		s.numberState = jsNumZero
	default:
		if c < '1' || c > '9' {
			return false
		}
		s.numberState = jsNumDigits
	}
	return true
}

func (s *oversizedJSONStream) primitiveComplete() bool {
	if s.primLiteral != "" {
		return s.primLen == len(s.primLiteral)
	}
	switch s.numberState {
	case jsNumZero, jsNumDigits, jsNumFraction, jsNumExponentDigits:
		return true
	}
	return false
}

func (s *oversizedJSONStream) readPrimitiveByte(c byte) bool {
	if literal := s.primLiteral; literal != "" {
		if s.primLen >= len(literal) || literal[s.primLen] != c {
			return false
		}
		s.primLen++
		return true
	}
	digit := '0' <= c && c <= '9'
	switch s.numberState {
	case jsNumSign:
		s.numberState = jsNumDigits
		if c == '0' {
			s.numberState = jsNumZero
		}
		return digit
	case jsNumZero, jsNumDigits, jsNumFraction:
		if c == 'e' || c == 'E' {
			s.numberState = jsNumExponent
			return true
		}
		if c == '.' && s.numberState != jsNumFraction {
			s.numberState = jsNumDot
			return true
		}
		return digit && s.numberState != jsNumZero
	case jsNumDot:
		s.numberState = jsNumFraction
		return digit
	case jsNumExponent:
		if c == '+' || c == '-' {
			s.numberState = jsNumExponentSign
			return true
		}
		fallthrough
	case jsNumExponentSign, jsNumExponentDigits:
		s.numberState = jsNumExponentDigits
		return digit
	}
	return false
}
