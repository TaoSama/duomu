package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func installFakeAgyScript(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(binDir, "agy")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return root
}

func clearAgyProbeEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"GOOGLE_API_KEY", "GEMINI_API_KEY",
		"GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_CLOUD_PROJECT",
		"GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_BASE_URL",
	} {
		t.Setenv(k, "")
	}
}

func TestRouterFallbackProbeAgyOAuthHealthy(t *testing.T) {
	clearAgyProbeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	usageJSON := fmt.Sprintf(`{
		"conversation_id": "",
		"status": "SUCCESS",
		"duration_seconds": 0,
		"num_turns": 0,
		"usage": {"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{
						"name": "Gemini Models",
						"description": "Models within this group: Gemini Neon, Gemini Carbon, Orchestrator (Neon)",
						"buckets": [
							{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.61,"reset_time":%q},
							{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.84,"reset_time":%q}
						]
					},
					{
						"name": "Claude and GPT models",
						"description": "Models within this group: Claude Opus 5.5, Claude Sonnet 5.5",
						"buckets": [
							{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.94,"reset_time":%q},
							{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.0,"reset_time":%q}
						]
					}
				]
			}
		}
	}`, now.Add(96*time.Hour).Format(time.RFC3339), now.Add(50*time.Minute).Format(time.RFC3339),
		now.Add(120*time.Hour).Format(time.RFC3339), now.Add(2*time.Hour).Format(time.RFC3339))

	home := installFakeAgyScript(t, fmt.Sprintf(`
if [ "$1" = "usage" ] && [ "$2" = "--json" ]; then
  cat <<'JSON'
%s
JSON
  exit 0
fi
exit 99`, usageJSON))
	srv := &Server{home: home}

	// Even with partner 5h at 0%, Gemini models and default models must probe healthy.
	for _, model := range []string{"", "gemini-4-neon-high", "gemini-pro-orchestrator-neon"} {
		t.Run("model="+model, func(t *testing.T) {
			got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: model})
			if got.Status != probeHealthy {
				t.Fatalf("model %q: got %+v, want healthy", model, got)
			}
		})
	}

	// Display name configured in settings.json ("Orchestrator (Neon)") also resolves to gemini pool.
	t.Run("settings_orchestrator_display_name", func(t *testing.T) {
		cfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"model":"Orchestrator (Neon)"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity"})
		if got.Status != probeHealthy {
			t.Fatalf("Orchestrator settings model: got %+v, want healthy", got)
		}
	})
}

func TestRouterFallbackProbeAgyOAuthLimited(t *testing.T) {
	clearAgyProbeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	gem5h := now.Add(45 * time.Minute)
	gemWeekly := now.Add(96 * time.Hour)
	partner5h := now.Add(2 * time.Hour)

	t.Run("gemini weekly beats 5h as latest blocking reset", func(t *testing.T) {
		usageJSON := fmt.Sprintf(`{
			"conversation_id": "",
			"status": "SUCCESS",
			"command": {
				"name": "usage",
				"data": {
					"groups": [{
						"name": "Gemini Models",
						"buckets": [
							{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.0,"reset_time":%q},
							{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.005,"reset_time":%q}
						]
					}]
				}
			}
		}`, gem5h.Format(time.RFC3339), gemWeekly.Format(time.RFC3339))
		home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))

		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.s.home = home
		st := &sp.st.Settings
		st.RouterKind, st.RouterModel = "antigravity", "gemini-4-neon-high"
		st.RouterFailover = defaultRouterFailoverPolicy()
		st.RouterFailover.Enabled = true
		primary := primaryRouterTarget(*st)
		sp.routerFallback = routerFallbackRuntime{
			HubInstanceID: "01234567", SwitchGen: 3, Phase: fallbackActive, Active: true,
			Primary: primary, ActivatedAt: now.Add(-time.Hour), Cooldowns: map[string]routerCooldownEntry{},
		}
		pane := f.add("w1", routerGenLabel("01234567", 3), routerName, "claude", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].session = "s1"
		f.mu.Unlock()
		if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
			t.Fatal(err)
		}

		res, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeOnly)
		if err != nil {
			t.Fatalf("probe error: %v", err)
		}
		if res.Status != probeLimited || res.ResetWindowKind != "gemini_weekly" {
			t.Fatalf("got %+v, want limited with gemini_weekly", res)
		}
		cd := sp.routerFallback.Cooldowns[primary.key()]
		if cd.CooldownSource != "subusage_window" || cd.ResetWindowKind != "gemini_weekly" {
			t.Fatalf("cooldown lost window provenance: %+v", cd)
		}
		if cd.CooldownEnd.Before(gemWeekly) {
			t.Fatalf("cooldown end %s before weekly reset %s", cd.CooldownEnd, gemWeekly)
		}
	})

	t.Run("partner model checks partner pool not gemini pool", func(t *testing.T) {
		usageJSON := fmt.Sprintf(`{
			"conversation_id": "",
			"status": "SUCCESS",
			"command": {
				"name": "usage",
				"data": {
					"groups": [
						{
							"name": "Gemini Models",
							"buckets": [
								{"id":"gemini-5h","window":"5h","remaining_fraction":0.9,"reset_time":%q}
							]
						},
						{
							"name": "Claude and GPT models",
							"buckets": [
								{"id":"3p-5h","window":"5h","remaining_fraction":0.0,"reset_time":%q}
							]
						}
					]
				}
			}
		}`, gem5h.Format(time.RFC3339), partner5h.Format(time.RFC3339))
		home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "claude-opus-5-5-high"})
		if got.Status != probeLimited || got.ResetWindowKind != "partner_five_hour" || !got.ResetAt.Equal(partner5h) {
			t.Fatalf("partner pool probe: got %+v, want limited partner_five_hour @ %s", got, partner5h)
		}
	})
}

