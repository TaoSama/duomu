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

func TestRuntimeAlertTrackedReceiptFailureAndLateConfirmAutoClear(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	sp.mu.Lock()
	entry, tr, err := sp.sayLocked("check build status", "", "", "")
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("sayLocked: %v", err)
	}
	if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{tr}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked returned false")
	}
	// Main-thread tracked chat receipt fails with no event notice / summaryUpdate.
	sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, promptUnknown.why())
	sp.mu.Unlock()

	snapshot := func() []resourceAlertView {
		t.Helper()
		rec := call(http.MethodGet, "/api/super?entries=0", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/super?entries=0 = %d: %s", rec.Code, rec.Body.String())
		}
		var view superCompactView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode compact view: %v", err)
		}
		return view.ResourceAlerts
	}

	alerts := snapshot()
	if len(alerts) != 1 {
		t.Fatalf("tracked receipt failure resource_alerts = %+v, want 1 delivery_fail alert", alerts)
	}
	got := alerts[0]
	if got.Kind != deliveryAlertKind || got.ID != "delivery:"+routerName || got.EntryID != entry.ID ||
		got.Reason != promptUnknown.why() || got.DismissID == "" {
		t.Fatalf("unexpected tracked receipt delivery alert: %+v", got)
	}

	// Late confirmation of an unrelated trigger must not clear this alert.
	if sp.clearDeliveryAlertForTrigger(routerName, "t-other") {
		t.Fatal("unrelated trigger ID unexpectedly cleared active delivery alert")
	}
	if alerts = snapshot(); len(alerts) != 1 {
		t.Fatalf("alert disappeared after unrelated trigger ID: %+v", alerts)
	}

	// Late confirmation of the failed trigger clears the delivery alert automatically.
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(tr, "pane-router", sp.now())
	sp.mu.Unlock()
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("late confirmation did not clear delivery alert: %+v", alerts)
	}
}

func TestRuntimeAlertRetryRollbackPreservesDeliveryAlert(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Date(2026, 12, 29, 10, 30, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.st.Workers["wk-retry"] = &Worker{Name: "wk-retry", Status: "idle", Machine: "hub", PaneID: "pane-wk"}
	trFail, th := sp.prepareTriggerLocked("router", mainThread, routerName, "first msg", "", "wk-retry", "")
	trFail.Status, trFail.Targets = "queued", []string{"wk-retry"}
	if err := sp.commitTriggerLocked(trFail, th, nil, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commitTriggerLocked(trFail): %v", err)
	}
	if !sp.beginDeliveryLocked("wk-retry", "pane-wk", []*Trigger{trFail}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trFail) returned false")
	}
	sp.finishDeliveryLocked("wk-retry", []*Trigger{trFail}, false, promptTyped.why())

	trNext, th2 := sp.prepareTriggerLocked("router", mainThread, routerName, "second msg", "", "wk-retry", "")
	trNext.Status, trNext.Targets = "queued", []string{"wk-retry"}
	if err := sp.commitTriggerLocked(trNext, th2, nil, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commitTriggerLocked(trNext): %v", err)
	}
	if !sp.beginDeliveryLocked("wk-retry", "pane-wk", []*Trigger{trNext}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trNext) returned false")
	}
	// Simulates agent_not_ready / agent_blocked rollback (retry=true, failure="").
	sp.finishDeliveryUnreachedLocked("wk-retry", []*Trigger{trNext})
	sp.mu.Unlock()

	if alerts := sp.resourceAlertViews(now); len(alerts) != 1 || alerts[0].ID != "delivery:wk-retry" {
		t.Fatalf("unreached retry rollback wrongly cleared delivery alert: %+v", alerts)
	}

	// Clearing summary book directly must not implicitly clear the delivery alert either.
	sp.mu.Lock()
	sp.clearRouterSendFailSummaryLocked("wk-retry")
	if !sp.beginDeliveryLocked("wk-retry", "pane-wk", []*Trigger{trNext}, false) {
		sp.mu.Unlock()
		t.Fatal("second beginDeliveryLocked(trNext) returned false")
	}
	// Plain retry=true, failure="" rollback also preserves the alert.
	sp.finishDeliveryLocked("wk-retry", []*Trigger{trNext}, true, "")
	sp.mu.Unlock()

	if alerts := sp.resourceAlertViews(now); len(alerts) != 1 || alerts[0].ID != "delivery:wk-retry" {
		t.Fatalf("retry rollback or summary clear wrongly cleared delivery alert: %+v", alerts)
	}

	// Only a real non-retry delivery success clears the delivery alert.
	sp.mu.Lock()
	if !sp.beginDeliveryLocked("wk-retry", "pane-wk", []*Trigger{trNext}, false) {
		sp.mu.Unlock()
		t.Fatal("third beginDeliveryLocked(trNext) returned false")
	}
	sp.finishDeliveryLocked("wk-retry", []*Trigger{trNext}, false, "")
	sp.mu.Unlock()

	if alerts := sp.resourceAlertViews(now); len(alerts) != 0 {
		t.Fatalf("successful delivery did not clear delivery alert: %+v", alerts)
	}
}

