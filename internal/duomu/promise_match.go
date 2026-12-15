package duomu

import (
	"regexp"
	"strings"
)

var (
	promiseInlineCodeRE = regexp.MustCompile("`[^`\n]*`")
	promiseQuotedRE     = regexp.MustCompile(`(?s)"[^"]*"|“[^”]*”|‘[^’]*’|「[^」]*」|『[^』]*』|《[^》]*》`)
	promiseSentenceRE   = regexp.MustCompile(`[^\n。！？!?；;.]+[。！？!?；;.]?`)
	promiseConditionRE  = regexp.MustCompile(`(?i)如果|假如|倘若|要是|除非|\bif\b|\bunless\b`)
	promiseReportedRE   = regexp.MustCompile(`(?i)他说|她说|他们说|用户原话|用户说|转述|原文(?:是|为|：)|\b(?:he|she|they)\s+said\b|\buser\s+said\b`)
	promiseNegationRE   = regexp.MustCompile(`(?i)我不会|我不再|我不打算|我不准备|不会跟进|无需跟进|不用跟进|不必跟进|暂不跟进|\bi\s+(?:won't|will not|will never|am not going to)\b`)
	promiseCompletedRE  = regexp.MustCompile(`(?i)^(?:我\s*)?(?:已经|已)(?:发|安排|跟进|确认|检查|复查|处理)|\bi(?:'ve| have)? already\b`)

	promiseDirectRE = regexp.MustCompile(`(?i)我(?:会|要|来)(?:尽快|及时|继续|再|稍后|回头|晚点|之后|认真|主动)*\s*(?:跟进|盯着|盯一下|盯|安排|处理|再看一下|再看看|再看|复查|确认一下|确认|检查一下|检查|回顾一下|回顾)|\bI(?:'ll| will)\s+(?:follow[ -]up|monitor|review|check|handle|look (?:into|at)|confirm|arrange|schedule|get back)\b`)
	promiseLaterRE  = regexp.MustCompile(`(?:等会儿|稍后|回头|晚点|待会儿|过会儿|之后|一会儿|一会)[^\n。！？!?；;.]{0,24}?(?:我)?\s*(?:会|要|来|再|继续)?\s*(?:跟进|盯|安排|处理|复查|确认|检查|回顾|再看一下|再看看|再看|看一下|看看|发给你|告诉你)`)
	promiseClockRE  = regexp.MustCompile(`^\s*(?:我\s*)?(?:今天\s*)?(?:[01]?\d|2[0-3])\s*(?:点|时)(?:\s*(?:\d{1,2}\s*分|半))?\s*(?:我)?\s*(?:会|要|来|再|继续)?\s*(?:复查|确认|检查|跟进|处理|再看一下|再看看|再看|看一下|看看|盯)`)
	promiseDate     = `(?:明天|明早|明晚|后天|今晚|今天晚上|下周[一二三四五六日天]?|周[一二三四五六日天]|星期[一二三四五六日天])`
	promiseDateRE   = regexp.MustCompile(`(?:我\s*` + promiseDate + `[^\n。！？!?；;.]{0,12}(?:会|要|来)?\s*(?:跟进|盯|安排|处理|复查|确认|检查|回顾|再看|告诉你)|` + promiseDate + `[^\n。！？!?；;.]{0,12}我\s*(?:会|要|来)?\s*(?:跟进|盯|安排|处理|复查|确认|检查|回顾|再看|告诉你))`)
	promiseDelayRE  = regexp.MustCompile(`(?:我\s*(?:白天|之后|稍后|晚点|回头|今晚|明早|明天)|(?:白天|之后|稍后|晚点|回头|今晚|明早|明天)[^\n。！？!?；;.]{0,12}我)[^\n。！？!?；;.]{0,24}(?:把[^\n。！？!?；;.]{0,40}发给你|告诉你结果|安排[^\n。！？!?；;.]{0,20}(?:检查|复查|跟进))`)
)

// promiseMatches returns normalized clauses containing a concrete future action.
// Quoted material and code are excluded before matching so examples do not count.
func promiseMatches(reply string) []string {
	clean := cleanPromiseReply(reply)
	seen := map[string]bool{}
	var out []string
	for _, sentence := range promiseSentenceRE.FindAllString(clean, -1) {
		if strings.ContainsAny(sentence, "?？") || promiseConditionRE.MatchString(sentence) || promiseReportedRE.MatchString(sentence) {
			continue
		}
		for clause := range strings.FieldsFuncSeq(sentence, func(r rune) bool { return r == '，' || r == ',' }) {
			clause = normalizePromiseClause(clause)
			if clause == "" || seen[clause] || promiseNegationRE.MatchString(clause) || promiseCompletedRE.MatchString(clause) {
				continue
			}
			if promiseDirectRE.MatchString(clause) || promiseLaterRE.MatchString(clause) || promiseClockRE.MatchString(clause) || promiseDateRE.MatchString(clause) || promiseDelayRE.MatchString(clause) {
				seen[clause] = true
				out = append(out, clause)
			}
		}
	}
	return out
}

func normalizePromiseClause(s string) string {
	return strings.Trim(oneLine(strings.ToLower(s)), " \t\r\n.。!！?？;；,，")
}

func cleanPromiseReply(reply string) string {
	reply = strings.ReplaceAll(strings.ReplaceAll(reply, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(reply, "\n")
	kept := lines[:0]
	fence := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		marker := ""
		switch {
		case strings.HasPrefix(trimmed, "```"):
			marker = "```"
		case strings.HasPrefix(trimmed, "~~~"):
			marker = "~~~"
		}
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if marker != "" {
			fence = marker
			continue
		}
		if strings.HasPrefix(trimmed, ">") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "    ") {
			continue
		}
		kept = append(kept, promiseInlineCodeRE.ReplaceAllString(line, " "))
	}
	return promiseQuotedRE.ReplaceAllString(strings.Join(kept, "\n"), " ")
}
