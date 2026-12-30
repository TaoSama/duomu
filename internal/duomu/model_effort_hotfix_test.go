package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const codexDiskLevelsFixture = `{"models":[{
	"slug": "gpt-6.2-sol",
	"display_name": "GPT-6.2 Sol",
	"default_reasoning_level": "medium",
	"supported_reasoning_levels": [
		{"effort": "low", "description": "Lower reasoning effort"},
		{"effort": "medium", "description": "Balanced reasoning effort"},
		{"effort": "high", "description": "Higher reasoning effort"},
		{"effort": "xhigh", "description": "Very high reasoning effort"},
		{"effort": "max", "description": "Maximum reasoning effort"}
	]
}]}`

func TestCodexModelDiskLevelsFallbackWhenAppServerUnavailable(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "persistent")
	writeFiles(t, node.codexHome(), map[string]string{"models_cache.json": codexDiskLevelsFixture})
	fakeAgentBin(t, "codex", "exit 1")

	info := node.localModelsForLaunch(t.Context(), "codex")
	model := findModel(info.Models, "gpt-6.2-sol")
	if info.Stale || model.DefaultEffort != "medium" || !slices.Equal(model.Efforts, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("launch disk catalog = %+v, model = %+v", info, model)
	}

	probedInfo := &ModelInfo{Kind: "codex"}
	if !node.codexModels(t.Context(), probedInfo) || findModel(probedInfo.Models, model.ID).DefaultEffort != "medium" {
		t.Fatalf("failed app-server probe did not retain the complete disk catalog: %+v", probedInfo)
	}
}

func TestCodexLaunchAndPickerShareAuthoritativeAppServerEnum(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "")
	// Stale disk cache claims medium is supported, while live app-server only allows [low, high].
	writeFiles(t, node.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"gpt-6.2-sol","defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"}]}]}}'`)

	rec := httptest.NewRecorder()
	node.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/models returned %d %s", rec.Code, rec.Body)
	}
	var picker ModelInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &picker); err != nil {
		t.Fatal(err)
	}
	if got := findModel(picker.Models, "gpt-6.2-sol").Efforts; !slices.Equal(got, []string{"low", "high"}) {
		t.Fatalf("picker efforts = %v; want [low high]", got)
	}

	got, run, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "gpt-6.2-sol"}, false)
	wantArgs := []string{"-m", "gpt-6.2-sol", "-c", `model_reasoning_effort="high"`}
	if err != nil || !slices.Equal(got, wantArgs) || run != [2]string{"gpt-6.2-sol", "high"} {
		t.Fatalf("launch with app-server [low,high] vs stale disk [low,medium,high] = %q run=%v err=%v; want high", got, run, err)
	}
}

func TestCodexModelDiskLevelsTakePrecedence(t *testing.T) {
	models := parseCodexEffortCatalog([]byte(`{"models":[
		{"slug":"both","default_reasoning_level":"high","supported_reasoning_levels":[{"effort":"high"}],
		 "default_reasoning_effort":"low","supported_reasoning_efforts":[{"effort":"low"}]},
		{"slug":"legacy","default_reasoning_effort":"low","supported_reasoning_efforts":[{"effort":"low"}]}
	]}`))
	for _, tc := range []struct{ id, effort string }{{"both", "high"}, {"legacy", "low"}} {
		model := findModel(models, tc.id)
		if model.DefaultEffort != tc.effort || !slices.Equal(model.Efforts, []string{tc.effort}) {
			t.Errorf("disk entry %q = %+v", tc.id, model)
		}
	}
}

