package duomu

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
)

// Plain provider messages have recognizable starts. Standalone HTTP codes,
// auth terms and generic tool errors require a CLI error prefix (except 429).
var routerToolStart = regexp.MustCompile(`^(?:[⏺●] [[:alpha:]][[:alnum:]_]*\(|• (?:Ran|Explored|Called)\b)`)

var routerProviderStart = regexp.MustCompile(`(?i)^(429$|(?:you(?:'ve| have)? )?(?:hit|reached) your (?:(?:\w+(?:\.\w+)? ){0,4})?(?:quota )?limit\b|usage limit\b|limit reached\b|(?:model )?quota (?:limit )?reached\b|quota exceeded\b|exceeded your (?:current )?quota\b|resource.?exhausted\b|daily limit\b|rate.?limit(ed)?\b|too many requests\b|please run /login\b|not logged in\b|log ?in again\b|invalid api key\b|token (?:has )?expired\b|(?:your )?(?:ai )?credits? balance\b|out of (?:ai )?credits?\b|unexpected status \d{3}\b|stream (?:error|disconnected)\b|connection (?:dropped|reset|refused|closed|error)\b|overloaded\b|(?:econnreset|econnrefused|etimedout|socket hang up|fetch failed|internal server error|bad gateway|service unavailable|gateway timeout)\b|failed_precondition\b|user\s+location\s+is\s+not\s+supported\b|location\s+is\s+not\s+supported\b|region\s+is\s+not\s+supported\b|unsupported\s+region\b|cortex_step_status_cancell?ed\b|agent\s+executor\s+error\b|context\s+length\s+exceeded\b|invalid_request_error\b|` + payloadPat + `)`)

// routerWarnRe matches non-fatal CLI warnings (such as "⚠ Warning" and
// model-fallback notices) so a quiet router turn does not treat a soft warning
// as a fatal API failure.
var routerWarnRe = regexp.MustCompile(`(?i)^[\W]*⚠(?:[\s:：\-—–·•|│\[\(【（]*(?:warn(?:ing)?\b|警告)|.*(?:is no longer available\.?\s+using\b|falling back to\b))`)

