package duomu

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
)

// workerHardQuotaZh matches Chinese hard-quota exhaustion phrasing. It is
// spliced into the deterministic quota regexes below so such responses
// classify as non-retryable exhaustion instead of generic rate limits.
const workerHardQuotaZh = `(?:额度|用量|配额)(?:已|已经)?(?:用完|用尽|耗尽|超限|封顶|满)|(?:已达到|已达|超出|超过|突破|用满|用尽|用完)(?:了)?[^，。；！\n]{0,24}上限|(?:额度|用量|配额)(?:已|已经)?(?:达到|达|超出|超过|突破|用满|用尽|用完)(?:了)?上限|(?:额度|用量|配额)上限(?:已|已经)?(?:达到|超出|超过|用尽|用完|封顶)`

var (
	// workerHardQuotaNegZhRe vetoes an otherwise matching Chinese limit phrase
	// when it sits behind a negation or a neutral verb ("没有超过用量上限"),
	// while workerHardQuotaExplicitZhRe keeps explicit exhaustion authoritative.
	workerHardQuotaNegZhRe      = regexp.MustCompile(`(?:未|没有|没|尚未|还没|并非|不是|不|别|无需|不必|接近|查询|查看|了解|咨询|关于)[^。；！\n]{0,12}(?:额度|用量|配额)?[^。；！\n]{0,6}上限`)
	workerHardQuotaExplicitZhRe = regexp.MustCompile(`(?:额度|用量|配额)(?:已|已经)?(?:用完|用尽|耗尽|超限|封顶|满|不足)`)

	// strongQuotaExhaustedRe matches unambiguous deterministic quota, usage
	// window, billing, or credit exhaustion that short backoff can never fix.
	strongQuotaExhaustedRe = regexp.MustCompile(`(?i)(?:quota\s+(?:reached|exceeded|exhausted|limit)|exceeded\s+(?:your|the)(?:\s+\w+){0,2}\s+quota|\binsufficient[_\s-]+quota\b|usage\s+limit|spending\s+limit|billing\s+limit|(?:daily|weekly|monthly|5[\s-]*hour)\s+limit|free\s+trial(?:\s+(?:ended|expired|limit|quota))?|(?:rate\s*/\s*usage|plan|account|model|third[\s-]*party)\s+(?:quota|limit)\s+(?:reached|exceeded|exhausted)|(?:you'?ve\s+|you\s+have\s+)?(?:hit|reached)\s+your(?:\s+\w+){0,2}\s+limit|(?:ai\s+)?credits?\s+balance(?:\s+is)?\s+too\s+low|\b(?:ai\s+)?credits?\s+balance\b|insufficient\s+(?:balance|credits?)|out\s+of\s+(?:ai\s+)?credits?|\bresets?\s+in\s+\d+\s*(?:d|days?|h|hrs?|hours?|m|mins?|minutes?)\b|` + workerHardQuotaZh + `|额度已?(?:用完|耗尽|满|不足|达到上限)|配额(?:不足|已?用完|已?耗尽|已?满)|余额不足|积分不足)`)

	// workerCLIRetryLoopRe matches an explicit CLI retry banner ("Retrying…",
	// "attempt 2/10", "retry in 30s", "正在重试"), not the bare word "retry"
	// that appears in code, diffs, docs, and task output. The Chinese branch
	// only accepts CLI status shapes: an explicit fraction, an ordinal banner,
	// or a status word. Bare past-tense narration such as "重试 12 次后转
	// dead" (a report describing another system's history) must not match.
	workerCLIRetryLoopRe = regexp.MustCompile(`(?i)(?:\bretrying\b|\bretry(?:ing)?\s+(?:in|after|attempt)\b|\bretry\s+\d+\s*(?:/|of)\s*\d+\b|\battempt\s+\d+\s*(?:/|of)\s*\d+\b|\bretry\s+in\s+\d+\s*(?:s|sec|seconds?|m|min|minutes?)\b|重试\s*\d+\s*[/／]\s*\d+|重试\s*\d+\s*次\s*[（(]\s*共\s*\d+\s*次\s*[）)]|第\s*\d+\s*次重试|正在重试|自动重试|重试中)`)

	// hardQuotaMarkdownProseRe flags Markdown authoring syntax a raw CLI
	// diagnostic never carries. A quota phrase inside such a line is the
	// worker's own report prose rather than its terminal error.
	hardQuotaMarkdownProseRe = regexp.MustCompile(`\*\*|^#{1,6}[ \t]`)

	// hardQuotaErrorPrefixRe matches the leading wording of a genuine CLI
	// diagnostic row. Seeing one closes the current assistant reply block, so
	// the rows after it are scanned as terminal output instead of report prose.
	hardQuotaErrorPrefixRe = regexp.MustCompile(`(?i)^(?:api\s*error\b|error\s*[:：]|错误\s*[:：]|请求失败|request\s+failed\b|send\s+message\s+error|stream\s+error\s*[:：]|unexpected\s+status\b|too\s+many\s+requests\b|rate\s*limit(?:ed)?\b|http(?:/\d(?:\.\d)?)?\s+(?:401|403|407|429)\b|(?:401|403|407|429)\b)`)

	// Authentication can also arrive as a gateway, log, or credential diagnostic.
	hardQuotaLogPrefixRe   = regexp.MustCompile(`(?i)^\[(?:error|warn(?:ing)?)\]`)
	hardQuotaAuthPrefixRe  = regexp.MustCompile(`(?i)^(?:\[gateway\]\s+(?:returned|rejected)\b|(?:(?:upstream\s+)?(?:gateway|proxy)|upstream)\s+(?:returned|rejected)\b|request\s+rejected\b|(?:http(?:/\d(?:\.\d)?)?(?:\s+error)?|status(?:\s+code)?|error(?:\s+code)?|code)[\s:=]+|\{\s*(?:"(?:error|status|code)"\s*:|"type"\s*:\s*"error"))`)
	hardQuotaAuthMessageRe = regexp.MustCompile("^" + convAuthOnlyErrRe.String())

	// hardQuotaDecorationCutset strips terminal glyphs and the emoji
	// variation selector before testing whether a row starts with an error
	// prefix.
	hardQuotaDecorationCutset = " \t\r\n⎿⏺●•✗✘⚠■│∷>❯️"

	// workerHardQuotaContextRe requires explicit error context near the
	// hard-quota phrase so ordinary prose about quotas is not read as a CLI
	// terminal error.
	workerHardQuotaContextRe = regexp.MustCompile(`(?i)(?:429|api\s*error|error\s*[:：]|请求失败|request\s+failed)`)

	// transientRateBurstRe excludes short per-second/per-minute RPM/TPM burst
	// limits, which stay eligible for normal backoff retry.
	transientRateBurstRe = regexp.MustCompile(`(?i)(?:requests?\s+per\s+(?:min(?:ute)?|sec(?:ond)?)|tokens?\s+per\s+(?:min(?:ute)?|sec(?:ond)?)|\b(?:rpm|tpm|qps)\b|try\s+again\s+in\s+\d+\s*s(?:ec(?:ond)?s?)?\b)`)
)

