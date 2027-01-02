package duomu

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type larkxProgressMock struct {
	mu               sync.Mutex
	sends            []extproto.Send
	sendStatusChecks []extproto.SendStatusRequest
	edits            []extproto.ActionsDo
	recalls          []extproto.InboxLarkActionRequest
	recallChecks     []extproto.InboxLarkActionRequest
	sendErr          error
	sendErrKind      string
	sendStatusFn     func(ref string) (extproto.SendStatusResult, error)
	editErr          error
	recallErr        error
	recallFn         func() error
	recallStatusFn   func(req extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error)
	sendBlock        chan struct{}
	sendBlockKind    string
	sendStarted      chan struct{}
	seq              atomic.Int64
}

func newLarkxProgressFixture(t *testing.T) (*Super, *extHost, *extproto.Peer, *larkxProgressMock) {
	t.Helper()
	sp, h, remote, mock, _ := newLarkxProgressFixtureWithHerdr(t)
	return sp, h, remote, mock
}

func newLarkxProgressFixtureWithHerdr(t *testing.T) (*Super, *extHost, *extproto.Peer, *larkxProgressMock, *fakeHerdr) {
	t.Helper()
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	h := newExtHost(sp.s, sp, sp.dir)
	sp.s.setExt(h)
	mock := &larkxProgressMock{}

	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	m := fakeManifest(larkxID, "receive")
	m.Defaults.Conversations = "off"
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox, capSendImages, capSendFiles)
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
			blockKind := mock.sendBlockKind
			started := mock.sendStarted
			sErr := mock.sendErr
			sErrKind := mock.sendErrKind
			mock.sends = append(mock.sends, s)
			mock.mu.Unlock()
			shouldBlock := block != nil && (blockKind == "" || blockKind == s.Kind)
			if started != nil && (blockKind == "" || blockKind == s.Kind) {
				select {
				case started <- struct{}{}:
				default:
				}
			}
			if shouldBlock {
				<-block
			}
			if sErr != nil && (sErrKind == "" || sErrKind == s.Kind) {
				return nil, sErr
			}
			id := mock.seq.Add(1)
			return extproto.SendResult{MessageID: "7000" + strings.Repeat("0", 4) + string(rune('0'+id))}, nil
		case extproto.MChannelSendStatus:
			var req extproto.SendStatusRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mock.mu.Lock()
			mock.sendStatusChecks = append(mock.sendStatusChecks, req)
			fn := mock.sendStatusFn
			mock.mu.Unlock()
			if fn != nil {
				return fn(req.Ref)
			}
			return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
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
			if req.Action == "recall_status" || req.Action == "read_message" {
				mock.mu.Lock()
				mock.recallChecks = append(mock.recallChecks, req)
				fn := mock.recallStatusFn
				mock.mu.Unlock()
				if fn != nil {
					return fn(req)
				}
				return extproto.InboxLarkActionResult{RecallStatus: "present"}, nil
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
	return sp, h, remote, mock, fh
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

func TestLarkxConvProgressStopAndExitRecallPlaceholder(t *testing.T) {
	t.Run("stop_worker_recalls_delivered_placeholder", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "35", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "35"))
		thread := conv.threadOf("topic-stop")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{
			Name: "larkx-stop", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-stop"),
			Status: "working", BusySince: started, ConvStartedAt: started, CreatedAt: started,
		}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "长任务待停止", "", w.Name, "ask-stop")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered before stop", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		msgID := w.ConvProgressMsgID
		progRef := w.ConvProgressRef

		if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
			t.Fatalf("stopWorker: %v", err)
		}
		waitFor(t, "stopWorker recalls delivered placeholder", func() bool {
			mock.mu.Lock()
			recalled := len(mock.recalls)
			mock.mu.Unlock()
			o := h.store.out(progRef)
			return recalled == 1 && o != nil && o.ProgressRecalled
		})
		sp.mu.Lock()
		stopped, ended, trig, progID := w.Stopped, w.Ended, w.ConvTrigger, w.ConvProgressMsgID
		sp.mu.Unlock()
		if !stopped || !ended || trig != "" || progID != "" {
			t.Fatalf("worker state not settled on stop: stopped=%v ended=%v trig=%q progID=%q", stopped, ended, trig, progID)
		}
		mock.mu.Lock()
		gotRecall := mock.recalls[0]
		mock.mu.Unlock()
		if gotRecall.Action != "recall" || gotRecall.ChatID != "35" || gotRecall.MessageID != msgID {
			t.Fatalf("unexpected recall on stop: %+v", gotRecall)
		}
	})

	t.Run("worker_dead_recalls_delivered_placeholder", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "36", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "36"))
		thread := conv.threadOf("topic-dead")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{
			Name: "larkx-dead", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-dead"),
			Status: "working", BusySince: started, ConvStartedAt: started, CreatedAt: started,
			CompletionSeq: 1,
		}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "长任务 CLI 退出", "", w.Name, "ask-dead")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered before CLI exit", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		msgID := w.ConvProgressMsgID
		progRef := w.ConvProgressRef

		sp.workerDead(t.Context(), w)
		waitFor(t, "workerDead recalls delivered placeholder", func() bool {
			mock.mu.Lock()
			recalled := len(mock.recalls)
			mock.mu.Unlock()
			o := h.store.out(progRef)
			return recalled == 1 && o != nil && o.ProgressRecalled
		})
		sp.mu.Lock()
		trig, progID := w.ConvTrigger, w.ConvProgressMsgID
		sp.mu.Unlock()
		if trig != "" || progID != "" {
			t.Fatalf("worker progress not cleared on workerDead: trig=%q progID=%q", trig, progID)
		}
		mock.mu.Lock()
		gotRecall := mock.recalls[0]
		mock.mu.Unlock()
		if gotRecall.Action != "recall" || gotRecall.ChatID != "36" || gotRecall.MessageID != msgID {
			t.Fatalf("unexpected recall on workerDead: %+v", gotRecall)
		}
	})
}

