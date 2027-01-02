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
	fakeAgentBin(t, "codex", "exit 1")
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
		{name: "Codex without a global effort defaults to medium over catalog high", kind: "codex", model: "gpt-6.2-sol", declared: "high", want: "medium"},
		{name: "Codex without a global effort defaults to medium without catalog default", kind: "codex", model: "gpt-6.2-sol", want: "medium"},
		{name: "Codex without a global effort upgrades low catalog default to medium", kind: "codex", model: "gpt-6.2-sol", declared: "low", want: "medium"},
		{name: "Codex without a global effort upgrades minimal catalog default to closest low", kind: "codex", model: "minimal-low", declared: "minimal", want: "low"},
		{name: "Codex without a global effort resolves none or minimal declared on low-high to high", kind: "codex", model: "low-high", declared: "none", want: "high"},
		{name: "Claude gateway without effortLevel defaults to medium when capabilities known", kind: "claude", model: "opus", want: "medium"},
		{name: "Claude incompatible effortLevel falls back to medium", kind: "claude", model: "sonnet", global: "max", want: "medium"},
		{name: "Claude incompatible effortLevel preserves per-model user low", kind: "claude", model: "sonnet", global: "max", declared: "low", want: "low"},
		{name: "Claude without global effortLevel preserves per-model user low", kind: "claude", model: "sonnet", declared: "low"},
		{name: "Claude incompatible effortLevel without medium picks closest high", kind: "claude", model: "low-high", global: "max", want: "high"},
		{name: "AGY cross-model without medium defaults to closest high", kind: "agy", model: "gemini-4-hydrogen", global: "medium", want: "high"},
		{name: "AGY cross-model with medium defaults to medium", kind: "agy", model: "gemini-4-neon", global: "high", want: "medium"},
		{name: "AGY default model preserves configured settings effort", kind: "agy", model: "gemini-3.8-flash", global: "medium"},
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
				{ID: "low-high", Efforts: []string{"low", "high"}, DefaultEffort: tc.declared},
				{ID: "opus", Efforts: []string{"low", "medium", "high", "max"}},
				{ID: "sonnet", Efforts: []string{"low", "medium", "high"}, DefaultEffort: tc.declared},
				{ID: "gemini-3.8-flash", Efforts: []string{"low", "medium"}, DefaultEffort: "medium"},
				{ID: "gemini-4-hydrogen", Efforts: []string{"low", "high", "xhigh"}},
				{ID: "gemini-4-neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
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
	fakeAgentBin(t, "codex", `[ "$1" = app-server ] && exit 1; for a in "$@"; do printf '%s\n' "$a"; done > `+argLog+`; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done; cat >/dev/null; echo ok > "$out"`)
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
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.setSuper(sp)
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
	t.Run("Claude gateway without effortLevel defaults to medium when capabilities known", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		writeFiles(t, home, map[string]string{
			".claude/settings.json": `{"env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"gateway-opus","CLAUDE_CODE_MODEL_CAPABILITIES":"gateway-opus=effort,xhigh_effort"}}`,
		})
		got, run, err := (&Server{home: home}).resolveLaunchEffort(t.Context(), "", "claude", nil, []string{"--model", "opus"}, false)
		if err != nil || !slices.Equal(got, []string{"--model", "opus", "--effort", "medium"}) || run != [2]string{"opus", "medium"} {
			t.Fatalf("claude gateway launch = %q run=%v err=%v; want medium", got, run, err)
		}
	})
	t.Run("Claude without capability enum keeps passthrough", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		writeFiles(t, home, map[string]string{".claude/settings.json": `{}`})
		assertUnchangedModelArgs(t, &Server{home: home}, "claude", "opus", []string{"--model", "opus"})
	})
	t.Run("Claude per-model low preserved over incompatible global max", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		writeFiles(t, home, map[string]string{
			".claude/settings.json": `{"effortLevel":"max","modelSettings":{"sonnet":{"effortLevel":"low"}},"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"gateway-sonnet","CLAUDE_CODE_MODEL_CAPABILITIES":"gateway-sonnet=effort"}}`,
		})
		got, run, err := (&Server{home: home}).resolveLaunchEffort(t.Context(), "", "claude", nil, []string{"--model", "sonnet"}, false)
		if err != nil || !slices.Equal(got, []string{"--model", "sonnet", "--effort", "low"}) || run != [2]string{"sonnet", "low"} {
			t.Fatalf("claude per-model launch = %q run=%v err=%v; want low", got, run, err)
		}
	})
	t.Run("AGY cross-model launch resolves closest supported effort", func(t *testing.T) {
		s := &Server{home: agyHome(t)}
		_, err := s.models.get(t.Context(), "agy", false, func(_ context.Context) (*ModelInfo, bool) {
			info := &ModelInfo{Kind: "agy"}
			s.fillAgyModels(info, agyKnownVariants())
			return info, true
		})
		if err != nil {
			t.Fatal(err)
		}
		got, run, err := s.resolveLaunchEffort(t.Context(), "", "agy", nil, []string{"--model", "gemini-4-hydrogen"}, false)
		if err != nil || !slices.Equal(got, []string{"--model", "gemini-4-hydrogen", "--effort", "high"}) || run != [2]string{"gemini-4-hydrogen", "high"} {
			t.Fatalf("agy cross-model launch = %q run=%v err=%v; want high", got, run, err)
		}
		// Default model configured in settings.json and no-effort model keep passthrough.
		assertUnchangedModelArgs(t, s, "agy", "gemini-3.8-flash", []string{"--model", "gemini-3.8-flash"})
		assertUnchangedModelArgs(t, s, "agy", "claude-sonnet-4-6", []string{"--model", "claude-sonnet-4-6"})
	})
	t.Run("Codex explicit profile", func(t *testing.T) {
		s := &Server{home: t.TempDir()}
		writeCodexEffortFixture(t, s.home, "")
		writeFiles(t, s.codexHome(), map[string]string{"config.toml": "[profiles.fast]\nmodel_reasoning_effort = \"high\"\n"})
		assertUnchangedModelArgs(t, s, "codex", "gpt-6.2-sol", []string{"-p", "fast", "-m", "gpt-6.2-sol"})
	})
}

