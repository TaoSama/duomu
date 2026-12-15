package duomu

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sendFailure = "⚠ Send Message Error\n  ⎿  Failed to start a conversation: backend returned an empty conversation id"

func TestSendMessageErrorScreen(t *testing.T) {
	for _, check := range []struct {
		name   string
		screen string
		want   bool
	}{
		{"rejected", "❯ request\n" + sendFailure + "\n❯", true},
		{"framed empty input", "> request\n" + sendFailure + "\n╭─────────╮\n│ >       │\n╰─────────╯", true},
		{"framed placeholder", "> request\n" + sendFailure + "\n│ > Type your message... │", true},
		{"bare placeholder", "> request\n" + sendFailure + "\n> Ask anything", true},
		{"input box not painted", "> request\n" + sendFailure, true},
		{"ordinary output", "❯ request\n● The log mentioned Send Message Error and backend returned an empty conversation id.\n❯", false},
		{"quoted diagnostic", "❯ request\n● The log contains:\n  " + strings.ReplaceAll(sendFailure, "\n", "\n  ") + "\n❯", false},
		{"old error", sendFailure + "\n❯ new request\n● Completed the task.\n❯", false},
		{"idle", "❯", false},
	} {
		t.Run(check.name, func(t *testing.T) {
			if got := agentStopLine(check.screen, ""); (got != "") != check.want {
				t.Errorf("worker stop = %q, want match %v", got, check.want)
			}
			if got, kind := routerScreenError(check.screen, false); (got != "") != check.want || kind != stopBlip {
				t.Errorf("Router stop = %q (%v), want match %v", got, kind, check.want)
			}
		})
	}
}

func TestWorkerRetriesRejectedInitialBrief(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		name := "recovers"
		if exhausted {
			name = "exhausted"
		}
		t.Run(name, func(t *testing.T) {
			_, sp, pane := simAgent(t)
			w := &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "original task brief"}
			sp.st.Workers[w.Name] = w
			sp.st.Settings.Paused = false
			pane.kind, pane.sim, pane.screen = "agy", false, "❯"
			event := sp.Ingest("system", w.Thread, routerName, workerBrief("collie", w), "", w.Name, w.Name)
			trackReceipt(&Entry{ID: "e-receipt"}, event, w.Name, "")
			var sent []string
			pane.onPrompt = func(s string) {
				sent = append(sent, s)
				if exhausted || len(sent) == 1 {
					// The CLI rejected it without showing an event echo or turning working.
					pane.screen = strings.TrimSuffix(pane.screen, "❯") + sendFailure + "\n❯"
				} else {
					pane.screen += " " + s + "\n❯"
					pane.status = "working"
				}
			}
			sp.tick(t.Context())
			if len(sent) != 1 || w.recovery() != "retrying" || event.Status != "queued" {
				t.Fatalf("first rejection: sends=%d recovery=%q trigger=%s", len(sent), w.recovery(), event.Status)
			}
			sp.tick(t.Context())
			if len(sent) != 1 {
				t.Fatalf("retried before backoff: %d sends", len(sent))
			}
			retries := 1
			if exhausted {
				retries = len(routerRetryWait)
			}
			for i := 0; i < retries; i++ {
				w.ResumeAt = time.Now().Add(-time.Second)
				sp.tick(t.Context())
			}
			if len(sent) != 1+retries {
				t.Fatalf("sends=%d, want %d", len(sent), 1+retries)
			}
			seenNonces := map[string]bool{}
			for i, s := range sent {
				base, marker := splitRetryMarker(s)
				if base != sent[0] || !strings.Contains(s, w.Task) || !strings.Contains(s, "#"+event.ID+" · ") {
					t.Fatalf("retry replaced or changed initial dispatch: %q", s)
				}
				if i > 0 && (marker == "" || seenNonces[marker]) {
					t.Fatalf("retry %d missing unique marker: %q", i, s)
				}
				if marker != "" {
					seenNonces[marker] = true
				}
			}
			if exhausted {
				if w.recovery() != "error" || event.Status != "failed" || !activityContains(t, sp.db, "Send Message Error") {
					t.Fatalf("exhausted: recovery=%q trigger=%s activity=%v", w.recovery(), event.Status, activityRows(t, sp.db))
				}
				if !routerHasWorkerError(sp, w.Name) {
					t.Fatal("Router did not receive the worker error")
				}
			} else if event.Status != "delivered" || w.Resumed != 0 {
				t.Fatalf("successful retry: trigger=%s count=%d", event.Status, w.Resumed)
			}
		})
	}
}

