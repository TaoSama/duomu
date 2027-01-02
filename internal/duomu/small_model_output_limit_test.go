package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func capturedOutputLimit(body map[string]any, proto string) int {
	key := "max_tokens"
	if proto == smallModelProtoOpenAIResponses {
		key = "max_output_tokens"
	}
	v, _ := body[key].(float64)
	return int(v)
}

func okReplyForProto(proto, text string) map[string]any {
	switch proto {
	case smallModelProtoOpenAIResponses:
		return map[string]any{"status": "completed", "output_text": text}
	case smallModelProtoAnthropicMessages:
		return map[string]any{
			"stop_reason": "end_turn",
			"content":     []map[string]string{{"type": "text", "text": text}},
		}
	default:
		return map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": text},
			}},
		}
	}
}

func TestSmallModelOutputLimitLeavesThinkingHeadroomAcrossCallers(t *testing.T) {
	protocols := []string{
		smallModelProtoOpenAIChat,
		smallModelProtoOpenAIResponses,
		smallModelProtoAnthropicMessages,
	}

	for _, proto := range protocols {
		t.Run(proto, func(t *testing.T) {
			var mu sync.Mutex
			var limits []int
			var replyText atomic.Value
			replyText.Store(`{"match":true,"reason":"ok"}`)

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				limits = append(limits, capturedOutputLimit(body, proto))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(okReplyForProto(proto, replyText.Load().(string)))
			}))
			defer ts.Close()

			sp, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			p, err := sm.upsertProvider(SmallModelUpsert{
				Name:         "Primary-" + proto,
				Protocol:     proto,
				BaseURL:      ts.URL + "/v1",
				Models:       []string{"think-mini", "think-backup"},
				DefaultModel: "think-mini",
				APIKey:       "sk-test-limit",
			})
			if err != nil {
				t.Fatalf("upsertProvider: %v", err)
			}

			takeLastLimit := func(label string) int {
				t.Helper()
				mu.Lock()
				defer mu.Unlock()
				if len(limits) == 0 {
					t.Fatalf("%s: no upstream request captured", label)
				}
				got := limits[len(limits)-1]
				limits = limits[:0]
				return got
			}

			// 1. Connectivity test.
			replyText.Store("OK")
			if tr := sm.testConnection(context.Background(), SmallModelTestSpec{ProviderID: p.ID}); !tr.OK {
				t.Fatalf("testConnection failed: %+v", tr)
			}
			if got := takeLastLimit("testConnection"); got != smallModelDefaultMaxTokens {
				t.Errorf("testConnection limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}

			// 2. Protocol fallback when maxTokens == 0 (non-streaming and streaming).
			if _, err := sm.callProtocol(context.Background(), smallModelCall{
				proto: proto, baseURL: p.BaseURL, apiKey: "sk-test-limit", model: "think-mini",
				sysPrompt: "s", userPrompt: "u", maxTokens: 0,
			}); err != nil {
				t.Fatalf("callProtocol fallback: %v", err)
			}
			if got := takeLastLimit("callProtocol fallback"); got != smallModelDefaultMaxTokens {
				t.Errorf("callProtocol fallback limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}
			if _, err := sm.callProtocolStream(context.Background(), smallModelCall{
				proto: proto, baseURL: p.BaseURL, apiKey: "sk-test-limit", model: "think-mini",
				sysPrompt: "s", userPrompt: "u", maxTokens: 0,
			}, nil); err != nil {
				t.Fatalf("callProtocolStream fallback: %v", err)
			}
			if got := takeLastLimit("callProtocolStream fallback"); got != smallModelDefaultMaxTokens {
				t.Errorf("callProtocolStream fallback limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}

			// 3. Single-provider message filter classify.
			replyText.Store(`{"match":true,"reason":"matched"}`)
			rule := ExtWatchRule{
				ID:   "rule-limit",
				Name: "Filter",
				Semantic: map[string]any{
					"provider_id":   p.ID,
					"model":         "think-mini",
					"filter_prompt": "match synthetic alerts",
				},
			}
			if _, err := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "synthetic message",
			}); err != nil {
				t.Fatalf("single classify: %v", err)
			}
			if got := takeLastLimit("classify single"); got != smallModelDefaultMaxTokens {
				t.Errorf("classify single limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}

			// 4. Enable failover to cover failover text classify, multimodal classify, and slot probe.
			if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
				Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
				Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p.ID, Model: "think-backup"}},
			}); err != nil {
				t.Fatalf("saveFailoverPolicy: %v", err)
			}

			replyText.Store("OK")
			probes, err := sm.probeFailoverChain(context.Background(), nil, nil)
			if err != nil || len(probes) != 1 || probes[0].Status != "healthy" {
				t.Fatalf("probeFailoverChain: err=%v probes=%+v", err, probes)
			}
			if got := takeLastLimit("probeFailoverChain"); got != smallModelDefaultMaxTokens {
				t.Errorf("probeFailoverChain limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}

			replyText.Store(`{"match":false,"reason":"noise"}`)
			if _, err := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "synthetic failover text",
			}); err != nil {
				t.Fatalf("failover text classify: %v", err)
			}
			if got := takeLastLimit("classify failover text"); got != smallModelDefaultMaxTokens {
				t.Errorf("classify failover text limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}

			imgPath := writeR2TestPNG(t)
			if _, err := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1",
				Text: "synthetic multimodal", Images: []string{imgPath},
			}); err != nil {
				t.Fatalf("failover multimodal classify: %v", err)
			}
			if got := takeLastLimit("classify failover multimodal"); got != smallModelDefaultMaxTokens {
				t.Errorf("classify failover multimodal limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}

			// 5. Prompt button AI suggestion refinement.
			replyText.Store(`{"label":"翻译","icon":"languages","tone":"language","mode":"preview","mounts":{"message":true},"prompt":"翻译成中文"}`)
			base := PromptButtonConfig{ID: "pb_1", Label: "Base", Prompt: "base", Enabled: true}
			if _, ok := sp.s.refinePromptButtonSuggestionWithAI(context.Background(), "翻译选中内容", base); !ok {
				t.Fatalf("refinePromptButtonSuggestionWithAI returned ok=false")
			}
			if got := takeLastLimit("refinePromptButtonSuggestionWithAI"); got != smallModelDefaultMaxTokens {
				t.Errorf("refinePromptButtonSuggestionWithAI limit = %d, want %d", got, smallModelDefaultMaxTokens)
			}
		})
	}
}

func TestSmallModelTruncationIsRecognizedLoggedAndRecorded(t *testing.T) {
	cases := []struct {
		name         string
		proto        string
		body         string
		wantReason   string
		wantUsageLog string
	}{
		{
			name:  "openai_chat partial json cut off at length",
			proto: smallModelProtoOpenAIChat,
			body: `{
				"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"{\"match\": true, \"reason\": \"trunc"}}],
				"usage":{"prompt_tokens":120,"completion_tokens":160,"completion_tokens_details":{"reasoning_tokens":145}}
			}`,
			wantReason:   "reason=length",
			wantUsageLog: "reasoning_tokens=145",
		},
		{
			name:  "openai_chat empty content after thinking hit length",
			proto: smallModelProtoOpenAIChat,
			body: `{
				"choices":[{"finish_reason":"length","message":{"role":"assistant","content":null,"reasoning_content":"still thinking..."}}],
				"usage":{"prompt_tokens":120,"completion_tokens":160,"completion_tokens_details":{"reasoning_tokens":160}}
			}`,
			wantReason:   "reason=length",
			wantUsageLog: "output_tokens=160",
		},
		{
			name:  "openai_responses partial json cut off at max_output_tokens",
			proto: smallModelProtoOpenAIResponses,
			body: `{
				"status":"incomplete",
				"incomplete_details":{"reason":"max_output_tokens"},
				"output_text":"{\"match\": true, \"reason\": \"cut",
				"usage":{"input_tokens":100,"output_tokens":160,"output_tokens_details":{"reasoning_tokens":140}}
			}`,
			wantReason:   "reason=max_output_tokens",
			wantUsageLog: "reasoning_tokens=140",
		},
		{
			name:  "openai_responses empty output after reasoning hit max_output_tokens",
			proto: smallModelProtoOpenAIResponses,
			body: `{
				"status":"incomplete",
				"incomplete_details":{"reason":"max_output_tokens"},
				"output_text":"",
				"usage":{"input_tokens":100,"output_tokens":160,"output_tokens_details":{"reasoning_tokens":160}}
			}`,
			wantReason:   "reason=max_output_tokens",
			wantUsageLog: "output_tokens=160",
		},
		{
			name:  "anthropic_messages cut off at max_tokens with thinking only",
			proto: smallModelProtoAnthropicMessages,
			body: `{
				"stop_reason":"max_tokens",
				"content":[{"type":"thinking","thinking":"still analyzing..."}],
				"usage":{"input_tokens":90,"output_tokens":160}
			}`,
			wantReason:   "reason=max_tokens",
			wantUsageLog: "output_tokens=160",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const secret = "sk-trunc-secret-999"
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()

			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			p, err := sm.upsertProvider(SmallModelUpsert{
				Name:         "TruncProv",
				Protocol:     tc.proto,
				BaseURL:      ts.URL + "/v1",
				Models:       []string{"think-mini"},
				DefaultModel: "think-mini",
				APIKey:       secret,
			})
			if err != nil {
				t.Fatalf("upsertProvider: %v", err)
			}

			var logBuf bytes.Buffer
			origLog := log.Writer()
			log.SetOutput(&logBuf)
			defer log.SetOutput(origLog)

			// 1. Direct callProtocol must return errSmallModelTruncated and log clearly without leaking secrets/content.
			_, callErr := sm.callProtocol(context.Background(), smallModelCall{
				proto: p.Protocol, baseURL: p.BaseURL, apiKey: secret, model: "think-mini",
				sysPrompt: "s", userPrompt: "u", maxTokens: 160,
			})
			if callErr == nil {
				t.Fatalf("callProtocol succeeded on truncated response, want error")
			}
			if !errors.Is(callErr, errSmallModelTruncated) {
				t.Fatalf("callProtocol err = %v, want errors.Is(_, errSmallModelTruncated)", callErr)
			}
			var smCallErr *smallModelCallError
			if !errors.As(callErr, &smCallErr) || smCallErr.failure != smallModelCallTruncated {
				t.Fatalf("callProtocol failure = %+v, want smallModelCallTruncated", callErr)
			}
			logged := logBuf.String()
			if !strings.Contains(logged, "output truncated") || !strings.Contains(logged, tc.wantReason) || !strings.Contains(logged, tc.wantUsageLog) {
				t.Errorf("hub log = %q, want output truncated + %q + %q", logged, tc.wantReason, tc.wantUsageLog)
			}
			if strings.Contains(logged, secret) || strings.Contains(logged, "still thinking") || strings.Contains(logged, "still analyzing") {
				t.Errorf("hub log leaked secret or raw model text: %q", logged)
			}

			// 2. Notice / recorded error summary must plainly report truncation, not generic unparseable response.
			summary := summarizeSmallModelErrorForNotice(callErr, secret, "")
			if !strings.Contains(summary, "长度上限") || !strings.Contains(summary, "截断") {
				t.Errorf("summarizeSmallModelErrorForNotice = %q, want plain truncation message", summary)
			}
			if strings.Contains(summary, "无法解析") {
				t.Errorf("summarizeSmallModelErrorForNotice = %q, must not masquerade as unparseable", summary)
			}

			// 3. Message filter classify returns plain truncation error.
			rule := ExtWatchRule{
				ID:   "rule-trunc",
				Name: "Filter",
				Semantic: map[string]any{
					"provider_id":   p.ID,
					"model":         "think-mini",
					"filter_prompt": "match",
				},
			}
			_, clsErr := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "synthetic input",
			})
			if clsErr == nil || !strings.Contains(clsErr.Error(), "截断") {
				t.Errorf("classify err = %v, want plain truncation error", clsErr)
			}

			// 4. Connectivity test must fail plainly when cut off instead of reporting OK with empty reply.
			tr := sm.testConnection(context.Background(), SmallModelTestSpec{ProviderID: p.ID})
			if tr.OK || !strings.Contains(tr.Error, "截断") {
				t.Errorf("testConnection = %+v, want OK=false with truncation error", tr)
			}
		})
	}
}

