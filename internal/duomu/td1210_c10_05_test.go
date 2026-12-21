package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func c1005FixedTime() time.Time {
	return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
}

// populateC1005AlertState puts both a visible node incident and a visible
// critical resource alert on one machine.
func populateC1005AlertState(sp *Super, id string, now time.Time) {
	sp.nodes.mu.Lock()
	st := sp.nodeIncidentLocked(id)
	st.machineLabel = id + "-label"
	st.epoch = 1
	st.offline, st.offlineAt, st.hadWork = true, now.Add(-3*time.Minute), true
	st.incidentID = "inc-" + id
	st.alertVisible = true
	sp.nodes.mu.Unlock()

	sp.resGuard.mu.Lock()
	rs := sp.resGuard.entryLocked(id)
	rs.machineLabel = id + "-label"
	rs.valid, rs.level, rs.alertVisible = true, guardLevelCritical, true
	rs.fetchedAt, rs.criticalSince = now, now.Add(-3*time.Minute)
	rs.incidentID = "res-inc-" + id
	sp.resGuard.mu.Unlock()
}

func c1005AlertIDs(sp *Super, now time.Time) map[string]bool {
	out := map[string]bool{}
	for _, v := range sp.resourceAlertViews(now) {
		out[v.MachineID+"|"+v.Kind] = true
	}
	return out
}

// Unpairing a machine must remove both alert state maps so the red bars and the
// delayed 2-minute push can never survive the device deletion.
func TestTD1210C10_05_UnbindClearsAlertState(t *testing.T) {
	sp := newNodeActivitySuper(t)
	now := c1005FixedTime()
	sp.nowFn = func() time.Time { return now }
	populateC1005AlertState(sp, "gone-box", now)
	populateC1005AlertState(sp, "keep-box", now)

	if ids := c1005AlertIDs(sp, now); !ids["gone-box|node_offline"] || !ids["gone-box|resource_critical"] {
		t.Fatalf("precondition: gone-box alerts missing: %v", ids)
	}

	sp.s.revokeDevice(&Device{ID: "gone-box", Kind: "machine"})

	sp.nodes.mu.Lock()
	_, nodeGone := sp.nodes.machines["gone-box"]
	_, nodeKeep := sp.nodes.machines["keep-box"]
	sp.nodes.mu.Unlock()
	sp.resGuard.mu.Lock()
	_, resGone := sp.resGuard.machines["gone-box"]
	_, resKeep := sp.resGuard.machines["keep-box"]
	sp.resGuard.mu.Unlock()
	if nodeGone || resGone {
		t.Fatal("unbind must delete node and resource alert state for the machine")
	}
	if !nodeKeep || !resKeep {
		t.Fatal("unbind must not touch other machines' alert state")
	}
	ids := c1005AlertIDs(sp, now)
	if ids["gone-box|node_offline"] || ids["gone-box|resource_critical"] {
		t.Fatalf("unbound machine still has alert views: %v", ids)
	}
	if !ids["keep-box|node_offline"] || !ids["keep-box|resource_critical"] {
		t.Fatalf("other machine alerts must survive: %v", ids)
	}
}

// A tunnel session that was replaced by a newer attachment must not emit a
// disconnect; only the current handle closes the incident.
func TestTD1210C10_05_ReplacedSessionCloseIsNotDisconnect(t *testing.T) {
	sp := newNodeActivitySuper(t)
	srv := sp.s
	now := c1005FixedTime()
	id := "replace-box"

	m1 := &Machine{ID: id, Name: "first"}
	srv.herdr.attach(m1)
	sp.nodeConnected(id, "first", m1.epoch, now)

	m2 := &Machine{ID: id, Name: "second"}
	srv.herdr.attach(m2) // replacement closes the old tunnel
	// The old session's CloseChan tail can run before the new connection's
	// nodeConnected has advanced the epoch: this is the false-disconnect race.
	srv.nodeTunnelClosed(m1, now.Add(2*time.Second))
	if rows := activityRows(t, sp.db); countActivityKind(t, sp.db, "node_offline") != 0 {
		t.Fatalf("stale session must not record disconnect: %+v", rows)
	}
	sp.nodes.mu.Lock()
	st := sp.nodes.machines[id]
	offline := st.offline
	epoch := st.epoch
	sp.nodes.mu.Unlock()
	if offline {
		t.Fatal("stale close must not mark the current incident offline")
	}
	if epoch != m1.epoch {
		t.Fatalf("epoch = %d before new connect, want old %d", epoch, m1.epoch)
	}

	// The replacement then registers and stays online.
	sp.nodeConnected(id, "second", m2.epoch, now.Add(time.Second))
	sp.nodes.mu.Lock()
	epoch = sp.nodes.machines[id].epoch
	sp.nodes.mu.Unlock()
	if epoch != m2.epoch {
		t.Fatalf("epoch = %d, want current %d", epoch, m2.epoch)
	}

	// The current session closing records the real disconnect.
	srv.nodeTunnelClosed(m2, now.Add(3*time.Second))
	if countActivityKind(t, sp.db, "node_offline") != 1 {
		t.Fatal("current session close must record one disconnect")
	}
	sp.nodes.mu.Lock()
	offline = sp.nodes.machines[id].offline
	sp.nodes.mu.Unlock()
	if !offline {
		t.Fatal("current session close must mark offline")
	}
}