func isWarnContinuation(s string) bool {
	for _, p := range []string{"└", "├", "│", "⎿", "╰", "┃"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// isExplicitStopLine reports whether a line begins with an explicit CLI stop
// marker after stripping leading box/tree glyphs, so soft warnings quoting an
// earlier recovered error in prose are still filtered while standalone API
// error continuations (such as "⎿ API Error: connection reset") are kept.
func isExplicitStopLine(line string) bool {
	body := strings.TrimSpace(strings.TrimLeft(line, explicitStopMarkerCutset+"●⏺•└├│╰┃"))
	if strings.HasPrefix(strings.ToLower(body), "api error:") {
		return true
	}
	if strings.HasPrefix(line, "■") && isRouterStopBody(body) {
		return true
	}
	if strings.HasPrefix(line, "● Please run /login") && strings.Contains(line, "API Error:") {
		return true
	}
	return routerProviderStart.MatchString(body)
}

func isRouterStopBody(s string) bool {
	_, hasHTTP := extractExplicitHTTPStatus(s)
	return hasHTTP || workerStopRe.MatchString(s) ||
		routerRegionErrRe.MatchString(s) ||
		routerPermanentErrRe.MatchString(s) ||
		routerQuickTransientErrRe.MatchString(s)
}

// Scan the end of the current turn above the active input box, including
// Codex's placeholder. A completed reply resolves ambiguous plain text;
// an explicit CLI stop after the reply can still be a real failure.
// Non-fatal CLI warnings and their tree-indented continuations are skipped.
func routerScreenError(screen string, replied bool) (string, agentStop) {
	fullMsg, _, kind := routerScreenErrorFull(screen, replied)
	if fullMsg == "" {
		return "", stopBlip
	}
	return clip(fullMsg, 240), kind
}

// routerScreenErrorFull returns the unclipped diagnostic line together with
// its classification so trailing explicit HTTP statuses past 240 bytes are
// never lost before retry/notice decisions.
func routerScreenErrorFull(screen string, replied bool, enableQuota ...bool) (string, routerErrorClass, agentStop) {
	quota := len(enableQuota) != 0 && enableQuota[0]
	if _, msg, _, _ := sendError(screen); msg != "" {
		class, kind := classifyRouterFailure(msg)
		return msg, class, kind
	}
	lines := strings.Split(screen, "\n")
	top, bottom, framed := claudePromptRules(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if !isPromptLine(lines[i]) {
			continue
		}
		if framed && top < i && i < bottom && isPromptLine(lines[top+1]) {
			lines = lines[:top]
		} else {
			lines = lines[:i]
		}
		break
	}
	start := 0
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, routerReplyGuidance) ||
			(strings.HasPrefix(line, "Reply with `") && strings.Contains(line, " reply`")) || strings.HasPrefix(line, routerRetryMark) ||
			strings.HasPrefix(line, "❯ ") || strings.HasPrefix(line, "› ") {
			start = i + 1
		}
	}

	const tailLines = 12
	output, tool := false, false
	var msg string
	last := 0
	for i := start; i < len(lines); i++ {
		raw := lines[i]
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if routerWarnRe.MatchString(line) && !isExplicitStopLine(line) {
			for i+1 < len(lines) {
				next := strings.TrimSpace(lines[i+1])
				if !isWarnContinuation(next) || isExplicitStopLine(next) {
					break
				}
				i++
			}
			continue
		}
		last++
		body := strings.TrimSpace(strings.TrimLeft(line, explicitStopMarkerCutset+"●⏺"))
		api := strings.HasPrefix(strings.ToLower(body), "api error:")
		// An unindented CLI stop can follow an indented tool result.
		topLevel := raw == line
		switch {
		case strings.HasPrefix(line, "■") || strings.HasPrefix(line, "⚠") || strings.HasPrefix(line, "✗") || strings.HasPrefix(line, "✘"):
			if (!output || topLevel) && (isRouterStopBody(body) || quota && classifyRouterQuotaError(body) != quotaNone) {
				msg = line
				last = 0
			}
		case strings.HasPrefix(line, "⎿") && api && (!tool || topLevel):
			msg = line
			last = 0
		case topLevel && api && (strings.HasPrefix(line, "⏺") || strings.HasPrefix(line, "●") || strings.HasPrefix(line, "∷")):
			// Claude renders the provider error and wraps its detail at the text column.
			msg = body
			for i+1 < len(lines) && strings.HasPrefix(lines[i+1], "  ") {
				detail := strings.TrimSpace(lines[i+1])
				if detail == "" {
					break
				}
				msg += " " + detail
				i++
			}
			last = 0
		case strings.HasPrefix(line, "● Please run /login") && strings.Contains(line, "API Error:") && (!tool || topLevel):
			msg = line
			last = 0
		case strings.HasPrefix(line, "⏺") || strings.HasPrefix(line, "●") || strings.HasPrefix(line, "•"):
			output, tool = true, routerToolStart.MatchString(line)
			msg = "" // newer assistant output supersedes an earlier stop
		case strings.HasPrefix(line, "⎿") || strings.HasPrefix(line, "└") || strings.HasPrefix(line, "│"):
			output, tool = true, true
			msg = ""
		case quota && !replied && !output && routerPlainPoolError(line):
			msg = line
			last = 0
		case (!output || topLevel) && (api || (!replied && (routerProviderStart.MatchString(line) ||
			(strings.HasPrefix(strings.ToLower(line), "error:") && isRouterStopBody(line))))):
			msg = line
			last = 0
		}
	}
	if msg != "" && last < tailLines {
		class, kind := classifyRouterFailure(msg)
		return msg, class, kind
	}
	return "", routerErrServerTransient, stopBlip
}

