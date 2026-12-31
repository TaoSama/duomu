package duomu

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

// An action the account owner asks for in Feishu that destroys something, or
// that the assistant is not sure the owner meant, runs only after the owner
// approves it there. The hub keeps the exact call, shows it under the
// answer, and runs what it kept once the owner's next message agrees.

const (
	confirmArg              = "confirm" // duomu ext do … --arg confirm=ID runs an approved call
	confirmAsk              = "ask"     // --arg confirm=ask has the owner approve this one first
	errNeedsConfirm         = "needs_confirm"
	ownerConfirmsMost       = 20
	ownerConfirmHistoryMost = 64
	ownerConfirmRunes       = 4000 // what one answer can show in full
	ownerConfirmKeep        = 24 * time.Hour

	ownerConfirmStateClaimed   = "claimed"
	ownerConfirmStateSucceeded = "succeeded"
	ownerConfirmStateUncertain = "uncertain"
	ownerConfirmStateCanceled  = "canceled"
)

type ownerConfirmState struct {
	AnswerMessage string    `json:"answer_message,omitempty"` // native ID of the answer that showed this call
	ID            string    `json:"id"`
	State         string    `json:"state"` // claimed | succeeded | uncertain | canceled
	Reason        string    `json:"reason,omitempty"`
	What          string    `json:"what,omitempty"`  // of an uncertain one: which call it was
	Where         string    `json:"where,omitempty"` // and where the owner can look
	At            time.Time `json:"at,omitzero"`
	// Of a claimed one: when the owner called it off while it ran. It is over
	// unless the call goes out, see restoreOwnerConfirm.
	StopAt time.Time `json:"stop_at,omitzero"`
}

type claimedOwnerConfirm struct {
	conv    string
	topic   string
	confirm ownerConfirm
}

func upsertConfirmState(list []ownerConfirmState, rec ownerConfirmState) []ownerConfirmState {
	if rec.ID == "" {
		return list
	}
	out := slices.Clone(list)
	if i := slices.IndexFunc(out, func(p ownerConfirmState) bool { return p.ID == rec.ID }); i >= 0 {
		if rec.AnswerMessage == "" {
			rec.AnswerMessage = out[i].AnswerMessage
		}
		out[i] = rec
		return out
	}
	out = append(out, rec)
	if len(out) > ownerConfirmHistoryMost {
		out = out[len(out)-ownerConfirmHistoryMost:]
	}
	return out
}

func deleteConfirmState(list []ownerConfirmState, id string) []ownerConfirmState {
	if id == "" || len(list) == 0 {
		return list
	}
	i := slices.IndexFunc(list, func(p ownerConfirmState) bool { return p.ID == id })
	if i < 0 {
		return list
	}
	return slices.Delete(slices.Clone(list), i, i+1)
}

func findConfirmState(list []ownerConfirmState, id string) (ownerConfirmState, bool) {
	if id == "" {
		return ownerConfirmState{}, false
	}
	if i := slices.IndexFunc(list, func(p ownerConfirmState) bool { return p.ID == id }); i >= 0 {
		return list[i], true
	}
	return ownerConfirmState{}, false
}

type ownerConfirm struct {
	ID              string         `json:"id"`
	Ext             string         `json:"ext"`
	Action          string         `json:"action"`
	Args            map[string]any `json:"args"`
	Request         string         `json:"request"` // the owner's request that asked for it
	WatchRuleID     string         `json:"watch_rule_id,omitempty"`
	WatchNoAIFooter bool           `json:"watch_no_ai_footer,omitempty"`
	At              time.Time      `json:"at"`
	Answer          string         `json:"answer,omitempty"`  // the send that shows it to the owner
	ShownAt         time.Time      `json:"shown_at,omitzero"` // when Feishu has that send, see owner_confirm_shown.go
	Approved        bool           `json:"approved,omitempty"`
	Digests         string         `json:"digests,omitempty"` // of the files it sends, see confirmDigests
	Account         string         `json:"account,omitempty"` // the Feishu account it was asked for
	Run             runInfo        `json:"run,omitzero"`      // what wrote the answer that shows it, for the footer
	By              string         `json:"by,omitempty"`      // the message that approved it, see owner_confirm_withdraw.go
	ByText          string         `json:"by_text,omitempty"` // what that message said
	Named           bool           `json:"named,omitempty"`   // the answer names the chat it writes to
	Chats           int            `json:"chats,omitempty"`   // how many chats the calls in that answer write to
	Running         bool           `json:"running,omitempty"` // sent without asking, and how it went is not told yet, see owner_direct.go
}

