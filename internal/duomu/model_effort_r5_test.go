package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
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
	var rpcStatus atomic.Int32
	h, machine := remoteNode(t, newFakeHerdr(t), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := rpcStatus.Load(); status == http.StatusGatewayTimeout {
			<-r.Context().Done()
			return
		} else if status != 0 {
			w.WriteHeader(int(status))
			return
		}
		node.listModels(w, r)
	}), true)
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
	expireHub := func() {
		hub.models.Lock()
		defer hub.models.Unlock()
		hub.models.entries[hubKey].at, hub.models.entries[hubKey].tried = time.Time{}, time.Time{}
	}
	t.Run("RPC failure after disk fallback", func(t *testing.T) {
		rpcStatus.Store(http.StatusBadGateway)
		defer rpcStatus.Store(0)
		expireHub()
		assertLaunch(t, hub, machine.ID, "")
		info := hub.modelsOn(t.Context(), machine.ID, "codex")
		if !info.Stale || info.Cached || !findModel(info.Models, args[1]).Unconfirmed {
			t.Errorf("after RPC failure: %+v; want stale, unconfirmed disk entry", info)
		}
	})
	t.Run("RPC timeout after disk fallback", func(t *testing.T) {
		expireHub()
		assertLaunch(t, hub, machine.ID, "medium")
		rpcStatus.Store(http.StatusGatewayTimeout)
		defer rpcStatus.Store(0)
		expireHub()
		assertLaunch(t, hub, machine.ID, "")
	})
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
		rpcStatus.Store(http.StatusBadGateway)
		expireHub()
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
		forwarded               []string
	}{
		{name: "Claude name value", s: claude, kind: "claude", args: []string{"--name", "--continue", "hello"}, want: "medium"},
		{name: "Claude short name value", s: claude, kind: "claude", args: []string{"-n", "--resume", "hello"}, want: "medium"},
		{name: "Claude actual continue", s: claude, kind: "claude", args: []string{"--name", "hello", "--continue"}},
		{name: "AGY alias continue disabled", s: agy, kind: "agy", alias: "agy --continue", args: []string{"-c=false"}, want: "medium"},
		{name: "AGY alias continue disabled by long flag", s: agy, kind: "agy", alias: "agy --continue", args: []string{"--continue=false"}, want: "medium"},
		{name: "AGY pinned alias continue disabled", s: agy, kind: "agy", alias: "agy --model gemini-4-neon --continue", args: []string{"-c=false"}, want: "medium"},
		{name: "AGY alias continues", s: agy, kind: "agy", alias: "agy --continue"},
		{name: "Claude alias name equals continue token", s: claude, kind: "claude", alias: "claude --name '--continue'", args: []string{"--continue"}, forwarded: []string{"--continue"}},
		{name: "Claude duplicate system prompt", s: claude, kind: "claude", alias: "claude --system-prompt base", args: []string{"--system-prompt", "--continue", "hello"}, want: "medium", forwarded: []string{"hello", "--effort", "medium"}},
		{name: "Claude duplicate system prompt file", s: claude, kind: "claude", alias: "claude --append-system-prompt-file base", args: []string{"--append-system-prompt-file", "--resume"}, want: "medium", forwarded: []string{"--effort", "medium"}},
		{name: "Claude prompt value looks like effort", s: claude, kind: "claude", args: []string{"--name", "--effort", "hello"}, want: "medium"},
		{name: "AGY alias single dash continue disabled", s: agy, kind: "agy", alias: "agy -continue", args: []string{"-continue=false"}, want: "medium"},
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
			if tc.forwarded != nil {
				wantArgs = tc.forwarded
			}
			if alias != nil && (tc.forwarded != nil || tc.want != "") && !slices.Equal(aliasArgs(alias, got), wantArgs) {
				t.Fatalf("arguments forwarded to alias = %q; want %q", aliasArgs(alias, got), wantArgs)
			}
		})
	}
}

func TestClaudeLongFamilyCatalogMatchesLaunch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	writeFiles(t, home, map[string]string{
		".claude/settings.json": `{"model":"sonnet[1m]","modelSettings":{"sonnet":{"effortLevel":"low"}},"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"fixture-sonnet","ANTHROPIC_DEFAULT_OPUS_MODEL":"fixture-opus","CLAUDE_CODE_MODEL_CAPABILITIES":"fixture-sonnet=effort;fixture-sonnet[1m]=xhigh_effort;fixture-opus=effort;fixture-opus[1m]=effort,max_effort"}}`,
	})
	s := &Server{home: home}
	for _, query := range []string{"kind=claude", "kind=claude&launch=1"} {
		t.Run(query, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.listModels(w, httptest.NewRequest(http.MethodGet, "/api/models?"+query, nil))
			var info ModelInfo
			if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || w.Code != http.StatusOK {
				t.Fatalf("catalog HTTP %d: %s (%v)", w.Code, w.Body, err)
			}
			for _, tc := range []struct {
				id      string
				efforts []string
			}{
				{"sonnet[1m]", []string{"xhigh"}},
				{"opus[1m]", []string{"low", "medium", "high", "max"}},
			} {
				m := findModel(info.Models, tc.id)
				resolved := findModelForEffort(&info, tc.id)
				if m.ID == "" || !slices.Equal(m.Efforts, tc.efforts) || !slices.Equal(m.Efforts, resolved.Efforts) {
					t.Errorf("catalog %q: got %+v, launch resolves %+v, want %v", tc.id, m, resolved, tc.efforts)
				}
			}
			if m := findModel(info.Models, "sonnet[1m]"); m.DefaultEffort != "low" {
				t.Errorf("family setting missing: %+v", m)
			}
			for _, effort := range []string{"xhigh", "medium"} {
				_, _, err := s.resolveLaunchEffort(t.Context(), "", "claude", nil, []string{"--effort", effort}, true)
				if (err == nil) != (effort == "xhigh") {
					t.Errorf("launch effort %s: %v", effort, err)
				}
			}
		})
	}
}