// After an unpair detaches and forgets the machine, the waking CloseChan tail
// must be a no-op for disconnect state.
func TestTD1210C10_05_UnboundSessionCloseIsNotDisconnect(t *testing.T) {
	sp := newNodeActivitySuper(t)
	srv := sp.s
	now := c1005FixedTime()
	id := "unbind-box"
	m := &Machine{ID: id, Name: "box"}
	srv.herdr.attach(m)
	sp.nodeConnected(id, "box", m.epoch, now)

	srv.revokeDevice(&Device{ID: id, Kind: "machine"})
	srv.nodeTunnelClosed(m, now.Add(time.Second))

	if n := countActivityKind(t, sp.db, "node_offline"); n != 0 {
		t.Fatalf("unbound session tail must not record disconnect, got %d rows", n)
	}
	sp.nodes.mu.Lock()
	_, exists := sp.nodes.machines[id]
	sp.nodes.mu.Unlock()
	if exists {
		t.Fatal("unbind must remove node incident state")
	}
}

// holdSQLiteWriteLock opens a second connection and takes the WAL write lock
// with BEGIN IMMEDIATE. The returned release commits/rolls back.
func holdSQLiteWriteLock(t *testing.T, dbPath string) func() {
	t.Helper()
	blocker, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatalf("open blocker db: %v", err)
	}
	conn, err := blocker.Conn(context.Background())
	if err != nil {
		_ = blocker.Close()
		t.Fatalf("blocker conn: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		_ = blocker.Close()
		t.Fatalf("begin immediate: %v", err)
	}
	released := false
	return func() {
		if released {
			return
		}
		released = true
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
		_ = blocker.Close()
	}
}

func waitDBInUse(t *testing.T, sp *Super) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sp.db.Stats().InUse > 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("target goroutine never checked out the DB connection")
}

// assertSuperMuFreeWhileBlocked starts a goroutine that tries to acquire sp.mu
// while the target's SQLite write is blocked by the external write lock.
func assertSuperMuFreeWhileBlocked(t *testing.T, sp *Super) {
	t.Helper()
	waitDBInUse(t, sp)
	time.Sleep(30 * time.Millisecond) // settle into the lock wait
	acquired := make(chan struct{})
	go func() {
		sp.mu.Lock()
		close(acquired)
		sp.mu.Unlock()
	}()
	select {
	case <-acquired:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Super.mu is held while SQLite IO is blocked")
	}
}