func TestCodexModelIncompleteProbeRemainsStaleThroughHub(t *testing.T) {
	node := &Server{home: t.TempDir(), node: true}
	writeCodexEffortFixture(t, node.home, "persistent")
	writeFiles(t, node.codexHome(), map[string]string{"models_cache.json": `{"models":[{"slug":"test-model"}]}`})
	fakeAgentBin(t, "codex", "exit 1")
	h, machine := remoteNode(t, newFakeHerdr(t), http.HandlerFunc(node.listModels), true)
	hub := &Server{herdr: h}

	info := hub.modelsOn(t.Context(), machine.ID, "codex")
	if !info.Stale || info.DefaultEffort != "persistent" || findModel(info.Models, "test-model").ID == "" {
		t.Fatalf("hub must receive the incomplete catalog marked stale: %+v", info)
	}
	nodeInfo := node.models.last("codex")
	if nodeInfo == nil || !nodeInfo.Stale {
		t.Fatalf("node probe cache must be stale: %+v", nodeInfo)
	}

	// Simulate the short retry window elapsing, without waiting for the
	// fresh-catalog TTL. A recovered probe must fill the missing levels.
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"test-model","defaultReasoningEffort":"high","supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}}'`)
	for _, entry := range []struct {
		cache *modelCache
		key   string
	}{{&node.models, "codex"}, {&hub.models, nodeModelKey(machine.ID, "codex")}} {
		entry.cache.Lock()
		entry.cache.entries[entry.key].tried = time.Now().Add(-modelLookupBackoff)
		entry.cache.Unlock()
	}
	info = hub.modelsOn(t.Context(), machine.ID, "codex")
	model := findModel(info.Models, "test-model")
	if info.Stale || model.DefaultEffort != "high" || !slices.Equal(model.Efforts, []string{"high"}) {
		t.Fatalf("hub did not pick up the recovered catalog: %+v, model %+v", info, model)
	}
}

func TestCodexModelLaunchEnrichesIncompleteDiskCatalog(t *testing.T) {
	node := &Server{home: t.TempDir(), node: true}
	writeCodexEffortFixture(t, node.home, "persistent")
	writeFiles(t, node.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol"},{"slug":"gpt-6.3-astra"}]}`,
	})
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"gpt-6.2-sol","defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"},{"reasoningEffort":"max"},{"reasoningEffort":"ultra"}]}]}}'`)

	h, machine := remoteNode(t, newFakeHerdr(t), http.HandlerFunc(node.listModels), true)
	s := &Server{herdr: h}
	alias, ok := parseLauncher("codex62", "codex -m gpt-6.2-sol")
	if !ok {
		t.Fatal("invalid test alias")
	}
	// Let the cold launch discover abilities on the node, without a selector
	// request priming its catalog. Even when the upstream catalog declares
	// "low" as its default, omitting effort must resolve to "medium" while
	// still preserving explicit choices.
	assertCodexAliasEffort(t, s, machine.ID, &alias, nil, "medium")
	assertCodexAliasEffort(t, s, machine.ID, &alias, []string{"-c", `model_reasoning_effort="low"`}, "low")
	assertCodexAliasEffort(t, s, machine.ID, &alias, []string{"--profile", "tuned"}, "")

	req := httptest.NewRequest(http.MethodGet, "/api/models?kind=codex&machine="+machine.ID, nil)
	resp := httptest.NewRecorder()
	s.routed(s.listModels)(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("selector returned %d %s", resp.Code, resp.Body)
	}
	info := s.modelsOn(t.Context(), machine.ID, "codex")
	model := findModel(info.Models, "gpt-6.2-sol")
	if model.DefaultEffort != "low" || !slices.Equal(model.Efforts, []string{"low", "medium", "high", "xhigh", "max", "ultra"}) {
		t.Fatalf("launch catalog did not gain the app-server entry: %+v", model)
	}
	if model := findModel(info.Models, "gpt-6.3-astra"); model.ID == "" || len(model.Efforts) != 0 {
		t.Fatalf("custom disk model was lost or gained fabricated capabilities: %+v", model)
	}
}

