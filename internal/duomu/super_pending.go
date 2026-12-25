package duomu

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

// quoteLine is a Quote as one line: "你：首页加一个暗色模式…".
func (q *Quote) line() string {
	t := oneLine(q.Text)
	return q.Who + "：" + clip(t, 60)
}

// quoteLocked finds what a reply's --re points at: an event Duomu was given
// (#t942), or an entry. Unknown ids give nil: the reply goes out anyway.
func (sp *Super) quoteLocked(id string) *Quote {
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if id == "" {
		return nil
	}
	entry := func(eid string) *Quote {
		for i := len(sp.st.Entries) - 1; i >= 0; i-- {
			if e := sp.st.Entries[i]; e.ID == eid && e.Role == "user" {
				return &Quote{Entry: e.ID, Who: "你", Text: humanText(e.Text)}
			}
		}
		return nil
	}
	if q := entry(id); q != nil {
		return q
	}
	t := sp.st.trigger(id)
	if t == nil {
		return nil
	}
	switch t.Source {
	case "chat":
		if q := entry(t.Ref); q != nil {
			return q
		}
		return &Quote{Who: "你", Text: humanText(t.Text)}
	case "timer":
		return &Quote{Who: "定时", Text: t.Text}
	}
	name := t.Ref
	if name == "" {
		name = t.From
	}
	if w := sp.st.Workers[name]; w != nil {
		return &Quote{Worker: w.Name, Who: w.Name, Text: w.Task}
	}
	return nil
}

// sayQuoteLocked is a chat message the human answers: one of Duomu's, or
// one of their own when a run of replies last ended on what they said.
// Trigger and event IDs dereference hidden worker events back to the human
// message that spawned them instead of silently dropping the quote.
func (sp *Super) sayQuoteLocked(id string) *Quote {
	if id == "" {
		return nil
	}
	e, _ := sp.entryLocked(id)
	switch {
	case e == nil:
		q, _ := sp.derefReplyQuoteLocked(id)
		return q
	case e.Role == "collie":
		return &Quote{Entry: e.ID, Who: "Duomu", Text: clip(e.Text, 600)}
	case e.Role == "user":
		return &Quote{Entry: e.ID, Who: "你", Text: clip(humanText(e.Text), 600)}
	}
	q, _ := sp.derefReplyQuoteLocked(id)
	return q
}

// pendingMaxAge bounds unanswered quick-option prompts so forgotten topics from
// past weeks never pile up as stale badges.
const pendingMaxAge = 7 * 24 * time.Hour

// PendingItem is a chat message (--opt or --check) that still
// awaits the human's answer, acknowledgement or dismissal.
type PendingItem struct {
	dreamSkill    bool
	RequireChoice bool             `json:"require_choice,omitempty"`
	ID            string           `json:"id"`
	At            time.Time        `json:"at"`
	Summary       string           `json:"summary"`
	Options       []string         `json:"options,omitempty"`
	Check         bool             `json:"check,omitempty"`
	Explicit      bool             `json:"explicit,omitempty"` // a chat reply must quote this message
	Task          string           `json:"task,omitempty"`     // the worker it is about, or Duomu
	AutoPick      *AutoPickPending `json:"auto_pick,omitempty"`
}

// PinnedItem projects ordinary pins and open chat cards pinned for later.
// A card can have both kinds of ownership at once.
type PinnedItem struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Summary  string    `json:"summary"`
	Role     string    `json:"role"`
	Auto     bool      `json:"auto,omitempty"`
	Deferred bool      `json:"deferred,omitempty"`
	Regular  bool      `json:"regular,omitempty"` // also pinned independently while deferred
	Options  []string  `json:"options,omitempty"`
	Check    bool      `json:"check,omitempty"`
}

const (
	pinSourceAuto   = "auto"
	pinSourceManual = "manual"
)

func pinnableEntry(e *Entry) bool {
	return e != nil && !e.Removed && e.ID != "" && (e.Thread == "" || e.Thread == mainThread) && (e.Role == "collie" || e.Role == "user")
}

