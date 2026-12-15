package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func appendUntrackedTestLog(t *testing.T, path string, row map[string]any) {
	t.Helper()
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestUntrackedFirstDeliveryStrictReadBack(t *testing.T) {
	setupRouter := func(t *testing.T, status string) (*fakeHerdr, *Super, *fakePane) {
		t.Helper()
		wait := promptConfirmWait
		promptConfirmWait = 400 * time.Millisecond
		t.Cleanup(func() { promptConfirmWait = wait })
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
		p := f.panes[paneID]
		p.sim, p.status, p.screen = false, status, "────\n❯\n────\n"
		return f, sp, p
	}

	t.Run("busy_router_no_evidence_fails_without_repaste", func(t *testing.T) {
		for _, source := range []string{"worker", "timer"} {
			t.Run(source, func(t *testing.T) {
				f, sp, _ := setupRouter(t, "working")
				tr := sp.Ingest(source, mainThread, "worker-1", "important status", "", routerName, "")
				if tr.Receipt != nil {
					t.Fatalf("expected untracked trigger, got receipt=%+v", tr.Receipt)
				}
				sp.deliver(t.Context(), routerName, []*Trigger{tr})
				if tr.Status != "failed" || len(tr.Targets) != 0 {
					t.Fatalf("%s trigger = %s (%v), want failed", source, tr.Status, tr.Targets)
				}
				if f.count("pane.send_text") != 0 {
					t.Fatalf("%s resent on busy pane: pastes=%d", source, f.count("pane.send_text"))
				}
				if ev := chatEvents(sp); !strings.Contains(ev, "没能把消息送进 Collie 的终端（#"+tr.ID+"）") {
					t.Fatalf("missing visible failure event for #%s:\n%s", tr.ID, ev)
				}
			})
		}
	})

	t.Run("busy_router_state_seq_change_without_probe_fails_without_repaste", func(t *testing.T) {
		f, sp, p := setupRouter(t, "working")
		p.onPrompt = func(string) {
			p.status = "idle"
			p.seq++
		}
		tr := sp.Ingest("worker", mainThread, "worker-1", "done report", "", routerName, "")
		sp.deliver(t.Context(), routerName, []*Trigger{tr})
		if tr.Status != "failed" || len(tr.Targets) != 0 {
			t.Fatalf("trigger = %s (%v), want failed when busy router finished prior turn without taking event", tr.Status, tr.Targets)
		}
		if f.count("pane.send_text") != 0 {
			t.Fatalf("repasted after state change: pastes=%d", f.count("pane.send_text"))
		}
	})

	t.Run("assistant_log_mention_does_not_confirm_untracked_delivery", func(t *testing.T) {
		f, sp, p := setupRouter(t, "working")
		withLog(t, sp, p)
		tr := sp.Ingest("worker", mainThread, "worker-1", "milestone report", "", routerName, "")
		p.onPrompt = func(string) {
			appendUntrackedTestLog(t, p.log, map[string]any{
				"type": "assistant",
				"message": map[string]any{
					"role":    "assistant",
					"content": []map[string]any{{"type": "text", "text": "Mentioned earlier:\n#" + tr.ID + " · chat:main"}},
				},
			})
		}
		sp.deliver(t.Context(), routerName, []*Trigger{tr})
		if tr.Status != "failed" {
			t.Fatalf("assistant log mention falsely confirmed delivery: status=%s", tr.Status)
		}
		if f.count("pane.send_text") != 0 {
			t.Fatalf("unexpected repaste on busy pane: %d", f.count("pane.send_text"))
		}
	})

	t.Run("user_queue_log_record_confirms_busy_router_delivery", func(t *testing.T) {
		f, sp, p := setupRouter(t, "working")
		withLog(t, sp, p)
		tr := sp.Ingest("worker", mainThread, "worker-1", "milestone report", "", routerName, "")
		p.onPrompt = func(s string) {
			appendUntrackedTestLog(t, p.log, map[string]any{
				"type":      "queue-operation",
				"operation": "enqueue",
				"content":   s,
			})
		}
		sp.deliver(t.Context(), routerName, []*Trigger{tr})
		if tr.Status != "delivered" || len(tr.Targets) != 0 {
			t.Fatalf("structured enqueue log did not confirm busy delivery: status=%s targets=%v", tr.Status, tr.Targets)
		}
		if f.count("pane.send_text") != 0 {
			t.Fatalf("unexpected repaste: %d", f.count("pane.send_text"))
		}
	})

	t.Run("missing_screen_baseline_requires_log_evidence", func(t *testing.T) {
		for _, logWrites := range []bool{false, true} {
			name := "unconfirmed"
			if logWrites {
				name = "confirmed_by_log"
			}
			t.Run(name, func(t *testing.T) {
				f, sp, p := setupRouter(t, "idle")
				withLog(t, sp, p)
				p.onPrompt = func(s string) {
					if logWrites {
						appendUntrackedTestLog(t, p.log, map[string]any{
							"type":    "user",
							"message": map[string]any{"role": "user", "content": s},
						})
					}
				}
				var reads atomic.Int32
				sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
					c, err := f.dial(ctx)
					if err != nil {
						return nil, err
					}
					return &hookPaneReadConn{
						Conn:  c,
						reads: &reads,
						onRead: func(n int) error {
							if n == 1 {
								return errors.New("baseline pane.read failed")
							}
							return nil
						},
					}, nil
				}
				err := sp.s.herdr.promptEvent(t.Context(), "router:p1", brief, "#t7 · ")
				if logWrites {
					if err != nil {
						t.Fatalf("expected structured log confirmation without screen baseline, got err=%v", err)
					}
				} else {
					var he *HerdrError
					if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" {
						t.Fatalf("err=%v, want prompt_unconfirmed when screen baseline failed and log has no match", err)
					}
				}
				if f.count("pane.send_text") != 0 {
					t.Fatalf("unexpected repaste without screen baseline: %d", f.count("pane.send_text"))
				}
			})
		}
	})

	t.Run("idle_drop_still_resends_once", func(t *testing.T) {
		f, sp, p := setupRouter(t, "idle")
		p.sim = true
		p.dropPrompts = 1
		tr := sp.Ingest("timer", mainThread, "timer", "daily reminder", "", routerName, "")
		sp.deliver(t.Context(), routerName, []*Trigger{tr})
		if tr.Status != "delivered" || f.count("pane.send_text") != 1 {
			t.Fatalf("idle drop did not resend once: status=%s pastes=%d", tr.Status, f.count("pane.send_text"))
		}
	})
}

