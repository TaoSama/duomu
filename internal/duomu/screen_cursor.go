package duomu

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// herdr's pane.read doesn't say where the terminal cursor is, so the screen
// frame locates it from what the pane shows, best first:
//
//  1. in Claude Code, a single inverse-video character in the visible rows:
//     the caret it paints itself (it hides the real cursor);
//  2. the last prompt line (`❯ `, `› `, `> `), at the end of what's typed, or
//     before a dimmed or gray placeholder/suggestion;
//  3. the end of the last non-blank row (a shell prompt).
//
// The spot is marked in the ANSI text with DECSC (ESC 7), so the browser's
// terminal works out the column with its own character widths and only has to
// restore it (ESC 8) and show its cursor. A painted caret loses its inverse
// there, or the blinking cursor would blink against an identical block.
const saveCursor = "\x1b7"

// defaultPaneRows is the height assumed until herdr reports the pane's.
const defaultPaneRows = 40

var (
	promptLineRe = regexp.MustCompile(`^\s*(?:[│┃|]\s*)?[❯›>][\s\x{a0}]`)
	menuLineRe   = regexp.MustCompile(`^\s*(?:[│┃|]\s*)?[❯›>][\s\x{a0}]*\d[.)]\s`)
	promptEndRe  = regexp.MustCompile(`[$%#>❯›]$`)
)

// screenRune is one printed character of an ANSI line: its bytes and the
// attributes it was drawn with.
type screenRune struct {
	start, end         int
	inverse, dim, gray bool
	space, border      bool
}

// markScreenCursor returns text with the cursor marked, and whether one was
// found. rows is the pane height: the cursor is in the last rows lines. kind
// is the pane's agent ("" for a shell). Other than the mark, an agent's
// picture stays as it drew it: only Claude Code's painted caret gives up its
// inverse, to the cursor drawn in its place.
func markScreenCursor(text string, rows int, kind string) (string, bool) {
	if rows <= 0 {
		rows = defaultPaneRows
	}
	// Only the visible rows are split off and parsed.
	off := len(text)
	for n := 0; n < rows && off >= 0; n++ {
		off = strings.LastIndexByte(text[:off], '\n')
	}
	head := ""
	if off >= 0 {
		head, text = text[:off+1], text[off+1:]
	}
	lines := strings.Split(text, "\n")
	parsed := make([][]screenRune, len(lines))
	for i := range lines {
		parsed[i] = parseScreenLine(lines[i])
	}
	mark := func(i, at int, unInvert *screenRune) (string, bool) {
		l := lines[i]
		if unInvert != nil {
			rest := l[unInvert.end:]
			if strings.TrimRight(rest, "\r") != "" {
				rest = "\x1b[7m" + rest
			}
			l = l[:at] + saveCursor + "\x1b[27m" + l[at:unInvert.end] + rest
		} else {
			l = l[:at] + saveCursor + l[at:]
		}
		lines[i] = l
		return head + strings.Join(lines, "\n"), true
	}
	// 1. A painted caret. Anywhere else a lone inverse cell is the
	// program's own (a highlighted key, a selected choice).
	for i := len(lines) - 1; i >= 0 && kind == "claude"; i-- {
		rs := parsed[i]
		for j := len(rs) - 1; j >= 0; j-- {
			if rs[j].inverse && (j == 0 || !rs[j-1].inverse) && (j == len(rs)-1 || !rs[j+1].inverse) {
				return mark(i, rs[j].start, &rs[j])
			}
		}
	}
	// 2. A prompt line, not a menu's selected choice.
	for i := len(lines) - 1; i >= 0; i-- {
		plain := plainScreenLine(lines[i], parsed[i])
		if !promptLineRe.MatchString(plain) || menuLineRe.MatchString(plain) {
			continue
		}
		rs := parsed[i]
		k := 0
		for k < len(rs) && (rs[k].space || rs[k].border) {
			k++
		}
		prompt := k
		for k++; k < len(rs) && rs[k].space; k++ {
		}
		if n := trimmedContentEnd(rs, k); n > k {
			faded := true
			for j := k; j < n; j++ {
				if !rs[j].space && !rs[j].dim && !rs[j].gray {
					faded = false
					break
				}
			}
			if faded {
				return mark(i, rs[k].start, nil)
			}
			return mark(i, rs[n-1].end, nil)
		}
		// Nothing typed yet: one space after the mark.
		if prompt+1 < len(rs) && rs[prompt+1].space {
			prompt++
		}
		return mark(i, rs[prompt].end, nil)
	}
	// 3. The end of the last row with anything on it.
	for i := len(lines) - 1; i >= 0; i-- {
		rs := parsed[i]
		if at, ok := endOfTyped(rs, 0); ok {
			l := lines[i]
			// A shell prompt reads "… % "; the snapshot may have dropped
			// the space the cursor sits after.
			if kind == "" && promptEndRe.MatchString(plainScreenLine(l, rs)) && (len(rs) == 0 || !rs[len(rs)-1].space) {
				lines[i] = l[:at] + " " + l[at:]
				at++
			}
			return mark(i, at, nil)
		}
	}
	return head + text, false
}

// trimmedContentEnd returns the exclusive index past the last non-space
// character at or after rune k, ignoring a closing box border.
func trimmedContentEnd(rs []screenRune, k int) int {
	n := len(rs)
	for n > k && rs[n-1].space {
		n--
	}
	if n > k && rs[n-1].border {
		n--
		for n > k && rs[n-1].space {
			n--
		}
	}
	return n
}

