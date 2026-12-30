package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	smallModelFailoverPolicyKVKey  = "small_model_failover"
	smallModelFailoverRuntimeKVKey = "small_model_failover_runtime"
	smallModelFailoverMaxSlots     = routerFallbackMaxSlots
	smallModelRetryAfterMin        = time.Minute
	smallModelRetryAfterMax        = 24 * time.Hour
	smallModelTransientCoolAfter   = 2
	smallModelMaxConcurrentProbes  = 3

	smallModelFailoverLogSwitch  = "small_model_failover"
	smallModelFailoverLogRestore = "small_model_failover_ok"
)

var errSmallModelFailoverConflict = errors.New("备用通道设置已在其他设备更新，请刷新后重试")

// SmallModelFallbackSlot is one ordered fallback entry referencing an existing
// small-model provider and model. API keys are never duplicated here.
type SmallModelFallbackSlot struct {
	ID         string `json:"id"`
	Enabled    bool   `json:"enabled"`
	ProviderID string `json:"provider_id"`
	Model      string `json:"model"`
}

// SmallModelFailoverPolicy is the single global fallback chain configured under
// Small Model settings and shared across all small-model callers.
type SmallModelFailoverPolicy struct {
	Version             uint64                   `json:"version"`
	Enabled             bool                     `json:"enabled"`
	BaseCooldownMinutes int                      `json:"base_cooldown_minutes,omitempty"`
	AutoRestore         bool                     `json:"auto_restore"`
	Chain               []SmallModelFallbackSlot `json:"chain,omitempty"`
}

func defaultSmallModelFailoverPolicy() SmallModelFailoverPolicy {
	return SmallModelFailoverPolicy{
		BaseCooldownMinutes: 15,
		AutoRestore:         true,
		Chain:               []SmallModelFallbackSlot{},
	}
}