// hardQuotaLineMatches reports whether one line is a deterministic hard-quota
// exhaustion line rather than negation or near-miss prose.
func hardQuotaLineMatches(s string) bool {
	if !strongQuotaExhaustedRe.MatchString(s) {
		return false
	}
	if workerHardQuotaNegZhRe.MatchString(s) && !workerHardQuotaExplicitZhRe.MatchString(s) {
		return false
	}
	return true
}

// workerTaskEchoLine reports whether a screen line is just the worker's own
// task brief echoed back by the CLI (possibly with a "任务：" style prefix), so
// a brief that mentions quota terms never aborts its own worker.
func workerTaskEchoLine(line, task string) bool {
	line = strings.TrimSpace(line)
	task = strings.TrimSpace(task)
	if line == "" || task == "" || len([]rune(line)) < 8 {
		return false
	}
	lowerLine, lowerTask := strings.ToLower(line), strings.ToLower(task)
	return strings.Contains(lowerTask, lowerLine) || strings.Contains(lowerLine, lowerTask)
}

// isHardQuotaCodeLine rejects diff/JSON/object lines that can never be a CLI
// quota diagnostic.
func isHardQuotaCodeLine(line string) bool {
	switch {
	case strings.HasPrefix(line, "@@"),
		strings.HasPrefix(line, "+++"),
		strings.HasPrefix(line, "---"),
		strings.HasPrefix(line, "{"), strings.HasPrefix(line, "}"),
		strings.HasPrefix(line, "["), strings.HasPrefix(line, "]"):
		return true
	}
	return false
}

