package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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

// runConfirmedAction is the connector's own way to run them, not in its
// manifest. It first checks that it is connected as the account that asked, and
// that the files are those the owner approved.
const runConfirmedAction = "run_confirmed"

const (
	errCannotCheck    = "cannot_check"    // the extension is too old to check; it did nothing
	errNotConnected   = "not_connected"   // from the extension, before it did anything
	errAccountChanged = "account_changed" // the same
)

func sendsFiles(action string) bool { return action == "send_images" || action == "send_files" }

func (c ownerConfirm) runsDirectly() bool {
	return c.Ext == larkxID && directConfirmActions[c.Action] != "" && c.Account != "" &&
		(!sendsFiles(c.Action) || c.Digests != "")
}

// checkedCall has the connector run c only as it was approved.
func (c ownerConfirm) checkedCall(call extproto.ActionsDo) extproto.ActionsDo {
	call.Args = map[string]any{"action": call.Name, "args": call.Args, "account": c.Account, "digests": c.Digests}
	call.Name = runConfirmedAction
	return call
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
	var threads []string
	for _, t := range h.sp.st.Triggers {
		if t.OwnerDirect && t.Status == triggerStatusHeld && !slices.Contains(threads, t.Thread) {
			threads = append(threads, t.Thread)
		}
	}
	h.sp.mu.Unlock()
	for _, thread := range threads {
		go h.runOwnerConfirms(thread, "")
	}
}

// startOwnerConfirms runs what t approved, if the hub is to run it.
func (h *extHost) startOwnerConfirms(t *Trigger) {
	h.sp.mu.Lock()
	thread, id, direct := t.Thread, t.ID, t.OwnerDirect
	h.sp.mu.Unlock()
	if direct {
		go h.runOwnerConfirms(thread, id)
	}
}

// threadAsk is what is open in the conversation, or topic, a thread is for.
func (h *extHost) threadAsk(thread string) ConvAsk {
	_, id, _ := channelOf(thread)
	conv, _ := h.store.conv(id)
	return conv.askOf(topicOf(thread))
}

// ownerConfirmsReady: the connector that runs the calls and carries the outcome
// is through to Feishu, not merely signed in, and this hub is the one that may act.
func (h *extHost) ownerConfirmsReady() bool {
	r := h.run(larkxID)
	if r == nil || !r.running() || h.s != nil && h.s.ha != nil && !h.s.ha.AcceptsBusinessWrites() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status.State == extproto.StateOK && r.status.AccountID != "" && r.status.SyncState == ""
}

// runOwnerConfirms runs what was approved in a thread, one batch after another
// in the order it was approved. fresh is the approval that just came in; without
// one, a run that is under way is left to it, and looks again before it ends.
func (h *extHost) runOwnerConfirms(thread, fresh string) {
	leave, entered := h.ownerConfirmRuns.enter(thread, fresh != "")
	if !entered {
		return
	}
	for again := true; again; again = leave() {
		h.runOwnerConfirmsOnce(thread, fresh)
		fresh = ""
	}
}

func (h *extHost) runOwnerConfirmsOnce(thread, fresh string) {
	for {
		h.sp.mu.Lock()
		i := slices.IndexFunc(h.sp.st.Triggers, func(t *Trigger) bool {
			return t.OwnerDirect && t.Status == triggerStatusHeld && t.Thread == thread
		})
		id := ""
		if i >= 0 {
			id = h.sp.st.Triggers[i].ID
		}
		h.sp.mu.Unlock()
		if id == "" || !h.runOwnerConfirmBatch(id, id != fresh) {
			return
		}
	}
}

