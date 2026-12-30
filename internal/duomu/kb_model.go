package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"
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
var errKBModelConfigChanged = errors.New("知识库模型或备用配置已更新")
var errKBCallBudgetExhausted = errors.New("知识库本轮模型调用次数已达上限")

type kbCallBudgetKey struct{}

type kbCallBudget struct {
	remaining atomic.Int64
}

func withKBCallBudget(ctx context.Context, limit int) context.Context {
	if limit <= 0 {
		return ctx
	}
	b := &kbCallBudget{}
	b.remaining.Store(int64(limit))
	return context.WithValue(ctx, kbCallBudgetKey{}, b)
}

func reserveKBCallBudget(ctx context.Context) bool {
	b, _ := ctx.Value(kbCallBudgetKey{}).(*kbCallBudget)
	if b == nil {
		return true
	}
	for {
		cur := b.remaining.Load()
		if cur <= 0 {
			return false
		}
		if b.remaining.CompareAndSwap(cur, cur-1) {
			return true
		}
	}
}

func kbCallBudgetRemaining(ctx context.Context) int {
	b, _ := ctx.Value(kbCallBudgetKey{}).(*kbCallBudget)
	if b == nil {
		return 1
	}
	return int(b.remaining.Load())
}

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

func kbBuildSmallModelCall(prov SmallModelProvider, apiKey, model, machine string, req kbModelRequest) smallModelCall {
	call := smallModelCall{
		proto: prov.Protocol, baseURL: prov.BaseURL, proxyURL: prov.ProxyURL, machine: machine,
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
	return call
}

func kbValidateSmallModelReply(text string, req kbModelRequest, details *smallModelResponseDetails) (json.RawMessage, error) {
	raw := extractJSONPayload(text)
	switch {
	case !json.Valid(raw):
		return nil, errKBInvalidJSON
	case details != nil && req.Lane == kbLaneCompress:
		if _, err := parseKBCompressResult(raw); err != nil {
			return nil, err
		}
	case details != nil && req.Lane == kbLaneTopic:
		if _, err := parseKBTopicPoints(raw); err != nil {
			return nil, err
		}
	}
	return raw, nil
}

func (e *kbSmallModelExecutor) failoverHost() (*smallModelHost, *kbOwnerModel) {
	switch h := e.host.(type) {
	case *smallModelHost:
		return h, nil
	case *kbOwnerModel:
		return h.failoverHost(), h
	default:
		return nil, nil
	}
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

	fm, ownerModel := e.failoverHost()
	if fm == nil || !fm.shouldUseFailoverFor(providerID, model) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !reserveKBCallBudget(ctx) {
			return nil, errKBCallBudgetExhausted
		}
		call := kbBuildSmallModelCall(prov, apiKey, model, settings.Machine, req)
		text, err := e.host.callProtocol(ctx, call)
		if err == nil {
			var raw json.RawMessage
			raw, err = kbValidateSmallModelReply(text, req, call.responseDetails)
			if err == nil {
				e.observeOutcome(prov, model, apiKey, settings.Machine, nil, false, false)
				return raw, nil
			}
		}
		if !errors.Is(err, errKBModelUnbound) && !errors.Is(err, errKBRecoveryConflict) && !isContextCanceledOnly(ctx.Err()) {
			e.observeOutcome(prov, model, apiKey, settings.Machine, err, false, false)
		}
		return nil, withKBModelResponse(err, call.responseDetails)
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	planPolicyVersion := fm.failoverPolicySnapshot().Version
	plan := fm.resolveFailoverPlan(providerID, model, false)
	defer plan.Release()
	candidates := plan.Candidates
	if len(candidates) == 0 {
		candidates = []smallModelCandidate{{
			IsPrimary: true, Provider: prov, APIKey: apiKey, Model: model,
			ConfigEpoch:        fm.providerEpoch(providerID),
			PrimaryConfigEpoch: plan.PrimaryConfigEpoch,
		}}
	}

	primarySkipped := plan.PrimaryCooling || plan.PrimaryManual || plan.PrimaryProbeBusy
	remotePrimaryEpoch := fm.remoteHubProviderEpoch(providerID)
	remoteRestoreEpoch := fm.remoteRestoreEpoch(providerID, model)
	var firstPrimaryErr error
	var primaryCooldownEnd time.Time
	var lastErr error
	var lastKey, lastProxy string = apiKey, prov.ProxyURL
	var lastDetails *smallModelResponseDetails
	attempted := 0
	backupFailed := 0

	for idx, cand := range candidates {
		if ctx.Err() != nil {
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			break
		}
		// Re-verify live policy version, provider/key config epochs, and slot
		// binding via the shared pre-send check before every upstream attempt
		// (and again inside callProtocolWithCheck after any recovery-budget wait)
		// so a backup disabled, deleted, or rotated in flight never sends.
		verifyCand := func() error {
			if !fm.verifyCandidateLive(planPolicyVersion, providerID, model, plan.PrimaryConfigEpoch, cand) ||
				(ownerModel != nil && !ownerModel.matchesPrimary(providerID, apiKey)) {
				return errKBModelConfigChanged
			}
			return nil
		}
		if err := verifyCand(); err != nil {
			if !cand.IsPrimary {
				continue
			}
			if attempted == 0 {
				return nil, errKBModelConfigChanged
			}
			if lastErr == nil {
				lastErr = errKBModelConfigChanged
			}
			break
		}
		if !reserveKBCallBudget(ctx) {
			if attempted == 0 {
				return nil, errKBCallBudgetExhausted
			}
			break
		}
		attempted++
		lastKey, lastProxy = cand.APIKey, cand.Provider.ProxyURL

		attemptTO := smallModelAttemptTimeout(ctx, 0, 0, idx, len(candidates), cand.IsPrimary, primarySkipped)
		attemptCtx, cancel := fm.attemptBudgetContext(ctx, settings.Machine, attemptTO)
		call := kbBuildSmallModelCall(cand.Provider, cand.APIKey, cand.Model, settings.Machine, req)
		call.upstreamTimeout = attemptTO
		var text string
		var err error
		if ownerModel != nil {
			text, err = ownerModel.callProtocolWithCheck(attemptCtx, call, verifyCand)
		} else if verr := verifyCand(); verr != nil {
			err = verr
		} else {
			text, err = e.host.callProtocol(attemptCtx, call)
		}
		cancel()
		lastDetails = call.responseDetails
		if errors.Is(err, errKBModelConfigChanged) {
			attempted--
			if !cand.IsPrimary {
				continue
			}
			if attempted == 0 {
				return nil, errKBModelConfigChanged
			}
			if lastErr == nil {
				lastErr = errKBModelConfigChanged
			}
			break
		}
		if err == nil {
			var raw json.RawMessage
			raw, err = kbValidateSmallModelReply(text, req, call.responseDetails)
			if err == nil {
				if cand.IsPrimary {
					restored := fm.recordPrimarySuccessWithEpoch(cand.Provider.ID, cand.Model, cand.ConfigEpoch)
					if restored != nil {
						if ownerModel != nil && ownerModel.hub == nil {
							ownerModel.recordRemoteFailover(kbFailoverEvent{
								Kind:              "restore",
								PolicyVersion:     planPolicyVersion,
								PrimaryEpoch:      remotePrimaryEpoch,
								RestoreEpoch:      remoteRestoreEpoch,
								PrimaryProviderID: cand.Provider.ID,
								PrimaryModel:      cand.Model,
								SlotID:            restored.SlotID,
								BackupProviderID:  restored.BackupProviderID,
								BackupModel:       restored.BackupModel,
							})
						} else {
							fm.logPrimaryRestored(cand.Provider, cand.Model, restored)
						}
					}
					e.observeOutcome(cand.Provider, cand.Model, cand.APIKey, settings.Machine, nil, false, false)
					return raw, nil
				}
				newlySwitched := fm.recordBackupSuccess(providerID, model, cand, firstPrimaryErr, apiKey, prov.ProxyURL)
				if ownerModel != nil && ownerModel.hub == nil {
					if newlySwitched || !primaryCooldownEnd.IsZero() {
						_, reason, _ := classifySmallModelFailoverError(firstPrimaryErr)
						ownerModel.recordRemoteFailover(kbFailoverEvent{
							Kind:              "switch",
							PolicyVersion:     planPolicyVersion,
							PrimaryEpoch:      remotePrimaryEpoch,
							BackupEpoch:       fm.remoteHubProviderEpoch(cand.Provider.ID),
							RestoreEpoch:      remoteRestoreEpoch,
							PrimaryProviderID: providerID,
							PrimaryModel:      model,
							SlotID:            cand.SlotID,
							SlotNumber:        cand.SlotNumber,
							BackupProviderID:  cand.Provider.ID,
							BackupModel:       cand.Model,
							Reason:            reason,
							ErrorSummary:      summarizeSmallModelErrorForNotice(firstPrimaryErr, apiKey, prov.ProxyURL),
							CooldownEnd:       primaryCooldownEnd,
						})
					}
				} else if newlySwitched {
					fm.logSwitchToBackup(prov, model, cand, firstPrimaryErr, apiKey)
				}
				// Backup caught the call cleanly: break failure streak silently without
				// falsely marking a cooling primary itself as recovered.
				e.observeOutcome(prov, model, apiKey, settings.Machine, nil, true, firstPrimaryErr != nil)
				return raw, nil
			}
		}

		// Recovery budget refusal / unbound model before send: return directly
		// without counting an unsent backup as failed.
		if errors.Is(err, errKBModelUnbound) || errors.Is(err, errKBRecoveryConflict) {
			if firstPrimaryErr != nil && !isContextCanceledOnly(ctx.Err()) {
				e.observeOutcome(prov, model, apiKey, settings.Machine, firstPrimaryErr, false, false)
			}
			return nil, withKBModelResponse(err, lastDetails)
		}

		lastErr = err
		if cand.IsPrimary {
			firstPrimaryErr = err
		} else {
			backupFailed++
		}
		if ctx.Err() != nil {
			break
		}
		if _, _, isTunnel := isSmallModelTunnelFailure(err); isTunnel {
			break
		}
		action, _, _ := classifySmallModelFailoverError(err)
		if action == smFailoverNone {
			break
		}
		forceCool := cand.IsPrimary && plan.PrimaryProbeReserved
		entry, _ := fm.recordTargetFailureWithEpoch(cand.Provider.ID, cand.Model, cand.APIKey, cand.Provider.ProxyURL, err, cand.ConfigEpoch, forceCool)
		if cand.IsPrimary {
			primaryCooldownEnd = entry.CooldownEnd
		}
	}

	if lastErr == nil {
		lastErr = errors.New("知识库模型调用失败")
	}
	reportErr := lastErr
	if backupFailed > 0 {
		if _, _, isTunnel := isSmallModelTunnelFailure(lastErr); !isTunnel {
			reportErr = newSmallModelAllFailedError(lastErr, backupFailed, lastKey, lastProxy)
		}
	}
	if attempted > 0 && !isContextCanceledOnly(ctx.Err()) && !errors.Is(lastErr, errKBModelUnbound) && !errors.Is(lastErr, errKBRecoveryConflict) && !errors.Is(lastErr, errKBModelConfigChanged) {
		alertErr := firstPrimaryErr
		if _, _, lastIsTunnel := isSmallModelTunnelFailure(lastErr); lastIsTunnel {
			alertErr = lastErr
		} else if alertErr == nil {
			alertErr = lastErr
		}
		if backupFailed > 0 {
			if _, _, isTunnel := isSmallModelTunnelFailure(alertErr); !isTunnel {
				alertErr = newSmallModelAllFailedError(alertErr, backupFailed, apiKey, prov.ProxyURL)
			}
		}
		e.observeOutcome(prov, model, apiKey, settings.Machine, alertErr, false, false)
	}
	return nil, withKBModelResponse(reportErr, lastDetails)
}

func (e *kbSmallModelExecutor) observeOutcome(prov SmallModelProvider, model, apiKey, machine string, err error, backupHandled, primaryFailed bool) {
	out := smallModelOutcome{
		providerID: prov.ID, providerName: prov.Name, model: model, machine: machine,
		caller: "知识库整理", apiKey: apiKey, proxyURL: prov.ProxyURL, err: err,
		backupHandled: backupHandled, primaryFailed: primaryFailed,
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
