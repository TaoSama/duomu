package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mockRemoteNodeClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	c := ts.Client()
	c.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(ts.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	return c
}

// TestDispatchReview1_LimitToCwdRevalidatedBeforeSpawn verifies blocking item #1:
// when a bot profile is tightened to LimitToCwd=true while a trigger with a
// queued remote ConvChannel is waiting, launch planning MUST re-read the latest
// bot route and block a manual remote pick (and re-select locally for auto)
// rather than launching on remote with an empty Cwd.
func TestDispatchReview1_LimitToCwdRevalidatedBeforeSpawn(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"remote-1": {ID: "remote-1", Online: true, Agents: []string{"claude", "codex"}},
		},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: "remote-1", Alias: "cc-rem"},
		{ID: "d2", Enabled: true, Kind: "claude", Machine: "", Alias: "cc-loc"},
	})
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cc-loc", Kind: "claude"}}}, nil)
	srv.aliases.put("remote-1", aliasReport{Aliases: []LauncherAlias{{Name: "cc-rem", Kind: "claude"}}}, nil)

	profile := larkBotAgentSettings{
		Enabled:    true,
		LimitToCwd: false,
		WorkerAgentSettings: WorkerAgentSettings{
			WorkerKind:  "codex",
			WorkerAlias: "cx-bot",
			WorkerCwd:   "/srv/project-a",
		},
	}
	conv, trig := seedLarkBotProfileConv(t, sp, h, "bot-tighten", profile)

	// Step 1: while LimitToCwd=false, user manually selects remote-1 slot d1 (202).
	body, _ := json.Marshal(map[string]any{"trigger_id": trig.ID, "channel_id": "d1", "force": true})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manual pick while LimitToCwd=false status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	// Step 2: while queued, admin tightens the bot profile to LimitToCwd=true!
	staleRoute := h.larkBotRoute(conv, h.setting(larkBotID))
	h.mu.Lock()
	for k, v := range h.botAgents {
		v.LimitToCwd = true
		h.botAgents[k] = v
	}
	h.mu.Unlock()

	sp.mu.Lock()
	queued := sp.st.trigger(trig.ID)
	sp.mu.Unlock()

	plan := h.planConvWorkerLaunch(conv, Worker{}, queued, staleRoute, false)
	if plan.blockedErr == "" {
		t.Fatalf("expected manual remote pick to be blocked after LimitToCwd tightened, got plan=%+v", plan)
	}
	if !plan.botRoute.profile.LimitToCwd {
		t.Fatalf("plan must refresh latest botRoute with LimitToCwd=true")
	}

	// Step 3: for an automatic queued remote fallback, tightening LimitToCwd must
	// re-select a local slot (d2) and preserve WorkerCwd instead of clearing Cwd on remote.
	sp.mu.Lock()
	queued.ConvChannel = &convChannelTarget{
		SlotID:  "d1",
		Kind:    "claude",
		Machine: "remote-1",
		Alias:   "cc-rem",
		Manual:  false,
	}
	queued.ConvManualChannel = false
	sp.mu.Unlock()

	autoPlan := h.planConvWorkerLaunch(conv, Worker{}, queued, staleRoute, false)
	if autoPlan.blockedErr != "" {
		t.Fatalf("auto fallback should re-select local slot, got blockedErr=%q", autoPlan.blockedErr)
	}
	var spec SpawnSpec
	applyConvLaunchSpec(&spec, conv, &autoPlan, Worker{}, false, "")
	if spec.Machine != "" {
		t.Fatalf("auto fallback after LimitToCwd=true landed on machine=%q, want local \"\"", spec.Machine)
	}
	if spec.Cwd != "/srv/project-a" {
		t.Fatalf("auto fallback after LimitToCwd=true cleared Cwd=%q, want /srv/project-a", spec.Cwd)
	}
}

// TestDispatchReview2_ManualChoiceNeverAutoSwitchesOn429 verifies blocking item #2:
// once the user manually chooses a channel via retry API, even after launch clears
// ConvChannel and even if earlier auto-fallback attempts existed, hitting 429 must
// NOT auto-switch to another backup slot.
func TestDispatchReview2_ManualChoiceNeverAutoSwitchesOn429(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc1"},
		{ID: "d2", Enabled: true, Kind: "antigravity", Alias: "ag2"},
	})
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cc1", Kind: "claude"}}}, nil)
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_manual_429", larkOwner)

	// Simulate an earlier auto-fallback attempt before user manually picked d1.
	sp.mu.Lock()
	trig.Status = "delivered"
	trig.ConvFallbackTried = true
	trig.ConvTriedChannels = []string{"codex||cx|"}
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	body, _ := json.Marshal(map[string]any{"trigger_id": trig.ID, "channel_id": "d1", "force": true})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manual pick d1 status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	// Simulate successful worker startup clearing ConvChannel.
	sp.mu.Lock()
	w := &Worker{
		Name:             "larkx-manual-d1",
		Kind:             "claude",
		Alias:            strPtr("cc1"),
		Conv:             conv.convKey(""),
		Thread:           conv.threadOf(""),
		ConvTrigger:      trig.ID,
		Status:           "working",
		FollowedFallback: true,
		FallbackGen:      1,
	}
	sp.st.Workers[w.Name] = w
	h.clearConvLaunchFailureStateLocked(w, conv.convKey(""), trig)
	sp.mu.Unlock()

	// Now worker hits 429: MUST NOT auto-switch to d2!
	if sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
		t.Fatalf("manual channel pick must NOT auto-switch on 429; got ConvChannel=%+v", trig.ConvChannel)
	}
	// Hard-quota screen path must ALSO respect manual channel pick!
	sp.mu.Lock()
	_, hqSwitched := sp.tryAutoFallbackConvHardQuotaLocked(w, trig.ID, "API Error: 429 weekly limit reached")
	sp.mu.Unlock()
	if hqSwitched {
		t.Fatal("manual channel pick must NOT auto-switch via hard-quota path")
	}
}

