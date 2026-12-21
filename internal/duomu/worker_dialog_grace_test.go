package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const routineContinueMenu = "Continue execution?\n❯ 1. Continue\n  2. Cancel\nEnter to confirm, Esc to cancel"

func TestWorkerBypassDialogGraceExpires(t *testing.T) {
	sp, f, w, webhook := decisionTestSuper(t)
	f.panes[w.PaneID].screen = routineContinueMenu
	push := withPush(t, sp)

	// A state update can precede the first dialog observation.
	assertWorkerQuietAsk(t, sp, w, true)
	sp.workerDialog(t.Context(), w)
	e := sp.lastAskLocked(w.PaneID)
	if e == nil || e.Ask.GraceUntil.Sub(e.At) != 28*time.Second ||
		len(sp.st.Triggers) != 1 || !strings.Contains(sp.st.Triggers[0].Text, e.ID) {
		t.Fatalf("Router should immediately get the decision and its 28s deadline: %v, %v", e, sp.st.Triggers)
	}
	sp.surfaceWorkerAskLocked(w, e, e.Ask.GraceUntil.Add(-time.Nanosecond))
	assertWorkerQuietAsk(t, sp, w, true)
	flushTestNotifications(sp)
	if len(webhook()) != 0 || len(push.take()) != 0 || len(sp.notifyBuf) != 0 {
		t.Fatal("sent a notification before the grace deadline")
	}

	sp.surfaceWorkerAskLocked(w, e, e.Ask.GraceUntil)
	sp.workerDialog(t.Context(), w)
	assertWorkerQuietAsk(t, sp, w, false)
	if len(sp.notifyBuf) != 1 || len(sp.st.Triggers) != 1 || sp.lastAskLocked(w.PaneID) != e {
		t.Fatal("expected one notification and the same Router decision after the deadline")
	}
	flushTestNotifications(sp)
	if n := push.waitPush(1)[0]; n.Answer["id"] != e.ID || n.Answer["sig"] != e.Ask.Sig {
		t.Fatalf("push lost the answerable decision: %+v", n)
	}
	if got := webhook(); len(got) != 1 || !strings.Contains(got[0], "/#/d/"+e.ID) {
		t.Fatalf("expected one linked webhook after the deadline, got %v", got)
	}
	f.panes[w.PaneID].onKeys = func(_ []string) { f.panes[w.PaneID].screen = "" }
	if code, out := decide(t, sp, map[string]any{"id": e.ID, "choice": "Continue"}); code != http.StatusOK {
		t.Fatalf("surfaced decision could not be answered: %d %v", code, out)
	}
}

func TestWorkerBypassDialogGraceSurvivesRestart(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.panes[w.PaneID].screen = routineContinueMenu
	sp.workerDialog(t.Context(), w)
	original := sp.lastAskLocked(w.PaneID)
	if original == nil || !original.quietAsk() {
		t.Fatal("expected a quiet decision before restart")
	}
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}

	sp = reopenRouterHub(t, sp)
	w = sp.st.Workers[w.Name]
	if w == nil {
		t.Fatal("worker was lost on restart")
	}
	sp.workerDialog(t.Context(), w)
	restored := sp.lastAskLocked(w.PaneID)
	if restored == nil || restored.ID != original.ID || !restored.Ask.GraceUntil.Equal(original.Ask.GraceUntil) {
		t.Fatalf("restart changed the decision or deadline: %v", restored)
	}
	assertWorkerQuietAsk(t, sp, w, true)
}

func TestWorkerBypassDialogAnsweredQuietly(t *testing.T) {
	sp, f, w, webhook := decisionTestSuper(t)
	p := f.panes[w.PaneID]
	p.screen = routineContinueMenu
	p.onKeys = func(_ []string) { p.screen, p.status = "", "working" }
	push := withPush(t, sp)
	sp.workerDialog(t.Context(), w)
	e := sp.lastAskLocked(w.PaneID)
	if e == nil || !e.quietAsk() {
		t.Fatalf("expected a quiet decision, got %v", e)
	}
	resp := routerAnswer(t, sp, w)
	if resp.Code != http.StatusOK || e.Ask.Done == nil || e.Ask.Done.By != byCollie {
		t.Fatalf("Router could not answer within the window: %d %s", resp.Code, resp.Body)
	}
	sp.surfaceWorkerAskLocked(w, e, e.Ask.GraceUntil.Add(time.Second))
	flushTestNotifications(sp)
	if len(sp.s.superState(t.Context()).Entries) != 0 || len(sp.notifyBuf) != 0 || len(webhook()) != 0 || len(push.take()) != 0 {
		t.Fatal("an answered quiet decision was shown or sent to the human")
	}
}

