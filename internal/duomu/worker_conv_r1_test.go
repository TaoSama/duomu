package duomu

import (
	"strings"
	"testing"
	"time"
)

// A draft queued while the preceding conversation turn is still settling must
// not take over the worker: it stays queued until that turn's final answer is
// sent, then it is delivered. The previous turn's answer must survive.
func TestR1PreviousFinalSurvivesDraftOverlap(t *testing.T) {
	f := newDraftWorkerTest(t)
	f.pane.status, f.worker.Status = "working", "working"
	f.sp.mu.Lock()
	request := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "request", "", f.worker.Name, "previous question")
	request.Status, f.worker.ConvTrigger = "delivered", request.ID
	f.sp.mu.Unlock()

	draftID := f.start(t) // queue a dedicated AI draft while the turn is running
	f.pane.status = "done"
	f.pane.detection = "● Previous final answer\n❯" // no background footer
	f.sp.tick(t.Context())

	// The completion arms the background wait and the draft gate keeps the
	// queued draft out of the pane while the conversation trigger is live.
	if f.worker.Background == nil {
		t.Fatal("the overlapping completion must arm a background wait")
	}
	if f.worker.ConvTrigger == "" {
		t.Fatal("the conversation trigger must remain attached until settlement")
	}
	for _, said := range f.pane.said {
		if strings.Contains(said, draftID) {
			t.Fatalf("draft was delivered before the previous turn settled: %q", said)
		}
	}
	if outs := f.h.store.outs("conv = ?", f.worker.Conv); len(outs) != 0 {
		t.Fatalf("nothing should be sent before the grace confirms the clear footer: %+v", outs)
	}

	f.sp.mu.Lock()
	f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	f.sp.mu.Unlock()
	f.sp.tick(t.Context()) // grace confirmed: settle the conversation turn

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "Two files.") {
		t.Fatalf("the previous turn's final answer must be sent first; outgoing=%+v", outs)
	}
	if f.worker.ConvTrigger != "" {
		t.Fatalf("the conversation trigger must clear after settlement, got %q", f.worker.ConvTrigger)
	}

	f.sp.tick(t.Context()) // the gate now releases the queued draft
	if f.worker.DraftTrigger == "" {
		t.Fatal("the draft must be delivered and attached after settlement")
	}
	delivered := false
	for _, said := range f.pane.said {
		delivered = delivered || strings.Contains(said, draftID)
	}
	if !delivered {
		t.Fatalf("the queued draft was never delivered: %q", f.pane.said)
	}
}

// A draft that times out (or is completed externally) while parked in the
// background wait must release DraftTrigger and the wait so a retry draft can
// be delivered; the worker must not be locked forever.
func TestR1TimedOutDraftReleasesWorker(t *testing.T) {
	f := newDraftWorkerTest(t)
	first := f.start(t)
	f.sp.tick(t.Context()) // deliver the first draft to the dedicated worker
	f.sp.mu.Lock()
	if f.worker.DraftTrigger == "" {
		f.sp.mu.Unlock()
		t.Fatal("fixture did not attach the first draft")
	}
	f.sp.mu.Unlock()

	f.h.draftMu.Lock()
	f.h.drafts[first].CreatedAt = time.Now().Add(-draftTimeout - time.Second)
	f.h.draftMu.Unlock()
	f.pane.status = "done"
	f.sp.tick(t.Context()) // the expired draft reaches its completion path
	for i := 0; i < 2; i++ {
		f.sp.mu.Lock()
		if f.worker.Background != nil {
			f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		}
		f.sp.mu.Unlock()
		f.sp.tick(t.Context())
	}
	if f.worker.DraftTrigger != "" {
		t.Fatalf("the expired draft trigger must be released, got %q", f.worker.DraftTrigger)
	}
	if f.worker.Background != nil {
		t.Fatalf("the background wait must clear once no conversation turn remains: %+v", f.worker.Background)
	}

	second := f.start(t)
	f.sp.tick(t.Context())
	f.sp.mu.Lock()
	if f.worker.DraftTrigger == "" {
		f.sp.mu.Unlock()
		t.Fatal("the retry draft must attach a new trigger after the timed-out one released")
	}
	said := append([]string(nil), f.pane.said...)
	f.sp.mu.Unlock()
	if len(said) < 2 || !strings.Contains(said[len(said)-1], second) {
		t.Fatalf("retry draft %s was not delivered; prompts=%q", second, said)
	}
}

