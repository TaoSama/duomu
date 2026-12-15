package duomu

import (
	"strings"
	"testing"
)

func TestStopWorkerKeepsCodexPaneAfterSessionChanges(t *testing.T) {
	f, sp, pane := simAgent(t)
	pane.kind, pane.status, pane.screen = "codex", "idle", workerIdleScreen("codex")
	pane.log = "worker-session.jsonl"
	w := &Worker{Name: pane.name, Kind: "codex", PaneID: "wA:p1", WorkspaceID: pane.ws,
		Thread: mainThread, Status: "idle"}
	sp.st.Workers[w.Name] = w
	sp.tick(t.Context())
	if w.FirstSession != "worker-session" {
		t.Fatalf("worker was not bound to its first session: %+v", w)
	}

	pane.log = "replacement-session.jsonl"
	sp.tick(t.Context())
	if w.Session != "replacement-session" || w.FirstSession != "worker-session" {
		t.Fatalf("tick did not observe the replacement session: %+v", w)
	}
	if _, _, err := sp.s.workerStopView(t.Context(), *w, w.PaneID); err == nil {
		t.Fatal("stop validation accepted the replacement session after tick")
	}
	err := sp.s.stopWorker(t.Context(), w.Name)
	if err == nil || !strings.Contains(err.Error(), "窗格身份或会话不匹配") {
		t.Fatalf("stop did not report the changed session: %v", err)
	}
	if w.Stopped || f.count("pane.close") != 0 || len(pane.sentKeys) != 0 {
		t.Fatalf("stop touched the replacement session: stopped=%v, closes=%d, keys=%v",
			w.Stopped, f.count("pane.close"), pane.sentKeys)
	}
}

func TestStopWorkerKeepsResumedPaneAfterSessionChanges(t *testing.T) {
	f, sp, pane := simAgent(t)
	pane.status, pane.screen, pane.log = "idle", workerIdleScreen("claude"), "resumed-session.jsonl"
	w := &Worker{Name: pane.name, Kind: "claude", PaneID: "wA:p1", WorkspaceID: pane.ws,
		Thread: mainThread, Status: "idle", Session: "resumed-session", StopSession: "resumed-session"}
	sp.st.Workers[w.Name] = w
	sp.tick(t.Context())

	pane.log = "replacement-session.jsonl"
	sp.tick(t.Context())
	if w.Session != "replacement-session" || w.StopSession != "resumed-session" {
		t.Fatalf("tick changed the stop ownership: %+v", w)
	}
	if _, _, err := sp.s.workerStopView(t.Context(), *w, w.PaneID); err == nil {
		t.Fatal("stop validation accepted a replacement session after an explicit resume")
	}
	err := sp.s.stopWorker(t.Context(), w.Name)
	if err == nil || !strings.Contains(err.Error(), "窗格身份或会话不匹配") {
		t.Fatalf("stop did not report the changed session: %v", err)
	}
	if w.Stopped || f.count("pane.close") != 0 || len(pane.sentKeys) != 0 {
		t.Fatalf("stop touched the replacement session: stopped=%v, closes=%d, keys=%v",
			w.Stopped, f.count("pane.close"), pane.sentKeys)
	}
}

func TestTickConfirmsLegacyCodexSession(t *testing.T) {
	const actual = "runtime-session"
	for _, tc := range []struct {
		name, session, firstSession, wantFirst string
	}{
		{"title guess", "title-candidate", "title-candidate", actual},
		{"already observed runtime ID", actual, "title-candidate", actual},
		{"explicit resume", actual, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sp, pane := simAgent(t)
			pane.kind, pane.status, pane.log = "codex", "idle", actual+".jsonl"
			w := &Worker{Name: pane.name, Kind: "codex", PaneID: "wA:p1", WorkspaceID: pane.ws,
				Thread: mainThread, Status: "idle", Session: tc.session, FirstSession: tc.firstSession}
			sp.st.Workers[w.Name] = w

			sp.tick(t.Context())
			sp.flush()
			saved, err := loadState(sp.db)
			must(t, err)
			if got := saved.Workers[w.Name]; got == nil || !got.SessionConfirmed || got.Session != actual || got.FirstSession != tc.wantFirst {
				t.Fatalf("worker binding after runtime confirmation: %+v", got)
			}
			if _, _, err := sp.s.workerStopView(t.Context(), *w, w.PaneID); err != nil {
				t.Fatalf("worker's runtime session rejected: %v", err)
			}
		})
	}
}
