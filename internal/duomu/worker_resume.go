package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// A worker's agent can stop mid-job on an error that isn't the job's: the
// connection dropped, the API was busy, a usage limit ran out. Most of these
// pass. Duomu tells the worker to carry on by itself, so neither the Router
// nor the human has to; only what needs someone (a login, a key, credits),
// or an error that keeps coming back, goes to the Router.

type agentStop int

const (
	stopHandOff agentStop = iota // a login, a key, credits: someone has to act
	stopQuota                    // a usage limit: passes when it resets
	stopBlip                     // the connection or the API: passes in a moment
	stopPayload                  // an oversized request: needs a fresh session
)

const accountVerificationPat = `verification required|verify your account`

const (
	handOffPat      = `please run /login|not logged in|log ?in again|invalid api key|unauthori[sz]ed|authentication|\b40[13]\b|forbidden|token (has )?expired|credit balance|out of credits|` + accountVerificationPat
	payloadPat      = `\b(?:(?:http(?:/\d(?:\.\d)?)?|status(?: code)?|api error)[: ]+413\b|(?:payload|request entity|request body|413 content) too large\b|request body .*exceeds?.*limit\b)`
	quotaReachedPat = `quota\s+reached`
	quotaPat        = `usage limit|limit reached|hit your( \w+)? limit|reached your( \w+)? limit|quota exceeded|` + quotaReachedPat + `|exceeded your( current)? quota|resource.?exhausted|daily limit|rate.?limit(ed)?\b|\b429\b|too many requests|try again (at|in) `
	blipPat         = `api error|overloaded|unexpected status \d{3}|econnreset|econnrefused|etimedout|socket hang up|connection (dropped|reset|refused|closed|error)|stream (error|disconnected)|fetch failed|internal server error|bad gateway|service unavailable|gateway timeout`
)

var (
	agentPayloadRe = regexp.MustCompile(`(?i)(` + payloadPat + `)`)
	quotaReachedRe = regexp.MustCompile(`(?i)` + quotaReachedPat)
	// The Router shares these provider patterns and also recognizes its
	// CLI's generic error prefixes. A worker's "error:" can be task output.
	workerStopRe = regexp.MustCompile(`(?i)(` + handOffPat + `|` + quotaPat + `|` + payloadPat + `|` + blipPat + `)`)
)

// classifyStop sorts specific provider failures before generic API errors,
// reusing the Router's non-retryable classification so deterministic 4xx / 505 /
// region errors hand off immediately instead of retrying.
func classifyStop(line string) agentStop {
	class, kind := classifyRouterFailure(line)
	if kind == stopPayload {
		return stopPayload
	}
	if len(routerRetrySchedule(class)) == 0 {
		return stopHandOff
	}
	return kind
}

// cliRetriesSpentRe is the agent CLI giving up after its own retries.
var cliRetriesSpentRe = regexp.MustCompile(`(?i)\bexceeded retry limit\b`)

// rateLimitSpent reports a rate limit the CLI already retried as often as it
// may: telling the same session to carry on only repeats it.
func rateLimitSpent(msg string) bool {
	return cliRetriesSpentRe.MatchString(msg) && classifyStop(msg) == stopQuota
}

func (kind agentStop) retryable() bool {
	return kind == stopQuota || kind == stopBlip
}

const payloadStopNotice = "请求体超限（413）。继续重试会增大请求体。请停掉旧会话，新开会话带上摘要继续。如需看图，先缩小图片体积。"

// workerResumeMark starts the message that tells a worker to carry on. The
// error scan reads the screen from the last one: the error above it is the
// one already handled.
const workerResumeMark = "[collie] 继续"

func workerResumeText(probe string) string {
	return workerResumeMark + " (" + probe + ")：你上一轮被模型 API 的错误打断了（不是任务本身的问题），接着做没做完的事。"
}

const (
	// resumeAfterReset: a limit's reset time is to the minute; give it one.
	resumeAfterReset = time.Minute
	// resetPastGrace keeps a dateless reset clock on the same day when read
	// during or shortly after the reset minute (including just past midnight),
	// so planStop applies its 1-minute buffer instead of waiting a full day.
	resetPastGrace = 5 * time.Minute
	// maxQuotaWait: past a weekly limit's reset, waiting isn't the answer.
	maxQuotaWait = 8 * 24 * time.Hour
)

// workerStoppedLocked handles a worker whose turn ended on msg, its agent's
// error: plan a "carry on" when it passes by itself, otherwise hand the job
// to the Router as before.
func (sp *Super) workerStoppedLocked(w *Worker, msg, summary string, now time.Time) *ActivityLogInput {
	return sp.workerStoppedAtLocked(w, msg, summary, time.Time{}, now)
}

