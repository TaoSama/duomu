package duomu

import (
	"slices"
	"strings"
	"time"
)

// Leave one slot for the human message that releases the batch. Progress past
// this bound fails open through the ordinary immediate-delivery path.
const maxNotifyStash = maxDeliveryBatch - 1

// StashedItem is an ordinary worker trigger waiting to travel with the human's
// next main-chat message. Entry links it to its existing timeline row.
type StashedItem struct {
	ID    string    `json:"id"`
	Entry string    `json:"entry,omitempty"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
}

// notifyStashEligible is deliberately a small allowlist. Unknown sources and
// anything with its own delivery or external-request semantics stay immediate.
func notifyStashEligible(t *Trigger, e *Entry) bool {
	if t == nil || t.Status != "queued" || t.Thread != mainThread || strings.TrimSpace(t.Text) == "" ||
		t.Immediate || t.Receipt != nil || len(t.Deliveries) != 0 ||
		t.LarkRequest != nil || t.LarkRequestTrigger != "" || t.WaitForConvWorker || t.WatchOriginSource != "" {
		return false
	}
	if len(t.Targets) > 1 || len(t.Targets) == 1 && t.Targets[0] != routerName {
		return false
	}
	if e != nil {
		if e.Role != "event" || e.Thread != mainThread || len(e.Options) != 0 || e.Check || e.Ask != nil {
			return false
		}
		switch e.Tone {
		case "done", "info", "spawn":
		default:
			return false
		}
	}
	switch t.Source {
	case "worker":
		return e != nil && t.Entry == e.ID
	default:
		return false
	}
}

func (sp *Super) stashEntryLocked(t *Trigger) *Entry {
	if t == nil || t.Entry == "" {
		return nil
	}
	e, _ := sp.entryLocked(t.Entry)
	return e
}

func (sp *Super) markNotifyStashLocked(t *Trigger, e *Entry) {
	if t == nil || t.HoldForHuman || !sp.st.Settings.NotifyStash || !notifyStashEligible(t, e) {
		return
	}
	held := 0
	for _, queued := range sp.st.Triggers {
		if queued.Status == "queued" && queued.HoldForHuman {
			held++
			if held >= maxNotifyStash {
				break
			}
		}
	}
	if held < maxNotifyStash {
		t.HoldForHuman = true
	}
}

// syncNotifyStashSettingsLocked applies an opt-in to work that has not started
// delivery yet. Turning it off releases everything on the next normal tick.
func (sp *Super) syncNotifyStashSettingsLocked(enabled bool) {
	for _, t := range sp.st.Triggers {
		if !enabled {
			t.HoldForHuman = false
			continue
		}
		sp.markNotifyStashLocked(t, sp.stashEntryLocked(t))
	}
}

// notifyStashReleaseLocked is true only when a human chat trigger can join the
// same Router batch. An already in-flight human message cannot release a new
// batch by itself.
func (sp *Super) notifyStashReleaseLocked() bool {
	return slices.ContainsFunc(sp.st.Triggers, func(t *Trigger) bool {
		if t == nil || t.Status != "queued" || t.Source != "chat" || t.Thread != mainThread || !tracksDelivery(t, routerName) {
			return false
		}
		_, inFlight := t.Deliveries[routerName]
		return !inFlight
	})
}

func (sp *Super) notifyStashItemsLocked() []StashedItem {
	items := []StashedItem{}
	for _, t := range sp.st.Triggers {
		if t.Status != "queued" || !t.HoldForHuman {
			continue
		}
		item := StashedItem{ID: t.ID, Entry: t.Entry, Text: t.Text, At: t.At}
		if e := sp.stashEntryLocked(t); e != nil {
			item.Text = e.Text
		}
		items = append(items, item)
	}
	return items
}

// notifyStashDeliveryRowsLocked attaches released progress to the human message
// it actually travelled with. The row updates share the delivery transaction;
// commit applies their in-memory projection only after that transaction succeeds.
func (sp *Super) notifyStashDeliveryRowsLocked(target string, list []*Trigger, retry bool, failure string) (rows []*Entry, commit func()) {
	if target != routerName || retry || failure != "" {
		return nil, nil
	}
	humanEntry := ""
	for _, t := range list {
		if t.Source == "chat" && tracksDelivery(t, target) {
			humanEntry = t.Receipt.EntryID
			break
		}
	}
	if humanEntry == "" {
		// Restart read-back can settle one batch in confirmed/uncertain subsets.
		// Find the human attempt that shared this exact journal reservation.
		for _, t := range list {
			attempt, ok := t.Deliveries[target]
			if !ok || !t.HoldForHuman {
				continue
			}
			for _, candidate := range sp.st.Triggers {
				other, pending := candidate.Deliveries[target]
				if candidate.Source == "chat" && tracksDelivery(candidate, target) && pending &&
					other.Pane == attempt.Pane && other.At.Equal(attempt.At) {
					humanEntry = candidate.Receipt.EntryID
					break
				}
			}
			if humanEntry != "" {
				break
			}
		}
	}
	if humanEntry == "" {
		return nil, nil
	}
	type entryUpdate struct {
		current *Entry
		next    *Entry
	}
	var updates []entryUpdate
	for _, t := range list {
		if !t.HoldForHuman || t.Entry == "" {
			continue
		}
		e, _ := sp.entryLocked(t.Entry)
		if e == nil || e.StashedWith != "" {
			continue
		}
		next := *e
		next.StashedWith = humanEntry
		rows = append(rows, &next)
		updates = append(updates, entryUpdate{current: e, next: &next})
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, func() {
		for _, update := range updates {
			*update.current = *update.next
		}
	}
}
