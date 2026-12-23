package duomu

import (
	"fmt"
	"time"
)

type routerFallbackTargetView struct {
	Kind    string `json:"kind"`
	Machine string `json:"machine,omitempty"`
	Alias   string `json:"alias,omitempty"`
	Model   string `json:"model,omitempty"`
}

func fallbackTargetView(target routerTargetRef) routerFallbackTargetView {
	return routerFallbackTargetView{target.Kind, target.Machine, target.Alias, target.Model}
}

type routerFallbackSlotView struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind,omitempty"`
	Machine     string    `json:"machine,omitempty"`
	Alias       string    `json:"alias,omitempty"`
	Model       string    `json:"model,omitempty"`
	Number      int       `json:"number,omitempty"`
	Label       string    `json:"label,omitempty"`
	Status      string    `json:"status,omitempty"`
	CooldownEnd time.Time `json:"cooldown_end,omitzero"`
}

type routerFallbackSpareView struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Number int    `json:"number"`
}

type routerFallbackView struct {
	SuggestPool             bool                     `json:"suggest_pool,omitempty"`
	Phase                   string                   `json:"phase"`
	SwitchGen               uint64                   `json:"switch_gen"`
	Primary                 routerFallbackTargetView `json:"primary"`
	Current                 routerFallbackTargetView `json:"current"`
	CurrentSlotID           string                   `json:"current_slot_id,omitempty"`
	CurrentSlotNumber       int                      `json:"current_slot_number,omitempty"`
	SameAliasAttempts       int                      `json:"same_alias_attempts,omitempty"`
	SameAliasTotalRotations int                      `json:"same_alias_total_rotations,omitempty"`
	SameAliasMax            int                      `json:"same_alias_max,omitempty"`
	SameAliasBannerDismiss  bool                     `json:"same_alias_banner_dismiss,omitempty"`
	PrimaryCooldownEnd      time.Time                `json:"primary_cooldown_end,omitzero"`
	RecentRecoveryAt        time.Time                `json:"recent_recovery_at,omitzero"`
	ReadyDismissedAt        time.Time                `json:"ready_dismissed_at,omitzero"`
	PrimaryProbeUnsupported bool                     `json:"primary_probe_unsupported,omitempty"`
	RecoveryEntryID         string                   `json:"recovery_entry_id,omitempty"`
	ResetWindowKind         string                   `json:"reset_window_kind,omitempty"`
	ResetHint               string                   `json:"reset_hint,omitempty"`
	FirstSpare              *routerFallbackSpareView `json:"first_spare,omitempty"`
	Slots                   []routerFallbackSlotView `json:"slots,omitempty"`
}

func (sp *Super) routerFallbackViewLocked(now time.Time) *routerFallbackView {
	rt := sp.routerFallback
	if !sp.st.Settings.RouterFailover.Enabled && rt.Phase == "" {
		return nil
	}
	primary := rt.Primary
	if primary.Kind == "" {
		primary = primaryRouterTarget(sp.st.Settings)
	}
	current := sp.effectiveRouterSettingsLocked()
	cooling := rt.Cooldowns[primary.key()]
	v := &routerFallbackView{
		SuggestPool: rt.SuggestPool, Phase: rt.Phase, SwitchGen: rt.SwitchGen, Primary: fallbackTargetView(primary), Current: fallbackTargetView(current),
		CurrentSlotID: rt.CurrentSlotID, SameAliasAttempts: rt.SameAliasAttempts, SameAliasTotalRotations: rt.SameAliasTotalRotations,
		SameAliasMax: rt.SameAliasMax, SameAliasBannerDismiss: rt.SameAliasBannerDismiss, PrimaryCooldownEnd: cooling.CooldownEnd,
		ReadyDismissedAt: rt.ReadyDismissedAt, PrimaryProbeUnsupported: cooling.LastProbeResult == probeUnsupported || sp.primaryProbeKnownUnsupportedLocked(primary), RecoveryEntryID: rt.RecoveryEntryID, ResetWindowKind: cooling.ResetWindowKind, ResetHint: cooling.ResetHint,
	}
	for _, c := range rt.Cooldowns {
		if c.CooldownEnd.After(now) && (v.RecentRecoveryAt.IsZero() || c.CooldownEnd.Before(v.RecentRecoveryAt)) {
			v.RecentRecoveryAt = c.CooldownEnd
		}
	}
	for i, s := range sp.st.Settings.RouterFailover.Chain {
		if !s.Enabled {
			continue
		}
		target := s.target()
		slot := routerFallbackSlotView{
			ID: s.ID, Kind: s.Kind, Machine: s.Machine, Alias: s.Alias, Model: s.Model,
			Number: i + 1, Label: routerFallbackLabel(target),
		}
		c := rt.Cooldowns[target.key()]
		switch {
		case s.ID == rt.CurrentSlotID:
			v.CurrentSlotNumber = i + 1
			if rt.Phase != fallbackExhausted && !c.CooldownEnd.After(now) {
				slot.Status = "active"
			}
		case v.FirstSpare == nil && !c.CooldownEnd.After(now) && !sp.sameRouterSinglePool(rt, current, target):
			v.FirstSpare = &routerFallbackSpareView{s.ID, routerFallbackLabel(target), i + 1}
		}
		if c.CooldownEnd.After(now) {
			slot.Status, slot.CooldownEnd = "limited", c.CooldownEnd
		} else if slot.Status == "" && c.LastProbeResult == "healthy" {
			slot.Status = "healthy"
		}
		v.Slots = append(v.Slots, slot)
	}
	return v
}

