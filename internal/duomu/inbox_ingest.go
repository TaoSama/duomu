package duomu

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// fileIncoming commits the message, conversation and any resulting trigger
// together. The scheduler and the inbox see the new state only after commit.
func (h *extHost) fileIncoming(m *ExtManifest, in incomingMsg) (InboxConv, *Trigger, error) {
	if held, err := h.holdActionEchoIfInFlight(m, in); err != nil {
		return InboxConv{}, nil, err
	} else if held {
		return InboxConv{}, nil, nil
	}
	if m.ID == larkxID && in.LarkMessage.QuotedID == "" && in.LarkMessage.ReplyQuote != nil {
		in.LarkMessage.QuotedID = in.LarkMessage.ReplyQuote.MessageID
	}
	reqAlias, aliasWord, aliasRest := h.resolveConvAlias(m, in)

	sp, store := h.sp, h.store
	epoch := h.leaseEpoch()
	var (
		watchWake, watchNotify bool
		watchSem               []watchSemanticDispatch
		// pendingMaybe / withTrigger route the Feishu pending SSE update through
		// the signature-aware notifyPending path after the locks release, so a
		// fileIncoming change can never leave lastPendingSig stale.
		pendingMaybe bool
		withTrigger  bool
		// kbEvent is parked for the knowledge-base pipeline after commit; a KB
		// failure can never touch this transaction or its in-memory publish.
		kbEvent            *IngressEvent
		prefetchTriggerIDs []string
		savedUploads       []string
		attachmentsKept    bool
		committed          bool
	)
	defer func() {
		if !committed || !attachmentsKept {
			for _, p := range savedUploads {
				_ = os.Remove(p)
			}
		}
		for _, trigID := range prefetchTriggerIDs {
			go sp.prefetchTriggerMedia(trigID)
		}
		sp.dispatchIngressPostUnlock(watchWake, watchNotify, watchSem)
		if kbEvent != nil {
			sp.kbEnqueueFromIngress(*kbEvent)
		}
		if !pendingMaybe {
			return
		}
		if withTrigger {
			// sp.changed() already pushed this frame; invalidate the cached
			// signature so the next pending transition is not deduplicated away.
			h.lastPendingSig.Store("")
		} else {
			h.notifyPendingChanged()
		}
	}()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	store.mu.Lock()
	defer store.mu.Unlock()

	id := convID(m.ID, in.Chat)
	prev := store.convs[id]
	var prevSnapshot *InboxConv
	if prev != nil {
		cp := *prev
		prevSnapshot = &cp
	}
	if m.ID == larkBotID && prev != nil && prev.Kind != "" && in.ChatKind != "" && in.ChatKind != prev.Kind {
		return InboxConv{}, nil, nil
	}
	if in.View != nil && in.View.Kind == "recalled" {
		if err := store.recordRecalledLocked(id, in); err != nil {
			return InboxConv{}, nil, fmt.Errorf("record recalled message: %w", err)
		}
		return InboxConv{}, nil, nil
	}
	recalled, recallErr := store.isMsgRecalledLocked(id, in.ID)
	if recallErr != nil {
		return InboxConv{}, nil, fmt.Errorf("check recalled message: %w", recallErr)
	}
	if recalled {
		return InboxConv{}, nil, nil
	}
	if in.Updated {
		if prev != nil {
			if err := store.updateIncomingLocked(id, in); err != nil {
				return InboxConv{}, nil, fmt.Errorf("update message: %w", err)
			}
		}
		return InboxConv{}, nil, nil
	}
	c := inboxConversation(m, in, prev)
	// The switch is about other people's messages: your own trigger word
	// works in any conversation, as does a directed other-trigger word.
	request, triggered, otherWake := in.requestWithSettings(m.ID, sp.st.Settings)
	deferToBot := false
	if c.Ext == larkxID && c.Kind == chatGroup {
		bot := h.setting(larkBotID)
		// A redelivery of an event from coexistence keeps its original routing
		// even after the bot stops, including events from closed inbox chats.
		coexist := bot.Enabled || in.At.Before(bot.EnabledAt)
		deferToBot = coexist && (in.OtherMention == nil || *in.OtherMention ||
			(!in.fromYou() && (in.HumanSender == nil || !*in.HumanSender)))
	}
	if deferToBot {
		triggered = false
		otherWake = false
	}
	dedicated := c.Handler == handlerAgent
	botAllowed := true
	botDedicated := false
	if c.Ext == larkBotID {
		set := h.setting(larkBotID)
		route := h.larkBotRoute(c, set)
		dedicated = route.agent
		botDedicated = route.agent
		botAllowed = h.larkBotRequestAllowed(c, in, set, route)
		if !botAllowed {
			triggered = false
		}
	}
	if c.Handler == handlerAgent && triggered && reqAlias != "" && (!otherWake || c.AllowDangerous) {
		if w, _ := splitFirstWord(request); w == aliasWord {
			request = aliasRest
		} else {
			reqAlias = ""
		}
	} else {
		reqAlias = ""
	}
	topic := ""
	if c.Kind == chatGroup {
		topic = in.Topic // a group topic with its own agent; a direct chat is one conversation
	}
	now := sp.now()
	keep := c.On || ((in.fromYou() || otherWake) && triggered)
	isOurs := sync.OnceValues(func() (bool, error) {
		ours, err := h.oursAt(id, in.ID, in.Text, h.footerLocked(), in.At)
		if err != nil {
			return false, fmt.Errorf("check sent messages: %w", err)
		}
		return ours, nil
	})
	ours := false
	if isSelfActionEchoCandidate(c.Ext, in) && (keep || sp.hasIncludeSelfWatchLocked(now)) {
		var err error
		if ours, err = isOurs(); err != nil {
			return InboxConv{}, nil, err
		}
		if keep {
			keep = !ours // Duomu's own answer is already shown as sent.
		}
	}
	manualSelfReply := false
	if in.Live && in.fromYou() && c.Ext != larkBotID && c.Kind != chatSelf && !in.AtMe && !in.Mention && !triggered {
		selfEcho, err := isOurs()
		if err != nil {
			return InboxConv{}, nil, err
		}
		manualSelfReply = !selfEcho
	}

	var larkReq *larkRequest
	if isLarkExtension(c.Ext) {
		larkReq = newLarkRequest(c, in)
		if c.Ext == larkxID {
			larkReq.OtherTrigger = otherWake
			// Without a sender nobody is looked up: the request stays public.
			if otherWake && !in.NotPerson && h.departments.asked(in.SentAt) && (in.HumanSender == nil || *in.HumanSender) {
				larkReq.Sender = in.Sender
			}
		}
		if c.Ext == larkBotID {
			larkReq.Sender = in.Sender
			larkReq.BindingEpoch = in.BindingEpoch
		}
	}

	var reqStr string
	var requestCandidate bool
	if keep && !deferToBot && (c.Ext != larkBotID || triggered) {
		reqStr, requestCandidate = in.triggerRequest(m, c, request, triggered, otherWake)
	}
	if len(in.rawImages) > 0 || len(in.rawFiles) > 0 {
		needSave := requestCandidate
		if !needSave && c.Ext == larkxID {
			probeEv := buildIngressEvent(c, in, topic, ours, botAllowed, botDedicated, larkReq)
			needSave = sp.mayMatchIngressWatchLocked(probeEv, now)
		}
		if needSave {
			saved, err := materializeIncomingBlobs(c.Ext, &in)
			savedUploads = append(savedUploads, saved...)
			if err != nil {
				return InboxConv{}, nil, err
			}
		}
	}

	var text, larkText string
	var ctxWin ContextWindow
	if requestCandidate {
		var err error
		text, ctxWin, err = h.requestTextWithPolicy(m, c, in, reqStr, larkReq)
		if err != nil {
			return InboxConv{}, nil, fmt.Errorf("read conversation context: %w", err)
		}
		larkText = reqStr
	}

	ask := c.askOf(topic)
	pendingConfirms := ask.Confirms
	quoted := in.LarkMessage.QuotedID
	ownerSpoke := (len(pendingConfirms) > 0 || ask.running() || ask.quotedConfirmState(quoted) != "") && larkReq != nil && larkReq.Actor == larkOwner
	if ownerSpoke {
		echo, err := isOurs()
		if err != nil {
			return InboxConv{}, nil, err
		}
		ownerSpoke = !echo
	}
	receipts := h.ownerSaw(pendingConfirms, in.SentAt, quoted)
	if ownerSpoke && quoted == "" {
		h.learnConfirmsShown(pendingConfirms)
	}
	stops := ownerSpoke && ownerStops(cmp.Or(request, in.Text))
	var goesOn map[string]bool
	if ownerSpoke && in.agreesPlainly(reqStr) {
		goesOn = h.confirmsGoOnLocked(pendingConfirms)
	}
	prevSeq := sp.st.Seq
	// Resolve classifier gates before opening the transaction: hook lookup
	// takes extension/provider locks whose holders may need this DB connection.
	semanticGates := sp.semanticGatesLocked()
	var kbPlacement *kbPlacement
	var kbIngressEnabled bool
	var kbSourceRules kbRules
	if sp.s != nil {
		kbPlacement = sp.s.kbPlacement
	}
	if kbPlacement != nil {
		kbIngressEnabled = sp.kb.currentSettings().Enabled
		kbSourceRules = sp.kb.currentRules()
	}
	tx, err := store.db.Begin()
	if err != nil {
		return InboxConv{}, nil, err
	}
	defer func() {
		if !committed {
			sp.st.Seq = prevSeq
		}
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			log.Printf("ext: roll back incoming message: %v", err)
		}
	}()
	if keep {
		added, err := putInboxMsg(tx, InboxMsg{ID: in.ID, Conv: id, At: in.At, Sender: in.Sender, SenderName: in.SenderName, Avatar: in.SenderAvatar, Mine: in.fromYou(), AtMe: in.AtMe, Text: in.Text, View: in.View, LarkMessage: in.LarkMessage})
		if err != nil {
			return InboxConv{}, nil, fmt.Errorf("save message: %w", err)
		}
		if !added {
			return InboxConv{}, nil, nil // already committed
		}
		if err := trimInboxMsgs(tx, id); err != nil {
			return InboxConv{}, nil, fmt.Errorf("trim messages: %w", err)
		}
	}

	stagedThreads := map[string]*Thread{}
	legacyCandidate := text != ""
	ev := buildIngressEvent(c, in, topic, ours, botAllowed, botDedicated, larkReq)
	var selfCancel *selfReplyCancelResult
	if manualSelfReply {
		selfScopes := selfReplyScopesForIngress(tx, c, in)
		for _, sc := range selfScopes {
			c.recordSelfReply(sc, in.At)
		}
		selfCancel, err = sp.cancelStaleWatchesForSelfReplyTx(tx, ev, selfScopes, now)
		if err != nil {
			return InboxConv{}, nil, fmt.Errorf("cancel stale watches after self reply: %w", err)
		}
	}
	watchRes, err := sp.evalIngressInTxLocked(tx, ev, now, legacyCandidate, stagedThreads, semanticGates)
	if err != nil {
		return InboxConv{}, nil, fmt.Errorf("evaluate ingress watches: %w", err)
	}

	var t *Trigger
	// A self @-mention with asynchronous semantic rules pending keeps its fully
	// formed legacy wake durable but held (the router skips non-queued triggers)
	// until the verdicts land; resolveHeldSelfMentionLocked then releases the same
	// trigger unchanged or revokes it. A purely synchronous takeover (notify
	// fallback with no async rule) suppresses the legacy wake entirely.
	selfMention := watchRes.selfMention
	holdLegacy := selfMention != nil && selfMention.asyncPending > 0
	syncTakeover := selfMention != nil && selfMention.asyncPending == 0 // implies syncTakenOver
	if legacyCandidate && !watchRes.suppressLegacy && !syncTakeover {
		// The message is a genuine admitted request whether its wake is queued or
		// briefly held, so its conversation state mirrors the ordinary legacy path.
		c.setAsk(topic, func(a *ConvAsk) { a.AskMsg, a.AskAt, a.AskBy = in.ID, time.Now(), in.SenderName })
		c.Handed = in.At
		c.markRead()
		from := in.SenderName
		if in.fromYou() {
			from = "you"
		} else if isLarkExtension(c.Ext) && from == "you" {
			from = "" // "you" in source policies means the authenticated account
		}
		var th *Thread
		t, th = sp.prepareTriggerLocked("ext:"+c.Ext, c.threadOf(topic), from, text, "ext:"+c.ID+":"+in.ID, "", in.ID)
		if t != nil {
			applyTriggerContextWindow(t, &ctxWin)
			if ownerSpoke && t.Status != "ignored" {
				c.setAsk(topic, func(a *ConvAsk) {
					t.OwnerApproved, t.PromptNote = a.settleOwnerConfirms(in.agreesPlainly(reqStr), stops, quoted, in.ID, in.Text, now, receipts, store, m)
				})
				ownerSpoke = false
			}
			if larkReq != nil {
				reqCopy := *larkReq
				t.LarkRequest = &reqCopy
				t.LarkText = larkText
				if t.Status != "ignored" {
					t.LarkImages = slices.Clone(in.Images)
					t.LarkFiles = slices.Clone(in.Files)
					t.LarkMediaRefs = slices.Clone(in.MediaRefs)
				}
			}
			t.Alias = reqAlias
			h.prepareConvDeliveryLocked(c, topic, t, dedicated)
			// Every routed legacy wake owes one "working" hint. The flag is durable
			// and cleared only by the single flusher (on release or connector-ready),
			// so ordinary and held wakes share one exactly-once hint path.
			if t.Status != "ignored" {
				t.PendingWorking = true
			}
			if holdLegacy && t.Status == "queued" {
				// Park the complete legacy wake; it is released or revoked once
				// every matched semantic rule has reported its verdict.
				t.Status = triggerStatusHeld
				selfMention.triggerID = t.ID
			}
			if !holdLegacy && t.Status == "queued" && len(t.OwnerApproved) > 0 {
				afterHub, afterAssistant := sp.runsAfterLocked(t.Thread, c.askOf(topic), t.OwnerApproved)
				direct := !afterAssistant && runsDirectly(t.OwnerApproved)
				if direct || afterHub {
					t.Status, t.OwnerDirect, t.OwnerAfter, t.OwnerEpoch = triggerStatusHeld, true, !direct, epoch
					t.OwnerGoesOn = slices.ContainsFunc(t.OwnerApproved, func(c ownerConfirm) bool { return goesOn[c.ID] })
				}
			}
			sp.stageTriggerThreadLocked(stagedThreads, t, th)
			if err := writeStateSeq(tx, sp.st.Seq); err != nil {
				return InboxConv{}, nil, fmt.Errorf("save message trigger seq: %w", err)
			}
			if err := writeTrigger(tx, t); err != nil {
				return InboxConv{}, nil, fmt.Errorf("save message trigger: %w", err)
			}
		}
	}
	if ownerSpoke { // not a request, so it agrees to nothing
		c.setAsk(topic, func(a *ConvAsk) { a.settleOwnerConfirms(false, stops, quoted, in.ID, in.Text, now, receipts, store, m) })
	}
	if err := store.putConvTxLocked(tx, &c); err != nil {
		return InboxConv{}, nil, fmt.Errorf("save conversation: %w", err)
	}
	if err := persistStagedThreads(tx, stagedThreads); err != nil {
		return InboxConv{}, nil, fmt.Errorf("save trigger threads: %w", err)
	}
	if kbIngressEnabled {
		near, err := kbReadNearMine(tx, ev.ConvID, kbSourceRules.ChatRules[kbRuleMine].Context)
		if err != nil {
			return InboxConv{}, nil, fmt.Errorf("stage knowledge-base source window: %w", err)
		}
		if err := kbPlacement.stageIngress(tx, kbIngressEvent(ev, !ev.FromYou && near), kbSourceRules); err != nil {
			kbPlacement.log("stage source", err)
			return InboxConv{}, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return InboxConv{}, nil, err
	}
	committed = true
	keptTrigger := t != nil && t.Status != "ignored"
	var keptWatchTrigger bool
	for _, wt := range watchRes.triggers {
		if wt != nil && wt.Status != "ignored" {
			keptWatchTrigger = true
			if len(wt.LarkMediaRefs) > 0 {
				prefetchTriggerIDs = append(prefetchTriggerIDs, wt.ID)
			}
		}
	}
	attachmentsKept = keptTrigger || keptWatchTrigger || len(watchRes.semantic) > 0
	if keptTrigger && len(t.LarkMediaRefs) > 0 {
		prefetchTriggerIDs = append(prefetchTriggerIDs, t.ID)
	}
	if kbPlacement == nil {
		kbEvent = &ev
	}
	store.convs[id] = &c
	// differs alone decides the SSE update: a candidate turning muted/folded
	// (candidate now false) still needs a frame to leave the pending bar.
	pendingMaybe = larkPendingMaybeDiffers(prevSnapshot, &c)
	if t != nil {
		sp.st.Triggers = append(sp.st.Triggers, t)
		sp.changed()
		withTrigger = true
	}
	sp.applySelfReplyCancelLocked(selfCancel)
	watchWake, watchNotify, watchSem = sp.applyIngressEvalLocked(watchRes, stagedThreads)
	if !keptTrigger && !keptWatchTrigger && len(watchSem) > 0 && len(savedUploads) > 0 {
		// Inline attachments were materialized only for async semantic rules;
		// hand ownership to the semantic batch so all-skip cleans them up.
		watchSem[0].ephemeralUploads = slices.Clone(savedUploads)
	}
	return c, t, nil
}

