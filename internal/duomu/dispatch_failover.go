package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"sort"
	"time"
)

const (
	dispatchFailoverKey         = "dispatch_failover"
	dispatchFailoverPolicyKVKey = "dispatch_failover_policy"
)

// dispatchFailoverRuntime persists cooldowns and probe results for the default
// dispatch channel and dispatch fallback chain independently of kv.router_fallback.
type dispatchFailoverRuntime struct {
	Cooldowns map[string]routerCooldownEntry `json:"cooldowns,omitempty"`
}

func (rt dispatchFailoverRuntime) clone() dispatchFailoverRuntime {
	rt.Cooldowns = maps.Clone(rt.Cooldowns)
	return rt
}

func (sp *Super) loadDispatchFailover() error {
	if sp.db == nil {
		return nil
	}
	var raw string
	switch err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, dispatchFailoverKey).Scan(&raw); {
	case err == nil:
		if err := json.Unmarshal([]byte(raw), &sp.dispatchFailover); err != nil {
			return err
		}
		capLadderCooldowns(sp.dispatchFailover.Cooldowns, sp.now())
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return nil
}

func (sp *Super) commitDispatchFailoverLocked(state dispatchFailoverRuntime) error {
	if sp.db != nil {
		tx, err := sp.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := writeRouterProgressKV(tx, dispatchFailoverKey, state); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	sp.dispatchFailover = state
	sp.notifySubscribersLocked()
	return nil
}

func effectiveDispatchFailoverPolicy(st Settings) RouterFailoverPolicy {
	p := st.DispatchFailover.clone()
	if p.PrimaryAccountMode == "" {
		p.PrimaryAccountMode = RouterAccountSingle
	}
	if p.BaseCooldownMinutes == 0 {
		p.BaseCooldownMinutes = 15
	}
	if p.MaxCooldownHours == 0 {
		p.MaxCooldownHours = 168
	}
	p.AutoRestore = false
	return p
}

func primaryDispatchTarget(st Settings) routerTargetRef {
	policy := effectiveDispatchFailoverPolicy(st)
	return normalizedConvTarget(routerTargetRef{
		Kind:                st.WorkerKind,
		Machine:             st.WorkerMachine,
		Alias:               st.WorkerAlias,
		Model:               st.WorkerModel,
		Effort:              st.WorkerEffort,
		AccountMode:         policy.PrimaryAccountMode,
		SameAliasMaxRetries: policy.PrimarySameAliasRetries,
	})
}

// dispatchFailoverConfiguredLocked reports whether the user has explicitly
// enabled the dedicated dispatch fallback chain with at least one enabled slot.
// When false (including when all slots are disabled), dedicated conversation
// fallback keeps legacy behavior.
func (sp *Super) dispatchFailoverConfiguredLocked() bool {
	p := sp.st.Settings.DispatchFailover
	if !p.Enabled {
		return false
	}
	for _, s := range p.Chain {
		if s.Enabled {
			return true
		}
	}
	return false
}

func (sp *Super) dispatchFailoverConfigured() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.dispatchFailoverConfiguredLocked()
}

func (sp *Super) dispatchTargetCoolingLocked(target routerTargetRef, now time.Time) bool {
	if len(sp.dispatchFailover.Cooldowns) == 0 {
		return false
	}
	norm := normalizedConvTarget(target)
	c, ok := sp.dispatchFailover.Cooldowns[norm.key()]
	return ok && c.CooldownEnd.After(now)
}

// aliasKnownDisabledOrMissingLocked reports whether target requests a shell
// launcher alias that is known to be absent (or bound to a different agent
// kind) in a fresh alias snapshot, or whose recent alias read failed (e.g. an
// older node returning 404 on /api/aliases).
func (sp *Super) aliasKnownDisabledOrMissingLocked(target routerTargetRef) bool {
	if target.Alias == "" || sp.s == nil {
		return false
	}
	snap, ok := sp.s.aliases.get(target.Machine)
	if !ok {
		return false
	}
	if snap.err != "" && time.Since(snap.tried) < aliasFresh {
		return true
	}
	if snap.synced.IsZero() || time.Since(snap.synced) >= aliasFresh {
		return false
	}
	wantKind := kinds[target.Kind]
	for _, a := range snap.rep.Aliases {
		if a.Name == target.Alias && (wantKind == "" || a.Kind == wantKind) {
			return false
		}
	}
	return true
}

