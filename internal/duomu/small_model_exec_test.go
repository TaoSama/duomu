package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func setSmallModelTestRuntime(h *extHost, id, machine string, enabled, chosen bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sets[id] = ExtSetting{ID: id, Enabled: enabled, Chosen: chosen, Machine: machine}
}

func TestSmallModelMachineSelection(t *testing.T) {
	_, h, _ := newExtTestHub(t)

	if got := h.smallModel.defaultMachine(); got != "" {
		t.Fatalf("default without a chosen Feishu runtime = %q, want hub", got)
	}
	setSmallModelTestRuntime(h, larkBotID, "bot-box", true, true)
	if got := h.smallModel.defaultMachine(); got != "bot-box" {
		t.Fatalf("bot fallback default = %q, want bot-box", got)
	}
	setSmallModelTestRuntime(h, larkxID, "node-a", true, true)
	if got := h.smallModel.defaultMachine(); got != "node-a" {
		t.Fatalf("default = %q, want explicitly selected larkx machine", got)
	}
	if got := h.smallModel.sourceMachine(larkxID); got != "node-a" {
		t.Fatalf("source machine = %q, want node-a", got)
	}
	if got := h.smallModel.sourceMachine(larkBotID); got != "bot-box" {
		t.Fatalf("bot source machine = %q, want bot-box", got)
	}
	if got := h.smallModel.sourceMachine("other"); got != "" {
		t.Fatalf("unrelated source machine = %q, want hub", got)
	}

	hub := ""
	if got := h.smallModel.specMachine(SmallModelTestSpec{Machine: &hub}); got != "" {
		t.Fatalf("explicit hub override = %q, want hub", got)
	}
	if got := h.smallModel.specMachine(SmallModelTestSpec{}); got != "node-a" {
		t.Fatalf("omitted machine default = %q, want node-a", got)
	}

	setSmallModelTestRuntime(h, larkxID, "router-box", true, false)
	if got := h.smallModel.sourceMachine(larkxID); got != "" {
		t.Fatalf("implicit runtime must not change model route, got %q", got)
	}
	if got := h.smallModel.defaultMachine(); got != "bot-box" {
		t.Fatalf("implicit larkx must fall through to chosen bot runtime, got %q", got)
	}
	setSmallModelTestRuntime(h, larkxID, "", true, true)
	if got := h.smallModel.defaultMachine(); got != "" {
		t.Fatalf("explicit hub choice must be authoritative, got %q", got)
	}
}

func TestSmallModelNodeHTTPExecution(t *testing.T) {
	secret := "sk-node-execution-secret"
	var mu sync.Mutex
	var requests []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.String())
		mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
			t.Errorf("Authorization = %q, want saved key forwarded to the intended upstream", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "node-mini"}}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{
				"content": `{"match":true,"reason":"through selected node"}`,
			}}}})
		default:
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	}))
	defer proxy.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	node := &Server{node: true, home: t.TempDir()}
	hub, _ := remoteNode(t, nil, node.NodeRoutes(), false)
	sp.s.herdr = hub

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "Node provider", Protocol: smallModelProtoOpenAIChat,
		BaseURL: "http://small-model-upstream.invalid/v1", ProxyURL: proxy.URL,
		Models: []string{"node-mini"}, DefaultModel: "node-mini", APIKey: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	machine := "mac"
	models, err := h.smallModel.fetchModels(context.Background(), SmallModelTestSpec{ProviderID: p.ID, Machine: &machine})
	if err != nil || len(models) != 1 || models[0] != "node-mini" {
		t.Fatalf("node fetchModels: models=%v err=%v", models, err)
	}
	tested := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{ProviderID: p.ID, Machine: &machine})
	if !tested.OK {
		t.Fatalf("node testConnection: %+v", tested)
	}
	setSmallModelTestRuntime(h, larkxID, machine, true, true)
	result, err := h.smallModel.classify(context.Background(), ExtWatchRule{
		ID: "w_node", Name: "node rule", Semantic: map[string]any{
			"provider_id": p.ID, "model": "node-mini", "filter_prompt": "match",
		},
	}, IngressEvent{Channel: larkxID, Text: "hello"})
	if err != nil || result.Verdict != watchActionWake {
		t.Fatalf("node classify: result=%+v err=%v", result, err)
	}

	mu.Lock()
	count := len(requests)
	mu.Unlock()
	if count != 3 {
		t.Fatalf("requests through node proxy = %d, want fetch/test/classify = 3: %v", count, requests)
	}
	saved, _, ok := h.smallModel.providerWithSecret(p.ID)
	if !ok || saved.ProxyURL != proxy.URL {
		t.Fatalf("saved proxy changed: %+v", saved)
	}

	rec := httptest.NewRecorder()
	sp.s.smallModelList(rec, httptest.NewRequest(http.MethodGet, "/api/ext/small-model/providers", nil))
	var listed struct {
		DefaultMachine string           `json:"default_machine"`
		Machines       []map[string]any `json:"machines"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if listed.DefaultMachine != machine || len(listed.Machines) != 2 {
		t.Fatalf("provider list routing metadata: default=%q machines=%+v", listed.DefaultMachine, listed.Machines)
	}
	for _, item := range listed.Machines {
		if _, exists := item["home"]; exists {
			t.Fatalf("machine picker response must not expose the node home directory: %+v", item)
		}
	}
	if got := listed.Machines[1]["id"]; got != machine {
		t.Fatalf("remote machine id = %v, want %q", got, machine)
	}
}

func TestSmallModelNodeDoesNotFallBackAndScrubsErrors(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	hub, _ := remoteNode(t, nil, http.NotFoundHandler(), false)
	sp.s.herdr = hub
	machine := "mac"
	direct := extProxyDirect
	_, err := h.smallModel.fetchModels(context.Background(), SmallModelTestSpec{
		Protocol: smallModelProtoOpenAIChat, BaseURL: "http://upstream.invalid/v1",
		ProxyURL: &direct, Machine: &machine,
	})
	if err == nil || !strings.Contains(err.Error(), "版本过旧") {
		t.Fatalf("old node error = %v, want explicit upgrade error without hub fallback", err)
	}

	node := &Server{node: true, home: t.TempDir()}
	hub, _ = remoteNode(t, nil, node.NodeRoutes(), false)
	sp.s.herdr = hub
	apiKey := "sk-node-secret-never-log"
	proxyPassword := "proxy-secret-never-log"
	proxyWithPassword := "http://user:" + proxyPassword + "@127.0.0.1:1"
	result := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{
		Protocol: smallModelProtoOpenAIChat, BaseURL: "http://upstream.invalid/v1",
		ProxyURL: &proxyWithPassword, Machine: &machine, Model: "node-mini", APIKey: apiKey,
	})
	if result.OK || result.Error == "" {
		t.Fatalf("closed node proxy should fail: %+v", result)
	}
	if strings.Contains(result.Error, apiKey) || strings.Contains(result.Error, proxyPassword) {
		t.Fatalf("node error leaked credentials: %s", result.Error)
	}
}
