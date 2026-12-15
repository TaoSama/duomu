package collie

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"
)

// fileIncoming commits the message, conversation and any resulting trigger
// together. The scheduler and the inbox see the new state only after commit.
func (h *extHost) fileIncoming(m *ExtManifest, in incomingMsg) (InboxConv, *Trigger, error) {
	reqAlias, aliasWord, aliasRest := h.resolveConvAlias(m, in)

	sp, store := h.sp, h.store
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
		kbEvent *IngressEvent
	)
	defer func() {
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
		in.Text = recalledFallbackText
		in.Preview = recalledFallbackText
		in.View = plainRecalledView()
	}
	if in.Updated {
		if in.ID != "" && store.isRecalledLocked(id, in.ID) && (in.View == nil || in.View.Kind != "recalled") {
			return InboxConv{}, nil, nil
		}
		if in.View != nil && in.View.Kind == "recalled" && in.ID != "" {
			var err error
			pendingMaybe, err = store.recordRecalledLocked(id, in.ID, in.At, in.SenderName, in.fromYou())
			if err != nil {
				return InboxConv{}, nil, fmt.Errorf("record recalled message: %w", err)
			}
			return InboxConv{}, nil, nil
		}
		if prev != nil && prev.On {
			if err := store.updateMsgViewLocked(id, in.ID, in.Text, in.View); err != nil {
				return InboxConv{}, nil, fmt.Errorf("update message: %w", err)
			}
		}
		return InboxConv{}, nil, nil
	}
	if in.ID != "" && store.isRecalledLocked(id, in.ID) {
		in.Text = recalledFallbackText
		in.Preview = recalledFallbackText
		in.View = plainRecalledView()
		in.Images = nil
		in.Files = nil
		in.Quote = ""
		in.Context = nil
		in.AtMe = false
		in.Mention = false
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
	ours := false
	if in.Mine && (keep || sp.hasIncludeSelfWatchLocked(now)) {
		var err error
		ours, err = h.ours(id, in.ID, in.Text, h.footerLocked())
		if err != nil {
			return InboxConv{}, nil, fmt.Errorf("check sent messages: %w", err)
		}
		if keep {
			keep = !ours // Collie's own answer is already shown as sent.
		}
	}

	var text, larkText string
	if keep && !deferToBot && (c.Ext != larkBotID || triggered) {
		if request, ok := in.triggerRequest(m, c, request, triggered, otherWake); ok {
			var err error
			text, err = h.requestText(m, c, in, request)
			if err != nil {
				return InboxConv{}, nil, fmt.Errorf("read conversation context: %w", err)
			}
			larkText = request
		}
	}

	var larkReq *larkRequest
	if isLarkExtension(c.Ext) {
		larkReq = newLarkRequest(c, in)
		if c.Ext == larkxID {
			larkReq.OtherTrigger = otherWake
		}
		if c.Ext == larkBotID {
			larkReq.Sender = in.Sender
			larkReq.BindingEpoch = in.BindingEpoch
		}
	}

	prevSeq := sp.st.Seq
	// Resolve classifier gates before opening the transaction: hook lookup
	// takes extension/provider locks whose holders may need this DB connection.
	semanticGates := sp.semanticGatesLocked()
	committed := false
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
		added, err := putInboxMsg(tx, InboxMsg{ID: in.ID, Conv: id, At: in.At, Sender: in.Sender, SenderName: in.SenderName, Avatar: in.SenderAvatar, Mine: in.fromYou(), AtMe: in.AtMe, Text: in.Text, View: in.View})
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
			if larkReq != nil {
				reqCopy := *larkReq
				t.LarkRequest = &reqCopy
				t.LarkText = larkText
				t.LarkImages = slices.Clone(in.Images)
				t.LarkFiles = slices.Clone(in.Files)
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
			sp.stageTriggerThreadLocked(stagedThreads, t, th)
			if err := writeStateSeq(tx, sp.st.Seq); err != nil {
				return InboxConv{}, nil, fmt.Errorf("save message trigger seq: %w", err)
			}
			if err := writeTrigger(tx, t); err != nil {
				return InboxConv{}, nil, fmt.Errorf("save message trigger: %w", err)
			}
		}
	}
	if err := putInboxConv(tx, &c); err != nil {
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
	watchWake, watchNotify, watchSem = sp.applyIngressEvalLocked(watchRes, stagedThreads)
	return c, t, nil
}