// The three assigned call sites must not hold Super.mu across the SQLite
// activity-log write. A blocking external write lock proves the global lock
// stays acquirable while the insert is stuck.
func TestTD1210C10_05_RecordSitesDoNotHoldSuperMuDuringSQLiteIO(t *testing.T) {
	now := c1005FixedTime()

	t.Run("worker_compact", func(t *testing.T) {
		sp := newNodeActivitySuper(t)
		w := &Worker{Name: "w-compact", Kind: "claude", Status: "idle", CreatedBy: "collie", CreatedAt: now.Add(-time.Hour)}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		job := &workerCompactJob{target: w.Name, worker: w, createdAt: w.CreatedAt, topic: "topic"}

		release := holdSQLiteWriteLock(t, filepath.Join(sp.dir, "herd.db"))
		done := make(chan struct{})
		go func() {
			sp.recordWorkerCompactEvent(job, "压缩完成")
			close(done)
		}()
		assertSuperMuFreeWhileBlocked(t, sp)
		release()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("compact event did not finish after lock release")
		}
		if n := countActivityKind(t, sp.db, "worker_compact"); n != 1 {
			t.Fatalf("worker_compact rows = %d, want 1", n)
		}
	})

	t.Run("worker_resume", func(t *testing.T) {
		sp := newNodeActivitySuper(t)
		w := &Worker{
			Name: "w-resume", Kind: "claude", Status: "idle", CreatedBy: "collie",
			CreatedAt: now.Add(-time.Hour), ResumeAt: now.Add(time.Minute), Resumed: 1,
		}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()

		release := holdSQLiteWriteLock(t, filepath.Join(sp.dir, "herd.db"))
		done := make(chan struct{})
		go func() {
			sp.mu.Lock()
			in := sp.announceWorkerStopLocked(w, "api timeout", "summary", 1, false)
			sp.mu.Unlock()
			sp.recordWorkerStopActivity(in)
			close(done)
		}()
		assertSuperMuFreeWhileBlocked(t, sp)
		release()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("resume announcement did not finish after lock release")
		}
		if n := countActivityKind(t, sp.db, "worker_resume"); n != 1 {
			t.Fatalf("worker_resume rows = %d, want 1", n)
		}
	})

	t.Run("auto_approve", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		f.panes[w.PaneID].screen = agyCommandDialog
		sp.st.Settings.AutoApproveCommand = true
		sp.nowFn = func() time.Time { return now }

		release := holdSQLiteWriteLock(t, filepath.Join(sp.dir, "herd.db"))
		done := make(chan struct{})
		go func() {
			sp.workerDialog(context.Background(), w)
			close(done)
		}()
		assertSuperMuFreeWhileBlocked(t, sp)
		release()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("auto-approve flow did not finish after lock release")
		}
		f.mu.Lock()
		keys := append([]string(nil), f.panes[w.PaneID].sentKeys...)
		f.mu.Unlock()
		if strings.Join(keys, ",") != "down,enter" {
			t.Fatalf("auto-approve keys = %v, want [down enter]", keys)
		}
		if n := countActivityKind(t, sp.db, "auto_approve"); n != 1 {
			t.Fatalf("auto_approve rows = %d, want 1", n)
		}
	})
}

// A direct Locked-style call without holding sp.mu (as some existing tests do)
// is pure with respect to the mutex and returns the row for an outside write.
func TestTD1210C10_05_ResumeAnnounceBareCallReturnsActivityForOutsideWrite(t *testing.T) {
	sp := newNodeActivitySuper(t)
	now := c1005FixedTime()
	w := &Worker{
		Name: "w-resume-bare", Kind: "claude", Status: "idle", CreatedBy: "collie",
		CreatedAt: now.Add(-time.Hour), ResumeAt: now.Add(time.Minute), Resumed: 1,
	}
	in := sp.announceWorkerStopLocked(w, "api timeout", "", 1, false)
	if in == nil {
		t.Fatal("retryable stop did not return its activity row")
	}
	if !sp.mu.TryLock() {
		t.Fatal("bare call left Super.mu locked")
	}
	sp.mu.Unlock()
	sp.recordWorkerStopActivity(in)
	if n := countActivityKind(t, sp.db, "worker_resume"); n != 1 {
		t.Fatalf("bare announce worker_resume rows = %d, want 1", n)
	}
}

