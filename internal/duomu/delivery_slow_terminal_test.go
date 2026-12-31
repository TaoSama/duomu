package duomu

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// The terminal loses Enters and is slow to answer: a message that shows in its
// input box is still submitted, once, and never pasted again. The waits are the
// real ones, on a clock of the test's own.
func TestSlowTerminalStillSubmitsTheMessage(t *testing.T) {
	wait := promptConfirmWait // simAgent shortens it
	for _, tc := range []struct {
		answer     time.Duration
		lostEnters int // after the first one, which herdr sends itself
		submitted  bool
	}{
		{0, 0, true},
		{400 * time.Millisecond, 0, true},
		{700 * time.Millisecond, 0, true},
		{800 * time.Millisecond, 0, true},
		{400 * time.Millisecond, 1, true},
		{700 * time.Millisecond, 1, true},
		// Too slow to be read back: it stays in the box, and the user is told.
		{time.Second, 0, false},
		{1500 * time.Millisecond, 0, false},
	} {
		t.Run(fmt.Sprintf("%s/lost=%d", tc.answer, tc.lostEnters), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, sp, p := simAgent(t)
				promptConfirmWait = wait
				withLog(t, sp, p)
				tr := queueWorkerReceipt(t, sp)
				sp.st.Workers["worker-1"].Kind = "claude"
				sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
					if err := sleepCtx(ctx, tc.answer); err != nil {
						return nil, err
					}
					return f.dial(ctx)
				}
				p.sim, p.status, p.screen = false, "idle", "────\n❯\n────\n"
				var text string
				p.onPrompt = func(s string) {
					text = s
					p.screen = "────\n❯ [collie] 1 new event\n\n  " + receiptProbe(tr.ID) + "chat:main\n  [Pasted text #1 +4 lines]\n────\n"
				}
				lost := tc.lostEnters
				p.onKeys = func([]string) {
					if lost--; lost >= 0 {
						return
					}
					p.box = text
					p.enter()
					p.screen = "❯ " + receiptProbe(tr.ID) + "chat:main\n────\n❯\n────\n"
				}
				sp.deliver(t.Context(), "worker-1", []*Trigger{tr})
				status := func() string {
					sp.mu.Lock()
					defer sp.mu.Unlock()
					return tr.Status
				}
				for end := time.Now().Add(3 * time.Minute); status() != "delivered" && status() != "failed"; {
					if time.Now().After(end) {
						t.Fatalf("still %s after 3 minutes", status())
					}
					time.Sleep(2 * time.Second)
					sp.tick(t.Context())
				}
				time.Sleep(time.Minute) // let slow calls in the background end
				synctest.Wait()

				if n := f.count("agent.prompt") + f.count("pane.send_text"); n != 1 {
					t.Errorf("sent the text %d times", n)
				}
				keys, r := f.count("pane.send_keys"), tr.Receipt
				if !tc.submitted {
					if keys != 0 || len(p.said) != 0 || tr.Status != "failed" || r.State != "unknown" || !strings.Contains(r.Reason, "请核对会话") {
						t.Errorf("%d Enters, %d taken, %s, receipt %+v", keys, len(p.said), tr.Status, r)
					}
					return
				}
				if keys != tc.lostEnters+1 || len(p.said) != 1 || tr.Status != "delivered" || r.State != "in_session" {
					t.Errorf("%d Enters, %d taken, %s, receipt %+v", keys, len(p.said), tr.Status, r)
				}
			})
		})
	}
}

// A look that fails after the Enter was claimed has pressed nothing. The next
// pass looks again, and presses only what it still may.
func TestFailedLookDoesNotUseUpTheEnter(t *testing.T) {
	const paneID, worker = "wA:p1", "worker-1"
	broken := &HerdrError{Code: "timeout"}
	for look, fail := range map[string]func(*fakeHerdr){
		"agent": func(f *fakeHerdr) { f.agentGetError = broken },
		"screen": func(f *fakeHerdr) {
			f.onAgentGet = func() { f.recentUnwrappedError = broken }
		},
		"dialog": func(f *fakeHerdr) {
			f.onAgentGet = func() { f.readError, f.readErrorAfter = broken, len(f.reads)+1 }
		},
	} {
		for _, then := range []struct {
			name   string
			change func(p *fakePane)
			keys   int
		}{
			{"unchanged", func(*fakePane) {}, 1},
			{"a dialog opened", func(p *fakePane) {
				p.screen = "Run this command?\n> 1. Yes, run command\n  2. No, cancel\n\n↑/↓ Navigate · enter Confirm"
			}, 0},
			{"the user typed something else", func(p *fakePane) { p.screen = "› human typed unrelated draft\n  ? for shortcuts" }, 0},
			{"another message is in the box", func(p *fakePane) { p.screen = "› [collie] 1 new event\n  #t999 · chat:main" }, 0},
			{"the agent is blocked", func(p *fakePane) { p.status = "blocked" }, 0},
		} {
			t.Run(look+"/"+then.name, func(t *testing.T) {
				f, sp, p := simAgent(t)
				tr := queueBatchReceipt(t, sp, paneID)
				submitted := receiptTime()
				if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
					!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), submitted) {
					t.Fatal("could not stage deferred receipt")
				}
				p.kind, p.sim, p.status = "codex", false, "idle"
				p.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main"
				live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}
				pass := func(after time.Duration) {
					sp.reconcilePendingReceipts(t.Context(), submitted.Add(after), live, nil)
				}

				fail(f)
				pass(2 * time.Second)
				if n := f.count("pane.send_keys"); n != 0 {
					t.Fatalf("pressed %d Enters without a look", n)
				}
				saved, err := triggerByID(sp.db, tr.ID)
				if err != nil || saved.Deliveries[worker].ReadBack == nil || saved.Deliveries[worker].ReadBack.EnterSent {
					t.Fatalf("the Enter is used up: %+v, %v", saved, err)
				}

				f.agentGetError, f.onAgentGet, f.recentUnwrappedError, f.readError = nil, nil, nil, nil
				then.change(p)
				for i := range 3 {
					pass(time.Duration(4+2*i) * time.Second)
				}
				if n := f.count("pane.send_keys"); n != then.keys {
					t.Errorf("%d Enters, want %d", n, then.keys)
				}
				pass(receiptReadBackWait + time.Second)
				if n := f.count("agent.prompt") + f.count("pane.send_text"); n != 0 || tr.RetryCount != 0 {
					t.Errorf("sent the text again: %d, retry %d", n, tr.RetryCount)
				}
			})
		}
	}
}
