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

	smallModelFailoverLogSwitch  = "small_model_failover"
	smallModelFailoverLogRestore = "small_model_failover_ok"
)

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
	ProviderID           string    `json:"provider_id"`
	Model                string    `json:"model"`
	Reason               string    `json:"reason,omitempty"`
	ErrorSummary         string    `json:"error_summary,omitempty"`
	FailedAt             time.Time `json:"failed_at,omitzero"`
	CooldownEnd          time.Time `json:"cooldown_end,omitzero"`
	CooldownSource       string    `json:"cooldown_source,omitempty"`
	ConsecutiveFailures  int       `json:"consecutive_failures,omitempty"`
	ConsecutiveCooldowns int       `json:"consecutive_cooldowns,omitempty"`
	LastProbeAt          time.Time `json:"last_probe_at,omitzero"`
	LastProbeResult      string    `json:"last_probe_result,omitempty"` // healthy | limited | error
	LastProbeError       string    `json:"last_probe_error,omitempty"`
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
	if errors.Is(err, context.Canceled) {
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
	prev := sm.failoverPolicy
	sm.failoverPolicy = policy.clone()
	if err := sm.saveFailoverPolicyLocked(); err != nil {
		sm.failoverPolicy = prev
		return SmallModelFailoverPolicy{}, err
	}
	// If failover is turned off, clear active takeover banners so status stays accurate.
	if !sm.failoverPolicy.Enabled && len(sm.failoverRuntime.Takeovers) > 0 {
		sm.failoverRuntime.Takeovers = nil
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: clear takeovers on disable: %v", err)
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
	IsPrimary  bool
	SlotID     string
	SlotNumber int
	Provider   SmallModelProvider
	APIKey     string
	Model      string
	TextOnly   bool
}

type smallModelFailoverPlan struct {
	PrimaryKey       string
	PrimaryCooling   bool
	PrimaryManual    bool
	Candidates       []smallModelCandidate
	TextOnlyFallback []smallModelCandidate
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
// independently, skips itself if present in the global fallback chain, and
// prioritizes vision-capable backups when hasImages is true.
func (sm *smallModelHost) resolveFailoverPlan(primaryProviderID, primaryModel string, hasImages bool) smallModelFailoverPlan {
	now := sm.now()
	sm.mu.Lock()
	defer sm.mu.Unlock()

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
	plan := smallModelFailoverPlan{PrimaryKey: pKey}

	primaryProv, hasPrimary := provByID[primaryProviderID]
	primaryCand := smallModelCandidate{
		IsPrimary: true,
		Provider:  primaryProv,
		APIKey:    secrets[primaryProviderID],
		Model:     primaryModel,
		TextOnly:  sm.textOnlyModels[pKey],
	}

	policy := sm.failoverPolicy
	if !policy.Enabled || len(policy.Chain) == 0 {
		if hasPrimary {
			plan.Candidates = []smallModelCandidate{primaryCand}
		}
		return plan
	}

	tEntry := sm.failoverRuntime.Targets[pKey]
	_, hasTakeover := sm.failoverRuntime.Takeovers[pKey]
	primaryCooling := !tEntry.CooldownEnd.IsZero() && now.Before(tEntry.CooldownEnd)
	primaryManual := !primaryCooling && hasTakeover && !policy.AutoRestore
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
			SlotID:     slot.ID,
			SlotNumber: i + 1,
			Provider:   prov,
			APIKey:     secrets[slot.ProviderID],
			Model:      slot.Model,
			TextOnly:   sm.textOnlyModels[sKey],
		}
		if hasImages && cand.TextOnly {
			textOnlyBackups = append(textOnlyBackups, cand)
		} else {
			visionBackups = append(visionBackups, cand)
		}
	}

	// Only skip primary when at least one eligible backup exists; if all backups
	// are unavailable or cooling, still allow trying primary as last resort.
	hasAnyBackup := len(visionBackups) > 0 || len(textOnlyBackups) > 0
	if hasPrimary && ((!primaryCooling && !primaryManual) || !hasAnyBackup) {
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
	action, reason, retryAfter := classifySmallModelFailoverError(err)
	if action == smFailoverNone {
		return smallModelCooldownEntry{}, false
	}
	now := sm.now()
	key := smallModelTargetKey(providerID, model)
	summary := summarizeSmallModelErrorForNotice(err, apiKey, proxyURL)

	sm.mu.Lock()
	defer sm.mu.Unlock()
	ensureMap(&sm.failoverRuntime.Targets)
	entry := sm.failoverRuntime.Targets[key]
	entry.ProviderID = strings.TrimSpace(providerID)
	entry.Model = strings.TrimSpace(model)
	entry.Reason = reason
	entry.ErrorSummary = summary
	entry.FailedAt = now
	entry.ConsecutiveFailures++

	cooled := false
	if action == smFailoverImmediateCool || entry.ConsecutiveFailures >= smallModelTransientCoolAfter {
		dur, src := smallModelCooldownDuration(sm.failoverPolicy, now, retryAfter, entry.ConsecutiveCooldowns)
		entry.CooldownEnd = now.Add(dur)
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
	key := smallModelTargetKey(providerID, model)
	sm.mu.Lock()
	defer sm.mu.Unlock()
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
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after recovery: %v", err)
		}
	}
	return restored
}