// Concurrent folds on the same dedup key must serialize atomically, keep a
// single row, increment the fold count, and never downgrade an upgraded marker.
func TestTD1210C10_05_ConcurrentDedupDoesNotDuplicateOrDowngrade(t *testing.T) {
	base := c1005FixedTime()
	sp := newActivityTestSuper(t, base)
	const key = "node-offline:concurrent-box"
	low := "仅留痕（未打断主会话）"
	upgraded := "已升级提示主会话状态条"

	if err := sp.recordActivityLog(ActivityLogInput{
		At: base, Category: "alert", Kind: "node_offline", Severity: "warn",
		Machine: "concurrent-box", Summary: "first", Surfaced: low, DedupKey: key,
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.setActivityLogSurfaced(context.Background(), key, upgraded); err != nil {
		t.Fatal(err)
	}

	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- sp.recordActivityLog(ActivityLogInput{
				At: base.Add(time.Duration(i%4) * time.Second), Category: "alert", Kind: "node_offline",
				Severity: "warn", Machine: "concurrent-box", Summary: "folded", Surfaced: low, DedupKey: key,
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent record: %v", err)
		}
	}

	rows := activityRows(t, sp.db)
	var dedupRows []ActivityLog
	for _, r := range rows {
		if r.DedupKey == key {
			dedupRows = append(dedupRows, r)
		}
	}
	if len(dedupRows) != 1 {
		t.Fatalf("dedup produced %d rows, want exactly 1", len(dedupRows))
	}
	if dedupRows[0].MergedCount != 1+n {
		t.Fatalf("merged_count = %d, want %d", dedupRows[0].MergedCount, 1+n)
	}
	if dedupRows[0].Surfaced != upgraded {
		t.Fatalf("upgraded surfaced marker downgraded to %q", dedupRows[0].Surfaced)
	}
}

func TestTD1210C10_05_RefUpsertDoesNotDowngradeSurfaced(t *testing.T) {
	base := c1005FixedTime()
	sp := newActivityTestSuper(t, base)
	in := ActivityLogInput{
		At: base, Category: "alert", Kind: "res_crit", Severity: "danger", Machine: "hub",
		Summary: "upgraded", Surfaced: "已升级提示主会话状态条", RefID: "resource:incident:critical",
	}
	if err := sp.recordActivityLog(in); err != nil {
		t.Fatal(err)
	}
	in.At, in.Summary, in.Surfaced = base.Add(time.Second), "folded", "仅留痕（未打断主会话）"
	if err := sp.recordActivityLog(in); err != nil {
		t.Fatal(err)
	}
	rows := activityRows(t, sp.db)
	if len(rows) != 1 || rows[0].Summary != "folded" || rows[0].Surfaced != "已升级提示主会话状态条" {
		t.Fatalf("ref_id upsert downgraded or duplicated the alert: %+v", rows)
	}
}

func TestTD1210C10_05_MergeSurfacedLevel(t *testing.T) {
	cases := []struct {
		name, current, next, want string
	}{
		{"low over low", "仅留痕（未打断主会话）", "仅留痕（短断连）", "仅留痕（短断连）"},
		{"low must not downgrade upgraded", "已升级提示主会话状态条", "仅留痕（未打断主会话）", "已升级提示主会话状态条"},
		{"upgraded new wording replaces low", "仅留痕（未打断主会话）", "已升级提示主会话状态条", "已升级提示主会话状态条"},
		{"closed marker follows new event", "主会话状态条已自动收起", "仅留痕（未打断主会话）", "仅留痕（未打断主会话）"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeActivitySurfaced(tc.current, tc.next); got != tc.want {
				t.Fatalf("merge = %q, want %q", got, tc.want)
			}
		})
	}
}

// After the 20s coalescing window, alerts that self-cleared or were muted
// must not be delivered; a still-live alert is delivered.
func TestTD1210C10_05_StaleOrMutedAlertNoticeIsNotSent(t *testing.T) {
	base := c1005FixedTime()

	enqueue := func(sp *Super, tag, text string) {
		sp.mu.Lock()
		sp.notifyBuf = append(sp.notifyBuf, notice{tone: "error", text: text, alertTag: tag})
		sp.notifyAt = time.Now().Add(-time.Minute) // force the pacing window open
		sp.mu.Unlock()
	}

	t.Run("muted node alert", func(t *testing.T) {
		sp := newNodeActivitySuper(t)
		cur := base.Add(122 * time.Second)
		sp.nowFn = func() time.Time { return cur }
		hook, got := webhookSink(t)
		sp.st.Settings.NotifyWebhook = hook

		addNodeWorker(sp, "n-mute", "working", nil)
		sp.nodeConnected("n-mute", "MuteBox", 1, base)
		sp.nodeDisconnected("n-mute", 1, base)
		sp.maybeSurfaceOfflineAlerts(base.Add(121 * time.Second))
		if !sp.muteNodeAlert("n-mute", cur) {
			t.Fatal("mute should succeed")
		}
		enqueue(sp, "node-offline:n-mute", "MuteBox 离线")
		flushTestNotifications(sp)
		if bodies := got(); len(bodies) != 0 {
			t.Fatalf("muted alert must not be sent, got %d webhooks: %v", len(bodies), bodies)
		}
	})

	t.Run("self-cleared guard alert", func(t *testing.T) {
		sp := newNodeActivitySuper(t)
		sp.nowFn = func() time.Time { return base }
		hook, got := webhookSink(t)
		sp.st.Settings.NotifyWebhook = hook

		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked("")
		st.valid, st.level = true, guardLevelCritical
		st.fetchedAt, st.criticalSince = base, base.Add(-2*time.Minute)
		st.alertVisible = true
		sp.resGuard.mu.Unlock()
		if !sp.alertTagStillLive("guard:hub", base) {
			t.Fatal("precondition: local guard alert must be live before recovery")
		}
		// Recovery clears the alert before the 20s buffer drains.
		sp.resGuard.mu.Lock()
		st.valid, st.level, st.alertVisible = false, guardLevelNormal, false
		sp.resGuard.mu.Unlock()
		if sp.alertTagStillLive("guard:hub", base) {
			t.Fatal("precondition: recovered guard alert must no longer be live")
		}

		enqueue(sp, "guard:hub", "hub 资源危险")
		flushTestNotifications(sp)
		if bodies := got(); len(bodies) != 0 {
			t.Fatalf("self-cleared alert must not be sent, got %d: %v", len(bodies), bodies)
		}
	})

	t.Run("recovered then unsurfaced new node incident", func(t *testing.T) {
		sp := newNodeActivitySuper(t)
		cur := base.Add(123 * time.Second)
		sp.nowFn = func() time.Time { return cur }
		hook, got := webhookSink(t)
		sp.st.Settings.NotifyWebhook = hook

		addNodeWorker(sp, "n-flap", "working", nil)
		sp.nodeConnected("n-flap", "FlapBox", 1, base)
		sp.nodeDisconnected("n-flap", 1, base)
		sp.maybeSurfaceOfflineAlerts(base.Add(121 * time.Second))
		sp.nodeConnected("n-flap", "FlapBox", 2, base.Add(122*time.Second))
		sp.mu.Lock()
		for _, w := range sp.st.Workers {
			w.Ended = true
		}
		sp.mu.Unlock()
		sp.nodeDisconnected("n-flap", 2, cur)

		if sp.alertTagStillLive("node-offline:n-flap", cur) {
			t.Fatal("a recovered incident must not borrow the next unsurfaced incident's offline bit")
		}
		flushTestNotifications(sp)
		if bodies := got(); len(bodies) != 0 {
			t.Fatalf("stale incident notice was sent after recovery and re-fire: %v", bodies)
		}
	})

	t.Run("live guard alert delivered", func(t *testing.T) {
		sp := newNodeActivitySuper(t)
		sp.nowFn = func() time.Time { return base }
		hook, got := webhookSink(t)
		sp.st.Settings.NotifyWebhook = hook

		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked("")
		st.valid, st.level = true, guardLevelCritical
		st.fetchedAt, st.criticalSince = base, base.Add(-2*time.Minute)
		st.alertVisible = true
		sp.resGuard.mu.Unlock()

		enqueue(sp, "guard:hub", "hub 资源危险正文")
		flushTestNotifications(sp)
		bodies := got()
		if len(bodies) != 1 || !strings.Contains(bodies[0], "hub 资源危险正文") {
			t.Fatalf("live alert must be sent once, got %v", bodies)
		}
	})
}

// slowProcessInfoDial answers every method through f.handle except
// pane.process_info, which stays unanswered until the call context expires.
func slowProcessInfoDial(f *fakeHerdr) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req struct {
				ID     string         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.NewDecoder(server).Decode(&req); err != nil {
				return
			}
			if req.Method == "pane.process_info" {
				<-ctx.Done()
				return
			}
			resp := map[string]any{"id": req.ID}
			out, herr := f.handle(req.Method, req.Params)
			if herr == errHangUp {
				return
			}
			if herr != nil {
				resp["error"] = herr
			} else {
				resp["result"] = out
			}
			_ = json.NewEncoder(server).Encode(resp)
		}()
		return client, nil
	}
}

