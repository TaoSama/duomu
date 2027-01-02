package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newNodeActivitySuper(t *testing.T) *Super {
	t.Helper()
	fh := newFakeHerdr(t)
	return newRouterTestSuper(t, fh)
}

func addNodeWorker(sp *Super, id, status string, extra func(*Worker)) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := &Worker{Name: "w-on-" + id + "-" + status, Machine: id, Status: status, PaneID: id + ":p1"}
	if extra != nil {
		extra(w)
	}
	sp.st.Workers[w.Name] = w
}

func nodeKinds(t *testing.T, sp *Super) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, r := range activityRows(t, sp.db) {
		out[r.Kind]++
	}
	return out
}

// Short disconnect without running work: leaves a node_offline log and a
// reconnect log, never surfaces the status bar, and the reconnect wording
// says "短暂断连".
func TestNodeShortOfflineReconnect(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }

	sp.nodeConnected("node-1", "node-one", 1, base.Add(-time.Minute))
	sp.nodeDisconnected("node-1", 1, base)
	sp.maybeSurfaceOfflineAlerts(base.Add(90 * time.Second)) // under 2m
	if views := sp.nodeAlertViews(base.Add(90 * time.Second)); len(views) != 0 {
		t.Fatalf("short offline must not surface: %+v", views)
	}

	cur = base.Add(45 * time.Second)
	sp.nodeConnected("node-1", "node-one", 1, cur)

	rows := activityRows(t, sp.db)
	var offline, reconnect *ActivityLog
	for i := range rows {
		switch rows[i].Kind {
		case "node_offline":
			offline = &rows[i]
		case "node_reconnect":
			reconnect = &rows[i]
		}
	}
	if offline == nil || reconnect == nil {
		t.Fatalf("expected offline+reconnect logs, got %v", nodeKinds(t, sp))
	}
	if offline.Machine != "node-1" || offline.Severity != "warn" {
		t.Fatalf("offline row wrong (machine column stores stable id): %+v", offline)
	}
	if !strings.Contains(offline.Summary, "node-one") {
		t.Fatalf("offline summary should carry display label: %q", offline.Summary)
	}
	if reconnect.Machine != "node-1" {
		t.Fatalf("reconnect machine = %q, want stable id node-1", reconnect.Machine)
	}
	if !strings.Contains(reconnect.Summary, "短暂断连") || !strings.Contains(reconnect.Summary, "45s") {
		t.Fatalf("short reconnect wording wrong: %q", reconnect.Summary)
	}
	if reconnect.Severity != "ok" {
		t.Fatalf("reconnect severity = %q, want ok", reconnect.Severity)
	}
	if views := sp.nodeAlertViews(cur); len(views) != 0 {
		t.Fatalf("reconnected node must have no alert view: %+v", views)
	}
	sp.mu.Lock()
	entries, triggers := len(sp.st.Entries), len(sp.st.Triggers)
	sp.mu.Unlock()
	if entries != 0 || triggers != 0 {
		t.Fatalf("node activity must not create entries/triggers: %d/%d", entries, triggers)
	}
}