func TestResumeLaunchWithAliasPreservesOriginalEffort(t *testing.T) {
	s := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, s.home, "")
	writeFiles(t, s.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	fakeAgentBin(t, "codex", "exit 1")
	alias, ok := parseLauncher("codex62", "codex -m gpt-6.2-sol")
	if !ok {
		t.Fatal("invalid test alias")
	}
	resume := []string{"resume", "saved-session"}
	got, run, err := s.resolveLaunchEffort(t.Context(), "", "codex", &alias, resume, false)
	if err != nil || !slices.Equal(got, resume) || run != [2]string{"gpt-6.2-sol", ""} {
		t.Fatalf("resume with alias = %q run=%v err=%v; want unchanged resume args", got, run, err)
	}
	// Explicit effort override on resume is still respected.
	resumeExplicit := []string{"resume", "saved-session", "-c", `model_reasoning_effort="high"`}
	got, run, err = s.resolveLaunchEffort(t.Context(), "", "codex", &alias, resumeExplicit, true)
	if err != nil || !slices.Equal(got, resumeExplicit) || run != [2]string{"gpt-6.2-sol", "high"} {
		t.Fatalf("resume with explicit effort = %q run=%v err=%v; want explicit high", got, run, err)
	}
	// Claude and AGY resume with model-pinning aliases also preserve original effort.
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	writeFiles(t, home, map[string]string{
		".claude/settings.json": `{"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"gateway-sonnet","CLAUDE_CODE_MODEL_CAPABILITIES":"gateway-sonnet=effort"}}`,
	})
	ccAlias, ok := parseLauncher("cc-sonnet", "claude --model sonnet")
	if !ok {
		t.Fatal("invalid claude alias")
	}
	ccResume := []string{"--resume", "sess-1"}
	got, run, err = (&Server{home: home}).resolveLaunchEffort(t.Context(), "", "claude", &ccAlias, ccResume, false)
	if err != nil || !slices.Equal(got, ccResume) || run != [2]string{"sonnet", ""} {
		t.Fatalf("claude resume with alias = %q run=%v err=%v; want unchanged", got, run, err)
	}
	agySrv := &Server{home: agyHome(t)}
	_, _ = agySrv.models.get(t.Context(), "agy", false, func(_ context.Context) (*ModelInfo, bool) {
		info := &ModelInfo{Kind: "agy"}
		agySrv.fillAgyModels(info, agyKnownVariants())
		return info, true
	})
	agyAlias, ok := parseLauncher("ag-h", "agy --model gemini-4-hydrogen")
	if !ok {
		t.Fatal("invalid agy alias")
	}
	agyResume := []string{"--conversation", "conv-1"}
	got, run, err = agySrv.resolveLaunchEffort(t.Context(), "", "agy", &agyAlias, agyResume, false)
	if err != nil || !slices.Equal(got, agyResume) || run != [2]string{"gemini-4-hydrogen", ""} {
		t.Fatalf("agy resume with alias = %q run=%v err=%v; want unchanged", got, run, err)
	}
}

