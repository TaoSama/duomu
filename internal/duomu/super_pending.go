package duomu

import (
	"context"
	"database/sql"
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

// quoteLocked finds what a reply's --re points at: an event Collie was given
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

// sayQuoteLocked is a chat message the human answers: one of Collie's, or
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

// PendingItem is one Collie message in chat:main (--opt or --check) that still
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
	Task          string           `json:"task,omitempty"`     // the worker it is about, or Collie
	AutoPick      *AutoPickPending `json:"auto_pick,omitempty"`
}

// PinnedItem is one message in chat:main pinned by the human or by leader
// auto-pin. Unlike PendingItem, pins never expire on a 7-day timer and stay
// until unpinned; Auto pins carry an ownership mark the client reconciles.
// Deferred marks a pending confirmation moved to Pinned so its options stay
// clickable while every reminder channel is silenced.
type PinnedItem struct {
	ID            string    `json:"id"`
	At            time.Time `json:"at"`
	Summary       string    `json:"summary"`
	Role          string    `json:"role"`
	Auto          bool      `json:"auto,omitempty"`
	Deferred      bool      `json:"deferred,omitempty"`
	Options       []string  `json:"options,omitempty"`
	Check         bool      `json:"check,omitempty"`
	RequireChoice bool      `json:"require_choice,omitempty"`
	Pane          string    `json:"pane,omitempty"`
	Sig           string    `json:"sig,omitempty"`
}

const panePinPrefix = "pane:"

func panePinID(pane string) string {
	return panePinPrefix + strings.TrimSpace(pane)
}

// trimPinnedPreferringDeferred caps pinned to at most limit items while
// preserving chronological order and evicting non-deferred pins before any
// deferred confirmation card.
func trimPinnedPreferringDeferred(pinned []string, deferred map[string]bool, limit int) (kept, evicted []string) {
	if limit <= 0 || len(pinned) <= limit {
		return append([]string(nil), pinned...), nil
	}
	dropCount := len(pinned) - limit
	dropIdx := make(map[string]bool, dropCount)
	for _, id := range pinned {
		if len(dropIdx) >= dropCount {
			break
		}
		if !deferred[id] {
			dropIdx[id] = true
		}
	}
	for _, id := range pinned {
		if len(dropIdx) >= dropCount {
			break
		}
		if !dropIdx[id] {
			dropIdx[id] = true
		}
	}
	kept = make([]string, 0, limit)
	evicted = make([]string, 0, dropCount)
	for _, id := range pinned {
		if dropIdx[id] {
			evicted = append(evicted, id)
		} else {
			kept = append(kept, id)
		}
	}
	return kept, evicted
}

var (
	errPinNotFound    = errors.New("找不到这条可钉住的消息")
	errDeferNotFound  = errors.New("找不到这条可钉住的消息")
	errDeferSettled   = errors.New("这条确认已经处理")
	errAskProbeFailed = errors.New("无法读取当前审批状态，请重试")
)

type deferPendingResult struct {
	Deferred          bool `json:"deferred"`
	Pinned            bool `json:"pinned"`
	AutoPickCancelled bool `json:"auto_pick_cancelled,omitempty"`
	Restored          bool `json:"restored,omitempty"`
}

type deferredPinClear struct {
	id       string
	pinned   []string
	pinAuto  map[string]bool
	deferred map[string]bool
}

func (sp *Super) prepareDeferredPinClearLocked(id string) *deferredPinClear {
	id = strings.TrimSpace(id)
	if id == "" || !sp.st.Deferred[id] {
		return nil
	}
	pinned := make([]string, 0, len(sp.st.Pinned))
	for _, pid := range sp.st.Pinned {
		if pid != id {
			pinned = append(pinned, pid)
		}
	}
	pinAuto := make(map[string]bool, len(sp.st.PinAuto))
	for _, pid := range pinned {
		if sp.st.PinAuto[pid] {
			pinAuto[pid] = true
		}
	}
	deferred := make(map[string]bool, len(sp.st.Deferred))
	for _, pid := range pinned {
		if sp.st.Deferred[pid] {
			deferred[pid] = true
		}
	}
	return &deferredPinClear{id: id, pinned: pinned, pinAuto: pinAuto, deferred: deferred}
}

func (c *deferredPinClear) writeTx(tx *sql.Tx) error {
	if c == nil || tx == nil {
		return nil
	}
	pinnedJSON, err := json.Marshal(c.pinned)
	if err != nil {
		return err
	}
	pinAutoJSON, err := json.Marshal(c.pinAuto)
	if err != nil {
		return err
	}
	deferredJSON, err := json.Marshal(c.deferred)
	if err != nil {
		return err
	}
	for k, v := range map[string]string{
		"pinned":           string(pinnedJSON),
		"pin_auto":         string(pinAutoJSON),
		"deferred_pending": string(deferredJSON),
	} {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v); err != nil {
			return err
		}
	}
	return nil
}

