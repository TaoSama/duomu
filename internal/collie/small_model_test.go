package collie

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TaoSama/collie/web"
)

func TestSmallModelExplicitProtocols(t *testing.T) {
	var mu sync.Mutex
	var seen []struct {
		method string
		path   string
		auth   string
		xKey   string
		anthV  string
		body   map[string]any
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&payload)
		}
		mu.Lock()
		seen = append(seen, struct {
			method string
			path   string
			auth   string
			xKey   string
			anthV  string
			body   map[string]any
		}{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
			xKey:   r.Header.Get("x-api-key"),
			anthV:  r.Header.Get("anthropic-version"),
			body:   payload,
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "gpt-luna-mini"},
					{"id": "gpt-fast-nano"},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": `{"match":true,"reason":"chat protocol ok"}`}},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output_text": `{"match":false,"reason":"responses protocol skip"}`,
			})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": `{"match":true,"reason":"anthropic protocol ok"}`},
				},
			})
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer ts.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)

	// 1. Model discovery (GET /v1/models)
	models, err := h.smallModel.fetchModels(context.Background(), SmallModelTestSpec{
		Protocol: smallModelProtoOpenAIChat,
		BaseURL:  ts.URL + "/v1",
		APIKey:   "sk-test-discover-123456",
	})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	if len(models) != 2 || !strings.Contains(strings.Join(models, ","), "gpt-luna-mini") {
		t.Fatalf("unexpected models: %v", models)
	}

	// 2. Test all 3 explicit protocols (zero implicit conversion)
	cases := []struct {
		name      string
		proto     string
		wantPath  string
		wantMatch bool
	}{
		{"openai-chat", smallModelProtoOpenAIChat, "/v1/chat/completions", true},
		{"openai-responses", smallModelProtoOpenAIResponses, "/v1/responses", false},
		{"anthropic-messages", smallModelProtoAnthropicMessages, "/v1/messages", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := h.smallModel.upsertProvider(SmallModelUpsert{
				Name:         tc.name,
				Protocol:     tc.proto,
				BaseURL:      ts.URL + "/v1",
				Models:       []string{"gpt-luna-mini"},
				DefaultModel: "gpt-luna-mini",
				APIKey:       "sk-proto-" + tc.name,
			})
			if err != nil {
				t.Fatalf("upsertProvider: %v", err)
			}
			// Connectivity test
			tr := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{
				ProviderID: p.ID,
				Protocol:   tc.proto,
				BaseURL:    ts.URL + "/v1",
				Model:      "gpt-luna-mini",
			})
			if !tr.OK {
				t.Fatalf("testConnection failed: %+v", tr)
			}

			// Semantic classify
			res, err := h.smallModel.classify(context.Background(), ExtWatchRule{
				ID:   "w_" + tc.name,
				Name: tc.name,
				Semantic: map[string]any{
					"provider_id":   p.ID,
					"model":         "gpt-luna-mini",
					"filter_prompt": "判断是否命中",
				},
			}, IngressEvent{
				Channel:    "larkx",
				SenderName: "Alice",
				Text:       "hello test",
			})
			if err != nil {
				t.Fatalf("classify: %v", err)
			}
			gotMatch := res.Verdict == watchActionWake
			if gotMatch != tc.wantMatch {
				t.Fatalf("verdict=%q (match=%v), want match=%v (summary=%q)", res.Verdict, gotMatch, tc.wantMatch, res.Summary)
			}

			mu.Lock()
			last := seen[len(seen)-1]
			mu.Unlock()
			if last.path != tc.wantPath {
				t.Fatalf("request path=%q, want %q", last.path, tc.wantPath)
			}
			if _, hasTemp := last.body["temperature"]; hasTemp {
				t.Fatalf("protocol %s must not send temperature parameter, got body=%v", tc.proto, last.body)
			}
			if tc.proto == smallModelProtoAnthropicMessages {
				if last.xKey != "sk-proto-"+tc.name || last.anthV == "" || last.auth != "" {
					t.Fatalf("anthropic headers mismatch: xKey=%q anthV=%q auth=%q", last.xKey, last.anthV, last.auth)
				}
			} else {
				if last.auth != "Bearer sk-proto-"+tc.name || last.xKey != "" {
					t.Fatalf("openai headers mismatch: auth=%q xKey=%q", last.auth, last.xKey)
				}
			}
		})
	}
}

