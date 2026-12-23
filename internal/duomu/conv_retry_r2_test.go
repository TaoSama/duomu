package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestR2P1SameLine429And401Or403NeverAutoSwitches(t *testing.T) {
	combinedAuthLines := []string{
		"API Error: 429 quota exceeded (HTTP 403)",
		"HTTP 429 Too Many Requests; status=401",
		"API Error: 429 usage limit reached, Error: 403",
		"API Error: 429 quota exceeded (code: 403)",
		"API Error: 429 Too Many Requests / 401 Unauthorized",
	}
	for _, line := range combinedAuthLines {
		if !isConvAuthError(line) {
			t.Fatalf("expected isConvAuthError(%q) = true", line)
		}
		if isConvAutoFallbackError(line, stopQuota, true) {
			t.Fatalf("expected isConvAutoFallbackError(%q) = false", line)
		}
		screen := line + "\nRetrying in 10s (attempt 2/5)"
		if msg, hit := detectWorkerHardQuotaScreen(screen, "排查问题"); hit {
			t.Fatalf("watchdog misclassified combined 429+auth line %q as hard quota: %q", line, msg)
		}
	}

	// Incidental numbers like "401s" must not false-positive as HTTP 401.
	if isConvAuthError("API Error: 429 quota exceeded, resets in 401s") {
		t.Fatal("incidental number 401s must not classify as auth error")
	}

	// Direct failWorkerHardQuota with same-line 429 + HTTP 403 must stay manual.
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_r2_429_403", larkOwner)

	sp.mu.Lock()
	trig.Status = "delivered"
	w := &Worker{
		Name:        "larkx-429-403",
		Kind:        "claude",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		Status:      "working",
		CreatedAt:   now,
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 quota exceeded (HTTP 403)")

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if trig.ConvFallbackTried || trig.ConvChannel != nil {
		t.Fatalf("combined 429+403 must NOT auto-switch to backup #1, got trig=%+v", trig)
	}
	if !w.RuntimeError || w.LastFailedTrigger != trig.ID {
		t.Fatalf("combined 429+403 must preserve manual retry trigger=%s, got worker=%+v", trig.ID, w)
	}
}

func TestR2P2RetryHistoricalFailedTriggerRefusesKillingActiveNewTurn(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, t1 := seedDedicatedLarkConv(t, sp, h, "oc_r2_busy", larkOwner)
	sp.mu.Lock()
	t1.Status = "failed"
	t2, th := sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "成员A", "新的问题", "om_r2_t2", "", "")
	t2.WaitForConvWorker = true
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t2.Status = "delivered"
	sp.publishTriggerLocked(t2, th)
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	liveWorker := &Worker{
		Name:        "larkx-busy-t2",
		Kind:        "claude",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: t2.ID,
		Status:      "working",
		CreatedAt:   now,
	}
	sp.st.Workers[liveWorker.Name] = liveWorker
	h.store.update(conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.Worker = liveWorker.Name }) })
	sp.mu.Unlock()

	// Subcase A: Worker is actively working on newer turn t2 -> retrying old t1 returns 409 and preserves t2!
	body, _ := json.Marshal(map[string]string{"trigger_id": t1.ID, "channel_id": "backup1"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("retry old t1 while t2 is working status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "当前回合完成后再试") {
		t.Fatalf("409 body=%s, expected localized busy-turn error", rec.Body.String())
	}

	sp.mu.Lock()
	if liveWorker.Ended || liveWorker.BotAgentRetiring || liveWorker.ConvTrigger != t2.ID || liveWorker.Status != "working" {
		sp.mu.Unlock()
		t.Fatalf("active worker for t2 was mutated/killed: %+v", liveWorker)
	}
	if t1.ConvChannel != nil {
		sp.mu.Unlock()
		t.Fatalf("historical trigger t1 should not have been requeued: %+v", t1)
	}

	// Subcase B: Even if worker status momentarily reads "idle" while still anchored to t2, refuse 409!
	liveWorker.Status = "idle"
	sp.mu.Unlock()

	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("retry old t1 while worker still anchored to t2 status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if liveWorker.Ended || liveWorker.BotAgentRetiring || liveWorker.ConvTrigger != t2.ID {
		t.Fatalf("anchored worker for t2 was mutated/killed: %+v", liveWorker)
	}
}

func TestR2P3BotProfileMachineOverridesOfflineGlobalExtSettingInSnapshotAndAPI(t *testing.T) {
	// Hub ("") is online; global lark-bot ExtSetting points to an OFFLINE machine.
	herdr := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	binding := &extproto.ChannelBinding{
		ID:    "bind-1",
		Owner: "owner-1",
	}
	botID := "bot-1"
	profile := larkBotAgentSettings{
		Enabled: true,
		WorkerAgentSettings: WorkerAgentSettings{
			WorkerKind:    "codex",
			WorkerMachine: "",
			WorkerAlias:   "bot-codex",
		},
	}

	h.mu.Lock()
	h.sets[larkBotID] = ExtSetting{ID: larkBotID, Enabled: true, Machine: "node-offline"}
	h.botAgents[botAgentKey(botID, binding)] = profile
	h.runs[larkBotID] = &extRun{
		h:    h,
		peer: &extproto.Peer{},
		status: extproto.Status{
			Bots: []extproto.BotStatus{{ID: botID, State: extproto.StateOK, Binding: binding}},
		},
	}
	h.mu.Unlock()

	chat := binding.ID + "/oc_bot_grp"
	conv := InboxConv{
		ID:      convID(larkBotID, chat),
		Ext:     larkBotID,
		Chat:    chat,
		Kind:    chatGroup,
		Name:    "机器人专属群",
		On:      true,
		Handler: handlerAgent,
	}
	h.store.ensureConv(conv)

	sp.mu.Lock()
	trig, th := sp.prepareTriggerLocked(larkBotSource, conv.threadOf(""), "成员A", "帮我查日志", "om_bot_1", "", "")
	trig.WaitForConvWorker = true
	trig.Status = "failed"
	sp.publishTriggerLocked(trig, th)
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	w := &Worker{
		Name:              "lark-bot-err",
		Kind:              "codex",
		Machine:           "",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "error",
		Ended:             true,
		RuntimeError:      true,
		LastError:         "API Error: 429 quota exceeded",
		LastFailedTrigger: trig.ID,
		CreatedAt:         now,
	}
	sp.st.Workers[w.Name] = w
	sp.notifyConvErrorLocked(w, trig.ID, "机器人专属助手失败")
	sp.mu.Unlock()

	// 1. Snapshot ConvDispatch for this conv MUST reflect bot profile (online Hub / codex / bot-codex),
	// NOT the offline global ExtSetting.Machine ("node-offline").
	snap := srv.superStateSnapshot(false, false, nil)
	shown, ok := snap.ConvDispatch[conv.ID]
	if !ok {
		t.Fatalf("snapshot missing ConvDispatch[%s]: %+v", conv.ID, snap.ConvDispatch)
	}
	if shown.Machine != "" || shown.Kind != "codex" || shown.Alias != "bot-codex" {
		t.Fatalf("snapshot ConvDispatch[%s] = %+v, want hub/codex/bot-codex", conv.ID, shown)
	}

	// 2. Non-default channel must still be rejected with 400.
	badBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-default channel for bot profile status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// 3. channel_id="default" MUST resolve via bot profile (online Hub) -> 202 Accepted (NOT 503!).
	okBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": w.Name, "channel_id": "default"})
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("default retry for bot profile on online hub status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	requeued := sp.st.trigger(trig.ID)
	sp.mu.Unlock()
	if requeued == nil || requeued.ConvChannel == nil ||
		requeued.ConvChannel.Machine != shown.Machine ||
		requeued.ConvChannel.Kind != shown.Kind ||
		requeued.ConvChannel.Alias != shown.Alias {
		t.Fatalf("requeued ConvChannel = %+v, want exact match with snapshot %+v", requeued.ConvChannel, shown)
	}
}