func (c *deferredPinClear) applyLocked(sp *Super) {
	if c == nil {
		return
	}
	sp.st.Pinned = c.pinned
	sp.st.PinAuto = c.pinAuto
	sp.st.Deferred = c.deferred
	delete(sp.pinnedCache, c.id)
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
	if !pinned && strings.HasPrefix(id, panePinPrefix) {
		pane := strings.TrimPrefix(id, panePinPrefix)
		_, err = sp.deferAskLocked(pane, "", "", false, "", nil, false, sp.now())
		sp.mu.Unlock()
		return false, err
	}
	if !pinned && sp.st.Deferred[id] {
		_, err = sp.deferPendingLocked(id, false)
		hasDB := sp.db != nil
		sp.mu.Unlock()
		if err == nil && hasDB {
			sp.refreshEntrySearchDoc(id)
		}
		return false, err
	}
	idx := slices.Index(sp.st.Pinned, id)
	changed := false
	now := sp.now()
	nextPinned := append([]string(nil), sp.st.Pinned...)
	nextPinAuto := make(map[string]bool, len(sp.st.PinAuto)+1)
	for k, on := range sp.st.PinAuto {
		if on {
			nextPinAuto[k] = true
		}
	}
	nextDeferred := make(map[string]bool, len(sp.st.Deferred))
	for k, on := range sp.st.Deferred {
		if on {
			nextDeferred[k] = true
		}
	}
	nextPendingResumed := make(map[string]time.Time, len(sp.st.PendingResumed))
	for k, at := range sp.st.PendingResumed {
		if !at.IsZero() && !sp.st.Dismissed[k] {
			nextPendingResumed[k] = at
		}
	}
	nextMuted := make(map[string]MutedAsk, len(sp.st.MutedAsks))
	for k, v := range sp.st.MutedAsks {
		nextMuted[k] = v
	}
	nextHeld := append([]string(nil), sp.st.Held...)
	var (
		evicted            []string
		evictedOpenEntries []string
		evictedOpenPanes   []string
		dropHeld           []string
		restoreHeldEntries []*Entry
	)
	if pinned {
		if idx < 0 {
			if source == pinSourceAuto && sp.livePinCountLocked() >= maxPinned {
				sp.mu.Unlock()
				return true, nil
			}
			if sp.entryForPinLocked(id) == nil {
				sp.mu.Unlock()
				return false, errPinNotFound
			}
			nextPinned = append(nextPinned, id)
			if len(nextPinned) > maxPinned {
				nextPinned, evicted, evictedOpenEntries, evictedOpenPanes = sp.capPinnedLocked(nextPinned, nextDeferred, nextMuted)
				for _, drop := range evicted {
					delete(nextPinAuto, drop)
					delete(nextDeferred, drop)
					if strings.HasPrefix(drop, panePinPrefix) {
						delete(nextMuted, strings.TrimPrefix(drop, panePinPrefix))
					}
				}
				for _, evPane := range evictedOpenPanes {
					delete(nextMuted, evPane)
				}
				for _, drop := range evictedOpenEntries {
					nextPendingResumed[drop] = now
					de, dIdx := sp.entryLocked(drop)
					if de == nil {
						de = sp.entryForPinLocked(drop)
						dIdx = -1
					}
					if de != nil && (dIdx < 0 || dIdx < len(sp.st.Entries)-keepEntries) && askEntry(de) {
						restoreHeldEntries = append(restoreHeldEntries, de)
					}
				}
			}
			// Ownership is decided at creation: a later auto request must never
			// overwrite a pin the human (or another device) made manually.
			if source == pinSourceAuto {
				nextPinAuto[id] = true
			}
			changed = true
		}
		if source != pinSourceAuto && nextPinAuto[id] {
			delete(nextPinAuto, id)
			changed = true
		}
	} else if idx >= 0 {
		nextPinned = slices.Delete(nextPinned, idx, idx+1)
		delete(nextPinAuto, id)
		delete(nextDeferred, id)
		changed = true
	}
	if !changed {
		sp.mu.Unlock()
		return false, nil
	}
	nextHeld, dropHeld = sp.nextHeldWithResumedLocked(now, sp.st.Dismissed, nextDeferred, nextPendingResumed, sp.peekHeldEntryLocked)
	for _, re := range restoreHeldEntries {
		if re == nil || slices.Contains(nextHeld, re.ID) {
			continue
		}
		nextHeld = append(nextHeld, re.ID)
	}
	if n := len(nextHeld); n > maxHeld {
		dropHeld = append(dropHeld, nextHeld[:n-maxHeld]...)
		nextHeld = nextHeld[n-maxHeld:]
	}
	hasDB := sp.db != nil
	if hasDB {
		stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
		if err != nil {
			sp.mu.Unlock()
			return false, err
		}
		nextState := *sp.st
		nextState.Pinned = nextPinned
		nextState.PinAuto = nextPinAuto
		nextState.Deferred = nextDeferred
		nextState.PendingResumed = nextPendingResumed
		nextState.Held = nextHeld
		nextState.MutedAsks = nextMuted
		if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes, nil); err != nil {
			sp.mu.Unlock()
			return false, err
		}
		sp.applyCommittedTopicChatLocked(stagedChat)
		sp.markTopicMetaSavedLocked(extraKV)
		sp.dirty, sp.deletedTimers = false, nil
	} else {
		sp.dirty = true
	}
	sp.st.Pinned = nextPinned
	sp.st.PinAuto = nextPinAuto
	sp.st.Deferred = nextDeferred
	sp.st.PendingResumed = nextPendingResumed
	sp.st.Held = nextHeld
	sp.st.MutedAsks = nextMuted
	for _, drop := range evicted {
		delete(sp.pinnedCache, drop)
	}
	if !pinned {
		delete(sp.pinnedCache, id)
	}
	for _, dropID := range dropHeld {
		delete(sp.heldCache, dropID)
	}
	for _, re := range restoreHeldEntries {
		if re != nil && slices.Contains(sp.st.Held, re.ID) {
			sp.cacheHeldEntryLocked(re.ID, re)
		}
	}
	if hasDB {
		sp.cacheHeldBeforeTrimLocked(sp.st.Held)
		sp.st.trim()
		sp.pruneSearchHashesLocked()
	}
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
	if hasDB {
		sp.refreshEntrySearchDoc(id)
	}
	return false, nil
}

