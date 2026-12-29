package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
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

func TestDeliveryFailureDoesNotGenerateAlertOrPushWhilePreservingFailureState(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	sp.mu.Lock()
	sp.st.Settings.NotifyWebhook = "https://example.invalid/webhook"
	sp.apns = &apnsPush{
		mode: apnsModeRelay,
		regs: map[string]*apnsReg{
			"dev-1": {ID: "dev-1", AlertsEnabled: true, DeviceToken: "token-1"},
		},
	}
	sp.mu.Unlock()

	assertNoAlertsOrPushes := func(stage string) {
		t.Helper()
		rec := call(http.MethodGet, "/api/super?entries=0", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/super?entries=0 = %d: %s", stage, rec.Code, rec.Body.String())
		}
		var compact superCompactView
		if err := json.Unmarshal(rec.Body.Bytes(), &compact); err != nil {
			t.Fatalf("%s: decode compact view: %v", stage, err)
		}
		if len(compact.ResourceAlerts) != 0 {
			t.Fatalf("%s: compact resource_alerts = %+v, want empty", stage, compact.ResourceAlerts)
		}
		sp.mu.Lock()
		nNotify := len(sp.notifyBuf)
		hasAPNS := sp.apns.hasPendingAlerts()
		sp.mu.Unlock()
		if nNotify != 0 || hasAPNS {
			t.Fatalf("%s: delivery failure queued notifications (notifyBuf=%d, apnsPending=%v), want none", stage, nNotify, hasAPNS)
		}
	}

	// 1) Tracked main-chat message delivery failure: no alert or push, receipt remains unknown on the message.
	sp.mu.Lock()
	chatEntry, chatTr, err := sp.sayLocked("check build status", "", "", "")
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("sayLocked: %v", err)
	}
	if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{chatTr}, false) {
		sp.mu.Unlock()
		t.Fatalf("beginDeliveryLocked(%s) returned false", chatTr.ID)
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{chatTr}, false, promptTyped.why())
	sp.mu.Unlock()

	assertNoAlertsOrPushes("tracked main-chat failure")

	rec := call(http.MethodGet, "/api/super", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super = %d: %s", rec.Code, rec.Body.String())
	}
	var full superView
	if err := json.Unmarshal(rec.Body.Bytes(), &full); err != nil {
		t.Fatalf("decode full view: %v", err)
	}
	if len(full.ResourceAlerts) != 0 {
		t.Fatalf("full snapshot resource_alerts = %+v, want empty", full.ResourceAlerts)
	}
	var chatReceipt *deliveryReceipt
	for _, e := range full.Entries {
		if e.ID == chatEntry.ID {
			chatReceipt = e.Receipt
			break
		}
	}
	if chatTr.Status != "failed" || chatReceipt == nil || chatReceipt.State != "unknown" || chatReceipt.Reason != promptTyped.why() {
		t.Fatalf("chat failure state lost: status=%q receipt=%+v", chatTr.Status, chatReceipt)
	}

	// Late confirmation still transitions the failed trigger to delivered.
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(chatTr, "pane-router", sp.now())
	sp.mu.Unlock()
	if chatTr.Status != "delivered" || chatTr.Receipt == nil || chatTr.Receipt.State != "delivered" {
		t.Fatalf("late confirmation broken: status=%q receipt=%+v", chatTr.Status, chatTr.Receipt)
	}

	// 2) Tracked router→worker delivery failure: summary entry stays visible in chat, no alert or push.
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
	sp.finishDeliveryLocked("wk-1", []*Trigger{trWk}, false, "终端写入超时")
	sp.mu.Unlock()

	assertNoAlertsOrPushes("router->worker failure")
	if trWk.Status != "failed" || trWk.Receipt == nil || trWk.Receipt.State != "unknown" || trWk.Receipt.SummaryEntryID == "" {
		t.Fatalf("worker failure state lost: status=%q receipt=%+v", trWk.Status, trWk.Receipt)
	}

	// 3) Untracked delivery failure (timer → router): trigger & chat event preserved, no alert or push.
	sp.mu.Lock()
	trTimer, thTimer := sp.prepareTriggerLocked("timer", mainThread, "timer:daily", "daily check", "", routerName, "")
	if err := sp.commitTriggerLocked(trTimer, thTimer, nil, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commitTriggerLocked(trTimer): %v", err)
	}
	if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{trTimer}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked(trTimer) returned false")
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{trTimer}, false, promptUnknown.why())
	sp.mu.Unlock()

	assertNoAlertsOrPushes("untracked timer failure")
	if trTimer.Status != "failed" || trTimer.DeliveryFailures[routerName].Reason != promptUnknown.why() {
		t.Fatalf("timer failure state lost: status=%q failures=%+v", trTimer.Status, trTimer.DeliveryFailures)
	}
	if ev := chatEvents(sp); !strings.Contains(ev, "#"+trTimer.ID) {
		t.Fatalf("timer failure chat event missing: %q", ev)
	}
	// Late referenced reply still clears untracked failure status.
	sp.mu.Lock()
	confirmed := sp.confirmReferencedReceiptLocked(trTimer.ID, routerName, "pane-router", sp.now())
	sp.mu.Unlock()
	if !confirmed || trTimer.Status != "delivered" {
		t.Fatalf("untracked late confirm failed: confirmed=%v status=%q", confirmed, trTimer.Status)
	}

	// 4) Pending Lark media expiry before delivery: trigger & chat event preserved, no alert or push.
	sp.mu.Lock()
	trMedia, thMedia := sp.prepareTriggerLocked("ext:larkx", mainThread, "alice", "check screenshot", "", routerName, "")
	trMedia.LarkMediaRefs = []extproto.MediaRef{{MessageID: "om_1", Key: "img_1", Kind: "image"}}
	if err := sp.commitTriggerLocked(trMedia, thMedia, nil, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commitTriggerLocked(trMedia): %v", err)
	}
	if !sp.failPendingLarkMediaLocked(routerName, trMedia) {
		sp.mu.Unlock()
		t.Fatal("failPendingLarkMediaLocked returned false")
	}
	sp.mu.Unlock()

	assertNoAlertsOrPushes("lark media expiry failure")
	if trMedia.Status != "failed" || trMedia.DeliveryFailures[routerName].Reason != larkMediaExpiredFailure {
		t.Fatalf("lark media failure state lost: status=%q failures=%+v", trMedia.Status, trMedia.DeliveryFailures)
	}

	// 5) Upgrade compatibility: persisted failed triggers and legacy delivery dismissal rows stay untouched in SQLite without surfacing alerts.
	const legacyDismissKey = "delivery_trigger:collie:t-legacy"
	if _, err := sp.db.Exec(`INSERT INTO resource_alert_dismissals(id) VALUES (?)`, legacyDismissKey); err != nil {
		t.Fatalf("insert legacy dismissal: %v", err)
	}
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
		t.Fatalf("reopened failed triggers surfaced alerts = %+v, want empty", got)
	}
	var legacyCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM resource_alert_dismissals WHERE id = ?`, legacyDismissKey).Scan(&legacyCount); err != nil || legacyCount != 1 {
		t.Fatalf("legacy dismissal row count = %d (err=%v), want preserved (1)", legacyCount, err)
	}
}

func TestOtherAlertsAndPushesUnchangedAlongsideDeliveryFailure(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	sp.mu.Lock()
	sp.st.Settings.NotifyWebhook = "https://example.invalid/webhook"
	sp.apns = &apnsPush{
		mode: apnsModeRelay,
		regs: map[string]*apnsReg{
			"dev-1": {ID: "dev-1", AlertsEnabled: true, DeviceToken: "token-1"},
		},
	}

	// First fail a main-chat delivery: must produce zero alerts and zero pushes.
	_, tr, err := sp.sayLocked("undelivered msg", "", "", "")
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("sayLocked: %v", err)
	}
	if !sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{tr}, false) {
		sp.mu.Unlock()
		t.Fatal("beginDeliveryLocked returned false")
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, promptUnknown.why())

	// Then raise an unrelated alert kind (router_problem) and a non-delivery error entry.
	sp.routerProblem = routerStalledProblem
	sp.addEntryLocked("event", mainThread, "worker-9 crashed unexpectedly", "worker-9", "error")
	nNotify := len(sp.notifyBuf)
	hasAPNS := sp.apns.hasPendingAlerts()
	sp.mu.Unlock()

	if nNotify != 1 || !hasAPNS {
		t.Fatalf("non-delivery error entry notification broken: notifyBuf=%d apnsPending=%v, want 1 and true", nNotify, hasAPNS)
	}

	rec := call(http.MethodGet, "/api/super?entries=0", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super?entries=0 = %d: %s", rec.Code, rec.Body.String())
	}
	var view superCompactView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode compact view: %v", err)
	}
	if len(view.ResourceAlerts) != 1 || view.ResourceAlerts[0].Kind != routerProblemAlertKind || view.ResourceAlerts[0].Summary != routerStalledProblem {
		t.Fatalf("resource_alerts = %+v, want only router_problem", view.ResourceAlerts)
	}
}
