package duomu

import (
	"context"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func capacityGCFixture(t *testing.T) (*Super, *fakeHerdr, func(string, time.Duration) *Worker) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.s.setExt(&extHost{s: sp.s, sp: sp, store: newExtStore(sp.db)})
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	return sp, f, func(name string, age time.Duration) *Worker {
		ws := "ws-" + name
		pane := f.add(ws, name, name, "claude", sp.s.home)
		c := InboxConv{ID: convID(larkxID, name), Ext: larkxID, Worker: name, AskAt: now.Add(-age)}
		sp.s.currentExt().store.ensureConv(c)
		w := &Worker{Name: name, Kind: "claude", CreatedBy: routerName, Cwd: sp.s.home,
			Thread: c.thread(), Conv: c.ID, Status: "idle", Session: "session-" + name,
			PaneID: pane, WorkspaceID: ws, CreatedAt: now.Add(-age)}
		f.mu.Lock()
		f.panes[pane].screen = workerIdleScreen("claude")
		f.panes[pane].session = w.Session
		f.mu.Unlock()
		sp.st.Workers[name] = w
		sp.st.Settings.MaxWorkersPerNode = len(sp.st.Workers)
		return w
	}
}

func TestCapacityGCOnlyOldestSafeWorker(t *testing.T) {
	sp, f, add := capacityGCFixture(t)
	old := add("old", 4*time.Hour)
	other := add("other", 3*time.Hour)
	add("busy", 6*time.Hour).Status = "working"
	add("answer", 6*time.Hour).ConvTrigger = "t2"
	add("fresh", time.Second)
	add("pending", 6*time.Hour).Background = &workerBackgroundWait{}
	add("retry", 6*time.Hour).LastFailedTrigger = "t3"
	add("resume", 6*time.Hour).ResumeAt = sp.now()
	add("no-session", 6*time.Hour).Session = ""
	ask := add("ask", 6*time.Hour)
	sp.st.Entries = append(sp.st.Entries, &Entry{Ask: &DialogAsk{Pane: ask.PaneID}})
	choice := add("choice", 6*time.Hour)
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: "e1", Role: "collie", Re: &Quote{Worker: choice.Name}, Options: []string{"A", "B"}})
	confirm := add("confirmation", 6*time.Hour)
	sp.s.currentExt().store.convs[confirm.Conv].Confirms = []ownerConfirm{{ID: "confirm"}}
	out := add("pending-out", 6*time.Hour)
	if err := sp.s.currentExt().store.putOut(&OutboxItem{Ref: "out", Conv: out.Conv, State: outPending, At: sp.now()}); err != nil {
		t.Fatal(err)
	}
	draft := add("draft", 6*time.Hour)
	if _, err := sp.s.currentExt().newDraft(draft.Conv, draft.Name); err != nil {
		t.Fatal(err)
	}
	queued := add("queued", 6*time.Hour)
	recent := add("recent", 6*time.Hour)
	sp.st.Triggers = append(sp.st.Triggers,
		&Trigger{ID: "t4", Thread: queued.Thread, Status: "queued"},
		&Trigger{ID: "t5", Thread: recent.Thread, Status: "delivered", At: sp.now()})
	dialog := add("dialog", 6*time.Hour)
	f.panes[dialog.PaneID].screen = "Do you want to proceed?\n❯ 1. Yes\n  2. No\n"
	if n := sp.runWorkerGC(context.Background(), nil, nil, sp.now(), workerGCOpts{}); n != 0 {
		t.Fatal("routine GC must still exempt conversation workers")
	}
	if !sp.hibernateForCapacity(context.Background(), "") || !old.Hibernated || !old.Ended {
		t.Fatal("expected oldest safe worker to hibernate")
	}
	if sp.hibernateForCapacity(context.Background(), "") {
		t.Fatal("a free slot must prevent another hibernation")
	}
	if other.Hibernated {
		t.Fatal("hibernated more than one worker")
	}
	for _, w := range sp.st.Workers {
		if w != old && (w.Ended || f.panes[w.PaneID] == nil) {
			t.Errorf("unexpected eviction of %s", w.Name)
		}
	}
	st, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	got := st.Workers[old.Name]
	if got == nil || !got.Hibernated || got.Session != old.Session || got.Conv != old.Conv {
		t.Fatalf("lost resume state: %+v", got)
	}
}