func TestCodexLaunchWithoutConfigModelUsesCatalogDefaultModel(t *testing.T) {
	s := &Server{home: t.TempDir()}
	root := filepath.Join(s.home, ".codex")
	t.Setenv("CODEX_HOME", root)
	writeFiles(t, root, map[string]string{
		"config.toml": "",
	})
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"gpt-6.2-sol","isDefault":true,"defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"}]}]}}'`)

	got, run, err := s.resolveLaunchEffort(t.Context(), "", "codex", nil, nil, false)
	if err != nil || !slices.Equal(got, []string{"-c", `model_reasoning_effort="medium"`}) || run != [2]string{"", "medium"} {
		t.Fatalf("bare codex launch with catalog isDefault = %q run=%v err=%v; want medium", got, run, err)
	}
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
	view := sp.s.superState(t.Context()).Router
	if !view.Alive || view.Effort != "medium" || view.LaunchEffort != "persistent" {
		t.Fatalf("router view = %+v; want alive with actual effort medium and launch effort persistent", view)
	}

	// Same model observed without effort keeps the launch snapshot effort.
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "gpt-6.2-sol"}
	sp.mu.Unlock()
	view = sp.s.superState(t.Context()).Router
	if view.Model != "gpt-6.2-sol" || view.Effort != "medium" {
		t.Fatalf("same-model observation view = %+v; want gpt-6.2-sol medium", view)
	}

	// Switching to another observed model without an effort clears the old model's snapshot effort.
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "other-model"}
	sp.mu.Unlock()
	view = sp.s.superState(t.Context()).Router
	if view.Model != "other-model" || view.Effort != "" {
		t.Fatalf("changed-model observation view = %+v; want other-model with empty effort", view)
	}

	// Observed model with its own observed effort displays that effort.
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "other-model", Effort: "high"}
	sp.mu.Unlock()
	view = sp.s.superState(t.Context()).Router
	if view.Model != "other-model" || view.Effort != "high" {
		t.Fatalf("changed-model with effort view = %+v; want other-model high", view)
	}
}

