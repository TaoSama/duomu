package collie

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// timerAutoTitleMax caps a title derived from the timer text: a list
	// shows it whole, so it names the purpose instead of quoting the brief.
	timerAutoTitleMax = 16
	// timerTitleMax caps a title given explicitly.
	timerTitleMax      = 40
	timerTitleEllipsis = "…"
)

var (
	// "定时任务：工作简报" names itself after the label.
	timerTitleLabel = regexp.MustCompile(`^(?:定时任务|定时)\s*[：:]\s*`)
	// "【周报】检查进度" leads with a bracketed tag that is part of the name.
	timerTitleTag = regexp.MustCompile(`^[【\[]([^】\]]{1,12})[】\]]\s*`)
	// A heading ends at a colon, except one inside a clock or ratio (09:00, 1:1).
	timerTitleColon = regexp.MustCompile(`：|:[^\d/]|:$`)
	// The first clause ends at sentence or list punctuation.
	timerTitleClause = regexp.MustCompile(`[，,。；;·|！!？?「」【】\[\]]|\s[-–—]\s`)
	timerTitleMarker = regexp.MustCompile(`^(?:[#>*•+-]+|\d+[.)])\s+`)
	timerTitleSpace  = regexp.MustCompile(`\s+`)
)

// autoTimerTitle derives a short, stable title from a timer's text without a
// model call: the first line's heading, its first clause, parentheticals
// dropped, cut at a word boundary. The same text always gives the same title.
func autoTimerTitle(text string) string {
	line := timerTitleFirstLine(text)
	if line == "" {
		return ""
	}
	head := timerTitleLabel.ReplaceAllString(line, "")
	head = timerTitleTag.ReplaceAllString(head, "$1 ")
	head = timerTitleSpace.ReplaceAllString(dropParentheticals(head), " ")
	if loc := timerTitleColon.FindStringIndex(head); loc != nil && loc[0] > 0 {
		head = head[:loc[0]]
	}
	if loc := timerTitleClause.FindStringIndex(head); loc != nil && loc[0] > 0 {
		head = head[:loc[0]]
	}
	head = strings.TrimSpace(head)
	if head == "" {
		head = strings.TrimSpace(timerTitleLabel.ReplaceAllString(line, ""))
	}
	if head == "" {
		head = line
	}
	return clampTimerTitle(head, timerAutoTitleMax)
}

// cleanTimerTitle keeps a given title to one bounded line of valid text.
func cleanTimerTitle(title string) string {
	title = strings.TrimSpace(timerTitleSpace.ReplaceAllString(timerTitlePrintable(title), " "))
	return clampTimerTitle(title, timerTitleMax)
}

// displayTitle is the title shown for a timer: its own, or one derived from
// the text for a timer saved before titles existed.
func (t *Timer) displayTitle() string {
	if t == nil {
		return ""
	}
	if title := cleanTimerTitle(t.Title); title != "" {
		return title
	}
	return autoTimerTitle(t.Text)
}

// timerTitleAfterTextChange keeps a chosen title when the text changes and
// re-derives one that only ever followed the old text.
func timerTitleAfterTextChange(oldTitle, oldText, newText string) string {
	if oldTitle != "" && oldTitle != autoTimerTitle(oldText) {
		return oldTitle
	}
	return autoTimerTitle(newText)
}

func timerTitleFirstLine(text string) string {
	for _, line := range strings.Split(timerTitlePrintable(text), "\n") {
		line = strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)
		line = strings.TrimSpace(timerTitleMarker.ReplaceAllString(strings.TrimSpace(line), ""))
		if line != "" {
			return timerTitleSpace.ReplaceAllString(line, " ")
		}
	}
	return ""
}

// timerTitlePrintable drops invalid UTF-8 and control characters other than
// newlines, so a title never renders as mojibake or breaks a list row.
func timerTitlePrintable(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || r == '\r':
			return ' '
		case unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// dropParentheticals removes (…) and （…） asides, nested or not. An aside
// left open runs to the end of the line.
func dropParentheticals(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch r {
		case '(', '（':
			depth++
			continue
		case ')', '）':
			if depth > 0 {
				depth--
				continue
			}
		}
		if depth == 0 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// clampTimerTitle cuts s to max runes, ellipsis included, without splitting
// an English word or identifier when that keeps at least half the title.
func clampTimerTitle(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	cut := runes[:max-1]
	if isTitleWordRune(runes[max-1]) {
		end := len(cut)
		for end > 0 && isTitleWordRune(cut[end-1]) {
			end--
		}
		if kept := []rune(strings.TrimSpace(string(cut[:end]))); len(kept) >= max/2 {
			cut = cut[:end]
		}
	}
	return strings.TrimRightFunc(string(cut), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("-–—+/&:：", r)
	}) + timerTitleEllipsis
}

func isTitleWordRune(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.')
}
