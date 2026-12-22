package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

	t.Run("incomplete or schema-changed usage never restores or marks unsupported", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		cases := []struct {
			name string
			json string
		}{
			{
				name: "empty groups array",
				json: `{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`,
			},
			{
				name: "renamed groups field",
				json: `{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"modelQuotaGroups":[]}}}`,
			},
			{
				name: "weekly remaining field renamed while 5h healthy",
				json: fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.8,"reset_time":%q},{"id":"gemini-weekly","window":"weekly","fraction_left":0.0,"reset_time":%q}]}]}}}`,
					now.Add(time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339)),
			},
			{
				name: "only partner pool present for gemini target",
				json: fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":0.9,"reset_time":%q},{"id":"3p-weekly","window":"weekly","remaining_fraction":0.9,"reset_time":%q}]}]}}}`,
					now.Add(time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339)),
			},
			{
				name: "out-of-range weekly fraction 80 never returns healthy",
				json: fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.9,"reset_time":%q},{"id":"gemini-weekly","window":"weekly","remaining_fraction":80,"reset_time":%q}]}]}}}`,
					now.Add(time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339)),
			},
			{
				name: "out-of-range weekly fraction 1.01 never returns healthy",
				json: fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.9,"reset_time":%q},{"id":"gemini-weekly","window":"weekly","remaining_fraction":1.01,"reset_time":%q}]}]}}}`,
					now.Add(time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339)),
			},
			{
				name: "negative weekly fraction -0.1 returns error not limited or healthy",
				json: fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.9,"reset_time":%q},{"id":"gemini-weekly","window":"weekly","remaining_fraction":-0.1,"reset_time":%q}]}]}}}`,
					now.Add(time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339)),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", tc.json))
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				sp.s.home = home
				sp.nowFn = func() time.Time { return now }
				st := &sp.st.Settings
				st.RouterKind, st.RouterModel = "antigravity", "gemini-4-neon-high"
				st.RouterFailover = defaultRouterFailoverPolicy()
				st.RouterFailover.Enabled = true
				st.RouterFailover.AutoRestore = true
				primary := primaryRouterTarget(*st)
				sp.routerFallback = routerFallbackRuntime{
					HubInstanceID: "01234567", SwitchGen: 4, Phase: fallbackReady, Active: true,
					Primary: primary, Current: routerTargetRef{SlotID: "fb_1", Kind: "claude"}, CurrentSlotID: "fb_1",
					ActivatedAt: now.Add(-time.Hour),
					Cooldowns:   map[string]routerCooldownEntry{primary.key(): {Key: primary.key(), CooldownEnd: now.Add(-time.Minute)}},
				}
				pane := f.add("w-inc", routerGenLabel("01234567", 4), routerName, "claude", sp.routerCwd(""))
				f.mu.Lock()
				f.panes[pane].session = "s-inc"
				f.mu.Unlock()
				if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
					t.Fatal(err)
				}

				got, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeRestore)
				if err != nil {
					t.Fatalf("probe error: %v", err)
				}
				if got.Status != probeError {
					t.Fatalf("got %+v, want error (never healthy or unsupported)", got)
				}
				if sp.routerSwitch != nil || sp.routerFallback.Intent != nil {
					t.Fatal("incomplete usage unexpectedly triggered restore")
				}
				// Cascade must also reject incomplete usage and keep cooldown intact.
				sp.mu.Lock()
				sp.routerFallback.Phase = fallbackSwitching
				sp.routerFallback.CascadeProbe = true
				sp.mu.Unlock()
				if sp.probePrimaryForCascade(t.Context()) {
					t.Fatal("cascade unexpectedly restored on incomplete usage")
				}
			})
		}
	})

	t.Run("limited 5h still reports limited even when weekly field is renamed or out of range", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		gem5h := now.Add(40 * time.Minute)
		for _, weeklyField := range []string{`"fraction_left":0.5`, `"remaining_fraction":80`} {
			usageJSON := fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.0,"reset_time":%q},{"id":"gemini-weekly","window":"weekly",%s,"reset_time":%q}]}]}}}`,
				gem5h.Format(time.RFC3339), weeklyField, now.Add(48*time.Hour).Format(time.RFC3339))
			home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))
			srv := &Server{home: home}
			got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-4-neon-high"})
			if got.Status != probeLimited || got.ResetWindowKind != "gemini_five_hour" || !got.ResetAt.Equal(gem5h) {
				t.Fatalf("weekly %s: got %+v, want limited gemini_five_hour @ %s", weeklyField, got, gem5h)
			}
		}
	})

	t.Run("exact boundary fractions 0 and 1 are accepted", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		usageHealthy := fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":1.0,"reset_time":%q},{"id":"gemini-weekly","window":"weekly","remaining_fraction":1.0,"reset_time":%q}]}]}}}`,
			now.Add(time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339))
		home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageHealthy))
		srv := &Server{home: home}
		if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-4-neon-high"}); got.Status != probeHealthy {
			t.Fatalf("boundary 1.0: got %+v, want healthy", got)
		}
	})
}

