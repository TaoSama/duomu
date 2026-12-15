package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStopWorkerSupersededByNewGenerationDoesNotKillNewPane(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	gen1Created := time.Now().Add(-2 * time.Minute)
	w1 := &Worker{
		Name: "w1", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "idle", WorkspaceID: "w-gen1", Session: "sess-1", CreatedAt: gen1Created,
	}
	w1.PaneID = f.add(w1.WorkspaceID, w1.Name, w1.Name, w1.Kind, w1.Cwd)
	f.panes[w1.PaneID].screen = workerIdleScreen(w1.Kind)
	sp.st.Workers[w1.Name] = w1

	gen2Created := time.Now()
	w2 := &Worker{
		Name: "w1", Kind: "claude", Thread: "sub:new", Cwd: sp.s.home,
		Status: "working", WorkspaceID: "w-gen2", Session: "sess-2", CreatedAt: gen2Created,
	}
	var newTrigger *Trigger
	f.panes[w1.PaneID].onKeys = func(keys []string) {
		if !slices.Equal(keys, []string{"esc"}) {
			return
		}
		// Simulate a newer same-name generation taking ownership while gen1's
		// stopWorkerSession is in flight outside sp.mu.
		w2.PaneID = f.add(w2.WorkspaceID, w2.Name, w2.Name, w2.Kind, w2.Cwd)
		f.panes[w2.PaneID].screen = workerIdleScreen(w2.Kind)
		sp.s.herdr.Remember(w2.PaneID, w2.Name)
		sp.mu.Lock()
		sp.st.Workers[w2.Name] = w2
		th := sp.threadLocked(w2.Thread)
		th.Subscribers = []string{w2.Name}
		newTrigger = sp.ingestLocked("router", w2.Thread, routerName, "gen2 task", "", w2.Name, "")
		sp.mu.Unlock()
	}

	if err := sp.s.stopWorker(t.Context(), w1.Name); err != nil {
		t.Fatalf("superseded stopWorker returned error: %v", err)
	}

	sp.mu.Lock()
	cur := sp.st.Workers["w1"]
	subs := slices.Clone(sp.st.Threads[w2.Thread].Subscribers)
	trigStatus := newTrigger.Status
	trigTargets := slices.Clone(newTrigger.Targets)
	sp.mu.Unlock()

	if cur != w2 || w2.Stopped || w2.Ended || w2.Status != "working" || w2.PaneID != "w-gen2:p1" {
		t.Fatalf("new generation was corrupted by stale stop: cur=%+v", cur)
	}
	if f.count("pane.close") != 0 {
		t.Fatalf("stale stop closed a pane after supersession: count=%d", f.count("pane.close"))
	}
	if !sp.s.herdr.hasName("w1") || sp.s.herdr.listedPaneOfName("w1") != w2.PaneID {
		t.Fatalf("stale stop forgot new generation's live name mapping: pane=%q", sp.s.herdr.listedPaneOfName("w1"))
	}
	if !slices.Equal(subs, []string{"w1"}) {
		t.Fatalf("stale stop unsubscribed new generation: subs=%v", subs)
	}
	if trigStatus != "queued" || !slices.Equal(trigTargets, []string{"w1"}) {
		t.Fatalf("stale stop cancelled new generation's trigger: status=%q targets=%v", trigStatus, trigTargets)
	}
	if events := chatEvents(sp); strings.Contains(events, "w1 已停止") {
		t.Fatalf("stale stop emitted stop event for superseded generation: %s", events)
	}
}