// TestDispatchReview3_OldNodeAlias404NeverFallsBackToPlainCLI verifies blocking item #3:
// when a remote node returns 404 on /api/aliases, a dispatch fallback slot with an
// explicit alias must fail strictly (auto path skips to d2; manual API rejects)
// instead of falling back to plain native CLI.
func TestDispatchReview3_OldNodeAlias404NeverFallsBackToPlainCLI(t *testing.T) {
	oldClient := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"old-node": {ID: "old-node", Online: true, Agents: []string{"claude", "codex"}, client: oldClient},
		},
	}

	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "codex", Machine: "old-node", Alias: "needsalias"},
		{ID: "d2", Enabled: true, Kind: "claude", Machine: "", Alias: "cc-local"},
	})
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cc-local", Kind: "claude"}}}, nil)

	_, trig := seedDedicatedLarkConv(t, sp, h, "oc_old_node", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Manual pick of d1 on old-node whose /api/aliases returns 404 MUST return error (not 202).
	body, _ := json.Marshal(map[string]any{"trigger_id": trig.ID, "channel_id": "d1", "force": true})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code == http.StatusAccepted {
		t.Fatalf("manual pick of alias on old node (404 /api/aliases) must fail, got 202 body=%s", rec.Body.String())
	}

	// After failed alias read is cached, auto-pick MUST skip d1 and pick d2!
	sp.mu.Lock()
	picked, ok := sp.pickDispatchFallbackTargetLocked(routerTargetRef{Kind: "codex", Alias: "cx"}, nil, nil, now)
	sp.mu.Unlock()
	if !ok || picked.SlotID != "d2" {
		t.Fatalf("auto-pick must skip old-node alias slot d1 and select d2; ok=%v picked=%+v", ok, picked)
	}
}

// TestDispatchReview4_PoolSameChannelRetriesHonoredBeforeSwitch verifies blocking item #4:
// when a dispatch channel is configured as AccountMode="pool" with SameAliasMaxRetries=3,
// the first 3 429s must retry a fresh session on the same channel (without cooling it down
// or jumping to d1), and only the 4th 429 cools down the pool and switches to d1.
func TestDispatchReview4_PoolSameChannelRetriesHonoredBeforeSwitch(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "cx-pool"
	p := defaultDispatchFailoverPolicy()
	p.Enabled = true
	p.PrimaryAccountMode = RouterAccountPool
	p.PrimarySameAliasRetries = 3
	p.Chain = []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc1"},
	}
	sp.st.Settings.DispatchFailover = p
	sp.mu.Unlock()

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_pool_retry", larkOwner)
	makeWorker := func(name string) *Worker {
		sp.mu.Lock()
		trig.ConvChannel = nil
		w := &Worker{
			Name:        name,
			Kind:        "codex",
			Alias:       strPtr("cx-pool"),
			Conv:        conv.convKey(""),
			Thread:      conv.threadOf(""),
			ConvTrigger: trig.ID,
			ConvAttempt: trig.ConvAttempt,
			Status:      "working",
		}
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		return w
	}

	// Attempts 1, 2, 3 must stay on cx-pool (same channel) and NOT cool it down!
	for attempt := 1; attempt <= 3; attempt++ {
		w := makeWorker("pool-w-" + string(rune('0'+attempt)))
		if !sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
			t.Fatalf("attempt %d: expected same-channel pool retry", attempt)
		}
		if trig.ConvChannel == nil || trig.ConvChannel.Alias != "cx-pool" {
			t.Fatalf("attempt %d: expected retry on same pool cx-pool, got %+v", attempt, trig.ConvChannel)
		}
		sp.mu.Lock()
		cooling := sp.dispatchTargetCoolingLocked(routerTargetRef{Kind: "codex", Alias: "cx-pool"}, now)
		sp.mu.Unlock()
		if cooling {
			t.Fatalf("attempt %d: pool channel must NOT enter cooldown while same-channel retries remain", attempt)
		}
	}

	// Attempt 4 exhausts the 3 same-channel retries -> cools down cx-pool and switches to d1!
	w4 := makeWorker("pool-w-4")
	if !sp.tryAutoFallbackConv(w4, trig, "API Error: 429 quota exceeded") {
		t.Fatal("attempt 4: expected failover to d1 after pool retries exhausted")
	}
	if trig.ConvChannel == nil || trig.ConvChannel.SlotID != "d1" {
		t.Fatalf("attempt 4: expected switch to d1, got %+v", trig.ConvChannel)
	}
	sp.mu.Lock()
	cooling := sp.dispatchTargetCoolingLocked(routerTargetRef{Kind: "codex", Alias: "cx-pool"}, now)
	sp.mu.Unlock()
	if !cooling {
		t.Fatal("attempt 4: cx-pool should now be in cooldown after exhausting pool retries")
	}
}

