package duomu

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	nodeKBModelRouteHeader = "X-Duomu-KB-Model-Route"

	// A switch normally lands within one heartbeat and makes untouched jobs due
	// at once. This wait covers jobs that already carry an earlier error.
	kbChannelRetryWait = 30 * time.Second
	// Every channel ahead of the last one may fail twice before it cools.
	kbChannelRetryMax = smallModelTransientCoolAfter * smallModelFailoverMaxSlots
)

// kbModelRoute identifies one decision by the hub to send knowledge-base work
// through a channel. The owner only echoes it: a result reported under any
// other ID says nothing about the current channel. Zero means no backup is
// configured, or the node predates channel reports.
type kbModelRoute struct {
	ID   string `json:"id"`
	Next bool   `json:"next,omitempty"` // another channel can take over if this one fails
}

// kbModelFault is the owner's classification of a failed call. The full error
// never crosses the node boundary.
type kbModelFault struct {
	Cool         bool   `json:"cool,omitempty"` // quota or account error: leave the channel at once
	Reason       string `json:"reason"`
	RetryAfterMs int64  `json:"retry_after_ms,omitempty"`
}

func newKBModelFault(err error) *kbModelFault {
	action, reason, retryAfter := classifySmallModelFailoverError(err)
	if action == smFailoverNone {
		return nil
	}
	return &kbModelFault{Cool: action == smFailoverImmediateCool, Reason: reason, RetryAfterMs: retryAfter.Milliseconds()}
}

func (f *kbModelFault) classify() (smallModelFailoverAction, string, time.Duration) {
	if f == nil {
		return smFailoverNone, "", 0
	}
	action := smFailoverTransient
	if f.Cool {
		action = smFailoverImmediateCool
	}
	return action, f.Reason, time.Duration(f.RetryAfterMs) * time.Millisecond
}

// kbWaitsForChannel reports whether work should be retried shortly on the
// hub's next channel instead of being backed off or marked done. Once every
// channel has failed the error is an ordinary one again.
func kbWaitsForChannel(err error) bool {
	var failure kbChannelFailure
	return errors.As(err, &failure)
}

// kbChannelFailure marks a failure after which the hub has another channel to
// offer, so the job should be retried without spending one of its attempts.
type kbChannelFailure struct{ error }

func (e kbChannelFailure) Unwrap() error { return e.error }

// kbModelRouter is the only place that picks the knowledge base's channel. It
// lives on the hub and keeps cooldowns in the shared small-model state.
type kbModelRouter struct {
	mu sync.Mutex
	kbRouteDecision
}

type kbRouteDecision struct {
	id           string
	primary      SmallModelProvider
	primaryKey   string
	primaryModel string
	cand         smallModelCandidate
	probing      bool // the primary is being retried after its cooldown
	// A round is one piece of work moving down the channels, as one call does
	// in callWithFallback: it ends when a channel answers or all have failed.
	primaryErr error                 // the primary's failure in this round
	tried      []smallModelCandidate // channels that failed in this round
}

func (d *kbRouteDecision) endRound() {
	d.primaryErr, d.tried = nil, nil
}

func (d *kbRouteDecision) untried(c smallModelCandidate) bool {
	return !slices.ContainsFunc(d.tried, func(t smallModelCandidate) bool { return sameKBChannel(t, c) })
}

func (r *kbModelRouter) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kbRouteDecision = kbRouteDecision{}
}

func sameKBChannel(a, b smallModelCandidate) bool {
	return a.IsPrimary == b.IsPrimary && a.SlotID == b.SlotID && a.Provider.ID == b.Provider.ID && a.Model == b.Model &&
		a.ConfigEpoch == b.ConfigEpoch && a.PrimaryConfigEpoch == b.PrimaryConfigEpoch
}

// choose replaces the user's model in cfg with the channel to use right now.
// Without a usable backup cfg is left exactly as it was.
func (r *kbModelRouter) choose(sm *smallModelHost, cfg *kbOwnerConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	primary, model := *cfg.Provider, cfg.Settings.Model
	if !slices.Contains(primary.Models, model) || !sm.hasConfiguredBackup(primary.ID, model) {
		return
	}
	plan := sm.resolveFailoverPlan(primary.ID, model, false)
	defer plan.Release()
	if len(plan.Candidates) == 0 {
		return
	}
	// The first channel not yet tried in this round, as callWithFallback
	// moves on after one failure even though the channel has not cooled.
	cand := plan.Candidates[0]
	samePrimary := r.id != "" && r.primary.ID == primary.ID && r.primaryModel == model
	// A primary back from its cooldown is retried even if it failed earlier
	// in a round that no channel has answered yet.
	if !samePrimary || r.cand.PrimaryConfigEpoch != plan.PrimaryConfigEpoch || plan.PrimaryProbeReserved {
		r.endRound()
	}
	if i := slices.IndexFunc(plan.Candidates, r.untried); i > 0 {
		cand = plan.Candidates[i]
	}
	// Another caller may hold the recovery probe for a moment. That must not
	// bounce a knowledge base already retrying the primary to a backup and back.
	if plan.PrimaryProbeBusy && samePrimary && r.probing && r.cand.PrimaryConfigEpoch == plan.PrimaryConfigEpoch {
		cand = r.cand
	}
	same := samePrimary && sameKBChannel(r.cand, cand)
	if !same {
		r.id = randomToken()
	}
	r.probing = plan.PrimaryProbeReserved || same && r.probing
	r.primary, r.primaryKey, r.primaryModel, r.cand = primary, cfg.Key, model, cand

	next := slices.ContainsFunc(plan.Candidates, func(c smallModelCandidate) bool {
		return !sameKBChannel(c, cand) && r.untried(c)
	})
	cfg.Route = kbModelRoute{ID: r.id, Next: next}
	if !cand.IsPrimary {
		provider := cand.Provider
		provider.Models = []string{cand.Model}
		cfg.Provider, cfg.Key = &provider, cand.APIKey
		cfg.Settings.ProviderID, cfg.Settings.Model = provider.ID, cand.Model
	}
}

