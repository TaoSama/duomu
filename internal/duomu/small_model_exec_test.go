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

func TestSmallModelNodeHTTPStreamPreservesContentTypeAndSniffsLegacySSE(t *testing.T) {
	const ssePayload = "data: {\"choices\":[{\"delta\":{\"content\":\"远端流式\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"预览成功\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	const jsonPayload = `{"choices":[{"message":{"content":"非流式JSON成功"}}]}`

	t.Run("remote_node_sse_preserves_content_type", func(t *testing.T) {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = w.Write([]byte(ssePayload))
		}))
		defer proxy.Close()

		sp, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		node := &Server{node: true, home: t.TempDir()}
		hub, _ := remoteNode(t, nil, node.NodeRoutes(), false)
		sp.s.herdr = hub

		var deltas []string
		reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
			proto:      smallModelProtoOpenAIChat,
			baseURL:    "http://small-model-upstream.invalid/v1",
			proxyURL:   proxy.URL,
			machine:    "mac",
			apiKey:     "sk-stream-test",
			model:      "node-mini",
			userPrompt: "preview",
			maxTokens:  128,
		}, func(delta string) error {
			deltas = append(deltas, delta)
			return nil
		})
		if err != nil {
			t.Fatalf("remote stream preview failed: %v", err)
		}
		if reply != "远端流式预览成功" {
			t.Fatalf("reply = %q, want %q", reply, "远端流式预览成功")
		}
		if strings.Join(deltas, "") != "远端流式预览成功" || len(deltas) != 2 {
			t.Fatalf("deltas = %v, want 2 chunks summing to 远端流式预览成功", deltas)
		}
	})

	t.Run("legacy_node_omits_content_type_sniffs_sse", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		legacyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != smallModelNodeHTTPPath {
				http.NotFound(w, r)
				return
			}
			// Simulate older remote node omitting content_type from JSON response.
			writeJSON(w, http.StatusOK, map[string]any{
				"status_code": http.StatusOK,
				"body":        []byte(ssePayload),
			})
		})
		hub, _ := remoteNode(t, nil, legacyHandler, false)
		sp.s.herdr = hub

		var deltas []string
		reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
			proto:      smallModelProtoOpenAIChat,
			baseURL:    "http://small-model-upstream.invalid/v1",
			machine:    "mac",
			apiKey:     "sk-stream-test",
			model:      "node-mini",
			userPrompt: "preview",
			maxTokens:  128,
		}, func(delta string) error {
			deltas = append(deltas, delta)
			return nil
		})
		if err != nil {
			t.Fatalf("legacy node SSE sniff failed: %v", err)
		}
		if reply != "远端流式预览成功" || len(deltas) != 2 {
			t.Fatalf("reply=%q deltas=%v, want 远端流式预览成功 (2 chunks)", reply, deltas)
		}
	})

	t.Run("legacy_node_json_without_content_type_parses_json", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		legacyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != smallModelNodeHTTPPath {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status_code": http.StatusOK,
				"body":        []byte(jsonPayload),
			})
		})
		hub, _ := remoteNode(t, nil, legacyHandler, false)
		sp.s.herdr = hub

		reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
			proto:      smallModelProtoOpenAIChat,
			baseURL:    "http://small-model-upstream.invalid/v1",
			machine:    "mac",
			apiKey:     "sk-stream-test",
			model:      "node-mini",
			userPrompt: "preview",
			maxTokens:  128,
		}, nil)
		if err != nil {
			t.Fatalf("legacy node JSON fallback failed: %v", err)
		}
		if reply != "非流式JSON成功" {
			t.Fatalf("reply = %q, want %q", reply, "非流式JSON成功")
		}
	})

	t.Run("remote_node_json_with_sse_parameter_not_misclassified", func(t *testing.T) {
		for _, ct := range []string{
			`application/json; profile="text/event-stream"`,
			`application/json; note="text/event-stream"`,
			`APPLICATION/JSON; charset=utf-8; hint="text/event-stream"`,
		} {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"review ok"}}]}`))
			}))
			sp, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			node := &Server{node: true, home: t.TempDir()}
			hub, _ := remoteNode(t, nil, node.NodeRoutes(), false)
			sp.s.herdr = hub

			var deltas []string
			reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
				proto:      smallModelProtoOpenAIChat,
				baseURL:    "http://small-model-upstream.invalid/v1",
				proxyURL:   proxy.URL,
				machine:    "mac",
				apiKey:     "sk-stream-test",
				model:      "node-mini",
				userPrompt: "preview",
				maxTokens:  128,
			}, func(delta string) error {
				deltas = append(deltas, delta)
				return nil
			})
			proxy.Close()
			if err != nil {
				t.Fatalf("Content-Type %q misclassified JSON as SSE: %v", ct, err)
			}
			if reply != "review ok" || strings.Join(deltas, "") != "review ok" {
				t.Fatalf("Content-Type %q: reply=%q deltas=%v, want review ok", ct, reply, deltas)
			}
		}
	})

	t.Run("remote_node_uppercase_sse_with_charset", func(t *testing.T) {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "TEXT/EVENT-STREAM; charset=utf-8")
			_, _ = w.Write([]byte(ssePayload))
		}))
		defer proxy.Close()

		sp, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		node := &Server{node: true, home: t.TempDir()}
		hub, _ := remoteNode(t, nil, node.NodeRoutes(), false)
		sp.s.herdr = hub

		reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
			proto:      smallModelProtoOpenAIChat,
			baseURL:    "http://small-model-upstream.invalid/v1",
			proxyURL:   proxy.URL,
			machine:    "mac",
			apiKey:     "sk-stream-test",
			model:      "node-mini",
			userPrompt: "preview",
			maxTokens:  128,
		}, nil)
		if err != nil || reply != "远端流式预览成功" {
			t.Fatalf("uppercase SSE failed: reply=%q err=%v", reply, err)
		}
	})

	t.Run("headerless_short_flushed_sse_streams_first_delta_without_blocking", func(t *testing.T) {
		firstDeltaSeen := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = nil // explicitly suppress Go's auto content-type sniffing
			w.WriteHeader(http.StatusOK)
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Error("ResponseWriter does not support Flusher")
				return
			}
			// Flush a short (<256B) SSE frame, then block until caller receives the first delta.
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"首帧不阻塞\"}}]}\n\n"))
			flusher.Flush()
			select {
			case <-firstDeltaSeen:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"尾帧\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			flusher.Flush()
		}))
		defer upstream.Close()

		_, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		var deltas []string
		reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
			proto:      smallModelProtoOpenAIChat,
			baseURL:    upstream.URL + "/v1",
			apiKey:     "sk-stream-test",
			model:      "node-mini",
			userPrompt: "preview",
			maxTokens:  128,
		}, func(delta string) error {
			deltas = append(deltas, delta)
			if len(deltas) == 1 {
				close(firstDeltaSeen)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("headerless flushed SSE failed: %v", err)
		}
		if reply != "首帧不阻塞尾帧" || len(deltas) != 2 {
			t.Fatalf("reply=%q deltas=%v, want 首帧不阻塞尾帧 (2 deltas)", reply, deltas)
		}
	})

	t.Run("headerless_bom_prefixed_single_frame_sse", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		bomSSE := "\xEF\xBB\xBFdata: {\"choices\":[{\"delta\":{\"content\":\"BOM单帧\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
		legacyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != smallModelNodeHTTPPath {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status_code": http.StatusOK,
				"body":        []byte(bomSSE),
			})
		})
		hub, _ := remoteNode(t, nil, legacyHandler, false)
		sp.s.herdr = hub

		reply, err := h.smallModel.callProtocolStream(context.Background(), smallModelCall{
			proto:      smallModelProtoOpenAIChat,
			baseURL:    "http://small-model-upstream.invalid/v1",
			machine:    "mac",
			apiKey:     "sk-stream-test",
			model:      "node-mini",
			userPrompt: "preview",
			maxTokens:  128,
		}, nil)
		if err != nil || reply != "BOM单帧" {
			t.Fatalf("BOM SSE failed: reply=%q err=%v", reply, err)
		}
	})
}