// Exercise the same routed launcher used by the browser, including the
// command written to the remote shell and the agent's recorded run.
func TestRemoteAgentLaunchOverridesIncompatibleCodexAliasEffort(t *testing.T) {
	f := newFakeHerdr(t)
	f.onCreate = func(p *fakePane) {
		p.screen = "% "
		p.onKeys = func(keys []string) {
			if keys[0] == "enter" && len(p.writes) > 0 {
				p.kind = "codex"
			}
		}
	}
	node := newRouterTestSuper(t, f).s
	node.node = true
	writeCodexEffortFixture(t, node.home, "persistent")
	writeFiles(t, node.codexHome(), map[string]string{
		"models_cache.json": codexDiskLevelsFixture,
	})
	fakeAgentBin(t, "codex", "exit 1")
	// A launch waits only briefly for this probe. Finish it here, so a slow
	// computer does not launch without a catalog.
	if _, err := node.models.get(t.Context(), "codex", false, node.modelProbe("codex")); err != nil {
		t.Fatal(err)
	}
	alias, ok := parseLauncher("codex62", "codex -m gpt-6.2-sol")
	if !ok {
		t.Fatal("invalid test alias")
	}
	node.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)

	h, machine := remoteNode(t, f, node.NodeRoutes(), true)
	hub := &Server{herdr: h}
	body := `{"machine":"` + machine.ID + `","kind":"codex","name":"test-effort","alias":"codex62","cwd":` +
		strconv.Quote(node.home) + `,"require_cwd":true}`
	resp := httptest.NewRecorder()
	hub.routed(hub.launchAgent)(resp, httptest.NewRequest(http.MethodPost, "/api/agents", strings.NewReader(body)))
	if resp.Code != http.StatusOK {
		t.Fatalf("launch returned %d %s", resp.Code, resp.Body)
	}
	var launch struct {
		PaneID string `json:"pane_id"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &launch); err != nil {
		t.Fatal(err)
	}
	id, _ := split(launch.PaneID)
	f.mu.Lock()
	writes := strings.Join(f.panes[id].writes, "\n")
	f.mu.Unlock()
	run, ok := node.herdr.Run(id)
	if !ok || *run != [2]string{"gpt-6.2-sol", "medium"} || !strings.Contains(writes, `model_reasoning_effort="medium"`) {
		t.Fatalf("alias launched with run %v and command %q", run, writes)
	}
}

func TestCodexAliasEffortPreservesUnknownRemoteCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, model, global, want string
		args                      []string
		unavailable, timeout      bool
	}{
		{name: "empty enum", model: "gpt-6.2-sol", global: "persistent"},
		{name: "probe failed", model: "gpt-6.2-sol", unavailable: true},
		{name: "probe timeout", model: "gpt-6.2-sol", timeout: true},
		{name: "explicit profile on probe failure", model: "gpt-6.2-sol", args: []string{"--profile", "tuned"}, unavailable: true},
		{name: "compatible global", model: "gpt-6.2-sol", global: "high"},
		{name: "no global", model: "gpt-6.2-sol"},
		{name: "explicit effort", model: "gpt-6.2-sol", global: "persistent", args: []string{"-c", `model_reasoning_effort="max"`}, want: "max"},
		{name: "custom model", model: "gpt-6.3-astra", global: "persistent"},
		{name: "custom model on probe failure", model: "gpt-6.3-astra", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.timeout {
					<-r.Context().Done()
					return
				}
				if tc.unavailable {
					http.Error(w, "model probe unavailable", http.StatusServiceUnavailable)
					return
				}
				writeJSON(w, http.StatusOK, ModelInfo{Kind: "codex", Default: "gpt-6.3-astra", DefaultEffort: tc.global, Models: []ModelOpt{{ID: tc.model}}})
			})
			h, machine := remoteNode(t, newFakeHerdr(t), api, true)
			alias, ok := parseLauncher("local-codex", "codex -m "+tc.model)
			if !ok {
				t.Fatal("invalid test alias")
			}
			assertCodexAliasEffort(t, &Server{herdr: h}, machine.ID, &alias, tc.args, tc.want)
		})
	}
}

func assertCodexAliasEffort(t *testing.T, s *Server, machine string, alias *LauncherAlias, args []string, want string) {
	t.Helper()
	got, run, err := s.resolveLaunchEffort(t.Context(), machine, "codex", alias, args, true)
	wantArgs := args
	if _, effort := launchFlags("codex", args); want != "" && effort == "" {
		wantArgs = append(slices.Clone(args), "-c", "model_reasoning_effort="+strconv.Quote(want))
	}
	if err != nil || run != [2]string{alias.Model, want} || !slices.Equal(got, wantArgs) {
		t.Fatalf("alias args = %q, run = %q, err = %v; want args %q, effort %q", got, run, err, wantArgs, want)
	}
}

func TestCodexColdStartTimeoutDoesNotInjectUnconfirmedDiskMedium(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "")
	writeFiles(t, node.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
sleep 0.6
printf '%s\n' '{"id":2,"result":{"data":[{"model":"gpt-6.2-sol","defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"}]}]}}'`)

	coldArgs, coldRun, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "gpt-6.2-sol"}, false)
	if err != nil || !slices.Equal(coldArgs, []string{"-m", "gpt-6.2-sol"}) || coldRun != [2]string{"gpt-6.2-sol", ""} {
		t.Fatalf("cold timeout launch = %q run=%v err=%v; must not inject unconfirmed disk medium", coldArgs, coldRun, err)
	}

	rec := httptest.NewRecorder()
	node.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/models returned %d %s", rec.Code, rec.Body)
	}
	var picker ModelInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &picker); err != nil {
		t.Fatal(err)
	}
	if got := findModel(picker.Models, "gpt-6.2-sol").Efforts; !slices.Equal(got, []string{"low", "high"}) {
		t.Fatalf("picker efforts = %v; want [low high]", got)
	}

	warmArgs, warmRun, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "gpt-6.2-sol"}, false)
	wantWarm := []string{"-m", "gpt-6.2-sol", "-c", `model_reasoning_effort="high"`}
	if err != nil || !slices.Equal(warmArgs, wantWarm) || warmRun != [2]string{"gpt-6.2-sol", "high"} {
		t.Fatalf("warm launch = %q run=%v err=%v; want high", warmArgs, warmRun, err)
	}
}