// done and idle are equivalent settled observations of the same turn. A
// done -> idle refresh during the transcript read must not be treated as a new
// generation and suppress the already-read final answer or clear its trigger.
func TestR1GenerationGuardAllowsDoneIdleRefresh(t *testing.T) {
	f := newDraftWorkerTest(t)
	f.worker.Status, f.pane.status = "done", "done"
	f.sp.mu.Lock()
	request := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "request", "", f.worker.Name, "question")
	request.Status, f.worker.ConvTrigger = "delivered", request.ID
	f.sp.mu.Unlock()

	f.herdr.readEntered = make(chan struct{})
	f.herdr.readGate = make(chan struct{})
	settled := make(chan struct{})
	go func() {
		f.sp.workerSettled(t.Context(), f.worker, false)
		close(settled)
	}()
	select {
	case <-f.herdr.readEntered:
	case <-time.After(5 * time.Second):
		close(f.herdr.readGate)
		t.Fatal("settlement did not reach the controlled terminal read")
	}

	// herdr refreshes the same settled turn from done to idle during the read.
	f.sp.mu.Lock()
	f.worker.Status = "idle"
	f.sp.mu.Unlock()
	close(f.herdr.readGate)
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("guarded settlement did not return")
	}

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "Two files.") {
		t.Fatalf("the done -> idle refresh must not suppress the already-read final answer; outgoing=%+v", outs)
	}
}

// Two ordinary follow-up questions (no draft) arriving back to back must both
// be answered: the second one queues while the first turn is still settling,
// instead of clearing its trigger and swallowing the first turn's final answer.
func TestR1FollowUpQuestionWaitsForPreviousTurn(t *testing.T) {
	f := newDraftWorkerTest(t)
	f.pane.status, f.worker.Status = "working", "working"
	f.sp.mu.Lock()
	first := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "first question", "", f.worker.Name, "q1")
	first.Status, f.worker.ConvTrigger = "delivered", first.ID
	f.sp.mu.Unlock()

	f.pane.status = "done"
	f.pane.detection = "● First turn final answer\n❯" // no background footer
	f.sp.tick(t.Context())                            // arm the background wait
	if f.worker.Background == nil || f.worker.ConvTrigger == "" {
		t.Fatalf("first turn must arm a wait and keep its trigger: bg=%+v conv=%q", f.worker.Background, f.worker.ConvTrigger)
	}

	// A second ordinary question arrives while the first turn has not settled.
	f.sp.mu.Lock()
	second := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "second question", "", f.worker.Name, "q2")
	second.Status = "queued"
	second.LarkRequest = &larkRequest{Actor: larkOwner} // a legitimate owner message passes the lark guard
	f.sp.mu.Unlock()
	if f.sp.beginDeliveryLocked(f.worker.Name, f.worker.PaneID, []*Trigger{second}, false) {
		t.Fatal("the follow-up must not take over a worker whose first turn is still unsettled")
	}

	f.sp.mu.Lock()
	f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	f.sp.mu.Unlock()
	f.sp.tick(t.Context()) // settle the first turn

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "Two files.") {
		t.Fatalf("the first turn's final answer must be sent; outgoing=%+v", outs)
	}

	// Once the first turn released the worker, the queued follow-up is free to
	// own the pane (the settlement tick's delivery phase or an explicit retry).
	if f.worker.ConvTrigger != second.ID {
		if !f.sp.beginDeliveryLocked(f.worker.Name, f.worker.PaneID, []*Trigger{second}, false) {
			t.Fatal("the follow-up must be deliverable once the first turn released the worker")
		}
	}
	if f.worker.ConvTrigger != second.ID {
		t.Fatalf("the follow-up must own the trigger now, got %q", f.worker.ConvTrigger)
	}
}

