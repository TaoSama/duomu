package duomu

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeCodexEffortFixture(t *testing.T, home, effort string) {
	t.Helper()
	root := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", root)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	config := "model = \"gpt-6.3-astra\"\n"
	if effort != "" {
		config += "model_reasoning_effort = \"" + effort + "\"\n"
	}
	files := map[string]string{
		"config.toml":       config,
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_effort":"medium","supported_reasoning_efforts":[{"effort":"low"},{"effort":"medium"},{"effort":"high"},{"effort":"xhigh"},{"effort":"max"}]}]}`,
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestModelEffortLaunchRejectsExplicitUnsupportedAliasEffort(t *testing.T) {
	f := newFakeHerdr(t)
	s := newRouterTestSuper(t, f).s
	writeCodexEffortFixture(t, s.home, "persistent")
	alias, ok := parseLauncher("codex62", "codex -m gpt-6.2-sol")
	if !ok {
		t.Fatal("invalid test alias")
	}
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agents", strings.NewReader(`{"kind":"codex","name":"effort-test","alias":"codex62","effort":"persistent"}`))
	s.launchAgent(rec, req)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "low, medium, high, xhigh, max") || f.count("workspace.create") != 0 {
		t.Fatalf("launch returned %d %s; workspace creates = %d", rec.Code, rec.Body, f.count("workspace.create"))
	}
}

func TestModelEffortResolution(t *testing.T) {
	cases := []struct {
		name, kind, model, global, declared, explicit, want string
		strict, invalid                                     bool
	}{
		{name: "incompatible global defaults to medium over declared high", kind: "codex", model: "gpt-6.2-sol", global: "persistent", declared: "high", want: "medium"},
		{name: "incompatible global defaults to medium over declared low", kind: "codex", model: "gpt-6.2-sol", global: "persistent", declared: "low", want: "medium"},
		{name: "compatible config", kind: "codex", model: "gpt-6.2-sol", global: "high", declared: "low"},
		{name: "Codex without a global effort inherits high model default", kind: "codex", model: "gpt-6.2-sol", declared: "high"},
		{name: "Codex without a global effort upgrades low catalog default to medium", kind: "codex", model: "gpt-6.2-sol", declared: "low", want: "medium"},
		{name: "Codex without a global effort upgrades minimal catalog default to closest low", kind: "codex", model: "minimal-low", declared: "minimal", want: "low"},
		{name: "Claude gateway without effortLevel uses the CLI default", kind: "claude", model: "opus"},
		{name: "Claude incompatible effortLevel falls back to medium", kind: "claude", model: "sonnet", global: "max", want: "medium"},
		{name: "Claude incompatible effortLevel without medium picks closest high", kind: "claude", model: "low-high", global: "max", want: "high"},
		{name: "AGY variant does not set a cross-model effort", kind: "agy", model: "gemini-4-hydrogen", global: "medium"},
		{name: "AGY automatic adaptation without medium picks closest high", kind: "agy", model: "gemini-4-hydrogen", explicit: "max", want: "high"},
		{name: "invalid declared default falls back to medium", kind: "codex", model: "gpt-6.2-sol", global: "persistent", declared: "persistent", want: "medium"},
		{name: "fallback without medium prefers closest higher tier", kind: "codex", model: "gemini-4-hydrogen", global: "persistent", want: "high"},
		{name: "fallback without medium picks closest lower tier when only below medium", kind: "codex", model: "minimal-low", global: "persistent", want: "low"},
		{name: "first supported without medium", kind: "codex", model: "low-only", global: "persistent", want: "low"},
		{name: "invalid explicit", kind: "codex", model: "gpt-6.2-sol", global: "persistent", explicit: "persistent", strict: true, invalid: true},
		{name: "valid explicit max", kind: "codex", model: "gpt-6.2-sol", global: "persistent", explicit: "max", strict: true, want: "max"},
		{name: "valid explicit low preserved", kind: "codex", model: "gpt-6.2-sol", global: "persistent", explicit: "low", strict: true, want: "low"},
		{name: "automatic adapts an outdated setting", kind: "codex", model: "gpt-6.2-sol", global: "high", explicit: "persistent", want: "high"},
		{name: "custom model without enum", kind: "codex", model: "gpt-6.3-astra", global: "persistent"},
		{name: "explicit preserved without enum", kind: "codex", model: "gpt-6.3-astra", global: "persistent", explicit: "persistent", strict: true, want: "persistent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := &ModelInfo{Kind: tc.kind, Default: "gemini-3.8-flash", DefaultEffort: tc.global, Models: []ModelOpt{
				{ID: "gpt-6.2-sol", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: tc.declared},
				{ID: "gpt-6.3-astra"},
				{ID: "low-only", Efforts: []string{"low"}},
				{ID: "minimal-low", Efforts: []string{"minimal", "low"}, DefaultEffort: tc.declared},
				{ID: "low-high", Efforts: []string{"low", "high"}},
				{ID: "opus", Efforts: []string{"low", "medium", "high", "max"}},
				{ID: "sonnet", Efforts: []string{"low", "medium", "high"}},
				{ID: "gemini-4-hydrogen", Efforts: []string{"low", "high", "xhigh"}},
			}}
			got, err := resolveModelEffort(info, tc.model, tc.explicit, tc.strict)
			if got != tc.want || (err != nil) != tc.invalid {
				t.Fatalf("resolved effort %q, error %v; want %q, invalid=%t", got, err, tc.want, tc.invalid)
			}
		})
	}
}

