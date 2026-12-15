package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type failSendKeysConn struct{ net.Conn }

func (c failSendKeysConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"pane.send_keys"`)) {
		return 0, errors.New("simulated send_keys transport timeout")
	}
	return c.Conn.Write(p)
}

type hookPaneReadConn struct {
	net.Conn
	reads  *atomic.Int32
	onRead func(n int) error
}

func (c *hookPaneReadConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"pane.read"`)) && bytes.Contains(p, []byte(`"recent"`)) {
		if err := c.onRead(int(c.reads.Add(1))); err != nil {
			return 0, err
		}
	}
	return c.Conn.Write(p)
}

func waitForSQLiteWaiter(t *testing.T, db *sql.DB, before int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if db.Stats().WaitCount > before {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("SQLite claim did not block on busy connection (wait_count stayed %d)", before)
}

func TestScreenPromptMultiLineAndCaseInsensitivePaste(t *testing.T) {
	const probe = "#t7 · "

	// Codex multi-line unsent prompt with "#t7 · " on continuation line 2 below "›".
	codexMultiline := "› [collie] 1 new event\n  #t7 · chat:main · chat · from you · 17:00\n  hello world\n\n  ? for shortcuts"
	got := screenPrompt(codexMultiline, probe, "codex")
	if got.typed != 1 || !got.probeTyped || got.seen != 0 {
		t.Fatalf("codex multiline unsent prompt read as %+v, want typed=1 probeTyped=true seen=0", got)
	}
	if !screenHasUnsentPrompt(codexMultiline, "[collie] 1 new event\n\n#t7 · chat:main", "codex") {
		t.Fatal("screenHasUnsentPrompt missed codex multiline unsent prompt")
	}

	// Case-insensitive [pasted content] / [pasted text] detection.
	for _, tc := range []struct {
		name, kind, screen string
	}{
		{"lowercase pasted content", "codex", "› [pasted content 1234 chars]\n  ? for shortcuts"},
		{"continuation pasted content", "claude", "────\n❯ draft\n  [Pasted Content 800 chars]\n────"},
		{"lowercase pasted text", "agy", "╭────╮\n│ > [pasted text #1 +5 lines]\n╰────╯"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			look := screenPrompt(tc.screen, probe, tc.kind)
			if look.typed < 1 || look.seen != 0 {
				t.Fatalf("%s: screenPrompt = %+v, want typed>=1 seen=0", tc.name, look)
			}
			if !screenHasUnsentPrompt(tc.screen, "unrelated", tc.kind) {
				t.Fatalf("%s: screenHasUnsentPrompt = false, want true", tc.name)
			}
		})
	}

	// Historical sent turn above empty composer must NOT trigger unsent detection.
	sentAboveEmpty := "› [collie] 1 new event #t7 · chat:main\n  hello\n\n›\n  ? for shortcuts"
	if screenHasUnsentPrompt(sentAboveEmpty, "[collie] 1 new event\n\n#t7 · chat:main", "codex") {
		t.Fatal("sent turn above empty composer triggered screenHasUnsentPrompt")
	}
}