func TestSmallModelSecretStorageAndRedaction(t *testing.T) {
	secret := "sk-super-secret-value-99887766"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream rejected token "+secret, http.StatusUnauthorized)
	}))
	defer ts.Close()

	sp, h, dir := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	mux := http.NewServeMux()
	s.extRoutes(mux)

	// Upsert via HTTP API
	body := `{"name":"Gateway A","protocol":"openai_chat","base_url":"` + ts.URL + `/v1","models":["gpt-luna-mini"],"default_model":"gpt-luna-mini","api_key":"` + secret + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/ext/small-model/providers", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer master")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("POST response leaked API key: %s", rec.Body.String())
	}

	// GET list never echoes secret
	reqGet := httptest.NewRequest(http.MethodGet, "/api/ext/small-model/providers", nil)
	reqGet.Header.Set("Authorization", "Bearer master")
	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", recGet.Code, recGet.Body.String())
	}
	if strings.Contains(recGet.Body.String(), secret) {
		t.Fatalf("GET response leaked API key: %s", recGet.Body.String())
	}

	// Secret file permissions must be 0600
	secPath := filepath.Join(dir, "ext", "small-model", "provider-secrets.json")
	info, err := os.Stat(secPath)
	if err != nil {
		t.Fatalf("stat secret file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret file perm=%o, want 0600", perm)
	}

	// Test connection error scrubs secret
	providers := h.smallModel.listProviders()
	if len(providers) != 1 || !providers[0].HasAPIKey {
		t.Fatalf("unexpected providers: %+v", providers)
	}
	res := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{
		ProviderID: providers[0].ID,
		Protocol:   smallModelProtoOpenAIChat,
		BaseURL:    ts.URL + "/v1",
		Model:      "gpt-luna-mini",
	})
	if res.OK {
		t.Fatalf("expected failed test connection")
	}
	if strings.Contains(res.Error, secret) {
		t.Fatalf("error message leaked secret: %s", res.Error)
	}
	if !strings.Contains(res.Error, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error message, got: %s", res.Error)
	}
}

