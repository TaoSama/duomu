package duomu

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkxProgressReceiptTimeoutDoesNotBlockFinalReply(t *testing.T) {
	dir := t.TempDir()
	var checks atomic.Int32
	mock := &larkxProgressMock{
		sendStatusFn: func(ref string) (extproto.SendStatusResult, error) {
			switch checks.Add(1) {
			case 1:
				return extproto.SendStatusResult{}, extproto.Errorf(extproto.ErrTimeout, "receipt lookup timed out")
			case 2:
				return extproto.SendStatusResult{State: outPending}, nil
			default:
				return extproto.SendStatusResult{State: extproto.DeliverySent, MessageID: "recovered"}, nil
			}
		},
	}
	sp, h, remote, closeFirst := openLarkxProgressFixtureOnDir(t, dir, mock)
	t.Cleanup(closeFirst)
	botReceive(t, remote, extproto.Message{ChatID: "71", ChatKind: chatGroup, ID: "seed"})
	conv, _ := h.store.conv(convID(larkxID, "71"))
	trigger := sp.Ingest(larkSource, conv.threadOf(""), "you", "work", "", "", "seed")
	now := time.Now()
	prog := &OutboxItem{Ref: "progress", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: trigger.ID, State: outPending, AutoProgress: true, At: now}
	final := &OutboxItem{Ref: "final", Conv: conv.ID, Kind: extproto.KindAnswer, Trigger: trigger.ID, State: outPending, Text: "done", At: now.Add(time.Second)}
	for _, item := range []*OutboxItem{prog, final} {
		if err := h.store.putOut(item); err != nil {
			t.Fatal(err)
		}
	}

	h.retrySends(h.runs[larkxID])
	if item := h.store.out(final.Ref); item == nil || item.State != extproto.DeliverySent {
		t.Fatalf("final reply should send in the same retry pass, got %+v", item)
	}
	mock.mu.Lock()
	oneFinalSend := len(mock.sends) == 1 && mock.sends[0].Ref == final.Ref
	mock.mu.Unlock()
	if !oneFinalSend || checks.Load() != 1 {
		t.Fatalf("expected one final send and one timed-out status query, got final-only send=%t checks=%d", oneFinalSend, checks.Load())
	}
	closeFirst()

	_, reopened, _, closeAgain := openLarkxProgressFixtureOnDir(t, dir, mock)
	defer closeAgain()
	assertQueued := func() {
		t.Helper()
		if item := reopened.store.out(prog.Ref); item == nil || item.State != extproto.DeliveryFailed {
			t.Fatalf("placeholder should remain stopped, got %+v", item)
		}
		if todos := reopened.store.pendingProgressReceipts(); len(todos) != 1 || todos[0].Ref != prog.Ref {
			t.Fatalf("expected durable receipt todo for %s, got %+v", prog.Ref, todos)
		}
	}
	assertQueued()
	reopened.retrySends(reopened.runs[larkxID])
	assertQueued() // The connector still owns the original in-flight send.
	reopened.retrySends(reopened.runs[larkxID])
	if item := reopened.store.out(prog.Ref); item == nil || item.State != extproto.DeliverySent || item.MessageID != "recovered" || !item.ProgressRecalled {
		t.Fatalf("expected recovered message ID and confirmed recall, got %+v", item)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.sends) != 1 || checks.Load() != 3 || len(mock.recalls) != 1 {
		t.Fatalf("got sends=%d receipt checks=%d recalls=%d, want 1/3/1", len(mock.sends), checks.Load(), len(mock.recalls))
	}
}