func (sp *Super) workerStoppedAtLocked(w *Worker, msg, summary string, occurredAt, now time.Time) *ActivityLogInput {
	n, quota := w.planStopAt(msg, occurredAt, now)
	return sp.announceWorkerStopLocked(w, msg, summary, n, quota)
}

// planStop can update a copy so rejected delivery state is saved before publishing it.
func (w *Worker) planStop(msg string, now time.Time) (n int, quota bool) {
	return w.planStopAt(msg, time.Time{}, now)
}

// turnStartBound returns the latest known lower bound (<= limit) on when the
// worker's current turn could have emitted a diagnostic.
func (w *Worker) turnStartBound(limit time.Time) time.Time {
	var best time.Time
	for _, t := range []time.Time{w.CreatedAt, w.TurnAt, w.ReportAt} {
		if !t.IsZero() && !t.After(limit) && t.After(best) {
			best = t
		}
	}
	return best
}

// planStopAt resolves dateless reset clocks within the turn's feasible time
// window [minAt, maxAt], while keeping pure relative waits anchored to now.
func (w *Worker) planStopAt(msg string, occurredAt, now time.Time) (n int, quota bool) {
	kind := classifyStop(msg)
	n = w.Resumed
	if kind.retryable() && n < len(routerRetryWait) {
		at := now.Add(routerRetryWait[n])
		if kind == stopQuota {
			if occurredAt.IsZero() && w.Background != nil {
				occurredAt = w.Background.StopAt
			}
			maxAt := now
			var minAt time.Time
			if !occurredAt.IsZero() && !occurredAt.After(now) {
				maxAt = occurredAt
				minAt = occurredAt.Add(-workerStopTrustWindow)
			}
			if bound := w.turnStartBound(maxAt); bound.After(minAt) {
				minAt = bound
			}
			if t, ok := resetTimeWindow(msg, minAt, maxAt, now); ok && t.Sub(now) < maxQuotaWait {
				at, quota = later(t, now).Add(resumeAfterReset), true
			}
		}
		w.LastError = msg
		w.ErrorRetries = 0
		w.Resumed, w.ResumeAt, w.RuntimeError, w.ResumeProbe = n+1, at, false, ""
		return n, quota
	}
	w.clearResume()
	w.ErrorRetries = n
	w.LastError = msg
	w.fail()
	return n, false
}

// Provider reset times can carry their own zone. Keep the scheduled instant
// intact and show Beijing time even on a hub running in another zone.
var beijingTime = fixedOffsetLocation(8 * 60)

func formatQuotaNoticeTime(at time.Time) string {
	return at.In(beijingTime).Format("01-02 15:04 MST")
}

func (sp *Super) announceWorkerStopLocked(w *Worker, msg, summary string, n int, quota bool) *ActivityLogInput {
	display := clip(msg, 200)
	if !w.ResumeAt.IsZero() {
		sp.changed()
		log.Printf("worker %s stopped on an agent error (%s); carry on at %s (%d/%d)", w.Name, display, w.ResumeAt.In(beijingTime).Format(time.DateTime+" MST"), w.Resumed, len(routerRetryWait))
		if quota {
			// Waiting may be too slow for the job: the Router can decide.
			resume := formatQuotaNoticeTime(w.ResumeAt)
			sp.ingestWorkerEventLocked(w.Thread, w.Name, fmt.Sprintf(
				"worker %s hit a usage limit: %s\nDuomu will tell it to carry on at %s, after the limit resets (auto-resume %d of %d). Nothing to do if the job can wait. If it can't: `duomu stop %s` first, so the two don't both carry on, then hand the job to another kind of agent.",
				w.Name, display, resume, w.Resumed, len(routerRetryWait), w.Name),
				fmt.Sprintf("%s 用完了额度，Duomu 将在 %s 自动继续", w.Name, resume), "info")
			return nil
		}
		text := fmt.Sprintf("%s 遇到模型 API 错误（%s），%s后自动继续（第 %d/%d 次）",
			w.Name, clip(display, 80), waitText(routerRetryWait[n]), w.Resumed, len(routerRetryWait))
		return &ActivityLogInput{
			Category: "auto", Kind: "worker_resume", Severity: "info", Machine: orStr(w.Machine, "hub"),
			Session: w.Name, Summary: text, Surfaced: "仅留痕（无需 Duomu 处理）",
			RefID: fmt.Sprintf("worker-resume:%s:%d:%d", w.Name, w.CreatedAt.Unix(), w.Resumed),
			Detail: map[string]string{
				"source": "瞬时错误自动续跑", "action": "按退避计划自动继续",
				"basis": "发生时记录的错误摘要与重试序号", "raw": display,
			},
		}
	}
	again := ""
	if n > 0 {
		again = fmt.Sprintf("Duomu already told it to carry on %d times; the error keeps coming back.\n", n)
	}
	advice := "If this is a usage limit, a login or an outage, it won't get better by itself soon: hand the job to another kind of agent (spawn a fresh one with the brief and what this one got done; --resume only works with the same agent), then tell the human in one line what happened and who carries on."
	if classifyStop(msg) == stopPayload {
		advice = fmt.Sprintf("Request body too large (413). Retrying adds to the request body. Run `duomu stop %s` and continue in a fresh session with a summary of the task and progress. Use smaller images if needed.", w.Name)
		sp.addEntryLocked("event", w.Thread, w.Name+" "+payloadStopNotice, w.Name, "error")
	}
	sp.ingestLocked("worker", w.Thread, w.Name,
		fmt.Sprintf("worker %s stopped on an error from its agent, not because it was done:\n%s\n%sLast message before it:\n%s\n%s",
			w.Name, display, again, summary, advice), "", "", w.Name)
	log.Printf("worker %s stopped on an agent error: %s", w.Name, display)
	return nil
}

