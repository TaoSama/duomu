package duomu

import (
	"strings"
	"testing"
)

func TestRouterCancelsScheduledRetryWhenLoginIsRequired(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[pane]
	p.sim = true
	queueRouterChat(t, sp, "request")
	sp.tick(t.Context())
	p.sim, p.status, p.screen = false, "idle", "429\n❯"
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn.RetryAt.IsZero() {
		t.Fatal("429 did not schedule a retry")
	}
	ageRouterTurn(t, sp, true)
	p.screen = "Not logged in\n❯"
	sp.routerSettled(t.Context(), pane)
	turn := sp.routerTurn
	if turn == nil || !turn.Alerted || !turn.RetryAt.IsZero() || turn.FailReason != "Not logged in" || f.count("agent.prompt") != 1 {
		t.Fatalf("scheduled retry survived login failure: %+v, prompts=%d", turn, f.count("agent.prompt"))
	}
}

func TestRouterScreenErrorClaudeProviderMarkers(t *testing.T) {
	const footer = "\n\n✻ Worked for 0s\n\n────\n❯\n────"
	const failure = "API Error: Request rejected (429)"
	for _, marker := range []string{"⏺", "●", "∷"} {
		t.Run(marker, func(t *testing.T) {
			line := marker + " " + failure
			screen := "⏺ Read(notes.md)\n  ⎿  Read 12 lines\n" + line + footer
			if msg, kind := routerScreenError(screen, true); msg != failure || kind != stopQuota {
				t.Fatalf("stop = %q (%d), want %q", msg, kind, failure)
			}
			for _, screen := range []string{
				"⏺ Read(notes.md)\n  ⎿  Read 12 lines\n    " + line + footer,
				line + "\n⏺ Finished the request." + footer,
				"⏺ 排查结论：日志出现 " + line + footer,
				"⏺ 排查结论：\n  " + failure + footer,
				"⏺ 排查结论：\n  " + line + footer,
			} {
				if msg, _ := routerScreenError(screen, false); msg != "" {
					t.Fatalf("unexpected stop: %q", msg)
				}
			}
		})
	}
}

func TestRouterProviderErrorInterruptsDeliveredChat(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	agent := f.panes[pane]
	agent.sim = true
	_, event, err := sp.sayLocked("first request", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if event.Status != "delivered" || sp.routerTurn == nil {
		t.Fatalf("delivery did not open a Router turn: %s", event.Status)
	}

	const heading = "API Error: Request rejected (429) · 该会话绑定的账号当前额度不足"
	const detail = "可于 03:02 UTC 后重试"
	const failure = heading + " " + detail
	agent.sim, agent.status = false, "idle"
	agent.screen = "❯ " + agent.said[0] + "\n\n⏺ " + heading + "\n  " + detail + "\n\n✻ Cogitated for 0s\n\n────\n❯\n────"
	ageRouterTurn(t, sp, false)
	_, queued, err := sp.sayLocked("wait for recovery", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	turn := sp.routerTurn
	if turn == nil || !turn.Failed || turn.FailReason != failure || turn.RetryAt.IsZero() || queued.Status != "queued" || len(agent.said) != 1 {
		t.Fatalf("failed turn was lost or accepted more work: turn=%+v, next=%s", turn, queued.Status)
	}
	last := sp.st.Entries[len(sp.st.Entries)-1]
	if last.Tone != "error" || last.Thread != mainThread || !strings.Contains(last.Text, failure) {
		t.Fatalf("missing provider error in the main chat: %+v", last)
	}
	if receipt := sp.receiptViewLocked(event, nil); receipt.State != "interrupted" || receipt.Confirmed == nil || receipt.Retry {
		t.Fatalf("interrupted receipt lost read-back evidence or offers resend: %+v", receipt)
	}

	sp = reopenRouterHub(t, sp)
	if out, _ := sp.Show(t.Context(), event.ID, 0); !strings.Contains(out, "status: interrupted") {
		t.Fatalf("interruption did not survive reopening SQLite: %s", out)
	}
	if got := sp.st.Entries[len(sp.st.Entries)-1]; got.Text != last.Text || got.Tone != "error" {
		t.Fatalf("error entry did not survive reopening SQLite: %+v", got)
	}

	agent.screen = "❯ " + routerRetryMark + "\n⏺ Finished the request.\n❯"
	sp.routerSettled(t.Context(), pane)
	if out, _ := sp.Show(t.Context(), event.ID, 0); !strings.Contains(out, "status: delivered") {
		t.Fatalf("successful recovery left event interrupted: %s", out)
	}
}
