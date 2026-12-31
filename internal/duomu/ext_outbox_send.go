package duomu

import (
	"cmp"
	"context"
	"encoding/base64"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// The adapter's file upload batch budgets ten minutes (chunked uploads plus
// per-part waits); give the RPC that whole window plus PutMessage headroom so
// an in-flight ref is never retried into an "uncertain" settlement.
const larkMediaSendWait = 11 * time.Minute

func extSendWait(id string, send extproto.Send) time.Duration {
	if id == larkxID && (len(send.Images) > 0 || len(send.Files) > 0) {
		return larkMediaSendWait
	}
	if send.BadgeApp != "" {
		return extCallWait + badgeSendWait
	}
	return extCallWait
}

type trySendOutcome uint8

const (
	trySendSettled trySendOutcome = iota
	trySendConnectorBlocked
	trySendItemDeferred
)

func trySendSaved(err error) trySendOutcome {
	if err == nil {
		return trySendSettled
	}
	return trySendConnectorBlocked
}

// trySend makes one attempt; false when the send stays pending (either because
// the extension could not be reached/is still starting, or a pre-send guard
// check failed transiently). One ref is tried by one goroutine at a time, and a
// result only lands while the send is still pending: a delivery event that came
// first wins.
func (h *extHost) trySend(r *extRun, o *OutboxItem) bool {
	return h.trySendOne(r, o) == trySendSettled
}

func isLarkAutoProgressItem(conv InboxConv, o *OutboxItem) bool {
	return conv.Ext == larkxID && o != nil && o.Kind == extproto.KindProgress && (o.AutoProgress || o.LegacyDupProgress)
}

func (h *extHost) trySendOne(r *extRun, o *OutboxItem) trySendOutcome {
	outcome := h.trySendQueued(r, o)
	if o.ReminderEntry != "" && outcome != trySendSettled { // a draft does not wait in the queue
		if o.AttemptAt.IsZero() {
			h.settleQueuedDraft(o, extproto.DeliveryFailed, "扩展暂时连不上，没有发出")
		} else {
			h.settleQueuedDraft(o, extproto.DeliveryUncertain, errDraftUnclear.Message)
		}
		return trySendSettled
	}
	return outcome
}

func (h *extHost) trySendQueued(r *extRun, o *OutboxItem) trySendOutcome {
	if !r.running() {
		return trySendConnectorBlocked
	}
	if _, busy := h.sending.LoadOrStore(o.Ref, true); busy {
		return trySendSettled
	}
	defer h.sending.Delete(o.Ref)
	defer h.sendAttempts.Delete(o.Ref)
	persistedSent := false
	cancelledSelfReplied := false
	defer func() {
		if o.Trigger != "" || !o.isWatchAutoReply() || o.WatchMsgKey == "" || h.sp == nil || persistedSent || cancelledSelfReplied {
			return
		}
		if cur := h.store.out(o.Ref); cur != nil && (cur.State == extproto.DeliveryFailed || cur.State == extproto.DeliveryExpired) {
			h.recordWatchReplyFailedIfNeeded(cur)
		}
	}()
	conv, ok := h.store.conv(o.Conv)
	if !ok {
		return trySendSettled
	}
	if o.DocReply != nil {
		if h.trySendDoc(r, conv, o) {
			return trySendSettled
		}
		return trySendConnectorBlocked
	}
	failPending := func(state, reason string) trySendOutcome {
		o.State, o.Reason, o.DoneAt = state, reason, time.Now()
		_, saveErr := h.settleOutboxTransition(o, outPending)
		if saveErr != nil {
			if cur, rerr := h.store.readOut(o.Ref); rerr == nil && cur != nil && cur.State != outPending {
				h.dispatchOutboxSettled(cur)
				return trySendSettled
			}
		}
		return trySendSaved(saveErr)
	}
	if o.CapacityRequest || isLarkAutoProgressItem(conv, o) {
		// Another retry pass may have stopped this ref after our pending scan.
		current, err := h.store.readOut(o.Ref)
		if err != nil {
			log.Printf("ext %s: read progress %s: %v", r.man.ID, o.Ref, err)
			return trySendItemDeferred
		}
		if current == nil || current.State != outPending {
			return trySendSettled
		}
		o.QuotaAttempt = current.QuotaAttempt
	}
	// Stop sending stale placeholders and hand their refs to the durable
	// receipt queue before moving on to the main reply.
	stopProgress := func(reason string) trySendOutcome {
		o.State, o.Reason, o.DoneAt = extproto.DeliveryFailed, reason, time.Now()
		if err := h.store.stopPendingProgress(o); err != nil {
			log.Printf("ext %s: stop stale progress %s: %v", r.man.ID, o.Ref, err)
			return trySendItemDeferred
		}
		return trySendSettled
	}
	if isLarkAutoProgressItem(conv, o) {
		if o.LegacyDupProgress {
			return stopProgress("旧版本重复进度占位，已停发")
		}
		if o.Trigger != "" && ((h.sp != nil && !h.sp.isConvProgressTurnActive(o.Conv, o.Trigger)) || h.store.hasTerminalFinalReply(o.Conv, o.Trigger)) {
			return stopProgress("任务已结束，跳过过期进度提示")
		}
	}
	if err := h.checkPendingLarkSend(conv, o); err != nil {
		if isLarkAutoProgressItem(conv, o) {
			return stopProgress(err.Error())
		}
		return failPending(extproto.DeliveryFailed, err.Error())
	}
	if o.isWatchAutoReply() && h.setting(conv.Ext).NoWrites {
		return failPending(extproto.DeliveryFailed, errFixedReplyNeedsApproval.Error())
	}
	if o.isWatchAutoReply() && h.sp != nil {
		if blocked, err := h.cancelPendingWatchAutoIfSelfReplied(conv, o); err != nil {
			log.Printf("ext: check self-reply %s: %v", o.Ref, err)
			return trySendItemDeferred
		} else if blocked {
			cancelledSelfReplied = true
			return trySendSettled
		}
	}
	if conv.Ext == larkxID && (o.Trigger != "" || o.isWatchAutoReply()) {
		if allowed, err := h.larkxReplyAllowed(o); err != nil {
			log.Printf("larkx: check reply %s: %v", o.Ref, err)
			return trySendConnectorBlocked
		} else if !allowed {
			if isLarkAutoProgressItem(conv, o) {
				return stopProgress("飞书会话授权已变更")
			}
			return failPending(extproto.DeliveryFailed, "飞书会话授权已变更")
		}
	}
	ctx := context.Background()
	chat := conv.Chat
	if o.Personal != nil {
		expires := o.At.Add(personalSendTTL)
		var route *larkBotPersonalRoute
		var err error
		if time.Now().Before(expires) {
			route, err = h.currentPersonalRoute(ctx, r, conv, *o.Personal)
		}
		if !time.Now().Before(expires) {
			return failPending(extproto.DeliveryExpired, "本人发送已过期，请重新发送")
		}
		if extproto.IsCode(err, extproto.ErrNotReady) {
			return trySendConnectorBlocked
		}
		if err != nil {
			return failPending(extproto.DeliveryFailed, err.Error())
		}
		chat = route.Chat
	} else if conv.Ext == larkBotID {
		binding, err := r.larkBotBinding(ctx, conv.Chat)
		if err != nil && !extproto.IsCode(err, extproto.ErrCannotSend) {
			return trySendConnectorBlocked
		}
		if err != nil || !h.currentLarkReply(o, binding) {
			return failPending(extproto.DeliveryFailed, "飞书机器人会话授权已变更")
		}
	}
	var err error
	var res extproto.SendResult
	if o.CapacityRequest {
		ok, err := h.capacitySendCurrent(o)
		if err != nil {
			log.Printf("ext %s: recheck capacity notice %s: %v", r.man.ID, o.Ref, err)
			return trySendItemDeferred
		}
		if !ok {
			return failPending(extproto.DeliveryExpired, "请求已撤回或排队状态已变更")
		}
	}
	if o.Decision != nil {
		if err := h.prepareLarkCard(r, o); err != nil {
			return failPending(extproto.DeliveryFailed, err.Error())
		}
	}
	start := func() {
		o.Tries++
		o.AttemptAt = time.Now()
		h.sendAttempts.Store(o.Ref, o.AttemptAt)
	}
	if o.ReplyMode != "" && !r.man.has(capLarkInbox) {
		return failPending(extproto.DeliveryFailed, "飞书扩展版本不支持这个回复方式")
	}
	if conv.Ext == larkxID && r.man.has(capSendImages) {
		allowFiles := r.man.has(capSendFiles)
		for _, f := range o.Files {
			if f.Link != "" { // too big for an inline frame: it goes out as the hub download link
				continue
			}
			if !strings.HasPrefix(f.Mime, "image/") && !allowFiles {
				return failPending(extproto.DeliveryFailed, errLarkOtherFiles.Error())
			}
		}
	}
	if r.man.has(capSend) {
		send := extproto.Send{Contribution: r.man.Contributes.Connector.ID, Ref: o.Ref, Chat: chat, Text: o.Text, Footer: o.Footer, Kind: o.Kind, ReplyTo: o.ReplyTo, ReplyMode: o.ReplyMode}
		if o.Personal != nil {
			send.ExpectedAccount = o.Personal.Account
		}
		if o.Decision != nil && len(o.Decision.Card.Options) > 0 {
			send.Decision = &o.Decision.Card
		}
		var resultLinks, inlineLinks []string
		var inlineBytes int
		for i, f := range o.Files {
			if f.Link != "" {
				// Measured too big at enqueue time. Non-result kinds already
				// inlined the link in o.Text; results deliver it via Send.Link.
				if o.Kind == extproto.KindResult {
					resultLinks = append(resultLinks, f.Link)
				}
				continue
			}
			b, rerr := os.ReadFile(f.Path)
			if rerr != nil {
				return failPending(extproto.DeliveryFailed, "附件不见了："+f.Name)
			}
			encodedLen := base64.StdEncoding.EncodedLen(len(b))
			if inlineBytes+encodedLen > extInlineBatchMost {
				// The whole batch must stay under one protocol frame; this
				// attachment becomes a hub download link instead.
				link, lerr := h.fileLink(o.Ref, i, o.At)
				if lerr != nil {
					return failPending(extproto.DeliveryFailed, lerr.Error())
				}
				if o.Kind == extproto.KindResult {
					resultLinks = append(resultLinks, link)
				} else {
					inlineLinks = append(inlineLinks, f.Name+"："+link)
				}
				continue
			}
			inlineBytes += encodedLen
			blob := extproto.Blob{Name: f.Name, Mime: f.Mime, Data: base64.StdEncoding.EncodeToString(b)}
			if strings.HasPrefix(f.Mime, "image/") {
				send.Images = append(send.Images, blob)
			} else {
				send.Files = append(send.Files, blob)
			}
		}
		if len(resultLinks) > 0 {
			send.Link = strings.Join(resultLinks, "\n")
		}
		if len(inlineLinks) > 0 {
			// Local copy only: o.Text stays clean so a retried ref renders
			// this block once instead of stacking it per attempt. The block
			// goes before the trailing footer, which the adapter strips by
			// suffix before rendering the footer once as its own quote.
			send.Text = withBigFileLinks(send.Text, o.Footer, inlineLinks)
		}
		send.BadgeApp, o.NoBadge = h.badgeFor(conv.Ext, o.seen(len(inlineLinks) > 0))
		inFlight := h.beginOutboxSend(conv.Ext, send)
		// Runs once the outcome is saved, so a held echo finds its receipt.
		defer func() { h.endInFlightSend(inFlight, map[string]bool{o.MessageID: o.MessageID != ""}) }()
		sendCtx, cancel := context.WithTimeout(ctx, extSendWait(r.man.ID, send))
		err = r.callWithStart(sendCtx, extproto.MChannelSend, send, &res, start)
		cancel()
		if o.RenderedText = h.renderedTextOf(inFlight); err != nil && o.RenderedText != "" {
			// It may have gone out: leave the text for its echo even if the row stays pending.
			if cur, rerr := h.store.readOut(o.Ref); rerr == nil && cur != nil && cur.State == outPending {
				cur.RenderedText = o.RenderedText
				if serr := h.store.putOutIf(cur, outPending); serr != nil {
					log.Printf("ext %s: keep rendered text of %s: %v", r.man.ID, o.Ref, serr)
				}
			}
		}
	} else {
		var out extproto.ActionResult
		args := map[string]any{"chat": conv.Chat, "text": o.Text}
		if o.ReplyTo != "" {
			args["reply_to"] = o.ReplyTo
		}
		err = r.callWithStart(ctx, extproto.MActionsDo, extproto.ActionsDo{Contribution: r.man.Contributes.Connector.ID,
			Name: r.man.Contributes.Connector.SendAction, Args: args, RequestID: o.Ref}, &out, start)
		if err == nil {
			res.MessageID = sentIDOf(out.Text)
		}
	}
	if o.CapacityRequest && o.Kind == extproto.KindProgress && err != nil {
		switch {
		case extproto.IsCode(err, extproto.ErrNotReady), extproto.IsCode(err, extproto.ErrNotRunning), extproto.IsCode(err, extproto.ErrHubUnavailable):
			return trySendItemDeferred
		case unreachable(err):
			return h.retryCapacityNotice(o, err)
		}
	}
	switch {
	case err == nil && res.Deferred:
		o.State, o.Reason = extproto.DeliveryDeferred, res.Reason
	case o.ReminderEntry != "" && (err == nil && res.MessageID == "" || err != nil && !sendRefused(err)):
		// Feishu always answers a message with its ID.
		log.Printf("ext %s: send draft %s: no usable answer: %v", r.man.ID, o.Ref, err)
		o.State, o.Reason, o.DoneAt = extproto.DeliveryUncertain, errDraftUnclear.Message, time.Now()
	case o.ReminderEntry != "" && err != nil:
		o.State, o.Reason, o.DoneAt = extproto.DeliveryFailed, err.Error(), time.Now()
	case err == nil:
		o.State, o.MessageID, o.DoneAt = extproto.DeliverySent, res.MessageID, time.Now()
		o.NoBadge = cmp.Or(o.NoBadge, res.NoBadge)
		noteNoBadge(r.man.ID, o.Ref, o.NoBadge)
	case extproto.IsCode(err, extproto.ErrNotReady):
		return trySendConnectorBlocked
	case unreachable(err):
		log.Printf("ext %s: send %s: %v", r.man.ID, o.Ref, err)
		return trySendConnectorBlocked
	case extproto.IsCode(err, extproto.ErrUncertain):
		log.Printf("ext %s: send %s uncertain: %v", r.man.ID, o.Ref, err)
		o.State, o.Reason, o.DoneAt = extproto.DeliveryUncertain, err.Error(), time.Now()
	default:
		log.Printf("ext %s: send %s failed: %v", r.man.ID, o.Ref, err)
		o.State, o.Reason, o.DoneAt = extproto.DeliveryFailed, err.Error(), time.Now()
	}
	changed, saveErr := h.settleOutboxTransition(o, outPending)
	if saveErr != nil {
		// Read back on ambiguous write error so a committed transition still
		// fires its idempotent post-settlement hooks instead of stalling.
		if cur, rerr := h.store.readOut(o.Ref); rerr == nil && cur != nil && cur.State != outPending {
			h.dispatchOutboxSettled(cur)
			if cur.State == extproto.DeliverySent {
				persistedSent = true
			}
			return trySendSettled
		}
		log.Printf("ext %s: settle send %s: %v", r.man.ID, o.Ref, saveErr)
		return trySendConnectorBlocked
	}
	if changed && o.State == extproto.DeliverySent {
		persistedSent = true
	}
	return trySendSettled
}

// settleOutboxTransition persists an outbox state change and dispatches
// post-settlement hooks uniformly across every send, pre-send refusal,
// delivery receipt, and terminal uncertainty path.
func (h *extHost) settleOutboxTransition(o *OutboxItem, from ...string) (bool, error) {
	changed, err := h.settleOutboxIfChanged(o, from...)
	if err != nil || !changed {
		return false, err
	}
	h.dispatchOutboxSettled(o)
	return true, nil
}

func (h *extHost) dispatchOutboxSettled(o *OutboxItem) {
	if o == nil {
		return
	}
	h.settleDraftOut(o)
	switch o.State {
	case extproto.DeliverySent:
		h.onOutboxSent(o)
	case extproto.DeliveryFailed, extproto.DeliveryExpired, extproto.DeliveryUncertain:
		h.handleLarkProgressOutboxTerminal(o)
	}
}

// settleOutboxIfChanged persists an outbox state transition. When a manual
// human inbox reply transitions to DeliverySent, the outbox CAS update,
// ext_self_replies watermark, ext_convs timestamp, and stale-watch pruning
// commit in a single SQLite transaction so a write error or crash cannot mark
// the send as sent without persisting the watermark.
func (h *extHost) settleOutboxIfChanged(o *OutboxItem, from ...string) (bool, error) {
	if o != nil && o.AttemptAt.IsZero() {
		if started, ok := h.sendAttempts.Load(o.Ref); ok {
			o.AttemptAt = started.(time.Time)
		}
	}
	if o == nil || o.State != extproto.DeliverySent || !o.ManualHuman || o.WatchRuleID != "" || h.sp == nil || h.sp.db == nil {
		return h.store.putOutIfChanged(o, from...)
	}
	c, ok := h.store.conv(o.Conv)
	if !ok || c.ID == "" || c.Kind == chatSelf {
		return h.store.putOutIfChanged(o, from...)
	}
	boundaryAt := o.At
	if boundaryAt.IsZero() {
		boundaryAt = o.DoneAt
	}
	if boundaryAt.IsZero() {
		return h.store.putOutIfChanged(o, from...)
	}
	if h.store.db == h.sp.db {
		persistedConv, changed, err := h.sp.settleManualInboxOutboxSentLockedTx(o, c, boundaryAt, from...)
		if err != nil || !changed {
			return false, err
		}
		if persistedConv != nil {
			h.store.syncConvSelfReplyInMemory(persistedConv)
		}
		return true, nil
	}
	if err := h.sp.cancelStaleWatchesForInboxSendErr(c, o.ReplyTo, o.ReplyMode, boundaryAt); err != nil {
		return false, err
	}
	return h.store.putOutIfChanged(o, from...)
}

// onOutboxSent runs post-settlement side effects once an outbox item actually
// transitions into DeliverySent (covering immediate send, retry, and async
// delivery receipts). Manual human self-reply persistence is already committed
// atomically inside settleOutboxIfChanged.
func (h *extHost) onOutboxSent(o *OutboxItem) {
	// The reply passed the current authorization check and reached the
	// chat; only now may its feedback side effect enter chat:main.
	h.deliverOutboxFeedback(o)
	h.recordWatchReplySentIfNeeded(o)
	h.handleLarkProgressOutboxSent(o)
	sent := *o
	go h.learnConfirmShown(&sent)
}

func (h *extHost) cancelPendingWatchAutoIfSelfReplied(conv InboxConv, o *OutboxItem) (bool, error) {
	if h == nil || h.sp == nil || h.sp.db == nil || o == nil || !o.isWatchAutoReply() {
		return false, nil
	}
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if _, rule := sp.watchByIDLocked(o.WatchRuleID); rule != nil && rule.IncludeSelf {
		return false, nil
	}
	var trig *Trigger
	if o.Trigger != "" {
		var err error
		trig, err = sp.deliveryTriggerLocked(o.Trigger)
		if err != nil {
			return false, err
		}
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var replied bool
	var keys []string
	if trig != nil {
		replied, keys, err = sp.watchTriggerAutoSelfRepliedLocked(tx, o, trig)
		if err != nil {
			return false, err
		}
	} else if o.WatchMsgKey != "" {
		msgID := o.ReplyTo
		if msgID == "" {
			if idx := strings.LastIndex(o.WatchMsgKey, ":"); idx >= 0 && idx+1 < len(o.WatchMsgKey) {
				msgID = o.WatchMsgKey[idx+1:]
			}
		}
		rootID := o.WatchOriginRootID
		topic := o.WatchOriginTopic
		if conv.Kind == chatGroup && watchMsgRoot(conv.Kind, msgID, rootID, topic) == "" {
			rootID, err = lookupMsgRootIDErr(tx, o.Conv, msgID)
			if err != nil {
				return false, err
			}
		}
		msgAt := o.WatchOriginAt
		if msgAt.IsZero() {
			msgAt = o.At
		}
		replied, err = sp.isWatchMsgSelfRepliedErrLocked(tx, o.Conv, conv.Kind, msgID, rootID, topic, msgAt)
		if err != nil {
			return false, err
		}
		if replied {
			keys = []string{o.WatchMsgKey}
		}
	}
	if !replied {
		return false, nil
	}
	cancelled := *o
	cancelled.State, cancelled.Reason, cancelled.DoneAt = extproto.DeliveryFailed, errWatchSelfReplied.Error(), sp.now()
	changed, err := putOutIfChangedTx(tx, &cancelled, outPending)
	if err != nil {
		return false, err
	}
	if changed && len(keys) > 0 {
		if err := markWatchHitsSelfRepliedTx(tx, o.WatchRuleID, keys...); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	*o = cancelled
	return true, nil
}

func (h *extHost) recordWatchReplyFailedIfNeeded(o *OutboxItem) {
	if o.Trigger != "" || !o.isWatchAutoReply() || o.WatchMsgKey == "" || h.sp == nil {
		return
	}
	h.sp.recordWatchReplyFailed(o.WatchRuleID, o.WatchMsgKey, watchFixedReplyFailurePrefix, o.Reason)
}

func (h *extHost) recordWatchReplySentIfNeeded(o *OutboxItem) {
	if o.WatchRuleID == "" || o.WatchMsgKey == "" || o.WatchReplyKind == "" || h.sp == nil {
		return
	}
	if _, err := h.sp.recordWatchReplySent(o.WatchRuleID, o.WatchMsgKey, o.WatchReplyKind); err != nil {
		log.Printf("watch %s: record reply %s: %v", o.WatchRuleID, o.WatchReplyKind, err)
	}
}

func unreachable(err error) bool {
	for _, c := range []string{extproto.ErrClosed, extproto.ErrTimeout, extproto.ErrHubUnavailable, extproto.ErrNotRunning} {
		if extproto.IsCode(err, c) {
			return true
		}
	}
	return false
}

var sentIDRe = regexp.MustCompile(`[（(]([^）)]+)[）)]`)

// sentIDOf reads the message id out of an action's answer, "已发出（123）。".
func sentIDOf(text string) string {
	if m := sentIDRe.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// retrySends preserves send order within each binding. A disconnected bot
// cannot block the other bots managed by the same extension, and a watch
// auto-reply whose self-reply guard check hits a transient DB error stays
// pending without blocking ordinary sends on the same healthy connector.
func (h *extHost) retrySends(r *extRun) {
	h.retryPendingSends(r)
	if r.man.ID == larkxID {
		h.flushLarkProgressReceipts(r)
		h.flushLarkProgressRecalls(r)
	}
}

func (h *extHost) retryPendingSends(r *extRun) {
	blocked := make(map[string]bool)
	blockedAutoConv := make(map[string]bool)
	multi := r.man.ID == larkBotID && r.man.has(capMultiBot)
	for _, o := range h.store.pendingOutsFor(r.man.ID) {
		binding, _, _ := strings.Cut(o.Conv, "/")
		isolated := multi || o.Personal != nil
		if isolated && blocked[binding] {
			continue
		}
		if o.isWatchAutoReply() && blockedAutoConv[o.Conv] {
			continue
		}
		if o.ReminderEntry != "" {
			if h.sp == nil || !h.sp.sendingDraft(o.ReminderEntry) {
				h.settleQueuedDraft(o, extproto.DeliveryUncertain, errDraftUnclear.Message)
			}
			continue // the request that claimed it sends it
		}
		switch h.trySendOne(r, o) {
		case trySendSettled:
		case trySendItemDeferred:
			if o.isWatchAutoReply() {
				blockedAutoConv[o.Conv] = true
			}
		case trySendConnectorBlocked:
			if !isolated || !r.running() {
				return
			}
			blocked[binding] = true
		}
	}
}