func (c ownerConfirm) sameCall(ext, action string, args map[string]any) bool {
	return c.Ext == ext && c.Action == action && reflect.DeepEqual(c.Args, args)
}

// ownerConfirmHeading starts what the hub adds below the assistant's own answer.
const ownerConfirmHeading = "**等你确认，还没有执行：**"

var (
	// The whole message has to be one of these, once punctuation and softeners
	// are gone. Anything else, a word added or changed, gets a new answer first.
	ownerYes = map[string]bool{
		"确认": true, "确认发": true, "确认发送": true, "确认执行": true, "同意": true, "同意发送": true, "同意执行": true,
		"好": true, "好的": true, "好发": true, "好的发": true, "好确认": true, "好的确认": true,
		"可以": true, "可以发": true, "可以发送": true, "可以发了": true, "没问题": true, "行": true,
		"发": true, "发送": true, "执行": true,
		"ok": true, "okay": true, "yes": true, "confirm": true, "confirmed": true, "approve": true, "approved": true,
	}
	// Only spaces, softeners and these marks go; any other mark or emoji stays,
	// and the message is no plain yes.
	ownerYesNoise  = regexp.MustCompile(`[\s，,。.、！!；;～~吧啊呀哈啦哦]+`)
	ownerHoldsBack = regexp.MustCompile(`(?i)不|别|停|取消|撤|等|算了|作废|\b(?:no|stop|cancel|wait)\b`)
)

// expired reports whether the owner's word on c is too old to act on.
func (c ownerConfirm) expired(now time.Time) bool { return now.Sub(c.At) > ownerConfirmKeep }

func ownerApproves(text string) bool {
	return ownerYes[strings.ToLower(ownerYesNoise.ReplaceAllString(text, ""))]
}

func (c ownerConfirm) command(bin string) string {
	return fmt.Sprintf("%s ext do %s %s --arg %s=%s", bin, c.Ext, c.Action, confirmArg, c.ID)
}

// agreesPlainly reports whether request, the text after the trigger word,
// agrees and is all there is to the message. The connector also puts earlier
// messages' attachments in MediaRefs, which the owner did not choose to send.
// settleOwnerConfirms looks at what it quotes.
func (in incomingMsg) agreesPlainly(request string) bool {
	return ownerApproves(request) && in.nothingAttached()
}

func (in incomingMsg) nothingAttached() bool {
	if in.View != nil && in.View.Forward != nil || len(in.Files)+len(in.Images)+len(in.rawFiles)+len(in.rawImages) > 0 {
		return false
	}
	return !slices.ContainsFunc(in.MediaRefs, func(r extproto.MediaRef) bool { return r.MessageID == in.ID })
}

// A batch can have several outcomes. Never report a definite result
// while part of the batch is still running or unaccounted for.
func (a ConvAsk) quotedConfirmState(quoted string) string {
	if quoted == "" {
		return ""
	}
	state := ""
	for _, s := range a.ConfirmStates {
		if s.AnswerMessage != quoted {
			continue
		}
		if s.State == ownerConfirmStateClaimed {
			return s.State
		}
		if state == "" || s.State == ownerConfirmStateUncertain || state == ownerConfirmStateCanceled {
			state = s.State
		}
	}
	return state
}

