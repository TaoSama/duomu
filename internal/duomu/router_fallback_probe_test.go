package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRouterFallbackProbeBlockingWindows(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.Local)
	at := func(after time.Duration) string { return now.Add(after).Format(time.RFC3339) }
	hint := now.Add(3 * time.Hour)
	quota := subUsageAccount{Status: "limited", CachedAt: at(-time.Minute), AvailableAt: at(5 * time.Hour), Windows: []subUsageWindow{
		{Kind: "five_hour", UsedPercent: 99, ResetsAt: at(5 * time.Hour)},
		{Kind: "seven_day", UsedPercent: 100, CheckedAt: at(-10 * time.Minute), ResetsAt: at(72 * time.Hour)},
		{Kind: "wrong_model", Scope: "model", ScopedModel: "partner", UsedPercent: 100, ResetsAt: at(100 * time.Hour)},
		{Kind: "stale", UsedPercent: 100, Stale: true, ResetsAt: at(101 * time.Hour)},
		{Kind: "old", UsedPercent: 100, CheckedAt: at(-16 * time.Minute), ResetsAt: at(102 * time.Hour)},
		{Kind: "invalid", UsedPercent: 100, CheckedAt: "unknown", ResetsAt: at(103 * time.Hour)},
		{Kind: "low", UsedPercent: 98.9, ResetsAt: at(104 * time.Hour)},
		{Kind: "past", UsedPercent: 100, ResetsAt: at(-time.Minute)},
	}}
	reset, window, source := computeBlockingResetAt(now, hint, &quota, "gemini")
	if !reset.Equal(now.Add(72*time.Hour)) || window != "seven_day" || source != "subusage_window" {
		t.Fatalf("latest blocking window: %s %s %s", reset, window, source)
	}
	quota.Stale = true
	reset, _, source = computeBlockingResetAt(now, hint, &quota, "gemini")
	if !reset.Equal(hint) || source != "error_reset_at" {
		t.Fatalf("stale account overrode error hint: %s %s", reset, source)
	}
	quota.Stale = false
	quota.Windows = []subUsageWindow{{Stale: true, UsedPercent: 100, ResetsAt: at(100 * time.Hour)}}
	if reset, _, _ = computeBlockingResetAt(now, time.Time{}, &quota, "gemini"); !reset.IsZero() {
		t.Fatalf("AvailableAt bypassed stale windows: %s", reset)
	}
	quota.Windows = nil
	if reset, _, _ = computeBlockingResetAt(now, time.Time{}, &quota, "gemini"); !reset.Equal(now.Add(5 * time.Hour)) {
		t.Fatalf("missing account-only reset: %s", reset)
	}
	quota.CachedAt = ""
	if reset, _, _ = computeBlockingResetAt(now, time.Time{}, &quota, "gemini"); !reset.IsZero() {
		t.Fatalf("accepted unknown timestamp: %s", reset)
	}
}

func TestRouterFallbackProbeAttribution(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	srv := &Server{}
	sp := &Super{s: srv}
	srv.aliases.put("node", aliasReport{Aliases: []LauncherAlias{
		{Name: "proxy", Kind: "claude", BaseURL: "https://gateway.example", Model: "sonnet"},
		{Name: "other", Kind: "claude", BaseURL: "https://other.example"},
	}}, nil)
	u := srv.usageHub()
	u.lastSnap = &subUsageSnapshot{Machines: []subUsageMachineNode{
		{ID: "node", Online: true, Report: subUsageMachineReport{
			CollectedAt: now.Format(time.RFC3339),
			Accounts: []subUsageAccount{{
				Provider: "claude", AccountHash: "example-account", Status: "limited", CachedAt: now.Format(time.RFC3339),
				EndpointBinding: &subUsageEndpointBinding{
					Provider:    routerEndpointProvider("claude", "https://gateway.example"),
					SessionHash: hashAccountKey("session", "probe-session"), Accounts: 2,
				},
			}},
		}},
	}}
	target := routerTargetRef{Kind: "claude", Alias: "proxy", Machine: "node"}
	ev := sp.routerFallbackSessionEvidence(target, "probe-session", now)
	if ev == nil || ev.AccountHash != "example-account" || ev.PoolKey != "sonnet" {
		t.Fatalf("matching session proof missing: %+v", ev)
	}
	if acct := sp.routerFallbackUsageAccount(target, ev); acct == nil {
		t.Fatal("verified account not read")
	}
	if ev := sp.routerFallbackSessionEvidence(target, "different-session", now); ev != nil {
		t.Fatalf("latest live session borrowed another session's quota: %+v", ev)
	}
	target.Alias = "other"
	if got := sp.routerFallbackUsageAccount(target, ev); got != nil {
		t.Fatal("copied quota across gateway namespaces")
	}
	target.Alias = "proxy"
	u.lastSnap.Machines[0].Report.Accounts[0].CachedAt = ""
	if ev := sp.routerFallbackSessionEvidence(target, "probe-session", now); ev != nil {
		t.Fatal("snapshot assembly time used as a source timestamp")
	}
}