func TestModelEffortFallbackLogsReasonWhenMediumUnsupported(t *testing.T) {
	var buf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})

	info := &ModelInfo{
		Kind:          "codex",
		DefaultEffort: "persistent",
		Models: []ModelOpt{
			{ID: "no-medium", Efforts: []string{"low", "high", "xhigh"}, DefaultEffort: "low"},
			{ID: "low-only-pair", Efforts: []string{"minimal", "low"}, DefaultEffort: "minimal"},
		},
	}
	if got, err := resolveModelEffort(info, "no-medium", "", true); err != nil || got != "high" {
		t.Fatalf("no-medium resolved %q err=%v; want high", got, err)
	}
	if got, err := resolveModelEffort(info, "low-only-pair", "", true); err != nil || got != "low" {
		t.Fatalf("low-only-pair resolved %q err=%v; want low", got, err)
	}
	logs := buf.String()
	for _, want := range []string{`no-medium`, `"medium"`, `low, high, xhigh`, `"high"`, `low-only-pair`, `minimal, low`, `"low"`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("fallback log missing %q:\n%s", want, logs)
		}
	}
}

func TestCodexLaunchWithoutGlobalUpgradesLowCatalogDefault(t *testing.T) {
	s := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, s.home, "")
	writeFiles(t, s.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	alias, ok := parseLauncher("codex62", "codex -m gpt-6.2-sol")
	if !ok {
		t.Fatal("invalid test alias")
	}
	got, run, err := s.resolveLaunchEffort(t.Context(), "", "codex", &alias, nil, false)
	if err != nil || run != [2]string{"gpt-6.2-sol", "medium"} || !slices.Equal(got, []string{"-c", `model_reasoning_effort="medium"`}) {
		t.Fatalf("implicit launch = %q run=%v err=%v; want medium", got, run, err)
	}
	explicit := []string{"-c", `model_reasoning_effort="low"`}
	got, run, err = s.resolveLaunchEffort(t.Context(), "", "codex", &alias, explicit, true)
	if err != nil || run != [2]string{"gpt-6.2-sol", "low"} || !slices.Equal(got, explicit) {
		t.Fatalf("explicit low launch = %q run=%v err=%v; want explicit low preserved", got, run, err)
	}
}

func TestRunAsideCodexOmittingEffortUpgradesLowCatalogDefault(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	writeCodexEffortFixture(t, s.home, "")
	writeFiles(t, s.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	argLog := filepath.Join(t.TempDir(), "args")
	fakeAgentBin(t, "codex", `for a in "$@"; do printf '%s\n' "$a"; done > `+argLog+`; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done; cat >/dev/null; echo ok > "$out"`)
	reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Model: "gpt-6.2-sol", Prompt: "ping"})
	if err != nil || strings.TrimSpace(reply) != "ok" {
		t.Fatalf("reply = %q err=%v", reply, err)
	}
	data, err := os.ReadFile(argLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `model_reasoning_effort="medium"`) {
		t.Fatalf("aside codex args missing medium effort:\n%s", data)
	}
}

