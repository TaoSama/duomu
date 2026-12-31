package duomu

import (
	"regexp"
	"strings"
)

// What calls off a call the owner already approved: a word that stops, anywhere
// in the message and whatever is around it. Sending cannot be taken back while
// stopping costs one more yes, so do not look at what follows the word, nor add
// more exceptions.
var (
	stopCommand = regexp.MustCompile(`停|别|不要|[先暂]不|甭|切勿|不(?:想|能|可以|许|准|让|同意)|取消|撤[回销掉了]|作废|算了|打住|住手|中止|终止|放弃|收回|反悔` +
		// 不发了, 不用通知他们了, but not 不用回我
		`|不(?:用|必|再)?(?:再|[把给跟向往对].*)?(?:发|send|执行|提交|继续|推|送|传|寄|转|通知|回复|删|改|动|弄|处理|操作|确认)` +
		`|\b(?:stop+|cancel|abort|don't|dont|do not|halt|pause|scrap|revoke|withdraw|undo|never ?mind|nvm|forget it|kill it|scratch that|hold (?:off|it|this|that|the)|call (?:it|this|that) off` +
		`|(?:not|never|no need to|no longer) (?:send|post|forward|publish|share|submit|deliver|run|execute|delete|proceed|go ahead))\b`)

	// The two exceptions: the command is itself a question, or the owner says
	// to send after all.
	stopAsked = regexp.MustCompile(`[?吗]$`)
	politeTag = regexp.MustCompile(`(?:(?:好|行|可以)(?:吗|不(?:好|行|可以)?)|\bok(?:ay)?)\s*\??\s*$`) // 先别发好吗 is no question
	goAhead   = regexp.MustCompile(`^(?:\s|算了|不对|没事了?|还是|那|就|直接|照常|可以|好的?|行|你|继续|先)*(?:发送?|执行)(?:给[他她它]们?|出去)?[吧啊呀啦哦]*[^\p{L}\p{N}]*$` +
		`|^(?:\s|ok|okay|actually|never ?mind|just|please|yes|then|fine)*(?:send(?: it)?|go ahead)(?: now| anyway| then| please)*[^\p{L}\p{N}]*$`)

	// Marks to split at, and the everyday words that only contain a stop.
	stopText = strings.NewReplacer("？", "?\n", "?", "?\n", "❓", "?\n", "❔", "?\n", "⁉", "?\n",
		"停车", " ", "停电", " ", "停机", " ", "停留", " ",
		"特别", " ", "分别", " ", "区别", " ", "差别", " ", "个别", " ", "级别", " ", "类别", " ", "性别", " ", "识别", " ", "告别", " ",
		"别急着", "别", "别急", " ", "别担心", " ", "别客气", " ", "别忘", " ",
		"不要急着", "不要", "不要紧", " ", "不要急", " ", "不要担心", " ", "不要忘", " ",
		"don't worry", " ", "don't forget", " ", "don't mind", " ")
	stopClauses = regexp.MustCompile(`[，,。.、！!；;…～~\n]+`)
)

// ownerStops reads what the owner said, without the trigger word. The last
// clause that is either a stop or a go-ahead decides.
func ownerStops(text string) bool {
	text = strings.ReplaceAll(strings.ToLower(text), "’", "'")
	stops := false
	for _, clause := range stopClauses.Split(stopText.Replace(text), -1) {
		clause = strings.TrimSpace(politeTag.ReplaceAllString(clause, ""))
		switch {
		case stopAsked.MatchString(clause):
		case goAhead.MatchString(clause):
			stops = false
		case stopCommand.MatchString(clause):
			stops = true
		}
	}
	return stops
}
