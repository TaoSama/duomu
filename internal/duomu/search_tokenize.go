package duomu

import (
	"strings"
	"unicode"
)

// Pure-Go indexing and query tokenizer shared by every search source.
// FTS5 unicode61 only splits letter/digit runs, so this layer adds CJK bigrams
// (with unigrams kept for single-character runs), identifier/path splitting,
// camel-case subtokens, and full-width ASCII normalization. The output is a
// space-separated token stream indexed verbatim by FTS5; queries mirror it as
// adjacency phrases.

// asciiFold maps full-width ASCII forms and ideographic space to plain ASCII
// while preserving case so camel-case boundaries remain visible.
func asciiFold(r rune) rune {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E:
		return r - 0xFEE0
	case r == 0x3000:
		return ' '
	}
	return r
}

func isCJKRune(r rune) bool {
	switch {
	case r >= 0x2E80 && r <= 0x2EFF: // CJK radicals
		return true
	case r >= 0x3040 && r <= 0x30FF: // hiragana/katakana
		return true
	case r >= 0x31F0 && r <= 0x31FF: // katakana phonetic extensions
		return true
	case r >= 0x3400 && r <= 0x4DBF: // CJK extension A
		return true
	case r >= 0x4E00 && r <= 0x9FFF: // CJK unified ideographs
		return true
	case r >= 0xF900 && r <= 0xFAFF: // CJK compatibility ideographs
		return true
	case r >= 0x20000 && r <= 0x2FA1F: // CJK extensions B-F
		return true
	case r == 0x3005 || r == 0x3007: // 々 〇
		return true
	}
	return false
}

