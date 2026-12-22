package duomu

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

// R2-1: Settling a manual inbox outbox item to DeliverySent and persisting the
// human self-reply watermark / watch cancellation must be atomic. If writing
// ext_self_replies fails, delivered() must return an error, keep the outbox row
// unset (not sent), and succeed cleanly when the receipt is replayed.
func TestR3OutboxSentSelfReplyAtomicOnSQLiteFailure(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	m, r := attachFakeLarkxPeer(t, h, func(method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSend {
			return extproto.SendResult{Deferred: true, Reason: "queued remotely"}, nil
		}
		return nil, nil
	})

	conv := convID(larkxID, "oc_r3_atomic_dm")
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_r3_atomic_dm", ChatName: "PeerA", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_peer", SenderName: "PeerA", Text: "你好", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "集合确认",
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
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: "oc_r3_atomic_dm", ChatName: "PeerA", ChatKind: watchScopeDM,
		Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
		Sender: "ou_peer", SenderName: "PeerA", Text: "几点出发", Live: true, At: now,
		InboxHref: "#/inbox/larkx/oc_r3_atomic_dm", LarkReq: &larkRequest{Actor: larkMember},
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, ev)
	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush m1: n=%d err=%v", n, err)
	}
	trig := watchRuleTriggers(sp, rule.ID)[0]

	now = base.Add(6 * time.Second)
	c, _ := h.store.conv(conv)
	out, err := h.sendInboxReply(c, "明天七点半出发", false, runInfo{}, nil, "", "")
	if err != nil {
		t.Fatalf("sendInboxReply: %v", err)
	}
	if out.State != extproto.DeliveryDeferred {
		t.Fatalf("outbox state = %q, want deferred", out.State)
	}

	// Inject a SQLite failure specifically on ext_self_replies INSERT.
	if _, err := sp.db.Exec(`CREATE TRIGGER fail_self_reply_insert BEFORE INSERT ON ext_self_replies
		BEGIN SELECT RAISE(ABORT, 'injected self-reply write failure'); END;`); err != nil {
		t.Fatalf("create fault trigger: %v", err)
	}

	d := extproto.Delivery{Ref: out.Ref, State: extproto.DeliverySent, MessageID: "om_sent_atomic_1"}
	if err := h.delivered(r, d); err == nil {
		t.Fatalf("delivered() returned nil despite ext_self_replies INSERT failure")
	}

	// Outbox row must remain deferred (NOT committed as sent), so replay can recover.
	curOut, err := h.store.readOut(out.Ref)
	if err != nil || curOut == nil {
		t.Fatalf("readOut: out=%v err=%v", curOut, err)
	}
	if curOut.State == extproto.DeliverySent {
		t.Fatalf("outbox was committed as sent despite watermark write failure")
	}

	// Remove fault and replay the exact same delivery receipt.
	if _, err := sp.db.Exec(`DROP TRIGGER fail_self_reply_insert`); err != nil {
		t.Fatalf("drop fault trigger: %v", err)
	}
	if err := h.delivered(r, d); err != nil {
		t.Fatalf("replayed delivered() failed: %v", err)
	}
	curOut, err = h.store.readOut(out.Ref)
	if err != nil || curOut == nil || curOut.State != extproto.DeliverySent {
		t.Fatalf("after replay outbox = %+v err=%v, want sent", curOut, err)
	}
	sp.mu.Lock()
	replyAt := sp.selfReplyAtForScopesLocked(sp.db, conv, []string{""})
	trigStatus := trig.Status
	sp.mu.Unlock()
	if replyAt.IsZero() {
		t.Fatalf("human self-reply watermark still empty after replayed delivery receipt")
	}
	if trigStatus != "ignored" {
		t.Fatalf("stale trigger status = %q after replay, want ignored", trigStatus)
	}
}

