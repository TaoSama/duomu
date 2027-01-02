package duomu

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

// Prompt submits text to an agent, then reads the agent back until it shows
// the message was taken: herdr accepting a prompt only means the keys went
// out, and an agent can drop them (Enter landing before the paste is read,
// a screen that was not taking input yet). The agent's own log says so first
// (see prompt_log.go); its screen settles what the log can't. Text still in
// the input box gets another Enter; text that never arrived is sent again,
// but only when the agent was idle and nothing on its screen or in its state
// moved, so a message that did go in is never sent twice. What stays
// unconfirmed comes back as a "prompt_unconfirmed" error.
func (h *Herdr) Prompt(ctx context.Context, target, text string) error {
	return h.prompt(ctx, target, text, "", nil)
}

func (h *Herdr) prompt(ctx context.Context, target, text, eventProbe string, receipt *deliveryReceipt) error {
	return h.promptWithLog(ctx, target, text, eventProbe, receipt, nil)
}

func (h *Herdr) promptEvent(ctx context.Context, target, text, eventProbe string) error {
	return h.promptWithMode(ctx, target, text, eventProbe, nil, nil, true)
}

func (h *Herdr) promptWithLog(ctx context.Context, target, text, eventProbe string, receipt *deliveryReceipt, checkLog func(context.Context) bool) error {
	return h.promptWithMode(ctx, target, text, eventProbe, receipt, checkLog, false)
}

