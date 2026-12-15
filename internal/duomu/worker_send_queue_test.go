package duomu

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQueuedPromptRecognitionAndImmediateSendAllKinds(t *testing.T) {
	t.Run("antigravity attributable queued below composer triggers alt+m and confirms", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		origConfirm, origFlush := promptConfirmWait, promptQueueFlushWait
		promptConfirmWait = 1200 * time.Millisecond
		promptQueueFlushWait = 1200 * time.Millisecond
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			promptQueueFlushWait = origFlush
		})

		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "antigravity"
		probe := receiptProbe(tr.ID)

		pane.kind = "antigravity"
		pane.sim = false
		pane.status = "done"
		pane.screen = strings.Join([]string{
			"● Step 2/6 running...",
			"────────────────────────────────────────",
			">",
			"────────────────────────────────────────",
			"▸ [collie] #t900 · earlier (alt+m to send immediately)",
			"  Press up to edit queued messages   auto · model",
		}, "\n")
		pane.onPrompt = func(string) {
			pane.screen = strings.Join([]string{
				"● Step 2/6 running...",
				"────────────────────────────────────────",
				">",
				"────────────────────────────────────────",
				"▸ [collie] #t900 · earlier (alt+m to send immediately)",
				"▸ [collie] " + probe + "chat:main (alt+m to send immediately)",
				"  Press up to edit queued messages   auto · model",
			}, "\n")
		}
		var sentKeys [][]string
		pane.onKeys = func(keys []string) {
			sentKeys = append(sentKeys, slices.Clone(keys))
			if slices.Equal(keys, []string{"alt+m"}) {
				pane.screen = strings.Join([]string{
					"● Step 2/6 running...",
					"────────────────────────────────────────",
					">",
					"────────────────────────────────────────",
					"▸ [collie] #t900 · earlier (alt+m to send immediately)",
					"  Press up to edit queued messages   auto · model",
				}, "\n")
			}
		}

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "delivered" || tr.Receipt == nil || tr.Receipt.State != "in_session" {
			t.Fatalf("antigravity queued prompt misjudged: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}
		if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{"alt+m"}) {
			t.Fatalf("expected one alt+m immediate-send, got %v", sentKeys)
		}
		if f.count("agent.prompt") != 1 {
			t.Fatalf("expected single prompt submit, got %d", f.count("agent.prompt"))
		}
	})

	t.Run("antigravity attributable queued above composer stays delivered even when mid-tool keeps queue", func(t *testing.T) {
		_, sp, pane := simAgent(t)
		origConfirm, origFlush := promptConfirmWait, promptQueueFlushWait
		promptConfirmWait = 1200 * time.Millisecond
		promptQueueFlushWait = 400 * time.Millisecond
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			promptQueueFlushWait = origFlush
		})

		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "agy"
		probe := receiptProbe(tr.ID)

		pane.kind = "agy"
		pane.sim = false
		pane.status = "working"
		pane.screen = "⠋ Running tool... (4s · esc to cancel)\n────────\n>\n────────\nesc to cancel   auto"
		pane.onPrompt = func(string) {
			pane.screen = strings.Join([]string{
				"⠋ Running tool... (5s · esc to cancel)",
				"▸ [collie] " + probe + "chat:main (alt+m to send immediately)",
				"────────",
				">",
				"────────",
				"  Press up to edit queued messages   auto",
			}, "\n")
		}
		var sentKeys [][]string
		pane.onKeys = func(keys []string) {
			sentKeys = append(sentKeys, slices.Clone(keys))
		}

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "delivered" || tr.Receipt == nil || tr.Receipt.State != "in_session" {
			t.Fatalf("queued prompt failed when tool did not preempt immediately: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}
		if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{"alt+m"}) {
			t.Fatalf("expected one alt+m attempt, got %v", sentKeys)
		}
	})

	t.Run("claude queued prompt triggers ctrl+x ctrl+s only when screen queue is attributable", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			viaLog   bool
			preview  func(probe string) string
			wantKeys int
		}{
			{"screen-attributable", false, func(probe string) string { return "▸ [collie] " + probe + "chat:main" }, 1},
			{"log-enqueue-with-attributable-screen", true, func(probe string) string { return "▸ [collie] " + probe + "chat:main" }, 1},
			{"log-enqueue-with-anonymous-screen-no-keys", true, func(string) string { return "▸ [collie] 1 new event..." }, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, sp, pane := simAgent(t)
				if tc.viaLog {
					withLog(t, sp, pane)
				}
				origConfirm, origFlush := promptConfirmWait, promptQueueFlushWait
				promptConfirmWait = 1200 * time.Millisecond
				promptQueueFlushWait = 1200 * time.Millisecond
				t.Cleanup(func() {
					promptConfirmWait = origConfirm
					promptQueueFlushWait = origFlush
				})

				tr := queueWorkerReceipt(t, sp)
				sp.st.Workers["worker-1"].Kind = "claude"
				probe := receiptProbe(tr.ID)

				pane.kind = "claude"
				pane.sim = false
				pane.status = "working"
				pane.screen = "✶ Thinking… (4s · esc to interrupt)\n────────\n❯ \n────────\n  esc to interrupt"
				pane.onPrompt = func(text string) {
					if tc.viaLog {
						appendClaudeQueueLog(t, pane.log, text)
					}
					pane.screen = strings.Join([]string{
						"✶ Thinking… (5s · esc to interrupt)",
						tc.preview(probe),
						"────────",
						"❯ ",
						"────────",
						"  Press up to edit queued messages · ctrl+x ctrl+s",
					}, "\n")
				}
				var sentKeys [][]string
				pane.onKeys = func(keys []string) {
					sentKeys = append(sentKeys, slices.Clone(keys))
					if slices.Equal(keys, []string{"ctrl+x", "ctrl+s"}) {
						pane.screen = "✶ Thinking… (6s · esc to interrupt)\n────────\n❯ \n────────\n  esc to interrupt"
					}
				}

				sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

				if tr.Status != "delivered" || tr.Receipt == nil || tr.Receipt.State != "in_session" {
					t.Fatalf("claude queued prompt misjudged: status=%s receipt=%+v", tr.Status, tr.Receipt)
				}
				if len(sentKeys) != tc.wantKeys {
					t.Fatalf("sentKeys=%v (len=%d), want %d", sentKeys, len(sentKeys), tc.wantKeys)
				}
				if tc.wantKeys == 1 && !slices.Equal(sentKeys[0], []string{"ctrl+x", "ctrl+s"}) {
					t.Fatalf("expected ctrl+x ctrl+s, got %v", sentKeys[0])
				}
			})
		}
	})

	t.Run("codex attributable queued steering confirms without sending interrupt keys", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen func(probe string) string
		}{
			{
				name: "arrow-queued-hint",
				screen: func(probe string) string {
					return strings.Join([]string{
						"• Working (12s • esc to interrupt)",
						"↳ [collie] " + probe + "chat:main",
						"  alt + ↑ edit",
						"› Ask Codex to do anything",
					}, "\n")
				},
			},
			{
				name: "submit-after-tool-call-header",
				screen: func(probe string) string {
					return strings.Join([]string{
						"• Working (12s • esc to interrupt)",
						"Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
						"  [collie] " + probe + "chat:main",
						"› Ask Codex to do anything",
					}, "\n")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				origConfirm := promptConfirmWait
				promptConfirmWait = 1200 * time.Millisecond
				t.Cleanup(func() { promptConfirmWait = origConfirm })

				tr := queueWorkerReceipt(t, sp)
				sp.st.Workers["worker-1"].Kind = "codex"
				probe := receiptProbe(tr.ID)

				pane.kind = "codex"
				pane.sim = false
				pane.status = "working"
				pane.screen = "• Working (10s • esc to interrupt)\n› Ask Codex to do anything"
				pane.onPrompt = func(string) {
					pane.screen = tc.screen(probe)
				}

				sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

				if tr.Status != "delivered" || tr.Receipt == nil || tr.Receipt.State != "in_session" {
					t.Fatalf("codex queued prompt misjudged: status=%s receipt=%+v", tr.Status, tr.Receipt)
				}
				if f.count("pane.send_keys") != 0 {
					t.Fatalf("codex must not send extra interrupt/flush keys, sent %d", f.count("pane.send_keys"))
				}
			})
		}
	})
}