func TestRemoteSpawnResolvesCodexAliasEffort(t *testing.T) {
	const proj = "/remote/project"
	f := newFakeHerdr(t)
	f.onCreate = func(p *fakePane) {
		p.screen = "% "
		p.onKeys = func(keys []string) {
			if keys[0] == "enter" && len(p.writes) > 0 {
				p.kind = "codex"
			}
		}
	}
	node := &Server{home: t.TempDir(), node: true}
	writeCodexEffortFixture(t, node.home, "persistent")
	var lookups atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models" {
			lookups.Add(1)
			node.listModels(w, r)
			return
		}
		remoteEnsureDirAPI(proj).ServeHTTP(w, r)
	})
	h, machine := remoteNode(t, f, api, true)
	seedRemoteWatchCache(t, machine)
	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := newSuper(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp
	alias, ok := parseLauncher("codex62", "codex -m gpt-6.2-sol")
	if !ok {
		t.Fatal("invalid test alias")
	}
	s.aliases.put(machine.ID, aliasReport{Aliases: []LauncherAlias{alias}}, nil)
	for _, name := range []string{"first-launch", "second-launch"} {
		w, started, err := sp.Spawn(SpawnSpec{Machine: machine.ID, Cwd: proj, Kind: "codex", Name: name, Alias: &alias.Name})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-started:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not start")
		}
		sp.mu.Lock()
		run, pane := *w.Run, w.PaneID
		sp.mu.Unlock()
		id, _ := split(pane)
		f.mu.Lock()
		writes := strings.Join(f.panes[id].writes, "\n")
		f.mu.Unlock()
		remembered, ok := h.Run(pane)
		if run != [2]string{"", "medium"} || !ok || *remembered != [2]string{"gpt-6.2-sol", "medium"} ||
			!strings.Contains(writes, "model_reasoning_effort=\"medium\"") || strings.Contains(writes, "-m gpt-6.2-sol") {
			t.Fatalf("alias launched with run %v, pane run %v and command %q", run, remembered, writes)
		}
	}
	if lookups.Load() != 1 {
		t.Fatalf("remote model lookups = %d, want 1", lookups.Load())
	}
}

func TestModelsOnTimeoutLeavesLaunchArgsUsable(t *testing.T) {
	f := newFakeHerdr(t)
	var calls atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-r.Context().Done()
	})
	h, machine := remoteNode(t, f, api, true)
	s := &Server{herdr: h}
	args := []string{"-m", "custom-model"}
	start := time.Now()
	got, run, err := s.resolveLaunchEffort(t.Context(), machine.ID, "codex", nil, args, true)
	if err != nil || run != [2]string{"custom-model", ""} || strings.Join(got, " ") != strings.Join(args, " ") {
		t.Fatalf("slow node changed launch: %q %v %v", got, run, err)
	}
	if elapsed := time.Since(start); elapsed > 2*remoteModelLookupWait {
		t.Fatalf("slow node held launch for %v", elapsed)
	}
	info := s.modelsOn(t.Context(), machine.ID, "codex")
	if !info.Stale || calls.Load() != 1 {
		t.Fatalf("failed lookups should be shared or backed off: %+v, %d calls", info, calls.Load())
	}
}

func TestQueuedModelSwitchValidatesAndResolvesEffort(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "codex", "codex-1", "codex", "/")
	f.panes[pane].status = "working"
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h, home: t.TempDir()}
	writeCodexEffortFixture(t, s.home, "persistent")
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	postModel := func(effort, from string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
			`{"kind":"codex","model":"gpt-6.2-sol","effort":"`+effort+`","from":["gpt-6.3-astra","`+from+`"],"queue":true}`))
		req.SetPathValue("id", pane)
		rec := httptest.NewRecorder()
		s.switchModel(rec, req)
		return rec
	}
	if rec := postModel("", "persistent"); rec.Code != http.StatusOK {
		t.Fatalf("implicit effort returned %d %s", rec.Code, rec.Body)
	}
	if rec := postModel("persistent", "persistent"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "low, medium, high, xhigh, max") {
		t.Fatalf("invalid explicit effort returned %d %s", rec.Code, rec.Body)
	}
	assertEffort := func(want string) {
		t.Helper()
		if pending := s.pendingSwitch(pane); pending == nil || pending.Model != "gpt-6.2-sol" || pending.Effort != want {
			t.Fatalf("queued model/effort = %+v; want gpt-6.2-sol %q", pending, want)
		}
	}
	assertEffort("medium")

	writeCodexEffortFixture(t, s.home, "")
	for _, tc := range []struct{ from, want string }{{"persistent", "medium"}, {"high", ""}, {"", ""}} {
		if rec := postModel("", tc.from); rec.Code != http.StatusOK {
			t.Fatalf("switch from %q returned %d %s", tc.from, rec.Code, rec.Body)
		}
		assertEffort(tc.want)
	}
}