func (h *Herdr) promptWithMode(ctx context.Context, target, text, eventProbe string, receipt *deliveryReceipt, checkLog func(context.Context) bool, strictEvent bool) error {
	pane := target
	if !strings.Contains(pane, ":") {
		pane = h.paneOfName(ctx, target)
	}
	ctx = forAgent(ctx, pane)
	var mark promptMark
	if checkLog == nil {
		mark = h.logMark(ctx, pane)
	}
	escLeft := codexPanelDismissMaxEsc
	var before promptLook
	var screen string
	var seen bool
	var probe string
	err := func() error {
		before, screen, seen = h.lookPrompt(ctx, pane, "")
		if seen && externalKinds[before.kind] == "codex" && pane != "" {
			release, waited, lockErr := h.lockCodexPane(ctx, pane)
			if lockErr != nil {
				return lockErr
			}
			defer release()
			if waited {
				before, screen, seen = h.lookPrompt(ctx, pane, "")
			}
			if seen && externalKinds[before.kind] == "codex" {
				var guardErr error
				before, screen, _, guardErr = h.guardCodexScreen(ctx, pane, before, screen, &escLeft, true, true)
				if guardErr != nil {
					return guardErr
				}
			}
		}
		if screenAsks(screen) || (!seen && pane != "" && h.ScreenAsks(ctx, pane)) {
			return &HerdrError{Code: "agent_blocked", Message: "agent is showing a question"}
		}
		probe = promptProbe(text, screen)
		if eventProbe != "" {
			probe = eventProbe
		}
		before = before.with(screen, probe)
		if receipt != nil && receipt.Baseline != nil && receipt.Baseline.Seen > before.seen {
			before.seen = receipt.Baseline.Seen
		}
		return h.submitWithGuard(ctx, target, pane, text, probe, &escLeft)
	}()
	var he *HerdrError
	if receipt != nil && err == nil {
		receipt.Submitted = receiptTime()
	}
	if errors.As(err, &he) || (!seen && receipt == nil && !strictEvent) {
		return err // refused, so nothing was typed; or nothing to read back
	}
	if err != nil {
		if tr := promptTrackerFrom(ctx); tr != nil && !tr.wrote.Load() {
			return err // failed before any write RPC bytes left this process
		}
	}
	if receipt != nil {
		return h.awaitReceiptWithLog(ctx, pane, probe, before, mark, seen, receipt, checkLog)
	}
	if !seen {
		v, _ := h.awaitPromptFor(ctx, pane, probe, before, &mark, false, true)
		if v == promptIn {
			return nil
		}
		if err != nil {
			return err
		}
		return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
	}
	// A transport error may still have typed the text. Read back before retrying.
	resent := false
	for tries := 1; ; tries++ {
		if isPaneChanged(err) {
			return err // a checked Enter or resend found someone else in the pane
		}
		v, now := h.awaitPromptFor(ctx, pane, probe, before, &mark, true, strictEvent)
		if promptTrackerFrom(ctx) != nil && v == promptUnknown && (err != nil || ctx.Err() != nil) {
			if err != nil {
				return err
			}
			return ctx.Err()
		}
		more := tries < promptTries && ctx.Err() == nil
		switch {
		case v == promptRejected:
			return &HerdrError{Code: promptRejectedCode, Message: now.sendError}
		case v == promptIn, !strictEvent && v == promptUnknown && err == nil:
			return nil
		case more && v == promptTyped && now.probeTyped && !before.probeTyped &&
			(eventProbe != "" || !strings.HasPrefix(probe, "[collie] ")):
			if externalKinds[before.kind] == "codex" || externalKinds[now.kind] == "codex" {
				release, _, lockErr := h.lockCodexPane(ctx, pane)
				if lockErr != nil {
					return lockErr
				}
				fresh, _, ok, _, guardErr := h.readGuardedCodexLocked(ctx, pane, probe, &escLeft, false, false)
				if guardErr != nil {
					release()
					if isCodexPanelBlockedErr(guardErr) || ctx.Err() != nil {
						return guardErr
					}
					return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
				}
				if !ok || fresh.status == "blocked" {
					release()
					return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
				}
				switch judgePromptFor(before, fresh, strictEvent) {
				case promptRejected:
					release()
					return &HerdrError{Code: promptRejectedCode, Message: fresh.sendError}
				case promptIn:
					release()
					return nil
				case promptTyped:
					if fresh.probeTyped && !before.probeTyped {
						err = h.SendKeys(ctx, pane, "enter")
						release()
						continue
					}
				}
				release()
				return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
			}
			fresh, freshScreen, ok := h.lookPrompt(ctx, pane, probe)
			if !ok || fresh.status == "blocked" || screenAsks(freshScreen) {
				return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
			}
			switch judgePromptFor(before, fresh, strictEvent) {
			case promptRejected:
				return &HerdrError{Code: promptRejectedCode, Message: fresh.sendError}
			case promptIn:
				return nil
			case promptTyped:
				if fresh.probeTyped && !before.probeTyped {
					err = h.SendKeys(ctx, pane, "enter")
					continue
				}
			}
			return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
		case v == promptMissing && err != nil:
			return err
		case more && v == promptMissing && !resent &&
			(now.status == "idle" || now.status == "done" || (externalKinds[now.kind] == "codex" && now.status == "blocked")):
			if externalKinds[before.kind] == "codex" || externalKinds[now.kind] == "codex" {
				release, _, lockErr := h.lockCodexPane(ctx, pane)
				if lockErr != nil {
					return lockErr
				}
				fresh, _, ok, dismissed, guardErr := h.readGuardedCodexLocked(ctx, pane, probe, &escLeft, true, true)
				if guardErr != nil {
					release()
					if isCodexPanelBlockedErr(guardErr) || ctx.Err() != nil {
						return guardErr
					}
					return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
				}
				if !ok {
					release()
					return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
				}
				// Re-check transcript log, screen, and queue with the original
				// probe after closing any covering panel so an already-taken
				// first submit is never pasted twice.
				if h.logged != nil {
					logProbe := probe
					if eventLogProbe("\n" + probe) {
						logProbe = "\n" + probe
					}
					if found, _ := h.inLog(ctx, pane, logProbe, &mark); found {
						release()
						return nil
					}
				}
				switch judgePromptFor(before, fresh, strictEvent) {
				case promptRejected:
					release()
					return &HerdrError{Code: promptRejectedCode, Message: fresh.sendError}
				case promptIn:
					release()
					return nil
				case promptTyped, promptUnknown:
					release()
					return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
				}
				if dismissed ||
					(fresh.status != "idle" && fresh.status != "done") ||
					fresh.seen > before.seen || fresh.queued > before.queued ||
					fresh.typed > before.typed || fresh.queuedTotal > before.queuedTotal {
					release()
					return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
				}
				err, resent = h.pasteCodexLocked(ctx, pane, text, probe, fresh), true
				release()
				if isCodexPanelBlockedErr(err) {
					return err
				}
			} else if !h.ScreenAsks(ctx, pane) {
				err, resent = h.paste(ctx, pane, text), true
			} else {
				return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
			}
		default:
			return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
		}
	}
}