// TestDispatchReview5_StaleProbeDoesNotClearNewerCooldown verifies blocking item #5:
// if a probe starts before a 429 happens and finishes with healthy AFTER the 429
// recorded a cooldown, the stale healthy probe MUST NOT clear the newer cooldown.
func TestDispatchReview5_StaleProbeDoesNotClearNewerCooldown(t *testing.T) {
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var once sync.Once
	probeClient := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeRouterProbePath {
			once.Do(func() { close(probeStarted) })
			<-releaseProbe
			writeJSON(w, http.StatusOK, routerQuotaProbe{Status: probeHealthy})
			return
		}
		http.NotFound(w, r)
	}))
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"probe-node": {ID: "probe-node", Online: true, Agents: []string{"claude", "codex"}, client: probeClient},
		},
	}

	sp, _, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	target := routerTargetRef{Kind: "codex", Machine: "probe-node", Alias: "cx-race"}
	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerMachine = "probe-node"
	sp.st.Settings.WorkerAlias = "cx-race"
	p := defaultDispatchFailoverPolicy()
	p.Enabled = true
	p.Chain = []RouterFallbackTarget{{ID: "d1", Enabled: true, Kind: "claude", Machine: "probe-node", Alias: "cc1", AccountMode: RouterAccountSingle}}
	sp.st.Settings.DispatchFailover = p
	sp.mu.Unlock()

	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		srv.superProbeDispatchFallback(rec, httptest.NewRequest(http.MethodPost, dispatchFallbackAPI+"probe", strings.NewReader(`{}`)))
		done <- rec.Code
	}()

	<-probeStarted
	// While probe is in flight, a real 429 puts cx-race into cooldown!
	sp.mu.Lock()
	if err := sp.recordDispatchCooldownLocked(target, now, "quota", "API Error: 429 quota exceeded"); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Release the stale healthy probe.
	close(releaseProbe)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("probe HTTP status = %d, want 200", code)
	}

	sp.mu.Lock()
	stillCooling := sp.dispatchTargetCoolingLocked(target, now)
	sp.mu.Unlock()
	if !stillCooling {
		t.Fatal("stale healthy probe cleared a newer 429 cooldown!")
	}
}

