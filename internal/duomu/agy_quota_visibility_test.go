package duomu

import (
	"strings"
	"testing"
	"time"
)

const agyIndividualQuotaMessage = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 56h34m16s."

const agyIndividualQuotaScreen = "❯ original request\n⚠ " + agyIndividualQuotaMessage + "\nError ID: test-error-quota-1\n❯"

func TestAgyIndividualQuotaWorkerPlansResetAndVisibleRetry(t *testing.T) {
	msg := agentStopLine(agyIndividualQuotaScreen, "")
	if msg != agyIndividualQuotaMessage {
		t.Fatalf("worker stop = %q, want the real Antigravity quota diagnostic", msg)
	}
	if kind := classifyStop(msg); kind != stopQuota {
		t.Fatalf("classifyStop = %v, want stopQuota", kind)
	}

	now := time.Date(2026, 12, 10, 21, 12, 49, 0, time.Local)
	reset, ok := resetTime(msg, now)
	wantReset := now.Add(56*time.Hour + 34*time.Minute + 16*time.Second)
	if !ok || !reset.Equal(wantReset) {
		t.Fatalf("resetTime = %v, %v; want %v", reset, ok, wantReset)
	}

	sp, w := resumeTestSuper()
	sp.workerStoppedAtLocked(w, msg, "", now, now)
	if !w.ResumeAt.Equal(wantReset.Add(resumeAfterReset)) || w.Resumed != 1 || w.recovery() != "retrying" || w.RuntimeError {
		t.Fatalf("quota recovery plan is wrong: %+v recovery=%q", w, w.recovery())
	}
	if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
		t.Fatalf("Router heard %q, want one reset-aware handoff", heard)
	}
	if len(sp.st.Entries) != 1 || sp.st.Entries[0].Tone != "info" || !strings.Contains(sp.st.Entries[0].Text, "额度") {
		t.Fatalf("original thread should show the quota wait once: %+v", sp.st.Entries)
	}
}

func TestAgyIndividualQuotaRouterShowsOnceAndRecovers(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "agy", sp.routerDir())
	agent := f.panes[pane]
	agent.sim = true
	event := queueRouterChat(t, sp, "request blocked by quota")
	sp.tick(t.Context())
	if sp.routerTurn == nil || event.Status != "delivered" {
		t.Fatalf("Router turn did not start: turn=%+v event=%s", sp.routerTurn, event.Status)
	}

	agent.sim, agent.status, agent.screen = false, "idle", "agent executor error: cortex_step_status_cancelled\n❯"
	ageRouterTurn(t, sp, false)
	entriesBefore := len(sp.st.Entries)
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn == nil || sp.routerTurn.Alerted || sp.routerTurn.RetryAt.IsZero() || len(sp.st.Entries) != entriesBefore {
		t.Fatalf("ordinary transient retry should stay quiet: turn=%+v entries=%d", sp.routerTurn, len(sp.st.Entries)-entriesBefore)
	}
	ageRouterTurn(t, sp, true)
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn == nil || sp.routerTurn.Retries != 1 {
		t.Fatalf("transient retry did not advance the existing schedule: %+v", sp.routerTurn)
	}

	agent.screen = agyIndividualQuotaScreen
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	turn := sp.routerTurn
	if turn == nil || !turn.Failed || turn.RetryAt.IsZero() || turn.Retries != 1 {
		t.Fatalf("quota did not preserve the existing retry schedule: %+v", turn)
	}
	if !turn.Alerted || sp.routerProblem == "" {
		t.Fatalf("visible quota must also expose Router recovery state: turn=%+v problem=%q", turn, sp.routerProblem)
	}
	if len(sp.st.Entries) != entriesBefore+1 {
		t.Fatalf("first quota observation should add one visible error, entries=%d", len(sp.st.Entries)-entriesBefore)
	}
	if got := sp.st.Entries[len(sp.st.Entries)-1]; got.Tone != "error" || got.Thread != mainThread || !strings.Contains(got.Text, agyIndividualQuotaMessage) {
		t.Fatalf("wrong main-chat quota notice: %+v", got)
	}

	sp.routerSettled(t.Context(), pane)
	if len(sp.st.Entries) != entriesBefore+1 {
		t.Fatal("an unchanged quota screen produced a duplicate notice")
	}
	ageRouterTurn(t, sp, true)
	sp.routerSettled(t.Context(), pane)
	if len(agent.said) != 3 || !strings.HasPrefix(agent.said[2], routerRetryMark) {
		t.Fatalf("existing Router retry did not run: %q", agent.said)
	}

	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	if len(sp.st.Entries) != entriesBefore+1 || sp.routerTurn == nil || !sp.routerTurn.Alerted {
		t.Fatalf("a later retry repeated or hid the quota notice: entries=%d turn=%+v", len(sp.st.Entries)-entriesBefore, sp.routerTurn)
	}

	agent.screen = "❯ " + routerRetryMark + "\n● Finished the request.\n❯"
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn != nil || sp.routerProblem != "" || event.Status != "delivered" {
		t.Fatalf("successful output did not clear quota recovery: turn=%+v problem=%q event=%s", sp.routerTurn, sp.routerProblem, event.Status)
	}
}