func TestSmallModelDeleteMarksRulesUnboundAndAuth(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	enableSmallModelForTest(t, h)

	p1, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p1.example.invalid/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p2.example.invalid/v1",
		Models: []string{"m2"}, DefaultModel: "m2", APIKey: "sk-2",
	})
	if err != nil {
		t.Fatal(err)
	}

	en := true
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    "rule",
		Name:    "Watch P1",
		Enabled: &en,
		Action:  "semantic",
		Filter:  WatchFilter{Channel: "larkx", Scopes: []string{"dm"}},
		Semantic: map[string]any{
			"provider_id":   p1.ID,
			"model":         "m1",
			"filter_prompt": "match",
			"llm_prompt":    "reply",
			"reply_mode":    "approval",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.extRoutes(mux)
	s.superRoutes(mux)

	// Paired machine token must be rejected on small-model (401) and watches (403).
	mCode, _ := s.auths.newCode("machine")
	_, mToken, err := s.auths.redeem(mCode, "machine", "worker-box", "linux")
	if err != nil {
		t.Fatal(err)
	}
	bCode, _ := s.auths.newCode("browser")
	_, bToken, err := s.auths.redeem(bCode, "browser", "Chrome", "mac")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		token, method, path string
		want                int
	}{
		{mToken, http.MethodGet, "/api/ext/small-model/providers", http.StatusUnauthorized},
		{mToken, http.MethodGet, "/api/super/watches", http.StatusForbidden},
		{bToken, http.MethodGet, "/api/ext/small-model/providers", http.StatusOK},
		{bToken, http.MethodGet, "/api/super/watches", http.StatusOK},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != tc.want {
			t.Fatalf("%s %s status=%d, want %d: %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	// Delete P1 via browser token: must report affected_rules=1 and NOT switch rule to P2.
	delReq := httptest.NewRequest(http.MethodPost, "/api/ext/small-model/providers/"+p1.ID+"/delete", strings.NewReader(`{}`))
	delReq.Header.Set("Authorization", "Bearer "+bToken)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		Deleted       bool `json:"deleted"`
		AffectedRules int  `json:"affected_rules"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil {
		t.Fatal(err)
	}
	if !delResp.Deleted || delResp.AffectedRules != 1 {
		t.Fatalf("unexpected delete response: %+v", delResp)
	}

	// Rule keeps its deleted provider_id (explicit unbound) and classify fails closed.
	got, _ := sp.listWatches(true, "larkx", "rule")
	if len(got) != 1 || got[0].ID != rule.ID || parseWatchSemanticConfig(got[0].Semantic).ProviderID != p1.ID {
		t.Fatalf("rule provider_id unexpectedly changed: %+v", got)
	}
	if _, err := h.smallModel.classify(context.Background(), *got[0], IngressEvent{Channel: "larkx", Text: "hi"}); err == nil {
		t.Fatalf("expected unbound provider error, got nil")
	}
}

func TestSmallModelCheckedModelsAllowlist(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)

	var upstreamCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		writeJSON(w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"ok"}`}}},
		})
	}))
	defer ts.Close()
	h.smallModel.httpClient = ts.Client()

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "Checked Gateway",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      ts.URL + "/v1",
		Models:       []string{"checked-a", "checked-b"},
		DefaultModel: "checked-a",
		APIKey:       "sk-checked",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Creating a rule with an unchecked model MUST be rejected.
	en := true
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Reject Unchecked",
		Enabled: &en,
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id":   p.ID,
			"model":         "unchecked-x",
			"filter_prompt": "match",
			"llm_prompt":    "reply",
			"reply_mode":    watchReplyModeApproval,
		},
	}); err == nil || !strings.Contains(err.Error(), "unchecked-x") {
		t.Fatalf("expected unchecked model rejection, got err=%v", err)
	}

	// 2. Creating a rule with empty model auto-resolves to provider's checked default_model.
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Auto Default",
		Enabled: &en,
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id":   p.ID,
			"model":         "",
			"filter_prompt": "match",
			"llm_prompt":    "reply",
			"reply_mode":    watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatalf("expected empty model to resolve to default, got err=%v", err)
	}
	if gotModel := parseWatchSemanticConfig(rule.Semantic).Model; gotModel != "checked-a" {
		t.Fatalf("resolved model = %q, want checked-a", gotModel)
	}

	// 3. Updating a rule to another checked model succeeds; updating to unchecked fails.
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{
		Semantic: map[string]any{
			"provider_id":   p.ID,
			"model":         "checked-b",
			"filter_prompt": "match",
			"llm_prompt":    "reply",
			"reply_mode":    watchReplyModeApproval,
		},
	}); err != nil {
		t.Fatalf("expected checked-b update to succeed, got err=%v", err)
	}
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{
		Semantic: map[string]any{
			"provider_id":   p.ID,
			"model":         "unchecked-y",
			"filter_prompt": "match",
			"llm_prompt":    "reply",
			"reply_mode":    watchReplyModeApproval,
		},
	}); err == nil || !strings.Contains(err.Error(), "unchecked-y") {
		t.Fatalf("expected unchecked-y update rejection, got err=%v", err)
	}

	// 4. Provider later unchecks "checked-b":
	//    - runtime classify MUST fail closed with explicit error without calling upstream;
	//    - pausing (enabled=false) the stale rule still works;
	//    - re-enabling (enabled=true) while still on unchecked model is rejected.
	if _, err := h.smallModel.upsertProvider(SmallModelUpsert{
		ID:           p.ID,
		Name:         p.Name,
		Protocol:     p.Protocol,
		BaseURL:      p.BaseURL,
		Models:       []string{"checked-a"},
		DefaultModel: "checked-a",
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := sp.listWatches(true, larkxID, watchKindRule)
	if len(got) != 1 {
		t.Fatalf("expected 1 rule, got %d", len(got))
	}
	if _, err := h.smallModel.classify(context.Background(), *got[0], IngressEvent{Channel: larkxID, Text: "hi"}); err == nil || !strings.Contains(err.Error(), "checked-b") {
		t.Fatalf("expected classify to reject unchecked model checked-b, got err=%v", err)
	}
	if upstreamCalls != 0 {
		t.Fatalf("expected 0 upstream calls for unchecked model, got %d", upstreamCalls)
	}
	dis := false
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Enabled: &dis}); err != nil {
		t.Fatalf("pausing stale rule should succeed, got err=%v", err)
	}
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Enabled: &en}); err == nil || !strings.Contains(err.Error(), "checked-b") {
		t.Fatalf("re-enabling stale rule with unchecked model should fail, got err=%v", err)
	}
}

