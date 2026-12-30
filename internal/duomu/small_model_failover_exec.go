package duomu

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (sm *smallModelHost) failoverEnabledWithChain() bool {
	if sm == nil {
		return false
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if !sm.failoverPolicy.Enabled || len(sm.failoverPolicy.Chain) == 0 {
		return false
	}
	for _, slot := range sm.failoverPolicy.Chain {
		if slot.Enabled {
			return true
		}
	}
	return false
}

// hasConfiguredBackup reports whether failover is enabled and the global chain
// contains at least one enabled, validly bound backup slot distinct from the
// caller's primary (bound provider, non-empty API key, supported model),
// regardless of whether those backup slots are currently cooling. Used for
// deciding whether all-failed alert tracking stays active across rounds.
func (sm *smallModelHost) hasConfiguredBackup(primaryProviderID, primaryModel string) bool {
	if sm == nil {
		return false
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.hasConfiguredBackupLocked(strings.TrimSpace(primaryProviderID), strings.TrimSpace(primaryModel))
}

func (sm *smallModelHost) hasConfiguredBackupLocked(primaryProviderID, primaryModel string) bool {
	if !sm.failoverPolicy.Enabled || len(sm.failoverPolicy.Chain) == 0 {
		return false
	}
	pKey := smallModelTargetKey(primaryProviderID, primaryModel)
	secrets := sm.readSecretsLocked()
	provByID := make(map[string]SmallModelProvider, len(sm.providers))
	for _, p := range sm.providers {
		provByID[p.ID] = p
	}
	for _, slot := range sm.failoverPolicy.Chain {
		if !slot.Enabled {
			continue
		}
		if smallModelTargetKey(slot.ProviderID, slot.Model) == pKey {
			continue
		}
		p, ok := provByID[slot.ProviderID]
		if !ok || strings.TrimSpace(secrets[slot.ProviderID]) == "" {
			continue
		}
		if !providerSupportsModel(p, slot.Model) {
			continue
		}
		return true
	}
	return false
}

// hasEligibleBackup reports whether failover is enabled and the global chain
// currently contains at least one enabled, runnable backup slot distinct from
// the caller's primary (bound provider, non-empty API key, supported model,
// and not currently cooling).
func (sm *smallModelHost) hasEligibleBackup(primaryProviderID, primaryModel string) bool {
	if sm == nil {
		return false
	}
	now := sm.now()
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.hasRunnableBackupLocked(strings.TrimSpace(primaryProviderID), strings.TrimSpace(primaryModel), now)
}

// shouldUseFailoverFor reports whether a call for (primaryProviderID, primaryModel)
// should enter the failover executor: either there is at least one runnable
// distinct backup, or the primary itself currently has active failover state
// (cooling, manual override, or active takeover needing recovery tracking).
func (sm *smallModelHost) shouldUseFailoverFor(primaryProviderID, primaryModel string) bool {
	if sm == nil {
		return false
	}
	now := sm.now()
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if !sm.failoverPolicy.Enabled || len(sm.failoverPolicy.Chain) == 0 {
		return false
	}
	pid := strings.TrimSpace(primaryProviderID)
	model := strings.TrimSpace(primaryModel)
	if sm.hasRunnableBackupLocked(pid, model, now) {
		return true
	}
	pKey := smallModelTargetKey(pid, model)
	if _, ok := sm.failoverRuntime.Takeovers[pKey]; ok {
		return true
	}
	if entry, ok := sm.failoverRuntime.Targets[pKey]; ok {
		if !entry.CooldownEnd.IsZero() {
			return true
		}
	}
	return false
}

func (sm *smallModelHost) hasRunnableBackupLocked(primaryProviderID, primaryModel string, now time.Time) bool {
	if !sm.failoverPolicy.Enabled || len(sm.failoverPolicy.Chain) == 0 {
		return false
	}
	pKey := smallModelTargetKey(primaryProviderID, primaryModel)
	secrets := sm.readSecretsLocked()
	provByID := make(map[string]SmallModelProvider, len(sm.providers))
	for _, p := range sm.providers {
		provByID[p.ID] = p
	}
	for _, slot := range sm.failoverPolicy.Chain {
		if !slot.Enabled {
			continue
		}
		k := smallModelTargetKey(slot.ProviderID, slot.Model)
		if k == pKey {
			continue
		}
		p, ok := provByID[slot.ProviderID]
		if !ok || strings.TrimSpace(secrets[slot.ProviderID]) == "" {
			continue
		}
		if !providerSupportsModel(p, slot.Model) {
			continue
		}
		if entry, exists := sm.failoverRuntime.Targets[k]; exists && entry.CooldownEnd.After(now) {
			continue
		}
		return true
	}
	return false
}

type smallModelFallbackOpts struct {
	primaryProvider      SmallModelProvider
	primaryAPIKey        string
	primaryModel         string
	machine              string
	caller               string
	sysPrompt            string
	userPrompt           string
	maxTokens            int
	responseFormat       []byte
	responseDetails      *smallModelResponseDetails
	perAttemptTimeout    time.Duration
	backupAttemptTimeout time.Duration
	totalBudget          time.Duration
	validateReply        func(reply string) error
	observeAlerts        bool // observe on both primary success and failure
	alertOnAllFailed     bool // observe when failover ran (success resets streak; all-failed alerts)
}

type smallModelFallbackResult struct {
	Reply        string
	Provider     SmallModelProvider
	APIKey       string
	Model        string
	UsedBackup   bool
	SlotID       string
	SlotNumber   int
	Attempted    int
	BackupFailed int
}

type smallModelAllFailedError struct {
	cause        error
	backupFailed int
	safeSummary  string
}

func newSmallModelAllFailedError(cause error, backupFailed int, apiKey, proxyURL string) *smallModelAllFailedError {
	return &smallModelAllFailedError{
		cause:        cause,
		backupFailed: backupFailed,
		safeSummary:  summarizeSmallModelErrorForNotice(cause, apiKey, proxyURL),
	}
}

func (e *smallModelAllFailedError) Error() string {
	summary := e.safeSummary
	if summary == "" {
		summary = summarizeSmallModelErrorForNotice(e.cause, "", "")
	}
	if e.backupFailed > 0 {
		return fmt.Sprintf("主通道及 %d 个备用通道均失败：%s", e.backupFailed, summary)
	}
	return summary
}

func (e *smallModelAllFailedError) Unwrap() error { return e.cause }

func (sm *smallModelHost) logSwitchToBackup(primaryProv SmallModelProvider, primaryModel string, cand smallModelCandidate, primaryErr error, primaryKey string) {
	pName := orStr(primaryProv.Name, primaryProv.ID)
	bName := orStr(cand.Provider.Name, cand.Provider.ID)
	reason := summarizeSmallModelErrorForNotice(primaryErr, primaryKey, primaryProv.ProxyURL)
	if reason == "" {
		reason = "主通道冷却中"
	}
	summary := fmt.Sprintf("小模型已切至备用 #%d（%s / %s）：原主通道 %s / %s（%s）",
		cand.SlotNumber, bName, cand.Model, pName, primaryModel, reason)
	sm.logFailoverActivity(smallModelFailoverLogSwitch, summary, map[string]string{
		"primary_provider_id": primaryProv.ID,
		"primary_model":       primaryModel,
		"slot_id":             cand.SlotID,
		"backup_provider_id":  cand.Provider.ID,
		"backup_model":        cand.Model,
		"reason":              reason,
	})
}

func (sm *smallModelHost) logPrimaryRestored(primaryProv SmallModelProvider, primaryModel string, restored *smallModelTakeoverEntry) {
	if restored == nil {
		return
	}
	pName := orStr(primaryProv.Name, primaryProv.ID)
	summary := fmt.Sprintf("小模型主通道已恢复并切回：%s / %s", pName, primaryModel)
	sm.logFailoverActivity(smallModelFailoverLogRestore, summary, map[string]string{
		"provider_id": primaryProv.ID,
		"model":       primaryModel,
		"mode":        "auto",
	})
}

func (sm *smallModelHost) attemptBudgetContext(parent context.Context, machine string, perAttempt time.Duration) (context.Context, context.CancelFunc) {
	if perAttempt <= 0 {
		return parent, func() {}
	}
	budget := perAttempt
	if machine != "" && sm.supportsNodeLocalImages(machine) {
		budget += smallModelNodeTunnelHeadroom(perAttempt)
	}
	return context.WithTimeout(parent, budget)
}

func smallModelAttemptTimeout(budgetCtx context.Context, base, backup time.Duration, candIdx, totalCands int, isPrimary, primarySkipped bool) time.Duration {
	_ = primarySkipped
	attemptTO := base
	if !isPrimary && backup > 0 {
		attemptTO = backup
	}
	if dl, ok := budgetCtx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return 0
		}
		remaining := totalCands - candIdx
		if remaining > 1 {
			if attemptTO <= 0 || attemptTO >= rem {
				share := rem / time.Duration(remaining)
				if share > 0 {
					attemptTO = share
				}
			}
		} else if attemptTO > rem {
			attemptTO = 0
		}
	}
	return attemptTO
}

