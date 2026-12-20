package duomu

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var errOptionAlreadySettled = errors.New("option already settled")

type optionSettledError struct {
	decision *Decision
}

func (err *optionSettledError) Error() string { return errOptionAlreadySettled.Error() }
func (err *optionSettledError) Unwrap() error { return errOptionAlreadySettled }

type optionSettlement struct {
	changes     *autoPickChanges
	trigger     *Trigger
	thread      *Thread
	skillChoice *dreamSkillChoice
}

// settleOptionLocked is the common arbitration point for a human answer and a
// due auto-pick timer. A quoted follow-up that is not an answer remains a
// question and does not cancel the countdown.
func (sp *Super) settleOptionLocked(id, text string, allowFree, automatic bool, now time.Time) (*optionSettlement, error) {
	entry, index := sp.entryLocked(strings.TrimSpace(strings.TrimPrefix(id, "#")))
	if entry == nil || len(cleanOptions(entry.Options)) == 0 {
		if automatic {
			return nil, fmt.Errorf("auto-pick decision %s is missing", id)
		}
		return &optionSettlement{}, nil
	}
	options := cleanOptions(entry.Options)
	choice := strings.TrimSpace(text)
	if entry.Tone == dreamSkillCard && !automatic {
		if !slices.Contains(options, choice) {
			if allowFree {
				return nil, errLeaderDecisionChoice
			}
			return &optionSettlement{}, nil
		}
		skillChoice, err := sp.dreamSkillChoiceLocked(entry.ID, choice, now)
		return &optionSettlement{skillChoice: skillChoice}, err
	}
	if automatic {
		if entry.AutoPick == nil {
			return nil, fmt.Errorf("auto-pick decision %s has no declaration", id)
		}
		choice = entry.AutoPick.Choice
	} else if !allowFree && !slices.Contains(options, choice) {
		return &optionSettlement{}, nil
	}
	status, _, _ := sp.entryOutcomeLocked(entry, index)
	if status != decisionOpen {
		if automatic || entry.AutoPick != nil {
			decision := sp.decisionLocked(entry.ID)
			return nil, &optionSettledError{decision: decision}
		}
		// Ordinary cards historically accept another human answer as a new
		// message without changing the first answer. Only explicit auto-pick
		// cards need the stricter human/timer arbitration response.
		return &optionSettlement{}, nil
	}
	if !allowFree && !slices.Contains(options, choice) {
		return nil, fmt.Errorf("choice is not one of the decision options")
	}
	if entry.AutoPick == nil || entry.AutoPick.State == autoPickCancelled {
		if automatic {
			return nil, fmt.Errorf("auto-pick decision %s is not scheduled", id)
		}
		return &optionSettlement{}, nil
	}
	if entry.AutoPick.State != autoPickScheduled {
		return nil, fmt.Errorf("auto-pick decision %s is in state %s", id, entry.AutoPick.State)
	}
	updated := cloneAutoPickEntry(entry)
	changes := &autoPickChanges{Entries: []*Entry{updated}}
	if timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID); timer != nil {
		cp := *timer
		cp.Enabled = false
		cp.LastRun = &now
		changes.Timers = []*Timer{&cp}
	}
	if !automatic {
		updated.AutoPick.State = autoPickCancelled
		changes.Activity = autoPickActivity("auto-pick-cancelled", "人工先处理，已取消倒计时代选", entry, now, map[string]string{"reason": "human-answer", "choice": choice})
		return &optionSettlement{changes: changes}, nil
	}
	if sp.st.Settings.Paused {
		return nil, fmt.Errorf("delivery is paused")
	}
	duration, valid := autoPickDuration(sp.st.Settings.AutoPickSeconds)
	if !valid || duration <= 0 {
		return nil, fmt.Errorf("auto-pick is disabled")
	}
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	if timer == nil || !timer.Enabled || timer.DecisionID != entry.ID || timer.NextRun.After(now) {
		return nil, fmt.Errorf("auto-pick timer generation or deadline mismatch")
	}
	if !slices.Contains(options, choice) || strings.TrimSpace(entry.AutoPick.Rollback) == "" {
		return nil, fmt.Errorf("auto-pick choice or rollback is invalid")
	}
	updated.AutoPick.State = autoPickFired
	updated.AutoPick.SettledAt = now
	actionLine := ""
	if entry.AutoPick.Action != "" {
		actionLine = fmt.Sprintf("Whitelisted action: %s\n", entry.AutoPick.Action)
	}
	prompt := fmt.Sprintf("[Hub auto-pick settled %s]\nThe countdown expired with no human answer. Hub selected this exact option: %s\n%s\nOriginal question:\n%s\n\nPersisted rollback instruction:\n%s\n\nRe-read the latest human context before acting. If a newer human instruction contradicts this choice, stop and report instead of executing it. This is an automatic Duomu decision, not a human message.", entry.ID, choice, actionLine, clip(entry.Text, 1600), entry.AutoPick.Rollback)
	trigger, thread := sp.prepareTriggerLocked(autoPickSource, mainThread, assistantName, prompt, "", routerName, entry.ID)
	// Trigger IDs follow fire order; entry IDs only follow card creation order.
	updated.AutoPick.ReceiptSeq = idNum(trigger.ID)
	trigger.Entry = entry.ID
	trigger.AutoPickTimerID = entry.AutoPick.TimerID
	trigger.Immediate = true
	changes.Activity = autoPickActivity("auto-pick-fired", "倒计时到期，Duomu 已按推荐选择", entry, now, map[string]string{"choice": choice, "trigger_id": trigger.ID})
	return &optionSettlement{changes: changes, trigger: trigger, thread: thread}, nil
}

