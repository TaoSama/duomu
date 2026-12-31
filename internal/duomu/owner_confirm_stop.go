package duomu

import (
	"regexp"
	"strings"
)

// What calls off a call the owner already approved: a command not to send,
// anywhere in the message and whatever is around it. Sending cannot be taken
// back while stopping costs one more yes, so do not add exceptions for words
// that only look like a command.
const stopVerbs = `(?:发|send|执行|提交|继续|推|送|传|寄|转|通知|回复|删|改|动|弄|处理|操作|确认)`

var (
	stopCommand = regexp.MustCompile(
		// 先不要把它发出去, 别现在发, 不发了
		`(?:别|甭|切勿|不要|不想|不能|不可以|不许|不准|不让|先不).*` + stopVerbs +
			`|不(?:用|必|再)?(?:再|[把给跟向往对].*)?` + stopVerbs +
			`|停(?:一?下|一停|手|止|掉)|(?:暂|叫|先|快|马上|立[刻即]|赶紧)停|打住|住手|中止|终止|取消|撤[回销掉了]|收回|作废|放弃|算了|反悔|不同意` +
			`|(?:n't|\bdont|\bcannot|\bnot|\bnever|\bno (?:need|longer)) (?:.* )?(?:sen[dt]|sending|post|forward|publish|share|submit|deliver|reply|email|run|execute|delete|proceed|go (?:ahead|out)|do (?:it|this|that|anything))\b` +
			`|\b(?:stop|cancel|abort|halt|pause|scrap|revoke|withdraw|undo|never ?mind|nvm|forget it|kill it|scratch that|hold (?:off|it|this|that|the)|call (?:it|this|that) off)\b`)
	// Too short to look for inside other words: 停车场, 不要紧.
	stopAlone = regexp.MustCompile(`(?:^|[^\p{L}\p{N}])先?(?:停+|别+|不要)[了吧啊呀啦]*(?:[^\p{L}\p{N}]|$)` +
		`|\b(?:don't|do not)(?: please| yet| now)*[^\p{L}\p{N}]*$`)

	// The two exceptions: the command is itself a question, or the owner says
	// to send after all.
	stopAsked = regexp.MustCompile(`[?吗]$`)
	politeTag = regexp.MustCompile(`(?:(?:好|行|可以)(?:吗|不(?:好|行|可以)?)|\bok(?:ay)?)\s*\??\s*$`) // 先别发好吗 is no question
	goAhead   = regexp.MustCompile(`^(?:\s|算了|不对|没事了?|还是|那|就|直接|照常|可以|好的?|行|你|继续|先)*(?:发送?|执行)(?:给[他她它]们?|出去)?[吧啊呀啦哦]*[^\p{L}\p{N}]*$` +
		`|^(?:\s|ok|okay|actually|never ?mind|just|please|yes|then|fine)*(?:send(?: it)?|go ahead)(?: now| anyway| then| please)*[^\p{L}\p{N}]*$`)

	stopMarks   = strings.NewReplacer("’", "'", "？", "?\n", "?", "?\n", "❓", "?\n", "❔", "?\n", "⁉", "?\n")
	stopClauses = regexp.MustCompile(`[，,。.、！!；;…～~\n]+`)
)

// ownerStops reads what the owner said, without the trigger word. The last
// clause that is either a stop or a go-ahead decides.
func ownerStops(text string) bool {
	stops := false
	for _, clause := range stopClauses.Split(stopMarks.Replace(strings.ToLower(text)), -1) {
		clause = strings.TrimSpace(politeTag.ReplaceAllString(clause, ""))
		switch {
		case stopAsked.MatchString(clause):
		case goAhead.MatchString(clause):
			stops = false
		case stopCommand.MatchString(clause), stopAlone.MatchString(clause):
			stops = true
		}
	}
	return stops
}
