package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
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

	// sideFailure is set for work that can wait. The requests that share it
	// count as one failure for the alert, and for no more than that: a channel
	// others use as well isn't left or cooled because of them.
	sideFailure *sync.Once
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
	var prov SmallModelProvider
	var apiKey string
	var route kbModelRoute
	var ok bool
	owner, _ := e.host.(*kbOwnerModel)
	if owner != nil {
		prov, apiKey, route, ok = owner.routed(providerID, model)
	} else {
		prov, apiKey, ok = e.host.providerWithSecret(providerID)
	}
	if !ok || !slices.Contains(prov.Models, model) {
		return nil, errKBModelUnbound
	}
	call := smallModelCall{
		proto: prov.Protocol, baseURL: prov.BaseURL, proxyURL: prov.ProxyURL, machine: settings.Machine,
		apiKey: apiKey, model: model, sysPrompt: req.System, userPrompt: req.User, maxTokens: req.MaxTokens,
	}
	if prov.Protocol == smallModelProtoOpenAIResponses {
		output := req.responsesOutput
		if output.schema == "" {
			switch req.Lane {
			case kbLaneCompress:
				if !settings.LegacyExtract {
					output = kbResponsesOutput{schema: kbCompressSinglePassResponseFormat, maxTokens: kbResponsesSinglePassMaxTokens}
				} else {
					output = kbResponsesOutput{schema: kbCompressResponseFormat, maxTokens: kbResponsesSummaryMaxTokens}
				}
			case kbLaneTopic:
				output = kbTopicResponsesOutput
			}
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
	sent := true
	if route.ID != "" {
		if owner.awaitingRoute() {
			return nil, errKBModelUnbound
		}
		sent = false
		call.beforeSend = func() error {
			err := owner.checkRoute(ctx, route.ID)
			sent = err == nil
			return err
		}
	}
	text, err := e.host.callProtocol(ctx, call)
	fault := err
	if err == nil {
		raw := extractJSONPayload(text)
		switch {
		case !json.Valid(raw):
			err = errKBInvalidJSON
		case call.responseDetails != nil && req.Lane == kbLaneCompress:
			singlePass := req.responsesOutput.schema == kbCompressSinglePassResponseFormat ||
				(req.responsesOutput.schema == "" && !settings.LegacyExtract)
			_, _, err = parseKBCompressResult(raw, singlePass)
		case call.responseDetails != nil && req.Lane == kbLaneTopic:
			_, err = parseKBTopicPoints(raw)
		}
		if err == nil {
			e.observeOutcome(prov, model, apiKey, settings.Machine, route.ID, nil, nil)
			return raw, nil
		}
		fault = &smallModelCallError{message: "模型返回的内容不符合要求", failure: smallModelCallInvalidReply}
	}
	if sent && !errors.Is(err, errKBModelUnbound) && !isContextCanceledOnly(ctx.Err()) {
		if req.sideFailure != nil {
			req.sideFailure.Do(func() {
				noted := err
				if newKBModelFault(fault) != nil { // told without it, nothing acts on the failure
					noted = &smallModelRemoteError{raw: sanitizeSmallModelError(err, apiKey, prov.ProxyURL, smallModelAlertRawErrMax),
						safe: summarizeSmallModelErrorForNotice(err, apiKey, prov.ProxyURL)}
				}
				e.observeOutcome(prov, model, apiKey, settings.Machine, route.ID, noted, nil)
			})
			return nil, withKBModelResponse(err, call.responseDetails)
		}
		var modelFault *kbModelFault
		if route.ID != "" {
			modelFault = newKBModelFault(fault)
		}
		e.observeOutcome(prov, model, apiKey, settings.Machine, route.ID, err, modelFault)
		if modelFault != nil && route.Next {
			err = kbChannelFailure{err}
		}
	}
	return nil, withKBModelResponse(err, call.responseDetails)
}

func (e *kbSmallModelExecutor) observeOutcome(prov SmallModelProvider, model, apiKey, machine, route string, err error, fault *kbModelFault) {
	out := smallModelOutcome{
		providerID: prov.ID, providerName: prov.Name, model: model, machine: machine,
		caller: "知识库整理", apiKey: apiKey, proxyURL: prov.ProxyURL, err: err,
	}
	switch h := e.host.(type) {
	case *smallModelHost:
		h.observeCallOutcome(out)
	case *kbOwnerModel:
		h.observeOutcome(out, route, fault)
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
