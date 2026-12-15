package duomu

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWorkerBusySinceLifecycle(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	t0 := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	t2 := t0.Add(5 * time.Minute)
	t3 := t0.Add(8 * time.Minute)
	t4 := t0.Add(10 * time.Minute)
	t5 := t0.Add(12 * time.Minute)

	w := &Worker{
		Name:      "timer-w",
		Kind:      "codex",
		Thread:    mainThread,
		PaneID:    "w1:p1",
		CreatedAt: t0,
		Status:    "idle",
		Topic:     "计时验证",
	}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	settled := map[string]*Worker{w.Name: w}
	answered := map[string]bool{"": true}
	unconfirmed := map[string]bool{}
	away := map[string]bool{}

	// 1. idle -> working sets BusySince = t1.
	sp.tickWorkersLocked(t1, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, unconfirmed, away)
	if !w.BusySince.Equal(t1) {
		t.Fatalf("after idle->working: BusySince = %v, want %v", w.BusySince, t1)
	}

	// 2. working -> compacting -> working preserves BusySince = t1.
	sp.tickWorkersLocked(t2, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: compacting},
	}, answered, unconfirmed, away)
	if !w.BusySince.Equal(t1) {
		t.Fatalf("during compacting: BusySince = %v, want %v", w.BusySince, t1)
	}
	sp.tickWorkersLocked(t2.Add(time.Minute), false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, unconfirmed, away)
	if !w.BusySince.Equal(t1) {
		t.Fatalf("after compacting->working: BusySince = %v, want %v", w.BusySince, t1)
	}

	// 3. working -> blocked (quiet ask) preserves BusySince; surfacing clears it.
	askEntry := &Entry{
		ID:     "e-ask",
		Role:   "event",
		Thread: mainThread,
		At:     t3,
		Ref:    w.Name,
		Ask:    &DialogAsk{Pane: "w1:p1", GraceUntil: t3.Add(30 * time.Second)},
	}
	sp.st.Entries = append(sp.st.Entries, askEntry)
	sp.tickWorkersLocked(t3, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "blocked"},
	}, answered, unconfirmed, away)
	if !w.BusySince.Equal(t1) {
		t.Fatalf("during quiet_ask blocked: BusySince = %v, want %v", w.BusySince, t1)
	}
	sp.surfaceWorkerAskLocked(w, askEntry, t3.Add(time.Minute))
	if !w.BusySince.IsZero() {
		t.Fatalf("after surfacing ask: BusySince = %v, want zero", w.BusySince)
	}

	// 4. Returning to working starts a fresh round at t4.
	sp.tickWorkersLocked(t4, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, unconfirmed, away)
	if !w.BusySince.Equal(t4) {
		t.Fatalf("after blocked->working: BusySince = %v, want %v", w.BusySince, t4)
	}

	// 5. idle clears BusySince; idle -> compacting -> idle clears BusySince too.
	sp.tickWorkersLocked(t5, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "idle"},
	}, answered, unconfirmed, away)
	if !w.BusySince.IsZero() {
		t.Fatalf("after working->idle: BusySince = %v, want zero", w.BusySince)
	}
	sp.tickWorkersLocked(t5.Add(time.Minute), false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: compacting},
	}, answered, unconfirmed, away)
	if !w.BusySince.Equal(t5.Add(time.Minute)) {
		t.Fatalf("during idle->compacting: BusySince = %v, want %v", w.BusySince, t5.Add(time.Minute))
	}
	sp.tickWorkersLocked(t5.Add(2*time.Minute), false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "idle"},
	}, answered, unconfirmed, away)
	if !w.BusySince.IsZero() {
		t.Fatalf("after compacting->idle: BusySince = %v, want zero", w.BusySince)
	}

	// 6. markEnded clears BusySince; pane restoration into working sets fresh BusySince.
	w.Status = "working"
	w.BusySince = t4
	w.markEnded(t5)
	w.Status = "gone"
	if !w.BusySince.IsZero() {
		t.Fatalf("after markEnded: BusySince = %v, want zero", w.BusySince)
	}
	tRestore := t5.Add(5 * time.Minute)
	sp.tickWorkersLocked(tRestore, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, unconfirmed, away)
	if w.Ended || !w.BusySince.Equal(tRestore) {
		t.Fatalf("after restore->working: ended=%v BusySince=%v, want false %v", w.Ended, w.BusySince, tRestore)
	}
	sp.mu.Unlock()
}