func TestLarkxProgressRecallExhaustionSurvivesFinalReplyAndRestart(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"present", nil},
		{"uncertain", extproto.Errorf(extproto.ErrUncertain, "readback unknown")},
		{"timeout", extproto.Errorf(extproto.ErrTimeout, "readback timed out")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mock := &larkxProgressMock{
				recallErr: extproto.Errorf(extproto.ErrUncertain, "write result lost"),
				recallStatusFn: func(extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
					return extproto.InboxLarkActionResult{RecallStatus: "present"}, tc.err
				},
			}
			_, h, remote, closeFirst := openLarkxProgressFixtureOnDir(t, dir, mock)
			t.Cleanup(closeFirst)
			botReceive(t, remote, extproto.Message{ChatID: "72", ChatKind: chatGroup, ID: "seed"})
			conv, _ := h.store.conv(convID(larkxID, "72"))
			now := time.Now()
			prog := &OutboxItem{Ref: "progress", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "turn", State: extproto.DeliverySent, MessageID: "placeholder", AutoProgress: true, At: now}
			final := &OutboxItem{Ref: "final", Conv: conv.ID, Kind: extproto.KindAnswer, Trigger: prog.Trigger, State: outPending, At: now}
			for _, item := range []*OutboxItem{prog, final} {
				if err := h.store.putOut(item); err != nil {
					t.Fatal(err)
				}
			}
			h.store.enqueueProgressRecall(conv.ID, prog.MessageID, prog.Ref, prog.Trigger, now)
			h.recallLarkProgress(conv.ID, prog.Ref, prog.MessageID)
			for range progressRecallVerifyMax + 2 {
				h.flushLarkProgressRecalls(h.runs[larkxID])
			}
			mock.mu.Lock()
			writes, reads := len(mock.recalls), len(mock.recallChecks)
			mock.mu.Unlock()
			if writes != 1 || reads != progressRecallVerifyMax {
				t.Fatalf("expected one write and %d reads, got %d/%d", progressRecallVerifyMax, writes, reads)
			}
			closeFirst()

			fresh := &larkxProgressMock{}
			_, reopened, _, closeAgain := openLarkxProgressFixtureOnDir(t, dir, fresh)
			defer closeAgain()
			reopened.store.trimProgressRecalls(now.Add(time.Minute))
			final.State, final.MessageID, final.DoneAt = extproto.DeliverySent, "answer", now.Add(time.Minute)
			if changed, err := reopened.store.putOutIfChanged(final, outPending); err != nil || !changed {
				t.Fatalf("settle final reply: changed=%t err=%v", changed, err)
			}
			reopened.recallLarkProgressForTrigger(conv.ID, prog.Trigger)
			reopened.retrySends(reopened.runs[larkxID])
			todo, err := reopened.store.progressRecallTodo(conv.ID, prog.MessageID)
			if err != nil || todo == nil || todo.State != progressRecallStateExhausted || todo.Checks != progressRecallVerifyMax {
				t.Fatalf("expected durable exhausted recall, got %+v err=%v", todo, err)
			}
			if item := reopened.store.out(prog.Ref); item == nil || item.ProgressRecalled {
				t.Fatalf("unconfirmed progress must stay unrecalled, got %+v", item)
			}
			fresh.mu.Lock()
			defer fresh.mu.Unlock()
			if len(fresh.recalls) != 0 || len(fresh.recallChecks) != 0 {
				t.Fatalf("exhausted recall sent more RPCs: writes=%d reads=%d", len(fresh.recalls), len(fresh.recallChecks))
			}
		})
	}
}