func TestAgyIndividualQuotaExternalAssistantFailsVisiblyOnce(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "agy")
	s.home = t.TempDir()
	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}
	conv := larkxID + ":c_quota"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "c_quota", Name: "额度测试"}
	h.store.mu.Unlock()

	w := &Worker{Name: "larkx-quota", Kind: "agy", Thread: thread, PaneID: pane, Conv: conv, Status: "done"}
	sp.st.Workers[w.Name] = w
	w.ConvTrigger = sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask").ID
	f.panes[pane].screen = agyIndividualQuotaScreen
	sp.workerSettled(t.Context(), w, false)

	if outs := h.store.outs("conv = ?", conv); len(outs) != 0 {
		t.Fatalf("quota failure leaked an internal diagnostic to the external chat: %+v", outs)
	}
	if len(sp.st.Entries) != 1 || sp.st.Entries[0].Thread != mainThread || sp.st.Entries[0].Tone != "error" ||
		!strings.Contains(sp.st.Entries[0].Text, agyIndividualQuotaMessage) || strings.Contains(sp.st.Entries[0].Text, "找不到会话记录") {
		t.Fatalf("external assistant quota should be visible in Collie once: %+v", sp.st.Entries)
	}
	if w.recovery() != "error" || !w.RuntimeError || w.ConvTrigger != "" {
		t.Fatalf("external assistant retained a false done state: %+v recovery=%q", w, w.recovery())
	}
	if !w.ResumeAt.IsZero() || w.Resumed != 0 {
		t.Fatalf("deterministic quota must not schedule a silent in-place resume: %+v", w)
	}

	sp.workerSettled(t.Context(), w, false)
	if len(sp.st.Entries) != 1 {
		t.Fatalf("settling the same external turn repeated the quota notice: %+v", sp.st.Entries)
	}
}

func TestAgyIndividualQuotaErrorMarkers(t *testing.T) {
	for _, marker := range []string{"⚠", "✗", "✘"} {
		screen := marker + " " + agyIndividualQuotaMessage + "\n❯"
		if got := agentStopLine(screen, ""); got != agyIndividualQuotaMessage {
			t.Errorf("%s worker stop = %q", marker, got)
		}
		if got, kind := routerScreenError(screen, false); !strings.Contains(got, agyIndividualQuotaMessage) || kind != stopQuota {
			t.Errorf("%s Router stop = %q (%v)", marker, got, kind)
		}
	}
}

