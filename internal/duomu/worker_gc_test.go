package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkerGCManagedEligibility(t *testing.T) {
	if normalizeWorkerCreatedBy("router") != routerName || normalizeWorkerCreatedBy("COLLIE") != routerName {
		t.Fatal("router/collie aliases should normalize to collie")
	}
	if normalizeWorkerCreatedBy("cli") != "cli" {
		t.Fatal("cli should stay cli")
	}
	if !isManagedWorker(&Worker{Name: "w1", CreatedBy: "collie"}) {
		t.Fatal("collie-created worker should be managed")
	}
	if !isManagedWorker(&Worker{Name: "w2", CreatedBy: "router"}) {
		t.Fatal("router-created worker should be managed")
	}
	if isManagedWorker(&Worker{Name: routerName, CreatedBy: "collie"}) {
		t.Fatal("router itself must never be managed")
	}
	if isManagedWorker(&Worker{Name: "w-bot", CreatedBy: "collie", Conv: "feishu:chat-1"}) {
		t.Fatal("conversation bot worker must be exempt")
	}
	if isManagedWorker(&Worker{Name: "w-manual", CreatedBy: "cli"}) {
		t.Fatal("manual cli worker must be exempt")
	}
}

func TestWorkerGCLosslessHibernationAndSafetyVetoes(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	addIdleWorker := func(name, session, by string, age time.Duration, screen string) (pane, ws string) {
		ws = "ws-" + name
		pane = fh.add(ws, name, name, "claude", sp.s.home)
		fh.mu.Lock()
		fh.panes[pane].screen = screen
		if session != "" {
			fh.panes[pane].sessionPath = true
			fh.panes[pane].log = "/test/" + session + ".jsonl"
		}
		fh.mu.Unlock()
		sp.mu.Lock()
		sp.st.Workers[name] = &Worker{
			Name: name, Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
			Status: "idle", CreatedBy: by, Session: session,
			PaneID: pane, WorkspaceID: ws, CreatedAt: now.Add(-age),
		}
		th := sp.threadLocked(mainThread)
		th.Subscribers = append(th.Subscribers, name)
		sp.mu.Unlock()
		return pane, ws
	}

	idleScreen := workerIdleScreen("claude")

	// Eligible worker: idle 150m, has session, managed by collie.
	pOk, _ := addIdleWorker("w-hibernate", "sess-ok-1", "collie", 150*time.Minute, idleScreen)
	sp.mu.Lock()
	sp.subscribeWorkerLocked(sp.threadLocked(extThreadPrefix+"chat:gc-fixture"), "w-hibernate")
	sp.mu.Unlock()
	// Veto 1: empty session -> strictly lossless, must NOT be hibernated.
	pNoSess, _ := addIdleWorker("w-nosess", "", "collie", 150*time.Minute, idleScreen)
	// Veto 2: manual/cli worker -> exempt.
	pManual, _ := addIdleWorker("w-manual", "sess-man", "cli", 150*time.Minute, idleScreen)
	// Veto 3: split pane in same workspace -> must NOT close shared workspace.
	pSplit, wsSplit := addIdleWorker("w-split", "sess-split", "collie", 150*time.Minute, idleScreen)
	fh.add(wsSplit, "extra-pane", "extra", "claude", sp.s.home)
	// Veto 4: dialog / confirmation prompt on screen -> must NOT hibernate.
	pAsk, _ := addIdleWorker("w-ask", "sess-ask", "collie", 150*time.Minute, "Do you want to proceed?\n❯ 1. Yes\n  2. No\n")
	// Veto 5: recent worker (30m < 120m default) -> must NOT hibernate yet.
	pFresh, _ := addIdleWorker("w-fresh", "sess-fresh", "collie", 30*time.Minute, idleScreen)

	n := sp.runWorkerGC(context.Background(), nil, nil, now, workerGCOpts{reason: "idle"})
	if n != 1 {
		t.Fatalf("hibernated count = %d, want 1", n)
	}

	sp.mu.Lock()
	wOk := sp.st.Workers["w-hibernate"]
	if !wOk.Ended || !wOk.Hibernated || wOk.Stopped || wOk.Session != "sess-ok-1" || wOk.PaneID != "" {
		t.Fatalf("w-hibernate state mismatch: %+v", wOk)
	}
	for _, keep := range []string{"w-nosess", "w-manual", "w-split", "w-ask", "w-fresh"} {
		w := sp.st.Workers[keep]
		if w.Ended || w.Hibernated || w.PaneID == "" {
			t.Fatalf("vetoed worker %s was unexpectedly hibernated: %+v", keep, w)
		}
	}
	sp.mu.Unlock()
	state, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := state.Workers["w-hibernate"]
	if reloaded == nil || !reloaded.Hibernated || !reloaded.SearchExcluded || !state.ExcludedSessions[sessionKey("", "claude", "sess-ok-1")] {
		t.Fatal("hibernation and search exclusion must survive reload")
	}
	for _, th := range state.Threads {
		if slices.Contains(th.Subscribers, "w-hibernate") {
			t.Fatal("hibernated worker still subscribed after reload")
		}
	}
	// Hibernation must stay silent in chat:main (no noisy stop banner).
	if strings.Contains(chatEvents(sp), "w-hibernate") {
		t.Fatalf("hibernation should be silent in chat:main: %s", chatEvents(sp))
	}

	fh.mu.Lock()
	if fh.panes[pOk] != nil {
		t.Fatal("hibernated worker pane was not closed")
	}
	for _, p := range []string{pNoSess, pManual, pSplit, pAsk, pFresh} {
		if fh.panes[p] == nil {
			t.Fatalf("vetoed pane %s was closed", p)
		}
	}
	fh.mu.Unlock()

	// Resume from hibernated worker preserves session ID.
	rf, err := sp.resumeFrom("w-hibernate")
	if err != nil || rf.Session != "sess-ok-1" {
		t.Fatalf("resumeFrom = (%+v, %v), want session sess-ok-1", rf, err)
	}
}

