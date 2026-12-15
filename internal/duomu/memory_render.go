package duomu

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// recentMessageMaxRunes bounds each entry in messages.md by true rune count
	// (including any trailing ellipsis) so CJK/English turns stay faithful.
	recentMessageMaxRunes = 550
	// recentMessageMaxLines caps preserved line breaks per messages.md entry.
	recentMessageMaxLines = 10
	// recentMessageMaxAttachedUsers caps displayed human bubbles per turn.
	recentMessageMaxAttachedUsers = 2
	// recentMessageMaxMetaRunes caps thread, topic, and worker metadata tags.
	recentMessageMaxMetaRunes = 64
	// recentMessagesMaxBytes is the hard UTF-8 byte budget for messages.md.
	recentMessagesMaxBytes = 16 << 10
)

const recentMessagesHeader = "# Recent conversation between the human and Collie (written by the hub, oldest first)\n"

func clipRunesPreserveLines(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	n := 0
	for i := range s {
		if n == maxRunes-1 {
			return strings.TrimRight(s[:i], " \t\r\n") + "…"
		}
		n++
	}
	return s
}

func formatConversationEntryBody(e *Entry, maxRunes, maxLines int) string {
	if e == nil {
		return ""
	}
	txt := e.Text
	if e.Role == "user" {
		txt = humanText(txt)
	}
	txt = strings.ReplaceAll(txt, "\r\n", "\n")
	txt = strings.ReplaceAll(txt, "\r", "\n")
	rawLines := strings.Split(txt, "\n")
	clean := make([]string, 0, len(rawLines))
	blankRun := 0
	for _, line := range rawLines {
		trimmed := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			if len(clean) == 0 || blankRun > 0 {
				continue
			}
			blankRun++
			clean = append(clean, "")
			continue
		}
		blankRun = 0
		clean = append(clean, trimmed)
	}
	for len(clean) > 0 && clean[len(clean)-1] == "" {
		clean = clean[:len(clean)-1]
	}
	if len(clean) == 0 {
		return ""
	}
	lineTruncated := false
	if maxLines > 0 && len(clean) > maxLines {
		clean = clean[:maxLines]
		for len(clean) > 0 && clean[len(clean)-1] == "" {
			clean = clean[:len(clean)-1]
		}
		lineTruncated = true
	}
	joined := strings.Join(clean, "\n")
	runeCount := utf8.RuneCountInString(joined)
	if maxRunes > 0 && runeCount > maxRunes {
		return clipRunesPreserveLines(joined, maxRunes)
	}
	if lineTruncated && !strings.HasSuffix(joined, "…") {
		if maxRunes > 0 && runeCount >= maxRunes {
			return clipRunesPreserveLines(joined+"…", maxRunes)
		}
		joined += "…"
	}
	return joined
}

func sanitizeMetaTag(s string, maxRunes int) string {
	s = oneLine(s)
	if s == "" {
		return ""
	}
	return clipRunesPreserveLines(s, maxRunes)
}

func formatConversationBullet(e *Entry, includeTopic bool, maxRunes, maxLines int) string {
	if e == nil {
		return ""
	}
	speaker := "Collie"
	if e.Role == "user" {
		speaker = "Human"
	}
	thread := sanitizeMetaTag(normalizeConversationThread(e.Thread), recentMessageMaxMetaRunes)
	if thread == "" {
		thread = mainThread
	}
	topicTag := ""
	if includeTopic {
		if tp := sanitizeMetaTag(cleanTopic(e.Topic), recentMessageMaxMetaRunes); tp != "" {
			topicTag = " [topic: " + tp + "]"
		}
	}
	sourceTag := ""
	if e.Role == "collie" && e.Re != nil {
		if w := sanitizeMetaTag(e.Re.Worker, recentMessageMaxMetaRunes); w != "" {
			sourceTag = " [worker: " + w + "]"
		} else if strings.TrimSpace(e.Re.Entry) == "" && strings.TrimSpace(e.Re.Who) == "定时" {
			sourceTag = " [timer]"
		}
	}
	body := formatConversationEntryBody(e, maxRunes, maxLines)
	if body == "" {
		return ""
	}
	header := fmt.Sprintf("- %s [%s] [%s]%s%s ", e.At.Format("01-02 15:04"), speaker, thread, topicTag, sourceTag)
	if !strings.Contains(body, "\n") {
		return header + body
	}
	parts := strings.Split(body, "\n")
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(parts[0])
	for _, line := range parts[1:] {
		if line == "" {
			b.WriteString("\n")
		} else {
			b.WriteString("\n  ")
			b.WriteString(line)
		}
	}
	return b.String()
}