func TestAgyErrorMarkersJoinContinuation(t *testing.T) {
	for _, marker := range []string{"⚠", "✗", "✘"} {
		screen := marker + " API error: 500\n  Internal server error\n❯"
		if got := agentStopLine(screen, ""); !strings.Contains(got, "Internal server error") {
			t.Errorf("%s multiline worker stop = %q, want joined diagnostic", marker, got)
		}
	}
}

func TestAgyQuotaLogDuplicateKeepsSingleReset(t *testing.T) {
	diagnostic := "agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): " +
		"Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 56h47m44s.: " +
		"RESOURCE_EXHAUSTED (code 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 56h47m44s."
	if got := agentStopLine("⚠ "+diagnostic+"\n❯", ""); got != diagnostic {
		t.Fatalf("real CLI log diagnostic was not retained: %q", got)
	}
	if kind := classifyStop(diagnostic); kind != stopQuota {
		t.Fatalf("real HTTP 429 diagnostic classified as %v", kind)
	}
	want := 56*time.Hour + 47*time.Minute + 44*time.Second
	if got := resetRelativeDuration(diagnostic); got != want {
		t.Fatalf("duplicated CLI error doubled the reset wait: got %v want %v", got, want)
	}
}

func TestAgyStructuredErrorMessageUsesErrorField(t *testing.T) {
	tr := &transcript{}
	if !tr.agyLine([]byte(`{"type":"USER_INPUT","content":"request","created_at":"2026-12-10T13:12:48Z"}`)) {
		t.Fatal("user input did not start the turn")
	}
	line := `{"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","error":"` + agyIndividualQuotaMessage + `","content":null,"created_at":"2026-12-10T13:12:49Z"}`
	tr.replyTrigger = "t-quota"
	if !tr.agyLine([]byte(line)) {
		t.Fatal("structured Antigravity error field was ignored")
	}
	if len(tr.msgs) != 2 {
		t.Fatalf("messages = %+v, want user plus one visible error", tr.msgs)
	}
	got := tr.msgs[1]
	if got.Kind != "assistant" || !got.Error || got.Text != "⚠ "+agyIndividualQuotaMessage || !got.TurnDone {
		t.Fatalf("structured quota error = %+v, want one visible completed error turn", got)
	}
	if got := tr.replyForTrigger("t-quota"); got != "" {
		t.Fatalf("structured error became an outbound reply: %q", got)
	}
	if got := latestAssistant(tr.msgs); got != "" {
		t.Fatalf("structured error became the latest assistant answer: %q", got)
	}
}

func TestAgyIndividualQuotaDoesNotMatchAssistantProseOrRecoveredOutput(t *testing.T) {
	for _, screen := range []string{
		"⏺ 报告里有 error: Individual quota reached，请留意。\n❯",
		"● 报告里有 error: Individual quota reached，请留意。\n❯",
		"Individual quota reached is a phrase in this otherwise ordinary report.\n❯",
		"● Individual quota reached is the exact string I found in the log.\n❯",
		"⏺ 报告原文：Individual quota reached. Please upgrade your subscription.\n❯",
		"⚠ Warning: the fixture says Individual quota reached; rendering continued.\n❯",
		agyIndividualQuotaScreen + "\n● Recovered and completed the request.\n❯",
	} {
		if got := agentStopLine(screen, ""); got != "" {
			t.Errorf("ordinary/recovered worker output misclassified as stop: %q", got)
		}
		if got, _ := routerScreenError(screen, false); got != "" {
			t.Errorf("ordinary/recovered Router output misclassified as stop: %q", got)
		}
	}
}

