package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

// apnsSafeAlertBody constructs a privacy-safe APNs alert body.
// Even when privacy_lockscreen is false, raw Entry.Text / screen contents are
// never forwarded to third-party APNs or relays: only the concise task title
// and status/choice line are sent.
func apnsSafeAlertBody(n pushNote, privacy bool) string {
	if privacy {
		if strings.HasPrefix(n.Hash, "#/d/") {
			return "有新的待确认事项 · 打开 Duomu 处理"
		}
		return "有新的任务状态更新 · 打开 Duomu 查看"
	}
	if n.Tag == toneRemind {
		return "有待确认事项等待处理 · 打开 Duomu 查看"
	}
	line := clip(firstLine(n.Body), 140)
	if line == "" {
		return "打开 Duomu 查看最新状态"
	}
	return line
}

func (ap *apnsPush) deliverAlert(ctx context.Context, reg apnsReg, n pushNote) error {
	return ap.deliverAlertWithForce(ctx, reg, n, false)
}

func (ap *apnsPush) deliverAlertWithForce(ctx context.Context, reg apnsReg, n pushNote, force bool) error {
	if !ap.enabled() || reg.DeviceToken == "" {
		return errors.New("apns device token unavailable")
	}
	cur, dctx, done, err := ap.beginAlertDelivery(ctx, reg.ID, reg.DeviceToken, force)
	if err != nil {
		return err
	}
	defer done()

	title := n.Title
	if title == "" {
		title = pushTitle
	}
	body := apnsSafeAlertBody(n, cur.PrivacyLockscreen)
	collapseID := ""
	if n.Tag != "" {
		collapseID = pushTopic(n.Tag)
	}
	decisionID := ""
	paneID := ""
	if n.Answer != nil {
		decisionID = n.Answer["id"]
		paneID = n.Answer["pane"]
	}
	interruption := "active"
	if strings.HasPrefix(n.Hash, "#/d/") {
		interruption = "time-sensitive"
	}
	req := apns.RelayRequest{
		Token:       cur.DeviceToken,
		Environment: cur.Environment,
		BundleID:    cur.BundleID,
		PushType:    apns.PushTypeAlert,
		CollapseID:  collapseID,
		Priority:    10,
		Expiration:  ap.now().Add(pushTTL).Unix(),
		Alert: &apns.AlertData{
			Title:             title,
			Body:              body,
			ThreadID:          "duomu-hub",
			InterruptionLevel: interruption,
			Hash:              n.Hash,
			DecisionID:        decisionID,
			PaneID:            paneID,
			Tag:               n.Tag,
			Sound:             "default",
		},
	}
	res, err := ap.sendEnvelope(dctx, req)
	if err != nil && ctx.Err() == nil && dctx.Err() != nil && ap.get(cur.ID) == nil {
		return errAPNSRevoked
	}
	ap.recordResult(cur.ID, res.Status, err)
	if res.Unregister {
		log.Printf("apns: device %s alert token gone (%d %s), pruning", apnsLogID(cur.ID), res.Status, res.Reason)
		ap.clearInvalidToken(cur.ID, "device", cur.DeviceToken)
	}
	return err
}

func (ap *apnsPush) broadcastAlerts(ctx context.Context, notes []pushNote) {
	if !ap.enabled() || len(notes) == 0 {
		return
	}
	ap.mu.Lock()
	regs := make([]apnsReg, 0, len(ap.regs))
	for _, r := range ap.regs {
		if r.AlertsEnabled && r.DeviceToken != "" && ap.isRegActiveLocked(r) {
			regs = append(regs, *r)
		}
	}
	ap.mu.Unlock()
	if len(regs) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, reg := range regs {
		wg.Add(1)
		go func(r apnsReg) {
			defer wg.Done()
			for _, n := range notes {
				if ctx.Err() != nil {
					return
				}
				dctx, cancel := context.WithTimeout(ctx, apnsTimeout)
				err := ap.deliverAlert(dctx, r, n)
				cancel()
				if err != nil {
					if errors.Is(err, errAPNSRevoked) {
						return
					}
					log.Printf("apns alert to %s: %v", apnsLogID(r.ID), apns.RedactTokens(err.Error()))
					cur := ap.get(r.ID)
					if cur == nil || cur.DeviceToken == "" {
						return
					}
				}
			}
		}(reg)
	}
	wg.Wait()
}