// A quoted yes can only approve the named answer. An unrelated yes must
// never turn into a refusal of the answers that are still waiting.
// Vague words refuse only what is not approved yet; what is approved or under
// way takes a plain word to stop, see ownerStops.
func (a *ConvAsk) settleOwnerConfirms(agrees, stops bool, quoted, message, text string, now time.Time, receipts map[string]ownerReceipt, store *extStore, m *ExtManifest) (approved []ownerConfirm, note string) {
	holds := stops || ownerHoldsBack.MatchString(text)
	var matched, awaiting, alreadyApproved bool
	if quoted != "" {
		for _, c := range a.Confirms {
			if r := receipts[c.Answer]; !c.expired(now) && r.message == quoted {
				matched, awaiting, alreadyApproved = true, r.missing, c.Approved
				break
			}
		}
	}
	history := a.quotedConfirmState(quoted)
	if holds && !matched {
		switch history {
		case ownerConfirmStateSucceeded:
			return nil, "请告诉本人，这一条已经执行过，撤不回了；其他待确认的没有动。"
		case ownerConfirmStateUncertain:
			return nil, "请告诉本人，这一条可能已经执行，请先到飞书核对；其他待确认的没有动。"
		case ownerConfirmStateCanceled:
			return nil, "请告诉本人，这一条已经处理过了，不会重复执行。"
		}
	}
	if agrees {
		n, late, missing := a.answersWaiting(now, receipts)
		const retry = "刚才那条确认消息还没登记好，请过一会儿再回一次。一直不行的话，请重新提一次，再确认新的那条。"
		switch {
		case history != "" || alreadyApproved:
			return nil, "请告诉本人，这一条已经处理过了，不会重复执行。"
		case n == 0:
			return nil, ""
		case quoted == "" && n > 1:
			note = "没有批准任何动作。请告诉本人，有多条待确认答复，请引用要确认的那一条再回复。"
			if missing {
				note += retry
			}
			return nil, note
		case awaiting || !matched && missing:
			return nil, "没有批准任何动作。请告诉本人，" + retry
		case quoted != "" && !matched:
			return nil, "请告诉本人，没有执行任何动作。没找到你引用的那条待确认消息，请引用要确认的那一条再回复。"
		case quoted == "" && late:
			return nil, "没有批准任何动作。请引用待确认的答复再回复，把这一步告知本人。"
		}
	}
	var kept []ownerConfirm
	var canceled []string
	unresolved := quoted != "" && !matched && history == ""
	// An unmatched refusal targets only answers without an ID, if any.
	// Otherwise it has the same scope as an unquoted refusal.
	all := quoted == ""
	if unresolved {
		quoted = ""
		all = !slices.ContainsFunc(a.Confirms, func(c ownerConfirm) bool {
			r, ok := receipts[c.Answer]
			return (ok || c.Approved) && !c.expired(now) && r.message == ""
		}) && !slices.ContainsFunc(a.ConfirmStates, func(s ownerConfirmState) bool {
			return s.State == ownerConfirmStateClaimed && s.AnswerMessage == ""
		})
	}
	selects := func(id string) bool { return all || id == quoted }
	for _, c := range a.Confirms {
		receipt := receipts[c.Answer]
		selected := selects(receipt.message)
		switch {
		case c.expired(now):
			continue
		case selected && (stops && c.Approved || holds && !c.Approved && c.Answer != ""):
			if c.Approved {
				a.ConfirmStates = upsertConfirmState(a.ConfirmStates, ownerConfirmState{ID: c.ID, State: ownerConfirmStateCanceled, Reason: confirmCanceled, At: now, AnswerMessage: receipt.message})
			}
			canceled = append(canceled, store.canceledConfirmLabel(m, c))
			continue
		case !holds && !c.Approved && receipt.passed && !agrees:
			continue
		case agrees && !c.Approved && receipt.seen && selected:
			c.Approved, c.By, c.ByText = true, message, text
			approved = append(approved, c)
		}
		kept = append(kept, c)
	}
	a.Confirms = kept
	if stops {
		a.stopClaimed(now, selects)
	}
	if len(canceled) > 0 {
		note = "请告诉本人，以下待确认动作已作废：" + strings.Join(canceled, "、") + "。"
		if unresolved {
			note += "分不清你引用的是哪一条，所以上面这几条都先作废了。还要发的话，请重新提一次。"
		}
	}
	return approved, note
}

// answersWaiting counts distinct answers, including ones the owner may have
// seen before the hub recorded their delivery. A batch still counts as one.
func (a *ConvAsk) answersWaiting(now time.Time, receipts map[string]ownerReceipt) (count int, late, missing bool) {
	answers := map[string]bool{}
	for _, c := range a.Confirms {
		if c.Approved || c.expired(now) {
			continue
		}
		if receipt, ok := receipts[c.Answer]; ok {
			answers[c.Answer] = true
			late = late || !receipt.seen && !receipt.missing
			missing = missing || receipt.missing
		}
	}
	return len(answers), late, missing
}

// confirmCanceled is why a call the owner called off did not run.
const confirmCanceled = "本人已取消"