func (sp *Super) isDeferredOpenLocked(e *Entry) bool {
	if e == nil || !sp.st.Deferred[e.ID] {
		return false
	}
	if e.Tone == dreamSkillCard {
		status, _, err := sp.dreamSkillOutcomeLocked(e.ID)
		return err != nil || status == decisionOpen
	}
	if e.Tone == "leader-decision" {
		return sp.leaderDecisionPendingLocked(e)
	}
	if !askEntry(e) || sp.st.Dismissed[e.ID] || (e.AutoPick != nil && e.AutoPick.State == autoPickFired) {
		return false
	}
	if sp.taskForDecisionLocked(e.ID).settledDecision(e.ID) {
		return false
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if sp.st.Entries[i].ID == e.ID {
			return sp.replyLocked(i) == nil
		}
	}
	return decisionReply(e, sp.quotesLocked()[e.ID]) == nil
}

func (sp *Super) deferredDecisionOpenLocked(id string) bool {
	if id == "" || !sp.st.Deferred[id] {
		return false
	}
	e := sp.entryForPinLocked(id)
	if e == nil {
		e, _ = sp.entryLocked(id)
	}
	return sp.isDeferredOpenLocked(e)
}

func (sp *Super) canDeferLocked(e *Entry, idx int, now time.Time) bool {
	if !pinnableEntry(e) {
		return false
	}
	if e.Tone == dreamSkillCard {
		status, _, err := sp.dreamSkillOutcomeLocked(e.ID)
		return err != nil || status == decisionOpen
	}
	if e.Tone == "leader-decision" {
		return sp.leaderDecisionPendingLocked(e)
	}
	if !askEntry(e) {
		return false
	}
	if idx >= 0 {
		return sp.waitsLocked(idx, now)
	}
	return sp.heldLocked(e.ID) && sp.heldWaitsLocked(e, now, sp.quotesLocked())
}

// DeferPending moves an open pending confirmation into Pinned+Deferred (muting
// all reminders and atomically cancelling any scheduled AutoPick countdown), or
// unpins it and restores it back to pending when deferred is false.
func (sp *Super) DeferPending(id string, deferred bool) (deferPendingResult, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return deferPendingResult{}, errors.New("id is required")
	}
	sp.mu.Lock()
	res, err := sp.deferPendingLocked(id, deferred)
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if err == nil && hasDB {
		sp.refreshEntrySearchDoc(id)
	}
	return res, err
}

func (sp *Super) cacheHeldBeforeTrimLocked(held []string) {
	cutoff := len(sp.st.Entries) - keepEntries
	if cutoff <= 0 || len(held) == 0 {
		return
	}
	heldSet := make(map[string]bool, len(held))
	for _, id := range held {
		heldSet[id] = true
	}
	for _, e := range sp.st.Entries[:cutoff] {
		if e != nil && heldSet[e.ID] && askEntry(e) {
			sp.cacheHeldEntryLocked(e.ID, e)
		}
	}
}

func (sp *Super) isDeferredPaneOpenLocked(pane string, muted map[string]MutedAsk) bool {
	if pane == "" {
		return false
	}
	ma, ok := muted[pane]
	if !ok || !ma.Deferred || ma.Sig == "" {
		return false
	}
	if last := sp.lastAskLocked(pane); last != nil {
		if w := sp.st.Workers[last.Ref]; w != nil && w.Ended {
			return false
		}
		if last.Ask.Sig == ma.Sig {
			return last.Ask.Done == nil
		}
		if ma.PriorAskID != "" && idNum(last.ID) <= idNum(ma.PriorAskID) {
			return true
		}
		return false
	}
	return true
}