// TestDispatchReview6_DispatchPolicySurvivesOldHubSettingsOverwrite verifies blocking item #6:
// saving DispatchFailover also writes a dedicated KV backup; if an older hub binary
// overwrites kv.settings without the dispatch_failover field, upgrading back to the
// new binary restores DispatchFailover on loadState.
func TestDispatchReview6_DispatchPolicySurvivesOldHubSettingsOverwrite(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	st := defaultState()
	st.Settings.WorkerKind = "codex"
	st.Settings.WorkerAlias = "cx"
	st.Settings.DispatchFailover = RouterFailoverPolicy{
		Enabled:             true,
		PrimaryAccountMode:  RouterAccountPool,
		BaseCooldownMinutes: 30,
		Chain: []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc1"},
			{ID: "d2", Enabled: true, Kind: "antigravity", Alias: "ag2"},
		},
	}
	if err := saveState(db, st, nil); err != nil {
		t.Fatal(err)
	}

	// Simulate an older hub binary loading kv.settings (unmarshaling into a struct
	// without dispatch_failover) and writing kv.settings back without dispatch_failover.
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k='settings'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var oldSettings map[string]any
	if err := json.Unmarshal([]byte(raw), &oldSettings); err != nil {
		t.Fatal(err)
	}
	delete(oldSettings, "dispatch_failover")
	oldSettings["reply_chars"] = 300
	stripped, _ := json.Marshal(oldSettings)
	if _, err := db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES('settings', ?)`, string(stripped)); err != nil {
		t.Fatal(err)
	}

	// Upgrade back to new binary: loadState must recover DispatchFailover from dedicated KV!
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Settings.DispatchFailover.Enabled || len(reloaded.Settings.DispatchFailover.Chain) != 2 {
		t.Fatalf("DispatchFailover lost after old-hub settings write: %+v", reloaded.Settings.DispatchFailover)
	}
	if reloaded.Settings.DispatchFailover.Chain[0].ID != "d1" || reloaded.Settings.DispatchFailover.Chain[1].ID != "d2" {
		t.Fatalf("restored chain mismatch: %+v", reloaded.Settings.DispatchFailover.Chain)
	}
}

// TestDispatchReview7_ConcurrentManualRetryOnlyOne202 verifies R2 blocking item #1:
// two concurrent manual retries targeting remote alias slots (d1 and d2) for the
// same trigger MUST NOT both return 202 and overwrite each other. The first claims
// convRetryInFlight before releasing sp.mu for alias verification, so the second
// gets 409 immediately; and if alias verification fails, the lock is rolled back
// so a subsequent retry can proceed.
func TestDispatchReview7_ConcurrentManualRetryOnlyOne202(t *testing.T) {
	aliasEntered := make(chan struct{})
	releaseAlias := make(chan struct{})
	var enterOnce sync.Once
	var failAlias sync.Map // alias -> bool
	remoteClient := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/aliases" {
			enterOnce.Do(func() { close(aliasEntered) })
			<-releaseAlias
			var list []LauncherAlias
			if _, bad := failAlias.Load("bad-rem"); !bad {
				list = append(list, LauncherAlias{Name: "cc-d1", Kind: "claude"}, LauncherAlias{Name: "cx-d2", Kind: "codex"})
			}
			writeJSON(w, http.StatusOK, aliasReport{Aliases: list})
			return
		}
		http.NotFound(w, r)
	}))
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"rem-a": {ID: "rem-a", Online: true, Agents: []string{"claude", "codex"}, client: remoteClient},
		},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: "rem-a", Alias: "cc-d1"},
		{ID: "d2", Enabled: true, Kind: "codex", Machine: "rem-a", Alias: "cx-d2"},
		{ID: "d_bad", Enabled: true, Kind: "claude", Machine: "rem-a", Alias: "missing-alias"},
	})
	_, trig := seedDedicatedLarkConv(t, sp, h, "oc_concurrent_retry", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Fire request 1 (d1), wait until it is inside remote alias verification,
	// then fire request 2 (d2) concurrently!
	res1Ch := make(chan int, 1)
	go func() {
		body, _ := json.Marshal(map[string]any{"trigger_id": trig.ID, "channel_id": "d1", "force": true})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		res1Ch <- rec.Code
	}()

	<-aliasEntered

	// While request 1 is probing remote aliases, request 2 MUST immediately get 409!
	body2, _ := json.Marshal(map[string]any{"trigger_id": trig.ID, "channel_id": "d2", "force": true})
	rec2 := httptest.NewRecorder()
	srv.superConvRetryChannel(rec2, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body2)))
	if rec2.Code != http.StatusConflict {
		close(releaseAlias)
		<-res1Ch
		t.Fatalf("concurrent 2nd retry during alias probe got HTTP %d (%s), want 409", rec2.Code, rec2.Body.String())
	}

	// Release request 1's alias probe -> request 1 succeeds with 202 and wins d1!
	close(releaseAlias)
	if code1 := <-res1Ch; code1 != http.StatusAccepted {
		t.Fatalf("1st retry got HTTP %d, want 202", code1)
	}
	sp.mu.Lock()
	got := sp.st.trigger(trig.ID)
	sp.mu.Unlock()
	if got == nil || got.ConvChannel == nil || got.ConvChannel.SlotID != "d1" {
		t.Fatalf("expected trigger to keep 1st winner d1, got %+v", got)
	}

	// Verify failed alias probe releases convRetryInFlight so a later valid retry succeeds!
	_, trig2 := seedDedicatedLarkConv(t, sp, h, "oc_concurrent_rollback", larkOwner)
	sp.mu.Lock()
	trig2.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	badBody, _ := json.Marshal(map[string]string{"trigger_id": trig2.ID, "channel_id": "d_bad"})
	badRec := httptest.NewRecorder()
	srv.superConvRetryChannel(badRec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(badBody)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("missing alias retry status=%d body=%s, want 400", badRec.Code, badRec.Body.String())
	}
	okBody, _ := json.Marshal(map[string]any{"trigger_id": trig2.ID, "channel_id": "d1", "force": true})
	okRec := httptest.NewRecorder()
	srv.superConvRetryChannel(okRec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if okRec.Code != http.StatusAccepted {
		t.Fatalf("retry after failed alias probe got HTTP %d (%s), want 202 (convRetryInFlight leaked?)", okRec.Code, okRec.Body.String())
	}
}

// TestDispatchReview8_AllDisabledSlotsBehaveAsUnconfigured verifies R2 blocking item #2:
// when DispatchFailover.Enabled=true but every slot in Chain is disabled, backend
// dispatchFailoverConfiguredLocked() MUST return false, dispatchFallbackViewLocked()
// MUST emit Configured=false with the legacy main RetryChannels (primary, r1, r2),
// and clicking every channel in RetryChannels MUST succeed (202, never 400).
func TestDispatchReview8_AllDisabledSlotsBehaveAsUnconfigured(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "cx-work"
	sp.st.Settings.RouterKind = "claude"
	sp.st.Settings.RouterAlias = "cc-main"
	sp.st.Settings.RouterFailover = RouterFailoverPolicy{
		Enabled: true,
		Chain: []RouterFallbackTarget{
			{ID: "backup1", Enabled: true, Kind: "codex", Alias: "cx-b1"},
			{ID: "backup2", Enabled: true, Kind: "antigravity", Alias: "ag-b2"},
		},
	}
	sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
		Enabled: true,
		Chain: []RouterFallbackTarget{
			{ID: "d1", Enabled: false, Kind: "claude", Alias: "cc-disabled-1"},
			{ID: "d2", Enabled: false, Kind: "codex", Alias: "cx-disabled-2"},
		},
	}
	if sp.dispatchFailoverConfiguredLocked() {
		sp.mu.Unlock()
		t.Fatal("dispatchFailoverConfiguredLocked() must be false when all chain slots are disabled")
	}
	view := sp.dispatchFallbackViewLocked(now)
	sp.mu.Unlock()

	if view == nil || view.Configured {
		t.Fatalf("expected dispatchFallbackView.Configured=false, got %+v", view)
	}
	var ids []string
	for _, ch := range view.RetryChannels {
		ids = append(ids, ch.ID)
	}
	wantIDs := []string{"default", "primary", "backup1", "backup2"}
	if strings.Join(ids, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("RetryChannels IDs = %v, want %v", ids, wantIDs)
	}

	// Every channel emitted in RetryChannels must be accepted by superConvRetryChannel (never 400)!
	for _, chID := range ids {
		_, trig := seedDedicatedLarkConv(t, sp, h, "oc_all_disabled_"+chID, larkOwner)
		sp.mu.Lock()
		trig.Status = "delivered"
		if err := sp.flushLocked(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": chID})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("channel %q from backend RetryChannels rejected with HTTP %d: %s", chID, rec.Code, rec.Body.String())
		}
	}
}

// TestDispatchReview9_UnconfiguredIgnoresAliasErrorsLikeMain verifies R2 blocking item #3:
// when dispatch failover is NOT configured, a temporary alias read error on a machine
// must NOT break legacy RouterFailover auto-borrow or manual channel selection (matching main).
func TestDispatchReview9_UnconfiguredIgnoresAliasErrorsLikeMain(t *testing.T) {
	oldClient := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"legacy-node": {ID: "legacy-node", Online: true, Agents: []string{"claude", "codex"}, client: oldClient},
		},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// Dispatch failover NOT configured; Router primary matches failed channel so
	// legacy main borrows backup1 on legacy-node (which has a transient alias read error).
	sp.mu.Lock()
	sp.st.Settings.DispatchFailover = RouterFailoverPolicy{Enabled: false}
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "cx"
	sp.st.Settings.RouterKind = "codex"
	sp.st.Settings.RouterAlias = "cx"
	sp.st.Settings.RouterFailover = RouterFailoverPolicy{
		Enabled: true,
		Chain: []RouterFallbackTarget{
			{ID: "backup1", Enabled: true, Kind: "claude", Machine: "legacy-node", Alias: "cc-legacy"},
		},
	}
	sp.mu.Unlock()
	// Seed a fresh alias read error (e.g. temporary timeout / old node 404).
	srv.aliases.put("legacy-node", aliasReport{}, http.ErrHandlerTimeout)

	// 1. Legacy auto-borrow must still pick backup1 (matching main).
	sp.mu.Lock()
	picked, ok := sp.pickDedicatedFallbackTargetLocked(routerTargetRef{Kind: "codex", Alias: "cx"}, now)
	sp.mu.Unlock()
	if !ok || picked.SlotID != "backup1" {
		t.Fatalf("unconfigured legacy auto-borrow must still pick backup1 despite alias read err, ok=%v picked=%+v", ok, picked)
	}

	// 2. Manual retry picking backup1 must still succeed (202, never 400).
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_legacy_alias_err", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": "backup1"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("unconfigured manual pick backup1 with alias read err got HTTP %d (%s), want 202", rec.Code, rec.Body.String())
	}

	// 3. Launching unconfigured legacy conv plan must NOT set StrictAlias=true.
	plan := h.planConvWorkerLaunch(conv, Worker{}, sp.st.trigger(trig.ID), larkBotRoute{}, false)
	var spec SpawnSpec
	applyConvLaunchSpec(&spec, conv, &plan, Worker{}, false, "")
	if spec.StrictAlias {
		t.Fatalf("unconfigured legacy launch must not force StrictAlias=true: %+v", spec)
	}
}

// TestDispatchReview10_QueuedSlotEditedDeletedOrCooledRevalidated verifies R2 blocking item #4:
// before launching a queued ConvChannel, planConvWorkerLaunch must re-check enabled state,
// full target (kind/machine/alias/model/effort), and cooldown:
//   - auto d1 whose alias was edited -> re-selects updated alias (not old alias)
//   - auto d1 after deleting the last slot (chain empty) -> clears ConvChannel (never old alias)
//   - auto d1 that entered cooldown while queued -> re-selects d2
//   - manual d1 that was edited or deleted while queued -> fails explicitly with blockedErr
func TestDispatchReview10_QueuedSlotEditedDeletedOrCooledRevalidated(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Alias: "old-alias"},
		{ID: "d2", Enabled: true, Kind: "antigravity", Alias: "ag-d2"},
	})
	// Primary is cooling so auto-reselection uses dispatch fallback chain.
	sp.mu.Lock()
	_ = sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), now, "quota", "429")
	sp.mu.Unlock()

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_reval_slot", larkOwner)

	// Subcase A: auto d1 queued with old-alias, then user edits d1 (same ID) to new-alias.
	sp.mu.Lock()
	trig.ConvChannel = &convChannelTarget{SlotID: "d1", Kind: "claude", Alias: "old-alias", Followed: true, FromDispatch: true}
	trig.ConvFallbackTried = true
	trig.ConvTriedChannels = []string{primaryDispatchTarget(sp.st.Settings).key()}
	sp.st.Settings.DispatchFailover.Chain[0].Alias = "new-alias"
	sp.mu.Unlock()

	planA := h.planConvWorkerLaunch(conv, Worker{}, trig, larkBotRoute{}, false)
	if planA.chosen == nil || planA.chosen.Alias != "new-alias" {
		t.Fatalf("auto edited slot should re-select new-alias, got chosen=%+v", planA.chosen)
	}

	// Subcase B: auto d1 queued, then user deletes ALL slots (chain empty!).
	sp.mu.Lock()
	trig.ConvChannel = &convChannelTarget{SlotID: "d1", Kind: "claude", Alias: "old-alias", Followed: true, FromDispatch: true}
	sp.st.Settings.DispatchFailover.Chain = nil
	sp.mu.Unlock()

	planB := h.planConvWorkerLaunch(conv, Worker{}, trig, larkBotRoute{}, false)
	if planB.chosen != nil && planB.chosen.Alias == "old-alias" {
		t.Fatalf("auto deleted last slot must NEVER launch old-alias, got chosen=%+v", planB.chosen)
	}

	// Subcase C: auto d1 queued, then d1 enters cooldown -> auto re-selects d2!
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc-d1"},
		{ID: "d2", Enabled: true, Kind: "antigravity", Alias: "ag-d2"},
	})
	sp.mu.Lock()
	_ = sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), now, "quota", "429")
	_ = sp.recordDispatchCooldownLocked(routerTargetRef{Kind: "claude", Alias: "cc-d1"}, now, "quota", "429")
	trig.ConvChannel = &convChannelTarget{SlotID: "d1", Kind: "claude", Alias: "cc-d1", Followed: true, FromDispatch: true}
	trig.ConvFallbackTried = true
	trig.ConvTriedChannels = []string{primaryDispatchTarget(sp.st.Settings).key()}
	sp.mu.Unlock()

	planC := h.planConvWorkerLaunch(conv, Worker{}, trig, larkBotRoute{}, false)
	if planC.chosen == nil || planC.chosen.SlotID != "d2" {
		t.Fatalf("auto cooled slot d1 should re-select d2, got chosen=%+v", planC.chosen)
	}

	// Subcase D: manual d1 queued, then user edits its alias -> explicit blockedErr!
	sp.mu.Lock()
	trig.ConvChannel = &convChannelTarget{SlotID: "d1", Kind: "claude", Alias: "cc-d1", Manual: true, Followed: true, FromDispatch: true}
	sp.st.Settings.DispatchFailover.Chain[0].Alias = "cc-d1-edited"
	sp.mu.Unlock()

	planD := h.planConvWorkerLaunch(conv, Worker{}, trig, larkBotRoute{}, false)
	if planD.blockedErr == "" {
		t.Fatalf("manual edited slot must fail explicitly with blockedErr, got plan=%+v", planD)
	}
}

// TestDispatchReview11_OrdinarySpawnColdCacheOldNode404SkipsToD2FirstTry verifies R2 blocking item #5:
// when default dispatch primary is cooling and d1 is an alias on a cold-cache old node
// returning 404 on /api/aliases, the VERY FIRST resolveDefaultDispatchSpec call must
// verify d1's alias, fail over immediately, and select d2 (not wait for a 2nd request).
func TestDispatchReview11_OrdinarySpawnColdCacheOldNode404SkipsToD2FirstTry(t *testing.T) {
	oldClient := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"old-cold-node": {ID: "old-cold-node", Online: true, Agents: []string{"claude", "codex"}, client: oldClient},
		},
	}
	sp, _, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// Seed dispatch failover: primary cooling, d1 on cold old-node (404), d2 local healthy.
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "codex", Machine: "old-cold-node", Alias: "needsalias"},
		{ID: "d2", Enabled: true, Kind: "claude", Machine: "", Alias: "cc-local"},
	})
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cc-local", Kind: "claude"}}}, nil)
	// Deliberately do NOT seed aliases for "old-cold-node" (cold cache!).
	sp.mu.Lock()
	_ = sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), now, "quota", "429")
	sp.mu.Unlock()

	spec := SpawnSpec{Task: "first ordinary spawn", Machine: ""}
	if !sp.resolveDefaultDispatchSpec(&spec) {
		t.Fatal("expected resolveDefaultDispatchSpec to succeed on first try")
	}
	if spec.Machine != "" || spec.Kind != "claude" || spec.Alias == nil || *spec.Alias != "cc-local" {
		t.Fatalf("first ordinary spawn under cold-cache old node 404 must land on d2 (cc-local), got machine=%q kind=%q alias=%v", spec.Machine, spec.Kind, spec.Alias)
	}
}

// TestDispatchReview12_ManualRetryRejectsSlotMutatedDuringAliasProbe verifies R3 P1 #1:
// if the user selects slot d1 (alias "chosen") and the slot's alias is changed to
// "replacement" while aliasOn is in flight, manual retry must return 409 asking
// the user to re-pick rather than silently queuing "replacement".
func TestDispatchReview12_ManualRetryRejectsSlotMutatedDuringAliasProbe(t *testing.T) {
	var sp *Super
	client := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/aliases" {
			http.NotFound(w, r)
			return
		}
		sp.mu.Lock()
		sp.st.Settings.DispatchFailover.Chain[0].Alias = "replacement"
		sp.mu.Unlock()
		writeJSON(w, http.StatusOK, aliasReport{
			Aliases: []LauncherAlias{
				{Name: "chosen", Kind: "claude"},
				{Name: "replacement", Kind: "claude"},
			},
		})
	}))
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"rem": {ID: "rem", Online: true, Agents: []string{"claude", "codex"}, client: client},
		},
	}
	s, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	sp = s
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: "rem", Alias: "chosen"},
		{ID: "d2", Enabled: true, Kind: "codex"},
	})
	_, tr := seedDedicatedLarkConv(t, sp, h, "oc_r3_manual_swap", larkOwner)
	sp.mu.Lock()
	tr.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel",
		strings.NewReader(fmt.Sprintf(`{"trigger_id":%q,"channel_id":"d1"}`, tr.ID))))
	if rec.Code != http.StatusConflict {
		t.Fatalf("manual retry with slot mutated during alias probe = %d %s, want 409", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	live := sp.st.trigger(tr.ID)
	sp.mu.Unlock()
	if live != nil && live.ConvChannel != nil {
		t.Fatalf("mutated manual retry must not queue channel, got %+v", live.ConvChannel)
	}
}

// TestDispatchReview13_OrdinarySpawnRevalidatesAfterAliasProbe verifies R3 P1 #2:
// if d1 is deleted, edited to a new alias, or put into cooldown while aliasOn is
// probing d1, resolveDefaultDispatchSpec must re-check live settings/cooldowns
// under lock and never launch the stale target.
func TestDispatchReview13_OrdinarySpawnRevalidatesAfterAliasProbe(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantKind  string
		wantAlias string
	}{
		{name: "swap", wantKind: "claude", wantAlias: "replacement"},
		{name: "delete", wantKind: "codex", wantAlias: ""},
		{name: "cool", wantKind: "codex", wantAlias: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sp *Super
			mutated := false
			client := mockRemoteNodeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/aliases" {
					http.NotFound(w, r)
					return
				}
				if !mutated {
					mutated = true
					sp.mu.Lock()
					p := &sp.st.Settings.DispatchFailover
					switch tc.name {
					case "swap":
						p.Chain[0].Alias = "replacement"
					case "delete":
						p.Chain = p.Chain[1:]
					case "cool":
						_ = sp.recordDispatchCooldownLocked(p.Chain[0].target(), time.Now(), "quota", "429")
					}
					sp.mu.Unlock()
				}
				writeJSON(w, http.StatusOK, aliasReport{
					Aliases: []LauncherAlias{
						{Name: "chosen", Kind: "claude"},
						{Name: "replacement", Kind: "claude"},
					},
				})
			}))
			herdr := &Herdr{
				local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
				remote: map[string]*Machine{
					"rem": {ID: "rem", Online: true, Agents: []string{"claude", "codex"}, client: client},
				},
			}
			s, _, _ := newConvRetryTestEnvWithHerdr(t, herdr)
			sp = s
			seedDispatchFailover(sp, []RouterFallbackTarget{
				{ID: "d1", Enabled: true, Kind: "claude", Machine: "rem", Alias: "chosen"},
				{ID: "d2", Enabled: true, Kind: "codex"},
			})
			sp.mu.Lock()
			_ = sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), time.Now(), "quota", "429")
			sp.mu.Unlock()

			spec := SpawnSpec{Task: "r3 ordinary recheck"}
			if !sp.resolveDefaultDispatchSpec(&spec) {
				t.Fatalf("%s: expected resolveDefaultDispatchSpec to succeed", tc.name)
			}
			gotAlias := ""
			if spec.Alias != nil {
				gotAlias = *spec.Alias
			}
			if spec.Kind != tc.wantKind || gotAlias != tc.wantAlias {
				t.Fatalf("%s: got kind=%q alias=%q, want kind=%q alias=%q", tc.name, spec.Kind, gotAlias, tc.wantKind, tc.wantAlias)
			}
		})
	}
}

// TestDispatchReview14_OrdinarySpawnColdLocalDeletedAliasSkipsToD2FirstTry verifies R3 P1 #3:
// when d1 uses a local alias that has been deleted and there is no cached local
// alias snapshot yet, the VERY FIRST resolveDefaultDispatchSpec call must probe
// local aliases, detect d1 is missing, and select d2.
func TestDispatchReview14_OrdinarySpawnColdLocalDeletedAliasSkipsToD2FirstTry(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
	}
	sp, _, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	emptyHome := t.TempDir()
	srv.home = emptyHome
	t.Setenv("HOME", emptyHome)
	t.Setenv("ZDOTDIR", emptyHome)

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: "", Alias: "deleted-local"},
		{ID: "d2", Enabled: true, Kind: "codex", Machine: "", Alias: ""},
	})
	sp.mu.Lock()
	_ = sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), time.Now(), "quota", "429")
	sp.mu.Unlock()

	spec := SpawnSpec{Task: "cold local deleted alias"}
	if !sp.resolveDefaultDispatchSpec(&spec) {
		t.Fatal("expected resolveDefaultDispatchSpec to fall through to d2 on first try")
	}
	gotAlias := ""
	if spec.Alias != nil {
		gotAlias = *spec.Alias
	}
	if spec.Kind != "codex" || gotAlias != "" {
		t.Fatalf("first try with deleted cold local alias must pick d2 (codex), got kind=%q alias=%q", spec.Kind, gotAlias)
	}
}

// TestDispatchReview15_UncertainConfirmAndQuotaExhaustedNeverRequeuesOrSwitches
// verifies the merge gate between dispatch fallback and stale-error-state:
// when a confirmed action has an uncertain outcome (or is already done) and the
// channel hits quota exhaustion (429), quota cooldown MUST still be recorded
// before returning, and the trigger MUST NOT requeue (neither same-channel pool
// retry nor backup channel switch).
func TestDispatchReview15_UncertainConfirmAndQuotaExhaustedNeverRequeuesOrSwitches(t *testing.T) {
	t.Run("single primary uncertain confirm plus 429 records cooldown and never switches", func(t *testing.T) {
		sp, h, _ := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.st.Settings.WorkerKind = "codex"
		sp.st.Settings.WorkerAlias = "cx-primary"
		p := defaultDispatchFailoverPolicy()
		p.Enabled = true
		p.Chain = []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc-b1"},
		}
		sp.st.Settings.DispatchFailover = p
		sp.mu.Unlock()

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_uncertain_429_single", larkOwner)
		cUncertain := ownerConfirm{
			ID: "o_unc_1", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target", "text": "hello"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		cPending := ownerConfirm{
			ID: "o_pend_2", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target2", "text": "world"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(ic *InboxConv) {
			ic.setAsk("", func(a *ConvAsk) {
				a.Confirms = []ownerConfirm{cPending}
				a.ConfirmStates = []ownerConfirmState{{ID: cUncertain.ID, State: ownerConfirmStateUncertain, At: now}}
			})
		})

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{cUncertain, cPending}
		w := &Worker{
			Name: "larkx-unc-429", Kind: "codex", Alias: strPtr("cx-primary"),
			Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", ConvTrigger: trig.ID, RuntimeError: true,
			LastError: "API Error: 429 quota exceeded", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		sp.notifyConvErrorLocked(w, trig.ID, "quota card")
		e1 := sp.st.Entries[len(sp.st.Entries)-1]
		_, switched := sp.tryAutoFallbackConvLocked(w, conv.ID, trig, workerTargetRef(w), "API Error: 429 quota exceeded")
		cooling := sp.dispatchTargetCoolingLocked(workerTargetRef(w), now)
		sp.mu.Unlock()

		if switched {
			t.Fatal("uncertain confirm + 429 MUST NOT auto-switch to backup")
		}
		if trig.Status == "queued" || trig.ConvChannel != nil || trig.ConvRetried || trig.ConvFallbackTried {
			t.Fatalf("uncertain confirm + 429 must not requeue trigger: status=%q ch=%+v retried=%v fb=%v",
				trig.Status, trig.ConvChannel, trig.ConvRetried, trig.ConvFallbackTried)
		}
		if !cooling {
			t.Fatal("quota cooldown MUST still be recorded before early return on uncertain confirm")
		}
		if !w.RuntimeError || e1.RetryTrigger != trig.ID {
			t.Fatalf("uncertain confirm must preserve error card and worker state: runtime=%v retry_trigger=%q",
				w.RuntimeError, e1.RetryTrigger)
		}
	})

	t.Run("pool primary uncertain confirm plus 429 skips same-channel retry and records cooldown", func(t *testing.T) {
		sp, h, _ := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.st.Settings.WorkerKind = "codex"
		sp.st.Settings.WorkerAlias = "cx-pool"
		p := defaultDispatchFailoverPolicy()
		p.Enabled = true
		p.PrimaryAccountMode = RouterAccountPool
		p.PrimarySameAliasRetries = 3
		p.Chain = []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc-b1"},
		}
		sp.st.Settings.DispatchFailover = p
		sp.mu.Unlock()

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_uncertain_429_pool", larkOwner)
		cUncertain := ownerConfirm{
			ID: "o_unc_pool", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target", "text": "pool"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(ic *InboxConv) {
			ic.setAsk("", func(a *ConvAsk) {
				a.ConfirmStates = []ownerConfirmState{{ID: cUncertain.ID, State: ownerConfirmStateUncertain, At: now}}
			})
		})

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{cUncertain}
		w := &Worker{
			Name: "larkx-unc-pool", Kind: "codex", Alias: strPtr("cx-pool"),
			Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", ConvTrigger: trig.ID, RuntimeError: true,
			LastError: "API Error: 429 quota exceeded", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		_, switched := sp.tryAutoFallbackConvLocked(w, conv.ID, trig, workerTargetRef(w), "API Error: 429 quota exceeded")
		cooling := sp.dispatchTargetCoolingLocked(workerTargetRef(w), now)
		sp.mu.Unlock()

		if switched {
			t.Fatal("uncertain confirm + 429 MUST NOT do pool same-channel retry or switch")
		}
		if trig.Status == "queued" || trig.ConvChannel != nil || trig.ConvSameChannelRetries != 0 {
			t.Fatalf("uncertain confirm + 429 must not requeue pool trigger: status=%q ch=%+v sameRetries=%d",
				trig.Status, trig.ConvChannel, trig.ConvSameChannelRetries)
		}
		if !cooling {
			t.Fatal("quota cooldown MUST be recorded even when pool primary is blocked by uncertain confirm")
		}
	})

	t.Run("all-succeeded confirm plus 429 records cooldown, clears stale error, and never switches", func(t *testing.T) {
		sp, h, _ := newConvRetryTestEnv(t)
		now := time.Now()
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.st.Settings.WorkerKind = "codex"
		sp.st.Settings.WorkerAlias = "cx-done"
		p := defaultDispatchFailoverPolicy()
		p.Enabled = true
		p.Chain = []RouterFallbackTarget{
			{ID: "d1", Enabled: true, Kind: "claude", Alias: "cc-b1"},
		}
		sp.st.Settings.DispatchFailover = p
		sp.mu.Unlock()

		conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_done_429", larkOwner)
		cDone := ownerConfirm{
			ID: "o_done_1", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_target", "text": "done"},
			At:   now.Add(-2 * time.Minute), Approved: true,
		}
		h.store.update(conv.ID, func(ic *InboxConv) {
			ic.setAsk("", func(a *ConvAsk) {
				a.ConfirmStates = []ownerConfirmState{{ID: cDone.ID, State: ownerConfirmStateSucceeded, At: now}}
			})
		})

		sp.mu.Lock()
		trig.Status = "delivered"
		trig.OwnerApproved = []ownerConfirm{cDone}
		w := &Worker{
			Name: "larkx-done-429", Kind: "codex", Alias: strPtr("cx-done"),
			Thread: conv.threadOf(""), Conv: conv.ID, OwnerSession: true,
			Status: "idle", ConvTrigger: trig.ID, RuntimeError: true,
			LastError: "API Error: 429 quota exceeded", LastFailedTrigger: trig.ID, CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		sp.notifyConvErrorLocked(w, trig.ID, "already done card")
		e1 := sp.st.Entries[len(sp.st.Entries)-1]
		_, switched := sp.tryAutoFallbackConvLocked(w, conv.ID, trig, workerTargetRef(w), "API Error: 429 quota exceeded")
		cooling := sp.dispatchTargetCoolingLocked(workerTargetRef(w), now)
		sp.mu.Unlock()

		if switched {
			t.Fatal("all-succeeded confirm + 429 MUST NOT requeue or switch")
		}
		if trig.Status == "queued" || trig.ConvChannel != nil {
			t.Fatalf("all-succeeded confirm + 429 must not requeue: status=%q ch=%+v", trig.Status, trig.ConvChannel)
		}
		if !cooling {
			t.Fatal("quota cooldown MUST be recorded on all-succeeded confirm + 429")
		}
		if w.RuntimeError || e1.RetryTrigger != "" {
			t.Fatalf("all-succeeded confirm should clear stale error/card: runtime=%v retry_trigger=%q",
				w.RuntimeError, e1.RetryTrigger)
		}
	})
}