func TestRunAsideCodexCatalogDefaultAndIgnoreUserConfig(t *testing.T) {
	t.Run("catalog default model without config model emits medium", func(t *testing.T) {
		s, _ := newHandoverTestEnv(t)
		root := filepath.Join(s.home, ".codex")
		t.Setenv("CODEX_HOME", root)
		writeFiles(t, root, map[string]string{
			"config.toml":       "",
			"models_cache.json": `{"default_model":"gpt-6.2-sol","models":[{"slug":"gpt-6.2-sol","is_default":true,"default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}]}]}`,
		})
		argLog := filepath.Join(t.TempDir(), "args")
		fakeAgentBin(t, "codex", `[ "$1" = app-server ] && exit 1; for a in "$@"; do printf '%s\n' "$a"; done > `+argLog+`; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done; cat >/dev/null; echo ok > "$out"`)
		reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Prompt: "ping"})
		if err != nil || strings.TrimSpace(reply) != "ok" {
			t.Fatalf("reply = %q err=%v", reply, err)
		}
		data, err := os.ReadFile(argLog)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `model_reasoning_effort="medium"`) {
			t.Fatalf("aside codex args missing medium effort for catalog default:\n%s", data)
		}
	})

	t.Run("ignore-user-config does not assume compatible config effort is inherited", func(t *testing.T) {
		s, _ := newHandoverTestEnv(t)
		writeCodexEffortFixture(t, s.home, "high")
		writeFiles(t, s.codexHome(), map[string]string{
			"config.toml":       "model = \"gpt-6.2-sol\"\nmodel_reasoning_effort = \"high\"\n",
			"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
		})
		argLog := filepath.Join(t.TempDir(), "args")
		fakeAgentBin(t, "codex", `[ "$1" = app-server ] && exit 1; for a in "$@"; do printf '%s\n' "$a"; done > `+argLog+`; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done; cat >/dev/null; echo ok > "$out"`)
		reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Prompt: "ping"})
		if err != nil || strings.TrimSpace(reply) != "ok" {
			t.Fatalf("reply = %q err=%v", reply, err)
		}
		data, err := os.ReadFile(argLog)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `model_reasoning_effort="medium"`) {
			t.Fatalf("aside --ignore-user-config omitted explicit effort:\n%s", data)
		}
	})
}

func TestAliasOwnConfigPreservesClaudeAndAgyLowEffort(t *testing.T) {
	t.Run("Claude alias CLAUDE_CONFIG_DIR low effort is not overridden by machine capabilities", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		writeFiles(t, home, map[string]string{
			".claude/settings.json":   `{"env":{"CLAUDE_CODE_MODEL_CAPABILITIES":"fixture=effort"}}`,
			"alternate/settings.json": `{"model":"fixture","effortLevel":"low"}`,
		})
		alias, ok := parseLauncher("ccalt", "CLAUDE_CONFIG_DIR=~/alternate claude")
		if !ok {
			t.Fatal("invalid claude alias")
		}
		alias.Runs = aliasRuns(home, &alias)
		got, run, err := (&Server{home: home}).resolveLaunchEffort(t.Context(), "", "claude", &alias, nil, false)
		if err != nil || len(got) != 0 || run != [2]string{"fixture", ""} {
			t.Fatalf("claude alias with own CLAUDE_CONFIG_DIR = %q run=%v err=%v; want inherited low (no --effort medium)", got, run, err)
		}
	})

	t.Run("AGY alias --settings low variant is not overridden with medium", func(t *testing.T) {
		home := agyHome(t)
		agyListCache.Lock()
		prev := agyListCache.list
		agyListCache.list = append(slices.Clone(prev),
			ModelOpt{ID: "gemini-fixture-low", Label: "Gemini Fixture (Low)"},
			ModelOpt{ID: "gemini-fixture-medium", Label: "Gemini Fixture (Medium)"},
			ModelOpt{ID: "gemini-fixture-high", Label: "Gemini Fixture (High)"},
		)
		agyListCache.Unlock()
		t.Cleanup(func() {
			agyListCache.Lock()
			agyListCache.list = prev
			agyListCache.Unlock()
		})
		s := &Server{home: home}
		_, err := s.models.get(t.Context(), "agy", false, func(_ context.Context) (*ModelInfo, bool) {
			info := &ModelInfo{Kind: "agy"}
			s.fillAgyModels(info, agyKnownVariants())
			return info, true
		})
		if err != nil {
			t.Fatal(err)
		}
		alias, ok := parseLauncher("aglow", `agy --settings '{"model":"Gemini Fixture (Low)"}'`)
		if !ok {
			t.Fatal("invalid agy alias")
		}
		alias.Runs = aliasRuns(home, &alias)
		got, run, err := s.resolveLaunchEffort(t.Context(), "", "agy", &alias, nil, false)
		if err != nil || len(got) != 0 || run != [2]string{"gemini-fixture", "low"} {
			t.Fatalf("agy alias with --settings low variant = %q run=%v err=%v; want unchanged args and low run", got, run, err)
		}
	})
}

