package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"

	"github.com/TaoSama/duomu/internal/extproto"
)

// The hub runs what the owner approved itself, without a model turn. The
// approving message waits as a held trigger until every call has an outcome.
// Then it either ends there, or goes on to the assistant for the rest of the task.

// directConfirmActions maps the calls the hub runs itself to what it calls
// them. Each is complete as kept, and repeating it by its ID, or repeating it at
// all, changes nothing more; a forward relies on being taken only once. Calls that
// cost money, disturb or add people, change every conversation, or have effects
// only the target defines stay with the assistant. So does edit_message, until
// replacing an old footer can no longer take the last sentence with it.
var directConfirmActions = map[string]string{
	"send_message":           "发消息",
	"send_images":            "发图片",
	"send_files":             "发文件",
	"forward_message":        "转发消息",
	"forward_topic":          "转发话题",
	"recall_message":         "撤回消息",
	"reply_doc_comment":      "回复文档评论",
	"set_doc_comment_status": "更新文档评论状态",
}

// checkedSendActions maps the sends that read files to the connector's own
// version that sends only the content the owner approved. It checks the bytes it
// has read against the digests and sends those, never reading the path again.
var checkedSendActions = map[string]string{
	"send_images": "send_checked_images",
	"send_files":  "send_checked_files",
}

// errCannotCheck: the extension is too old to check files. Nothing was sent.
const errCannotCheck = "cannot_check"

func (c ownerConfirm) runsDirectly() bool {
	return c.Ext == larkxID && directConfirmActions[c.Action] != "" &&
		(checkedSendActions[c.Action] == "" || c.Digests != "")
}

func runsDirectly(approved []ownerConfirm) bool {
	return len(approved) > 0 && !slices.ContainsFunc(approved, func(c ownerConfirm) bool { return !c.runsDirectly() })
}

// resumeOwnerConfirms runs every approved batch still waiting, including those
// a restart interrupted.
func (h *extHost) resumeOwnerConfirms() {
	if h.sp == nil {
		return
	}
	h.sp.mu.Lock()
	var ids []string
	for _, t := range h.sp.st.Triggers {
		if t.OwnerDirect && t.Status == triggerStatusHeld {
			ids = append(ids, t.ID)
		}
	}
	h.sp.mu.Unlock()
	for _, id := range ids {
		go h.runOwnerConfirms(id, true)
	}
}

// ownerConfirmsReady: the connector that runs the calls and carries the outcome
// is up, and this hub is the one that may act.
func (h *extHost) ownerConfirmsReady() bool {
	r := h.run(larkxID)
	return r != nil && r.running() && r.signedIn() && (h.s == nil || h.s.ha == nil || h.s.ha.AcceptsBusinessWrites())
}

// runOwnerConfirms runs the calls the trigger approved. resumed: it was filed a
// while ago, so its message may have changed without the hub hearing of it.
func (h *extHost) runOwnerConfirms(id string, resumed bool) {
	if _, running := h.ownerConfirmRuns.LoadOrStore(id, true); running {
		return
	}
	defer h.ownerConfirmRuns.Delete(id)
	sp := h.sp
	for {
		if !h.ownerConfirmsReady() {
			return // resumed once the connector reports itself up
		}
		sp.mu.Lock()
		cur := sp.triggerInMemoryLocked(id)
		if cur == nil || !cur.OwnerDirect || cur.Status != triggerStatusHeld {
			sp.mu.Unlock()
			return
		}
		t := *cur
		sp.mu.Unlock()
		if resumed && len(t.OwnerApproved) > 0 {
			if err := h.askConfirmStands(context.Background(), &t); err != nil {
				log.Printf("ext: ask about the message that approved %s: %v", id, err)
				return // asked again when the connector next reports itself up
			}
			resumed = false
		}
		if len(t.OwnerApproved) == 0 {
			h.finishOwnerConfirms(&t)
			return
		}
		c := t.OwnerApproved[0]
		result, err := h.runOwnerConfirm(&t, c)
		if err != nil {
			log.Printf("ext %s: confirmed %s %s goes to the assistant: %v", c.Ext, c.Action, c.ID, err)
			h.wakeForOwnerConfirms(&t, strings.Join(t.OwnerResults, "\n"), true)
			return
		}
		if err := h.saveOwnerConfirms(id, func(t *Trigger) {
			t.OwnerApproved = slices.Clone(t.OwnerApproved[1:])
			t.OwnerResults = append(slices.Clone(t.OwnerResults), result)
			if h.confirmWasWithdrawn(t, c.ID) {
				t.OwnerGoesOn = false // so was the rest of the task
			}
		}); err != nil {
			// The call is taken, so trying again later only looks up its outcome.
			log.Printf("ext %s: save the outcome of confirmed %s %s: %v", c.Ext, c.Action, c.ID, err)
			return
		}
	}
}