func (sp *Super) bumpDispatchCooldownVerLocked(key string) {
	if key == "" {
		return
	}
	ensureMap(&sp.dispatchCooldownVer)
	sp.dispatchCooldownSeq++
	sp.dispatchCooldownVer[key] = sp.dispatchCooldownSeq
}

func (sp *Super) dispatchSameAliasMaxRetriesLocked(target routerTargetRef) int {
	norm := normalizedConvTarget(target)
	if norm.Kind == "" {
		return 0
	}
	policy := effectiveDispatchFailoverPolicy(sp.st.Settings)
	if norm.key() == primaryDispatchTarget(sp.st.Settings).key() {
		if policy.PrimaryAccountMode != RouterAccountPool {
			return 0
		}
		return policy.PrimarySameAliasRetries
	}
	for _, slot := range policy.Chain {
		if !slot.Enabled {
			continue
		}
		if normalizedConvTarget(slot.target()).key() == norm.key() {
			if slot.AccountMode != RouterAccountPool {
				return 0
			}
			return slot.SameAliasMaxRetries
		}
	}
	if norm.AccountMode == RouterAccountPool {
		return norm.SameAliasMaxRetries
	}
	return 0
}

func (sp *Super) dispatchTargetAvailableLocked(target routerTargetRef, now time.Time) bool {
	norm := normalizedConvTarget(target)
	k := kinds[norm.Kind]
	if k == "" || sp.dispatchTargetCoolingLocked(norm, now) || sp.aliasKnownDisabledOrMissingLocked(norm) {
		return false
	}
	if sp.s != nil && sp.s.herdr != nil {
		m, err := sp.s.herdr.machine(norm.Machine)
		if err != nil {
			return false
		}
		if len(m.Agents) > 0 && !slices.Contains(m.Agents, k) {
			return false
		}
	}
	return true
}

func (sp *Super) sameDispatchSinglePoolLocked(a, b routerTargetRef) bool {
	if a.AccountMode == RouterAccountPool || b.AccountMode == RouterAccountPool || a.Machine != b.Machine {
		return false
	}
	ca, cb := sp.dispatchFailover.Cooldowns[a.key()], sp.dispatchFailover.Cooldowns[b.key()]
	return ca.AccountKey != "" && ca.AccountKey == cb.AccountKey && ca.PoolKey == cb.PoolKey
}

// pickDispatchFallbackTargetLocked walks DispatchFailover.Chain (#1 -> #2 -> #3)
// and selects the first enabled, online, non-cooling, non-missing-alias slot
// that has not already been tried and (when restrictMachine != nil) stays on
// *restrictMachine.
func (sp *Super) pickDispatchFallbackTargetLocked(failed routerTargetRef, triedKeys []string, restrictMachine *string, now time.Time) (convChannelTarget, bool) {
	if !sp.dispatchFailoverConfiguredLocked() {
		return convChannelTarget{}, false
	}
	failedNorm := normalizedConvTarget(failed)
	for _, slot := range sp.st.Settings.DispatchFailover.Chain {
		if !slot.Enabled {
			continue
		}
		cand := normalizedConvTarget(slot.target())
		key := cand.key()
		if key == failedNorm.key() || slices.Contains(triedKeys, key) {
			continue
		}
		if restrictMachine != nil && cand.Machine != *restrictMachine {
			continue
		}
		if sp.sameDispatchSinglePoolLocked(failedNorm, cand) {
			continue
		}
		if !sp.dispatchTargetAvailableLocked(cand, now) {
			continue
		}
		return convChannelTarget{
			SlotID:       cand.SlotID,
			Kind:         cand.Kind,
			Machine:      cand.Machine,
			Alias:        cand.Alias,
			Model:        cand.Model,
			Effort:       cand.Effort,
			Followed:     true,
			FromDispatch: true,
			FallbackGen:  1,
		}, true
	}
	return convChannelTarget{}, false
}

func (sp *Super) recordDispatchCooldownLocked(target routerTargetRef, now time.Time, reason, raw string) error {
	norm := normalizedConvTarget(target)
	if norm.Kind == "" {
		return nil
	}
	policy := effectiveDispatchFailoverPolicy(sp.st.Settings)
	next := sp.dispatchFailover.clone()
	ensureMap(&next.Cooldowns)
	key := norm.key()
	before := next.Cooldowns[key]
	reset, hint := extractQuotaResetHint(raw, now)
	var window, source string
	if policy.RespectReset {
		reset, window, source = computeBlockingResetAt(now, reset, nil, sp.routerProbeModelPool(norm))
	}
	entry := routerCooldownEntry{
		Key:                    key,
		AccountMode:            string(norm.AccountMode),
		ExhaustReason:          reason,
		ExhaustedAt:            now,
		CooldownEnd:            before.CooldownEnd,
		CooldownSource:         before.CooldownSource,
		ResetWindowKind:        before.ResetWindowKind,
		ResetHint:              hint,
		ConsecutiveExhaustions: before.ConsecutiveExhaustions,
	}
	entry.cool(policy, now, reset, source, window)
	if reason == "alias_missing" && !before.CooldownEnd.After(now) {
		entry.CooldownEnd = now.Add(aliasMissingCooldown)
	}
	next.Cooldowns[key] = entry
	sp.bumpDispatchCooldownVerLocked(key)
	return sp.commitDispatchFailoverLocked(next)
}

