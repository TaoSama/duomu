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
	"in": true, "to": true, "you": true, "reply": true, "said": true, "earlier": true,
	"how": true, "why": true, "is": true, "are": true, "can": true, "it": true,
	"of": true, "on": true, "do": true, "my": true, "as": true, "an": true,
	"or": true, "yes": true, "ok": true, "是不是": true, "是不": true, "不是": true,
	"是有": true, "有点": true, "感觉": true, "我感": true, "觉现": true, "在是": true,
	"所有": true, "可能": true, "问题": true, "排查": true, "回复": true, "是的": true,
	"什么": true, "为什么": true, "为什": true, "怎么": true, "这些": true, "那个时候": true,
	"还是": true, "因为": true, "应该": true, "上面": true, "下面": true, "没有": true,
	"一下子": true, "好的": true, "确认": true, "好吧": true, "行吧": true, "没问题": true,
	"执行": true, "收到": true, "推荐": true, "实现": true, "功能": true, "相关": true, "支持": true,
	"处理": true, "修改": true, "方案": true, "内容": true, "东西": true, "项目": true,
	"md": true, "file": true, "use": true, "using": true, "get": true, "work": true, "new": true, "old": true,
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

var recallFiller = strings.NewReplacer("是不是", " ", "有点", " ", "我感觉", " ", "现在", " ")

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

const (
	recallKeywordLimit   = 16
	recallShortPhrase    = 4 // longer unsegmented clauses also contribute sliding pairs
	recallMinEntityRunes = 3 // two-character Chinese fragments cannot establish identity
)

type recallKeyword struct {
	word     string
	run      int // all fragments of a continuous phrase share one vote
	fragment bool
}

type recallQuery struct {
	terms  []recallKeyword
	when   string
	recent map[string]bool
}

// Scan first. Share slots between identifiers, short phrases, long clauses
// and fragments, sampling both ends of each bucket before its middle.
func extractRecallKeywords(query string) recallQuery {
	var q recallQuery
	query = recallTimeWords.ReplaceAllStringFunc(query, func(word string) string {
		if q.when == "" || q.when == "之前" || q.when == "上次" {
			q.when = word
		}
		return " "
	})
	rs := []rune(recallFiller.Replace(query))
	var identifiers, phrases, clauses, fragments []recallKeyword
	seen := map[string]bool{}
	add := func(bucket *[]recallKeyword, word string, run int, fragment bool) {
		word = strings.ToLower(strings.Trim(word, "_-"))
		if len([]rune(word)) < 2 || strings.Trim(word, "0123456789-_") == "" || seen[word] || recallStopWords[word] {
			return
		}
		seen[word] = true
		*bucket = append(*bucket, recallKeyword{word, run, fragment})
	}
	for i := 0; i < len(rs); {
		j := i + 1
		switch {
		case isASCIIWordRune(rs[i]):
			for j < len(rs) && (isASCIIWordRune(rs[j]) || rs[j] == '_' || rs[j] == '-') {
				j++
			}
			add(&identifiers, string(rs[i:j]), i, false)
		case isCJKRune(rs[i]):
			for j < len(rs) && isCJKRune(rs[j]) {
				j++
			}
			if j-i <= recallShortPhrase {
				add(&phrases, string(rs[i:j]), i, false)
			} else {
				add(&clauses, string(rs[i:j]), i, false)
				for k := i; k+1 < j; k++ {
					add(&fragments, string(rs[k:k+2]), i, true)
				}
			}
		}
		i = j
	}
	buckets := [][]recallKeyword{identifiers, phrases, fragments, clauses}
	for round := 0; len(q.terms) < recallKeywordLimit; round++ {
		before := len(q.terms)
		for _, b := range buckets {
			if round >= len(b) {
				continue
			}
			i := round / 2
			if round%2 != 0 {
				i = len(b) - 1 - i
			}
			q.terms = append(q.terms, b[i])
			if len(q.terms) == recallKeywordLimit {
				return q
			}
		}
		if before == len(q.terms) {
			break
		}
	}
	return q
}