func (sp *Super) livePinCountLocked() int {
	n := 0
	for _, id := range sp.st.Pinned {
		if strings.HasPrefix(id, panePinPrefix) {
			if sp.isDeferredPaneOpenLocked(strings.TrimPrefix(id, panePinPrefix), sp.st.MutedAsks) {
				n++
			}
			continue
		}
		n++
	}
	return n
}

func (sp *Super) capPinnedLocked(pinned []string, deferred map[string]bool, muted map[string]MutedAsk) (kept, evicted, evictedOpenEntries, evictedOpenPanes []string) {
	// Drop any already-settled/stale pane pins first so dead pane records never
	// waste a slot or evict an active pin.
	cleaned := make([]string, 0, len(pinned))
	for i, id := range pinned {
		if i < len(pinned)-1 && strings.HasPrefix(id, panePinPrefix) {
			pane := strings.TrimPrefix(id, panePinPrefix)
			if !sp.isDeferredPaneOpenLocked(pane, muted) {
				evicted = append(evicted, id)
				continue
			}
		}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) <= maxPinned {
		return cleaned, evicted, nil, nil
	}
	// Never evict the newly appended pin at the tail; select eviction victims
	// from existing entries, preferring non-deferred pins before open deferred ones.
	tail := cleaned[len(cleaned)-1]
	existing := cleaned[:len(cleaned)-1]
	openDeferred := make(map[string]bool, len(deferred)+len(muted))
	for _, id := range existing {
		if strings.HasPrefix(id, panePinPrefix) {
			if sp.isDeferredPaneOpenLocked(strings.TrimPrefix(id, panePinPrefix), muted) {
				openDeferred[id] = true
			}
			continue
		}
		if deferred[id] && sp.deferredDecisionOpenLocked(id) {
			openDeferred[id] = true
		}
	}
	keptExisting, ev := trimPinnedPreferringDeferred(existing, openDeferred, maxPinned-1)
	kept = append(keptExisting, tail)
	evicted = append(evicted, ev...)
	for _, id := range ev {
		if !openDeferred[id] {
			continue
		}
		if strings.HasPrefix(id, panePinPrefix) {
			evictedOpenPanes = append(evictedOpenPanes, strings.TrimPrefix(id, panePinPrefix))
		} else {
			evictedOpenEntries = append(evictedOpenEntries, id)
		}
	}
	return kept, evicted, evictedOpenEntries, evictedOpenPanes
}

func (sp *Super) deferPendingLocked(id string, deferred bool) (deferPendingResult, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return deferPendingResult{}, errors.New("id is required")
	}
	now := sp.now()
	if strings.HasPrefix(id, panePinPrefix) {
		pane := strings.TrimPrefix(id, panePinPrefix)
		return sp.deferAskLocked(pane, "", "", false, "", nil, deferred, now)
	}
	if deferred {
		if sp.st.Deferred[id] && slices.Contains(sp.st.Pinned, id) {
			return deferPendingResult{Deferred: true, Pinned: true}, nil
		}
		e, idx := sp.entryLocked(id)
		if e == nil {
			return deferPendingResult{}, errDeferNotFound
		}
		// Dialog entries from managed worker panes delegate to pane ask deferral.
		if e.Ask != nil {
			if e.Ask.Done != nil || e.quietAsk() {
				return deferPendingResult{}, errDeferSettled
			}
			if w := sp.st.Workers[e.Ref]; w == nil || w.Ended {
				return deferPendingResult{}, errDeferSettled
			}
			return sp.deferAskLocked(e.Ask.Pane, e.Ask.Sig, "", false, entryTask(e)+" 需要你确认", e.Ask.Choices, true, now)
		}
		if !sp.canDeferLocked(e, idx, now) {
			return deferPendingResult{}, errDeferSettled
		}
		return sp.commitDeferPendingLocked(id, e, idx, true, now)
	}
	if !sp.st.Deferred[id] {
		if e, _ := sp.entryLocked(id); e != nil && e.Ask != nil {
			return sp.deferAskLocked(e.Ask.Pane, e.Ask.Sig, "", false, "", nil, false, now)
		}
		return deferPendingResult{Deferred: false, Pinned: slices.Contains(sp.st.Pinned, id)}, nil
	}
	e, idx := sp.entryLocked(id)
	if e == nil {
		e = sp.entryForPinLocked(id)
	}
	return sp.commitDeferPendingLocked(id, e, idx, false, now)
}