func TestRecoverDeliveriesUntrackedRequiresStructuredLogEntry(t *testing.T) {
	for _, assistantOnly := range []bool{true, false} {
		name := "user_input_confirms"
		if assistantOnly {
			name = "assistant_mention_ignored"
		}
		t.Run(name, func(t *testing.T) {
			_, sp, p := simAgent(t)
			withLog(t, sp, p)
			sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1"}
			tr := sp.Ingest("timer", mainThread, "timer", "check job", "", "worker-1", "")
			if !sp.beginDeliveryLocked("worker-1", "wA:p1", []*Trigger{tr}, false) {
				t.Fatal("beginDeliveryLocked failed")
			}
			if assistantOnly {
				appendUntrackedTestLog(t, p.log, map[string]any{
					"type": "assistant",
					"message": map[string]any{
						"role":    "assistant",
						"content": []map[string]any{{"type": "text", "text": "Referring to\n#" + tr.ID + " · chat:main"}},
					},
				})
			} else {
				appendUntrackedTestLog(t, p.log, map[string]any{
					"type":    "user",
					"message": map[string]any{"role": "user", "content": "[collie] 1 new event\n\n#" + tr.ID + " · chat:main · timer\n  check job"},
				})
			}
			live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "claude", Status: "idle"}}
			sp.recoverDeliveries(t.Context(), map[string]bool{}, live)
			want := "delivered"
			if assistantOnly {
				want = "failed"
			}
			if tr.Status != want {
				t.Fatalf("recoverDeliveries status=%s, want %s", tr.Status, want)
			}
		})
	}
}