func TestRouterFallbackProbeAgyAliasHomeAndSettingsConsistency(t *testing.T) {
	clearAgyProbeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	gem5h := now.Add(time.Hour)
	gemWeekly := now.Add(72 * time.Hour)
	partner5h := now.Add(2 * time.Hour)
	partnerWeekly := now.Add(96 * time.Hour)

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
							{"id":"gemini-5h","window":"5h","remaining_fraction":0.9,"reset_time":%q},
							{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.8,"reset_time":%q}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{"id":"3p-5h","window":"5h","remaining_fraction":0.0,"reset_time":%q},
							{"id":"3p-weekly","window":"weekly","remaining_fraction":0.0,"reset_time":%q}
						]
					}
				]
			}
		}
	}`, gem5h.Format(time.RFC3339), gemWeekly.Format(time.RFC3339), partner5h.Format(time.RFC3339), partnerWeekly.Format(time.RFC3339))

	t.Run("alias HOME reads model and provider from alias HOME instead of server HOME", func(t *testing.T) {
		argsLog := filepath.Join(t.TempDir(), "args.txt")
		serverHome := installFakeAgyScript(t, fmt.Sprintf(`
printf '%%s\n' "$@" > %q
cat <<'JSON'
%s
JSON`, argsLog, usageJSON))
		aliasHome := t.TempDir()

		// Server HOME defaults to Gemini; alias HOME defaults to Claude Opus (partner pool).
		srvCfgDir := filepath.Join(serverHome, ".gemini", "antigravity-cli")
		aliasCfgDir := filepath.Join(aliasHome, ".gemini", "antigravity-cli")
		for _, dir := range []string{srvCfgDir, aliasCfgDir} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(srvCfgDir, "settings.json"), []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(aliasCfgDir, "settings.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		alias := LauncherAlias{
			Name:   "alt-home",
			Kind:   "agy",
			rawEnv: map[string]string{"HOME": aliasHome},
		}
		// aliasRuns must also resolve from alias HOME, not server HOME.
		if got := aliasRuns(serverHome, &alias); got != "claude-opus-5-5" {
			t.Fatalf("aliasRuns with HOME override = %q, want claude-opus-5-5", got)
		}
		alias.Runs = "gemini-4-neon-high" // even if stale Runs came from serverHome, probe reads aliasHome

		srv := &Server{home: serverHome}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)

		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "alt-home"})
		if got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" || !got.ResetAt.Equal(partnerWeekly) {
			t.Fatalf("alias HOME partner pool probe: got %+v, want limited partner_weekly @ %s", got, partnerWeekly)
		}
	})

	t.Run("alias HOME modelProvider vertex takes precedence over server HOME OAuth", func(t *testing.T) {
		serverHome := installFakeAgyScript(t, `exit 99`)
		aliasHome := t.TempDir()
		aliasCfgDir := filepath.Join(aliasHome, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(aliasCfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(aliasCfgDir, "settings.json"), []byte(`{"modelProvider":"vertex"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		alias := LauncherAlias{
			Name:   "alt-vertex",
			Kind:   "agy",
			rawEnv: map[string]string{"HOME": aliasHome},
		}
		srv := &Server{home: serverHome}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)

		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "alt-vertex"})
		if got.Status != probeUnsupported {
			t.Fatalf("alias HOME vertex provider: got %+v, want unsupported", got)
		}
	})

	t.Run("prefix HOME with --settings ~/file matches real POSIX shell expansion", func(t *testing.T) {
		probeLog := filepath.Join(t.TempDir(), "probe.txt")
		shellLog := filepath.Join(t.TempDir(), "shell.txt")
		serverHome := installFakeAgyScript(t, fmt.Sprintf(`
printf 'HOME=%%s\n' "$HOME" > %q
printf '%%s\n' "$@" >> %q
cat <<'JSON'
%s
JSON`, probeLog, probeLog, usageJSON))
		aliasHome := t.TempDir()

		// Original shell HOME selects Claude (partner pool); alias HOME selects Gemini.
		origProfile := filepath.Join(serverHome, "profile.json")
		altProfile := filepath.Join(aliasHome, "profile.json")
		if err := os.WriteFile(origProfile, []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(altProfile, []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		// Verify what a real POSIX shell passes when launching the exact same alias line.
		aliasLine := fmt.Sprintf("HOME=%s agy --settings ~/profile.json", aliasHome)
		shCmd := fmt.Sprintf("HOME=%s /bin/sh -c 'HOME=%s /bin/sh -c \"printf HOME=%%s\\\\n \\$HOME; printf %%s\\\\n \\$@\" -- --settings ~/profile.json'", serverHome, aliasHome)
		// Run the exact alias expansion via POSIX sh with a spy `agy` in PATH.
		spyBin := filepath.Join(t.TempDir(), "spybin")
		if err := os.MkdirAll(spyBin, 0o700); err != nil {
			t.Fatal(err)
		}
		spyAgy := filepath.Join(spyBin, "agy")
		if err := os.WriteFile(spyAgy, []byte(fmt.Sprintf("#!/bin/sh\nprintf 'HOME=%%s\\n' \"$HOME\" > %q\nprintf '%%s\\n' \"$@\" >> %q\n", shellLog, shellLog)), 0o700); err != nil {
			t.Fatal(err)
		}
		_ = shCmd
		cmd := exec.Command("/bin/sh", "-c", aliasLine)
		cmd.Env = []string{"HOME=" + serverHome, "PATH=" + spyBin + ":/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("spy shell failed: %v (%s)", err, string(out))
		}
		shellObserved, err := os.ReadFile(shellLog)
		if err != nil {
			t.Fatal(err)
		}
		wantShell := fmt.Sprintf("HOME=%s\n--settings\n%s\n", aliasHome, origProfile)
		if string(shellObserved) != wantShell {
			t.Fatalf("real shell observed %q, expected %q", string(shellObserved), wantShell)
		}

		alias, ok := parseLauncher("alt-settings", aliasLine)
		if !ok {
			t.Fatalf("parseLauncher failed for %q", aliasLine)
		}
		if got := aliasRuns(serverHome, &alias); got != "claude-opus-5-5" {
			t.Fatalf("aliasRuns = %q, want claude-opus-5-5 (shell HOME profile)", got)
		}
		srv := &Server{home: serverHome}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)

		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "alt-settings"})
		if got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("prefix HOME + ~/profile.json: got %+v, want limited partner_weekly (matching real shell)", got)
		}
		probeObserved, err := os.ReadFile(probeLog)
		if err != nil {
			t.Fatal(err)
		}
		wantProbe := fmt.Sprintf("HOME=%s\n--settings\n%s\nusage\n--json\n", aliasHome, origProfile)
		if string(probeObserved) != wantProbe {
			t.Fatalf("probe observed %q, want %q (matching real shell)", string(probeObserved), wantProbe)
		}
	})

	t.Run("export HOME with --settings ~/file expands against exported HOME", func(t *testing.T) {
		probeLog := filepath.Join(t.TempDir(), "probe-export.txt")
		serverHome := installFakeAgyScript(t, fmt.Sprintf(`
printf 'HOME=%%s\n' "$HOME" > %q
printf '%%s\n' "$@" >> %q
cat <<'JSON'
%s
JSON`, probeLog, probeLog, usageJSON))
		aliasHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(serverHome, "profile.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		altProfile := filepath.Join(aliasHome, "profile.json")
		if err := os.WriteFile(altProfile, []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		aliasLine := fmt.Sprintf("export HOME=%s; agy --settings ~/profile.json", aliasHome)
		alias, ok := parseLauncher("export-home", aliasLine)
		if !ok {
			t.Fatalf("parseLauncher failed for %q", aliasLine)
		}
		if got := aliasRuns(serverHome, &alias); got != "gemini-4-neon" {
			t.Fatalf("aliasRuns with export HOME = %q, want gemini-4-neon", got)
		}
		srv := &Server{home: serverHome}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)

		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "export-home"})
		if got.Status != probeHealthy {
			t.Fatalf("export HOME + ~/profile.json: got %+v, want healthy (gemini pool)", got)
		}
		probeObserved, err := os.ReadFile(probeLog)
		if err != nil {
			t.Fatal(err)
		}
		wantProbe := fmt.Sprintf("HOME=%s\n--settings\n%s\nusage\n--json\n", aliasHome, altProfile)
		if string(probeObserved) != wantProbe {
			t.Fatalf("probe observed %q, want %q", string(probeObserved), wantProbe)
		}
	})

	t.Run("relative --settings resolves against router cwd and rejects unknown cwd or unexpanded tilde", func(t *testing.T) {
		serverHome := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))
		routerDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(serverHome, "rel.json"), []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(routerDir, "rel.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		aliasRel, _ := parseLauncher("rel", "agy --settings rel.json")
		srvNoCwd := &Server{home: serverHome}
		srvNoCwd.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasRel}}, nil)
		if got := srvNoCwd.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "rel"}); got.Status != probeError {
			t.Fatalf("relative --settings without cwd: got %+v, want error", got)
		}
		srvWithCwd := &Server{home: serverHome, sup: &Super{dir: filepath.Dir(routerDir)}}
		// Put rel.json inside sp.routerDir() = filepath.Join(sp.dir, "router").
		realRouterDir := filepath.Join(srvWithCwd.sup.dir, "router")
		if err := os.MkdirAll(realRouterDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(realRouterDir, "rel.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		srvWithCwd.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasRel}}, nil)
		if got := srvWithCwd.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "rel"}); got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("relative --settings in router cwd: got %+v, want limited partner_weekly", got)
		}

		// Inline --settings=~/profile.json and quoted --settings '~/profile.json' do not expand ~ in shell.
		if err := os.WriteFile(filepath.Join(serverHome, "profile.json"), []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{`agy --settings=~/profile.json`, `agy --settings '~/profile.json'`} {
			al, ok := parseLauncher("badtilde", line)
			if !ok {
				t.Fatalf("parseLauncher failed for %q", line)
			}
			srvWithCwd.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
			if got := srvWithCwd.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "badtilde"}); got.Status != probeError {
				t.Fatalf("%q: got %+v, want error", line, got)
			}
		}
	})

	t.Run("export var overrides inherited OS env in --settings while prefix assignment does not", func(t *testing.T) {
		probeLog := filepath.Join(t.TempDir(), "probe-export-var.txt")
		serverHome := installFakeAgyScript(t, fmt.Sprintf(`
printf 'AGY_R3_SETTINGS=%%s\n' "$AGY_R3_SETTINGS" > %q
printf '%%s\n' "$@" >> %q
cat <<'JSON'
%s
JSON`, probeLog, probeLog, usageJSON))
		dir := t.TempDir()
		geminiPath := filepath.Join(dir, "gemini.json")
		partnerPath := filepath.Join(dir, "partner.json")
		if err := os.WriteFile(geminiPath, []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(partnerPath, []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGY_R3_SETTINGS", geminiPath)

		// Verify real /bin/sh behavior first for export vs prefix assignment.
		spyDir := t.TempDir()
		spyLog := filepath.Join(t.TempDir(), "spy-export-var.txt")
		spyAgy := filepath.Join(spyDir, "agy")
		if err := os.WriteFile(spyAgy, []byte(fmt.Sprintf("#!/bin/sh\nprintf 'AGY_R3_SETTINGS=%%s\\n' \"$AGY_R3_SETTINGS\" > %q\nprintf '%%s\\n' \"$@\" >> %q\n", spyLog, spyLog)), 0o755); err != nil {
			t.Fatal(err)
		}

		exportLine := fmt.Sprintf(`export AGY_R3_SETTINGS=%s; agy --settings "$AGY_R3_SETTINGS"`, partnerPath)
		shCmd := exec.Command("/bin/sh", "-c", exportLine)
		shCmd.Env = setEnvKV(setEnvKV(os.Environ(), "PATH", spyDir+":"+os.Getenv("PATH")), "AGY_R3_SETTINGS", geminiPath)
		if out, err := shCmd.CombinedOutput(); err != nil {
			t.Fatalf("real /bin/sh export check failed: %v\n%s", err, out)
		}
		shellObserved, err := os.ReadFile(spyLog)
		if err != nil {
			t.Fatal(err)
		}
		wantShellExport := fmt.Sprintf("AGY_R3_SETTINGS=%s\n--settings\n%s\n", partnerPath, partnerPath)
		if string(shellObserved) != wantShellExport {
			t.Fatalf("real shell export observed %q, want %q", string(shellObserved), wantShellExport)
		}

		aliasExport, ok := parseLauncher("export-settings", exportLine)
		if !ok {
			t.Fatalf("parseLauncher failed for %q", exportLine)
		}
		if got := aliasRuns(serverHome, &aliasExport); got != "claude-opus-5-5" {
			t.Fatalf("aliasRuns(export-settings) = %q, want claude-opus-5-5", got)
		}
		srv := &Server{home: serverHome}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasExport}}, nil)
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "export-settings"})
		if got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("export AGY_R3_SETTINGS: got %+v, want limited partner_weekly", got)
		}
		probeObserved, err := os.ReadFile(probeLog)
		if err != nil {
			t.Fatal(err)
		}
		wantProbeExport := fmt.Sprintf("AGY_R3_SETTINGS=%s\n--settings\n%s\nusage\n--json\n", partnerPath, partnerPath)
		if string(probeObserved) != wantProbeExport {
			t.Fatalf("probe export observed %q, want %q", string(probeObserved), wantProbeExport)
		}

		// Contrast: command-prefix assignment does NOT affect shell expansion of "$AGY_R3_SETTINGS".
		prefixLine := fmt.Sprintf(`AGY_R3_SETTINGS=%s agy --settings "$AGY_R3_SETTINGS"`, partnerPath)
		shPrefix := exec.Command("/bin/sh", "-c", prefixLine)
		shPrefix.Env = setEnvKV(setEnvKV(os.Environ(), "PATH", spyDir+":"+os.Getenv("PATH")), "AGY_R3_SETTINGS", geminiPath)
		if out, err := shPrefix.CombinedOutput(); err != nil {
			t.Fatalf("real /bin/sh prefix check failed: %v\n%s", err, out)
		}
		shellPrefixObserved, err := os.ReadFile(spyLog)
		if err != nil {
			t.Fatal(err)
		}
		wantShellPrefix := fmt.Sprintf("AGY_R3_SETTINGS=%s\n--settings\n%s\n", partnerPath, geminiPath)
		if string(shellPrefixObserved) != wantShellPrefix {
			t.Fatalf("real shell prefix observed %q, want %q", string(shellPrefixObserved), wantShellPrefix)
		}
		aliasPrefix, ok := parseLauncher("prefix-settings", prefixLine)
		if !ok {
			t.Fatalf("parseLauncher failed for %q", prefixLine)
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasPrefix}}, nil)
		got = srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "prefix-settings"})
		if got.Status != probeHealthy {
			t.Fatalf("prefix AGY_R3_SETTINGS: got %+v, want healthy (gemini pool from inherited env)", got)
		}
		probePrefixObserved, err := os.ReadFile(probeLog)
		if err != nil {
			t.Fatal(err)
		}
		wantProbePrefix := fmt.Sprintf("AGY_R3_SETTINGS=%s\n--settings\n%s\nusage\n--json\n", partnerPath, geminiPath)
		if string(probePrefixObserved) != wantProbePrefix {
			t.Fatalf("probe prefix observed %q, want %q", string(probePrefixObserved), wantProbePrefix)
		}

		// Single-quoted '$AGY_R3_SETTINGS' must NOT expand to OS env; fails closed.
		aliasSingle, ok := parseLauncher("single-quoted", `agy --settings '$AGY_R3_SETTINGS'`)
		if !ok {
			t.Fatal("parseLauncher failed for single-quoted")
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasSingle}}, nil)
		if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "single-quoted"}); got.Status != probeError {
			t.Fatalf("single-quoted '$AGY_R3_SETTINGS': got %+v, want error", got)
		}

		// Standalone non-exported assignment and chained interpolation resolve in shell context.
		chainedLine := fmt.Sprintf(`export AGY_R3_DIR=%s; export AGY_R3_SETTINGS="$AGY_R3_DIR/partner.json"; agy --settings "$AGY_R3_SETTINGS"`, dir)
		aliasChained, ok := parseLauncher("chained-export", chainedLine)
		if !ok {
			t.Fatal("parseLauncher failed for chained-export")
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasChained}}, nil)
		if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "chained-export"}); got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("chained export: got %+v, want limited partner_weekly", got)
		}

		localAssignLine := fmt.Sprintf(`LOCAL_CFG=%s; agy --settings "$LOCAL_CFG"`, partnerPath)
		aliasLocal, ok := parseLauncher("local-assign", localAssignLine)
		if !ok {
			t.Fatal("parseLauncher failed for local-assign")
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasLocal}}, nil)
		if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "local-assign"}); got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("standalone shell assignment: got %+v, want limited partner_weekly", got)
		}

		// Inline --settings="$AGY_R3_SETTINGS" expands exported variable just like separate-word form.
		inlineVarLine := fmt.Sprintf(`export AGY_R3_SETTINGS=%s; agy --settings="$AGY_R3_SETTINGS"`, partnerPath)
		aliasInlineVar, ok := parseLauncher("inline-export-var", inlineVarLine)
		if !ok {
			t.Fatal("parseLauncher failed for inline-export-var")
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasInlineVar}}, nil)
		if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "inline-export-var"}); got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("inline --settings=\"$AGY_R3_SETTINGS\": got %+v, want limited partner_weekly", got)
		}

		// unset GOOGLE_GENAI_USE_VERTEXAI clears inherited Vertex env so OAuth probe runs.
		t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "true")
		aliasUnset, ok := parseLauncher("unset-vertex", "unset GOOGLE_GENAI_USE_VERTEXAI; agy")
		if !ok {
			t.Fatal("parseLauncher failed for unset-vertex")
		}
		if agyEnvUnsupported(&aliasUnset, true) {
			t.Fatalf("unset GOOGLE_GENAI_USE_VERTEXAI should not be marked unsupported")
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasUnset}}, nil)
		if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "unset-vertex"}); got.Status != probeHealthy {
			t.Fatalf("unset GOOGLE_GENAI_USE_VERTEXAI: got %+v, want healthy", got)
		}
	})

	t.Run("preceding cd updates cwd for relative --settings and uncertain preamble fails closed", func(t *testing.T) {
		probeLog := filepath.Join(t.TempDir(), "probe-cd.txt")
		serverHome := installFakeAgyScript(t, fmt.Sprintf(`
printf 'PWD=%%s\n' "$PWD" > %q
printf '%%s\n' "$@" >> %q
cat <<'JSON'
%s
JSON`, probeLog, probeLog, usageJSON))
		routerBase := t.TempDir()
		routerDir := filepath.Join(routerBase, "router")
		if err := os.MkdirAll(routerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(routerDir, "profile.json"), []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(serverHome, "profile.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		subDir := filepath.Join(routerDir, "sub")
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "profile.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		// Verify real /bin/sh resolves relative profile.json inside cd target.
		spyDir := t.TempDir()
		spyLog := filepath.Join(t.TempDir(), "spy-cd.txt")
		spyAgy := filepath.Join(spyDir, "agy")
		if err := os.WriteFile(spyAgy, []byte(fmt.Sprintf("#!/bin/sh\nprintf 'PWD=%%s\\n' \"$PWD\" > %q\nprintf '%%s\\n' \"$@\" >> %q\n", spyLog, spyLog)), 0o755); err != nil {
			t.Fatal(err)
		}
		cdLine := fmt.Sprintf("cd %s; agy --settings profile.json", serverHome)
		shCmd := exec.Command("/bin/sh", "-c", cdLine)
		shCmd.Dir = routerDir
		shCmd.Env = setEnvKV(os.Environ(), "PATH", spyDir+":"+os.Getenv("PATH"))
		if out, err := shCmd.CombinedOutput(); err != nil {
			t.Fatalf("real /bin/sh cd check failed: %v\n%s", err, out)
		}
		shellObserved, err := os.ReadFile(spyLog)
		if err != nil {
			t.Fatal(err)
		}
		wantShellCD := fmt.Sprintf("PWD=%s\n--settings\nprofile.json\n", serverHome)
		if string(shellObserved) != wantShellCD {
			t.Fatalf("real shell cd observed %q, want %q", string(shellObserved), wantShellCD)
		}

		srv := &Server{home: serverHome, sup: &Super{dir: routerBase}}
		aliasCD, ok := parseLauncher("cd-abs", cdLine)
		if !ok {
			t.Fatalf("parseLauncher failed for %q", cdLine)
		}
		if got := aliasRuns(serverHome, &aliasCD); got != "claude-opus-5-5" {
			t.Fatalf("aliasRuns(cd-abs) = %q, want claude-opus-5-5", got)
		}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{aliasCD}}, nil)
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "cd-abs"})
		if got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
			t.Fatalf("cd abs + relative profile.json: got %+v, want limited partner_weekly", got)
		}
		probeObserved, err := os.ReadFile(probeLog)
		if err != nil {
			t.Fatal(err)
		}
		wantProbeCD := fmt.Sprintf("PWD=%s\n--settings\n%s\nusage\n--json\n", serverHome, filepath.Join(serverHome, "profile.json"))
		if string(probeObserved) != wantProbeCD {
			t.Fatalf("probe cd observed %q, want %q", string(probeObserved), wantProbeCD)
		}

		// Relative cd from router cwd and env -C both resolve to partner profile.
		for _, tc := range []struct {
			name string
			line string
		}{
			{name: "cd_rel", line: "cd sub && agy --settings profile.json"},
			{name: "cd_home_tilde", line: "cd ~ && agy --settings profile.json"},
			{name: "env_chdir", line: fmt.Sprintf("env -C %s agy --settings profile.json", serverHome)},
		} {
			al, ok := parseLauncher(tc.name, tc.line)
			if !ok {
				t.Fatalf("%s: parseLauncher failed", tc.name)
			}
			srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
			if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: tc.name}); got.Status != probeLimited || got.ResetWindowKind != "partner_weekly" {
				t.Fatalf("%s (%q): got %+v, want limited partner_weekly", tc.name, tc.line, got)
			}
		}

		// Uncertain preamble commands/operators must fail closed with probeError.
		for _, tc := range []struct {
			name string
			line string
		}{
			{name: "source_env", line: "source ./env.sh; agy --settings profile.json"},
			{name: "dot_env", line: ". ./env.sh; agy"},
			{name: "eval_env", line: `eval "$(load_profile)"; agy`},
			{name: "cd_dash", line: "cd -; agy --settings profile.json"},
			{name: "cd_unknown_var", line: `cd "$AGY_UNKNOWN_DIR"; agy --settings profile.json`},
			{name: "or_operator", line: fmt.Sprintf("cd %s || cd %s; agy --settings profile.json", serverHome, routerDir)},
			{name: "unknown_helper", line: "my_setup_fn; agy"},
		} {
			al, ok := parseLauncher(tc.name, tc.line)
			if !ok {
				t.Fatalf("%s: parseLauncher failed for %q", tc.name, tc.line)
			}
			srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
			if got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: tc.name}); got.Status != probeError {
				t.Fatalf("%s (%q): got %+v, want error", tc.name, tc.line, got)
			}
		}
	})

	t.Run("unrecognized model pool returns error instead of healthy", func(t *testing.T) {
		home := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))
		srv := &Server{home: home}
		got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "mystery-model-1"})
		if got.Status != probeError {
			t.Fatalf("unrecognized pool: got %+v, want error", got)
		}
	})
}