func TestLarkxConvProgressFinalReplyEarlyFailureAndUncertainRecall(t *testing.T) {
	t.Run("missing_attachment_early_failure_recalls_placeholder", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "37", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "37"))
		thread := conv.threadOf("topic-att")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-att", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-att"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "发个附件报告", "", w.Name, "ask-att")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		progMsgID := w.ConvProgressMsgID
		progRef := w.ConvProgressRef

		// Pause runner while enqueueing an attachment answer so we can delete the
		// staged file on disk before trySendOne executes (reproducing early failure).
		run := h.runs[larkxID]
		h.mu.Lock()
		delete(h.runs, larkxID)
		h.mu.Unlock()

		ans, err := h.sendOutFiles(thread, "附上排查报告", extproto.KindAnswer, runInfo{Agent: "claude"}, req.ID, []sendFile{
			{Name: "report.txt", Mime: "text/plain", Data: base64.StdEncoding.EncodeToString([]byte("hello"))},
		})
		if err != nil {
			t.Fatalf("sendOutFiles: %v", err)
		}
		if len(ans.Files) != 1 {
			t.Fatalf("expected 1 outbox file, got %+v", ans.Files)
		}
		if err := os.Remove(ans.Files[0].Path); err != nil {
			t.Fatalf("remove attachment: %v", err)
		}
		sp.clearConvTriggerWithCleanup(w, req.ID, false)

		h.mu.Lock()
		h.runs[larkxID] = run
		h.mu.Unlock()
		h.trySendOne(run, ans)

		storedAns := h.store.out(ans.Ref)
		if storedAns == nil || storedAns.State != extproto.DeliveryFailed {
			t.Fatalf("expected answer to fail early on missing attachment, got %+v", storedAns)
		}
		waitFor(t, "placeholder recalled on missing attachment failure", func() bool {
			mock.mu.Lock()
			recalled := len(mock.recalls)
			mock.mu.Unlock()
			o := h.store.out(progRef)
			return recalled == 1 && o != nil && o.ProgressRecalled
		})
		mock.mu.Lock()
		got := mock.recalls[0]
		mock.mu.Unlock()
		if got.MessageID != progMsgID {
			t.Fatalf("recalled wrong message %q, want %q", got.MessageID, progMsgID)
		}
	})

	t.Run("auth_recheck_early_failure_recalls_placeholder", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "38", ChatKind: chatGroup, ID: "seed"})
		conv, _, err := h.store.changeConv(convID(larkxID, "38"), func(c *InboxConv) error {
			prev := *c
			c.On = true
			c.Anyone = true
			return c.setLarkAccess(prev, nil)
		})
		if err != nil {
			t.Fatalf("enable public group: %v", err)
		}
		thread := conv.threadOf("topic-auth")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-auth", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-auth"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "member", "群友提问", "", w.Name, "ask-auth")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkMember, PublicEpoch: conv.LarkPublicEpoch}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		progMsgID := w.ConvProgressMsgID
		progRef := w.ConvProgressRef

		// Enqueue final answer while offline, then revoke public group authorization before send.
		run := h.runs[larkxID]
		h.mu.Lock()
		delete(h.runs, larkxID)
		h.mu.Unlock()

		ans, err := h.sendOutMessage(thread, "最终回复", extproto.KindAnswer, runInfo{Agent: "claude"}, req.ID, nil, nil)
		if err != nil {
			t.Fatalf("sendOutMessage: %v", err)
		}
		sp.clearConvTriggerWithCleanup(w, req.ID, false)

		if _, _, err := h.store.changeConv(conv.ID, func(c *InboxConv) error {
			prev := *c
			c.Anyone = false
			return c.setLarkAccess(prev, nil)
		}); err != nil {
			t.Fatalf("revoke access: %v", err)
		}

		h.mu.Lock()
		h.runs[larkxID] = run
		h.mu.Unlock()
		h.trySendOne(run, ans)

		storedAns := h.store.out(ans.Ref)
		if storedAns == nil || storedAns.State != extproto.DeliveryFailed {
			t.Fatalf("expected answer to fail on revoked auth, got %+v", storedAns)
		}
		waitFor(t, "placeholder recalled on auth recheck failure", func() bool {
			mock.mu.Lock()
			recalled := len(mock.recalls)
			mock.mu.Unlock()
			o := h.store.out(progRef)
			return recalled == 1 && o != nil && o.ProgressRecalled
		})
		mock.mu.Lock()
		got := mock.recalls[0]
		mock.mu.Unlock()
		if got.MessageID != progMsgID {
			t.Fatalf("recalled wrong message %q, want %q", got.MessageID, progMsgID)
		}
	})

	t.Run("uncertain_final_reply_recalls_placeholder_and_never_resends", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "39", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "39"))
		thread := conv.threadOf("topic-unc")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-unc", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-unc"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "不确定结果测试", "", w.Name, "ask-unc")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		progMsgID := w.ConvProgressMsgID
		progRef := w.ConvProgressRef

		mock.mu.Lock()
		mock.sendErr = extproto.Errorf(extproto.ErrUncertain, "network split after write")
		mock.sendErrKind = extproto.KindAnswer
		mock.mu.Unlock()

		ans, err := h.sendOutMessage(thread, "最终回复可能已达", extproto.KindAnswer, runInfo{Agent: "claude"}, req.ID, nil, nil)
		if err != nil {
			t.Fatalf("sendOutMessage: %v", err)
		}
		sp.clearConvTriggerWithCleanup(w, req.ID, false)

		waitFor(t, "answer settles uncertain and placeholder recalled", func() bool {
			stored := h.store.out(ans.Ref)
			prog := h.store.out(progRef)
			mock.mu.Lock()
			recalled := len(mock.recalls)
			mock.mu.Unlock()
			return stored != nil && stored.State == extproto.DeliveryUncertain && recalled == 1 && prog != nil && prog.ProgressRecalled
		})

		// Main reply stays terminal DeliveryUncertain and retrySends must NOT resend it.
		h.retrySends(h.runs[larkxID])
		mock.mu.Lock()
		answerSends := 0
		for _, s := range mock.sends {
			if s.Kind == extproto.KindAnswer {
				answerSends++
			}
		}
		got := mock.recalls[0]
		mock.mu.Unlock()
		if answerSends != 1 {
			t.Fatalf("uncertain main reply was resent: answerSends=%d, want 1", answerSends)
		}
		if got.MessageID != progMsgID {
			t.Fatalf("recalled wrong message %q, want %q", got.MessageID, progMsgID)
		}
	})
}

