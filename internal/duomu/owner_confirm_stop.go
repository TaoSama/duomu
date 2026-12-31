package duomu

import (
	"regexp"
	"strings"
	"unicode"
)

// What calls off a call the owner already approved: a clause of the message is
// a command not to send, and nothing before it makes that a condition or
// somebody else's words. Whatever explains it or names whom it is about may
// follow. Sending cannot be taken back while stopping costs one more yes, so an
// unknown word after a clear command does not save the call.

// stopCommand is one way to say it. not and only look at what follows the
// command in its clause: not lists what makes the words mean something else,
// only what has to follow when the verb is as often said of other things.
type stopCommand struct{ says, not, only *regexp.Regexp }

const (
	stopOpening = `^(?:(?:如果|要是)?还?没有?(?:发送?|执行)(?:出去)?(?:的话|就)?|算了|等等|等一?下|等会儿?|慢着|放一放|缓一缓|不对|不行|不是|错了|要不然?|我说|我想|我要|我|你|您|咱们?|先|快|请|都|全部?|那就?|就|还是|赶紧|赶快|马上|立刻|立即|麻烦|千万|暂时|现在|目前|给我|帮我|务必|最好` +
		`|(?:刚才|刚刚|上面)的?|[这那][条个单]?|上一条|两条|消息|确认)*`
	stopOpeningEN = `^(?:(?:please|pls|no|nope|oh|ok|okay|wait|hold on|hey|whoa|actually|just|sorry|yes|so|well|i said|you should|quick) )*`
)