func (sp *Super) entryForPinLocked(id string) *Entry {
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if e := sp.st.Entries[i]; e.ID == id {
			if pinnableEntry(e) {
				return e
			}
			return nil
		}
	}
	if e, ok := sp.pinnedCache[id]; ok {
		return e
	}
	if sp.db != nil {
		var raw string
		var e Entry
		if sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw) == nil &&
			json.Unmarshal([]byte(raw), &e) == nil && pinnableEntry(&e) {
			if sp.pinnedCache == nil {
				sp.pinnedCache = map[string]*Entry{}
			}
			sp.pinnedCache[id] = &e
			return &e
		}
	}
	return nil
}

// Pin idempotently pins or unpins one chat:main message and persists it.
func (sp *Super) Pin(id string, pinned bool) error {
	_, err := sp.PinWithSource(id, pinned, pinSourceManual)
	return err
}

// PinWithSource behaves like Pin while recording whether the pin is owned by
// leader auto-pin. A source=auto request against a full pin set skips
// atomically without evicting anything and returns skipped=true; every other
// path keeps the original Pin behavior. A source flip with unchanged
// membership still marks the state changed so other clients get the update.
func (sp *Super) PinWithSource(id string, pinned bool, source string) (skipped bool, err error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, errors.New("id is required")
	}
	if source != pinSourceAuto {
		source = pinSourceManual
	}
	sp.mu.Lock()
	idx := slices.Index(sp.st.Pinned, id)
	changed := false
	if pinned {
		if idx < 0 {
			full := sp.st.pinCount() >= maxPinned && !sp.st.isDeferred(id)
			if full && source == pinSourceAuto {
				sp.mu.Unlock()
				return true, nil
			}
			if sp.entryForPinLocked(id) == nil {
				sp.mu.Unlock()
				return false, errors.New("找不到这条可钉住的消息")
			}
			if full {
				drop := slices.IndexFunc(sp.st.Pinned, func(id string) bool { return !sp.st.isDeferred(id) })
				if drop < 0 {
					sp.mu.Unlock()
					return false, errors.New("钉住数量已达上限")
				}
				old := sp.st.Pinned[drop]
				sp.st.Pinned = slices.Delete(sp.st.Pinned, drop, drop+1)
				delete(sp.pinnedCache, old)
				delete(sp.st.PinAuto, old)
			}
			sp.st.Pinned = append(sp.st.Pinned, id)
			// Ownership is decided at creation: a later auto request must never
			// overwrite a pin the human (or another device) made manually.
			if source == pinSourceAuto {
				if sp.st.PinAuto == nil {
					sp.st.PinAuto = map[string]bool{}
				}
				sp.st.PinAuto[id] = true
			}
			changed = true
		}
		if source != pinSourceAuto && sp.st.PinAuto[id] {
			delete(sp.st.PinAuto, id)
			changed = true
		}
	} else if idx >= 0 {
		sp.st.Pinned = slices.Delete(sp.st.Pinned, idx, idx+1)
		delete(sp.pinnedCache, id)
		delete(sp.st.PinAuto, id)
		changed = true
	}
	if changed {
		sp.changed()
	}
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if changed && hasDB {
		sp.flush()
		sp.refreshEntrySearchDoc(id)
	}
	return false, nil
}

