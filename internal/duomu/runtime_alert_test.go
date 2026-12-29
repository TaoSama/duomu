package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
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

	failMainChat := func(text, reason string) (*Entry, *Trigger) {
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
		sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, reason)
		return e, tr
	}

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

	e1, _ := failMainChat("first chat", "终端写入超时")

	alerts := snapshot()
	if len(alerts) != 1 || alerts[0].Kind != deliveryAlertKind || alerts[0].EntryID != e1.ID || alerts[0].Dismissed {
		t.Fatalf("initial delivery alert = %+v", alerts)
	}
	dismissID := alerts[0].DismissID

	// Dismissing via the unified alert dismiss endpoint persists per-trigger dismissal and hides the alert.
	rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": dismissID})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss delivery alert = %d: %s", rec.Code, rec.Body.String())
	}
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("expected dismissed delivery alert to disappear, got %+v", alerts)
	}

	// Reopening from SQLite preserves the dismissal across Hub restarts.
	db, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reloadedState, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	reopened := &Super{db: db, st: reloadedState}
	if got := reopened.resourceAlertViews(time.Now()); len(got) != 0 {
		t.Fatalf("reopened dismissed delivery alert resurfaced: %+v", got)
	}

	// A newer unconfirmed delivery incident resurfaces with a fresh DismissID showing only the new trigger.
	e2, tr2 := failMainChat("second chat", "pane busy")
	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].Dismissed || alerts[0].DismissID == dismissID ||
		alerts[0].EntryID != e2.ID || !strings.Contains(alerts[0].Summary, "#"+tr2.ID) || strings.HasPrefix(alerts[0].Summary, "2 条消息") {
		t.Fatalf("new incident should resurface undismissed with count=1: %+v", alerts)
	}

	// Subsequent late confirmation clears the delivery alert automatically.
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(tr2, "pane-router", sp.now())
	sp.mu.Unlock()
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("confirmed delivery alert still present: %+v", alerts)
	}

	// Worker delivery failure auto-clears once that worker ends.
	sp.mu.Lock()
	sp.st.Workers["wk-1"] = &Worker{Name: "wk-1", Status: "idle", Machine: "hub", PaneID: "pane-wk", CreatedAt: time.Now().Add(-time.Minute)}
	trWk, thWk := sp.prepareTriggerLocked("router", mainThread, routerName, "worker msg", "", "wk-1", "")
	eWk := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Ref: "wk-1", Tone: "send", At: trWk.At, Text: "发给 wk-1：worker msg"}
	trackReceipt(eWk, trWk, "wk-1", "hub")
	if err := sp.commitTriggerLocked(trWk, thWk, eWk, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commitTriggerLocked(trWk): %v", err)
	}
	if !sp.beginDeliveryLocked("wk-1", "pane-wk", []*Trigger{trWk}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trWk) returned false")
	}
	sp.finishDeliveryLocked("wk-1", []*Trigger{trWk}, false, "timeout")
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

	// Replying to an unrelated trigger ID must not clear this alert.
	rec := call(http.MethodPost, "/api/super/reply", map[string]any{
		"thread": mainThread,
		"re":     "t999999",
		"text":   "unrelated",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/super/reply(unrelated) = %d: %s", rec.Code, rec.Body.String())
	}
	if alerts = snapshot(); len(alerts) != 1 {
		t.Fatalf("alert disappeared after unrelated reply: %+v", alerts)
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

	sp.mu.Lock()
	sp.st.Workers["wk-retry"] = &Worker{Name: "wk-retry", Status: "idle", Machine: "hub", PaneID: "pane-wk", CreatedAt: time.Now().Add(-time.Minute)}
	trFail, th := sp.prepareTriggerLocked("router", mainThread, routerName, "first msg", "", "wk-retry", "")
	eFail := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Ref: "wk-retry", Tone: "send", At: trFail.At, Text: "发给 wk-retry：first msg"}
	trackReceipt(eFail, trFail, "wk-retry", "hub")
	if err := sp.commitTriggerLocked(trFail, th, eFail, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commitTriggerLocked(trFail): %v", err)
	}
	if !sp.beginDeliveryLocked("wk-retry", "pane-wk", []*Trigger{trFail}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trFail) returned false")
	}
	sp.finishDeliveryLocked("wk-retry", []*Trigger{trFail}, false, promptTyped.why())

	trNext, th2 := sp.prepareTriggerLocked("router", mainThread, routerName, "second msg", "", "wk-retry", "")
	eNext := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Ref: "wk-retry", Tone: "send", At: trNext.At, Text: "发给 wk-retry：second msg"}
	trackReceipt(eNext, trNext, "wk-retry", "hub")
	if err := sp.commitTriggerLocked(trNext, th2, eNext, nil); err != nil {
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

	if alerts := sp.resourceAlertViews(time.Now()); len(alerts) != 1 || alerts[0].ID != "delivery:wk-retry" {
		t.Fatalf("unreached retry rollback wrongly cleared delivery alert: %+v", alerts)
	}

	// Clearing summary book and plain retry rollback must not clear trFail's alert either.
	sp.mu.Lock()
	sp.clearRouterSendFailSummaryLocked("wk-retry")
	if !sp.beginDeliveryLocked("wk-retry", "pane-wk", []*Trigger{trNext}, false) {
		sp.mu.Unlock()
		t.Fatal("second beginDeliveryLocked(trNext) returned false")
	}
	sp.finishDeliveryLocked("wk-retry", []*Trigger{trNext}, true, "")
	sp.mu.Unlock()

	if alerts := sp.resourceAlertViews(time.Now()); len(alerts) != 1 || alerts[0].ID != "delivery:wk-retry" {
		t.Fatalf("retry rollback or summary clear wrongly cleared delivery alert: %+v", alerts)
	}

	// Confirming trFail itself clears the alert.
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(trFail, "pane-wk", sp.now())
	sp.mu.Unlock()

	if alerts := sp.resourceAlertViews(time.Now()); len(alerts) != 0 {
		t.Fatalf("confirmed delivery did not clear delivery alert: %+v", alerts)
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

	// 2) In-order: A and B fail -> count=2; reply A -> count=1 (B); dup reply A -> still B; reply B -> cleared.
	_, trA := failMainChat("msg A")
	entryB, trB := failMainChat("msg B")
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("2 条消息未送进 Duomu 的终端（#%s、#%s）", trA.ID, trB.ID) {
		t.Fatalf("A+B alert = %+v, want count=2 covering A and B", alerts)
	}

	replyTo(trA.ID, "reply A")
	if receiptState(trA) != "delivered" || receiptState(trB) != "unknown" {
		t.Fatalf("after reply A: A=%q B=%q, want delivered/unknown", receiptState(trA), receiptState(trB))
	}
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].EntryID != entryB.ID ||
		alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", trB.ID) {
		t.Fatalf("after reply A: alerts = %+v, want only B (%s)", alerts, trB.ID)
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
	if alerts := snapshot(); len(alerts) != 1 || alerts[0].EntryID != entryA2.ID ||
		alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", trA2.ID) {
		t.Fatalf("out-of-order after reply B2: alerts = %+v, want only A2 (%s)", alerts, trA2.ID)
	}

	replyTo(trA2.ID, "reply A2 second")
	if receiptState(trA2) != "delivered" {
		t.Fatalf("out-of-order after reply A2: A2=%q, want delivered", receiptState(trA2))
	}
	if alerts := snapshot(); len(alerts) != 0 {
		t.Fatalf("out-of-order after reply A2: alerts = %+v, want empty", alerts)
	}
}