func (p *SmallModelFailoverPolicy) UnmarshalJSON(data []byte) error {
	type policy SmallModelFailoverPolicy
	decoded := policy(defaultSmallModelFailoverPolicy())
	if strings.TrimSpace(string(data)) == "null" {
		return fmt.Errorf("small_model_failover must be an object")
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Chain == nil {
		decoded.Chain = []SmallModelFallbackSlot{}
	}
	*p = SmallModelFailoverPolicy(decoded)
	return nil
}

func (p SmallModelFailoverPolicy) clone() SmallModelFailoverPolicy {
	p.Chain = slices.Clone(p.Chain)
	if p.Chain == nil {
		p.Chain = []SmallModelFallbackSlot{}
	}
	return p
}

func (p *SmallModelFailoverPolicy) validate() error {
	if p.BaseCooldownMinutes == 0 {
		p.BaseCooldownMinutes = 15
	}
	if p.BaseCooldownMinutes < 5 || p.BaseCooldownMinutes > 60 {
		return fmt.Errorf("冷却设置超出范围（5–60 分钟）")
	}
	if len(p.Chain) > smallModelFailoverMaxSlots {
		return fmt.Errorf("最多配置 %d 个备用通道", smallModelFailoverMaxSlots)
	}
	seen := make(map[string]bool, len(p.Chain))
	for i := range p.Chain {
		slot := &p.Chain[i]
		slot.ID = strings.TrimSpace(slot.ID)
		slot.ProviderID = strings.TrimSpace(slot.ProviderID)
		slot.Model = strings.TrimSpace(slot.Model)
		if slot.ID == "" || !aliasNameRe.MatchString(slot.ID) || seen[slot.ID] {
			return fmt.Errorf("第 %d 个备用通道的标识无效或重复", i+1)
		}
		seen[slot.ID] = true
		if slot.ProviderID == "" || !smallModelProviderIDRe.MatchString(slot.ProviderID) {
			return fmt.Errorf("第 %d 个备用通道需要选择有效的提供方", i+1)
		}
		if slot.Model == "" || len(slot.Model) > 160 || strings.IndexFunc(slot.Model, unicode.IsControl) >= 0 {
			return fmt.Errorf("第 %d 个备用通道需要选择有效的模型", i+1)
		}
	}
	if p.Chain == nil {
		p.Chain = []SmallModelFallbackSlot{}
	}
	return nil
}

func smallModelTargetKey(providerID, model string) string {
	return strings.TrimSpace(providerID) + "\x00" + strings.TrimSpace(model)
}

type smallModelCooldownEntry struct {
	ProviderID           string        `json:"provider_id"`
	Model                string        `json:"model"`
	Reason               string        `json:"reason,omitempty"`
	ErrorSummary         string        `json:"error_summary,omitempty"`
	FailedAt             time.Time     `json:"failed_at,omitzero"`
	CooldownEnd          time.Time     `json:"cooldown_end,omitzero"`
	CooldownDuration     time.Duration `json:"cooldown_duration,omitempty"`
	CooldownSource       string        `json:"cooldown_source,omitempty"`
	ConsecutiveFailures  int           `json:"consecutive_failures,omitempty"`
	ConsecutiveCooldowns int           `json:"consecutive_cooldowns,omitempty"`
	LastProbeAt          time.Time     `json:"last_probe_at,omitzero"`
	LastProbeResult      string        `json:"last_probe_result,omitempty"` // healthy | limited | error
	LastProbeError       string        `json:"last_probe_error,omitempty"`
}

// smallModelTakeoverEntry records an active fallback takeover independently
// per primary (provider_id, model), so each caller restores to its own primary.
type smallModelTakeoverEntry struct {
	PrimaryProviderID string    `json:"primary_provider_id"`
	PrimaryModel      string    `json:"primary_model"`
	SlotID            string    `json:"slot_id"`
	BackupProviderID  string    `json:"backup_provider_id"`
	BackupModel       string    `json:"backup_model"`
	SwitchedAt        time.Time `json:"switched_at,omitzero"`
	Reason            string    `json:"reason,omitempty"`
	ErrorSummary      string    `json:"error_summary,omitempty"`
}

type smallModelFailoverRuntime struct {
	Targets   map[string]smallModelCooldownEntry `json:"targets,omitempty"`
	Takeovers map[string]smallModelTakeoverEntry `json:"takeovers,omitempty"`
}

func (rt smallModelFailoverRuntime) clone() smallModelFailoverRuntime {
	rt.Targets = maps.Clone(rt.Targets)
	rt.Takeovers = maps.Clone(rt.Takeovers)
	return rt
}

type smallModelProbeOutcome struct {
	status       string
	latencyMs    int64
	errSummary   string
	cooldownEnd  time.Time
	err          error
	configEpoch  uint64
}

type smallModelProbeFlight struct {
	done    chan struct{}
	res     smallModelProbeOutcome
	waiters int
	cancel  context.CancelFunc
}

type smallModelFailoverAction uint8

const (
	smFailoverNone smallModelFailoverAction = iota
	smFailoverImmediateCool
	smFailoverTransient
)

func smallModelIsQuotaMessage(msg string) bool {
	lower := strings.ToLower(msg)
	for _, token := range []string{
		"insufficient_quota", "quota_exceeded", "quota exceeded",
		"insufficient_balance", "insufficient balance", "credit balance is too low",
		"billing hard limit", "exceeded your current quota", "余额不足", "额度不足", "额度已用完",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// classifySmallModelFailoverError maps an inference error to its failover
// policy action without ever misclassifying node tunnel errors or cancellations
// as model/provider faults.
func classifySmallModelFailoverError(err error) (smallModelFailoverAction, string, time.Duration) {
	if err == nil {
		return smFailoverNone, "", 0
	}
	if _, _, isTunnel := isSmallModelTunnelFailure(err); isTunnel {
		return smFailoverNone, "", 0
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, errKBModelUnbound) || errors.Is(err, errKBRecoveryConflict) {
		return smFailoverNone, "", 0
	}
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		switch callErr.failure {
		case smallModelCallCanceled, smallModelCallLocalRequest, smallModelCallNodeIncompatible:
			return smFailoverNone, "", 0
		case smallModelCallModelNotFound:
			return smFailoverImmediateCool, "not_found", callErr.retryAfter
		case smallModelCallTimeout, smallModelCallUnattributedTimeout:
			return smFailoverTransient, "timeout", 0
		case smallModelCallNetwork:
			return smFailoverTransient, "network", 0
		case smallModelCallInvalidJSON, smallModelCallInvalidReply:
			return smFailoverTransient, "invalid_reply", 0
		}
		switch code := callErr.httpStatus; {
		case code == http.StatusPaymentRequired:
			return smFailoverImmediateCool, "quota", callErr.retryAfter
		case code == http.StatusTooManyRequests:
			if smallModelIsQuotaMessage(callErr.message) {
				return smFailoverImmediateCool, "quota", callErr.retryAfter
			}
			return smFailoverImmediateCool, "rate_limit", callErr.retryAfter
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			if smallModelIsQuotaMessage(callErr.message) {
				return smFailoverImmediateCool, "quota", callErr.retryAfter
			}
			return smFailoverImmediateCool, "auth", callErr.retryAfter
		case code == http.StatusNotFound:
			return smFailoverImmediateCool, "not_found", callErr.retryAfter
		case code == http.StatusBadRequest:
			if smallModelIsQuotaMessage(callErr.message) {
				return smFailoverImmediateCool, "quota", callErr.retryAfter
			}
			return smFailoverNone, "", 0
		case code == http.StatusRequestTimeout:
			return smFailoverTransient, "timeout", callErr.retryAfter
		case code >= 400 && code < 500:
			if smallModelIsQuotaMessage(callErr.message) {
				return smFailoverImmediateCool, "quota", callErr.retryAfter
			}
			return smFailoverNone, "", 0
		case code >= 500:
			return smFailoverTransient, "server", callErr.retryAfter
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return smFailoverTransient, "timeout", 0
	}
	if errors.Is(err, errKBInvalidJSON) {
		return smFailoverTransient, "invalid_reply", 0
	}
	if smallModelIsQuotaMessage(err.Error()) {
		return smFailoverImmediateCool, "quota", 0
	}
	return smFailoverTransient, "error", 0
}

// smallModelCooldownDuration reuses routerCooldownDuration's backoff ladder
// (base * [1, 4, 16, 48, 96], capped at 24h) when the upstream does not supply
// a Retry-After header.
func smallModelCooldownDuration(policy SmallModelFailoverPolicy, now time.Time, retryAfter time.Duration, previous int) (time.Duration, string) {
	if retryAfter > 0 {
		return min(max(retryAfter, smallModelRetryAfterMin), smallModelRetryAfterMax), "retry_after"
	}
	base := policy.BaseCooldownMinutes
	if base <= 0 {
		base = 15
	}
	dur := routerCooldownDuration(RouterFailoverPolicy{
		BaseCooldownMinutes: base,
		MaxCooldownHours:    24,
	}, now, time.Time{}, previous)
	return dur, "backoff_ladder"
}

func (sm *smallModelHost) nextEpochLocked() uint64 {
	sm.epochSeq++
	return sm.epochSeq
}

func (sm *smallModelHost) bumpProviderEpochLocked(providerID string) uint64 {
	ep := sm.nextEpochLocked()
	if providerID != "" {
		ensureMap(&sm.providerEpochs)
		sm.providerEpochs[providerID] = ep
	}
	return ep
}

func (sm *smallModelHost) currentProviderEpochLocked(providerID string) uint64 {
	if ep, ok := sm.providerEpochs[providerID]; ok {
		return ep
	}
	return sm.globalEpoch
}

func (sm *smallModelHost) providerEpoch(providerID string) uint64 {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.currentProviderEpochLocked(strings.TrimSpace(providerID))
}

func (sm *smallModelHost) probeSemaphore() chan struct{} {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.probeSem == nil {
		sm.probeSem = make(chan struct{}, smallModelMaxConcurrentProbes)
	}
	return sm.probeSem
}

func slotMatchesTakeover(policy SmallModelFailoverPolicy, tk smallModelTakeoverEntry) (int, bool) {
	if !policy.Enabled {
		return 0, false
	}
	for i, slot := range policy.Chain {
		if slot.Enabled && slot.ID == tk.SlotID &&
			slot.ProviderID == tk.BackupProviderID &&
			slot.Model == tk.BackupModel {
			return i + 1, true
		}
	}
	return 0, false
}

func (sm *smallModelHost) pruneInvalidTakeoversLocked() bool {
	if len(sm.failoverRuntime.Takeovers) == 0 {
		return false
	}
	changed := false
	for k, tk := range sm.failoverRuntime.Takeovers {
		if _, ok := slotMatchesTakeover(sm.failoverPolicy, tk); !ok {
			delete(sm.failoverRuntime.Takeovers, k)
			changed = true
		}
	}
	return changed
}

// reboundClockRollbackLocked detects backward wall-clock jumps (e.g. NTP or
// snapshot restore skew) where a recorded failure timestamp lies in the future
// or remaining cooldown exceeds 24h, and re-bounds the cooldown window to the
// original duration from now.
func (sm *smallModelHost) reboundClockRollbackLocked(now time.Time) bool {
	changed := false
	for k, entry := range sm.failoverRuntime.Targets {
		if entry.CooldownEnd.IsZero() {
			continue
		}
		rolledBack := (!entry.FailedAt.IsZero() && entry.FailedAt.After(now)) ||
			entry.CooldownEnd.Sub(now) > smallModelRetryAfterMax
		if !rolledBack {
			continue
		}
		dur := entry.CooldownDuration
		if dur <= 0 && !entry.FailedAt.IsZero() && entry.CooldownEnd.After(entry.FailedAt) {
			dur = entry.CooldownEnd.Sub(entry.FailedAt)
		}
		if dur <= 0 {
			base := sm.failoverPolicy.BaseCooldownMinutes
			if base <= 0 {
				base = 15
			}
			dur = time.Duration(base) * time.Minute
		}
		dur = min(max(dur, smallModelRetryAfterMin), smallModelRetryAfterMax)
		entry.FailedAt = now
		entry.CooldownEnd = now.Add(dur)
		entry.CooldownDuration = dur
		sm.failoverRuntime.Targets[k] = entry
		changed = true
	}
	for k, tk := range sm.failoverRuntime.Takeovers {
		if !tk.SwitchedAt.IsZero() && tk.SwitchedAt.After(now) {
			tk.SwitchedAt = now
			sm.failoverRuntime.Takeovers[k] = tk
			changed = true
		}
	}
	return changed
}

func (sm *smallModelHost) loadFailoverLocked() {
	sm.failoverPolicy = defaultSmallModelFailoverPolicy()
	sm.failoverRuntime = smallModelFailoverRuntime{}
	if sm.h == nil || sm.h.store == nil {
		return
	}
	if raw := sm.h.store.kv(smallModelFailoverPolicyKVKey); raw != "" {
		var p SmallModelFailoverPolicy
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			log.Printf("small-model: load failover policy: %v", err)
		} else {
			sm.failoverPolicy = p
		}
	}
	if raw := sm.h.store.kv(smallModelFailoverRuntimeKVKey); raw != "" {
		var rt smallModelFailoverRuntime
		if err := json.Unmarshal([]byte(raw), &rt); err != nil {
			log.Printf("small-model: load failover runtime: %v", err)
		} else {
			sm.failoverRuntime = rt
		}
	}
	changed := sm.reboundClockRollbackLocked(sm.now())
	if sm.pruneInvalidTakeoversLocked() {
		changed = true
	}
	if changed {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: persist normalized failover runtime: %v", err)
		}
	}
}

func (sm *smallModelHost) saveFailoverPolicyLocked() error {
	if sm.h == nil || sm.h.store == nil {
		return nil
	}
	b, err := json.Marshal(sm.failoverPolicy)
	if err != nil {
		return err
	}
	return sm.h.store.writeKV(smallModelFailoverPolicyKVKey, string(b))
}

func (sm *smallModelHost) saveFailoverRuntimeLocked() error {
	if sm.h == nil || sm.h.store == nil {
		return nil
	}
	b, err := json.Marshal(sm.failoverRuntime)
	if err != nil {
		return err
	}
	return sm.h.store.writeKV(smallModelFailoverRuntimeKVKey, string(b))
}

func (sm *smallModelHost) clearFailoverRuntimeForProviderLocked(providerID string) bool {
	if providerID == "" {
		return false
	}
	changed := false
	for k, entry := range sm.failoverRuntime.Targets {
		if entry.ProviderID == providerID {
			delete(sm.failoverRuntime.Targets, k)
			changed = true
		}
	}
	for k, tk := range sm.failoverRuntime.Takeovers {
		if tk.PrimaryProviderID == providerID || tk.BackupProviderID == providerID {
			delete(sm.failoverRuntime.Takeovers, k)
			changed = true
		}
	}
	return changed
}

func (sm *smallModelHost) pruneFailoverRuntimeForProviderModelsLocked(providerID string, models []string) bool {
	if providerID == "" || len(models) == 0 {
		return false
	}
	changed := false
	for k, entry := range sm.failoverRuntime.Targets {
		if entry.ProviderID == providerID && !slices.Contains(models, entry.Model) {
			delete(sm.failoverRuntime.Targets, k)
			changed = true
		}
	}
	for k, tk := range sm.failoverRuntime.Takeovers {
		if (tk.PrimaryProviderID == providerID && !slices.Contains(models, tk.PrimaryModel)) ||
			(tk.BackupProviderID == providerID && !slices.Contains(models, tk.BackupModel)) {
			delete(sm.failoverRuntime.Takeovers, k)
			changed = true
		}
	}
	return changed
}

func (sm *smallModelHost) failoverPolicySnapshot() SmallModelFailoverPolicy {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.failoverPolicy.clone()
}

func (sm *smallModelHost) saveFailoverPolicy(policy SmallModelFailoverPolicy) (SmallModelFailoverPolicy, error) {
	if err := policy.validate(); err != nil {
		return SmallModelFailoverPolicy{}, err
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if policy.Version != sm.failoverPolicy.Version {
		return SmallModelFailoverPolicy{}, errSmallModelFailoverConflict
	}
	prev := sm.failoverPolicy
	next := policy.clone()
	next.Version = sm.failoverPolicy.Version + 1
	sm.failoverPolicy = next
	if err := sm.saveFailoverPolicyLocked(); err != nil {
		sm.failoverPolicy = prev
		return SmallModelFailoverPolicy{}, err
	}
	if sm.pruneInvalidTakeoversLocked() {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: prune takeovers on policy save: %v", err)
		}
	}
	return sm.failoverPolicy.clone(), nil
}

func (sm *smallModelHost) failoverProviderRefCounts() map[string]int {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	counts := map[string]int{}
	for _, slot := range sm.failoverPolicy.Chain {
		if slot.ProviderID != "" {
			counts[slot.ProviderID]++
		}
	}
	return counts
}

type smallModelCandidate struct {
	IsPrimary          bool
	SlotID             string
	SlotNumber         int
	Provider           SmallModelProvider
	APIKey             string
	Model              string
	TextOnly           bool
	ConfigEpoch        uint64
	PrimaryConfigEpoch uint64
}

type smallModelFailoverPlan struct {
	PrimaryKey           string
	PrimaryConfigEpoch   uint64
	PrimaryCooling       bool
	PrimaryManual        bool
	PrimaryProbeReserved bool
	PrimaryProbeBusy     bool
	Candidates           []smallModelCandidate
	TextOnlyFallback     []smallModelCandidate
	releaseOnce          *sync.Once
	releaseFn            func()
}

// Release frees any single-flight cooldown-expiry primary probe slot reserved
// by resolveFailoverPlan. Safe to call multiple times or on any plan.
func (p *smallModelFailoverPlan) Release() {
	if p == nil || p.releaseFn == nil {
		return
	}
	if p.releaseOnce != nil {
		p.releaseOnce.Do(p.releaseFn)
		return
	}
	p.releaseFn()
}

func (sm *smallModelHost) releasePrimaryProbe(pKey string, token uint64) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if cur, ok := sm.inFlightPrimaryProbes[pKey]; ok && cur == token {
		delete(sm.inFlightPrimaryProbes, pKey)
	}
}