// A generic 429 without a deterministic exhaustion marker is a short rate
// bump: a dedicated external worker keeps the in-place retry schedule and its
// anchored ConvTrigger instead of ending the turn with a visible failure.
func TestAgyExternalGeneric429KeepsShortRetry(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 0, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "agy")
	s.home = t.TempDir()
	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}
	now := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	conv := larkxID + ":generic-429"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "generic-429", Name: "429 review"}
	h.store.mu.Unlock()
	w := &Worker{Name: "agy-429", Kind: "agy", Thread: thread, PaneID: pane, Conv: conv, Status: "done"}
	sp.st.Workers[w.Name] = w
	request := sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask")
	request.Status = "delivered"
	w.ConvTrigger = request.ID
	f.panes[pane].screen = "API Error: 429 Too Many Requests\n❯"

	sp.workerSettled(t.Context(), w, false)
	if w.Resumed != 1 || !w.ResumeAt.Equal(now.Add(routerRetryWait[0])) || w.ConvTrigger != request.ID {
		t.Fatalf("generic 429 lost its pre-existing short retry: %+v", w)
	}
	if len(sp.st.Entries) != 0 || len(h.store.outs("conv = ?", conv)) != 0 {
		t.Fatalf("first transient 429 should stay quiet and private: %+v", sp.st.Entries)
	}
}

// A short rate burst can still carry a strong-limit noun. The watchdog's burst
// veto applies here too: a "try again in 30s" reset is retried on the short
// schedule rather than treated as a hours-long hard quota.
func TestAgyExternalShortBurstWithLimitNounKeepsShortRetry(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 0, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "agy")
	s.home = t.TempDir()
	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}
	now := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	conv := larkxID + ":burst-429"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "burst-429", Name: "burst review"}
	h.store.mu.Unlock()
	w := &Worker{Name: "agy-burst", Kind: "agy", Thread: thread, PaneID: pane, Conv: conv, Status: "done"}
	sp.st.Workers[w.Name] = w
	request := sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask")
	request.Status = "delivered"
	w.ConvTrigger = request.ID
	f.panes[pane].screen = "API Error: 429 usage limit reached, try again in 30s\n❯"

	if !hardQuotaLineMatches(f.panes[pane].screen) || !transientRateBurstRe.MatchString(f.panes[pane].screen) {
		t.Fatal("fixture must match both the strong-limit phrase and the burst veto to be meaningful")
	}
	sp.workerSettled(t.Context(), w, false)
	// The burst veto keeps it on the retry path (its "try again in 30s" reset is
	// honored by the existing reset scheduler), instead of a hard-quota failure.
	if w.Resumed != 1 || w.ResumeAt.IsZero() || !w.ResumeAt.After(now) || w.RuntimeError || w.ConvTrigger != request.ID {
		t.Fatalf("short burst did not keep an in-place retry plan: %+v", w)
	}
	if len(sp.st.Entries) != 0 {
		t.Fatalf("short burst should stay quiet: %+v", sp.st.Entries)
	}
}

// A terminal quota notice is settled once per turn on every external channel,
// not just Lark: a repeated settlement with no new turn must not re-notify.
func TestAgyNonLarkExternalQuotaVisibleOnce(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 0, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "agy")
	s.home = t.TempDir()
	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}
	conv := wechatBuiltin + ":quota-once"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: wechatBuiltin, Chat: "quota-once", Name: "dedup review"}
	h.store.mu.Unlock()
	w := &Worker{Name: "agy-wechat-once", Kind: "agy", Thread: thread, PaneID: pane, Conv: conv, Status: "done"}
	sp.st.Workers[w.Name] = w
	request := sp.Ingest("ext:"+wechatBuiltin, thread, "owner", "request", "", w.Name, "ask")
	request.Status = "delivered"
	w.ConvTrigger = request.ID
	f.panes[pane].screen = agyIndividualQuotaScreen

	sp.workerSettled(t.Context(), w, false)
	sp.workerSettled(t.Context(), w, false)
	if len(sp.st.Entries) != 1 {
		t.Fatalf("same non-Lark quota event produced %d main-thread notices, want one: %+v", len(sp.st.Entries), sp.st.Entries)
	}
	if len(h.store.outs("conv = ?", conv)) != 0 {
		t.Fatal("quota error leaked to the external conversation")
	}
}
