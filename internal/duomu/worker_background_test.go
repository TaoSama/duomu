package duomu

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTickWaitsForWorkerBackground(t *testing.T) {
	for _, resumes := range []bool{false, true} {
		name := "same herdr status"
		if resumes {
			name = "worker starts another turn"
		}
		t.Run(name, func(t *testing.T) {
			_, sp, p := simAgent(t)
			sp.st.Settings.Paused = true
			w := &Worker{Name: "worker-1", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
			sp.st.Workers[w.Name] = w
			ctx := context.Background()
			p.status, p.detection = "done", "● Shell started\n❯"
			sp.tick(ctx) // herdr reports done before the footer is painted
			sp.tick(ctx) // it can still be covered on the next tick
			p.detection += "\n  ⏵⏵ bypass permissions on · 1 shell"
			sp.tick(ctx)
			sp.tick(ctx)
			if got := len(sp.st.Triggers); got != 0 {
				t.Fatalf("sent %d events while the worker was waiting", got)
			}
			withFooter := p.detection
			p.detection = "● Shell started\n❯"
			sp.tick(ctx) // one frame hides the footer
			p.detection = withFooter
			sp.tick(ctx)
			if !w.Background.clearAt.IsZero() {
				t.Fatal("the restored footer did not reset the grace period")
			}
			p.detection = "● All work done\n❯"
			sp.tick(ctx)
			sp.tick(ctx) // the footer already disappeared, but herdr still says done
			if got := len(sp.st.Triggers); got != 0 {
				t.Fatalf("sent %d events during the footer grace period", got)
			}
			if resumes {
				p.status = "working"
				sp.tick(ctx)
				p.status = "done"
				sp.tick(ctx)
				if got := len(sp.st.Triggers); got != 0 {
					t.Fatalf("sent %d events before confirming the new turn", got)
				}
			}
			w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
			sp.tick(ctx)
			sp.tick(ctx)
			got := sp.st.Triggers
			if len(got) != 1 || !strings.Contains(got[0].Text, "finished a turn") {
				t.Fatalf("want exactly one completion, got %+v", got)
			}
		})
	}
}

// Repeated unreadable-terminal reads log at most one warning per worker inside
// the throttle window; a recovered read clears the marker so a fresh outage
// logs again.
func TestUnreadableTerminalLogIsThrottledAndClearsOnRecovery(t *testing.T) {
	f, sp, p := simAgent(t)
	clock := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return clock }
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "done", PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	f.recentUnwrappedError = &HerdrError{Code: "node_unavailable", Message: "fixture node unreachable"}

	if _, _, ok := sp.workerAgentErrorAndScreen(t.Context(), w, ""); ok {
		t.Fatal("first read must report unreadable")
	}
	first := sp.screenReadFailAt[w.Name]
	if first.IsZero() {
		t.Fatal("first failure must record the throttle marker")
	}
	// More failures inside the window must not move the marker.
	clock = clock.Add(30 * time.Second)
	if _, _, ok := sp.workerAgentErrorAndScreen(t.Context(), w, ""); ok {
		t.Fatal("second read must still report unreadable")
	}
	if got := sp.screenReadFailAt[w.Name]; !got.Equal(first) {
		t.Fatalf("marker moved inside the throttle window: %v -> %v", first, got)
	}
	// After the interval elapses, a failure logs again and refreshes the marker.
	clock = clock.Add(screenReadFailLogInterval + time.Second)
	if _, _, ok := sp.workerAgentErrorAndScreen(t.Context(), w, ""); ok {
		t.Fatal("third read must still report unreadable")
	}
	if got := sp.screenReadFailAt[w.Name]; !got.After(first) {
		t.Fatalf("marker should refresh after the interval, got %v vs %v", got, first)
	}
	// A recovered read clears the marker so a later outage is visible at once.
	f.recentUnwrappedError = nil
	p.sim = true
	if _, _, ok := sp.workerAgentErrorAndScreen(t.Context(), w, ""); !ok {
		t.Fatal("read must recover after the error is cleared")
	}
	if _, present := sp.screenReadFailAt[w.Name]; present {
		t.Fatal("a successful read must clear the throttle marker")
	}
}

func TestTickSettlementWaitsWhenTerminalUnreadable(t *testing.T) {
	f, sp, p := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	ctx := context.Background()
	p.status, p.detection = "done", "● All work done\n❯"
	sp.tick(ctx) // arms the background wait
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)

	// The footer confirms the turn ended, but the settlement screen read fails.
	// That must never look like a clean "finished a turn".
	f.recentUnwrappedError = &HerdrError{Code: "node_unavailable", Message: "fixture node unreachable"}
	sp.tick(ctx)
	sp.tick(ctx)
	if len(sp.st.Triggers) != 0 {
		t.Fatalf("unreadable terminal settled as a clean turn: %+v", sp.st.Triggers)
	}
	if w.Background == nil {
		t.Fatal("the background wait must stay parked while the terminal is unreadable")
	}

	// Once the node is readable again, the turn settles normally.
	f.recentUnwrappedError = nil
	sp.tick(ctx)
	got := sp.st.Triggers
	if len(got) != 1 || !strings.Contains(got[0].Text, "finished a turn") {
		t.Fatalf("want one normal completion after recovery, got %+v", got)
	}
	if w.Background != nil {
		t.Fatalf("background wait should clear after settlement, got %+v", w.Background)
	}
}

