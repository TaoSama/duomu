package duomu

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

// decodeWorkspaceURI turns a file:// workspace URI recorded by the desktop
// agents into a local path. Percent-encoding is undone with PathUnescape, but
// the result is adopted only when it is valid UTF-8; otherwise the original
// prefix-stripped value is kept so a directory whose name merely contains
// "%XX" text (or a half-written escape) is not rewritten. A bare path without
// the file:// prefix is returned exactly as given.
func decodeWorkspaceURI(uri string) string {
	if !strings.HasPrefix(uri, "file://") {
		return uri
	}
	raw := strings.TrimPrefix(uri, "file://")
	decoded, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(decoded) {
		return strings.TrimSuffix(raw, "/")
	}
	return strings.TrimSuffix(decoded, "/")
}

// decodeLsofPath restores the escapes lsof writes in the n (name) field of
// its -Fpn output. lsof prints only bytes its locale considers printable;
// everything else is escaped. The observed wire grammar (lsof 4.95) is:
//
//   - a literal backslash is doubled: "\\" represents one '\';
//   - bytes that are not printable in the current locale are "\xHH";
//   - common C control escapes are used for backspace/tab/newline/form feed/
//     carriage return ("\b \t \n \f \r").
//
// Because the backslash itself is doubled, scanning escapes left to right
// keeps a directory literally named "a\\x41b" intact: its wire form is
// "a\\\\x41b", which decodes back to "a\\x41b". The "^X" control notation
// lsof also emits is deliberately left alone: a literal caret is printable
// and indistinguishable from that notation, so decoding it could rewrite
// ordinary caret-named directories. The whole decoded value is adopted only
// when it is valid UTF-8; any malformed escape or invalid byte sequence
// returns the original field unchanged, matching the pre-decode behavior.
func decodeLsofPath(name string) string {
	if !strings.ContainsRune(name, '\\') {
		return name
	}
	var out []byte
	for i := 0; i < len(name); {
		if name[i] != '\\' {
			out = append(out, name[i])
			i++
			continue
		}
		if i+1 >= len(name) {
			return name // a trailing lone backslash cannot be valid lsof output
		}
		switch name[i+1] {
		case '\\':
			out = append(out, '\\')
			i += 2
		case 'x':
			if i+3 >= len(name) {
				return name
			}
			hi, okHi := hexNibble(name[i+2])
			lo, okLo := hexNibble(name[i+3])
			if !okHi || !okLo {
				return name
			}
			out = append(out, hi<<4|lo)
			i += 4
		case 'b':
			out = append(out, '\b')
			i += 2
		case 'f':
			out = append(out, '\f')
			i += 2
		case 'n':
			out = append(out, '\n')
			i += 2
		case 'r':
			out = append(out, '\r')
			i += 2
		case 't':
			out = append(out, '\t')
			i += 2
		default:
			return name // unknown escape sequence: not something lsof would emit
		}
	}
	if !utf8.Valid(out) {
		return name
	}
	return string(out)
}

func hexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}