func (h *Herdr) awaitReceipt(parentCtx context.Context, pane, probe string, before promptLook, mark promptMark, baseline bool, r *deliveryReceipt) error {
	return h.awaitReceiptWithLog(parentCtx, pane, probe, before, mark, baseline, r, nil)
}

func (h *Herdr) awaitReceiptWithLog(parentCtx context.Context, pane, probe string, before promptLook, mark promptMark, baseline bool, r *deliveryReceipt, checkLog func(context.Context) bool) error {
	ctx, cancel := context.WithTimeout(parentCtx, promptConfirmWait)
	defer cancel()
	v := promptUnknown
	echo := false
	var lastNow promptLook
	var nextLog time.Time
	if checkLog == nil && !mark.ok {
		mark.size = -promptLogTail
		nextLog = time.Now().Add(promptMissingLogPoll)
	}
	nextEnter := time.Now().Add(promptConfirmWait / 2)
	for enters := 0; sleepCtx(ctx, promptPoll) == nil; {
		switch {
		case checkLog != nil:
			if checkLog(ctx) {
				r.Confirmed = receiptTime()
				return nil
			}
		case h.logged != nil && !time.Now().Before(nextLog):
			found, ok := h.inLog(ctx, pane, "\n"+probe, &mark)
			if found {
				if baseline && len(queueSendKeys(before.kind)) > 0 && (before.status == "working" || before.queuedTotal > 0) {
					if err := h.flushQueuedPrompt(parentCtx, pane, probe, before); err != nil {
						return err
					}
				}
				r.Confirmed = receiptTime()
				return nil
			}
			if !ok {
				nextLog = time.Now().Add(promptMissingLogPoll)
			}
		}
		if !baseline {
			continue
		}
		now, screen, ok := h.lookPrompt(ctx, pane, probe)
		if !ok {
			continue
		}
		lastNow = now
		echo = now.typed == 0 && (now.seen > before.seen || now.queued > before.queued)
		switch {
		case now.rejectedAfter(before):
			return &HerdrError{Code: promptRejectedCode, Message: now.sendError}
		case echo && !now.awaitingSendError():
			if now.queued > before.queued {
				if err := h.flushQueuedPrompt(parentCtx, pane, probe, before); err != nil {
					return err
				}
			}
			r.Confirmed = receiptTime()
			return nil
		case now.typed > before.typed || (now.probeTyped && !before.probeTyped):
			v = promptTyped
			// Only press Enter when this delivery's own probe is visibly in
			// the input box; anonymous collapsed pastes stay read-only.
			if now.probeTyped && !before.probeTyped && now.status != "blocked" && !screenAsks(screen) &&
				enters < promptTries-1 && !time.Now().Before(nextEnter) && ctx.Err() == nil {
				// A slow terminal leaves little of the wait: the key has its own.
				enterCtx, cancelEnter := context.WithTimeout(parentCtx, promptConfirmWait)
				var err error
				if externalKinds[before.kind] == "codex" {
					release, _, lockErr := h.lockCodexPane(enterCtx, pane)
					if lockErr != nil {
						cancelEnter()
						return lockErr
					}
					fresh, _, freshOK, _, guardErr := h.readGuardedCodexLocked(enterCtx, pane, probe, nil, false, false)
					if guardErr != nil {
						release()
						cancelEnter()
						if isCodexPanelBlockedErr(guardErr) {
							return guardErr
						}
						continue
					}
					if freshOK && fresh.status != "blocked" && fresh.probeTyped && !before.probeTyped {
						err = h.SendKeys(enterCtx, pane, "enter")
					}
					release()
				} else {
					err = h.SendKeys(enterCtx, pane, "enter")
				}
				cancelEnter()
				if isPaneChanged(err) {
					return err
				} else if err == nil && r.Submitted == nil {
					r.Submitted = receiptTime()
				}
				enters++
				nextEnter = time.Now().Add(promptConfirmWait / 2)
			}
		default:
			v = promptMissing
		}
	}
	if echo {
		if lastNow.queued > before.queued {
			if err := h.flushQueuedPrompt(parentCtx, pane, probe, before); err != nil {
				return err
			}
		}
		r.Confirmed = receiptTime()
		return nil
	}
	return &HerdrError{Code: "prompt_unconfirmed", Message: v.why()}
}