// isHardQuotaDetectorLine rejects the detector's own source and test fixtures
// when a worker's task is this very feature.
func isHardQuotaDetectorLine(line string) bool {
	return strings.Contains(line, "detectWorkerHardQuotaScreen") ||
		strings.Contains(line, "hardQuotaLineMatches") ||
		strings.Contains(line, "workerHardQuota")
}

// isHardQuotaStatusBoundary reports whether a row is a genuine CLI diagnostic
// or TUI status line rather than a continuation of the assistant's Markdown
// reply. Such a row closes the current reply block. A warning glyph followed by
// Markdown authoring (for example "⚠️ **巡检报告**") is report prose, not a
// boundary.
func isHardQuotaStatusBoundary(line, nextRaw string) bool {
	t := strings.TrimLeft(line, hardQuotaDecorationCutset)
	if t == "" {
		return false
	}
	if brailleSpinnerRe.MatchString(t) {
		return true // braille spinner frames used by the Antigravity/Codex TUI
	}
	if hardQuotaLogPrefixRe.MatchString(t) {
		// An indented detail row can carry the authentication status.
		return isConvAuthError(t) || (strings.TrimLeft(nextRaw, " \t") != nextRaw && isConvAuthError(nextRaw))
	}
	return hardQuotaErrorPrefixRe.MatchString(t) || hardQuotaAuthMessageRe.MatchString(t) ||
		(hardQuotaAuthPrefixRe.MatchString(t) && isConvAuthError(t))
}

type hardQuotaLine struct {
	raw     string
	line    string
	isTool  bool
	isReply bool
}

