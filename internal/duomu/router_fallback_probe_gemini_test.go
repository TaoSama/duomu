package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
		srvWithCwd := withTestSuper(&Server{home: serverHome}, &Super{dir: filepath.Dir(routerDir)})
		// Put rel.json inside sp.routerDir() = filepath.Join(sp.dir, "router").
		realRouterDir := filepath.Join(srvWithCwd.currentSuper().dir, "router")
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

	t.Run("whitelist simple alias forms succeed while complex shell forms fail closed", func(t *testing.T) {
		serverHome := installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))
		dir := t.TempDir()
		geminiPath := filepath.Join(dir, "gemini.json")
		partnerPath := filepath.Join(dir, "partner.json")
		if err := os.WriteFile(geminiPath, []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(partnerPath, []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		// Two separate homes for consecutive-prefix P1-1 reproduction.
		geminiHome := t.TempDir()
		partnerHome := t.TempDir()
		for h, cfg := range map[string]string{
			geminiHome:  `{"model":"gemini-4-neon-high"}`,
			partnerHome: `{"model":"claude-opus-5-5"}`,
		} {
			cfgDir := filepath.Join(h, ".gemini", "antigravity-cli")
			if err := os.MkdirAll(cfgDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("AGY_REVIEW_PROFILE", geminiHome)
		t.Setenv("AGY_R3_SETTINGS", geminiPath)

		// Symlink + .. P1-2 reproduction fixture.
		routerBase := t.TempDir()
		routerDir := filepath.Join(routerBase, "router")
		physicalBase := t.TempDir()
		physicalProj := filepath.Join(physicalBase, "project")
		for _, d := range []string{routerDir, physicalProj} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(routerDir, "profile.json"), []byte(`{"model":"gemini-4-neon-high"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(physicalBase, "profile.json"), []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(physicalProj, filepath.Join(routerDir, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(partnerPath, filepath.Join(routerDir, "sym.json")); err != nil {
			t.Fatal(err)
		}

		srv := withTestSuper(&Server{home: serverHome}, &Super{dir: routerBase})

		// Whitelist positive cases: simple, unambiguous forms keep working.
		for _, tc := range []struct {
			name      string
			line      string
			wantState string
			wantWin   string
		}{
			{name: "bare_agy", line: "agy", wantState: probeHealthy},
			{name: "command_wrapper", line: "command agy", wantState: probeHealthy},
			{name: "exec_wrapper", line: "exec agy --model gemini-4-neon-high", wantState: probeHealthy},
			{name: "explicit_partner_model", line: "agy --model claude-opus-5-5", wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "single_prefix_HOME", line: fmt.Sprintf("HOME=%s agy", partnerHome), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "single_export_HOME", line: fmt.Sprintf("export HOME=%s; agy", partnerHome), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "single_export_HOME_double_quoted_arg", line: fmt.Sprintf(`export "HOME=%s"; agy`, partnerHome), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "single_export_HOME_quoted_key_part", line: fmt.Sprintf(`export H"OME"=%s; agy`, partnerHome), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "single_export_HOME_escaped_eq", line: fmt.Sprintf(`export HOME\=%s; agy`, partnerHome), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "zsh_nocorrect_prefix_HOME", line: fmt.Sprintf("nocorrect HOME=%s agy", partnerHome), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "zsh_nocorrect_compact_command", line: "nocorrect AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy --model gemini-4-neon", wantState: probeHealthy},
			{name: "explicit_abs_settings", line: fmt.Sprintf("agy --settings %s", partnerPath), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "explicit_abs_settings_inline", line: fmt.Sprintf("agy --settings=%s", partnerPath), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "inline_json_settings", line: `agy --settings '{"model":"claude-opus-5-5"}'`, wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "inline_json_settings_literal_dollar_space", line: `agy --settings '{"model":"claude-opus-5-5","env":{"FIXTURE":"$HOME"}}'`, wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "inline_json_settings_literal_dollar_eq", line: `agy --settings='{"model":"claude-opus-5-5","env":{"FIXTURE":"$HOME"}}'`, wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "single_vertex_prefix", line: "GOOGLE_GENAI_USE_VERTEXAI=true agy", wantState: probeUnsupported},
			{name: "harmless_cli_tuning_prefix_partner_command", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy --model claude-opus-5-5 --effort high --dangerously-skip-permissions", wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "harmless_cli_tuning_prefix_gemini_command", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy --model gemini-4-neon --effort high --dangerously-skip-permissions", wantState: probeHealthy},
			{name: "harmless_cli_tuning_prefix_quoted_val", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE='372K' command agy --model gemini-4-neon --effort high --dangerously-skip-permissions", wantState: probeHealthy},
			{name: "harmless_no_color_prefix", line: "NO_COLOR=1 agy", wantState: probeHealthy},
			{name: "harmless_no_color_quoted_val", line: "NO_COLOR='1' agy", wantState: probeHealthy},
			{name: "harmless_tz_prefix_with_abs_settings", line: fmt.Sprintf("TZ=Asia/Shanghai command agy --settings %s", partnerPath), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "harmless_tz_double_quoted_val", line: fmt.Sprintf(`TZ="Asia/Shanghai" command agy --settings %s`, partnerPath), wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "quoted_gt_in_inline_json_settings", line: `agy --settings='{"model":"claude-opus-5-5","note":"a>b"}'`, wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "http_proxy_upper", line: "HTTP_PROXY=http://127.0.0.1:8080 agy", wantState: probeHealthy},
			{name: "https_proxy_lower", line: "https_proxy=http://127.0.0.1:8080 agy", wantState: probeHealthy},
			{name: "all_proxy_upper", line: "ALL_PROXY=socks5://127.0.0.1:1080 agy", wantState: probeHealthy},
			{name: "no_proxy_lower", line: "no_proxy=localhost agy", wantState: probeHealthy},
			{name: "multi_proxy_with_no_proxy", line: "http_proxy=http://127.0.0.1:8080 https_proxy=http://127.0.0.1:8080 NO_PROXY=127.0.0.1,localhost agy", wantState: probeHealthy},
			{name: "multi_proxy_with_harmless_and_model", line: "https_proxy=http://127.0.0.1:8080 NO_PROXY=localhost AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy --model claude-opus-5-5", wantState: probeLimited, wantWin: "partner_weekly"},
			{name: "export_proxy_vars", line: "export http_proxy=http://127.0.0.1:8080 https_proxy=http://127.0.0.1:8080; agy", wantState: probeHealthy},
		} {
			t.Run("allow/"+tc.name, func(t *testing.T) {
				al, ok := parseLauncher(tc.name, tc.line)
				if !ok {
					t.Fatalf("parseLauncher failed for %q", tc.line)
				}
				srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
				got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: tc.name})
				if got.Status != tc.wantState {
					t.Fatalf("%q: got %+v, want %s", tc.line, got, tc.wantState)
				}
				if tc.wantWin != "" && got.ResetWindowKind != tc.wantWin {
					t.Fatalf("%q: got window %q, want %q", tc.line, got.ResetWindowKind, tc.wantWin)
				}
			})
		}

		// Out-of-whitelist complex forms MUST fail closed with probeError and exact reason/code.
		const wantComplexReason = "无法确认启动别名的额度"
		const wantComplexCode = "complex_alias"
		for _, tc := range []struct {
			name string
			line string
		}{
			// Leftovers R1 P1-1: consecutive prefix assignments & env variants.
			{name: "consecutive_prefix_home", line: fmt.Sprintf("AGY_REVIEW_PROFILE=%s HOME=$AGY_REVIEW_PROFILE agy", partnerHome)},
			{name: "env_consecutive_prefix", line: fmt.Sprintf("env AGY_REVIEW_PROFILE=%s HOME=$AGY_REVIEW_PROFILE agy", partnerHome)},
			{name: "two_prefix_assignments", line: fmt.Sprintf("FOO=1 HOME=%s agy", geminiHome)},
			{name: "two_harmless_prefix_assignments", line: "NO_COLOR=1 AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy --model gemini-4-neon"},
			{name: "unknown_single_prefix_var", line: fmt.Sprintf("XDG_CONFIG_HOME=%s agy", partnerHome)},
			{name: "xdg_data_home_prefix", line: fmt.Sprintf("XDG_DATA_HOME=%s agy", partnerHome)},
			{name: "http_proxy_var_expand", line: "HTTP_PROXY=$MY_PROXY agy"},
			{name: "https_proxy_cmd_subst", line: `https_proxy="$(echo http://127.0.0.1:8080)" agy`},
			{name: "http_proxy_bad_scheme", line: "HTTP_PROXY=ftp://127.0.0.1:21 agy"},
			{name: "http_proxy_tilde_val", line: "HTTP_PROXY=~/proxy agy"},
			{name: "http_proxy_after_wrapper", line: "command HTTP_PROXY=http://127.0.0.1:8080 agy"},
			{name: "ssl_cert_file", line: "SSL_CERT_FILE=/tmp/ca.pem agy"},
			{name: "ssl_cert_dir", line: "SSL_CERT_DIR=/tmp/certs agy"},
			{name: "node_extra_ca_certs", line: "NODE_EXTRA_CA_CERTS=/tmp/ca.pem agy"},
			{name: "node_tls_reject_unauthorized", line: "NODE_TLS_REJECT_UNAUTHORIZED=0 agy"},
			{name: "curl_ca_bundle", line: "CURL_CA_BUNDLE=/tmp/ca.pem agy"},
			{name: "path_override", line: "PATH=/tmp/bin agy"},
			{name: "ld_preload", line: "LD_PRELOAD=/tmp/x.so agy"},
			{name: "ld_library_path", line: "LD_LIBRARY_PATH=/tmp/lib agy"},
			{name: "dyld_insert_libraries", line: "DYLD_INSERT_LIBRARIES=/tmp/x.dylib agy"},
			{name: "dyld_library_path", line: "DYLD_LIBRARY_PATH=/tmp/lib agy"},
			{name: "google_application_credentials", line: "GOOGLE_APPLICATION_CREDENTIALS=/tmp/sa.json agy"},
			{name: "google_cloud_location", line: "GOOGLE_CLOUD_LOCATION=us-central1 agy"},
			{name: "gemini_unmodeled_model", line: "GEMINI_MODEL=claude-opus-5-5 agy"},
			{name: "cloudsdk_config", line: "CLOUDSDK_CONFIG=/tmp/gcloud agy"},
			{name: "antigravity_home", line: fmt.Sprintf("ANTIGRAVITY_HOME=%s agy", partnerHome)},
			{name: "agy_config_dir", line: fmt.Sprintf("AGY_CONFIG_DIR=%s agy", partnerHome)},
			{name: "agy_api_key", line: "AGY_API_KEY=secret agy"},
			{name: "agy_base_url", line: "AGY_BASE_URL=https://gateway.example agy"},
			{name: "agy_model_env", line: "AGY_MODEL=claude-opus-5-5 agy"},
			{name: "agy_unknown_fixture", line: "AGY_UNKNOWN_FIXTURE=1 agy"},
			{name: "agy_disable_auto_update_empty", line: "AGY_CLI_DISABLE_AUTO_UPDATE= agy --model gemini-4-neon"},
			{name: "agy_disable_auto_update_zero", line: "AGY_CLI_DISABLE_AUTO_UPDATE=0 agy --model gemini-4-neon"},
			{name: "lowercase_no_color", line: "no_color=1 agy"},
			{name: "lowercase_tz", line: "tz=UTC agy"},
			{name: "lowercase_auto_compact", line: "agy_cli_auto_compact_override=372K command agy --model gemini-4-neon"},
			{name: "lowercase_home", line: fmt.Sprintf("home=%s agy", partnerHome)},
			{name: "quoted_assign_key_inner", line: `NO_"COLOR"=1 agy`},
			{name: "escaped_assign_eq", line: `NO_COLOR\=1 agy`},
			{name: "quoted_assign_eq", line: `NO_COLOR"="1 agy`},
			{name: "single_quoted_whole_assign", line: `'NO_COLOR=1' agy`},
			{name: "escaped_assign_key_lead", line: `\NO_COLOR=1 agy`},
			{name: "escaped_compact_eq", line: `AGY_CLI_AUTO_COMPACT_OVERRIDE\=372K command agy --model gemini-4-neon`},
			{name: "assign_after_command_wrapper", line: "command NO_COLOR=1 agy"},
			{name: "compact_assign_after_command_wrapper", line: "command AGY_CLI_AUTO_COMPACT_OVERRIDE=372K agy --model gemini-4-neon"},
			{name: "assign_after_exec_wrapper", line: "exec NO_COLOR=1 agy"},
			{name: "assign_after_noglob_wrapper", line: "noglob NO_COLOR=1 agy"},
			{name: "assign_after_builtin_wrapper", line: "builtin NO_COLOR=1 agy"},
			{name: "assign_after_nohup_wrapper", line: "nohup NO_COLOR=1 agy"},
			{name: "assign_after_nocorrect_then_command", line: "nocorrect command NO_COLOR=1 agy"},
			{name: "assign_after_quoted_nocorrect", line: fmt.Sprintf(`"nocorrect" HOME=%s agy`, partnerHome)},
			{name: "export_double_quoted_tilde_home", line: `export "HOME=~/profile"; agy`},
			{name: "export_quoted_key_tilde_home", line: `export H"OME"=~/profile; agy`},
			{name: "export_escaped_eq_tilde_home", line: `export HOME\=~/profile; agy`},
			{name: "duomu_home_override", line: fmt.Sprintf("DUOMU_HOME=%s agy", partnerHome)},
			{name: "harmless_key_var_expand", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE=$LIMIT command agy"},
			{name: "harmless_key_literal_dollar", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE='$LIMIT' command agy"},
			{name: "harmless_key_tilde_value", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE=~/372K command agy"},
			{name: "harmless_key_cmd_subst", line: `AGY_CLI_AUTO_COMPACT_OVERRIDE="$(echo 372K)" command agy`},
			{name: "harmless_key_backtick", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE=`id` command agy"},
			{name: "home_relative", line: "HOME=relative/dir agy"},
			{name: "home_dotdot", line: "HOME=/tmp/../etc agy"},
			{name: "home_quoted_tilde", line: "HOME='~/profile' agy"},
			{name: "home_var_expand", line: "HOME=$AGY_REVIEW_PROFILE agy"},
			{name: "redirection_stderr", line: "AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy 2>/dev/null"},
			{name: "redirection_bare_agy", line: "agy --model gemini-4-neon >/dev/null"},
			{name: "process_substitution", line: "agy --settings <(cat profile.json)"},
			{name: "export_and_prefix_home", line: fmt.Sprintf("export HOME=%s; HOME=%s agy", partnerHome, geminiHome)},
			// Leftovers R1 P1-2: cd -P symlink + ../profile.json & general cd / env -C / symlink / .. paths.
			{name: "cd_P_symlink_dotdot", line: "cd -P link; agy --settings ../profile.json"},
			{name: "cd_abs", line: fmt.Sprintf("cd %s; agy --settings profile.json", serverHome)},
			{name: "cd_rel", line: "cd link && agy --settings profile.json"},
			{name: "env_chdir", line: fmt.Sprintf("env -C %s agy --settings profile.json", serverHome)},
			{name: "env_unset", line: "env -u HOME agy"},
			{name: "relative_dotdot_settings", line: "agy --settings ../profile.json"},
			{name: "relative_symlink_settings", line: "agy --settings sym.json"},
			{name: "abs_dotdot_settings", line: fmt.Sprintf("agy --settings %s/../profile.json", filepath.Join(routerDir, "link"))},
			// Variable expansions (including mixed quoted+unquoted inline JSON), non-HOME exports, unset, shell preamble commands & operators.
			{name: "inline_json_double_quoted_dollar", line: `agy --settings="{\"model\":\"claude-opus-5-5\",\"env\":{\"FIXTURE\":\"$HOME\"}}"`},
			{name: "inline_json_mixed_var_concat", line: `agy --settings='{"model":"'"$AGY_MODEL"'"}'`},
			{name: "export_var_settings", line: fmt.Sprintf(`export AGY_R3_SETTINGS=%s; agy --settings "$AGY_R3_SETTINGS"`, partnerPath)},
			{name: "prefix_var_settings", line: fmt.Sprintf(`AGY_R3_SETTINGS=%s agy --settings "$AGY_R3_SETTINGS"`, partnerPath)},
			{name: "local_assign_var_settings", line: fmt.Sprintf(`LOCAL_CFG=%s; agy --settings "$LOCAL_CFG"`, partnerPath)},
			{name: "single_quoted_var_settings", line: `agy --settings '$AGY_R3_SETTINGS'`},
			{name: "var_in_model_flag", line: `agy --model "$AGY_MODEL"`},
			{name: "unset_preamble", line: "unset GOOGLE_GENAI_USE_VERTEXAI; agy"},
			{name: "source_preamble", line: "source ./env.sh; agy --settings profile.json"},
			{name: "dot_preamble", line: ". ./env.sh; agy"},
			{name: "eval_preamble", line: `eval "$(load_profile)"; agy`},
			{name: "or_operator", line: fmt.Sprintf("export HOME=%s || agy", geminiHome)},
			{name: "and_operator", line: fmt.Sprintf("export HOME=%s && agy", geminiHome)},
			{name: "unknown_helper", line: "my_setup_fn; agy"},
			{name: "exec_with_flag", line: "exec -c agy"},
		} {
			t.Run("reject/"+tc.name, func(t *testing.T) {
				al, ok := parseLauncher(tc.name, tc.line)
				if !ok {
					t.Fatalf("parseLauncher failed for %q", tc.line)
				}
				if agyEnvUnsupported(&al, true) {
					t.Fatalf("%q: complex alias must not be classified as known unsupported", tc.line)
				}
				srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
				got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: tc.name})
				if got.Status != probeError || got.Reason != wantComplexReason || got.ReasonCode != wantComplexCode {
					t.Fatalf("%q: got %+v, want error %q (%s)", tc.line, got, wantComplexReason, wantComplexCode)
				}
			})
		}

		// Leftovers R2 P1-2: ordinary `env` aliases keep UI model annotation via aliasRuns
		// while quota probing still refuses `env` aliases fail-closed.
		t.Run("env_alias_preserves_aliasRuns_while_probe_rejects", func(t *testing.T) {
			spacedPath := filepath.Join(dir, "partner profile.json")
			if err := os.WriteFile(spacedPath, []byte(`{"model":"claude-opus-5-5"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name string
				line string
			}{
				{name: "env_settings_spaced", line: fmt.Sprintf(`env agy --settings "%s"`, spacedPath)},
				{name: "env_home_partner", line: fmt.Sprintf("env HOME=%s agy", partnerHome)},
			} {
				al, ok := parseLauncher(tc.name, tc.line)
				if !ok {
					t.Fatalf("parseLauncher failed for %q", tc.line)
				}
				if got := aliasRuns(serverHome, &al); got != "claude-opus-5-5" {
					t.Fatalf("%q: aliasRuns = %q, want claude-opus-5-5", tc.line, got)
				}
				srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
				got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: tc.name})
				if got.Status != probeError || got.Reason != wantComplexReason || got.ReasonCode != wantComplexCode {
					t.Fatalf("%q: probe got %+v, want error %q (%s)", tc.line, got, wantComplexReason, wantComplexCode)
				}
			}
		})

		t.Run("subprocess_env_preserves_disable_auto_update_guard", func(t *testing.T) {
			t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "0")
			t.Setenv("AGY_CLI_AUTO_COMPACT_OVERRIDE", "")
			t.Setenv("NO_COLOR", "")
			envLog := filepath.Join(t.TempDir(), "env.txt")
			envHome := installFakeAgyScript(t, fmt.Sprintf("printf 'UPDATE=%%s\\nCOMPACT=%%s\\nNO_COLOR=%%s\\n' \"$AGY_CLI_DISABLE_AUTO_UPDATE\" \"$AGY_CLI_AUTO_COMPACT_OVERRIDE\" \"$NO_COLOR\" > %q\ncat <<'JSON'\n%s\nJSON", envLog, usageJSON))
			envSrv := &Server{home: envHome}

			for _, tc := range []struct {
				name        string
				line        string
				wantCompact string
				wantNoColor string
			}{
				{
					name:        "compact_command",
					line:        "AGY_CLI_AUTO_COMPACT_OVERRIDE=372K command agy --model gemini-4-neon --effort high --dangerously-skip-permissions",
					wantCompact: "372K",
				},
				{
					name:        "no_color_quoted",
					line:        "NO_COLOR='1' agy",
					wantNoColor: "1",
				},
			} {
				al, ok := parseLauncher(tc.name, tc.line)
				if !ok {
					t.Fatalf("parseLauncher failed for %q", tc.line)
				}
				envSrv.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
				got := envSrv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: tc.name})
				if got.Status != probeHealthy {
					t.Fatalf("%q: got %+v, want healthy", tc.line, got)
				}
				raw, err := os.ReadFile(envLog)
				if err != nil {
					t.Fatal(err)
				}
				want := fmt.Sprintf("UPDATE=1\nCOMPACT=%s\nNO_COLOR=%s\n", tc.wantCompact, tc.wantNoColor)
				if string(raw) != want {
					t.Fatalf("%q: subprocess env got:\n%s\nwant:\n%s", tc.line, string(raw), want)
				}
			}

			// Direct defense-in-depth check: even if childEnv contains AGY_CLI_DISABLE_AUTO_UPDATE="",
			// probeRouterAgyOAuth must still force AGY_CLI_DISABLE_AUTO_UPDATE=1 in the subprocess.
			binPath, err := exec.LookPath("agy")
			if err != nil {
				t.Fatal(err)
			}
			got := envSrv.probeRouterAgyOAuth(t.Context(), binPath, agyLaunchConfig{
				home: envHome,
				pool: "gemini",
				childEnv: map[string]string{
					"AGY_CLI_DISABLE_AUTO_UPDATE":   "",
					"AGY_CLI_AUTO_COMPACT_OVERRIDE": "372K",
				},
			})
			if got.Status != probeHealthy {
				t.Fatalf("direct probeRouterAgyOAuth: got %+v, want healthy", got)
			}
			raw, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatal(err)
			}
			const wantDirect = "UPDATE=1\nCOMPACT=372K\nNO_COLOR=\n"
			if string(raw) != wantDirect {
				t.Fatalf("direct subprocess env got:\n%s\nwant:\n%s", string(raw), wantDirect)
			}
		})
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
		name        string
		model       string
		summary     string
		models      string
		modelsDelay time.Duration
		probeBudget time.Duration
		wantState   string
		wantWin     string
		wantNot     string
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
			name:      "overflow fetchAvailableModels fraction 1e309 invalidates same pool even with complete healthy summary",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":0.8,"resetTime":%q},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.7,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":1e309,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:        "slow 1.8s overflow fetchAvailableModels 1e309 must not be masked by faster healthy summary",
			summary:     fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":0.8,"resetTime":%q},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.7,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:      fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":1e309,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			modelsDelay: 1800 * time.Millisecond,
			wantState:   probeError,
		},
		{
			name:        "slow 1.8s overflow fetchAvailableModels with exhausted summary weekly still reports limited",
			summary:     fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.0,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":0.8,"resetTime":%q},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.7,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:      fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":1e309,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			modelsDelay: 1800 * time.Millisecond,
			wantState:   probeLimited,
			wantWin:     "gemini_weekly",
		},
		{
			name:        "unresponsive fetchAvailableModels exceeding probe budget fails closed instead of trusting summary alone",
			summary:     fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":0.8,"resetTime":%q},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.7,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:      fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			modelsDelay: 2 * time.Second,
			probeBudget: 400 * time.Millisecond,
			wantState:   probeError,
		},
		{
			name:      "malformed fetchAvailableModels 200 JSON invalidates probe even with healthy summary",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    `{"models":`,
			wantState: probeError,
		},
		{
			name:      "overflow summary 5h 1e309 must not be masked by valid fetchAvailableModels backfill",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":1e309,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeError,
		},
		{
			name:      "overflow summary 5h 1e309 with exhausted weekly still reports limited",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","displayName":"Five Hour","window":"5h","remainingFraction":1e309,"resetTime":%q},{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.0,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeLimited,
			wantWin:   "gemini_weekly",
		},
		{
			name:      "overflow partner fetchAvailableModels 1e309 does not block clean gemini pool",
			model:     "gemini-4-neon-high",
			summary:   fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(96*time.Hour).Format(time.RFC3339)),
			models:    fmt.Sprintf(`{"models":{"claude-opus-5-5":{"quotaInfo":{"remainingFraction":1e309,"resetTime":%q}}}}`, now.Add(3*time.Hour).Format(time.RFC3339)),
			wantState: probeHealthy,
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
					if tc.modelsDelay > 0 {
						select {
						case <-r.Context().Done():
							return
						case <-time.After(tc.modelsDelay):
						}
					}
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
			probeCtx := t.Context()
			if tc.probeBudget > 0 {
				var cancel context.CancelFunc
				probeCtx, cancel = context.WithTimeout(probeCtx, tc.probeBudget)
				defer cancel()
			}
			got := srv.runRouterQuotaProbe(probeCtx, routerTargetRef{Kind: "antigravity", Model: model})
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
			if err := json.Unmarshal(w2.Body.Bytes(), &restoreRes); err != nil || w2.Code != http.StatusAccepted || restoreRes.Status != restoreRequested || sp.routerSwitch == nil {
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

func TestHelperAgyLegacyForwarder(t *testing.T) {
	if os.Getenv("DUOMU_TEST_AGY_LEGACY_HELPER") != "1" {
		return
	}
	sockPath := os.Getenv("DUOMU_TEST_AGY_LEGACY_SOCK")
	pidPath := os.Getenv("DUOMU_TEST_AGY_LEGACY_PID")
	readyPath := os.Getenv("DUOMU_TEST_AGY_LEGACY_READY")
	now := time.Now().UTC().Truncate(time.Second)

	// Safety net so the helper can never outlive an aborted test run.
	time.AfterFunc(30*time.Second, func() { os.Exit(0) })

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		os.Exit(11)
	}
	defer ln.Close()

	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(12)
	}
	if err := os.WriteFile(readyPath, []byte("ok"), 0o600); err != nil {
		os.Exit(13)
	}

	summary := fmt.Sprintf(
		`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.72,"resetTime":%q},{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.65,"resetTime":%q}]}]}`,
		now.Add(3*time.Hour).Format(time.RFC3339),
		now.Add(96*time.Hour).Format(time.RFC3339),
	)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1internal:loadCodeAssist":
				_, _ = fmt.Fprint(w, `{"currentTier":{"id":"pro","name":"Pro"},"cloudaicompanionProject":"proj-1"}`)
			case "/v1internal:retrieveUserQuotaSummary":
				_, _ = fmt.Fprint(w, summary)
			case "/v1internal:fetchAvailableModels":
				_, _ = fmt.Fprint(w, `{"models":{}}`)
			default:
				http.NotFound(w, r)
			}
		}),
	}
	_ = srv.Serve(ln)
	os.Exit(0)
}