func TestRouterFallbackProbeAgyOAuthTimeoutAndFailure(t *testing.T) {
	clearAgyProbeEnv(t)

	t.Run("timeout", func(t *testing.T) {
		home := installFakeAgyScript(t, `sleep 5`)
		srv := &Server{home: home}
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		got := srv.runRouterQuotaProbe(ctx, routerTargetRef{Kind: "antigravity"})
		if got.Status != probeError || got.Reason != "额度试探超时" {
			t.Fatalf("timeout probe: got %+v", got)
		}
	})

	t.Run("not logged in", func(t *testing.T) {
		home := installFakeAgyScript(t, `echo "Error: authentication required. Run agy login." >&2; exit 1`)
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity"})
		if got.Status != probeError || got.Reason != "该通道的登录或凭据无效" {
			t.Fatalf("auth failure probe: got %+v", got)
		}
	})

	t.Run("generic command failure does not pretend unsupported", func(t *testing.T) {
		home := installFakeAgyScript(t, `echo "dial tcp: network unreachable" >&2; exit 1`)
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity"})
		if got.Status != probeError || strings.Contains(got.Reason, "未提供可隔离") {
			t.Fatalf("generic failure probe: got %+v", got)
		}
	})

	t.Run("empty usage groups returns unsupported for skip-probe", func(t *testing.T) {
		home := installFakeAgyScript(t, `echo '{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}'`)
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-4-neon-high"})
		if got.Status != probeUnsupported {
			t.Fatalf("empty usage groups: got %+v, want unsupported", got)
		}
	})
}