// stopClaimed marks the calls under way as called off. Whether one goes out
// is up to the connector by now; one that does not is over.
func (a *ConvAsk) stopClaimed(now time.Time, selects func(string) bool) {
	states := slices.Clone(a.ConfirmStates)
	for i, s := range states {
		if s.State == ownerConfirmStateClaimed && s.StopAt.IsZero() && selects(s.AnswerMessage) {
			states[i].StopAt = now
		}
	}
	a.ConfirmStates = states
}

// running reports whether a call is under way, so the owner may still call it off.
func (a ConvAsk) running() bool {
	return slices.ContainsFunc(a.ConfirmStates, func(s ownerConfirmState) bool { return s.State == ownerConfirmStateClaimed })
}

type ownerReceipt struct {
	message string
	missing bool
	seen    bool // the owner had it before they wrote, so a yes may be to it
	passed  bool // by the hub's clock it was out, so anything but a yes drops it
}

// Read the outbox before opening a write transaction. A missing receipt, or
// one whose time in Feishu is not known, counts towards ambiguity but cannot
// authorize a call. Approving and dropping have bounds of their own: approving
// leans late, and must not make a change of mind look too early to drop it.
// at is Feishu's time too, or zero when it gave none: when the hub got the
// message does not tell. A yes from the same instant may have been written
// before the answer showed. Quoting the answer proves it.
func (h *extHost) ownerSaw(confirms []ownerConfirm, at time.Time, quoted string) map[string]ownerReceipt {
	receipts := make(map[string]ownerReceipt)
	for _, c := range confirms {
		if _, known := receipts[c.Answer]; known || c.Answer == "" {
			continue
		}
		o := h.store.out(c.Answer)
		switch {
		case o != nil && (o.State == extproto.DeliveryFailed || o.State == extproto.DeliveryExpired):
			continue
		case o == nil || o.State != extproto.DeliverySent || (o.MessageID == "" && o.DocReply == nil):
			r := ownerReceipt{missing: true}
			if o != nil {
				r.message = o.MessageID
			}
			receipts[c.Answer] = r
		default:
			quotes := quoted != "" && o.MessageID == quoted
			receipts[c.Answer] = ownerReceipt{
				message: o.MessageID,
				missing: o.DocReply != nil && (at.IsZero() || c.ShownAt.IsZero()), // elsewhere the owner can quote it
				seen:    quotes || !c.ShownAt.IsZero() && at.After(c.ShownAt),
				passed:  quotes || at.IsZero() || !at.Before(o.DoneAt.Truncate(time.Second)),
			}
		}
	}
	return receipts
}

type docConfirmResult struct {
	approved []ownerConfirm
	note     string
}

// settleDocConfirms is settleOwnerConfirms for a document: what the owner newly
// wrote in a comment thread decides the calls shown in that thread. It returns
// the calls each reply agreed to, and changes c.
func (h *extHost) settleDocConfirms(c *InboxConv, owned []docOwnerReply, m *ExtManifest) map[docFloorKey]docConfirmResult {
	approved := map[docFloorKey]docConfirmResult{}
	for _, reply := range owned {
		pending := slices.Clone(c.askOf(reply.floor.comment).Confirms)
		if len(pending) == 0 {
			continue
		}
		for i := range pending {
			pending[i].ShownAt = shownInThread(h.store.out(pending[i].Answer), reply)
		}
		receipts := h.ownerSaw(pending, reply.at, "")
		c.setAsk(reply.floor.comment, func(a *ConvAsk) {
			calls, note := a.settleOwnerConfirms(reply.agrees, ownerStops(reply.said), "", "", reply.text, h.sp.now(), receipts, h.store, m) // a comment is not withdrawn by message
			approved[reply.floor] = docConfirmResult{calls, note}
		})
	}
	return approved
}

// writeApprovedConfirms tells the assistant, which may be a new one, what to
// run. It goes under the event's own header line, which transcripts are read by.
func writeApprovedConfirms(b *strings.Builder, t *Trigger, bin string) {
	if len(t.OwnerApproved) == 0 {
		return
	}
	b.WriteString("\nThe owner just confirmed the actions below. Run each one exactly as written. The content Duomu saved is authoritative.\n")
	for _, c := range t.OwnerApproved {
		fmt.Fprintf(b, "- `%s`\n", c.command(bin))
	}
	b.WriteByte('\n')
}