// recordBackupSuccess clears any stale failure counters on a backup target and
// records the primary->backup takeover when a primary failed over to it.
// Returns true when this call represents a new takeover or backup change.
func (sm *smallModelHost) recordBackupSuccess(primaryProviderID, primaryModel string, cand smallModelCandidate, primaryErr error, primaryKey, primaryProxy string) bool {
	now := sm.now()
	pKey := smallModelTargetKey(primaryProviderID, primaryModel)
	bKey := smallModelTargetKey(cand.Provider.ID, cand.Model)
	_, reason, _ := classifySmallModelFailoverError(primaryErr)
	summary := summarizeSmallModelErrorForNotice(primaryErr, primaryKey, primaryProxy)

	sm.mu.Lock()
	defer sm.mu.Unlock()
	changed := false
	if _, ok := sm.failoverRuntime.Targets[bKey]; ok {
		delete(sm.failoverRuntime.Targets, bKey)
		changed = true
	}
	ensureMap(&sm.failoverRuntime.Takeovers)
	prev, existed := sm.failoverRuntime.Takeovers[pKey]
	newlySwitched := !existed || prev.SlotID != cand.SlotID || prev.BackupProviderID != cand.Provider.ID || prev.BackupModel != cand.Model
	if newlySwitched {
		sm.failoverRuntime.Takeovers[pKey] = smallModelTakeoverEntry{
			PrimaryProviderID: strings.TrimSpace(primaryProviderID),
			PrimaryModel:      strings.TrimSpace(primaryModel),
			SlotID:            cand.SlotID,
			BackupProviderID:  cand.Provider.ID,
			BackupModel:       cand.Model,
			SwitchedAt:        now,
			Reason:            reason,
			ErrorSummary:      summary,
		}
		changed = true
	}
	if changed {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after takeover: %v", err)
		}
	}
	return newlySwitched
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

	secrets := sm.readSecretsLocked()
	provByID := make(map[string]SmallModelProvider, len(sm.providers))
	for _, p := range sm.providers {
		cp := p
		cp.Models = slices.Clone(p.Models)
		cp.HasAPIKey = strings.TrimSpace(secrets[p.ID]) != ""
		provByID[p.ID] = cp
	}

	policy := sm.failoverPolicy.clone()
	slotNumberByID := make(map[string]int, len(policy.Chain))
	for i, slot := range policy.Chain {
		slotNumberByID[slot.ID] = i + 1
	}

	activeSlotIDs := map[string]bool{}
	var takeovers []SmallModelTakeoverView
	for pKey, tk := range sm.failoverRuntime.Takeovers {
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
			SlotNumber:          slotNumberByID[tk.SlotID],
			BackupProviderID:    tk.BackupProviderID,
			BackupProviderName:  provByID[tk.BackupProviderID].Name,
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

func (sm *smallModelHost) probeTarget(ctx context.Context, providerID, model string, machine *string) (status string, latencyMs int64, errSummary string, callErr error) {
	prov, apiKey, ok := sm.providerWithSecret(providerID)
	if !ok {
		return "unbound", 0, "提供方已删除或未绑定", nil
	}
	if !prov.HasAPIKey {
		return "no_key", 0, "提供方尚未配置 API Key", nil
	}
	if !providerSupportsModel(prov, model) {
		return "model_unavailable", 0, "模型不在提供方已勾选列表中", nil
	}
	runMachine := sm.defaultMachine()
	if machine != nil {
		runMachine = strings.TrimSpace(*machine)
	}
	tctx, cancel := context.WithTimeout(ctx, smallModelTestTimeout)
	defer cancel()
	start := time.Now()
	_, err := sm.callProtocol(tctx, smallModelCall{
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
	latencyMs = time.Since(start).Milliseconds()
	if err == nil {
		return "healthy", latencyMs, "", nil
	}
	action, reason, _ := classifySmallModelFailoverError(err)
	summary := summarizeSmallModelErrorForNotice(err, apiKey, prov.ProxyURL)
	if action == smFailoverImmediateCool && (reason == "quota" || reason == "rate_limit") {
		return "limited", latencyMs, summary, err
	}
	return "error", latencyMs, summary, err
}

// probeFailoverChain checks all enabled slots in a saved or draft policy in
// parallel without mutating the saved policy.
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
			status, latencyMs, summary, callErr := sm.probeTarget(ctx, slot.ProviderID, slot.Model, machine)
			res := SmallModelFallbackSlotProbe{
				ID:           slot.ID,
				ProviderID:   slot.ProviderID,
				Model:        slot.Model,
				Status:       status,
				LatencyMs:    latencyMs,
				ErrorSummary: summary,
			}
			now := sm.now()
			key := smallModelTargetKey(slot.ProviderID, slot.Model)
			switch status {
			case "healthy":
				sm.mu.Lock()
				ensureMap(&sm.failoverRuntime.Targets)
				sm.failoverRuntime.Targets[key] = smallModelCooldownEntry{
					ProviderID:      slot.ProviderID,
					Model:           slot.Model,
					LastProbeAt:     now,
					LastProbeResult: "healthy",
				}
				if err := sm.saveFailoverRuntimeLocked(); err != nil {
					log.Printf("small-model: save failover probe healthy: %v", err)
				}
				sm.mu.Unlock()
			case "limited":
				entry, _ := sm.recordTargetFailure(slot.ProviderID, slot.Model, "", "", callErr)
				res.CooldownEnd = entry.CooldownEnd
				sm.mu.Lock()
				ensureMap(&sm.failoverRuntime.Targets)
				cur := sm.failoverRuntime.Targets[key]
				cur.LastProbeAt = now
				cur.LastProbeResult = "limited"
				cur.LastProbeError = summary
				sm.failoverRuntime.Targets[key] = cur
				if err := sm.saveFailoverRuntimeLocked(); err != nil {
					log.Printf("small-model: save failover probe limited: %v", err)
				}
				sm.mu.Unlock()
			case "error":
				sm.mu.Lock()
				ensureMap(&sm.failoverRuntime.Targets)
				cur := sm.failoverRuntime.Targets[key]
				cur.ProviderID = slot.ProviderID
				cur.Model = slot.Model
				cur.LastProbeAt = now
				cur.LastProbeResult = "error"
				cur.LastProbeError = summary
				sm.failoverRuntime.Targets[key] = cur
				if err := sm.saveFailoverRuntimeLocked(); err != nil {
					log.Printf("small-model: save failover probe error: %v", err)
				}
				sm.mu.Unlock()
			}
			results[i] = res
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
		prov, _, _ := sm.providerWithSecret(providerID)
		restored := sm.recordPrimarySuccess(providerID, model)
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

	status, latencyMs, summary, callErr := sm.probeTarget(ctx, providerID, model, machine)
	out.Status = status
	out.LatencyMs = latencyMs
	out.ErrorSummary = summary
	switch status {
	case "healthy":
		prov, _, _ := sm.providerWithSecret(providerID)
		restored := sm.recordPrimarySuccess(providerID, model)
		out.Restored = true
		if restored != nil {
			pName := orStr(prov.Name, providerID)
			sm.logFailoverActivity(smallModelFailoverLogRestore,
				fmt.Sprintf("小模型主通道已恢复并切回：%s / %s", pName, model),
				map[string]string{"provider_id": providerID, "model": model, "mode": "probe"})
		}
	case "limited":
		entry, _ := sm.recordTargetFailure(providerID, model, "", "", callErr)
		out.CooldownEnd = entry.CooldownEnd
	}
	out.Failover = sm.failoverView()
	return out, nil
}