// isSearchWordRune keeps letters, digits, and identifier/path punctuation
// treated as part of a word. Everything else separates words.
func isSearchWordRune(r rune) bool {
	if r < 128 {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return true
		}
		switch r {
		case '_', '-', '.', '/', ':', '~', '+', '@', '#', '%':
			return true
		}
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

func isLatinSeparator(r rune) bool {
	switch r {
	case '_', '-', '.', '/', ':', '~', '+', '@', '#', '%':
		return true
	}
	return false
}

// camelSplit lowercases a run and splits at camel, acronym, and digit boundaries:
// getUserByID -> get user by id, HTTPServer -> http server, task02 -> task 02.
func camelSplit(s string) []string {
	rs := []rune(s)
	if len(rs) == 0 {
		return nil
	}
	var out []string
	start := 0
	for i := 1; i < len(rs); i++ {
		prev, cur := rs[i-1], rs[i]
		boundary := false
		if unicode.IsLower(prev) && unicode.IsUpper(cur) {
			boundary = true
		} else if unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(rs) && unicode.IsLower(rs[i+1]) {
			boundary = true
		} else if unicode.IsDigit(prev) != unicode.IsDigit(cur) {
			boundary = true
		}
		if boundary {
			if i > start {
				out = append(out, strings.ToLower(string(rs[start:i])))
			}
			start = i
		}
	}
	out = append(out, strings.ToLower(string(rs[start:])))
	res := out[:0]
	for _, p := range out {
		if p != "" {
			res = append(res, p)
		}
	}
	if len(res) == 0 {
		return []string{strings.ToLower(s)}
	}
	return res
}

// latinParts splits an identifier-like run on _ - . / : ~ + @ # % and then at
// camel boundaries, returning lowercase subtokens.
func latinParts(word string) []string {
	var segs []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			segs = append(segs, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range word {
		if isLatinSeparator(r) {
			flush()
			continue
		}
		cur = append(cur, r)
	}
	flush()
	var out []string
	for _, seg := range segs {
		out = append(out, camelSplit(seg)...)
	}
	return out
}

// cjkIndexTokens returns the indexed token stream for one contiguous CJK run:
// sliding 2-grams first (so phrase queries stay adjacent), then individual
// characters so single-character queries still have a unigram.
func cjkIndexTokens(run []rune) []string {
	if len(run) == 1 {
		return []string{string(run)}
	}
	out := make([]string, 0, len(run)*2)
	for i := 0; i+1 < len(run); i++ {
		out = append(out, string(run[i:i+2]))
	}
	for _, r := range run {
		out = append(out, string(r))
	}
	return out
}

// searchIndexText converts raw text into the deterministic token stream stored
// in FTS5 columns. Query construction uses the same rune classification.
func searchIndexText(s string) string {
	if s == "" {
		return ""
	}
	rs := []rune(s)
	out := make([]string, 0, len(rs))
	for i := 0; i < len(rs); {
		r := asciiFold(rs[i])
		if isCJKRune(r) {
			j := i
			var run []rune
			for j < len(rs) {
				rr := asciiFold(rs[j])
				if !isCJKRune(rr) {
					break
				}
				run = append(run, rr)
				j++
			}
			out = append(out, cjkIndexTokens(run)...)
			i = j
			continue
		}
		if isSearchWordRune(r) {
			j := i
			var raw []rune
			for j < len(rs) {
				rr := asciiFold(rs[j])
				if isCJKRune(rr) || !isSearchWordRune(rr) {
					break
				}
				raw = append(raw, rr)
				j++
			}
			parts := latinParts(string(raw))
			if len(parts) == 0 {
				i = j
				continue
			}
			out = append(out, strings.ToLower(string(raw)))
			if len(parts) > 1 {
				out = append(out, parts...)
			}
			i = j
			continue
		}
		i++
	}
	return strings.Join(out, " ")
}

// ftsGroup is one ANDed query component. Tokens are joined into an FTS5
// adjacency phrase, or loosened into AND/OR bigrams on fallback.
type ftsGroup struct {
	tokens []string
	cjk    bool
	prefix bool
}

func queryGroups(field string) []ftsGroup {
	rs := []rune(field)
	var groups []ftsGroup
	for i := 0; i < len(rs); {
		r := asciiFold(rs[i])
		if isCJKRune(r) {
			j := i
			var run []rune
			for j < len(rs) {
				rr := asciiFold(rs[j])
				if !isCJKRune(rr) {
					break
				}
				run = append(run, rr)
				j++
			}
			if len(run) == 1 {
				groups = append(groups, ftsGroup{tokens: []string{string(run)}, cjk: true})
			} else {
				toks := make([]string, 0, len(run)-1)
				for k := 0; k+1 < len(run); k++ {
					toks = append(toks, string(run[k:k+2]))
				}
				groups = append(groups, ftsGroup{tokens: toks, cjk: true})
			}
			i = j
			continue
		}
		if isSearchWordRune(r) {
			j := i
			var raw []rune
			for j < len(rs) {
				rr := asciiFold(rs[j])
				if isCJKRune(rr) || !isSearchWordRune(rr) {
					break
				}
				raw = append(raw, rr)
				j++
			}
			parts := latinParts(string(raw))
			if len(parts) == 0 {
				i = j
				continue
			}
			groups = append(groups, ftsGroup{tokens: parts})
			i = j
			continue
		}
		i++
	}
	return groups
}

// buildFTSQuery returns the strict FTS5 MATCH expression plus the parsed groups
// so callers can fall back to looser CJK bigram matching on zero hits.
func buildFTSQuery(q string) (string, []ftsGroup) {
	fields := strings.Fields(q)
	var groups []ftsGroup
	for _, f := range fields {
		prefix := strings.HasSuffix(f, "*")
		if prefix {
			f = strings.TrimRight(f, "*")
		}
		if f == "" {
			continue
		}
		gs := queryGroups(f)
		if len(gs) == 0 {
			continue
		}
		if prefix {
			gs[len(gs)-1].prefix = true
		}
		groups = append(groups, gs...)
	}
	return ftsQueryString(groups), groups
}

func ftsQuoteToken(tok string) string {
	return `"` + strings.ReplaceAll(tok, `"`, `""`) + `"`
}

func ftsQueryString(groups []ftsGroup) string {
	parts := make([]string, 0, len(groups))
	for _, g := range groups {
		if len(g.tokens) == 0 {
			continue
		}
		ph := ftsQuoteToken(strings.Join(g.tokens, " "))
		if g.prefix {
			ph += "*"
		}
		parts = append(parts, ph)
	}
	return strings.Join(parts, " ")
}

// ftsPrefixQuery appends FTS5 prefix wildcards to non-CJK groups that do not
// already carry one so partial Latin/camel prefixes (e.g. "coll", "getUs")
// resolve inside FTS5 with BM25 ranking before falling back to substring scan.
func ftsPrefixQuery(groups []ftsGroup) string {
	changed := false
	prefixed := make([]ftsGroup, len(groups))
	for i, g := range groups {
		prefixed[i] = g
		if !g.cjk && len(g.tokens) > 0 && !g.prefix {
			prefixed[i].prefix = true
			changed = true
		}
	}
	if !changed {
		return ""
	}
	return ftsQueryString(prefixed)
}

// ftsFallback is one loosened MATCH expression. loose marks the permissive OR
// tier, which callers rank by relevance rather than recency.
type ftsFallback struct {
	query string
	loose bool
}

// ftsFallbackQueries loosens multi-token CJK phrases into quoted bigrams when
// strict adjacency returns zero hits: first requiring all bigrams (AND), then
// allowing any surviving bigram (OR).
func ftsFallbackQueries(groups []ftsGroup) []ftsFallback {
	andParts := make([]string, 0, len(groups))
	orParts := make([]string, 0, len(groups))
	loosened := false
	for _, g := range groups {
		if len(g.tokens) == 0 {
			continue
		}
		if g.cjk && len(g.tokens) > 1 {
			quoted := make([]string, len(g.tokens))
			for i, t := range g.tokens {
				quoted[i] = ftsQuoteToken(t)
			}
			andParts = append(andParts, "("+strings.Join(quoted, " AND ")+")")
			orParts = append(orParts, "("+strings.Join(quoted, " OR ")+")")
			loosened = true
			continue
		}
		ph := ftsQuoteToken(strings.Join(g.tokens, " "))
		if g.prefix {
			ph += "*"
		}
		andParts = append(andParts, ph)
		orParts = append(orParts, ph)
	}
	if !loosened {
		return nil
	}
	return []ftsFallback{
		{query: strings.Join(andParts, " AND "), loose: false},
		{query: strings.Join(orParts, " AND "), loose: true},
	}
}
