package duomu

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestClaudeLongFamilyUsesExactGatewayEfforts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	writeFiles(t, home, map[string]string{
		".claude/settings.json": `{"modelSettings":{"sonnet":{"effortLevel":"low"}},"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"fixture-model","CLAUDE_CODE_MODEL_CAPABILITIES":"fixture-model=effort;fixture-model[1m]=effort,xhigh_effort"}}`,
	})
	s := &Server{home: home}
	alias, ok := parseLauncher("cc-long", "claude --model sonnet[1m]")
	if !ok {
		t.Fatal("invalid Claude alias")
	}
	alias.Runs = aliasRuns(home, &alias)
	for _, tc := range []struct {
		name  string
		args  []string
		alias *LauncherAlias
	}{
		{name: "settings", args: []string{"--settings", `{"model":"sonnet[1m]"}`}},
		{name: "configured launcher", alias: &alias},
		{name: "family flag", args: []string{"--model", "sonnet[1m]"}},
		{name: "gateway flag", args: []string{"--model", "fixture-model[1m]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(slices.Clone(tc.args), "--effort", "xhigh")
			got, run, err := s.resolveLaunchEffort(t.Context(), "", "claude", tc.alias, args, true)
			if err != nil || !slices.Equal(got, args) || run[1] != "xhigh" {
				t.Errorf("explicit xhigh: args=%q run=%v err=%v; want unchanged args and xhigh", got, run, err)
			}
			if _, _, err := s.resolveLaunchEffort(t.Context(), "", "claude", tc.alias, append(slices.Clone(tc.args), "--effort", "max"), true); err == nil {
				t.Error("accepted unsupported max")
			}
			if tc.name != "gateway flag" {
				got, run, err := s.resolveLaunchEffort(t.Context(), "", "claude", tc.alias, tc.args, true)
				if err != nil || !slices.Equal(got, tc.args) || run[1] != "" {
					t.Errorf("inherit family low: args=%q run=%v err=%v; want unchanged args", got, run, err)
				}
			}
		})
	}
}

func TestRouterSnapshotKeepsConfirmedEffortSwitchWithoutLaunchModel(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	launchRouter(t, sp)
	pane := sp.s.herdr.paneOfName(t.Context(), routerName)
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "sonnet"}
	sp.mu.Unlock()
	view := sp.s.superState(t.Context()).Router
	if !view.Alive || view.LaunchModel != "" || view.Model != "sonnet" || view.Effort != "" {
		t.Fatalf("initial Router view = %+v; want live sonnet with empty launch model and effort", view)
	}
	sp.s.herdr.RememberEffortSwitch(pane, "high")
	_, switchedAt, _ := sp.s.herdr.RunWithSwitch(pane)
	view = sp.s.superState(t.Context()).Router
	if view.Model != "sonnet" || view.Effort != "high" || view.LaunchEffort != "" {
		t.Fatalf("Router after confirmed switch = %+v; want sonnet/high with empty launch effort", view)
	}
	for _, tc := range []struct {
		name, want string
		at         time.Time
	}{
		{"older transcript", "high", switchedAt[1].Add(-time.Second)},
		{"newer transcript", "low", switchedAt[1].Add(time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp.mu.Lock()
			sp.routerUsage = ctxUsage{Model: "sonnet", Effort: "low", effortAt: tc.at}
			sp.mu.Unlock()
			view := sp.s.superState(t.Context()).Router
			if view.Model != "sonnet" || view.Effort != tc.want {
				t.Fatalf("Router view = %+v; want sonnet/%s", view, tc.want)
			}
		})
	}
}

