package duomu

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// What Duomu asked the human (--opt, --check) stays pending until they
// answer it, however much is said after: one that falls out of the entries
// kept in memory is held by ID (State.Held, saved with the rest). Those
// still waiting after a day come back once a day, as one reminder.

const (
	maxHeld = 200
	// remindAge: how long something waits before the daily reminder lists it.
	remindAge = 24 * time.Hour
	// remindList: summaries the reminder spells out; the rest are counted.
	remindList = 5
	// remindLookEvery: how often to look again for what has waited a day.
	remindLookEvery = 10 * time.Minute
)

// askEntry identifies a chat message asking for a choice or acknowledgement.
func askEntry(e *Entry) bool {
	return e != nil && e.ID != "" && e.Role == "collie" && !e.Removed && e.Ask == nil &&
		(len(cleanOptions(e.Options)) > 0 || e.Check)
}

// askExpired: a --opt question nobody answered for a week is dropped; a
// --check waits until it is seen.
func askExpired(e *Entry, now time.Time) bool {
	at := askExpiresAt(e)
	return at != nil && !now.IsZero() && now.After(*at)
}

// askExpiresAt is when askExpired drops the question; nil if it never does.
func askExpiresAt(e *Entry) *time.Time {
	at := e.At
	if e.ResumedAt != nil {
		at = *e.ResumedAt
	}
	if e.Check || at.IsZero() {
		return nil
	}
	at = at.Add(pendingMaxAge)
	return &at
}

// askExpiresAtLocked is when e stops waiting if nobody answers: never while it
// is deferred, nor for a card that is settled by its own rules.
func (sp *Super) askExpiresAtLocked(e *Entry) *time.Time {
	if sp.st.isDeferred(e.ID) || e.Tone == dreamSkillCard || e.Tone == "leader-decision" {
		return nil
	}
	return askExpiresAt(e)
}

// waitsLocked: the message at Entries[i] asks and is still unsettled.
func (sp *Super) waitsLocked(i int, now time.Time) bool {
	return sp.waitsWithDismissedLocked(i, now, sp.st.Dismissed)
}

func (sp *Super) waitsWithDismissedLocked(i int, now time.Time, dismissed map[string]bool) bool {
	e := sp.st.Entries[i]
	if e.Tone == dreamSkillCard {
		// A storage read failure keeps the card waiting: a later tick with a
		// healthy database can still resolve its real outcome.
		status, _, err := sp.dreamSkillOutcomeLocked(e.ID)
		return err != nil || status == decisionOpen
	}
	if e.Tone == "leader-decision" {
		return sp.leaderDecisionPendingLocked(e)
	}
	if !askEntry(e) || dismissed[e.ID] || (!sp.st.isDeferred(e.ID) && askExpired(e, now)) || e.AutoPick != nil && e.AutoPick.State == autoPickFired {
		return false
	}
	task := sp.taskForDecisionLocked(e.ID)
	return !task.settledDecision(e.ID) && sp.replyLocked(i) == nil
}

// heldWaitsLocked applies the same reply rules to messages held outside the live window.
func (sp *Super) heldWaitsLocked(e *Entry, now time.Time, quoted map[string][]*Entry) bool {
	return sp.heldWaitsWithDismissedLocked(e, now, quoted, sp.st.Dismissed)
}

func (sp *Super) heldWaitsWithDismissedLocked(e *Entry, now time.Time, quoted map[string][]*Entry, dismissed map[string]bool) bool {
	if e.Tone == dreamSkillCard {
		status, _, err := sp.dreamSkillOutcomeLocked(e.ID)
		return err != nil || status == decisionOpen
	}
	if e.Tone == "leader-decision" {
		return sp.leaderDecisionPendingLocked(e)
	}
	return !dismissed[e.ID] && (sp.st.isDeferred(e.ID) || !askExpired(e, now)) && decisionReply(e, quoted[e.ID]) == nil &&
		!(e.AutoPick != nil && e.AutoPick.State == autoPickFired) &&
		!sp.taskForDecisionLocked(e.ID).settledDecision(e.ID)
}

// quotesLocked groups the human's recent quotes so a later answer can settle
// a held card even after an earlier follow-up.
func (sp *Super) quotesLocked() map[string][]*Entry {
	out := map[string][]*Entry{}
	for _, e := range sp.st.Entries {
		if id := chatQuote(e); id != "" {
			out[id] = append(out[id], e)
		}
	}
	return out
}

