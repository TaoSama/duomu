package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func autoReviewFixture(t *testing.T) (*Super, *extHost, InboxConv, *Trigger, *Worker, string) {
	t.Helper()
	s, _, pane := chatServer(t, 0, "codex")
	home := t.TempDir()
	s.home = home
	t.Setenv("CODEX_HOME", home)
	sp, h := newConvRetryTestSuper(t, s)
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc1"},
		{ID: "d2", Enabled: true, Kind: "codex", Alias: "cx2"},
		{ID: "d3", Enabled: true, Kind: "claude", Alias: "cc3"},
	})
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{
		{Name: "cc1", Kind: "claude"},
		{Name: "cx2", Kind: "codex"},
		{Name: "cc3", Kind: "claude"},
	}}, nil)
	c, r := seedDedicatedLarkConv(t, sp, h, "oc_auto_rev", larkOwner)
	sp.mu.Lock()
	r.Status = "delivered"
	r.WaitForConvWorker = false
	w := &Worker{
		Name: "rev-w", Kind: "codex", Alias: convTestStrPtr("cx"), Thread: r.Thread, Conv: c.ID,
		PaneID: pane, Session: "rev-sess", Status: "working", OwnerSession: true,
		ConvTrigger: r.ID, ConvStartedAt: time.Now().Add(-65 * time.Second), CreatedAt: time.Now().Add(-90 * time.Second),
	}
	sp.st.Workers[w.Name] = w
	_ = sp.flushLocked()
	sp.mu.Unlock()
	return sp, h, c, r, w, home
}

func postConvRetry(s *Server, trigID, workerName, channelID string, force bool) (int, string) {
	payload := map[string]any{"trigger_id": trigID, "worker": workerName, "channel_id": channelID}
	if force {
		payload["force"] = true
	}
	body, _ := json.Marshal(payload)
	rec := httptest.NewRecorder()
	s.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	return rec.Code, rec.Body.String()
}

// TestAutoSwitchReview1_LegacyNodeAndLostWorkerNeverRecoverOrSkipConfirm verifies P0 #1:
// legacy node reply without trigger verification must NEVER recover into outbox;
// wrong trigger and lost worker pane/session must require confirmation (409).
func TestAutoSwitchReview1_LegacyNodeAndLostWorkerNeverRecoverOrSkipConfirm(t *testing.T) {
	for _, tc := range []string{"legacy", "wrong", "lost"} {
		t.Run(tc, func(t *testing.T) {
			sp, h, c, r, w, _ := autoReviewFixture(t)
			sp.mu.Lock()
			r.Status = "failed"
			w.Status = "idle"
			w.RuntimeError = true
			w.LastFailedTrigger = r.ID
			w.ConvTrigger = ""
			h.store.update(c.ID, func(x *InboxConv) { x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = w.Name }) })
			switch tc {
			case "lost":
				w.Session = ""
				w.PaneID = ""
			case "legacy", "wrong":
				client := mockRemoteNodeClient(t, http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
					if tc == "legacy" {
						fmt.Fprint(resp, `{"text":"UNRELATED OLD TURN"}`)
					} else {
						fmt.Fprint(resp, `{"text":"other","trigger":"t999"}`)
					}
				}))
				sp.s.herdr.mu.Lock()
				sp.s.herdr.remote = map[string]*Machine{"r": {ID: "r", Online: true, client: client}}
				sp.s.herdr.mu.Unlock()
				w.PaneID = "p@r"
				w.Machine = "r"
			}
			sp.mu.Unlock()

			code, body := postConvRetry(sp.s, r.ID, w.Name, "d1", false)
			if code != http.StatusConflict || !strings.Contains(body, `"needs_confirm":true`) {
				t.Fatalf("%s: got HTTP %d %s, want 409 needs_confirm", tc, code, body)
			}
			if outs := h.store.outs("conv = ?", c.ID); len(outs) != 0 {
				t.Fatalf("%s: leaked %d outbox message(s): %+v", tc, len(outs), outs)
			}
		})
	}
}

