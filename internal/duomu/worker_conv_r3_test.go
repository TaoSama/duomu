package duomu

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// While footer reads keep failing, a dedicated agent must stay parked: its
// interim "waiting" line is never sent and the conversation trigger stays
// attached. Once reads recover and the real final answer lands, only that
// answer goes out. This is the end-to-end guard against releasing an active
// turn on a degraded node.
func TestR3ReadFailureNeverPublishesInterim(t *testing.T) {
	f, rollout := newConvBackgroundWorker(t)
	ctx := t.Context()

	f.sp.tick(ctx) // observe the working turn
	f.pane.status = "done"
	f.pane.detection = "● Shell started\n❯\n" + agyTaskFooter
	f.sp.tick(ctx) // arm the background wait while a task is running
	if f.worker.Background == nil || f.worker.ConvTrigger == "" {
		t.Fatalf("the turn must arm a wait and keep its trigger: bg=%+v conv=%q", f.worker.Background, f.worker.ConvTrigger)
	}

	// Repeated read failures must never settle the turn, no matter how many.
	f.herdr.readError = &HerdrError{Code: "io_error"}
	for i := 0; i < 6; i++ {
		if !f.sp.workerWaiting(ctx, f.worker) {
			t.Fatalf("read failure %d must keep waiting, not release the turn", i)
		}
	}
	if outs := f.h.store.outs("conv = ?", f.worker.Conv); len(outs) != 0 {
		t.Fatalf("the interim line leaked during read failures: %+v", outs)
	}
	if f.worker.ConvTrigger == "" {
		t.Fatal("read failures must not clear the conversation trigger")
	}

	// Reads recover, the task finishes and the real final answer is written.
	f.herdr.readError = nil
	appendCodexAssistant(t, rollout, "真正终稿：全部检查通过，已推送。")
	f.pane.detection = "● All work done\n❯"
	f.sp.tick(ctx) // first empty-footer frame starts the grace window
	f.sp.mu.Lock()
	f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	f.sp.mu.Unlock()
	f.sp.tick(ctx) // grace confirmed: settle and send the final answer

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "真正终稿") {
		t.Fatalf("only the real final answer may be sent after recovery; outgoing=%+v", outs)
	}
	if strings.Contains(outs[0].Text, "waiting for completion") {
		t.Fatalf("the interim waiting line was published: %q", outs[0].Text)
	}
}

// An active footer that persists well beyond any fixed time ceiling must still
// hold the turn: there is no hard timeout that settles an in-flight background
// task and risks sending the interim line. The answer goes out only after the
// footer actually clears and the final answer is present.
func TestR3LongActiveWaitNeverPublishesInterim(t *testing.T) {
	f, rollout := newConvBackgroundWorker(t)
	ctx := t.Context()

	f.sp.tick(ctx)
	f.pane.status = "done"
	f.pane.detection = "● Shell started\n❯\n" + agyTaskFooter
	f.sp.tick(ctx) // arm the wait
	f.sp.tick(ctx) // record footer hash/progress at time.Now

	// Simulate the same active footer lingering far longer than the removed
	// 30-minute ceiling: the wait must still hold (no timeout settlement).
	f.sp.mu.Lock()
	f.worker.Background.Since = time.Now().Add(-time.Hour)
	f.sp.mu.Unlock()
	for i := 0; i < 3; i++ {
		if !f.sp.workerWaiting(ctx, f.worker) {
			t.Fatal("an active footer must keep waiting regardless of elapsed time")
		}
	}
	if outs := f.h.store.outs("conv = ?", f.worker.Conv); len(outs) != 0 {
		t.Fatalf("the interim line leaked during a long active wait: %+v", outs)
	}
	if f.worker.ConvTrigger == "" {
		t.Fatal("the long wait must not clear the conversation trigger")
	}

	// The task actually finishes: footer clears and the final answer appears.
	appendCodexAssistant(t, rollout, "真正终稿：长任务完成，结果已归档。")
	f.pane.detection = "● All work done\n❯"
	f.sp.tick(ctx)
	f.sp.mu.Lock()
	f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	f.sp.mu.Unlock()
	f.sp.tick(ctx)

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "真正终稿") {
		t.Fatalf("only the real final answer may be sent once the footer clears; outgoing=%+v", outs)
	}
	if strings.Contains(outs[0].Text, "waiting for completion") {
		t.Fatalf("the interim waiting line was published: %q", outs[0].Text)
	}
}