func TestLarkxConvProgressRestartAndRetrySinglePlaceholder(t *testing.T) {
	t.Run("restart_with_empty_worker_ref_reuses_persisted_placeholder", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "40", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "40"))
		thread := conv.threadOf("topic-restart")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		now := started.Add(larkxConvProgressFirst)
		sp.nowFn = func() time.Time { return now }

		w := &Worker{Name: "larkx-restart", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-restart"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "重启去重测试", "", w.Name, "ask-restart")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		// First placeholder delivered and recorded in ext_outbox.
		sp.sendConvProgress()
		waitFor(t, "initial placeholder sent", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressRef != "" && w.ConvProgressMsgID != ""
		})
		origRef := w.ConvProgressRef
		origMsgID := w.ConvProgressMsgID

		// Simulate hub restart restoring worker snapshot taken BEFORE ref/msgID commit.
		sp.mu.Lock()
		w.ConvProgressRef = ""
		w.ConvProgressMsgID = ""
		sp.mu.Unlock()

		// Advance 60s: must reuse persisted ref & message ID and edit in place, NEVER send a 2nd placeholder.
		now = now.Add(larkxConvProgressRefresh)
		sp.sendConvProgress()
		waitFor(t, "in-place edit after simulated restart", func() bool {
			mock.mu.Lock()
			defer mock.mu.Unlock()
			return len(mock.edits) == 1
		})
		mock.mu.Lock()
		sendCount := len(mock.sends)
		edit := mock.edits[0]
		mock.mu.Unlock()
		if sendCount != 1 {
			t.Fatalf("restart sent a duplicate placeholder: sends=%d, want 1", sendCount)
		}
		if edit.Args["message_id"] != origMsgID {
			t.Fatalf("edited message_id = %v, want %q", edit.Args["message_id"], origMsgID)
		}
		if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 1 {
			t.Fatalf("expected 1 outbox row, got %d", len(outs))
		}
		sp.mu.Lock()
		gotRef, gotMsgID := w.ConvProgressRef, w.ConvProgressMsgID
		sp.mu.Unlock()
		if gotRef != origRef || gotMsgID != origMsgID {
			t.Fatalf("worker did not re-hydrate ref/msgID: got (%q, %q), want (%q, %q)", gotRef, gotMsgID, origRef, origMsgID)
		}
	})

	t.Run("direct_duplicate_sendOutAutoProgress_reuses_unique_outbox_row", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "41", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "41"))
		thread := conv.threadOf("topic-tx")
		w := &Worker{Name: "larkx-tx", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-tx"), Status: "working"}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "事务唯一键测试", "", w.Name, "ask-tx")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		first, reused1, err := h.sendOutAutoProgress(thread, "处理中（已进行 40秒）…", req.ID)
		if err != nil || reused1 || first == nil {
			t.Fatalf("first sendOutAutoProgress = (%+v, %v, %v)", first, reused1, err)
		}
		waitFor(t, "first auto progress delivered", func() bool {
			o := h.store.out(first.Ref)
			return o != nil && o.State == extproto.DeliverySent && o.MessageID != ""
		})

		second, reused2, err := h.sendOutAutoProgress(thread, "处理中（已进行 1分40秒）…", req.ID)
		if err != nil {
			t.Fatalf("second sendOutAutoProgress error: %v", err)
		}
		if !reused2 || second == nil || second.Ref != first.Ref {
			t.Fatalf("second sendOutAutoProgress = (%+v, %v), want reused ref %q", second, reused2, first.Ref)
		}
		if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 1 {
			t.Fatalf("expected 1 outbox row, got %d", len(outs))
		}
		mock.mu.Lock()
		sends := len(mock.sends)
		mock.mu.Unlock()
		if sends != 1 {
			t.Fatalf("duplicate auto progress sent %d messages, want 1", sends)
		}
	})

	t.Run("same_turn_resume_retry_reuses_single_placeholder", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "42", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "42"))
		thread := conv.threadOf("topic-retry")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		now := started.Add(larkxConvProgressFirst)
		sp.nowFn = func() time.Time { return now }

		w := &Worker{Name: "larkx-retry", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-retry"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "同轮重试测试", "", w.Name, "ask-retry")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "initial placeholder sent before blip", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		origMsgID := w.ConvProgressMsgID

		// Simulate transient blip pause (ResumeAt set) -> no progress while paused.
		w.planStop("transient 502", now)
		now = now.Add(larkxConvProgressRefresh)
		sp.sendConvProgress()
		mock.mu.Lock()
		if len(mock.sends) != 1 || len(mock.edits) != 0 {
			mock.mu.Unlock()
			t.Fatalf("sent progress while paused for retry: sends=%d edits=%d", len(mock.sends), len(mock.edits))
		}
		mock.mu.Unlock()

		// Simulate resume of the same turn, even if worker ref/msgID were cleared.
		w.ResumeAt = time.Time{}
		w.Status = "working"
		w.BusySince = now
		w.ConvProgressRef = ""
		w.ConvProgressMsgID = ""
		sp.sendConvProgress()
		waitFor(t, "resumed same-turn edits existing placeholder", func() bool {
			mock.mu.Lock()
			defer mock.mu.Unlock()
			return len(mock.edits) == 1
		})
		mock.mu.Lock()
		sends, editMsgID := len(mock.sends), mock.edits[0].Args["message_id"]
		mock.mu.Unlock()
		if sends != 1 || editMsgID != origMsgID {
			t.Fatalf("same-turn retry sends=%d editMsgID=%v, want sends=1 editMsgID=%q", sends, editMsgID, origMsgID)
		}
	})
}