func TestTickReportsStalledBackgroundOnce(t *testing.T) {
	_, sp, p := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	ctx := context.Background()
	p.status, p.detection = "done", "● Shell started\n❯\n  ⏵⏵ bypass permissions on · 1 shell"
	sp.tick(ctx)
	sp.tick(ctx)
	w.Background.Since = time.Now().Add(-19 * time.Minute)
	sp.tick(ctx)
	w.Background.Since = time.Now().Add(-21 * time.Minute)
	p.detection = strings.Replace(p.detection, "Shell started", "Shell wrote its first output", 1)
	sp.tick(ctx)
	if got := len(sp.st.Triggers); got != 0 {
		t.Fatalf("sent %d stall events before 20 minutes without progress", got)
	}
	w.Background.Since = time.Now().Add(-21 * time.Minute)
	sp.tick(ctx)
	sp.tick(ctx)
	got := sp.st.Triggers
	if len(got) != 1 || !strings.Contains(got[0].Text, "20 minutes") || !strings.Contains(got[0].Text, "1 shell") {
		t.Fatalf("want one stall event with the background work, got %+v", got)
	}
	reloadWorkerTestState(t, sp)
	w = sp.st.Workers[w.Name]
	sp.tick(ctx)
	if len(sp.st.Triggers) != 1 || !w.Background.Stalled {
		t.Fatal("the stall warning must not repeat after restarting")
	}
	p.detection = "● Shell finished\n❯"
	sp.tick(ctx)
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(ctx)
	if got := sp.st.Triggers; len(got) != 2 || !strings.Contains(got[1].Text, "finished a turn") {
		t.Fatalf("want completion after the stall event, got %+v", got)
	}
}

func TestTickRestoresPendingWorkerCompletion(t *testing.T) {
	_, sp, p := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	ctx := context.Background()
	p.status, p.detection = "done", "● All work done\n❯"
	sp.tick(ctx)
	reloadWorkerTestState(t, sp) // restart while an ordinary turn is in its grace period
	w = sp.st.Workers[w.Name]
	if w.Background == nil || w.Status != "done" {
		t.Fatalf("lost the pending completion on restart: %+v", w)
	}
	sp.tick(ctx)
	if w.Background.clearAt.IsZero() || len(sp.st.Triggers) != 0 {
		t.Fatal("restart must confirm a freshly observed empty footer")
	}
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(ctx)
	reloadWorkerTestState(t, sp)
	sp.tick(ctx)
	got := sp.st.Triggers
	if sp.st.Workers[w.Name].Background != nil || len(got) != 1 || !strings.Contains(got[0].Text, "finished a turn") {
		t.Fatalf("want one durable completion and a cleared wait, got %+v", got)
	}
}

func reloadWorkerTestState(t *testing.T, sp *Super) {
	t.Helper()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.st = st
}

func TestTickHandlesReportOrBlockDuringWorkerWait(t *testing.T) {
	for _, name := range []string{"report", "blocked"} {
		t.Run(name, func(t *testing.T) {
			_, sp, p := simAgent(t)
			sp.st.Settings.Paused = true
			w := &Worker{Name: "worker-1", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
			sp.st.Workers[w.Name] = w
			ctx := context.Background()
			p.status, p.detection = "done", "⏵⏵ bypass permissions on · 1 shell"
			sp.tick(ctx)
			sp.tick(ctx)
			want := "BLOCKED"
			if name == "report" {
				if err := sp.Report(t.Context(), w.Name, "The task is done"); err != nil {
					t.Fatal(err)
				}
				p.detection = "● The task is done\n❯"
				sp.tick(ctx)
				w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
				want = "report from"
			} else {
				p.status = "blocked"
			}
			sp.tick(ctx)
			got := sp.st.Triggers
			if name == "report" {
				if w.Background != nil || len(got) != 2 || !strings.Contains(got[0].Text, want) || !strings.Contains(got[1].Text, "finished a turn") {
					t.Fatalf("want the progress report and final completion after background work, got %+v", got)
				}
				return
			}
			if w.Background != nil || len(got) != 1 || !strings.Contains(got[0].Text, want) {
				t.Fatalf("want only the %s event and a cleared wait, got %+v", name, got)
			}
		})
	}
}
