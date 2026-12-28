package duomu

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type larkxProgressMock struct {
	mu          sync.Mutex
	sends       []extproto.Send
	edits       []extproto.ActionsDo
	recalls     []extproto.InboxLarkActionRequest
	editErr     error
	recallErr   error
	sendBlock   chan struct{}
	sendStarted chan struct{}
	seq         atomic.Int64
}

func newLarkxProgressFixture(t *testing.T) (*Super, *extHost, *extproto.Peer, *larkxProgressMock) {
	t.Helper()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	h := newExtHost(sp.s, sp, sp.dir)
	sp.s.ext = h
	mock := &larkxProgressMock{}

	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	m := fakeManifest(larkxID, "receive")
	m.Defaults.Conversations = "off"
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
	set := ExtSetting{ID: larkxID, Enabled: true, Chosen: true}
	r := &extRun{h: h, man: m, set: set, proc: extProcState{State: extRunning}}
	r.peer = extproto.NewPeer(a, a, "h", r.handle, nil)
	remote := extproto.NewPeer(b, b, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MChannelSend:
			var s extproto.Send
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, err
			}
			mock.mu.Lock()
			block := mock.sendBlock
			started := mock.sendStarted
			mock.sends = append(mock.sends, s)
			mock.mu.Unlock()
			if started != nil {
				select {
				case started <- struct{}{}:
				default:
				}
			}
			if block != nil {
				<-block
			}
			id := mock.seq.Add(1)
			return extproto.SendResult{MessageID: "7000" + strings.Repeat("0", 4) + string(rune('0'+id))}, nil
		case extproto.MActionsDo:
			var act extproto.ActionsDo
			if err := json.Unmarshal(raw, &act); err != nil {
				return nil, err
			}
			mock.mu.Lock()
			mock.edits = append(mock.edits, act)
			err := mock.editErr
			mock.mu.Unlock()
			if err != nil {
				return nil, err
			}
			return extproto.ActionResult{Text: "ok"}, nil
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mock.mu.Lock()
			mock.recalls = append(mock.recalls, req)
			err := mock.recallErr
			mock.mu.Unlock()
			if err != nil {
				return nil, err
			}
			return extproto.InboxLarkActionResult{}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	}, nil)
	h.cat[larkxID], h.sets[larkxID], h.runs[larkxID] = m, set, r
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())
	return sp, h, remote, mock
}

func TestLarkxConvProgressPlaceholderInPlaceEditAndRecall(t *testing.T) {
	sp, h, remote, mock := newLarkxProgressFixture(t)
	botReceive(t, remote, extproto.Message{ChatID: "31", ChatKind: chatGroup, ID: "seed"})
	conv, ok := h.store.conv(convID(larkxID, "31"))
	if !ok {
		t.Fatal("conversation not created")
	}
	thread := conv.threadOf("topic-1")
	started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := started.Add(larkxConvProgressFirst - time.Second)
	sp.nowFn = func() time.Time { return now }

	w := &Worker{
		Name: "larkx-long", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-1"),
		Status: "working", BusySince: started, TurnAt: started, ConvStartedAt: started,
	}
	sp.st.Workers[w.Name] = w
	req := sp.Ingest(larkSource, thread, "you", "排查 /secret/path 线上超时堆栈", "", w.Name, "ask-1")
	req.Status = "delivered"
	req.LarkRequest = &larkRequest{Actor: larkOwner}
	req.LarkText = "排查 /secret/path 线上超时堆栈"
	w.ConvTrigger = req.ID

	// 1. Before 40s threshold: no placeholder sent.
	sp.sendConvProgress()
	if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
		t.Fatalf("placeholder sent too early: %+v", outs)
	}

	// 2. At 40s: sends one lightweight placeholder anchored to the topic.
	now = started.Add(larkxConvProgressFirst)
	sp.sendConvProgress()
	waitFor(t, "initial placeholder sent and recorded", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return w.ConvProgressRef != "" && w.ConvProgressMsgID != ""
	})
	outs := h.store.outs("conv = ?", conv.ID)
	if len(outs) != 1 {
		t.Fatalf("got %d outbox items, want 1", len(outs))
	}
	if !outs[0].AutoProgress || outs[0].Kind != extproto.KindProgress || outs[0].ReplyTo != req.Ref || outs[0].Footer != "" {
		t.Fatalf("unexpected placeholder outbox item: %+v", outs[0])
	}
	if !strings.Contains(outs[0].Text, "处理中（已进行 40秒）") {
		t.Fatalf("unexpected placeholder text: %q", outs[0].Text)
	}
	if strings.Contains(outs[0].Text, "/secret/path") {
		t.Fatalf("placeholder leaked user/path text: %q", outs[0].Text)
	}
	placeholderMsgID := w.ConvProgressMsgID

	// Persisted across restart.
	persisted, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if got := persisted.Workers[w.Name]; got.ConvProgressMsgID != placeholderMsgID || got.ConvProgressRef != outs[0].Ref {
		t.Fatalf("progress placeholder state not persisted: %+v", got)
	}

	// 3. Before +60s refresh window: no edit, no extra send.
	now = started.Add(larkxConvProgressFirst + larkxConvProgressRefresh - time.Second)
	sp.sendConvProgress()
	mock.mu.Lock()
	if len(mock.edits) != 0 || len(mock.sends) != 1 {
		mock.mu.Unlock()
		t.Fatalf("unexpected activity before refresh interval: sends=%d edits=%d", len(mock.sends), len(mock.edits))
	}
	mock.mu.Unlock()

	// 4. At +60s with compacting state: edits the same placeholder in place, no new send.
	w.compacting = true
	now = started.Add(larkxConvProgressFirst + larkxConvProgressRefresh)
	sp.sendConvProgress()
	waitFor(t, "first in-place edit", func() bool {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return len(mock.edits) == 1
	})
	mock.mu.Lock()
	edit1 := mock.edits[0]
	sendCount := len(mock.sends)
	mock.mu.Unlock()
	if sendCount != 1 {
		t.Fatalf("refresh sent a new message instead of editing: sends=%d", sendCount)
	}
	if edit1.Name != "edit_message" || edit1.Args["chat"] != "31" || edit1.Args["message_id"] != placeholderMsgID || edit1.Args["ai_footer"] != false {
		t.Fatalf("unexpected edit_message args: %+v", edit1)
	}
	if txt, _ := edit1.Args["text"].(string); !strings.Contains(txt, "1分40秒") || !strings.Contains(txt, "整理上下文") {
		t.Fatalf("unexpected edited text: %q", txt)
	}

	// 5. Edit failure degrades silently without sending a duplicate message.
	w.compacting = false
	mock.mu.Lock()
	mock.editErr = extproto.Errorf(extproto.ErrUncertain, "编辑结果不确定")
	mock.mu.Unlock()
	now = now.Add(larkxConvProgressRefresh)
	sp.sendConvProgress()
	waitFor(t, "failed edit attempted once", func() bool {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return len(mock.edits) == 2
	})
	if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 1 {
		t.Fatalf("failed edit spammed new outbox items: %+v", outs)
	}

	// 6. Final answer is delivered -> placeholder is automatically recalled.
	if _, err := h.sendOutMessage(thread, "根因已定位并修复。", extproto.KindAnswer, runInfo{Agent: "claude"}, req.ID, nil, nil); err != nil {
		t.Fatalf("send final answer: %v", err)
	}
	sp.clearConvTriggerWithCleanup(w, req.ID, false)
	waitFor(t, "placeholder recalled after final answer", func() bool {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return len(mock.recalls) == 1
	})
	mock.mu.Lock()
	rec := mock.recalls[0]
	mock.mu.Unlock()
	if rec.Action != "recall" || rec.ChatID != "31" || rec.MessageID != placeholderMsgID {
		t.Fatalf("unexpected recall request: %+v", rec)
	}
	if w.ConvProgressRef != "" || w.ConvProgressMsgID != "" || !w.ConvProgressAt.IsZero() {
		t.Fatalf("worker progress state was not cleared: %+v", w)
	}
}