func renderTurnBlock(t conversationTurn, includeTopic bool, maxRunes, maxLines int) string {
	items := selectTurnDisplayEntries(t)
	lines := make([]string, 0, len(items))
	for _, e := range items {
		if b := formatConversationBullet(e, includeTopic, maxRunes, maxLines); b != "" {
			lines = append(lines, b)
		}
	}
	return strings.Join(lines, "\n")
}

// fitNewestTurnBlock shrinks a single turn to fit within maxBytes when even one
// turn at default caps exceeds the remaining file budget.
func fitNewestTurnBlock(t conversationTurn, includeTopic bool, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	for _, runes := range []int{recentMessageMaxRunes, 320, 180, 96, 48, 24} {
		if block := renderTurnBlock(t, includeTopic, runes, recentMessageMaxLines); block != "" && len(block) <= maxBytes {
			return block
		}
	}
	items := selectTurnDisplayEntries(t)
	if len(items) == 0 {
		return ""
	}
	last := items[len(items)-1]
	for runes := 120; runes >= 8; runes = runes * 2 / 3 {
		if b := formatConversationBullet(last, includeTopic, runes, 4); b != "" && len(b) <= maxBytes {
			return b
		}
	}
	return ""
}

// renderMessagesMarkdown builds messages.md allocating maxBytes from the newest
// turns backward so the file stays strictly within budget even for dense CJK
// or 4-byte UTF-8 content.
func renderMessagesMarkdown(turns []conversationTurn, includeTopic bool, active []string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = recentMessagesMaxBytes
	}
	footer := ""
	if len(active) > 0 {
		trimmed := make([]string, 0, len(active))
		for _, a := range active {
			if clean := sanitizeMetaTag(a, recentMessageMaxMetaRunes); clean != "" {
				trimmed = append(trimmed, clean)
			}
		}
		for len(trimmed) > 0 {
			cand := "\nActive topics (last 24h, newest first; reuse verbatim): " + strings.Join(trimmed, " | ") + "\n"
			if len(recentMessagesHeader)+len(cand) <= maxBytes {
				footer = cand
				break
			}
			trimmed = trimmed[:len(trimmed)-1]
		}
	}
	bodyBudget := maxBytes - len(recentMessagesHeader) - len(footer) - 2
	var keptRev []string
	used := 0
	if bodyBudget > 0 {
		for i := len(turns) - 1; i >= 0; i-- {
			block := renderTurnBlock(turns[i], includeTopic, recentMessageMaxRunes, recentMessageMaxLines)
			if block == "" {
				continue
			}
			sep := 0
			if len(keptRev) > 0 {
				sep = 1
			}
			if used+sep+len(block) <= bodyBudget {
				keptRev = append(keptRev, block)
				used += sep + len(block)
				continue
			}
			if len(keptRev) == 0 {
				if shrunk := fitNewestTurnBlock(turns[i], includeTopic, bodyBudget); shrunk != "" {
					keptRev = append(keptRev, shrunk)
				}
			}
			break
		}
	}
	for i, j := 0, len(keptRev)-1; i < j; i, j = i+1, j-1 {
		keptRev[i], keptRev[j] = keptRev[j], keptRev[i]
	}
	var b strings.Builder
	b.WriteString(recentMessagesHeader)
	if len(keptRev) > 0 {
		b.WriteString("\n")
		b.WriteString(strings.Join(keptRev, "\n"))
		b.WriteString("\n")
	}
	if footer != "" {
		b.WriteString(footer)
	}
	return b.String()
}
