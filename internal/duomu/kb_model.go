package duomu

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

	responsesOutput kbResponsesOutput
	responseDetails *smallModelResponseDetails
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
	if prov.Protocol == smallModelProtoOpenAIResponses {
		output := req.responsesOutput
		switch req.Lane {
		case kbLaneCompress:
			output = kbResponsesOutput{schema: kbCompressResponseFormat, maxTokens: kbResponsesSummaryMaxTokens}
		case kbLaneTopic:
			output = kbTopicResponsesOutput
		}
		if output.schema != "" {
			call.maxTokens = max(call.maxTokens, output.maxTokens)
			call.responseFormat = json.RawMessage(output.schema)
			call.responseDetails = req.responseDetails
			if call.responseDetails == nil {
				call.responseDetails = &smallModelResponseDetails{}
			}
		}
	}
	text, err := e.host.callProtocol(ctx, call)
	if err == nil {
		raw := extractJSONPayload(text)
		switch {
		case !json.Valid(raw):
			err = errKBInvalidJSON
		case call.responseDetails != nil && req.Lane == kbLaneCompress:
			_, err = parseKBCompressResult(raw)
		case call.responseDetails != nil && req.Lane == kbLaneTopic:
			_, err = parseKBTopicPoints(raw)
		}
		if err == nil {
			e.observeOutcome(prov, model, apiKey, settings.Machine, nil)
			return raw, nil
		}
	}
	if !isContextCanceledOnly(ctx.Err()) {
		e.observeOutcome(prov, model, apiKey, settings.Machine, err)
	}
	return nil, withKBModelResponse(err, call.responseDetails)
}

func (e *kbSmallModelExecutor) observeOutcome(prov SmallModelProvider, model, apiKey, machine string, err error) {
	out := smallModelOutcome{
		providerID: prov.ID, providerName: prov.Name, model: model, machine: machine,
		caller: "知识库整理", apiKey: apiKey, proxyURL: prov.ProxyURL, err: err,
	}
	switch h := e.host.(type) {
	case *smallModelHost:
		h.observeCallOutcome(out)
	case *kbOwnerModel:
		h.observeOutcome(out)
	}
}

func withKBModelResponse(err error, details *smallModelResponseDetails) error {
	if details != nil && *details != (smallModelResponseDetails{}) {
		return kbModelResponseError{error: err, details: *details}
	}
	return err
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
