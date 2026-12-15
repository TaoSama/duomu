package duomu

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestWorkerActiveStatusNotMisjudgedDoneAllKinds(t *testing.T) {
	cases := []struct {
		name string
		kind string
		busy string
		idle string
	}{
		{
			name: "antigravity-queued-and-plan-steps",
			kind: "antigravity",
			busy: strings.Join([]string{
				"⠋ Running verification (step 2/6)... (12s · esc to cancel)",
				"┌──────────────────────────┐",
				"│ 1. Done                  │",
				"│ 2. Running tests         │",
				"└──────────────────────────┘",
				"──────────────────────────",
				">",
				"──────────────────────────",
				"▸ [collie] 1 new event... (alt+m to send immediately)",
				"  Press up to edit queued messages   auto",
			}, "\n"),
			idle: "● All 6 steps complete.\n──────────────────────────\n>\n──────────────────────────\n? for shortcuts   auto",
		},
		{
			name: "claude-working-spinner-and-interrupt-hint",
			kind: "claude",
			busy: strings.Join([]string{
				"✶ Pondering… (18s · ↓ 1.4k tokens · esc to interrupt)",
				"",
				"──────────────────────────",
				"❯ ",
				"──────────────────────────",
				"  ⏵⏵ bypass permissions on · esc to interrupt",
			}, "\n"),
			idle: "● Done.\n──────────────────────────\n❯ \n──────────────────────────\n  ? for shortcuts",
		},
		{
			name: "codex-working-and-queued",
			kind: "codex",
			busy: strings.Join([]string{
				"• Working (14s • esc to interrupt)",
				"↳ [collie] 1 new event...",
				"  alt + ↑ edit",
				"› Ask Codex to do anything",
			}, "\n"),
			idle: "• Finished checks.\n› Ask Codex to do anything",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, sp, pane := simAgent(t)
			sp.st.Settings.Paused = true
			pane.kind = tc.kind
			pane.status = "done"
			pane.detection = tc.busy
			pane.screen = tc.busy
			w := &Worker{Name: "worker-1", Kind: tc.kind, Thread: mainThread, Topic: "修复状态", Status: "working", PaneID: "wA:p1", CreatedAt: time.Now()}
			sp.st.Workers[w.Name] = w

			sp.tick(context.Background())

			if w.Status != "working" {
				t.Fatalf("worker status = %q, want working", w.Status)
			}
			topics := sp.topicViewsLocked(nil)
			if len(topics) != 1 || topics[0].State != topicDoing {
				t.Fatalf("topic state = %+v, want doing", topics)
			}
			if list := sp.List(); !strings.Contains(list, "working") {
				t.Fatalf("collie list did not show working:\n%s", list)
			}
			if show, ok := sp.Show(context.Background(), w.Name, 0); !ok || !strings.Contains(show, "status: working") {
				t.Fatalf("collie show did not show working:\n%s", show)
			}

			pane.detection = tc.idle
			pane.screen = tc.idle
			sp.tick(context.Background())
			if w.Status != "done" {
				t.Fatalf("settled worker stuck at %q, want done", w.Status)
			}
		})
	}
}

func TestWorkerBackgroundWaitKeepsTopicDoingAndShowsWaiting(t *testing.T) {
	_, sp, pane := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Topic: "后台任务", Status: "working", PaneID: "wA:p1", CreatedAt: time.Now()}
	sp.st.Workers[w.Name] = w

	pane.status = "done"
	pane.detection = "● Shell started\n❯\n  ⏵⏵ bypass permissions on · 1 shell"
	sp.tick(context.Background())
	sp.tick(context.Background())

	if w.Background == nil || !w.Background.clearAt.IsZero() {
		t.Fatalf("expected active background wait, got %+v", w.Background)
	}
	if !workerRunning(w) {
		t.Fatal("worker with active background wait must still count as running")
	}
	topics := sp.topicViewsLocked(nil)
	if len(topics) != 1 || topics[0].State != topicDoing {
		t.Fatalf("topic flipped to done while background work active: %+v", topics)
	}
	if list := sp.List(); !strings.Contains(list, "waiting") {
		t.Fatalf("collie list should report waiting:\n%s", list)
	}
	if show, ok := sp.Show(context.Background(), w.Name, 0); !ok || !strings.Contains(show, "status: waiting") {
		t.Fatalf("collie show should report waiting:\n%s", show)
	}
	summary := summarizeWorkers([]*Worker{w}, nil)
	if len(summary) != 1 || summary[0].Status != "waiting" {
		t.Fatalf("workerSummary status = %+v, want waiting", summary)
	}
}