func TestWorkerGCEmergencyAndDisableSetting(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	for i, age := range []time.Duration{5 * time.Minute, 4 * time.Minute, 3 * time.Minute} {
		name := "w-em-" + string(rune('a'+i))
		pane := fh.add("ws-"+name, name, name, "claude", sp.s.home)
		fh.mu.Lock()
		fh.panes[pane].screen = workerIdleScreen("claude")
		fh.panes[pane].sessionPath = true
		fh.panes[pane].log = "/test/sess-" + name + ".jsonl"
		fh.mu.Unlock()
		sp.mu.Lock()
		sp.st.Workers[name] = &Worker{
			Name: name, Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
			Status: "idle", CreatedBy: "collie", Session: "sess-" + name,
			PaneID: pane, WorkspaceID: "ws-" + name, CreatedAt: now.Add(-age),
		}
		sp.mu.Unlock()
	}

	// WorkerIdleGCMinutes = -1 disables even emergency GC.
	sp.mu.Lock()
	sp.st.Settings.WorkerIdleGCMinutes = -1
	sp.mu.Unlock()
	if n := sp.runWorkerGC(context.Background(), nil, nil, now, workerGCOpts{
		emergency: true, idleLimit: guardWarnIdleLimit, reason: "mem-warning",
	}); n != 0 {
		t.Fatalf("disabled GC hibernated %d workers, want 0", n)
	}

	// Re-enable: emergency GC with 2m idle limit hibernates all 3 (bypasses routine max-2 cap).
	sp.mu.Lock()
	sp.st.Settings.WorkerIdleGCMinutes = 0
	sp.mu.Unlock()
	if n := sp.runWorkerGC(context.Background(), nil, nil, now, workerGCOpts{
		emergency: true, idleLimit: guardWarnIdleLimit, reason: "mem-warning",
	}); n != 3 {
		t.Fatalf("emergency GC hibernated %d workers, want 3", n)
	}
}

func TestWorkerGCHibernationRejectsSendDuringPaneClose(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	pane := fh.add("ws-close-race", "w-race", "w-race", "claude", sp.s.home)
	fh.mu.Lock()
	fh.panes[pane].screen = workerIdleScreen("claude")
	fh.panes[pane].sessionPath = true
	fh.panes[pane].log = "/test/sess-race.jsonl"
	fh.mu.Unlock()

	sp.mu.Lock()
	sp.st.Workers["w-race"] = &Worker{
		Name: "w-race", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "idle", CreatedBy: "collie", Session: "sess-race",
		PaneID: pane, WorkspaceID: "ws-close-race", CreatedAt: now.Add(-150 * time.Minute),
	}
	sp.mu.Unlock()

	var sendStatus int
	fh.beforeClose = func() {
		req := httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"w-race","text":"late task"}`))
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, req)
		sendStatus = rec.Code
	}

	n := sp.runWorkerGC(context.Background(), nil, nil, now, workerGCOpts{reason: "idle"})
	if n != 1 {
		t.Fatalf("hibernated = %d, want 1", n)
	}
	if sendStatus != http.StatusConflict {
		t.Fatalf("P1 regression: superSend during pane.close returned %d, want 409 Conflict", sendStatus)
	}
	sp.mu.Lock()
	queued := sp.workerHasPendingTriggerLocked("w-race")
	sp.mu.Unlock()
	if queued {
		t.Fatal("P1 regression: late send was queued onto a hibernating worker")
	}
}
