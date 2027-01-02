package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// A backup channel without an alias starts with the model saved for it.

func fallbackModelHub(t *testing.T) (*Super, <-chan []string) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.s.setSuper(sp)
	starts := make(chan []string, 4)
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := f.dial(ctx)
		if err != nil {
			return nil, err
		}
		return startCapture{conn, starts}, nil
	}
	sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "claude-demo", Kind: "claude", Model: "sonnet"}}}, nil)
	return sp, starts
}

// saveFallbackChain saves one backup slot for both chains through the settings API.
func saveFallbackChain(t *testing.T, sp *Super, slot string) RouterFallbackTarget {
	t.Helper()
	sp.mu.Lock()
	current, err := json.Marshal(sp.st.Settings)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(current, &settings); err != nil {
		t.Fatal(err)
	}
	policy := json.RawMessage(`{"enabled":true,"primary_account_mode":"single","base_cooldown_minutes":15,"respect_reset":true,"max_cooldown_hours":168,"chain":[` + slot + `]}`)
	settings["router_failover"], settings["dispatch_failover"] = policy, policy
	body, err := json.Marshal(map[string]any{"settings": settings})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings: %d %s", rec.Code, rec.Body)
	}
	sp.flush()
	stored, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Settings.DispatchFailover.Chain[0]
}

func wantStart(t *testing.T, starts <-chan []string, pairs ...string) {
	t.Helper()
	select {
	case args := <-starts:
		for i := 0; i < len(pairs); i += 2 {
			at := slices.Index(args, pairs[i])
			if at < 0 || at+1 == len(args) || args[at+1] != pairs[i+1] {
				t.Fatalf("started with %q, want %s %s", args, pairs[i], pairs[i+1])
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no agent was started")
	}
}

func TestFallbackModelSavedAndUsedByDispatch(t *testing.T) {
	sp, starts := fallbackModelHub(t)
	slot := saveFallbackChain(t, sp, `{"id":"b1","enabled":true,"kind":"claude","model":"opus","effort":"high","account_mode":"single"}`)
	if slot.Model != "opus" || slot.Effort != "high" {
		t.Fatalf("stored slot = %+v", slot)
	}

	sp.mu.Lock()
	sp.st.Settings.WorkerKind, sp.st.Settings.WorkerModel = "codex", ""
	err := sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), sp.now(), "quota", "429 quota exceeded")
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	w, started, err := sp.Spawn(SpawnSpec{Task: "run checks", Name: "on-backup", Cwd: sp.dir, Thread: mainThread})
	if err != nil {
		t.Fatal(err)
	}
	wantStart(t, starts, "--model", "opus", "--effort", "high")
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not start")
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.Kind != "claude" || workerAlias(w) != "" {
		t.Fatalf("worker = %s through %q", w.Kind, workerAlias(w))
	}
}

func TestFallbackModelUsedByRouterSwitch(t *testing.T) {
	sp, starts := fallbackModelHub(t)
	saveFallbackChain(t, sp, `{"id":"b1","enabled":true,"kind":"claude","model":"opus","effort":"high","account_mode":"single"}`)
	sp.mu.Lock()
	sp.routerFallback.Phase = fallbackRotated
	sp.routerFallback.Primary = primaryRouterTarget(sp.st.Settings)
	err := sp.recoverRouterTargetLocked("b1", nil)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	sp.tickRouterFallback(t.Context())
	wantStart(t, starts, "--model", "opus", "--effort", "high")
	waitRouterLaunch(t, sp)
}

// Through an alias and back, the earlier model does not return.
func TestFallbackAliasDropsModel(t *testing.T) {
	sp, _ := fallbackModelHub(t)
	for _, step := range []struct{ slot, model string }{
		{`{"id":"b1","enabled":true,"kind":"claude","model":"opus","account_mode":"single"}`, "opus"},
		{`{"id":"b1","enabled":true,"kind":"claude","alias":"claude-demo","model":"opus","account_mode":"single"}`, ""},
		{`{"id":"b1","enabled":true,"kind":"claude","account_mode":"single"}`, ""},
	} {
		if got := saveFallbackChain(t, sp, step.slot).Model; got != step.model {
			t.Fatalf("saving %s stored model %q, want %q", step.slot, got, step.model)
		}
	}
}

// Two models without an alias are two channels, each with its own cooldown.
func TestFallbackModelsCoolDownApart(t *testing.T) {
	sp, _ := fallbackModelHub(t)
	opus := RouterFallbackTarget{ID: "b1", Enabled: true, Kind: "claude", Model: "opus", AccountMode: RouterAccountSingle}
	sonnet := RouterFallbackTarget{ID: "b2", Enabled: true, Kind: "claude", Model: "sonnet", AccountMode: RouterAccountSingle}
	seedDispatchFailover(sp, []RouterFallbackTarget{opus, sonnet})
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	if err := sp.recordDispatchCooldownLocked(opus.target(), now, "quota", "429 quota exceeded"); err != nil {
		t.Fatal(err)
	}
	if !sp.dispatchTargetCoolingLocked(opus.target(), now) || sp.dispatchTargetCoolingLocked(sonnet.target(), now) {
		t.Fatal("only the exhausted model should cool down")
	}
	picked, ok := sp.pickDispatchFallbackTargetLocked(routerTargetRef{Kind: "codex"}, nil, nil, now)
	if !ok || picked.SlotID != "b2" || picked.Model != "sonnet" {
		t.Fatalf("picked %+v, want the other model", picked)
	}
}

