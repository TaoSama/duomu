package duomu

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func questionRouter(t *testing.T, kind string) (*Super, *fakeHerdr, *fakePane) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.RouterKind = kind
	p := f.panes[f.add("router", routerLabel, routerName, kind, sp.routerDir())]
	p.sim, p.status = true, "working"
	id := f.add("w1", "test", "agent", "claude", "/")
	f.panes[id].status = "working"
	sp.st.Workers["agent"] = &Worker{Name: "agent", Kind: "claude", Thread: mainThread, PaneID: id, Status: "working"}
	return sp, f, p
}

func questionReport(t *testing.T, sp *Super, body, outcome string) *Trigger {
	t.Helper()
	if _, _, err := sp.submitReport(t.Context(), reportRequest{Worker: "agent", Text: body, Outcome: outcome}); err != nil {
		t.Fatal(err)
	}
	return sp.st.Triggers[len(sp.st.Triggers)-1]
}

func TestAgentQuestionBusyPriority(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "agy"} {
		t.Run(kind, func(t *testing.T) {
			sp, f, p := questionRouter(t, kind)
			now := time.Now()
			sp.nowFn = func() time.Time { return now }
			ordinary := questionReport(t, sp, "resolved BLOCKED: yesterday", "")
			question := questionReport(t, sp, "BLOCKED: choose one", "")
			chat := sp.Ingest("chat", mainThread, "you", "hello", "", routerName, "")
			e := sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: now, Text: chat.Text})
			trackReceipt(e, chat, routerName, "")
			sp.tick(t.Context())
			if kind == "agy" {
				if len(p.said) != 0 {
					t.Fatal("busy Antigravity must wait")
				}
				p.status = "idle"
				sp.tick(t.Context())
			}
			if len(p.said) != 1 || !strings.Contains(p.said[0], "#"+chat.ID+" · ") || strings.Contains(p.said[0], "#"+question.ID+" · ") {
				t.Fatalf("first prompt = %v", p.said)
			}
			if kind == "agy" {
				now = now.Add(time.Minute)
				f.mu.Lock()
				p.status = "idle"
				f.mu.Unlock()
			}
			sp.tick(t.Context())
			if len(p.said) != 2 || !strings.Contains(p.said[1], "#"+question.ID+" · ") || ordinary.Status != "queued" {
				t.Fatalf("question should go alone after chat, prompts=%v", p.said)
			}
		})
	}
}

func TestAgentQuestionRetry(t *testing.T) {
	sp, f, p := questionRouter(t, "claude")
	q := questionReport(t, sp, "BLOCKED: help", "")
	f.promptError = &HerdrError{Code: "agent_blocked", Message: "agent is blocked"}
	sp.tick(t.Context())
	if f.count("agent.prompt") != 1 || q.Status != "queued" || len(q.Deliveries) != 0 {
		t.Fatal("temporary failure must leave one queued question")
	}
	f.promptError = nil
	sp.tick(t.Context())
	sp.tick(t.Context())
	if len(p.said) != 1 || q.Status != "delivered" || len(q.Deliveries) != 0 {
		t.Fatalf("retry sent %d prompts, status %s", len(p.said), q.Status)
	}
}

func TestAgentQuestionReloadAndClassification(t *testing.T) {
	sp, _, _ := questionRouter(t, "claude")
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	sp.st.Settings.NotifyStash = true
	ordinary := questionReport(t, sp, "BLOCKED: explicitly resolved", "ok")
	a := questionReport(t, sp, "need a decision", "blocked")
	b := questionReport(t, sp, "BLOCKED: need help", "")
	watch := questionWatch(sp, watchReplyModeApproval, larkMember)
	reloadQuestionRouter(t, sp)
	batch, tracked := sp.routerDeliveryBatchLocked(sp.st.Triggers, false)
	if tracked || !slices.Equal(triggerIDs(batch), []string{a.ID, b.ID}) || routerDeliveryWait(batch, time.Time{}, now) != 0 {
		t.Fatalf("reloaded batch %v; ordinary=%s", triggerIDs(batch), ordinary.ID)
	}
	rest := []*Trigger{sp.st.trigger(ordinary.ID), sp.st.trigger(watch.ID)}
	if next, _ := sp.routerDeliveryBatchLocked(rest, false); !slices.Equal(next, rest[1:]) {
		t.Fatalf("reloaded watch lost priority: %v", triggerIDs(next))
	}
}

func TestAgentQuestionFairness(t *testing.T) {
	sp, _, p := questionRouter(t, "claude")
	regular := questionReport(t, sp, "progress", "")
	for range 2 {
		q := questionReport(t, sp, "BLOCKED: help", "")
		sp.tick(t.Context())
		if q.Status != "delivered" {
			t.Fatal("question did not interrupt")
		}
	}
	for range 30 {
		questionReport(t, sp, "BLOCKED: another", "")
	}
	reloadQuestionRouter(t, sp)
	sp.tick(t.Context())
	if len(p.said) != 2 {
		t.Fatal("busy router did not yield")
	}
	now := time.Now().Add(time.Minute)
	sp.nowFn = func() time.Time { return now }
	p.status = "idle"
	sp.tick(t.Context())
	if len(p.said) != 3 || !strings.Contains(p.said[2], "#"+regular.ID+" · ") || strings.Contains(p.said[2], "BLOCKED: another") {
		t.Fatalf("waiting report did not get its own turn: %v", p.said)
	}
}