// endOfTyped is the byte just past the last non-space character at or after
// rune k, ignoring a closing box border.
func endOfTyped(rs []screenRune, k int) (int, bool) {
	n := trimmedContentEnd(rs, k)
	if n <= k {
		return 0, false
	}
	return rs[n-1].end, true
}

func plainScreenLine(line string, rs []screenRune) string {
	var b strings.Builder
	for _, r := range rs {
		b.WriteString(line[r.start:r.end])
	}
	return b.String()
}

// parseScreenLine walks one row of herdr's ANSI snapshot: SGR codes set the
// attributes, other escape sequences print nothing.
func parseScreenLine(line string) []screenRune {
	var out []screenRune
	inverse, dim, gray := false, false, false
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == 0x1b && i+1 < len(line) && line[i+1] == '[':
			j := i + 2
			for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
				j++
			}
			if j < len(line) && line[j] == 'm' {
				inverse, dim, gray = applySGR(line[i+2:j], inverse, dim, gray)
			}
			i = j + 1
		case c == 0x1b && i+1 < len(line) && line[i+1] == ']':
			j := i + 2
			for j < len(line) && line[j] != 0x07 && !(line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\') {
				j++
			}
			if j < len(line) && line[j] == 0x1b {
				j++
			}
			i = j + 1
		case c == 0x1b:
			i += 2
		case c < 0x20 || c == 0x7f:
			i++
		default:
			r, size := utf8.DecodeRuneInString(line[i:])
			out = append(out, screenRune{
				start: i, end: i + size, inverse: inverse, dim: dim, gray: gray,
				space: r == ' ' || r == '\u00a0', border: r == '│' || r == '┃' || r == '|',
			})
			i += size
		}
	}
	return out
}

const (
	sgrGrayLow  = 64
	sgrGrayHigh = 192
)

// applySGR tracks reverse video, dim intensity, and gray foreground separately.
// Color arguments are consumed together so component values cannot change attributes.
func applySGR(params string, inverse, dim, gray bool) (bool, bool, bool) {
	ps := strings.Split(params, ";")
	for k := 0; k < len(ps); k++ {
		p := ps[k]
		if strings.Contains(p, ":") {
			subs := strings.Split(p, ":")
			if code, err := strconv.Atoi(subs[0]); err == nil && code == 38 {
				gray = isMidGraySGR(subs[1:])
			}
			continue
		}
		n := 0
		if p != "" {
			v, err := strconv.Atoi(p)
			if err != nil {
				continue
			}
			n = v
		}
		switch n {
		case 0:
			inverse, dim, gray = false, false, false
		case 2:
			dim = true
		case 22:
			dim = false
		case 7:
			inverse = true
		case 27:
			inverse = false
		case 90:
			gray = true
		case 30, 31, 32, 33, 34, 35, 36, 37, 39, 91, 92, 93, 94, 95, 96, 97:
			gray = false
		case 38, 48, 58:
			if n == 38 {
				gray = false
			}
			if k+1 < len(ps) {
				switch ps[k+1] {
				case "5":
					if n == 38 {
						gray = isMidGraySGR(ps[k+1 : min(k+3, len(ps))])
					}
					k += 2
				case "2":
					if n == 38 {
						gray = isMidGraySGR(ps[k+1 : min(k+5, len(ps))])
					}
					k += 4
				}
			}
		}
	}
	return inverse, dim, gray
}

// isMidGraySGR reports whether extended foreground parameters following SGR 38
// (2;r;g;b, 2:<cs>:r:g:b, or 5;n) resolve to a neutral mid-gray with equal RGB
// channels in [sgrGrayLow, sgrGrayHigh]. Pure black, pure white, hues, and
// standard non-gray system colors return false so typed text is never mistaken
// for a suggestion.
func isMidGraySGR(args []string) bool {
	if len(args) == 0 {
		return false
	}
	mode, err := strconv.Atoi(args[0])
	if err != nil {
		return false
	}
	var r, g, b int
	switch mode {
	case 2:
		rgb := args[1:]
		if len(rgb) == 4 {
			rgb = rgb[1:] // optional color space parameter in 38:2:<cs>:r:g:b
		}
		if len(rgb) != 3 {
			return false
		}
		var errR, errG, errB error
		r, errR = strconv.Atoi(rgb[0])
		g, errG = strconv.Atoi(rgb[1])
		b, errB = strconv.Atoi(rgb[2])
		if errR != nil || errG != nil || errB != nil {
			return false
		}
	case 5:
		if len(args) != 2 {
			return false
		}
		idx, err := strconv.Atoi(args[1])
		if err != nil {
			return false
		}
		var ok bool
		r, g, b, ok = xterm256RGB(idx)
		if !ok {
			return false
		}
	default:
		return false
	}
	return r == g && g == b && r >= sgrGrayLow && r <= sgrGrayHigh
}

// xterm256RGB maps an xterm 256-color index to RGB. Among the 16 standard
// system colors (0-15), only index 8 (bright black, matching SGR 90) maps to
// mid-gray; index 7 (standard white, matching SGR 37) and other system colors
// return ok=false.
func xterm256RGB(n int) (r, g, b int, ok bool) {
	switch {
	case n == 8:
		return 128, 128, 128, true
	case n >= 0 && n < 16:
		return 0, 0, 0, false
	case n >= 16 && n < 232:
		level := func(v int) int {
			if v == 0 {
				return 0
			}
			return 55 + 40*v
		}
		n -= 16
		return level(n / 36), level((n / 6) % 6), level(n % 6), true
	case n >= 232 && n < 256:
		v := 8 + 10*(n-232)
		return v, v, v, true
	default:
		return 0, 0, 0, false
	}
}