func TestSmallModelProxyRoutingAndValidation(t *testing.T) {
	// 1. Validation & normalization
	for in, want := range map[string]string{
		"":                                   "",
		"direct":                             extProxyDirect,
		" DIRECT ":                           extProxyDirect,
		"直连":                                 extProxyDirect,
		"http://127.0.0.1:7890":              "http://127.0.0.1:7890",
		"https://proxy.example.invalid:8443": "https://proxy.example.invalid:8443",
		"socks5://127.0.0.1:1080":            "socks5://127.0.0.1:1080",
		"socks5h://127.0.0.1:1080":           "socks5h://127.0.0.1:1080",
	} {
		got, err := normalizeSmallModelProxyURL(in)
		if err != nil || got != want {
			t.Fatalf("normalizeSmallModelProxyURL(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	for _, bad := range []string{"127.0.0.1:7890", "ftp://proxy.example.invalid:21", "http://", "http://:8080"} {
		if got, err := normalizeSmallModelProxyURL(bad); err == nil {
			t.Fatalf("normalizeSmallModelProxyURL(%q) = %q, want error", bad, got)
		}
	}

	// 2. Proxy server intercepts fetchModels, testConnection, and classify for an unreachable upstream host
	var mu sync.Mutex
	var proxyPaths []string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxyPaths = append(proxyPaths, r.Method+" "+r.URL.String())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": "proxied-mini"}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if _, hasTemp := payload["temperature"]; hasTemp {
				http.Error(w, "temperature not supported", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": `{"match":true,"reason":"via proxy"}`}},
				},
			})
		default:
			http.Error(w, "unexpected "+r.URL.String(), http.StatusNotFound)
		}
	}))
	defer proxySrv.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)

	// Invalid proxy_url is rejected on upsert
	if _, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "Bad Proxy", Protocol: smallModelProtoOpenAIChat,
		BaseURL: "http://small-model-upstream.invalid/v1", ProxyURL: "127.0.0.1:7890",
	}); err == nil {
		t.Fatalf("expected invalid proxy_url to be rejected")
	}

	// Upsert with proxy_url persists and returns it
	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "Proxied Gateway",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      "http://small-model-upstream.invalid/v1",
		ProxyURL:     proxySrv.URL,
		Models:       []string{"proxied-mini"},
		DefaultModel: "proxied-mini",
		APIKey:       "sk-proxy-test",
	})
	if err != nil {
		t.Fatalf("upsertProvider: %v", err)
	}
	if p.ProxyURL != proxySrv.URL {
		t.Fatalf("persisted proxy_url=%q, want %q", p.ProxyURL, proxySrv.URL)
	}

	// fetchModels with omitted ProxyURL inherits saved provider proxy
	models, err := h.smallModel.fetchModels(context.Background(), SmallModelTestSpec{ProviderID: p.ID})
	if err != nil || len(models) != 1 || models[0] != "proxied-mini" {
		t.Fatalf("fetchModels via saved proxy: models=%v err=%v", models, err)
	}

	// HTTP fetch-models with save=true preserves proxy_url
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	mux := http.NewServeMux()
	s.extRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/ext/small-model/fetch-models",
		strings.NewReader(`{"provider_id":"`+p.ID+`","save":true}`))
	req.Header.Set("Authorization", "Bearer master")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fetch-models save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got, _, ok := h.smallModel.providerWithSecret(p.ID); !ok || got.ProxyURL != proxySrv.URL {
		t.Fatalf("fetch-models save lost proxy_url: got=%q want=%q", got.ProxyURL, proxySrv.URL)
	}

	// testConnection via saved proxy succeeds (and omits temperature)
	tr := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{ProviderID: p.ID})
	if !tr.OK {
		t.Fatalf("testConnection via saved proxy failed: %+v", tr)
	}

	// classify routes through provider's proxy_url
	res, err := h.smallModel.classify(context.Background(), ExtWatchRule{
		ID: "w_proxy", Name: "Proxy Rule",
		Semantic: map[string]any{"provider_id": p.ID, "model": "proxied-mini", "filter_prompt": "match"},
	}, IngressEvent{Channel: "larkx", SenderName: "Alice", Text: "hello"})
	if err != nil || res.Verdict != watchActionWake {
		t.Fatalf("classify via proxy: res=%+v err=%v", res, err)
	}

	mu.Lock()
	gotPaths := append([]string(nil), proxyPaths...)
	mu.Unlock()
	if len(gotPaths) < 4 {
		t.Fatalf("expected >=4 requests through proxy (fetch, fetch+save, test, classify), got %v", gotPaths)
	}

	// 3. "direct" bypasses HTTP_PROXY environment variable and explicit ProxyURL override takes precedence
	directUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
		})
	}))
	defer directUpstream.Close()

	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	directVal := extProxyDirect
	trDirect := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{
		ProviderID: p.ID,
		Protocol:   smallModelProtoOpenAIChat,
		BaseURL:    directUpstream.URL + "/v1",
		ProxyURL:   &directVal,
		Model:      "proxied-mini",
	})
	if !trDirect.OK {
		t.Fatalf("testConnection with direct override should bypass HTTP_PROXY, got: %+v", trDirect)
	}

	// 4. Proxy password is scrubbed from error messages
	proxySecret := "proxy-pass-998877"
	badAuthProxy := "http://user:" + proxySecret + "@127.0.0.1:1"
	trErr := h.smallModel.testConnection(context.Background(), SmallModelTestSpec{
		Protocol: smallModelProtoOpenAIChat,
		BaseURL:  "http://small-model-upstream.invalid/v1",
		ProxyURL: &badAuthProxy,
		Model:    "proxied-mini",
	})
	if trErr.OK {
		t.Fatalf("expected connection failure for closed proxy port")
	}
	if strings.Contains(trErr.Error, proxySecret) {
		t.Fatalf("error message leaked proxy password: %s", trErr.Error)
	}
}