// actsOutside reports an action that changes something people can see.
// download_media only replaces the extension's own copy of the file.
func (a *ExtAction) actsOutside() bool {
	return !a.Readonly && a.Name != "download_media"
}

// ownerActionNeedsConfirm follows the action's own declaration. The tone
// applies to every conversation, and urgent texts and calls use up paid quota.
func ownerActionNeedsConfirm(a *ExtAction, args map[string]any) bool {
	return a.actsOutside() && (a.Destructive == nil || *a.Destructive || a.Name == larkActionSetTone ||
		args["confirm_disturb"] == true)
}

// ownerActionReachesElsewhere: answering in the chat, or the topic, the request
// came from is not reaching out.
func (h *extHost) ownerActionReachesElsewhere(id string, a *ExtAction, args map[string]any, scope *extCallerScope) bool {
	if !a.actsOutside() || !a.OpenWorld {
		return false
	}
	_, origin, _ := channelOf(scope.OwnerThread)
	if id != larkxID || convID(larkxID, strings.TrimSpace(actionString(args, "chat"))) != origin {
		return true
	}
	topic := scope.OwnerTopic
	if mode := actionString(args, "reply_mode"); mode != "" && mode != "comment" && topic != "" {
		return true // lands in the group, outside the topic
	}
	switch a.Name {
	case "react_message":
		return false
	case "send_message", "send_images", "send_files":
		if topic == "" {
			return false
		}
		replyTo := strings.TrimSpace(actionString(args, "reply_to"))
		if replyTo == topic {
			return false
		}
		c, ok := h.store.conv(origin)
		if !ok || replyTo == "" {
			return true
		}
		roots, threads := h.resolvedAllowedTopics(c, *scope)
		found, same := h.localMsgTopicStatus(origin, replyTo, roots, threads)
		return !found || !same
	}
	return true
}

// takeOwnerConfirm claims the kept call the owner approved, once, to the
// assistant answering the owner there. It records the call as claimed (not
// succeeded); the caller must finalize it with finishOwnerConfirm or
// restoreOwnerConfirm once the action call completes.
func (h *extHost) takeOwnerConfirm(ext, action, confirm string, scope *extCallerScope) (map[string]any, *claimedOwnerConfirm, error) {
	_, conv, _ := channelOf(scope.OwnerThread)
	topic := scope.OwnerTopic
	now := h.sp.now()
	var (
		args      map[string]any
		claim     *claimedOwnerConfirm
		withdrawn bool
	)
	approves := h.approvesAgain(ext)
	_, saved := h.store.update(conv, func(c *InboxConv) {
		c.setAsk(topic, func(a *ConvAsk) {
			i := slices.IndexFunc(a.Confirms, func(p ownerConfirm) bool {
				return p.ID == confirm && p.Ext == ext && p.Action == action && p.Approved && scope.OwnerTurn && !p.expired(now)
			})
			if i >= 0 {
				if stands, err := h.store.confirmStandsLocked(conv, a.Confirms[i], approves); err != nil || !stands {
					if err != nil {
						log.Printf("ext: check the message that approved %s: %v", confirm, err)
					}
					a.dropConfirm(i, confirmWithdrawn, now)
					withdrawn = true
					return
				}
				kept := a.Confirms[i]
				kept.Args = maps.Clone(kept.Args)
				args = maps.Clone(kept.Args)
				claim = &claimedOwnerConfirm{conv: conv, topic: topic, confirm: kept}
				var answerMessage string
				if o := h.store.out(kept.Answer); o != nil {
					answerMessage = o.MessageID
				}
				a.Confirms = slices.Delete(slices.Clone(a.Confirms), i, i+1)
				a.ConfirmStates = upsertConfirmState(a.ConfirmStates, ownerConfirmState{
					ID: confirm, State: ownerConfirmStateClaimed, At: now, AnswerMessage: answerMessage,
				})
			}
		})
	})
	if withdrawn {
		return nil, nil, extproto.Errorf(errRefused, confirmWithdrawn)
	}
	if args == nil || claim == nil || !saved {
		return nil, nil, extproto.Errorf(errNeedsConfirm, "本人还没有确认 %s，不能执行", confirm)
	}
	return args, claim, nil
}

