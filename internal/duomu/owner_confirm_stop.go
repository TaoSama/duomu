package duomu

import (
	"regexp"
	"strings"
	"unicode"
)

// What calls off a call the owner already approved: the message opens with a
// clause that is all a word to stop. A word within a longer clause ("等你结果",
// "取消明天的会"), a question or a condition before it does not.
var (
	stopClause = regexp.MustCompile(`^(?:` +
		`(?:算了|等等|等一下|等下|不对)?(?:我|你|先|快|请|都|全部?|那就?|还是|赶紧|马上|立刻|麻烦)*` +
		`(?:别+|不要|(?:停+(?:下来?|止|手)?|暂停|打住|中止|终止|取消|撤回|撤销|撤掉|作废|不同意|(?:别|不要|不用|不)再?(?:发送?|执行)(?:出去)?)` +
		`(?:发送?|执行|刚[才刚]的?|[这那两条个]|消息|确认|动作|操作)*)(?:了|一?下|谢谢)*` +
		`|(?:(?:please|pls|no|oh|ok|wait|hold on|actually|just|sorry) )*` +
		`(?:(?:stop|cancel|abort)(?: (?:it|this|that|them|all|everything|sending|the (?:send|message)))*` +
		`|(?:don't|dont|do not)(?: (?:send|run|execute|post|do)(?: (?:it|this|that|them|anything))?)?|hold off|call it off)` +
		`(?: (?:yet|now|for now|right now|please|pls|thanks|thank you))*)$`)
	// These stop only when nothing else follows: "算了，发吧" goes ahead.
	dropClause = regexp.MustCompile(`^(?:(?:还是)?(?:算了)+|never ?mind|forget it)$`)
	// These neither stop nor go ahead.
	fillerClause = regexp.MustCompile(`^(?:不|不对|不行|(?:发|写|搞|弄)?错了|好的?|等等|等一?下|等会儿?|抱歉|对不起|不好意思|谢谢|我自己[来发]` +
		`|no|oh|ok|okay|wait|hold on|hey|sorry|actually|please|thanks|thank you)$`)
	stopSoftener = regexp.MustCompile(`[吧啊呀哈啦哦嘛呢哎]+`)
	hanSpace     = regexp.MustCompile(`(\p{Han})\s+`)
)

// ownerStops reads what the owner said, without the trigger word.
func ownerStops(text string) bool {
	text = strings.ToLower(strings.ReplaceAll(text, "’", "'"))
	dropped := false
	for _, clause := range strings.FieldsFunc(text, splitsClause) {
		clause = strings.Join(strings.Fields(stopSoftener.ReplaceAllString(clause, "")), " ")
		clause = hanSpace.ReplaceAllString(clause, "$1")
		switch {
		case clause == "", fillerClause.MatchString(clause):
		case stopClause.MatchString(clause):
			return true
		case dropClause.MatchString(clause):
			dropped = true
		default:
			return false
		}
	}
	return dropped
}

// splitsClause keeps question marks and quotes: a stop asked about or quoted is
// none. The last two are what emoji are joined with.
func splitsClause(r rune) bool {
	if strings.ContainsRune(`'"“”‘「」『』?？❓❔⁉@/`, r) {
		return false
	}
	return r == '\n' || unicode.IsPunct(r) || unicode.IsSymbol(r) || r == '\uFE0F' || r == '\u200D'
}