// runOwnerConfirmBatch runs the calls one trigger approved, and reports whether
// it is through with them. resumed: it was filed a while ago, so its message may
// have changed without the hub hearing of it.
func (h *extHost) runOwnerConfirmBatch(id string, resumed bool) bool {
	sp := h.sp
	for {
		if !h.ownerConfirmsReady() {
			return false // resumed once the connector reports itself up
		}
		sp.mu.Lock()
		cur := sp.triggerInMemoryLocked(id)
		if cur == nil || !cur.OwnerDirect || cur.Status != triggerStatusHeld {
			sp.mu.Unlock()
			return true
		}
		t := *cur
		sp.mu.Unlock()
		if t.OwnerAfter && h.confirmsStoppedBy(&t) == nil {
			return h.wakeForOwnerConfirms(&t, "", false)
		}
		if resumed && len(t.OwnerApproved) > 0 {
			if err := h.askConfirmStands(context.Background(), &t); err != nil {
				log.Printf("ext: ask about the message that approved %s: %v", id, err)
				return false // asked again when the connector next reports itself up
			}
			resumed = false
		}
		if len(t.OwnerApproved) == 0 {
			return h.finishOwnerConfirms(&t)
		}
		c := t.OwnerApproved[0]
		result, err := h.runOwnerConfirm(&t, c)
		if errors.Is(err, errConfirmWaits) {
			logConfirm(c, "waits", err)
			return false // resumed with the connector's next status
		}
		if err != nil {
			logConfirm(c, "goes to the assistant", err)
			return h.wakeForOwnerConfirms(&t, strings.Join(t.OwnerResults, "\n"), true)
		}
		noFooter := h.actionFooterSuppressed(c.Ext, nil, c)
		outcome, _ := findConfirmState(h.threadAsk(t.Thread).ConfirmStates, c.ID)
		if err := h.saveOwnerConfirms(id, func(t *Trigger) {
			t.OwnerApproved = slices.Clone(t.OwnerApproved[1:])
			t.OwnerResults = append(slices.Clone(t.OwnerResults), result)
			t.OwnerRun, t.OwnerNoFooter = &c.Run, t.OwnerNoFooter || noFooter
			switch {
			case outcome.State == ownerConfirmStateSucceeded, outcome.State == ownerConfirmStateUncertain:
				t.OwnerDone = append(slices.Clone(t.OwnerDone), c)
			case outcome.Reason == confirmWithdrawn:
				t.OwnerGoesOn = false // so was the rest of the task
			}
		}); err != nil {
			// The call is taken, so trying again later only looks up its outcome.
			logConfirm(c, "ran, but its outcome was not saved", err)
			return false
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

// errConfirmWaits: nothing was done because the connector is not up, and the
// call stays approved until it is.
var errConfirmWaits = errors.New("waits for the connector")

// runOwnerConfirm runs one approved call, unless it may have run already. An
// error means it did not run and stays approved, for the assistant unless it is
// errConfirmWaits.
func (h *extHost) runOwnerConfirm(t *Trigger, c ownerConfirm) (string, error) {
	_, convID, _ := channelOf(t.Thread)
	topic := t.askTopic()
	claim := &claimedOwnerConfirm{conv: convID, topic: topic, confirm: c}
	// The hub that took the message may have run the call without this one
	// having seen it.
	tookOver := h.leaseEpoch() != t.OwnerEpoch
	errTookOver := extproto.Errorf(extproto.ErrUncertain, "主备刚切换过，切换前可能已经执行")
	if past, ok := findConfirmState(h.threadAsk(t.Thread).ConfirmStates, c.ID); ok {
		switch past.State {
		case ownerConfirmStateSucceeded:
			return h.confirmResult(c, nil), nil
		case ownerConfirmStateCanceled:
			if tookOver && past.Reason == confirmWithdrawn {
				return h.confirmResult(c, h.confirmReceipt(claim, errTookOver)), nil
			}
			if past.Reason != "" { // it failed just before the hub stopped
				return h.confirmResult(c, confirmTold(past.Reason)), nil
			}
			return h.confirmResult(c, extproto.Errorf(errNeedsConfirm, "canceled")), nil
		}
		return h.confirmResult(c, h.confirmReceipt(claim, extproto.Errorf(extproto.ErrUncertain, "执行到一半时中断了"))), nil
	}
	scope := &extCallerScope{Tier: callerTierOwner, OwnerRequest: t.ID, OwnerThread: t.Thread, OwnerTopic: t.askTopic(), OwnerTurn: true, Direct: true}
	if tookOver {
		// Claim it, so nothing runs it later either.
		if _, _, err := h.takeOwnerConfirm(c.Ext, c.Action, c.ID, scope); extproto.IsCode(err, errNeedsConfirm) {
			return h.confirmResult(c, err), nil
		}
		return h.confirmResult(c, h.confirmReceipt(claim, errTookOver)), nil
	}
	var err error
	if unclear := h.confirmsStoppedBy(t); unclear != nil {
		err = confirmTold(fmt.Sprintf("前面的%s结果不明，排在它后面的都没有执行。请先到%s核对，再重新提", unclear.What, unclear.Where))
	} else if c.runsDirectly() {
		_, err = h.doAction(context.Background(), c.Ext, c.Action, map[string]any{confirmArg: c.ID}, false, scope, nil)
	} else { // filed by another version of the hub, which ran more than this one
		err = confirmTold("这个动作现在不能直接执行，还要做的话请重新提")
	}
	switch {
	case extproto.IsCode(err, errCannotCheck):
		return "", err
	case extproto.IsCode(err, errNotConnected), extproto.IsCode(err, extproto.ErrNotRunning), extproto.IsCode(err, extproto.ErrHubUnavailable):
		return "", fmt.Errorf("%w: %v", errConfirmWaits, err)
	case err == nil, extproto.IsCode(err, errNeedsConfirm):
	case !scope.definitelyNotSent(err):
		logConfirm(c, "is unclear", err)
		err = h.confirmReceipt(claim, err)
	default:
		logConfirm(c, "did not run", err)
		// It is still approved, but the owner is about to hear that it did not
		// run: nobody may run it after that.
		if _, dropped, takeErr := h.takeOwnerConfirm(c.Ext, c.Action, c.ID, scope); takeErr == nil {
			h.finishOwnerConfirm(dropped, ownerConfirmStateCanceled, confirmReason(err))
		}
	}
	return h.confirmResult(c, err), nil
}

// confirmsStoppedBy finds a call in the thread that ended with nobody knowing
// how after the owner approved these: they were meant to follow it, so the owner
// has to look first.
func (h *extHost) confirmsStoppedBy(t *Trigger) *ownerConfirmState {
	states := h.threadAsk(t.Thread).ConfirmStates
	if i := slices.IndexFunc(states, func(s ownerConfirmState) bool {
		return s.State == ownerConfirmStateUncertain && s.At.After(t.At)
	}); i >= 0 {
		return &states[i]
	}
	return nil
}

// runsAfterLocked tells how the calls just approved wait for those approved
// before them in the thread: behind the hub's, or, when the assistant still has
// some to run, with the assistant too. Callers hold sp.mu.
func (sp *Super) runsAfterLocked(thread string, a ConvAsk, approved []ownerConfirm) (hub, assistant bool) {
	for _, t := range sp.st.Triggers {
		hub = hub || t.OwnerDirect && t.Status == triggerStatusHeld && t.Thread == thread
	}
	assistant = slices.ContainsFunc(a.Confirms, func(p ownerConfirm) bool {
		return p.Approved && !p.expired(sp.now()) && !slices.ContainsFunc(approved, func(c ownerConfirm) bool { return c.ID == p.ID }) &&
			!slices.ContainsFunc(sp.st.Triggers, func(t *Trigger) bool {
				return t.OwnerDirect && !t.OwnerAfter && t.Status == triggerStatusHeld && t.Thread == thread && t.Ref == p.By
			})
	})
	return hub, assistant
}

// definitelyNotSent reports whether err leaves an approved call free to run
// again. In a call the hub runs, the connector has said so itself when it is
// not connected, so any other word on that may come from halfway through.
func (scope *extCallerScope) definitelyNotSent(err error) bool {
	if scope != nil && scope.Direct && (extproto.IsCode(err, extproto.ErrNotReady) || extproto.IsCode(err, extproto.ErrNotSignedIn)) {
		return false
	}
	return ownerConfirmErrIsDefiniteNotSent(err)
}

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
			h.finishActionSend(c.Ext, c.Action, c.ID, c.Args, "", nil, []json.RawMessage{item}, nil)
			h.finishOwnerConfirm(claim, ownerConfirmStateSucceeded, "")
			return nil
		}
	}
	h.finishOwnerConfirm(claim, ownerConfirmStateUncertain, cause.Error())
	return uncertainConfirm{cause}
}