// The real compaction tail (finishCompactPhase) refreshes a settled worker's
// status and completion sequence while a settlement is reading its transcript.
// That same-generation refresh must not be treated as a new generation that
// drops the answer and the live conversation trigger.
func TestR1CompactionRefreshDoesNotSupersedeTurn(t *testing.T) {
	f := newDraftWorkerTest(t)
	f.worker.Status, f.pane.status = "done", "done"
	f.sp.mu.Lock()
	request := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "request", "", f.worker.Name, "question")
	request.Status, f.worker.ConvTrigger = "delivered", request.ID
	f.worker.CompletionSeq = 5
	f.sp.mu.Unlock()

	f.herdr.readEntered = make(chan struct{})
	f.herdr.readGate = make(chan struct{})
	settled := make(chan struct{})
	go func() {
		f.sp.workerSettled(t.Context(), f.worker, false)
		close(settled)
	}()
	select {
	case <-f.herdr.readEntered:
	case <-time.After(5 * time.Second):
		close(f.herdr.readGate)
		t.Fatal("settlement did not reach the controlled terminal read")
	}

	// The real compaction path completes during the transcript IO: it flips the
	// same worker from done to idle and advances the completion sequence.
	st := &workerCompactState{pane: f.worker.PaneID, createdAt: f.worker.CreatedAt, active: true, done: make(chan struct{})}
	f.sp.mu.Lock()
	f.sp.workerCompacts = map[string]*workerCompactState{f.worker.Name: st}
	f.sp.mu.Unlock()
	job := &workerCompactJob{target: f.worker.Name, worker: f.worker, createdAt: f.worker.CreatedAt, state: st}
	f.sp.finishCompactPhase(job, compactOutcomeCompleted, "idle", 6)
	close(f.herdr.readGate)
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("guarded settlement did not return after the compaction refresh")
	}

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "Two files.") {
		t.Fatalf("the compaction refresh must not suppress the final answer; outgoing=%+v", outs)
	}
	if f.worker.Status != "idle" || f.worker.CompletionSeq != 6 {
		t.Fatalf("the compaction refresh must persist: status=%q seq=%d", f.worker.Status, f.worker.CompletionSeq)
	}
}

// A non-Lark dedicated worker (e.g. WeChat) is not covered by the Lark anchor
// rule, so the background-wait gate alone must hold a new delivery while its
// turn is parked, then release it once the wait clears.
func TestR1NonLarkBackgroundGateHoldsAndReleases(t *testing.T) {
	f := newDraftWorkerTest(t)
	// Re-identify the worker as a non-Lark extension so anchorBusy cannot match.
	f.worker.Conv = wechatBuiltin + ":chat"
	f.worker.Thread = "ext:" + f.worker.Conv
	conv := InboxConv{ID: f.worker.Conv, Ext: wechatBuiltin, Chat: "chat", Worker: f.worker.Name}
	f.h.store.mu.Lock()
	f.h.store.convs[conv.ID] = &conv
	f.h.store.mu.Unlock()

	f.pane.status, f.worker.Status = "done", "done"
	f.sp.mu.Lock()
	first := f.sp.ingestLocked("ext:"+wechatBuiltin, f.worker.Thread, "owner", "first", "", f.worker.Name, "q1")
	first.Status, f.worker.ConvTrigger = "delivered", first.ID
	f.worker.Background = &workerBackgroundWait{Since: time.Now(), clearAt: time.Now()}
	f.sp.mu.Unlock()

	second := f.sp.ingestLocked("ext:"+wechatBuiltin, f.worker.Thread, "owner", "second", "", f.worker.Name, "q2")
	second.Status = "queued"
	if f.sp.beginDeliveryLocked(f.worker.Name, f.worker.PaneID, []*Trigger{second}, false) {
		t.Fatal("the background gate must hold a non-Lark worker while its turn is parked")
	}

	// Settlement clears the wait and the trigger; the follow-up can now take over.
	f.sp.mu.Lock()
	f.worker.Background = nil
	f.worker.ConvTrigger = ""
	f.sp.mu.Unlock()
	if !f.sp.beginDeliveryLocked(f.worker.Name, f.worker.PaneID, []*Trigger{second}, false) {
		t.Fatal("the follow-up must be deliverable once the background wait clears")
	}
	if f.worker.ConvTrigger != second.ID {
		t.Fatalf("the follow-up must own the trigger, got %q", f.worker.ConvTrigger)
	}
}