func TestSmallModelOverLimitParameterStopsWithoutFailoverOrCooldown(t *testing.T) {
	cases := []struct {
		name   string
		proto  string
		status int
		msg    string
	}{
		{"openai_chat 400 max_tokens too large", smallModelProtoOpenAIChat, http.StatusBadRequest, "max_tokens is too large: maximum is 512"},
		{"openai_responses 400 max_output_tokens too large", smallModelProtoOpenAIResponses, http.StatusBadRequest, "max_output_tokens exceeds model maximum"},
		{"openai_responses 422 max_output_tokens too large", smallModelProtoOpenAIResponses, http.StatusUnprocessableEntity, "max_output_tokens too large"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var primCalls, bakCalls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["model"] == "prim-m" {
					primCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": tc.msg}})
					return
				}
				bakCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(okReplyForProto(tc.proto, `{"match":true,"reason":"backup"}`))
			}))
			defer ts.Close()

			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			pPrim, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Prim", Protocol: tc.proto, BaseURL: ts.URL + "/v1",
				Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
			})
			pBak, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Bak", Protocol: tc.proto, BaseURL: ts.URL + "/v1",
				Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
			})
			if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
				Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
				Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
			}); err != nil {
				t.Fatal(err)
			}

			rule := ExtWatchRule{
				ID: "rule-over-limit", Name: "OverLimit", Action: watchActionSemantic,
				Semantic: map[string]any{"provider_id": pPrim.ID, "model": "prim-m", "filter_prompt": "match"},
			}
			_, err := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello",
			})
			if err == nil {
				t.Fatalf("expected HTTP %d over-limit error", tc.status)
			}
			if primCalls.Load() != 1 || bakCalls.Load() != 0 {
				t.Fatalf("over-limit error must stop after 1 primary call with 0 backup calls, got prim=%d bak=%d", primCalls.Load(), bakCalls.Load())
			}
			sm.mu.Lock()
			entry := sm.failoverRuntime.Targets[smallModelTargetKey(pPrim.ID, "prim-m")]
			sm.mu.Unlock()
			if !entry.CooldownEnd.IsZero() {
				t.Fatalf("over-limit parameter error must not cool primary, got cooldown %v", entry.CooldownEnd)
			}

			tr := sm.testConnection(context.Background(), SmallModelTestSpec{ProviderID: pPrim.ID})
			if tr.OK || !strings.Contains(tr.Error, tc.msg) {
				t.Fatalf("testConnection = %+v, want OK=false containing %q", tr, tc.msg)
			}
		})
	}
}