// A slow serial RSS probe must consume only its own probe budget; the emergency
// GC keeps an independent fresh context and still hibernates the idle worker.
func TestTD1210C10_05_EmergencyGCNotStarvedBySlowRSS(t *testing.T) {
	oldProbe, oldGC := resourceGuardProbeTimeout, resourceGuardEmergencyGCTimeout
	resourceGuardProbeTimeout = 200 * time.Millisecond
	resourceGuardEmergencyGCTimeout = 5 * time.Second
	t.Cleanup(func() {
		resourceGuardProbeTimeout = oldProbe
		resourceGuardEmergencyGCTimeout = oldGC
	})

	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	base := c1005FixedTime()
	sp.nowFn = func() time.Time { return base }
	sp.s.herdr.local.conn.dial = slowProcessInfoDial(fh)
	sp.resGuard.readHostFn = func() (HostResourceSample, bool) { return memSample(2), true }

	pane := fh.add("ws-gc-starve", "w-gc-starve", "w-gc-starve", "claude", sp.s.home)
	fh.mu.Lock()
	fh.panes[pane].screen = workerIdleScreen("claude")
	fh.panes[pane].sessionPath = true
	fh.panes[pane].log = "/test/sess-gc-starve.jsonl"
	fh.mu.Unlock()
	sp.mu.Lock()
	sp.st.Workers["w-gc-starve"] = &Worker{
		Name: "w-gc-starve", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "idle", CreatedBy: "collie", Session: "sess-gc-starve",
		PaneID: pane, WorkspaceID: "ws-gc-starve", CreatedAt: base.Add(-5 * time.Minute),
	}
	sp.mu.Unlock()

	m := Machine{ID: "", Name: "hub", Local: true, Online: true, Cores: 16}
	answered := map[string]bool{"": true}
	sp.runMachineResourceGuard(context.Background(), m, nil, answered, base)
	parent, cancelParent := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelParent()
	sp.runMachineResourceGuard(parent, m, nil, answered, base.Add(15*time.Second))

	deadline := time.Now().Add(5 * time.Second)
	for {
		sp.mu.Lock()
		w := sp.st.Workers["w-gc-starve"]
		hibernated := w != nil && w.Ended && w.Hibernated && w.PaneID == ""
		sp.mu.Unlock()
		fh.mu.Lock()
		paneClosed := fh.panes[pane] == nil
		fh.mu.Unlock()
		if hibernated && paneClosed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("emergency GC starved: hibernated=%t paneClosed=%t", hibernated, paneClosed)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Equal machine names must resolve by stable kind/id/summary keys so repeated
// full-state broadcasts carry a deterministic order.
func TestTD1210C10_05_SortResourceAlertsDeterministic(t *testing.T) {
	mk := func(id, kind, machine, summary string) resourceAlertView {
		return resourceAlertView{ID: id, Kind: kind, Machine: machine, Summary: summary}
	}
	a := mk("resource:1", "resource_critical", "SameBox", "res")
	b := mk("node:2", "node_offline", "SameBox", "node")
	c := mk("resource:0", "resource_critical", "SameBox", "res")
	d := mk("node:1", "node_offline", "SameBox", "node")

	want := []string{"node:1", "node:2", "resource:0", "resource:1"}
	for trial := 0; trial < 5; trial++ {
		items := []resourceAlertView{b, c, a, d}
		sortResourceAlerts(items)
		got := []string{items[0].ID, items[1].ID, items[2].ID, items[3].ID}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("trial %d order = %v, want %v", trial, got, want)
		}
	}

	// Different machines still sort by name first.
	items := []resourceAlertView{mk("n1", "node_offline", "Zeta", ""), mk("r1", "resource_critical", "Alpha", "")}
	sortResourceAlerts(items)
	if items[0].Machine != "Alpha" || items[1].Machine != "Zeta" {
		t.Fatalf("machine name ordering broken: %+v", items)
	}
}

// The activity-log time-window queries must have supporting indexes and the
// query plans must use them instead of full scans of the JSON payloads.
func TestTD1210C10_05_AtIndexesSupportActivityQueries(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	for _, name := range []string{"idx_triggers_status_source_at", "idx_entries_at"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing", name)
		}
	}

	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 800; i++ {
		at := base.Add(time.Duration(i) * time.Minute).Unix()
		if _, err := db.Exec(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES(?,?,?,?,?,?,?)`,
			fmt.Sprintf("tr-%d", i), i, at, "delivered", "system", "t", `{"text":"x"}`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES(?,?,?,?,?)`,
			fmt.Sprintf("en-%d", i), i, at, "chat:main", `{"role":"user"}`); err != nil {
			t.Fatal(err)
		}
	}

	planContainsIndex := func(query string, args ...any) string {
		rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(detail)
			plan.WriteByte('\n')
		}
		return plan.String()
	}

	trigPlan := planContainsIndex(
		`SELECT data FROM triggers WHERE at>=? AND status='delivered' AND source='system'`,
		base.Add(400*time.Minute).Unix())
	if !strings.Contains(trigPlan, "idx_triggers_status_source_at") {
		t.Fatalf("triggers query did not use idx_triggers_status_source_at:\n%s", trigPlan)
	}
	entryPlan := planContainsIndex(
		`SELECT data FROM entries WHERE at>=? AND at<=?`,
		base.Add(100*time.Minute).Unix(), base.Add(700*time.Minute).Unix())
	if !strings.Contains(entryPlan, "idx_entries_at") {
		t.Fatalf("entries query did not use idx_entries_at:\n%s", entryPlan)
	}
}
