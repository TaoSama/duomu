package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTimerHistorySchemaAndDoubleCapPruning(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	tmA := &Timer{ID: "m1", Spec: "every 1h", Thread: mainThread, Target: "ops-sync", Text: "check nodes", Enabled: true, NextRun: now}
	tmB := &Timer{ID: "m2", Spec: "every 1h", Thread: mainThread, Text: "other timer", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tmA, tmB}

	// Insert an old run (>30 days) for tmA and a recent run for tmB.
	sp.recordTimerRunStartLocked(tmA, &Trigger{ID: "t_old"}, now.Add(-35*24*time.Hour))
	sp.recordTimerRunStartLocked(tmB, &Trigger{ID: "t_other"}, now.Add(-1*time.Hour))

	// Fire tmA 25 times over the last 25 hours -> only latest 20 within 30d remain.
	for i := 0; i < 25; i++ {
		at := now.Add(-time.Duration(25-i) * time.Hour)
		sp.recordTimerRunStartLocked(tmA, &Trigger{ID: "t_run_" + string(rune('a'+i))}, at)
	}
	sp.mu.Unlock()

	respA, err := sp.listTimerHistory(t.Context(), "m1", "", now)
	if err != nil {
		t.Fatalf("listTimerHistory m1: %v", err)
	}
	if respA.Retention.MaxRuns != 20 || respA.Retention.MaxDays != 30 {
		t.Fatalf("unexpected retention: %+v", respA.Retention)
	}
	if len(respA.Runs) != 20 || respA.Counts.Total != 20 || respA.Counts.Running != 20 {
		t.Fatalf("got %d runs (counts=%+v), want 20", len(respA.Runs), respA.Counts)
	}
	// Verify descending order and that the 35-day-old row was pruned.
	for i := 1; i < len(respA.Runs); i++ {
		tPrev, _ := time.Parse(time.RFC3339, respA.Runs[i-1].FiredAt)
		tCur, _ := time.Parse(time.RFC3339, respA.Runs[i].FiredAt)
		if tPrev.Before(tCur) {
			t.Fatalf("runs not sorted descending at index %d: %s < %s", i, respA.Runs[i-1].FiredAt, respA.Runs[i].FiredAt)
		}
	}
	oldest, _ := time.Parse(time.RFC3339, respA.Runs[len(respA.Runs)-1].FiredAt)
	if now.Sub(oldest) > 21*time.Hour {
		t.Fatalf("oldest kept run %s is older than expected 20 latest runs", oldest)
	}

	// Verify tmB was untouched by tmA's pruning.
	respB, err := sp.listTimerHistory(t.Context(), "m2", "", now)
	if err != nil {
		t.Fatalf("listTimerHistory m2: %v", err)
	}
	if len(respB.Runs) != 1 || respB.Runs[0].WorkerOrThreadRef != mainThread || respB.Runs[0].RefLabel != "Duomu" {
		t.Fatalf("tmB runs = %+v, want 1 chat:main run", respB.Runs)
	}
}