func TestCodexModelListParsesDefaultEffort(t *testing.T) {
	models := parseCodexModelList([]byte(`{"data":[{"model":"gpt-6.2-sol","defaultReasoningEffort":"high","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"}]}]}`))
	if len(models) != 1 || models[0].ID != "gpt-6.2-sol" || models[0].DefaultEffort != "high" || strings.Join(models[0].Efforts, ",") != "low,high" {
		t.Fatalf("Codex catalog: %+v", models)
	}
}

func TestModelEffortLaunchPreservesAgentDefaults(t *testing.T) {
	t.Run("Claude gateway without effortLevel", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		writeFiles(t, home, map[string]string{
			".claude/settings.json": `{"env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"gateway-opus","CLAUDE_CODE_MODEL_CAPABILITIES":"gateway-opus=effort,xhigh_effort"}}`,
		})
		assertUnchangedModelArgs(t, &Server{home: home}, "claude", "opus", []string{"--model", "opus"})
	})
	t.Run("AGY cross-model launch", func(t *testing.T) {
		s := &Server{home: agyHome(t)}
		_, err := s.models.get(t.Context(), "agy", false, func(_ context.Context) (*ModelInfo, bool) {
			info := &ModelInfo{Kind: "agy"}
			s.fillAgyModels(info, agyKnownVariants())
			return info, true
		})
		if err != nil {
			t.Fatal(err)
		}
		assertUnchangedModelArgs(t, s, "agy", "gemini-4-hydrogen", []string{"--model", "gemini-4-hydrogen"})
	})
	t.Run("Codex explicit profile", func(t *testing.T) {
		s := &Server{home: t.TempDir()}
		writeCodexEffortFixture(t, s.home, "")
		writeFiles(t, s.codexHome(), map[string]string{"config.toml": "[profiles.fast]\nmodel_reasoning_effort = \"high\"\n"})
		assertUnchangedModelArgs(t, s, "codex", "gpt-6.2-sol", []string{"-p", "fast", "-m", "gpt-6.2-sol"})
	})
}

func assertUnchangedModelArgs(t *testing.T, s *Server, kind, model string, args []string) {
	t.Helper()
	got, run, err := s.resolveLaunchEffort(t.Context(), "", kind, nil, args, true)
	if err != nil || !slices.Equal(got, args) || run != [2]string{model, ""} {
		t.Fatalf("launch args = %q, run = %q, err = %v; want %q with inherited effort", got, run, err, args)
	}
}

func TestRemoteModelRefreshInvalidatesLaunchCache(t *testing.T) {
	var calls atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		effort := "persistent"
		if calls.Load() > 1 {
			effort = "medium"
		}
		writeJSON(w, http.StatusOK, ModelInfo{Kind: "codex", DefaultEffort: effort, Models: []ModelOpt{{ID: "gpt-6.2-sol", Efforts: []string{"medium"}}}})
	})
	h, machine := remoteNode(t, newFakeHerdr(t), api, true)
	s := &Server{herdr: h}
	if got := s.modelsOn(t.Context(), machine.ID, "codex").DefaultEffort; got != "persistent" {
		t.Fatalf("initial effort = %q", got)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/models?kind=codex&machine="+machine.ID+"&refresh=1", nil)
	rec := httptest.NewRecorder()
	s.routed(s.listModels)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh returned %d %s", rec.Code, rec.Body)
	}
	if got := s.modelsOn(t.Context(), machine.ID, "codex").DefaultEffort; got != "medium" || calls.Load() != 3 {
		t.Fatalf("effort after refresh = %q, requests = %d; want medium and 3 requests", got, calls.Load())
	}
}

func TestRouterRemembersResolvedModelEffort(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	fakeAgentBin(t, "codex", "exit 1")
	writeCodexEffortFixture(t, sp.s.home, "persistent")
	sp.st.Settings.RouterKind = "codex"
	sp.st.Settings.RouterModel = "gpt-6.2-sol"
	sp.st.Settings.RouterEffort = "persistent"

	launchRouter(t, sp)
	pane := sp.s.herdr.paneOfName(t.Context(), routerName)
	run, ok := sp.s.herdr.Run(pane)
	if !ok || *run != [2]string{"gpt-6.2-sol", "medium"} {
		t.Fatalf("router pane %q run = %v; want gpt-6.2-sol medium", pane, run)
	}
	if got := sp.routerRunLocked(); got == nil || *got != [2]string{"gpt-6.2-sol", "persistent"} {
		t.Fatalf("configured router launch identity = %v; want the requested model and effort", got)
	}
}
