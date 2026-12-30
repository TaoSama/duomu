package duomu

import (
	"cmp"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Whether the task that asked for a call has more to it once the call ran. Only
// a request that is one plain "send it to them", answered without a word on what
// comes next, ends there. Anything else goes on to the assistant: that costs a
// turn, but no step is lost.

const confirmTargetRunes = 30 // a longer rest says more than where to

var (
	confirmVerbs = map[string]*regexp.Regexp{
		"recall_message":         regexp.MustCompile(`(?i)撤回?|recall`),
		"set_doc_comment_status": regexp.MustCompile(`(?i)解决|关|重开|resolve|reopen`),
	}
	confirmSendVerb = regexp.MustCompile(`(?i)发送|转发|发|转|回复|告诉|通知|\b(?:send|forward|reply|tell)\b`)
	// More than one clause.
	confirmClauses = regexp.MustCompile(`[\n，,。；;、！!？?：:]|\p{Han}\s+\p{Han}|\.\s`)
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
// sp.mu and have no write transaction open.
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
	return confirmRequestGoesOn(c.Action, text)
}

// confirmRequestGoesOn judges the request without the words to send.
func confirmRequestGoesOn(action, text string) bool {
	text = strings.Trim(text, " \t\r\n，。,.!！：:“”\"「」")
	verb := cmp.Or(confirmVerbs[action], confirmSendVerb)
	at := verb.FindStringIndex(text)
	if at == nil || confirmClauses.MatchString(text) || confirmMoreWork.MatchString(text) {
		return true
	}
	rest := strings.TrimSpace(text[at[1]:])
	if utf8.RuneCountInString(rest) > confirmTargetRunes {
		return true
	}
	return rest == "" && confirmVerbs[action] == nil // to whom was said elsewhere
}