func providerSupportsModel(p SmallModelProvider, model string) bool {
	if strings.TrimSpace(model) == "" {
		return false
	}
	if len(p.Models) == 0 {
		return true
	}
	return slices.Contains(p.Models, model)
}

// resolveFailoverPlan computes the ordered execution candidates for a caller's
// chosen primary (provider_id, model). Each primary tracks its cooldown
// independently, skips itself if present in the global fallback chain, allows
// at most one concurrent probe when cooldown expires, and prioritizes
// vision-capable backups when hasImages is true.
func (sm *smallModelHost) resolveFailoverPlan(primaryProviderID, primaryModel string, hasImages bool) smallModelFailoverPlan {
	now := sm.now()
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if sm.reboundClockRollbackLocked(now) {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: persist clock-rollback rebound in plan: %v", err)
		}
	}

	secrets := sm.readSecretsLocked()
	provByID := make(map[string]SmallModelProvider, len(sm.providers))
	for _, p := range sm.providers {
		cp := p
		cp.Models = slices.Clone(p.Models)
		cp.HasAPIKey = strings.TrimSpace(secrets[p.ID]) != ""
		provByID[p.ID] = cp
	}

	primaryProviderID = strings.TrimSpace(primaryProviderID)
	primaryModel = strings.TrimSpace(primaryModel)
	pKey := smallModelTargetKey(primaryProviderID, primaryModel)
	primaryEpoch := sm.currentProviderEpochLocked(primaryProviderID)
	plan := smallModelFailoverPlan{
		PrimaryKey:         pKey,
		PrimaryConfigEpoch: primaryEpoch,
	}

	primaryProv, hasPrimary := provByID[primaryProviderID]
	primaryCand := smallModelCandidate{
		IsPrimary:          true,
		Provider:           primaryProv,
		APIKey:             secrets[primaryProviderID],
		Model:              primaryModel,
		TextOnly:           sm.textOnlyModels[pKey],
		ConfigEpoch:        primaryEpoch,
		PrimaryConfigEpoch: primaryEpoch,
	}

	policy := sm.failoverPolicy
	if !policy.Enabled || len(policy.Chain) == 0 {
		if hasPrimary {
			plan.Candidates = []smallModelCandidate{primaryCand}
		}
		return plan
	}

	tEntry := sm.failoverRuntime.Targets[pKey]
	tk, hasRawTakeover := sm.failoverRuntime.Takeovers[pKey]
	hasValidTakeover := false
	if hasRawTakeover {
		if _, ok := slotMatchesTakeover(policy, tk); ok {
			if bProv, ok := provByID[tk.BackupProviderID]; ok && bProv.HasAPIKey && providerSupportsModel(bProv, tk.BackupModel) {
				hasValidTakeover = true
			}
		}
	}
	primaryCooling := !tEntry.CooldownEnd.IsZero() && now.Before(tEntry.CooldownEnd)
	primaryExpired := !tEntry.CooldownEnd.IsZero() && !now.Before(tEntry.CooldownEnd)
	primaryManual := !primaryCooling && hasValidTakeover && !policy.AutoRestore
	plan.PrimaryCooling = primaryCooling
	plan.PrimaryManual = primaryManual

	seen := map[string]bool{pKey: true}
	var visionBackups, textOnlyBackups []smallModelCandidate
	for i, slot := range policy.Chain {
		if !slot.Enabled {
			continue
		}
		sKey := smallModelTargetKey(slot.ProviderID, slot.Model)
		// Never retry the caller's own primary as a backup, and deduplicate slots.
		if seen[sKey] {
			continue
		}
		prov, ok := provByID[slot.ProviderID]
		if !ok || !prov.HasAPIKey || !providerSupportsModel(prov, slot.Model) {
			continue
		}
		bEntry := sm.failoverRuntime.Targets[sKey]
		if !bEntry.CooldownEnd.IsZero() && now.Before(bEntry.CooldownEnd) {
			continue
		}
		seen[sKey] = true
		cand := smallModelCandidate{
			SlotID:             slot.ID,
			SlotNumber:         i + 1,
			Provider:           prov,
			APIKey:             secrets[slot.ProviderID],
			Model:              slot.Model,
			TextOnly:           sm.textOnlyModels[sKey],
			ConfigEpoch:        sm.currentProviderEpochLocked(slot.ProviderID),
			PrimaryConfigEpoch: primaryEpoch,
		}
		if hasImages && cand.TextOnly {
			textOnlyBackups = append(textOnlyBackups, cand)
		} else {
			visionBackups = append(visionBackups, cand)
		}
	}

	hasAnyBackup := len(visionBackups) > 0 || len(textOnlyBackups) > 0

	// When cooldown has expired in auto-restore mode, admit ONLY one concurrent
	// probe for this primary while other concurrent callers keep using backups.
	// Tag the reservation with a unique monotonic token so a stale Release after
	// reloadFromDB can never drop a newer reservation.
	skipPrimaryForProbeBusy := false
	if hasPrimary && hasAnyBackup && primaryExpired && policy.AutoRestore && !primaryManual {
		if _, busy := sm.inFlightPrimaryProbes[pKey]; busy {
			skipPrimaryForProbeBusy = true
			plan.PrimaryProbeBusy = true
		} else {
			token := sm.nextEpochLocked()
			ensureMap(&sm.inFlightPrimaryProbes)
			sm.inFlightPrimaryProbes[pKey] = token
			plan.PrimaryProbeReserved = true
			plan.releaseOnce = &sync.Once{}
			plan.releaseFn = func() { sm.releasePrimaryProbe(pKey, token) }
		}
	}

	// Only skip primary when at least one eligible backup exists; if all backups
	// are unavailable or cooling, still allow trying primary as last resort.
	if hasPrimary && ((!primaryCooling && !primaryManual && !skipPrimaryForProbeBusy) || !hasAnyBackup) {
		plan.Candidates = append(plan.Candidates, primaryCand)
	}
	plan.Candidates = append(plan.Candidates, visionBackups...)
	if hasImages {
		plan.TextOnlyFallback = textOnlyBackups
	}
	return plan
}