func (sp *Super) pinnedLocked() []PinnedItem {
	out := make([]PinnedItem, 0, sp.st.pinCount())
	ids := slices.Clone(sp.st.Pinned)
	for _, id := range sp.st.Deferred {
		if !slices.Contains(sp.st.Pinned, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		deferred := sp.st.isDeferred(id)
		var e *Entry
		if deferred {
			e = sp.heldEntryLocked(id)
		} else {
			e = sp.entryForPinLocked(id)
		}
		if e == nil {
			continue
		}
		sum := pendingSummary(e.Text, e.Options)
		if e.Role == "user" {
			sum = pendingSummary(humanText(e.Text), nil)
		}
		item := PinnedItem{ID: e.ID, At: e.At, Summary: sum, Role: e.Role, Auto: sp.st.PinAuto[id], Deferred: deferred}
		if deferred {
			item.Regular = slices.Contains(sp.st.Pinned, id)
			item.Options, item.Check = cleanOptions(e.Options), e.Check
		}
		out = append(out, item)
	}
	return out
}

// Dismiss marks one pending message as acknowledged/ignored by the human and persists it.
func (sp *Super) Dismiss(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	sp.mu.Lock()
	err := sp.dismissLocked(id)
	syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
	sp.mu.Unlock()
	if err == nil && syncTaskIndex {
		sp.triggerRouterSync()
	}
	return err
}

func (sp *Super) dismissLocked(id string) error {
	id = strings.TrimSpace(id)
	if id == "" || sp.st.Dismissed[id] {
		return nil
	}
	now := sp.now()
	wasDeferred := sp.st.isDeferred(id)
	doneTopic, closesTopic := sp.dismissClosesTopicLocked(id, now)
	if sp.db != nil {
		if err := sp.commitDismissLocked(id, doneTopic, now, closesTopic); err != nil {
			return err
		}
		if wasDeferred {
			sp.refreshTaskIndexForDecisionLocked(id, now)
		}
		sp.notifySubscribersLocked()
		return nil
	}
	if sp.st.Dismissed == nil {
		sp.st.Dismissed = map[string]bool{}
	}
	sp.st.Dismissed[id] = true
	sp.applyDeferredLocked(sp.st.withoutDeferred(func(key string) bool { return key == id }))
	if closesTopic {
		sp.recordTopicDoneAtLocked(doneTopic, now)
	}
	sp.applyAutoPickChangesLocked(sp.autoPickCancellationChangesLocked(id, "dismiss", now))
	if wasDeferred {
		sp.refreshTaskIndexForDecisionLocked(id, now)
	}
	sp.changed()
	return nil
}

func (sp *Super) commitDismissLocked(id, doneTopic string, doneAt time.Time, closesTopic bool) error {
	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return err
	}
	topicDoneJSON, hasTopicDoneKV, err := sp.prepareTopicDoneKVLocked(doneTopic, doneAt, closesTopic, "")
	if err != nil {
		return err
	}
	if hasTopicDoneKV {
		if extraKV == nil {
			extraKV = map[string]string{}
		}
		extraKV[topicDoneAtKVKey] = topicDoneJSON
	}
	nextDismissed := make(map[string]bool, len(sp.st.Dismissed)+1)
	for k, on := range sp.st.Dismissed {
		if on {
			nextDismissed[k] = true
		}
	}
	nextDismissed[id] = true
	nextHeld, dropHeld := sp.nextHeldLocked(doneAt, nextDismissed, sp.peekHeldEntryLocked)
	nextState := *sp.st
	nextState.Dismissed = nextDismissed
	nextState.Held = nextHeld
	nextDeferred := sp.st.withoutDeferred(func(key string) bool { return key == id })
	if nextDeferred != nil {
		nextState.Deferred = nextDeferred
	}
	autoChanges := sp.autoPickCancellationChangesLocked(id, "dismiss", doneAt)
	if err := sp.saveStateDeltaLocked(&nextState, extraKV, autoChanges); err != nil {
		return err
	}
	sp.st.Dismissed = nextDismissed
	sp.st.Held = nextHeld
	sp.applyDeferredLocked(nextDeferred)
	for _, dropID := range dropHeld {
		delete(sp.heldCache, dropID)
	}
	sp.applyCommittedTopicChatLocked(stagedChat)
	if hasTopicDoneKV {
		sp.applyCommittedTopicDoneLocked(doneTopic, doneAt, true, "")
	}
	sp.markTopicMetaSavedLocked(extraKV)
	sp.applyAutoPickChangesLocked(autoChanges)
	sp.st.trim()
	sp.pruneSearchHashesLocked()
	sp.dirty, sp.deletedTimers = false, nil
	return nil
}