func newRouterProbeTest(t *testing.T, phase string, running bool) (*Super, *fakeHerdr, string) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	st := &sp.st.Settings
	st.RouterKind, st.RouterModel = "codex", "fixture-model"
	st.RouterFailover = defaultRouterFailoverPolicy()
	st.RouterFailover.Enabled = true
	now := sp.now()
	primary := primaryRouterTarget(*st)
	sp.routerFallback = routerFallbackRuntime{
		HubInstanceID: "01234567", SwitchGen: 7, Phase: phase, Active: running,
		Primary: primary, ActivatedAt: now.Add(-time.Hour), Cooldowns: map[string]routerCooldownEntry{},
	}
	pane := ""
	if running {
		pane = f.add("w76", routerGenLabel(sp.routerFallback.HubInstanceID, 7), routerName, "claude", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].session = "running-session"
		f.mu.Unlock()
	}
	if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	return sp, f, pane
}

func TestRouterFallbackProbeRejectsEveryStaleSnapshot(t *testing.T) {
	for _, name := range []string{"phase", "generation", "settings", "pane", "session"} {
		t.Run(name, func(t *testing.T) {
			sp, f, pane := newRouterProbeTest(t, fallbackReady, true)
			sp.mu.Lock()
			snap, _, err := sp.routerProbeSnapshotLocked()
			if err != nil || snap.ActivePane == "" || snap.ActiveSession == "" {
				sp.mu.Unlock()
				t.Fatalf("capture probe identity: %+v, %v", snap, err)
			}
			sp.routerProbeCache = &routerPrimaryProbeCache{snap: snap, at: sp.now(), targetKey: sp.routerFallback.Primary.key()}
			switch name {
			case "phase":
				sp.routerFallback.Phase = fallbackExhausted
			case "generation":
				sp.routerFallback.SwitchGen++
			case "settings":
				sp.st.Settings.RouterModel = "different-model"
			case "pane":
				f.mu.Lock()
				delete(f.panes, pane)
				f.mu.Unlock()
			case "session":
				f.mu.Lock()
				f.panes[pane].session = "replacement-session"
				f.mu.Unlock()
			}
			sp.mu.Unlock()
			if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
				t.Fatal(err)
			}
			sp.mu.Lock()
			defer sp.mu.Unlock()
			if _, err := sp.commitRouterPrimaryProbeLocked(routerProbeRestore, snap, routerQuotaProbe{Status: probeHealthy}, true); !errors.Is(err, errRouterProbeChanged) {
				t.Fatalf("accepted stale probe: %v", err)
			}
			if sp.routerProbeCache != nil || sp.routerSwitch != nil || sp.routerFallback.Intent != nil {
				t.Fatal("stale proof was cached or scheduled")
			}
		})
	}
}