// recordWorkerStopActivity runs after the caller releases Super.mu.
func (sp *Super) recordWorkerStopActivity(in *ActivityLogInput) {
	if in == nil {
		return
	}
	if err := sp.recordActivityLog(*in); err != nil {
		log.Printf("record worker stop activity: %v", err)
	}
}

func (w *Worker) clearResume() {
	w.ResumeAt, w.Resumed, w.RuntimeError, w.RetryBrief, w.ResumeProbe = time.Time{}, 0, false, "", ""
	w.LastError = ""
	w.LastFailedTrigger, w.Overtaken = "", false
	w.ErrorRetries = 0
}

// recovery is for the UI. Scheduling still uses the herdr state in Status.
func (w *Worker) recovery() string {
	if w.Ended || (w.Status != "idle" && w.Status != "done" && w.Status != "unknown") {
		return ""
	}
	if !w.ResumeAt.IsZero() {
		return "retrying"
	}
	if w.RuntimeError && !w.Overtaken {
		return "error"
	}
	return ""
}

// fail marks a new failure, which no earlier answer speaks for.
func (w *Worker) fail() { w.RuntimeError, w.Overtaken = true, false }

func (sp *Super) clearWorkerRecovery(w *Worker) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st.Workers[w.Name] == w && (w.RuntimeError || !w.ResumeAt.IsZero() || w.Resumed != 0) {
		w.clearResume()
		sp.changed()
	}
}

func (sp *Super) markWorkerRuntimeError(w *Worker) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st.Workers[w.Name] == w && !w.Ended && (!w.RuntimeError || w.Overtaken) {
		w.fail()
		sp.changed()
	}
}

func (sp *Super) markWorkerConvError(w *Worker, msg, trigger string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st.Workers[w.Name] != w || w.Ended {
		return
	}
	changed := !w.RuntimeError || w.Overtaken
	w.fail()
	if msg != "" && w.LastError != msg {
		w.LastError = msg
		changed = true
	}
	if trigger != "" && w.LastFailedTrigger != trigger {
		w.LastFailedTrigger = trigger
		changed = true
	}
	if changed {
		sp.changed()
	}
}

// resumedNote is what the Router hears with a finished turn when Duomu had
// to tell the worker to carry on n times.
func resumedNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (Duomu auto-resumed it %d time(s) after its agent stopped on an API error or a usage limit.)", n)
}

// resumeDueLocked says whether to send w its "carry on" now: it's due, w is
// still running and idle, and nothing new waits for it.
func (sp *Super) resumeDueLocked(w *Worker, status string, now time.Time) bool {
	if w.RetryBrief != "" || w.ResumeAt.IsZero() || w.Ended || now.Before(w.ResumeAt) || (status != "idle" && status != "done") {
		return false
	}
	for _, t := range sp.st.Triggers {
		if t.Status != "queued" || !slices.Contains(t.Targets, w.Name) {
			continue
		}
		if t.ID == w.ConvTrigger {
			return false // redeliver the anchored request before auto-continuing
		}
		if w.ConvTrigger == "" || w.Resumed == 0 {
			return false // a new message for it: that carries it on
		}
		// New requests for a dedicated worker wait for its anchored turn; they
		// must not starve the retry that will settle that turn.
	}
	return true
}