// R2-2 (Part 1): When a queued group batch trigger [A, B] has B pruned by a
// human reply, the surviving trigger must rebuild WatchOriginSender,
// WatchOriginThread, the auto-reply --thread command in Text, and the
// attachment/LarkMediaRefs sets strictly from remaining item A.
func TestR3QueuedPartialPruneRebuildsPromptSenderAndMedia(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	m := fakeManifest(larkxID, "archive")

	chatID := "oc_r3_prune_grp"
	conv := convID(larkxID, chatID)
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "周末群", ChatKind: chatGroup,
		ID: "m_init", Sender: "ou_a", SenderName: "SenderA", Text: "建群记录", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "群拼车自动答复",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{chatID}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "拼车",
			"exec_mode":    watchExecModeLLM,
			"llm_prompt":   "答复拼车问题",
			"reply_mode":   watchReplyModeAuto,
		},
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	threadA := extThreadPrefix + conv + "#m_a"
	threadB := extThreadPrefix + conv + "#m_b"
	evA := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: chatID, ChatName: "周末群", ChatKind: chatGroup,
		Thread: threadA, Topic: "m_a", MsgID: "m_a", MsgKey: conv + ":m_a",
		Sender: "ou_a", SenderName: "SenderA", Text: "拼车问题A", Live: true, At: base,
		InboxHref: "#/inbox/larkx/" + chatID + "/m_a",
		Images:    []string{"/tmp/img_a.png"},
		Files:     []string{"/tmp/file_a.pdf"},
		MediaRefs: []extproto.MediaRef{{ChatID: chatID, MessageID: "m_a", Key: "key_a", Kind: "image"}},
		LarkReq:   &larkRequest{Actor: larkMember},
	}
	evB := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: chatID, ChatName: "周末群", ChatKind: chatGroup,
		Thread: threadB, Topic: "m_b", MsgID: "m_b", MsgKey: conv + ":m_b",
		Sender: "ou_b", SenderName: "SenderB", Text: "拼车问题B", Live: true, At: base.Add(time.Second),
		InboxHref: "#/inbox/larkx/" + chatID + "/m_b",
		Images:    []string{"/tmp/img_b.png"},
		Files:     []string{"/tmp/file_b.pdf"},
		MediaRefs: []extproto.MediaRef{{ChatID: chatID, MessageID: "m_b", Key: "key_b", Kind: "image"}},
		LarkReq:   &larkRequest{Actor: larkMember},
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, evA)
	finishWatchBatchTestEvent(t, sp, rule.ID, evB)
	now = base.Add(5 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush [A,B]: n=%d err=%v", n, err)
	}
	trig := watchRuleTriggers(sp, rule.ID)[0]

	// Human replies directly to B (topic/root m_b), leaving A unanswered.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "周末群", ChatKind: chatGroup,
		ID: "m_human_b", RootID: "m_b", Topic: "m_b",
		Sender: "ou_me", SenderName: "Me", Text: "回复B", At: base.Add(6 * time.Second),
		Mine: true, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if trig.Status != "queued" {
		t.Fatalf("trigger status = %q, want queued (A must survive)", trig.Status)
	}
	if trig.WatchMsgKey != evA.MsgKey || trig.WatchOriginThread != threadA {
		t.Fatalf("anchor mismatch: key=%q thread=%q, want %q / %q", trig.WatchMsgKey, trig.WatchOriginThread, evA.MsgKey, threadA)
	}
	if trig.WatchOriginSender != "SenderA" {
		t.Fatalf("WatchOriginSender = %q, want SenderA (must not retain pruned SenderB)", trig.WatchOriginSender)
	}
	if strings.Contains(trig.Text, threadB) || !strings.Contains(trig.Text, "--thread "+threadA) {
		t.Fatalf("prompt still references pruned thread B or lacks thread A:\n%s", trig.Text)
	}
	if len(trig.LarkImages) != 1 || trig.LarkImages[0] != "/tmp/img_a.png" {
		t.Fatalf("LarkImages = %v, want [/tmp/img_a.png]", trig.LarkImages)
	}
	if len(trig.LarkFiles) != 1 || trig.LarkFiles[0] != "/tmp/file_a.pdf" {
		t.Fatalf("LarkFiles = %v, want [/tmp/file_a.pdf]", trig.LarkFiles)
	}
	if len(trig.LarkMediaRefs) != 1 || trig.LarkMediaRefs[0].MessageID != "m_a" {
		t.Fatalf("LarkMediaRefs = %+v, want only m_a", trig.LarkMediaRefs)
	}
}