// recordTargetFailure updates cooldown/failure counters for a target and
// returns whether the target entered or extended cooldown.
func (sm *smallModelHost) recordTargetFailure(providerID, model, apiKey, proxyURL string, err error) (smallModelCooldownEntry, bool) {
	return sm.recordTargetFailureWithEpoch(providerID, model, apiKey, proxyURL, err, 0, false)
}

func (sm *smallModelHost) recordTargetFailureWithEpoch(providerID, model, apiKey, proxyURL string, err error, expectedEpoch uint64, forceCool bool) (smallModelCooldownEntry, bool) {
	action, reason, retryAfter := classifySmallModelFailoverError(err)
	if action == smFailoverNone {
		return smallModelCooldownEntry{}, false
	}
	now := sm.now()
	providerID = strings.TrimSpace(providerID)
	model = strings.TrimSpace(model)
	key := smallModelTargetKey(providerID, model)
	summary := summarizeSmallModelErrorForNotice(err, apiKey, proxyURL)

	sm.mu.Lock()
	defer sm.mu.Unlock()
	if expectedEpoch != 0 && sm.currentProviderEpochLocked(providerID) != expectedEpoch {
		return smallModelCooldownEntry{}, false
	}
	ensureMap(&sm.failoverRuntime.Targets)
	entry := sm.failoverRuntime.Targets[key]
	entry.ProviderID = providerID
	entry.Model = model
	entry.Reason = reason
	entry.ErrorSummary = summary
	entry.FailedAt = now
	entry.ConsecutiveFailures++

	cooled := false
	if forceCool || action == smFailoverImmediateCool || entry.ConsecutiveFailures >= smallModelTransientCoolAfter {
		dur, src := smallModelCooldownDuration(sm.failoverPolicy, now, retryAfter, entry.ConsecutiveCooldowns)
		entry.CooldownEnd = now.Add(dur)
		entry.CooldownDuration = dur
		entry.CooldownSource = src
		entry.ConsecutiveCooldowns++
		cooled = true
	}
	sm.failoverRuntime.Targets[key] = entry
	if saveErr := sm.saveFailoverRuntimeLocked(); saveErr != nil {
		log.Printf("small-model: save failover runtime after failure: %v", saveErr)
	}
	return entry, cooled
}

// recordPrimarySuccess clears cooldown and active takeover for a primary
// target, returning the previous takeover entry if it just recovered.
func (sm *smallModelHost) recordPrimarySuccess(providerID, model string) *smallModelTakeoverEntry {
	return sm.recordPrimarySuccessWithEpoch(providerID, model, 0)
}

func (sm *smallModelHost) recordPrimarySuccessWithEpoch(providerID, model string, expectedEpoch uint64) *smallModelTakeoverEntry {
	providerID = strings.TrimSpace(providerID)
	model = strings.TrimSpace(model)
	key := smallModelTargetKey(providerID, model)
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if expectedEpoch != 0 && sm.currentProviderEpochLocked(providerID) != expectedEpoch {
		return nil
	}
	var restored *smallModelTakeoverEntry
	changed := false
	if tk, ok := sm.failoverRuntime.Takeovers[key]; ok {
		cp := tk
		restored = &cp
		delete(sm.failoverRuntime.Takeovers, key)
		changed = true
	}
	if _, ok := sm.failoverRuntime.Targets[key]; ok {
		delete(sm.failoverRuntime.Targets, key)
		changed = true
	}
	if changed {
		sm.bumpRestoreEpochLocked(key)
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after recovery: %v", err)
		}
	}
	return restored
}

func (sm *smallModelHost) bumpRestoreEpochLocked(key string) uint64 {
	if sm == nil || key == "" {
		return 0
	}
	ensureMap(&sm.restoreEpochs)
	sm.restoreEpochs[key]++
	return sm.restoreEpochs[key]
}