func TestRouterProbeResponseHasTextAcceptsLengthTruncationAcrossProtocols(t *testing.T) {
	cases := []struct {
		name  string
		proto string
		raw   string
		want  bool
	}{
		{
			name:  "openai_chat length truncated with text",
			proto: smallModelProtoOpenAIChat,
			raw:   `{"choices":[{"finish_reason":"length","message":{"content":"O"}}]}`,
			want:  true,
		},
		{
			name:  "openai_chat length truncated empty",
			proto: smallModelProtoOpenAIChat,
			raw:   `{"choices":[{"finish_reason":"length","message":{"content":""}}]}`,
			want:  false,
		},
		{
			name:  "openai_chat content_filter rejected",
			proto: smallModelProtoOpenAIChat,
			raw:   `{"choices":[{"finish_reason":"content_filter","message":{"content":"O"}}]}`,
			want:  false,
		},
		{
			name:  "openai_responses max_output_tokens with text",
			proto: smallModelProtoOpenAIResponses,
			raw:   `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output_text":"O"}`,
			want:  true,
		},
		{
			name:  "anthropic_messages max_tokens with text",
			proto: smallModelProtoAnthropicMessages,
			raw:   `{"stop_reason":"max_tokens","content":[{"type":"text","text":"O"}]}`,
			want:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := routerProbeResponseHasText(tc.proto, []byte(tc.raw)); got != tc.want {
				t.Fatalf("routerProbeResponseHasText(%s) = %v, want %v", tc.proto, got, tc.want)
			}
		})
	}
}