// saveOwnerConfirms publishes a change to the trigger only once it is stored.
func (h *extHost) saveOwnerConfirms(id string, change func(*Trigger)) error {
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	cur := sp.triggerInMemoryLocked(id)
	if cur == nil {
		return fmt.Errorf("request %s is gone", id)
	}
	next := *cur
	change(&next)
	if err := sp.persistTriggerOnlyLocked(&next); err != nil {
		return err
	}
	*cur = next
	sp.changed()
	return nil
}

// runOwnerConfirm runs one approved call, unless it may have run already. An
// error means it did not run and stays approved for the assistant.
func (h *extHost) runOwnerConfirm(t *Trigger, c ownerConfirm) (string, error) {
	_, convID, _ := channelOf(t.Thread)
	topic := topicOf(t.Thread)
	conv, _ := h.store.conv(convID)
	ask := conv.askOf(topic)
	claim := &claimedOwnerConfirm{conv: convID, topic: topic, confirm: c}
	// The hub that took the message may have run the call without this one
	// having seen it.
	tookOver := h.leaseEpoch() != t.OwnerEpoch
	errTookOver := errors.New("主备刚切换过，切换前可能已经执行")
	if past, ok := findConfirmState(ask.ConfirmStates, c.ID); ok {
		switch past.State {
		case ownerConfirmStateSucceeded:
			return h.confirmResult(c, nil), nil
		case ownerConfirmStateCanceled:
			if tookOver && past.Reason == confirmWithdrawn {
				return h.confirmResult(c, h.confirmReceipt(claim, errTookOver)), nil
			}
			if past.Reason != "" { // it failed just before the hub stopped
				return h.confirmResult(c, extproto.Errorf(errRefused, "%s", past.Reason)), nil
			}
			return h.confirmResult(c, extproto.Errorf(errNeedsConfirm, "canceled")), nil
		}
		return h.confirmResult(c, h.confirmReceipt(claim, errors.New("执行到一半时中断了"))), nil
	}
	scope := &extCallerScope{Tier: callerTierOwner, OwnerRequest: t.ID, OwnerThread: t.Thread, OwnerTurn: true, Direct: true}
	// The footer names who wrote what goes out: the assistant that asked.
	if scope.Who, scope.IsWorker = ask.OwnerWorker, true; scope.Who == "" {
		scope.Who, scope.IsWorker = routerName, false
	}
	if tookOver {
		// Claim it, so nothing runs it later either.
		if _, _, err := h.takeOwnerConfirm(c.Ext, c.Action, c.ID, scope); extproto.IsCode(err, errNeedsConfirm) {
			return h.confirmResult(c, err), nil
		}
		return h.confirmResult(c, h.confirmReceipt(claim, errTookOver)), nil
	}
	var err error
	if c.runsDirectly() {
		_, err = h.doAction(context.Background(), c.Ext, c.Action, map[string]any{confirmArg: c.ID}, false, scope, nil)
	} else { // filed by another version of the hub, which ran more than this one
		err = extproto.Errorf(errRefused, "这个动作现在不能直接执行，还要做的话请重新提")
	}
	switch {
	case extproto.IsCode(err, errCannotCheck):
		return "", err
	case err == nil, extproto.IsCode(err, errNeedsConfirm):
	case !ownerConfirmErrIsDefiniteNotSent(err):
		err = h.confirmReceipt(claim, err)
	default:
		// It is still approved, but the owner is about to hear that it did not
		// run: nobody may run it after that.
		if _, dropped, takeErr := h.takeOwnerConfirm(c.Ext, c.Action, c.ID, scope); takeErr == nil {
			h.finishOwnerConfirm(dropped, ownerConfirmStateCanceled, err.Error())
		}
	}
	return h.confirmResult(c, err), nil
}

