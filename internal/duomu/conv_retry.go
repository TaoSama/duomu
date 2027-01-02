package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	convRetryOldSessionRunningCode = "old_session_still_running"
	convRetryOldSessionRunningMsg  = "旧会话还在运行，先停掉它再重试"
)

var convRetryStopTimeout = 5 * time.Second

type convRetryStopTarget struct {
	Name      string
	CreatedAt time.Time
	PaneID    string
	Machine   string
}

type convStopResult struct {
	Stopped bool
	Worker  string
	PaneID  string
	Err     error
}

// convRetryWorkerBinding durably binds a retried/fallback trigger to the
// specific replacement worker instance launched for it. Only that exact live
// instance may receive the replayed trigger, including after a Hub restart.
type convRetryWorkerBinding struct {
	Worker     string    `json:"worker"`
	InstanceID string    `json:"instance_id,omitempty"`
	CreatedAt  time.Time `json:"created_at,omitzero"`
}

func cloneConvRetryWorkerBinding(in *convRetryWorkerBinding) *convRetryWorkerBinding {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func newConvRetryWorkerBinding(w *Worker) *convRetryWorkerBinding {
	if w == nil || w.Name == "" || (w.InstanceID == "" && w.CreatedAt.IsZero()) {
		return nil
	}
	return &convRetryWorkerBinding{
		Worker:     w.Name,
		InstanceID: w.InstanceID,
		CreatedAt:  w.CreatedAt,
	}
}

func (b *convRetryWorkerBinding) matches(w *Worker) bool {
	if b == nil || w == nil || b.Worker == "" || w.Name != b.Worker {
		return false
	}
	if b.InstanceID == "" && b.CreatedAt.IsZero() {
		return false
	}
	if w.Ended || w.Stopped || w.BotAgentRetiring {
		return false
	}
	if b.InstanceID != "" && w.InstanceID != b.InstanceID {
		return false
	}
	if !b.CreatedAt.IsZero() && !w.CreatedAt.Equal(b.CreatedAt) {
		return false
	}
	return true
}

func (sp *Super) convRetryBindingActiveLocked(t *Trigger) bool {
	if sp == nil || t == nil || t.ConvRetryWorker == nil {
		return false
	}
	return t.ConvRetryWorker.matches(sp.st.Workers[t.ConvRetryWorker.Worker])
}

// convRetryBindingOwnedLocked reports whether t is already owned by a live
// bound replacement worker that has not failed this trigger (either queued
// awaiting delivery or already handed off and handling it). Replaying the same
// retry click must return 409 without stopping or replacing that new worker.
func (sp *Super) convRetryBindingOwnedLocked(t *Trigger) bool {
	if sp == nil || t == nil || t.ConvRetryWorker == nil {
		return false
	}
	w := sp.st.Workers[t.ConvRetryWorker.Worker]
	if !t.ConvRetryWorker.matches(w) {
		return false
	}
	if t.Status == "queued" && t.WaitForConvWorker {
		return true
	}
	if !w.RuntimeError && w.LastFailedTrigger != t.ID && (len(t.Deliveries) > 0 || w.ConvTrigger == t.ID || t.Status == "delivered") {
		return true
	}
	return false
}

// updateConvTriggerLocked persists update on the stored trigger, or applies it
// to t alone when t is not in the store. It reports false if saving failed.
func (sp *Super) updateConvTriggerLocked(t *Trigger, update func(*Trigger)) bool {
	if cur := sp.st.trigger(t.ID); cur != nil {
		return sp.updateDeliveryLocked([]*Trigger{cur}, nil, update)
	}
	update(t)
	return true
}

// failConvRetryOldSessionLocked fails a queued retry that would have to start
// beside a session not confirmed stopped, and tells the human. The trigger can
// be retried again. The notice waits for a successful save so that a failing
// database does not add one on every tick.
func (sp *Super) failConvRetryOldSessionLocked(t *Trigger, w *Worker, convID string) {
	if sp.updateConvTriggerLocked(t, func(tr *Trigger) {
		tr.failConvLaunch()
		tr.Targets = nil
	}) {
		sp.notifyConvOldSessionStillRunningLocked(w, convID, t.ID)
	}
}

// convRetryAnsweredLocked reports whether t is a retried or switched request that
// already has an answer sent or on its way.
func (sp *Super) convRetryAnsweredLocked(t *Trigger) (bool, error) {
	if !t.WaitForConvWorker || (!t.ConvRetried && t.ConvChannel == nil) {
		return false, nil
	}
	_, convID, _ := channelOf(t.Thread)
	return hasActiveTriggerAnswerExec(sp.db, convID, t.ID)
}

// recallAnsweredConvRetries is the last check before the prompt is typed:
// copying attachments can take long enough for an answer to arrive. Nothing has
// been sent yet, so the whole batch gives up its delivery attempt; answered
// requests are settled and the others wait for the next tick.
func (sp *Super) recallAnsweredConvRetries(target string, list []*Trigger) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !slices.ContainsFunc(list, func(t *Trigger) bool {
		answered, err := sp.convRetryAnsweredLocked(t)
		return answered || err != nil
	}) {
		return false
	}
	sp.finishDeliveryUnreachedLocked(target, list)
	for _, t := range list {
		sp.holdAnsweredConvRetryLocked(t)
	}
	return true
}

// holdAnsweredConvRetryLocked reports whether a retried or switched request must
// not go to a worker, whether or not one is live: it already has an answer sent
// or on its way, which settles it, or that could not be read, which leaves it
// queued for the next tick.
func (sp *Super) holdAnsweredConvRetryLocked(t *Trigger) bool {
	answered, err := sp.convRetryAnsweredLocked(t)
	if err != nil {
		log.Printf("conv retry %s: check for a sent answer: %v", t.ID, err)
		return true
	}
	if !answered {
		return false
	}
	if sp.updateConvTriggerLocked(t, func(tr *Trigger) {
		tr.Status = "delivered"
		tr.Targets = nil
		tr.ConvChannel = nil
	}) {
		sp.clearConvTriggerFailureLocked(strings.TrimPrefix(t.Thread, extThreadPrefix), t.ID)
	}
	return true
}