func truncatedReplyBodyForProto(proto string) string {
	switch proto {
	case smallModelProtoOpenAIResponses:
		return `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output_text":"{\"match\":true,\"reason\":\"cut"}`
	case smallModelProtoAnthropicMessages:
		return `{"stop_reason":"max_tokens","content":[{"type":"text","text":"{\"match\":true,\"reason\":\"cut"}]}`
	default:
		return `{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"{\"match\":true,\"reason\":\"cut"}}]}`
	}
}

func invalidReplyBodyForProto(proto string) string {
	switch proto {
	case smallModelProtoOpenAIResponses:
		return `{"status":"completed","output_text":""}`
	case smallModelProtoAnthropicMessages:
		return `{"stop_reason":"end_turn","content":[]}`
	default:
		return `{"choices":[]}`
	}
}

func truncatedSSEBodyForProto(proto string) string {
	switch proto {
	case smallModelProtoOpenAIResponses:
		return strings.Join([]string{
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","delta":"partial "}`,
			``,
			`event: response.incomplete`,
			`data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
			``,
		}, "\n")
	case smallModelProtoAnthropicMessages:
		return strings.Join([]string{
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"partial "}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n")
	default:
		return strings.Join([]string{
			`data: {"choices":[{"delta":{"content":"partial "}}]}`,
			``,
			`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
			``,
			`data: [DONE]`,
			``,
		}, "\n")
	}
}

