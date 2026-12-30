package duomu

import (
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// A delivery acknowledges receipt by the terminal. The turn stays open until
// the Router finishes without a provider error.
type routerTurn struct {
	Pane               string    `json:"pane"`
	StartedAt          time.Time `json:"started_at"`
	LastAt             time.Time `json:"last_at"`
	Triggers           []string  `json:"triggers"`
	Rejected           []string  `json:"rejected,omitempty"` // queued batch explicitly rejected by the CLI
	Failed             bool      `json:"failed,omitempty"`
	FailReason         string    `json:"fail_reason,omitempty"`
	FailClass          string    `json:"fail_class,omitempty"` // persisted classification from unclipped diagnostic
	Retries            int       `json:"retries,omitempty"`
	RetryAt            time.Time `json:"retry_at,omitzero"`
	Handoff            string    `json:"handoff,omitempty"`
	HandoffPane        string    `json:"handoff_pane,omitempty"`
	RedactError        bool      `json:"redact_error,omitempty"`
	HandoffUnconfirmed bool      `json:"handoff_unconfirmed,omitempty"`
	Alerted            bool      `json:"alerted,omitempty"`
	HandoffTrigger     string    `json:"handoff_trigger,omitempty"`
	RefusalRetried     bool      `json:"refusal_retried,omitempty"`
	PromiseActions     []string  `json:"promise_actions,omitempty"`
}

const routerInterrupted = "interrupted"

// Keep terminal delivery evidence intact while the Router is recovering its turn.
func (sp *Super) triggerStatusLocked(t *Trigger) string {
	if turn := sp.routerTurn; t.Status == "delivered" && turn != nil && turn.Failed && slices.Contains(turn.Triggers, t.ID) {
		return routerInterrupted
	}
	return t.Status
}

func (sp *Super) routerStartedAtLocked() time.Time {
	if sp.routerTurn != nil && !sp.routerTurn.Failed && sp.privateAskPane != sp.routerTurn.Pane {
		return sp.routerTurn.StartedAt
	}
	return time.Time{}
}

// routerUnsettledTriggersLocked returns trigger IDs still owned by the Router's
// unsettled turn (including Failed/retrying turns on the same pane), unless the
// pane has been taken over by a private Workbench ask.
func (sp *Super) routerUnsettledTriggersLocked() []string {
	if sp.routerTurn == nil || sp.privateAskPane == sp.routerTurn.Pane {
		return nil
	}
	return sp.routerTurn.Triggers
}

// Use the durable attempt for access checks before confirmation. Do not
// add an unconfirmed event to the turn ledger or a handoff transcript.
func (sp *Super) routerScopeTriggersLocked() []string {
	ids := slices.Clip(sp.routerUnsettledTriggersLocked())
	for _, t := range sp.st.Triggers {
		a := t.Deliveries[routerName]
		if a.MidTurnPosition > 0 && a.Outcome != deliveryOutcomeUnreached && !slices.Contains(ids, t.ID) {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// Scope a draft from the time its terminal attempt is journaled.
func (sp *Super) routerDraftLocked() *Trigger {
	for _, t := range sp.st.Triggers {
		if t.scopedDraft() && t.Deliveries[routerName].Pane != "" {
			return t
		}
	}
	for _, id := range sp.routerUnsettledTriggersLocked() {
		if t := sp.callerTriggerLocked(id); t.scopedDraft() {
			return t
		}
	}
	return nil
}

func (t *Trigger) scopedDraft() bool {
	return t != nil && t.Source == inboxDraftSource && t.DraftAuthScope != nil
}

func (sp *Super) loadRouterTurn() error {
	rows, err := sp.db.Query(`SELECT k,v FROM kv WHERE k IN ('router_turn','router_fresh',?)`, routerFairnessKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return err
		}
		if key == routerFairnessKey {
			var f routerFairness
			if err := json.Unmarshal([]byte(value), &f); err != nil {
				return err
			}
			sp.publishRouterFairnessLocked(f)
		} else if key == "router_fresh" {
			sp.routerFresh = value == "1"
		} else if err := json.Unmarshal([]byte(value), &sp.routerTurn); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if turn := sp.routerTurn; turn != nil {
		// Older versions could save a terminal rejection without any work to recover.
		if turn.Failed && len(turn.Triggers) == 0 && len(turn.Rejected) == 0 && turn.Handoff == "" && !turn.emptyTerminalRegion() {
			progress := routerProgress{fresh: sp.routerFresh}
			if err := sp.saveDeliveryProgressLocked(nil, nil, nil, &progress); err != nil {
				return fmt.Errorf("clear empty failed Router turn: %w", err)
			}
			progress.publish(sp)
		} else {
			sp.routerProblem = turn.problem()
		}
	}
	return nil
}

func (sp *Super) saveRouterProgressLocked(turn *routerTurn, fresh bool) bool {
	progress := routerProgress{turn: turn, fresh: fresh}
	if err := sp.saveDeliveryProgressLocked(nil, nil, nil, &progress); err != nil {
		log.Printf("save Router turn: %v", err)
		return false
	}
	progress.publish(sp)
	sp.changed()
	return true
}

func (sp *Super) deliveredRouterProgressLocked(list []*Trigger) *routerProgress {
	progress := routerProgress{turn: sp.routerTurn, fresh: sp.routerFresh}
	var batch routerTurn
	var seen map[string]struct{}
	for _, t := range list {
		attempt := t.Deliveries[routerName]
		if attempt.Pane == "" {
			continue
		}
		if sp.routerFallback.PendingTail == nil {
			progress.fresh = progress.fresh && !attempt.SessionStart
		}
		if t.Source == wbAskSource {
			continue
		}
		if progress.turn.emptyTerminalRegion() {
			progress.turn = nil
		}
		if turn := progress.turn; turn != nil && turn.Pane != attempt.Pane && turn.Handoff != t.ID && !slices.Contains(turn.Rejected, t.ID) {
			continue // an old journal entry cannot replace an active turn on another pane
		}
		progress.clearPrivate = progress.clearPrivate || sp.privateAskPane == attempt.Pane
		next := routerTurn{Pane: attempt.Pane, StartedAt: attempt.At}
		if turn := progress.turn; turn != nil {
			next.Triggers = turn.Triggers
			next.RefusalRetried = turn.RefusalRetried
			next.HandoffTrigger = turn.HandoffTrigger
			if turn.Handoff == t.ID && isRouterHandoff(t) {
				next.HandoffTrigger = t.ID
			}
			next.PromiseActions = slices.Clone(turn.PromiseActions)
			next.StartedAt = turn.StartedAt
			next.RedactError = turn.RedactError
			if turn.Pane == attempt.Pane {
				next.Handoff, next.HandoffPane = turn.Handoff, turn.HandoffPane
				next.LastAt = turn.LastAt
			}
		}
		if attempt.At.After(next.LastAt) {
			next.LastAt = attempt.At
		}
		next.RedactError = next.RedactError || privateRouterEvent(t)
		if seen == nil {
			seen = make(map[string]struct{}, len(next.Triggers)+len(list))
			if next.Triggers != nil {
				triggers := make([]string, len(next.Triggers), len(next.Triggers)+len(list))
				for i, id := range next.Triggers {
					triggers[i] = id
					seen[id] = struct{}{}
				}
				next.Triggers = triggers
			}
		}
		if _, exists := seen[t.ID]; !isRouterHandoff(t) && !exists {
			if next.Triggers == nil {
				next.Triggers = make([]string, 0, len(list))
			}
			next.Triggers = append(next.Triggers, t.ID)
			seen[t.ID] = struct{}{}
		}
		batch = next
		progress.turn = &batch
	}
	if progress.turn == sp.routerTurn && progress.fresh == sp.routerFresh {
		return nil
	}
	return &progress
}

func (sp *Super) lateRouterProgressLocked(t *Trigger) *routerProgress {
	r := t.Receipt
	if r.Target != routerName || t.Source == wbAskSource || sp.privateAskPane == r.PaneID ||
		sp.routerLaunching || sp.routerRestarting || sp.routerSwitch != nil || sp.handover != nil || sp.dream != nil ||
		sp.routerFallbackBlocksLaunchLocked() ||
		(sp.routerFallback.Intent != nil && sp.routerFallback.Intent.NewPane != r.PaneID) ||
		sp.listedRouterPaneLocked() != r.PaneID {
		return nil
	}

	next := routerTurn{Pane: r.PaneID, StartedAt: *r.Started, LastAt: *r.Started}
	if turn := sp.routerTurn; turn != nil && !turn.emptyTerminalRegion() {
		if turn.Pane != r.PaneID || slices.Contains(turn.Triggers, t.ID) {
			return nil
		}
		next = *turn
		if r.Started.Before(next.StartedAt) {
			next.StartedAt = *r.Started
		}
		if r.Started.After(next.LastAt) {
			next.LastAt = *r.Started
		}
	}
	next.Triggers = append(slices.Clone(next.Triggers), t.ID)
	next.RedactError = next.RedactError || privateRouterEvent(t)
	return &routerProgress{turn: &next}
}

func privateRouterEvent(t *Trigger) bool {
	return isLarkSource(t.Source) || t.WatchOriginSource != "" || t.LarkRequestTrigger != "" || strings.HasPrefix(t.Thread, extThreadPrefix) || strings.HasPrefix(t.Thread, draftThreadPrefix)
}

func (sp *Super) coldRouterHandoffPendingLocked(turn *routerTurn) bool {
	intent := sp.routerFallback.Intent
	return intent != nil && intent.State == coldSwitchAwaitingReceipt &&
		turn != nil && turn.Failed && turn.Handoff != "" && turn.HandoffPane == intent.NewPane
}

func (sp *Super) routerDeliveryReadyLocked(pane string, t *Trigger) bool {
	if sp.routerLaunching || sp.routerRestarting || sp.routerSwitch != nil || sp.handover != nil || sp.dream != nil {
		return false
	}
	if sp.routerFallbackBlocksLaunchLocked() {
		return false
	}
	intent := sp.routerFallback.Intent
	if intent != nil && pane != intent.NewPane {
		return false
	}
	turn := sp.routerTurn
	if sp.routerDraftLocked() != nil && !isRouterHandoff(t) {
		return false
	}
	if t.scopedDraft() && sp.hasActiveRouterTurnLocked() &&
		(turn.Pane != pane || !slices.Contains(turn.Rejected, t.ID) || len(turn.Triggers) != 0) {
		return false
	}
	switch {
	case turn != nil && len(turn.Rejected) > 0:
		return !sp.now().Before(turn.RetryAt) && slices.Contains(turn.Rejected, t.ID)
	case turn.emptyTerminalRegion():
		return !isRouterHandoff(t)
	case sp.coldRouterHandoffPendingLocked(turn):
		return isRouterHandoff(t) && t.ID == turn.Handoff
	case turn != nil && turn.Pane != pane:
		return t.ID == turn.Handoff && pane == turn.HandoffPane
	case isRouterHandoff(t):
		return false
	case turn != nil:
		return !turn.Failed && t.Source != wbAskSource
	default:
		return true
	}
}

const routerHandoffRef = "router-turn-handoff"

const routerPayloadStopNotice = payloadStopNotice + "可点「换 Agent 重试」开启新会话。"

// emptyTerminalRegion reports a persisted first-delivery region rejection
// retained so SQLite kv.router_turn and routerProblem preserve FailClass="region"
// across restarts without blocking subsequent deliveries.
func (turn *routerTurn) emptyTerminalRegion() bool {
	return turn != nil && turn.Failed && len(turn.Triggers) == 0 && len(turn.Rejected) == 0 && turn.FailClass == "region"
}

func (sp *Super) hasActiveRouterTurnLocked() bool {
	return sp.routerTurn != nil && !sp.routerTurn.emptyTerminalRegion()
}

func (sp *Super) replacingRegionProblemLocked(progress *routerProgress) bool {
	return progress != nil && sp.routerTurn.emptyTerminalRegion() &&
		!progress.turn.emptyTerminalRegion() && sp.routerProblem == sp.routerTurn.problem()
}

func (sp *Super) syncRouterProblemLocked(progress *routerProgress, clearRegion bool) {
	if progress != nil && progress.turn != nil && progress.turn.HandoffUnconfirmed {
		sp.routerProblem = progress.turn.problem()
		return
	}
	if clearRegion {
		sp.routerProblem = ""
	}
}

func (turn *routerTurn) withoutRejected() *routerTurn {
	if len(turn.Triggers) == 0 {
		return nil
	}
	next := *turn
	next.Rejected, next.RetryAt, next.Retries = nil, time.Time{}, 0
	return &next
}

func (turn *routerTurn) problem() string {
	switch {
	case turn.HandoffUnconfirmed:
		return "无法确认新会话收到了交接清单。可以换 Agent 重试。"
	case !turn.Alerted:
		return ""
	case turn.FailClass == "payload":
		return routerPayloadStopNotice
	case turn.FailClass == "region":
		return "当前网络出口地区不受支持（常见为代理节点波动）。可切换代理后重试，或换 Agent 重试。"
	case turn.FailClass != "":
		return "Agent 的请求失败。可以检查登录、额度和网络，或换 Agent 重试。"
	}
	class, kind := classifyRouterFailure(turn.FailReason)
	switch {
	case kind == stopPayload:
		return routerPayloadStopNotice
	case class == routerErrRegion:
		return "当前网络出口地区不受支持（常见为代理节点波动）。可切换代理后重试，或换 Agent 重试。"
	default:
		return "Agent 的请求失败。可以检查登录、额度和网络，或换 Agent 重试。"
	}
}

func failedRouterHandoff(turn *routerTurn, pane, reason string) *routerTurn {
	next := *turn
	next.Pane, next.Handoff, next.HandoffPane = pane, "", ""
	next.Failed, next.HandoffUnconfirmed, next.FailReason = true, true, reason
	next.Retries, next.RetryAt = 0, time.Time{}
	next.Alerted = false
	return &next
}

func isRouterHandoff(t *Trigger) bool {
	return t.Source == "system" && t.Ref == routerHandoffRef
}

// Enqueue one handoff for the replacement. Its ID and the old turn are saved
// together, so a hub restart cannot generate a second copy of the same brief.
func (sp *Super) queueRouterHandoffLocked(pane string) error {
	turn := sp.routerTurn
	if pane == "" || turn == nil || len(turn.Triggers) == 0 || turn.Pane == pane {
		return nil
	}
	if turn.HandoffPane == pane {
		// Older hubs could save a failed envelope without advancing the turn.
		existing, err := sp.deliveryTriggerLocked(turn.Handoff)
		if err != nil {
			return err
		}
		if existing != nil && existing.Status == "failed" {
			next := failedRouterHandoff(turn, pane, "无法确认交接清单已送达")
			if sp.saveRouterProgressLocked(next, sp.routerFresh) {
				sp.routerProblem = next.problem()
			}
		}
		return nil
	}
	return sp.queueRouterHandoffProgressLocked(pane, routerProgress{turn: turn, fresh: true})
}

func (sp *Super) queueRouterHandoffProgressLocked(pane string, progress routerProgress, notices ...*Entry) error {
	var notice *Entry
	if len(notices) > 0 {
		notice = notices[0]
		sp.tagEntryLocked(notice)
	}
	publish := func() {
		progress.publish(sp)
		if notice != nil {
			sp.appendEntryLocked(notice)
		} else {
			sp.changed()
		}
	}
	turn := progress.turn
	if turn == nil || (len(turn.Triggers) == 0 && turn.Handoff == "") || (turn.Pane == pane && progress.fallback == nil) {
		if err := sp.saveDeliveryProgressLocked(nil, notice, nil, &progress); err != nil {
			return err
		}
		publish()
		return nil
	}
	next := *turn
	next.HandoffPane = pane
	progress.turn = &next
	existing := sp.st.trigger(turn.Handoff)
	reuse := existing != nil && existing.Status == "queued"
	if reuse && progress.fallback == nil {
		if err := sp.saveDeliveryProgressLocked(nil, notice, nil, &progress); err != nil {
			return err
		}
		publish()
		return nil
	}
	var text string
	var err error
	if progress.fallback != nil {
		text, err = sp.coldRouterHandoffTextLocked(turn)
	} else {
		text, err = sp.routerHandoffTextLocked(turn)
	}
	if err != nil {
		return err
	}
	if reuse {
		updated := *existing
		updated.Text = text
		if err := sp.saveDeliveryProgressLocked([]Trigger{updated}, notice, nil, &progress); err != nil {
			return err
		}
		existing.Text = text
		publish()
		return nil
	}
	t, th := sp.prepareTriggerLocked("system", mainThread, routerName, text, "", routerName, routerHandoffRef)
	// Recovery is mandatory even when the user ignores routine system events.
	t.Action, t.Status, t.Targets = "respond", "queued", []string{routerName}
	next.Handoff = t.ID
	return sp.commitTriggerProgressLocked(t, th, notice, nil, &progress)
}

func (sp *Super) routerHandoffTextLocked(turn *routerTurn) (string, error) {
	var b strings.Builder
	b.WriteString("The previous Router left these delivered events unsettled. They may have been partly handled. Check memory/, duomu list and duomu show <id> before acting.\n")
	replies := 0
	for _, e := range sp.st.Entries {
		if e.Role == routerName && !e.At.Before(turn.StartedAt) {
			replies++
		}
	}
	var workers []string
	for name, w := range sp.st.Workers {
		if !w.CreatedAt.Before(turn.StartedAt) && !strings.HasPrefix(w.Thread, extThreadPrefix) {
			workers = append(workers, name)
		}
	}
	slices.Sort(workers)
	fmt.Fprintf(&b, "Since the turn started: %d Duomu replies and %d new workers", replies, len(workers))
	if len(workers) != 0 {
		fmt.Fprintf(&b, " (%s)", clip(strings.Join(workers, ", "), 95))
	}
	if turn.HandoffUnconfirmed {
		b.WriteString(". Receipt of the previous handoff could not be confirmed")
	} else if turn.Failed {
		b.WriteString(". The agent reported an error")
	}
	b.WriteString(".\n")
	for _, id := range turn.Triggers {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			return "", err
		}
		if t != nil && t.Source == wbAskSource {
			continue
		}
		fmt.Fprintf(&b, "- %s", id)
		if t != nil && !privateRouterEvent(t) {
			fmt.Fprintf(&b, " · %s", clip(firstLine(strings.TrimSpace(t.Text)), 90))
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func (sp *Super) resetRouterPaneLocked(pane string) {
	sp.invalidateRouterLiveLocked()
	sp.advanceRouterLaunchGenLocked()
	sp.routerNudged = false
	sp.routerProblem = ""
	sp.routerScreen = screenMark{}
	sp.routerUsage = ctxUsage{}
	if sp.privateAskPane != "" && (pane == "" || pane == sp.privateAskPane) {
		if err := sp.setPrivateAskPaneLocked(""); err != nil {
			log.Printf("clear private Router turn: %v", err)
		}
	}
}