func (ap *apnsPush) deliverLive(ctx context.Context, reg apnsReg, event apns.LiveEvent, state apns.LiveState, startAlert *apns.AlertData) (apns.RelayResponse, error) {
	return ap.deliverLiveWithForce(ctx, reg, event, state, startAlert, false)
}

func (ap *apnsPush) deliverLiveWithForce(ctx context.Context, reg apnsReg, event apns.LiveEvent, state apns.LiveState, startAlert *apns.AlertData, force bool) (apns.RelayResponse, error) {
	if !ap.enabled() {
		return apns.RelayResponse{Status: 503, Error: "apns disabled"}, errors.New("apns disabled")
	}
	var expectedTok, tokKind string
	switch event {
	case apns.LiveEventStart:
		expectedTok, tokKind = reg.ActivityPushToStartToken, "start"
	case apns.LiveEventUpdate, apns.LiveEventEnd:
		expectedTok, tokKind = reg.ActivityUpdateToken, "update"
	default:
		return apns.RelayResponse{Status: 400, Error: "unknown live event"}, fmt.Errorf("unknown live event %q", event)
	}
	if expectedTok == "" {
		return apns.RelayResponse{Status: 400, Error: "missing live activity token"}, errors.New("missing live activity token")
	}
	cur, dctx, done, err := ap.beginLiveDelivery(ctx, reg.ID, event, expectedTok, state.Kind, force)
	if err != nil {
		return apns.RelayResponse{Status: 410, Error: err.Error()}, err
	}
	defer done()

	tok := expectedTok
	now := ap.now()
	payloadState := state
	if cur.PrivacyLockscreen {
		payloadState.Privacy = true
		payloadState.Title = ""
		payloadState.Summary = ""
		payloadState.Route = ""
		payloadState.DecisionID = ""
		payloadState.CanAcknowledge = false
	}
	live := &apns.LiveData{
		Event:        event,
		Timestamp:    now.Unix(),
		ContentState: payloadState,
	}
	var alert *apns.AlertData
	switch event {
	case apns.LiveEventStart:
		live.StaleDate = now.Add(apnsLiveFreshness).Unix()
		live.AttributesType = apns.DefaultAttributesType
		attrs := map[string]any{"source": "duomu"}
		if !cur.PrivacyLockscreen {
			if cur.HubOrigin != "" {
				attrs["hub_origin"] = cur.HubOrigin
			}
			if cur.Device != "" {
				attrs["device_id"] = cur.Device
			}
		}
		live.Attributes = attrs
		live.RelevanceScore = liveRelevanceScore(payloadState.Kind)
		if startAlert != nil {
			a := *startAlert
			if cur.PrivacyLockscreen {
				a.Body = "打开 Duomu 查看最新实况"
			}
			alert = &a
		}
	case apns.LiveEventUpdate:
		live.StaleDate = now.Add(apnsLiveFreshness).Unix()
		live.RelevanceScore = liveRelevanceScore(payloadState.Kind)
	case apns.LiveEventEnd:
		live.DismissalDate = now.Unix()
	}

	req := apns.RelayRequest{
		Token:       tok,
		Environment: cur.Environment,
		BundleID:    cur.BundleID,
		PushType:    apns.PushTypeLiveActivity,
		Priority:    10,
		Alert:       alert,
		Live:        live,
	}
	res, err := ap.sendEnvelope(dctx, req)
	if err != nil && ctx.Err() == nil && dctx.Err() != nil && ap.get(cur.ID) == nil {
		return apns.RelayResponse{Status: 410, Error: errAPNSRevoked.Error()}, errAPNSRevoked
	}
	ap.recordResult(cur.ID, res.Status, err)
	if res.Unregister {
		log.Printf("apns: device %s live %s token gone (%d %s), pruning", apnsLogID(cur.ID), tokKind, res.Status, res.Reason)
		ap.clearInvalidToken(cur.ID, tokKind, tok)
	} else if err == nil && event == apns.LiveEventEnd {
		ap.clearInvalidToken(cur.ID, "update", tok)
	}
	return res, err
}

func liveRelevanceScore(kind string) float64 {
	switch kind {
	case "decision":
		return 100
	case "session":
		return 90
	case "anomaly":
		return 85
	case "running":
		return 60
	default:
		return 10
	}
}