func TestSmallModelTruncationDoesNotCountAsFailureOrCoolProvider(t *testing.T) {
	protocols := []string{
		smallModelProtoOpenAIChat,
		smallModelProtoOpenAIResponses,
		smallModelProtoAnthropicMessages,
	}

	for _, proto := range protocols {
		t.Run(proto+"/two_in_a_row_does_not_failover_or_cool", func(t *testing.T) {
			var primCalls, bakCalls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["model"] == "prim-m" {
					primCalls.Add(1)
					if stream, _ := body["stream"].(bool); stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = w.Write([]byte(truncatedSSEBodyForProto(proto)))
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(truncatedReplyBodyForProto(proto)))
					return
				}
				bakCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(okReplyForProto(proto, `{"match":true,"reason":"backup"}`))
			}))
			defer ts.Close()

			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			pPrim, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Prim", Protocol: proto, BaseURL: ts.URL + "/v1",
				Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
			})
			pBak, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Bak", Protocol: proto, BaseURL: ts.URL + "/v1",
				Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
			})
			if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
				Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
				Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
			}); err != nil {
				t.Fatal(err)
			}

			// Non-streaming classify: two truncated HTTP 200 replies in a row must never
			// add to provider failures, cool primary, or hand over to backup.
			rule := ExtWatchRule{
				ID: "rule-trunc-no-cool", Name: "TruncNoCool", Action: watchActionSemantic,
				Semantic: map[string]any{"provider_id": pPrim.ID, "model": "prim-m", "filter_prompt": "match"},
			}
			for i := range 2 {
				_, err := sm.classify(context.Background(), rule, IngressEvent{
					Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "long synthetic input",
				})
				if err == nil || !strings.Contains(err.Error(), "截断") {
					t.Fatalf("classify call %d err = %v, want truncation error", i+1, err)
				}
			}
			if primCalls.Load() != 2 || bakCalls.Load() != 0 {
				t.Fatalf("two truncated replies: prim=%d bak=%d, want prim=2 bak=0", primCalls.Load(), bakCalls.Load())
			}
			pKey := smallModelTargetKey(pPrim.ID, "prim-m")
			sm.mu.Lock()
			entry := sm.failoverRuntime.Targets[pKey]
			takeovers := len(sm.failoverRuntime.Takeovers)
			sm.mu.Unlock()
			if entry.ConsecutiveFailures != 0 || !entry.CooldownEnd.IsZero() || takeovers != 0 {
				t.Fatalf("truncated replies must not count failures or cool primary: entry=%+v takeovers=%d", entry, takeovers)
			}

			// Streaming callStreamWithFallback (even after emitting partial text): two truncated
			// streams in a row must also never add to failures or cool primary.
			for i := range 2 {
				var emitted strings.Builder
				_, didEmit, err := sm.callStreamWithFallback(context.Background(), smallModelFallbackOpts{
					primaryProvider: pPrim, primaryAPIKey: "sk-1", primaryModel: "prim-m",
					sysPrompt: "s", userPrompt: "u", maxTokens: smallModelDefaultMaxTokens,
					caller: "stream-test",
				}, nil, func(delta string) error {
					emitted.WriteString(delta)
					return nil
				})
				if !errors.Is(err, errSmallModelTruncated) {
					t.Fatalf("stream call %d err = %v, want errSmallModelTruncated", i+1, err)
				}
				var smCallErr *smallModelCallError
				if !errors.As(err, &smCallErr) || smCallErr.failure != smallModelCallTruncated {
					t.Fatalf("stream call %d failure = %+v, want smallModelCallTruncated", i+1, err)
				}
				if !didEmit || emitted.String() == "" {
					t.Fatalf("stream call %d didEmit=%v emitted=%q, want partial delta emitted", i+1, didEmit, emitted.String())
				}
				if act, reason, _ := classifySmallModelFailoverError(err); act != smFailoverNone || reason != "" {
					t.Fatalf("stream truncation classified as (%v, %q), want (smFailoverNone, \"\")", act, reason)
				}
			}
			sm.mu.Lock()
			entry = sm.failoverRuntime.Targets[pKey]
			sm.mu.Unlock()
			if entry.ConsecutiveFailures != 0 || !entry.CooldownEnd.IsZero() {
				t.Fatalf("streaming truncation must not count failures or cool primary: entry=%+v", entry)
			}
		})

		t.Run(proto+"/probe_truncation_does_not_cool", func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(truncatedReplyBodyForProto(proto)))
			}))
			defer ts.Close()

			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			p, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "ProbeTrunc", Protocol: proto, BaseURL: ts.URL + "/v1",
				Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
			})

			res, err := sm.probePrimary(context.Background(), p.ID, "prim-m", nil, false)
			if err != nil {
				t.Fatalf("probePrimary err: %v", err)
			}
			if res.Status != "error" || !strings.Contains(res.ErrorSummary, "截断") {
				t.Fatalf("probePrimary = %+v, want status=error with truncation summary", res)
			}
			if !res.CooldownEnd.IsZero() {
				t.Fatalf("probePrimary cooled provider on truncation: CooldownEnd=%v", res.CooldownEnd)
			}

			pKey := smallModelTargetKey(p.ID, "prim-m")
			sm.mu.Lock()
			entry := sm.failoverRuntime.Targets[pKey]
			sm.mu.Unlock()
			if entry.ConsecutiveFailures != 0 || !entry.CooldownEnd.IsZero() {
				t.Fatalf("probe truncation must not add failures or cool provider: entry=%+v", entry)
			}

			// Even direct recordTargetFailureWithEpoch with forceCool=true must ignore truncation.
			_, directErr := sm.callProtocol(context.Background(), smallModelCall{
				proto: proto, baseURL: p.BaseURL, apiKey: "sk-1", model: "prim-m",
				sysPrompt: "s", userPrompt: "u", maxTokens: smallModelDefaultMaxTokens,
			})
			var smCallErr *smallModelCallError
			if !errors.As(directErr, &smCallErr) || smCallErr.failure != smallModelCallTruncated {
				t.Fatalf("callProtocol failure = %+v, want smallModelCallTruncated", directErr)
			}
			if _, streamFallbackErr := sm.callProtocolStream(context.Background(), smallModelCall{
				proto: proto, baseURL: p.BaseURL, apiKey: "sk-1", model: "prim-m",
				sysPrompt: "s", userPrompt: "u", maxTokens: smallModelDefaultMaxTokens,
			}, nil); !errors.As(streamFallbackErr, &smCallErr) || smCallErr.failure != smallModelCallTruncated {
				t.Fatalf("callProtocolStream non-SSE fallback failure = %+v, want smallModelCallTruncated", streamFallbackErr)
			}
			if _, cooled := sm.recordTargetFailureWithEpoch(p.ID, "prim-m", "sk-1", "", directErr, 0, true); cooled {
				t.Fatalf("recordTargetFailureWithEpoch(forceCool=true) cooled provider on truncation err=%v", directErr)
			}
			sm.mu.Lock()
			entry = sm.failoverRuntime.Targets[pKey]
			sm.mu.Unlock()
			if entry.ConsecutiveFailures != 0 || !entry.CooldownEnd.IsZero() {
				t.Fatalf("forceCool truncation mutated target state: entry=%+v", entry)
			}
		})

		t.Run(proto+"/genuinely_invalid_reply_still_fails_over_and_cools", func(t *testing.T) {
			var primCalls, bakCalls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["model"] == "prim-m" {
					primCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(invalidReplyBodyForProto(proto)))
					return
				}
				bakCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(okReplyForProto(proto, `{"match":true,"reason":"backup"}`))
			}))
			defer ts.Close()

			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			pPrim, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Prim", Protocol: proto, BaseURL: ts.URL + "/v1",
				Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
			})
			pBak, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Bak", Protocol: proto, BaseURL: ts.URL + "/v1",
				Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
			})
			if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
				Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
				Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
			}); err != nil {
				t.Fatal(err)
			}

			rule := ExtWatchRule{
				ID: "rule-invalid-reply", Name: "InvalidReply", Action: watchActionSemantic,
				Semantic: map[string]any{"provider_id": pPrim.ID, "model": "prim-m", "filter_prompt": "match"},
			}
			for i := range 2 {
				res, err := sm.classify(context.Background(), rule, IngressEvent{
					Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "synthetic input",
				})
				if err != nil || res.Verdict != watchActionWake {
					t.Fatalf("invalid reply call %d: res=%+v err=%v, want backup wake", i+1, res, err)
				}
			}
			if primCalls.Load() != 2 || bakCalls.Load() != 2 {
				t.Fatalf("genuinely invalid reply: prim=%d bak=%d, want prim=2 bak=2", primCalls.Load(), bakCalls.Load())
			}
			pKey := smallModelTargetKey(pPrim.ID, "prim-m")
			sm.mu.Lock()
			entry := sm.failoverRuntime.Targets[pKey]
			sm.mu.Unlock()
			if entry.ConsecutiveFailures != 2 || entry.Reason != "invalid_reply" || entry.CooldownEnd.IsZero() {
				t.Fatalf("genuinely invalid reply must keep failover/cooldown behavior: entry=%+v", entry)
			}
		})
	}
}

