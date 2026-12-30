package duomu

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"
)

// A decision is something only the human can settle: a dialog a worker
// stopped on (its "等你确认" event), or a Duomu message with --opt or
// --check. Each is named by the entry that announced it, so a notification
// can link straight to it: <hub>/#/d/<entry id>. A session's dialog that
// Duomu has no entry for is linked by its pane: <hub>/#/d/pane/<pane id>
// (remote panes carry "@machine"). The page asks GET /api/super/decision
// where it is and whether it is still open.

// DialogAsk is the dialog a worker stopped on: where it is, what it offers,
// and once settled, what was picked.
type DialogAsk struct {
	Pane       string    `json:"pane"`
	Choices    []string  `json:"choices,omitempty"`
	Sig        string    `json:"sig,omitempty"` // same question and choices: the same decision
	Origin     *Quote    `json:"origin,omitempty"`
	Family     string    `json:"family,omitempty"`
	Boundary   string    `json:"command_boundary,omitempty"`
	Done       *Answer   `json:"done,omitempty"`
	GraceUntil time.Time `json:"grace_until,omitzero"`
}

// Answer is how a decision was settled. Choice is "" when it was answered in
// the terminal, where Duomu can't tell which option it was, or dismissed
// (× or 已看 on a --opt/--check message).
type Answer struct {
	Choice    string    `json:"choice,omitempty"`
	By        string    `json:"by,omitempty"` // byYou | byCollie | "" (unknown)
	Dismissed bool      `json:"dismissed,omitempty"`
	At        time.Time `json:"at"`
}