func TestRuntimeAlertProbeRecoveryClearsLaunchProblemButKeepsIndependentProblem(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()

	// 1) Launch failure sets both router_launch_fail and routerLaunchProblem.
	sp.mu.Lock()
	var msg string
	for range routerFailsToTell {
		msg = sp.routerLaunchFailedLocked("hub", errors.New("agent_not_ready"))
	}
	e := sp.addEntryLocked("event", mainThread, msg, routerName, "error")
	sp.setRouterLaunchAlert("hub", msg, e.ID, now)
	if sp.routerProblem != routerLaunchProblem {
		sp.mu.Unlock()
		t.Fatalf("routerProblem = %q, want %q", sp.routerProblem, routerLaunchProblem)
	}
	// Router becomes alive via cached probe without routerLaunchOKLocked running.
	sp.lastRouterLive = &routerLiveCache{
		agent:   liveAgent{Pane: "p-router", Status: "idle", Kind: "claude"},
		machine: sp.routerOnLocked(),
		name:    sp.routerAgentLocked(),
		gen:     sp.routerCacheGen,
		epoch:   sp.herdrMachineEpoch(sp.routerOnLocked()),
		at:      now,
	}
	sp.mu.Unlock()

	if got := sp.resourceAlertViews(now); len(got) != 0 {
		t.Fatalf("probe recovery left residual alert: %+v", got)
	}
	sp.mu.Lock()
	if sp.routerProblem != "" || sp.routerFails != 0 || sp.routerFailTold {
		sp.mu.Unlock()
		t.Fatalf("probe recovery left stale launch state: problem=%q fails=%d told=%v", sp.routerProblem, sp.routerFails, sp.routerFailTold)
	}
	sp.mu.Unlock()

	// 2) Fresh snapshot probe with an independent routerProblem clears launch failure while preserving the independent problem.
	sp.mu.Lock()
	sp.lastRouterLive = nil
	sp.routerProblem = routerStalledProblem
	sp.setRouterLaunchAlert("hub", "Duomu 启动失败：transient", e.ID, now)
	id := routerCacheIdentity{
		machine: sp.routerOnLocked(),
		name:    sp.routerAgentLocked(),
		gen:     sp.routerCacheGen,
		epoch:   sp.herdrMachineEpoch(sp.routerOnLocked()),
	}
	sp.mu.Unlock()

	sampleAt := time.Now()
	res := routerListResult{
		identity:  id,
		byName:    map[string]liveAgent{routerName: {Pane: "p-router", Status: "waiting", Kind: "claude"}},
		answered:  map[string]bool{id.machine: true},
		sampledAt: map[string]time.Time{id.machine: sampleAt},
		ok:        true,
	}
	view := sp.s.superStateSnapshotCtx(t.Context(), false, false, &res)
	if view.Router.Problem != routerStalledProblem {
		t.Fatalf("independent routerProblem was wrongly cleared: %q", view.Router.Problem)
	}
	if len(view.ResourceAlerts) != 1 || view.ResourceAlerts[0].Kind != routerProblemAlertKind ||
		view.ResourceAlerts[0].Summary != routerStalledProblem {
		t.Fatalf("snapshot alerts after probe recovery = %+v, want only independent router_problem", view.ResourceAlerts)
	}
}