func liveStateSignature(s apns.LiveState) string {
	prog := "-/-"
	if s.ProgressCompleted != nil && s.ProgressTotal != nil && *s.ProgressTotal > 0 {
		prog = fmt.Sprintf("%d/%d", *s.ProgressCompleted, *s.ProgressTotal)
	}
	return fmt.Sprintf("%s|%s|%s|%s|%d|%d|%d|%d|%d|%s|%s|%t",
		s.Kind, s.Title, s.Summary, s.Route,
		s.Decisions, s.Sessions, s.Anomalies, s.Running, s.Completed,
		prog, s.DecisionID, s.CanAcknowledge)
}

func liveDeviceSignature(s apns.LiveState, r apnsReg) string {
	tok := r.ActivityUpdateToken
	if tok == "" {
		tok = r.ActivityPushToStartToken
	}
	return fmt.Sprintf("%s|priv=%t|run=%t|hub=%s|tok=%s", liveStateSignature(s), r.PrivacyLockscreen, r.liveRunningEnabled(), r.HubOrigin, tok)
}

type workerLiveSnap struct {
	name      string
	status    string
	paneID    string
	updatedAt time.Time
}

type askLiveSnap struct {
	id   string
	task string
	at   time.Time
}

type anomalyLiveSnap struct {
	key       string
	title     string
	reason    string
	route     string
	updatedAt time.Time
	progDone  int
	progTotal int
}

type measuredLiveProgress struct {
	completed int
	total     int
}

func measureLeaderProgress(v leaderView) (measuredLiveProgress, bool) {
	if v.Progress.State == "" || v.Progress.State == "observed" {
		var cand *leaderWorkflowProgress
		if len(v.Progress.Runs) == 1 {
			cand = &v.Progress.Runs[0]
		} else if len(v.Progress.Runs) > 1 {
			var active []leaderWorkflowProgress
			for _, run := range v.Progress.Runs {
				switch run.State {
				case "completed", "failed", "cancelled", "canceled":
				default:
					active = append(active, run)
				}
			}
			if len(active) == 1 {
				cand = &active[0]
			}
		}
		if cand != nil && !cand.Partial && cand.Total != nil {
			total := *cand.Total
			if total > 0 && cand.Started >= 0 && cand.Started <= total &&
				cand.Failed >= 0 && cand.Failed <= cand.Started &&
				cand.Completed >= 0 && cand.Completed <= cand.Started-cand.Failed {
				return measuredLiveProgress{completed: cand.Completed, total: total}, true
			}
		}
	}
	if v.Children.Total > 0 && v.Children.Completed >= 0 && v.Children.Completed <= v.Children.Total {
		return measuredLiveProgress{completed: v.Children.Completed, total: v.Children.Total}, true
	}
	return measuredLiveProgress{}, false
}

func leaderHasFailedProgress(v leaderView) bool {
	for _, run := range v.Progress.Runs {
		if run.Failed > 0 || run.State == "failed" {
			return true
		}
	}
	return false
}

func sameLocalDay(t, now time.Time) bool {
	if t.IsZero() {
		return false
	}
	lt, ln := t.In(now.Location()), now
	return lt.Year() == ln.Year() && lt.YearDay() == ln.YearDay()
}

func isAnomalyExclusive(enteredAt, now, latestRunningAt time.Time) bool {
	deadline := enteredAt.Add(apnsAnomalyExclusiveWindow)
	if now.Before(deadline) {
		return true
	}
	if latestRunningAt.IsZero() {
		return true
	}
	return !latestRunningAt.After(deadline)
}