func TestSmallModelTruncationDoesNotTriggerProviderAlert(t *testing.T) {
	protocols := []string{
		smallModelProtoOpenAIChat,
		smallModelProtoOpenAIResponses,
		smallModelProtoAnthropicMessages,
	}

	for _, proto := range protocols {
		t.Run(proto+"/three_truncations_keep_error_visible_without_alert", func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(truncatedReplyBodyForProto(proto)))
			}))
			defer ts.Close()

			sp, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			p, err := sm.upsertProvider(SmallModelUpsert{
				Name: "HealthyProv", Protocol: proto, BaseURL: ts.URL + "/v1",
				Models: []string{"think-mini"}, DefaultModel: "think-mini", APIKey: "sk-alert-test",
			})
			if err != nil {
				t.Fatalf("upsertProvider: %v", err)
			}

			rule := ExtWatchRule{
				ID: "rule-trunc-alert", Name: "TruncAlert", Action: watchActionSemantic,
				Semantic: map[string]any{"provider_id": p.ID, "model": "think-mini", "filter_prompt": "match"},
			}
			for i := range 3 {
				_, clsErr := sm.classify(context.Background(), rule, IngressEvent{
					Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "long synthetic input",
				})
				if clsErr == nil || !strings.Contains(clsErr.Error(), "截断") {
					t.Fatalf("classify call %d err = %v, want visible truncation error", i+1, clsErr)
				}
			}

			key := smallModelAlertKey{providerID: p.ID, model: "think-mini"}
			sp.smallModelAlerts.mu.Lock()
			st := sp.smallModelAlerts.states[key]
			var consec int
			var alerting bool
			var samples int
			if st != nil {
				consec = st.consecutiveFailures
				alerting = st.alerting
				samples = len(st.samples)
			}
			sp.smallModelAlerts.mu.Unlock()
			if consec != 0 || alerting || samples != 0 {
				t.Fatalf("three truncations must not count toward provider alerts: consecutiveFailures=%d alerting=%v samples=%d",
					consec, alerting, samples)
			}
			if views := sp.smallModelAlertViews(sp.now()); len(views) != 0 {
				t.Fatalf("three truncations must not raise small-model failure banner: views=%+v", views)
			}

			// Remote KB owner outcome queue must also ignore truncation via the shared check.
			owner := &kbOwnerModel{}
			_, directErr := sm.callProtocol(context.Background(), smallModelCall{
				proto: proto, baseURL: p.BaseURL, apiKey: "sk-alert-test", model: "think-mini",
				sysPrompt: "s", userPrompt: "u", maxTokens: smallModelDefaultMaxTokens,
			})
			owner.observeOutcome(smallModelOutcome{
				providerID: p.ID, providerName: p.Name, model: "think-mini",
				caller: "知识库整理", err: directErr,
			}, "route-1", nil)
			if len(owner.outcomes) != 0 {
				t.Fatalf("kbOwnerModel.observeOutcome queued %d events on truncation, want 0", len(owner.outcomes))
			}
		})
	}

	t.Run("real_failures_still_raise_provider_alert", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream down"}}`))
		}))
		defer ts.Close()

		sp, h, _ := newExtTestHub(t)
		enableSmallModelForTest(t, h)
		sm := h.smallModel
		p, err := sm.upsertProvider(SmallModelUpsert{
			Name: "BrokenProv", Protocol: smallModelProtoOpenAIChat, BaseURL: ts.URL + "/v1",
			Models: []string{"think-mini"}, DefaultModel: "think-mini", APIKey: "sk-alert-real",
		})
		if err != nil {
			t.Fatalf("upsertProvider: %v", err)
		}

		rule := ExtWatchRule{
			ID: "rule-real-alert", Name: "RealAlert", Action: watchActionSemantic,
			Semantic: map[string]any{"provider_id": p.ID, "model": "think-mini", "filter_prompt": "match"},
		}
		for i := range 3 {
			_, clsErr := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "synthetic input",
			})
			if clsErr == nil {
				t.Fatalf("classify call %d succeeded on HTTP 500, want error", i+1)
			}
		}

		key := smallModelAlertKey{providerID: p.ID, model: "think-mini"}
		sp.smallModelAlerts.mu.Lock()
		st := sp.smallModelAlerts.states[key]
		consec := 0
		alerting := false
		if st != nil {
			consec = st.consecutiveFailures
			alerting = st.alerting
		}
		sp.smallModelAlerts.mu.Unlock()
		if consec != 3 || !alerting {
			t.Fatalf("three HTTP 500 failures must alert: consecutiveFailures=%d alerting=%v", consec, alerting)
		}
		if views := sp.smallModelAlertViews(sp.now()); len(views) != 1 || views[0].Kind != smallModelAlertKind {
			t.Fatalf("expected 1 small_model_fail alert view, got %+v", views)
		}
	})
}