func TestParseSmallModelResponsesRejectsUnfinishedWithoutDetails(t *testing.T) {
	cases := map[string]string{
		"incomplete": `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output_text":"{\"keep\":tr"}`,
		"failed":     `{"status":"failed","output_text":"partial"}`,
		"refusal":    `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"partial"},{"type":"refusal","refusal":"no"}]}]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if reply, err := parseSmallModelResponses([]byte(raw), nil); err == nil {
				t.Fatalf("reply = %q, want error", reply)
			}
		})
	}
}

// A bare-host base URL must reach the same /v1 prefix for calls as for the model list,
// otherwise a provider whose models fetch fine answers every call with 404.
func TestSmallModelEndpointURLBareHostUsesV1(t *testing.T) {
	cases := []struct{ base, proto, want string }{
		{"http://gw.example:8317", smallModelProtoOpenAIChat, "http://gw.example:8317/v1/chat/completions"},
		{"http://gw.example:8317/", smallModelProtoOpenAIResponses, "http://gw.example:8317/v1/responses"},
		{"https://api.example.invalid", smallModelProtoAnthropicMessages, "https://api.example.invalid/v1/messages"},
		{"http://gw.example:8317/v1", smallModelProtoOpenAIChat, "http://gw.example:8317/v1/chat/completions"},
		{"http://gw.example/api/v3", smallModelProtoOpenAIChat, "http://gw.example/api/v3/chat/completions"},
		{"http://gw.example/v1/chat/completions", smallModelProtoOpenAIChat, "http://gw.example/v1/chat/completions"},
	}
	for _, c := range cases {
		got, err := smallModelEndpointURL(c.base, c.proto)
		if err != nil || got != c.want {
			t.Errorf("smallModelEndpointURL(%q, %q) = %q, %v; want %q", c.base, c.proto, got, err, c.want)
		}
		models, err := smallModelModelsURL(c.base)
		if err != nil || !strings.HasPrefix(got, strings.TrimSuffix(models, "/models")) {
			t.Errorf("call %q and models %q disagree on prefix for base %q", got, models, c.base)
		}
	}
}
