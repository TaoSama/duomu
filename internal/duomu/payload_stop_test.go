package duomu

import (
	"strings"
	"testing"
	"time"
)

const payloadStopLine = "unexpected status 413 Payload Too Large: request body of 17014822 bytes exceeds the configured limit of 16777216 bytes"

func TestPayloadStopSpellings(t *testing.T) {
	for _, line := range []string{
		payloadStopLine,
		"unexpected status 413",
		"HTTP 413",
		"HTTP/1.1 413",
		"Error: status code: 413",
		"request body of 17014822 bytes exceeds the configured limit of 16777216 bytes",
		"Payload Too Large",
		"Request Entity Too Large",
		"API Error: request body exceeds size limit, try again in 2 minutes",
	} {
		t.Run(line, func(t *testing.T) {
			if got := agentStopLine("■ "+line+"\n›", ""); got != line {
				t.Errorf("worker stop = %q, want %q", got, line)
			}
			if msg, _ := routerScreenError(line+"\n›", false); msg != line {
				t.Errorf("Router stop = %q, want %q", msg, line)
			}
			sp, w := resumeTestSuper()
			sp.workerStoppedLocked(w, line, "", time.Now())
			if !w.ResumeAt.IsZero() || w.Resumed != 0 || w.recovery() != "error" {
				t.Fatalf("unexpected worker recovery: %s, at %v, attempts %d", w.recovery(), w.ResumeAt, w.Resumed)
			}
		})
	}
}