// Decision is what the page needs to open one.
type Decision struct {
	ID            string   `json:"id,omitempty"`
	Kind          string   `json:"kind"` // kindDialog | kindOptions | kindCheck
	Task          string   `json:"task"` // the worker it is about, or Duomu
	Pane          string   `json:"pane,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	Options       []string `json:"options,omitempty"`
	RequireChoice bool     `json:"require_choice,omitempty"`
	Sig           string   `json:"sig,omitempty"` // a dialog's fingerprint, to answer only that dialog
	Status        string   `json:"status"`        // decisionOpen …
	Answer        *Answer  `json:"answer,omitempty"`
	Origin        *Quote   `json:"origin,omitempty"`
}

const (
	kindDialog  = "dialog"
	kindOptions = "options"
	kindCheck   = "check"

	decisionOpen    = "open"
	decisionDone    = "done"
	decisionGone    = "gone"    // the worker ended first
	decisionExpired = "expired" // a --opt left unanswered past pendingMaxAge

	byYou         = "你"
	byCollie      = "Collie"
	assistantName = "Duomu"
)

// isRouterAlias reports whether s is a current or legacy Router alias
// ("collie", "router", "duomu", case-insensitive).
func isRouterAlias(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case routerName, "router", "duomu":
		return true
	default:
		return false
	}
}

// displayRouterActor formats Router/Collie creator, sender, or target aliases
// as "Duomu" while leaving empty strings and other names (e.g. "you", "cli",
// worker names) intact.
func displayRouterActor(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if isRouterAlias(trimmed) {
		return assistantName
	}
	return trimmed
}

// noticeChoiceMax keeps a choice short in a notification: the screen's
// wording (paths, commands) stays on the signed-in page.
const noticeChoiceMax = 48

// decisionLink is the stable address of a decision on the hub at base.
func decisionLink(base, id string) string {
	if base == "" || id == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/#/d/" + url.PathEscape(id)
}

// linkBaseLocked is the address notifications link to: the one the hub was
// given (-url), else the page that last said it was open.
func (sp *Super) linkBaseLocked() string {
	if sp.s != nil {
		for _, u := range sp.s.publicURLs {
			if u = strings.TrimSpace(u); strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
				return u
			}
		}
	}
	return sp.seenURL
}

// askSig fingerprints a dialog by what it asks, not where its cursor is.
func askSig(a Approval) string {
	return approvalSignature(a, true)
}

func approvalSignature(a Approval, includeDescriptions bool) string {
	h := sha1.New()
	fmt.Fprintln(h, oneLine(a.Title), signedQuestion(a))
	for _, c := range a.Choices {
		fmt.Fprintln(h, strings.TrimSpace(c.Label))
		if desc := strings.TrimSpace(c.Desc); includeDescriptions && desc != "" {
			fmt.Fprintln(h, "\x00"+desc)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:12]
}

// signedQuestion is what the dialog asks with its line breaks and spaces, which
// can change what a command does. Only a break the terminal made to fit its
// width reads as a space, so a resize is not another question; when no border
// shows that width, every break counts.
func signedQuestion(a Approval) string {
	lines := strings.Split(claudeApprovalCountdown.ReplaceAllString(a.Question, "<countdown>"), "\n")
	base := -1
	for _, l := range lines {
		if in := approvalIndent(l); strings.TrimSpace(l) != "" && (base < 0 || in < base) {
			base = in
		}
	}
	limit := 0
	if a.edge > 0 && a.edge >= a.width {
		limit = a.edge - max(base, 0) // text is set in from both edges alike
	}
	var out strings.Builder
	prev := ""
	for i, l := range lines {
		l = strings.TrimRight(l, " ")
		words := strings.Fields(l)
		switch {
		case i == 0:
			out.WriteString(strings.TrimLeft(l, " "))
		case limit > 0 && prev != "" && len(words) > 0 && cells(prev)+1+cells(words[0]) > limit:
			out.WriteString(" " + strings.TrimLeft(l, " "))
		case len(words) == 0:
			out.WriteString("\n")
		default:
			out.WriteString("\n" + l[base:])
		}
		prev = l
	}
	return out.String()
}

func choiceLabels(a Approval) []string {
	var out []string
	for _, c := range a.Choices {
		out = append(out, oneLine(c.Label))
	}
	return out
}

// askRepeatWindow: the same dialog back this soon after it went away without
// an answer Duomu saw (a redraw, a status flicker) is the same decision.
const askRepeatWindow = 10 * time.Minute

// lastAskLocked is the latest dialog decision on pane, if any.
func (sp *Super) lastAskLocked(pane string) *Entry {
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if e := sp.st.Entries[i]; e.Ask != nil && e.Ask.Pane == pane {
			return e
		}
	}
	return nil
}

// addAskLocked announces the dialog w stopped on (a nil a: it couldn't be
// read) and notifies you, once per decision: the same dialog showing again
// reopens the one already announced, without a second line or notification.
func (sp *Super) addAskLocked(w *Worker, a *Approval, grace time.Duration) *Entry {
	ask := &DialogAsk{Pane: w.PaneID, Origin: sp.dialogOriginLocked(w)}
	if a != nil {
		configureDialogAsk(ask, *a)
	}
	delete(sp.picked, w.PaneID) // a click on an earlier dialog isn't this one's answer
	if last := sp.lastAskLocked(w.PaneID); last != nil && ask.Sig != "" && last.Ask.Sig == ask.Sig &&
		(last.Ask.Done == nil || (last.Ask.Done.By == "" && time.Since(last.Ask.Done.At) < askRepeatWindow)) {
		last.Ask.Done = nil
		sp.changed()
		return last
	}
	now := time.Now()
	if grace > 0 {
		ask.GraceUntil = now.Add(grace)
	}
	sp.clearMutedAskLocked(w.PaneID)
	return sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "event", Thread: w.Thread, Text: w.Name + " 等你确认",
		At: now, Ref: w.Name, Tone: "blocked", Ask: ask})
}

// pickedFor: how long a page's word about the choice it clicked waits for
// the dialog to go away.
const pickedFor = time.Minute

// settleAskLocked records how pane's open dialog was answered. An unknown
// choice is the one a page said it clicked, if it did lately; a page saying
// so later fills it in.
func (sp *Super) settleAskLocked(pane, choice, by string) {
	e := sp.lastAskLocked(pane)
	if e == nil {
		return
	}
	if p, ok := sp.picked[pane]; choice == "" && ok && time.Since(p.At) < pickedFor {
		choice, by = p.Choice, p.By
	}
	delete(sp.picked, pane)
	sp.clearMutedAskLocked(pane)
	switch d := e.Ask.Done; {
	case d == nil:
		e.Ask.Done = &Answer{Choice: choice, By: by, At: time.Now()}
	case d.Choice == "" && choice != "" && time.Since(d.At) < pickedFor:
		d.Choice, d.By = choice, by
	default:
		return
	}
	sp.changed()
}

// entryLocked finds an entry in the working set (idx is where), else in the
// database (idx -1).
func (sp *Super) entryLocked(id string) (e *Entry, idx int) {
	e, idx, _ = sp.lookupEntryLocked(id)
	return e, idx
}

// lookupEntryLocked is entryLocked that tells a missing entry (nil, no
// error) from a database that could not say.
func (sp *Super) lookupEntryLocked(id string) (*Entry, int, error) {
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if sp.st.Entries[i].ID == id {
			return sp.st.Entries[i], i, nil
		}
	}
	if sp.db == nil {
		return nil, -1, nil
	}
	var raw string
	var got Entry
	switch err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, -1, nil
	case err != nil:
		return nil, -1, err
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		return nil, -1, err
	}
	return &got, -1, nil
}

func entryTask(e *Entry) string {
	if e.Ask != nil && e.Ref != "" {
		return displayRouterActor(e.Ref)
	}
	if e.Re != nil && e.Re.Worker != "" {
		return displayRouterActor(e.Re.Worker)
	}
	return assistantName
}

// isDecision: the entry asks you to decide, and the page can open it.
func isDecision(e *Entry) bool {
	return e.Ask != nil || askEntry(e)
}

// decisionLocked describes the decision entry id announced; nil if it isn't one.
func (sp *Super) decisionLocked(id string) *Decision {
	d, err := sp.decisionResultLocked(id)
	if err != nil {
		log.Printf("load decision %s: %v", id, err)
	}
	return d
}

// decisionResultLocked is decisionLocked with the underlying storage error, so
// the decision API can answer 503 while non-API callers keep the open fallback.
func (sp *Super) decisionResultLocked(id string) (*Decision, error) {
	e, idx := sp.entryLocked(id)
	if e == nil || !isDecision(e) {
		return nil, nil
	}
	d := &Decision{ID: e.ID, Task: entryTask(e)}
	if e.Ask != nil {
		d.Kind, d.Pane, d.Options, d.Sig, d.Status, d.Answer = kindDialog, e.Ask.Pane, e.Ask.Choices, e.Ask.Sig, decisionOpen, e.Ask.Done
		d.Origin = e.Ask.Origin
		if d.Answer != nil {
			d.Status = decisionDone
		} else if w := sp.st.Workers[e.Ref]; w == nil || w.Ended {
			d.Status = decisionGone
		}
		return d, nil
	}
	d.Kind, d.Options, d.Summary = kindOptions, cleanOptions(e.Options), pendingSummary(e.Text, nil)
	d.RequireChoice = e.requiresChoice()
	if len(d.Options) == 0 {
		d.Kind = kindCheck
	}
	status, answer, err := sp.entryOutcomeLocked(e, idx)
	if err != nil {
		// Fail closed: leave the decision open until storage recovers.
		d.Status, d.Answer = decisionOpen, nil
		return d, err
	}
	d.Status, d.Answer = status, answer
	return d, nil
}

// entryOutcomeLocked says whether a --opt/--check message is still waiting,
// by the rules pendingLocked applies, and how it was settled.
func (sp *Super) entryOutcomeLocked(e *Entry, idx int) (string, *Answer, error) {
	if e.Tone == dreamSkillCard {
		return sp.dreamSkillOutcomeLocked(e.ID)
	}
	if e.AutoPick != nil && e.AutoPick.State == autoPickFired {
		if correction := e.AutoPick.Correction; correction != nil {
			return decisionDone, &Answer{Choice: correction.Choice, By: byYou, At: correction.At}, nil
		}
		return decisionDone, &Answer{Choice: e.AutoPick.Choice, By: byCollie, At: e.AutoPick.SettledAt}, nil
	}
	if e.Tone != "leader-decision" && sp.st.Dismissed[e.ID] {
		return decisionDone, &Answer{By: byYou, Dismissed: true}, nil
	}
	var r *Entry
	task := sp.taskForDecisionLocked(e.ID)
	if idx >= 0 {
		r = sp.replyLocked(idx)
	} else { // out of memory: a quote of it may still be in
		r = decisionReply(e, sp.quotesLocked()[e.ID])
	}
	if r == nil && idx < 0 && !isMainThread(e.Thread) && !sp.heldLocked(e.ID) && !sp.st.isDeferred(e.ID) {
		var replies []*Entry
		err := loadRows(sp.db, `SELECT data FROM entries WHERE n > ? AND data->'re'->>'entry' = ? ORDER BY n`,
			func(reply *Entry) { replies = append(replies, reply) }, idNum(e.ID), e.ID)
		if err != nil {
			return "", nil, err
		}
		r = decisionReply(e, replies)
	}
	if e.Tone == "leader-decision" {
		status, answer := sp.leaderDecisionOutcomeLocked(e, r)
		return status, answer, nil
	}
	if r != nil {
		return decisionDone, &Answer{Choice: clip(oneLine(humanText(r.Text)), 80), By: byYou, At: r.At}, nil
	}
	switch {
	case task.settledDecision(e.ID):
		return decisionDone, nil, nil
	case !sp.st.isDeferred(e.ID) && askExpired(e, sp.now()):
		return decisionExpired, nil, nil
	case idx < 0 && isMainThread(e.Thread) && !sp.heldLocked(e.ID) && !sp.st.isDeferred(e.ID): // gone from the working set, not held: it was settled
		return decisionDone, nil, nil
	}
	return decisionOpen, nil, nil
}

// decisionForPaneLocked is the latest dialog decision on pane, as above;
// nil if Duomu never recorded one there.
func (sp *Super) decisionForPaneLocked(pane string) *Decision {
	if e := sp.lastAskLocked(pane); e != nil {
		return sp.decisionLocked(e.ID)
	}
	return nil
}

// decisionOpenLocked: a notice about a decision that was settled before it
// went out is dropped.
func (sp *Super) decisionOpenLocked(id string) bool {
	if sp.st.isDeferred(id) {
		return false
	}
	d := sp.decisionLocked(id)
	return d == nil || d.Status == decisionOpen
}

// ---------------------------------------------------------------- notices

// line is what a notification says about a decision: whose it is and what it
// needs, never the screen behind it.
func (n notice) line() string {
	var opts []string
	for _, o := range n.options {
		opts = append(opts, clip(o, noticeChoiceMax))
	}
	switch {
	case len(opts) > 0:
		return n.task + " 需要你选：" + strings.Join(opts, " / ")
	case n.check:
		return n.task + " 需要你看一下"
	}
	return n.task + " 需要你确认"
}

func firstDecision(ns []notice) *notice {
	for i := range ns {
		if ns[i].decision != "" && ns[i].link != "" {
			return &ns[i]
		}
	}
	return nil
}

// ---------------------------------------------------------------- answering

var errNotAsking = errors.New("not showing a dialog now")
var errDialogApplying = fmt.Errorf("dialog submission in progress: %w", errNotAsking)

// noChoiceError: none of the dialog's choices is the one asked for.
type noChoiceError struct{ choices []string }

func (noChoiceError) Error() string { return "no such choice" }

// answerPane picks a choice at the pane and records which dialog was answered.
func (sp *Super) answerPane(ctx context.Context, pane, by string, selection dialogSelection) (string, error) {
	sp.mu.Lock()
	current := sp.lastAskLocked(pane)
	if selection.decisionID != "" {
		if current == nil || current.ID != selection.decisionID || current.Ask.Done != nil {
			sp.mu.Unlock()
			return "", errNotAsking
		}
	}
	if sp.answering[pane] {
		sp.mu.Unlock()
		return "", errDialogApplying
	}
	ensureMap(&sp.answering)
	sp.answering[pane] = true
	collieGuard := by == byCollie && current != nil && current.Ask != nil && (current.Ask.Family != "" || current.Ask.Boundary != "")
	sp.mu.Unlock()
	defer func() {
		sp.mu.Lock()
		delete(sp.answering, pane)
		sp.mu.Unlock()
	}()
	selection.By = by
	selection.forceHub = commandFamilyLabelKey(selection.Choice) != "" || collieGuard
	picked, err := sp.s.submitPaneDialog(ctx, pane, selection)
	if err != nil {
		return "", err
	}
	sp.mu.Lock()
	last := sp.lastAskLocked(pane)
	wasOpen := last != nil && last.Ask.Done == nil
	same := last != nil && (last.Ask.Sig == "" || last.Ask.Sig == picked.Sig) &&
		(selection.decisionID == "" || last.ID == selection.decisionID)
	if same || !wasOpen {
		if name := sp.workerByPaneLocked(pane); name != "" {
			w := sp.st.Workers[name]
			quiet := by == byCollie && (same && wasOpen && last.quietAsk() || !wasOpen && w != nil && sp.workerCanDeferAskLocked(w))
			sp.noteAnsweredLocked(w, quiet)
		}
	}
	if same {
		sp.settleAskLocked(pane, picked.Label, by)
	}
	if w := selection.reportWorker; w != nil {
		quiet := same && wasOpen && last.quietAsk() || !wasOpen && sp.workerCanDeferAskLocked(w)
		if !quiet {
			sp.addEntryLocked("event", w.Thread, "替 "+w.Name+" 选了："+clip(picked.Label, 80), w.Name, "info")
		}
	}
	sp.mu.Unlock()
	sp.push.answered(pane)
	return picked.Label, nil
}

func (sp *Super) workerByPaneLocked(pane string) string {
	for _, w := range sp.st.Workers {
		if w.PaneID == pane && !w.Ended {
			return w.Name
		}
	}
	return ""
}