// reconcileLegacyUnboundConvRetryLocked handles an unbound queued retry
// trigger (ConvRetryWorker=nil, Deliveries empty) that encounters live
// conversation workers after a restart or upgrade from a release that did not
// persist ConvRetryWorker. The caller has ruled out a sent answer. When
// ConvChannel is already nil and the single live worker is provably the
// untouched replacement spawned for this retry, it durably backfills
// ConvRetryWorker so delivery proceeds once. Otherwise (including binding write failures where ConvChannel remained
// non-nil, or unprovable/retiring old workers), it marks the trigger explicitly
// failed (clearing ConvChannel, keeping WaitForConvWorker=true) and notifies
// the human so the trigger never stalls silently or blocks manual retry.
func (sp *Super) reconcileLegacyUnboundConvRetryLocked(c InboxConv, topic string, forOwner bool, t *Trigger, liveWorkers []*Worker) bool {
	if sp == nil || t == nil || t.Status != "queued" || len(t.Deliveries) > 0 || (!t.ConvRetried && t.ConvChannel == nil) || t.ConvRetryWorker != nil || len(liveWorkers) == 0 {
		return false
	}
	var provable *Worker
	if t.ConvRetried && t.ConvChannel == nil && len(liveWorkers) == 1 {
		cand := liveWorkers[0]
		ask := c.askOf(topic)
		expectedName := ask.Worker
		if forOwner {
			expectedName = ask.OwnerWorker
		}
		if cand != nil && c.Ext == larkBotID && sp.s != nil && sp.extHost() != nil {
			botRoute := sp.extHost().larkBotRoute(c, sp.extHost().settingWithSuperLocked(larkBotID))
			if !sp.s.botRouteAccepts(botRoute, cand) {
				cand = nil
			}
		}
		if cand != nil && cand.Name == expectedName &&
			!cand.Ended && !cand.Stopped && !cand.BotAgentRetiring && !cand.stopping && !cand.Restricted &&
			cand.ConvTrigger == "" && !cand.RuntimeError && cand.LastFailedTrigger == "" && cand.LastTurnOutcome == "" &&
			!cand.CreatedAt.Before(t.At) &&
			(t.FirstDeliveryAttemptAt.IsZero() || !cand.CreatedAt.Before(t.FirstDeliveryAttemptAt)) &&
			newConvRetryWorkerBinding(cand) != nil {
			provable = cand
		}
	}
	if provable == nil {
		sp.failConvRetryOldSessionLocked(t, liveWorkers[0], c.ID)
		return false
	}
	bind := newConvRetryWorkerBinding(provable)
	bindTo := func(tr *Trigger) { tr.ConvRetryWorker = cloneConvRetryWorkerBinding(bind) }
	if !sp.updateConvTriggerLocked(t, bindTo) {
		return false
	}
	bindTo(t) // the caller may hold a copy of the stored trigger
	sp.changed()
	return true
}

// convWorkerHasLiveSessionLocked reports whether w may still have an unstopped
// underlying session. Any worker that is running, retiring, launching, stopping,
// or still attached to a pane/workspace is treated as not confirmed stopped.
func convWorkerHasLiveSessionLocked(w *Worker) bool {
	if w == nil {
		return false
	}
	if w.stopping || w.launching || w.BotAgentRetiring {
		return true
	}
	if w.PaneID != "" || w.WorkspaceID != "" {
		return true
	}
	return !w.Ended
}

// convLiveWorkersForRetryLocked returns every worker belonging to (c, topic, owner)
// that has not been confirmed stopped, including BotAgentRetiring workers.
func (sp *Super) convLiveWorkersForRetryLocked(c InboxConv, topic string, owner bool, extra ...*Worker) []*Worker {
	if sp == nil {
		return nil
	}
	key := c.convKey(topic)
	ask := c.askOf(topic)
	seen := map[*Worker]bool{}
	var out []*Worker
	add := func(w *Worker) {
		if w == nil || seen[w] {
			return
		}
		if w.Conv != key || w.OwnerSession != owner {
			return
		}
		if !convWorkerHasLiveSessionLocked(w) {
			return
		}
		seen[w] = true
		out = append(out, w)
	}
	name := ask.Worker
	if owner {
		name = ask.OwnerWorker
	}
	if name != "" {
		add(sp.st.Workers[name])
	}
	for _, w := range extra {
		add(w)
	}
	for _, cand := range sp.st.Workers {
		add(cand)
	}
	return out
}

func (sp *Super) convRetryStopTargetsLocked(c InboxConv, topic string, owner bool, extra ...*Worker) []convRetryStopTarget {
	live := sp.convLiveWorkersForRetryLocked(c, topic, owner, extra...)
	if len(live) == 0 {
		return nil
	}
	targets := make([]convRetryStopTarget, 0, len(live))
	for _, w := range live {
		targets = append(targets, convRetryStopTarget{
			Name:      w.Name,
			CreatedAt: w.CreatedAt,
			PaneID:    w.PaneID,
			Machine:   w.Machine,
		})
	}
	return targets
}