func TestAgentQuestionDialog(t *testing.T) {
	for _, action := range []string{"answered", "gone", "changed", "redraw"} {
		t.Run(action, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			p := f.panes[f.add("router", routerLabel, routerName, "claude", sp.routerDir())]
			p.sim, p.status = true, "working"
			sp.tick(t.Context())
			q := sp.st.Triggers[0]
			worker := f.panes[w.PaneID]
			switch action {
			case "answered":
				sp.settleAskLocked(w.PaneID, "Yes", "human")
				sp.lastAnswer = map[string]time.Time{w.PaneID: time.Now()}
				if sp.beginDeliveryLocked(routerName, "fake", []*Trigger{q}, false) {
					t.Fatal("accepted a stale dialog from an earlier snapshot")
				}
			case "gone":
				worker.screen, worker.status = "", "idle"
			case "changed":
				worker.screen = strings.Replace(testDialog, "Do you want to proceed?", "Allow the next command?", 1)
			}
			for range 3 {
				sp.tick(t.Context())
			}
			if action == "answered" || action == "gone" {
				if len(p.said) != 0 || q.Status != "ignored" {
					t.Fatalf("obsolete decision %s, prompts %v", q.Status, p.said)
				}
				return
			}
			latest := sp.lastAskLocked(w.PaneID)
			if len(p.said) != 1 || !strings.Contains(p.said[0], "decision entry "+latest.ID) || (action == "changed" && q.Status != "ignored") {
				t.Fatalf("wanted only %s, got %v", latest.ID, p.said)
			}
		})
	}
}

func questionWatch(sp *Super, mode, actor string) *Trigger {
	tr := sp.Ingest(watchSource, mainThread, "rule", "watch data", "", routerName, "")
	tr.WatchOriginSource, tr.WatchOriginThread = larkSource, "ext:larkx:oc_question"
	tr.WatchRuleID, tr.WatchReplyMode = "rule", mode
	tr.LarkRequest = &larkRequest{Actor: actor}
	tr.Immediate = true
	return tr
}

func TestAgentQuestionWatchPriority(t *testing.T) {
	sp, _, p := questionRouter(t, "claude")
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	ordinary := questionReport(t, sp, "routine", "")
	notify := questionWatch(sp, "", larkOwner)
	a := questionWatch(sp, watchReplyModeAuto, larkOwner)
	b := questionWatch(sp, watchReplyModeAuto, larkOwner)
	q := questionReport(t, sp, "BLOCKED: choose", "")
	chat := sp.Ingest("chat", mainThread, "you", "user", "", routerName, "")
	trackReceipt(sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: now, Text: chat.Text}), chat, routerName, "")
	expected := sp.deliveryPrompt(routerName, sp.promptBin(""), []*Trigger{a, b}, larkDelivery{mode: larkOwner, actor: larkOwner}, false, sp.st.Settings.ReplyChars)
	for range 3 {
		sp.tick(t.Context())
	}
	if len(p.said) != 3 || !strings.Contains(p.said[0], "#"+chat.ID+" · ") || !strings.Contains(p.said[1], "#"+q.ID+" · ") ||
		p.said[2] != expected || strings.Contains(p.said[0]+p.said[1], "watch data") ||
		a.WatchDeliveryGroup == "" || a.WatchDeliveryGroup != b.WatchDeliveryGroup || notify.Status != "queued" || ordinary.Status != "queued" {
		t.Fatalf("four tiers or group changed: %v", p.said)
	}
	reloadQuestionRouter(t, sp)
	if sp.routerPriorityStreak != 2 || sp.routerConsecutiveExternal != 1 {
		t.Fatalf("reloaded counters = %d / %d", sp.routerPriorityStreak, sp.routerConsecutiveExternal)
	}
	ordinary = sp.st.trigger(ordinary.ID)
	for range 40 {
		questionWatch(sp, watchReplyModeApproval, larkOwner)
	}
	sp.tick(t.Context())
	if len(p.said) != 3 {
		t.Fatal("reply flood bypassed yield")
	}
	now = now.Add(time.Minute)
	p.status = "idle"
	sp.tick(t.Context())
	if ordinary.Status != "delivered" {
		t.Fatal("watch burst starved worker")
	}
}

func TestAgentQuestionRestrictedWatch(t *testing.T) {
	sp, _, p := questionRouter(t, "codex")
	setupQuestionInbox(t, sp)
	q := questionWatch(sp, watchReplyModeApproval, larkMember)
	expected := sp.deliveryPrompt(routerName, sp.promptBin(""), []*Trigger{q}, larkDelivery{mode: larkRestricted, actor: larkMember}, false, sp.st.Settings.ReplyChars)
	sp.tick(t.Context())
	if len(p.said) != 1 || p.said[0] != expected || !strings.Contains(expected, "Duomu 飞书投递标记（v2） source=larkx actor=member mode=restricted trigger="+q.ID+" thread=\"ext:larkx:oc_question\"\n") {
		t.Fatalf("restricted prompt differs: %v", p.said)
	}
}

func setupQuestionInbox(t *testing.T, sp *Super) {
	t.Helper()
	h := newExtHost(sp.s, sp, sp.dir)
	sp.s.setExt(h)
	t.Cleanup(func() {
		if err := h.store.closeRecallWriter(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if _, _, err := h.fileIncoming(fakeManifest(larkxID, "archive"), incomingMsg{Chat: "oc_question", ChatKind: watchScopeDM, ID: "msg", Sender: "other", Text: "question", At: time.Now(), Live: true}); err != nil {
		t.Fatal(err)
	}
}

// A tick may leave the resource sampler reading the worker map.
func reloadQuestionRouter(t *testing.T, sp *Super) {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	reloadWorkerTestState(t, sp)
	sp.routerTurn, sp.routerPriorityStreak, sp.routerConsecutiveExternal = nil, 0, 0
	if err := sp.loadRouterTurn(); err != nil {
		t.Fatal(err)
	}
}