// materializeIncomingBlobs persists inline channel.receive attachments into
// hub uploads only after fileIncoming confirms a trigger or watch rule needs
// them. Returned paths are tracked by the caller so rollback or duplicate
// delivery never leaves orphan files behind.
func materializeIncomingBlobs(extID string, in *incomingMsg) ([]string, error) {
	var saved []string
	if extID == larkxID {
		for _, b := range in.rawImages {
			p, err := saveBlob(b)
			if err != nil {
				log.Printf("larkx: save incoming image: %v", err)
				in.Unsupported = append(in.Unsupported, "图片（没能保存）")
				continue
			}
			in.Images = append(in.Images, p)
			saved = append(saved, p)
		}
		for _, b := range in.rawFiles {
			p, err := saveBlob(b)
			if err != nil {
				log.Printf("larkx: save incoming file: %v", err)
				if name := strings.TrimSpace(b.Name); name != "" {
					in.Unsupported = append(in.Unsupported, "文件 "+name+"（没能保存）")
				} else {
					in.Unsupported = append(in.Unsupported, "文件（没能保存）")
				}
				continue
			}
			in.Files = append(in.Files, p)
			saved = append(saved, p)
		}
		in.rawImages, in.rawFiles = nil, nil
		return saved, nil
	}
	for _, b := range append(append([]extproto.Blob(nil), in.rawImages...), in.rawFiles...) {
		p, err := saveBlob(b)
		if err != nil {
			return saved, extproto.Errorf(extproto.ErrInternal, "saving an attachment: %v", err)
		}
		in.Files = append(in.Files, p)
		saved = append(saved, p)
	}
	in.rawImages, in.rawFiles = nil, nil
	return saved, nil
}
