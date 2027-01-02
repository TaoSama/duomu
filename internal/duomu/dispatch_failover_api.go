package duomu

import (
	"log"
	"net/http"
	"sync"
	"time"
)

const dispatchFallbackAPI = "/api/super/dispatch/fallback/"

func (s *Server) dispatchFallbackRoutes(api func(string, http.HandlerFunc)) {
	api("POST "+dispatchFallbackAPI+"probe", s.superProbeDispatchFallback)
}

type dispatchFallbackSlotView struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind,omitempty"`
	Machine        string    `json:"machine,omitempty"`
	Alias          string    `json:"alias,omitempty"`
	Model          string    `json:"model,omitempty"`
	Number         int       `json:"number,omitempty"`
	Label          string    `json:"label,omitempty"`
	Status         string    `json:"status,omitempty"`
	CooldownEnd    time.Time `json:"cooldown_end,omitzero"`
	CooldownUntil  time.Time `json:"cooldown_until,omitzero"`
	CooldownReason string    `json:"cooldown_reason,omitempty"`
}

type convRetryChannelOption struct {
	ID            string    `json:"id"`
	Role          string    `json:"role"` // "active" | "default" | "primary" | "dispatch_backup" | "router_backup"
	Number        int       `json:"number,omitempty"`
	Kind          string    `json:"kind,omitempty"`
	Machine       string    `json:"machine,omitempty"`
	Alias         string    `json:"alias,omitempty"`
	Model         string    `json:"model,omitempty"`
	Label         string    `json:"label,omitempty"`
	Status        string    `json:"status,omitempty"`
	CooldownEnd   time.Time `json:"cooldown_end,omitzero"`
	CooldownUntil time.Time `json:"cooldown_until,omitzero"`
}

type dispatchFallbackView struct {
	Enabled               bool                       `json:"enabled"`
	Configured            bool                       `json:"configured"`
	Primary               routerFallbackTargetView   `json:"primary"`
	PrimaryCooldownEnd    time.Time                  `json:"primary_cooldown_end,omitzero"`
	PrimaryCooldownUntil  time.Time                  `json:"primary_cooldown_until,omitzero"`
	PrimaryCooldownReason string                     `json:"primary_cooldown_reason,omitempty"`
	Cooldowns             map[string]time.Time       `json:"cooldowns,omitempty"`
	Slots                 []dispatchFallbackSlotView `json:"slots,omitempty"`
	RetryChannels         []convRetryChannelOption   `json:"retry_channels,omitempty"`
	Policy                RouterFailoverPolicy       `json:"policy"`
	AvailableMachines     []string                   `json:"available_machines,omitempty"`
}