const promptRejectedCode = "prompt_rejected"

// promptConfirmWait: how long one read-back waits for the agent to show it.
var promptConfirmWait = 4 * time.Second

// promptLogWait bounds one look at the agent's log, so a slow node still
// leaves time for its screen.
const promptLogWait = 2 * time.Second

const (
	promptTries          = 3 // reads back; between them another Enter, or one resend
	promptPoll           = 300 * time.Millisecond
	promptMissingLogPoll = 1500 * time.Millisecond
	promptReadLines      = 120
	promptProbeRunes     = 16
)

// promptVerdict is what a pane shows of a message sent to it.
type promptVerdict int

const (
	promptIn       promptVerdict = iota // the agent took it
	promptTyped                         // it sits in the input box: Enter didn't take
	promptMissing                       // no sign of it
	promptUnknown                       // can't tell (mid-turn, or the pane unreadable)
	promptRejected                      // the CLI explicitly failed to start a conversation
)

func (v promptVerdict) why() string {
	switch v {
	case promptTyped:
		return "消息停在输入框里，没有提交"
	case promptMissing:
		return "终端里没看到这条消息"
	}
	return "没能确认终端收到了这条消息"
}

// promptLook is one read of an agent: its state and how often the message's
// first words show on its screen outside the input box.
type promptLook struct {
	kind        string
	status      string
	seq         uint64
	seen        int  // probe occurrences above the input box
	queued      int  // attributable queued prompt occurrences matching probe
	queuedTotal int  // total visible queued prompt items in the agent's queue
	typed       int  // probe and collapsed paste occurrences in the input box
	probeTyped  bool // the probe itself is visible in the input box
	sendErrors  int
	sendError   string
	errorFrame  string
	rejected    bool
}

// lookPrompt reads the agent's state and screen, and finds probe on it.
func (h *Herdr) lookPrompt(ctx context.Context, pane, probe string) (promptLook, string, bool) {
	if pane == "" {
		return promptLook{}, "", false
	}
	var info struct {
		Agent Agent `json:"agent"`
	}
	if h.Call(ctx, "agent.get", map[string]any{"target": pane}, &info) != nil {
		return promptLook{}, "", false
	}
	res, err := h.Read(ctx, pane, "recent", "text", promptReadLines)
	if err != nil {
		return promptLook{}, "", false
	}
	l := promptLook{kind: deref(info.Agent.Agent), status: info.Agent.AgentStatus, seq: info.Agent.StateSeq}
	return l.with(res.Text, probe), res.Text, true
}

// with is l counting probe on screen.
func (l promptLook) with(screen, probe string) promptLook {
	on := screenPrompt(screen, probe, l.kind)
	l.seen, l.queued, l.queuedTotal, l.typed, l.probeTyped = on.seen, on.queued, on.queuedTotal, on.typed, on.probeTyped
	if (l.status == "done" || l.status == "idle" || l.status == "unknown") && screenWorking(l.kind, screen) {
		l.status = "working"
	}
	if externalKinds[l.kind] == "agy" {
		l.sendErrors, l.sendError, l.rejected, l.errorFrame = sendError(screen)
	}
	return l
}