// dispatchTurnComplete reports whether w's channel has failures to clear and
// the log states that the turn trigger started ended normally. Without trigger
// it is the last one delivered to w. Antigravity logs state no end: there
// trigger's own answer counts, for the cooldown alone and not as a turnProof.
func (sp *Super) dispatchTurnComplete(ctx context.Context, w *Worker, trigger string) bool {
	target := workerTargetRef(w)
	sp.mu.Lock()
	pending := sp.dispatchFailover.Cooldowns[target.key()].ConsecutiveExhaustions > 0 && !sp.dispatchTargetCoolingLocked(target, sp.now())
	for i := len(sp.st.Triggers) - 1; pending && trigger == "" && i >= 0; i-- {
		if t := sp.st.Triggers[i]; t.Status == "delivered" && slices.Contains(t.Targets, w.Name) {
			trigger = t.ID
		}
	}
	sp.mu.Unlock()
	if !pending || trigger == "" {
		return false
	}
	if w.Kind == "agy" {
		_, answered := sp.lastReplyDetails(ctx, w, 0, false, trigger, time.Time{}).finalAnswer()
		return answered
	}
	pane, _ := split(w.PaneID)
	proof := sp.proveConvTurn(ctx, convTurnBinding{machine: w.Machine, pane: pane, kind: w.Kind, session: w.Session, trigger: trigger})
	return proof.Outcome == turnOutcomeComplete
}

// recordDispatchSuccessLocked starts the ladder over after a turn that ended
// well. One that ends while its channel cools began before the quota ran out.
func (sp *Super) recordDispatchSuccessLocked(w *Worker) {
	target := workerTargetRef(w)
	key := target.key()
	entry := sp.dispatchFailover.Cooldowns[key]
	if entry.ConsecutiveExhaustions == 0 || sp.dispatchTargetCoolingLocked(target, sp.now()) {
		return
	}
	next := sp.dispatchFailover.clone()
	entry.ConsecutiveExhaustions = 0
	next.Cooldowns[key] = entry
	if err := sp.commitDispatchFailoverLocked(next); err != nil {
		log.Printf("dispatch failover: clear failures of %s: %v", key, err)
	}
}

func (sp *Super) recordDispatchProbeResultsLocked(targets []routerTargetRef, results []routerQuotaProbe, beforeVer map[string]uint64, probeStartedAt, now time.Time) error {
	if len(targets) == 0 || len(targets) != len(results) {
		return nil
	}
	policy := effectiveDispatchFailoverPolicy(sp.st.Settings)
	next := sp.dispatchFailover.clone()
	ensureMap(&next.Cooldowns)
	changed := false
	for i, target := range targets {
		norm := normalizedConvTarget(target)
		if norm.Kind == "" {
			continue
		}
		res := results[i]
		if res.Status == "" || res.Status == "disabled" {
			continue
		}
		key := norm.key()
		if beforeVer != nil && sp.dispatchCooldownVer[key] != beforeVer[key] {
			// A newer cooldown/probe update landed while this probe was in flight.
			continue
		}
		cd := next.Cooldowns[key]
		if res.Status == probeHealthy && !probeStartedAt.IsZero() && !cd.ExhaustedAt.IsZero() && !cd.ExhaustedAt.Before(probeStartedAt) {
			continue
		}
		cd.Key = key
		cd.LastProbeAt = now
		cd.LastProbeResult = res.Status
		switch res.Status {
		case probeHealthy:
			cd.CooldownEnd = time.Time{}
			cd.ExhaustReason = ""
			cd.ConsecutiveExhaustions = 0
		case probeLimited:
			cd.cool(policy, now, res.ResetAt, res.Source, res.ResetWindowKind)
			cd.ExhaustedAt = now
			if res.Reason != "" {
				cd.ExhaustReason = res.Reason
			} else if cd.ExhaustReason == "" {
				cd.ExhaustReason = "quota"
			}
		}
		next.Cooldowns[key] = cd
		sp.bumpDispatchCooldownVerLocked(key)
		changed = true
	}
	if !changed {
		return nil
	}
	return sp.commitDispatchFailoverLocked(next)
}