// pendingLocked computes unanswered chat cards eligible for reminders.
// An item resolves when the human dismisses it, quotes it with an answer,
// or when its associated task ends the wait.
// Ones older than the entries in memory are held (pending_hold.go).
func (sp *Super) pendingLocked(now time.Time) []PendingItem {
	return sp.pendingForScopeLocked(now, true)
}

type indexedQuote struct {
	idx   int
	entry *Entry
}

func (sp *Super) pendingIndexesLocked() (map[string][]indexedQuote, map[string]*TaskFollowup) {
	var quotes map[string][]indexedQuote
	for i, e := range sp.st.Entries {
		if id := chatQuote(e); id != "" {
			if quotes == nil {
				quotes = make(map[string][]indexedQuote)
			}
			quotes[id] = append(quotes[id], indexedQuote{idx: i, entry: e})
		}
	}
	var tasks map[string]*TaskFollowup
	if len(sp.st.TaskFollowups) > 0 {
		tasks = make(map[string]*TaskFollowup, len(sp.st.TaskFollowups))
		for _, task := range sp.st.TaskFollowups {
			if task.Decision != "" {
				if _, exists := tasks[task.Decision]; !exists {
					tasks[task.Decision] = task
				}
			}
			for _, past := range task.PastDecisions {
				if past != "" {
					if _, exists := tasks[past]; !exists {
						tasks[past] = task
					}
				}
			}
		}
	}
	return quotes, tasks
}

func decisionReplyIndexed(prompt *Entry, minIdx int, replies []indexedQuote) *Entry {
	if len(replies) == 0 {
		return nil
	}
	options := cleanOptions(prompt.Options)
	for _, r := range replies {
		if r.idx <= minIdx {
			continue
		}
		reply := r.entry
		if len(options) == 0 || (reply.Answer && prompt.Tone != "leader-decision") || slices.Contains(options, strings.TrimSpace(reply.Text)) {
			return reply
		}
	}
	return nil
}

func (sp *Super) waitsIndexedLocked(i int, now time.Time, quotes map[string][]indexedQuote, tasks map[string]*TaskFollowup) bool {
	e := sp.st.Entries[i]
	if e.Tone == dreamSkillCard {
		status, _, err := sp.dreamSkillOutcomeLocked(e.ID)
		return err != nil || status == decisionOpen
	}
	if e.Tone == "leader-decision" {
		return sp.leaderDecisionPendingLocked(e)
	}
	if !askEntry(e) || sp.st.Dismissed[e.ID] || (!sp.st.isDeferred(e.ID) && askExpired(e, now)) || e.AutoPick != nil && e.AutoPick.State == autoPickFired {
		return false
	}
	return !tasks[e.ID].settledDecision(e.ID) && decisionReplyIndexed(e, i, quotes[e.ID]) == nil
}

func (sp *Super) heldWaitsIndexedLocked(e *Entry, now time.Time, quotes map[string][]indexedQuote, tasks map[string]*TaskFollowup) bool {
	if e.Tone == dreamSkillCard {
		status, _, err := sp.dreamSkillOutcomeLocked(e.ID)
		return err != nil || status == decisionOpen
	}
	if e.Tone == "leader-decision" {
		return sp.leaderDecisionPendingLocked(e)
	}
	return !sp.st.Dismissed[e.ID] && (sp.st.isDeferred(e.ID) || !askExpired(e, now)) &&
		decisionReplyIndexed(e, -1, quotes[e.ID]) == nil &&
		!(e.AutoPick != nil && e.AutoPick.State == autoPickFired) &&
		!tasks[e.ID].settledDecision(e.ID)
}