func TestLarkxConvProgressSkipsDocWatchAndCleansUpOnLateDeliveryOrError(t *testing.T) {
	t.Run("skips_doc_and_watch_rule", func(t *testing.T) {
		sp, h, remote, _ := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "32", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "32"))
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(2 * time.Minute) }

		// Watch-rule trigger must never emit auto-progress (would collide with watch quota/batch).
		thread := conv.threadOf("topic-w")
		w := &Worker{Name: "larkx-watch", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-w"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		watchTrig := sp.Ingest(watchSource, thread, "other", "watch hit", "", w.Name, "w-1")
		watchTrig.Status = "delivered"
		watchTrig.WatchRuleID = "rule-1"
		watchTrig.WatchOriginSource = larkSource
		watchTrig.WatchOriginThread = thread
		w.ConvTrigger = watchTrig.ID

		// Document worker must remain skipped.
		docThread := larkSource + ":doc:token1#comment1"
		wDoc := &Worker{Name: "larkx-doc", Kind: "claude", Thread: docThread, Conv: "larkx:doc:token1#comment1",
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[wDoc.Name] = wDoc
		docTrig := sp.Ingest(larkSource, docThread, "you", "doc ask", "", wDoc.Name, "doc-1")
		docTrig.Status = "delivered"
		wDoc.ConvTrigger = docTrig.ID

		sp.sendConvProgress()
		if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
			t.Fatalf("watch trigger emitted unexpected progress: %+v", outs)
		}
		if !wDoc.ConvProgressAt.IsZero() {
			t.Fatal("doc worker emitted unexpected progress")
		}
	})

	t.Run("late_placeholder_recalled_when_turn_already_settled", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		mock.sendBlock = make(chan struct{})
		mock.sendStarted = make(chan struct{}, 1)
		botReceive(t, remote, extproto.Message{ChatID: "33", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "33"))
		thread := conv.threadOf("topic-race")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-race", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-race"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "快速结束任务", "", w.Name, "ask-race")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		<-mock.sendStarted

		// Turn settles while placeholder send is still in flight.
		sp.clearConvTrigger(w, req.ID)
		close(mock.sendBlock)

		waitFor(t, "late placeholder automatically recalled", func() bool {
			mock.mu.Lock()
			defer mock.mu.Unlock()
			return len(mock.recalls) == 1
		})
	})

	t.Run("error_cleanup_recalls_placeholder_without_blocking", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		mock.recallErr = extproto.Errorf(extproto.ErrUncertain, "撤回失败降级")
		botReceive(t, remote, extproto.Message{ChatID: "34", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "34"))
		thread := conv.threadOf("topic-err")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-err", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-err"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "失败任务", "", w.Name, "ask-err")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder message id recorded", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})

		// Turn fails with no answer: clearConvTrigger triggers best-effort recall.
		sp.clearConvTrigger(w, req.ID)
		waitFor(t, "cleanup recall attempted on turn error", func() bool {
			mock.mu.Lock()
			defer mock.mu.Unlock()
			return len(mock.recalls) == 1
		})
	})
}
