package duomu

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"unicode/utf16"
	"unicode/utf8"
)

// Most changes to the state a page follows touch one entry of a JSON text of
// a hundred kilobytes or more. A page that opens its stream with patch=1 gets
// the whole text once, then patches: pieces of the text it already has and the
// new pieces between them. It rebuilds the same text and handles it as before.
//
// Offsets count UTF-16 code units, as JavaScript strings do.
type ssePatch struct {
	Seq  int    `json:"seq"`  // 1 for the first patch after a whole text
	From int    `json:"from"` // length of the text it applies to
	Len  int    `json:"len"`  // length of the text it makes
	Sum  uint32 `json:"sum"`  // textSum of the text it makes
	Ops  []any  `json:"ops"`  // [start, end) to copy, or a string to insert
}

// ssePatcher is one event's progress on one stream.
type ssePatcher struct {
	last []byte
	seq  int
}

func (s *sseWriter) sendPatched(event string, data []byte, p *ssePatcher) error {
	if bytes.Equal(data, p.last) {
		return nil
	}
	if patch := makeSSEPatch(p.last, data, p.seq+1); patch != nil {
		if err := s.send(event+"-patch", patch); err != nil {
			return err
		}
		p.last = data
		p.seq++
		return nil
	}
	if err := s.send(event, data); err != nil {
		return err
	}
	p.last = data
	p.seq = 0
	return nil
}

// makeSSEPatch returns nil when the whole text is the better answer: the first
// one, one a page would not decode to the same length, or one mostly new.
func makeSSEPatch(from, to []byte, seq int) []byte {
	if len(from) == 0 || len(to) == 0 || !utf8.Valid(from) || !utf8.Valid(to) {
		return nil
	}
	ops, fromLen, toLen := diffJSONText(from, to)
	data, err := json.Marshal(ssePatch{Seq: seq, From: fromLen, Len: toLen, Sum: textSum(to), Ops: ops})
	if err != nil || len(data) > len(to)/2 {
		return nil
	}
	return data
}

// jsonPieces cuts a JSON object's text at its members and at the items of
// members that are arrays, so an unchanged item is an unchanged piece.
func jsonPieces(text []byte) [][]byte {
	var pieces [][]byte
	start, depth := 0, 0
	quoted, escaped, inArray := false, false, false
	cut := func(at int) {
		if at > start {
			pieces = append(pieces, text[start:at])
			start = at
		}
	}
	for i, c := range text {
		if quoted {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth == 1 {
				cut(i + 1)
			} else if depth == 2 {
				if inArray = c == '['; inArray {
					cut(i + 1)
				}
			}
		case '}', ']':
			if depth == 1 || depth == 2 && inArray {
				cut(i)
			}
			depth--
		case ',':
			if depth == 1 || depth == 2 && inArray {
				cut(i)
				cut(i + 1)
			}
		}
	}
	cut(len(text))
	return pieces
}

// textSum is FNV-1a over UTF-16 code units. A page whose text is not the one a
// patch was made from rebuilds something else, and its sum tells.
func textSum(text []byte) uint32 {
	h := uint32(0x811c9dc5)
	add := func(unit uint32) { h = (h ^ unit) * 0x01000193 }
	for i := 0; i < len(text); {
		if c := text[i]; c < utf8.RuneSelf {
			add(uint32(c))
			i++
			continue
		}
		r, size := utf8.DecodeRune(text[i:])
		if r1, r2 := utf16.EncodeRune(r); r1 != utf8.RuneError {
			add(uint32(r1))
			add(uint32(r2))
		} else {
			add(uint32(r))
		}
		i += size
	}
	return h
}

func utf16Len(text []byte) int {
	n := 0
	for _, c := range text {
		if c&0xC0 != 0x80 {
			n++
			if c >= 0xF0 {
				n++ // a surrogate pair
			}
		}
	}
	return n
}

func diffJSONText(from, to []byte) (ops []any, fromLen, toLen int) {
	old := jsonPieces(from)
	starts := make([]int, len(old)+1)
	seed := maphash.MakeSeed()
	at := make(map[uint64]int, len(old))
	for i, piece := range old {
		starts[i+1] = starts[i] + utf16Len(piece)
		at[maphash.Bytes(seed, piece)] = i
	}
	copyFrom, copyTo := -1, -1 // pieces [copyFrom, copyTo) waiting to be written
	var insert []byte
	flushCopy := func() {
		if copyFrom >= 0 {
			ops = append(ops, [2]int{starts[copyFrom], starts[copyTo]})
			copyFrom, copyTo = -1, -1
		}
	}
	flushInsert := func() {
		if len(insert) > 0 {
			ops = append(ops, string(insert))
			insert = nil
		}
	}
	// A copy costs about as much as this many bytes of text.
	const shortPiece = 16
	next := 0 // the old piece after the last one used
	for _, piece := range jsonPieces(to) {
		toLen += utf16Len(piece)
		i := next
		if i >= len(old) || !bytes.Equal(old[i], piece) {
			var ok bool
			if i, ok = at[maphash.Bytes(seed, piece)]; !ok || len(piece) < shortPiece || !bytes.Equal(old[i], piece) {
				flushCopy()
				insert = append(insert, piece...)
				continue
			}
		}
		if copyTo != i {
			flushCopy()
		}
		if copyFrom < 0 {
			flushInsert()
			copyFrom = i
		}
		copyTo, next = i+1, i+1
	}
	flushCopy()
	flushInsert()
	return ops, starts[len(old)], toLen
}