func TestWorkerSummaryAndTopicViewBusySince(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	t0 := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	tEarly := t0.Add(20 * time.Minute)
	tLater := t0.Add(35 * time.Minute)
	tLegacy := t0.Add(15 * time.Minute)

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "多工人话题", Text: "执行中", At: t0},
		{ID: "e2", Role: "collie", Thread: mainThread, Topic: "纯空闲话题", Text: "空闲", At: t0},
		{ID: "e3", Role: "collie", Thread: mainThread, Topic: "旧工人话题", Text: "兼容", At: t0},
		{ID: "e4", Role: "collie", Thread: mainThread, Topic: "已完成话题", Text: "结束", At: t0},
	}
	sp.st.Workers = map[string]*Worker{
		"w-idle-old": {
			Name: "w-idle-old", Kind: "codex", Thread: mainThread, Topic: "多工人话题",
			Status: "idle", CreatedAt: t0, BusySince: t0, // stale BusySince must be ignored for idle
		},
		"w-work-early": {
			Name: "w-work-early", Kind: "codex", Thread: mainThread, Topic: "多工人话题",
			Status: "working", CreatedAt: t0.Add(5 * time.Minute), BusySince: tEarly,
		},
		"w-work-later": {
			Name: "w-work-later", Kind: "claude", Thread: mainThread, Topic: "多工人话题",
			Status: "working", CreatedAt: t0.Add(10 * time.Minute), BusySince: tLater,
		},
		"w-idle-only": {
			Name: "w-idle-only", Kind: "codex", Thread: mainThread, Topic: "纯空闲话题",
			Status: "idle", CreatedAt: t0,
		},
		"w-legacy": {
			Name: "w-legacy", Kind: "codex", Thread: mainThread, Topic: "旧工人话题",
			Status: "working", CreatedAt: tLegacy, // BusySince omitted: falls back to CreatedAt
		},
		"w-done": {
			Name: "w-done", Kind: "codex", Thread: mainThread, Topic: "已完成话题",
			Status: "done", Ended: true, CreatedAt: t0, EndedAt: tLater, BusySince: tEarly,
		},
	}

	// Verify snapshotWorkersLocked & workerSummary JSON.
	snaps := sp.snapshotWorkersLocked(tLater.Add(time.Minute), false)
	summaries := summarizeWorkers(snaps, nil)
	byWorker := map[string]workerSummary{}
	for _, s := range summaries {
		byWorker[s.Name] = s
	}
	if !byWorker["w-work-early"].BusySince.Equal(tEarly) {
		t.Fatalf("w-work-early summary BusySince = %v, want %v", byWorker["w-work-early"].BusySince, tEarly)
	}
	if !byWorker["w-idle-old"].BusySince.IsZero() {
		t.Fatalf("w-idle-old summary BusySince = %v, want zero", byWorker["w-idle-old"].BusySince)
	}
	rawIdle, err := json.Marshal(byWorker["w-idle-old"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawIdle), "busy_since") {
		t.Fatalf("idle worker summary should omit busy_since: %s", rawIdle)
	}

	// Verify topicViewsLocked aggregation.
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	byTopic := map[string]topicView{}
	for _, v := range views {
		byTopic[v.Name] = v
	}
	if !byTopic["多工人话题"].BusySince.Equal(tEarly) {
		t.Fatalf("多工人话题 BusySince = %v, want earliest active %v", byTopic["多工人话题"].BusySince, tEarly)
	}
	if !byTopic["纯空闲话题"].BusySince.IsZero() {
		t.Fatalf("纯空闲话题 BusySince = %v, want zero", byTopic["纯空闲话题"].BusySince)
	}
	if !byTopic["旧工人话题"].BusySince.Equal(tLegacy) {
		t.Fatalf("旧工人话题 BusySince = %v, want legacy CreatedAt fallback %v", byTopic["旧工人话题"].BusySince, tLegacy)
	}
	if !byTopic["已完成话题"].BusySince.IsZero() {
		t.Fatalf("已完成话题 BusySince = %v, want zero", byTopic["已完成话题"].BusySince)
	}
	rawIdleTopic, err := json.Marshal(byTopic["纯空闲话题"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawIdleTopic), "busy_since") {
		t.Fatalf("idle-only topic view should omit busy_since: %s", rawIdleTopic)
	}
	if byTopic["多工人话题"].BusySinceFallback {
		t.Fatalf("多工人话题 BusySinceFallback = true, want false")
	}
	if !byTopic["旧工人话题"].BusySinceFallback {
		t.Fatalf("旧工人话题 BusySinceFallback = false, want true")
	}
}

