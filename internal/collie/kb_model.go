package collie

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// kbModelExecutor is the narrow boundary all KB generation lanes call. The
// production implementation routes through the validated small-model client;
// tests inject a fake so the whole pipeline runs without network or keys.
type kbModelExecutor interface {
	CompleteJSON(ctx context.Context, req kbModelRequest) (json.RawMessage, error)
}

// kbModelRequest carries one bounded generation call. MaxTokens and the
// rendered prompts are decided by the lane, never by the model response.
type kbModelRequest struct {
	Lane      string
	System    string
	User      string
	MaxTokens int
}

// errKBModelUnbound means no organization model is configured. The lane stays
// pending and the deterministic features keep working; nothing is retried.
var errKBModelUnbound = errors.New("knowledge-base model is not bound")
var errKBInvalidJSON = errors.New("模型返回的不是合法 JSON")

// smallModelCaller is the subset of *smallModelHost the KB executor needs.
type smallModelCaller interface {
	providerWithSecret(id string) (SmallModelProvider, string, bool)
	callProtocol(ctx context.Context, call smallModelCall) (string, error)
}

// kbSmallModelExecutor resolves the saved provider on the hub and executes its
// HTTP request on the selected computer through the small-model client.
type kbSmallModelExecutor struct {
	host       smallModelCaller
	settingsFn func() kbSettings
}

func (e *kbSmallModelExecutor) CompleteJSON(ctx context.Context, req kbModelRequest) (json.RawMessage, error) {
	settings := e.settingsFn()
	providerID := strings.TrimSpace(settings.ProviderID)
	model := strings.TrimSpace(settings.Model)
	if providerID == "" || model == "" {
		return nil, errKBModelUnbound
	}
	prov, apiKey, ok := e.host.providerWithSecret(providerID)
	if !ok || !slices.Contains(prov.Models, model) {
		return nil, errKBModelUnbound
	}
	call := smallModelCall{
		proto: prov.Protocol, baseURL: prov.BaseURL, proxyURL: prov.ProxyURL, machine: settings.Machine,
		apiKey: apiKey, model: model, sysPrompt: req.System, userPrompt: req.User, maxTokens: req.MaxTokens,
	}
	if req.Lane == kbLaneCompress && prov.Protocol == smallModelProtoOpenAIResponses {
		call.maxTokens = max(call.maxTokens, kbResponsesSummaryMaxTokens)
		call.responseFormat = json.RawMessage(kbCompressResponseFormat)
		call.responseDetails = &smallModelResponseDetails{}
	}
	text, err := e.host.callProtocol(ctx, call)
	if err == nil {
		raw := extractJSONPayload(text)
		switch {
		case !json.Valid(raw):
			err = errKBInvalidJSON
		case call.responseDetails != nil:
			_, err = parseKBCompressResult(raw)
		}
		if err == nil {
			return raw, nil
		}
	}
	if call.responseDetails != nil && *call.responseDetails != (smallModelResponseDetails{}) {
		err = kbModelResponseError{error: err, details: *call.responseDetails}
	}
	return nil, err
}

func kbModelAvailable(host *smallModelHost, providerID, model string) bool {
	if host == nil || providerID == "" || model == "" {
		return false
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	for _, provider := range host.providers {
		if provider.ID == providerID {
			return slices.Contains(provider.Models, model)
		}
	}
	return false
}

// extractJSONPayload tolerates a model that wraps JSON in prose or a fence.
func extractJSONPayload(text string) json.RawMessage {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
		return json.RawMessage(text)
	}
	start := strings.IndexAny(text, "{[")
	if start < 0 {
		return json.RawMessage(text)
	}
	end := strings.LastIndexAny(text, "}]")
	if end <= start {
		return json.RawMessage(text)
	}
	return json.RawMessage(text[start : end+1])
}

// kbFakeExecutor is the deterministic test double: it returns queued replies
// or records a rejection the lane must back off from.
type kbFakeExecutor struct {
	replies []json.RawMessage
	err     error
	calls   []kbModelRequest
}

func (f *kbFakeExecutor) CompleteJSON(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
	f.calls = append(f.calls, req)
	if f.err != nil {
		return nil, f.err
	}
	if len(f.replies) == 0 {
		return nil, errors.New("fake executor has no queued reply")
	}
	reply := f.replies[0]
	f.replies = f.replies[1:]
	return reply, nil
}

// kbModelCall records non-secret telemetry for one generation.
type kbModelCall struct {
	Lane     string
	BytesIn  int
	BytesOut int
	Status   string
	At       int64
}