func TestCodexResumeWithLeadingOptionsPreservesOriginalEffort(t *testing.T) {
	s := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, s.home, "")
	writeFiles(t, s.codexHome(), map[string]string{
		"config.toml":       "model = \"gpt-6.2-sol\"\n",
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	for _, tc := range []struct {
		name     string
		args     []string
		strict   bool
		wantArgs []string
		wantRun  [2]string
	}{
		{
			name:     "model flag before resume preserves effort",
			args:     []string{"-m", "gpt-6.2-sol", "resume", "saved-session"},
			wantArgs: []string{"-m", "gpt-6.2-sol", "resume", "saved-session"},
			wantRun:  [2]string{"gpt-6.2-sol", ""},
		},
		{
			name:     "boolean flag before fork preserves effort",
			args:     []string{"--no-alt-screen", "fork", "saved-session"},
			wantArgs: []string{"--no-alt-screen", "fork", "saved-session"},
			wantRun:  [2]string{"", ""},
		},
		{
			name:     "model flag before resume with explicit effort keeps explicit",
			args:     []string{"-m", "gpt-6.2-sol", "resume", "saved-session", "-c", `model_reasoning_effort="high"`},
			strict:   true,
			wantArgs: []string{"-m", "gpt-6.2-sol", "resume", "saved-session", "-c", `model_reasoning_effort="high"`},
			wantRun:  [2]string{"gpt-6.2-sol", "high"},
		},
		{
			name:     "ordinary new launch with model flag still defaults to medium",
			args:     []string{"-m", "gpt-6.2-sol", "hello"},
			wantArgs: []string{"-m", "gpt-6.2-sol", "hello", "-c", `model_reasoning_effort="medium"`},
			wantRun:  [2]string{"gpt-6.2-sol", "medium"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, run, err := s.resolveLaunchEffort(t.Context(), "", "codex", nil, tc.args, tc.strict)
			if err != nil || !slices.Equal(got, tc.wantArgs) || run != tc.wantRun {
				t.Fatalf("args=%q run=%v err=%v; want args=%q run=%v", got, run, err, tc.wantArgs, tc.wantRun)
			}
		})
	}
}

func TestClaudeAliasSettingsModelOverridesStaleAliasRuns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	writeFiles(t, home, map[string]string{
		".claude/settings.json": `{"model":"fixture-old","env":{"CLAUDE_CODE_MODEL_CAPABILITIES":"fixture-old=effort;fixture-new=xhigh_effort"}}`,
	})
	alias, ok := parseLauncher("ccnew", `claude --settings '{"model":"fixture-new"}'`)
	if !ok {
		t.Fatal("invalid claude alias")
	}
	if runs := aliasRuns(home, &alias); runs != "fixture-new" {
		t.Fatalf("aliasRuns = %q; want fixture-new", runs)
	}
	// Even if alias.Runs still holds the stale base model from earlier discovery,
	// launch effort resolution must follow the effective --settings model.
	alias.Runs = "fixture-old"
	got, run, err := (&Server{home: home}).resolveLaunchEffort(t.Context(), "", "claude", &alias, nil, false)
	wantArgs := []string{"--effort", "xhigh"}
	if err != nil || !slices.Equal(got, wantArgs) || run != [2]string{"fixture-new", "xhigh"} {
		t.Fatalf("claude --settings model override = %q run=%v err=%v; want %q [fixture-new xhigh]", got, run, err, wantArgs)
	}
}