func TestLarkxProgressRecallDisconnectMidRPCResumesReadOnly(t *testing.T) {
	dir := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	first := &larkxProgressMock{recallFn: func() error {
		close(started)
		<-release
		return nil
	}}
	_, h, remote, closeFirst := openLarkxProgressFixtureOnDir(t, dir, first)
	defer closeFirst()
	defer close(release)
	botReceive(t, remote, extproto.Message{ChatID: "73", ChatKind: chatGroup, ID: "seed"})
	conv, _ := h.store.conv(convID(larkxID, "73"))
	now := time.Now()
	prog := &OutboxItem{Ref: "progress", Conv: conv.ID, Kind: extproto.KindProgress, Trigger: "turn", State: extproto.DeliverySent, MessageID: "placeholder", AutoProgress: true, At: now}
	if err := h.store.putOut(prog); err != nil {
		t.Fatal(err)
	}
	h.store.enqueueProgressRecall(conv.ID, prog.MessageID, prog.Ref, prog.Trigger, now)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.recallLarkProgress(conv.ID, prog.Ref, prog.MessageID)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("recall RPC did not reach the extension")
	}

	// Close the hub while the connector still holds the first RPC response.
	closeFirst()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("recall did not return after disconnect")
	}
	fresh := &larkxProgressMock{
		recallStatusFn: func(extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
			return extproto.InboxLarkActionResult{RecallStatus: "recalled"}, nil
		},
	}
	_, reopened, _, closeAgain := openLarkxProgressFixtureOnDir(t, dir, fresh)
	defer closeAgain()
	todo, err := reopened.store.progressRecallTodo(conv.ID, prog.MessageID)
	if err != nil || todo == nil || todo.State != progressRecallStateVerify || todo.Checks != 0 {
		t.Fatalf("expected durable verify state before receiving write result, got %+v err=%v", todo, err)
	}
	reopened.retrySends(reopened.runs[larkxID])
	if item := reopened.store.out(prog.Ref); item == nil || !item.ProgressRecalled {
		t.Fatalf("expected read-only confirmation after reopen, got %+v", item)
	}
	fresh.mu.Lock()
	defer fresh.mu.Unlock()
	if len(fresh.recalls) != 0 || len(fresh.recallChecks) != 1 {
		t.Fatalf("expected only one read, got writes=%d reads=%d", len(fresh.recalls), len(fresh.recallChecks))
	}
}

func TestLarkxProgressRecallRetriesWhenWriteWasRejected(t *testing.T) {
	for _, code := range []string{extproto.ErrNotReady, extproto.ErrNotSignedIn, extproto.ErrNotRunning, extproto.ErrHubUnavailable} {
		t.Run(code, func(t *testing.T) {
			const msgID = "recovered"
			mock := &larkxProgressMock{
				sendStatusFn: func(string) (extproto.SendStatusResult, error) {
					return extproto.SendStatusResult{State: extproto.DeliverySent, MessageID: msgID}, nil
				},
				recallErr: extproto.Errorf(code, "recall rejected before the Feishu write"),
			}
			_, h, remote, closeFixture := openLarkxProgressFixtureOnDir(t, t.TempDir(), mock)
			defer closeFixture()
			botReceive(t, remote, extproto.Message{ChatID: "74", ChatKind: chatGroup, ID: "seed"})
			prog := &OutboxItem{Ref: "progress", Conv: convID(larkxID, "74"), Kind: extproto.KindProgress, Trigger: "turn", State: outPending, AutoProgress: true, At: time.Now()}
			if err := h.store.putOut(prog); err != nil {
				t.Fatal(err)
			}
			run := h.runs[larkxID]
			h.retrySends(run)
			if item := h.store.out(prog.Ref); item == nil || item.State != extproto.DeliverySent || item.MessageID != msgID || item.ProgressRecalled {
				t.Fatalf("expected the receipt to be recovered before recall, got %+v", item)
			}
			todo, err := h.store.progressRecallTodo(prog.Conv, msgID)
			if err != nil || todo == nil || todo.State != progressRecallStateRecall || todo.Checks != 0 {
				t.Fatalf("expected the rejected write to stay eligible for recall, got %+v err=%v", todo, err)
			}

			mock.mu.Lock()
			mock.recallErr = nil
			mock.mu.Unlock()
			run.event(extproto.EChanged, json.RawMessage("{\"scope\":\"outbox\"}"))
			waitFor(t, "recall after connector becomes ready", func() bool {
				item := h.store.out(prog.Ref)
				_, busy := h.progressRecalling.Load(prog.Conv + "\x00" + msgID)
				return item != nil && item.ProgressRecalled && !busy
			})
			mock.mu.Lock()
			defer mock.mu.Unlock()
			if len(mock.recalls) != 2 || len(mock.recallChecks) != 0 || len(mock.sends) != 0 {
				t.Fatalf("expected a rejected recall and a successful retry, got recalls=%d checks=%d sends=%d", len(mock.recalls), len(mock.recallChecks), len(mock.sends))
			}
		})
	}
}