// finishOwnerConfirms tells the owner what happened, at the message that
// approved it, and wakes the assistant only if the task goes on.
func (h *extHost) finishOwnerConfirms(t *Trigger) bool {
	summary := ownerConfirmSummary(t.OwnerResults)
	if !t.OwnerGoesOn {
		told, err := h.answerOwnerConfirms(t, summary)
		if err == nil {
			if err := h.saveOwnerConfirms(t.ID, func(t *Trigger) {
				t.Status, t.OwnerDirect, t.PendingWorking, t.WaitForConvWorker = "delivered", false, false, false
				t.OwnerTold = cmp.Or(told, t.OwnerTold)
			}); err != nil {
				log.Printf("ext: finish confirmed request %s: %v", t.ID, err)
				return false
			}
			h.retellOwnerConfirms(t.ID, told)
			return true
		}
		// The owner has to hear it: let the assistant tell them.
		log.Printf("ext: tell the owner about %s: %v", t.ID, err)
	}
	return h.wakeForOwnerConfirms(t, summary, t.OwnerGoesOn)
}

// wakeForOwnerConfirms hands the request to the assistant with what came of the
// calls so far, and with those still approved. tell also shows that to the owner,
// since the assistant's answer is still to come.
func (h *extHost) wakeForOwnerConfirms(t *Trigger, summary string, tell bool) bool {
	tell = tell && summary != ""
	note := summary
	if tell {
		note += "\n\n" + ownerConfirmToldNote
	}
	if err := h.saveOwnerConfirms(t.ID, func(t *Trigger) {
		t.Status, t.OwnerDirect, t.PromptNote = "queued", false, note
		t.OwnerAfter, t.OwnerTell, t.OwnerTold = false, tell, ""
	}); err != nil {
		log.Printf("ext: continue confirmed request %s: %v", t.ID, err)
		return false
	}
	if tell {
		told, _, _, err := h.sendOutMessageInternal(t.Thread, summary, extproto.KindProgress, t.ownerRun(), t.ID, nil, nil, nil, "", 0, progressMode{kind: progressOutcome})
		if err == nil {
			err = h.saveOwnerConfirms(t.ID, func(t *Trigger) { t.OwnerTold = told.Ref })
		}
		if err != nil {
			log.Printf("ext: tell the owner about %s: %v", t.ID, err)
		} else {
			h.retellOwnerConfirms(t.ID, told.Ref)
		}
	}
	h.sp.wakeRouterLoop()
	h.flushPendingWorking()
	return true
}

// answerOwnerConfirms answers the request once, even when finishing it is
// retried, and returns the send that does, if it is this one.
func (h *extHost) answerOwnerConfirms(t *Trigger, summary string) (string, error) {
	_, convID, _ := channelOf(t.Thread)
	told, err := hasActiveTriggerAnswerExec(h.sp.db, convID, t.ID)
	if err != nil || told {
		return "", err
	}
	o, err := h.sendOut(t.Thread, summary, extproto.KindAnswer, t.ownerRun(), t.ID)
	if err != nil {
		return "", err
	}
	return o.Ref, nil
}

// ownerRun is what wrote the calls the owner approved, for the footer.
func (t *Trigger) ownerRun() runInfo {
	if t.OwnerRun == nil {
		return runInfo{}
	}
	return *t.OwnerRun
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
	if !sendsFiles(action) {
		return "", nil
	}
	var out extproto.ActionResult
	err := r.call(ctx, extproto.MActionsDo, extproto.ActionsDo{Contribution: r.man.Contributes.Connector.ID,
		Name: "file_digests", Args: map[string]any{"paths": args["paths"]}}, &out)
	return out.Text, err
}