func TestWorkerLifecycleCallbacksIgnoreSupersededGeneration(t *testing.T) {
	t.Run("workerDead ignores superseded worker", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		old := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle",
			PaneID: f.add("w-old", "w1", "w1", "claude", sp.s.home), WorkspaceID: "w-old", CreatedAt: time.Now().Add(-time.Minute)}
		next := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "working",
			PaneID: f.add("w-new", "w1", "w1", "claude", sp.s.home), WorkspaceID: "w-new", CreatedAt: time.Now()}
		sp.st.Workers["w1"] = next

		sp.workerDead(t.Context(), old)
		if next.Ended || next.Status != "working" || len(routerHeard(sp)) != 0 {
			t.Fatalf("stale workerDead affected new generation: next=%+v heard=%q", next, routerHeard(sp))
		}
	})

	t.Run("workerWaiting ignores superseded worker", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		oldPane := f.add("w-old", "w1", "w1", "claude", sp.s.home)
		f.panes[oldPane].detection = "1 background task running"
		old := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle",
			PaneID: oldPane, WorkspaceID: "w-old", CreatedAt: time.Now().Add(-time.Minute),
			Background: &workerBackgroundWait{Hash: progressHash("1 background task running"), Since: time.Now().Add(-time.Hour)}}
		next := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "working",
			PaneID: f.add("w-new", "w1", "w1", "claude", sp.s.home), WorkspaceID: "w-new", CreatedAt: time.Now()}
		sp.st.Workers["w1"] = next

		if !sp.workerWaiting(t.Context(), old) {
			t.Fatal("superseded workerWaiting should return true without settling")
		}
		if len(routerHeard(sp)) != 0 {
			t.Fatalf("stale workerWaiting posted stall trigger: %q", routerHeard(sp))
		}
	})

	t.Run("finishBotAgentRetirements skips superseded generation before close", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		oldPane := f.add("w-old", "w1", "w1", "claude", sp.s.home)
		f.panes[oldPane].screen = workerIdleScreen("claude")
		old := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle",
			PaneID: oldPane, WorkspaceID: "w-old", BotAgentRetiring: true, CreatedAt: time.Now().Add(-time.Minute)}
		sp.st.Workers["w1"] = old
		next := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "working",
			WorkspaceID: "w-new", CreatedAt: time.Now()}
		f.panes[oldPane].onKeys = func(keys []string) {
			if slices.Equal(keys, []string{"esc"}) {
				next.PaneID = f.add("w-new", "w1", "w1", "claude", sp.s.home)
				sp.mu.Lock()
				sp.st.Workers["w1"] = next
				sp.mu.Unlock()
			}
		}

		sp.finishBotAgentRetirements(t.Context(), map[string]bool{"": true})
		if sp.st.Workers["w1"] != next || next.Ended || f.count("pane.close") != 0 {
			t.Fatalf("stale retirement closed pane or touched next gen: cur=%+v closes=%d", sp.st.Workers["w1"], f.count("pane.close"))
		}
	})

	t.Run("resumeWorker ignores superseded generation", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		old := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle",
			PaneID: f.add("w-old", "w1", "w1", "claude", sp.s.home), WorkspaceID: "w-old",
			CreatedAt: time.Now().Add(-time.Minute), ResumeAt: time.Now().Add(-time.Second), Resumed: 1, resumeSending: true}
		next := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "working",
			PaneID: f.add("w-new", "w1", "w1", "claude", sp.s.home), WorkspaceID: "w-new", CreatedAt: time.Now()}
		sp.st.Workers["w1"] = next

		sp.resumeWorker(t.Context(), old)
		if old.resumeSending || next.Status != "working" || f.count("agent.prompt") != 0 {
			t.Fatalf("stale resumeWorker ran against superseded generation: old=%+v next=%+v prompts=%d", old, next, f.count("agent.prompt"))
		}
	})

	t.Run("finishLaunchCleanup skips superseded generation", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		old := &Worker{Name: "w1", Kind: "claude", Status: "failed", Ended: true,
			WorkspaceID: "w-old", CreatedAt: time.Now().Add(-time.Minute)}
		next := &Worker{Name: "w1", Kind: "claude", Status: "working",
			WorkspaceID: "w-new", PaneID: f.add("w-new", "w1", "w1", "claude", sp.s.home), CreatedAt: time.Now()}
		sp.st.Workers["w1"] = next

		sp.finishLaunchCleanup(t.Context(), map[string]bool{"": true})
		if sp.st.Workers["w1"] != next || old.WorkspaceID != "w-old" || f.count("pane.close") != 0 {
			t.Fatalf("finishLaunchCleanup touched superseded generation: cur=%+v closes=%d", sp.st.Workers["w1"], f.count("pane.close"))
		}
	})
}

