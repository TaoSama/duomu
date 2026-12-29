package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestRuntimeAlertRouterLaunchAutoRecovery(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	base := time.Date(2026, 12, 29, 9, 4, 0, 0, time.UTC)

	sp.mu.Lock()
	var msg string
	for range routerFailsToTell {
		msg = sp.routerLaunchFailedLocked("hub", errors.New("agent_not_ready"))
	}
	if msg == "" {
		sp.mu.Unlock()
		t.Fatal("expected launch failure message after 3 consecutive failures")
	}
	e := sp.addEntryLocked("event", mainThread, msg, routerName, "error")
	sp.setRouterLaunchAlert("hub", msg, e.ID, base)
	sp.mu.Unlock()

	rec := call(http.MethodGet, "/api/super?entries=0", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super?entries=0 = %d: %s", rec.Code, rec.Body.String())
	}
	var view superCompactView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode compact view: %v", err)
	}
	if len(view.ResourceAlerts) != 1 {
		t.Fatalf("resource_alerts = %+v, want 1 active router_launch_fail alert", view.ResourceAlerts)
	}
	got := view.ResourceAlerts[0]
	if got.Kind != routerLaunchAlertKind || got.Summary != "Duomu 连着 3 次没能启动，还在自动重试" ||
		got.Reason != "agent_not_ready" || got.EntryID != e.ID || got.DismissID == "" || got.Dismissed {
		t.Fatalf("unexpected router launch alert: %+v", got)
	}

	// Router recovery clears the active alert automatically even though the historical chat event remains.
	sp.mu.Lock()
	sp.routerLaunchOKLocked()
	sp.mu.Unlock()

	rec = call(http.MethodGet, "/api/super?entries=0", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode recovered view: %v", err)
	}
	if len(view.ResourceAlerts) != 0 {
		t.Fatalf("recovered router left stale alert: %+v", view.ResourceAlerts)
	}
}

func TestRuntimeAlertDeliveryFailDismissAndAutoRecovery(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	t1 := time.Date(2026, 12, 29, 3, 41, 0, 0, time.UTC)

	sp.mu.Lock()
	e1 := sp.addEntryLocked("event", mainThread, "没能把消息送进 Duomu 的终端（#t90701）：终端写入超时", routerName, "error")
	sp.setDeliveryAlert(routerName, "hub", e1.Text, e1.ID, t1)
	sp.mu.Unlock()

	snapshot := func() []resourceAlertView {
		t.Helper()
		rec := call(http.MethodGet, "/api/super?entries=0", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/super?entries=0 = %d: %s", rec.Code, rec.Body.String())
		}
		var view superCompactView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		return view.ResourceAlerts
	}

	alerts := snapshot()
	if len(alerts) != 1 || alerts[0].Kind != deliveryAlertKind || alerts[0].EntryID != e1.ID || alerts[0].Dismissed {
		t.Fatalf("initial delivery alert = %+v", alerts)
	}
	dismissID := alerts[0].DismissID

	// Dismissing via the unified alert dismiss endpoint marks it dismissed and persists to SQLite.
	rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": dismissID})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss delivery alert = %d: %s", rec.Code, rec.Body.String())
	}
	alerts = snapshot()
	if len(alerts) != 1 || !alerts[0].Dismissed || alerts[0].DismissID != dismissID {
		t.Fatalf("expected dismissed delivery alert, got %+v", alerts)
	}

	db, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reopened := &Super{db: db}
	reopened.setDeliveryAlert(routerName, "hub", e1.Text, e1.ID, t1)
	if got := reopened.resourceAlertViews(t1.Add(time.Minute)); len(got) != 1 || !got[0].Dismissed {
		t.Fatalf("reopened delivery dismissal = %+v, want dismissed", got)
	}

	// A newer delivery failure incident resurfaces with a fresh DismissID.
	t2 := t1.Add(10 * time.Minute)
	sp.mu.Lock()
	e2 := sp.addEntryLocked("event", mainThread, "没能把消息送进 Duomu 的终端（#t90709）：pane busy", routerName, "error")
	sp.setDeliveryAlert(routerName, "hub", e2.Text, e2.ID, t2)
	sp.mu.Unlock()
	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].Dismissed || alerts[0].DismissID == dismissID {
		t.Fatalf("new incident should resurface undismissed: %+v", alerts)
	}

	// Subsequent recovery clears the delivery alert automatically.
	sp.clearDeliveryAlert(routerName)
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("cleared delivery alert still present: %+v", alerts)
	}

	// Worker delivery failure auto-clears once that worker ends.
	sp.mu.Lock()
	sp.st.Workers["wk-1"] = &Worker{Name: "wk-1", Status: "working", Machine: "hub"}
	sp.setDeliveryAlert("wk-1", "hub", "没能把消息送进 wk-1 的终端（#t90800）：timeout", "e-wk", t2)
	sp.mu.Unlock()
	if alerts = snapshot(); len(alerts) != 1 || alerts[0].ID != "delivery:wk-1" {
		t.Fatalf("worker delivery alert = %+v", alerts)
	}
	sp.mu.Lock()
	sp.st.Workers["wk-1"].Ended = true
	sp.mu.Unlock()
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("ended worker delivery alert should auto-clear: %+v", alerts)
	}
}

func TestRuntimeAlertRouterProblemAutoRecoveryAndFailoverDedup(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.routerProblem = routerStalledProblem
	sp.mu.Unlock()

	first := sp.resourceAlertViews(now)
	if len(first) != 1 || first[0].Kind != routerProblemAlertKind || first[0].DismissID == "" {
		t.Fatalf("router_problem alert = %+v", first)
	}
	second := sp.resourceAlertViews(now.Add(30 * time.Second))
	if len(second) != 1 || second[0].DismissID != first[0].DismissID {
		t.Fatalf("router_problem DismissID drifted across polls: %+v vs %+v", first[0], second[0])
	}

	// Active failover already surfaces a dedicated unified banner; do not duplicate router_problem.
	sp.mu.Lock()
	sp.routerFallback.Active = true
	sp.mu.Unlock()
	if got := sp.resourceAlertViews(now.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("failover active should suppress duplicate router_problem: %+v", got)
	}

	// Clearing routerProblem clears the alert automatically.
	sp.mu.Lock()
	sp.routerFallback.Active = false
	sp.routerProblem = ""
	sp.mu.Unlock()
	if got := sp.resourceAlertViews(now.Add(2 * time.Minute)); len(got) != 0 {
		t.Fatalf("cleared routerProblem left alert: %+v", got)
	}
}