func TestAgyAlternativeResumeFlagsPreserveEffort(t *testing.T) {
	s := &Server{home: agyHome(t)}
	fakeAgentBin(t, "agy", `printf 'gemini-4-neon-low\tGemini 4 Neon (Low)\ngemini-4-neon-medium\tGemini 4 Neon (Medium)\ngemini-4-neon-high\tGemini 4 Neon (High)\n'`)
	variants := agyVariants(t.Context(), s.home)
	_, err := s.models.get(t.Context(), "agy", false, func(_ context.Context) (*ModelInfo, bool) {
		info := &ModelInfo{Kind: "agy"}
		s.fillAgyModels(info, variants)
		info.Default = "gemini-4-neon"
		info.DefaultEffort = ""
		return info, true
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		args     []string
		strict   bool
		wantArgs []string
		wantRun  [2]string
	}{
		{name: "conversation", args: []string{"--conversation", "saved"}, wantArgs: []string{"--conversation", "saved"}, wantRun: [2]string{"", ""}},
		{name: "resume", args: []string{"--resume", "saved"}, wantArgs: []string{"--resume", "saved"}, wantRun: [2]string{"", ""}},
		{name: "short -r", args: []string{"-r", "saved"}, wantArgs: []string{"-r", "saved"}, wantRun: [2]string{"", ""}},
		{name: "continue", args: []string{"--continue"}, wantArgs: []string{"--continue"}, wantRun: [2]string{"", ""}},
		{name: "short -c", args: []string{"-c"}, wantArgs: []string{"-c"}, wantRun: [2]string{"", ""}},
		{name: "continue=true", args: []string{"--continue=true"}, wantArgs: []string{"--continue=true"}, wantRun: [2]string{"", ""}},
		{name: "continue=false is new session", args: []string{"--continue=false"}, wantArgs: []string{"--continue=false", "--effort", "medium"}, wantRun: [2]string{"", "medium"}},
		{name: "prompt-interactive value --continue is new session", args: []string{"--prompt-interactive", "--continue"}, wantArgs: []string{"--prompt-interactive", "--continue", "--effort", "medium"}, wantRun: [2]string{"", "medium"}},
		{name: "prompt-interactive inline --continue is new session", args: []string{"--prompt-interactive=--continue"}, wantArgs: []string{"--prompt-interactive=--continue", "--effort", "medium"}, wantRun: [2]string{"", "medium"}},
		{name: "short -i value --resume is new session", args: []string{"-i", "--resume"}, wantArgs: []string{"-i", "--resume", "--effort", "medium"}, wantRun: [2]string{"", "medium"}},
		{name: "resume with explicit effort", args: []string{"--model", "gemini-4-neon", "--resume", "saved", "--effort", "high"}, strict: true, wantArgs: []string{"--model", "gemini-4-neon", "--resume", "saved", "--effort", "high"}, wantRun: [2]string{"gemini-4-neon", "high"}},
		{name: "new session without resume defaults to medium", args: []string{"--model", "gemini-4-neon"}, wantArgs: []string{"--model", "gemini-4-neon", "--effort", "medium"}, wantRun: [2]string{"gemini-4-neon", "medium"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, run, err := s.resolveLaunchEffort(t.Context(), "", "agy", nil, tc.args, tc.strict)
			if err != nil || !slices.Equal(got, tc.wantArgs) || run != tc.wantRun {
				t.Fatalf("args=%q run=%v err=%v; want args=%q run=%v", got, run, err, tc.wantArgs, tc.wantRun)
			}
		})
	}
}

func TestClaudeFamilyAliasPreservesPerModelLowEffort(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	writeFiles(t, home, map[string]string{
		".claude/settings.json": `{"modelSettings":{"sonnet":{"effortLevel":"low"}},"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"fixture-model","CLAUDE_CODE_MODEL_CAPABILITIES":"fixture-model=effort"}}`,
	})
	s := &Server{home: home}

	t.Run("--settings family alias preserves sonnet low", func(t *testing.T) {
		args := []string{"--settings", `{"model":"sonnet"}`}
		got, run, err := s.resolveLaunchEffort(t.Context(), "", "claude", nil, args, false)
		if err != nil || !slices.Equal(got, args) || run != [2]string{"fixture-model", ""} {
			t.Fatalf("--settings sonnet = %q run=%v err=%v; want unchanged args (inherit low)", got, run, err)
		}
	})

	t.Run("--settings family alias [1m] preserves sonnet low", func(t *testing.T) {
		args := []string{"--settings", `{"model":"sonnet[1m]"}`}
		got, run, err := s.resolveLaunchEffort(t.Context(), "", "claude", nil, args, false)
		if err != nil || !slices.Equal(got, args) || run != [2]string{"fixture-model[1m]", ""} {
			t.Fatalf("--settings sonnet[1m] = %q run=%v err=%v; want unchanged args (inherit low)", got, run, err)
		}
	})

	t.Run("launcher alias pinning family preserves sonnet low", func(t *testing.T) {
		alias, ok := parseLauncher("ccsonnet", "ANTHROPIC_DEFAULT_SONNET_MODEL=fixture-model claude --model sonnet")
		if !ok {
			t.Fatal("invalid claude alias")
		}
		alias.Runs = aliasRuns(home, &alias)
		got, run, err := s.resolveLaunchEffort(t.Context(), "", "claude", &alias, nil, false)
		if err != nil || len(got) != 0 || run != [2]string{"fixture-model", ""} {
			t.Fatalf("alias --model sonnet = %q run=%v err=%v; want unchanged args (inherit low)", got, run, err)
		}
	})

	t.Run("direct gateway model without own setting still defaults to medium", func(t *testing.T) {
		args := []string{"--model", "fixture-model"}
		got, run, err := s.resolveLaunchEffort(t.Context(), "", "claude", nil, args, false)
		want := []string{"--model", "fixture-model", "--effort", "medium"}
		if err != nil || !slices.Equal(got, want) || run != [2]string{"fixture-model", "medium"} {
			t.Fatalf("direct fixture-model = %q run=%v err=%v; want medium", got, run, err)
		}
	})

	t.Run("--settings family alias with incompatible global max emits low", func(t *testing.T) {
		homeMax := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(homeMax, ".claude"))
		writeFiles(t, homeMax, map[string]string{
			".claude/settings.json": `{"effortLevel":"max","modelSettings":{"sonnet":{"effortLevel":"low"}},"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"fixture-model","CLAUDE_CODE_MODEL_CAPABILITIES":"fixture-model=effort"}}`,
		})
		args := []string{"--settings", `{"model":"sonnet"}`}
		got, run, err := (&Server{home: homeMax}).resolveLaunchEffort(t.Context(), "", "claude", nil, args, false)
		want := []string{"--settings", `{"model":"sonnet"}`, "--effort", "low"}
		if err != nil || !slices.Equal(got, want) || run != [2]string{"fixture-model", "low"} {
			t.Fatalf("--settings sonnet with incompatible max = %q run=%v err=%v; want low", got, run, err)
		}
	})
}