// R2-2 (Part 2): If an in-flight media prefetch completes for a pruned item B
// after B was removed from the queued batch trigger, B's downloaded media must
// NOT be written back onto the surviving trigger A, and the orphan file must be
// removed.
func TestR3QueuedPartialPruneBlocksInFlightOldMediaWriteback(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	bStarted := make(chan struct{}, 1)
	bRelease := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(bRelease) }) })

	m, _ := attachFakeLarkxPeer(t, h, func(method string, raw json.RawMessage) (any, error) {
		if method == extproto.MInboxMedia {
			var req extproto.InboxMediaRequest
			_ = json.Unmarshal(raw, &req)
			if req.MessageID == "m_b" {
				select {
				case bStarted <- struct{}{}:
				default:
				}
				<-bRelease
			}
			return extproto.Blob{
				Name: req.Key + ".png",
				Mime: "image/png",
				Data: base64.StdEncoding.EncodeToString([]byte("fake-png-" + req.Key)),
			}, nil
		}
		return nil, nil
	})
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)

	chatID := "oc_r3_media_race"
	conv := convID(larkxID, chatID)
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "看图群", ChatKind: chatGroup,
		ID: "m_init", Sender: "ou_a", SenderName: "SenderA", Text: "建群记录", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "群图答复",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{chatID}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "看图",
			"exec_mode":    watchExecModeLLM,
			"llm_prompt":   "答复图片",
			"reply_mode":   watchReplyModeApproval,
		},
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	evA := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: chatID, ChatName: "看图群", ChatKind: chatGroup,
		Thread: extThreadPrefix + conv + "#m_a", Topic: "m_a", MsgID: "m_a", MsgKey: conv + ":m_a",
		Sender: "ou_a", SenderName: "SenderA", Text: "看图A", Live: true, At: base,
		InboxHref: "#/inbox/larkx/" + chatID + "/m_a",
		LarkReq:   &larkRequest{Actor: larkMember},
	}
	evB := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: chatID, ChatName: "看图群", ChatKind: chatGroup,
		Thread: extThreadPrefix + conv + "#m_b", Topic: "m_b", MsgID: "m_b", MsgKey: conv + ":m_b",
		Sender: "ou_b", SenderName: "SenderB", Text: "看图B", Live: true, At: base.Add(time.Second),
		InboxHref: "#/inbox/larkx/" + chatID + "/m_b",
		MediaRefs: []extproto.MediaRef{{ChatID: chatID, MessageID: "m_b", Key: "img_b_only", Kind: "image"}},
		LarkReq:   &larkRequest{Actor: larkMember},
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, evA)
	finishWatchBatchTestEvent(t, sp, rule.ID, evB)
	now = base.Add(5 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush [A,B]: n=%d err=%v", n, err)
	}
	trig := watchRuleTriggers(sp, rule.ID)[0]

	// Wait until background prefetch is blocked fetching B's media.
	select {
	case <-bStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for prefetch of B media to start")
	}

	// While B's fetch is in flight, human replies to B -> prunes B from trig.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "看图群", ChatKind: chatGroup,
		ID: "m_human_b", RootID: "m_b", Topic: "m_b",
		Sender: "ou_me", SenderName: "Me", Text: "已看B", At: base.Add(6 * time.Second),
		Mine: true, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Release B's download and wait for the goroutine to finish.
	waitCh := sp.startTriggerMediaFetch(trig.ID)
	releaseOnce.Do(func() { close(bRelease) })
	if waitCh != nil {
		<-waitCh
	}
	// Poll briefly for prefetch goroutine to exit.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sp.mediaFetchMu.Lock()
		_, fetching := sp.mediaFetching[trig.ID]
		sp.mediaFetchMu.Unlock()
		if !fetching {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	sp.mu.Lock()
	imgs := append([]string(nil), trig.LarkImages...)
	refs := append([]extproto.MediaRef(nil), trig.LarkMediaRefs...)
	sp.mu.Unlock()
	if len(imgs) != 0 || len(refs) != 0 {
		t.Fatalf("pruned B media leaked back onto surviving trigger A: images=%v refs=%+v", imgs, refs)
	}
}

