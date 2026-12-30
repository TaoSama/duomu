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
// a request that is the verb and where to, the conversation by its exact name
// or id, ends there. Any other word, and any request in other words, goes on to
// the assistant: that costs a turn, but no step is lost.

const (
	confirmSendWords = `发送|转发|发|转|回复|告诉|通知`
	confirmTo        = `(?:给|到|去)?`
	confirmSoftener  = `(?:吧|一下|下|啊|呀|哈)*`
	confirmTrim      = " \t\r\n，。,.!！：:“”\"「」"
)

var (
	// Calls that name what they act on, not where to.
	confirmOwnWords = map[string]string{
		"recall_message":         `撤回|撤`,
		"set_doc_comment_status": `解决|关闭|关|重开`,
	}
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
	quoted := make([]string, len(places))
	for i, p := range places {
		quoted[i] = regexp.QuoteMeta(p)
	}
	where := `(?:` + strings.Join(quoted, "|") + `)`
	verb, own := confirmOwnWords[action]
	if !own && len(places) == 0 {
		return true
	}
	if own {
		where += "?" // the message it acts on was named when it was asked for
	} else {
		verb = confirmSendWords
	}
	plain := regexp.MustCompile(`^(?:` + verb + `)` + confirmTo + `\s*` + where + `\s*` + confirmSoftener + `$`)
	return !plain.MatchString(strings.Trim(text, confirmTrim))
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