// resumeWorker tells w to carry on. A send that fails counts as a try and
// is tried again in a moment.
func (sp *Super) resumeWorker(ctx context.Context, w *Worker) {
	sp.mu.Lock()
	name, createdAt := w.Name, w.CreatedAt
	if _, ok := sp.workerMatchesGenerationLocked(name, w, createdAt); !ok || !sp.resumeDueLocked(w, w.Status, time.Now()) || w.stopping {
		w.resumeSending = false
		sp.mu.Unlock()
		return
	}
	pane, at, probe := w.PaneID, w.ResumeAt, w.ResumeProbe
	recovering := probe != ""
	if !recovering {
		probe = "resume-" + strconv.FormatInt(at.UnixNano(), 36)
		w.ResumeProbe = probe
		sp.dirty = true
	}
	if err := sp.flushLocked(); err != nil {
		log.Printf("worker %s: save carry-on: %v", w.Name, err)
		w.resumeSending = false
		sp.mu.Unlock()
		return
	}
	sp.mu.Unlock()

	if !sp.workerMatchesGeneration(name, w, createdAt) {
		sp.mu.Lock()
		w.resumeSending = false
		sp.mu.Unlock()
		return
	}
	err := sp.sendWorkerResume(ctx, pane, probe, recovering)
	sp.mu.Lock()
	var stopActivity *ActivityLogInput
	var convFailure string
	var convTrigger string
	defer func() {
		sp.mu.Unlock()
		sp.recordWorkerStopActivity(stopActivity)
		if convFailure != "" {
			sp.notifyConvErrorForTrigger(w, convTrigger, convFailure)
		}
	}()
	w.resumeSending = false
	if _, ok := sp.workerMatchesGenerationLocked(name, w, createdAt); !ok || w.Ended || w.ResumeProbe != probe || !w.ResumeAt.Equal(at) || ctx.Err() != nil {
		return
	}
	if err == nil {
		delete(sp.workerReportState, name)
		w.ResumeAt, w.ResumeProbe, w.TurnAt = time.Time{}, "", time.Now()
		sp.changed()
		log.Printf("worker %s: told it to carry on (%d/%d)", w.Name, w.Resumed, len(routerRetryWait))
		return
	}
	log.Printf("worker %s: carry on: %v", w.Name, err)
	if w.stopping {
		return
	}
	if w.Resumed < len(routerRetryWait) {
		w.Resumed++
		w.ResumeAt = time.Now().Add(routerRetryWait[0])
		// A rejected prompt can still be echoed on screen.
		var he *HerdrError
		if errors.As(err, &he) && he.Code == promptRejectedCode {
			w.ResumeProbe = ""
		}
		sp.changed()
	} else if w.Conv != "" {
		msg := "Duomu could not tell it to carry on: " + err.Error()
		convTrigger = w.ConvTrigger
		w.planStop(msg, time.Now())
		w.LastFailedTrigger = convTrigger
		sp.failWorkerConvTurnLocked(w, "专属助手自动续跑失败，请在 Duomu 查看会话")
		convFailure = fmt.Sprintf("专属助手 %s 自动续跑失败，未发回外部会话：%s", w.Name, clip(msg, 200))
	} else {
		stopActivity = sp.workerStoppedLocked(w, "Duomu could not tell it to carry on: "+err.Error(), "", time.Now())
	}
}

func (sp *Super) sendWorkerResume(ctx context.Context, pane, probe string, recovering bool) error {
	if pane == "" {
		return errors.New("no pane")
	}
	h := sp.s.herdr
	if recovering {
		// A stop or restart can interrupt the write after the agent took it.
		mark := promptMark{size: -promptLogTail}
		if h.logged != nil {
			var found bool
			if found, mark.ok = h.inLog(ctx, pane, probe, &mark); found {
				return nil
			}
		}
		look, screen, ok := h.lookPrompt(ctx, pane, probe)
		if !ok {
			return errors.New("pane not ready for carry-on")
		}
		if look.seen > 0 && !(look.awaitingSendError() && look.rejected) {
			return nil
		}
		if screenAsks(screen) || (look.status != "idle" && look.status != "done") {
			return errors.New("pane not ready for carry-on")
		}
		if look.probeTyped {
			if err := h.SendKeys(ctx, pane, "enter"); err != nil {
				return err
			}
			verdict, readBack := h.awaitPrompt(ctx, pane, probe, look, mark)
			switch verdict {
			case promptIn:
				return nil
			case promptRejected:
				return &HerdrError{Code: promptRejectedCode, Message: readBack.sendError}
			default:
				if readBack.probeTyped {
					verdict = promptTyped
				}
				return &HerdrError{Code: "prompt_unconfirmed", Message: verdict.why()}
			}
		}
	}
	return h.prompt(ctx, pane, workerResumeText(probe), probe, nil)
}

// later is t, or now if t has passed: a reset read a little wrong still waits.
func later(t, now time.Time) time.Time {
	if t.Before(now) {
		return now
	}
	return t
}
