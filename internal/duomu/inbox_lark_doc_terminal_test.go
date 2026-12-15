package duomu

import (
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type docTerminalFixture struct {
	sp          *Super
	h           *extHost
	node        *fakeAliasNode
	worker      *Worker
	first, next *Trigger
	sent        <-chan extproto.LarkDocRequest
}

func newDocTerminalFixture(t *testing.T) docTerminalFixture {
	t.Helper()
	sp, h, c, sent := docTurnFixture(t, docAISettings{})
	node := docTurnNode(t, sp, h)
	now := time.Now().Add(5 * time.Second)
	fileDocTurns(t, h, c,
		docTurnComment("first", docFloor("one", "1001", "/ai 第一问", now)),
		docTurnComment("second", docFloor("two", "1001", "/ai 第二问", now.Add(time.Second))))
	first, next := sp.st.Triggers[0], sp.st.Triggers[1]
	w := docTurnWorker(t, sp, h, node, c, first)
	return docTerminalFixture{sp: sp, h: h, node: node, worker: w, first: first, next: next, sent: sent}
}

func (f docTerminalFixture) tick(live map[string]liveAgent) (finished []workerTickResult, dead []*Worker) {
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	finished, dead, _, _ = f.sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{f.worker.Name: f.worker}, live, nil, nil, nil)
	return finished, dead
}

func (f docTerminalFixture) assertContinues(t *testing.T) {
	t.Helper()
	if f.worker.ConvTrigger != "" {
		t.Fatalf("terminal turn retained its anchor %s", f.worker.ConvTrigger)
	}
	if !routeDocTurn(f.sp, f.node, f.next) {
		t.Fatal("next comment could not route to the worker")
	}
	deliverDocTurn(t, f.sp, f.worker, f.next)
	f.sp.workerSettled(t.Context(), f.worker, false)
	expectDocTurn(t, f.sent, f.next, "答复 "+f.next.ID)
}

func (f docTerminalFixture) assertFailedReply(t *testing.T) {
	t.Helper()
	out := f.h.store.out("doc-" + f.first.ID)
	if out == nil || out.State != extproto.DeliveryFailed || out.Text != "" {
		t.Fatalf("expected a failed receipt without an answer, got %+v", out)
	}
}

func TestLarkDocAITerminalUnconfirmedReleasesTurn(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "prompt unconfirmed"
		if restart {
			name = "restart recovery uncertain"
		}
		t.Run(name, func(t *testing.T) {
			f := newDocTerminalFixture(t)
			w := f.worker
			if _, _, _, ok := f.sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{f.first}); !ok {
				t.Fatal("could not start the first delivery")
			}
			if restart {
				f.sp.recoverDeliveries(t.Context(), nil, map[string]liveAgent{
					w.Name: {Pane: w.PaneID, Status: "idle", Kind: w.Kind},
				})
			} else {
				f.sp.mu.Lock()
				f.sp.finishDeliveryLocked(w.Name, []*Trigger{f.first}, false, "prompt unconfirmed")
				f.sp.mu.Unlock()
			}
			if f.first.Status != "failed" {
				t.Fatalf("delivery status = %q, want failed", f.first.Status)
			}
			saved, err := loadState(f.sp.db)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Workers[w.Name].ConvTrigger != "" {
				t.Fatal("failed delivery retained its anchor in SQLite")
			}
			f.assertContinues(t)
		})
	}
}

func TestLarkDocAITerminalGoneWorkerReleasesTurn(t *testing.T) {
	f := newDocTerminalFixture(t)
	w := f.worker
	deliverDocTurn(t, f.sp, w, f.first)
	w.Status, w.CompletionSeq = "working", 1
	// The absence must survive three consecutive live-list misses.
	var dead []*Worker
	for i := 0; i < workerMissThreshold; i++ {
		_, dead = f.tick(nil)
	}
	if len(dead) != 1 || dead[0] != w || !w.Ended || w.Status != "gone" {
		t.Fatal("scheduler did not detect the missing document worker")
	}
	f.sp.workerDead(t.Context(), dead[0])
	f.assertFailedReply(t)
	if w.ConvTrigger != "" {
		t.Fatalf("missing worker retained its anchor %s", w.ConvTrigger)
	}
	f.tick(map[string]liveAgent{w.Name: {Pane: w.PaneID, Status: "idle", Kind: w.Kind, CompletionSeq: 1}})
	if w.Ended {
		t.Fatal("worker did not come back")
	}
	f.assertContinues(t)
}