func TestIdleWorkerCompactingExposesBusySince(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	t0 := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	tCompact := t0.Add(10 * time.Minute)
	tDone := t0.Add(12 * time.Minute)

	w := &Worker{
		Name:      "compact-w",
		Kind:      "codex",
		Thread:    mainThread,
		PaneID:    "w1:p1",
		CreatedAt: t0,
		Status:    "idle",
		Topic:     "压缩话题",
	}
	sp.mu.Lock()
	sp.st.Entries = []*Entry{{ID: "e1", Role: "collie", Thread: mainThread, Topic: "压缩话题", Text: "空闲", At: t0}}
	sp.st.Workers[w.Name] = w
	settled := map[string]*Worker{w.Name: w}
	answered := map[string]bool{"": true}

	// idle -> compacting keeps persisted w.Status == "idle", sets BusySince = tCompact,
	// and exposes status="compacting" + busy_since in snapshot and topicView.
	sp.tickWorkersLocked(tCompact, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if w.Status != "idle" {
		t.Fatalf("persisted Status = %q, want idle", w.Status)
	}
	snaps := summarizeWorkers(sp.snapshotWorkersLocked(tCompact.Add(time.Second), false), nil)
	if len(snaps) != 1 || snaps[0].Status != compacting || !snaps[0].BusySince.Equal(tCompact) {
		t.Fatalf("compacting snapshot = %+v, want status=compacting busy_since=%v", snaps, tCompact)
	}
	views := sp.topicViewsLocked(nil)
	if len(views) != 1 || !views[0].BusySince.Equal(tCompact) || views[0].BusySinceFallback {
		t.Fatalf("compacting topicView = %+v, want busy_since=%v fallback=false", views, tCompact)
	}

	// compacting -> idle clears compacting flag and BusySince in snapshot and topicView.
	sp.tickWorkersLocked(tDone, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "idle"},
	}, answered, map[string]bool{}, map[string]bool{})
	snapsAfter := summarizeWorkers(sp.snapshotWorkersLocked(tDone.Add(time.Second), false), nil)
	if len(snapsAfter) != 1 || snapsAfter[0].Status != "idle" || !snapsAfter[0].BusySince.IsZero() {
		t.Fatalf("after compacting snapshot = %+v, want status=idle zero busy_since", snapsAfter)
	}
	viewsAfter := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if len(viewsAfter) != 1 || !viewsAfter[0].BusySince.IsZero() {
		t.Fatalf("after compacting topicView = %+v, want zero busy_since", viewsAfter)
	}
}