// A transient, retryable error (503) observed only after the background wait
// releases must still be scheduled for retry instead of being silently dropped.
// The earlier settlement clears Background itself, so the retry guard must not
// treat that self-cleared wait (or a same-turn status refresh) as a new
// generation. No answer may be published and the trigger anchor must survive.
func TestR3TransientErrorAfterBackgroundWaitStillRetries(t *testing.T) {
	f, _ := newConvBackgroundWorker(t)
	ctx := t.Context()
	fixedNow := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	f.sp.nowFn = func() time.Time { return fixedNow }

	f.sp.tick(ctx) // observe the working turn
	f.pane.status = "done"
	f.pane.detection = "● Shell started\n❯\n" + agyTaskFooter
	f.sp.tick(ctx) // arm the background wait while the task runs
	if f.worker.Background == nil {
		t.Fatal("fixture must arm a background wait")
	}

	// The footer clears, but the agent ended on a transient 503 rather than a
	// final answer.
	f.pane.sim = false
	f.pane.screen = "API Error: 503 service unavailable\n❯"
	f.pane.detection = "● done\n❯"
	f.sp.tick(ctx) // empty footer starts the grace window
	f.sp.mu.Lock()
	f.worker.Background.clearAt = fixedNow.Add(-backgroundFooterGrace)
	trigger := f.worker.ConvTrigger
	f.sp.mu.Unlock()
	if trigger == "" {
		t.Fatal("the conversation trigger must be attached before settlement")
	}
	f.sp.tick(ctx) // grace confirmed: settle, classify 503 and plan a retry

	if f.worker.Resumed != 1 {
		t.Fatalf("a transient error after the wait must schedule one retry, got Resumed=%d", f.worker.Resumed)
	}
	if !f.worker.ResumeAt.Equal(fixedNow.Add(routerRetryWait[0])) {
		t.Fatalf("retry scheduled at %v, want %v", f.worker.ResumeAt, fixedNow.Add(routerRetryWait[0]))
	}
	if f.worker.ConvTrigger != trigger {
		t.Fatalf("the trigger anchor must be retained for the retry, got %q", f.worker.ConvTrigger)
	}
	if outs := f.h.store.outs("conv = ?", f.worker.Conv); len(outs) != 0 {
		t.Fatalf("a transient error must not publish any answer: %+v", outs)
	}

	// A repeated settlement while the retry plan is live must not consume it.
	f.sp.workerSettled(ctx, f.worker, false)
	if f.worker.Resumed != 1 || !f.worker.ResumeAt.Equal(fixedNow.Add(routerRetryWait[0])) {
		t.Fatalf("repeated settlement disturbed the retry plan: Resumed=%d ResumeAt=%v", f.worker.Resumed, f.worker.ResumeAt)
	}
}

// settleOneTurn drives a parked worker through footer-clear and grace expiry
// and returns after its settlement tick, so the next turn can take the pane.
func settleOneTurn(t *testing.T, f *draftWorkerTest, ctx context.Context) {
	t.Helper()
	f.sp.tick(ctx) // first empty-footer frame starts the grace window
	f.sp.mu.Lock()
	if f.worker.Background == nil {
		f.sp.mu.Unlock()
		t.Fatal("expected an armed background wait before settlement")
	}
	f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	f.sp.mu.Unlock()
	f.sp.tick(ctx) // grace confirmed: settle
}