func TestRouterFallbackProbeAgyLegacyFallbackToSubUsage(t *testing.T) {
	clearAgyProbeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)

	for _, tc := range []struct {
		name      string
		rem       float64
		wantState string
		wantWin   string
	}{
		{name: "healthy", rem: 0.72, wantState: probeHealthy},
		{name: "limited", rem: 0.0, wantState: probeLimited, wantWin: "gemini_five_hour"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Legacy agy without `usage` subcommand prints unexpected argument "usage" and exits 2.
			home := installFakeAgyScript(t, `echo 'Error: unexpected argument "usage".' >&2; exit 2`)
			tokDir := filepath.Join(home, ".gemini", "antigravity-cli")
			if err := os.MkdirAll(tokDir, 0o700); err != nil {
				t.Fatal(err)
			}
			tok := fmt.Sprintf(`{"token":{"access_token":"tok-legacy","expiry":%q},"id_token_email":"test@example.com"}`, now.Add(time.Hour).Format(time.RFC3339))
			if err := os.WriteFile(filepath.Join(tokDir, "antigravity-oauth-token"), []byte(tok), 0o600); err != nil {
				t.Fatal(err)
			}

			resetAt := now.Add(3 * time.Hour)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1internal:loadCodeAssist":
					_, _ = fmt.Fprint(w, `{"currentTier":{"id":"pro","name":"Pro"},"cloudaicompanionProject":"proj-1"}`)
				case "/v1internal:retrieveUserQuotaSummary":
					_, _ = fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":%v,"resetTime":%q}]}]}`, tc.rem, resetAt.Format(time.RFC3339))
				case "/v1internal:fetchAvailableModels":
					_, _ = fmt.Fprint(w, `{"models":{}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer api.Close()

			srv := &Server{home: home}
			col := srv.localSubUsageCollector()
			col.agyURLs = []string{api.URL}
			col.readKeychainMetaFn = nil
			col.readKeychainSecretFn = nil

			got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-4-neon-high"})
			if got.Status != tc.wantState {
				t.Fatalf("legacy fallback: got %+v, want %s", got, tc.wantState)
			}
			if tc.wantWin != "" && (got.ResetWindowKind != tc.wantWin || !got.ResetAt.Equal(resetAt)) {
				t.Fatalf("legacy fallback reset: got %+v, want %s @ %s", got, tc.wantWin, resetAt)
			}
		})
	}
}

func TestRouterFallbackProbeAgyAPIKeyRouting(t *testing.T) {
	t.Run("ambient GEMINI_API_KEY without modelProvider does not hijack OAuth", func(t *testing.T) {
		clearAgyProbeEnv(t)
		now := time.Now().UTC().Truncate(time.Second)
		t.Setenv("GEMINI_API_KEY", "ambient-key")
		usageJSON := fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":%q}]}]}}}`, now.Add(time.Hour).Format(time.RFC3339))
		home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-4-neon-high"})
		if got.Status != probeHealthy {
			t.Fatalf("ambient GEMINI_API_KEY hijacked OAuth probe: %+v", got)
		}
	})

	t.Run("explicit modelProvider gemini requires API key and skips agy usage", func(t *testing.T) {
		clearAgyProbeEnv(t)
		home := installFakeAgyScript(t, `exit 99`)
		cfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"modelProvider":"gemini"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-2.5-pro"})
		if got.Status != probeError || got.Reason != "找不到 Antigravity 所需的 API Key" {
			t.Fatalf("missing key for modelProvider=gemini: got %+v", got)
		}
		// Partner model under explicit API key mode still reports model incompatibility without calling agy.
		t.Setenv("GEMINI_API_KEY", "fixture-key")
		got = srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "claude-opus-5-5-high"})
		if got.Status != probeError || got.Reason != "此 Antigravity 模型无法通过 Gemini API 试探" {
			t.Fatalf("non-gemini model with API key: got %+v", got)
		}
	})
}