func TestCapacityGCRechecksDuringProbe(t *testing.T) {
	sp, f, add := capacityGCFixture(t)
	w := add("late", time.Hour)
	f.onAgentGet = func() {
		f.onAgentGet = nil
		if sp.hibernateForCapacity(context.Background(), "") {
			t.Error("overlapping probe should not evict")
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{Thread: w.Thread, ID: "t1", Status: "queued"})
		sp.mu.Unlock()
	}
	if sp.hibernateForCapacity(context.Background(), "") || w.stopping || w.Ended || f.panes[w.PaneID] == nil {
		t.Fatal("new unassigned request did not veto hibernation")
	}
}

func TestCapacityGCLaunchAndResumeOriginalConversation(t *testing.T) {
	f := newBotTestFixture(t)
	stubHubAgent(t, "claude")
	sp := f.sp
	sp.s.herdr.local.Home = sp.s.home
	f.terminal.onCreate = func(p *fakePane) { p.sim = true }
	f.h.mu.Lock()
	f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	f.h.cat[larkxID].Defaults.Handler = handlerAgent
	f.h.mu.Unlock()
	sp.st.Settings.WorkerKind = "claude"
	sp.st.Settings.MaxWorkersPerNode = 1
	age := sp.now().Add(-time.Hour)
	original := InboxConv{ID: convID(larkxID, "original"), Ext: larkxID, Chat: "original", Kind: "dm", Name: "original", On: true, Handler: handlerAgent, AskAt: age}
	original.OwnerWorker = convWorkerName(original, "") + "-me"
	f.h.store.ensureConv(original)
	name := original.OwnerWorker
	const session = "003cc196-e3ad-4888-aa2e-ea70d903f750"
	pane := f.terminal.add("ws-old", name, name, "claude", sp.s.home)
	f.terminal.panes[pane].screen = workerIdleScreen("claude")
	f.terminal.panes[pane].session = session
	old := &Worker{Name: name, Kind: "claude", CreatedBy: routerName, Cwd: sp.s.home, Thread: original.thread(), Conv: original.ID,
		OwnerSession: true, Status: "idle", Session: session, CreatedAt: age, PaneID: pane, WorkspaceID: "ws-old"}
	sp.st.Workers[name] = old
	receive := func(chat string) (InboxConv, *Trigger) {
		t.Helper()
		mine := true
		botReceive(t, f.account, extproto.Message{ChatID: chat, ChatKind: "dm", ID: "m-" + chat, Sender: "you", Owner: &mine, Text: "/ai test"})
		c, ok := f.h.store.conv(convID(larkxID, chat))
		if !ok {
			t.Fatal("missing conversation")
		}
		for _, tr := range sp.st.Triggers {
			if tr.Thread == c.thread() && tr.Status == "queued" {
				return c, tr
			}
		}
		t.Fatal("missing queued request")
		return c, nil
	}
	next, req := receive("next")
	f.h.startConvWorker(next, "", Worker{}, req, larkBotRoute{})
	if !old.Hibernated || req.Status != "queued" || !req.convCapacityRetryAt.IsZero() {
		t.Fatalf("full machine did not reclaim immediately: hibernated=%t status=%s retry=%v", old.Hibernated, req.Status, req.convCapacityRetryAt)
	}
	f.h.startConvWorker(next, "", Worker{}, req, larkBotRoute{})
	if f.terminal.count("agent.start") != 1 {
		t.Fatalf("new worker not launched: %s", chatEvents(sp))
	}
	// Give the returning conversation room without ending the new worker.
	sp.mu.Lock()
	sp.st.Settings.MaxWorkersPerNode = 2
	sp.mu.Unlock()
	conv, follow := receive("original")
	sp.mu.Lock()
	prior := sp.convWorkerForLocked(conv, "", servesOwner(conv, follow))
	sp.mu.Unlock()
	if prior != old {
		t.Fatal("lost conversation-to-worker association")
	}
	f.h.startConvWorker(conv, "", *prior, follow, larkBotRoute{})
	conv, _ = f.h.store.conv(conv.ID)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	resumed := sp.convWorkerForLocked(conv, "", true)
	if resumed == nil || resumed == old || resumed.Ended || resumed.Session != session || resumed.StopSession != session || !resumed.OwnerSession {
		t.Fatalf("original session not resumed: %+v", resumed)
	}
}

func TestCapacityGCVetoNewTerminalInput(t *testing.T) {
	sp, f, add := capacityGCFixture(t)
	w := add("late-draft", time.Hour)
	f.onAgentGet = func() {
		f.onAgentGet = nil
		f.panes[w.PaneID].screen = "────\n❯ unsent draft\n────"
	}
	if sp.hibernateForCapacity(t.Context(), "") || w.stopping || w.Ended || f.panes[w.PaneID] == nil {
		t.Fatal("input typed during inspection must preserve the pane")
	}
}