// The idle state is sampled by tick before it sends any new prompts.
func (sp *Super) routerSettled(ctx context.Context, pane string, sessions ...string) {
	sp.mu.Lock()
	turn := sp.routerTurn
	if turn == nil || sp.coldRouterHandoffPendingLocked(turn) || len(turn.Rejected) > 0 || turn.HandoffUnconfirmed || turn.emptyTerminalRegion() || turn.Pane != pane || sp.privateAskPane == pane ||
		sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe || sp.routerRestarting || sp.handover != nil || (sp.routerSwitch != nil && turn.Failed) || sp.routerBusySendingLocked() || sp.now().Sub(turn.LastAt) < 4*time.Second {
		sp.mu.Unlock()
		return
	}
	session := sp.routerQuotaSessionLocked(pane)
	if len(sessions) > 0 {
		session = sessions[0]
	}
	claude := kinds[sp.effectiveRouterSettingsLocked().Kind] == "claude"
	sp.mu.Unlock()

	rr, err := sp.s.herdr.Read(ctx, pane, "recent_unwrapped", "text", 60)
	if err != nil {
		return // an unavailable screen can't settle this turn
	}
	var evidence claudeEvidence
	if claude && session != "" && len(turn.Triggers) > 0 {
		ids := turn.Triggers
		if turn.HandoffTrigger != "" {
			ids = []string{turn.HandoffTrigger}
		}
		evidence = sp.s.refusalEvidence(ctx, pane, session, ids)
	}
	private := turn.RedactError || sp.s.privateWorkbenchScrollback(ctx, pane)

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.routerTurn != turn || sp.coldRouterHandoffPendingLocked(turn) || sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe || sp.routerRestarting || sp.handover != nil || (sp.routerSwitch != nil && turn.Failed) || sp.routerBusySendingLocked() || sp.privateAskPane == pane {
		return
	}
	replied := false
	for i := len(sp.st.Entries) - 1; i >= 0 && sp.st.Entries[i].At.After(turn.LastAt); i-- {
		if sp.st.Entries[i].Role == routerName {
			replied = true
			break
		}
	}
	fullMsg, class, kind := routerScreenErrorFull(rr.Text, replied, sp.st.Settings.RouterFailover.Enabled)
	if evidence.Stop == turnRefused || (evidence.Stop == turnCut || evidence.Empty) && noSpecificFailure(fullMsg, kind) {
		if sp.settleRefusalLocked(turn, session, evidence) {
			return
		}
	}
	if fullMsg == "" {
		if sp.finishRouterTurnLocked(turn) {
			sp.settleTimerRunsForRouterTurnLocked(turn, timerRunStatusOK, timerRunFallbackSummary, "", "", sp.now())
			sp.routerProblem = ""
			sample, err := sp.promiseSnapshotLocked(turn)
			if err != nil {
				log.Printf("capture Router follow-up promise: %v", err)
			}
			if sample != nil {
				sp.mu.Unlock()
				sp.startPromiseCheck(sample)
				sp.mu.Lock()
			}
		}
		return
	}
	if turn.RefusalRetried {
		sp.saveRouterProgressLocked(nil, sp.routerFresh)
		return
	}
	if sp.handleRouterQuotaLocked(pane, session, fullMsg, nil) {
		return
	}
	visibleQuota := isLockedAccount429(fullMsg) || (kind == stopQuota && quotaReachedRe.MatchString(fullMsg))
	waits := routerRetrySchedule(class)
	retryable := len(waits) > 0

	msg := clip(fullMsg, 240)
	if private {
		msg = "Agent API error"
		if kind == stopPayload {
			msg = "413 Payload Too Large"
		}
	}
	failClass := routerTurnFailClass(class, kind, private)

	now := sp.now()
	if retryable && !turn.RetryAt.IsZero() {
		if sp.routerSwitch == nil && !now.Before(turn.RetryAt) {
			sp.retryRouterLocked(ctx, turn)
		}
		return
	}
	canRetry := retryable && turn.Retries < len(waits)
	if !canRetry && turn.Alerted && turn.FailReason == msg && turn.FailClass == failClass {
		return
	}
	next := *turn
	next.Failed, next.FailReason, next.FailClass = true, msg, failClass
	next.Alerted = turn.Alerted || !canRetry
	var notice *Entry
	if canRetry {
		wait := waits[turn.Retries]
		next.RetryAt = now.Add(wait)
		log.Printf("router %s error (%d/%d), retrying in %s: %s", class.logLabel(), turn.Retries+1, len(waits), wait, msg)
		// Preserve immediate visibility for session-bound/locked account 429 and
		// deterministic quota exhaustion; keep ordinary transient retries silent.
		if visibleQuota && !turn.Alerted {
			next.Alerted = true
			notice = &Entry{
				ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: now, Tone: "error",
				Text: fmt.Sprintf("Duomu 处理消息时遇到 API 错误（%s），%s后自动重试", msg, waitText(wait)),
			}
		}
	} else {
		next.RetryAt = time.Time{}
		attempts := turn.Retries
		if class == routerErrPermanent || class == routerErrRegion {
			attempts = 0
		}
		log.Printf("router %s error surfaced (retries=%d): %s", class.logLabel(), attempts, msg)
		text := formatRouterErrorNotice(fullMsg, msg, kind, class, attempts, private)
		dup := false
		for i := len(sp.st.Entries) - 1; i >= 0 && i >= len(sp.st.Entries)-6; i-- {
			if e := sp.st.Entries[i]; e.Role == "event" && e.Ref == routerName && e.Tone == "error" && e.Text == text && now.Sub(e.At) < 10*time.Minute {
				dup = true
				break
			}
		}
		if !dup {
			notice = &Entry{
				ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: now, Ref: routerName, Tone: "error",
				Text: text,
			}
		}
	}
	progress := routerProgress{turn: &next, fresh: sp.routerFresh}
	if err := sp.saveDeliveryProgressLocked(nil, notice, nil, &progress); err != nil {
		log.Printf("save Router failure: %v", err)
		return
	}
	progress.publish(sp)
	if !canRetry {
		errLine := fullMsg
		if private {
			errLine = msg
		}
		sp.settleTimerRunsForRouterTurnLocked(turn, timerRunStatusFailed, msg, errLine, "", now)
	}
	sp.routerProblem = next.problem()
	if notice != nil {
		sp.appendEntryLocked(notice)
	} else {
		sp.changed()
	}
	if canRetry {
		sp.scheduleRouterDebounceWakeLocked(next.RetryAt.Sub(now), now)
	}
}

var (
	routerRetryWait      = []time.Duration{20 * time.Second, time.Minute, 3 * time.Minute}
	routerQuickRetryWait = []time.Duration{2 * time.Second, 5 * time.Second}
)

const routerRetryMark = "[collie] Your last turn stopped"

func waitText(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	return fmt.Sprintf("%d 分钟", int(d.Minutes()))
}

// Retries are driven by tick, with a durable deadline and the original pane.
func (sp *Super) retryRouterLocked(ctx context.Context, turn *routerTurn) {
	next := *turn
	next.Retries++
	next.RetryAt = time.Time{}
	next.LastAt = sp.now()
	if !sp.saveRouterProgressLocked(&next, sp.routerFresh) {
		return
	}
	sp.routerSending = true
	sp.mu.Unlock()
	err := sp.s.herdr.Prompt(ctx, turn.Pane, routerRetryMark+" on an API error. Carry on with what you were doing; the events you had are still yours to handle.")
	sp.mu.Lock()
	sp.routerSending = false
	if err != nil {
		log.Printf("router retry: %v", err)
	}
}