// heldEntryLocked reads a held message, from SQLite the first time (nil,
// remembered, if it is gone or no longer asks).
func (sp *Super) heldEntryLocked(id string) *Entry {
	if e, ok := sp.heldCache[id]; ok {
		return e
	}
	e, _ := sp.entryLocked(id)
	if !askEntry(e) {
		e = nil
	}
	sp.cacheHeldEntryLocked(id, e)
	return e
}

// cacheHeldEntryLocked is the single lazy-init write path for heldCache.
// heldEntryLocked stores both resolved entries and nil misses through it;
// decision-restore callers store entries they already resolved without paying
// for another SQLite lookup.
func (sp *Super) cacheHeldEntryLocked(id string, e *Entry) {
	ensureMap(&sp.heldCache)
	sp.heldCache[id] = e
}

func (sp *Super) peekHeldEntryLocked(id string) *Entry {
	if e, ok := sp.heldCache[id]; ok {
		return e
	}
	e, _ := sp.entryLocked(id)
	if !askEntry(e) {
		return nil
	}
	return e
}

func (sp *Super) heldLocked(id string) bool {
	return slices.Contains(sp.st.Held, id)
}

// nextHeldLocked computes the next Held slice and dropped IDs for a candidate
// dismissed map without mutating in-memory state.
func (sp *Super) nextHeldLocked(now time.Time, dismissed map[string]bool, lookup func(string) *Entry) (keep, drop []string) {
	seen, quoted := map[string]bool{}, sp.quotesLocked()
	for _, id := range sp.st.Held {
		if sp.st.isDeferred(id) {
			if dismissed[id] {
				drop = append(drop, id)
			}
			continue
		}
		if e := lookup(id); e != nil && !seen[id] && sp.heldWaitsWithDismissedLocked(e, now, quoted, dismissed) {
			keep, seen[id] = append(keep, id), true
		} else {
			drop = append(drop, id)
		}
	}
	for i := 0; i < len(sp.st.Entries)-keepEntries; i++ {
		if e := sp.st.Entries[i]; !sp.st.isDeferred(e.ID) && sp.waitsWithDismissedLocked(i, now, dismissed) && !seen[e.ID] {
			keep, seen[e.ID] = append(keep, e.ID), true
		}
	}
	if n := len(keep); n > maxHeld {
		drop = append(drop, keep[:n-maxHeld]...)
		keep = keep[n-maxHeld:]
	}
	for _, id := range sp.st.Deferred {
		if !dismissed[id] {
			keep = append(keep, id)
		}
	}
	return keep, drop
}

// holdPendingLocked runs before the entries are trimmed: the messages about
// to go that still wait are held, and held ones answered since are let go.
func (sp *Super) holdPendingLocked(now time.Time) {
	keep, drop := sp.nextHeldLocked(now, sp.st.Dismissed, sp.heldEntryLocked)
	for _, id := range drop {
		delete(sp.heldCache, id)
	}
	if !slices.Equal(keep, sp.st.Held) {
		sp.st.Held = keep
		sp.dirty = true
	}
}

// remindPendingLocked tells the human, once a day, what has waited on them
// for more than a day: one event that lists them and links to the oldest.
func (sp *Super) remindPendingLocked(now time.Time) {
	if now.Hour() < remindHour || now.Before(sp.remindLookAt) || sp.remindedSinceLocked(dailyReminderTime(now)) {
		return
	}
	sp.remindLookAt = now.Add(remindLookEvery) // nothing old enough yet: not every tick
	old, includesRecent := sp.reminderItemsLocked(now)
	if len(old) == 0 {
		return
	}
	entry := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: reminderText(old, includesRecent), At: now, Ref: old[0].ID, Tone: toneRemind}
	buffered := len(sp.notifyBuf)
	if err := sp.commitReminderLocked(entry); err != nil {
		log.Printf("save daily reminder: %v", err)
		return
	}
	if len(sp.notifyBuf) > buffered {
		sp.notifyBuf[buffered].reminderItems = old
		sp.notifyBuf[buffered].reminderAt = now
	}
}

func reminderText(items []PendingItem, includesRecent bool) string {
	var sums []string
	for _, p := range items[:min(len(items), remindList)] {
		sums = append(sums, clip(p.Summary, 40))
	}
	prefix := "等你超过一天"
	if includesRecent {
		prefix = "等你处理"
	}
	text := fmt.Sprintf("有 %d 件事%s：%s", len(items), prefix, strings.Join(sums, "；"))
	if len(items) > remindList {
		text += fmt.Sprintf(" 等 %d 件", len(items))
	}
	return text
}

// toneRemind marks the daily reminder; Ref is the oldest thing it lists.
const toneRemind = "remind"