func TestCodexHubLaunchHonorsNodeDiskDowngradeUntilProbeRecovers(t *testing.T) {
	node := &Server{home: t.TempDir(), node: true}
	writeCodexEffortFixture(t, node.home, "")
	writeFiles(t, node.codexHome(), map[string]string{"models_cache.json": codexDiskLevelsFixture})
	h, machine := remoteNode(t, newFakeHerdr(t), http.HandlerFunc(node.listModels), true)
	hub := &Server{herdr: h}
	args := []string{"-m", "gpt-6.2-sol"}
	assertLaunch := func(t *testing.T, s *Server, machine, want string) {
		t.Helper()
		got, run, err := s.resolveLaunchEffort(t.Context(), machine, "codex", nil, args, false)
		wantArgs := append(slices.Clone(args), modelArgs("codex", "", want)...)
		if err != nil || run != [2]string{args[1], want} || !slices.Equal(got, wantArgs) {
			t.Errorf("launch: args=%q run=%v err=%v; want %q with effort %q", got, run, err, wantArgs, want)
		}
	}
	assertLaunch(t, hub, machine.ID, "medium")
	hubKey := nodeModelKey(machine.ID, "codex")
	for _, entry := range []struct {
		cache *modelCache
		key   string
	}{{&node.models, "codex"}, {&hub.models, hubKey}} {
		entry.cache.Lock()
		mark := entry.cache.entries[entry.key]
		mark.at, mark.tried = time.Time{}, time.Time{}
		entry.cache.Unlock()
	}
	fakeAgentBin(t, "codex", `read -r first
printf '%s
' '{"id":1,"result":{}}'
read -r initialized
read -r request
sleep 2
printf '%s
' '{"id":2,"result":{"data":[{"model":"gpt-6.2-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}}'`)
	t.Run("refresh window", func(t *testing.T) {
		assertLaunch(t, node, "", "")
		assertLaunch(t, hub, machine.ID, "")
		info := hub.models.last(hubKey)
		if info == nil || !info.Stale || info.Cached || !findModel(info.Models, args[1]).Unconfirmed {
			t.Errorf("Hub cached catalog = %+v; want node's stale, unconfirmed disk entry", info)
		}
	})
	// Join the node's shared probe and let the Hub's normal retry backoff elapse.
	if _, err := node.models.get(t.Context(), "codex", false, node.modelProbe("codex")); err != nil {
		t.Fatal(err)
	}
	hub.models.Lock()
	hub.models.entries[hubKey].tried = time.Time{}
	hub.models.Unlock()
	t.Run("recovered probe", func(t *testing.T) {
		assertLaunch(t, node, "", "high")
		assertLaunch(t, hub, machine.ID, "high")
	})
}

func TestLaunchEffortDistinguishesResumeFromFlagValuesAndAliasOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	writeFiles(t, home, map[string]string{
		".claude/settings.json": `{"model":"fixture-model","env":{"CLAUDE_CODE_MODEL_CAPABILITIES":"fixture-model=effort"}}`,
	})
	claude := &Server{home: home}
	agy := &Server{home: agyHome(t)}
	if _, err := agy.models.get(t.Context(), "agy", false, func(context.Context) (*ModelInfo, bool) {
		return &ModelInfo{Kind: "agy", Default: "gemini-4-neon", Models: []ModelOpt{{ID: "gemini-4-neon", Efforts: []string{"low", "medium", "high"}}}}, true
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, alias, want string
		s                       *Server
		args                    []string
	}{
		{name: "Claude name value", s: claude, kind: "claude", args: []string{"--name", "--continue", "hello"}, want: "medium"},
		{name: "Claude short name value", s: claude, kind: "claude", args: []string{"-n", "--resume", "hello"}, want: "medium"},
		{name: "Claude actual continue", s: claude, kind: "claude", args: []string{"--name", "hello", "--continue"}},
		{name: "AGY alias continue disabled", s: agy, kind: "agy", alias: "agy --continue", args: []string{"-c=false"}, want: "medium"},
		{name: "AGY alias continue disabled by long flag", s: agy, kind: "agy", alias: "agy --continue", args: []string{"--continue=false"}, want: "medium"},
		{name: "AGY pinned alias continue disabled", s: agy, kind: "agy", alias: "agy --model gemini-4-neon --continue", args: []string{"-c=false"}, want: "medium"},
		{name: "AGY alias continues", s: agy, kind: "agy", alias: "agy --continue"},
		{name: "AGY alias with actual resume", s: agy, kind: "agy", alias: "agy --continue", args: []string{"-c=false", "-r", "saved"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var alias *LauncherAlias
			if tc.alias != "" {
				a, ok := parseLauncher("fixture", tc.alias)
				if !ok {
					t.Fatal("invalid fixture alias")
				}
				alias = &a
			}
			got, run, err := tc.s.resolveLaunchEffort(t.Context(), "", tc.kind, alias, tc.args, false)
			wantArgs := append(slices.Clone(tc.args), modelArgs(tc.kind, "", tc.want)...)
			if err != nil || !slices.Equal(got, wantArgs) || run[1] != tc.want {
				t.Fatalf("args=%q run=%v err=%v; want args=%q effort=%q", got, run, err, wantArgs, tc.want)
			}
			if alias != nil && tc.want != "" && !slices.Equal(aliasArgs(alias, got), wantArgs) {
				t.Fatalf("arguments forwarded to alias = %q; want %q", aliasArgs(alias, got), wantArgs)
			}
		})
	}
}