func TestLarkDocAITerminalRestoredPaneReleasesStaleTurn(t *testing.T) {
	for _, status := range []string{"idle", "done"} {
		t.Run(status, func(t *testing.T) {
			f := newDocTerminalFixture(t)
			w := f.worker
			deliverDocTurn(t, f.sp, w, f.first)
			// The last saved observation can still hold the anchor if the
			// hub stopped before handling the vanished worker.
			w.Ended, w.Status, w.CompletionSeq = true, "gone", 1
			f.tick(map[string]liveAgent{w.Name: {Pane: w.PaneID, Status: status, Kind: w.Kind, CompletionSeq: 1}})
			if w.Ended {
				t.Fatal("worker did not come back")
			}
			f.assertContinues(t)
		})
	}
}

func TestLarkDocAITerminalInterruptedTurnDoesNotSendPartialReply(t *testing.T) {
	f := newDocTerminalFixture(t)
	w := f.worker
	deliverDocTurn(t, f.sp, w, f.first)
	w.Status, w.CompletionSeq = "blocked", 1
	finished, _ := f.tick(map[string]liveAgent{w.Name: {Pane: w.PaneID, Status: "idle", Kind: w.Kind, CompletionSeq: 1}})
	// The fixture's transcript endpoint has assistant text for the turn.
	// Scheduling normal settlement would cause that text to be sent.
	for _, job := range finished {
		f.sp.workerSettled(t.Context(), job.w, job.blocked)
	}
	f.assertFailedReply(t)
	f.assertContinues(t)
}

func TestLarkDocAITerminalUnreadableTriggerReleasesTurn(t *testing.T) {
	f := newDocTerminalFixture(t)
	w := f.worker
	deliverDocTurn(t, f.sp, w, f.first)
	f.sp.st.Triggers = f.sp.st.Triggers[1:]
	if _, err := f.sp.db.Exec(`ALTER TABLE triggers RENAME TO unavailable_triggers`); err != nil {
		t.Fatal(err)
	}
	f.sp.workerSettled(t.Context(), w, false)
	if _, err := f.sp.db.Exec(`ALTER TABLE unavailable_triggers RENAME TO triggers`); err != nil {
		t.Fatal(err)
	}
	f.assertContinues(t)
}

func TestLarkDocAIStoppedWorkerFailsActiveComment(t *testing.T) {
	f := newDocTerminalFixture(t)
	deliverDocTurn(t, f.sp, f.worker, f.first)
	if err := f.sp.s.stopWorker(t.Context(), f.worker.Name); err != nil {
		t.Fatal(err)
	}
	f.assertFailedReply(t)
	if f.worker.ConvTrigger != "" {
		t.Fatalf("stopped worker retained its anchor %s", f.worker.ConvTrigger)
	}
}

func TestLarkDocAIFailsActiveCommentWhenAnswerCannotEnterOutbox(t *testing.T) {
	f := newDocTerminalFixture(t)
	deliverDocTurn(t, f.sp, f.worker, f.first)
	if _, err := f.sp.db.Exec(`CREATE TRIGGER reject_pending_doc_answer BEFORE INSERT ON ext_outbox
		WHEN NEW.state = 'pending' BEGIN SELECT RAISE(ABORT, 'simulated outbox failure'); END`); err != nil {
		t.Fatal(err)
	}
	f.sp.workerSettled(t.Context(), f.worker, false)
	f.assertFailedReply(t)
}