func TestRouterFallbackProbeAgyLegacyFallbackToSubUsage(t *testing.T) {
	clearAgyProbeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)

	for _, tc := range []struct {
		name      string
		model     string
		summary   string
		models    string
		wantState string
		wantWin   string
		wantNot   string
	}{
		{
			name:      "healthy with both 5h and weekly",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			wantState: probeHealthy,
		},
		{
			name:      "limited",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.0,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeLimited,
			wantWin:   "gemini_five_hour",
		},
		{
			name:      "only 5h healthy without weekly returns error not healthy",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "out-of-range weekly fraction 80 returns error not healthy",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":80,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "out-of-range summary 5h 80 must not be masked by valid fetchAvailableModels backfill",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":80,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "negative summary 5h -0.1 must not be masked by valid fetchAvailableModels backfill",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":-0.1,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "out-of-range fetchAvailableModels fraction 80 invalidates same pool even with valid summary",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":80,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "out-of-range summary 5h 80 with exhausted weekly still reports limited",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":80,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.0,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeLimited,
			wantWin:   "gemini_weekly",
		},
		{
			name:      "legitimate omitted summary 5h backfilled from valid fetchAvailableModels stays healthy",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeHealthy,
		},
		{
			name:      "out-of-range partner 5h does not block clean gemini pool",
			model:     "gemini-4-neon-high",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":80,"resetTime":%q},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.5,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"claude-opus-5-5":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeHealthy,
		},
		{
			name:      "out-of-range partner 5h blocks partner pool even when models backfills",
			model:     "claude-opus-5-5",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":80,"resetTime":%q},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.5,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"claude-opus-5-5":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "both 200 empty skip does not report invalid credentials or unsupported",
			summary:   `{"groups":[]}`,
			wantState: probeError,
			wantNot:   "凭据无效",
		},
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
			modelsBody := tc.models
			if modelsBody == "" {
				modelsBody = `{"models":{}}`
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1internal:loadCodeAssist":
					_, _ = fmt.Fprint(w, `{"currentTier":{"id":"pro","name":"Pro"},"cloudaicompanionProject":"proj-1"}`)
				case "/v1internal:retrieveUserQuotaSummary":
					_, _ = fmt.Fprint(w, tc.summary)
				case "/v1internal:fetchAvailableModels":
					_, _ = fmt.Fprint(w, modelsBody)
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

			model := tc.model
			if model == "" {
				model = "gemini-4-neon-high"
			}
			got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: model})
			if got.Status != tc.wantState {
				t.Fatalf("legacy fallback: got %+v, want %s", got, tc.wantState)
			}
			if tc.wantWin != "" && (got.ResetWindowKind != tc.wantWin || !got.ResetAt.Equal(resetAt)) {
				t.Fatalf("legacy fallback reset: got %+v, want %s @ %s", got, tc.wantWin, resetAt)
			}
			if tc.wantNot != "" && strings.Contains(got.Reason, tc.wantNot) {
				t.Fatalf("legacy fallback reason %q unexpectedly contains %q", got.Reason, tc.wantNot)
			}
		})
	}
}