func (sp *Super) convRetryChannelOptionsLocked(now time.Time, primary routerTargetRef, slots []dispatchFallbackSlotView, primaryCooldown time.Time) []convRetryChannelOption {
	st := sp.st.Settings
	configured := sp.dispatchFailoverConfiguredLocked()
	var opts []convRetryChannelOption
	if configured {
		if primary.Kind != "" {
			opts = append(opts, convRetryChannelOption{
				ID:            "default",
				Role:          "default",
				Kind:          primary.Kind,
				Machine:       primary.Machine,
				Alias:         primary.Alias,
				Model:         primary.Model,
				Label:         routerFallbackLabel(primary),
				CooldownEnd:   primaryCooldown,
				CooldownUntil: primaryCooldown,
			})
		}
		for _, s := range slots {
			opts = append(opts, convRetryChannelOption{
				ID:            s.ID,
				Role:          "dispatch_backup",
				Number:        s.Number,
				Kind:          s.Kind,
				Machine:       s.Machine,
				Alias:         s.Alias,
				Model:         s.Model,
				Label:         s.Label,
				Status:        s.Status,
				CooldownEnd:   s.CooldownEnd,
				CooldownUntil: s.CooldownUntil,
			})
		}
		return opts
	}
	fb := sp.routerFallbackViewLocked(now)
	activePhase := fb != nil && (fb.Phase == "active" || fb.Phase == "primary_ready")
	if activePhase && fb.Current.Kind != "" {
		curRef := normalizedConvTarget(routerTargetRef{
			Kind: fb.Current.Kind, Machine: fb.Current.Machine, Alias: fb.Current.Alias, Model: fb.Current.Model,
		})
		opts = append(opts, convRetryChannelOption{
			ID:      "active",
			Role:    "active",
			Number:  fb.CurrentSlotNumber,
			Kind:    fb.Current.Kind,
			Machine: fb.Current.Machine,
			Alias:   fb.Current.Alias,
			Model:   fb.Current.Model,
			Label:   routerFallbackLabel(curRef),
		})
	}
	if primary.Kind != "" {
		opts = append(opts, convRetryChannelOption{
			ID:      "default",
			Role:    "default",
			Kind:    primary.Kind,
			Machine: primary.Machine,
			Alias:   primary.Alias,
			Model:   primary.Model,
			Label:   routerFallbackLabel(primary),
		})
	}
	routerPrimary := primaryRouterTarget(st)
	if fb != nil && fb.Primary.Kind != "" {
		priRef := normalizedConvTarget(routerTargetRef{
			Kind: fb.Primary.Kind, Machine: fb.Primary.Machine, Alias: fb.Primary.Alias, Model: fb.Primary.Model,
		})
		opts = append(opts, convRetryChannelOption{
			ID:            "primary",
			Role:          "primary",
			Kind:          fb.Primary.Kind,
			Machine:       fb.Primary.Machine,
			Alias:         fb.Primary.Alias,
			Model:         fb.Primary.Model,
			Label:         routerFallbackLabel(priRef),
			CooldownEnd:   fb.PrimaryCooldownEnd,
			CooldownUntil: fb.PrimaryCooldownEnd,
		})
	} else if routerPrimary.Kind != "" {
		opts = append(opts, convRetryChannelOption{
			ID:      "primary",
			Role:    "primary",
			Kind:    routerPrimary.Kind,
			Machine: routerPrimary.Machine,
			Alias:   routerPrimary.Alias,
			Model:   routerPrimary.Model,
			Label:   routerFallbackLabel(routerPrimary),
		})
	}
	if fb != nil {
		for _, s := range fb.Slots {
			if s.ID == "" || s.Status == "disabled" {
				continue
			}
			if activePhase && fb.CurrentSlotID == s.ID {
				continue
			}
			var coolEnd time.Time
			if s.Status == probeLimited {
				coolEnd = s.CooldownEnd
			}
			opts = append(opts, convRetryChannelOption{
				ID:            s.ID,
				Role:          "router_backup",
				Number:        s.Number,
				Kind:          s.Kind,
				Machine:       s.Machine,
				Alias:         s.Alias,
				Model:         s.Model,
				Label:         s.Label,
				Status:        s.Status,
				CooldownEnd:   coolEnd,
				CooldownUntil: coolEnd,
			})
		}
	}
	return opts
}

func (sp *Super) dispatchFallbackViewLocked(now time.Time) *dispatchFallbackView {
	st := sp.st.Settings
	if st.WorkerKind == "" && !st.DispatchFailover.Enabled && len(st.DispatchFailover.Chain) == 0 &&
		!st.RouterFailover.Enabled && len(st.RouterFailover.Chain) == 0 {
		return nil
	}
	policy := effectiveDispatchFailoverPolicy(st)
	primary := primaryDispatchTarget(st)
	rt := sp.dispatchFailover
	configured := sp.dispatchFailoverConfiguredLocked()
	v := &dispatchFallbackView{
		Enabled:           policy.Enabled,
		Configured:        configured,
		Primary:           fallbackTargetView(primary),
		Policy:            policy,
		AvailableMachines: sp.dispatchAvailableMachinesLocked(),
	}
	if cd, ok := rt.Cooldowns[primary.key()]; ok && cd.CooldownEnd.After(now) {
		v.PrimaryCooldownEnd = cd.CooldownEnd
		v.PrimaryCooldownUntil = cd.CooldownEnd
		v.PrimaryCooldownReason = cd.ExhaustReason
	}
	for k, cd := range rt.Cooldowns {
		if k != "" && cd.CooldownEnd.After(now) {
			if v.Cooldowns == nil {
				v.Cooldowns = make(map[string]time.Time)
			}
			v.Cooldowns[k] = cd.CooldownEnd
		}
	}
	if configured {
		for i, s := range policy.Chain {
			if !s.Enabled {
				continue
			}
			target := normalizedConvTarget(s.target())
			slot := dispatchFallbackSlotView{
				ID:      s.ID,
				Kind:    target.Kind,
				Machine: target.Machine,
				Alias:   target.Alias,
				Model:   target.Model,
				Number:  i + 1,
				Label:   routerFallbackLabel(target),
			}
			c := rt.Cooldowns[target.key()]
			switch {
			case c.CooldownEnd.After(now):
				slot.Status = probeLimited
				slot.CooldownEnd = c.CooldownEnd
				slot.CooldownUntil = c.CooldownEnd
				slot.CooldownReason = c.ExhaustReason
			case c.LastProbeResult == probeHealthy || c.LastProbeResult == probeError || c.LastProbeResult == probeUnsupported:
				slot.Status = c.LastProbeResult
			}
			v.Slots = append(v.Slots, slot)
		}
	}
	v.RetryChannels = sp.convRetryChannelOptionsLocked(now, primary, v.Slots, v.PrimaryCooldownEnd)
	return v
}