func (sp *Super) autoPickCancellationChangesLocked(id, reason string, now time.Time) *autoPickChanges {
	entry, _ := sp.entryLocked(id)
	changes := &autoPickChanges{}
	if entry != nil && entry.AutoPick != nil && entry.AutoPick.State == autoPickScheduled {
		updated := cloneAutoPickEntry(entry)
		updated.AutoPick.State = autoPickCancelled
		changes.Entries = []*Entry{updated}
	}
	for _, timer := range sp.st.Timers {
		if timer.DecisionID != id || !timer.Enabled {
			continue
		}
		cp := *timer
		cp.Enabled = false
		changes.Timers = append(changes.Timers, &cp)
	}
	if len(changes.Entries) == 0 && len(changes.Timers) == 0 {
		return nil
	}
	changes.Activity = autoPickActivity("auto-pick-cancelled", "已取消倒计时代选，保留人工卡", entry, now, map[string]string{"reason": reason})
	return changes
}

func (sp *Super) autoPickBatchCancellationChangesLocked(ids []string, reason string, now time.Time) *autoPickChanges {
	merged := &autoPickChanges{}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		changes := sp.autoPickCancellationChangesLocked(id, reason, now)
		if changes == nil {
			continue
		}
		merged.Entries = append(merged.Entries, changes.Entries...)
		merged.Timers = append(merged.Timers, changes.Timers...)
	}
	if len(merged.Entries) == 0 && len(merged.Timers) == 0 {
		return nil
	}
	merged.Activity = autoPickActivity("auto-pick-cancelled", "批量处理已取消倒计时代选，保留人工卡", nil, now, map[string]string{"reason": reason, "cancelled": fmt.Sprint(len(merged.Entries))})
	return merged
}

func (sp *Super) cancelAutoPickLocked(id, reason string, now time.Time) error {
	changes := sp.autoPickCancellationChangesLocked(id, reason, now)
	if changes == nil {
		return nil
	}
	return sp.commitTriggerWithAutoPickLocked(nil, nil, nil, nil, changes)
}