func TestSyncPromptAnonymousCollapsedPasteNeverPressesEnter(t *testing.T) {
	// Two distinct 10-line drafts collapse to the exact same visible tag
	// "[Pasted text #1 +9 lines]". Without the delivery's event ID visible in
	// the box, both sync receipt read-back and plain Prompt must remain read-only.
	t.Run("awaitReceipt stays read-only on anonymous collapsed paste", func(t *testing.T) {
		f, sp, p := simAgent(t)
		p.sim, p.status = false, "idle"
		p.screen = "────\n❯\n────\n"
		p.onPrompt = func(string) {
			p.screen = "────\n❯ [Pasted text #1 +9 lines]\n────\n"
		}
		var receipt deliveryReceipt
		err := sp.s.herdr.prompt(t.Context(), "worker-1", brief, "#t7 · ", &receipt)
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" || he.Message != promptTyped.why() {
			t.Fatalf("err = %v, want prompt_unconfirmed(%q)", err, promptTyped.why())
		}
		if f.count("pane.send_keys") != 0 || f.count("pane.send_text") != 0 {
			t.Fatalf("anonymous collapsed paste sent terminal input: send_keys=%d send_text=%d",
				f.count("pane.send_keys"), f.count("pane.send_text"))
		}
	})

	t.Run("plain Prompt stays read-only on anonymous collapsed paste", func(t *testing.T) {
		f, sp, p := simAgent(t)
		p.dropEnters = 10
		err := promptOnce(t, sp, brief)
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" || he.Message != promptTyped.why() {
			t.Fatalf("err = %v, want prompt_unconfirmed(%q)", err, promptTyped.why())
		}
		if f.count("pane.send_keys") != 0 || f.count("pane.send_text") != 0 {
			t.Fatalf("plain Prompt pressed enter/resent on anonymous collapsed paste: send_keys=%d send_text=%d",
				f.count("pane.send_keys"), f.count("pane.send_text"))
		}
	})

	// Regression for ordinary sync prompt (receipt==nil): when the fresh
	// pre-Enter read sees the box replaced by an anonymous collapsed paste or
	// fails to read, Enter must NOT be pressed based on the earlier read.
	for _, mode := range []string{"replaced_with_anonymous_paste", "fresh_read_error"} {
		t.Run("sync prompt pre-enter fresh check/"+mode, func(t *testing.T) {
			f, sp, p := simAgent(t)
			promptConfirmWait = 50 * time.Millisecond
			p.sim, p.status, p.screen = false, "idle", "────\n❯\n────\n"
			p.onPrompt = func(string) {
				p.screen = "────\n❯ [collie] 1 new event\n  #t7 · chat:main\n────\n"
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
						// Read #1 = before, Read #2 = awaitPrompt (sees #t7), Read #3 = fresh pre-Enter check.
						if n == 3 {
							if mode == "fresh_read_error" {
								return errors.New("simulated pane.read failure")
							}
							f.mu.Lock()
							p.screen = "────\n❯ [Pasted text #1 +9 lines]\n────\n"
							f.mu.Unlock()
						}
						return nil
					},
				}, nil
			}
			err := sp.s.herdr.prompt(t.Context(), "wA:p1", brief, "#t7 · ", nil)
			var he *HerdrError
			if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" || he.Message != promptTyped.why() {
				t.Fatalf("%s: err = %v, want prompt_unconfirmed(%q)", mode, err, promptTyped.why())
			}
			if got := reads.Load(); got != 3 {
				t.Fatalf("%s: recent pane.read count = %d, want 3 (before, awaitPrompt, fresh pre-Enter)", mode, got)
			}
			if f.count("pane.send_keys") != 0 || f.count("pane.send_text") != 0 {
				t.Fatalf("%s: sent terminal input on stale screen: send_keys=%d send_text=%d",
					mode, f.count("pane.send_keys"), f.count("pane.send_text"))
			}
		})
	}

	if got := promptProbe("[collie] 1 new event\n\n#t7 · chat:main", ""); got != "#t7 · chat:main" {
		t.Fatalf("promptProbe skipped generic header = %q, want #t7 · chat:main", got)
	}
}