func (h *extHost) confirmWasWithdrawn(t *Trigger, confirm string) bool {
	_, id, _ := channelOf(t.Thread)
	conv, _ := h.store.conv(id)
	st, ok := findConfirmState(conv.askOf(topicOf(t.Thread)).ConfirmStates, confirm)
	return ok && st.Reason == confirmWithdrawn
}

// uncertainConfirm marks an outcome nobody can tell.
type uncertainConfirm struct{ error }

// confirmReceipt settles a call that may have gone out. Only the connector's
// receipt for its ID proves it did; without one it stays uncertain.
func (h *extHost) confirmReceipt(claim *claimedOwnerConfirm, cause error) error {
	c := claim.confirm
	switch c.Action {
	case "send_message", "send_images", "send_files":
		if res, err := h.queryLarkSendStatus(h.run(c.Ext), c.ID); err != nil {
			log.Printf("ext %s: receipt of confirmed send %s: %v", c.Ext, c.ID, err)
		} else if res.State == extproto.DeliverySent {
			item, err := json.Marshal(extproto.SendResult{MessageID: res.MessageID})
			if err != nil {
				log.Printf("ext %s: receipt of confirmed send %s: %v", c.Ext, c.ID, err)
			}
			h.recordLarkActionReceipt(c.Ext, c.Action, c.ID, c.Args, "", []json.RawMessage{item})
			h.finishOwnerConfirm(claim, ownerConfirmStateSucceeded, "")
			return nil
		}
	}
	h.finishOwnerConfirm(claim, ownerConfirmStateUncertain, cause.Error())
	return uncertainConfirm{cause}
}

func (h *extHost) confirmResult(c ownerConfirm, err error) string {
	what := cmp.Or(directConfirmActions[c.Action], c.Action)
	if to := cmp.Or(actionString(c.Args, "target"), actionString(c.Args, "chat")); to != "" {
		what += "（" + h.convLabel(convID(c.Ext, to)) + "）"
	}
	reason := ""
	if err != nil {
		reason = err.Error()
		if e := (*extproto.Error)(nil); errors.As(err, &e) {
			reason = e.Message
		}
	}
	switch {
	case err == nil:
		return what + "：已成功"
	case errors.As(err, new(uncertainConfirm)):
		return what + "：结果不明，可能已经执行，不会自动重试，请到飞书核对。原因：" + reason
	case extproto.IsCode(err, errNeedsConfirm):
		reason = "确认已撤回或过期"
	}
	return what + "：失败，没有执行。原因：" + reason
}

func ownerConfirmSummary(results []string) string {
	if len(results) == 1 {
		return "按你的确认处理完了。\n\n" + results[0]
	}
	var b strings.Builder
	b.WriteString("按你的确认处理完了：\n")
	for i, r := range results {
		fmt.Fprintf(&b, "\n%d. %s", i+1, r)
	}
	return b.String()
}

// finishOwnerConfirms tells the owner what happened, at the message that
// approved it, and wakes the assistant only if the task goes on.
func (h *extHost) finishOwnerConfirms(t *Trigger) {
	summary := ownerConfirmSummary(t.OwnerResults)
	if !t.OwnerGoesOn {
		err := h.answerOwnerConfirms(t, summary)
		if err == nil {
			if err := h.saveOwnerConfirms(t.ID, func(t *Trigger) {
				t.Status, t.OwnerDirect, t.PendingWorking, t.WaitForConvWorker = "delivered", false, false, false
			}); err != nil {
				log.Printf("ext: finish confirmed request %s: %v", t.ID, err)
			}
			return
		}
		// The owner has to hear it: let the assistant tell them.
		log.Printf("ext: tell the owner about %s: %v", t.ID, err)
	}
	h.wakeForOwnerConfirms(t, summary, t.OwnerGoesOn)
}