func TestReviewR1UnrelatedQueue(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue string
	}{
		{"anonymous-truncated-collie", "▸ [collie] 1 new event... (alt+m to send immediately)"},
		{"other-event-id", "▸ [collie] #t999 · other event (alt+m to send immediately)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			origConfirm, origFlush := promptConfirmWait, promptQueueFlushWait
			promptConfirmWait = 700 * time.Millisecond
			promptQueueFlushWait = 400 * time.Millisecond
			t.Cleanup(func() {
				promptConfirmWait = origConfirm
				promptQueueFlushWait = origFlush
			})

			tr := queueWorkerReceipt(t, sp)
			sp.st.Workers["worker-1"].Kind = "antigravity"
			pane.kind = "antigravity"
			pane.sim = false
			pane.status = "done"
			pane.screen = "⠋ Running step... (5s · esc to cancel)\n────────\n>\n────────\nesc to cancel   auto"
			pane.onPrompt = func(string) {
				pane.screen = strings.Join([]string{
					"⠋ Running step... (6s · esc to cancel)",
					"────────",
					">",
					"────────",
					tc.queue,
					"  Press up to edit queued messages   auto",
				}, "\n")
			}

			sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

			if tr.Status == "delivered" || (tr.Receipt != nil && tr.Receipt.State == "in_session") {
				t.Fatalf("unrelated queue falsely confirmed delivery: status=%s receipt=%+v", tr.Status, tr.Receipt)
			}
			if f.count("pane.send_keys") != 0 {
				t.Fatalf("unrelated queue triggered shortcut keys: %d", f.count("pane.send_keys"))
			}
			if view := sp.receiptViewLocked(tr, nil); view.State != "sending" {
				t.Fatalf("expected deferred sending state, got %+v", view)
			}
			live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "antigravity", Status: "done"}}
			sp.reconcilePendingReceipts(context.Background(), time.Now().Add(time.Minute), live, nil)
			if tr.Status == "failed" {
				t.Fatalf("anonymous queue caused premature failure while pane was active")
			}
		})
	}
}