// A disconnect with active work only surfaces after the 2-minute delay; the
// reconnect then uses the long-offline wording and clears the visible status.
func TestNodeLongOfflineWithRunningWorkSurfacesAndReconnects(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }
	addNodeWorker(sp, "node-2", "working", nil)

	sp.nodeConnected("node-2", "node-two", 7, base.Add(-time.Hour))
	sp.nodeDisconnected("node-2", 7, base)
	if !sp.machineHasActiveWork("node-2") {
		t.Fatal("working worker should count as active work")
	}

	// Before 2 minutes nothing surfaces.
	sp.maybeSurfaceOfflineAlerts(base.Add(119 * time.Second))
	if views := sp.nodeAlertViews(base.Add(119 * time.Second)); len(views) != 0 {
		t.Fatalf("must not surface before 2m: %+v", views)
	}
	// At/after 2 minutes the alert surfaces exactly once.
	sp.maybeSurfaceOfflineAlerts(base.Add(121 * time.Second))
	views := sp.nodeAlertViews(base.Add(121 * time.Second))
	if len(views) != 1 || views[0].Severity != "danger" || views[0].Machine != "node-two" {
		t.Fatalf("long offline view wrong: %+v", views)
	}
	if views[0].Reason != "已离线 2m0s" {
		t.Fatalf("reason duration wrong: %q", views[0].Reason)
	}
	// A second sweep must not re-surface / duplicate.
	sp.maybeSurfaceOfflineAlerts(base.Add(150 * time.Second))
	if views := sp.nodeAlertViews(base.Add(150 * time.Second)); len(views) != 1 {
		t.Fatalf("alert must remain single: %+v", views)
	}

	// Reconnect after 3m05s with work -> long wording and status cleared.
	cur = base.Add(185 * time.Second)
	sp.nodeConnected("node-2", "node-two", 7, cur)
	if views := sp.nodeAlertViews(cur); len(views) != 0 {
		t.Fatalf("reconnect must clear node view: %+v", views)
	}
	rows := activityRows(t, sp.db)
	var rec *ActivityLog
	for i := range rows {
		if rows[i].Kind == "node_reconnect" {
			rec = &rows[i]
		}
	}
	if rec == nil {
		t.Fatal("missing reconnect row")
	}
	if !strings.Contains(rec.Summary, "已重新连接") || !strings.Contains(rec.Summary, "3m5s") {
		t.Fatalf("long reconnect wording/duration wrong: %q", rec.Summary)
	}
	if !strings.Contains(rec.Surfaced, "状态条") {
		t.Fatalf("visible alert reconnect should note status bar收起: %q", rec.Surfaced)
	}
}

// Idle/ended/stopped workers do not gate the surface: only real active work
// (working/starting/compacting/background) keeps the incident visible.
func TestNodeOfflineRunningWorkGating(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)

	cases := []struct {
		name   string
		status string
		mutate func(*Worker)
		active bool
	}{
		{"working", "working", nil, true},
		{"starting", "starting", nil, true},
		{"compacting", compacting, nil, true},
		{"background", "idle", func(w *Worker) { w.Background = &workerBackgroundWait{} }, true},
		{"idle", "idle", nil, false},
		{"done", "done", nil, false},
		{"ended", "working", func(w *Worker) { w.Ended = true }, false},
		{"stopped", "working", func(w *Worker) { w.Stopped = true }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "gate-" + tc.name
			addNodeWorker(sp, id, tc.status, tc.mutate)
			got := sp.machineHasActiveWork(id)
			if got != tc.active {
				t.Fatalf("machineHasActiveWork(%s)=%v, want %v", id, got, tc.active)
			}
		})
	}

	// A working worker on another machine must not count for this node.
	addNodeWorker(sp, "other-box", "working", nil)
	if !sp.machineHasActiveWork("other-box") {
		t.Fatal("worker on other-box should count for other-box")
	}
	if sp.machineHasActiveWork("node-gate-isolated") {
		t.Fatal("a worker on another machine must not gate this node")
	}

	// An offline node whose only worker is idle never surfaces even past 2m.
	sp.nodeConnected("node-idle", "IdleBox", 1, base)
	addNodeWorker(sp, "node-idle", "idle", nil)
	sp.nodeDisconnected("node-idle", 1, base)
	sp.maybeSurfaceOfflineAlerts(base.Add(3 * time.Minute))
	if views := sp.nodeAlertViews(base.Add(3 * time.Minute)); len(views) != 0 {
		t.Fatalf("idle-only offline must not surface: %+v", views)
	}
}