func TestSentAutoProgressOutsDirectSQLFilter(t *testing.T) {
	sp, h, remote, _ := newLarkxProgressFixture(t)
	botReceive(t, remote, extproto.Message{ChatID: "43", ChatKind: chatGroup, ID: "seed"})
	conv, _ := h.store.conv(convID(larkxID, "43"))
	now := time.Now()

	// Seed a mix of outbox rows in the same conversation.
	items := []*OutboxItem{
		{Ref: "o_ans", Conv: conv.ID, Kind: extproto.KindAnswer, Trigger: "t1", State: extproto.DeliverySent, MessageID: "m_ans", At: now},
		{Ref: "o_manual_prog", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t1", State: extproto.DeliverySent, MessageID: "m_man", AutoProgress: false, At: now},
		{Ref: "o_other_trig", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t2", State: extproto.DeliverySent, MessageID: "m_t2", AutoProgress: true, At: now},
		{Ref: "o_pending", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t3", State: outPending, AutoProgress: true, At: now},
		{Ref: "o_recalled", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t4", State: extproto.DeliverySent, MessageID: "m_rec", AutoProgress: true, ProgressRecalled: true, At: now},
		{Ref: "o_match", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t1", State: extproto.DeliverySent, MessageID: "m_ok", AutoProgress: true, At: now},
	}
	for _, it := range items {
		if err := h.store.putOut(it); err != nil {
			t.Fatalf("putOut %s: %v", it.Ref, err)
		}
	}

	got := h.store.sentAutoProgressOuts(conv.ID, "t1")
	if len(got) != 1 || got[0].Ref != "o_match" || got[0].MessageID != "m_ok" {
		t.Fatalf("sentAutoProgressOuts returned %+v, want only o_match", got)
	}
	if recalled := h.store.sentAutoProgressOuts(conv.ID, "t4"); len(recalled) != 0 {
		t.Fatalf("expected recalled progress to be excluded, got %+v", recalled)
	}
	// Mark o_match recalled and verify SQL excludes it too.
	h.store.markAutoProgressRecalled("o_match")
	if after := h.store.sentAutoProgressOuts(conv.ID, "t1"); len(after) != 0 {
		t.Fatalf("expected newly recalled progress to be excluded, got %+v", after)
	}
	_ = sp
}

func TestLarkxConvProgressOutOfOrderAckAndReconnectRecallRecovery(t *testing.T) {
	t.Run("final_reply_sent_before_placeholder_ack_still_recalls_while_trigger_active", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		mock.sendBlock = make(chan struct{})
		mock.sendBlockKind = extproto.KindProgress
		mock.sendStarted = make(chan struct{}, 1)

		botReceive(t, remote, extproto.Message{ChatID: "44", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "44"))
		thread := conv.threadOf("topic-ooo")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-ooo", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-ooo"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "乱序 ACK 测试", "", w.Name, "ask-ooo")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		// 1. Placeholder send starts and blocks in flight (still pending).
		sp.sendConvProgress()
		<-mock.sendStarted
		progOut := h.store.autoProgressOut(conv.ID, req.ID)
		if progOut == nil || progOut.State != outPending {
			t.Fatalf("expected pending placeholder, got %+v", progOut)
		}

		// 2. Final answer settles DeliverySent BEFORE placeholder ACK, while w.ConvTrigger is still set.
		ans, err := h.sendOutMessage(thread, "最终回复先达。", extproto.KindAnswer, runInfo{Agent: "claude"}, req.ID, nil, nil)
		if err != nil {
			t.Fatalf("sendOutMessage: %v", err)
		}
		waitFor(t, "final answer settles sent first", func() bool {
			o := h.store.out(ans.Ref)
			return o != nil && o.State == extproto.DeliverySent
		})

		// 3. Placeholder ACK lands while w.ConvTrigger is STILL active -> must still recall!
		close(mock.sendBlock)
		waitFor(t, "late placeholder recalled despite active ConvTrigger", func() bool {
			mock.mu.Lock()
			recalled := len(mock.recalls)
			mock.mu.Unlock()
			o := h.store.out(progOut.Ref)
			return recalled == 1 && o != nil && o.ProgressRecalled && len(h.store.pendingProgressRecalls()) == 0
		})

		// 4. Worker clears ConvTrigger with recallProgress=false (answerQueued path).
		sp.clearConvTriggerWithCleanup(w, req.ID, false)
		mock.mu.Lock()
		recalls := len(mock.recalls)
		mock.mu.Unlock()
		if recalls != 1 {
			t.Fatalf("recalls = %d, want 1", recalls)
		}
	})

	t.Run("durable_recall_todo_recovers_after_disconnect_and_reconnect", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "45", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "45"))
		thread := conv.threadOf("topic-reconn")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-reconn", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-reconn"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "重连恢复撤回测试", "", w.Name, "ask-reconn")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		progRef := w.ConvProgressRef
		progMsgID := w.ConvProgressMsgID

		// Enqueue final answer, then simulate connector disconnect right as terminal
		// state commits (hook cannot reach connector before restart/reconnect).
		run := h.runs[larkxID]
		h.mu.Lock()
		delete(h.runs, larkxID)
		h.mu.Unlock()

		ans, err := h.sendOutMessage(thread, "离线前落库回复。", extproto.KindAnswer, runInfo{Agent: "claude"}, req.ID, nil, nil)
		if err != nil {
			t.Fatalf("sendOutMessage: %v", err)
		}
		sp.clearConvTriggerWithCleanup(w, req.ID, false)

		// Deliver receipt while runner is detached -> terminal state + recall todo commit atomically.
		if err := h.delivered(run, extproto.Delivery{Ref: ans.Ref, State: extproto.DeliverySent, MessageID: "m_ans_45"}); err != nil {
			t.Fatalf("delivered: %v", err)
		}
		todos := h.store.pendingProgressRecalls()
		if len(todos) != 1 || todos[0].Conv != conv.ID || todos[0].MsgID != progMsgID || todos[0].Ref != progRef {
			t.Fatalf("expected 1 persisted recall todo, got %+v", todos)
		}
		mock.mu.Lock()
		if len(mock.recalls) != 0 {
			mock.mu.Unlock()
			t.Fatalf("expected 0 recalls while disconnected, got %d", len(mock.recalls))
		}
		mock.mu.Unlock()

		// Reconnect runner and drain via retrySends -> persisted todo is recalled and cleared.
		h.mu.Lock()
		h.runs[larkxID] = run
		h.mu.Unlock()
		h.retrySends(run)

		mock.mu.Lock()
		recalls := append([]extproto.InboxLarkActionRequest(nil), mock.recalls...)
		mock.mu.Unlock()
		if len(recalls) != 1 || recalls[0].MessageID != progMsgID {
			t.Fatalf("expected reconnect recall for %q, got %+v", progMsgID, recalls)
		}
		if rem := h.store.pendingProgressRecalls(); len(rem) != 0 {
			t.Fatalf("expected recall queue drained, got %+v", rem)
		}
		if o := h.store.out(progRef); o == nil || !o.ProgressRecalled {
			t.Fatalf("expected placeholder marked recalled, got %+v", o)
		}
	})

	t.Run("recall_timeout_recovers_with_read_only_check", func(t *testing.T) {
		sp, h, remote, mock := newLarkxProgressFixture(t)
		botReceive(t, remote, extproto.Message{ChatID: "46", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "46"))
		thread := conv.threadOf("topic-tr")
		started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return started.Add(larkxConvProgressFirst) }

		w := &Worker{Name: "larkx-tr", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-tr"),
			Status: "working", BusySince: started, ConvStartedAt: started}
		sp.st.Workers[w.Name] = w
		req := sp.Ingest(larkSource, thread, "you", "瞬时超时重连测试", "", w.Name, "ask-tr")
		req.Status = "delivered"
		req.LarkRequest = &larkRequest{Actor: larkOwner}
		w.ConvTrigger = req.ID

		sp.sendConvProgress()
		waitFor(t, "placeholder delivered", func() bool {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return w.ConvProgressMsgID != ""
		})
		progRef, progMsgID := w.ConvProgressRef, w.ConvProgressMsgID

		mock.mu.Lock()
		mock.recallErr = extproto.Errorf(extproto.ErrTimeout, "transient rpc timeout")
		mock.recallStatusFn = func(extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
			return extproto.InboxLarkActionResult{RecallStatus: "recalled"}, nil
		}
		mock.mu.Unlock()

		sp.clearConvTrigger(w, req.ID)
		waitFor(t, "first transient recall attempted", func() bool {
			mock.mu.Lock()
			defer mock.mu.Unlock()
			return len(mock.recalls) == 1
		})
		waitFor(t, "timed-out recall returned", func() bool {
			_, busy := h.progressRecalling.Load(conv.ID + "\x00" + progMsgID)
			return !busy
		})
		h.retrySends(h.runs[larkxID])

		mock.mu.Lock()
		writes, checks := len(mock.recalls), len(mock.recallChecks)
		mock.mu.Unlock()
		if writes != 1 || checks != 1 {
			t.Fatalf("expected one recall and one read-only check, got writes=%d checks=%d", writes, checks)
		}
		if rem := h.store.pendingProgressRecalls(); len(rem) != 0 {
			t.Fatalf("expected recall queue drained after retry, got %+v", rem)
		}
		if o := h.store.out(progRef); o == nil || !o.ProgressRecalled {
			t.Fatalf("expected placeholder marked recalled, got %+v", o)
		}
	})
}

