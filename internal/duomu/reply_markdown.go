package duomu

import (
	"regexp"
	"strings"
)

var (
	replyMarkdownInput  = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "", "\x01", "")
	replyDetailsOpen    = regexp.MustCompile(`(?i)^ {0,3}<details( open)?>[ \t]*(.*?)\s*$`)
	replyDetailsSummary = regexp.MustCompile(`(?i)^ {0,3}<summary>(.*?)</summary>[ \t]*`)
	replySummaryOpening = regexp.MustCompile(`(?i)^\s*<summary\b`)
	replyDetailsClose   = regexp.MustCompile(`(?i)</details>\s*$`)
)

// Exclude rich fences and collapsed details from the length warning. Ordinary
// code fences are opaque so examples of rich markup inside them still count.
func stripRichReplyBlocks(s string) string {
	lines := strings.Split(replyMarkdownInput.Replace(s), "\n")
	type fold struct {
		start, body, end   int
		title, first, last string
		open, valid        bool
	}
	var stack []fold
	closed := make(map[int]fold)
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if m := replyFenceLine.FindStringSubmatch(line); m != nil && (m[2][0] != '`' || !strings.Contains(m[3], "`")) {
			end, hasClose := replyFenceEnd(lines, i, m[2])
			if hasClose && replyFenceRendersRich(m[3], len(m[1]), lines[i+1:end]) {
				clear(lines[i : end+1])
			}
			i = end
			continue
		}
		if m := replyDetailsOpen.FindStringSubmatch(line); m != nil {
			f := fold{start: i, body: i + 1, open: m[1] != ""}
			tail, titleLine := m[2], i
			if tail == "" {
				for titleLine++; titleLine < len(lines) && strings.TrimFunc(lines[titleLine], replyMarkdownSpace) == ""; titleLine++ {
				}
				if titleLine < len(lines) {
					tail = lines[titleLine]
				}
			}
			summary := replyDetailsSummary.FindStringSubmatch(tail)
			f.valid = summary != nil || !replySummaryOpening.MatchString(tail)
			if summary != nil {
				f.title = strings.TrimFunc(summary[1], replyMarkdownSpace)
				tail = tail[len(summary[0]):]
			}
			if summary != nil || titleLine == i {
				f.body = titleLine + 1
				i = titleLine
				if close := replyDetailsClose.FindStringIndex(tail); close != nil {
					if f.valid {
						f.end, f.first = i, tail[:close[0]]
						closed[f.start] = f
					}
					continue
				}
				f.first = tail
			}
			stack = append(stack, f)
		} else if close := replyDetailsClose.FindStringIndex(line); len(stack) > 0 && close != nil {
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if f.valid {
				f.end, f.last = i, line[:close[0]]
				closed[f.start] = f
			}
		}
	}

	var visible strings.Builder
	for i := 0; i < len(lines); i++ {
		if f, ok := closed[i]; ok && (len(stack) == 0 || i < stack[0].start) {
			visible.WriteString(f.title)
			if f.open {
				visible.WriteByte('\n')
				visible.WriteString(f.first)
				lines[f.end] = f.last
				i = f.body - 1
			} else {
				i = f.end
			}
		} else {
			visible.WriteString(lines[i])
		}
		visible.WriteByte('\n')
	}
	return visible.String()
}