func TestReviewR1CompletedBrailleOutput(t *testing.T) {
	_, sp, pane := simAgent(t)
	sp.st.Settings.Paused = true
	pane.kind = "antigravity"
	pane.status = "done"
	pane.detection = strings.Join([]string{
		"⠿ Completed test A",
		"──────────────────────────",
		">",
		"──────────────────────────",
		"? for shortcuts   auto · model",
	}, "\n")
	pane.screen = pane.detection

	if screenWorking("antigravity", pane.detection) {
		t.Fatal("completed braille output without active run hint was misclassified as working")
	}

	w := &Worker{Name: "worker-1", Kind: "antigravity", Thread: mainThread, Topic: "完成校验", Status: "working", PaneID: "wA:p1", CreatedAt: time.Now()}
	sp.st.Workers[w.Name] = w
	sp.tick(context.Background())
	if w.Status != "done" {
		t.Fatalf("completed worker stuck at %q, want done", w.Status)
	}
}

// Review r2 P1 #4: completed output lines mentioning "(press ctrl+c ...)" must
// not be mistaken for active CLI Esc run chrome.
func TestReviewR2CompletedBrailleWithCtrlC(t *testing.T) {
	cases := []struct {
		name   string
		kind   string
		screen string
	}{
		{
			name: "agy-braille-with-ctrl-c-and-idle-footer",
			kind: "antigravity",
			screen: strings.Join([]string{
				"⠿ Completed test A (press ctrl+c to copy)",
				"──────────────────────────",
				">",
				"──────────────────────────",
				"? for shortcuts   auto · model",
			}, "\n"),
		},
		{
			name: "agy-braille-with-ctrl-c-no-footer",
			kind: "agy",
			screen: "⠿ Completed test A (press ctrl+c to copy)\n──────────────────────────\n>\n──────────────────────────",
		},
		{
			name: "claude-spinner-char-with-ctrl-c-prose",
			kind: "claude",
			screen: "✶ Copy snippet (press ctrl+c to copy)\n────────\n❯ \n────────\n  ? for shortcuts",
		},
		{
			name: "codex-bullet-with-ctrl-c-prose",
			kind: "codex",
			screen: "• Done (press ctrl+c to exit)\n› Ask Codex to do anything",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if screenWorking(tc.kind, tc.screen) {
				t.Fatalf("%s misclassified completed ctrl+c prose as working", tc.name)
			}
		})
	}
}

type failDetectionConn struct {
	net.Conn
}

func (c *failDetectionConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"pane.read"`)) && bytes.Contains(p, []byte(`"detection"`)) {
		return 0, errors.New("simulated detection read failure")
	}
	return c.Conn.Write(p)
}

func injectDetectionReadError(f *fakeHerdr, sp *Super) {
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c, err := f.dial(ctx)
		if err != nil {
			return nil, err
		}
		return &failDetectionConn{Conn: c}, nil
	}
}

// Review r2 P1 #2: when the detection approval check fails, both queue-flush
// shortcuts and pre-retry draft Enter must fail closed (zero keys sent).
func TestReviewR2DetectionErrorBlocksKeys(t *testing.T) {
	t.Run("flushQueuedPrompt-fails-closed-on-detection-error", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		pane.kind = "agy"
		pane.sim = false
		pane.status = "working"
		pane.screen = strings.Join([]string{
			"⠋ Running... (4s · esc to cancel)",
			"────────",
			">",
			"────────",
			"▸ [collie] #t1 · chat:main (alt+m to send immediately)",
			"  Press up to edit queued messages   auto",
		}, "\n")
		injectDetectionReadError(f, sp)

		before := promptLook{kind: "agy", status: "working"}
		if err := sp.s.herdr.flushQueuedPrompt(context.Background(), "wA:p1", "#t1 · ", before); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if f.count("pane.send_keys") != 0 {
			t.Fatalf("sent shortcut keys despite detection read error: send_keys=%d", f.count("pane.send_keys"))
		}
	})

	t.Run("checkBeforeRetry-draft-enter-fails-closed-on-detection-error", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
		promptConfirmWait = 500 * time.Millisecond
		routerSendRetryWaits = []time.Duration{5 * time.Second}
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			routerSendRetryWaits = origWaits
		})

		now := time.Now().Add(-time.Hour)
		sp.nowFn = func() time.Time { return now }
		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "codex"
		pane.kind = "codex"
		pane.sim = false
		pane.status = "idle"
		pane.screen = "› Ask Codex to do anything"

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "codex", Status: "idle"}}
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)

		pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n  ? for shortcuts"
		injectDetectionReadError(f, sp)

		now = tr.RetryAt
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("pane.send_keys") != 0 || f.count("agent.prompt") != 1 {
			t.Fatalf("injected Enter or re-pasted despite detection read error: keys=%d prompts=%d",
				f.count("pane.send_keys"), f.count("agent.prompt"))
		}
	})
}
