package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"
)

const routerFallbackKey = "router_fallback"

type routerTransitionStamp struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
}

type confirmedAccountEvidence struct {
	Machine          string    `json:"machine,omitempty"`
	EndpointProvider string    `json:"endpoint_provider"`
	SessionID        string    `json:"session_id"`
	AccountHash      string    `json:"account_hash"`
	PoolKey          string    `json:"pool_key,omitempty"`
	Source           string    `json:"source"`
	CapturedAt       time.Time `json:"captured_at"`
}

type routerCooldownEntry struct {
	Key                    string    `json:"key"`
	AccountKey             string    `json:"account_key,omitempty"`
	PoolKey                string    `json:"pool_key,omitempty"`
	AccountMode            string    `json:"account_mode,omitempty"`
	ExhaustReason          string    `json:"exhaust_reason,omitempty"`
	ExhaustedAt            time.Time `json:"exhausted_at,omitzero"`
	CooldownEnd            time.Time `json:"cooldown_end,omitzero"`
	CooldownSource         string    `json:"cooldown_source,omitempty"`
	ResetWindowKind        string    `json:"reset_window_kind,omitempty"`
	ResetHint              string    `json:"reset_hint,omitempty"`
	ConsecutiveExhaustions int       `json:"consecutive_exhaustions,omitempty"`
	LastProbeAt            time.Time `json:"last_probe_at,omitzero"`
	LastProbeResult        string    `json:"last_probe_result,omitempty"`
}

type routerFallbackRuntime struct {
	HubInstanceID             string                         `json:"hub_instance_id"`
	SwitchGen                 uint64                         `json:"switch_gen"`
	Active                    bool                           `json:"active"`
	Phase                     string                         `json:"phase,omitempty"`
	Primary                   routerTargetRef                `json:"primary"`
	Current                   routerTargetRef                `json:"current"`
	CurrentSlotID             string                         `json:"current_slot_id,omitempty"`
	SameAliasAttempts         int                            `json:"same_alias_attempts,omitempty"`
	SameAliasTotalRotations   int                            `json:"same_alias_total_rotations,omitempty"`
	SameAliasConsecutiveFails int                            `json:"same_alias_consecutive_fails,omitempty"`
	SameAliasSessionHealthy   bool                           `json:"same_alias_session_healthy,omitempty"`
	SameAliasMax              int                            `json:"same_alias_max,omitempty"`
	LastSameAliasAt           time.Time                      `json:"last_same_alias_at,omitzero"`
	LastConfirmedAccount      *confirmedAccountEvidence      `json:"last_confirmed_account,omitempty"`
	SameAliasBannerDismiss    bool                           `json:"same_alias_banner_dismiss,omitempty"`
	ActivatedAt               time.Time                      `json:"activated_at,omitzero"`
	LastSwitchAt              time.Time                      `json:"last_switch_at,omitzero"`
	HopsThisOutage            int                            `json:"hops_this_outage,omitempty"`
	RecentTransitions         []routerTransitionStamp        `json:"recent_transitions,omitempty"`
	SuggestPool               bool                           `json:"suggest_pool,omitempty"`
	RecoveryNoticeKey         string                         `json:"recovery_notice_key,omitempty"`
	RecoveryNotifiedAt        time.Time                      `json:"recovery_notified_at,omitzero"`
	ResumeNotice              string                         `json:"resume_notice,omitempty"` // see resumeRouterOnSpare
	PrimaryReadyNotifiedAt    time.Time                      `json:"primary_ready_notified_at,omitzero"`
	ReadyDismissedAt          time.Time                      `json:"ready_dismissed_at,omitzero"`
	CascadeProbe              bool                           `json:"cascade_probe,omitempty"`
	CascadePane               string                         `json:"cascade_pane,omitempty"`
	CascadeSession            string                         `json:"cascade_session,omitempty"`
	RecoveryEntryID           string                         `json:"recovery_entry_id,omitempty"`
	Cooldowns                 map[string]routerCooldownEntry `json:"cooldowns,omitempty"`
	PreservedWorkspaces       map[string]string              `json:"preserved_workspaces,omitempty"`
	KeptPanes                 map[string]string              `json:"kept_panes,omitempty"` // pane left open by a switch → its preserved workspace
	KeptSessions              map[string]keptSession         `json:"kept_sessions,omitempty"`
	RetiredRecoveryPanes      map[string]retiredRecoveryPane `json:"retired_recovery_panes,omitempty"`
	Intent                    *routerSwitchIntent            `json:"intent,omitempty"`
	PendingTail               *coldSwitchTailRef             `json:"pending_tail,omitempty"`
}

func (rt routerFallbackRuntime) clone() routerFallbackRuntime {
	rt.Cooldowns = maps.Clone(rt.Cooldowns)
	rt.RecentTransitions = slices.Clone(rt.RecentTransitions)
	rt.PreservedWorkspaces = maps.Clone(rt.PreservedWorkspaces)
	return rt
}

func (sp *Super) loadRouterFallback() error {
	var raw string
	switch err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerFallbackKey).Scan(&raw); {
	case err == nil:
		if err := json.Unmarshal([]byte(raw), &sp.routerFallback); err != nil {
			return err
		}
		capLadderCooldowns(sp.routerFallback.Cooldowns, sp.now())
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return sp.ensureRouterHubIDLocked()
}

func (sp *Super) saveRouterFallbackLocked() error {
	return sp.commitRouterFallbackLocked(sp.routerFallback)
}

func (sp *Super) commitRouterFallbackLocked(state routerFallbackRuntime) error {
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeRouterProgressKV(tx, routerFallbackKey, state); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sp.publishRouterFallbackLocked(state)
	sp.notifySubscribersLocked()
	return nil
}

func (sp *Super) publishRouterFallbackLocked(next routerFallbackRuntime) {
	if sp.routerFallback.Phase != next.Phase || sp.routerFallback.SwitchGen != next.SwitchGen {
		sp.invalidateRouterPrimaryProbeLocked()
	}
	old := sp.routerFallback.Intent
	sp.routerFallback = next
	if old != nil && old.NewCallerID != "" &&
		(next.Intent == nil || next.Intent.NewCallerID != old.NewCallerID || next.Intent.State == coldSwitchInterrupted) {
		// Dropping an anchor must release a reserved credential. A Router
		// already published owns its credential independently of the intent.
		sp.revokeRouterCallerTokensLocked(func(rec routerCallerTokenRecord) bool {
			return rec.ID == old.NewCallerID && !rec.Active && rec.GraceUntil.IsZero()
		})
	}
}

func (sp *Super) effectiveRouterSettingsLocked() routerTargetRef {
	if intent := sp.routerFallback.Intent; intent != nil {
		return intent.Target
	}
	if sp.routerFallback.Active {
		return sp.routerFallback.Current
	}
	return primaryRouterTarget(sp.st.Settings)
}

func (sp *Super) isFallbackExhaustedLocked() bool {
	return sp.routerFallback.Phase == fallbackExhausted
}

func (sp *Super) currentRouterTargetLocked() routerTargetRef {
	rt := sp.routerFallback
	if !rt.Active {
		return primaryRouterTarget(sp.st.Settings)
	}
	target := rt.Current
	for _, slot := range sp.st.Settings.RouterFailover.Chain {
		if slot.ID == target.SlotID && target.sameLaunch(slot.target()) {
			target.AccountMode, target.SameAliasMaxRetries = slot.AccountMode, slot.SameAliasMaxRetries
			break
		}
	}
	return target
}