func (sm *smallModelHost) bumpRestoreEpoch(key string) uint64 {
	if sm == nil || key == "" {
		return 0
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.bumpRestoreEpochLocked(key)
}

func (sm *smallModelHost) restoreEpochSnapshot(providerID, model string) uint64 {
	if sm == nil {
		return 0
	}
	key := smallModelTargetKey(strings.TrimSpace(providerID), strings.TrimSpace(model))
	if key == "" {
		return 0
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.restoreEpochs[key]
}

func (sm *smallModelHost) remoteHubProviderEpoch(providerID string) uint64 {
	if sm == nil {
		return 0
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if ep := sm.hubProviderEpochs[providerID]; ep != 0 {
		return ep
	}
	return sm.currentProviderEpochLocked(providerID)
}

func (sm *smallModelHost) remoteRestoreEpoch(providerID, model string) uint64 {
	if sm == nil {
		return 0
	}
	key := smallModelTargetKey(strings.TrimSpace(providerID), strings.TrimSpace(model))
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.appliedRestoreEpochs[key]
}

// verifyCandidateLive atomically verifies under sm.mu that the policy version,
// primary/candidate provider config epochs, secrets, and slot binding still
// match the snapshot captured when the failover plan was built. Used right
// before each KB upstream attempt so an in-flight config update removing a
// backup slot or rotating/revoking a key never dispatches stale credentials.
func (sm *smallModelHost) verifyCandidateLive(policyVersion uint64, primaryProviderID, primaryModel string, primaryEpoch uint64, cand smallModelCandidate) bool {
	if sm == nil {
		return false
	}
	primaryProviderID = strings.TrimSpace(primaryProviderID)
	primaryModel = strings.TrimSpace(primaryModel)
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if policyVersion != 0 && sm.failoverPolicy.Version != policyVersion {
		return false
	}
	if primaryEpoch != 0 && sm.currentProviderEpochLocked(primaryProviderID) != primaryEpoch {
		return false
	}
	secrets := sm.readSecretsLocked()
	var pFound, cFound bool
	var pProv, cProv SmallModelProvider
	for _, p := range sm.providers {
		if p.ID == primaryProviderID {
			pProv = p
			pFound = true
		}
		if p.ID == cand.Provider.ID {
			cProv = p
			cFound = true
		}
	}
	if !pFound || strings.TrimSpace(secrets[primaryProviderID]) == "" || !providerSupportsModel(pProv, primaryModel) {
		return false
	}
	if !cFound || strings.TrimSpace(secrets[cand.Provider.ID]) == "" || secrets[cand.Provider.ID] != cand.APIKey || !providerSupportsModel(cProv, cand.Model) {
		return false
	}
	if cand.ConfigEpoch != 0 && sm.currentProviderEpochLocked(cand.Provider.ID) != cand.ConfigEpoch {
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

// recordBackupSuccess clears any stale failure counters on a backup target and
// records the primary->backup takeover when a primary failed over to it.
// Returns true when this call represents a new takeover or backup change.
func (sm *smallModelHost) recordBackupSuccess(primaryProviderID, primaryModel string, cand smallModelCandidate, primaryErr error, primaryKey, primaryProxy string) bool {
	now := sm.now()
	primaryProviderID = strings.TrimSpace(primaryProviderID)
	primaryModel = strings.TrimSpace(primaryModel)
	pKey := smallModelTargetKey(primaryProviderID, primaryModel)
	bKey := smallModelTargetKey(cand.Provider.ID, cand.Model)
	_, reason, _ := classifySmallModelFailoverError(primaryErr)
	summary := summarizeSmallModelErrorForNotice(primaryErr, primaryKey, primaryProxy)

	sm.mu.Lock()
	defer sm.mu.Unlock()
	// Verify BOTH primary and backup config epochs and active bindings BEFORE
	// making any state mutation; discard stale in-flight results completely so
	// an old key's backup completion cannot re-enter takeover or stick manual mode.
	backupEpochOK := cand.ConfigEpoch == 0 || sm.currentProviderEpochLocked(cand.Provider.ID) == cand.ConfigEpoch
	primaryEpochOK := cand.PrimaryConfigEpoch == 0 || sm.currentProviderEpochLocked(primaryProviderID) == cand.PrimaryConfigEpoch
	if !primaryEpochOK || !backupEpochOK {
		return false
	}
	secrets := sm.readSecretsLocked()
	var bProv SmallModelProvider
	var bFound bool
	for _, p := range sm.providers {
		if p.ID == cand.Provider.ID {
			bProv = p
			bFound = true
			break
		}
	}
	if !bFound || strings.TrimSpace(secrets[cand.Provider.ID]) == "" || !providerSupportsModel(bProv, cand.Model) {
		return false
	}
	changed := false
	if _, ok := sm.failoverRuntime.Targets[bKey]; ok {
		delete(sm.failoverRuntime.Targets, bKey)
		changed = true
	}
	tk := smallModelTakeoverEntry{
		PrimaryProviderID: primaryProviderID,
		PrimaryModel:      primaryModel,
		SlotID:            cand.SlotID,
		BackupProviderID:  cand.Provider.ID,
		BackupModel:       cand.Model,
		SwitchedAt:        now,
		Reason:            reason,
		ErrorSummary:      summary,
	}
	// Only record takeover if the slot still matches the active policy.
	if _, ok := slotMatchesTakeover(sm.failoverPolicy, tk); !ok {
		if changed {
			if err := sm.saveFailoverRuntimeLocked(); err != nil {
				log.Printf("small-model: save failover runtime after backup success: %v", err)
			}
		}
		return false
	}
	ensureMap(&sm.failoverRuntime.Takeovers)
	prev, existed := sm.failoverRuntime.Takeovers[pKey]
	newlySwitched := !existed || prev.SlotID != cand.SlotID || prev.BackupProviderID != cand.Provider.ID || prev.BackupModel != cand.Model
	if newlySwitched {
		sm.failoverRuntime.Takeovers[pKey] = tk
		changed = true
	}
	if changed {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after takeover: %v", err)
		}
	}
	return newlySwitched
}

// applyRemoteFailoverEvent mirrors a remote KB owner's failover transition
// into Hub's runtime state and quiet Activity Log without triggering alerts.
// All policy version, Hub-issued provider/restore epoch, and takeover identity
// checks plus runtime mutations execute under a single sm.mu lock; version-0
// and stale events are silently rejected.
func (sm *smallModelHost) applyRemoteFailoverEvent(ev kbFailoverEvent) {
	if sm == nil || ev.PrimaryProviderID == "" || ev.PrimaryModel == "" || ev.PolicyVersion == 0 {
		return
	}
	pKey := smallModelTargetKey(ev.PrimaryProviderID, ev.PrimaryModel)
	switch ev.Kind {
	case "switch":
		now := sm.now()
		sm.mu.Lock()
		if !sm.failoverPolicy.Enabled || ev.PolicyVersion != sm.failoverPolicy.Version {
			sm.mu.Unlock()
			return
		}
		if ev.PrimaryEpoch == 0 || ev.PrimaryEpoch != sm.currentProviderEpochLocked(ev.PrimaryProviderID) {
			sm.mu.Unlock()
			return
		}
		if ev.BackupEpoch == 0 || ev.BackupEpoch != sm.currentProviderEpochLocked(ev.BackupProviderID) {
			sm.mu.Unlock()
			return
		}
		if ev.RestoreEpoch != sm.restoreEpochs[pKey] {
			sm.mu.Unlock()
			return
		}
		errSummary := clip(oneLine(ev.ErrorSummary), 120)
		tk := smallModelTakeoverEntry{
			PrimaryProviderID: ev.PrimaryProviderID,
			PrimaryModel:      ev.PrimaryModel,
			SlotID:            ev.SlotID,
			BackupProviderID:  ev.BackupProviderID,
			BackupModel:       ev.BackupModel,
			SwitchedAt:        now,
			Reason:            ev.Reason,
			ErrorSummary:      errSummary,
		}
		slotNum, matchesPolicy := slotMatchesTakeover(sm.failoverPolicy, tk)
		if !matchesPolicy {
			sm.mu.Unlock()
			return
		}
		secrets := sm.readSecretsLocked()
		var pName, bName string
		var bProv SmallModelProvider
		var bFound bool
		for _, p := range sm.providers {
			if p.ID == ev.PrimaryProviderID {
				pName = p.Name
			}
			if p.ID == ev.BackupProviderID {
				bName = p.Name
				bProv = p
				bFound = true
			}
		}
		if !bFound || strings.TrimSpace(secrets[ev.BackupProviderID]) == "" || !providerSupportsModel(bProv, ev.BackupModel) {
			sm.mu.Unlock()
			return
		}

		ensureMap(&sm.failoverRuntime.Targets)
		tEntry := sm.failoverRuntime.Targets[pKey]
		tEntry.ProviderID = ev.PrimaryProviderID
		tEntry.Model = ev.PrimaryModel
		if ev.Reason != "" {
			tEntry.Reason = ev.Reason
		}
		if errSummary != "" {
			tEntry.ErrorSummary = errSummary
		}
		cdEnd := ev.CooldownEnd
		if cdEnd.After(now.Add(smallModelRetryAfterMax)) {
			cdEnd = now.Add(smallModelRetryAfterMax)
		}
		cooldownAdvanced := cdEnd.After(tEntry.CooldownEnd) && cdEnd.After(now)
		if cooldownAdvanced {
			tEntry.CooldownEnd = cdEnd
			tEntry.FailedAt = now
		}
		sm.failoverRuntime.Targets[pKey] = tEntry

		ensureMap(&sm.failoverRuntime.Takeovers)
		prev, existed := sm.failoverRuntime.Takeovers[pKey]
		newly := !existed || prev.SlotID != ev.SlotID || prev.BackupProviderID != ev.BackupProviderID || prev.BackupModel != ev.BackupModel
		if newly {
			sm.failoverRuntime.Takeovers[pKey] = tk
		}
		if newly || cooldownAdvanced {
			if err := sm.saveFailoverRuntimeLocked(); err != nil {
				log.Printf("small-model: save failover runtime after remote switch: %v", err)
			}
		}
		sm.mu.Unlock()
		if newly {
			summary := fmt.Sprintf("小模型已切至备用 #%d（%s / %s）：原主通道 %s / %s（%s）",
				max(1, slotNum), orStr(bName, ev.BackupProviderID), ev.BackupModel,
				orStr(pName, ev.PrimaryProviderID), ev.PrimaryModel, orStr(errSummary, "主通道冷却中"))
			sm.logFailoverActivity(smallModelFailoverLogSwitch, summary, map[string]string{
				"primary_provider_id": ev.PrimaryProviderID,
				"primary_model":       ev.PrimaryModel,
				"slot_id":             ev.SlotID,
				"backup_provider_id":  ev.BackupProviderID,
				"backup_model":        ev.BackupModel,
				"source":              "kb_remote",
			})
		}
	case "restore":
		sm.mu.Lock()
		if ev.PolicyVersion != sm.failoverPolicy.Version {
			sm.mu.Unlock()
			return
		}
		if ev.PrimaryEpoch == 0 || ev.PrimaryEpoch != sm.currentProviderEpochLocked(ev.PrimaryProviderID) {
			sm.mu.Unlock()
			return
		}
		if ev.RestoreEpoch != sm.restoreEpochs[pKey] {
			sm.mu.Unlock()
			return
		}
		tk, hasTakeover := sm.failoverRuntime.Takeovers[pKey]
		if !hasTakeover {
			// Nothing active to restore; still reject mismatched slot claims.
			if ev.SlotID != "" {
				sm.mu.Unlock()
				return
			}
			if _, hasTarget := sm.failoverRuntime.Targets[pKey]; !hasTarget {
				sm.mu.Unlock()
				return
			}
		} else {
			if ev.SlotID == "" || tk.SlotID != ev.SlotID || tk.BackupProviderID != ev.BackupProviderID || tk.BackupModel != ev.BackupModel {
				sm.mu.Unlock()
				return
			}
		}
		var pName string
		for _, p := range sm.providers {
			if p.ID == ev.PrimaryProviderID {
				pName = p.Name
				break
			}
		}
		delete(sm.failoverRuntime.Takeovers, pKey)
		delete(sm.failoverRuntime.Targets, pKey)
		sm.bumpRestoreEpochLocked(pKey)
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after remote restore: %v", err)
		}
		sm.mu.Unlock()
		if hasTakeover {
			sm.logFailoverActivity(smallModelFailoverLogRestore,
				fmt.Sprintf("小模型主通道已恢复并切回：%s / %s", orStr(pName, ev.PrimaryProviderID), ev.PrimaryModel),
				map[string]string{
					"provider_id": ev.PrimaryProviderID,
					"model":       ev.PrimaryModel,
					"source":      "kb_remote",
				})
		}
	}
}

func (sm *smallModelHost) logFailoverActivity(kind, summary string, detail map[string]string) {
	if sm == nil || sm.h == nil || sm.h.sp == nil || sm.h.sp.db == nil {
		return
	}
	if err := sm.h.sp.recordActivityLog(ActivityLogInput{
		At:       sm.now(),
		Category: "auto",
		Kind:     kind,
		Severity: "info",
		Machine:  orStr(sm.defaultMachine(), "hub"),
		Summary:  summary,
		Detail:   detail,
		Surfaced: "log_only",
	}); err != nil {
		log.Printf("small-model: record failover activity (%s): %v", kind, err)
	}
}

// SmallModelFallbackSlotView is the UI/API status view for one backup slot.
type SmallModelFallbackSlotView struct {
	ID           string    `json:"id"`
	Number       int       `json:"number"`
	Enabled      bool      `json:"enabled"`
	ProviderID   string    `json:"provider_id"`
	ProviderName string    `json:"provider_name,omitempty"`
	Model        string    `json:"model"`
	Status       string    `json:"status"` // disabled | unbound | no_key | model_unavailable | active | limited | healthy | error | unknown
	CooldownEnd  time.Time `json:"cooldown_end,omitzero"`
	ErrorSummary string    `json:"error_summary,omitempty"`
	TextOnly     bool      `json:"text_only,omitempty"`
}

// SmallModelTakeoverView is the UI/API status row for one primary currently on backup.
type SmallModelTakeoverView struct {
	PrimaryProviderID   string    `json:"primary_provider_id"`
	PrimaryProviderName string    `json:"primary_provider_name,omitempty"`
	PrimaryModel        string    `json:"primary_model"`
	SlotID              string    `json:"slot_id"`
	SlotNumber          int       `json:"slot_number,omitempty"`
	BackupProviderID    string    `json:"backup_provider_id"`
	BackupProviderName  string    `json:"backup_provider_name,omitempty"`
	BackupModel         string    `json:"backup_model"`
	Phase               string    `json:"phase"` // active | primary_ready
	CooldownEnd         time.Time `json:"cooldown_end,omitzero"`
	Reason              string    `json:"reason,omitempty"`
	ErrorSummary        string    `json:"error_summary,omitempty"`
	SwitchedAt          time.Time `json:"switched_at,omitzero"`
}

// SmallModelFailoverView is returned by GET/POST /api/ext/small-model/failover.
type SmallModelFailoverView struct {
	Policy          SmallModelFailoverPolicy     `json:"policy"`
	Slots           []SmallModelFallbackSlotView `json:"slots"`
	ActiveTakeovers []SmallModelTakeoverView     `json:"active_takeovers"`
	TextOnlyModels  map[string][]string          `json:"text_only_models,omitempty"`
}

func (sm *smallModelHost) failoverView() SmallModelFailoverView {
	now := sm.now()
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if sm.reboundClockRollbackLocked(now) {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: persist clock-rollback rebound in view: %v", err)
		}
	}

	secrets := sm.readSecretsLocked()
	provByID := make(map[string]SmallModelProvider, len(sm.providers))
	for _, p := range sm.providers {
		cp := p
		cp.Models = slices.Clone(p.Models)
		cp.HasAPIKey = strings.TrimSpace(secrets[p.ID]) != ""
		provByID[p.ID] = cp
	}

	policy := sm.failoverPolicy.clone()
	activeSlotIDs := map[string]bool{}
	var takeovers []SmallModelTakeoverView
	for pKey, tk := range sm.failoverRuntime.Takeovers {
		slotNum, ok := slotMatchesTakeover(policy, tk)
		if !ok {
			continue
		}
		bProv, bExists := provByID[tk.BackupProviderID]
		if !bExists || !bProv.HasAPIKey || !providerSupportsModel(bProv, tk.BackupModel) {
			continue
		}
		target := sm.failoverRuntime.Targets[pKey]
		cooling := !target.CooldownEnd.IsZero() && now.Before(target.CooldownEnd)
		// In auto-restore mode, once cooldown expires the next call probes primary
		// automatically; keep showing takeover only while cooling or awaiting manual restore.
		if !cooling && policy.AutoRestore {
			continue
		}
		phase := "active"
		if !cooling && !policy.AutoRestore {
			phase = "primary_ready"
		}
		activeSlotIDs[tk.SlotID] = true
		takeovers = append(takeovers, SmallModelTakeoverView{
			PrimaryProviderID:   tk.PrimaryProviderID,
			PrimaryProviderName: provByID[tk.PrimaryProviderID].Name,
			PrimaryModel:        tk.PrimaryModel,
			SlotID:              tk.SlotID,
			SlotNumber:          slotNum,
			BackupProviderID:    tk.BackupProviderID,
			BackupProviderName:  bProv.Name,
			BackupModel:         tk.BackupModel,
			Phase:               phase,
			CooldownEnd:         target.CooldownEnd,
			Reason:              orStr(target.Reason, tk.Reason),
			ErrorSummary:        orStr(target.ErrorSummary, tk.ErrorSummary),
			SwitchedAt:          tk.SwitchedAt,
		})
	}
	sort.Slice(takeovers, func(i, j int) bool {
		if !takeovers[i].SwitchedAt.Equal(takeovers[j].SwitchedAt) {
			return takeovers[i].SwitchedAt.Before(takeovers[j].SwitchedAt)
		}
		return smallModelTargetKey(takeovers[i].PrimaryProviderID, takeovers[i].PrimaryModel) <
			smallModelTargetKey(takeovers[j].PrimaryProviderID, takeovers[j].PrimaryModel)
	})
	if takeovers == nil {
		takeovers = []SmallModelTakeoverView{}
	}

	slots := make([]SmallModelFallbackSlotView, len(policy.Chain))
	for i, slot := range policy.Chain {
		sKey := smallModelTargetKey(slot.ProviderID, slot.Model)
		prov, exists := provByID[slot.ProviderID]
		tEntry := sm.failoverRuntime.Targets[sKey]
		v := SmallModelFallbackSlotView{
			ID:           slot.ID,
			Number:       i + 1,
			Enabled:      slot.Enabled,
			ProviderID:   slot.ProviderID,
			ProviderName: prov.Name,
			Model:        slot.Model,
			TextOnly:     sm.textOnlyModels[sKey],
		}
		switch {
		case !slot.Enabled:
			v.Status = "disabled"
		case !exists:
			v.Status = "unbound"
		case !prov.HasAPIKey:
			v.Status = "no_key"
		case !providerSupportsModel(prov, slot.Model):
			v.Status = "model_unavailable"
		case activeSlotIDs[slot.ID]:
			v.Status = "active"
		case !tEntry.CooldownEnd.IsZero() && now.Before(tEntry.CooldownEnd):
			v.Status = "limited"
			v.CooldownEnd = tEntry.CooldownEnd
			v.ErrorSummary = tEntry.ErrorSummary
		case tEntry.LastProbeResult != "":
			v.Status = tEntry.LastProbeResult
			v.ErrorSummary = tEntry.LastProbeError
		default:
			v.Status = "unknown"
		}
		slots[i] = v
	}

	var textOnly map[string][]string
	if len(sm.textOnlyModels) > 0 {
		textOnly = map[string][]string{}
		for key, v := range sm.textOnlyModels {
			if !v {
				continue
			}
			pid, m, ok := strings.Cut(key, "\x00")
			if ok && pid != "" && m != "" {
				textOnly[pid] = append(textOnly[pid], m)
			}
		}
		for pid := range textOnly {
			sort.Strings(textOnly[pid])
		}
	}

	return SmallModelFailoverView{
		Policy:          policy,
		Slots:           slots,
		ActiveTakeovers: takeovers,
		TextOnlyModels:  textOnly,
	}
}

// SmallModelFallbackSlotProbe is the result of probing one fallback slot.
type SmallModelFallbackSlotProbe struct {
	ID           string    `json:"id"`
	ProviderID   string    `json:"provider_id"`
	Model        string    `json:"model"`
	Status       string    `json:"status"` // disabled | unbound | no_key | model_unavailable | healthy | limited | error
	LatencyMs    int64     `json:"latency_ms,omitempty"`
	CooldownEnd  time.Time `json:"cooldown_end,omitzero"`
	ErrorSummary string    `json:"error_summary,omitempty"`
}

// SmallModelPrimaryProbeResult is the outcome of probing or restoring a primary.
type SmallModelPrimaryProbeResult struct {
	ProviderID   string                 `json:"provider_id"`
	Model        string                 `json:"model"`
	Status       string                 `json:"status"` // healthy | limited | error | unbound | no_key | model_unavailable
	Restored     bool                   `json:"restored,omitempty"`
	LatencyMs    int64                  `json:"latency_ms,omitempty"`
	CooldownEnd  time.Time              `json:"cooldown_end,omitzero"`
	ErrorSummary string                 `json:"error_summary,omitempty"`
	Failover     SmallModelFailoverView `json:"failover"`
}

func (sm *smallModelHost) validateTargetBinding(providerID, model string) (SmallModelProvider, string, string, string) {
	prov, apiKey, ok := sm.providerWithSecret(providerID)
	if !ok {
		return SmallModelProvider{}, "", "unbound", "提供方已删除或未绑定"
	}
	if !prov.HasAPIKey {
		return prov, "", "no_key", "提供方尚未配置 API Key"
	}
	if !providerSupportsModel(prov, model) {
		return prov, "", "model_unavailable", "模型不在提供方已勾选列表中"
	}
	return prov, apiKey, "", ""
}

// probeTargetSingleflight coalesces concurrent probes for the same
// (provider_id, model, machine, configEpoch) into one upstream call, caps
// global concurrent probes via probeSem, guards mutations by configEpoch, and
// extends cooldown for all failover-eligible failures (401/404/402/429/5xx/timeout/network).
func (sm *smallModelHost) probeTargetSingleflight(ctx context.Context, providerID, model string, machine *string) smallModelProbeOutcome {
	providerID = strings.TrimSpace(providerID)
	model = strings.TrimSpace(model)
	if err := ctx.Err(); err != nil {
		return smallModelProbeOutcome{status: "error", errSummary: summarizeSmallModelErrorForNotice(err, "", ""), err: err}
	}

	// Resolve default machine BEFORE acquiring sm.mu: when larkx is unconfigured,
	// defaultMachine() calls sp.routerOn() which takes sp.mu, while inbox ingest
	// holds sp.mu -> sm.mu. Keeping defaultMachine() outside sm.mu preserves lock order.
	var runMachine string
	if machine != nil {
		runMachine = strings.TrimSpace(*machine)
	} else {
		runMachine = sm.defaultMachine()
	}

	sm.mu.Lock()
	var prov SmallModelProvider
	var apiKey string
	found := false
	for _, p := range sm.providers {
		if p.ID == providerID {
			secrets := sm.readSecretsLocked()
			prov = p
			prov.Models = slices.Clone(p.Models)
			apiKey = secrets[p.ID]
			prov.HasAPIKey = strings.TrimSpace(apiKey) != ""
			found = true
			break
		}
	}
	epoch := sm.currentProviderEpochLocked(providerID)
	if !found {
		sm.mu.Unlock()
		return smallModelProbeOutcome{status: "unbound", errSummary: "提供方已删除或未绑定", configEpoch: epoch}
	}
	if !prov.HasAPIKey {
		sm.mu.Unlock()
		return smallModelProbeOutcome{status: "no_key", errSummary: "提供方尚未配置 API Key", configEpoch: epoch}
	}
	if !providerSupportsModel(prov, model) {
		sm.mu.Unlock()
		return smallModelProbeOutcome{status: "model_unavailable", errSummary: "模型不在提供方已勾选列表中", configEpoch: epoch}
	}

	flightKey := smallModelTargetKey(providerID, model) + "\x00" + runMachine + "\x00" + strconv.FormatUint(epoch, 10)
	var flight *smallModelProbeFlight
	var flightCtx context.Context
	var flightCancel context.CancelFunc
	isLeader := false
	if existing, ok := sm.probeInFlight[flightKey]; ok {
		existing.waiters++
		flight = existing
	} else {
		probeBudget := smallModelTestTimeout
		if dl, ok := ctx.Deadline(); ok {
			if rem := time.Until(dl); rem > 0 && rem < probeBudget {
				probeBudget = rem
			}
		}
		flightCtx, flightCancel = context.WithTimeout(context.Background(), probeBudget)
		flight = &smallModelProbeFlight{
			done:    make(chan struct{}),
			waiters: 1,
			cancel:  flightCancel,
		}
		ensureMap(&sm.probeInFlight)
		sm.probeInFlight[flightKey] = flight
		isLeader = true
	}
	sm.mu.Unlock()

	if isLeader {
		go sm.runProbeFlight(flightCtx, flightCancel, flightKey, flight, prov, apiKey, model, runMachine, epoch)
	}

	select {
	case <-flight.done:
		return flight.res
	case <-ctx.Done():
		sm.mu.Lock()
		flight.waiters--
		shouldCancel := flight.waiters <= 0
		if shouldCancel {
			if cur, ok := sm.probeInFlight[flightKey]; ok && cur == flight {
				delete(sm.probeInFlight, flightKey)
			}
		}
		sm.mu.Unlock()
		if shouldCancel {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				// Let the flight's matching deadline expire cleanly so timeout cooldown
				// is recorded before returning to the caller.
				select {
				case <-flight.done:
					return flight.res
				case <-time.After(500 * time.Millisecond):
					flight.cancel()
				}
			} else {
				flight.cancel()
			}
		}
		return smallModelProbeOutcome{
			status:      "error",
			errSummary:  summarizeSmallModelErrorForNotice(ctx.Err(), "", ""),
			err:         ctx.Err(),
			configEpoch: epoch,
		}
	}
}

func (sm *smallModelHost) runProbeFlight(
	flightCtx context.Context,
	flightCancel context.CancelFunc,
	flightKey string,
	flight *smallModelProbeFlight,
	prov SmallModelProvider,
	apiKey, model, runMachine string,
	epoch uint64,
) {
	var outcome smallModelProbeOutcome
	defer func() {
		flight.res = outcome
		sm.mu.Lock()
		if cur, ok := sm.probeInFlight[flightKey]; ok && cur == flight {
			delete(sm.probeInFlight, flightKey)
		}
		sm.mu.Unlock()
		close(flight.done)
		flightCancel()
	}()

	sem := sm.probeSemaphore()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-flightCtx.Done():
		outcome = smallModelProbeOutcome{
			status: "error", errSummary: summarizeSmallModelErrorForNotice(flightCtx.Err(), "", ""),
			err: flightCtx.Err(), configEpoch: epoch,
		}
		return
	}

	// Re-verify config epoch and provider/key/model binding AFTER waiting in
	// the probe semaphore queue so a rotated API key or removed model never
	// sends a stale queued probe with old credentials.
	sm.mu.Lock()
	staleAfterQueue := sm.currentProviderEpochLocked(prov.ID) != epoch
	if !staleAfterQueue {
		found := false
		for _, p := range sm.providers {
			if p.ID == prov.ID {
				secrets := sm.readSecretsLocked()
				if strings.TrimSpace(secrets[p.ID]) == "" || !providerSupportsModel(p, model) {
					staleAfterQueue = true
				}
				found = true
				break
			}
		}
		if !found {
			staleAfterQueue = true
		}
	}
	sm.mu.Unlock()
	if staleAfterQueue {
		outcome = smallModelProbeOutcome{
			status: "error", errSummary: "配置已变更，检测已取消",
			err: context.Canceled, configEpoch: epoch,
		}
		return
	}

	start := time.Now()
	_, callErr := sm.callProtocol(flightCtx, smallModelCall{
		proto:      prov.Protocol,
		baseURL:    prov.BaseURL,
		proxyURL:   prov.ProxyURL,
		machine:    runMachine,
		apiKey:     apiKey,
		model:      model,
		sysPrompt:  "You are a connectivity check endpoint. Reply with exactly: OK",
		userPrompt: "ping",
		maxTokens:  24,
	})
	latencyMs := time.Since(start).Milliseconds()

	now := sm.now()
	providerID := prov.ID
	key := smallModelTargetKey(providerID, model)
	if callErr == nil {
		outcome = smallModelProbeOutcome{status: "healthy", latencyMs: latencyMs, configEpoch: epoch}
		sm.mu.Lock()
		if sm.currentProviderEpochLocked(providerID) == epoch {
			ensureMap(&sm.failoverRuntime.Targets)
			sm.failoverRuntime.Targets[key] = smallModelCooldownEntry{
				ProviderID:      providerID,
				Model:           model,
				LastProbeAt:     now,
				LastProbeResult: "healthy",
			}
			if err := sm.saveFailoverRuntimeLocked(); err != nil {
				log.Printf("small-model: save failover probe healthy: %v", err)
			}
		}
		sm.mu.Unlock()
		return
	}

	action, reason, _ := classifySmallModelFailoverError(callErr)
	summary := summarizeSmallModelErrorForNotice(callErr, apiKey, prov.ProxyURL)
	status := "error"
	if action == smFailoverImmediateCool && (reason == "quota" || reason == "rate_limit") {
		status = "limited"
	}
	outcome = smallModelProbeOutcome{
		status: status, latencyMs: latencyMs, errSummary: summary,
		err: callErr, configEpoch: epoch,
	}

	// Only failover-eligible errors (401/403/404/402/429/408/5xx/timeout/network/invalid_reply)
	// extend cooldown; cancellations, local param errors, and node tunnel faults do not.
	if action != smFailoverNone {
		entry, cooled := sm.recordTargetFailureWithEpoch(providerID, model, apiKey, prov.ProxyURL, callErr, epoch, true)
		if cooled {
			outcome.cooldownEnd = entry.CooldownEnd
		}
		sm.mu.Lock()
		if sm.currentProviderEpochLocked(providerID) == epoch {
			ensureMap(&sm.failoverRuntime.Targets)
			cur := sm.failoverRuntime.Targets[key]
			cur.ProviderID = providerID
			cur.Model = model
			cur.LastProbeAt = now
			cur.LastProbeResult = status
			cur.LastProbeError = summary
			sm.failoverRuntime.Targets[key] = cur
			if err := sm.saveFailoverRuntimeLocked(); err != nil {
				log.Printf("small-model: save failover probe failure: %v", err)
			}
		}
		sm.mu.Unlock()
	}
}