func TestRouterFallbackProbeAgyVertexAndGatewaySkipProbeRestoreAndAutoRestore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		envKey string
		envVal string
	}{
		{name: "vertex", envKey: "GOOGLE_GENAI_USE_VERTEXAI", envVal: "true"},
		{name: "cloud_project", envKey: "GOOGLE_CLOUD_PROJECT", envVal: "demo-project"},
		{name: "custom_gemini_base", envKey: "GOOGLE_GEMINI_BASE_URL", envVal: "https://gateway.example"},
		{name: "custom_genai_base", envKey: "GOOGLE_GENAI_BASE_URL", envVal: "https://gateway.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearAgyProbeEnv(t)
			t.Setenv(tc.envKey, tc.envVal)
			home := installFakeAgyScript(t, `exit 99`) // must not even invoke agy

			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.s.home = home
			now := time.Now().Truncate(time.Second)
			sp.nowFn = func() time.Time { return now }
			st := &sp.st.Settings
			st.RouterKind, st.RouterModel = "antigravity", "gemini-4-neon-high"
			st.RouterFailover = defaultRouterFailoverPolicy()
			st.RouterFailover.Enabled = true
			st.RouterFailover.AutoRestore = true
			primary := primaryRouterTarget(*st)
			sp.routerFallback = routerFallbackRuntime{
				HubInstanceID: "01234567", SwitchGen: 5, Phase: fallbackReady, Active: true,
				Primary: primary, Current: routerTargetRef{SlotID: "fb_1", Kind: "claude"}, CurrentSlotID: "fb_1",
				ActivatedAt: now.Add(-time.Hour),
				Cooldowns:   map[string]routerCooldownEntry{primary.key(): {Key: primary.key(), CooldownEnd: now.Add(-time.Minute), ConsecutiveExhaustions: 2}},
			}
			pane := f.add("w-vertex", routerGenLabel("01234567", 5), routerName, "claude", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].session = "backup-session"
			f.mu.Unlock()
			if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
				t.Fatal(err)
			}

			// 1. View exposes primary_probe_unsupported immediately for local Vertex/gateway.
			sp.mu.Lock()
			view := sp.routerFallbackViewLocked(now)
			sp.mu.Unlock()
			if view == nil || !view.PrimaryProbeUnsupported {
				t.Fatalf("expected PrimaryProbeUnsupported in view: %+v", view)
			}

			// 2. Manual probe-primary returns probeUnsupported (no dead-end error string) and does not restore.
			w := httptest.NewRecorder()
			sp.s.superProbePrimaryRouter(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"probe-primary", nil))
			var probeRes routerQuotaProbe
			if err := json.Unmarshal(w.Body.Bytes(), &probeRes); err != nil || w.Code != http.StatusOK || probeRes.Status != probeUnsupported {
				t.Fatalf("probe-primary: HTTP %d %s (%v)", w.Code, w.Body.String(), err)
			}
			if strings.Contains(probeRes.Reason, "未提供可隔离") {
				t.Fatalf("dead-end error reason still present: %+v", probeRes)
			}
			if sp.routerSwitch != nil || sp.routerFallback.Intent != nil {
				t.Fatal("probe-primary unexpectedly scheduled restore")
			}

			// 3. Background autoRestore after TTL + cooldown skips probe and restores primary.
			now = now.Add(2 * time.Minute)
			autoRes, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeAutomatic)
			if err != nil || autoRes.Status != probeUnsupported || sp.routerSwitch == nil {
				t.Fatalf("autoRestore did not proceed for skip-probe primary: res=%+v err=%v switch=%+v", autoRes, err, sp.routerSwitch)
			}
			// ConsecutiveExhaustions stays intact until restored primary completes a healthy turn.
			if got := sp.routerFallback.Cooldowns[primary.key()].ConsecutiveExhaustions; got != 2 {
				t.Fatalf("skip-probe reset backoff prematurely: got %d want 2", got)
			}

			// 4. Manual restore HTTP endpoint also returns 202 Accepted and restores primary.
			sp.mu.Lock()
			sp.routerSwitch = nil
			sp.mu.Unlock()
			w2 := httptest.NewRecorder()
			sp.s.superRestorePrimaryRouter(w2, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", nil))
			var restoreRes routerQuotaProbe
			if err := json.Unmarshal(w2.Body.Bytes(), &restoreRes); err != nil || w2.Code != http.StatusAccepted || restoreRes.Status != probeUnsupported || sp.routerSwitch == nil {
				t.Fatalf("manual skip-probe restore: HTTP %d %s (%v) switch=%+v", w2.Code, w2.Body.String(), err, sp.routerSwitch)
			}

			// 5. Cascade probe when backup exhausts and primary cooldown expired also restores primary.
			sp.mu.Lock()
			sp.routerSwitch = nil
			sp.routerFallback.Phase = fallbackSwitching
			sp.routerFallback.CascadeProbe = true
			sp.routerFallback.Intent = nil
			sp.mu.Unlock()
			if !sp.probePrimaryForCascade(t.Context()) {
				t.Fatal("cascade probe did not restore skip-probe primary")
			}
			if sp.routerFallback.Intent == nil || sp.routerFallback.Intent.TargetActive {
				t.Fatalf("cascade probe did not plan cold restore to primary: %+v", sp.routerFallback)
			}
		})
	}
}