func (h *extHost) finishOwnerConfirm(claim *claimedOwnerConfirm, state, reason string) {
	if h == nil || h.store == nil || claim == nil || claim.confirm.ID == "" {
		return
	}
	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	st := ownerConfirmState{ID: claim.confirm.ID, State: state, Reason: clip(reason, 200), At: now}
	if state == ownerConfirmStateUncertain {
		st.What, st.Where = h.confirmWhatWhere(claim.confirm)
	}
	h.store.update(claim.conv, func(c *InboxConv) {
		c.setAsk(claim.topic, func(a *ConvAsk) {
			a.ConfirmStates = upsertConfirmState(a.ConfirmStates, st)
		})
	})
}

func (h *extHost) restoreOwnerConfirm(claim *claimedOwnerConfirm) {
	if h == nil || h.store == nil || claim == nil || claim.confirm.ID == "" {
		return
	}
	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	h.store.update(claim.conv, func(c *InboxConv) {
		c.setAsk(claim.topic, func(a *ConvAsk) {
			// Only restore if still in claimed state (not canceled concurrently).
			st, ok := findConfirmState(a.ConfirmStates, claim.confirm.ID)
			if ok && st.State != ownerConfirmStateClaimed {
				return
			}
			if ok && !st.StopAt.IsZero() { // the owner called it off meanwhile
				a.ConfirmStates = upsertConfirmState(a.ConfirmStates, ownerConfirmState{
					ID: st.ID, State: ownerConfirmStateCanceled, Reason: confirmCanceled, At: now,
				})
				return
			}
			a.ConfirmStates = deleteConfirmState(a.ConfirmStates, claim.confirm.ID)
			if claim.confirm.expired(now) {
				return
			}
			if !slices.ContainsFunc(a.Confirms, func(p ownerConfirm) bool { return p.ID == claim.confirm.ID }) {
				kept := claim.confirm
				kept.Args = maps.Clone(kept.Args)
				a.Confirms = append(slices.Clone(a.Confirms), kept)
				if len(a.Confirms) > ownerConfirmsMost {
					a.Confirms = a.Confirms[len(a.Confirms)-ownerConfirmsMost:]
				}
			}
		})
	})
}

// ownerConfirmErrIsDefiniteNotSent reports whether an action error guarantees
// that no external side effect occurred, making it safe to restore the confirm.
func ownerConfirmErrIsDefiniteNotSent(err error) bool {
	if err == nil {
		return false
	}
	var e *extproto.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case extproto.ErrInvalidParams, errRefused, errScopeRefused, extproto.ErrMessageRecalled,
		extproto.ErrNotInitialized, extproto.ErrUnknownMethod, extproto.ErrWrongProtocol,
		extproto.ErrNoContribution, extproto.ErrNotRunning, extproto.ErrNotReady,
		extproto.ErrNotSignedIn, extproto.ErrCannotSend,
		extproto.ErrMessageNotFound, extproto.ErrMessageUnreadable,
		extproto.ErrHubUnavailable, // it was never handed to the extension's program
		errNotConnected, errAccountChanged,
		errNeedsConfirm, "forbidden", "unknown_action", "disabled", "unsupported":
		return true
	default:
		return false
	}
}

