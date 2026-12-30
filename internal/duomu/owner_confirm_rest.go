package duomu

import (
	"cmp"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Whether the task that asked for a call has more to it once the call ran. Only
// a request that is one plain "send it to them", answered without a word on what
// comes next, ends there: every word of it has to be read as the verb, what goes
// and where it goes. Anything else goes on to the assistant: that costs a turn,
// but no step is lost.

var (
	confirmVerbs = map[string]*regexp.Regexp{
		"recall_message":         regexp.MustCompile(`(?i)撤回?|recall`),
		"set_doc_comment_status": regexp.MustCompile(`(?i)解决|关|重开|resolve|reopen`),
	}
	confirmSendVerb = regexp.MustCompile(`(?i)发送|转发|发|转|回复|告诉|通知|\b(?:send|forward|reply|tell)\b`)
	// More than one clause.
	confirmClauses = regexp.MustCompile(`[\n，,。；;、！!？?：:]|\p{Han}\s+\p{Han}|\.\s`)
	// What may come before the verb: a polite word, and what it is that goes.
	confirmLead = regexp.MustCompile(`^(?:请|帮我|麻烦|你|就|那就|直接|现在)*(?:把(?:这|那|它|这条|那条|这个|那个|这段|这些|上面的?|内容|消息|文件|图片|附件)+)?$`)
	// And after it: what goes, then where to, then a softener.
	confirmWhatGoes = `(?:[一二两三四五六七八九十0-9]+(?:条|张|个|份)|这条|这些|它|过去|出去)?`
	confirmTo       = `(?:给|到|去|至|往|向|进)?`
	confirmSoftener = `(?:里|那边|吧|一下|下|哈|啊|呀)*$`
	// A destination by its kind, when the owner does not use its own name: one
	// destination, so its name names no other place, action or second target.
	confirmPlace = `[^\s群组会频团和与跟及也还并发转回告通送撤关解]{0,8}(?:群聊|群|组|会话|频道|团队)`
	// For recalls and comment states, the thing itself at most.
	confirmThatOne = regexp.MustCompile(`^(?:掉|了)?(?:那条|这条|它|上一条|刚才那条|消息|评论|一下|吧)*$`)
	confirmEnglish = regexp.MustCompile(`(?i)^(?:it|this|them)?\s*(?:to|in|into)\s+(?:the\s+)?[\w-]+(?:\s+(?:group|chat|channel|team))?$`)
	// Words for another step, a condition, a time, or steps told elsewhere.
	confirmMoreWork = regexp.MustCompile(`(?i)然后|接着|随后|之后|以后|最后|再|完|继续|下一步|后续|步骤|顺便|同时|另外|还有|还要|并|剩|` +
		`等|如果|要是|的话|告诉我|通知我|给我|回我|跟我|提醒|跟进|盯|催|查|看|整理|总结|汇总|写|建|更新|改|删|跑|约|拉|部署|提|记|按|照|` +
		`明[天早晚]|后天|今[天早晚]|下周|下午|上午|晚上|周[一二三四五六日天]|到时|稍后|晚点|定时|每|[0-9一二三四五六七八九十]\s*[点时分号]|` +
		`\b(?:then|after|next|also|once|when|and|if|tomorrow|later|remind|follow|every|at|on|by)\b`)
	// The answer that asked for the approval is prose about the calls, so only words for a next step count.
	confirmAnswerMoreWork = regexp.MustCompile(`(?i)然后|接着|随后|[发做]完|(?:发送|发出|完成|执行)[后之]|发好|下一步|后续|继续|剩下|剩余|接下来|再|` +
		`提醒|跟进|盯|催|明[天早晚]|后天|下周|到时|届时|稍后|晚点|定时|我会|还[要有会需]|\b(?:then|next|remaining|continue|later|remind|follow|will)\b`)
)

// confirmsGoOnLocked marks the calls whose task has more to it. Callers hold
// sp.mu and the store's lock, and have no write transaction open.
func (h *extHost) confirmsGoOnLocked(confirms []ownerConfirm) map[string]bool {
	goesOn := map[string]bool{}
	for _, c := range confirms {
		goesOn[c.ID] = h.confirmGoesOnLocked(c, confirms)
	}
	return goesOn
}

func (h *extHost) confirmGoesOnLocked(c ownerConfirm, all []ownerConfirm) bool {
	asked, err := h.sp.deliveryTriggerLocked(c.Request)
	shown := h.store.out(c.Answer)
	if err != nil || asked == nil || shown == nil {
		return true
	}
	if answer, _, _ := strings.Cut(shown.Text, ownerConfirmHeading); confirmAnswerMoreWork.MatchString(answer) {
		return true
	}
	text := asked.LarkText
	for _, other := range all { // the words to send are not instructions
		if body := strings.TrimSpace(actionString(other.Args, "text")); other.Request == c.Request && body != "" {
			text = strings.Replace(text, body, "", 1)
		}
	}
	return confirmRequestGoesOn(c.Action, text, h.confirmPlaceNamesLocked(c))
}

// confirmPlaceNamesLocked is what the owner may call where c goes. Callers hold
// the store's lock.
func (h *extHost) confirmPlaceNamesLocked(c ownerConfirm) []string {
	var names []string
	for _, key := range []string{"chat", "target"} {
		id := strings.TrimSpace(actionString(c.Args, key))
		if id == "" {
			continue
		}
		names = append(names, id)
		if conv := h.store.conversationLocked(convID(c.Ext, id)); conv != nil && conv.Name != "" {
			names = append(names, conv.Name)
		}
	}
	return names
}

// confirmRequestGoesOn judges the request without the words to send. places
// name where the call goes.
func confirmRequestGoesOn(action, text string, places []string) bool {
	text = strings.Trim(text, " \t\r\n，。,.!！：:“”\"「」")
	verb, own := confirmVerbs[action]
	if !own {
		verb = confirmSendVerb
	}
	at := verb.FindStringIndex(text)
	if at == nil || confirmClauses.MatchString(text) || confirmMoreWork.MatchString(text) ||
		!confirmLead.MatchString(strings.TrimSpace(text[:at[0]])) {
		return true
	}
	rest := strings.TrimSpace(text[at[1]:])
	if own {
		return !confirmThatOne.MatchString(rest)
	}
	if rest == "" {
		return true // to whom was said elsewhere
	}
	return !confirmGoesTo(places).MatchString(rest) && !confirmEnglish.MatchString(rest)
}

func confirmGoesTo(places []string) *regexp.Regexp {
	alt := []string{confirmPlace}
	for _, p := range places {
		alt = append(alt, regexp.QuoteMeta(p))
	}
	return regexp.MustCompile(`^` + confirmWhatGoes + `\s*` + confirmTo + `\s*(?:` + strings.Join(alt, "|") + `)\s*` + confirmSoftener)
}

// The assistant goes on with what is left. What the hub ran is over, and the
// owner hears of it from the hub: from its own send, or with the assistant's
// answer when that send did not get there.

const (
	ownerNothingLeft     = "没有别的要做"
	ownerConfirmToldNote = "Duomu will send the results above to the owner. Do not repeat them or redo any action already done. Do what is left of the original request. If nothing is left, reply only 「" + ownerNothingLeft + "」."
)

// ranForRequest reports whether the hub already ran this very call, or may
// have, for the request the caller is on.
func (h *extHost) ranForRequest(ext, action string, args map[string]any, request string) bool {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	t := h.sp.callerTriggerLocked(request)
	return t != nil && slices.ContainsFunc(t.OwnerDone, func(c ownerConfirm) bool {
		return c.Ext == ext && c.Action == action && reflect.DeepEqual(c.Args, args)
	})
}

// toldAlready finds the send that already told the owner all text says. It
// becomes the answer to the request, so nothing goes out twice. When that send
// never got there, the answer carries the results itself: it is the text to send.
// reuse: the answer is text alone, so that send may stand for it.
func (h *extHost) toldAlready(t *Trigger, text string, reuse bool) (*OutboxItem, string, error) {
	if t == nil || !t.OwnerTell {
		return nil, text, nil
	}
	var told *OutboxItem
	if t.OwnerTold != "" {
		told = h.store.out(t.OwnerTold)
	}
	if told == nil { // never queued: the answer carries them
		summary := ownerConfirmSummary(t.OwnerResults)
		if rest := linesNotIn(text, summary); rest != "" {
			summary += "\n\n" + rest
		}
		return nil, summary, nil
	}
	rest := linesNotIn(text, told.Text)
	if reuse && rest == "" {
		told.Kind = extproto.KindAnswer
		return told, text, h.store.putOut(told)
	}
	if told.State == extproto.DeliveryFailed || told.State == extproto.DeliveryExpired {
		return nil, cmp.Or(rest, text), nil // retellOwnerConfirms sends them again
	}
	return nil, text, nil
}

// linesNotIn is what text says beyond told, and beyond saying there is nothing left.
func linesNotIn(text, told string) string {
	lines := map[string]bool{ownerNothingLeft: true}
	for _, l := range strings.Split(told, "\n") {
		lines[oneLine(l)] = true
	}
	var rest []string
	for _, l := range strings.Split(text, "\n") {
		if one := oneLine(l); one != "" && !lines[one] && !lines[strings.Trim(one, "「」。.")] {
			rest = append(rest, l)
		}
	}
	return strings.Join(rest, "\n")
}