func installRouterProbeCodex(t *testing.T) (fixture string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	cfg := filepath.Join(root, "codex")
	for _, d := range []string{bin, filepath.Join(cfg, "sessions")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", cfg)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Installed executable discovery is required, but a quota probe must not
	// spawn the CLI, discover tools, or read instructions from CODEX_HOME.
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 99\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "AGENTS.md"), []byte("DO-NOT-DELIVER-TO-PROVIDER"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixtureServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			r.Method != http.MethodPost || r.URL.Path != "/v1/responses" ||
			r.Header.Get("Authorization") != "Bearer fixture-key" ||
			body["model"] != "fixture-model" || body["input"] != routerProbePrompt ||
			body["max_output_tokens"] != float64(1) || body["tool_choice"] != "none" ||
			body["store"] != false || len(body) != 5 {
			t.Errorf("invalid isolated Codex inference request: %+v %v", body, err)
			http.Error(w, "bad probe", http.StatusBadRequest)
			return
		}
		f, err := os.OpenFile(filepath.Join(root, "calls"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := io.WriteString(f, "call\n"); err != nil {
			t.Error(err)
		}
		if err := f.Close(); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := os.Stat(filepath.Join(root, "limited")); err == nil {
			w.WriteHeader(429)
			if _, err := io.WriteString(w, `{"error":{"message":"weekly limit reached, resets in 2d 5h"}}`); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}`); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(fixtureServer.Close)
	t.Setenv("OPENAI_BASE_URL", fixtureServer.URL+"/v1")
	t.Setenv("OPENAI_API_KEY", "fixture-key")
	return root
}

func TestRouterFallbackProbeRunsInferenceAndRestoresExhausted(t *testing.T) {
	fixture := installRouterProbeCodex(t)
	sp, _, _ := newRouterProbeTest(t, fallbackExhausted, false)
	sp.routerTurn = &routerTurn{Pane: "old", Triggers: []string{"t42"}, Rejected: []string{"t43"}, Failed: true}
	if err := os.WriteFile(filepath.Join(fixture, "limited"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	limited, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeRestore)
	if err != nil || limited.Status != probeLimited || limited.CooldownEnd.Before(sp.now().Add(52*time.Hour)) ||
		sp.routerFallback.Phase != fallbackExhausted || sp.routerFallback.Intent != nil {
		t.Fatalf("limited restore moved Router: %+v %v %+v", limited, err, sp.routerFallback)
	}
	if err := os.Remove(filepath.Join(fixture, "limited")); err != nil {
		t.Fatal(err)
	}
	result, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeOnly)
	primaryKey := sp.routerFallback.Primary.key()
	cd := sp.routerFallback.Cooldowns[primaryKey]
	if err != nil || result.Status != probeHealthy || sp.routerFallback.Intent != nil ||
		!cd.CooldownEnd.Equal(limited.CooldownEnd) || cd.ConsecutiveExhaustions != 0 {
		t.Fatalf("healthy early probe: %+v %v", result, err)
	}
	result, err = sp.runRouterPrimaryProbe(t.Context(), routerProbeRestore)
	if err != nil || result.Status != probeHealthy || sp.routerFallback.Intent == nil || sp.routerFallback.Intent.TargetActive ||
		!slices.Equal(sp.routerTurn.Triggers, []string{"t42"}) || len(sp.routerTurn.Rejected) != 0 {
		t.Fatalf("cold restore did not retain turn: %+v %v %+v", result, err, sp.routerTurn)
	}
	calls, err := os.ReadFile(filepath.Join(fixture, "calls"))
	if err != nil || string(calls) != "call\ncall\n" {
		t.Fatalf("cache did not suppress duplicate inference: %q %v", calls, err)
	}
}

func TestRouterFallbackProbeCodexLoadsOnlySelectedRouting(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer fixture-only" ||
			r.Header.Get("X-Gateway-Region") != "testing" || r.Header.Get("X-Gateway-Trace") != "fixture-route" ||
			body["model"] != "selected-model" || body["input"] != routerProbePrompt || body["max_output_tokens"] != float64(1) {
			t.Errorf("wrong provider or request: %s %+v", r.URL.Path, body)
		}
		for _, key := range []string{"tools", "instructions", "messages"} {
			if _, found := body[key]; found {
				t.Errorf("isolated API request contains %q", key)
			}
		}
		if _, err := io.WriteString(w, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output_text":"O"}`); err != nil {
			t.Error(err)
		}
	}))
	defer fixture.Close()
	config := fmt.Sprintf(`
model = "default-model"
profile = "fast"
model_instructions_file = "/private/context.md"
[profiles.fast]
model = "selected-model"
model_provider = "gateway"
model_reasoning_effort = "low"
[model_providers.gateway]
base_url = %q
env_key = "GATEWAY_TOKEN"
wire_api = "responses"
[model_providers.gateway.http_headers]
X-Gateway-Trace = "fixture-route"
[model_providers.gateway.env_http_headers]
X-Gateway-Region = "GATEWAY_REGION"
[mcp_servers.unrelated]
command = "unrelated"
`, fixture.URL+"/v1")
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &Server{home: root}
	target := routerTargetRef{Kind: "codex"}
	result := srv.probeRouterCodex(t.Context(), target, nil, nil, map[string]string{
		"GATEWAY_TOKEN": "fixture-only", "GATEWAY_REGION": "testing",
	})
	if result.Status != probeHealthy {
		t.Fatalf("valid isolated provider rejected: %+v", result)
	}
}

func TestRouterFallbackProbeGeminiRequestIsSingleTokenAndToolFree(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(r.URL.Path, "/gemini-test:generateContent") || r.Method != http.MethodPost ||
			r.Header.Get("x-goog-api-key") != "fixture-key" || !strings.Contains(string(body), `"maxOutputTokens":1`) ||
			!strings.Contains(string(body), `"mode":"NONE"`) || strings.Contains(string(body), `"tools":`) {
			t.Fatalf("invalid Gemini probe payload: %s %s", r.URL.Path, body)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"OK"}]}}]}`))}, nil
	})}
	if got := probeGeminiInference(context.Background(), client, "gemini-test", "fixture-key", time.Now()); got.Status != probeHealthy {
		t.Fatalf("Gemini inference rejected: %+v", got)
	}
}

func TestRouterFallbackProbeCodexDoesNotUseDefaultForMissingProfile(t *testing.T) {
	s := &Server{home: t.TempDir()}
	result := s.probeRouterCodex(t.Context(), routerTargetRef{Kind: "codex", Model: "fixture"},
		[]string{"--profile", "missing"}, map[string]string{"CODEX_HOME": t.TempDir()}, nil)
	if result.Status != probeError || result.Reason != "无法读取 Codex 的启动配置" {
		t.Fatalf("missing named profile: %+v", result)
	}
}