// askOwnerConfirm keeps the call and refuses it for now.
func (h *extHost) askOwnerConfirm(ext, action string, args map[string]any, digests string, scope *extCallerScope) error {
	_, conv, _ := channelOf(scope.OwnerThread)
	c, ok := h.store.conv(conv)
	if !ok {
		return extproto.Errorf(errNeedsConfirm, "%s.%s 需要本人确认，但找不到发起它的会话", ext, action)
	}
	ref, err := newRef()
	if err != nil {
		return err
	}
	var watchRuleID string
	var watchNoAIFooter bool
	if h.sp != nil && scope.OwnerRequest != "" {
		h.sp.mu.Lock()
		if srcTrig, err := h.sp.deliveryTriggerLocked(scope.OwnerRequest); err == nil && srcTrig != nil {
			watchRuleID = srcTrig.WatchRuleID
			watchNoAIFooter = srcTrig.WatchNoAIFooter
		}
		h.sp.mu.Unlock()
	}
	want := ownerConfirm{
		ID: ref, Ext: ext, Action: action, Args: maps.Clone(args),
		Request: scope.OwnerRequest, WatchRuleID: watchRuleID, WatchNoAIFooter: watchNoAIFooter,
		At: h.sp.now(), Digests: digests,
	}
	if ext == larkxID {
		want.Account = h.larkAccountID()
	}
	same := func(p ownerConfirm) bool {
		return p.Request == want.Request && p.sameCall(ext, action, args)
	}
	n := utf8.RuneCountInString(h.describeConfirm(want))
	for _, p := range c.askOf(scope.OwnerTopic).Confirms {
		if p.Request == want.Request && p.Answer == "" && !same(p) { // shown in the same answer
			n += utf8.RuneCountInString(h.describeConfirm(p))
		}
	}
	most := ownerConfirmRunes
	if c.Kind == "doc" {
		most = docReplyLimit / 2 // the rest is for the answer
	}
	if n > most {
		return extproto.Errorf(errNeedsConfirm, "内容 %d 字，超过 %d 字就没法完整给本人看，不能确认。请缩短，或写成文档再发链接", n, most)
	}
	h.store.update(conv, func(c *InboxConv) {
		c.setAsk(scope.OwnerTopic, func(a *ConvAsk) {
			a.Confirms = slices.Clone(a.Confirms)
			if i := slices.IndexFunc(a.Confirms, same); i >= 0 { // asked again in the same turn
				if a.Confirms[i].Answer == "" {
					a.Confirms[i].Digests, a.Confirms[i].Account = digests, want.Account
				}
				return
			}
			a.Confirms = append(a.Confirms, want)
			a.Confirms = a.Confirms[max(0, len(a.Confirms)-ownerConfirmsMost):]
		})
	})
	return extproto.Errorf(errNeedsConfirm, "已记下，等本人确认，现在没有执行。把其余要确认的动作也都调用一遍，一次问清；Duomu 会把完整内容附在你的答复后面。本人同意后你会收到执行命令。")
}

// ownerConfirmText lists what the answer to request must put to the owner, and
// returns the calls it lists.
func (h *extHost) ownerConfirmText(ask ConvAsk, request string) (string, []ownerConfirm) {
	var b strings.Builder
	var shown []ownerConfirm
	for _, c := range ask.Confirms {
		if c.Answer != "" || c.Request != request {
			continue
		}
		shown = append(shown, c)
		fmt.Fprintf(&b, "\n%d. %s", len(shown), h.describeConfirm(c))
	}
	if len(shown) == 0 {
		return "", nil
	}
	h.noteTargets(shown)
	word, _ := h.sp.settings().triggerWords()
	return fmt.Sprintf(ownerConfirmHeading+"%s\n\n在这里回复「%s 确认」就执行；回复别的就作废。", b.String(), word), shown
}

// Shown, not sent: a mention in the text must not ping anyone yet.
var showLiteral = strings.NewReplacer("<", "＜", ">", "＞", "\n", "\n     ")

func (h *extHost) describeConfirm(c ownerConfirm) string {
	title := c.Action
	if m := h.manifest(c.Ext); m != nil {
		if a := m.action(c.Action); a != nil && a.Description != "" {
			title, _, _ = strings.Cut(a.Description, "。")
		}
	}
	lines := []string{title}
	for _, k := range slices.Sorted(maps.Keys(c.Args)) {
		v := fmt.Sprint(c.Args[k])
		switch k {
		case "chat", "target":
			if conv, ok := h.store.conv(convID(c.Ext, v)); ok && conv.Name != "" {
				v = conv.Name + "（" + v + "）"
			}
		}
		lines = append(lines, "   - "+k+"："+showLiteral.Replace(v))
	}
	return strings.Join(lines, "\n")
}

// markOwnerConfirmsShown ties the listed calls to the send that shows them, and
// to what wrote it.
func (h *extHost) markOwnerConfirmsShown(conv, topic, answer string, run runInfo, shown []ownerConfirm) {
	if len(shown) == 0 {
		return
	}
	h.store.update(conv, func(c *InboxConv) {
		c.setAsk(topic, func(a *ConvAsk) {
			a.Confirms = slices.Clone(a.Confirms)
			for i := range a.Confirms {
				c := &a.Confirms[i]
				if j := slices.IndexFunc(shown, func(s ownerConfirm) bool { return s.ID == c.ID }); j >= 0 {
					c.Answer, c.Run, c.Named, c.Chats = answer, run, shown[j].Named, shown[j].Chats
				}
			}
		})
	})
}