func (sp *Super) pendingBothScopesLocked(now time.Time) (mainItems, otherItems []PendingItem) {
	quotes, tasks := sp.pendingIndexesLocked()
	var mainOut, otherOut []PendingItem
	seenMain := map[string]bool{}
	seenOther := map[string]bool{}
	for i, e := range sp.st.Entries {
		if sp.st.isDeferred(e.ID) || !sp.waitsIndexedLocked(i, now, quotes, tasks) {
			continue
		}
		item := sp.pendingItemLocked(e)
		if isMainThread(e.Thread) {
			mainOut = append(mainOut, item)
			seenMain[e.ID] = true
		} else {
			otherOut = append(otherOut, item)
			seenOther[e.ID] = true
		}
	}
	var heldMain, heldOther []PendingItem
	for _, id := range sp.st.Held {
		if sp.st.isDeferred(id) {
			continue
		}
		if e := sp.heldEntryLocked(id); e != nil {
			isMain := isMainThread(e.Thread)
			if isMain && seenMain[id] || !isMain && seenOther[id] {
				continue
			}
			if sp.heldWaitsIndexedLocked(e, now, quotes, tasks) {
				item := sp.pendingItemLocked(e)
				if isMain {
					heldMain = append(heldMain, item)
				} else {
					heldOther = append(heldOther, item)
				}
			}
		}
	}
	return append(heldMain, mainOut...), append(heldOther, otherOut...)
}

func (sp *Super) pendingForScopeLocked(now time.Time, main bool) []PendingItem {
	mainItems, otherItems := sp.pendingBothScopesLocked(now)
	if main {
		return mainItems
	}
	return otherItems
}

func (sp *Super) pendingItemLocked(e *Entry) PendingItem {
	opts := cleanOptions(e.Options)
	return PendingItem{
		dreamSkill:    e.Tone == dreamSkillCard,
		RequireChoice: e.requiresChoice(),
		ID:            e.ID,
		At:            e.At,
		Summary:       pendingSummary(e.Text, opts),
		Options:       opts,
		Check:         e.Check,
		Explicit:      true,
		Task:          entryTask(e),
		AutoPick:      sp.pendingAutoPickLocked(e),
	}
}

// replyLocked finds the user's first explicit answer to Entries[i].
func (sp *Super) replyLocked(i int) *Entry {
	return decisionReply(sp.st.Entries[i], sp.st.Entries[i+1:])
}

func chatQuote(e *Entry) string {
	if !e.Removed && e.Role == "user" && (e.Thread == "" || e.Thread == mainThread) && e.Re != nil {
		return e.Re.Entry
	}
	return ""
}

func decisionReply(prompt *Entry, replies []*Entry) *Entry {
	options := cleanOptions(prompt.Options)
	for _, reply := range replies {
		if chatQuote(reply) == prompt.ID && (len(options) == 0 || (reply.Answer && prompt.Tone != "leader-decision") || slices.Contains(options, strings.TrimSpace(reply.Text))) {
			return reply
		}
	}
	return nil
}

var (
	pendingFenceRe = regexp.MustCompile("(?s)```.*?```")
	pendingImgRe   = regexp.MustCompile(`\[image:[^\]]+\]`)
	pendingLinkRe  = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\n]+\)`)
	pendingListRe  = regexp.MustCompile(`^\s*(?:[#>*•\-]+|\d+[.)])\s+`)
)

func pendingSummary(text string, opts []string) string {
	s := pendingFenceRe.ReplaceAllString(text, " ")
	s = pendingImgRe.ReplaceAllString(s, " ")
	s = pendingLinkRe.ReplaceAllString(s, "$1")
	var parts []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(pendingListRe.ReplaceAllString(l, ""))
		l = strings.TrimSpace(mdMarks.Replace(l))
		if l != "" {
			parts = append(parts, l)
		}
	}
	out := oneLine(strings.Join(parts, " "))
	if out == "" {
		out = strings.Join(opts, " / ")
	}
	if out == "" {
		out = oneLine(text)
	}
	return clip(out, 120)
}

// humanText is your message as you wrote it: without the attachment list and
// the notes the hub adds for Duomu.
func humanText(t string) string {
	if i := strings.Index(t, "\n\n[The human picked"); i >= 0 {
		t = t[:i]
	}
	if i := strings.LastIndex(t, "附件：\n"); i >= 0 {
		t = strings.TrimSpace(t[:i]) + " 📎"
	}
	return strings.TrimSpace(t)
}
