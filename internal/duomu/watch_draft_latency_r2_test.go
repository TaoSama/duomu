package duomu

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func attachFakeLarkxPeer(t *testing.T, h *extHost, fn func(method string, raw json.RawMessage) (any, error)) (*ExtManifest, *extRun) {
	t.Helper()
	m := fakeManifest(larkxID, "archive")
	m.Contributes.Connector.Capabilities = []string{"status", "login", "archive", capSend, capLarkInbox}
	r := &extRun{h: h, man: m, proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
	client, server := net.Pipe()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	r.peer = extproto.NewPeer(client, client, "h", nil, nil)
	remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		return fn(method, raw)
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = r
	h.mu.Unlock()
	return m, r
}

// P1-1: Inbox manual reply must only cancel watches once the outbox item
// actually settles as DeliverySent (covering immediate send, retry, and async
// delivery receipt), using the send submission timestamp so messages arriving
// while the send RPC is in flight are not cancelled.
func TestWatchSelfReplyInboxPendingAndFailedDoNotCancelUntilSent(t *testing.T) {
	t.Run("pending and deferred do not cancel until confirmed DeliverySent", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
		now := base
		sp.nowFn = func() time.Time { return now }

		var sendMode atomic.Int32 // 0=not_ready, 1=deferred, 2=failed
		m, r := attachFakeLarkxPeer(t, h, func(method string, raw json.RawMessage) (any, error) {
			if method == extproto.MChannelSend {
				switch sendMode.Load() {
				case 0:
					return nil, extproto.Errorf(extproto.ErrNotReady, "reconnecting")
				case 1:
					return extproto.SendResult{Deferred: true, Reason: "queued remotely"}, nil
				default:
					return nil, extproto.Errorf(extproto.ErrCannotSend, "rejected")
				}
			}
			return nil, nil
		})

		if _, _, err := h.fileIncoming(m, incomingMsg{
			Chat: "oc_pending_dm", ChatName: "Alice", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "你好", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "拼车咨询",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":  watchFilterModeExact,
				"filter_exact": "集合地点",
				"exec_mode":    watchExecModeLLM,
				"llm_prompt":   "起草回复",
				"reply_mode":   watchReplyModeApproval,
			},
			WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := convID(larkxID, "oc_pending_dm")
		ev := IngressEvent{
			Channel: larkxID, ConvID: conv, Chat: "oc_pending_dm", ChatName: "Alice", ChatKind: watchScopeDM,
			Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
			Sender: "ou_alice", SenderName: "Alice", Text: "集合地点", Live: true, At: now,
			InboxHref: "#/inbox/larkx/oc_pending_dm", LarkReq: &larkRequest{Actor: larkMember},
		}
		finishWatchBatchTestEvent(t, sp, rule.ID, ev)
		now = base.Add(4 * time.Second)
		if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
			t.Fatalf("flush m1: n=%d err=%v", n, err)
		}
		trig := watchRuleTriggers(sp, rule.ID)[0]

		// Human sends via inbox UI while connector returns ErrNotReady (stays pending).
		now = base.Add(6 * time.Second)
		c, _ := h.store.conv(conv)
		out, err := h.sendInboxReply(c, "东门集合", false, runInfo{}, nil, "", "")
		if err != nil {
			t.Fatalf("sendInboxReply: %v", err)
		}
		if out.State != outPending {
			t.Fatalf("outbox state = %q, want pending", out.State)
		}
		sp.mu.Lock()
		stPending := trig.Status
		sp.mu.Unlock()
		if stPending != "queued" {
			t.Fatalf("pending outbox prematurely cancelled trigger: status=%q, want queued", stPending)
		}

		// Retry transitions to deferred: still not sent, must NOT cancel trigger.
		sendMode.Store(1)
		h.retrySends(r)
		if cur := h.store.out(out.Ref); cur == nil || cur.State != extproto.DeliveryDeferred {
			t.Fatalf("outbox after deferred retry = %+v", cur)
		}
		sp.mu.Lock()
		stDeferred := trig.Status
		sp.mu.Unlock()
		if stDeferred != "queued" {
			t.Fatalf("deferred outbox prematurely cancelled trigger: status=%q, want queued", stDeferred)
		}

		// New message arrives at T+8s (after out.At=T+6s) before async delivery receipt.
		now = base.Add(8 * time.Second)
		ev2 := ev
		ev2.MsgID, ev2.MsgKey, ev2.At = "m2", conv+":m2", now
		finishWatchBatchTestEvent(t, sp, rule.ID, ev2)

		// Async delivery receipt confirms DeliverySent at T+10s.
		now = base.Add(10 * time.Second)
		if err := h.delivered(r, extproto.Delivery{Ref: out.Ref, State: extproto.DeliverySent, MessageID: "msg_remote_1"}); err != nil {
			t.Fatalf("delivered: %v", err)
		}

		// Trigger for m1 (At=T+0 <= out.At=T+6s) MUST now be cancelled.
		sp.mu.Lock()
		stSent := trig.Status
		sp.mu.Unlock()
		if stSent != "ignored" {
			t.Fatalf("trigger for m1 after confirmed DeliverySent = %q, want ignored", stSent)
		}
		// Batch for m2 (At=T+8s > out.At=T+6s) MUST NOT be cancelled.
		now = base.Add(15 * time.Second)
		if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
			t.Fatalf("m2 arriving after out.At was wrongly cancelled: n=%d err=%v", n, err)
		}
	})
}