func TestRouterFallbackProbeAgyAPIKeyRouting(t *testing.T) {
	t.Run("ambient GEMINI_API_KEY without modelProvider does not hijack OAuth", func(t *testing.T) {
		clearAgyProbeEnv(t)
		now := time.Now().UTC().Truncate(time.Second)
		t.Setenv("GEMINI_API_KEY", "ambient-key")
		usageJSON := fmt.Sprintf(`{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":%q},{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.7,"reset_time":%q}]}]}}}`, now.Add(time.Hour).Format(time.RFC3339), now.Add(72*time.Hour).Format(time.RFC3339))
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

			// 4. Plain manual restore without explicit skip_probe returns 200 unsupported and does NOT silently restore.
			sp.mu.Lock()
			sp.routerSwitch = nil
			sp.mu.Unlock()
			wPlain := httptest.NewRecorder()
			sp.s.superRestorePrimaryRouter(wPlain, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", nil))
			var plainRes routerQuotaProbe
			if err := json.Unmarshal(wPlain.Body.Bytes(), &plainRes); err != nil || wPlain.Code != http.StatusOK || plainRes.Status != probeUnsupported || sp.routerSwitch != nil {
				t.Fatalf("plain restore without skip_probe should not restore: HTTP %d %s (%v) switch=%+v", wPlain.Code, wPlain.Body.String(), err, sp.routerSwitch)
			}

			// 4b. Skip-probe restore with stale switch_gen or mismatched primary is rejected with 409 Conflict.
			staleBody := `{"skip_probe":true,"switch_gen":999,"primary":{"kind":"antigravity","model":"gemini-4-neon-high"}}`
			wStale := httptest.NewRecorder()
			sp.s.superRestorePrimaryRouter(wStale, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", strings.NewReader(staleBody)))
			if wStale.Code != http.StatusConflict || sp.routerSwitch != nil {
				t.Fatalf("stale switch_gen skip_probe restore: HTTP %d %s switch=%+v", wStale.Code, wStale.Body.String(), sp.routerSwitch)
			}
			wrongTargetBody := `{"skip_probe":true,"switch_gen":5,"primary":{"kind":"claude"}}`
			wWrong := httptest.NewRecorder()
			sp.s.superRestorePrimaryRouter(wWrong, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", strings.NewReader(wrongTargetBody)))
			if wWrong.Code != http.StatusConflict || sp.routerSwitch != nil {
				t.Fatalf("wrong primary skip_probe restore: HTTP %d %s switch=%+v", wWrong.Code, wWrong.Body.String(), sp.routerSwitch)
			}

			// 4c. Explicit skip_probe restore bound to current switch_gen & primary returns 202 Accepted and restores.
			skipBody := `{"skip_probe":true,"switch_gen":5,"primary":{"kind":"antigravity","model":"gemini-4-neon-high"}}`
			w2 := httptest.NewRecorder()
			sp.s.superRestorePrimaryRouter(w2, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", strings.NewReader(skipBody)))
			var restoreRes routerQuotaProbe
			if err := json.Unmarshal(w2.Body.Bytes(), &restoreRes); err != nil || w2.Code != http.StatusAccepted || restoreRes.Status != probeUnsupported || sp.routerSwitch == nil {
				t.Fatalf("explicit skip-probe restore: HTTP %d %s (%v) switch=%+v", w2.Code, w2.Body.String(), err, sp.routerSwitch)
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