// probeFailoverChain checks all enabled slots in a saved or draft policy
// (bounded by global probe concurrency and deduplicated per target) without
// mutating the saved policy.
func (sm *smallModelHost) probeFailoverChain(ctx context.Context, draft *SmallModelFailoverPolicy, machine *string) ([]SmallModelFallbackSlotProbe, error) {
	policy := sm.failoverPolicySnapshot()
	if draft != nil {
		p := draft.clone()
		if err := p.validate(); err != nil {
			return nil, err
		}
		policy = p
	}
	results := make([]SmallModelFallbackSlotProbe, len(policy.Chain))
	var wg sync.WaitGroup
	for i, slot := range policy.Chain {
		results[i] = SmallModelFallbackSlotProbe{
			ID:         slot.ID,
			ProviderID: slot.ProviderID,
			Model:      slot.Model,
		}
		if !slot.Enabled {
			results[i].Status = "disabled"
			continue
		}
		i, slot := i, slot
		wg.Go(func() {
			outcome := sm.probeTargetSingleflight(ctx, slot.ProviderID, slot.Model, machine)
			results[i] = SmallModelFallbackSlotProbe{
				ID:           slot.ID,
				ProviderID:   slot.ProviderID,
				Model:        slot.Model,
				Status:       outcome.status,
				LatencyMs:    outcome.latencyMs,
				CooldownEnd:  outcome.cooldownEnd,
				ErrorSummary: outcome.errSummary,
			}
		})
	}
	wg.Wait()
	return results, nil
}

