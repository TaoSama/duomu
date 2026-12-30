package duomu

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// quietChatTurnLocked only considers confirmed deliveries belonging to this
// turn. A reply without an explicit reference covers the active batch: it
// would be misleading to mark one of those messages separately as noted.
func (sp *Super) quietChatTurnLocked(turn *routerTurn) (human bool, unanswered []*Entry) {
	return sp.chatTurnEntriesLocked(turn, false)
}

func (sp *Super) chatTurnEntriesLocked(turn *routerTurn, answered bool) (human bool, entries []*Entry) {
	for _, id := range turn.Triggers {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			log.Printf("quiet chat delivery %s: %v", id, err)
			continue
		}
		if t == nil || t.Source != "chat" || t.Thread != mainThread || t.Status != "delivered" ||
			!tracksDelivery(t, routerName) || t.Receipt.State != "delivered" {
			continue
		}
		e, _ := sp.entryLocked(t.Receipt.EntryID)
		if e == nil || e.Removed || e.Role != "user" || e.TriggerID != t.ID {
			continue
		}
		human = true
		after := turn.StartedAt
		if t.Receipt.Started != nil {
			after = *t.Receipt.Started
		}
		if sp.chatAnsweredSinceLocked(e.ID, after) == answered {
			entries = append(entries, e)
		}
	}
	return human, entries
}

func (sp *Super) chatAnsweredSinceLocked(id string, after time.Time) bool {
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		reply := sp.st.Entries[i]
		if !reply.At.After(after) {
			break
		}
		if reply.Role == routerName && reply.Thread == mainThread && !reply.Removed && (reply.Re == nil || reply.Re.Entry == id) {
			return true
		}
	}
	return false
}

func (sp *Super) finishRouterTurnLocked(turn *routerTurn) bool {
	if turn.Failed {
		return sp.saveRouterProgressLocked(nil, sp.routerFresh)
	}
	progress := routerProgress{fresh: sp.routerFresh, fallback: sp.healthyRouterFallbackLocked()}
	if turn.RefusalRetried {
		_, answered := sp.chatTurnEntriesLocked(turn, true)
		var rows []*Entry
		for _, e := range answered {
			if e.ModelRefused {
				next := *e
				next.ModelRefused = false
				rows = append(rows, &next)
			}
		}
		return sp.saveChatTurnLocked(progress, rows)
	}
	if !sp.st.Settings.QuietChat {
		return sp.finishRouterProgressLocked(progress)
	}
	_, unanswered := sp.quietChatTurnLocked(turn)
	if len(unanswered) == 0 {
		return sp.finishRouterProgressLocked(progress)
	}
	for _, p := range sp.pendingLocked(time.Now()) {
		if !p.At.Before(turn.StartedAt) {
			return sp.finishRouterProgressLocked(progress)
		}
	}
	rows := make([]*Entry, 0, len(unanswered))
	for _, e := range unanswered {
		next := *e
		next.SilentAck = true
		rows = append(rows, &next)
	}
	return sp.saveChatTurnLocked(progress, rows)
}

func (sp *Super) saveChatTurnLocked(progress routerProgress, rows []*Entry) bool {
	if err := sp.saveDeliveryProgressLocked(nil, nil, nil, &progress, rows...); err != nil {
		log.Printf("settle chat turn: %v", err)
		return false
	}
	for _, row := range rows {
		if _, idx := sp.entryLocked(row.ID); idx >= 0 {
			sp.st.Entries[idx] = row
		}
	}
	progress.publish(sp)
	sp.changed()
	return true
}

func (sp *Super) finishRouterProgressLocked(progress routerProgress) bool {
	if progress.fallback == nil {
		return sp.saveRouterProgressLocked(nil, sp.routerFresh)
	}
	if err := sp.saveDeliveryProgressLocked(nil, nil, nil, &progress); err != nil {
		log.Printf("settle Router channel health: %v", err)
		return false
	}
	progress.publish(sp)
	sp.changed()
	return true
}

// A later explicit reply retracts the marker even if the setting was turned
// off after it was written. History can be older than the in-memory window.
func (sp *Super) clearSilentAckLocked(reply *Entry, ref string) error {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if reply.Thread != mainThread || ref == "" {
		return nil
	}
	id := ref
	if reply.Re != nil && reply.Re.Entry != "" {
		id = reply.Re.Entry
	} else if strings.HasPrefix(ref, "t") {
		t, err := sp.deliveryTriggerLocked(ref)
		if err != nil {
			log.Printf("look up quiet chat reply reference %s: %v", ref, err)
			return nil
		}
		if t == nil || t.Source != "chat" || t.Thread != mainThread {
			return nil
		}
		id = t.Ref
	}
	entry, idx := sp.entryLocked(id)
	if entry == nil || !entry.SilentAck {
		return nil
	}
	cleared := *entry
	cleared.SilentAck = false
	reply.ClearedAck = entry.ID
	if sp.db != nil {
		if err := sp.saveDeliveryStateLocked(nil, reply, nil, &cleared); err != nil {
			return fmt.Errorf("save quiet chat reply: %w", err)
		}
	}
	if idx >= 0 {
		sp.st.Entries[idx] = &cleared
	}
	return nil
}