func TestSnapshotAndEndpointsDeepCloneConcurrentRace(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "w1", "w1", "claude", sp.s.home)
	alias := "test-alias"
	now := time.Now()

	sp.mu.Lock()
	e := &Entry{
		ID: "e1", Role: "collie", Thread: mainThread, Text: "choose one", At: now,
		Options: []string{"opt-a", "opt-b"},
		Re:      &Quote{Entry: "e0", Who: "you", Text: "question"},
		Files:   []replyFile{{Name: "a.go", Path: "/tmp/a.go"}},
		Ask:     &DialogAsk{Pane: pane, Choices: []string{"Yes", "No"}, Sig: "sig-1"},
		Failure: &launchFailure{Category: "retry", Title: "t", Next: "n"},
	}
	sp.st.Entries = append(sp.st.Entries, e)
	w := &Worker{
		Name: "w1", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "blocked", PaneID: pane, WorkspaceID: "w1", CreatedAt: now,
		Project:    &taskProject{ID: "p1", Name: "demo", Context: "ctx"},
		Alias:      &alias,
		Run:        &[2]string{"model-a", "high"},
		Background: &workerBackgroundWait{Hash: "h1", Since: now},
	}
	sp.st.Workers[w.Name] = w
	tr := sp.ingestLocked("router", mainThread, routerName, "do work", "", w.Name, "")
	tr.Receipt = &deliveryReceipt{Target: w.Name, State: "sending", Received: &now}
	tr.Deliveries = map[string]deliveryAttempt{
		w.Name: {Pane: pane, At: now, ReadBack: &deliveryReadBack{Submitted: &now, Until: now.Add(time.Minute)}},
	}
	sp.st.Settings.RouterArgs = []string{"--flag-a"}
	sp.st.Policies = []Policy{{Source: "webhook:test", Action: "respond", Allow: []string{"alice"}}}
	sp.mu.Unlock()

	const iters = 40
	stop := make(chan struct{})
	var wg sync.WaitGroup

	// Mutator goroutine continuously mutating live slices, pointers, and maps under sp.mu.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			ts := time.Now()
			sp.mu.Lock()
			e.Options[0] = "opt-" + string(rune('a'+(i%26)))
			e.Ask.Choices[0] = "Yes-" + string(rune('a'+(i%26)))
			e.Ask.Done = &Answer{Choice: "Yes", By: byCollie, At: ts}
			e.Topic = "topic-" + string(rune('a'+(i%26)))
			w.Project.Context = "ctx-" + string(rune('a'+(i%26)))
			*w.Alias = "alias-" + string(rune('a'+(i%26)))
			w.Run[0] = "model-" + string(rune('a'+(i%26)))
			w.Background.Hash = "h-" + string(rune('a'+(i%26)))
			tr.Targets = []string{w.Name, "extra"}
			tr.Deliveries[w.Name] = deliveryAttempt{Pane: pane, At: ts, ReadBack: &deliveryReadBack{Submitted: &ts, Until: ts.Add(time.Minute)}}
			if i%2 == 0 {
				tr.Deliveries["other"] = deliveryAttempt{Pane: pane, At: ts}
			} else {
				delete(tr.Deliveries, "other")
			}
			tr.Receipt.Confirmed = &ts
			sp.st.Settings.RouterArgs[0] = "--flag-" + string(rune('a'+(i%26)))
			sp.st.Policies[0].Allow[0] = "user-" + string(rune('a'+(i%26)))
			sp.mu.Unlock()
		}
	}()

	// Concurrent snapshot / API readers marshaling responses outside sp.mu.
	readers := []func(){
		func() {
			rec := httptest.NewRecorder()
			sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, "/api/super", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("superSnapshot status = %d", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, "/api/super?workers=summary", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("superSnapshot summary status = %d", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			sp.s.superTriggers(rec, httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("superTriggers status = %d", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			sp.s.superSettings(rec, httptest.NewRequest(http.MethodGet, "/api/super/settings", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("superSettings status = %d", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			body := bytes.NewBufferString(`{"spec":"in 10m","text":"ping"}`)
			sp.s.superAddTimer(rec, httptest.NewRequest(http.MethodPost, "/api/super/timers", body))
			if rec.Code != http.StatusOK {
				t.Errorf("superAddTimer status = %d: %s", rec.Code, rec.Body.String())
			}
		},
		func() {
			view := sp.s.superState(t.Context())
			if _, err := json.Marshal(view); err != nil {
				t.Errorf("marshal superState: %v", err)
			}
		},
	}

	var rwg sync.WaitGroup
	for _, fn := range readers {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for range iters {
				fn()
			}
		}()
	}
	rwg.Wait()
	close(stop)
	wg.Wait()
}