func TestRuntimeAlertDerivedMultiTriggerDismissAndMixedABC(t *testing.T) {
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

	dismiss := func(id string) {
		t.Helper()
		rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": id})
		if rec.Code != http.StatusOK {
			t.Fatalf("dismiss(%s) = %d: %s", id, rec.Code, rec.Body.String())
		}
	}

	// R3 P1 #1: A and B both fail -> single alert shows both (count=2); dismissing covers A & B; new C resurfaces with count=1.
	_, trA := failMainChat("chat A")
	_, trB := failMainChat("chat B")
	alerts := snapshot()
	if len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("2 条消息未送进 Duomu 的终端（#%s、#%s）", trA.ID, trB.ID) {
		t.Fatalf("A+B alert = %+v, want count=2 covering A and B", alerts)
	}
	dismiss(alerts[0].DismissID)
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("after dismissing A+B: got %+v, want empty", alerts)
	}

	// Mixed A/B/C: A & B remain dismissed; C & D fail -> alert reports only C & D (count=2).
	_, trC := failMainChat("chat C")
	entryD, trD := failMainChat("chat D")
	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("2 条消息未送进 Duomu 的终端（#%s、#%s）", trC.ID, trD.ID) {
		t.Fatalf("C+D alert after A+B dismissed = %+v, want count=2 covering only C and D", alerts)
	}

	// Confirming C updates the alert to only D (count=1).
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(trC, "pane-router", sp.now())
	sp.mu.Unlock()
	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].EntryID != entryD.ID ||
		alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", trD.ID) {
		t.Fatalf("after confirming C: alerts = %+v, want only D (%s)", alerts, trD.ID)
	}

	// Confirming D clears the alert (A & B stay dismissed).
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(trD, "pane-router", sp.now())
	sp.mu.Unlock()
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("after confirming D: alerts = %+v, want empty", alerts)
	}
}