// buildAPNSLiveState computes the current privacy-safe Live Activity state
// matching Swift `DuomuLiveContentState` and `LiveNoticePolicy` 1:1.
// All mutable Super/Worker fields are copied by value while holding sp.mu.
func (sp *Super) buildAPNSLiveState(now time.Time) apns.LiveState {
	blockedPanes := sp.push.blockedPanes()

	sp.mu.Lock()
	pending := sp.pendingLocked(now)
	workerPanes := map[string]bool{}
	var runningWorkers, anomalyWorkers []workerLiveSnap
	completedToday := 0
	var latestRunningAt time.Time

	for _, w := range sp.st.Workers {
		if w.Ended {
			if !w.Stopped && sameLocalDay(w.EndedAt, now) {
				completedToday++
			}
			continue
		}
		if w.PaneID != "" {
			workerPanes[w.PaneID] = true
		}
		st := workerDisplayStatus(w)
		upd := w.ReportAt
		if upd.IsZero() {
			upd = w.CreatedAt
		}
		snap := workerLiveSnap{name: w.Name, status: st, paneID: w.PaneID, updatedAt: upd}
		switch st {
		case "stalled", "offline", "error":
			anomalyWorkers = append(anomalyWorkers, snap)
		case "working", "starting":
			runningWorkers = append(runningWorkers, snap)
			if upd.After(latestRunningAt) {
				latestRunningAt = upd
			}
		}
	}

	var openAsks []askLiveSnap
	seenAskPane := map[string]bool{}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e.Ask == nil || e.Ask.Done != nil || e.quietAsk() || seenAskPane[e.Ask.Pane] {
			continue
		}
		if sp.decisionOpenLocked(e.ID) {
			seenAskPane[e.Ask.Pane] = true
			openAsks = append(openAsks, askLiveSnap{
				id:   e.ID,
				task: entryTask(e),
				at:   e.At,
			})
		}
	}

	leaders := sp.leaderViewsLocked()
	var activeLeaders []leaderView
	for _, run := range sp.leaders.runs {
		if run.State == "completed" && sameLocalDay(run.FinishedAt, now) {
			completedToday++
		}
		if !leaderTerminal(run.State) {
			upd := run.Progress.Observed
			if upd.IsZero() {
				upd = run.Created
			}
			if upd.After(latestRunningAt) {
				latestRunningAt = upd
			}
		}
	}
	for _, lv := range leaders {
		if !leaderTerminal(lv.State) {
			activeLeaders = append(activeLeaders, lv)
		}
	}
	privatePane := sp.privateAskPane
	sp.mu.Unlock()

	var nonWorkerBlocked []string
	for _, pane := range blockedPanes {
		if pane != "" && pane != privatePane && !workerPanes[pane] {
			nonWorkerBlocked = append(nonWorkerBlocked, pane)
		}
	}
	sort.Strings(nonWorkerBlocked)
	sort.Slice(anomalyWorkers, func(i, j int) bool { return anomalyWorkers[i].name < anomalyWorkers[j].name })
	sort.Slice(runningWorkers, func(i, j int) bool { return runningWorkers[i].name < runningWorkers[j].name })

	// First available measured progress across active leaders (matching LiveNoticePolicy.makeContentState).
	var activeProg measuredLiveProgress
	var hasActiveProg bool
	var runningLeaderCount int
	var anomalies []anomalyLiveSnap

	for _, w := range anomalyWorkers {
		anomalies = append(anomalies, anomalyLiveSnap{
			key:       "worker:" + w.name,
			title:     clip(w.name, 48),
			reason:    w.status,
			route:     "#/collie",
			updatedAt: w.updatedAt,
		})
	}
	for _, lv := range activeLeaders {
		prog, ok := measureLeaderProgress(lv)
		if ok && !hasActiveProg {
			activeProg, hasActiveProg = prog, true
		}
		if lv.State != "waiting_human" {
			runningLeaderCount++
		}
		if lv.State == "uncertain" || leaderHasFailedProgress(lv) {
			reason := "failed"
			if lv.State == "uncertain" {
				reason = "uncertain"
			}
			route := "#/collie"
			if lv.Card != "" {
				route = "#/d/" + url.PathEscape(lv.Card)
			}
			anomalies = append(anomalies, anomalyLiveSnap{
				key:       "leader:" + lv.ID,
				title:     clip(lv.Title, 48),
				reason:    reason,
				route:     route,
				updatedAt: lv.Progress.Observed,
				progDone:  prog.completed,
				progTotal: prog.total,
			})
		}
	}
	sort.Slice(anomalies, func(i, j int) bool {
		if !anomalies[i].updatedAt.Equal(anomalies[j].updatedAt) {
			return anomalies[i].updatedAt.After(anomalies[j].updatedAt)
		}
		return anomalies[i].key < anomalies[j].key
	})

	// Evaluate 15-minute exclusive anomaly window (matching LiveNoticePolicy.isAnomalyExclusive).
	var exclusiveAnomalies []anomalyLiveSnap
	if sp.apns != nil {
		sp.apns.mu.Lock()
		activeKeys := make(map[string]bool, len(anomalies))
		for _, a := range anomalies {
			activeKeys[a.key] = true
			enteredAt, ok := sp.apns.anomalyEnteredAt[a.key]
			if !ok {
				enteredAt = now
				sp.apns.anomalyEnteredAt[a.key] = enteredAt
			}
			if isAnomalyExclusive(enteredAt, now, latestRunningAt) {
				exclusiveAnomalies = append(exclusiveAnomalies, a)
			}
		}
		for k := range sp.apns.anomalyEnteredAt {
			if !activeKeys[k] {
				delete(sp.apns.anomalyEnteredAt, k)
			}
		}
		sp.apns.mu.Unlock()
	} else {
		exclusiveAnomalies = anomalies
	}

	state := apns.LiveState{
		Kind:      "idle",
		Decisions: len(pending) + len(openAsks),
		Sessions:  len(nonWorkerBlocked),
		Anomalies: len(anomalies),
		Running:   len(runningWorkers) + runningLeaderCount,
		Completed: completedToday,
		UpdatedAt: now.Unix(),
	}
	if hasActiveProg {
		state.SetProgress(activeProg.completed, activeProg.total)
	}

	switch {
	case state.Decisions > 0:
		state.Kind = "decision"
		// Pick the most recent open decision across pending items and worker asks.
		var latestPending *PendingItem
		for i := range pending {
			if latestPending == nil || pending[i].At.After(latestPending.At) {
				latestPending = &pending[i]
			}
		}
		var latestAsk *askLiveSnap
		for i := range openAsks {
			if latestAsk == nil || openAsks[i].at.After(latestAsk.at) {
				latestAsk = &openAsks[i]
			}
		}
		if latestAsk != nil && (latestPending == nil || latestAsk.at.After(latestPending.At)) {
			state.Title = clip(latestAsk.task, 48)
			state.Summary = "等待确认"
			state.Route = "#/d/" + url.PathEscape(latestAsk.id)
			state.DecisionID = latestAsk.id
			state.CanAcknowledge = false
		} else if latestPending != nil {
			title := clip(latestPending.Task, 48)
			if title == "" {
				title = assistantName
			}
			state.Title = title
			state.Route = "#/d/" + url.PathEscape(latestPending.ID)
			state.DecisionID = latestPending.ID
			state.CanAcknowledge = latestPending.Check && len(latestPending.Options) == 0 && !latestPending.RequireChoice
			if state.CanAcknowledge {
				state.Summary = "需要你看一下"
			} else {
				state.Summary = "等待选择方案"
			}
		}

	case state.Sessions > 0:
		state.Kind = "session"
		pane := nonWorkerBlocked[0]
		state.Title = "会话等待回复"
		state.Summary = fmt.Sprintf("%d 个会话等待操作", state.Sessions)
		state.Route = "#/d/pane/" + url.PathEscape(pane)

	case len(exclusiveAnomalies) > 0:
		top := exclusiveAnomalies[0]
		state.Kind = "anomaly"
		state.Title = top.title
		state.Summary = fmt.Sprintf("任务异常（%s）", top.reason)
		state.Route = top.route
		if top.progTotal > 0 {
			state.SetProgress(top.progDone, top.progTotal)
		}

	case state.Running > 0:
		state.Kind = "running"
		if len(runningWorkers) > 0 {
			state.Title = clip(runningWorkers[0].name, 48)
		} else if len(activeLeaders) > 0 {
			state.Title = clip(activeLeaders[0].Title, 48)
		}
		if state.Title == "" {
			state.Title = assistantName
		}
		if state.Running == 1 {
			state.Summary = "正在执行"
		} else {
			state.Summary = fmt.Sprintf("共 %d 个任务进行中", state.Running)
		}
		state.Route = "#/collie"
	}
	return state
}

