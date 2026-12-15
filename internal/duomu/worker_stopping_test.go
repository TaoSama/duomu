package duomu

import (
	"slices"
	"testing"
)

func TestWorkerStoppingDefersSubscriberRouting(t *testing.T) {
	for _, closeOK := range []bool{true, false} {
		name := "close fails"
		if closeOK {
			name = "close succeeds"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.Paused = true // inspect routing without sending
			thread := "test:subscription"
			w := &Worker{Name: "w1", Kind: "claude", Thread: thread, Status: "idle",
				Session: "fixture-session", WorkspaceID: "test-workspace", stopping: true}
			w.PaneID = f.add(w.WorkspaceID, "fixture", w.Name, w.Kind, sp.s.home)
			f.panes[w.PaneID].screen = workerIdleScreen(w.Kind)
			sp.st.Workers[w.Name] = w
			sp.threadLocked(thread).Subscribers = []string{w.Name}
			tr := sp.Ingest("system", thread, "fixture", "arrived during stop", "", "", "")

			sp.tick(t.Context())
			if tr.Status != "queued" || len(tr.Targets) != 0 {
				t.Errorf("event routed before the close result: status %s, targets %v", tr.Status, tr.Targets)
			}
			sp.mu.Lock()
			w.stopping = false
			sp.mu.Unlock()
			if !closeOK {
				f.mu.Lock()
				f.closeError = &HerdrError{Code: "close_failed"}
				f.mu.Unlock()
			}
			if err := sp.s.stopWorker(t.Context(), w.Name); (err == nil) != closeOK {
				t.Fatalf("unexpected close result: %v", err)
			}

			sp.tick(t.Context())
			target := w.Name
			if closeOK {
				target = routerName
			}
			if tr.Status != "queued" || !slices.Equal(tr.Targets, []string{target}) {
				t.Fatalf("event after close = %s %v, want queued for %s", tr.Status, tr.Targets, target)
			}
		})
	}
}

func TestWorkerStoppingKeepsReceiptFromReroute(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	w := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle", stopping: true}
	sp.st.Workers[w.Name] = w
	tr := sp.Ingest("router", mainThread, routerName, "queued before stop", "", w.Name, "")
	tr.Receipt = &deliveryReceipt{Target: w.Name}

	sp.rerouteToRouter(w.Name, []*Trigger{tr})
	if tr.Status != "queued" || !slices.Equal(tr.Targets, []string{w.Name}) || tr.Receipt.State != "" || tr.Receipt.RoutedBack {
		t.Errorf("receipt rerouted before stop completed: status %s, targets %v, receipt %+v", tr.Status, tr.Targets, tr.Receipt)
	}
	w.stopping = false
	if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
		t.Fatal(err)
	}
	if tr.Status != "failed" || tr.Receipt.Reason != "原会话已停止" || tr.Receipt.RoutedBack {
		t.Fatalf("receipt after confirmed stop = %s %+v", tr.Status, tr.Receipt)
	}
}