func TestRuntimeAlertWorkerCoalescedPartialLateConfirmUpdatesCount(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	sp.mu.Lock()
	sp.st.Workers["wk-coal"] = &Worker{Name: "wk-coal", Status: "idle", Machine: "hub", PaneID: "pane-coal", CreatedAt: time.Now().Add(-time.Minute)}
	failWorkerSend := func(text string) *Trigger {
		tr, th := sp.prepareTriggerLocked("router", mainThread, routerName, text, "", "wk-coal", "")
		e := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Ref: "wk-coal", Tone: "send", At: tr.At, Text: "发给 wk-coal：" + text}
		trackReceipt(e, tr, "wk-coal", "hub")
		if err := sp.commitTriggerLocked(tr, th, e, nil); err != nil {
			sp.mu.Unlock()
			t.Fatalf("commitTriggerLocked(%q): %v", text, err)
		}
		if !sp.beginDeliveryLocked("wk-coal", "pane-coal", []*Trigger{tr}, false) {
			sp.mu.Unlock()
			t.Fatalf("beginDeliveryLocked(%s) returned false", tr.ID)
		}
		sp.finishDeliveryLocked("wk-coal", []*Trigger{tr}, false, promptTyped.why())
		return tr
	}
	tr1 := failWorkerSend("first task")
	tr2 := failWorkerSend("second task")
	summaryID := tr2.Receipt.SummaryEntryID
	sp.mu.Unlock()

	if summaryID == "" {
		t.Fatal("expected coalesced worker send failure to record SummaryEntryID")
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

	// Both #tr1 and #tr2 are unconfirmed -> summary leads with count=2 and links to visible summary row.
	alerts := snapshot()
	if len(alerts) != 1 || alerts[0].ID != "delivery:wk-coal" || alerts[0].EntryID != summaryID ||
		alerts[0].Summary != fmt.Sprintf("2 条消息未送进 wk-coal 的终端（#%s、#%s）", tr1.ID, tr2.ID) {
		t.Fatalf("coalesced worker alert = %+v, want count=2 and EntryID=%s", alerts, summaryID)
	}

	// R3 P1 #2: Late-confirming tr1 immediately updates the derived alert to 1 item (#tr2).
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(tr1, "pane-coal", sp.now())
	sp.mu.Unlock()

	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("没能把消息送进 wk-coal 的终端（#%s）", tr2.ID) {
		t.Fatalf("after partial late confirm: alerts = %+v, want single item #%s", alerts, tr2.ID)
	}

	// Late-confirming tr2 clears the alert completely.
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(tr2, "pane-coal", sp.now())
	sp.mu.Unlock()
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("after second late confirm: alerts = %+v, want empty", alerts)
	}
}

func TestRuntimeAlertDeliveryRestartDeleteRetryExpiryAndUpgradeHistory(t *testing.T) {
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

	// 1) R3 P1 #3: A dismissed, B unconfirmed -> simulate Hub restart via loadState(db) -> B still alerts, A stays dismissed.
	_, trA := failMainChat("dismissed before restart")
	alerts := sp.resourceAlertViews(time.Now())
	if len(alerts) != 1 {
		t.Fatalf("alert A = %+v", alerts)
	}
	rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": alerts[0].DismissID})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss A = %d: %s", rec.Code, rec.Body.String())
	}
	entryB, trB := failMainChat("persists across restart")

	db, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reloadedState, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	reopened := &Super{db: db, st: reloadedState}
	afterRestart := reopened.resourceAlertViews(time.Now())
	if len(afterRestart) != 1 || afterRestart[0].EntryID != entryB.ID ||
		afterRestart[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", trB.ID) {
		t.Fatalf("after restart alerts = %+v, want only B (%s) with A (%s) still dismissed", afterRestart, trB.ID, trA.ID)
	}

	// 2) Expiry: > deliveryAlertMaxAge (24h) expires automatically.
	if expired := reopened.resourceAlertViews(time.Now().Add(deliveryAlertMaxAge + time.Minute)); len(expired) != 0 {
		t.Fatalf("expired delivery alert still surfaced after 24h: %+v", expired)
	}

	// 3) Delete: removing B's receipt entry clears B's alert immediately.
	sp.mu.Lock()
	if err := sp.removeReceiptsLocked([]*Trigger{trB}); err != nil {
		sp.mu.Unlock()
		t.Fatalf("removeReceiptsLocked(trB): %v", err)
	}
	sp.mu.Unlock()
	if got := sp.resourceAlertViews(time.Now()); len(got) != 0 {
		t.Fatalf("deleted receipt still surfaced alert: %+v", got)
	}

	// 4) Manual retry: retrying an unknown message supersedes old trigger and clears its alert immediately.
	entryRetry, trRetry := failMainChat("retry me")
	if got := sp.resourceAlertViews(time.Now()); len(got) != 1 {
		t.Fatalf("before retry alerts = %+v", got)
	}
	sp.mu.Lock()
	if err := sp.retryReceiptLocked(entryRetry, trRetry, trRetry.Receipt); err != nil {
		sp.mu.Unlock()
		t.Fatalf("retryReceiptLocked: %v", err)
	}
	sp.mu.Unlock()
	if got := sp.resourceAlertViews(time.Now()); len(got) != 0 {
		t.Fatalf("superseded retried receipt still surfaced alert: %+v", got)
	}

	// 5) Upgrade with historical unknown triggers (>24h old, with or without Finished, or ended worker) never resurfaces them.
	now := time.Now()
	oldAt := now.Add(-deliveryAlertMaxAge - 2*time.Hour)
	sp.mu.Lock()
	eOld := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: oldAt, Text: "ancient chat"}
	trOld := &Trigger{ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, At: oldAt, Status: "failed"}
	trackReceipt(eOld, trOld, routerName, "hub")
	trOld.Receipt.State = "unknown"
	trOld.Receipt.Reason = promptUnknown.why()
	trOld.Receipt.Finished = &oldAt
	sp.st.Entries = append(sp.st.Entries, eOld)
	sp.st.Triggers = append(sp.st.Triggers, trOld)

	// Legacy unknown trigger without Finished timestamp (falls back to t.At > 24h).
	eLegacy := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: oldAt, Text: "legacy chat"}
	trLegacy := &Trigger{ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, At: oldAt, Status: "failed"}
	trackReceipt(eLegacy, trLegacy, routerName, "hub")
	trLegacy.Receipt.State = "unknown"
	sp.st.Entries = append(sp.st.Entries, eLegacy)
	sp.st.Triggers = append(sp.st.Triggers, trLegacy)
	sp.mu.Unlock()

	if got := sp.resourceAlertViews(now); len(got) != 0 {
		t.Fatalf("historical >24h unknown triggers resurfaced after upgrade: %+v", got)
	}

	// 6) R3 P2 #4: >3 unconfirmed triggers show exact total count and cap displayed IDs at 3; no unbounded separate queue.
	var ids []string
	for i := range 5 {
		_, tr := failMainChat(fmt.Sprintf("burst %d", i))
		ids = append(ids, tr.ID)
	}
	burst := sp.resourceAlertViews(time.Now())
	wantSummary := fmt.Sprintf("5 条消息未送进 Duomu 的终端（#%s、#%s、#%s）", ids[2], ids[3], ids[4])
	if len(burst) != 1 || burst[0].Summary != wantSummary {
		t.Fatalf("burst alert = %+v, want summary %q", burst, wantSummary)
	}
}