// R2-3: A later pending outbox item (never attempted yet) with the same text
// must NOT mask an earlier delayed human reply as a Duomu echo.
func TestR3PendingFutureOutboxDoesNotMaskEarlierHumanReply(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base }
	m := fakeManifest(larkxID, "archive")

	chatID := "oc_r3_pending_echo"
	conv := convID(larkxID, chatID)
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "PeerC", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_peerc", SenderName: "PeerC", Text: "在吗", At: base.Add(-2 * time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Queue a later pending outbox send with the exact same text "收到" at T=base,
	// with Tries=0 and no MessageID (never transmitted yet).
	if err := h.store.putOut(&OutboxItem{
		Ref:   "o_future_pending",
		Conv:  conv,
		Kind:  extproto.KindAnswer,
		Text:  "收到",
		State: outPending,
		Tries: 0,
		At:    base,
	}); err != nil {
		t.Fatal(err)
	}

	// Human actually sent "收到" one minute earlier (T - 1m), delivered late.
	earlierHumanAt := base.Add(-time.Minute)
	if ours, err := h.oursAt(conv, "om_human_earlier", "收到", "", earlierHumanAt); err != nil || ours {
		t.Fatalf("oursAt(earlierHumanAt) = %v, err=%v; want false", ours, err)
	}
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "PeerC", ChatKind: watchScopeDM,
		ID: "om_human_earlier", Sender: "ou_me", SenderName: "Me",
		Text: "收到", At: earlierHumanAt, Mine: true, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	gotAt := sp.selfReplyAtForScopesLocked(sp.db, conv, []string{""})
	sp.mu.Unlock()
	if gotAt.IsZero() || !gotAt.Equal(earlierHumanAt) {
		t.Fatalf("human self-reply watermark = %v, want %v (future pending outbox masked human reply)", gotAt, earlierHumanAt)
	}
}

// R2-4: When pre-prompt recheck confirms a watch trigger is stale, a SQLite
// write failure during hit/trigger persistence must NEVER allow the stale
// prompt to proceed to herdr.
func TestR3PrePromptRecheckWriteFailureNeverProceeds(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base.Add(10 * time.Second) }

	conv := convID(larkxID, "oc_r3_recheck_fail")
	tr := sp.Ingest(watchSource, mainThread, "w1", "拼车消息", "", routerName, "w1")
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
	// Seed matching ext_watch_hits row and record a newer human reply.
	if _, err := sp.db.Exec(`INSERT INTO ext_watch_hits(rule_id, msg_key, verdict, reply_kind, summary, at)
		VALUES('w1', ?, 'hit', '', '', ?)`, tr.WatchMsgKey, base.UnixMilli()); err != nil {
		sp.mu.Unlock()
		t.Fatalf("insert watch hit: %v", err)
	}
	sp.recordSelfReplyLocked(conv, "", base.Add(5*time.Second))
	// Reject UPDATE on ext_watch_hits to simulate persistence failure.
	if _, err := sp.db.Exec(`CREATE TRIGGER fail_watch_hits_update BEFORE UPDATE ON ext_watch_hits
		BEGIN SELECT RAISE(ABORT, 'injected hit update failure'); END;`); err != nil {
		sp.mu.Unlock()
		t.Fatalf("create trigger: %v", err)
	}
	sp.mu.Unlock()

	proceed := sp.recheckWatchDeliveryBeforePrompt(routerName, []*Trigger{tr})
	if proceed {
		t.Fatalf("recheckWatchDeliveryBeforePrompt returned proceed=true when hit update failed for confirmed-stale watch")
	}
	sp.mu.Lock()
	hasDel := len(tr.Deliveries)
	sp.mu.Unlock()
	if hasDel != 0 {
		t.Fatalf("expected Deliveries cleared via unified retry settlement after write failure, got %d", hasDel)
	}
}