// probePrimary probes (or directly restores when skipProbe is true) a specific
// primary (provider_id, model). Because small-model calls are stateless, a
// healthy probe immediately clears that primary's cooldown and takeover without
// affecting any other primary.
func (sm *smallModelHost) probePrimary(ctx context.Context, providerID, model string, machine *string, skipProbe bool) (SmallModelPrimaryProbeResult, error) {
	providerID = strings.TrimSpace(providerID)
	model = strings.TrimSpace(model)
	if providerID == "" || model == "" {
		return SmallModelPrimaryProbeResult{}, errors.New("provider_id 和 model 不能为空")
	}
	out := SmallModelPrimaryProbeResult{ProviderID: providerID, Model: model}
	if skipProbe {
		prov, _, badStatus, badSummary := sm.validateTargetBinding(providerID, model)
		if badStatus != "" {
			out.Status = badStatus
			out.ErrorSummary = badSummary
			out.Failover = sm.failoverView()
			return out, nil
		}
		restored := sm.recordPrimarySuccess(providerID, model)
		if restored == nil {
			// Always advance the Hub restore generation even if Hub itself had no
			// local takeover entry, so remote KB owners still clear manual takeover.
			sm.bumpRestoreEpoch(smallModelTargetKey(providerID, model))
		}
		out.Status = "healthy"
		out.Restored = true
		if restored != nil {
			pName := orStr(prov.Name, providerID)
			sm.logFailoverActivity(smallModelFailoverLogRestore,
				fmt.Sprintf("小模型主通道已手动切回：%s / %s", pName, model),
				map[string]string{"provider_id": providerID, "model": model, "mode": "manual_skip_probe"})
		}
		out.Failover = sm.failoverView()
		return out, nil
	}

	outcome := sm.probeTargetSingleflight(ctx, providerID, model, machine)
	out.Status = outcome.status
	out.LatencyMs = outcome.latencyMs
	out.ErrorSummary = outcome.errSummary
	out.CooldownEnd = outcome.cooldownEnd
	if outcome.status == "healthy" {
		prov, _, _ := sm.providerWithSecret(providerID)
		restored := sm.recordPrimarySuccessWithEpoch(providerID, model, outcome.configEpoch)
		// Only report restored=true if the provider config epoch is still current.
		if sm.providerEpoch(providerID) == outcome.configEpoch {
			if restored == nil {
				sm.bumpRestoreEpoch(smallModelTargetKey(providerID, model))
			}
			out.Restored = true
		}
		if restored != nil {
			pName := orStr(prov.Name, providerID)
			sm.logFailoverActivity(smallModelFailoverLogRestore,
				fmt.Sprintf("小模型主通道已恢复并切回：%s / %s", pName, model),
				map[string]string{"provider_id": providerID, "model": model, "mode": "probe"})
		}
	}
	out.Failover = sm.failoverView()
	return out, nil
}