func TestRouterWithoutSnapshotModelClearsOldEffortOnObservedModel(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	root := filepath.Join(sp.s.home, ".codex")
	t.Setenv("CODEX_HOME", root)
	writeFiles(t, root, map[string]string{
		"config.toml":       "",
		"models_cache.json": `{"default_model":"fixture-old","models":[{"slug":"fixture-old","is_default":true,"supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}]},{"slug":"fixture-new","supported_reasoning_levels":[{"effort":"high"}]}]}`,
	})
	fakeAgentBin(t, "codex", "exit 1")
	sp.st.Settings.RouterKind = "codex"
	sp.st.Settings.RouterModel = ""
	sp.st.Settings.RouterEffort = ""

	launchRouter(t, sp)
	pane := sp.s.herdr.paneOfName(t.Context(), routerName)
	run, ok := sp.s.herdr.Run(pane)
	if !ok || *run != [2]string{"", "medium"} {
		t.Fatalf("router pane %q run = %v; want [\"\" \"medium\"]", pane, run)
	}
	view := sp.s.superState(t.Context()).Router
	if !view.Alive || view.Model != "" || view.Effort != "medium" {
		t.Fatalf("initial router view = %+v; want alive with empty model and medium effort", view)
	}

	// Observing a model without an observed effort must NOT attach the unanchored
	// launch effort to the observed model.
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "fixture-new"}
	sp.mu.Unlock()
	view = sp.s.superState(t.Context()).Router
	if view.Model != "fixture-new" || view.Effort != "" {
		t.Fatalf("observed model without snapshot model = %+v; want fixture-new with empty effort", view)
	}

	// An explicit observed effort for the observed model is still shown.
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "fixture-new", Effort: "high"}
	sp.mu.Unlock()
	view = sp.s.superState(t.Context()).Router
	if view.Model != "fixture-new" || view.Effort != "high" {
		t.Fatalf("observed model with effort = %+v; want fixture-new high", view)
	}
}