func (sp *Super) commitDeferPendingLocked(id string, e *Entry, idx int, deferred bool, now time.Time) (deferPendingResult, error) {
	nextPinned := append([]string(nil), sp.st.Pinned...)
	nextPinAuto := make(map[string]bool, len(sp.st.PinAuto))
	for k, on := range sp.st.PinAuto {
		if on {
			nextPinAuto[k] = true
		}
	}
	nextDeferred := make(map[string]bool, len(sp.st.Deferred)+1)
	for k, on := range sp.st.Deferred {
		if on {
			nextDeferred[k] = true
		}
	}
	nextPendingResumed := make(map[string]time.Time, len(sp.st.PendingResumed)+1)
	for k, at := range sp.st.PendingResumed {
		if !at.IsZero() && !sp.st.Dismissed[k] {
			nextPendingResumed[k] = at
		}
	}
	nextMuted := make(map[string]MutedAsk, len(sp.st.MutedAsks))
	for k, v := range sp.st.MutedAsks {
		nextMuted[k] = v
	}
	var evicted, evictedOpenDeferred, evictedOpenPanes []string
	var autoChanges *autoPickChanges
	if deferred {
		if !slices.Contains(nextPinned, id) {
			nextPinned = append(nextPinned, id)
			if len(nextPinned) > maxPinned {
				nextPinned, evicted, evictedOpenDeferred, evictedOpenPanes = sp.capPinnedLocked(nextPinned, nextDeferred, nextMuted)
				for _, drop := range evicted {
					delete(nextPinAuto, drop)
					delete(nextDeferred, drop)
					if strings.HasPrefix(drop, panePinPrefix) {
						delete(nextMuted, strings.TrimPrefix(drop, panePinPrefix))
					}
				}
				for _, evPane := range evictedOpenPanes {
					delete(nextMuted, evPane)
				}
			}
		}
		delete(nextPinAuto, id)
		delete(nextPendingResumed, id)
		nextDeferred[id] = true
		autoChanges = sp.autoPickCancellationChangesLocked(id, "defer", now)
	} else {
		if pIdx := slices.Index(nextPinned, id); pIdx >= 0 {
			nextPinned = slices.Delete(nextPinned, pIdx, pIdx+1)
		}
		delete(nextPinAuto, id)
		delete(nextDeferred, id)
		// Grant a fresh pendingMaxAge window when restoring an open deferred card
		// so cards deferred longer than 7 days do not immediately expire on unpin.
		if e != nil && !e.Check && sp.isDeferredOpenLocked(e) {
			nextPendingResumed[id] = now
		}
	}

	var restoreHeldEntries []*Entry
	for _, dropID := range evictedOpenDeferred {
		nextPendingResumed[dropID] = now
		de, dIdx := sp.entryLocked(dropID)
		if de == nil {
			de = sp.entryForPinLocked(dropID)
			dIdx = -1
		}
		if de != nil && (dIdx < 0 || dIdx < len(sp.st.Entries)-keepEntries) && askEntry(de) {
			restoreHeldEntries = append(restoreHeldEntries, de)
		}
	}

	nextHeld, dropHeld := sp.nextHeldWithResumedLocked(now, sp.st.Dismissed, nextDeferred, nextPendingResumed, sp.peekHeldEntryLocked)
	restored := false
	if !deferred && e != nil {
		if idx >= 0 {
			restored = sp.waitsWithResumedLocked(idx, now, sp.st.Dismissed, nextDeferred, nextPendingResumed)
		} else if askEntry(e) && sp.heldWaitsWithResumedLocked(e, now, sp.quotesLocked(), sp.st.Dismissed, nextDeferred, nextPendingResumed) {
			restored = true
			restoreHeldEntries = append(restoreHeldEntries, e)
		}
	}
	for _, re := range restoreHeldEntries {
		if re == nil || slices.Contains(nextHeld, re.ID) {
			continue
		}
		nextHeld = append(nextHeld, re.ID)
	}
	if n := len(nextHeld); n > maxHeld {
		dropHeld = append(dropHeld, nextHeld[:n-maxHeld]...)
		nextHeld = nextHeld[n-maxHeld:]
	}

	if sp.db != nil {
		stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
		if err != nil {
			return deferPendingResult{}, err
		}
		nextState := *sp.st
		nextState.Pinned = nextPinned
		nextState.PinAuto = nextPinAuto
		nextState.Deferred = nextDeferred
		nextState.PendingResumed = nextPendingResumed
		nextState.Held = nextHeld
		nextState.MutedAsks = nextMuted
		if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes, autoChanges); err != nil {
			return deferPendingResult{}, err
		}
		sp.applyCommittedTopicChatLocked(stagedChat)
		sp.markTopicMetaSavedLocked(extraKV)
		sp.dirty, sp.deletedTimers = false, nil
	} else {
		sp.dirty = true
	}

	sp.st.Pinned = nextPinned
	sp.st.PinAuto = nextPinAuto
	sp.st.Deferred = nextDeferred
	sp.st.PendingResumed = nextPendingResumed
	sp.st.Held = nextHeld
	sp.st.MutedAsks = nextMuted
	for _, dropID := range dropHeld {
		delete(sp.heldCache, dropID)
	}
	for _, dropID := range evicted {
		delete(sp.pinnedCache, dropID)
	}
	if deferred {
		if sp.pinnedCache == nil {
			sp.pinnedCache = map[string]*Entry{}
		}
		if e != nil {
			sp.pinnedCache[id] = e
		}
	} else {
		delete(sp.pinnedCache, id)
	}
	for _, re := range restoreHeldEntries {
		if re != nil && slices.Contains(sp.st.Held, re.ID) {
			sp.cacheHeldEntryLocked(re.ID, re)
		}
	}
	sp.applyAutoPickChangesLocked(autoChanges)
	if sp.db != nil {
		sp.cacheHeldBeforeTrimLocked(sp.st.Held)
		sp.st.trim()
		sp.pruneSearchHashesLocked()
	}
	sp.notifySubscribersLocked()
	return deferPendingResult{
		Deferred:          deferred,
		Pinned:            deferred,
		AutoPickCancelled: autoChanges != nil,
		Restored:          restored,
	}, nil
}