// live re-checks a route against the hub's current settings right before a
// local owner sends.
func (r *kbModelRouter) live(sm *smallModelHost, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.id == id && sm.verifyCandidateBeforeSend(r.cand)
}

// settle records a reported result against the channel it was sent through and
// rewrites it for the alert tracker, which follows the user's own model. It
// returns false when nothing should reach the tracker: the report belongs to an
// earlier decision, or another channel is about to take over.
func (r *kbModelRouter) settle(sm *smallModelHost, id string, out *smallModelOutcome) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sm == nil || r.id != id {
		return false
	}
	cand := r.cand
	out.providerID, out.providerName, out.model = r.primary.ID, r.primary.Name, r.primaryModel
	if out.err == nil {
		r.probing = false
		primaryErr := r.primaryErr
		r.endRound()
		if cand.IsPrimary {
			sm.logPrimaryRestored(r.primary, r.primaryModel, sm.recordPrimarySuccessWithEpoch(r.primary.ID, r.primaryModel, cand.ConfigEpoch))
			return true
		}
		if sm.recordBackupSuccess(r.primary.ID, r.primaryModel, cand, primaryErr, r.primaryKey, r.primary.ProxyURL) {
			sm.logSwitchToBackup(r.primary, r.primaryModel, cand, primaryErr, r.primaryKey)
		}
		out.backupHandled = true
		return true
	}
	if action, _, _ := classifySmallModelFailoverError(out.err); action == smFailoverNone {
		r.endRound()
		return true
	}
	sm.recordTargetFailureWithEpoch(cand.Provider.ID, cand.Model, cand.APIKey, cand.Provider.ProxyURL, out.err, cand.ConfigEpoch, r.probing)
	r.probing = false // jobs that failed at the same time lengthen the cooldown once
	if cand.IsPrimary {
		r.primaryErr = out.err
	}
	r.tried = append(r.tried, cand)
	plan := sm.resolveFailoverPlan(r.primary.ID, r.primaryModel, false)
	defer plan.Release()
	if slices.ContainsFunc(plan.Candidates, r.untried) {
		return false
	}
	// Every channel failed: report the round once, as the primary's failure.
	if r.primaryErr != nil {
		out.err = r.primaryErr
	}
	r.endRound()
	return true
}

func (m *kbOwnerModel) bind(cfg kbOwnerConfig, provider SmallModelProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.provider, m.key, m.model, m.route = provider, cfg.Key, cfg.Settings.Model, cfg.Route
}

// routed returns the credentials for a call together with the decision they
// belong to, so a config change cannot attribute the call to a newer channel.
func (m *kbOwnerModel) routed(providerID, model string) (SmallModelProvider, string, kbModelRoute, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.route.ID != "" && m.model != model {
		return SmallModelProvider{}, "", kbModelRoute{}, false
	}
	return m.provider, m.key, m.route, providerID != "" && providerID == m.provider.ID
}

// checkRoute runs once every wait before a send is over.
func (m *kbOwnerModel) checkRoute(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	current := m.route.ID == id
	m.mu.RUnlock()
	if !current || m.router != nil && !m.router.live(m.hub, id) {
		return errKBModelUnbound
	}
	return nil
}

// awaitingRoute reports a channel failure the hub has not answered yet. Work
// waits for the answer instead of running every due job into the same failure.
func (m *kbOwnerModel) awaitingRoute() bool {
	m.outcomeMu.Lock()
	defer m.outcomeMu.Unlock()
	return slices.ContainsFunc(m.outcomes, func(ev kbModelOutcomeEvent) bool { return ev.Fault != nil })
}

func (e *kbEngine) awaitingRoute() bool {
	ex, ok := e.executor.(*kbSmallModelExecutor)
	if !ok {
		return false
	}
	owner, ok := ex.host.(*kbOwnerModel)
	return ok && owner.awaitingRoute()
}

// retryOnNextChannel reports whether a failed job may wait for the hub's next
// channel without spending an attempt. The limit keeps a job that breaks every
// model from running forever.
func (e *kbEngine) retryOnNextChannel(jobID string, err error) bool {
	if !kbWaitsForChannel(err) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.channelRetries[jobID] >= kbChannelRetryMax {
		return false
	}
	ensureMap(&e.channelRetries)
	e.channelRetries[jobID]++
	return true
}