func TestCodexExplicitEmptyAppServerEffortsOverridesDisk(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "")
	writeFiles(t, node.codexHome(), map[string]string{
		"models_cache.json": `{"models":[{"slug":"gpt-6.2-sol","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"gpt-6.2-sol","supportedReasoningEfforts":[]}]}}'`)

	rec := httptest.NewRecorder()
	node.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/models returned %d %s", rec.Code, rec.Body)
	}
	var picker ModelInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &picker); err != nil {
		t.Fatal(err)
	}
	if got := findModel(picker.Models, "gpt-6.2-sol").Efforts; got == nil || len(got) != 0 {
		t.Fatalf("picker efforts = %#v; want non-nil empty []", got)
	}

	got, run, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "gpt-6.2-sol"}, false)
	if err != nil || !slices.Equal(got, []string{"-m", "gpt-6.2-sol"}) || run != [2]string{"gpt-6.2-sol", ""} {
		t.Fatalf("launch with explicit empty app-server enum = %q run=%v err=%v; must not inject disk medium", got, run, err)
	}
}

func TestCodexRemovingConfigModelUsesCatalogDefaultNotStaleConfig(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "")
	writeFiles(t, node.codexHome(), map[string]string{
		"config.toml":       "model = \"prior-model\"\n",
		"models_cache.json": `{"models":[]}`,
	})
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"prior-model","supportedReasoningEfforts":[{"reasoningEffort":"medium"}]},{"model":"agent-default","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}}'`)

	rec := httptest.NewRecorder()
	node.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/models returned %d %s", rec.Code, rec.Body)
	}

	// Remove model from config.toml after cache is primed.
	writeFiles(t, node.codexHome(), map[string]string{
		"config.toml": "",
	})
	got, run, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, nil, false)
	want := []string{"-c", `model_reasoning_effort="high"`}
	if err != nil || !slices.Equal(got, want) || run != [2]string{"", "high"} {
		t.Fatalf("launch after removing config model = %q run=%v err=%v; want high for agent-default", got, run, err)
	}
}