// detectWorkerHardQuotaScreen scans the bottom active tail of a terminal screen
// for a deterministic hard-quota exhaustion error while the CLI is stuck in its
// own retry loop. It returns the matched error line. Transient per-minute RPM
// bursts are left to the normal backoff path.
//
// To avoid killing a live worker whose screen merely contains code, diffs,
// detector source, or its own brief, it only inspects the tail after the last
// normal assistant reply, drops tool output and code/diff lines, and requires a
// CLI retry banner plus explicit error context in the same bottom window.
func detectWorkerHardQuotaScreen(screen, task string) (string, bool) {
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	infos := make([]hardQuotaLine, 0, len(rawLines))
	inTool := false
	inReply := false
	lastReply := 0
	for i, raw := range rawLines {
		trimmedRight := strings.TrimRight(raw, " \t\r")
		line := strings.TrimSpace(trimmedRight)
		topLevel := trimmedRight == line
		if topLevel && line != "" {
			if routerToolStart.MatchString(line) {
				inTool = true
				inReply = false
			} else {
				inTool = false
			}
		}
		// Only the first row of an assistant reply carries the bullet glyph;
		// wrapped rows and later Markdown paragraphs are continuation prose.
		marker := line != "" && !inTool && isAssistantOutputLine(line) && !workerStopRe.MatchString(line)
		if marker {
			lastReply = len(infos) + 1
			inReply = true
		}
		isReplyContinuation := false
		if line != "" && !inTool && !marker && inReply {
			var nextRaw string
			if i+1 < len(rawLines) {
				nextRaw = rawLines[i+1]
			}
			// Only a diagnostic or retry banner can end the assistant reply.
			if !hardQuotaMarkdownProseRe.MatchString(line) &&
				(isHardQuotaStatusBoundary(line, nextRaw) || workerCLIRetryLoopRe.MatchString(line)) {
				inReply = false
			} else {
				isReplyContinuation = true
			}
		}
		infos = append(infos, hardQuotaLine{raw: trimmedRight, line: line, isTool: inTool, isReply: isReplyContinuation})
	}
	// Keep only non-empty lines after the last reply: counting blank rows and
	// status-bar decoration toward the tail window could push the quota line
	// out when the terminal has a lot of vertical whitespace.
	tail := make([]hardQuotaLine, 0, len(infos)-lastReply)
	for _, info := range infos[lastReply:] {
		if info.line != "" {
			tail = append(tail, info)
		}
	}
	if len(tail) == 0 {
		return "", false
	}
	filterDiagnosticLines := func(rows []hardQuotaLine, dropCode bool) []hardQuotaLine {
		out := make([]hardQuotaLine, 0, len(rows))
		for _, info := range rows {
			t := strings.Trim(info.line, "⎿⏺●•✗✘⚠■│∷>❯ ")
			if t == "" {
				continue
			}
			if info.isTool || info.isReply || isHardQuotaDetectorLine(t) ||
				hardQuotaMarkdownProseRe.MatchString(t) || workerTaskEchoLine(t, task) {
				continue
			}
			if dropCode {
				if isHardQuotaCodeLine(t) {
					continue
				}
			} else if strings.HasPrefix(t, "@@") || strings.HasPrefix(t, "+++") || strings.HasPrefix(t, "---") {
				continue
			}
			info.line = t
			out = append(out, info)
		}
		return out
	}
	// Scan the full recent post-reply diagnostic block (up to 32 non-empty rows)
	// for explicit auth errors (401/403/407 or login/permission failure) before
	// classifying hard quota. Keep bracketed/JSON error log lines here so
	// "[gateway] returned HTTP 403" or non-leading "gateway returned HTTP 401"
	// always vetoes automatic failover.
	authTail := tail
	if len(authTail) > 32 {
		authTail = authTail[len(authTail)-32:]
	}
	if authFiltered := filterDiagnosticLines(authTail, false); len(authFiltered) > 0 {
		authLines := make([]string, 0, len(authFiltered))
		for _, info := range authFiltered {
			authLines = append(authLines, info.line)
		}
		if isConvAuthError(strings.Join(authLines, "\n")) {
			return "", false
		}
	}

	if len(tail) > 16 {
		tail = tail[len(tail)-16:]
	}
	filtered := filterDiagnosticLines(tail, true)
	for i, info := range filtered {
		line := info.line
		if !hardQuotaLineMatches(line) {
			continue
		}
		lo, hi := i-2, i+2
		if lo < 0 {
			lo = 0
		}
		if hi >= len(filtered) {
			hi = len(filtered) - 1
		}
		parts := make([]string, 0, hi-lo+1)
		for _, w := range filtered[lo : hi+1] {
			parts = append(parts, w.line)
		}
		window := strings.Join(parts, "\n")
		// The retry banner must sit in the same bottom window as the quota
		// line, and transient burst limits must not be treated as hard quota.
		if !workerCLIRetryLoopRe.MatchString(window) {
			continue
		}
		if transientRateBurstRe.MatchString(window) || !workerHardQuotaContextRe.MatchString(window) || isConvAuthError(window) {
			continue
		}
		return clip(line, 200), true
	}
	return "", false
}

// formatWorkerHardQuotaTrigger builds the router-facing terminal error for a
// worker aborted on hard quota exhaustion: the CLI's own retries can never
// succeed, so the job must move to another engine.
func formatWorkerHardQuotaTrigger(workerName, kind, msg string) string {
	return fmt.Sprintf(
		"worker %s stopped on a hard quota-exhausted 429 from its agent (kind=%s; retrying can never succeed):\n%s\n"+
			"Hand the job to another available engine right away (spawn a fresh worker with this brief and what this one got done) and tell the human in one line that %s has run out of quota.",
		workerName, kind, clip(msg, 400), workerName)
}