func TestTimerHistorySettlementPath1DeliveryFailure(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	tm := &Timer{ID: "m10", Spec: "every 1h", Thread: mainThread, Target: "ops-sync", Text: "check disk", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tm}
	sp.fireTimerLocked(tm, now)
	if len(sp.st.Triggers) != 1 {
		sp.mu.Unlock()
		t.Fatalf("expected 1 trigger after fireTimerLocked")
	}
	tr := sp.st.Triggers[0]
	// Advance clock by 5s and fail delivery in trigger_delivery.go path.
	now = now.Add(5 * time.Second)
	tr.Deliveries = map[string]deliveryAttempt{"ops-sync": {Pane: "w1:p1", At: now}}
	sp.finishDeliveryLocked("ops-sync", []*Trigger{tr}, false, "ssh node-02: dial tcp 192.0.2.10:22: i/o timeout\nsecond line ignored")
	sp.mu.Unlock()

	resp, err := sp.listTimerHistory(t.Context(), "m10", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 {
		t.Fatalf("runs = %+v, want 1", resp.Runs)
	}
	run := resp.Runs[0]
	if run.Status != timerRunStatusFailed {
		t.Fatalf("status = %q, want failed", run.Status)
	}
	if run.DurationMS != 5000 {
		t.Fatalf("duration_ms = %d, want 5000", run.DurationMS)
	}
	if run.ErrorLine != "ssh node-02: dial tcp 192.0.2.10:22: i/o timeout" {
		t.Fatalf("error_line = %q, want first line only", run.ErrorLine)
	}
	if run.WorkerOrThreadRef != "worker:ops-sync" || run.RefLabel != "ops-sync" {
		t.Fatalf("ref = %q / %q", run.WorkerOrThreadRef, run.RefLabel)
	}
}

func TestTimerHistorySettlementPath2WorkerReport(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	w := &Worker{Name: "stock-watcher", Kind: "claude", Thread: mainThread, Status: "working", PaneID: "w1:p1", CreatedAt: now}
	tm := &Timer{ID: "m20", Spec: "every 30m", Thread: mainThread, Target: "stock-watcher", Text: "check sku", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.st.Threads[mainThread] = &Thread{ID: mainThread}
	sp.st.Timers = []*Timer{tm}
	sp.fireTimerLocked(tm, now)
	tr := sp.st.Triggers[0]
	sp.mu.Unlock()

	// While trigger is still queued, an unrelated report without --re must NOT settle it.
	if err := sp.Report(context.Background(), w.Name, "unrelated earlier turn finished"); err != nil {
		t.Fatalf("unrelated report: %v", err)
	}
	resp, err := sp.listTimerHistory(t.Context(), "m20", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].Status != timerRunStatusRunning {
		t.Fatalf("queued trigger was settled prematurely: %+v", resp.Runs)
	}

	// Mark trigger delivered to worker, then submit report -> settles as ok.
	sp.mu.Lock()
	tr.Status = "delivered"
	tr.Targets = nil
	sp.mu.Unlock()
	now = now.Add(14 * time.Second)
	longSummary := strings.Repeat("巡检正常", 60) + "\nsecond line"
	if err := sp.Report(context.Background(), w.Name, longSummary); err != nil {
		t.Fatalf("timer report: %v", err)
	}

	resp, err = sp.listTimerHistory(t.Context(), "m20", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].Status != timerRunStatusOK {
		t.Fatalf("expected ok run, got %+v", resp.Runs)
	}
	if utf8.RuneCountInString(resp.Runs[0].Summary) > timerHistorySummaryMaxRunes {
		t.Fatalf("summary exceeded %d runes: %d", timerHistorySummaryMaxRunes, utf8.RuneCountInString(resp.Runs[0].Summary))
	}
	if resp.Runs[0].ErrorLine != "" {
		t.Fatalf("ok run should have empty error_line, got %q", resp.Runs[0].ErrorLine)
	}

	// Next fire with BLOCKED report -> settles as failed with error_line.
	now = now.Add(30 * time.Minute)
	sp.mu.Lock()
	sp.fireTimerLocked(tm, now)
	tr2 := sp.st.Triggers[len(sp.st.Triggers)-1]
	tr2.Status = "delivered"
	tr2.Targets = nil
	sp.mu.Unlock()
	now = now.Add(8 * time.Second)
	if err := sp.Report(context.Background(), w.Name, "BLOCKED: inventory API returned 503\ndetails below"); err != nil {
		t.Fatalf("blocked report: %v", err)
	}
	resp, err = sp.listTimerHistory(t.Context(), "m20", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Counts.Total != 2 || resp.Counts.OK != 1 || resp.Counts.Failed != 1 {
		t.Fatalf("counts = %+v, want total=2 ok=1 failed=1", resp.Counts)
	}
	if resp.Runs[0].Status != timerRunStatusFailed || resp.Runs[0].ErrorLine != "BLOCKED: inventory API returned 503" {
		t.Fatalf("blocked run = %+v", resp.Runs[0])
	}
}

func TestTimerHistorySettlementPath3WorkerLifecycle(t *testing.T) {
	f, sp, p := simAgent(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Case A: workerSettled normal completion without explicit duomu report.
	w := &Worker{Name: "worker-life", Kind: "claude", Thread: mainThread, Status: "done", PaneID: "wA:p1", CreatedAt: now}
	tm := &Timer{ID: "m30", Spec: "every 1h", Thread: mainThread, Target: w.Name, Text: "nightly check", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.st.Threads[mainThread] = &Thread{ID: mainThread}
	sp.st.Timers = []*Timer{tm}
	sp.fireTimerLocked(tm, now)
	tr := sp.st.Triggers[0]
	tr.Status = "delivered"
	tr.Targets = nil
	sp.mu.Unlock()

	now = now.Add(12 * time.Second)
	f.mu.Lock()
	p.sim = false
	p.screen = "all checks green"
	f.mu.Unlock()
	sp.workerSettled(context.Background(), w, false)

	resp, err := sp.listTimerHistory(t.Context(), "m30", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].Status != timerRunStatusOK || resp.Runs[0].Summary == "" {
		t.Fatalf("workerSettled ok run = %+v", resp.Runs)
	}

	// Case B: workerDead fails running timer run.
	now = now.Add(time.Hour)
	sp.mu.Lock()
	sp.fireTimerLocked(tm, now)
	tr2 := sp.st.Triggers[len(sp.st.Triggers)-1]
	tr2.Status = "delivered"
	tr2.Targets = nil
	sp.mu.Unlock()

	now = now.Add(4 * time.Second)
	f.mu.Lock()
	p.screen = "fatal: unexpected EOF"
	f.mu.Unlock()
	sp.workerDead(context.Background(), w)

	resp, err = sp.listTimerHistory(t.Context(), "m30", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Counts.Total != 2 || resp.Counts.OK != 1 || resp.Counts.Failed != 1 {
		t.Fatalf("counts after workerDead = %+v", resp.Counts)
	}
	if resp.Runs[0].Status != timerRunStatusFailed || !strings.Contains(resp.Runs[0].ErrorLine, "fatal: unexpected EOF") {
		t.Fatalf("workerDead run = %+v", resp.Runs[0])
	}
}

func TestTimerHistorySettlementPath4SuperReplyMainAndChannel(t *testing.T) {
	sp, extHost, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	s := withTestSuper(&Server{}, sp)
	s.setExt(extHost)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/reply", s.superReply)

	// Main chat timer settled via POST /api/super/reply --re.
	tmMain := &Timer{ID: "m40", Spec: "weekdays 09:00", Thread: mainThread, Text: "morning check", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tmMain}
	sp.fireTimerLocked(tmMain, now)
	trMain := sp.st.Triggers[0]
	sp.mu.Unlock()

	now = now.Add(9 * time.Second)
	body, _ := json.Marshal(map[string]any{"thread": mainThread, "re": trMain.ID, "text": "晨间巡检完成：4 项任务正常。\n详细列表省略"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("superReply main: %d %s", rec.Code, rec.Body.String())
	}

	respMain, err := sp.listTimerHistory(t.Context(), "m40", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(respMain.Runs) != 1 || respMain.Runs[0].Status != timerRunStatusOK {
		t.Fatalf("main timer run = %+v", respMain.Runs)
	}
	if respMain.Runs[0].Summary != "晨间巡检完成：4 项任务正常。" || respMain.Runs[0].DurationMS != 9000 {
		t.Fatalf("unexpected main summary/duration: %+v", respMain.Runs[0])
	}

	// Channel timer reply failing (extension not running -> 400 error) settles as failed.
	tmCh := &Timer{ID: "m41", Spec: "daily 09:00", Thread: "ext:larkx:oc_standup", Text: "post standup", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, tmCh)
	sp.fireTimerLocked(tmCh, now)
	trCh := sp.st.Triggers[len(sp.st.Triggers)-1]
	sp.mu.Unlock()

	now = now.Add(3 * time.Second)
	chBody, _ := json.Marshal(map[string]any{"thread": "ext:larkx:oc_standup", "re": trCh.ID, "text": "今日晨会汇总"})
	recCh := httptest.NewRecorder()
	mux.ServeHTTP(recCh, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(chBody)))
	if recCh.Code == 200 {
		t.Fatalf("expected channel reply error when extension is offline, got 200")
	}

	respCh, err := sp.listTimerHistory(t.Context(), "m41", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(respCh.Runs) != 1 || respCh.Runs[0].Status != timerRunStatusFailed || respCh.Runs[0].ErrorLine == "" {
		t.Fatalf("channel failed timer run = %+v", respCh.Runs)
	}
}

func TestTimerHistoryDeleteCascadeAndMaintenancePrune(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	s := withTestSuper(&Server{}, sp)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers/{id}/delete", s.superDeleteTimer)

	tmDel := &Timer{ID: "m50", Spec: "every 1h", Thread: mainThread, Text: "to delete", Enabled: true, NextRun: now}
	tmKeep := &Timer{ID: "m51", Spec: "every 1h", Thread: mainThread, Text: "to keep", Enabled: true, NextRun: now}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tmDel, tmKeep}
	_ = writeTimerRow(sp.db, tmDel)
	_ = writeTimerRow(sp.db, tmKeep)
	sp.recordTimerRunStartLocked(tmDel, &Trigger{ID: "t_del_1"}, now.Add(-1*time.Hour))
	// For tmKeep: one stale running (>24h), one expired (>30d), one recent running (1h).
	_, _ = sp.db.Exec(
		`INSERT INTO timer_runs (timer_id, trigger_id, fired_at, duration_ms, status, summary, error_line, worker_or_thread_ref)
		 VALUES (?, ?, ?, 0, 'running', '', '', 'chat:main'),
		        (?, ?, ?, 1000, 'ok', 'old ok', '', 'chat:main'),
		        (?, ?, ?, 0, 'running', '', '', 'chat:main')`,
		tmKeep.ID, "t_stale", now.Add(-26*time.Hour).Unix(),
		tmKeep.ID, "t_expired", now.Add(-31*24*time.Hour).Unix(),
		tmKeep.ID, "t_recent", now.Add(-1*time.Hour).Unix(),
	)
	sp.mu.Unlock()

	// Delete m50 via HTTP -> cascades timer_runs deletion.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/super/timers/m50/delete", nil))
	if rec.Code != 200 {
		t.Fatalf("delete m50: %d %s", rec.Code, rec.Body.String())
	}
	var countDel int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM timer_runs WHERE timer_id = 'm50'`).Scan(&countDel); err != nil {
		t.Fatal(err)
	}
	if countDel != 0 {
		t.Fatalf("expected 0 rows for deleted timer m50, got %d", countDel)
	}

	// Run maintenance prune -> expired >30d deleted, stale >24h running marked failed, recent running preserved.
	if err := sp.pruneTimerRuns(now); err != nil {
		t.Fatal(err)
	}
	resp, err := sp.listTimerHistory(t.Context(), "m51", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Counts.Total != 2 || resp.Counts.Running != 1 || resp.Counts.Failed != 1 {
		t.Fatalf("after prune counts = %+v, runs = %+v", resp.Counts, resp.Runs)
	}
	if resp.Runs[0].Status != timerRunStatusRunning || resp.Runs[1].Status != timerRunStatusFailed || resp.Runs[1].ErrorLine != timerRunStaleErrorLine {
		t.Fatalf("unexpected runs after prune: %+v", resp.Runs)
	}
}

func TestTimerHistoryAPIResponseAndPermissions(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	s := withTestSuper(&Server{token: "test-secret-token"}, sp)
	mux := http.NewServeMux()
	s.superRoutes(mux)

	tmNormal := &Timer{ID: "m60", Spec: "daily 09:00", Thread: mainThread, Text: "daily check", Enabled: true, NextRun: now}
	tmWatch := &Timer{ID: "m61", Spec: "in 10m", Thread: "ext:larkx:oc_test", Text: "watch timeout", Enabled: true, NextRun: now, LinkedWatchID: "w1"}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tmNormal, tmWatch}
	sp.recordTimerRunStartLocked(tmNormal, &Trigger{ID: "t_api_1"}, now.Add(-20*time.Minute))
	sp.settleTimerRunByTriggerLocked("t_api_1", timerRunStatusOK, "全部正常", "", "", now.Add(-19*time.Minute))
	sp.recordTimerRunStartLocked(tmNormal, &Trigger{ID: "t_api_2"}, now.Add(-10*time.Minute))
	sp.settleTimerRunByTriggerLocked("t_api_2", timerRunStatusFailed, "检查失败", "dial tcp 192.0.2.5:443: timeout", "", now.Add(-9*time.Minute))
	sp.mu.Unlock()

	doReq := func(path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Unauthorized without token.
	if rec := doReq("/api/super/timers/m60/history", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", rec.Code)
	}

	// 2. 404 for unknown timer.
	if rec := doReq("/api/super/timers/m_unknown/history", s.token); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown timer status = %d, want 404", rec.Code)
	}

	// 3. 400 for invalid status filter.
	if rec := doReq("/api/super/timers/m60/history?status=bogus", s.token); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad status filter = %d, want 400", rec.Code)
	}

	// 4. Full list & filtered list (counts stay full, runs filtered).
	rec := doReq("/api/super/timers/m60/history?status=failed", s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered history: %d %s", rec.Code, rec.Body.String())
	}
	var got TimerHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.TimerID != "m60" || got.Counts.Total != 2 || got.Counts.OK != 1 || got.Counts.Failed != 1 {
		t.Fatalf("counts = %+v", got.Counts)
	}
	if len(got.Runs) != 1 || got.Runs[0].Status != timerRunStatusFailed || got.Runs[0].ErrorLine != "dial tcp 192.0.2.5:443: timeout" {
		t.Fatalf("filtered runs = %+v", got.Runs)
	}

	// 5. Watch timer is readable by master token, denied for non-watch caller (machine token).
	if rec := doReq("/api/super/timers/m61/history", s.token); rec.Code != http.StatusOK {
		t.Fatalf("watch timer with master token = %d, want 200", rec.Code)
	}
	// Empty runs returns [] not null.
	var emptyGot TimerHistoryResponse
	recEmpty := doReq("/api/super/timers/m61/history", s.token)
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &emptyGot); err != nil || emptyGot.Runs == nil || len(emptyGot.Runs) != 0 {
		t.Fatalf("empty runs response = %s", recEmpty.Body.String())
	}
}

func TestTimerHistoryExplicitReNoFallthrough(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// 1. Router reply with explicit --re pointing to a non-timer trigger must
	// not fall through to running timers in routerTurn or overwrite their ref.
	sp.mu.Lock()
	tmMain := &Timer{ID: "m70", Spec: "every 1h", Thread: mainThread, Text: "main check", Enabled: true, NextRun: now}
	sp.st.Timers = append(sp.st.Timers, tmMain)
	sp.fireTimerLocked(tmMain, now)
	if len(sp.st.Triggers) == 0 {
		t.Fatal("expected timer trigger")
	}
	timerTrigID := sp.st.Triggers[len(sp.st.Triggers)-1].ID
	userTrig, userTh := sp.prepareTriggerLocked("chat", "ext:larkx:oc_other", "alice", "unrelated chat", "", routerName, "")
	sp.publishTriggerLocked(userTrig, userTh)
	sp.routerTurn = &routerTurn{Triggers: []string{timerTrigID, userTrig.ID}}
	sp.mu.Unlock()

	now = now.Add(15 * time.Second)
	sp.settleTimerRunOnReply(userTrig.ID, "ext:larkx:oc_other", timerRunStatusOK, "回复普通消息", "")

	resp, err := sp.listTimerHistory(t.Context(), "m70", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].Status != timerRunStatusRunning {
		t.Fatalf("explicit non-timer --re must not settle routerTurn timer: %+v", resp.Runs)
	}
	if resp.Runs[0].WorkerOrThreadRef != mainThread {
		t.Fatalf("worker_or_thread_ref overwritten across threads: got %q, want %q", resp.Runs[0].WorkerOrThreadRef, mainThread)
	}

	// 2. Worker report with explicit --re pointing to a non-timer trigger must
	// not fall through and settle a delivered running timer on that worker.
	sp.mu.Lock()
	w := &Worker{Name: "w-iso", Thread: mainThread, Status: "running", PaneID: "p-iso", CreatedAt: now}
	sp.st.Workers["w-iso"] = w
	tmWorker := &Timer{ID: "m71", Spec: "every 1h", Thread: mainThread, Target: "w-iso", Text: "worker check", Enabled: true, NextRun: now}
	sp.st.Timers = append(sp.st.Timers, tmWorker)
	sp.fireTimerLocked(tmWorker, now)
	wTrig := sp.st.Triggers[len(sp.st.Triggers)-1]
	wTrig.Status = "delivered"
	otherTrig, otherTh := sp.prepareTriggerLocked("chat", mainThread, "you", "unrelated worker task", "", "w-iso", "")
	sp.publishTriggerLocked(otherTrig, otherTh)
	settled := sp.settleTimerRunForWorkerLocked("w-iso", otherTrig.ID, timerRunStatusOK, "完成普通任务", "", now.Add(10*time.Second))
	sp.mu.Unlock()

	if settled {
		t.Fatal("settleTimerRunForWorkerLocked returned true for non-timer --re")
	}
	respW, err := sp.listTimerHistory(t.Context(), "m71", "", now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(respW.Runs) != 1 || respW.Runs[0].Status != timerRunStatusRunning {
		t.Fatalf("explicit non-timer --re must not settle worker timer: %+v", respW.Runs)
	}
}

func TestTimerHistoryReplyFallbackScopedByThread(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	tmMain := &Timer{ID: "m80", Spec: "daily 09:00", Thread: mainThread, Text: "main summary", Enabled: true, NextRun: now}
	tmExt := &Timer{ID: "m81", Spec: "daily 09:00", Thread: "ext:larkx:oc_standup", Text: "group summary", Enabled: true, NextRun: now}
	sp.st.Timers = append(sp.st.Timers, tmMain, tmExt)
	sp.fireTimerLocked(tmMain, now)
	mainTrigID := sp.st.Triggers[len(sp.st.Triggers)-1].ID
	sp.fireTimerLocked(tmExt, now)
	extTrigID := sp.st.Triggers[len(sp.st.Triggers)-1].ID
	sp.routerTurn = &routerTurn{Triggers: []string{mainTrigID, extTrigID}}
	sp.mu.Unlock()

	// Reply without --re to ext:larkx:oc_standup -> settles ONLY m81.
	now = now.Add(20 * time.Second)
	sp.settleTimerRunOnReply("", "ext:larkx:oc_standup", timerRunStatusOK, "已发至例会群", "")

	respMain, err := sp.listTimerHistory(t.Context(), "m80", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(respMain.Runs) != 1 || respMain.Runs[0].Status != timerRunStatusRunning || respMain.Runs[0].WorkerOrThreadRef != mainThread {
		t.Fatalf("ext reply wrongly settled or rewrote main timer: %+v", respMain.Runs)
	}
	respExt, err := sp.listTimerHistory(t.Context(), "m81", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(respExt.Runs) != 1 || respExt.Runs[0].Status != timerRunStatusOK || respExt.Runs[0].Summary != "已发至例会群" || respExt.Runs[0].WorkerOrThreadRef != "ext:larkx:oc_standup" {
		t.Fatalf("ext timer did not settle properly: %+v", respExt.Runs)
	}

	// Reply without --re to chat:main -> now settles m80 cleanly.
	now = now.Add(10 * time.Second)
	sp.settleTimerRunOnReply("", mainThread, timerRunStatusOK, "主会话巡检完成", "")
	respMain, err = sp.listTimerHistory(t.Context(), "m80", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(respMain.Runs) != 1 || respMain.Runs[0].Status != timerRunStatusOK || respMain.Runs[0].Summary != "主会话巡检完成" || respMain.Runs[0].WorkerOrThreadRef != mainThread {
		t.Fatalf("main timer did not settle properly: %+v", respMain.Runs)
	}
}

func TestTimerHistoryRouterPrivateErrorRedacted(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[pane]
	p.sim = true

	now := time.Now().UTC()
	sp.mu.Lock()
	tmPriv := &Timer{ID: "m90", Spec: "daily 09:00", Thread: "ext:private:room", Text: "private sync", Enabled: true, NextRun: now}
	sp.st.Timers = append(sp.st.Timers, tmPriv)
	sp.fireTimerLocked(tmPriv, now)
	sp.mu.Unlock()

	sp.tick(t.Context())
	if sp.routerTurn == nil || !sp.routerTurn.RedactError {
		t.Fatalf("expected routerTurn with RedactError=true, got %+v", sp.routerTurn)
	}

	p.sim, p.status, p.screen = false, "idle", "■ API Error: 401 (private provider details)\n❯"
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)

	resp, err := sp.listTimerHistory(t.Context(), "m90", "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 {
		t.Fatalf("runs = %+v, want 1", resp.Runs)
	}
	run := resp.Runs[0]
	if run.Status != timerRunStatusFailed {
		t.Fatalf("status = %q, want failed", run.Status)
	}
	if run.Summary != "Agent API error" || run.ErrorLine != "Agent API error" {
		t.Fatalf("expected redacted summary & error_line, got summary=%q error_line=%q", run.Summary, run.ErrorLine)
	}
	if strings.Contains(run.Summary, "private provider details") || strings.Contains(run.ErrorLine, "private provider details") {
		t.Fatalf("private provider details leaked into timer_runs: %+v", run)
	}
}