func TestLegacyWorkerCompactingAndStartingPreserveFallback(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	t0 := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	tCompact := t0.Add(time.Hour)
	tResume := t0.Add(62 * time.Minute)
	tIdle := t0.Add(65 * time.Minute)
	tNext := t0.Add(70 * time.Minute)

	w := &Worker{
		Name:      "legacy-w",
		Kind:      "codex",
		Thread:    mainThread,
		PaneID:    "w1:p1",
		CreatedAt: t0,
		Status:    "working", // pre-upgrade worker: BusySince is zero
		Topic:     "旧工压缩",
	}
	sp.mu.Lock()
	sp.st.Entries = []*Entry{{ID: "e1", Role: "collie", Thread: mainThread, Topic: "旧工压缩", Text: "旧轮", At: t0}}
	sp.st.Workers[w.Name] = w
	settled := map[string]*Worker{w.Name: w}
	answered := map[string]bool{"": true}

	// Entering compacting mid-round must NOT jump BusySince to tCompact.
	sp.tickWorkersLocked(tCompact, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if !w.BusySince.IsZero() {
		t.Fatalf("legacy working->compacting set BusySince = %v, want zero (keep CreatedAt fallback)", w.BusySince)
	}
	views := sp.topicViewsLocked(nil)
	if len(views) != 1 || !views[0].BusySince.Equal(t0) || !views[0].BusySinceFallback {
		t.Fatalf("legacy compacting topicView = %+v, want CreatedAt %v with fallback=true", views, t0)
	}

	// Returning to working keeps fallback; ending and starting a new round switches to exact BusySince.
	sp.tickWorkersLocked(tResume, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	if !w.BusySince.IsZero() {
		t.Fatalf("legacy compacting->working set BusySince = %v, want zero", w.BusySince)
	}
	sp.tickWorkersLocked(tIdle, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "idle"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.tickWorkersLocked(tNext, false, settled, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	viewsNext := sp.topicViewsLocked(nil)
	if len(viewsNext) != 1 || !viewsNext[0].BusySince.Equal(tNext) || viewsNext[0].BusySinceFallback {
		t.Fatalf("new round topicView = %+v, want exact %v fallback=false", viewsNext, tNext)
	}

	// Legacy starting worker (zero BusySince) transitioning to working preserves zero (CreatedAt fallback).
	wStart := &Worker{Name: "legacy-start", Kind: "codex", Thread: mainThread, PaneID: "w2:p1", CreatedAt: t0, Status: "starting"}
	sp.st.Workers[wStart.Name] = wStart
	sp.tickWorkersLocked(tNext, false, map[string]*Worker{wStart.Name: wStart}, map[string]liveAgent{
		wStart.Name: {Pane: "w2:p1", Kind: "codex", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.mu.Unlock()
	if !wStart.BusySince.IsZero() {
		t.Fatalf("legacy starting->working set BusySince = %v, want zero", wStart.BusySince)
	}
}

func TestDialogQuietVsExplicitBusySinceBoundary(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	t0 := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	t2 := t0.Add(5 * time.Minute)
	t3 := t0.Add(15 * time.Minute)

	// Subcase A: quiet ask answered by Collie preserves original BusySince t1.
	wQuiet := &Worker{Name: "w-quiet", Kind: "codex", Thread: mainThread, PaneID: "w1:p1", CreatedAt: t0, Status: "working", BusySince: t1}
	sp.mu.Lock()
	sp.st.Workers[wQuiet.Name] = wQuiet
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: "e-q", Role: "event", Thread: mainThread, At: t2, Ref: wQuiet.Name,
		Ask: &DialogAsk{Pane: "w1:p1", GraceUntil: t2.Add(bypassDialogGrace)},
	})
	settled := map[string]*Worker{wQuiet.Name: wQuiet}
	answered := map[string]bool{"": true}
	sp.tickWorkersLocked(t2, false, settled, map[string]liveAgent{
		wQuiet.Name: {Pane: "w1:p1", Kind: "codex", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.noteAnsweredLocked(wQuiet, true)
	// Next tick resumes working: BusySince must stay t1 (not reset to t3).
	sp.tickWorkersLocked(t3, false, settled, map[string]liveAgent{
		wQuiet.Name: {Pane: "w1:p1", Kind: "codex", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.mu.Unlock()
	if !wQuiet.BusySince.Equal(t1) {
		t.Fatalf("quiet auto-answer reset BusySince to %v, want preserved %v", wQuiet.BusySince, t1)
	}

	// Subcase B: bypass-permission worker hits non-routine dialog (grace=0 in workerSettled),
	// then human answers directly in terminal: human wait must NOT be counted in BusySince.
	cwd := t.TempDir()
	paneID := fh.add("w2", "work", "w-explicit", "claude", cwd)
	fh.mu.Lock()
	fh.panes[paneID].screen = "Allow running rm -rf /tmp/demo?\n❯ 1. Yes\n  2. No\nEnter to confirm, Esc to cancel"
	fh.mu.Unlock()
	wExplicit := &Worker{Name: "w-explicit", Kind: "claude", Thread: mainThread, PaneID: paneID, Cwd: cwd, CreatedAt: t0, Status: "working", BusySince: t1}
	sp.mu.Lock()
	sp.st.Workers[wExplicit.Name] = wExplicit
	settledEx := map[string]*Worker{wExplicit.Name: wExplicit}
	sp.tickWorkersLocked(t2, false, settledEx, map[string]liveAgent{
		wExplicit.Name: {Pane: paneID, Kind: "claude", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wExplicit.BusySince.Equal(t1) {
		sp.mu.Unlock()
		t.Fatalf("bypass worker entering blocked before dialog parse cleared BusySince = %v, want provisional %v", wExplicit.BusySince, t1)
	}
	sp.mu.Unlock()

	// workerSettled reads the non-routine dialog and registers a zero-grace ask.
	sp.workerSettled(t.Context(), wExplicit, true)

	sp.mu.Lock()
	if !wExplicit.BusySince.IsZero() {
		sp.mu.Unlock()
		t.Fatalf("non-routine dialog with grace=0 kept BusySince = %v, want zero", wExplicit.BusySince)
	}
	// Human answers directly in terminal; next tick sees working at t3 -> fresh round at t3.
	sp.tickWorkersLocked(t3, false, settledEx, map[string]liveAgent{
		wExplicit.Name: {Pane: paneID, Kind: "claude", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotBusy := wExplicit.BusySince
	sp.mu.Unlock()
	if !gotBusy.Equal(t3) {
		t.Fatalf("after terminal answer on explicit dialog, BusySince = %v, want fresh %v", gotBusy, t3)
	}
}

func TestHumanPausedResumeUnregisteredAskAndCompactingFirst(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	t0 := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	t2 := t0.Add(5 * time.Minute)
	t3 := t0.Add(15 * time.Minute)
	tCompact := t0.Add(16 * time.Minute)
	tCompactMid := tCompact.Add(15 * time.Second)
	tWorkAfterCompact := tCompact.Add(30 * time.Second)
	answered := map[string]bool{"": true}

	// Subcase A: ordinary-permission worker becomes blocked, menu read never registered an ask
	// (lastAskLocked == nil), user confirms in terminal -> must start fresh at t3, not zero.
	wUnreg := &Worker{Name: "w-unreg", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", AskPermissions: true, CreatedAt: t0, Status: "working", BusySince: t1}
	sp.mu.Lock()
	sp.st.Workers[wUnreg.Name] = wUnreg
	settledA := map[string]*Worker{wUnreg.Name: wUnreg}
	sp.tickWorkersLocked(t2, false, settledA, map[string]liveAgent{
		wUnreg.Name: {Pane: "w1:p1", Kind: "claude", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wUnreg.BusySince.IsZero() {
		sp.mu.Unlock()
		t.Fatalf("ask-permissions blocked worker kept BusySince = %v, want zero", wUnreg.BusySince)
	}
	if sp.lastAskLocked("w1:p1") != nil {
		sp.mu.Unlock()
		t.Fatal("precondition failed: expected unregistered ask")
	}
	sp.tickWorkersLocked(t3, false, settledA, map[string]liveAgent{
		wUnreg.Name: {Pane: "w1:p1", Kind: "claude", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotA := wUnreg.BusySince
	sp.mu.Unlock()
	if !gotA.Equal(t3) {
		t.Fatalf("unregistered-ask resume BusySince = %v, want fresh %v", gotA, t3)
	}

	// Subcase B: registered explicit ask -> user confirms -> enters compacting for 30s -> working.
	// Compaction start tCompact must be preserved when transitioning to working (no 30s loss).
	wComp := &Worker{Name: "w-comp-after-ask", Kind: "codex", Thread: mainThread, PaneID: "w2:p1", AskPermissions: true, CreatedAt: t0, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[wComp.Name] = wComp
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: "e-exp", Role: "event", Thread: mainThread, At: t2, Ref: wComp.Name,
		Ask: &DialogAsk{Pane: "w2:p1"},
	})
	settledB := map[string]*Worker{wComp.Name: wComp}
	sp.tickWorkersLocked(tCompact, false, settledB, map[string]liveAgent{
		wComp.Name: {Pane: "w2:p1", Kind: "codex", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wComp.BusySince.Equal(tCompact) {
		sp.mu.Unlock()
		t.Fatalf("first compacting tick after human pause BusySince = %v, want %v", wComp.BusySince, tCompact)
	}
	// Second compacting tick 15s later must not overwrite tCompact.
	sp.tickWorkersLocked(tCompactMid, false, settledB, map[string]liveAgent{
		wComp.Name: {Pane: "w2:p1", Kind: "codex", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wComp.BusySince.Equal(tCompact) {
		sp.mu.Unlock()
		t.Fatalf("second compacting tick overwrote BusySince = %v, want %v", wComp.BusySince, tCompact)
	}
	// Transition to working 30s after compacting began: keep tCompact, settle ask.
	sp.tickWorkersLocked(tWorkAfterCompact, false, settledB, map[string]liveAgent{
		wComp.Name: {Pane: "w2:p1", Kind: "codex", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotB := wComp.BusySince
	sp.mu.Unlock()
	if !gotB.Equal(tCompact) {
		t.Fatalf("compacting->working after explicit ask reset BusySince = %v, want preserved %v", gotB, tCompact)
	}

	// Subcase C: explicit blocked -> compacting -> explicit blocked again clears BusySince.
	wReblock := &Worker{Name: "w-reblock", Kind: "claude", Thread: mainThread, PaneID: "w3:p1", AskPermissions: true, CreatedAt: t0, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[wReblock.Name] = wReblock
	settledC := map[string]*Worker{wReblock.Name: wReblock}
	sp.tickWorkersLocked(tCompact, false, settledC, map[string]liveAgent{
		wReblock.Name: {Pane: "w3:p1", Kind: "claude", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wReblock.BusySince.Equal(tCompact) {
		sp.mu.Unlock()
		t.Fatalf("reblock compacting start BusySince = %v, want %v", wReblock.BusySince, tCompact)
	}
	sp.tickWorkersLocked(tCompactMid, false, settledC, map[string]liveAgent{
		wReblock.Name: {Pane: "w3:p1", Kind: "claude", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotC := wReblock.BusySince
	sp.mu.Unlock()
	if !gotC.IsZero() {
		t.Fatalf("compacting->explicit blocked kept BusySince = %v, want zero", gotC)
	}
}

func TestQuietResumeCompactingBriefIdlePreservesBusySince(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	t0 := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	tStart := t0.Add(time.Minute)
	tAns := tStart.Add(2 * time.Minute)
	tCompact := tAns.Add(100 * time.Millisecond)
	tBriefIdle := tAns.Add(1600 * time.Millisecond)
	tResume := tAns.Add(3100 * time.Millisecond)
	tLateIdle := tAns.Add(dialogRedraw + 500*time.Millisecond)
	tFreshWork := tLateIdle.Add(time.Second)
	answered := map[string]bool{"": true}

	// Subcase A: quiet auto-answer -> compacting (+100ms) -> brief idle (+1.6s, < dialogRedraw)
	// -> working (+3.1s) must preserve the original round start tStart.
	w := &Worker{Name: "w-quiet-compact", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", CreatedAt: t0, Status: "working", BusySince: tStart}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: "e-q-compact", Role: "event", Thread: mainThread, At: tAns, Ref: w.Name,
		Ask: &DialogAsk{Pane: "w1:p1", GraceUntil: tAns.Add(bypassDialogGrace)},
	})
	settledA := map[string]*Worker{w.Name: w}
	sp.tickWorkersLocked(tAns, false, settledA, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "claude", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.noteAnsweredLocked(w, true)
	sp.lastAnswer[w.PaneID] = tAns
	sp.tickWorkersLocked(tCompact, false, settledA, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "claude", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if !w.BusySince.Equal(tStart) {
		sp.mu.Unlock()
		t.Fatalf("during compacting after quiet answer: BusySince = %v, want %v", w.BusySince, tStart)
	}
	sp.tickWorkersLocked(tBriefIdle, false, settledA, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "claude", Status: "idle"},
	}, answered, map[string]bool{}, map[string]bool{})
	if !w.BusySince.Equal(tStart) {
		sp.mu.Unlock()
		t.Fatalf("during brief idle redraw after compacting: BusySince = %v, want %v", w.BusySince, tStart)
	}
	sp.tickWorkersLocked(tResume, false, settledA, map[string]liveAgent{
		w.Name: {Pane: "w1:p1", Kind: "claude", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotA := w.BusySince
	phaseA := w.busyPhase
	sp.mu.Unlock()
	if !gotA.Equal(tStart) || phaseA != busyPhaseNone {
		t.Fatalf("after quiet->compacting->brief idle->working: BusySince=%v phase=%d, want %v %d", gotA, phaseA, tStart, busyPhaseNone)
	}

	// Subcase B: quiet auto-answer -> compacting -> idle past dialogRedraw clears BusySince
	// so a later working turn starts fresh.
	wLate := &Worker{Name: "w-quiet-late-idle", Kind: "claude", Thread: mainThread, PaneID: "w2:p1", CreatedAt: t0, Status: "working", BusySince: tStart}
	sp.mu.Lock()
	sp.st.Workers[wLate.Name] = wLate
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: "e-q-late", Role: "event", Thread: mainThread, At: tAns, Ref: wLate.Name,
		Ask: &DialogAsk{Pane: "w2:p1", GraceUntil: tAns.Add(bypassDialogGrace)},
	})
	settledB := map[string]*Worker{wLate.Name: wLate}
	sp.tickWorkersLocked(tAns, false, settledB, map[string]liveAgent{
		wLate.Name: {Pane: "w2:p1", Kind: "claude", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.noteAnsweredLocked(wLate, true)
	sp.lastAnswer[wLate.PaneID] = tAns
	sp.tickWorkersLocked(tCompact, false, settledB, map[string]liveAgent{
		wLate.Name: {Pane: "w2:p1", Kind: "claude", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.tickWorkersLocked(tLateIdle, false, settledB, map[string]liveAgent{
		wLate.Name: {Pane: "w2:p1", Kind: "claude", Status: "idle"},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wLate.BusySince.IsZero() || wLate.busyPhase != busyPhaseNone {
		sp.mu.Unlock()
		t.Fatalf("idle past dialogRedraw kept BusySince=%v phase=%d, want zero %d", wLate.BusySince, wLate.busyPhase, busyPhaseNone)
	}
	sp.tickWorkersLocked(tFreshWork, false, settledB, map[string]liveAgent{
		wLate.Name: {Pane: "w2:p1", Kind: "claude", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotB := wLate.BusySince
	sp.mu.Unlock()
	if !gotB.Equal(tFreshWork) {
		t.Fatalf("working after genuine idle: BusySince=%v, want fresh %v", gotB, tFreshWork)
	}

	// Subcase C: explicit (human-paused) answer -> compacting -> brief idle must NOT keep
	// BusySince across idle; humanPaused was consumed on compacting entry.
	wExp := &Worker{Name: "w-explicit-compact-idle", Kind: "codex", Thread: mainThread, PaneID: "w3:p1", AskPermissions: true, CreatedAt: t0, Status: "working", BusySince: tStart}
	sp.mu.Lock()
	sp.st.Workers[wExp.Name] = wExp
	settledC := map[string]*Worker{wExp.Name: wExp}
	sp.tickWorkersLocked(tAns, false, settledC, map[string]liveAgent{
		wExp.Name: {Pane: "w3:p1", Kind: "codex", Status: "blocked"},
	}, answered, map[string]bool{}, map[string]bool{})
	sp.noteAnsweredLocked(wExp, false)
	sp.lastAnswer[wExp.PaneID] = tAns
	sp.tickWorkersLocked(tCompact, false, settledC, map[string]liveAgent{
		wExp.Name: {Pane: "w3:p1", Kind: "codex", Status: compacting},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wExp.BusySince.Equal(tCompact) || wExp.busyPhase != busyPhaseNone {
		sp.mu.Unlock()
		t.Fatalf("explicit answer->compacting: BusySince=%v phase=%d, want %v %d", wExp.BusySince, wExp.busyPhase, tCompact, busyPhaseNone)
	}
	sp.tickWorkersLocked(tBriefIdle, false, settledC, map[string]liveAgent{
		wExp.Name: {Pane: "w3:p1", Kind: "codex", Status: "idle"},
	}, answered, map[string]bool{}, map[string]bool{})
	if !wExp.BusySince.IsZero() {
		sp.mu.Unlock()
		t.Fatalf("explicit answer->compacting->idle kept BusySince=%v, want zero", wExp.BusySince)
	}
	sp.tickWorkersLocked(tResume, false, settledC, map[string]liveAgent{
		wExp.Name: {Pane: "w3:p1", Kind: "codex", Status: "working"},
	}, answered, map[string]bool{}, map[string]bool{})
	gotC := wExp.BusySince
	sp.mu.Unlock()
	if !gotC.Equal(tResume) {
		t.Fatalf("explicit answer->compacting->idle->working: BusySince=%v, want fresh %v", gotC, tResume)
	}
}