// Two back-to-back turns on a dedicated extension worker must each publish
// their real final answer in order: the follow-up queues behind the parked
// first turn and only runs after that answer is sent. The interim "waiting"
// line must never appear, and the outbox must hold exactly the two finals.
func assertTwoFinalsInOrder(t *testing.T, ext string, lark bool) {
	t.Helper()
	f := newDraftWorkerTest(t)
	ctx := t.Context()
	rollout := filepath.Join(f.dir, draftWorkerLog)
	convID := ext + ":chat"
	threadID := "ext:" + convID
	source := "ext:" + ext

	// Identify the worker and its inbox for the target extension before any
	// trigger is ingested, so every turn shares one consistent conversation.
	f.worker.Conv, f.worker.Thread = convID, threadID
	conv := InboxConv{ID: convID, Ext: ext, Chat: "chat", Worker: f.worker.Name}
	f.h.store.mu.Lock()
	f.h.store.convs[conv.ID] = &conv
	f.h.store.mu.Unlock()

	appendCodexAssistant(t, rollout, "Running the regression tests, waiting for completion.")
	f.pane.status, f.worker.Status = "working", "working"
	f.sp.mu.Lock()
	first := f.sp.ingestLocked(source, threadID, "owner", "first question", "", f.worker.Name, "q1")
	first.Status, f.worker.ConvTrigger = "delivered", first.ID
	f.sp.mu.Unlock()

	f.sp.tick(ctx) // observe the first working turn
	f.pane.status = "done"
	f.pane.detection = "● Shell started\n❯\n" + agyTaskFooter
	f.sp.tick(ctx) // arm the background wait while the task runs

	// Queue the follow-up while the first turn is still parked.
	f.sp.mu.Lock()
	second := f.sp.ingestLocked(source, threadID, "owner", "follow-up", "", f.worker.Name, "q2")
	second.Status = "queued"
	if lark {
		second.LarkRequest = &larkRequest{Actor: larkOwner}
	}
	f.sp.mu.Unlock()
	if f.sp.beginDeliveryLocked(f.worker.Name, f.worker.PaneID, []*Trigger{second}, false) {
		t.Fatal("the follow-up must be held while the first turn is parked")
	}

	// First task finishes: real final answer, footer clears.
	appendCodexAssistant(t, rollout, "终稿一：第一轮完成。")
	f.pane.detection = "● All work done\n❯"
	settleOneTurn(t, f, ctx)
	firstOuts := f.h.store.outs("conv = ?", convID)
	if len(firstOuts) != 1 || !strings.Contains(firstOuts[0].Text, "终稿一") {
		t.Fatalf("the first turn's final answer must be sent before the follow-up runs: %+v", firstOuts)
	}

	// The follow-up now takes over (either in the settlement tick's delivery
	// phase or via an explicit delivery) and runs its own turn.
	if f.worker.ConvTrigger != second.ID {
		if !f.sp.beginDeliveryLocked(f.worker.Name, f.worker.PaneID, []*Trigger{second}, false) {
			t.Fatal("the follow-up must be deliverable after the first turn released the worker")
		}
	}
	if f.worker.ConvTrigger != second.ID {
		t.Fatalf("the follow-up must own the trigger, got %q", f.worker.ConvTrigger)
	}
	f.worker.Status, f.pane.status = "working", "working"
	// Simulate the delivered follow-up prompt: its marker binds the next
	// assistant reply to t2 in the transcript, exactly as a real prompt does.
	appendCodexUserPrompt(t, rollout, "[collie] 1 new event\n\n#"+second.ID+" · "+source+" · follow-up")
	f.sp.tick(ctx)
	appendCodexAssistant(t, rollout, "终稿二：第二轮完成。")
	f.worker.Status, f.pane.status = "working", "done"
	f.pane.detection = "● Second done\n❯"
	f.sp.tick(ctx) // arm the second turn's wait
	settleOneTurn(t, f, ctx)

	outs := f.h.store.outs("conv = ?", convID)
	if len(outs) != 2 {
		texts := make([]string, 0, len(outs))
		for _, o := range outs {
			texts = append(texts, o.Text)
		}
		t.Fatalf("exactly two final answers must be sent, got %d: %q", len(outs), texts)
	}
	if !strings.Contains(outs[0].Text, "终稿一") || !strings.Contains(outs[1].Text, "终稿二") {
		t.Fatalf("the two finals must be sent in order: %q then %q", outs[0].Text, outs[1].Text)
	}
	for _, o := range outs {
		if strings.Contains(o.Text, "waiting for completion") {
			t.Fatalf("the interim waiting line leaked into the outbox: %q", o.Text)
		}
	}
}

func TestR3LarkFollowupPublishesBothFinals(t *testing.T) {
	assertTwoFinalsInOrder(t, larkxID, true)
}

func TestR3NonLarkFollowupPublishesBothFinals(t *testing.T) {
	assertTwoFinalsInOrder(t, wechatBuiltin, false)
}