func TestRuntimeAlertRouterProblemDismissalPersistsAcrossRestart(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	startedAt := time.Date(2026, 12, 29, 8, 15, 30, 123456000, time.UTC)

	turn := &routerTurn{
		Pane:       "pane-r1",
		StartedAt:  startedAt,
		LastAt:     startedAt.Add(10 * time.Second),
		Triggers:   []string{"t501"},
		Failed:     true,
		FailClass:  "region",
		FailReason: "403 region blocked",
		Alerted:    true,
	}
	sp.mu.Lock()
	if !sp.saveRouterProgressLocked(turn, false) {
		sp.mu.Unlock()
		t.Fatal("saveRouterProgressLocked returned false")
	}
	sp.routerProblem = turn.problem()
	sp.mu.Unlock()

	first := sp.resourceAlertViews(startedAt.Add(time.Minute))
	if len(first) != 1 || first[0].Kind != routerProblemAlertKind || first[0].Dismissed {
		t.Fatalf("initial persisted router_problem = %+v", first)
	}
	if first[0].ID != "router:problem:pane-r1:region:t501" || !first[0].Since.Equal(startedAt) {
		t.Fatalf("router_problem identity = (%q, %s), want (router:problem:pane-r1:region:t501, %s)",
			first[0].ID, first[0].Since, startedAt)
	}
	dismissID := first[0].DismissID

	rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": dismissID})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss router_problem = %d: %s", rec.Code, rec.Body.String())
	}

	// Simulate Hub restart: load persisted router_turn from SQLite and query alerts at a much later time.
	db, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reopened := &Super{db: db}
	if err := reopened.loadRouterTurn(); err != nil {
		t.Fatalf("loadRouterTurn: %v", err)
	}
	afterRestart := reopened.resourceAlertViews(startedAt.Add(3 * time.Hour))
	if len(afterRestart) != 1 {
		t.Fatalf("after restart router_problem = %+v, want 1 alert", afterRestart)
	}
	if afterRestart[0].ID != first[0].ID || !afterRestart[0].Since.Equal(startedAt) ||
		afterRestart[0].DismissID != dismissID || !afterRestart[0].Dismissed {
		t.Fatalf("router_problem dismissal did not persist across restart: got %+v, want DismissID=%q Dismissed=true",
			afterRestart[0], dismissID)
	}

	// A new failed turn (new trigger & start time) resurfaces undismissed.
	nextTurn := &routerTurn{
		Pane:       "pane-r1",
		StartedAt:  startedAt.Add(4 * time.Hour),
		LastAt:     startedAt.Add(4*time.Hour + 5*time.Second),
		Triggers:   []string{"t502"},
		Failed:     true,
		FailClass:  "region",
		FailReason: "403 region blocked",
		Alerted:    true,
	}
	reopened.routerTurn = nextTurn
	reopened.routerProblem = nextTurn.problem()
	nextAlerts := reopened.resourceAlertViews(startedAt.Add(5 * time.Hour))
	if len(nextAlerts) != 1 || nextAlerts[0].Dismissed || nextAlerts[0].DismissID == dismissID {
		t.Fatalf("new failed turn should resurface undismissed: %+v", nextAlerts)
	}
}