var (
	stopCommands = []stopCommand{
		{ // 别发给他, 先不要把它发出去, 不发了
			says: regexp.MustCompile(stopOpening + `(?:(?:别|不要|不想|不用|不必|不能|不可以|不许|不准|甭|切勿|禁止|停止)(?:再|继续|直接|着急|急着|这么|就)*` +
				`(?:[把给跟向往对将][^我]\S*?)?(?:发送?|执行|转发?|推送?|提交|群发|传|寄|回复?(?:[^我复]|$)|通知|同步|公布|运行|操作|处理|确认|批准|动|send)|不再?(?:发送?|执行|转发|推送|提交))`),
			not: regexp.MustCompile(`^(?:了?(?:之后|以后|的话|的?时候|会[怎不有影被出]|是(?:什么|啥|不是)|也行|也可以)|了解|的|给我|到我|我(?:微信|邮箱|这)` +
				`|错(?:了|人了?|群了?|地方了?)?$|漏[了掉]*$|[晚多丢重]了?$|重复|成[^本功]|太[快多早晚频慢]|[愁烧热火呆疯慌抖誓挥展]|脾气|牢骚|神经|言$|票|生(?:$|[^日])|现(?:$|[^在]))`),
		},
		{says: regexp.MustCompile(stopOpening + `(?:别+|不要)`), only: regexp.MustCompile(`^(?:$|了$|我|让|等|有|内容|[弄搞做]了?$)`), not: regexp.MustCompile(`^(?:等[他她你]|让他等|我也)`)},
		{
			says: regexp.MustCompile(stopOpening + `(?:打住|住手|叫停)`),
			not:  regexp.MustCompile(`^(?:的|之后|以后)`),
		},
		{ // 停一下我看看, but not 停车
			says: regexp.MustCompile(stopOpening + `停+`),
			not:  regexp.MustCompile(`^(?:[车电机服工留顿产业牌水课战火药职摆靠泊播售在过止的更]|多久|几|到|不[下了]|了(?:之后|以后|的话|没|[\d一两三几]))`),
		},
		{ // 取消给客户那条, but not 取消明天的会
			says: regexp.MustCompile(stopOpening + `(?:暂停|停止|中止|终止|取消|撤回|撤销|撤掉|撤了|作废|收回|放弃|不同意)`),
			only: regexp.MustCompile(`^(?:[了掉]*(?:$|[我你您他她它这那刚先等让快马立都全给写搞弄别谢因还再有对暂转推本此不]|一?下|上[面一]|前面|所有|整个|内容|现在|操作|[^\p{Han}])|.*(?:发|条|消息|信息|动作|执行|通知|确认))`),
			not:  regexp.MustCompile(`^(?:我的|不[了掉成]|[^发消条]*(?:会议?|日程|订单|订阅|关注|预约|提醒|闹钟|定时|机票|酒店|静音|置顶|收藏|报名)$|[^是]*是(?:什么|啥|不是))`),
		},
		{ // please don't send the message to them
			says: regexp.MustCompile(stopOpeningEN + `(?:(?:don't|dont|do not|never|no need to|let's not|i (?:don't|do not|no longer) want (?:you )?to)(?: (?:you |even |yet |just |ever |dare |go and |\w+ly )*(?:send|run|execute|post|forward|submit|deliver|proceed|publish|share|go ahead|do (?:it|this|that|anything)))` +
				`|(?:don't|dont|do not)(?: (?:yet|now|please))*$|hold (?:off|it|that|the (?:send|message|post))|call (?:it|this|that) off|abort|halt)\b`),
			not: regexp.MustCompile(`^ (?:me|late|out|over|into)\b`),
		},
		{
			says: regexp.MustCompile(stopOpeningEN + `(?:stop|cancel|scrap|pause|withdraw|revoke|kill)\b`),
			only: regexp.MustCompile(`^(?:$| (?:it|this|that|them|all|everything|now|right|immediately|at once|asap|please|pls|thanks|thank|for (?:now|a)|a (?:sec|moment|minute)|before|until|i|i'm|i'll|we|let|wait|there|there's|don't|do not|and|what you|sending|posting|forwarding|running|executing|my (?:approval|confirmation|last|message)` +
				`|(?:the |that |this |my )?(?:\w+ )?(?:send|message|messages|post|job|action|run|request|approval|delivery|reply|announcement))\b)`),
			not: regexp.MustCompile(`^ sending me\b|\b(?:meeting|appointment|booking|order|subscription|reservation|flight|alarm)\b`),
		},
	}
	// These give up on it, unless the owner then settles for it as it is.
	giveUp     = regexp.MustCompile(`^(?:(?:还是|那|就|唉|都)*(?:算了)+|(?:oh |ok |actually )*(?:never ?mind|forget it))`)
	settlesFor = regexp.MustCompile(`^ ?(?:(?:就|那就?|还是)*(?:发|继续|执行|这样|不[改管等]|不纠结|随便|随他|无所谓|没事|没关系|都行|就它|用这|按这|可以|行|好|挺|也|等你)|一下|下(?:$|[^次回])|[\d一两三几]|半天|很久` +
		`|(?:just |please )*(?:send|go|do it|proceed|continue)\b|(?:it's |that's |all )*(?:fine|good|ok|okay)\b)`)

	// goesOn takes the stop back, as a clause of its own or at the end of one.
	goesOn = regexp.MustCompile(`^(?:算了|不对|还是|直接|照常|照样|就这样|没事了?|可以了?|那就?|就|你|好的?|行|先|继续)*(?:发送?|执行|继续)(?:给[他她它们]+|出去|了)*$` +
		`|^(?:(?:ok|okay|actually|no|never ?mind|just|please|yes|yeah|then|fine|it's fine|all good) )*(?:send(?: it)?|go ahead|continue|proceed|resume|do it)(?: (?:now|anyway|then|please|it))*$`)
	endsGoingOn    = regexp.MustCompile(`(?:算了|还是|照常|没事了?|可以了?|继续)(?:就|直接|那|你)*(?:发送?|执行|继续)(?:出去|了)*$|(?:go ahead|send it anyway|just send it)$`)
	endsNotGoingOn = regexp.MustCompile(`(?:别|不要|不用|不能|不许|不准|不|don't|do not|not)[ 再]*(?:还是|照常|继续|go ahead|just)\S*(?: \S+)*$`)

	// A question or a condition is no command, but a polite tag changes nothing,
	// and neither does "if it has not gone out yet".
	politeTag     = regexp.MustCompile(`(?:(?:好|可以|行|成)[吗不][好行]?|(?: (?:ok|okay|please)))[?？❓❔⁉]*$`)
	asksStop      = regexp.MustCompile(`(?:[?？❓❔⁉]|吗|了没有?)$|(?:是?(?:什么|啥)意思|怎么翻译)$|^\p{Han}{0,3}要不要`)
	stopCondition = regexp.MustCompile(`如果|要是|假如|万一|的话|除非|\b(?:if|unless|when)\b`)
	stopIfInTime  = regexp.MustCompile(`没|来得及|还能|还可以|\b(?:not|hasn't|haven't|still|possible|can)\b`)

	// These neither stop nor go ahead.
	fillerClause = regexp.MustCompile(`^(?:(?:不|不是|不对|不行|(?:发|写|搞|弄)?错了|好的?|先?等等|先?等一?下|先?等会儿?|慢着|(?:如果|要是)?还?没有?(?:发送?|执行)(?:出去)?的?话?|抱歉|对不起|不好意思|谢谢)+` +
		`|(?:no|nope|oh|ok|okay|wait|hold on|hey|sorry|actually|please|thanks|thank you))$`)
	// What follows these is not the owner's own command.
	saysWho      = regexp.MustCompile(`(?:说|讲|问|写|要求|回复|通知|叫|让)[他她我你]?(?:的是)?$|\b(?:says?|said|told|asked|wrote|replied)(?: \w+)?$`)
	asksMark     = regexp.MustCompile(`[?？❓❔⁉]+`)
	stopSoftener = regexp.MustCompile(`[吧啊呀哈啦哦嘛呢哎唉诶欸喂]+`)
	hanSpace     = regexp.MustCompile(`(\p{Han})\s+`)
)