// DeferAsk defers a blocked managed worker or external session pane approval
// dialog into Pinned (reusing MutedAsks fingerprint validation so every
// reminder channel is silenced while terminal choices stay clickable), or
// restores it back to active pending reminders when deferred is false.
func (sp *Super) DeferAsk(ctx context.Context, pane, sig, summary string, choices []string, deferred bool) (deferPendingResult, error) {
	pane = strings.TrimSpace(pane)
	if pane == "" {
		return deferPendingResult{}, errors.New("pane is required")
	}
	sig = strings.TrimSpace(sig)
	summary = strings.TrimSpace(summary)
	liveSig := ""
	hasLiveProbe := false
	if deferred && sp.s != nil && sp.s.herdr != nil {
		hasLiveProbe = true
		got, ok, err := sp.s.readLiveApprovalSigErr(ctx, pane)
		if err != nil {
			return deferPendingResult{}, errAskProbeFailed
		}
		if !ok || got == "" {
			return deferPendingResult{}, errDeferSettled
		}
		liveSig = got
	}
	sp.mu.Lock()
	res, err := sp.deferAskLocked(pane, sig, liveSig, hasLiveProbe, summary, choices, deferred, sp.now())
	sp.mu.Unlock()
	return res, err
}

func (sp *Super) deferAskLocked(pane, sig, liveSig string, hasLiveProbe bool, summary string, choices []string, deferred bool, now time.Time) (deferPendingResult, error) {
	pane = strings.TrimSpace(pane)
	if pane == "" {
		return deferPendingResult{}, errors.New("pane is required")
	}
	sig = strings.TrimSpace(sig)
	pid := panePinID(pane)

	nextPinned := append([]string(nil), sp.st.Pinned...)
	nextPinAuto := make(map[string]bool, len(sp.st.PinAuto))
	for k, on := range sp.st.PinAuto {
		if on {
			nextPinAuto[k] = true
		}
	}
	nextDeferred := make(map[string]bool, len(sp.st.Deferred)+1)
	for k, on := range sp.st.Deferred {
		if on {
			nextDeferred[k] = true
		}
	}
	nextPendingResumed := make(map[string]time.Time, len(sp.st.PendingResumed))
	for k, at := range sp.st.PendingResumed {
		if !at.IsZero() && !sp.st.Dismissed[k] {
			nextPendingResumed[k] = at
		}
	}
	nextMuted := make(map[string]MutedAsk, len(sp.st.MutedAsks)+1)
	for k, v := range sp.st.MutedAsks {
		nextMuted[k] = v
	}
	var (
		evicted            []string
		evictedOpenEntries []string
		evictedOpenPanes   []string
		dropHeld           []string
		restoreHeldEntries []*Entry
	)
	restored := false
	if deferred {
		last := sp.lastAskLocked(pane)
		priorAskID := ""
		if hasLiveProbe {
			if liveSig == "" {
				return deferPendingResult{}, errDeferSettled
			}
			if sig != "" && sig != liveSig {
				return deferPendingResult{}, errDeferSettled
			}
			if last != nil {
				if w := sp.st.Workers[last.Ref]; w != nil && w.Ended {
					return deferPendingResult{}, errDeferSettled
				}
				if last.Ask.Sig != liveSig {
					priorAskID = last.ID
				}
			}
			sig = liveSig
		} else {
			if existing, had := nextMuted[pane]; had && existing.Sig != "" && sig != "" && existing.Sig != sig {
				return deferPendingResult{}, errDeferSettled
			}
			if last != nil && (last.Ask.Done != nil || (sp.st.Workers[last.Ref] != nil && sp.st.Workers[last.Ref].Ended)) {
				return deferPendingResult{}, errDeferSettled
			}
			entrySig := sp.currentAskSigLocked(pane)
			if entrySig != "" {
				if sig != "" && sig != entrySig {
					return deferPendingResult{}, errDeferSettled
				}
				sig = entrySig
			} else if sig == "" {
				return deferPendingResult{}, errDeferSettled
			}
		}
		if summary == "" {
			if last != nil {
				summary = entryTask(last) + " 需要你确认"
			} else {
				summary = "终端审批待看"
			}
		}
		if len(choices) == 0 && last != nil && last.Ask.Sig == sig && len(last.Ask.Choices) > 0 {
			choices = slices.Clone(last.Ask.Choices)
		}
		nextMuted[pane] = MutedAsk{
			Sig:        sig,
			MutedAt:    now,
			Deferred:   true,
			Summary:    clip(oneLine(summary), 120),
			Choices:    cleanOptions(choices),
			PriorAskID: priorAskID,
		}
		if !slices.Contains(nextPinned, pid) {
			nextPinned = append(nextPinned, pid)
			if len(nextPinned) > maxPinned {
				nextPinned, evicted, evictedOpenEntries, evictedOpenPanes = sp.capPinnedLocked(nextPinned, nextDeferred, nextMuted)
				for _, drop := range evicted {
					delete(nextPinAuto, drop)
					delete(nextDeferred, drop)
					if strings.HasPrefix(drop, panePinPrefix) {
						delete(nextMuted, strings.TrimPrefix(drop, panePinPrefix))
					}
				}
				for _, evPane := range evictedOpenPanes {
					delete(nextMuted, evPane)
				}
				for _, drop := range evictedOpenEntries {
					nextPendingResumed[drop] = now
					de, dIdx := sp.entryLocked(drop)
					if de == nil {
						de = sp.entryForPinLocked(drop)
						dIdx = -1
					}
					if de != nil && (dIdx < 0 || dIdx < len(sp.st.Entries)-keepEntries) && askEntry(de) {
						restoreHeldEntries = append(restoreHeldEntries, de)
					}
				}
			}
		}
		delete(nextPinAuto, pid)
		nextDeferred[pid] = true
	} else {
		existing, had := nextMuted[pane]
		if !had {
			if pIdx := slices.Index(nextPinned, pid); pIdx < 0 && !nextDeferred[pid] {
				return deferPendingResult{Deferred: false, Pinned: false}, nil
			}
		} else {
			if sig != "" && existing.Sig != "" && existing.Sig != sig {
				return deferPendingResult{}, errDeferSettled
			}
			delete(nextMuted, pane)
			restored = true
		}
		if pIdx := slices.Index(nextPinned, pid); pIdx >= 0 {
			nextPinned = slices.Delete(nextPinned, pIdx, pIdx+1)
		}
		delete(nextPinAuto, pid)
		delete(nextDeferred, pid)
	}

	nextHeld, dropHeld := sp.nextHeldWithResumedLocked(now, sp.st.Dismissed, nextDeferred, nextPendingResumed, sp.peekHeldEntryLocked)
	for _, re := range restoreHeldEntries {
		if re == nil || slices.Contains(nextHeld, re.ID) {
			continue
		}
		nextHeld = append(nextHeld, re.ID)
	}
	if n := len(nextHeld); n > maxHeld {
		dropHeld = append(dropHeld, nextHeld[:n-maxHeld]...)
		nextHeld = nextHeld[n-maxHeld:]
	}

	if sp.db != nil {
		stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
		if err != nil {
			return deferPendingResult{}, err
		}
		nextState := *sp.st
		nextState.Pinned = nextPinned
		nextState.PinAuto = nextPinAuto
		nextState.Deferred = nextDeferred
		nextState.PendingResumed = nextPendingResumed
		nextState.Held = nextHeld
		nextState.MutedAsks = nextMuted
		if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes, nil); err != nil {
			return deferPendingResult{}, err
		}
		sp.applyCommittedTopicChatLocked(stagedChat)
		sp.markTopicMetaSavedLocked(extraKV)
		sp.dirty, sp.deletedTimers = false, nil
	} else {
		sp.dirty = true
	}
	sp.st.Pinned = nextPinned
	sp.st.PinAuto = nextPinAuto
	sp.st.Deferred = nextDeferred
	sp.st.PendingResumed = nextPendingResumed
	sp.st.Held = nextHeld
	sp.st.MutedAsks = nextMuted
	for _, drop := range evicted {
		delete(sp.pinnedCache, drop)
	}
	for _, dropID := range dropHeld {
		delete(sp.heldCache, dropID)
	}
	for _, re := range restoreHeldEntries {
		if re != nil && slices.Contains(sp.st.Held, re.ID) {
			sp.cacheHeldEntryLocked(re.ID, re)
		}
	}
	if sp.db != nil {
		sp.cacheHeldBeforeTrimLocked(sp.st.Held)
		sp.st.trim()
		sp.pruneSearchHashesLocked()
	}
	sp.notifySubscribersLocked()
	return deferPendingResult{
		Deferred: deferred,
		Pinned:   deferred,
		Restored: restored,
	}, nil
}