type liveDeliveryPlan struct {
	reg       apnsReg
	event     apns.LiveEvent
	state     apns.LiveState
	deviceSig string
}

func apnsRetryBackoff(failCount int) time.Duration {
	if failCount <= 0 {
		return apnsLiveRetryBase
	}
	d := apnsLiveRetryBase
	for i := 1; i < failCount && d < apnsLiveRetryMax; i++ {
		d *= 2
	}
	if d > apnsLiveRetryMax {
		return apnsLiveRetryMax
	}
	return d
}

func liveStateForDevice(state apns.LiveState, r apnsReg) (apns.LiveState, bool) {
	if state.Kind == "running" && !r.liveRunningEnabled() {
		return apns.LiveState{
			Kind:              "idle",
			Decisions:         state.Decisions,
			Sessions:          state.Sessions,
			Anomalies:         state.Anomalies,
			Running:           state.Running,
			Completed:         state.Completed,
			ProgressCompleted: state.ProgressCompleted,
			ProgressTotal:     state.ProgressTotal,
			UpdatedAt:         state.UpdatedAt,
		}, false
	}
	return state, state.Kind != "idle"
}

// syncAPNSLiveActivity reconciles per-device ActivityKit Live Activities
// (start / update / end), handling newly registered devices, per-device
// live_running_enabled preferences, transient retry backoff, idle end recovery
// after restart, 5m freshness refresh, and 8h cap renewal.
func (sp *Super) syncAPNSLiveActivity() {
	if sp == nil || !sp.apns.hasLiveActivity() {
		return
	}
	ap := sp.apns
	now := ap.now()
	state := sp.buildAPNSLiveState(now)

	ap.mu.Lock()
	if ap.liveSyncing {
		ap.mu.Unlock()
		return
	}
	var plans []liveDeliveryPlan
	for _, r := range ap.regs {
		if !r.LiveActivityEnabled || (r.ActivityUpdateToken == "" && r.ActivityPushToStartToken == "") {
			continue
		}
		if !ap.isRegActiveLocked(r) {
			ap.deleteLocked(r.ID)
			continue
		}
		st := ap.deviceLive[r.ID]
		if st != nil && !st.retryAfter.IsZero() && now.Before(st.retryAfter) {
			continue
		}
		devState, devActive := liveStateForDevice(state, *r)
		devUrgent := devState.Kind == "decision" || devState.Kind == "session" || devState.Kind == "anomaly"
		devSig := liveDeviceSignature(devState, *r)

		switch {
		case !devActive:
			// Always retire any registered active Live Activity when Hub is idle
			// for this device (including after restart or when live_running_enabled=false).
			if r.ActivityUpdateToken != "" {
				plans = append(plans, liveDeliveryPlan{reg: *r, event: apns.LiveEventEnd, state: devState, deviceSig: devSig})
			}

		case r.ActivityUpdateToken != "":
			// Before Apple's 8-hour hard limit, cleanly end and let push-to-start renew.
			if r.ActivityPushToStartToken != "" && !r.ActivityStartedAt.IsZero() && now.Sub(r.ActivityStartedAt) >= apnsLiveMaxAge {
				plans = append(plans, liveDeliveryPlan{reg: *r, event: apns.LiveEventEnd, state: devState, deviceSig: devSig})
				continue
			}
			sameSig := st != nil && st.lastSig == devSig && st.lastEvent == apns.LiveEventUpdate
			needsRefresh := st == nil || st.lastDeliveredAt.IsZero() || now.Sub(st.lastDeliveredAt) >= apnsLiveRefreshInterval
			if sameSig && !needsRefresh {
				continue
			}
			// Throttle routine non-urgent changes to avoid APNs chatter.
			if !sameSig && !devUrgent && st != nil && st.lastSig != "" && now.Sub(st.lastDeliveredAt) < apnsLiveMinInterval {
				continue
			}
			plans = append(plans, liveDeliveryPlan{reg: *r, event: apns.LiveEventUpdate, state: devState, deviceSig: devSig})

		case r.ActivityPushToStartToken != "":
			// An accepted push-to-start already requested a Live Activity on iOS.
			// Do not send duplicate `start` pushes at the 5-minute freshness mark
			// while waiting for the client's activity_update_token or an explicit
			// clear_activity_update signal (only expiring after Apple's 8h cap).
			if st != nil && st.startPending && (st.lastStartAt.IsZero() || now.Sub(st.lastStartAt) < apnsLiveMaxAge) {
				continue
			}
			if st != nil && st.lastEvent == apns.LiveEventStart && !st.lastStartAt.IsZero() && now.Sub(st.lastStartAt) < apnsLiveStartCooldown {
				continue
			}
			plans = append(plans, liveDeliveryPlan{reg: *r, event: apns.LiveEventStart, state: devState, deviceSig: devSig})
		}
	}
	if len(plans) == 0 {
		ap.mu.Unlock()
		return
	}
	ap.liveSyncing = true
	ap.mu.Unlock()

	go func() {
		defer func() {
			ap.mu.Lock()
			ap.liveSyncing = false
			ap.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		for _, plan := range plans {
			wg.Add(1)
			go func(p liveDeliveryPlan) {
				defer wg.Done()
				var startAlert *apns.AlertData
				if p.event == apns.LiveEventStart {
					startAlert = &apns.AlertData{
						Title: pushTitle,
						Body:  liveStartBody(p.state),
					}
				}
				dctx, dcancel := context.WithTimeout(ctx, apnsTimeout)
				res, err := ap.deliverLive(dctx, p.reg, p.event, p.state, startAlert)
				dcancel()

				doneAt := ap.now()
				ap.mu.Lock()
				if _, exists := ap.regs[p.reg.ID]; exists {
					st := ap.deviceLive[p.reg.ID]
					if st == nil {
						st = &apnsDeviceLiveState{}
						ap.deviceLive[p.reg.ID] = st
					}
					if err == nil {
						st.failCount = 0
						st.retryAfter = time.Time{}
						st.lastDeliveredAt = doneAt
						st.lastEvent = p.event
						if p.event == apns.LiveEventEnd {
							st.lastSig = ""
							st.startPending = false
						} else {
							st.lastSig = p.deviceSig
							st.startPending = (p.event == apns.LiveEventStart)
						}
						if p.event == apns.LiveEventStart {
							st.lastStartAt = doneAt
						}
					} else if !res.Unregister && !errors.Is(err, errAPNSRevoked) {
						// Transient failure: do not advance lastSig or startPending so recovery retries cleanly.
						st.failCount++
						st.retryAfter = doneAt.Add(apnsRetryBackoff(st.failCount))
					}
				}
				ap.mu.Unlock()
				if err != nil && !errors.Is(err, errAPNSRevoked) {
					log.Printf("apns live %s to %s: %v", p.event, apnsLogID(p.reg.ID), apns.RedactTokens(err.Error()))
				}
			}(plan)
		}
		wg.Wait()
	}()
}

func liveStartBody(s apns.LiveState) string {
	switch s.Kind {
	case "decision":
		if s.Title != "" {
			return fmt.Sprintf("待确认（%d）：%s", s.Decisions, s.Title)
		}
		return fmt.Sprintf("有 %d 项待你确认", s.Decisions)
	case "session":
		return fmt.Sprintf("有 %d 个会话等待回复", s.Sessions)
	case "anomaly":
		if s.Title != "" {
			return fmt.Sprintf("任务异常：%s", s.Title)
		}
		return fmt.Sprintf("有 %d 个任务异常", s.Anomalies)
	default:
		if s.Title != "" {
			return fmt.Sprintf("进行中（%d）：%s", s.Running, s.Title)
		}
		return fmt.Sprintf("有 %d 个任务进行中", s.Running)
	}
}

func (sp *Super) hasPushTargets() bool {
	return sp.push.has() || sp.apns.hasAlert()
}

func apnsSafeTaskLabel(e *Entry) string {
	if e == nil {
		return ""
	}
	if ref := strings.TrimSpace(e.Ref); ref != "" && !isRouterAlias(ref) {
		return clip(ref, 48)
	}
	if t := strings.TrimSpace(entryTask(e)); t != "" && !isRouterAlias(t) {
		return clip(t, 48)
	}
	return ""
}

// queueAPNSCompletionLocked queues a privacy-safe completion or error alert for
// APNs devices using only the short worker/task label — never raw Entry.Text.
func (sp *Super) queueAPNSCompletionLocked(e *Entry) {
	if sp.apns == nil || !sp.apns.hasAlert() || e == nil || e.quietAsk() || e.Ask != nil || isDecision(e) {
		return
	}
	label := apnsSafeTaskLabel(e)
	switch e.Tone {
	case "done":
		body := "任务已完成一轮"
		if label != "" {
			body = label + " 已完成一轮"
		}
		tag := "done:" + e.ID
		if e.Ref != "" {
			tag = "done:" + e.Ref
		}
		sp.apns.queueAlert(pushNote{
			Title: pushTitle,
			Body:  body,
			Tag:   tag,
			Hash:  "#/collie",
		})
	case "error":
		body := "任务运行异常，请查看"
		if label != "" {
			body = label + " 运行异常，请查看"
		}
		tag := "error:" + e.ID
		if e.Ref != "" {
			tag = "error:" + e.Ref
		}
		sp.apns.queueAlert(pushNote{
			Title: pushTitle,
			Body:  body,
			Tag:   tag,
			Hash:  "#/collie",
		})
	}
}