// wakeForOwnerConfirms hands the request to the assistant with what came of the
// calls so far, and with those still approved. tell also shows that to the owner,
// since the assistant's answer is still to come.
func (h *extHost) wakeForOwnerConfirms(t *Trigger, summary string, tell bool) {
	if err := h.saveOwnerConfirms(t.ID, func(t *Trigger) {
		t.Status, t.OwnerDirect, t.PromptNote = "queued", false, summary
	}); err != nil {
		log.Printf("ext: continue confirmed request %s: %v", t.ID, err)
		return
	}
	if tell && summary != "" {
		if _, err := h.sendOut(t.Thread, summary, extproto.KindProgress, runInfo{}, t.ID); err != nil {
			log.Printf("ext: tell the owner about %s: %v", t.ID, err)
		}
	}
	h.sp.wakeRouterLoop()
	h.flushPendingWorking()
}

// answerOwnerConfirms answers the request once, even when finishing it is retried.
func (h *extHost) answerOwnerConfirms(t *Trigger, summary string) error {
	_, convID, _ := channelOf(t.Thread)
	told, err := hasActiveTriggerAnswerExec(h.sp.db, convID, t.ID)
	if err != nil || told {
		return err
	}
	_, err = h.sendOut(t.Thread, summary, extproto.KindAnswer, runInfo{Agent: "Duomu", Model: "直接执行"}, t.ID)
	return err
}

var (
	confirmVerbs = map[string]*regexp.Regexp{
		"recall_message":         regexp.MustCompile(`(?i)撤|recall`),
		"set_doc_comment_status": regexp.MustCompile(`(?i)解决|关|重开|resolve|reopen`),
	}
	confirmSendVerb = regexp.MustCompile(`(?i)发|转|回复|告诉|通知|\b(?:send|forward|reply|tell)\b`)
	// What the task still wants once the first call has run.
	confirmGoesOn = regexp.MustCompile(`(?i)\n|然后|接着|随后|之后|以后|最后|再|[发做弄说]完|完成|继续|下一步|后续|步骤|顺便|同时|另外|还有|还要|并|` +
		`等.{0,12}(?:回|完|好|后|了)|如果|要是|告诉我|通知我|提醒|跟我|给我|回我|跟进|盯|` +
		`(?:^|[，,。；;、！!？?])\s*(?:把|帮|查|看|整理|总结|汇总|写|建|创建|更新|改|删|跑|记|约|拉|部署|提)|` +
		`\b(?:then|after|next|also|once|when|and|if)\b`)
	// The answer that asked for the approval is prose about the calls, so only plain words for a next step count.
	confirmAnswerGoesOn = regexp.MustCompile(`(?i)然后|接着|随后|[发做]完|(?:发送|发出|完成|执行)[后之]|发好|下一步|后续|继续|剩下|剩余|接下来|再(?:去|把|做|发|给|整|继)|\b(?:then|next|remaining|continue)\b`)
)

// confirmsGoOnLocked marks the calls whose task has more to it. Only a request
// that names its own send, and nothing past it, ends there; anything unclear
// goes on, which costs a turn but loses no step. Callers hold sp.mu and have no
// write transaction open.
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
	if answer, _, _ := strings.Cut(shown.Text, ownerConfirmHeading); confirmAnswerGoesOn.MatchString(answer) {
		return true
	}
	text := asked.LarkText
	for _, other := range all { // the words to send are not instructions
		if body := strings.TrimSpace(actionString(other.Args, "text")); other.Request == c.Request && body != "" {
			text = strings.Replace(text, body, "", 1)
		}
	}
	at := cmp.Or(confirmVerbs[c.Action], confirmSendVerb).FindStringIndex(text)
	if at == nil {
		return true
	}
	rest := strings.Trim(text[at[1]:], " \t，。,.!！：:“”\"「」")
	return rest == "" && confirmVerbs[c.Action] == nil || confirmGoesOn.MatchString(rest)
}

func (h *extHost) leaseEpoch() uint64 {
	if h.s == nil || h.s.ha == nil {
		return 0
	}
	return h.s.ha.leaseEpoch()
}

// confirmDigests fingerprints the files a call sends, on the computer that
// holds them, so what the owner approved is what goes out.
func (h *extHost) confirmDigests(ctx context.Context, r *extRun, action string, args map[string]any) (string, error) {
	if checkedSendActions[action] == "" {
		return "", nil
	}
	var out extproto.ActionResult
	err := r.call(ctx, extproto.MActionsDo, extproto.ActionsDo{Contribution: r.man.Contributes.Connector.ID,
		Name: "file_digests", Args: map[string]any{"paths": args["paths"]}}, &out)
	return out.Text, err
}
