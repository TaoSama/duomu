package duomu

import (
	"slices"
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
	if e == nil || e.Removed || e.Role != "user" {
		return ""
	}
	// Ordinary web selections can have Answer=false. With a known option
	// list, a free-form reply is human text even if marked as an answer.
	picked := e.Answer
	if id := chatQuote(e); id != "" {
		if parent, _ := sp.entryLocked(id); parent != nil && len(parent.Options) > 0 {
			picked = slices.Contains(cleanOptions(parent.Options), strings.TrimSpace(e.Text))
		}
	}
	if picked {
		return ""
	}
	text := strings.TrimSpace(strings.TrimSuffix(humanText(e.Text), "📎"))
	text = recallWithoutCitations(text)
	if !strings.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return ""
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

var recallStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "that": true, "this": true,
	"from": true, "have": true, "will": true, "your": true, "what": true, "when": true,
	"where": true, "into": true, "only": true, "just": true, "also": true, "about": true,
	"please": true, "check": true, "make": true, "does": true, "been": true, "were": true,
	"一下": true, "一个": true, "这个": true, "那个": true, "我们": true, "你们": true,
	"帮我": true, "帮忙": true, "请问": true, "看看": true, "是否": true, "已经": true,
	"可以": true, "需要": true, "现在": true, "目前": true, "然后": true, "继续": true,
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// extractRecallKeywords splits a user message into meaningful ASCII whole-word
// terms (len >= 2) and CJK terms (len >= 2 runes), deduplicated in order.
func extractRecallKeywords(query string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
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
	for i := 0; i < len(rs); {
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
					for k := 0; k+2 <= len(run) && k < 12; k++ {
						add(string(run[k : k+2]))
					}
				}
			}
			i = j
			continue
		}
		i++
	}
	if len(out) > 16 {
		out = out[:16]
	}
	return out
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

func wholeWordMatchAny(text string, terms []string) (string, bool) {
	for _, term := range terms {
		if wholeWordContains(text, term) {
			return term, true
		}
	}
	return "", false
}