func TestOpenDBMigratesLegacyDuplicateAutoProgressRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := rawDB.Exec(`CREATE TABLE ext_outbox (ref TEXT PRIMARY KEY, conv TEXT NOT NULL, at INTEGER NOT NULL, state TEXT NOT NULL, data TEXT NOT NULL);`); err != nil {
		rawDB.Close()
		t.Fatalf("create legacy ext_outbox: %v", err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	dup1 := OutboxItem{
		Ref: "o_dup_1", Conv: "larkx:oc_legacy", Kind: extproto.KindProgress, Trigger: "t_dup",
		State: extproto.DeliverySent, MessageID: "om_dup_1", AutoProgress: true, At: now,
	}
	dup2 := OutboxItem{
		Ref: "o_dup_2", Conv: "larkx:oc_legacy", Kind: extproto.KindProgress, Trigger: "t_dup",
		State: extproto.DeliverySent, MessageID: "om_dup_2", AutoProgress: true, At: now.Add(60 * time.Second),
	}
	for _, it := range []OutboxItem{dup1, dup2} {
		b, _ := json.Marshal(&it)
		if _, err := rawDB.Exec(`INSERT INTO ext_outbox(ref, conv, at, state, data) VALUES(?,?,?,?,?)`,
			it.Ref, it.Conv, it.At.Unix(), it.State, string(b)); err != nil {
			rawDB.Close()
			t.Fatalf("insert %s: %v", it.Ref, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	// Opening with openDB must deduplicate cleanly instead of failing with UNIQUE constraint (2067).
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB failed on legacy duplicate auto_progress rows: %v", err)
	}
	defer db.Close()

	st := &extStore{db: db}
	outs := st.outs("conv = ?", "larkx:oc_legacy")
	if len(outs) != 2 {
		t.Fatalf("expected both history rows preserved, got %d", len(outs))
	}
	o1, o2 := st.out("o_dup_1"), st.out("o_dup_2")
	if o1 == nil || !o1.AutoProgress || o1.LegacyDupProgress {
		t.Fatalf("expected o_dup_1 kept as canonical auto_progress key, got %+v", o1)
	}
	if o2 == nil || o2.AutoProgress || !o2.LegacyDupProgress {
		t.Fatalf("expected o_dup_2 demoted with LegacyDupProgress, got %+v", o2)
	}
	todos := st.pendingProgressRecalls()
	if len(todos) != 1 || todos[0].Conv != "larkx:oc_legacy" || todos[0].MsgID != "om_dup_2" || todos[0].Ref != "o_dup_2" {
		t.Fatalf("expected demoted delivered duplicate queued for recall, got %+v", todos)
	}

	// Unique index must now enforce at most one auto_progress key per (conv, trigger).
	dup3 := OutboxItem{
		Ref: "o_dup_3", Conv: "larkx:oc_legacy", Kind: extproto.KindProgress, Trigger: "t_dup",
		State: outPending, AutoProgress: true, At: now.Add(2 * time.Minute),
	}
	if err := putOut(db, &dup3); err == nil {
		t.Fatal("expected unique index to reject new duplicate auto_progress row")
	}
}

func TestLarkxConvProgressTickBlockedToIdleInterruptionRecallsPlaceholder(t *testing.T) {
	sp, h, remote, mock, fh := newLarkxProgressFixtureWithHerdr(t)
	botReceive(t, remote, extproto.Message{ChatID: "47", ChatKind: chatGroup, ID: "seed"})
	conv, _ := h.store.conv(convID(larkxID, "47"))
	thread := conv.threadOf("topic-int")
	started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := started.Add(larkxConvProgressFirst)
	sp.nowFn = func() time.Time { return now }

	paneID := fh.add("w47", "larkx-int", "larkx-int", "claude", sp.dir)
	fh.panes[paneID].status = "blocked"
	w := &Worker{
		Name: "larkx-int", Kind: "claude", PaneID: paneID, WorkspaceID: "w47",
		Thread: thread, Conv: conv.convKey("topic-int"),
		Status: "blocked", CompletionSeq: 0, BusySince: started, ConvStartedAt: started, CreatedAt: started,
	}
	sp.st.Workers[w.Name] = w
	req := sp.Ingest(larkSource, thread, "you", "在线中断测试", "", w.Name, "ask-int")
	req.Status = "delivered"
	req.LarkRequest = &larkRequest{Actor: larkOwner}
	w.ConvTrigger = req.ID

	// Deliver placeholder while worker is blocked on a dialog.
	sp.sendConvProgress()
	waitFor(t, "placeholder delivered while blocked", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return w.ConvProgressMsgID != ""
	})
	progRef := w.ConvProgressRef
	progMsgID := w.ConvProgressMsgID

	// Feed real tick path: blocked -> idle, CompletionSeq unchanged (0), no draft/background.
	fh.mu.Lock()
	fh.panes[paneID].status = "idle"
	fh.mu.Unlock()
	sp.tick(t.Context())

	waitFor(t, "interrupted larkx worker recalls placeholder via tick", func() bool {
		mock.mu.Lock()
		recalled := len(mock.recalls)
		mock.mu.Unlock()
		o := h.store.out(progRef)
		return recalled == 1 && o != nil && o.ProgressRecalled && len(h.store.pendingProgressRecalls()) == 0
	})
	sp.mu.Lock()
	status, trig, progID := w.Status, w.ConvTrigger, w.ConvProgressMsgID
	sp.mu.Unlock()
	if status != "idle" || trig != "" || progID != "" {
		t.Fatalf("expected worker idle with cleared turn state, got status=%q trig=%q progID=%q", status, trig, progID)
	}
	mock.mu.Lock()
	got := mock.recalls[0]
	mock.mu.Unlock()
	if got.Action != "recall" || got.ChatID != "47" || got.MessageID != progMsgID {
		t.Fatalf("unexpected recall on tick interruption: %+v", got)
	}
}

func TestAutoProgressQueriesUsePartialIndex(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "idx.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	checkPlan := func(name, query string, args ...any) {
		t.Helper()
		rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("%s EXPLAIN failed: %v", name, err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatalf("%s scan plan: %v", name, err)
			}
			details = append(details, detail)
		}
		plan := strings.Join(details, " | ")
		if !strings.Contains(plan, "USING INDEX ext_outbox_auto_progress") {
			t.Fatalf("%s did not use partial index ext_outbox_auto_progress; plan=%s", name, plan)
		}
	}

	checkPlan("autoProgressOutExec",
		`SELECT data FROM ext_outbox WHERE `+autoProgressLookupWhere+` LIMIT 1`,
		"larkx:oc_1", "t1")
	checkPlan("sentAutoProgressOuts",
		`SELECT data FROM ext_outbox WHERE `+sentAutoProgressLookupWhere+` ORDER BY at`,
		"larkx:oc_1", "t1", extproto.DeliverySent)
}