func TestRuntimeAlertTimerDeliveryFailLifecycle(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	tm := &Timer{
		ID:      "m100",
		Spec:    "every 1h",
		Thread:  mainThread,
		Text:    "check nightly status",
		Enabled: true,
		NextRun: now,
	}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tm}
	sp.mu.Unlock()

	fireAndFailTimer := func(reason string) (*Trigger, *Entry) {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		beforeEntries := len(sp.st.Entries)
		sp.fireTimerLocked(tm, now)
		tr := sp.st.Triggers[len(sp.st.Triggers)-1]
		if tr.Receipt != nil {
			t.Fatalf("ordinary timer trigger unexpectedly had Receipt: %+v", tr.Receipt)
		}
		if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{tr}, false) {
			t.Fatalf("beginDeliveryLocked(%s) returned false", tr.ID)
		}
		sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, reason)
		var notice *Entry
		for i := beforeEntries; i < len(sp.st.Entries); i++ {
			if sp.st.Entries[i].Role == "event" && sp.st.Entries[i].Tone == "error" {
				notice = sp.st.Entries[i]
			}
		}
		if notice == nil {
			t.Fatalf("expected chat error notice for failed timer %s", tr.ID)
		}
		return tr, notice
	}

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

	reloadAlerts := func(at time.Time) []resourceAlertView {
		t.Helper()
		db, err := openDB(filepath.Join(sp.dir, "herd.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		st, err := loadState(db)
		if err != nil {
			t.Fatalf("loadState: %v", err)
		}
		reopened := &Super{db: db, st: st, nowFn: func() time.Time { return at }}
		return reopened.resourceAlertViews(at)
	}

	// 1) Legacy pre-upgrade failed trigger (no Receipt, no DeliveryFailure) loads cleanly and never surfaces an alert.
	legacyJSON := fmt.Sprintf(`{"id":"t1","source":"timer","thread":%q,"from":"m0","text":"legacy","at":%q,"action":"respond","status":"failed"}`,
		mainThread, now.Add(-10*time.Minute).Format(time.RFC3339))
	if _, err := sp.db.Exec(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES('t1',1,?,'failed','timer',?,?)`,
		now.Add(-10*time.Minute).Unix(), mainThread, legacyJSON); err != nil {
		t.Fatalf("insert legacy trigger: %v", err)
	}
	if got := reloadAlerts(now); len(got) != 0 {
		t.Fatalf("legacy failed trigger without delivery_failure surfaced alert: %+v", got)
	}

	// 2) Real ordinary timer chain: fireTimerLocked -> beginDeliveryLocked -> finishDeliveryLocked(unconfirmed).
	tr1, notice1 := fireAndFailTimer(promptUnknown.why())
	df1, ok := tr1.DeliveryFailures[routerName]
	if tr1.Status != "failed" || tr1.Receipt != nil || !ok {
		t.Fatalf("failed timer trigger state = status:%q receipt:%+v failures:%+v", tr1.Status, tr1.Receipt, tr1.DeliveryFailures)
	}
	if df1.Target != routerName || df1.TriggerID != tr1.ID ||
		df1.Reason != promptUnknown.why() || df1.EntryID != notice1.ID ||
		df1.FailedAt.IsZero() {
		t.Fatalf("unexpected persisted deliveryFailure: %+v", df1)
	}

	alerts := snapshot()
	if len(alerts) != 1 || alerts[0].Kind != deliveryAlertKind || alerts[0].ID != "delivery:"+routerName ||
		alerts[0].EntryID != notice1.ID || alerts[0].Reason != promptUnknown.why() ||
		alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", tr1.ID) {
		t.Fatalf("timer failure alert = %+v", alerts)
	}

	// 3) Restart reload preserves the timer delivery alert and still ignores the legacy row.
	afterRestart := reloadAlerts(now.Add(5 * time.Minute))
	if len(afterRestart) != 1 || afterRestart[0].EntryID != notice1.ID ||
		afterRestart[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", tr1.ID) {
		t.Fatalf("after restart timer alert = %+v", afterRestart)
	}

	// 4) 24h expiry automatically clears stale timer failure alerts.
	if expired := reloadAlerts(now.Add(deliveryAlertMaxAge + time.Minute)); len(expired) != 0 {
		t.Fatalf("expired timer alert still surfaced: %+v", expired)
	}

	// 5) Dismiss hides the alert and persists across restart.
	rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": alerts[0].DismissID})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss timer alert = %d: %s", rec.Code, rec.Body.String())
	}
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("dismissed timer alert still visible: %+v", alerts)
	}
	if got := reloadAlerts(now.Add(10 * time.Minute)); len(got) != 0 {
		t.Fatalf("dismissed timer alert resurfaced after restart: %+v", got)
	}

	// 6) New timer failure resurfaces with count=1; a second new failure leads with "2 条消息未送进…".
	now = now.Add(time.Hour)
	tr2, _ := fireAndFailTimer(promptTyped.why())
	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", tr2.ID) {
		t.Fatalf("second timer failure alert = %+v, want only #%s", alerts, tr2.ID)
	}

	now = now.Add(time.Minute)
	tr3, notice3 := fireAndFailTimer(promptMissing.why())
	alerts = snapshot()
	wantMulti := fmt.Sprintf("2 条消息未送进 Duomu 的终端（#%s、#%s）", tr2.ID, tr3.ID)
	if len(alerts) != 1 || alerts[0].Summary != wantMulti || alerts[0].EntryID != notice3.ID {
		t.Fatalf("multi timer failure alert = %+v, want %q", alerts, wantMulti)
	}

	// 7) Subsequent confirmation via reply referencing tr2 updates alert to only tr3; replying to tr3 clears it permanently.
	rec = call(http.MethodPost, "/api/super/reply", map[string]any{
		"thread": mainThread,
		"re":     tr2.ID,
		"text":   "received timer 2",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/super/reply(tr2) = %d: %s", rec.Code, rec.Body.String())
	}
	alerts = snapshot()
	if len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", tr3.ID) {
		t.Fatalf("after confirming tr2: alerts = %+v, want only #%s", alerts, tr3.ID)
	}

	rec = call(http.MethodPost, "/api/super/reply", map[string]any{
		"thread": mainThread,
		"re":     tr3.ID,
		"text":   "received timer 3",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/super/reply(tr3) = %d: %s", rec.Code, rec.Body.String())
	}
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("after confirming tr3: alerts = %+v, want empty", alerts)
	}
	if got := reloadAlerts(now.Add(2 * time.Minute)); len(got) != 0 {
		t.Fatalf("confirmed timer alerts resurfaced after restart: %+v", got)
	}

	// 8) Worker-targeted ordinary timer failure surfaces and auto-clears on worker report referencing --re.
	w := &Worker{Name: "timer-wk", Kind: "claude", Thread: mainThread, Status: "working", Machine: "hub", PaneID: "pane-twk", CreatedAt: now.Add(-time.Minute)}
	tmWk := &Timer{ID: "m101", Spec: "every 30m", Thread: mainThread, Target: w.Name, Text: "check worker job", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.st.Timers = append(sp.st.Timers, tmWk)
	sp.fireTimerLocked(tmWk, now)
	trW := sp.st.Triggers[len(sp.st.Triggers)-1]
	if !sp.beginDeliveryLocked(w.Name, w.PaneID, []*Trigger{trW}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trW) returned false")
	}
	sp.finishDeliveryLocked(w.Name, []*Trigger{trW}, false, promptUnknown.why())
	sp.mu.Unlock()

	if alerts = snapshot(); len(alerts) != 1 || alerts[0].ID != "delivery:"+w.Name {
		t.Fatalf("worker timer alert = %+v", alerts)
	}
	if _, _, err := sp.submitReport(t.Context(), reportRequest{Worker: w.Name, Re: trW.ID, Text: "timer job done"}); err != nil {
		t.Fatalf("worker report(re=%s): %v", trW.ID, err)
	}
	if alerts = snapshot(); len(alerts) != 0 {
		t.Fatalf("worker report did not clear timer delivery alert: %+v", alerts)
	}
}

func TestRuntimeAlertUntrackedFailureNotAutoClearedByScreenReconcile(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[paneID]
	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	tm := &Timer{ID: "m200", Spec: "every 1h", Thread: mainThread, Text: "reconcile timer", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tm}
	sp.fireTimerLocked(tm, now)
	tr := sp.st.Triggers[len(sp.st.Triggers)-1]
	if !sp.beginDeliveryLocked(routerName, paneID, []*Trigger{tr}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked returned false")
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, promptUnknown.why())
	sp.mu.Unlock()

	if alerts := sp.resourceAlertViews(now); len(alerts) != 1 || alerts[0].Kind != deliveryAlertKind {
		t.Fatalf("expected active timer delivery alert before reconcile, got %+v", alerts)
	}

	// Residual text on screen mentioning #tr.ID must NEVER auto-clear an untracked failure (no receipt/baseline).
	p.sim = true
	p.said = []string{"[collie] 1 new event\n\n" + receiptProbe(tr.ID) + "chat:main · timer"}
	live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "claude", Status: "idle"}}
	sp.reconcileUnknownReceipts(t.Context(), now.Add(receiptReconcileEvery), live)

	alerts := sp.resourceAlertViews(now.Add(receiptReconcileEvery))
	if len(alerts) != 1 || alerts[0].Kind != deliveryAlertKind || alerts[0].ID != "delivery:"+routerName {
		t.Fatalf("screen text falsely auto-cleared untracked failure alert: got %+v", alerts)
	}
	sp.mu.Lock()
	if tr.Status != "failed" {
		sp.mu.Unlock()
		t.Fatalf("screen text falsely marked untracked trigger delivered: status=%q", tr.Status)
	}
	sp.mu.Unlock()

	// Untracked failure expires automatically after 24h.
	if expired := sp.resourceAlertViews(now.Add(deliveryAlertMaxAge + time.Minute)); len(expired) != 0 {
		t.Fatalf("untracked failure did not expire after 24h: %+v", expired)
	}

	// Tracked receipt (explicit receipt) still auto-clears via late reconcile so alerts do not accumulate.
	sp.mu.Lock()
	_, trTracked, err := sp.sayLocked("tracked msg", "", "", "")
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("sayLocked: %v", err)
	}
	if !sp.beginDeliveryLocked(routerName, paneID, []*Trigger{trTracked}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trTracked) returned false")
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{trTracked}, false, promptUnknown.why())
	sp.mu.Unlock()

	p.said = append(p.said, "[collie] 1 new event\n\n"+receiptProbe(trTracked.ID)+"chat:main · chat")
	sp.reconcileUnknownReceipts(t.Context(), now.Add(2*receiptReconcileEvery), live)

	sp.mu.Lock()
	if trTracked.Status != "delivered" || trTracked.Receipt == nil || trTracked.Receipt.State != "delivered" {
		sp.mu.Unlock()
		t.Fatalf("tracked receipt did not auto-confirm via reconcile: status=%q receipt=%+v", trTracked.Status, trTracked.Receipt)
	}
	sp.mu.Unlock()
	// Only the untracked timer trigger remains in the router delivery alert; tracked trigger is cleared.
	alerts = sp.resourceAlertViews(now.Add(2 * receiptReconcileEvery))
	if len(alerts) != 1 || alerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", tr.ID) {
		t.Fatalf("after tracked reconcile alerts = %+v, want only untracked #%s", alerts, tr.ID)
	}
}

func TestRuntimeAlertMultiTargetUntrackedFailuresIndependent(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	wA := &Worker{Name: "wk-a", Kind: "claude", Thread: mainThread, Status: "working", Machine: "hub", PaneID: "pane-a", CreatedAt: now.Add(-time.Minute)}
	wB := &Worker{Name: "wk-b", Kind: "claude", Thread: mainThread, Status: "working", Machine: "hub", PaneID: "pane-b", CreatedAt: now.Add(-time.Minute)}
	sp.mu.Lock()
	sp.st.Workers[wA.Name] = wA
	sp.st.Workers[wB.Name] = wB
	tx, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeWorker(tx, wA); err != nil {
		tx.Rollback()
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeWorker(tx, wB); err != nil {
		tx.Rollback()
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	newMultiTargetTimerTrigger := func(text string) *Trigger {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		tr, th := sp.prepareTriggerLocked("timer", mainThread, "m300", text, "", "", "m300")
		tr.Targets = []string{wA.Name, wB.Name}
		sp.publishTriggerLocked(tr, th)
		return tr
	}

	alertMap := func(at time.Time) map[string]resourceAlertView {
		t.Helper()
		out := map[string]resourceAlertView{}
		for _, a := range sp.resourceAlertViews(at) {
			out[a.ID] = a
		}
		return out
	}

	reloadAlertMap := func(at time.Time) map[string]resourceAlertView {
		t.Helper()
		db, err := openDB(filepath.Join(sp.dir, "herd.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		st, err := loadState(db)
		if err != nil {
			t.Fatalf("loadState: %v", err)
		}
		reopened := &Super{db: db, st: st, nowFn: func() time.Time { return at }}
		out := map[string]resourceAlertView{}
		for _, a := range reopened.resourceAlertViews(at) {
			out[a.ID] = a
		}
		return out
	}

	// 1) Fail then succeed: wk-a fails first, then wk-b succeeds -> wk-a alert MUST stay active (and survive restart).
	tr1 := newMultiTargetTimerTrigger("multi fail-then-ok")
	sp.mu.Lock()
	if !sp.beginDeliveryLocked(wA.Name, wA.PaneID, []*Trigger{tr1}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-a, tr1) failed")
	}
	sp.finishDeliveryLocked(wA.Name, []*Trigger{tr1}, false, promptUnknown.why())
	sp.mu.Unlock()

	// While wk-b is still queued, wk-a's failure must already surface.
	if got := alertMap(now); len(got) != 1 || got["delivery:wk-a"].ID == "" {
		t.Fatalf("fail-then-ok while wk-b queued: got %+v, want delivery:wk-a", got)
	}

	sp.mu.Lock()
	if !sp.beginDeliveryLocked(wB.Name, wB.PaneID, []*Trigger{tr1}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-b, tr1) failed")
	}
	sp.finishDeliveryLocked(wB.Name, []*Trigger{tr1}, false, "")
	sp.mu.Unlock()

	if got := alertMap(now); len(got) != 1 || got["delivery:wk-a"].ID == "" {
		t.Fatalf("fail-then-ok after wk-b succeeded: wk-a alert lost! got %+v", got)
	}
	if got := reloadAlertMap(now.Add(time.Minute)); len(got) != 1 || got["delivery:wk-a"].ID == "" {
		t.Fatalf("fail-then-ok after restart: wk-a alert lost! got %+v", got)
	}

	// 2) Succeed then fail: wk-a succeeds first, then wk-b fails -> wk-b alert active alongside wk-a's earlier alert.
	tr2 := newMultiTargetTimerTrigger("multi ok-then-fail")
	sp.mu.Lock()
	if !sp.beginDeliveryLocked(wA.Name, wA.PaneID, []*Trigger{tr2}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-a, tr2) failed")
	}
	sp.finishDeliveryLocked(wA.Name, []*Trigger{tr2}, false, "")
	if !sp.beginDeliveryLocked(wB.Name, wB.PaneID, []*Trigger{tr2}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-b, tr2) failed")
	}
	sp.finishDeliveryLocked(wB.Name, []*Trigger{tr2}, false, promptTyped.why())
	sp.mu.Unlock()

	got := alertMap(now)
	if len(got) != 2 || got["delivery:wk-a"].ID == "" || got["delivery:wk-b"].ID == "" {
		t.Fatalf("after ok-then-fail: got %+v, want both delivery:wk-a and delivery:wk-b", got)
	}

	// 3) Both fail on same trigger tr3 -> neither overwrites the other; retrying wk-a to success clears ONLY wk-a on tr3.
	tr3 := newMultiTargetTimerTrigger("multi both-fail-then-retry-a")
	sp.mu.Lock()
	if !sp.beginDeliveryLocked(wA.Name, wA.PaneID, []*Trigger{tr3}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-a, tr3) failed")
	}
	sp.finishDeliveryLocked(wA.Name, []*Trigger{tr3}, false, promptUnknown.why())
	if !sp.beginDeliveryLocked(wB.Name, wB.PaneID, []*Trigger{tr3}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-b, tr3) failed")
	}
	sp.finishDeliveryLocked(wB.Name, []*Trigger{tr3}, false, promptMissing.why())
	sp.mu.Unlock()

	got = alertMap(now)
	if !strings.Contains(got["delivery:wk-a"].Summary, "2 条消息") || !strings.Contains(got["delivery:wk-b"].Summary, "2 条消息") {
		t.Fatalf("after both fail on tr3: got wk-a=%q wk-b=%q, want 2 each", got["delivery:wk-a"].Summary, got["delivery:wk-b"].Summary)
	}

	// Retry rollback on wk-a must NOT clear wk-a's failure on tr3; only a real success for wk-a clears wk-a on tr3.
	sp.mu.Lock()
	tr3.Status = "queued"
	tr3.Targets = []string{wA.Name}
	if !sp.beginDeliveryLocked(wA.Name, wA.PaneID, []*Trigger{tr3}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-a retry rollback, tr3) failed")
	}
	sp.finishDeliveryLocked(wA.Name, []*Trigger{tr3}, true, "")
	sp.mu.Unlock()

	if got = alertMap(now); !strings.Contains(got["delivery:wk-a"].Summary, "2 条消息") {
		t.Fatalf("retry rollback wrongly cleared wk-a on tr3: %+v", got["delivery:wk-a"])
	}

	// Now retry wk-a to actual success on tr3 -> wk-a drops to 1 (tr1 only), wk-b keeps 2 (tr2+tr3).
	sp.mu.Lock()
	if !sp.beginDeliveryLocked(wA.Name, wA.PaneID, []*Trigger{tr3}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(wk-a retry ok, tr3) failed")
	}
	sp.finishDeliveryLocked(wA.Name, []*Trigger{tr3}, false, "")
	sp.mu.Unlock()

	got = alertMap(now)
	if got["delivery:wk-a"].Summary != fmt.Sprintf("没能把消息送进 wk-a 的终端（#%s）", tr1.ID) {
		t.Fatalf("after wk-a retry succeeded on tr3: wk-a=%+v, want only #%s", got["delivery:wk-a"], tr1.ID)
	}
	if got["delivery:wk-b"].Summary != fmt.Sprintf("2 条消息未送进 wk-b 的终端（#%s、#%s）", tr2.ID, tr3.ID) {
		t.Fatalf("after wk-a retry succeeded on tr3: wk-b=%+v, want #%s and #%s", got["delivery:wk-b"], tr2.ID, tr3.ID)
	}

	// Restart preserves exact per-target state (wk-a=tr1, wk-b=tr2+tr3).
	reloaded := reloadAlertMap(now.Add(2 * time.Minute))
	if len(reloaded) != 2 || reloaded["delivery:wk-a"].Summary != got["delivery:wk-a"].Summary ||
		reloaded["delivery:wk-b"].Summary != got["delivery:wk-b"].Summary {
		t.Fatalf("after restart multi-target alerts mismatch: got %+v, want %+v", reloaded, got)
	}

	// 4) Manual dismiss of wk-a hides ONLY wk-a (including after restart); wk-b remains active until 24h expiry.
	rec := call(http.MethodPost, "/api/super/resource-alert/dismiss", map[string]string{"id": got["delivery:wk-a"].DismissID})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss wk-a = %d: %s", rec.Code, rec.Body.String())
	}
	if afterDismiss := reloadAlertMap(now.Add(3 * time.Minute)); len(afterDismiss) != 1 || afterDismiss["delivery:wk-b"].ID == "" {
		t.Fatalf("after dismissing wk-a: got %+v, want only delivery:wk-b", afterDismiss)
	}
	if expired := reloadAlertMap(now.Add(deliveryAlertMaxAge + time.Minute)); len(expired) != 0 {
		t.Fatalf("after 24h expiry: got %+v, want empty", expired)
	}
}

func TestRuntimeAlertBatchedEntryLookupFiltersExpiredAndDismissedFirst(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)

	failMainChatAt := func(text string, at time.Time) (*Entry, *Trigger) {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		e, tr, err := sp.sayLocked(text, "", "", "")
		if err != nil {
			t.Fatalf("sayLocked: %v", err)
		}
		if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{tr}, false) {
			t.Fatalf("beginDeliveryLocked(%s) returned false", tr.ID)
		}
		sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, promptUnknown.why())
		tr.At = at
		tr.Receipt.Finished = &at
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTrigger(tx, tr); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return e, tr
	}

	// 1) Expired trigger (>24h), 2) Dismissed trigger, 3) Active trigger, 4) Removed-entry trigger.
	_, _ = failMainChatAt("expired old", now.Add(-deliveryAlertMaxAge-time.Hour))
	_, trDismissed := failMainChatAt("dismissed one", now.Add(-2*time.Hour))
	dismissedKey := deliveryTriggerDismissKey(routerName, trDismissed.ID)
	if _, err := sp.db.Exec(`INSERT INTO resource_alert_dismissals(id) VALUES (?)`, dismissedKey); err != nil {
		t.Fatal(err)
	}
	sp.rememberResourceAlertDismissed(dismissedKey)

	eActive, trActive := failMainChatAt("active scrolled out of mem", now.Add(-30*time.Minute))
	eRemoved, _ := failMainChatAt("removed scrolled out of mem", now.Add(-20*time.Minute))

	// Mark eRemoved as removed in SQLite, then evict ALL entries from in-memory sp.st.Entries so DB lookup is needed.
	eRemoved.Removed = true
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeEntry(tx, eRemoved); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.st.Entries = nil
	dismissed := map[string]bool{dismissedKey: true}
	_, missingIDs := sp.collectDeliveryAlertCandidatesLocked(now, dismissed)
	sp.mu.Unlock()

	// Only active and removed (both unexpired & undismissed) should require batched DB lookup; expired & dismissed are filtered out first!
	if len(missingIDs) != 2 {
		t.Fatalf("missingIDs = %v, want exactly 2 (only unexpired & undismissed candidates)", missingIDs)
	}

	// Full snapshot via HTTP verifies batched DB lookup keeps eActive and drops eRemoved.
	rec := call(http.MethodGet, "/api/super?entries=0", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super?entries=0 = %d: %s", rec.Code, rec.Body.String())
	}
	var view superCompactView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.ResourceAlerts) != 1 || view.ResourceAlerts[0].EntryID != eActive.ID ||
		view.ResourceAlerts[0].Summary != fmt.Sprintf("没能把消息送进 Duomu 的终端（#%s）", trActive.ID) {
		t.Fatalf("batched DB lookup alerts = %+v, want only active %s (%s)", view.ResourceAlerts, trActive.ID, eActive.ID)
	}
}