func (s *Server) superProbeDispatchFallback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Settings *Settings `json:"settings"`
	}
	if !decode(w, r, &req) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	saved := cloneSettings(sp.st.Settings)
	sp.mu.Unlock()
	st := saved
	if req.Settings != nil {
		draft := *req.Settings
		draft.DispatchFailover.AutoRestore = false
		for i := range draft.DispatchFailover.Chain {
			slot := &draft.DispatchFailover.Chain[i]
			slot.Machine = s.machineByName(slot.Machine)
			slot.Args = nil
			for _, prev := range saved.DispatchFailover.Chain {
				if slot.ID == prev.ID && slot.Kind == prev.Kind && slot.Machine == prev.Machine && slot.Alias == prev.Alias {
					slot.Args = prev.Args
					break
				}
			}
		}
		draft.WorkerMachine = s.machineByName(draft.WorkerMachine)
		st = draft
	}
	if err := st.DispatchFailover.validateDispatch(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	primary := primaryDispatchTarget(st)
	if kinds[primary.Kind] == "" || !modelNameRe.MatchString(primary.Model) ||
		!modelNameRe.MatchString(primary.Effort) || (primary.Alias != "" && !aliasNameRe.MatchString(primary.Alias)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "派活默认通道启动选项无效"})
		return
	}
	type slotProbeResult struct {
		ID string `json:"id"`
		routerQuotaProbe
	}
	out := struct {
		Primary routerQuotaProbe  `json:"primary"`
		Chain   []slotProbeResult `json:"chain"`
	}{Chain: make([]slotProbeResult, len(st.DispatchFailover.Chain))}
	slotTargets := make([]routerTargetRef, len(st.DispatchFailover.Chain))
	slotResults := make([]routerQuotaProbe, len(st.DispatchFailover.Chain))
	sp.mu.Lock()
	probeStartedAt := sp.now()
	beforeVer := make(map[string]uint64, 1+len(st.DispatchFailover.Chain))
	beforeVer[primary.key()] = sp.dispatchCooldownVer[primary.key()]
	for i, slot := range st.DispatchFailover.Chain {
		if !slot.Enabled {
			continue
		}
		target := normalizedConvTarget(slot.target())
		slotTargets[i] = target
		beforeVer[target.key()] = sp.dispatchCooldownVer[target.key()]
	}
	sp.mu.Unlock()
	ctx := r.Context()
	var wg sync.WaitGroup
	wg.Go(func() { out.Primary = sp.probeRouterTarget(ctx, primary, nil) })
	for i, slot := range st.DispatchFailover.Chain {
		out.Chain[i].ID = slot.ID
		if !slot.Enabled {
			out.Chain[i].Status = "disabled"
			continue
		}
		target := slotTargets[i]
		wg.Go(func() {
			res := sp.probeRouterTarget(ctx, target, nil)
			slotResults[i] = res
			out.Chain[i].routerQuotaProbe = res
		})
	}
	wg.Wait()

	// Persist probe outcomes into kv.dispatch_failover for targets matching the
	// saved dispatch configuration (or all probed targets when probing saved settings).
	sp.mu.Lock()
	savedKeys := map[string]bool{primaryDispatchTarget(sp.st.Settings).key(): true}
	for _, slot := range sp.st.Settings.DispatchFailover.Chain {
		if slot.Enabled {
			savedKeys[normalizedConvTarget(slot.target()).key()] = true
		}
	}
	var persistTargets []routerTargetRef
	var persistResults []routerQuotaProbe
	if req.Settings == nil || savedKeys[primary.key()] {
		persistTargets = append(persistTargets, primary)
		persistResults = append(persistResults, out.Primary)
	}
	for i, target := range slotTargets {
		if target.Kind == "" {
			continue
		}
		if req.Settings == nil || savedKeys[target.key()] {
			persistTargets = append(persistTargets, target)
			persistResults = append(persistResults, slotResults[i])
		}
	}
	if err := sp.recordDispatchProbeResultsLocked(persistTargets, persistResults, beforeVer, probeStartedAt, sp.now()); err != nil {
		log.Printf("dispatch failover: persist probe results: %v", err)
	}
	sp.mu.Unlock()

	writeJSON(w, http.StatusOK, out)
}