func openLarkxProgressFixtureOnDir(t *testing.T, dir string, mock *larkxProgressMock) (*Super, *extHost, *extproto.Peer, func()) {
	t.Helper()
	fh := newFakeHerdr(t)
	herdr := newHerdr("", "test", dir)
	herdr.local.conn.dial = fh.dial
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB(%s): %v", dir, err)
	}
	st, err := loadState(db)
	if err != nil {
		db.Close()
		t.Fatalf("loadState: %v", err)
	}
	srv := &Server{herdr: herdr, home: dir}
	sp := &Super{
		s: srv, db: db, dir: dir, bin: "duomu", st: st,
		subs: map[chan struct{}]bool{}, routerWakeCh: make(chan struct{}, 1), routerDebounceDisabled: true,
		lastScreen: map[string]screenMark{}, transcripts: map[string]*transcript{}, noAgent: map[string]time.Time{},
		unanswered: map[string]time.Time{},
	}
	h := newExtHost(srv, sp, dir)
	srv.setExt(h)

	a, b := net.Pipe()
	m := fakeManifest(larkxID, "receive")
	m.Defaults.Conversations = "off"
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox, capSendImages, capSendFiles)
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
			mock.sends = append(mock.sends, s)
			sErr := mock.sendErr
			mock.mu.Unlock()
			if sErr != nil {
				return nil, sErr
			}
			id := mock.seq.Add(1)
			return extproto.SendResult{MessageID: "7100000" + string(rune('0'+id))}, nil
		case extproto.MChannelSendStatus:
			var req extproto.SendStatusRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mock.mu.Lock()
			mock.sendStatusChecks = append(mock.sendStatusChecks, req)
			fn := mock.sendStatusFn
			mock.mu.Unlock()
			if fn != nil {
				return fn(req.Ref)
			}
			return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Action == "recall_status" || req.Action == "read_message" {
				mock.mu.Lock()
				mock.recallChecks = append(mock.recallChecks, req)
				fn := mock.recallStatusFn
				mock.mu.Unlock()
				if fn != nil {
					return fn(req)
				}
				return extproto.InboxLarkActionResult{RecallStatus: "present"}, nil
			}
			mock.mu.Lock()
			mock.recalls = append(mock.recalls, req)
			err, fn := mock.recallErr, mock.recallFn
			mock.mu.Unlock()
			if fn != nil {
				err = fn()
			}
			if err != nil {
				return nil, err
			}
			return extproto.InboxLarkActionResult{}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	}, nil)
	h.cat[larkxID], h.sets[larkxID], h.runs[larkxID] = m, set, r
	ctx, cancel := context.WithCancel(t.Context())
	go r.peer.Serve(ctx)
	go remote.Serve(ctx)
	closeFn := sync.OnceFunc(func() {
		cancel()
		a.Close()
		b.Close()
		if err := db.Close(); err != nil {
			t.Errorf("close SQLite: %v", err)
		}
	})
	return sp, h, remote, closeFn
}

// Regression for R3 1/3: legacy DB migration with 1 sent + 1 pending duplicate
// must never resend the demoted pending duplicate, preserves history, and runs
// read-only ref receipt verification to recall any duplicate that did go out.
func TestMigrateLegacyPendingDuplicateAutoProgressNeverResendsAndRecallsIfSent(t *testing.T) {
	seedLegacyDB := func(t *testing.T, dir string) {
		t.Helper()
		dbPath := filepath.Join(dir, "herd.db")
		rawDB, err := sql.Open("sqlite", "file:"+dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
		}
		// Seed a legacy DB (including pre-R4 ext_progress_recalls without state/checks columns).
		if _, err := rawDB.Exec(`
			CREATE TABLE ext_convs (id TEXT PRIMARY KEY, ext TEXT NOT NULL, last_at INTEGER NOT NULL, data TEXT NOT NULL);
			CREATE TABLE ext_outbox (ref TEXT PRIMARY KEY, conv TEXT NOT NULL, at INTEGER NOT NULL, state TEXT NOT NULL, data TEXT NOT NULL);
			CREATE TABLE ext_progress_recalls (conv TEXT NOT NULL, msg_id TEXT NOT NULL, ref TEXT NOT NULL DEFAULT '', trigger_id TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, PRIMARY KEY (conv, msg_id));
		`); err != nil {
			rawDB.Close()
			t.Fatalf("create legacy tables: %v", err)
		}
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		conv := InboxConv{ID: "larkx:oc_mig", Ext: larkxID, Chat: "oc_mig", Kind: chatGroup, Handler: handlerAgent}
		cb, _ := json.Marshal(&conv)
		if _, err := rawDB.Exec(`INSERT INTO ext_convs(id, ext, last_at, data) VALUES(?,?,?,?)`,
			conv.ID, conv.Ext, now.Unix(), string(cb)); err != nil {
			rawDB.Close()
			t.Fatalf("insert conv: %v", err)
		}
		sentDup := OutboxItem{
			Ref: "o_mig_sent", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t_mig",
			State: extproto.DeliverySent, MessageID: "om_mig_1", AutoProgress: true, Text: "处理中…", At: now,
		}
		pendDup := OutboxItem{
			Ref: "o_mig_pend", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t_mig",
			State: outPending, AutoProgress: true, Text: "处理中…", At: now.Add(30 * time.Second),
		}
		for _, it := range []OutboxItem{sentDup, pendDup} {
			b, _ := json.Marshal(&it)
			if _, err := rawDB.Exec(`INSERT INTO ext_outbox(ref, conv, at, state, data) VALUES(?,?,?,?,?)`,
				it.Ref, it.Conv, it.At.Unix(), it.State, string(b)); err != nil {
				rawDB.Close()
				t.Fatalf("insert %s: %v", it.Ref, err)
			}
		}
		if err := rawDB.Close(); err != nil {
			t.Fatalf("close raw sqlite: %v", err)
		}
	}

	t.Run("unsent_pending_duplicate_stopped_and_never_sent", func(t *testing.T) {
		dir := t.TempDir()
		seedLegacyDB(t, dir)

		mock := &larkxProgressMock{
			sendStatusFn: func(ref string) (extproto.SendStatusResult, error) {
				return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
			},
		}
		_, h, _, close1 := openLarkxProgressFixtureOnDir(t, dir, mock)

		// Immediately after migration: pending duplicate is no longer pending, history kept, receipt check persisted.
		if p := h.store.out("o_mig_pend"); p == nil || p.State != extproto.DeliveryFailed || !p.LegacyDupProgress || p.AutoProgress {
			close1()
			t.Fatalf("migrated pending duplicate = %+v, want failed LegacyDupProgress", p)
		}
		if pending := h.store.pendingOutsFor(larkxID); len(pending) != 0 {
			close1()
			t.Fatalf("expected 0 pending sends after migration, got %+v", pending)
		}
		if checks := h.store.pendingProgressReceipts(); len(checks) != 1 || checks[0].Ref != "o_mig_pend" {
			close1()
			t.Fatalf("expected 1 receipt check for o_mig_pend, got %+v", checks)
		}

		// Run retrySends -> zero channel.send calls, read-only check clears receipt todo.
		h.retrySends(h.runs[larkxID])
		close1()

		mock.mu.Lock()
		sends, statusChecks, recalls := len(mock.sends), len(mock.sendStatusChecks), len(mock.recalls)
		mock.mu.Unlock()
		if sends != 0 {
			t.Fatalf("demoted pending duplicate must never be sent, got %d channel.send calls", sends)
		}
		if statusChecks != 1 {
			t.Fatalf("expected 1 read-only send_status check, got %d", statusChecks)
		}
		if recalls != 0 {
			t.Fatalf("expected 0 recalls for unsent duplicate, got %d", recalls)
		}

		// Reopen SQLite from disk and verify durable state.
		db2, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer db2.Close()
		st2 := &extStore{db: db2}
		if p := st2.out("o_mig_pend"); p == nil || p.State != extproto.DeliveryFailed || !p.LegacyDupProgress {
			t.Fatalf("after reopen o_mig_pend = %+v, want preserved failed history", p)
		}
		if checks := st2.pendingProgressReceipts(); len(checks) != 0 {
			t.Fatalf("after reopen expected 0 pending receipt checks, got %+v", checks)
		}
	})

	t.Run("on_wire_pending_duplicate_recovered_readonly_and_recalled", func(t *testing.T) {
		dir := t.TempDir()
		seedLegacyDB(t, dir)

		mock := &larkxProgressMock{
			sendStatusFn: func(ref string) (extproto.SendStatusResult, error) {
				if ref == "o_mig_pend" {
					return extproto.SendStatusResult{State: extproto.DeliverySent, MessageID: "om_mig_2"}, nil
				}
				return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
			},
		}
		_, h, _, close1 := openLarkxProgressFixtureOnDir(t, dir, mock)
		h.retrySends(h.runs[larkxID])
		close1()

		mock.mu.Lock()
		sends := len(mock.sends)
		statusChecks := append([]extproto.SendStatusRequest(nil), mock.sendStatusChecks...)
		recalls := append([]extproto.InboxLarkActionRequest(nil), mock.recalls...)
		mock.mu.Unlock()
		if sends != 0 {
			t.Fatalf("expected 0 channel.send calls, got %d", sends)
		}
		if len(statusChecks) != 1 || statusChecks[0].Ref != "o_mig_pend" {
			t.Fatalf("expected read-only send_status for o_mig_pend, got %+v", statusChecks)
		}
		if len(recalls) != 1 || recalls[0].MessageID != "om_mig_2" {
			t.Fatalf("expected recovered duplicate om_mig_2 recalled, got %+v", recalls)
		}

		// Reopen SQLite from disk and verify recovered ID + recall completion survived restart.
		db2, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer db2.Close()
		st2 := &extStore{db: db2}
		p := st2.out("o_mig_pend")
		if p == nil || p.State != extproto.DeliverySent || p.MessageID != "om_mig_2" || !p.ProgressRecalled || !p.LegacyDupProgress {
			t.Fatalf("after reopen o_mig_pend = %+v, want sent/recalled om_mig_2", p)
		}
		if rem := st2.pendingProgressReceipts(); len(rem) != 0 {
			t.Fatalf("expected 0 receipt checks after reopen, got %+v", rem)
		}
		if rem := st2.pendingProgressRecalls(); len(rem) != 0 {
			t.Fatalf("expected 0 recall todos after reopen, got %+v", rem)
		}
	})
}