func routerHasWorkerError(sp *Super, name string) bool {
	for _, tr := range sp.st.Triggers {
		if tr.Source == "worker" && tr.From == name && strings.Contains(tr.Text, "stopped on an error") {
			return true
		}
	}
	return false
}

func TestRouterRetriesRejectedDelivery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.bin = filepath.Join(sp.dir, "bin", "collie")
	pane := f.panes[f.add("router", routerLabel, routerName, "agy", sp.routerDir())]
	pane.screen = "❯"
	var sent []string
	pane.onPrompt = func(s string) {
		sent = append(sent, s)
		if len(sent) == 1 {
			pane.screen = sendFailure + "\n❯"
		} else {
			pane.screen += " " + s + "\n❯"
			pane.status = "working"
		}
	}
	_, tr, err := sp.sayLocked("original Router event", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if turn := sp.routerTurn; len(sent) != 1 || turn == nil || turn.RetryAt.IsZero() || tr.Status != "queued" {
		t.Fatalf("first Router rejection: sends=%d turn=%+v trigger=%s", len(sent), turn, tr.Status)
	}
	sp = reopenRouterHub(t, sp)
	saved := sp.st.trigger(tr.ID)
	ageRouterTurn(t, sp, true)
	sp.tick(t.Context())
	base, marker := "", ""
	if len(sent) == 2 {
		base, marker = splitRetryMarker(sent[1])
	}
	if len(sent) != 2 || sent[0] != base || marker == "" || saved.Status != "delivered" {
		t.Fatalf("Router retry: sends=%q trigger=%s", sent, saved.Status)
	}
}

func splitRetryMarker(s string) (base, marker string) {
	at := strings.Index(s, " · [retry:")
	if at < 0 {
		return s, ""
	}
	end := strings.IndexByte(s[at:], ']')
	if end < 0 {
		return s, ""
	}
	return s[:at] + s[at+end+1:], s[at+len(" · ") : at+end+1]
}

func TestRejectedBriefDoesNotReplayAmbiguousRetry(t *testing.T) {
	_, sp, pane := simAgent(t)
	w := &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "original task brief"}
	sp.st.Workers[w.Name] = w
	sp.st.Settings.Paused = false
	pane.kind, pane.sim, pane.screen = "agy", false, "❯"
	event := sp.Ingest("system", w.Thread, routerName, workerBrief("collie", w), "", w.Name, w.Name)
	trackReceipt(&Entry{}, event, w.Name, "")
	sends := 0
	pane.onPrompt = func(string) {
		sends++
		if sends == 1 {
			pane.screen = sendFailure + "\n❯"
		}
	}
	sp.tick(t.Context())
	w.ResumeAt = time.Now().Add(-time.Second)
	sp.tick(t.Context())
	expireTestReceipt(t, sp, event, w.Name)
	sp.tick(t.Context())
	if sends != 2 || event.Receipt.State != "unknown" || w.recovery() != "" {
		t.Fatalf("ambiguous retry: sends=%d receipt=%s recovery=%q", sends, event.Receipt.State, w.recovery())
	}
}