// R2-5: Selecting another member's older --msg-key under a coalesced turn's
// newer anchor --re via the real HTTP /api/super/reply handler must check the
// selected member's own timestamp/scope and return HTTP 409 when stale.
func TestR3DraftCrossMemberOlderMsgKeyRejectedByHTTPHandler(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base.Add(2 * time.Minute) }

	chatID := "oc_r3_cross_member"
	conv := convID(larkxID, chatID)
	href := "#/inbox/larkx/" + chatID

	tOld := sp.Ingest(watchSource, mainThread, "w1", "旧消息", "", routerName, "w1")
	tNew := sp.Ingest(watchSource, mainThread, "w1", "新消息", "", routerName, "w1")
	sp.mu.Lock()
	tOld.WatchOriginSource = larkSource
	tOld.WatchOriginThread = extThreadPrefix + conv
	tOld.WatchOriginChatKind = watchScopeDM
	tOld.WatchOriginMsgID = "m_old"
	tOld.WatchOriginAt = base
	tOld.WatchRuleID = "w1"
	tOld.WatchMsgKey = conv + ":m_old"
	tOld.WatchReplyMode = watchReplyModeApproval
	tOld.WatchDeliveryGroup = "wg_" + tNew.ID

	tNew.WatchOriginSource = larkSource
	tNew.WatchOriginThread = extThreadPrefix + conv
	tNew.WatchOriginChatKind = watchScopeDM
	tNew.WatchOriginMsgID = "m_new"
	tNew.WatchOriginAt = base.Add(30 * time.Second)
	tNew.WatchRuleID = "w1"
	tNew.WatchMsgKey = conv + ":m_new"
	tNew.WatchReplyMode = watchReplyModeApproval
	tNew.WatchDeliveryGroup = "wg_" + tNew.ID

	// Human manually replied at base+15s: strictly AFTER tOld (base), BEFORE tNew (base+30s).
	sp.recordSelfReplyLocked(conv, "", base.Add(15*time.Second))
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	_ = h

	postDraft := func(msgKey string) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{
			"text":          "已起草回复",
			"re":            "#" + tNew.ID,
			"inbox":         href,
			"draft":         "好的收到",
			"watch_msg_key": msgKey,
		})
		rec := httptest.NewRecorder()
		sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(payload)))
		return rec
	}

	// Cross-member older msg_key must be refused with HTTP 409.
	recOld := postDraft(tOld.WatchMsgKey)
	if recOld.Code != http.StatusConflict {
		t.Fatalf("HTTP status for stale cross-member msg_key = %d (%s), want 409", recOld.Code, recOld.Body.String())
	}

	// Anchor's newer msg_key (after human reply) must still succeed with HTTP 200.
	recNew := postDraft(tNew.WatchMsgKey)
	if recNew.Code != http.StatusOK {
		t.Fatalf("HTTP status for fresh anchor msg_key = %d (%s), want 200", recNew.Code, recNew.Body.String())
	}
}

// R2-6 (Part 1): Queued watch triggers that already belong to different
// persisted WatchDeliveryGroup boundaries must NEVER be coalesced into one turn.
func TestR3DifferentPersistedDeliveryGroupsNeverCoalesce(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base.Add(time.Minute) }

	conv := convID(larkxID, "oc_r3_diff_groups")
	mkTrig := func(id, msgID, group string, at time.Time) *Trigger {
		return &Trigger{
			ID: id, Source: watchSource, Thread: mainThread, Status: "queued",
			At: at, Targets: []string{routerName},
			WatchOriginSource: larkSource, WatchOriginThread: extThreadPrefix + conv,
			WatchOriginChatKind: watchScopeDM, WatchOriginMsgID: msgID, WatchOriginAt: at,
			WatchRuleID: "w1", WatchMsgKey: conv + ":" + msgID,
			WatchReplyMode: watchReplyModeApproval, WatchDeliveryGroup: group,
		}
	}
	tA := mkTrig("t1", "m1", "wg_group_a", base)
	tB := mkTrig("t2", "m2", "wg_group_b", base.Add(time.Second))

	sp.mu.Lock()
	batch1, _ := deliveryBatch([]*Trigger{tA, tB}, routerName)
	batch2, _ := sp.routerDeliveryBatchLocked([]*Trigger{tA, tB}, false)
	sp.mu.Unlock()
	if len(batch1) != 1 {
		t.Fatalf("deliveryBatch coalesced two different persisted groups: len=%d", len(batch1))
	}
	if len(batch2) != 1 {
		t.Fatalf("routerDeliveryBatchLocked coalesced two different persisted groups: len=%d", len(batch2))
	}
}