// stopConvWorkersForRetry explicitly stops every listed worker and confirms it
// is no longer live. Offline machines, timeouts, unreadable state, or stop
// errors all return Stopped=false so callers never requeue or spawn duplicates.
func (sp *Super) stopConvWorkersForRetry(ctx context.Context, targets []convRetryStopTarget, triggerID string) convStopResult {
	if len(targets) == 0 {
		return convStopResult{Stopped: true}
	}
	if sp == nil || sp.s == nil {
		return convStopResult{
			Stopped: false,
			Worker:  targets[0].Name,
			PaneID:  targets[0].PaneID,
			Err:     errors.New("server unavailable"),
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, target := range targets {
		sp.mu.Lock()
		cur := sp.st.Workers[target.Name]
		if cur == nil || !cur.CreatedAt.Equal(target.CreatedAt) || !convWorkerHasLiveSessionLocked(cur) {
			sp.mu.Unlock()
			continue
		}
		paneID := cur.PaneID
		if paneID == "" {
			paneID = target.PaneID
		}
		if paneID == "" && cur.WorkspaceID != "" {
			paneID = cur.workerRootPane()
		}
		machine := cur.Machine
		if machine == "" {
			machine = target.Machine
		}
		if (paneID != "" || cur.WorkspaceID != "") && sp.s.herdr == nil {
			sp.mu.Unlock()
			return convStopResult{
				Stopped: false,
				Worker:  cur.Name,
				PaneID:  paneID,
				Err:     errors.New("herdr unavailable"),
			}
		}
		if sp.s.herdr != nil && machine != "" {
			if _, merr := sp.s.herdr.machine(machine); merr != nil {
				sp.mu.Unlock()
				return convStopResult{
					Stopped: false,
					Worker:  cur.Name,
					PaneID:  paneID,
					Err:     fmt.Errorf("machine %s offline: %w", machine, merr),
				}
			}
		}
		sp.mu.Unlock()

		stopCtx, cancel := context.WithTimeout(ctx, convRetryStopTimeout)
		err := sp.s.stopWorkerWithReason(stopCtx, target.Name, true, target.CreatedAt, workerStopReasonRetry)
		cancel()
		if err != nil {
			log.Printf("conv retry %s: stop old worker %s failed: %v", triggerID, target.Name, err)
			var wpe *workspacePaneStopError
			if errors.As(err, &wpe) && wpe.pane != "" {
				paneID = wpe.pane
			} else {
				sp.mu.Lock()
				if live := sp.st.Workers[target.Name]; live != nil && live.PaneID != "" {
					paneID = live.PaneID
				}
				sp.mu.Unlock()
			}
			return convStopResult{
				Stopped: false,
				Worker:  target.Name,
				PaneID:  paneID,
				Err:     err,
			}
		}

		sp.mu.Lock()
		cur = sp.st.Workers[target.Name]
		stillLive := cur != nil && cur.CreatedAt.Equal(target.CreatedAt) && convWorkerHasLiveSessionLocked(cur)
		if stillLive && cur.PaneID != "" {
			paneID = cur.PaneID
		}
		sp.mu.Unlock()
		if stillLive {
			return convStopResult{
				Stopped: false,
				Worker:  target.Name,
				PaneID:  paneID,
				Err:     errors.New("old worker still live after stop"),
			}
		}
	}
	return convStopResult{Stopped: true}
}

func (sp *Super) formatConvOldSessionRunningTextLocked(convID string) string {
	if sp != nil && sp.s != nil && sp.extHost() != nil && convID != "" {
		if label := strings.TrimSpace(sp.extHost().convLabel(convID)); label != "" && label != convID {
			return fmt.Sprintf("「%s」的%s", label, convRetryOldSessionRunningMsg)
		}
	}
	return convRetryOldSessionRunningMsg
}

func (sp *Super) notifyConvOldSessionStillRunningLocked(w *Worker, convID, triggerID string) {
	if sp == nil || w == nil {
		return
	}
	if triggerID != "" {
		w.LastFailedTrigger = triggerID
	}
	w.fail()
	if w.LastError == "" {
		w.LastError = convRetryOldSessionRunningMsg
	}
	sp.changed()
	sp.notifyConvErrorLocked(w, triggerID, sp.formatConvOldSessionRunningTextLocked(convID))
}

// convChannelTarget carries a single-launch channel override for a dedicated
// extension conversation (auto-fallback or manual "switch channel and retry").
type convChannelTarget struct {
	SlotID       string `json:"slot_id,omitempty"`
	Kind         string `json:"kind"`
	Machine      string `json:"machine,omitempty"`
	Alias        string `json:"alias,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Manual       bool   `json:"manual,omitempty"`
	Followed     bool   `json:"followed,omitempty"`
	FromDispatch bool   `json:"from_dispatch,omitempty"`
	FallbackGen  uint64 `json:"fallback_gen,omitempty"`
}

func cloneConvChannelTarget(in *convChannelTarget) *convChannelTarget {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func (c convChannelTarget) targetRef() routerTargetRef {
	return normalizedConvTarget(routerTargetRef{
		SlotID:  c.SlotID,
		Kind:    c.Kind,
		Machine: c.Machine,
		Alias:   c.Alias,
		Model:   c.Model,
		Effort:  c.Effort,
	})
}

func normalizedConvTarget(t routerTargetRef) routerTargetRef {
	if k := kinds[t.Kind]; k != "" {
		t.Kind = k
	}
	t.Alias = strings.TrimSpace(t.Alias)
	if t.Alias != "" {
		t.Model = ""
	}
	return t
}

func dispatchConvTarget(st Settings, extMachine string) routerTargetRef {
	return normalizedConvTarget(routerTargetRef{
		Kind:    st.WorkerKind,
		Machine: extMachine,
		Alias:   st.WorkerAlias,
		Model:   st.WorkerModel,
		Effort:  st.WorkerEffort,
	})
}

// convDispatchTargetLocked is the single authoritative dispatch target resolver
// shared by snapshot display, manual channel retry API, and worker launch.
// For lark-bot conversations with an enabled bot profile, the profile's
// machine/kind/alias/model/effort win over ExtSetting.Machine and Settings.Worker*.
func (sp *Super) convDispatchTargetLocked(conv InboxConv) (routerTargetRef, larkBotRoute) {
	st := sp.st.Settings
	if sp.s == nil || sp.extHost() == nil {
		return dispatchConvTarget(st, ""), larkBotRoute{}
	}
	if conv.Ext == larkBotID {
		set := sp.extHost().settingWithSuperLocked(larkBotID)
		route := sp.extHost().larkBotRoute(conv, set)
		if route.profile.Enabled {
			p := route.profile
			kind := p.WorkerKind
			if kind == "" {
				kind = st.WorkerKind
			}
			return normalizedConvTarget(routerTargetRef{
				Kind:    kind,
				Machine: route.machine,
				Alias:   p.WorkerAlias,
				Model:   p.WorkerModel,
				Effort:  p.WorkerEffort,
			}), route
		}
		return dispatchConvTarget(st, route.machine), route
	}
	return dispatchConvTarget(st, sp.extHost().convMachineWithSuperLocked(conv.Ext)), larkBotRoute{}
}

func workerTargetRef(w *Worker) routerTargetRef {
	if w == nil {
		return routerTargetRef{}
	}
	var model, effort string
	if w.Run != nil {
		model, effort = w.Run[0], w.Run[1]
	}
	if model == "" {
		model = w.Model
	}
	if effort == "" {
		effort = w.Effort
	}
	return normalizedConvTarget(routerTargetRef{
		Kind:    w.Kind,
		Machine: w.Machine,
		Alias:   workerAlias(w),
		Model:   model,
		Effort:  effort,
	})
}

// convAuthOnlyErrRe matches login/credential/permission failures (401/403)
// without matching credit/billing exhaustion so auth failures stay manual while
// hard-quota / credit exhaustion can use automatic single-shot fallback.
var convAuthOnlyErrRe = regexp.MustCompile(`(?i)(` +
	`invalid api key|no api key|missing api key|api key is invalid|credentials or api key are invalid|` +
	`(?:please\s+)?(?:run|type|use)\s+/login\b|log ?in again\b|login\s+(?:reached\s+its\s+time\s+limit|timed?\s*out|expired|failed|required)\b|` +
	`not logged in|not signed in|not authenticated|authentication(?:_error| (?:required|failed|timed?\s*out))|` +
	accountVerificationPat + `|` +
	`\bunauthori[sz]ed\b|\bunauthenticated\b|\bforbidden\b|\bpermission[_\s]+denied\b|` +
	`token(?:\s+has)?\s+expired|auth_unavailable|\breauth\b|` +
	`登录(?:超时|已?过期|已?失效|态已?(?:失效|过期)|状态已?(?:失效|过期))|未登录|请重新登录|凭[据证]失效|鉴权失败|认证失败` +
	`)`)

var convExplicitAuthCodeRe = regexp.MustCompile(`(?i)\b(?:http(?:/\d(?:\.\d)?)?(?:\s+error)?|status(?:\s+code)?|error(?:\s+code)?|code)[\s:=]+(?:(401|403|407)\b|\((401|403|407)\))`)

// hasExplicitAuthHTTPStatus scans every HTTP status occurrence across all lines
// (not just the first code on a line) so a combined 429 + 401/403 diagnostic is
// always treated as an auth failure rather than automatic quota failover.
func hasExplicitAuthHTTPStatus(s string) bool {
	isAuthCode := func(code string) bool {
		return code == "401" || code == "403" || code == "407"
	}
	checkAll := func(text string, re *regexp.Regexp) bool {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			for i := 1; i < len(m); i++ {
				if isAuthCode(m[i]) {
					return true
				}
			}
		}
		return false
	}
	if checkAll(s, routerLabeledHTTPStatusRe) ||
		checkAll(s, routerPrefixHTTPStatusRe) ||
		checkAll(s, routerParenHTTPStatusRe) ||
		checkAll(s, convExplicitAuthCodeRe) {
		return true
	}
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if checkAll(t, routerLabeledHTTPStatusRe) || checkAll(t, routerPrefixHTTPStatusRe) {
			return true
		}
	}
	for _, entry := range routerHTTPStatusPhrases {
		if (entry.code == 401 || entry.code == 403 || entry.code == 407) && entry.re.MatchString(s) {
			return true
		}
	}
	return false
}

func isConvAuthError(msg string) bool {
	s := strings.TrimSpace(msg)
	if s == "" {
		return false
	}
	if hasExplicitAuthHTTPStatus(s) {
		return true
	}
	return convAuthOnlyErrRe.MatchString(s)
}

func isConvAutoFallbackError(msg string, kind agentStop, hardQuota bool) bool {
	if strings.TrimSpace(msg) == "" || isConvAuthError(msg) || kind == stopPayload {
		return false
	}
	class, _ := classifyRouterFailure(msg)
	return hardQuota ||
		classifyRouterQuotaError(msg) != quotaNone ||
		kind == stopQuota ||
		class == routerErrRegion ||
		routerNotInstalledErrRe.MatchString(msg) ||
		routerModelErrRe.MatchString(msg)
}

func isConvLaunchUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errAliasMissing) {
		return true
	}
	msg := err.Error()
	if isConvAuthError(msg) {
		return false
	}
	if strings.Contains(msg, "读不到这台电脑的 alias") || strings.Contains(msg, "太旧，读不了 alias") {
		return true
	}
	if classifyLaunch(err, "", "").Category == "unavailable" {
		return true
	}
	return routerNotInstalledErrRe.MatchString(msg) ||
		routerModelErrRe.MatchString(msg) ||
		hardQuotaLineMatches(msg)
}

func appendTriedChannel(existing []string, target routerTargetRef) []string {
	key := normalizedConvTarget(target).key()
	if key == "" {
		return slices.Clone(existing)
	}
	if slices.Contains(existing, key) {
		return slices.Clone(existing)
	}
	out := make([]string, len(existing)+1)
	copy(out, existing)
	out[len(existing)] = key
	return out
}

func (sp *Super) targetKnownQuotaLimitedLocked(target routerTargetRef, now time.Time) bool {
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.dispatchTargetCoolingLocked(target, now)
	}
	rt := sp.routerFallback
	if len(rt.Cooldowns) == 0 {
		return false
	}
	norm := normalizedConvTarget(target)
	c, ok := rt.Cooldowns[norm.key()]
	return ok && c.CooldownEnd.After(now)
}

func (sp *Super) dedicatedOfflineFallbackEnabledLocked() bool {
	if sp.dispatchFailoverConfiguredLocked() {
		return true
	}
	return sp.st.Settings.RouterFailover.Enabled ||
		sp.routerFallback.Active ||
		len(sp.st.Settings.RouterFailover.Chain) > 0
}

func (sp *Super) dedicatedOfflineFallbackEnabled() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.dedicatedOfflineFallbackEnabledLocked()
}

func (sp *Super) convTargetAvailableLocked(target routerTargetRef, now time.Time) bool {
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.dispatchTargetAvailableLocked(target, now)
	}
	norm := normalizedConvTarget(target)
	k := kinds[norm.Kind]
	if k == "" || sp.targetKnownQuotaLimitedLocked(norm, now) {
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

func (sp *Super) convRestrictMachineLocked(c InboxConv) *string {
	if c.Ext != larkBotID || sp.s == nil || sp.extHost() == nil {
		return nil
	}
	route := sp.extHost().larkBotRoute(c, sp.extHost().settingWithSuperLocked(larkBotID))
	if route.profile.Enabled && route.profile.LimitToCwd {
		m := route.machine
		return &m
	}
	return nil
}

// pickDedicatedFallbackTargetLocked picks a fallback target for a dedicated
// conversation. When DispatchFailover is configured it walks DispatchFailover.Chain
// (#1 -> #2 -> #3) without touching sp.routerFallback; otherwise it preserves
// the legacy read-only borrow from main active / RouterFailover slot #1, the
// latter only while RouterFailover is enabled.
func (sp *Super) pickDedicatedFallbackTargetLocked(failed routerTargetRef, now time.Time) (convChannelTarget, bool) {
	return sp.pickDedicatedFallbackTargetForConvLocked(failed, nil, nil, now)
}

func (sp *Super) pickDedicatedFallbackTargetForConvLocked(failed routerTargetRef, triedKeys []string, restrictMachine *string, now time.Time) (convChannelTarget, bool) {
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.pickDispatchFallbackTargetLocked(failed, triedKeys, restrictMachine, now)
	}
	rt := sp.routerFallback
	failedNorm := normalizedConvTarget(failed)
	var activeGen uint64
	if rt.Active {
		activeGen = rt.SwitchGen
	}
	toTarget := func(t routerTargetRef) convChannelTarget {
		n := normalizedConvTarget(t)
		return convChannelTarget{
			SlotID:      n.SlotID,
			Kind:        n.Kind,
			Machine:     n.Machine,
			Alias:       n.Alias,
			Model:       n.Model,
			Effort:      n.Effort,
			Followed:    true,
			FallbackGen: activeGen,
		}
	}
	if !sp.isFallbackExhaustedLocked() {
		active := normalizedConvTarget(sp.currentRouterTargetLocked())
		if active.key() != failedNorm.key() &&
			!sp.sameRouterSinglePool(rt, failedNorm, active) &&
			sp.convTargetAvailableLocked(active, now) {
			return toTarget(active), true
		}
	}
	if !sp.st.Settings.RouterFailover.Enabled {
		return convChannelTarget{}, false // only following the main channel needs no switch
	}
	for _, s := range sp.st.Settings.RouterFailover.Chain {
		if !s.Enabled {
			continue
		}
		cand := normalizedConvTarget(s.target())
		if cand.key() == failedNorm.key() ||
			sp.sameRouterSinglePool(rt, failedNorm, cand) ||
			!sp.convTargetAvailableLocked(cand, now) {
			return convChannelTarget{}, false
		}
		return toTarget(cand), true
	}
	return convChannelTarget{}, false
}

// shouldReturnConvWorkerToDispatchLocked reports whether an idle dedicated
// worker running on a fallback channel should retire so the next turn returns
// to the default dispatch channel.
func (sp *Super) shouldReturnConvWorkerToDispatchLocked(w *Worker, c InboxConv) bool {
	if w == nil || w.Ended || w.BotAgentRetiring || !w.FollowedFallback || w.FallbackGen == 0 {
		return false
	}
	if w.ConvTrigger != "" || (w.Status != "idle" && w.Status != "done") {
		return false
	}
	if sp.s == nil || sp.extHost() == nil {
		return false
	}
	dispatch, _ := sp.convDispatchTargetLocked(c)
	if sp.dispatchFailoverConfiguredLocked() {
		resting := w.OwnerSession && sp.ownAIRestingLocked(dispatch, sp.now())
		return !resting && sp.dispatchTargetAvailableLocked(dispatch, sp.now())
	}
	if sp.routerFallback.Active {
		return false
	}
	return !sp.targetKnownQuotaLimitedLocked(dispatch, sp.now())
}

func (sp *Super) requeueConvTriggerLocked(t *Trigger, target convChannelTarget, markFallbackTried, priorWork bool) bool {
	return sp.requeueConvTriggerWithTriedLocked(t, target, markFallbackTried, nil, priorWork, false)
}

func (sp *Super) requeueConvTriggerWithTriedLocked(t *Trigger, target convChannelTarget, markFallbackTried bool, triedKeys []string, priorWork, quotaFallback bool) bool {
	if t == nil {
		return false
	}
	inMem := sp.st.trigger(t.ID)
	if inMem != nil {
		t = inMem
	} else {
		sp.st.Triggers = append(sp.st.Triggers, t)
	}
	ok := sp.updateDeliveryLocked([]*Trigger{t}, nil, func(tr *Trigger) {
		tr.Status = "queued"
		tr.Targets = nil
		tr.Deliveries = nil
		tr.WaitForConvWorker = true
		tr.resetCapacityWait()
		tr.PendingWorking = false
		tr.RetryCount = 0
		tr.RetryAt = time.Time{}
		tr.RetryHoldUntil = time.Time{}
		if markFallbackTried {
			tr.ConvFallbackTried = true
		}
		if len(triedKeys) > 0 {
			tr.ConvTriedChannels = slices.Clone(triedKeys)
		}
		tr.ConvPriorWork = tr.ConvPriorWork || priorWork // only a click passes priorWork
		tr.ConvQuotaFallback = quotaFallback
		tr.ConvAutoSwitched = ""
		if !target.Manual {
			tr.ConvAutoSwitched = routerFallbackLabel(target.targetRef())
		}
		tr.ConvRetried = true
		tr.ConvAttempt++
		if target.Manual {
			tr.ConvManualChannel = true
		}
		tr.ConvSameChannelKey = ""
		tr.ConvSameChannelRetries = 0
		tr.ConvRetryWorker = nil
		cp := target
		tr.ConvChannel = &cp
	})
	if !ok {
		if inMem == nil && len(sp.st.Triggers) > 0 && sp.st.Triggers[len(sp.st.Triggers)-1] == t {
			sp.st.Triggers = sp.st.Triggers[:len(sp.st.Triggers)-1]
		}
		return false
	}
	sp.changed()
	sp.wakeRouterLoop()
	return true
}

func (sp *Super) requeueConvSameChannelLocked(t *Trigger, target convChannelTarget, sameKey string, nextAttempt int) bool {
	if t == nil {
		return false
	}
	inMem := sp.st.trigger(t.ID)
	if inMem != nil {
		t = inMem
	} else {
		sp.st.Triggers = append(sp.st.Triggers, t)
	}
	ok := sp.updateDeliveryLocked([]*Trigger{t}, nil, func(tr *Trigger) {
		tr.Status = "queued"
		tr.Targets = nil
		tr.Deliveries = nil
		tr.WaitForConvWorker = true
		tr.resetCapacityWait()
		tr.PendingWorking = false
		tr.RetryCount = 0
		tr.RetryAt = time.Time{}
		tr.RetryHoldUntil = time.Time{}
		tr.ConvRetried = true
		tr.ConvAttempt++
		tr.ConvQuotaFallback = true // fresh session on a quota-limited pool
		tr.ConvSameChannelKey = sameKey
		tr.ConvSameChannelRetries = nextAttempt
		tr.ConvRetryWorker = nil
		cp := target
		tr.ConvChannel = &cp
	})
	if !ok {
		if inMem == nil && len(sp.st.Triggers) > 0 && sp.st.Triggers[len(sp.st.Triggers)-1] == t {
			sp.st.Triggers = sp.st.Triggers[:len(sp.st.Triggers)-1]
		}
		return false
	}
	sp.changed()
	sp.wakeRouterLoop()
	return true
}

// convAutoSwitchOnLocked reports whether the person turned on a backup chain a
// running request may switch to by itself: the dispatch one, or the main one it
// borrows from. Starting a session on the main channel is not a switch and does
// not ask.
func (sp *Super) convAutoSwitchOnLocked() bool {
	main := sp.st.Settings.RouterFailover
	return sp.dispatchFailoverConfiguredLocked() ||
		main.Enabled && slices.ContainsFunc(main.Chain, func(s RouterFallbackTarget) bool { return s.Enabled })
}

func (sp *Super) convAllowsAutoFallbackLocked(c InboxConv, t *Trigger) bool {
	if t == nil || t.ID == "" || t.Alias != "" {
		return false
	}
	if t.ConvManualChannel || (t.ConvChannel != nil && t.ConvChannel.Manual) {
		return false
	}
	if sp.s == nil || sp.extHost() == nil {
		return false
	}
	if sp.draftedLocked(t) {
		return false
	}
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	if dispatchConfigured {
		if t.ConvFallbackTried && len(t.ConvTriedChannels) == 0 {
			return false
		}
		if len(t.ConvTriedChannels) >= 1+routerFallbackMaxSlots {
			return false
		}
	} else {
		if t.ConvFallbackTried {
			return false
		}
		if c.Ext == larkBotID {
			route := sp.extHost().larkBotRoute(c, sp.extHost().settingWithSuperLocked(larkBotID))
			if route.profile.Enabled {
				return false
			}
		}
	}
	if c.Ext == larkxID {
		if _, allowed := sp.larkDeliveryLocked(t); !allowed {
			return false
		}
	}
	return true
}

func (sp *Super) tryAutoFallbackConvLocked(w *Worker, convID string, request *Trigger, failed routerTargetRef, msg string) (*ActivityLogInput, bool) {
	if sp.s == nil || sp.extHost() == nil || request == nil || isConvAuthError(msg) {
		return nil, false
	}
	if w != nil && !sp.convAutoSwitchOnLocked() { // w is nil while a session starts
		return nil, false
	}
	c, ok := sp.extHost().store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, request) {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		return nil, false
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); err != nil || dup {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		if err == nil && dup {
			sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
		}
		return nil, false
	}
	if plan := sp.ownerConfirmRetryPlanLocked(c, topicOf(request.Thread), request); plan.allSucceeded() {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
		return nil, false
	} else if plan.noPending() || plan.Uncertain > 0 {
		// Never auto-replay when no pending confirmed actions remain (e.g.
		// canceled/expired/mixed) or when any action has an uncertain outcome.
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		return nil, false
	} else if plan.hasPartialHistory() {
		sp.trimTriggerOwnerApprovedLocked(request, plan.Pending)
	}
	if sp.convAutoReplayBlockedLocked(request) {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		return nil, false
	}
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	failedNorm := normalizedConvTarget(failed)
	// Multi-account pool same-channel retries: retry fresh sessions on the same
	// pool channel up to SameAliasMaxRetries before cooling down and switching.
	isQuotaErr := classifyRouterQuotaError(msg) != quotaNone || hardQuotaLineMatches(msg)
	if dispatchConfigured && isQuotaErr {
		maxSame := sp.dispatchSameAliasMaxRetriesLocked(failedNorm)
		capLimit := maxSame
		if maxSame == SameAliasRetriesUnlimited {
			capLimit = SameAliasStormCap
		}
		if capLimit > 0 {
			used := 0
			if request.ConvSameChannelKey == failedNorm.key() {
				used = request.ConvSameChannelRetries
			}
			if used < capLimit {
				sameTarget := convChannelTarget{
					SlotID:      failedNorm.SlotID,
					Kind:        failedNorm.Kind,
					Machine:     failedNorm.Machine,
					Alias:       failedNorm.Alias,
					Model:       failedNorm.Model,
					Effort:      failedNorm.Effort,
					Followed:    w != nil && w.FollowedFallback,
					FallbackGen: 0,
				}
				if w != nil {
					sameTarget.FallbackGen = w.FallbackGen
				}
				if !sp.requeueConvSameChannelLocked(request, sameTarget, failedNorm.key(), used+1) {
					sp.recordDispatchQuotaCooldownLocked(failed, msg)
					return nil, false
				}
				if w != nil {
					progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
					trigID := w.ConvTrigger
					w.ConvTrigger = ""
					w.clearConvProgressState()
					w.clearResume()
					if !w.Ended {
						sp.retireBotAgentLocked(w)
					}
					sp.cleanupConvProgressAsync(convID, trigID, progressRef, progressMsgID)
				}
				sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
				label := sp.extHost().convLabel(convID)
				toLabel := routerFallbackLabel(failedNorm)
				session := convID
				if w != nil && w.Name != "" {
					session = w.Name
				}
				return &ActivityLogInput{
					Category: "auto",
					Kind:     "conv_channel_fallback",
					Severity: "info",
					Machine:  orStr(failedNorm.Machine, "hub"),
					Session:  session,
					Summary:  fmt.Sprintf("专属会话「%s」在 %s 同通道新会话重试（%d/%d）", label, toLabel, used+1, capLimit),
					Surfaced: "仅留痕（无需 Duomu 处理）",
					RefID:    fmt.Sprintf("conv-same-retry:%s:%s:%d", convID, request.ID, used+1),
					Detail: map[string]string{
						"source":  "专属会话多账号池重试",
						"action":  "同通道新开会话并重放请求",
						"trigger": request.ID,
						"target":  toLabel,
						"raw":     clip(msg, 200),
					},
				}, true
			}
		}
	}
	sp.recordDispatchQuotaCooldownLocked(failed, msg)
	var tried []string
	var restrictMachine *string
	if dispatchConfigured {
		tried = appendTriedChannel(request.ConvTriedChannels, failed)
		restrictMachine = sp.convRestrictMachineLocked(c)
	}
	target, ok := sp.pickBackupForRequestLocked(c, request, failed, tried, restrictMachine, false, sp.now())
	if !ok {
		return nil, false
	}
	// A failed launch may advance the same retry through several backups.
	quotaFallback := request.ConvQuotaFallback
	if w != nil {
		quotaFallback = isQuotaErr || classifyStop(msg) == stopQuota
	}
	if !sp.requeueConvTriggerWithTriedLocked(request, target, true, tried, false, quotaFallback) {
		return nil, false
	}
	if w != nil {
		progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
		trigID := w.ConvTrigger
		w.ConvTrigger = ""
		w.clearConvProgressState()
		w.clearResume()
		if !w.Ended {
			sp.retireBotAgentLocked(w)
		}
		sp.cleanupConvProgressAsync(convID, trigID, progressRef, progressMsgID)
	}
	sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
	label := sp.extHost().convLabel(convID)
	toLabel := routerFallbackLabel(target.targetRef())
	session := convID
	if w != nil && w.Name != "" {
		session = w.Name
	}
	return &ActivityLogInput{
		Category: "auto",
		Kind:     "conv_channel_fallback",
		Severity: "info",
		Machine:  orStr(target.Machine, "hub"),
		Session:  session,
		Summary:  fmt.Sprintf("专属会话「%s」切至 %s 重试一次", label, toLabel),
		Surfaced: "仅留痕（无需 Duomu 处理）",
		RefID:    fmt.Sprintf("conv-fallback:%s:%s", convID, request.ID),
		Detail: map[string]string{
			"source":  "专属会话自动兜底",
			"action":  "换通道新开会话并重放请求",
			"trigger": request.ID,
			"target":  toLabel,
			"raw":     clip(msg, 200),
		},
	}, true
}

func (sp *Super) tryAutoFallbackConv(w *Worker, request *Trigger, msg string) bool {
	switched, _ := sp.tryAutoFallbackConvWithStop(context.Background(), w, request, msg)
	return switched
}

// tryAutoFallbackConvWithStop confirms the existing conversation session is
// stopped before requeuing onto a same-channel pool retry or fallback slot.
// When the old session cannot be confirmed stopped (error, timeout, offline
// machine, or unknown state), it keeps the association with the old session,
// does not requeue, and returns stopBlocked=true.
func (sp *Super) tryAutoFallbackConvWithStop(ctx context.Context, w *Worker, request *Trigger, msg string) (switched bool, stopBlocked bool) {
	return sp.moveConvToBackup(ctx, w, request, msg, false)
}

// moveConvToBackup is tryAutoFallbackConvWithStop, which with canStay says
// nothing about a session that will not stop: it can still carry on itself.
func (sp *Super) moveConvToBackup(ctx context.Context, w *Worker, request *Trigger, msg string, canStay bool) (switched bool, stopBlocked bool) {
	if sp == nil || w == nil || w.Conv == "" || request == nil || sp.s == nil || sp.extHost() == nil || isConvAuthError(msg) {
		return false, false
	}
	_, convID, ok := channelOf(w.Thread)
	if !ok {
		return false, false
	}
	topic := topicOf(request.Thread)
	sp.mu.Lock()
	failed := workerTargetRef(w)
	turn, current := sp.bindConvTurnLocked(w, request)
	on := sp.convAutoSwitchOnLocked()
	seen := *w
	seen.ConvTrigger = request.ID
	sp.mu.Unlock()
	if !current || !on {
		return false, false
	}
	unstarted := sp.proveConvTurn(ctx, turn).failedBeforeWork()
	sp.mu.Lock()
	if w.Ended || w.Stopped || w.stopping || sp.convRetryInFlight[request.ID] || !sp.convTurnCurrentLocked(turn) {
		sp.mu.Unlock()
		return false, false
	}
	if !unstarted {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.mu.Unlock()
		return false, false
	}
	c, ok := sp.extHost().store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, request) {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.mu.Unlock()
		return false, false
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); err != nil || dup {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		if err == nil && dup {
			sp.clearConvTriggerFailureLocked(c.convKey(topic), request.ID)
		}
		sp.mu.Unlock()
		return false, false
	}
	if plan := sp.ownerConfirmRetryPlanLocked(c, topic, request); plan.allSucceeded() {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.clearConvTriggerFailureLocked(c.convKey(topic), request.ID)
		sp.mu.Unlock()
		return false, false
	} else if plan.noPending() || plan.Uncertain > 0 {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.mu.Unlock()
		return false, false
	}
	if sp.convAutoReplayBlockedLocked(request) {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.mu.Unlock()
		return false, false
	}
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	failedNorm := normalizedConvTarget(failed)
	hasCandidate := false
	isQuotaErr := classifyRouterQuotaError(msg) != quotaNone || hardQuotaLineMatches(msg)
	if dispatchConfigured && isQuotaErr {
		maxSame := sp.dispatchSameAliasMaxRetriesLocked(failedNorm)
		capLimit := maxSame
		if maxSame == SameAliasRetriesUnlimited {
			capLimit = SameAliasStormCap
		}
		used := 0
		if request.ConvSameChannelKey == failedNorm.key() {
			used = request.ConvSameChannelRetries
		}
		if capLimit > 0 && used < capLimit {
			hasCandidate = true
		}
	}
	if !hasCandidate {
		var tried []string
		var restrictMachine *string
		if dispatchConfigured {
			tried = appendTriedChannel(request.ConvTriedChannels, failed)
			restrictMachine = sp.convRestrictMachineLocked(c)
		}
		_, hasCandidate = sp.pickBackupForRequestLocked(c, request, failed, tried, restrictMachine, false, sp.now())
	}
	if !hasCandidate {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.mu.Unlock()
		return false, false
	}

	forOwner := servesOwner(c, request)
	stopTargets := sp.convRetryStopTargetsLocked(c, topic, forOwner, w)
	ensureMap(&sp.convRetryInFlight)
	sp.convRetryInFlight[request.ID] = true
	sp.mu.Unlock()

	res := sp.stopConvWorkersForRetry(ctx, stopTargets, request.ID)
	var last turnProof
	answer := ""
	if res.Stopped {
		last, answer = sp.readStoppedConvTurn(ctx, turn, seen)
	}

	sp.mu.Lock()
	delete(sp.convRetryInFlight, request.ID)
	if !res.Stopped && canStay && sp.convTurnCurrentLocked(turn) && convWorkerHasLiveSessionLocked(w) {
		sp.mu.Unlock()
		return false, false
	}
	if !res.Stopped {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		ownerW := w
		if res.Worker != "" {
			if live := sp.st.Workers[res.Worker]; live != nil {
				ownerW = live
			}
		}
		sp.notifyConvOldSessionStillRunningLocked(ownerW, convID, request.ID)
		sp.mu.Unlock()
		return false, true
	}
	if stillLive := sp.convLiveWorkersForRetryLocked(c, topic, forOwner); len(stillLive) > 0 {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.notifyConvOldSessionStillRunningLocked(stillLive[0], convID, request.ID)
		sp.mu.Unlock()
		return false, true
	}
	// The lock is held from here through the requeue, so this is also the check
	// at commit.
	if !sp.convTurnCurrentLocked(turn) {
		sp.mu.Unlock()
		return false, false
	}
	if !last.failedBeforeWork() {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		w.fail()
		w.LastError, w.LastFailedTrigger = msg, request.ID
		sp.changed()
		if answer == "" {
			sp.mu.Unlock()
			return false, false
		}
		answered := sp.convAnsweringLocked(request.ID)
		sp.mu.Unlock()
		defer answered()
		sp.sendConvAnswer(ctx, w, &seen, request, answer)
		return true, false // settled: the answer went out, or its own card is up
	}
	liveReq := request
	if reloaded, err := sp.deliveryTriggerLocked(request.ID); err == nil && reloaded != nil {
		liveReq = reloaded
	}
	act, didSwitch := sp.tryAutoFallbackConvLocked(w, convID, liveReq, failed, msg)
	sp.mu.Unlock()
	if didSwitch {
		sp.recordWorkerStopActivity(act)
	}
	return didSwitch, false
}

func (sp *Super) tryAutoFallbackConvHardQuotaLocked(w *Worker, convTrigger, msg string) (*ActivityLogInput, bool) {
	if sp == nil || w == nil || w.Conv == "" || convTrigger == "" || sp.s == nil || sp.extHost() == nil || isConvAuthError(msg) {
		return nil, false
	}
	_, convID, ok := channelOf(w.Thread)
	if !ok {
		return nil, false
	}
	request, err := sp.deliveryTriggerLocked(convTrigger)
	if err != nil || request == nil {
		return nil, false
	}
	return sp.tryAutoFallbackConvLocked(w, convID, request, workerTargetRef(w), msg)
}

func (sp *Super) tryAutoFallbackConvLaunch(conv InboxConv, t *Trigger, failed routerTargetRef, reason string) bool {
	if sp == nil || t == nil || sp.s == nil || sp.extHost() == nil || isConvAuthError(reason) {
		return false
	}
	topic := topicOf(t.Thread)
	forOwner := servesOwner(conv, t)
	sp.mu.Lock()
	stopTargets := sp.convRetryStopTargetsLocked(conv, topic, forOwner)
	if len(stopTargets) > 0 {
		if sp.convRetryInFlight[t.ID] {
			sp.mu.Unlock()
			return false
		}
		ensureMap(&sp.convRetryInFlight)
		sp.convRetryInFlight[t.ID] = true
		sp.mu.Unlock()
		res := sp.stopConvWorkersForRetry(context.Background(), stopTargets, t.ID)
		sp.mu.Lock()
		delete(sp.convRetryInFlight, t.ID)
		if !res.Stopped {
			sp.recordDispatchQuotaCooldownLocked(failed, reason)
			if live := sp.st.Workers[res.Worker]; live != nil {
				sp.notifyConvOldSessionStillRunningLocked(live, conv.ID, t.ID)
			}
			sp.mu.Unlock()
			return false
		}
	}
	if stillLive := sp.convLiveWorkersForRetryLocked(conv, topic, forOwner); len(stillLive) > 0 {
		sp.recordDispatchQuotaCooldownLocked(failed, reason)
		sp.notifyConvOldSessionStillRunningLocked(stillLive[0], conv.ID, t.ID)
		sp.mu.Unlock()
		return false
	}
	act, switched := sp.tryAutoFallbackConvLocked(nil, conv.ID, t, failed, reason)
	sp.mu.Unlock()
	if switched {
		sp.recordWorkerStopActivity(act)
	}
	return switched
}