// Review r2 P1 #1: body references to another event ID and log-enqueue hits
// when the visible queue belongs to another event must never authorize shortcuts.
func TestReviewR2QueueAttributionSpoofing(t *testing.T) {
	t.Run("body-reference-does-not-spoof-envelope-id", func(t *testing.T) {
		items := []string{"[collie] #t900 · chat:main · report about #t7 · earlier"}
		if got := queuedPromptCount(items, "#t7 · "); got != 0 {
			t.Fatalf("body reference spoofed #t7 · : count=%d, want 0", got)
		}
		if got := queuedPromptCount(items, "#t900 · "); got != 1 {
			t.Fatalf("leading envelope #t900 · not recognized: count=%d, want 1", got)
		}
	})

	t.Run("log-hit-does-not-flush-other-queued-event", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		origConfirm, origFlush := promptConfirmWait, promptQueueFlushWait
		promptConfirmWait = 1200 * time.Millisecond
		promptQueueFlushWait = 400 * time.Millisecond
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			promptQueueFlushWait = origFlush
		})

		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "claude"
		pane.kind = "claude"
		pane.sim = false
		pane.status = "working"
		pane.screen = "✶ Thinking… (4s · esc to interrupt)\n────────\n❯ \n────────\n  esc to interrupt"
		pane.onPrompt = func(text string) {
			appendClaudeQueueLog(t, pane.log, text)
			// Screen queue holds a DIFFERENT event (#t900), while original queue was empty.
			pane.screen = strings.Join([]string{
				"✶ Thinking… (5s · esc to interrupt)",
				"▸ [collie] #t900 · other event",
				"────────",
				"❯ ",
				"────────",
				"  Press up to edit queued messages · ctrl+x ctrl+s",
			}, "\n")
		}

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("pane.send_keys") != 0 {
			t.Fatalf("flushed another event's queue item after log hit: send_keys=%d", f.count("pane.send_keys"))
		}
	})
}

func TestReviewR1FreshApproval(t *testing.T) {
	for _, kind := range []string{"agy", "claude"} {
		t.Run(kind, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			origFlush := promptQueueFlushWait
			promptQueueFlushWait = 400 * time.Millisecond
			t.Cleanup(func() { promptQueueFlushWait = origFlush })

			pane.kind = kind
			pane.sim = false
			pane.status = "blocked"
			pane.screen = cursorTrust
			pane.detection = cursorTrust

			before := promptLook{kind: kind, status: "working", queued: 0, queuedTotal: 0}
			if err := sp.s.herdr.flushQueuedPrompt(context.Background(), "wA:p1", "#t1 · ", before); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if f.count("pane.send_keys") != 0 {
				t.Fatalf("injected keys into fresh approval panel: send_keys=%d", f.count("pane.send_keys"))
			}
		})
	}

	t.Run("approval-appears-between-queue-read-and-flush", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		origConfirm, origFlush := promptConfirmWait, promptQueueFlushWait
		promptConfirmWait = 1200 * time.Millisecond
		promptQueueFlushWait = 400 * time.Millisecond
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			promptQueueFlushWait = origFlush
		})

		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "agy"
		probe := receiptProbe(tr.ID)
		pane.kind = "agy"
		pane.sim = false
		pane.status = "working"
		pane.screen = "⠋ Running... (3s · esc to cancel)\n────────\n>\n────────\nesc to cancel   auto"
		pane.onPrompt = func(string) {
			pane.screen = "⠋ Running... (4s · esc to cancel)\n────────\n>\n────────\n▸ [collie] " + probe + "chat:main (alt+m to send immediately)\n  Press up to edit queued messages   auto"
			pane.detection = cursorTrust
		}

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("pane.send_keys") != 0 {
			t.Fatalf("sent shortcut keys when approval appeared on detection screen: %d", f.count("pane.send_keys"))
		}
	})
}

func appendClaudeQueueLog(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	err = json.NewEncoder(f).Encode(map[string]any{
		"type": "queue-operation", "operation": "enqueue", "content": content,
	})
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
}
