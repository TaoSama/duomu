package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// autoPickChanges rides existing SQLite transactions. All fields are applied
// to memory only after the transaction commits successfully.
type autoPickChanges struct {
	Entries  []*Entry
	Timers   []*Timer
	Triggers []*Trigger
	Settings *Settings
	Activity *ActivityLogInput
}

func (changes *autoPickChanges) writeTx(tx *sql.Tx) error {
	if changes == nil {
		return nil
	}
	for _, entry := range changes.Entries {
		if err := writeEntry(tx, entry); err != nil {
			return err
		}
	}
	for _, timer := range changes.Timers {
		if err := writeTimerRow(tx, timer); err != nil {
			return err
		}
	}
	for _, trigger := range changes.Triggers {
		if err := writeTrigger(tx, trigger); err != nil {
			return err
		}
	}
	if changes.Settings != nil {
		data, err := json.Marshal(changes.Settings)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('settings',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(data)); err != nil {
			return err
		}
	}
	if changes.Activity != nil {
		return writeAutoPickActivityTx(tx, *changes.Activity)
	}
	return nil
}

func writeAutoPickActivityTx(tx *sql.Tx, in ActivityLogInput) error {
	if in.At.IsZero() {
		return fmt.Errorf("auto-pick activity time is required")
	}
	in.Category = "auto"
	in.Machine = orStr(in.Machine, "hub")
	if strings.TrimSpace(in.Kind) == "" || strings.TrimSpace(in.Summary) == "" {
		return fmt.Errorf("auto-pick activity kind and summary are required")
	}
	detail, err := json.Marshal(in.Detail)
	if err != nil {
		return err
	}
	return writeActivityLogTx(context.Background(), tx, "al_"+uuid4(), in, detail)
}

func (sp *Super) applyAutoPickChangesLocked(changes *autoPickChanges) {
	if changes == nil {
		return
	}
	for _, entry := range changes.Entries {
		if entry == nil {
			continue
		}
		replaced := false
		for i, current := range sp.st.Entries {
			if current.ID == entry.ID {
				// Reply callers can still hold the previously published entry.
				sp.st.Entries[i] = entry
				replaced = true
				break
			}
		}
		if current, ok := sp.heldCache[entry.ID]; ok && current != nil {
			sp.heldCache[entry.ID] = entry
			replaced = true
		}
		if !replaced && sp.heldLocked(entry.ID) {
			sp.cacheHeldEntryLocked(entry.ID, entry)
		}
	}
	for _, timer := range changes.Timers {
		if timer == nil {
			continue
		}
		found := false
		for i, current := range sp.st.Timers {
			if current.ID == timer.ID {
				*sp.st.Timers[i] = *timer
				found = true
				break
			}
		}
		if !found {
			cp := *timer
			sp.st.Timers = append(sp.st.Timers, &cp)
		}
	}
	for _, trigger := range changes.Triggers {
		if trigger == nil {
			continue
		}
		found := false
		for i, current := range sp.st.Triggers {
			if current.ID == trigger.ID {
				*sp.st.Triggers[i] = *trigger
				found = true
				break
			}
		}
		if !found {
			sp.st.Triggers = append(sp.st.Triggers, trigger)
		}
	}
	if changes.Settings != nil {
		sp.st.Settings = cloneSettings(*changes.Settings)
	}
	if changes.Activity != nil {
		sp.activityLogChanged()
	}
	sp.changed()
}

func cloneAutoPickEntry(entry *Entry) *Entry {
	if entry == nil {
		return nil
	}
	cp := *entry
	if entry.AutoPick != nil {
		auto := *entry.AutoPick
		cp.AutoPick = &auto
		if entry.AutoPick.Correction != nil {
			correction := *entry.AutoPick.Correction
			auto.Correction = &correction
		}
	}
	cp.Options = append([]string(nil), entry.Options...)
	return &cp
}

func (sp *Super) autoPickTimerLocked(id string) *Timer {
	for _, timer := range sp.st.Timers {
		if timer.ID == id {
			return timer
		}
	}
	return nil
}

func (sp *Super) latestAutoPickTriggerLocked(entry *Entry) *Trigger {
	if entry == nil || entry.AutoPick == nil {
		return nil
	}
	for i := len(sp.st.Triggers) - 1; i >= 0; i-- {
		trigger := sp.st.Triggers[i]
		if trigger.Source == autoPickSource && trigger.Entry == entry.ID && trigger.AutoPickTimerID == entry.AutoPick.TimerID {
			return trigger
		}
	}
	return nil
}

func (sp *Super) pendingAutoPickLocked(entry *Entry) *AutoPickPending {
	if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickScheduled {
		return nil
	}
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	if timer == nil || !timer.Enabled || timer.DecisionID != entry.ID {
		return nil
	}
	return &AutoPickPending{Choice: entry.AutoPick.Choice, Deadline: timer.NextRun}
}

func autoPickActivity(kind, summary string, entry *Entry, at time.Time, detail map[string]string) *ActivityLogInput {
	if detail == nil {
		detail = map[string]string{}
	}
	if entry != nil {
		detail["decision_id"] = entry.ID
		if entry.AutoPick != nil && entry.AutoPick.Action != "" {
			if _, exists := detail["action"]; !exists {
				detail["action"] = entry.AutoPick.Action
			}
		}
	}
	return &ActivityLogInput{At: at, Category: "auto", Kind: kind, Machine: "hub", Summary: summary, Detail: detail}
}
