package duomu

import (
	"testing"
	"time"
)

func TestWorkerTerminalErrorDiagnosticPersistsAndClears(t *testing.T) {
	_, sp, _ := simAgent(t)
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Resumed: len(routerRetryWait)}
	sp.st.Workers[w.Name] = w
	const diagnostic = "API Error: 503 service unavailable\nmodel service did not finish the response"
	n, quota := w.planStop(diagnostic, time.Now())
	if n != len(routerRetryWait) || quota || !w.RuntimeError || w.Resumed != 0 || w.ErrorRetries != len(routerRetryWait) || w.LastError != diagnostic {
		t.Fatalf("terminal diagnostic not retained: n=%d quota=%v worker=%+v", n, quota, w)
	}
	sp.dirty = true
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	reloadWorkerTestState(t, sp)
	w = sp.st.Workers[w.Name]
	if w.LastError != diagnostic || w.Resumed != 0 || w.ErrorRetries != len(routerRetryWait) || w.recovery() != "error" {
		t.Fatalf("diagnostic did not survive reload: %+v", w)
	}
	views := summarizeWorkers([]*Worker{w}, nil)
	if len(views) != 1 || views[0].LastError != diagnostic || views[0].ErrorRetries != len(routerRetryWait) || views[0].Recovery != "error" {
		t.Fatalf("browser summary omitted the diagnostic: %+v", views)
	}
	w.clearResume()
	if w.LastError != "" || w.Resumed != 0 || w.ErrorRetries != 0 || w.RuntimeError || w.recovery() != "" {
		t.Fatalf("recovery cleanup left stale diagnostics: %+v", w)
	}
}