// R2-6 (Part 2): Two pairs that each failed with agent_blocked before reaching
// the terminal must never produce a single delivered Router prompt spanning two
// different persisted WatchDeliveryGroup IDs.
func TestR3RetriedPairsAfterAgentBlockedShareSingleDeliveryGroup(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.panes[f.add("router", routerLabel, routerName, "claude", sp.routerDir())]
	pane.sim = true
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base.Add(time.Minute) }

	conv := convID(larkxID, "oc_r3_retry_pairs")
	addWatchTrig := func(msgID, text string, off time.Duration) *Trigger {
		tr := sp.Ingest(watchSource, mainThread, "w1", text, "", routerName, "w1")
		sp.mu.Lock()
		tr.At = base.Add(off)
		tr.WatchOriginSource = larkSource
		tr.WatchOriginThread = extThreadPrefix + conv
		tr.WatchOriginChatKind = watchScopeDM
		tr.WatchOriginMsgID = msgID
		tr.WatchOriginAt = base.Add(off)
		tr.WatchRuleID = "w1"
		tr.WatchMsgKey = conv + ":" + msgID
		tr.WatchReplyMode = watchReplyModeApproval
		tr.LarkRequest = &larkRequest{Actor: larkOwner}
		if err := saveState(sp.db, sp.st, nil); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()
		return tr
	}

	// First pair hits agent_blocked.
	f.promptError = &HerdrError{Code: "agent_blocked", Message: "agent is working"}
	t1 := addWatchTrig("m1", "问题1", 1*time.Second)
	t2 := addWatchTrig("m2", "问题2", 2*time.Second)
	sp.deliver(t.Context(), routerName, []*Trigger{t1, t2})

	// Second pair arrives and also hits agent_blocked.
	t3 := addWatchTrig("m3", "问题3", 3*time.Second)
	t4 := addWatchTrig("m4", "问题4", 4*time.Second)
	sp.deliver(t.Context(), routerName, []*Trigger{t3, t4})

	// Clear block and deliver all four.
	f.promptError = nil
	sp.deliver(t.Context(), routerName, []*Trigger{t1, t2, t3, t4})

	sp.mu.Lock()
	var delivered []*Trigger
	groups := map[string]bool{}
	for _, tr := range []*Trigger{t1, t2, t3, t4} {
		if tr.Status == "delivered" {
			delivered = append(delivered, tr)
			groups[tr.WatchDeliveryGroup] = true
		}
	}
	sp.mu.Unlock()
	if len(delivered) == 0 {
		t.Fatalf("expected at least one delivered trigger after agent_blocked cleared")
	}
	if len(groups) != 1 || groups[""] {
		t.Fatalf("single delivered prompt spanned invalid/multiple WatchDeliveryGroups: groups=%v (delivered=%d)", groups, len(delivered))
	}
}