func TestRouterFallbackProbeAgyLegacyFallbackKeepsProcessGroupAliveUntilHTTPDone(t *testing.T) {
	clearAgyProbeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)

	// Keep the Unix socket path short for macOS sun_path limits.
	sockDir, err := os.MkdirTemp("", "agy-pgrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s")
	pidPath := filepath.Join(sockDir, "pid")
	readyPath := filepath.Join(sockDir, "ready")

	// Fake legacy agy wrapper: starts a same-process-group HTTP forwarder
	// (with stdio redirected to /dev/null so cmd.Wait returns immediately when
	// the wrapper exits), waits until it is listening, then exits with the
	// legacy "unexpected argument usage" diagnostic.
	script := fmt.Sprintf(`
DUOMU_TEST_AGY_LEGACY_HELPER=1 \
DUOMU_TEST_AGY_LEGACY_SOCK=%q \
DUOMU_TEST_AGY_LEGACY_PID=%q \
DUOMU_TEST_AGY_LEGACY_READY=%q \
%q -test.run=^TestHelperAgyLegacyForwarder$ </dev/null >/dev/null 2>&1 &
i=0
while [ ! -f %q ] && [ "$i" -lt 200 ]; do
  sleep 0.02
  i=$((i + 1))
done
echo 'Error: unexpected argument "usage".' >&2
exit 2
`, sockPath, pidPath, readyPath, os.Args[0], readyPath)
	home := installFakeAgyScript(t, script)

	tokDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tok := fmt.Sprintf(`{"token":{"access_token":"tok-legacy-pgrp","expiry":%q},"id_token_email":"test@example.com"}`, now.Add(time.Hour).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(tokDir, "antigravity-oauth-token"), []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := &Server{home: home}
	col := srv.localSubUsageCollector()
	col.agyURLs = []string{"http://agy-legacy-pgrp.local"}
	col.client = &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	col.readKeychainMetaFn = nil
	col.readKeychainSecretFn = nil

	var childPID int
	t.Cleanup(func() {
		if childPID > 0 {
			_ = syscall.Kill(childPID, syscall.SIGKILL)
		}
	})

	got := srv.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Model: "gemini-4-neon-high"})

	pidBytes, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read helper pid: %v", err)
	}
	childPID, err = strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || childPID <= 0 {
		t.Fatalf("invalid helper pid %q: %v", string(pidBytes), err)
	}

	if got.Status != probeHealthy {
		t.Fatalf("legacy HTTP fallback with same-pgrp helper: got %+v, want healthy", got)
	}

	// After probeRouterAgyOAuth returns, the deferred process-group cleanup must
	// have terminated the helper so no orphan process leaks.
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := syscall.Kill(childPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("same-pgrp helper pid %d still alive after probe returned (kill(0)=%v)", childPID, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