const (
	// workerHardQuotaCloseBudget bounds the whole abort: interrupt, tail
	// capture and pane teardown.
	workerHardQuotaCloseBudget = 5 * time.Second
	// workerHardQuotaTailTimeout caps the diagnostic tail read on its own so a
	// hung terminal cannot spend the whole abort budget on the tail and leave
	// no time to close the pane.
	workerHardQuotaTailTimeout = 2 * time.Second
)

// failWorkerHardQuota terminates a worker pane stuck retrying a hard
// quota-exhausted 429 so it never spends minutes in a futile CLI retry loop
// while looking "working". It marks a terminal, non-retryable error, interrupts
// and closes the pane, and hands the Router a trigger to switch engines.
func (sp *Super) failWorkerHardQuota(ctx context.Context, w *Worker, msg string) {
	if sp == nil || w == nil {
		return
	}
	sp.mu.Lock()
	// A worker already being stopped by an explicit user/Router action owns
	// its own teardown; the hard-quota path must not race that cleanup.
	if cur := sp.st.Workers[w.Name]; cur != w || w.Stopped || w.stopping || w.Ended {
		sp.mu.Unlock()
		return
	}
	createdAt, pane, workspace, kind, name, thread := w.CreatedAt, w.PaneID, w.WorkspaceID, w.Kind, w.Name, w.Thread
	machine, session, instance := w.Machine, w.Session, w.InstanceID
	convKey, convTrigger, ownerSession := w.Conv, w.ConvTrigger, w.OwnerSession
	var turn convTurnBinding
	unstarted := false
	var request *Trigger
	if convTrigger != "" {
		var err error
		request, err = sp.deliveryTriggerLocked(convTrigger)
		if err != nil {
			log.Printf("worker %s: read request %s after hard quota: %v", name, convTrigger, err)
		}
		if bound, ok := sp.bindConvTurnLocked(w, request); ok {
			turn = bound
			sp.mu.Unlock()
			proof := sp.proveConvTurn(ctx, turn)
			unstarted = proof.failedBeforeWork()
			sp.mu.Lock()
			if proof.Outcome == turnOutcomeComplete {
				sp.mu.Unlock()
				return // it has answered: settlement sends that
			}
			if w.Stopped || w.stopping || w.Ended || !sp.convTurnCurrentLocked(turn) {
				sp.mu.Unlock()
				return // the message was about a turn that is over
			}
		}
	}
	delete(sp.authWallPending, name)
	delete(sp.lastScreen, name)
	errMsg := "额度已耗尽：" + clip(msg, 200)
	if convKey != "" {
		// Dedicated conversation workers MUST confirm the old session/pane/workspace
		// is stopped before requeuing any fallback, so two sessions never run in
		// parallel when teardown fails, times out, or the machine is offline.
		w.stopping = true
		snapshot := *w
		sp.mu.Unlock()

		var (
			tailText  string
			tailLines int
			stopErr   error
		)
		targetPane := pane
		if targetPane == "" && workspace != "" {
			targetPane = joinRootPane(workspace)
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), workerHardQuotaCloseBudget)
		switch {
		case workspace != "" && targetPane == "":
			stopErr = fmt.Errorf("cannot resolve pane for workspace %q", workspace)
		case targetPane != "":
			if sp.s == nil || sp.s.herdr == nil {
				stopErr = fmt.Errorf("herdr unavailable")
			} else if _, merr := sp.s.herdr.machine(machine); merr != nil {
				stopErr = fmt.Errorf("machine %s offline: %w", machine, merr)
			} else if sp.workerMatchesGeneration(name, w, createdAt) {
				tailTimeout := workerHardQuotaTailTimeout
				if sp.hardQuotaTailTimeout > 0 {
					tailTimeout = sp.hardQuotaTailTimeout
				}
				tailCtx, tailCancel := context.WithTimeout(closeCtx, tailTimeout)
				captured, capturedLines, tailErr := sp.s.captureTerminalTail(tailCtx, targetPane)
				tailCancel()
				if tailErr != nil {
					log.Printf("worker %s: capture terminal tail after hard quota: %v", name, tailErr)
				} else {
					tailText, tailLines = captured, capturedLines
				}
				// In the worker's workspace, the check below decides which panes
				// are its own before touching any.
				if pane != "" && workspaceOfPane(pane) != workspace {
					closable, err := sp.s.paneClosableFor(closeCtx, snapshot, pane, workspace == "")
					if err == nil && closable && sp.workerMatchesGeneration(name, w, createdAt) {
						err = sp.s.interruptAndClosePane(closeCtx, snapshot, pane)
					}
					if err != nil {
						log.Printf("worker %s: close pane after hard quota: %v", name, err)
						stopErr = err
					}
				}
				if stopErr == nil && workspace != "" && sp.workerMatchesGeneration(name, w, createdAt) {
					if werr := sp.s.closeRemainingWorkspacePanes(closeCtx, snapshot); werr != nil {
						log.Printf("worker %s: close workspace %s panes after hard quota: %v", name, workspace, werr)
						stopErr = werr
					}
				}
			}
		case machine != "" && sp.s != nil && sp.s.herdr != nil:
			if _, merr := sp.s.herdr.machine(machine); merr != nil {
				stopErr = fmt.Errorf("machine %s offline: %w", machine, merr)
			}
		}
		cancel()
		answer := ""
		if stopErr == nil && turn.w != nil {
			var last turnProof
			last, answer = sp.readStoppedConvTurn(ctx, turn, snapshot)
			unstarted = unstarted && last.failedBeforeWork()
		}

		sp.mu.Lock()
		w.stopping = false
		if _, ok := sp.workerMatchesGenerationLocked(name, w, createdAt); !ok || w.Stopped {
			sp.mu.Unlock()
			return
		}
		_, convID, _ := channelOf(thread)
		if convID == "" {
			convID = convKey
		}
		topic := topicOf(thread)
		if stopErr != nil {
			// Old session could not be confirmed stopped: keep it alive and
			// linked, record quota cooldown, do NOT requeue, and hand to human.
			w.Status = "error"
			w.RuntimeError = true
			w.LastError = errMsg
			w.Note = errMsg
			sp.recordDispatchQuotaCooldownLocked(workerTargetRef(w), msg)
			sp.notifyConvOldSessionStillRunningLocked(w, convID, convTrigger)
			sp.changed()
			sp.mu.Unlock()
			return
		}

		w.Status = "error"
		w.markEnded(sp.now())
		w.RuntimeError = true
		w.LastError = errMsg
		w.Note = errMsg
		w.PaneID, w.WorkspaceID = "", ""
		w.Stopped, w.StopReason = true, workerStopReasonRetry
		w.BotAgentRetiring = false
		var otherLive []*Worker
		if sp.s != nil && sp.s.ext != nil {
			if c, ok := sp.s.ext.store.conv(convID); ok {
				for _, lw := range sp.convLiveWorkersForRetryLocked(c, topic, ownerSession) {
					if lw != w {
						otherLive = append(otherLive, lw)
					}
				}
			}
		}
		var fallbackActivity *ActivityLogInput
		switched := false
		if answer != "" && !sp.convTurnCurrentLocked(turn) {
			answer = ""
		}
		switch {
		case answer != "":
			sp.recordDispatchQuotaCooldownLocked(workerTargetRef(w), msg)
			w.LastFailedTrigger = convTrigger
			defer sp.convAnsweringLocked(convTrigger)()
		case len(otherLive) > 0:
			sp.recordDispatchQuotaCooldownLocked(workerTargetRef(w), msg)
			sp.notifyConvOldSessionStillRunningLocked(otherLive[0], convID, convTrigger)
		case !unstarted, !sp.convTurnCurrentLocked(turn):
			sp.recordDispatchQuotaCooldownLocked(workerTargetRef(w), msg)
		default:
			fallbackActivity, switched = sp.tryAutoFallbackConvHardQuotaLocked(w, convTrigger, msg)
		}
		terminal := !switched && answer == "" && len(otherLive) == 0
		if terminal {
			w.LastFailedTrigger = convTrigger
			sp.failWorkerConvTurnLocked(w, "专属助手额度已耗尽，请在 Duomu 查看会话")
			label := convKey
			if sp.s != nil && sp.s.ext != nil {
				label = sp.s.ext.convLabel(convKey)
			}
			sp.notifyConvErrorLocked(w, convTrigger, fmt.Sprintf("专属助手 %s（%s）额度已耗尽，未发回外部会话：%s", w.Name, label, clip(msg, 200)))
		}
		sp.changed()
		sp.mu.Unlock()
		if terminal {
			sp.notifyLarkQuota(w, &snapshot)
		}
		sp.recordWorkerStopActivity(fallbackActivity)
		if answer != "" {
			queued := sp.sendConvAnswer(ctx, w, &snapshot, request, answer)
			sp.clearConvTriggerWithCleanup(w, convTrigger, !queued)
		}
		if tailText != "" && sp.s != nil {
			if key, ok := terminalTailKey(machine, kind, session); ok {
				if err := sp.s.saveTerminalTail(key, tailText, terminalTailReasonStopped, tailLines, sp.now()); err != nil {
					log.Printf("worker %s: save terminal tail after hard quota: %v", name, err)
				}
			}
		}
		return
	}

	w.Status = "error"
	w.markEnded(sp.now())
	w.RuntimeError = true
	w.LastError = errMsg
	w.Note = errMsg
	sp.recordDispatchQuotaCooldownLocked(workerTargetRef(w), msg)
	// A dedicated document worker must settle its pending extension turn so
	// the external conversation is not left waiting forever.
	sp.failWorkerDocTurnLocked(w, "专属助手额度已耗尽，请在 Duomu 查看会话")
	sp.ingestWorkerEventLocked(thread, name, formatWorkerHardQuotaTrigger(name, kind, msg), name+" 的额度已耗尽，已停止，请换一个引擎继续", "error")
	sp.changed()
	sp.mu.Unlock()

	if sp.s == nil || sp.s.herdr == nil || pane == "" {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), workerHardQuotaCloseBudget)
	defer cancel()
	if !sp.workerMatchesGeneration(name, w, createdAt) {
		return
	}
	// The quota retry loop is the diagnostic worth keeping: capture it before
	// the pane goes away. The read gets its own slice of the budget so a stalled
	// herdr cannot consume the time the pane close needs. Best effort, the
	// abort must still go through.
	tailTimeout := workerHardQuotaTailTimeout
	if sp.hardQuotaTailTimeout > 0 {
		tailTimeout = sp.hardQuotaTailTimeout
	}
	tailCtx, tailCancel := context.WithTimeout(closeCtx, tailTimeout)
	tailText, tailLines, tailErr := sp.s.captureTerminalTail(tailCtx, pane)
	tailCancel()
	if tailErr != nil {
		log.Printf("worker %s: capture terminal tail after hard quota: %v", name, tailErr)
		tailText, tailLines = "", 0
	}
	// Interrupt the CLI's own retry loop before tearing the pane down.
	_ = sp.s.herdr.SendKeys(closeCtx, pane, "esc")
	if !sp.workerMatchesGeneration(name, w, createdAt) {
		return
	}
	if err := sp.s.herdr.closeWorkerPane(closeCtx, pane, name, instance); err != nil {
		log.Printf("worker %s: close pane after hard quota: %v", name, err)
		return
	}
	if tailText != "" {
		if key, ok := terminalTailKey(machine, kind, session); ok {
			if err := sp.s.saveTerminalTail(key, tailText, terminalTailReasonStopped, tailLines, sp.now()); err != nil {
				log.Printf("worker %s: save terminal tail after hard quota: %v", name, err)
			}
		}
	}
}