// TestAutoSwitchReview2_PartialProgressNeverSentAsAnswer verifies P0 #2:
// running Codex turn with intermediate progress ("I am checking this now") + Read
// tool call must exit the 60s timeout flow cleanly and NEVER deliver partial text
// as a final answer or clear the trigger.
func TestAutoSwitchReview2_PartialProgressNeverSentAsAnswer(t *testing.T) {
	sp, h, c, r, w, home := autoReviewFixture(t)
	body := codexUserTurnLine(r.ID, "test") +
		codexConvAssistantLine("I am checking this now") +
		codexToolCallLine("c1", "Read", map[string]string{"file_path": "a.go"})
	writeCodexRolloutFixture(t, home, w.Session, body)

	safe := sp.inspectConvTriggerSafety(t.Context(), w, c.ID, "", r, nil)
	if safe.HasAnswer {
		t.Fatalf("partial progress before tool call must not set HasAnswer=true: %+v", safe)
	}
	if !safe.FirstToken || !safe.HasAssistantText {
		t.Fatalf("expected FirstToken=true and HasAssistantText=true, got %+v", safe)
	}

	sp.checkConvFirstTokenTimeouts(t.Context())
	if outs := h.store.outs("conv = ?", c.ID); len(outs) != 0 {
		t.Fatalf("timeout checker sent partial progress to outbox: %+v", outs)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !w.ConvFirstTokenSeen || w.BotAgentRetiring || w.ConvTrigger != r.ID || r.ConvChannel != nil {
		t.Fatalf("partial progress should mark first token seen and exit cleanly, got seen=%v retiring=%v trig=%q ch=%+v",
			w.ConvFirstTokenSeen, w.BotAgentRetiring, w.ConvTrigger, r.ConvChannel)
	}
}

// TestAutoSwitchReview3_AnyCommandUnsafeAndFullArgsAndLedgerErrorBlocks verifies P0 #3:
// all executed shell commands (env/multiline/534-char tail/git status/npm test/ll)
// fail closed without guessing read-only; full unclipped args are inspected;
// and a DB error recording an external action refuses execution.
func TestAutoSwitchReview3_AnyCommandUnsafeAndFullArgsAndLedgerErrorBlocks(t *testing.T) {
	oldRetries := convReplyRetries
	convReplyRetries = 0
	t.Cleanup(func() { convReplyRetries = oldRetries })

	for _, cmd := range []string{
		"env python3 send.py",
		"git status\npython3 send.py",
		"printf ok & python3 send.py",
		"echo " + strings.Repeat("a", 510) + " && python3 send.py",
		"npm test",
		"cat readme",
	} {
		t.Run(clip(cmd, 24), func(t *testing.T) {
			sp, _, _, r, w, home := autoReviewFixture(t)
			sp.mu.Lock()
			w.Status = "done"
			sp.mu.Unlock()
			writeCodexRolloutFixture(t, home, w.Session,
				codexUserTurnLine(r.ID, "test")+codexToolCallLine("a", "exec_command", map[string]string{"cmd": cmd}))
			sp.workerSettled(t.Context(), w, false)
			sp.mu.Lock()
			defer sp.mu.Unlock()
			if r.Status == "queued" || r.ConvNoReplyRetries != 0 || r.ConvChannel != nil {
				t.Fatalf("cmd %q auto-retried/switched: status=%s same=%d ch=%+v", cmd, r.Status, r.ConvNoReplyRetries, r.ConvChannel)
			}
			if len(sp.st.Entries) != 1 {
				t.Fatalf("cmd %q expected 1 human ask notice, got %d", cmd, len(sp.st.Entries))
			}
		})
	}

	// Verify full unclipped command catches a delete at byte > 500.
	longDel := "echo " + strings.Repeat("x", 520) + " && rm -rf /tmp/boom"
	msgs := parse(t, "codex", codexUserTurnLine("t1", "test")+codexToolCallLine("a", "exec_command", map[string]string{"cmd": longDel}))
	insp := (&transcript{msgs: msgs}).inspectTriggerTurn("t1")
	if insp.Level != convSideEffectDetected || insp.ReasonCode != "deletion" {
		t.Fatalf("long delete command past 500 chars = (%s, %s), want (detected, deletion)", insp.Level, insp.ReasonCode)
	}

	// Verify recordTriggerSideEffect failure returns error and blocks ext action.
	sp, _, c, r, w, _ := autoReviewFixture(t)
	if _, err := sp.db.Exec(`CREATE TRIGGER block_side_effects BEFORE INSERT ON trigger_side_effects BEGIN SELECT RAISE(FAIL, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := recordTriggerSideEffect(sp.db, r.ID, c.ID, w.Name, "ext_action", "larkx.send_message", time.Now()); err == nil {
		t.Fatal("expected recordTriggerSideEffect to return error on DB failure")
	}
}

// TestAutoSwitchReview4_TOCTOUAndAttemptZeroGuarded verifies P0 #4:
// attempt=0 is verified (including when worker is removed), and state changes
// occurring while /last is in flight (action, newer, retired, blocked, answered,
// late-answer, token) never requeue d1 or write OLD ANSWER to outbox.
func TestAutoSwitchReview4_TOCTOUAndAttemptZeroGuarded(t *testing.T) {
	t.Run("attempt0_removed_worker_rejected", func(t *testing.T) {
		sp, _, _, r, w, _ := autoReviewFixture(t)
		snap := *w
		sp.mu.Lock()
		sp.updateDeliveryLocked([]*Trigger{r}, nil, func(tr *Trigger) { tr.ConvAttempt = 1 })
		delete(sp.st.Workers, w.Name)
		ok := sp.isConvTurnAttemptCurrentLocked(snap, w, r.ID)
		sp.mu.Unlock()
		if ok {
			t.Fatal("initial attempt 0 must return false after attempt bumped to 1 and worker deleted")
		}
	})

	t.Run("same_channel_retry_blocked_after_pending_answer", func(t *testing.T) {
		sp, h, c, r, w, _ := autoReviewFixture(t)
		o := &OutboxItem{Ref: "ans1", Conv: c.ID, Kind: extproto.KindAnswer, Text: "answer", Trigger: r.ID, State: outPending, At: time.Now()}
		if err := h.saveThreadReply(o, c.threadOf(""), true); err != nil {
			t.Fatal(err)
		}
		if ok := sp.trySameChannelRetryConv(w, r); ok {
			t.Fatal("trySameChannelRetryConv must fail when a pending answer already exists")
		}
	})

	for _, key := range []string{"action", "newer", "retired", "blocked", "answered", "late-answer", "token"} {
		t.Run("toctou_"+key, func(t *testing.T) {
			sp, h, c, r, w, _ := autoReviewFixture(t)
			sp.mu.Lock()
			w.Machine = "fake"
			w.PaneID = w.PaneID + "@fake"
			sp.mu.Unlock()
			client := mockRemoteNodeClient(t, http.HandlerFunc(func(rw http.ResponseWriter, q *http.Request) {
				if !strings.HasSuffix(q.URL.Path, "/last") {
					http.NotFound(rw, q)
					return
				}
				sp.mu.Lock()
				switch key {
				case "newer":
					w.ConvTrigger = "t999"
					w.ConvAttempt = 4
				case "late-answer", "retired":
					w.BotAgentRetiring = true
					w.ConvTrigger = ""
					sp.updateDeliveryLocked([]*Trigger{r}, nil, func(x *Trigger) {
						x.ConvAttempt++
						x.Status = "queued"
						x.WaitForConvWorker = true
						x.ConvRetried = true
						x.ConvChannel = &convChannelTarget{SlotID: "d2", Kind: "codex", Alias: "cx2"}
					})
				case "action":
					_ = recordTriggerSideEffect(sp.db, r.ID, c.ID, w.Name, "ext_action", "test.send_message", time.Now())
				case "blocked":
					w.Status = "blocked"
				case "token":
					w.ConvFirstTokenSeen = true
				}
				sp.mu.Unlock()
				if key == "answered" {
					o := &OutboxItem{Ref: "race-ans", Conv: c.ID, Kind: extproto.KindAnswer, Text: "queued", Trigger: r.ID, State: outPending, At: time.Now()}
					if err := h.saveThreadReply(o, c.threadOf(""), true); err != nil {
						t.Error(err)
					}
				}
				rw.Header().Set(nodeFirstTokenHeader, "0")
				rw.Header().Set(nodeSideEffectHeader, "none")
				if key == "late-answer" {
					rw.Header().Set(nodeFirstTokenHeader, "1")
					rw.Header().Set(nodeTurnCompleteHeader, "1")
					fmt.Fprintf(rw, `{"text":"OLD ANSWER","trigger":%q}`, r.ID)
					return
				}
				fmt.Fprintf(rw, `{"no_reply":true,"trigger":%q}`, r.ID)
			}))
			sp.s.herdr.mu.Lock()
			sp.s.herdr.remote = map[string]*Machine{"fake": {ID: "fake", Online: true, conn: sp.s.herdr.local.conn, client: client}}
			sp.s.herdr.mu.Unlock()

			sp.checkConvFirstTokenTimeouts(t.Context())
			outs := h.store.outs("conv = ?", c.ID)
			sp.mu.Lock()
			defer sp.mu.Unlock()
			switch key {
			case "late-answer", "retired":
				if r.ConvChannel == nil || r.ConvChannel.SlotID != "d2" || r.ConvAttempt != 1 {
					t.Fatalf("%s: expected d2 preserved with attempt=1, got ch=%+v attempt=%d", key, r.ConvChannel, r.ConvAttempt)
				}
				if len(outs) != 0 {
					t.Fatalf("%s: OLD ANSWER leaked to outbox: %+v", key, outs)
				}
			case "answered":
				if r.Status == "queued" || len(sp.st.Entries) != 0 || len(outs) != 1 {
					t.Fatalf("answered: expected no requeue and no error notice, got status=%s entries=%d outs=%d", r.Status, len(sp.st.Entries), len(outs))
				}
			default:
				if r.Status == "queued" || r.ConvChannel != nil || w.BotAgentRetiring {
					t.Fatalf("%s: TOCTOU race still requeued/retired! status=%s ch=%+v retiring=%v", key, r.Status, r.ConvChannel, w.BotAgentRetiring)
				}
			}
		})
	}
}

// TestAutoSwitchReview5_FirstTokenRespectsThinkingManualBlockedStaleAndNotifiesOnce verifies P1 #5:
// Codex/Claude/Agy thinking, manual channel, blocked permission wait, and stale
// turns are never killed at 60s; unknown/legacy/write states notify strictly once.
func TestAutoSwitchReview5_FirstTokenRespectsThinkingManualBlockedStaleAndNotifiesOnce(t *testing.T) {
	// Verify Claude & Agy thinking detection directly.
	claudeMsgs := parse(t, "claude", "{\"type\":\"user\",\"message\":{\"content\":\"[collie] 1 new event\\n\\n#t1 · x\"}}\n{\"type\":\"assistant\",\"message\":{\"id\":\"m1\",\"content\":[{\"type\":\"thinking\",\"thinking\":\"working\"}]}}\n")
	if claudeTr := (&transcript{format: "claude", tools: map[string]*Message{}}); claudeTr != nil {
		_ = claudeMsgs
		claudeTr.claudeLine([]byte(`{"type":"user","message":{"content":"[collie] 1 new event\n\n#t1 · x"}}`))
		claudeTr.claudeLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"thinking","thinking":"working"}]}}`))
		if insp := claudeTr.inspectTriggerTurn("t1"); !insp.FirstToken {
			t.Fatalf("claude thinking must count as FirstToken=true, got %+v", insp)
		}
	}
	agyTr := newTranscript("", "agy")
	agyTr.agyLine([]byte(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n[collie] 1 new event\n\n#t1 · x\n</USER_REQUEST>"}`))
	agyTr.agyLine([]byte(`{"type":"PLANNER_RESPONSE","source":"MODEL","thinking":"deep thought"}`))
	if insp := agyTr.inspectTriggerTurn("t1"); !insp.FirstToken {
		t.Fatalf("agy thinking must count as FirstToken=true, got %+v", insp)
	}

	for _, key := range []string{"thinking", "manual", "waiting", "stale", "missing"} {
		t.Run(key, func(t *testing.T) {
			sp, _, _, r, w, home := autoReviewFixture(t)
			body := codexUserTurnLine(r.ID, "test")
			sp.mu.Lock()
			switch key {
			case "thinking":
				body += `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" +
					`{"type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"working"}]}}` + "\n"
			case "manual":
				r.ConvManualChannel = true
			case "waiting":
				w.Status = "blocked"
				w.Background = &workerBackgroundWait{Open: true}
			case "stale":
				body += codexUserTurnLine("t99999", "different") + codexToolCallLine("a", "Read", map[string]string{"file_path": "a"})
			case "missing":
				body = codexUserTurnLine("t99999", "different")
			}
			sp.mu.Unlock()
			writeCodexRolloutFixture(t, home, w.Session, body)

			sp.checkConvFirstTokenTimeouts(t.Context())
			sp.checkConvFirstTokenTimeouts(t.Context()) // 2nd tick must not duplicate notice!
			sp.mu.Lock()
			defer sp.mu.Unlock()
			if r.Status == "queued" || r.ConvChannel != nil || w.BotAgentRetiring {
				t.Fatalf("%s: must NOT switch or retire! status=%s ch=%+v retiring=%v", key, r.Status, r.ConvChannel, w.BotAgentRetiring)
			}
			if key == "stale" || key == "missing" {
				if len(sp.st.Entries) != 1 {
					t.Fatalf("%s: expected strictly 1 notification across 2 ticks, got %d", key, len(sp.st.Entries))
				}
			} else if len(sp.st.Entries) != 0 {
				t.Fatalf("%s: expected 0 notifications, got %d", key, len(sp.st.Entries))
			}
		})
	}
}

// TestAutoSwitchReview6_SuccessNoticePersistsAfterClearLaunchState verifies P1 #6:
// clearing ConvChannel during real worker launch must NOT drop the quiet gray
// auto-switch success notice when the backup worker completes.
func TestAutoSwitchReview6_SuccessNoticePersistsAfterClearLaunchState(t *testing.T) {
	sp, h, c, r, w, home := autoReviewFixture(t)
	sp.mu.Lock()
	w.Status = "done"
	w.FollowedFallback = true
	w.Kind = "codex"
	w.Alias = convTestStrPtr("cx2")
	r.ConvAutoSwitchReason = convReasonFirstToken
	r.ConvAutoSwitchTarget = "备用 #2（cx2）"
	r.ConvChannel = &convChannelTarget{SlotID: "d2", Kind: "codex", Alias: "cx2"}
	r.ConvTriedLabels = []string{"备用 #2（cx2）"}
	h.clearConvLaunchFailureStateLocked(w, c.ID, r)
	sp.mu.Unlock()

	writeCodexRolloutFixture(t, home, w.Session,
		codexUserTurnLine(r.ID, "test")+codexConvAssistantLine("complete")+codexTurnCompleteLine())
	sp.workerSettled(t.Context(), w, false)

	if outs := h.store.outs("conv = ?", c.ID); len(outs) != 1 {
		t.Fatalf("expected 1 outbox message, got %d", len(outs))
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Entries) != 1 || sp.st.Entries[0].Tone != "info" ||
		!strings.Contains(sp.st.Entries[0].Text, "备用 #2（cx2）") ||
		!strings.Contains(sp.st.Entries[0].Text, "答完") {
		t.Fatalf("expected 1 quiet auto-switch success notice after launch cleanup, got %+v", sp.st.Entries)
	}
}

// TestAutoSwitchReview7_OrdinaryWorkerFirstTokenAndHardQuotaAutoSwitch verifies P1 #7:
// implicit ordinary workers (w.Conv == "") auto-switch on 60s first-token timeout
// and hard quota when safe, while manually pinned ordinary workers skip auto-switch.
func TestAutoSwitchReview7_OrdinaryWorkerFirstTokenAndHardQuotaAutoSwitch(t *testing.T) {
	t.Run("ordinary_60s_timeout_switches_to_d1", func(t *testing.T) {
		sp, _, _, r, w, home := autoReviewFixture(t)
		sp.mu.Lock()
		w.Conv = ""
		w.DispatchTrigger = r.ID
		w.DispatchStartedAt = time.Now().Add(-65 * time.Second)
		sp.mu.Unlock()
		writeCodexRolloutFixture(t, home, w.Session, codexUserTurnLine(r.ID, "test"))

		sp.checkConvFirstTokenTimeouts(t.Context())
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if !w.BotAgentRetiring || w.DispatchAttempt != 1 || r.ConvChannel == nil || r.ConvChannel.SlotID != "d1" {
			t.Fatalf("ordinary worker should switch to d1 at 65s, got retiring=%v dispAttempt=%d ch=%+v",
				w.BotAgentRetiring, w.DispatchAttempt, r.ConvChannel)
		}
	})

	t.Run("ordinary_manual_skips_auto_switch", func(t *testing.T) {
		sp, _, _, r, w, home := autoReviewFixture(t)
		sp.mu.Lock()
		w.Conv = ""
		w.DispatchManualChannel = true
		w.DispatchTrigger = r.ID
		w.DispatchStartedAt = time.Now().Add(-65 * time.Second)
		sp.mu.Unlock()
		writeCodexRolloutFixture(t, home, w.Session, codexUserTurnLine(r.ID, "test"))

		sp.checkConvFirstTokenTimeouts(t.Context())
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if w.BotAgentRetiring || w.DispatchAttempt != 0 {
			t.Fatalf("manually pinned ordinary worker must skip auto-switch, got retiring=%v attempt=%d", w.BotAgentRetiring, w.DispatchAttempt)
		}
	})

	t.Run("ordinary_hard_quota_switches_to_d1", func(t *testing.T) {
		sp, _, _, r, w, home := autoReviewFixture(t)
		sp.mu.Lock()
		w.Conv = ""
		w.DispatchTrigger = r.ID
		sp.mu.Unlock()
		writeCodexRolloutFixture(t, home, w.Session, codexUserTurnLine(r.ID, "test"))

		sp.failWorkerHardQuota(t.Context(), w, "429 quota exceeded")
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if w.DispatchAttempt != 1 || r.ConvChannel == nil || r.ConvChannel.SlotID != "d1" {
			t.Fatalf("ordinary hard quota should auto-switch to d1, got attempt=%d ch=%+v", w.DispatchAttempt, r.ConvChannel)
		}
	})
}

// TestAutoSwitchReview8_UnconfiguredPreservesLegacyEntryAndKeepsDedup verifies P1 #8:
// when DispatchFailover is unconfigured, manual retry restores parent entry
// behavior (202 without new 409 confirm) while preserving duplicate-answer dedup.
func TestAutoSwitchReview8_UnconfiguredPreservesLegacyEntryAndKeepsDedup(t *testing.T) {
	sp, h, c, r, w, home := autoReviewFixture(t)
	sp.mu.Lock()
	sp.st.Settings.DispatchFailover = RouterFailoverPolicy{}
	w.Status = "idle"
	w.RuntimeError = true
	w.LastFailedTrigger = r.ID
	w.ConvTrigger = ""
	r.Status = "failed"
	h.store.update(c.ID, func(x *InboxConv) { x.setAsk("", func(a *ConvAsk) { a.OwnerWorker = w.Name }) })
	sp.mu.Unlock()
	writeCodexRolloutFixture(t, home, w.Session,
		codexUserTurnLine(r.ID, "test")+codexToolCallLine("c1", "exec_command", map[string]string{"cmd": "python3 opaque.py"}))

	code, body := postConvRetry(sp.s, r.ID, w.Name, "default", false)
	if code != http.StatusAccepted {
		t.Fatalf("unconfigured manual retry = %d %s, want 202 (parent behavior)", code, body)
	}

	// Duplicate-answer protection stays active even when unconfigured!
	o := &OutboxItem{Ref: "dedup1", Conv: c.ID, Kind: extproto.KindAnswer, Text: "already sent", Trigger: r.ID, State: outPending, At: time.Now()}
	if err := h.saveThreadReply(o, c.threadOf(""), true); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	r.Status = "failed"
	r.WaitForConvWorker = false
	r.ConvChannel = nil
	sp.mu.Unlock()
	code2, body2 := postConvRetry(sp.s, r.ID, w.Name, "default", false)
	if code2 != http.StatusConflict {
		t.Fatalf("unconfigured duplicate-answer retry = %d %s, want 409", code2, body2)
	}
}

// TestAutoSwitchReview9_FailureCardNeverLeaksRawToolOrCommand verifies P1 #9:
// raw error diagnostics containing tool names, commands, or English stack traces
// must never leak into user-facing failure cards.
func TestAutoSwitchReview9_FailureCardNeverLeaksRawToolOrCommand(t *testing.T) {
	raw := "exec_command python3 /srv/secret/send.py failed: ECONNRESET tool=mcp__lark__send_message"
	errCard := formatConvErrorFailure("研发群", "larkx:oc_1", []string{"备用 #1（cc1）"}, raw)
	quotaCard := formatConvQuotaFailure("研发群", "larkx:oc_1", []string{"备用 #1（cc1）"}, "rate_limit_exceeded token=sk-secret-123")
	for _, card := range []string{errCard, quotaCard} {
		for _, leak := range []string{"exec_command", "python3", "send.py", "ECONNRESET", "mcp__", "rate_limit_exceeded", "sk-secret"} {
			if strings.Contains(card, leak) {
				t.Fatalf("failure card leaked raw technical detail %q: %q", leak, card)
			}
		}
	}
	netCard := formatConvErrorFailure("研发群", "larkx:oc_1", nil, "dial tcp 192.0.2.1:443: i/o timeout")
	if !strings.Contains(netCard, "网络或服务暂时不可用") || strings.Contains(netCard, "dial tcp") || strings.Contains(netCard, "192.0.2.1") {
		t.Fatalf("expected predefined network reason without raw detail, got %q", netCard)
	}
}

// TestAutoSwitchReview11_OutboxWriteFailureNeverRerunsTurn verifies P0 #11:
// when a turn already has a verified completed answer and ext_outbox write fails,
// failWorkerHardQuota must end the retry branch without requeuing d1 and emit an
// answer-already-written notice with no retry button.
func TestAutoSwitchReview11_OutboxWriteFailureNeverRerunsTurn(t *testing.T) {
	sp, h, c, r, w, home := autoReviewFixture(t)
	writeCodexRolloutFixture(t, home, w.Session,
		codexUserTurnLine(r.ID, "test")+codexConvAssistantLine("finished")+codexTurnCompleteLine())
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_outbox_rev11 BEFORE INSERT ON ext_outbox BEGIN SELECT RAISE(FAIL, 'fake write failure'); END`); err != nil {
		t.Fatal(err)
	}

	sp.failWorkerHardQuota(t.Context(), w, "quota exceeded")
	if outs := h.store.outs("conv = ?", c.ID); len(outs) != 0 {
		t.Fatalf("expected 0 outbox rows under simulated write failure, got %d", len(outs))
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if r.Status == "queued" || r.ConvChannel != nil {
		t.Fatalf("outbox failure after written answer MUST NOT rerun/requeue on backup! status=%s ch=%+v", r.Status, r.ConvChannel)
	}
	if len(sp.st.Entries) == 0 || !strings.Contains(sp.st.Entries[len(sp.st.Entries)-1].Text, "回答已经写好") ||
		sp.st.Entries[len(sp.st.Entries)-1].RetryTrigger != "" {
		t.Fatalf("expected answer-not-sent notice without retry_trigger, got %+v", sp.st.Entries)
	}
}