func TestWorkerBypassDialogAnsweredBeforeObservation(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	p := f.panes[w.PaneID]
	p.screen = routineContinueMenu
	p.onKeys = func(_ []string) { p.screen, p.status = "", "working" }
	assertWorkerQuietAsk(t, sp, w, true)
	resp := routerAnswer(t, sp, w)
	if resp.Code != http.StatusOK || len(sp.s.superState(t.Context()).Entries) != 0 {
		t.Fatalf("an early answer should succeed quietly: %d %s", resp.Code, resp.Body)
	}
}

func TestWorkerSecondDialogQuietBeforeObservation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		oldGrace       time.Duration
		askPermissions bool
	}{
		{name: "bypass after visible dialog"},
		{name: "ask-before-tool after quiet dialog", oldGrace: bypassDialogGrace, askPermissions: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			old := parseApproval(testDialog)
			sp.addAskLocked(w, &old, tc.oldGrace)
			sp.settleAskLocked(w.PaneID, "Yes", byCollie)
			f.panes[w.PaneID].screen = routineContinueMenu
			sp.st.Settings.AskPermissions = tc.askPermissions

			assertWorkerPaneQuietAsk(t, sp, w, !tc.askPermissions)
		})
	}
}

func TestWorkerSecondDialogAnsweredBeforeObservation(t *testing.T) {
	for _, tc := range []struct{ name, oldScreen string }{
		{name: "different prompt", oldScreen: testDialog},
		{name: "same prompt", oldScreen: routineContinueMenu},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			old := parseApproval(tc.oldScreen)
			history := sp.addAskLocked(w, &old, 0)
			sp.settleAskLocked(w.PaneID, history.Ask.Choices[0], byCollie)
			p := f.panes[w.PaneID]
			p.screen = routineContinueMenu
			p.onKeys = func(_ []string) { p.screen, p.status = "", "working" }

			resp := routerAnswer(t, sp, w)
			entries := sp.s.superState(t.Context()).Entries
			if resp.Code != http.StatusOK || len(entries) != 1 || entries[0].ID != history.ID {
				t.Fatalf("early answer should leave only the historical entry, got %d %s and %v", resp.Code, resp.Body, entries)
			}
		})
	}
}

func routerAnswer(t *testing.T, sp *Super, w *Worker) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"worker": w.Name, "choice": "1"})
	if err != nil {
		t.Fatal(err)
	}
	resp := httptest.NewRecorder()
	sp.s.superAnswer(resp, httptest.NewRequest(http.MethodPost, "/api/super/answer", bytes.NewReader(body)))
	return resp
}

func TestWorkerDialogNeedsHumanImmediately(t *testing.T) {
	for _, tc := range []struct {
		name, screen    string
		ask, restricted bool
	}{
		{name: "ask-before-tool", screen: routineContinueMenu, ask: true},
		{name: "restricted", screen: routineContinueMenu, restricted: true},
		{name: "human judgment in bypass", screen: codexHooksReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			sp.st.Settings.AskPermissions, w.Restricted = tc.ask, tc.restricted
			f.panes[w.PaneID].screen = tc.screen
			sp.workerDialog(t.Context(), w)
			assertWorkerQuietAsk(t, sp, w, false)
			if len(sp.notifyBuf) != 1 || len(sp.st.Triggers) != 1 {
				t.Fatal("expected immediate human notice and Router event")
			}
		})
	}
}

func assertWorkerQuietAsk(t *testing.T, sp *Super, w *Worker, want bool) {
	t.Helper()
	assertWorkerPaneQuietAsk(t, sp, w, want)
	if got := len(sp.s.superState(t.Context()).Entries); (got == 0) != want {
		t.Fatalf("quiet flag %v disagrees with %d visible entries", want, got)
	}
}

func assertWorkerPaneQuietAsk(t *testing.T, sp *Super, w *Worker, want bool) {
	t.Helper()
	for _, a := range sp.s.state(t.Context()).Agents {
		if a.PaneID == w.PaneID {
			if a.Status != "blocked" || a.QuietAsk != want {
				t.Fatalf("blocked pane should retain its status and quiet flag %v: %+v", want, a)
			}
			return
		}
	}
	t.Fatal("worker pane not found")
}