func TestRuntimeAlertReplyClearsOnlyConfirmedTrigger(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	failMainChat := func(text string) (*Entry, *Trigger) {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		e, tr, err := sp.sayLocked(text, "", "", "")
		if err != nil {
			t.Fatalf("sayLocked(%q): %v", text, err)
		}
		if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{tr}, false) {
			t.Fatalf("beginDeliveryLocked(%s) returned false", tr.ID)
		}
		sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, promptUnknown.why())
		return e, tr
	}

	replyTo := func(reID, text string) {
		t.Helper()
		rec := call(http.MethodPost, "/api/super/reply", map[string]any{
			"thread": mainThread,
			"re":     reID,
			"text":   text,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/super/reply(re=%s) = %d: %s", reID, rec.Code, rec.Body.String())
		}
	}

	snapshot := func() []resourceAlertView {
		t.Helper()
		rec := call(http.MethodGet, "/api/super?entries=0", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/super?entries=0 = %d: %s", rec.Code, rec.Body.String())
		}
		var view superCompactView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode compact view: %v", err)
		}
		return view.ResourceAlerts
	}

	receiptState := func(tr *Trigger) string {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if tr.Receipt == nil {
			return ""
		}
		return tr.Receipt.State
	}

	// 1) Single unconfirmed A clears immediately when replied to via POST /api/super/reply.
	entrySolo, trSolo := failMainChat("solo msg")
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].EntryID != entrySolo.ID {
		t.Fatalf("solo alert = %+v, want entry %s", alerts, entrySolo.ID)
	}
	replyTo(trSolo.ID, "handled solo")
	if got := receiptState(trSolo); got != "delivered" {
		t.Fatalf("solo receipt state = %q, want delivered", got)
	}
	if alerts := snapshot(); len(alerts) != 0 {
		t.Fatalf("solo alert did not clear on reply: %+v", alerts)
	}

	// 2) In-order: A and B fail; replying to A keeps B alerted; duplicate reply to A keeps B alerted; replying to B clears.
	_, trA := failMainChat("msg A")
	entryB, trB := failMainChat("msg B")

	replyTo(trA.ID, "reply A")
	if receiptState(trA) != "delivered" || receiptState(trB) != "unknown" {
		t.Fatalf("after reply A: A=%q B=%q, want delivered/unknown", receiptState(trA), receiptState(trB))
	}
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].EntryID != entryB.ID {
		t.Fatalf("after reply A: alerts = %+v, want B (%s) still active", alerts, entryB.ID)
	}

	// Duplicate reply to A must not clear B's alert.
	replyTo(trA.ID, "reply A again")
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].EntryID != entryB.ID {
		t.Fatalf("after duplicate reply A: alerts = %+v, want B (%s) still active", alerts, entryB.ID)
	}

	// Replying to B clears the remaining alert; duplicate reply to B stays clean.
	replyTo(trB.ID, "reply B")
	if receiptState(trB) != "delivered" {
		t.Fatalf("after reply B: B=%q, want delivered", receiptState(trB))
	}
	if alerts := snapshot(); len(alerts) != 0 {
		t.Fatalf("after reply B: alerts = %+v, want empty", alerts)
	}
	replyTo(trB.ID, "reply B again")
	if alerts := snapshot(); len(alerts) != 0 {
		t.Fatalf("after duplicate reply B: alerts = %+v, want empty", alerts)
	}

	// 3) Out-of-order: A2 and B2 fail; replying to B2 first preserves A2's alert; replying to A2 clears.
	entryA2, trA2 := failMainChat("msg A2")
	_, trB2 := failMainChat("msg B2")

	replyTo(trB2.ID, "reply B2 first")
	if receiptState(trB2) != "delivered" || receiptState(trA2) != "unknown" {
		t.Fatalf("out-of-order after reply B2: A2=%q B2=%q, want unknown/delivered", receiptState(trA2), receiptState(trB2))
	}
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].EntryID != entryA2.ID {
		t.Fatalf("out-of-order after reply B2: alerts = %+v, want A2 (%s) still active", alerts, entryA2.ID)
	}

	replyTo(trA2.ID, "reply A2 second")
	if receiptState(trA2) != "delivered" {
		t.Fatalf("out-of-order after reply A2: A2=%q, want delivered", receiptState(trA2))
	}
	if alerts := snapshot(); len(alerts) != 0 {
		t.Fatalf("out-of-order after reply A2: alerts = %+v, want empty", alerts)
	}
}