// P1-2: Rootless group messages in the same quiet batch must be scoped and
// pruned per item (by root/quote target or true chat-level reply), never
// deciding the whole batch solely from its last item.
func TestWatchSelfReplyGroupTopicsAndQuotePrecision(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	larkM, _ := attachFakeLarkxPeer(t, h, func(method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSend {
			return extproto.SendResult{MessageID: "msg_sent_inbox"}, nil
		}
		return nil, nil
	})

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_group_topics", ChatName: "车队群", ChatKind: chatGroup,
		ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "开群", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "群拼车问答",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeAllGroups}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "几点出发\n带雪板吗",
			"exec_mode":    watchExecModeLLM,
			"llm_prompt":   "起草群回复",
			"reply_mode":   watchReplyModeApproval,
		},
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "5s", MaxWait: "15s"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	conv := convID(larkxID, "oc_group_topics")
	mkRootless := func(id, text string, at time.Time) IngressEvent {
		// Mirrors extensions/larkx/pkg/adapter/lark.py:723: rootless group msg has Topic=id, RootID="".
		return IngressEvent{
			Channel: larkxID, ConvID: conv, Chat: "oc_group_topics", ChatName: "车队群", ChatKind: chatGroup,
			Topic: id, RootID: "", Thread: extThreadPrefix + conv + extTopicSep + id,
			MsgID: id, MsgKey: conv + ":" + id,
			Sender: "ou_alice", SenderName: "Alice", Text: text, Live: true, At: at,
			InboxHref: "#/inbox/larkx/oc_group_topics/" + id, LarkReq: &larkRequest{Actor: larkMember},
		}
	}

	// Subcase 1: Reply to earlier rootless item A; A must be pruned while B flushes alone.
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mA", "几点出发", now))
	now = base.Add(time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mB", "带雪板吗", now))

	now = base.Add(2 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_group_topics", ChatName: "车队群", ChatKind: chatGroup,
		ID: "m_reply_A", Sender: "ou_me", SenderName: "我", Owner: true,
		Topic: "mA", RootID: "mA", Text: "明天七点半", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	now = base.Add(8 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush after replying to A: n=%d err=%v", n, err)
	}
	trigs := watchRuleTriggers(sp, rule.ID)
	if len(trigs) != 1 {
		t.Fatalf("want 1 trigger for remaining B, got %d", len(trigs))
	}
	if len(trigs[0].WatchBatchMsgs) != 1 || trigs[0].WatchBatchMsgs[0].MsgKey != conv+":mB" {
		t.Fatalf("trigger batch msgs = %+v, want only mB (A must be pruned)", trigs[0].WatchBatchMsgs)
	}

	// Subcase 2: Reply to latest rootless item D via quote; D must be pruned while earlier C is preserved.
	now = base.Add(20 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mC", "几点出发", now))
	now = base.Add(21 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mD", "带雪板吗", now))

	now = base.Add(22 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_group_topics", ChatName: "车队群", ChatKind: chatGroup,
		ID: "m_reply_D", Sender: "ou_me", SenderName: "我", Owner: true,
		Topic: "m_reply_D", RootID: "",
		LarkMessage: extproto.LarkMessage{ReplyQuote: &extproto.LarkReplyQuote{MessageID: "mD", Summary: "带雪板吗"}},
		Text:        "可以带", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	now = base.Add(30 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush after replying to latest D should keep C: n=%d err=%v", n, err)
	}
	trigs = watchRuleTriggers(sp, rule.ID)
	last := trigs[len(trigs)-1]
	if len(last.WatchBatchMsgs) != 1 || last.WatchBatchMsgs[0].MsgKey != conv+":mC" {
		t.Fatalf("trigger batch msgs after replying to latest D = %+v, want only mC", last.WatchBatchMsgs)
	}

	// Subcase 3: Already-queued multi-item trigger [mE, mF]; human replies to mE -> mE pruned,
	// mF remains draftable while drafting for mE is rejected.
	now = base.Add(40 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mE", "几点出发", now))
	now = base.Add(41 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mF", "带雪板吗", now))
	now = base.Add(48 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush [mE, mF]: n=%d err=%v", n, err)
	}
	trigs = watchRuleTriggers(sp, rule.ID)
	efTrig := trigs[len(trigs)-1]
	if len(efTrig.WatchBatchMsgs) != 2 {
		t.Fatalf("want 2 items in efTrig, got %d", len(efTrig.WatchBatchMsgs))
	}
	now = base.Add(50 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_group_topics", ChatName: "车队群", ChatKind: chatGroup,
		ID: "m_reply_E", Sender: "ou_me", SenderName: "我", Owner: true,
		Topic: "mE", RootID: "mE", Text: "八点", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	efStatus := efTrig.Status
	efMsgs := slices.Clone(efTrig.WatchBatchMsgs)
	sp.mu.Unlock()
	if efStatus != "queued" || len(efMsgs) != 1 || efMsgs[0].MsgKey != conv+":mF" {
		t.Fatalf("queued trigger after replying to mE: status=%q msgs=%+v, want queued with only mF", efStatus, efMsgs)
	}
	// Drafting for replied mE must be refused, while drafting for unreplied mF must succeed.
	remE := &inboxReminder{
		Href: "#/inbox/larkx/oc_group_topics/mE", Draft: "八点",
		WatchRuleID: efTrig.WatchRuleID, WatchMsgKey: conv + ":mE", WatchBatchID: efTrig.WatchBatchID,
	}
	if _, _, err := sp.replyWithAutoPick(mainThread, "草稿E", efTrig.ID, nil, false, remE, nil, "", "", "", nil); err == nil || !watchReplyRefused(err) {
		t.Fatalf("draft for already-replied mE should be refused, got err=%v", err)
	}
	remF := &inboxReminder{
		Href: "#/inbox/larkx/oc_group_topics/mF", Draft: "可以带雪板",
		WatchRuleID: efTrig.WatchRuleID, WatchMsgKey: conv + ":mF", WatchBatchID: efTrig.WatchBatchID,
	}
	if _, _, err := sp.replyWithAutoPick(mainThread, "草稿F", efTrig.ID, nil, false, remF, nil, "", "", "", nil); err != nil {
		t.Fatalf("draft for unreplied mF should succeed, got err=%v", err)
	}

	// Subcase 4: Inbox reply with replyTo/replyMode="comment" only cancels targeted mG, keeping mH.
	now = base.Add(60 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mG", "几点出发", now))
	now = base.Add(61 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, mkRootless("mH", "带雪板吗", now))
	now = base.Add(62 * time.Second)
	c, _ := h.store.conv(conv)
	if out, err := h.sendInboxReply(c, "评论回复G", false, runInfo{}, nil, "mG", "comment"); err != nil || out.State != extproto.DeliverySent {
		t.Fatalf("sendInboxReply comment: out=%+v err=%v", out, err)
	}
	now = base.Add(70 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush after inbox comment on mG should keep mH: n=%d err=%v", n, err)
	}
	trigs = watchRuleTriggers(sp, rule.ID)
	ghTrig := trigs[len(trigs)-1]
	if len(ghTrig.WatchBatchMsgs) != 1 || ghTrig.WatchBatchMsgs[0].MsgKey != conv+":mH" {
		t.Fatalf("inbox comment on mG should prune only mG and keep mH, got %+v", ghTrig.WatchBatchMsgs)
	}
}

// P1-3: A prior failed outbox send with identical text must not make a later
// manual human reply look like a Duomu echo; and non-manual mine rows in
// ext_msgs (e.g. triggered /ai commands or archived history) must not count
// as manual self-replies.
func TestWatchSelfReplyFailedOutboxNotEchoAndNonLiveIgnored(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_echo_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "在吗", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	conv := convID(larkxID, "oc_echo_dm")

	// Previous failed send with text "收到".
	if err := h.store.putOut(&OutboxItem{
		Ref: "o_failed", Conv: conv, State: extproto.DeliveryFailed,
		Text: "收到", At: base.Add(-10 * time.Minute), DoneAt: base.Add(-10 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	// Previous confirmed send with a DIFFERENT MessageID and text "好的".
	if err := h.store.putOut(&OutboxItem{
		Ref: "o_sent_other_id", Conv: conv, State: extproto.DeliverySent,
		MessageID: "m_remote_old", Text: "好的", At: base.Add(-5 * time.Minute), DoneAt: base.Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	// Human manually sends "收到" in the closed DM.
	now = base.Add(2 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_echo_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_human_1", Sender: "ou_me", SenderName: "我", Owner: true, Text: "收到", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	replied1 := sp.selfRepliedAfterLocked(sp.db, conv, "", base)
	sp.mu.Unlock()
	if !replied1 {
		t.Fatal("manual human reply '收到' was falsely treated as echo of a failed outbox send")
	}

	// Human manually sends "好的" with a new message ID (different from m_remote_old).
	now = base.Add(10 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_echo_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_human_2", Sender: "ou_me", SenderName: "我", Owner: true, Text: "好的", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	replied2 := sp.selfRepliedAfterLocked(sp.db, conv, "", base.Add(5*time.Second))
	sp.mu.Unlock()
	if !replied2 {
		t.Fatal("manual human reply '好的' with distinct msg ID was falsely treated as echo")
	}

	// On a separate open conversation, a triggered (/ai) mine row stored in
	// ext_msgs must NOT make selfRepliedAfterLocked report true.
	conv2 := convID(larkxID, "oc_open_dm")
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_open_dm", ChatName: "Bob", ChatKind: watchScopeDM,
		ID: "m_open_0", Sender: "ou_bob", SenderName: "Bob", Text: "问题", At: base, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	h.store.update(conv2, func(c *InboxConv) { c.On = true })
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_open_dm", ChatName: "Bob", ChatKind: watchScopeDM,
		ID: "m_open_cmd", Sender: "ou_me", SenderName: "我", Mine: true, Owner: true,
		Text: "/ai 帮我查一下", At: base.Add(5 * time.Second), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	falseReply := sp.selfRepliedAfterLocked(sp.db, conv2, "", base)
	sp.mu.Unlock()
	if falseReply {
		t.Fatal("triggered /ai command in ext_msgs must not count as a manual self-reply")
	}
}

// P1-4: Non-batch single watch trigger must persist and check original message
// time (not hub enqueue time), and slow delivery path must recheck expiration
// after Deliveries journaling right before sending prompt to herdr.
func TestWatchSingleTriggerUsesOriginTimeAndRechecksBeforePrompt(t *testing.T) {
	t.Run("late self-reply timestamp T1 between origin T0 and enqueue T2 rejects draft", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		t0 := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
		t1 := t0.Add(5 * time.Second)
		t2 := t0.Add(15 * time.Second)
		t3 := t0.Add(20 * time.Second)
		now := t0
		sp.nowFn = func() time.Time { return now }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_single_origin", ChatName: "Alice", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "在吗", At: t0.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "单条拼车咨询",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":  watchFilterModeExact,
				"filter_exact": "几点出发",
				"exec_mode":    watchExecModeLLM,
				"llm_prompt":   "起草回复",
				"reply_mode":   watchReplyModeApproval,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := convID(larkxID, "oc_single_origin")
		// Classifier finishes at T2 for message sent at T0.
		now = t2
		ev := IngressEvent{
			Channel: larkxID, ConvID: conv, Chat: "oc_single_origin", ChatName: "Alice", ChatKind: watchScopeDM,
			Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
			Sender: "ou_alice", SenderName: "Alice", Text: "几点出发", Live: true, At: t0,
			InboxHref: "#/inbox/larkx/oc_single_origin", LarkReq: &larkRequest{Actor: larkMember},
		}
		finishWatchBatchTestEvent(t, sp, rule.ID, ev)
		trigs := watchRuleTriggers(sp, rule.ID)
		if len(trigs) != 1 {
			t.Fatalf("want 1 single trigger, got %d", len(trigs))
		}
		trig := trigs[0]
		if !trig.watchLatestMsgAt().Equal(t0) {
			t.Fatalf("watchLatestMsgAt = %v, want origin time %v (not enqueue time %v)", trig.watchLatestMsgAt(), t0, trig.At)
		}

		// Human reply event (authored at T1, T0 < T1 < T2) arrives late at T3.
		now = t3
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_single_origin", ChatName: "Alice", ChatKind: watchScopeDM,
			ID: "m_self_late", Sender: "ou_me", SenderName: "我", Owner: true, Text: "七点半", At: t1, Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		st := trig.Status
		sp.mu.Unlock()
		if st != "ignored" {
			t.Fatalf("queued single trigger status after late self-reply T1 = %q, want ignored", st)
		}
		// Even if Router already received the trigger before T3, --draft must be rejected.
		rem := &inboxReminder{
			Href: "#/inbox/larkx/oc_single_origin", Draft: "七点半",
			WatchRuleID: trig.WatchRuleID, WatchMsgKey: trig.WatchMsgKey,
		}
		if _, _, err := sp.replyWithAutoPick(mainThread, "起草", trig.ID, nil, false, rem, nil, "", "", "", nil); err == nil || !watchReplyRefused(err) {
			t.Fatalf("stale single-trigger draft should be rejected (T0=%v < T1=%v < T2=%v), got err=%v", t0, t1, t2, err)
		}
	})

	t.Run("recheck after Deliveries journaled blocks prompt when self-replied mid-flight", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
		f.panes[paneID].sim = true
		base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
		sp.nowFn = func() time.Time { return base.Add(20 * time.Second) }

		conv := convID(larkxID, "oc_slow_path")
		tr := sp.Ingest(watchSource, mainThread, "w1", "几点出发", "", routerName, "w1")
		sp.mu.Lock()
		tr.WatchOriginSource = larkSource
		tr.WatchOriginThread = extThreadPrefix + conv
		tr.WatchOriginChatKind = watchScopeDM
		tr.WatchOriginMsgID = "m1"
		tr.WatchOriginAt = base
		tr.WatchRuleID = "w1"
		tr.WatchMsgKey = conv + ":m1"
		tr.WatchReplyMode = watchReplyModeApproval
		tr.LarkRequest = &larkRequest{Actor: larkOwner}
		if !sp.beginDeliveryLocked(routerName, paneID, []*Trigger{tr}, false) {
			sp.mu.Unlock()
			t.Fatal("beginDeliveryLocked failed")
		}
		// Human replies AFTER Deliveries was journaled (simulating slow attachment upload window).
		sp.recordSelfReplyLocked(conv, "", base.Add(5*time.Second))
		sp.mu.Unlock()

		// Recheck right before prompt must cancel the in-flight watch and clear Deliveries.
		proceed := sp.recheckWatchDeliveryBeforePrompt(routerName, []*Trigger{tr})
		if proceed {
			t.Fatal("recheckWatchDeliveryBeforePrompt returned proceed=true after self reply")
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if tr.Status != "ignored" || len(tr.Deliveries) != 0 {
			t.Fatalf("after mid-flight cancel: status=%q deliveries=%+v, want ignored & empty", tr.Status, tr.Deliveries)
		}
	})
}

// P1-5: A generic fallback rule with fixed reply must NOT preempt a specific
// scenario rule with LLM reply.
func TestWatchReplyPrioritySpecificBeatsGenericFixedReply(t *testing.T) {
	now := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	genericFixed := &ExtWatchRule{
		ID:        "w_gen_fixed",
		Name:      "通用兜底回复",
		Kind:      watchKindRule,
		Action:    watchActionSemantic,
		Filter:    WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		CreatedAt: now,
		Semantic: map[string]any{
			"filter_mode":   watchFilterModeLLM,
			"filter_prompt": "判断对方是否在问我问题（通用兜底）",
			"exec_mode":     watchExecModeFixed,
			"fixed_reply":   "收到，稍后看",
			"reply_mode":    watchReplyModeApproval,
		},
	}
	specificShort := &ExtWatchRule{
		ID:        "w_specific_short",
		Name:      "确认集合时间",
		Kind:      watchKindRule,
		Action:    watchActionSemantic,
		Filter:    WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		CreatedAt: now.Add(time.Minute),
		Semantic: map[string]any{
			"filter_mode":   watchFilterModeLLM,
			"filter_prompt": "确认集合时间",
			"exec_mode":     watchExecModeLLM,
			"llm_prompt":    "回复明早七点半集合",
			"reply_mode":    watchReplyModeApproval,
		},
	}
	if cmp := compareWatchReplyRules(specificShort, genericFixed); cmp >= 0 {
		t.Fatalf("compareWatchReplyRules(specificShort, genericFixed) = %d, want < 0 (specific must beat generic fixed reply)", cmp)
	}
}

// P1-6: Coalesced watch delivery must pick one deterministic reply anchor by
// source message time, emit only one --re command (no conflicting first vs
// last anchor), and enforce a shared one-reply-per-turn guard across drafts
// and direct sends for all members of the coalesced turn.
func TestWatchCoalescedDeliverySingleAnchorAndSharedOneReplyGuard(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.panes[f.add("router", routerLabel, routerName, "claude", sp.routerDir())]
	pane.sim = true
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base.Add(time.Minute) }

	conv := convID(larkxID, "oc_coalesce_guard")
	// tLatestSource has earlier enqueue time (At=base+10s) but LATER source message time (base+30s),
	// simulating out-of-order async classification completion.
	tLatestSource := sp.Ingest(watchSource, mainThread, "w1", "第二条问题：行李箱放得下吗", "", routerName, "w1")
	tEarlierSource := sp.Ingest(watchSource, mainThread, "w1", "第一条问题：东门能上车吗", "", routerName, "w1")
	sp.mu.Lock()
	tLatestSource.At = base.Add(10 * time.Second)
	tLatestSource.WatchOriginSource = larkSource
	tLatestSource.WatchOriginThread = extThreadPrefix + conv
	tLatestSource.WatchOriginChatKind = watchScopeDM
	tLatestSource.WatchOriginMsgID = "m2"
	tLatestSource.WatchOriginAt = base.Add(30 * time.Second)
	tLatestSource.WatchRuleID = "w1"
	tLatestSource.WatchMsgKey = conv + ":m2"
	tLatestSource.WatchBatchID = "wb_2"
	tLatestSource.WatchReplyMode = watchReplyModeApproval
	tLatestSource.LarkRequest = &larkRequest{Actor: larkOwner}

	tEarlierSource.At = base.Add(20 * time.Second)
	tEarlierSource.WatchOriginSource = larkSource
	tEarlierSource.WatchOriginThread = extThreadPrefix + conv
	tEarlierSource.WatchOriginChatKind = watchScopeDM
	tEarlierSource.WatchOriginMsgID = "m1"
	tEarlierSource.WatchOriginAt = base.Add(5 * time.Second)
	tEarlierSource.WatchRuleID = "w1"
	tEarlierSource.WatchMsgKey = conv + ":m1"
	tEarlierSource.WatchBatchID = "wb_1"
	tEarlierSource.WatchReplyMode = watchReplyModeApproval
	tEarlierSource.LarkRequest = &larkRequest{Actor: larkOwner}
	sp.mu.Unlock()

	sp.deliver(t.Context(), routerName, []*Trigger{tLatestSource, tEarlierSource})

	f.mu.Lock()
	prompts := slices.Clone(pane.said)
	f.mu.Unlock()
	if len(prompts) != 1 {
		t.Fatalf("sent %d prompts, want 1", len(prompts))
	}
	prompt := prompts[0]
	// The single reply anchor must be tLatestSource (by source message time), NOT tEarlierSource.
	if !strings.Contains(prompt, "--re "+tLatestSource.ID) {
		t.Fatalf("coalesced prompt missing source-latest anchor --re %s:\n%s", tLatestSource.ID, prompt)
	}
	if strings.Contains(prompt, "--re "+tEarlierSource.ID) {
		t.Fatalf("coalesced prompt has conflicting second anchor --re %s:\n%s", tEarlierSource.ID, prompt)
	}
	if strings.Contains(prompt, "Follow each event’s return instructions.") {
		t.Fatalf("coalesced prompt should not instruct Router to follow each event separately:\n%s", prompt)
	}

	// Shared one-reply boundary across members: drafting against tLatestSource must block
	// a second draft against tEarlierSource (and vice versa).
	sp.mu.Lock()
	g1 := tLatestSource.WatchDeliveryGroup
	g2 := tEarlierSource.WatchDeliveryGroup
	sp.mu.Unlock()
	if g1 == "" || g1 != g2 {
		t.Fatalf("coalesced members must share a non-empty WatchDeliveryGroup: g1=%q g2=%q", g1, g2)
	}
	rem1 := &inboxReminder{
		Href: "#/inbox/larkx/oc_coalesce_guard", Draft: "合并回复",
		WatchRuleID: "w1", WatchMsgKey: tLatestSource.WatchMsgKey,
		WatchBatchID: tLatestSource.WatchBatchID, WatchDeliveryGroup: g1,
	}
	if _, _, err := sp.replyWithAutoPick(mainThread, "合并草稿", tLatestSource.ID, nil, false, rem1, nil, "", "", "", nil); err != nil {
		t.Fatalf("first draft for coalesced turn failed: %v", err)
	}
	rem2 := &inboxReminder{
		Href: "#/inbox/larkx/oc_coalesce_guard", Draft: "重复草稿",
		WatchRuleID: "w1", WatchMsgKey: tEarlierSource.WatchMsgKey,
		WatchBatchID: tEarlierSource.WatchBatchID, WatchDeliveryGroup: g2,
	}
	if _, _, err := sp.replyWithAutoPick(mainThread, "第二次草稿", tEarlierSource.ID, nil, false, rem2, nil, "", "", "", nil); err == nil || !watchReplyRefused(err) {
		t.Fatalf("second draft on another member of same coalesced turn must be refused, got err=%v", err)
	}
	// Direct send on another member of the same coalesced turn must also be refused.
	sp.mu.Lock()
	outErr := sp.putWatchReplyOutLocked(&OutboxItem{
		Ref: "o_dup_coalesced", Conv: conv, Trigger: tEarlierSource.ID, State: outPending,
		WatchRuleID: "w1", WatchMsgKey: tEarlierSource.WatchMsgKey, WatchReplyKind: watchReplyKindAuto,
		WatchDeliveryGroup: g2, At: base.Add(time.Minute),
	})
	sp.mu.Unlock()
	if outErr == nil || !watchReplyRefused(outErr) {
		t.Fatalf("direct outbox send on already-drafted coalesced turn must be refused, got err=%v", outErr)
	}
}

// P1-7: DM approval boost must NOT cross a legacy (untracked) chat boundary,
// and an external watch trigger with pending media must not block ready
// candidates (either ready external or worker triggers).
func TestDeliveryBatchLegacyChatBoundaryAndPendingMediaYield(t *testing.T) {
	now := time.Date(2026, 12, 22, 20, 45, 0, 0, time.Local)
	mkWatch := func(id, chat string, at time.Time) *Trigger {
		return &Trigger{
			ID: id, Source: watchSource, Thread: mainThread, At: at, Status: "queued",
			WatchOriginSource: larkSource, WatchOriginThread: "ext:larkx:" + chat, WatchOriginChatKind: watchScopeDM,
			WatchRuleID: "w1", WatchReplyMode: watchReplyModeApproval,
			LarkRequest: &larkRequest{Actor: larkMember},
		}
	}

	t.Run("dm approval cannot jump across legacy untracked chat", func(t *testing.T) {
		ext1 := &Trigger{ID: "ext1", Source: larkSource, Thread: "ext:larkx:oc_1", At: now.Add(-15 * time.Second)}
		legacyChat := &Trigger{ID: "chat1", Source: "chat", Thread: mainThread, At: now.Add(-10 * time.Second)}
		dmAfter := mkWatch("dm_after", "oc_2", now.Add(-5*time.Second))
		sp := &Super{nowFn: func() time.Time { return now }}
		batch, _ := sp.routerDeliveryBatchLocked([]*Trigger{ext1, legacyChat, dmAfter}, false)
		if !slices.Equal(batch, []*Trigger{ext1}) {
			t.Fatalf("got %v, want [ext1] (dm_after must not cross legacy chat boundary)", triggerIDs(batch))
		}
	})

	t.Run("pending media watch yields to ready worker and is excluded from ready coalesce", func(t *testing.T) {
		dmPending := mkWatch("dm_media", "oc_m", now.Add(-40*time.Second))
		dmPending.LarkMediaRefs = []extproto.MediaRef{{ChatID: "oc_m", MessageID: "m1", Key: "img_1", Kind: "image"}}
		worker := &Trigger{ID: "w1", Source: "worker", Thread: mainThread, At: now.Add(-5 * time.Second)}
		sp := &Super{nowFn: func() time.Time { return now }}
		batch, _ := sp.routerDeliveryBatchLocked([]*Trigger{dmPending, worker}, false)
		if !slices.Equal(batch, []*Trigger{worker}) {
			t.Fatalf("got %v, want ready [w1] instead of blocked pending-media dm", triggerIDs(batch))
		}

		dmReady := mkWatch("dm_ready", "oc_m", now.Add(-50*time.Second))
		batch2, _ := sp.routerDeliveryBatchLocked([]*Trigger{dmReady, dmPending, worker}, false)
		if !slices.Equal(batch2, []*Trigger{dmReady}) {
			t.Fatalf("got %v, want [dm_ready] without coalescing blocked pending-media item", triggerIDs(batch2))
		}
	})
}

// P1-8: A long first message (700+ runes) in a batch must NOT truncate away
// subsequent items' msg_keys, bodies, reply constraints, or the instruction
// to read full rule guidance via `duomu show`.
func TestWatchLongBatchDeliveryPreservesAllKeysBodiesAndInstructions(t *testing.T) {
	rule := ExtWatchRule{
		ID:   "w_long_batch",
		Name: "周末拼车咨询",
		Semantic: map[string]any{
			"exec_mode":  watchExecModeLLM,
			"reply_mode": watchReplyModeApproval,
			"llm_prompt": strings.Repeat("详细拼车规则与注意事项：集合时间、费用分摊和上车点说明。", 20),
		},
	}
	now := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	longFirst := strings.Repeat("我想确认一下周六早上具体的出发时间和各个上车点顺序，", 40) // > 900 runes
	items := []watchBatchItem{
		{
			MsgKey: "larkx:oc_long:m1",
			Event: IngressEvent{
				Channel: larkxID, ConvID: "larkx:oc_long", Chat: "oc_long", ChatName: "Alice", ChatKind: watchScopeDM,
				Thread: "ext:larkx:oc_long", MsgID: "m1", MsgKey: "larkx:oc_long:m1",
				SenderName: "Alice", Text: longFirst, At: now, InboxHref: "#/inbox/larkx/oc_long",
			},
		},
		{
			MsgKey: "larkx:oc_long:m2",
			Event: IngressEvent{
				Channel: larkxID, ConvID: "larkx:oc_long", Chat: "oc_long", ChatName: "Alice", ChatKind: watchScopeDM,
				Thread: "ext:larkx:oc_long", MsgID: "m2", MsgKey: "larkx:oc_long:m2",
				SenderName: "Alice", Text: "另外我带一个28寸箱子能放吗", At: now.Add(4 * time.Second), InboxHref: "#/inbox/larkx/oc_long",
			},
		},
	}
	prompt := formatWatchBatchWakePrompt(rule, watchReplyModeApproval, items)
	trig := &Trigger{
		ID:             "t_long_batch",
		Source:         watchSource,
		WatchRuleID:    rule.ID,
		WatchReplyMode: watchReplyModeApproval,
		WatchBatchID:   "wb_long",
		WatchBatchMsgs: []WatchBatchMsgRef{
			{MsgKey: "larkx:oc_long:m1", MsgID: "m1", SenderName: "Alice", InboxHref: "#/inbox/larkx/oc_long", At: now},
			{MsgKey: "larkx:oc_long:m2", MsgID: "m2", SenderName: "Alice", InboxHref: "#/inbox/larkx/oc_long", At: now.Add(4 * time.Second)},
		},
	}
	var rendered strings.Builder
	writeDeliveryText(&rendered, trig, routerName, "duomu", prompt, false)
	out := rendered.String()

	for _, want := range []string{
		"larkx:oc_long:m1",
		"larkx:oc_long:m2",
		"另外我带一个28寸箱子能放吗",
		"人工审批",
		"duomu show t_long_batch",
		"处理指令",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("long batch rendered delivery missing %q:\n%s", want, out)
		}
	}

	// Single watch with long quote/summary must still keep msg_key, body preview,
	// reply mode hint, and show instruction.
	singleEv := IngressEvent{
		Channel: larkxID, ConvID: "larkx:oc_single", Chat: "oc_single", ChatName: "Bob", ChatKind: watchScopeDM,
		Thread: "ext:larkx:oc_single", MsgID: "m_s1", MsgKey: "larkx:oc_single:m_s1",
		SenderName: "Bob",
		Quote:      strings.Repeat("很长的引用历史内容，", 60),
		Text:       "周日回程大概几点到市区？",
		At:         now,
		InboxHref:  "#/inbox/larkx/oc_single",
	}
	singlePrompt := formatSemanticWakePrompt(rule, singleEv, watchReplyModeApproval, strings.Repeat("很长的判别摘要内容，", 30))
	singleTrig := &Trigger{
		ID:             "t_long_single",
		Source:         watchSource,
		WatchRuleID:    rule.ID,
		WatchMsgKey:    singleEv.MsgKey,
		WatchReplyMode: watchReplyModeApproval,
	}
	var singleRendered strings.Builder
	writeDeliveryText(&singleRendered, singleTrig, routerName, "duomu", singlePrompt, false)
	singleOut := singleRendered.String()
	for _, want := range []string{
		"larkx:oc_single:m_s1",
		"周日回程大概几点到市区",
		"人工审批",
		"duomu show t_long_single",
		"处理指令",
	} {
		if !strings.Contains(singleOut, want) {
			t.Fatalf("long single watch rendered delivery missing %q:\n%s", want, singleOut)
		}
	}
}