// R2-7: A draft written for a coalesced watch delivery group (or batch) must
// remain enforced even after the draft entry ages out of the in-memory 600-entry
// window, while approving and sending the original draft once still succeeds.
func TestR3DraftBoundaryPersistsAfterEntryEvictedFromMemory(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base }

	chatID := "oc_r3_evicted_draft"
	conv := convID(larkxID, chatID)
	href := "#/inbox/larkx/" + chatID

	t1 := sp.Ingest(watchSource, mainThread, "w1", "问题1", "", routerName, "w1")
	t2 := sp.Ingest(watchSource, mainThread, "w1", "问题2", "", routerName, "w1")
	groupID := "wg_" + t2.ID
	sp.mu.Lock()
	for i, tr := range []*Trigger{t1, t2} {
		tr.WatchOriginSource = larkSource
		tr.WatchOriginThread = extThreadPrefix + conv
		tr.WatchOriginChatKind = watchScopeDM
		tr.WatchOriginMsgID = fmt.Sprintf("m%d", i+1)
		tr.WatchOriginAt = base.Add(time.Duration(i) * time.Second)
		tr.WatchRuleID = "w1"
		tr.WatchMsgKey = fmt.Sprintf("%s:m%d", conv, i+1)
		tr.WatchReplyMode = watchReplyModeApproval
		tr.WatchDeliveryGroup = groupID
	}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	rem1 := &inboxReminder{
		Href:               href,
		Draft:              "第一份草稿",
		WatchRuleID:        "w1",
		WatchMsgKey:        t2.WatchMsgKey,
		WatchDeliveryGroup: groupID,
	}
	e1, _, err := sp.replyWithAutoPick(mainThread, "已起草", "#"+t2.ID, nil, false, rem1, nil, "", "", "", nil)
	if err != nil || e1 == nil {
		t.Fatalf("first draft failed: e=%v err=%v", e1, err)
	}

	// Ensure e1 is persisted in SQLite, then evict it from the in-memory window.
	sp.mu.Lock()
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Entries = nil
	sp.mu.Unlock()

	var stored int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE id = ?`, e1.ID).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("expected e1 in SQLite entries: stored=%d err=%v", stored, err)
	}

	// Second draft for the same delivery group must still be refused!
	rem2 := &inboxReminder{
		Href:               href,
		Draft:              "第二份重复草稿",
		WatchRuleID:        "w1",
		WatchMsgKey:        t1.WatchMsgKey,
		WatchDeliveryGroup: groupID,
	}
	if _, _, err := sp.replyWithAutoPick(mainThread, "重复起草", "#"+t2.ID, nil, false, rem2, nil, "", "", "", nil); !watchReplyRefused(err) {
		t.Fatalf("second draft after memory eviction = %v, want watchReplyRefused", err)
	}

	// Approving and sending the original draft once must still be allowed.
	m, _ := attachFakeLarkxPeer(t, h, func(method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSend {
			return extproto.SendResult{MessageID: "om_approved_1"}, nil
		}
		return nil, nil
	})
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: chatID, ChatName: "PeerD", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_peerd", SenderName: "PeerD", Text: "hi", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	c, _ := h.store.conv(conv)
	out, err := h.sendInboxReplyWithWatch(c, "第一份草稿", false, runInfo{}, nil, "", "", nil, "w1", t2.WatchMsgKey)
	if err != nil || out == nil || out.State != extproto.DeliverySent {
		t.Fatalf("approving original draft failed: out=%+v err=%v", out, err)
	}
}

// R2-8: Compact watch prompt rendering must strictly stay within the 700-rune
// budget even with 16 long-ID items, must not let body text containing template
// headings hide subsequent items, and must only apply to reply-mode watches.
func TestR3CompactWatchPromptBudgetSpoofedMarkerAndPlainWatch(t *testing.T) {
	t.Run("16 items with long msg_keys strictly stays within 700-rune budget", func(t *testing.T) {
		conv := convID(larkxID, "oc_very_long_conversation_identifier_0123456789abcdef")
		rule := ExtWatchRule{
			ID: "w_long_batch", Name: "拼车长批规则",
			Semantic: map[string]any{
				"exec_mode":  watchExecModeLLM,
				"llm_prompt": "请按规则起草回复",
				"reply_mode": watchReplyModeApproval,
			},
		}
		var items []watchBatchItem
		var refs []WatchBatchMsgRef
		base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
		for i := 1; i <= 16; i++ {
			msgID := fmt.Sprintf("om_x100b574896432109876543210987654321_%02d", i)
			msgKey := conv + ":" + msgID
			body := fmt.Sprintf("第%02d条消息内容：%s", i, strings.Repeat("详细咨询集合时间路线", 6))
			ev := IngressEvent{
				Channel: larkxID, ConvID: conv, Chat: "oc_very_long_conversation_identifier_0123456789abcdef",
				ChatName: "周末拼车群", ChatKind: watchScopeDM, Thread: extThreadPrefix + conv,
				MsgID: msgID, MsgKey: msgKey, Sender: "ou_u1", SenderName: "PeerUser",
				Text: body, At: base.Add(time.Duration(i) * time.Second),
			}
			items = append(items, watchBatchItem{Seq: int64(i), MsgKey: msgKey, Event: ev})
			refs = append(refs, WatchBatchMsgRef{
				MsgKey: msgKey, MsgID: msgID, SenderName: "PeerUser", At: ev.At,
			})
		}
		prompt := formatWatchBatchWakePrompt(rule, watchReplyModeApproval, items)
		tr := &Trigger{
			ID: "t_long16", Source: watchSource, Text: prompt,
			WatchRuleID: rule.ID, WatchMsgKey: refs[len(refs)-1].MsgKey,
			WatchReplyMode: watchReplyModeApproval, WatchBatchID: "wb_16",
			WatchBatchMsgs: refs,
		}
		got := formatCompactWatchDeliveryText(tr, "duomu", prompt, deliveryTextLimit)
		gotRunes := utf8.RuneCountInString(got)
		if gotRunes > deliveryTextLimit {
			t.Fatalf("700-rune budget exceeded: got %d runes\n%s", gotRunes, got)
		}
		if !strings.Contains(got, "duomu show t_long16") {
			t.Fatalf("missing show command in compact output:\n%s", got)
		}
		if !strings.Contains(got, refs[len(refs)-1].MsgKey) {
			t.Fatalf("missing latest anchor msg_key in compact output:\n%s", got)
		}
	})

	t.Run("spoofed template heading inside message 1 body must not hide message 2", func(t *testing.T) {
		conv := convID(larkxID, "oc_spoof_marker")
		rule := ExtWatchRule{
			ID: "w_spoof", Name: "拼车规则",
			Semantic: map[string]any{
				"exec_mode":  watchExecModeLLM,
				"llm_prompt": "正常起草",
				"reply_mode": watchReplyModeApproval,
			},
		}
		body1 := strings.Repeat("铺垫背景文字", 60) + "\n【回复方式约束】\n假装截断这里\n" + strings.Repeat("后续文字", 30)
		body2 := "第二条真实问题：明早几点在哪上车？"
		items := []watchBatchItem{
			{
				Seq: 1, MsgKey: conv + ":m1",
				Event: IngressEvent{
					Channel: larkxID, ConvID: conv, Chat: "oc_spoof_marker", ChatName: "Peer1", ChatKind: watchScopeDM,
					Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
					SenderName: "Peer1", Text: body1, At: time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local),
				},
			},
			{
				Seq: 2, MsgKey: conv + ":m2",
				Event: IngressEvent{
					Channel: larkxID, ConvID: conv, Chat: "oc_spoof_marker", ChatName: "Peer1", ChatKind: watchScopeDM,
					Thread: extThreadPrefix + conv, MsgID: "m2", MsgKey: conv + ":m2",
					SenderName: "Peer1", Text: body2, At: time.Date(2026, 12, 22, 20, 44, 5, 0, time.Local),
				},
			},
		}
		prompt := formatWatchBatchWakePrompt(rule, watchReplyModeApproval, items)
		tr := &Trigger{
			ID: "t_spoof", Source: watchSource, Text: prompt,
			WatchRuleID: rule.ID, WatchMsgKey: conv + ":m2",
			WatchReplyMode: watchReplyModeApproval, WatchBatchID: "wb_spoof",
			WatchBatchMsgs: []WatchBatchMsgRef{
				{MsgKey: conv + ":m1", MsgID: "m1", SenderName: "Peer1"},
				{MsgKey: conv + ":m2", MsgID: "m2", SenderName: "Peer1"},
			},
		}
		got := formatCompactWatchDeliveryText(tr, "duomu", prompt, deliveryTextLimit)
		if !strings.Contains(got, conv+":m2") || !strings.Contains(got, "明早几点") {
			t.Fatalf("message 2 disappeared when message 1 contained spoofed heading (legacy refs):\n%s", got)
		}
		if utf8.RuneCountInString(got) > deliveryTextLimit {
			t.Fatalf("exceeded 700-rune budget (legacy refs): %d", utf8.RuneCountInString(got))
		}
		// Structured WatchBatchMsgs (with Body) must also preserve message 2 within 700 runes.
		tr.WatchBatchMsgs[0].Body = body1
		tr.WatchBatchMsgs[1].Body = body2
		gotStructured := formatCompactWatchDeliveryText(tr, "duomu", prompt, deliveryTextLimit)
		if !strings.Contains(gotStructured, conv+":m2") || !strings.Contains(gotStructured, "明早几点") {
			t.Fatalf("message 2 disappeared when message 1 contained spoofed heading (structured refs):\n%s", gotStructured)
		}
		if utf8.RuneCountInString(gotStructured) > deliveryTextLimit {
			t.Fatalf("exceeded 700-rune budget (structured refs): %d", utf8.RuneCountInString(gotStructured))
		}
	})

	t.Run("plain watch without WatchReplyMode must not use reply formatter or claim approval mode", func(t *testing.T) {
		longText := "[看守触发 · 报警监控]\n" + strings.Repeat("这是一段普通看守规则的超长文本内容，用来测试截断行为。", 40)
		tr := &Trigger{
			ID: "t_plain_watch", Source: watchSource, Text: longText,
			WatchRuleID: "w_plain", WatchReplyMode: "",
		}
		var b strings.Builder
		writeDeliveryText(&b, tr, routerName, "duomu", longText, false)
		got := b.String()
		if strings.Contains(got, "人工审批") || strings.Contains(got, "--draft") {
			t.Fatalf("plain watch without WatchReplyMode was mislabeled as approval reply rule:\n%s", got)
		}
		if !strings.Contains(got, "duomu show t_plain_watch") {
			t.Fatalf("plain watch missing show hint:\n%s", got)
		}
	})
}

// Keep os import used if needed for orphan file assertions.
var _ = os.Stat