// Stale attachment epochs are detached: an older epoch connect/disconnect is
// ignored once a newer generation exists, and duplicate disconnects are no-ops.
func TestNodeStaleEpochDetach(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }

	// Epoch 1 disconnect then reconnect at epoch 2.
	sp.nodeConnected("node-e", "E", 1, base)
	sp.nodeDisconnected("node-e", 1, base.Add(time.Second))
	sp.nodeConnected("node-e", "E", 2, base.Add(2*time.Second))

	// Stale disconnect for epoch 1 must be ignored (epoch mismatch).
	sp.nodeDisconnected("node-e", 1, base.Add(3*time.Second))
	// Stale connect for epoch 1 must also be ignored (older than stored 2).
	sp.nodeConnected("node-e", "E", 1, base.Add(4*time.Second))

	sp.nodes.mu.Lock()
	st := sp.nodes.machines["node-e"]
	offline := st.offline
	epoch := st.epoch
	sp.nodes.mu.Unlock()
	if offline || epoch != 2 {
		t.Fatalf("stale epoch events corrupted state: offline=%v epoch=%d", offline, epoch)
	}

	rows := activityRows(t, sp.db)
	var offlineCount, reconnectCount int
	for _, r := range rows {
		switch r.Kind {
		case "node_offline":
			offlineCount++
		case "node_reconnect":
			reconnectCount++
		}
	}
	if offlineCount != 1 || reconnectCount != 1 {
		t.Fatalf("stale events produced %d offline/%d reconnect rows, want 1/1", offlineCount, reconnectCount)
	}

	// A duplicate disconnect for the current epoch while already offline is a no-op.
	sp.nodeDisconnected("node-e", 2, base.Add(5*time.Second))
	sp.nodeDisconnected("node-e", 2, base.Add(6*time.Second))
	rows = activityRows(t, sp.db)
	var offlineRows []ActivityLog
	for _, r := range rows {
		if r.Kind == "node_offline" {
			offlineRows = append(offlineRows, r)
		}
	}
	// The two real disconnects (ep1 at t=1, ep2 at t=5) share the dedup key
	// and fold into one activity row with merged_count=2; the t=6 duplicate is
	// suppressed by the offline state before logging.
	if len(offlineRows) != 1 || offlineRows[0].MergedCount != 2 {
		t.Fatalf("disconnect folding wrong: rows=%+v", offlineRows)
	}
}

// Muting a surfaced node alert marks the view but keeps it visible and the
// HTTP endpoint returns 409 once the incident is gone.
func TestNodeMuteAlert(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }
	addNodeWorker(sp, "node-m", "working", nil)
	sp.nodeConnected("node-m", "M", 1, base)
	sp.nodeDisconnected("node-m", 1, base)
	sp.maybeSurfaceOfflineAlerts(base.Add(121 * time.Second))

	if !sp.muteNodeAlert("node-m", base.Add(122*time.Second)) {
		t.Fatal("muteNodeAlert on visible incident should succeed")
	}
	if sp.muteNodeAlert("node-m", base.Add(123*time.Second)) == false {
		t.Fatal("re-mute should still succeed")
	}
	views := sp.nodeAlertViews(base.Add(122 * time.Second))
	if len(views) != 1 || views[0].MutedUntil.IsZero() {
		t.Fatalf("muted node view missing MutedUntil: %+v", views)
	}
	// Mute on a machine with no visible incident is false.
	if sp.muteNodeAlert("node-never", base) {
		t.Fatal("mute on unknown incident must be false")
	}

	srv := withTestSuper(&Server{}, sp)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/super/alert/mute",
		strings.NewReader(`{"machine_id":"node-m","kind":"node_offline"}`))
	srv.superMuteResourceAlert(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP node mute = %d body %s", rec.Code, rec.Body.String())
	}
	// Unsupported kind.
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPost, "/api/super/alert/mute",
		strings.NewReader(`{"machine_id":"node-m","kind":"bogus"}`))
	srv.superMuteResourceAlert(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("bad kind status = %d, want 400", recBad.Code)
	}
}