func TestWorkerContinuesAfterMidTurnSendError(t *testing.T) {
	_, sp, pane := simAgent(t)
	w := &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, Status: "working", PaneID: "wA:p1", Session: "existing"}
	sp.st.Workers[w.Name] = w
	sp.st.Settings.Paused = false
	pane.kind, pane.sim, pane.screen = "agy", false, sendFailure+"\n❯"
	pane.onPrompt = func(s string) { pane.said = append(pane.said, s); pane.status = "working"; pane.seq++ }
	sp.tick(t.Context())
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(t.Context())
	if w.ResumeAt.IsZero() {
		t.Fatal("mid-turn failure did not schedule a retry")
	}
	w.ResumeAt = time.Now().Add(-time.Second)
	sp.tick(t.Context())
	if len(pane.said) != 1 || !strings.HasPrefix(pane.said[0], workerResumeMark+" (resume-") {
		t.Fatalf("mid-turn retry sent %q", pane.said)
	}
}

func TestRouterRetriesSettledSendError(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.panes[f.add("router", routerLabel, routerName, "agy", sp.routerDir())]
	pane.sim = true
	_, tr, err := sp.sayLocked("work already in the session", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if tr.Status != "delivered" {
		t.Fatalf("initial delivery: %s", tr.Status)
	}
	pane.sim, pane.status = false, "idle"
	pane.screen = "❯ " + pane.said[0] + "\n⚠ Send Message Error\n  ⎿  Connection dropped\n❯"
	ageRouterTurn(t, sp, false)
	sp.tick(t.Context())
	if turn := sp.routerTurn; turn == nil || !turn.Failed || turn.RetryAt.IsZero() {
		t.Fatalf("settled Router error did not back off: %+v", turn)
	}
	pane.onPrompt = func(s string) { pane.said = append(pane.said, s); pane.status = "working"; pane.seq++ }
	ageRouterTurn(t, sp, true)
	sp.tick(t.Context())
	if len(pane.said) != 2 || !strings.HasPrefix(pane.said[1], routerRetryMark) {
		t.Fatalf("expected one Router continuation; got %q", pane.said)
	}
}

func TestAcceptedBriefIgnoresOldSendError(t *testing.T) {
	_, sp, pane := simAgent(t)
	w := &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "new task"}
	sp.st.Workers[w.Name] = w
	sp.st.Settings.Paused = false
	pane.kind, pane.sim, pane.screen = "agy", false, sendFailure+"\n❯"
	event := sp.Ingest("system", w.Thread, routerName, workerBrief("collie", w), "", w.Name, w.Name)
	trackReceipt(&Entry{}, event, w.Name, "")
	var sends int
	pane.onPrompt = func(s string) {
		sends++
		pane.screen += " " + s + "\n● Completed the task.\n❯"
		pane.completionSeq++
	}
	sp.tick(t.Context())
	if event.Status != "delivered" || w.recovery() != "" {
		t.Fatalf("clean delivery: trigger=%s recovery=%q", event.Status, w.recovery())
	}
	sp.tick(t.Context())
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(t.Context())
	if sends != 1 || w.recovery() != "" || !strings.Contains(chatEvents(sp), "完成了一轮") {
		t.Fatalf("clean settlement: sends=%d recovery=%q events=%q", sends, w.recovery(), chatEvents(sp))
	}
}

func TestSendMessageErrorAfterScreenRefresh(t *testing.T) {
	const probe = "#t2 · "
	before := (promptLook{kind: "agy", status: "idle", seq: 2}).with(sendFailure+"\n❯", probe)
	after := before.with("❯ input\n"+probe+"original brief\n"+sendFailure+"\n❯", probe)
	after.seq++
	if !after.rejectedAfter(before) || after.sendErrors != before.sendErrors {
		t.Fatalf("fresh rejection after the previous warning scrolled away: before=%+v after=%+v", before, after)
	}
	before = after
	after = before.with("❯ input\n"+probe+"original brief\nwrapped continuation\n"+sendFailure+"\n❯", probe)
	after.seq++
	if !after.rejectedAfter(before) || after.sendErrors != before.sendErrors || after.seen != before.seen {
		t.Fatalf("rejection in a redrawn frame with the same probe count: before=%+v after=%+v", before, after)
	}
	stale := before.with(before.errorFrame+"\n│ > Type your message... │", probe)
	stale.seq++
	if stale.rejectedAfter(before) {
		t.Fatal("a state sequence change alone made the unchanged warning look new")
	}
}