// Regression for R3 2/3: uncertain recall must NOT mark ProgressRecalled=true
// or drop the durable todo; after SQLite close & reopen, reconnect performs
// bounded read-only recall_status verification without repeating action:"recall".
func TestLarkxConvProgressUncertainRecallPersistsVerifyStateAndBoundsReadOnlyChecks(t *testing.T) {
	t.Run("uncertain_then_reopen_readonly_verify_confirms_recalled_without_rewrite", func(t *testing.T) {
		dir := t.TempDir()
		mock1 := &larkxProgressMock{
			recallErr: extproto.Errorf(extproto.ErrUncertain, "撤回结果不确定，请到飞书确认"),
		}
		_, h1, remote1, close1 := openLarkxProgressFixtureOnDir(t, dir, mock1)
		botReceive(t, remote1, extproto.Message{ChatID: "51", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h1.store.conv(convID(larkxID, "51"))
		now := time.Now()
		prog := &OutboxItem{
			Ref: "o_unc_1", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t_unc_1",
			State: extproto.DeliverySent, MessageID: "om_unc_1", AutoProgress: true, Text: "处理中…", At: now,
		}
		if err := h1.store.putOut(prog); err != nil {
			close1()
			t.Fatalf("putOut: %v", err)
		}
		h1.store.enqueueProgressRecall(conv.ID, prog.MessageID, prog.Ref, prog.Trigger, now)
		h1.recallLarkProgress(conv.ID, prog.Ref, prog.MessageID)

		// Must NOT mark ProgressRecalled=true, and must persist state='verify'.
		if cur := h1.store.out(prog.Ref); cur == nil || cur.ProgressRecalled {
			close1()
			t.Fatalf("uncertain recall falsely marked ProgressRecalled=true: %+v", cur)
		}
		todos := h1.store.pendingProgressRecalls()
		if len(todos) != 1 || todos[0].State != progressRecallStateVerify || todos[0].Checks != 0 {
			close1()
			t.Fatalf("expected 1 verify todo with checks=0, got %+v", todos)
		}
		close1()

		// Reopen SQLite from disk into a fresh host (simulates hub + larkx restart).
		checkCalls := 0
		mock2 := &larkxProgressMock{
			recallStatusFn: func(req extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
				checkCalls++
				if checkCalls == 1 {
					return extproto.InboxLarkActionResult{RecallStatus: "present"}, nil
				}
				return extproto.InboxLarkActionResult{RecallStatus: "recalled"}, nil
			},
		}
		_, h2, _, close2 := openLarkxProgressFixtureOnDir(t, dir, mock2)

		// First reconnect pass: read-only check returns present -> checks=1, still not recalled, zero writes.
		h2.retrySends(h2.runs[larkxID])
		if cur := h2.store.out(prog.Ref); cur == nil || cur.ProgressRecalled {
			close2()
			t.Fatalf("still-present verify must keep ProgressRecalled=false, got %+v", cur)
		}
		todos = h2.store.pendingProgressRecalls()
		if len(todos) != 1 || todos[0].State != progressRecallStateVerify || todos[0].Checks != 1 {
			close2()
			t.Fatalf("expected verify todo with checks=1 after first present check, got %+v", todos)
		}

		// Second reconnect pass: read-only check confirms recalled -> marks ProgressRecalled=true & clears todo.
		h2.retrySends(h2.runs[larkxID])
		close2()

		mock2.mu.Lock()
		rewrites := len(mock2.recalls)
		readonlyChecks := append([]extproto.InboxLarkActionRequest(nil), mock2.recallChecks...)
		mock2.mu.Unlock()
		if rewrites != 0 {
			t.Fatalf("verify pass must NEVER re-issue action:recall, got %d writes", rewrites)
		}
		if len(readonlyChecks) != 2 || readonlyChecks[0].Action != "recall_status" || readonlyChecks[1].Action != "recall_status" {
			t.Fatalf("expected 2 read-only recall_status checks, got %+v", readonlyChecks)
		}

		// Reopen SQLite a third time to verify confirmed recalled state persisted.
		db3, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer db3.Close()
		st3 := &extStore{db: db3}
		if cur := st3.out(prog.Ref); cur == nil || !cur.ProgressRecalled {
			t.Fatalf("expected confirmed ProgressRecalled=true after reopen, got %+v", cur)
		}
		if rem := st3.pendingProgressRecalls(); len(rem) != 0 {
			t.Fatalf("expected 0 pending recalls after confirmation, got %+v", rem)
		}
	})

	t.Run("uncertain_present_forever_stops_at_bound_without_marking_recalled", func(t *testing.T) {
		dir := t.TempDir()
		mock := &larkxProgressMock{
			recallErr: extproto.Errorf(extproto.ErrUncertain, "撤回结果不确定"),
			recallStatusFn: func(req extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
				return extproto.InboxLarkActionResult{RecallStatus: "present"}, nil
			},
		}
		_, h, remote, close1 := openLarkxProgressFixtureOnDir(t, dir, mock)
		botReceive(t, remote, extproto.Message{ChatID: "52", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "52"))
		now := time.Now()
		prog := &OutboxItem{
			Ref: "o_unc_bound", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t_unc_bound",
			State: extproto.DeliverySent, MessageID: "om_unc_bound", AutoProgress: true, Text: "处理中…", At: now,
		}
		if err := h.store.putOut(prog); err != nil {
			close1()
			t.Fatalf("putOut: %v", err)
		}
		h.store.enqueueProgressRecall(conv.ID, prog.MessageID, prog.Ref, prog.Trigger, now)
		h.recallLarkProgress(conv.ID, prog.Ref, prog.MessageID)

		// Run more ticks than progressRecallVerifyMax -> must stop at exactly progressRecallVerifyMax.
		for i := 0; i < progressRecallVerifyMax+3; i++ {
			h.retrySends(h.runs[larkxID])
		}
		close1()

		mock.mu.Lock()
		writes, checks := len(mock.recalls), len(mock.recallChecks)
		mock.mu.Unlock()
		if writes != 1 {
			t.Fatalf("expected exactly 1 initial recall write, got %d", writes)
		}
		if checks != progressRecallVerifyMax {
			t.Fatalf("expected bounded %d read-only recall_status checks, got %d", progressRecallVerifyMax, checks)
		}

		// Reopen SQLite: todo is cleared (bounded), and ProgressRecalled remains false.
		db2, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer db2.Close()
		st2 := &extStore{db: db2}
		if cur := st2.out(prog.Ref); cur == nil || cur.ProgressRecalled {
			t.Fatalf("expected ProgressRecalled=false when never confirmed recalled, got %+v", cur)
		}
		if rem := st2.pendingProgressRecalls(); len(rem) != 0 {
			t.Fatalf("expected bounded todo cleared, got %+v", rem)
		}
	})
}

// Regression for R3 3/3: when placeholder ACK is lost (outbox still pending in
// Hub while connector persisted ref->msg_id), the stale ref moves to receipt
// recovery. The read-only query either recovers its ID for recall or confirms
// that nothing was sent.
func TestLarkxConvProgressLostAckRecoveredReadOnlyAndRecalledAfterTurnEnds(t *testing.T) {
	t.Run("lost_ack_recovered_and_recalled_across_sqlite_reopen", func(t *testing.T) {
		dir := t.TempDir()
		mock1 := &larkxProgressMock{}
		sp1, h1, remote1, close1 := openLarkxProgressFixtureOnDir(t, dir, mock1)
		botReceive(t, remote1, extproto.Message{ChatID: "61", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h1.store.conv(convID(larkxID, "61"))
		now := time.Now()

		// Simulate lost ACK: Hub persisted pending placeholder, then final answer already settled
		// and turn is no longer active on any worker.
		prog := &OutboxItem{
			Ref: "o_lost_ack", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t_lost_ack",
			State: outPending, AutoProgress: true, Text: "处理中…", At: now,
		}
		ans := &OutboxItem{
			Ref: "o_lost_ans", Conv: conv.ID, Kind: extproto.KindAnswer, Trigger: "t_lost_ack",
			State: extproto.DeliverySent, MessageID: "om_ans_61", Text: "已完成。", At: now.Add(5 * time.Second),
		}
		if err := h1.store.putOut(prog); err != nil {
			close1()
			t.Fatalf("putOut prog: %v", err)
		}
		if err := h1.store.putOut(ans); err != nil {
			close1()
			t.Fatalf("putOut ans: %v", err)
		}
		_ = sp1
		close1()

		// Reopen SQLite from disk & reconnect connector that HAS ref->message_id in sent.json.
		mock2 := &larkxProgressMock{
			sendStatusFn: func(ref string) (extproto.SendStatusResult, error) {
				if ref == "o_lost_ack" {
					return extproto.SendStatusResult{State: extproto.DeliverySent, MessageID: "om_lost_61"}, nil
				}
				return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
			},
		}
		_, h2, _, close2 := openLarkxProgressFixtureOnDir(t, dir, mock2)
		h2.retrySends(h2.runs[larkxID])
		close2()

		mock2.mu.Lock()
		sends := len(mock2.sends)
		statusChecks := append([]extproto.SendStatusRequest(nil), mock2.sendStatusChecks...)
		recalls := append([]extproto.InboxLarkActionRequest(nil), mock2.recalls...)
		mock2.mu.Unlock()
		if sends != 0 {
			t.Fatalf("stale pending recovery must never call channel.send, got %d sends", sends)
		}
		if len(statusChecks) != 1 || statusChecks[0].Ref != "o_lost_ack" {
			t.Fatalf("expected 1 read-only send_status for o_lost_ack, got %+v", statusChecks)
		}
		if len(recalls) != 1 || recalls[0].MessageID != "om_lost_61" {
			t.Fatalf("expected recovered placeholder om_lost_61 recalled, got %+v", recalls)
		}

		// Reopen SQLite again to verify recovered ID + ProgressRecalled survived close & reopen.
		db3, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer db3.Close()
		st3 := &extStore{db: db3}
		cur := st3.out("o_lost_ack")
		if cur == nil || cur.State != extproto.DeliverySent || cur.MessageID != "om_lost_61" || !cur.ProgressRecalled {
			t.Fatalf("after reopen o_lost_ack = %+v, want sent + om_lost_61 + ProgressRecalled", cur)
		}
		if rem := st3.pendingProgressRecalls(); len(rem) != 0 {
			t.Fatalf("expected recall queue drained after reopen, got %+v", rem)
		}
	})

	t.Run("stale_pending_confirmed_not_sent_terminates_without_sending", func(t *testing.T) {
		dir := t.TempDir()
		mock := &larkxProgressMock{
			sendStatusFn: func(ref string) (extproto.SendStatusResult, error) {
				return extproto.SendStatusResult{State: extproto.SendStatusNotFound}, nil
			},
		}
		_, h, remote, close1 := openLarkxProgressFixtureOnDir(t, dir, mock)
		botReceive(t, remote, extproto.Message{ChatID: "62", ChatKind: chatGroup, ID: "seed"})
		conv, _ := h.store.conv(convID(larkxID, "62"))
		now := time.Now()
		prog := &OutboxItem{
			Ref: "o_unsent_stale", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "t_unsent_stale",
			State: outPending, AutoProgress: true, Text: "处理中…", At: now,
		}
		if err := h.store.putOut(prog); err != nil {
			close1()
			t.Fatalf("putOut: %v", err)
		}
		h.retrySends(h.runs[larkxID])
		close1()

		mock.mu.Lock()
		sends, checks, recalls := len(mock.sends), len(mock.sendStatusChecks), len(mock.recalls)
		mock.mu.Unlock()
		if sends != 0 || recalls != 0 || checks != 1 {
			t.Fatalf("got sends=%d checks=%d recalls=%d, want 0/1/0", sends, checks, recalls)
		}

		db2, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer db2.Close()
		st2 := &extStore{db: db2}
		if cur := st2.out("o_unsent_stale"); cur == nil || cur.State != extproto.DeliveryFailed {
			t.Fatalf("expected failed stale pending after reopen, got %+v", cur)
		}
	})
}