func TestReceiptReconcileRecoveryEnterAndGuards(t *testing.T) {
	t.Run("claims EnterSent before SendKeys and confirms on next poll", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		const paneID, worker = "wA:p1", "worker-1"
		tr := queueBatchReceipt(t, sp, paneID)
		submitted := receiptTime()
		if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
			!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), submitted) {
			t.Fatal("could not stage deferred receipt")
		}
		pane.kind, pane.sim, pane.status = "codex", false, "idle"
		pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n  check status\n\n  ? for shortcuts"
		persistedBeforeSend := false
		pane.onKeys = func(keys []string) {
			saved, err := triggerByID(sp.db, tr.ID)
			if err == nil && saved != nil && saved.Deliveries[worker].ReadBack != nil && saved.Deliveries[worker].ReadBack.EnterSent {
				persistedBeforeSend = true
			}
		}
		live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}

		now := submitted.Add(5 * time.Second)
		sp.reconcilePendingReceipts(t.Context(), now, live, nil)
		if !persistedBeforeSend {
			t.Fatal("ReadBack.EnterSent must be durably persisted before pane.send_keys executes")
		}
		if f.count("pane.send_keys") != 1 || f.count("pane.send_text") != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("expected exactly 1 recovery enter: send_keys=%d send_text=%d prompt=%d",
				f.count("pane.send_keys"), f.count("pane.send_text"), f.count("agent.prompt"))
		}

		// Calling again while still unsent must NOT send a second Enter.
		sp.reconcilePendingReceipts(t.Context(), now.Add(2*time.Second), live, nil)
		if f.count("pane.send_keys") != 1 {
			t.Fatalf("recovery enter repeated: send_keys=%d", f.count("pane.send_keys"))
		}

		// Once submitted, next reconcile confirms it cleanly.
		pane.screen = "› [collie] 1 new event " + receiptProbe(tr.ID) + "chat:main\n    + Show details\n›"
		sp.reconcilePendingReceipts(t.Context(), now.Add(3*time.Second), live, nil)
		assertReconciledReceipt(t, sp, tr, "in_session")
	})

	t.Run("requires visible event ID and keeps anonymous collapsed pastes read-only", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			reason   string
			kind     string
			screen   string
			wantKeys int
		}{
			{"anonymous paste after promptMissing", promptMissing.why(), "codex", "› [pasted content 1234 chars]\n  ? for shortcuts", 0},
			{"generic collie header without ID", promptMissing.why(), "codex", "› [collie] 1 new event\n  some other draft", 0},
			{"identical collapsed tag hiding different 10-line draft", promptTyped.why(), "claude", "────\n❯ [Pasted text #1 +9 lines]\n────", 0},
			{"anonymous codex collapsed paste after promptTyped", promptTyped.why(), "codex", "› [pasted content 1234 chars]\n  ? for shortcuts", 0},
			{"other event ID in box", promptTyped.why(), "claude", "────\n❯ [collie] 1 new event\n  #t999 · chat:main\n  [Pasted text #1 +9 lines]\n────", 0},
			{"own event ID on continuation line alongside paste tag", promptTyped.why(), "claude", "────\n❯ [collie] 1 new event\n  __ID__chat:main\n  [Pasted text #1 +9 lines]\n────", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				const paneID, worker = "wA:p1", "worker-1"
				tr := queueBatchReceipt(t, sp, paneID)
				submitted := receiptTime()
				if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
					!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, tc.reason, submitted) {
					t.Fatal("could not stage deferred receipt")
				}
				screen := string(bytes.ReplaceAll([]byte(tc.screen), []byte("__ID__"), []byte(receiptProbe(tr.ID))))
				pane.kind, pane.sim, pane.status, pane.screen = tc.kind, false, "idle", screen
				live := map[string]liveAgent{worker: {Pane: paneID, Kind: tc.kind, Status: "idle"}}
				sp.reconcilePendingReceipts(t.Context(), submitted.Add(5*time.Second), live, nil)
				if got := f.count("pane.send_keys"); got != tc.wantKeys {
					t.Fatalf("%s: send_keys=%d, want %d", tc.name, got, tc.wantKeys)
				}
			})
		}
	})

	t.Run("claim-before-send, sqlite failure, post-commit recheck, and deadline crossing", func(t *testing.T) {
		t.Run("send_keys failure consumes budget", func(t *testing.T) {
			f, sp, pane := simAgent(t)
			const paneID, worker = "wA:p1", "worker-1"
			tr := queueBatchReceipt(t, sp, paneID)
			submitted := receiptTime()
			if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
				!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), submitted) {
				t.Fatal("could not stage deferred receipt")
			}
			pane.kind, pane.sim, pane.status = "codex", false, "idle"
			pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main"
			sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
				c, err := f.dial(ctx)
				if err != nil {
					return nil, err
				}
				return failSendKeysConn{c}, nil
			}
			live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}
			sp.reconcilePendingReceipts(t.Context(), submitted.Add(5*time.Second), live, nil)
			if rb := tr.Deliveries[worker].ReadBack; rb == nil || !rb.EnterSent {
				t.Fatalf("EnterSent must remain true after uncertain send_keys error: %+v", rb)
			}
			sp.s.herdr.local.conn.dial = f.dial
			sp.reconcilePendingReceipts(t.Context(), submitted.Add(7*time.Second), live, nil)
			if f.count("pane.send_keys") != 0 {
				t.Fatalf("uncertain send_keys retried on next tick: send_keys=%d", f.count("pane.send_keys"))
			}
		})

		t.Run("sqlite failure prevents send_keys", func(t *testing.T) {
			f, sp, pane := simAgent(t)
			const paneID, worker = "wA:p1", "worker-1"
			tr := queueBatchReceipt(t, sp, paneID)
			submitted := receiptTime()
			if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
				!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), submitted) {
				t.Fatal("could not stage deferred receipt")
			}
			pane.kind, pane.sim, pane.status = "codex", false, "idle"
			pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main"
			if _, err := sp.db.Exec(`CREATE TRIGGER block_enter_claim BEFORE UPDATE ON triggers BEGIN SELECT RAISE(ABORT, 'db locked'); END`); err != nil {
				t.Fatal(err)
			}
			live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}
			sp.reconcilePendingReceipts(t.Context(), submitted.Add(5*time.Second), live, nil)
			if f.count("pane.send_keys") != 0 {
				t.Fatalf("send_keys fired despite failed EnterSent persist: %d", f.count("pane.send_keys"))
			}
		})

		// Deterministic WaitCount synchronization covering remaining == 0 and remaining < 0.
		for _, tc := range []struct {
			name   string
			offset time.Duration
		}{
			{"remaining == 0", 0},
			{"remaining < 0", time.Second},
		} {
			t.Run("deadline during sqlite commit skips send_keys ("+tc.name+")", func(t *testing.T) {
				f, sp, pane := simAgent(t)
				const paneID, worker = "wA:p1", "worker-1"
				tr := queueBatchReceipt(t, sp, paneID)
				submitted := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
				var clockMu sync.Mutex
				cur := submitted.Add(receiptReadBackWait - 2*time.Second)
				sp.nowFn = func() time.Time {
					clockMu.Lock()
					defer clockMu.Unlock()
					return cur
				}
				if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
					!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), &submitted) {
					t.Fatal("could not stage deferred receipt")
				}
				pane.kind, pane.sim, pane.status = "codex", false, "idle"
				pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main"

				waitBefore := sp.db.Stats().WaitCount
				tx, err := sp.db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}
				go func() {
					sp.reconcilePendingReceipts(t.Context(), cur, live, nil)
					close(done)
				}()
				waitForSQLiteWaiter(t, sp.db, waitBefore)

				clockMu.Lock()
				cur = submitted.Add(receiptReadBackWait + tc.offset)
				clockMu.Unlock()
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				<-done

				if f.count("pane.send_keys") != 0 {
					t.Fatalf("send_keys fired after deadline (%s): %d", tc.name, f.count("pane.send_keys"))
				}
				saved, err := triggerByID(sp.db, tr.ID)
				if err != nil || saved == nil || saved.Deliveries[worker].ReadBack == nil || !saved.Deliveries[worker].ReadBack.EnterSent {
					t.Fatalf("EnterSent should remain persisted: %+v %v", saved, err)
				}
			})
		}

		// Concurrent terminal mutation while claimEnter waits on SQLite must abort SendKeys.
		for _, tc := range []struct {
			name   string
			mutate func(p *fakePane)
		}{
			{"draft replaced by human", func(p *fakePane) {
				p.screen = "› human typed unrelated draft\n  ? for shortcuts"
			}},
			{"approval dialog appeared", func(p *fakePane) {
				p.screen = "Run this command?\n> 1. Yes, run command\n  2. No, cancel\n\n↑/↓ Navigate · enter Confirm"
			}},
			{"agent became blocked", func(p *fakePane) {
				p.status = "blocked"
			}},
		} {
			t.Run("post-commit recheck aborts send_keys when "+tc.name, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				const paneID, worker = "wA:p1", "worker-1"
				tr := queueBatchReceipt(t, sp, paneID)
				submitted := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
				cur := submitted.Add(5 * time.Second)
				sp.nowFn = func() time.Time { return cur }
				if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
					!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), &submitted) {
					t.Fatal("could not stage deferred receipt")
				}
				pane.kind, pane.sim, pane.status = "codex", false, "idle"
				pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main"

				waitBefore := sp.db.Stats().WaitCount
				tx, err := sp.db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}
				go func() {
					sp.reconcilePendingReceipts(t.Context(), cur, live, nil)
					close(done)
				}()
				waitForSQLiteWaiter(t, sp.db, waitBefore)

				f.mu.Lock()
				tc.mutate(pane)
				f.mu.Unlock()
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				<-done

				if f.count("pane.send_keys") != 0 {
					t.Fatalf("%s: send_keys=%d, want 0", tc.name, f.count("pane.send_keys"))
				}
				if tc.name != "agent became blocked" && f.count("pane.read") < 2 {
					t.Fatalf("%s: expected post-commit fresh pane.read, got %d", tc.name, f.count("pane.read"))
				}
			})
		}

		t.Run("deadline expiring during read blocks enter and settles", func(t *testing.T) {
			f, sp, pane := simAgent(t)
			const paneID, worker = "wA:p1", "worker-1"
			tr := queueBatchReceipt(t, sp, paneID)
			submitted := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
			cur := submitted.Add(receiptReadBackWait + time.Second)
			sp.nowFn = func() time.Time { return cur }
			if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
				!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptMissing.why(), &submitted) {
				t.Fatal("could not stage deferred receipt")
			}
			pane.kind, pane.sim, pane.status = "codex", false, "idle"
			pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main"
			live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "idle"}}
			sp.reconcilePendingReceipts(t.Context(), submitted.Add(receiptReadBackWait-time.Second), live, nil)
			if f.count("pane.send_keys") != 0 || tr.Receipt.State != "unknown" {
				t.Fatalf("expired grace sent enter or failed to settle: keys=%d state=%s", f.count("pane.send_keys"), tr.Receipt.State)
			}
		})
	})

	t.Run("does not send enter into blocked dialog or after deadline", func(t *testing.T) {
		for _, mode := range []string{"blocked", "expired"} {
			t.Run(mode, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				const paneID, worker = "wA:p1", "worker-1"
				tr := queueBatchReceipt(t, sp, paneID)
				submitted := receiptTime()
				if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
					!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptTyped.why(), submitted) {
					t.Fatal("could not stage deferred receipt")
				}
				pane.kind, pane.sim = "codex", false
				pane.screen = "› [pasted content 500 chars]\n  " + receiptProbe(tr.ID) + "chat:main"
				status := "idle"
				at := submitted.Add(5 * time.Second)
				if mode == "blocked" {
					status = "blocked"
				} else {
					at = submitted.Add(receiptReadBackWait + time.Second)
				}
				live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: status}}
				sp.reconcilePendingReceipts(t.Context(), at, live, nil)
				if f.count("pane.send_keys") != 0 {
					t.Fatalf("%s: sent enter unexpectedly: send_keys=%d", mode, f.count("pane.send_keys"))
				}
				if mode == "expired" && tr.Receipt.State != "unknown" {
					t.Fatalf("expired receipt state = %s, want unknown", tr.Receipt.State)
				}
			})
		}
	})
}