func (sp *Super) pinnedLocked() []PinnedItem {
	out := make([]PinnedItem, 0, len(sp.st.Pinned))
	for _, id := range sp.st.Pinned {
		if strings.HasPrefix(id, panePinPrefix) {
			pane := strings.TrimPrefix(id, panePinPrefix)
			if !sp.isDeferredPaneOpenLocked(pane, sp.st.MutedAsks) {
				continue
			}
			ma := sp.st.MutedAsks[pane]
			sum := ma.Summary
			if sum == "" {
				sum = "终端审批待看"
			}
			out = append(out, PinnedItem{
				ID:       id,
				At:       ma.MutedAt,
				Summary:  sum,
				Role:     "pane",
				Deferred: true,
				Options:  slices.Clone(ma.Choices),
				Pane:     pane,
				Sig:      ma.Sig,
			})
			continue
		}
		e := sp.entryForPinLocked(id)
		if e == nil {
			continue
		}
		sum := pendingSummary(e.Text, e.Options)
		if e.Role == "user" {
			sum = pendingSummary(humanText(e.Text), nil)
		}
		item := PinnedItem{
			ID:      e.ID,
			At:      e.At,
			Summary: sum,
			Role:    e.Role,
			Auto:    sp.st.PinAuto[e.ID],
		}
		if sp.isDeferredOpenLocked(e) {
			item.Deferred = true
			item.Options = cleanOptions(e.Options)
			item.Check = e.Check
			item.RequireChoice = e.requiresChoice()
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
	defer sp.mu.Unlock()
	return sp.dismissLocked(id)
}

func (sp *Super) dismissLocked(id string) error {
	id = strings.TrimSpace(id)
	if id == "" || sp.st.Dismissed[id] {
		return nil
	}
	now := sp.now()
	doneTopic, closesTopic := sp.dismissClosesTopicLocked(id, now)
	if sp.db != nil {
		if err := sp.commitDismissLocked(id, doneTopic, now, closesTopic); err != nil {
			return err
		}
		sp.notifySubscribersLocked()
		return nil
	}
	if sp.st.Dismissed == nil {
		sp.st.Dismissed = map[string]bool{}
	}
	sp.st.Dismissed[id] = true
	delete(sp.st.PendingResumed, id)
	if sp.st.Deferred[id] {
		delete(sp.st.Deferred, id)
		if pIdx := slices.Index(sp.st.Pinned, id); pIdx >= 0 {
			sp.st.Pinned = slices.Delete(sp.st.Pinned, pIdx, pIdx+1)
		}
		delete(sp.st.PinAuto, id)
		delete(sp.pinnedCache, id)
	}
	if closesTopic {
		sp.recordTopicDoneAtLocked(doneTopic, now)
	}
	sp.applyAutoPickChangesLocked(sp.autoPickCancellationChangesLocked(id, "dismiss", now))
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
	deferredClear := sp.prepareDeferredPinClearLocked(id)
	nextDeferred := sp.st.Deferred
	if deferredClear != nil {
		nextDeferred = deferredClear.deferred
	}
	nextHeld, dropHeld := sp.nextHeldWithStateLocked(doneAt, nextDismissed, nextDeferred, sp.peekHeldEntryLocked)
	nextState := *sp.st
	nextState.Dismissed = nextDismissed
	nextState.Held = nextHeld
	if deferredClear != nil {
		nextState.Pinned = deferredClear.pinned
		nextState.PinAuto = deferredClear.pinAuto
		nextState.Deferred = deferredClear.deferred
	}
	autoChanges := sp.autoPickCancellationChangesLocked(id, "dismiss", doneAt)
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes, autoChanges); err != nil {
		return err
	}
	sp.st.Dismissed = nextDismissed
	delete(sp.st.PendingResumed, id)
	sp.st.Held = nextHeld
	deferredClear.applyLocked(sp)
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

// pendingLocked computes unanswered --opt and --check Collie messages in chat:main.
// An item resolves when the human dismisses it, quotes it with an answer,
// or when its associated task ends the wait.
// Ones older than the entries in memory are held (pending_hold.go).
func (sp *Super) pendingLocked(now time.Time) []PendingItem {
	var out []PendingItem
	seen := map[string]bool{}
	for i, e := range sp.st.Entries {
		if sp.waitsLocked(i, now) {
			out = append(out, sp.pendingItemLocked(e))
			seen[e.ID] = true
		}
	}
	var held []PendingItem
	var quoted map[string][]*Entry
	if len(sp.st.Held) > 0 {
		quoted = sp.quotesLocked()
	}
	for _, id := range sp.st.Held {
		if e := sp.heldEntryLocked(id); e != nil && !seen[id] && sp.heldWaitsLocked(e, now, quoted) {
			held = append(held, sp.pendingItemLocked(e))
		}
	}
	return append(held, out...)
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
// the notes the hub adds for Collie.
func humanText(t string) string {
	if i := strings.Index(t, "\n\n[The human picked"); i >= 0 {
		t = t[:i]
	}
	if i := strings.LastIndex(t, "附件：\n"); i >= 0 {
		t = strings.TrimSpace(t[:i]) + " 📎"
	}
	return strings.TrimSpace(t)
}
