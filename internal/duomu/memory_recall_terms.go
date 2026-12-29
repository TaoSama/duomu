package duomu

import (
	"strings"
	"unicode"
)

// Chat entries hold the original text. Trigger.Text includes a quoted prompt
// and cannot distinguish button answers when the entry is unavailable.
func (sp *Super) recallChatTextLocked(t *Trigger) string {
	if t.Source != "chat" || t.Ref == "" {
		return ""
	}
	e, _ := sp.entryLocked(t.Ref)
	if e == nil || e.Removed || e.Role != "user" || e.Answer {
		return ""
	}
	text := strings.TrimSpace(strings.TrimSuffix(humanText(e.Text), "📎"))
	text = recallWithoutCitations(text)
	compact := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, text)
	if compact == "" {
		return ""
	}
	if len([]rune(compact)) <= recallShortConfirmation {
		switch compact {
		case "好的", "继续", "确认", "是的", "好的继续", "是的继续", "好继续", "可以继续", "继续执行", "好的执行", "按这个来", "就这样", "就这么办", "确认执行", "没问题继续":
			return ""
		}
	}
	return text
}

// Inline citations from file-quotes.js live inside Entry.Text. Keep the
// author's comments and trailing message, never the quoted source or header.
func recallWithoutCitations(text string) string {
	var parts []string
	for strings.HasPrefix(text, "[引用 ") {
		header, rest, ok := strings.Cut(text, "\n")
		if !ok || !strings.Contains(header, "] ") || !strings.Contains(header, " · ") {
			break
		}
		body := quoteBlockBodyRe.FindStringIndex(rest)
		if body == nil {
			break
		}
		text = rest[body[1]:]
		if note := quoteBlockNoteRe.FindStringIndex(text); note != nil {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(text[:note[1]], "意见：")))
			text = text[note[1]:]
		}
		text = strings.TrimSpace(text)
	}
	if len(parts) == 0 {
		return text
	}
	return strings.TrimSpace(strings.Join(append(parts, text), "\n"))
}

const (
	recallKeywordLimit      = 16
	recallBigramsPerRun     = 6
	recallShortConfirmation = 6
)

var recallStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "that": true, "this": true,
	"from": true, "have": true, "will": true, "your": true, "what": true, "when": true,
	"where": true, "into": true, "only": true, "just": true, "also": true, "about": true,
	"please": true, "check": true, "make": true, "does": true, "been": true, "were": true,
	"一下": true, "一个": true, "这个": true, "那个": true, "我们": true, "你们": true,
	"帮我": true, "帮忙": true, "请问": true, "看看": true, "是否": true, "已经": true,
	"可以": true, "需要": true, "现在": true, "目前": true, "然后": true, "继续": true,
	"in": true, "to": true, "you": true, "reply": true, "said": true, "earlier": true,
	"how": true, "why": true, "is": true, "are": true, "can": true, "it": true,
	"of": true, "on": true, "do": true, "my": true, "as": true, "an": true,
	"or": true, "yes": true, "ok": true, "是不是": true, "是不": true, "不是": true,
	"是有": true, "有点": true, "感觉": true, "我感": true, "觉现": true, "在是": true,
	"所有": true, "可能": true, "问题": true, "排查": true, "回复": true, "是的": true,
	"什么": true, "为什么": true, "为什": true, "怎么": true, "这些": true, "那个时候": true,
	"还是": true, "因为": true, "应该": true, "上面": true, "下面": true, "没有": true,
	"一下子": true, "好的": true, "确认": true, "好吧": true, "行吧": true, "没问题": true,
	"执行": true, "收到": true,
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

var recallFiller = strings.NewReplacer("是不是", " ", "有点", " ", "我感觉", " ", "现在", " ")

// extractRecallKeywords splits a user message into meaningful ASCII whole-word
// terms (len >= 2) and CJK terms (len >= 2 runes), deduplicated in order.
func extractRecallKeywords(query string) []string {
	// Split filler before generating overlapping pairs across its boundaries.
	query = recallFiller.Replace(query)
	var out, fragments []string
	seen := map[string]bool{}
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" || strings.Trim(tok, "0123456789-_") == "" {
			return
		}
		low := strings.ToLower(tok)
		if recallStopWords[low] || seen[low] {
			return
		}
		seen[low] = true
		out = append(out, tok)
	}
	rs := []rune(query)
	for i := 0; i < len(rs) && len(out) < recallKeywordLimit; {
		r := rs[i]
		if isASCIIWordRune(r) {
			j := i + 1
			for j < len(rs) && (isASCIIWordRune(rs[j]) || rs[j] == '_' || rs[j] == '-') {
				j++
			}
			word := strings.Trim(string(rs[i:j]), "_-")
			if len(word) >= 2 {
				add(word)
			}
			i = j
			continue
		}
		if isCJKRune(r) {
			j := i + 1
			for j < len(rs) && isCJKRune(rs[j]) {
				j++
			}
			run := rs[i:j]
			if len(run) >= 2 {
				add(string(run))
				if len(run) > 4 {
					// Also extract sliding 2-char bigrams for long unsegmented Chinese phrases
					// so natural prose can match concise headings/notes.
					for k := 0; k+2 <= len(run) && k < recallBigramsPerRun && len(fragments) < recallKeywordLimit*2; k++ {
						fragments = append(fragments, string(run[k:k+2]))
					}
				}
			}
			i = j
			continue
		}
		i++
	}
	// Reserve the first slots for intact words, including identifiers late in a sentence.
	for _, frag := range fragments {
		if len(out) >= recallKeywordLimit {
			break
		}
		add(frag)
	}
	return out[:min(len(out), recallKeywordLimit)]
}

// wholeWordContains checks whether term appears in text. For ASCII-only terms,
// both boundaries must be non-alphanumeric so e.g. "test" does not match
// "latest" or "contest", "search" does not match "research", and "sqlite" does
// not match "sqliteish".
func wholeWordContains(text, term string) bool {
	if text == "" || term == "" {
		return false
	}
	termRunes := toLowerRunes(term)
	if len(termRunes) == 0 {
		return false
	}
	isASCII := true
	for _, r := range termRunes {
		if r > unicode.MaxASCII {
			isASCII = false
			break
		}
	}
	hay := toLowerRunes(text)
	n, m := len(hay), len(termRunes)
	if m > n {
		return false
	}
	if !isASCII {
		return runesIndexFold(hay, termRunes) >= 0
	}
	first := termRunes[0]
	for i := 0; i <= n-m; i++ {
		if hay[i] != first {
			continue
		}
		if i > 0 && isASCIIWordRune(hay[i-1]) {
			continue
		}
		if i+m < n && isASCIIWordRune(hay[i+m]) {
			continue
		}
		match := true
		for j := 1; j < m; j++ {
			if hay[i+j] != termRunes[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