func TestTickWorkerPayloadStop(t *testing.T) {
	f, sp, p := simAgent(t)
	t.Cleanup(func() {
		// Wait for any async Router launch triggered by tick so it finishes
		// touching the temp home directory before db.Close and TempDir removal.
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
			sp.mu.Lock()
			busy := sp.routerLaunching
			sp.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
	w := &Worker{Name: "worker-1", Kind: "codex", Thread: mainThread, Status: "working", PaneID: "wA:p1", CreatedAt: time.Now().Add(-time.Hour)}
	sp.st.Settings.Paused = false
	sp.st.Workers[w.Name] = w
	p.kind, p.status, p.sim = "codex", "idle", false
	p.screen = "■ " + payloadStopLine + "\n›"
	p.detection = "working on the task"
	sp.tick(t.Context())
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(t.Context())

	var handoff string
	for _, tr := range sp.st.Triggers {
		if tr.Source == "worker" && tr.From == w.Name {
			handoff += tr.Text
		}
	}
	if !strings.Contains(handoff, payloadStopLine) || !strings.Contains(handoff, "fresh session") || !strings.Contains(handoff, "summary") || !strings.Contains(handoff, "smaller images") {
		t.Errorf("Router handoff = %q", handoff)
	}
	if ev := chatEvents(sp); !strings.Contains(ev, "请求体超限（413）") || !strings.Contains(ev, "新开会话") || strings.Contains(ev, "自动继续") {
		t.Errorf("timeline = %q", ev)
	}
	if !w.ResumeAt.IsZero() {
		w.ResumeAt = time.Now().Add(-time.Second)
	}
	sp.tick(t.Context())
	if w.Resumed != 0 || !w.ResumeAt.IsZero() || w.recovery() != "error" || f.count("agent.prompt") != 0 || f.count("pane.send_text") != 0 || len(p.said) != 0 {
		t.Fatalf("worker recovery = %s, at %v, attempts %d, terminal = %q", w.recovery(), w.ResumeAt, w.Resumed, p.said)
	}
}

func TestRouterPayloadStop(t *testing.T) {
	for _, tc := range []struct {
		name     string
		retryDue bool
	}{
		{"new stop", false},
		{"previously scheduled retry", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("old", routerLabel, routerName, "codex", sp.routerDir())
			old := f.panes[pane]
			old.sim = true
			_, _, err := sp.sayLocked("first request", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			old.sim, old.status, old.screen = false, "idle", old.simScreen()+"\n■ "+payloadStopLine+"\n›"
			ageRouterTurn(t, sp, tc.retryDue)
			sp.tick(t.Context())
			turn := sp.routerTurn
			if turn == nil || !turn.Alerted || !turn.Failed || !turn.RetryAt.IsZero() || turn.Retries != 0 || len(old.said) != 1 {
				t.Fatalf("Router recovery = %+v, prompts = %q", turn, old.said)
			}
			ev := chatEvents(sp)
			if !strings.Contains(ev, "请求体超限（413）") || !strings.Contains(ev, "新开会话") || strings.Contains(ev, "让它继续") {
				t.Errorf("timeline = %q", ev)
			}
			sp = reopenRouterHub(t, sp)
			sp.tick(t.Context())
			if !strings.Contains(sp.routerProblem, "新开会话") || chatEvents(sp) != ev || len(old.said) != 1 {
				t.Errorf("after reopening: problem = %q, timeline = %q, prompts = %q", sp.routerProblem, chatEvents(sp), old.said)
			}
		})
	}
}

func TestTransientStopsStillRetry(t *testing.T) {
	for _, line := range []string{
		"API Error: 429 Too Many Requests",
		"unexpected status 500 Internal Server Error",
		"unexpected status 502 Bad Gateway",
		"stream disconnected before completion",
		"API Error: connect ETIMEDOUT",
	} {
		t.Run(line, func(t *testing.T) {
			sp, w := resumeTestSuper()
			now := time.Now()
			sp.workerStoppedLocked(w, line, "", now)
			if w.Resumed != 1 || !w.ResumeAt.Equal(now.Add(routerRetryWait[0])) || len(routerHeard(sp)) != 0 {
				t.Fatalf("worker recovery = %s, at %v, attempts %d", w.recovery(), w.ResumeAt, w.Resumed)
			}

			f := newFakeHerdr(t)
			sp = newRouterTestSuper(t, f)
			pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
			old := f.panes[pane]
			old.sim = true
			if _, _, err := sp.sayLocked("first request", "", "", ""); err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			old.sim, old.status, old.screen = false, "idle", old.simScreen()+"\n"+line+"\n❯"
			ageRouterTurn(t, sp, false)
			sp.tick(t.Context())
			turn := sp.routerTurn
			if turn == nil || !turn.Failed || turn.Alerted || turn.RetryAt.IsZero() || len(old.said) != 1 {
				t.Fatalf("Router recovery = %+v, prompts = %q", turn, old.said)
			}
			ageRouterTurn(t, sp, true)
			old.onPrompt = func(text string) {
				old.screen = "❯ " + text + "\nContinuing the task\n❯"
				old.box = text
				old.enter()
			}
			sp.routerSettled(t.Context(), pane)
			if sp.routerTurn.Retries != 1 || len(old.said) != 2 || !strings.HasPrefix(old.said[1], routerRetryMark) {
				t.Fatalf("Router retry = %+v, prompts = %q", sp.routerTurn, old.said)
			}
		})
	}

	t.Run("400 context length exceeded is not misclassified as 413", func(t *testing.T) {
		const line = "API Error: 400 context length exceeded"
		if got := classifyStop(line); got != stopHandOff {
			t.Fatalf("classifyStop(%q) = %d, want stopHandOff (%d)", line, got, stopHandOff)
		}
		sp, w := resumeTestSuper()
		now := time.Now()
		sp.workerStoppedLocked(w, line, "", now)
		if w.Resumed != 0 || !w.ResumeAt.IsZero() || w.recovery() != "error" || len(routerHeard(sp)) != 1 || strings.Contains(chatEvents(sp), "413") {
			t.Fatalf("worker recovery = %s, at %v, attempts %d, heard %q", w.recovery(), w.ResumeAt, w.Resumed, routerHeard(sp))
		}
		f := newFakeHerdr(t)
		sp = newRouterTestSuper(t, f)
		pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
		old := f.panes[pane]
		old.sim = true
		if _, _, err := sp.sayLocked("first request", "", "", ""); err != nil {
			t.Fatal(err)
		}
		sp.tick(t.Context())
		old.sim, old.status, old.screen = false, "idle", old.simScreen()+"\n"+line+"\n❯"
		ageRouterTurn(t, sp, false)
		sp.tick(t.Context())
		turn := sp.routerTurn
		if turn == nil || !turn.Failed || !turn.Alerted || !turn.RetryAt.IsZero() || turn.Retries != 0 {
			t.Fatalf("Router permanent context error = %+v", turn)
		}
		ev := chatEvents(sp)
		if strings.Contains(ev, "413") || !strings.Contains(ev, "上下文超出模型限制") {
			t.Fatalf("unexpected context-exceeded notice: %q", ev)
		}
	})
}