func (sp *Super) dispatchAvailableMachinesLocked() []string {
	if sp.s == nil || sp.s.herdr == nil {
		return nil
	}
	machines := sp.s.herdr.Machines()
	out := make([]string, 0, len(machines))
	for _, m := range machines {
		if m.Local || m.Online {
			out = append(out, m.ID)
		}
	}
	sort.Strings(out)
	return out
}

func (sp *Super) nextDefaultDispatchFallbackLocked(spec SpawnSpec, tried []string) (convChannelTarget, bool) {
	if spec.Conv != "" || spec.Resume != "" || spec.BotAgentLaunch != "" {
		return convChannelTarget{}, false
	}
	if spec.Kind != "" || spec.Alias != nil || spec.Model != "" || spec.ExplicitMachine {
		return convChannelTarget{}, false
	}
	if !sp.dispatchFailoverConfiguredLocked() {
		return convChannelTarget{}, false
	}
	st := sp.st.Settings
	if spec.Machine != st.WorkerMachine {
		return convChannelTarget{}, false
	}
	now := sp.now()
	primary := primaryDispatchTarget(st)
	if !sp.dispatchTargetCoolingLocked(primary, now) && sp.dispatchTargetAvailableLocked(primary, now) {
		return convChannelTarget{}, false
	}
	return sp.pickDispatchFallbackTargetLocked(primary, tried, nil, now)
}

func applyDefaultDispatchFallbackSpec(spec *SpawnSpec, picked convChannelTarget) {
	spec.Kind = picked.Kind
	spec.Machine = picked.Machine
	alias := picked.Alias
	spec.Alias = &alias
	spec.Model = picked.Model
	if spec.Effort == "" {
		spec.Effort = picked.Effort
	}
	spec.FollowedFallback = true
	spec.FallbackGen = picked.FallbackGen
	spec.StrictAlias = alias != ""
}

func convChannelTargetEqual(a, b convChannelTarget) bool {
	return a.FromDispatch == b.FromDispatch &&
		a.SlotID == b.SlotID &&
		a.Kind == b.Kind &&
		a.Machine == b.Machine &&
		a.Alias == b.Alias &&
		a.Model == b.Model &&
		a.Effort == b.Effort
}

// resolveDefaultDispatchSpec resolves an implicit default-dispatch SpawnSpec
// and verifies candidate launcher aliases (local and remote, cached or cold)
// before worker creation, re-validating against live settings and cooldowns
// under lock after each probe.
func (sp *Super) resolveDefaultDispatchSpec(spec *SpawnSpec) bool {
	if spec == nil {
		return false
	}
	var tried []string
	for step := 0; step < 32; step++ {
		sp.mu.Lock()
		picked, ok := sp.nextDefaultDispatchFallbackLocked(*spec, tried)
		sp.mu.Unlock()
		if !ok {
			return false
		}
		if picked.Alias != "" && sp.s != nil && sp.s.herdr != nil {
			ctx, cancel := context.WithTimeout(context.Background(), aliasAskTimeout)
			_, err := sp.s.aliasOn(ctx, picked.Machine, picked.Alias, kinds[picked.Kind])
			cancel()
			if err != nil {
				tried = appendTriedChannel(tried, picked.targetRef())
				continue
			}
			sp.mu.Lock()
			recheck, stillOK := sp.nextDefaultDispatchFallbackLocked(*spec, tried)
			sp.mu.Unlock()
			if !stillOK {
				return false
			}
			if !convChannelTargetEqual(picked, recheck) {
				continue
			}
			picked = recheck
		}
		applyDefaultDispatchFallbackSpec(spec, picked)
		return true
	}
	return false
}

func (sp *Super) recordDispatchQuotaCooldownLocked(target routerTargetRef, msg string) {
	if !sp.dispatchFailoverConfiguredLocked() || isConvAuthError(msg) {
		return
	}
	if classifyRouterQuotaError(msg) == quotaNone && !hardQuotaLineMatches(msg) {
		return
	}
	if err := sp.recordDispatchCooldownLocked(target, sp.now(), "quota", msg); err != nil {
		log.Printf("dispatch failover: record cooldown for %s: %v", target.key(), err)
	}
}