func (sp *Super) primaryProbeKnownUnsupportedLocked(primary routerTargetRef) bool {
	if kinds[primary.Kind] != "agy" {
		return false
	}
	var alias *LauncherAlias
	if primary.Alias != "" && sp.s != nil {
		if snap, ok := sp.s.aliases.get(primary.Machine); ok && snap.err == "" {
			for i := range snap.rep.Aliases {
				a := &snap.rep.Aliases[i]
				if a.Name == primary.Alias && a.Kind == "agy" {
					alias = a
					break
				}
			}
		}
	}
	return agyEnvUnsupported(alias, primary.Machine == "")
}

func routerFallbackLabel(target routerTargetRef) string {
	label := agentLabel(target.Kind)
	if target.Alias != "" {
		label += " · " + target.Alias
	} else if target.Model != "" {
		label += " · " + target.Model
	}
	return label
}

func (sp *Super) sameRouterSinglePool(rt routerFallbackRuntime, current, candidate routerTargetRef) bool {
	if current.AccountMode == RouterAccountPool || candidate.AccountMode == RouterAccountPool || current.Machine != candidate.Machine {
		return false
	}
	a, b := rt.Cooldowns[current.key()], rt.Cooldowns[candidate.key()]
	return a.AccountKey != "" && a.AccountKey == b.AccountKey && a.PoolKey == b.PoolKey
}

func (sp *Super) nextRouterSpareLocked(rt routerFallbackRuntime, current routerTargetRef, now time.Time) (routerTargetRef, bool) {
	for _, s := range sp.st.Settings.RouterFailover.Chain {
		candidate := s.target()
		if !s.Enabled || candidate.key() == current.key() || rt.Cooldowns[candidate.key()].CooldownEnd.After(now) ||
			sp.sameRouterSinglePool(rt, current, candidate) {
			continue
		}
		if sp.s != nil && sp.s.herdr != nil {
			if _, err := sp.s.herdr.machine(candidate.Machine); err != nil {
				continue
			}
		}
		return candidate, true
	}
	return routerTargetRef{}, false
}

func (sp *Super) routerRecoveryOptions(rt routerFallbackRuntime) []RouterSwitchOption {
	current := rt.Current
	if !rt.Active {
		current = rt.Primary
	}
	var options []RouterSwitchOption
	for i, s := range sp.st.Settings.RouterFailover.Chain {
		target := s.target()
		if !s.Enabled || target.key() == current.key() || sp.sameRouterSinglePool(rt, current, target) {
			continue
		}
		label := fmt.Sprintf("切至备用 #%d（%s）", i+1, routerFallbackLabel(target))
		options = append(options, RouterSwitchOption{ID: s.ID, Label: label})
	}
	return options
}

func (sp *Super) routerRecoveryTargetLocked(id string, now time.Time) (routerTargetRef, bool) {
	rt := sp.routerFallback
	view := sp.routerFallbackViewLocked(now)
	if view == nil || (rt.Phase != fallbackExhausted && (rt.Phase != fallbackRotated || view.FirstSpare == nil || view.FirstSpare.ID != id)) {
		return routerTargetRef{}, false
	}
	if rt.Phase == fallbackExhausted {
		valid := false
		for _, option := range sp.routerRecoveryOptions(rt) {
			valid = valid || option.ID == id
		}
		if !valid {
			return routerTargetRef{}, false
		}
	}
	for _, slot := range sp.st.Settings.RouterFailover.Chain {
		if slot.Enabled && slot.ID == id {
			return slot.target(), true
		}
	}
	return routerTargetRef{}, false
}