func TestFallbackModelUsedByManualRetry(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	seedDispatchFailover(sp, []RouterFallbackTarget{{ID: "b1", Enabled: true, Kind: "claude", Model: "opus", Effort: "high", AccountMode: RouterAccountSingle}})
	_, trig := seedDedicatedLarkConv(t, sp, h, "oc_model", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	err := sp.flushLocked()
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel",
		strings.NewReader(`{"trigger_id":"`+trig.ID+`","channel_id":"b1"}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if ch := trig.ConvChannel; ch == nil || ch.Model != "opus" || ch.Effort != "high" || ch.Alias != "" {
		t.Fatalf("retry channel = %+v", ch)
	}
}

// The default model of a backup row is the agent's own, not the one the
// default channel has just used up.
func TestFallbackDefaultModelIsNotThePrimaryModel(t *testing.T) {
	sp, starts := fallbackModelHub(t)
	saveFallbackChain(t, sp, `{"id":"b1","enabled":true,"kind":"claude","account_mode":"single"}`)
	sp.mu.Lock()
	sp.st.Settings.WorkerKind, sp.st.Settings.WorkerModel, sp.st.Settings.WorkerEffort = "claude", "opus", "high"
	err := sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), sp.now(), "quota", "429 quota exceeded")
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.Spawn(SpawnSpec{Task: "run checks", Name: "on-backup", Cwd: sp.dir, Thread: mainThread}); err != nil {
		t.Fatal(err)
	}
	select {
	case args := <-starts:
		if slices.Contains(args, "--model") || slices.Contains(args, "--effort") {
			t.Fatalf("started with %q, want the agent's own model and effort", args)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no agent was started")
	}
}

// Once the default-model backup fails too, a chat moves on to the next one.
func TestFallbackDefaultModelMovesOnToNextBackup(t *testing.T) {
	base, starts := fallbackModelHub(t)
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, base.s.herdr)
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "b1", Enabled: true, Kind: "claude", AccountMode: RouterAccountSingle},
		{ID: "b2", Enabled: true, Kind: "claude", Model: "sonnet", AccountMode: RouterAccountSingle},
	})
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_default_model", larkOwner)
	sp.mu.Lock()
	sp.st.Settings.WorkerModel = "opus"
	w := &Worker{Name: "on-default", Kind: "claude", Run: &[2]string{"opus", ""}, Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: sp.now()}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	for _, slot := range []string{"b1", "b2"} {
		proveConvTurn(sp, w, trig)
		if !sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
			t.Fatalf("no switch to %s", slot)
		}
		sp.mu.Lock()
		chosen := trig.ConvChannel
		sp.mu.Unlock()
		if chosen == nil || chosen.SlotID != slot {
			t.Fatalf("switched to %+v, want %s", chosen, slot)
		}
		spec := SpawnSpec{Task: "answer", Name: "on-" + slot, Cwd: sp.dir, Thread: conv.threadOf(""), Conv: conv.ID}
		applyConvLaunchSpec(&spec, conv, &convLaunchPlan{convCh: chosen, chosen: chosen, dispatchConfigured: true}, Worker{}, false, "")
		next, started, err := sp.Spawn(spec)
		if err != nil {
			t.Fatal(err)
		}
		<-starts
		select {
		case err := <-started:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the worker did not start")
		}
		sp.mu.Lock()
		trig.ConvChannel, next.ConvTrigger, next.Status = nil, trig.ID, "idle"
		sp.mu.Unlock()
		w = next
	}
}

// A check names a model the channel does not offer; other failures keep their own reason.
func TestFallbackProbeNamesUnavailableModel(t *testing.T) {
	for output, want := range map[string]string{
		`{"is_error":true,"result":"There's an issue with the selected model (nope). It may not exist or you may not have access to it. Run --model to pick a different model."}`: probeModelUnavailable,
		`HTTP 404 {"error":{"code":"model_not_found","message":"unknown provider for model nope","type":"invalid_request_error"}}`:                                                probeModelUnavailable,
		`HTTP 400 {"detail":"The 'nope' model is not supported when using Codex with a ChatGPT account."}`:                                                                        probeModelUnavailable,
		`HTTP 404 {"error":{"message":"models/nope is not found for API version v1beta"}}`:                                                                                        probeModelUnavailable,
		`HTTP 401 {"error":{"message":"unauthorized"}}`:                                                                                                                           "",
		`HTTP 500 {"error":{"message":"internal"}}`:                                                                                                                               "",
	} {
		got := routerQuotaProbeResult("claude", output, "", errors.New("exit 1"), time.Now())
		if got.Status != probeError || got.ReasonCode != want || got.Reason == "" {
			t.Errorf("%s: %+v, want code %q", output, got, want)
		}
	}
	if got := routerQuotaProbeResult("claude", `HTTP 429 {"error":{"message":"quota exceeded for model nope"}}`, "", errors.New("exit 1"), time.Now()); got.Status != probeLimited {
		t.Errorf("a used-up quota was read as %+v", got)
	}
}