func (l promptLook) awaitingSendError() bool {
	return externalKinds[l.kind] == "agy" && l.queuedTotal == 0 && (l.status == "idle" || l.status == "done")
}

func (l promptLook) rejectedAfter(before promptLook) bool {
	// A long echo can scroll the previous warning out of the read-back.
	// A sequence change alone cannot distinguish an unchanged old warning.
	return l.awaitingSendError() && l.rejected && (l.sendErrors > before.sendErrors ||
		l.seen > before.seen || (l.seq != before.seq && l.errorFrame != before.errorFrame))
}

// promptMark is where the agent's log ends, read before a send; ok is false
// for an agent without one.
type promptMark struct {
	size int64
	ok   bool
}

func (h *Herdr) logMark(ctx context.Context, pane string) promptMark {
	if h.logged == nil || pane == "" {
		return promptMark{}
	}
	ctx, cancel := context.WithTimeout(ctx, promptLogWait)
	defer cancel()
	size, _, ok := h.logged(ctx, pane, "", 0)
	return promptMark{size, ok}
}

// inLog looks for probe past mark, then moves mark up to what it read, less
// enough to still find a probe the log was midway through writing.
func (h *Herdr) inLog(ctx context.Context, pane, probe string, mark *promptMark) (bool, bool) {
	ctx, cancel := context.WithTimeout(ctx, promptLogWait)
	defer cancel()
	size, found, ok := h.logged(ctx, pane, probe, mark.size)
	if ok && !found {
		if !eventLogProbe(probe) {
			size -= int64(len(jsonInner(probe)))
		}
		mark.size = max(mark.size, size)
	}
	return found, ok
}

// awaitPrompt polls the pane for promptConfirmWait, returning as soon as its
// log or its screen shows the message taken.
func (h *Herdr) awaitPrompt(ctx context.Context, pane, probe string, before promptLook, mark promptMark) (promptVerdict, promptLook) {
	return h.awaitPromptFor(ctx, pane, probe, before, &mark, true, eventLogProbe("\n"+probe))
}

func (h *Herdr) awaitPromptFor(ctx context.Context, pane, probe string, before promptLook, mark *promptMark, baseline, strict bool) (promptVerdict, promptLook) {
	v, last := promptUnknown, promptLook{}
	accepted := false
	logProbe := probe
	if eventLogProbe("\n" + probe) {
		logProbe = "\n" + probe
	}
	var nextLog time.Time
	pollLog := h.logged != nil && (mark.ok || strict)
	if pollLog && !mark.ok {
		mark.size = -promptLogTail
		nextLog = time.Now().Add(promptMissingLogPoll)
	}
	for until := time.Now().Add(promptConfirmWait); ; {
		if sleepCtx(ctx, promptPoll) != nil {
			break
		}
		if pollLog && !time.Now().Before(nextLog) {
			found, ok := h.inLog(ctx, pane, logProbe, mark)
			if found {
				if baseline && len(queueSendKeys(before.kind)) > 0 && (before.status == "working" || before.queuedTotal > 0) {
					if err := h.flushQueuedPrompt(ctx, pane, probe, before); err != nil {
						var he *HerdrError
						if errors.As(err, &he) && he.Code == promptRejectedCode {
							last.sendError = he.Message
							return promptRejected, last
						}
					}
				}
				return promptIn, last
			}
			if ok {
				mark.ok = true
			} else {
				nextLog = time.Now().Add(promptMissingLogPoll)
			}
		}
		if !baseline {
			if time.Now().After(until) {
				break
			}
			continue
		}
		if now, _, ok := h.lookPrompt(ctx, pane, probe); ok {
			v, last = judgePromptFor(before, now, strict), now
			accepted = accepted || v == promptIn
			if v == promptRejected {
				return v, last
			}
			if accepted && !now.awaitingSendError() {
				if now.typed == 0 && now.queued > before.queued {
					if err := h.flushQueuedPrompt(ctx, pane, probe, before); err != nil {
						var he *HerdrError
						if errors.As(err, &he) && he.Code == promptRejectedCode {
							last.sendError = he.Message
							return promptRejected, last
						}
					}
				}
				return promptIn, last
			}
		}
		if time.Now().After(until) {
			break
		}
	}
	if accepted {
		if last.typed == 0 && last.queued > before.queued {
			if err := h.flushQueuedPrompt(ctx, pane, probe, before); err != nil {
				var he *HerdrError
				if errors.As(err, &he) && he.Code == promptRejectedCode {
					last.sendError = he.Message
					return promptRejected, last
				}
			}
		}
		return promptIn, last
	}
	return v, last
}