func (sp *Super) autoPickTaskInvalidationLocked(id, action, detail string, now time.Time) (*autoPickChanges, *Trigger, *Thread) {
	entry, _ := sp.entryLocked(id)
	if entry == nil || entry.AutoPick == nil {
		return nil, nil, nil
	}
	if entry.AutoPick.State == autoPickScheduled {
		return sp.autoPickCancellationChangesLocked(id, "task-"+action, now), nil, nil
	}
	if entry.AutoPick.State != autoPickFired || entry.AutoPick.Correction != nil || !entry.AutoPick.InvalidatedAt.IsZero() {
		return nil, nil, nil
	}
	updated := cloneAutoPickEntry(entry)
	updated.AutoPick.InvalidatedAt = now
	changes := &autoPickChanges{Entries: []*Entry{updated}}
	original := sp.latestAutoPickTriggerLocked(entry)
	attempted := original == nil || !original.FirstDeliveryAttemptAt.IsZero()
	var correction *Trigger
	var thread *Thread
	if attempted {
		prompt := fmt.Sprintf("[Task %s invalidated auto-pick %s]\nAutomatic choice: %s\nRecorded task outcome: %s\n\nOriginal question:\n%s\n\nPersisted rollback instruction:\n%s\n\nThe automatic trigger had a delivery attempt before the task changed. Re-read what Router actually executed, stop or compensate the reversible parts using the rollback instruction, and report the resulting state. Do not execute the old automatic choice again.", action, entry.ID, entry.AutoPick.Choice, detail, clip(entry.Text, 1600), entry.AutoPick.Rollback)
		correction, thread = sp.prepareTriggerLocked(autoPickCorrectionSource, mainThread, "you", prompt, "", routerName, entry.ID)
		correction.Entry = entry.ID
		correction.AutoPickTimerID = entry.AutoPick.TimerID
		correction.Immediate = true
	} else {
		cp := *original
		cp.Status = "ignored"
		changes.Triggers = []*Trigger{&cp}
	}
	invDetail := map[string]string{"action": action, "attempted": fmt.Sprint(attempted)}
	if entry.AutoPick.Action != "" {
		invDetail["auto_pick_action"] = entry.AutoPick.Action
	}
	changes.Activity = autoPickActivity("auto-pick-invalidated", "任务状态已变化，自动选择按投递状态失效或补偿", entry, now, invDetail)
	return changes, correction, thread
}

func (sp *Super) fireAutoPickTimerLocked(timer *Timer, now time.Time) error {
	settlement, err := sp.settleOptionLocked(timer.DecisionID, "", false, true, now)
	if err != nil {
		if cancelErr := sp.cancelAutoPickLocked(timer.DecisionID, "fire-validation:"+err.Error(), now); cancelErr != nil {
			return errors.Join(err, cancelErr)
		}
		return err
	}
	if err := sp.commitTriggerWithAutoPickLocked(settlement.trigger, settlement.thread, nil, nil, settlement.changes); err != nil {
		return err
	}
	sp.wakeRouterLoop()
	return nil
}

func (sp *Super) autoPickTriggerCurrentLocked(trigger *Trigger) bool {
	if trigger == nil || trigger.Source != autoPickSource {
		return true
	}
	entry, _ := sp.entryLocked(trigger.Entry)
	if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickFired || entry.AutoPick.Correction != nil || !entry.AutoPick.InvalidatedAt.IsZero() || entry.AutoPick.TimerID != trigger.AutoPickTimerID {
		return false
	}
	return !sp.taskForDecisionLocked(entry.ID).settledDecision(entry.ID)
}

func (sp *Super) disableAllAutoPicksLocked(settings Settings, now time.Time) error {
	changes := &autoPickChanges{Settings: &settings}
	for _, timer := range sp.st.Timers {
		if timer.DecisionID == "" || !timer.Enabled {
			continue
		}
		entry, _ := sp.entryLocked(timer.DecisionID)
		if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickScheduled || entry.AutoPick.TimerID != timer.ID {
			continue
		}
		updated := cloneAutoPickEntry(entry)
		updated.AutoPick.State = autoPickCancelled
		cp := *timer
		cp.Enabled = false
		changes.Entries = append(changes.Entries, updated)
		changes.Timers = append(changes.Timers, &cp)
	}
	changes.Activity = autoPickActivity("auto-pick-disabled", "已全局关闭倒计时代选", nil, now, map[string]string{"cancelled": fmt.Sprint(len(changes.Entries))})
	return sp.commitTriggerWithAutoPickLocked(nil, nil, nil, nil, changes)
}