func TestCodexExpiredCacheForOtherModelDoesNotTrustDiskOnlyModel(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "")
	writeFiles(t, node.codexHome(), map[string]string{
		"config.toml":       "",
		"models_cache.json": `{"models":[{"slug":"disk-only","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	// First app-server probe only knows old-active (not disk-only).
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
printf '%s\n' '{"id":2,"result":{"data":[{"model":"old-active","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}}'`)

	rec := httptest.NewRecorder()
	node.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("prime GET /api/models returned %d %s", rec.Code, rec.Body)
	}

	// Expire both TTL and backoff so launch starts a live 600ms refresh that will
	// report disk-only as high-only (not medium) after the 350ms launch wait.
	node.models.Lock()
	node.models.entries["codex"].at = time.Now().Add(-2 * modelCacheTTL)
	node.models.entries["codex"].tried = time.Now().Add(-2 * modelCacheTTL)
	node.models.Unlock()
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
sleep 0.6
printf '%s\n' '{"id":2,"result":{"data":[{"model":"old-active","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"high"}]},{"model":"disk-only","supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}}'`)

	// During the 350ms refresh timeout, disk-only is NOT in the prior confirmed
	// cache and must NOT inject unconfirmed disk medium.
	refreshArgs, refreshRun, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "disk-only"}, false)
	if err != nil || !slices.Equal(refreshArgs, []string{"-m", "disk-only"}) || refreshRun != [2]string{"disk-only", ""} {
		t.Fatalf("refreshing disk-only launch = %q run=%v err=%v; must not inject unconfirmed disk medium", refreshArgs, refreshRun, err)
	}

	// Wait for the background refresh to finish via the picker endpoint.
	rec2 := httptest.NewRecorder()
	node.listModels(rec2, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("refreshed GET /api/models returned %d %s", rec2.Code, rec2.Body)
	}

	// Once refreshed, authoritative [high] is confirmed and launch emits high.
	warmArgs, warmRun, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "disk-only"}, false)
	wantWarm := []string{"-m", "disk-only", "-c", `model_reasoning_effort="high"`}
	if err != nil || !slices.Equal(warmArgs, wantWarm) || warmRun != [2]string{"disk-only", "high"} {
		t.Fatalf("post-refresh disk-only launch = %q run=%v err=%v; want high", warmArgs, warmRun, err)
	}
}

func TestCodexExpiredDiskFallbackIsNotTreatedAsConfirmedProbe(t *testing.T) {
	node := &Server{home: t.TempDir()}
	writeCodexEffortFixture(t, node.home, "")
	writeFiles(t, node.codexHome(), map[string]string{
		"config.toml":       "",
		"models_cache.json": `{"models":[{"slug":"disk-only","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"medium"},{"effort":"high"}]}]}`,
	})
	// Prime the cache while app-server fails so the cache entry comes from disk fallback.
	fakeAgentBin(t, "codex", "exit 1")
	rec := httptest.NewRecorder()
	node.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("prime GET /api/models returned %d %s", rec.Code, rec.Body)
	}

	// Expire both TTL and backoff, then replace app-server with a slow 1s
	// authoritative probe returning high-only for disk-only.
	node.models.Lock()
	node.models.entries["codex"].at = time.Now().Add(-2 * modelCacheTTL)
	node.models.entries["codex"].tried = time.Now().Add(-2 * modelCacheTTL)
	node.models.Unlock()
	fakeAgentBin(t, "codex", `read -r first
printf '%s\n' '{"id":1,"result":{}}'
read -r initialized
read -r request
sleep 1.0
printf '%s\n' '{"id":2,"result":{"data":[{"model":"disk-only","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}}'`)

	// During the 350ms refresh wait, the prior cache came only from disk fallback
	// (never app-server) and must NOT clear Unconfirmed or inject medium.
	refreshArgs, refreshRun, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "disk-only"}, false)
	if err != nil || !slices.Equal(refreshArgs, []string{"-m", "disk-only"}) || refreshRun != [2]string{"disk-only", ""} {
		t.Fatalf("refreshing after disk fallback = %q run=%v err=%v; must not inject unconfirmed disk medium", refreshArgs, refreshRun, err)
	}
	info := node.localModelsForLaunch(t.Context(), "codex")
	if !info.Stale || info.Cached || !findModel(info.Models, "disk-only").Unconfirmed {
		t.Fatalf("launch catalog during refresh after disk fallback = %+v (disk-only=%+v); want stale, not cached, unconfirmed", info, findModel(info.Models, "disk-only"))
	}

	// Wait for the authoritative app-server refresh to complete via picker.
	rec2 := httptest.NewRecorder()
	node.listModels(rec2, httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("refreshed GET /api/models returned %d %s", rec2.Code, rec2.Body)
	}

	// Once confirmed by app-server, launch injects authoritative high.
	warmArgs, warmRun, err := node.resolveLaunchEffort(t.Context(), "", "codex", nil, []string{"-m", "disk-only"}, false)
	wantWarm := []string{"-m", "disk-only", "-c", `model_reasoning_effort="high"`}
	if err != nil || !slices.Equal(warmArgs, wantWarm) || warmRun != [2]string{"disk-only", "high"} {
		t.Fatalf("post-refresh disk-only launch = %q run=%v err=%v; want high", warmArgs, warmRun, err)
	}
}