// judgePrompt compares a pane before and after a send. Text still in the
// input box is never taken as submitted even if the agent state changed.
// Otherwise the agent changing state (starting a turn, or one so short it is
// already over: herdr counts each change in state_change_seq) or the words
// appearing once more above the input box mean it took the message. Mid-turn
// the state says nothing and a queued message may be drawn anywhere, so
// missing words there are not taken as a lost message.
func judgePrompt(before, now promptLook) promptVerdict {
	return judgePromptFor(before, now, false)
}

func judgePromptFor(before, now promptLook, strict bool) promptVerdict {
	busyBefore := before.status == "working" || before.queuedTotal > 0
	switch {
	case now.rejectedAfter(before):
		return promptRejected
	case now.status == "blocked" && now.seen <= before.seen && now.queued <= before.queued:
		return promptMissing
	case now.typed > before.typed || (now.probeTyped && !before.probeTyped):
		return promptTyped
	case (!strict || !busyBefore) && (now.seq != before.seq || (now.status != before.status && now.status != "unknown")):
		return promptIn
	case now.seen > before.seen || (now.typed == 0 && now.queued > before.queued):
		return promptIn
	case before.status == "working" || now.status == "working":
		return promptUnknown
	case strict && busyBefore && (now.seq != before.seq || (now.status != before.status && now.status != "unknown")):
		return promptUnknown
	}
	return promptMissing
}

// emptyBoxRe is an empty input box: herdr reads it back without its trailing
// space, as a bare "❯". Missing it took the message's own echo above for the
// box, and a message taken for one left in it.
var emptyBoxRe = regexp.MustCompile(`^\s*(?:[│┃|]\s*)?[❯›>]\s*$`)

func isPromptLine(line string) bool {
	return (promptLineRe.MatchString(line) || emptyBoxRe.MatchString(line)) && !menuLineRe.MatchString(line)
}

// screenPrompt finds the input box and whether it, or the lines above it,
// show probe. Event IDs and collapsed paste badges may wrap onto continuation
// lines inside the active input box.
func screenPrompt(screen, probe, kind string) promptLook {
	in, above := screenInputBox(screen, kind)
	lowIn := strings.ToLower(in)
	l := promptLook{
		typed: strings.Count(lowIn, "[pasted text") + strings.Count(lowIn, "[pasted content"),
	}
	if probe != "" {
		count := strings.Count(in, probe)
		l.typed += count
		l.probeTyped = count > 0
		for _, s := range above {
			if strings.HasPrefix(probe, "#t") && strings.HasSuffix(probe, " · ") {
				line := strings.TrimLeft(s, " \t")
				folded := (kind == "codex" || kind == "claude") && (strings.HasPrefix(line, "› [collie] ") || strings.HasPrefix(line, "❯ [collie] "))
				if strings.HasPrefix(line, probe) || folded && strings.Contains(line, probe) {
					l.seen++
				}
			} else {
				l.seen += strings.Count(s, probe)
			}
		}
	}
	rawQueued := screenQueuedRaw(kind, screen)
	l.queuedTotal = len(rawQueued)
	l.queued = queuedPromptCount(rawQueued, probe)
	if kind != "claude" {
		l.typed = min(l.typed, 1)
	}
	return l
}