var errSmallModelCandidateStale = errors.New("小模型候选通道配置已变更")

// verifyCandidateBeforeSend re-checks live failover policy, provider existence,
// model availability, API key equality, and provider config epoch right before
// an outbound attempt is dispatched. Callers skip any candidate that no longer
// matches so credentials disabled, deleted, or rotated while an earlier attempt
// was in flight are never sent.
func (sm *smallModelHost) verifyCandidateBeforeSend(cand smallModelCandidate) bool {
	if sm == nil {
		return false
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if cand.ConfigEpoch != 0 && sm.currentProviderEpochLocked(cand.Provider.ID) != cand.ConfigEpoch {
		return false
	}
	var liveProv SmallModelProvider
	found := false
	for _, p := range sm.providers {
		if p.ID == cand.Provider.ID {
			liveProv = p
			found = true
			break
		}
	}
	if !found ||
		liveProv.Protocol != cand.Provider.Protocol ||
		liveProv.BaseURL != cand.Provider.BaseURL ||
		liveProv.ProxyURL != cand.Provider.ProxyURL ||
		!providerSupportsModel(liveProv, cand.Model) {
		return false
	}
	secrets := sm.readSecretsLocked()
	liveKey := strings.TrimSpace(secrets[cand.Provider.ID])
	wantKey := strings.TrimSpace(cand.APIKey)
	if liveKey != wantKey {
		return false
	}
	if !cand.IsPrimary && liveKey == "" {
		return false
	}
	if !cand.IsPrimary {
		if !sm.failoverPolicy.Enabled {
			return false
		}
		matched := false
		for _, slot := range sm.failoverPolicy.Chain {
			if slot.Enabled && slot.ID == cand.SlotID && slot.ProviderID == cand.Provider.ID && slot.Model == cand.Model {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// callWithFallback runs a non-streaming small-model call with the global
// fallback chain when enabled and at least one runnable distinct backup exists.
// Otherwise it executes the exact single-provider call path with zero extra state.
func (sm *smallModelHost) callWithFallback(ctx context.Context, opts smallModelFallbackOpts) (smallModelFallbackResult, error) {
	primary := opts.primaryProvider
	primaryModel := strings.TrimSpace(opts.primaryModel)

	if !sm.shouldUseFailoverFor(primary.ID, primaryModel) {
		if ctx.Err() != nil {
			return smallModelFallbackResult{Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 0}, ctx.Err()
		}
		budgetCtx := ctx
		budgetCancel := func() {}
		if opts.totalBudget > 0 {
			budgetCtx, budgetCancel = context.WithTimeout(ctx, opts.totalBudget)
		}
		defer budgetCancel()
		callCtx, cancel := sm.attemptBudgetContext(budgetCtx, opts.machine, opts.perAttemptTimeout)
		defer cancel()
		reply, err := sm.callProtocol(callCtx, smallModelCall{
			proto:           primary.Protocol,
			baseURL:         primary.BaseURL,
			proxyURL:        primary.ProxyURL,
			machine:         opts.machine,
			apiKey:          opts.primaryAPIKey,
			model:           primaryModel,
			sysPrompt:       opts.sysPrompt,
			userPrompt:      opts.userPrompt,
			maxTokens:       opts.maxTokens,
			upstreamTimeout: opts.perAttemptTimeout,
			responseFormat:  opts.responseFormat,
			responseDetails: opts.responseDetails,
		})
		if err == nil && opts.validateReply != nil {
			if verr := opts.validateReply(reply); verr != nil {
				err = verr
			}
		}
		if err != nil {
			if (opts.observeAlerts || opts.alertOnAllFailed) && !isContextCanceledOnly(ctx.Err()) {
				sm.observeCallOutcome(smallModelOutcome{
					providerID: primary.ID, providerName: primary.Name, model: primaryModel,
					machine: opts.machine, caller: opts.caller,
					apiKey: opts.primaryAPIKey, proxyURL: primary.ProxyURL, err: err,
				})
			}
			return smallModelFallbackResult{Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 1}, err
		}
		if opts.observeAlerts || opts.alertOnAllFailed {
			sm.observeCallOutcome(smallModelOutcome{
				providerID: primary.ID, providerName: primary.Name, model: primaryModel,
				machine: opts.machine, caller: opts.caller,
			})
		}
		return smallModelFallbackResult{
			Reply: reply, Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 1,
		}, nil
	}

	if ctx.Err() != nil {
		return smallModelFallbackResult{Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 0}, ctx.Err()
	}

	plan := sm.resolveFailoverPlan(primary.ID, primaryModel, false)
	defer plan.Release()
	candidates := plan.Candidates
	if len(candidates) == 0 {
		candidates = []smallModelCandidate{{
			IsPrimary: true, Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel,
			ConfigEpoch: sm.providerEpoch(primary.ID),
		}}
	}

	budgetCtx := ctx
	budgetCancel := func() {}
	if opts.totalBudget > 0 {
		budgetCtx, budgetCancel = context.WithTimeout(ctx, opts.totalBudget)
	}
	defer budgetCancel()

	primarySkipped := plan.PrimaryCooling || plan.PrimaryManual || plan.PrimaryProbeBusy
	var firstPrimaryErr error
	var lastErr error
	var lastProv SmallModelProvider = primary
	var lastKey string = opts.primaryAPIKey
	attempted := 0
	backupFailed := 0

	for idx, cand := range candidates {
		if ctx.Err() != nil {
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			break
		}
		if budgetCtx.Err() != nil {
			if lastErr == nil {
				lastErr = budgetCtx.Err()
			}
			break
		}
		if !sm.verifyCandidateBeforeSend(cand) {
			continue
		}
		attempted++
		lastProv, lastKey = cand.Provider, cand.APIKey

		attemptTO := smallModelAttemptTimeout(budgetCtx, opts.perAttemptTimeout, opts.backupAttemptTimeout, idx, len(candidates), cand.IsPrimary, primarySkipped)
		callCtx, cancel := sm.attemptBudgetContext(budgetCtx, opts.machine, attemptTO)
		call := smallModelCall{
			proto:           cand.Provider.Protocol,
			baseURL:         cand.Provider.BaseURL,
			proxyURL:        cand.Provider.ProxyURL,
			machine:         opts.machine,
			apiKey:          cand.APIKey,
			model:           cand.Model,
			sysPrompt:       opts.sysPrompt,
			userPrompt:      opts.userPrompt,
			maxTokens:       opts.maxTokens,
			upstreamTimeout: attemptTO,
		}
		if cand.Provider.Protocol == smallModelProtoOpenAIResponses && len(opts.responseFormat) > 0 {
			call.responseFormat = opts.responseFormat
			call.responseDetails = opts.responseDetails
		}
		reply, err := sm.callProtocol(callCtx, call)
		cancel()
		if err == nil && opts.validateReply != nil {
			if verr := opts.validateReply(reply); verr != nil {
				err = &smallModelCallError{
					message: verr.Error(),
					failure: smallModelCallInvalidReply,
					cause:   verr,
				}
			}
		}
		if err == nil {
			if cand.IsPrimary {
				restored := sm.recordPrimarySuccessWithEpoch(cand.Provider.ID, cand.Model, cand.ConfigEpoch)
				sm.logPrimaryRestored(cand.Provider, cand.Model, restored)
				if opts.observeAlerts || opts.alertOnAllFailed {
					sm.observeCallOutcome(smallModelOutcome{
						providerID: cand.Provider.ID, providerName: cand.Provider.Name, model: cand.Model,
						machine: opts.machine, caller: opts.caller,
					})
				}
				return smallModelFallbackResult{
					Reply: reply, Provider: cand.Provider, APIKey: cand.APIKey, Model: cand.Model,
					UsedBackup: false, Attempted: attempted,
				}, nil
			}
			if sm.recordBackupSuccess(primary.ID, primaryModel, cand, firstPrimaryErr, opts.primaryAPIKey, primary.ProxyURL) {
				sm.logSwitchToBackup(primary, primaryModel, cand, firstPrimaryErr, opts.primaryAPIKey)
			}
			// Backup handled the call cleanly: break failure streak silently without
			// falsely marking the cooling primary itself as recovered.
			if opts.observeAlerts || opts.alertOnAllFailed {
				sm.observeCallOutcome(smallModelOutcome{
					providerID: primary.ID, providerName: primary.Name, model: primaryModel,
					machine: opts.machine, caller: opts.caller,
					backupHandled: true, primaryFailed: firstPrimaryErr != nil,
				})
			}
			return smallModelFallbackResult{
				Reply: reply, Provider: cand.Provider, APIKey: cand.APIKey, Model: cand.Model,
				UsedBackup: true, SlotID: cand.SlotID, SlotNumber: cand.SlotNumber,
				Attempted: attempted, BackupFailed: backupFailed,
			}, nil
		}

		lastErr = err
		if cand.IsPrimary {
			firstPrimaryErr = err
		} else {
			backupFailed++
		}
		// Never fail over or cool when the caller itself canceled or its own
		// outer deadline expired.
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
		sm.recordTargetFailureWithEpoch(cand.Provider.ID, cand.Model, cand.APIKey, cand.Provider.ProxyURL, err, cand.ConfigEpoch, forceCool)
		if budgetCtx.Err() != nil {
			break
		}
	}

	if lastErr == nil {
		lastErr = errors.New("小模型调用失败")
	}
	reportErr := lastErr
	if backupFailed > 0 {
		if _, _, isTunnel := isSmallModelTunnelFailure(lastErr); !isTunnel {
			reportErr = newSmallModelAllFailedError(lastErr, backupFailed, lastKey, lastProv.ProxyURL)
		}
	}
	if (opts.observeAlerts || opts.alertOnAllFailed) && attempted > 0 && !isContextCanceledOnly(ctx.Err()) {
		alertErr := firstPrimaryErr
		if _, _, lastIsTunnel := isSmallModelTunnelFailure(lastErr); lastIsTunnel {
			alertErr = lastErr
		} else if alertErr == nil {
			alertErr = lastErr
		}
		if backupFailed > 0 {
			if _, _, isTunnel := isSmallModelTunnelFailure(alertErr); !isTunnel {
				alertErr = newSmallModelAllFailedError(alertErr, backupFailed, opts.primaryAPIKey, primary.ProxyURL)
			}
		}
		sm.observeCallOutcome(smallModelOutcome{
			providerID: primary.ID, providerName: primary.Name, model: primaryModel,
			machine: opts.machine, caller: opts.caller,
			apiKey: opts.primaryAPIKey, proxyURL: primary.ProxyURL, err: alertErr,
		})
	}
	return smallModelFallbackResult{
		Provider: lastProv, APIKey: lastKey, Model: primaryModel,
		Attempted: attempted, BackupFailed: backupFailed,
	}, reportErr
}

// callStreamWithFallback runs a streaming small-model call with failover ONLY
// before the first delta has been emitted (emitted == false). Once any chunk is
// emitted to the client, fallback is locked out to avoid splicing two models.
func (sm *smallModelHost) callStreamWithFallback(
	ctx context.Context,
	opts smallModelFallbackOpts,
	onStart func(model string) error,
	onDelta func(delta string) error,
) (res smallModelFallbackResult, emitted bool, err error) {
	primary := opts.primaryProvider
	primaryModel := strings.TrimSpace(opts.primaryModel)

	if !sm.shouldUseFailoverFor(primary.ID, primaryModel) {
		if ctx.Err() != nil {
			return smallModelFallbackResult{Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 0}, false, ctx.Err()
		}
		budgetCtx := ctx
		budgetCancel := func() {}
		if opts.totalBudget > 0 {
			budgetCtx, budgetCancel = context.WithTimeout(ctx, opts.totalBudget)
		}
		defer budgetCancel()
		callCtx, cancel := sm.attemptBudgetContext(budgetCtx, opts.machine, opts.perAttemptTimeout)
		defer cancel()
		started := false
		clientWriteErr := false
		reply, callErr := sm.callProtocolStream(callCtx, smallModelCall{
			proto:           primary.Protocol,
			baseURL:         primary.BaseURL,
			proxyURL:        primary.ProxyURL,
			machine:         opts.machine,
			apiKey:          opts.primaryAPIKey,
			model:           primaryModel,
			sysPrompt:       opts.sysPrompt,
			userPrompt:      opts.userPrompt,
			maxTokens:       opts.maxTokens,
			upstreamTimeout: opts.perAttemptTimeout,
		}, func(delta string) error {
			if delta == "" {
				return nil
			}
			if !started {
				started = true
				if onStart != nil {
					if serr := onStart(primaryModel); serr != nil {
						clientWriteErr = true
						return serr
					}
				}
			}
			emitted = true
			if onDelta != nil {
				if derr := onDelta(delta); derr != nil {
					clientWriteErr = true
					return derr
				}
			}
			return nil
		})
		if opts.observeAlerts || opts.alertOnAllFailed {
			if callErr == nil {
				sm.observeCallOutcome(smallModelOutcome{
					providerID: primary.ID, providerName: primary.Name, model: primaryModel,
					machine: opts.machine, caller: opts.caller,
				})
			} else if !emitted && !clientWriteErr && !isContextCanceledOnly(ctx.Err()) && !errors.Is(callErr, errSmallModelTruncated) {
				sm.observeCallOutcome(smallModelOutcome{
					providerID: primary.ID, providerName: primary.Name, model: primaryModel,
					machine: opts.machine, caller: opts.caller,
					apiKey: opts.primaryAPIKey, proxyURL: primary.ProxyURL, err: callErr,
				})
			}
		}
		return smallModelFallbackResult{
			Reply: reply, Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 1,
		}, emitted, callErr
	}

	if ctx.Err() != nil {
		return smallModelFallbackResult{Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel, Attempted: 0}, false, ctx.Err()
	}

	plan := sm.resolveFailoverPlan(primary.ID, primaryModel, false)
	defer plan.Release()
	candidates := plan.Candidates
	if len(candidates) == 0 {
		candidates = []smallModelCandidate{{
			IsPrimary: true, Provider: primary, APIKey: opts.primaryAPIKey, Model: primaryModel,
			ConfigEpoch: sm.providerEpoch(primary.ID),
		}}
	}

	budgetCtx := ctx
	budgetCancel := func() {}
	if opts.totalBudget > 0 {
		budgetCtx, budgetCancel = context.WithTimeout(ctx, opts.totalBudget)
	}
	defer budgetCancel()

	primarySkipped := plan.PrimaryCooling || plan.PrimaryManual || plan.PrimaryProbeBusy
	var firstPrimaryErr error
	var lastErr error
	var lastReply string
	var lastModel string = primaryModel
	attempted := 0
	backupFailed := 0
	anyClientWriteErr := false

	for idx, cand := range candidates {
		if ctx.Err() != nil {
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			break
		}
		if budgetCtx.Err() != nil {
			if lastErr == nil {
				lastErr = budgetCtx.Err()
			}
			break
		}
		if !sm.verifyCandidateBeforeSend(cand) {
			continue
		}
		attempted++
		lastModel = cand.Model
		attemptTO := smallModelAttemptTimeout(budgetCtx, opts.perAttemptTimeout, opts.backupAttemptTimeout, idx, len(candidates), cand.IsPrimary, primarySkipped)
		callCtx, cancel := sm.attemptBudgetContext(budgetCtx, opts.machine, attemptTO)
		started := false
		candEmitted := false
		clientWriteErr := false
		reply, callErr := sm.callProtocolStream(callCtx, smallModelCall{
			proto:           cand.Provider.Protocol,
			baseURL:         cand.Provider.BaseURL,
			proxyURL:        cand.Provider.ProxyURL,
			machine:         opts.machine,
			apiKey:          cand.APIKey,
			model:           cand.Model,
			sysPrompt:       opts.sysPrompt,
			userPrompt:      opts.userPrompt,
			maxTokens:       opts.maxTokens,
			upstreamTimeout: attemptTO,
		}, func(delta string) error {
			if delta == "" {
				return nil
			}
			if !started {
				started = true
				if onStart != nil {
					if serr := onStart(cand.Model); serr != nil {
						clientWriteErr = true
						return serr
					}
				}
			}
			candEmitted = true
			emitted = true
			if onDelta != nil {
				if derr := onDelta(delta); derr != nil {
					clientWriteErr = true
					return derr
				}
			}
			return nil
		})
		cancel()
		lastReply = reply
		if callErr == nil {
			if cand.IsPrimary {
				restored := sm.recordPrimarySuccessWithEpoch(cand.Provider.ID, cand.Model, cand.ConfigEpoch)
				sm.logPrimaryRestored(cand.Provider, cand.Model, restored)
				if opts.observeAlerts || opts.alertOnAllFailed {
					sm.observeCallOutcome(smallModelOutcome{
						providerID: cand.Provider.ID, providerName: cand.Provider.Name, model: cand.Model,
						machine: opts.machine, caller: opts.caller,
					})
				}
				return smallModelFallbackResult{
					Reply: reply, Provider: cand.Provider, APIKey: cand.APIKey, Model: cand.Model,
					UsedBackup: false, Attempted: attempted,
				}, emitted, nil
			}
			if sm.recordBackupSuccess(primary.ID, primaryModel, cand, firstPrimaryErr, opts.primaryAPIKey, primary.ProxyURL) {
				sm.logSwitchToBackup(primary, primaryModel, cand, firstPrimaryErr, opts.primaryAPIKey)
			}
			if opts.observeAlerts || opts.alertOnAllFailed {
				sm.observeCallOutcome(smallModelOutcome{
					providerID: primary.ID, providerName: primary.Name, model: primaryModel,
					machine: opts.machine, caller: opts.caller,
					backupHandled: true, primaryFailed: firstPrimaryErr != nil,
				})
			}
			return smallModelFallbackResult{
				Reply: reply, Provider: cand.Provider, APIKey: cand.APIKey, Model: cand.Model,
				UsedBackup: true, SlotID: cand.SlotID, SlotNumber: cand.SlotNumber,
				Attempted: attempted, BackupFailed: backupFailed,
			}, emitted, nil
		}

		lastErr = callErr
		if cand.IsPrimary {
			firstPrimaryErr = callErr
		} else {
			backupFailed++
		}
		// Never cool or fail over on client disconnect / write error / parent ctx expiry.
		if clientWriteErr {
			anyClientWriteErr = true
			break
		}
		if ctx.Err() != nil {
			break
		}
		// Never fail over once partial text has been emitted, or on truncation/tunnel.
		if candEmitted || errors.Is(callErr, errSmallModelTruncated) {
			if candEmitted {
				sm.recordTargetFailureWithEpoch(cand.Provider.ID, cand.Model, cand.APIKey, cand.Provider.ProxyURL, callErr, cand.ConfigEpoch, false)
			}
			break
		}
		if _, _, isTunnel := isSmallModelTunnelFailure(callErr); isTunnel {
			break
		}
		action, _, _ := classifySmallModelFailoverError(callErr)
		if action == smFailoverNone {
			break
		}
		forceCool := cand.IsPrimary && plan.PrimaryProbeReserved
		sm.recordTargetFailureWithEpoch(cand.Provider.ID, cand.Model, cand.APIKey, cand.Provider.ProxyURL, callErr, cand.ConfigEpoch, forceCool)
		if budgetCtx.Err() != nil {
			break
		}
	}

	if lastErr == nil {
		lastErr = errors.New("小模型流式调用失败")
	}
	if (opts.observeAlerts || opts.alertOnAllFailed) && attempted > 0 && !emitted && !anyClientWriteErr && !isContextCanceledOnly(ctx.Err()) && !errors.Is(lastErr, errSmallModelTruncated) {
		alertErr := firstPrimaryErr
		if _, _, lastIsTunnel := isSmallModelTunnelFailure(lastErr); lastIsTunnel {
			alertErr = lastErr
		} else if alertErr == nil {
			alertErr = lastErr
		}
		if backupFailed > 0 {
			if _, _, isTunnel := isSmallModelTunnelFailure(alertErr); !isTunnel {
				alertErr = newSmallModelAllFailedError(alertErr, backupFailed, opts.primaryAPIKey, primary.ProxyURL)
			}
		}
		sm.observeCallOutcome(smallModelOutcome{
			providerID: primary.ID, providerName: primary.Name, model: primaryModel,
			machine: opts.machine, caller: opts.caller,
			apiKey: opts.primaryAPIKey, proxyURL: primary.ProxyURL, err: alertErr,
		})
	}
	return smallModelFallbackResult{
		Reply: lastReply, Provider: primary, APIKey: opts.primaryAPIKey, Model: lastModel,
		Attempted: attempted, BackupFailed: backupFailed,
	}, emitted, lastErr
}