// ownerStops reads what the owner said, without the trigger word.
func ownerStops(text string) bool {
	text = strings.ToLower(strings.ReplaceAll(text, "’", "'"))
	text = asksMark.ReplaceAllString(text, "$0\n")
	gaveUp, stops := false, false
	for _, clause := range strings.FieldsFunc(text, splitsClause) {
		clause = strings.Join(strings.Fields(stopSoftener.ReplaceAllString(clause, "")), " ")
		clause = hanSpace.ReplaceAllString(clause, "$1")
		switch {
		case clause == "", fillerClause.MatchString(clause):
		case goesOn.MatchString(clause):
			gaveUp, stops = false, false
		case commandsStop(clause):
			stops = true
		case gaveUp && settlesFor.MatchString(clause):
			return false
		case stops: // it says why
		case giveUp.MatchString(clause) && !asksStop.MatchString(clause) && !settlesFor.MatchString(clause[len(giveUp.FindString(clause)):]):
			gaveUp, stops = true, true
		case stopCondition.MatchString(clause), saysWho.MatchString(clause):
			return false
		}
	}
	return stops
}

func commandsStop(clause string) bool {
	clause = politeTag.ReplaceAllString(clause, "")
	if asksStop.MatchString(clause) || stopCondition.MatchString(clause) && !stopIfInTime.MatchString(clause) ||
		endsGoingOn.MatchString(clause) && !endsNotGoingOn.MatchString(clause) {
		return false
	}
	for _, c := range stopCommands {
		if at := c.says.FindStringIndex(clause); at != nil {
			rest := clause[at[1]:]
			if (c.not == nil || !c.not.MatchString(rest)) && (c.only == nil || c.only.MatchString(rest)) {
				return true
			}
		}
	}
	return false
}

// splitsClause keeps question marks and quotes: a stop asked about or quoted is
// none. The last two are what emoji are joined with.
func splitsClause(r rune) bool {
	if strings.ContainsRune(`'"“”‘「」『』?？❓❔⁉@/`, r) {
		return false
	}
	return r == '\n' || unicode.IsPunct(r) || unicode.IsSymbol(r) || r == '\uFE0F' || r == '\u200D'
}
