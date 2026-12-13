package collie

import (
	"testing"
	"time"
)

func watchBatchRuleStatus(t *testing.T, sp *Super, ruleID string) (status, reason string) {
	t.Helper()
	if err := sp.db.QueryRow(`SELECT status,flush_reason FROM ext_watch_batches
		WHERE rule_id=? ORDER BY rowid DESC LIMIT 1`, ruleID).Scan(&status, &reason); err != nil {
		t.Fatalf("read batch status: %v", err)
	}
	return status, reason
}

func watchBatchHitsByKey(t *testing.T, sp *Super, ruleID string) map[string]WatchHitDetail {
	t.Helper()
	hits, err := sp.listWatchHits(ruleID, watchVerdictHit, "all", 50)
	if err != nil {
		t.Fatalf("list hits: %v", err)
	}
	out := make(map[string]WatchHitDetail, len(hits))
	for _, hit := range hits {
		out[hit.MsgKey] = hit
	}
	return out
}

func TestWatchBatchIncludeSelfChangeCancelsPendingSourceScope(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 14, 10, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	includeSelf := true
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{IncludeSelf: &includeSelf}); err != nil {
		t.Fatal(err)
	}
	ev := watchBatchTestEvent("oc_self_scope", 1, now)
	ev.FromYou = true
	finishWatchBatchTestEvent(t, sp, rule.ID, ev)

	includeSelf = false
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{IncludeSelf: &includeSelf}); err != nil {
		t.Fatal(err)
	}
	if status, reason := watchBatchRuleStatus(t, sp, rule.ID); status != watchBatchStatusCancelled ||
		reason != watchBatchCancelExecutionChanged {
		t.Fatalf("include_self update left batch status=%q reason=%q", status, reason)
	}
	now = base.Add(3 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
		t.Fatalf("cancelled include_self batch flushed: n=%d err=%v", n, err)
	}
	if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
		t.Fatalf("include_self change created %d stale triggers", got)
	}
	hits := watchBatchHitsByKey(t, sp, rule.ID)
	if hit := hits["oc_self_scope:m1"]; hit.ReplyKind != watchReplyCancelledChanged || hit.TriggerID != "" {
		t.Fatalf("include_self hit was not marked cancelled: %+v", hit)
	}
}

func TestWatchBatchOnceChangeClosesOldWindowBeforeNextHit(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 14, 20, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_once_change", 1, now))

	once := true
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Once: &once}); err != nil {
		t.Fatal(err)
	}
	if status, reason := watchBatchRuleStatus(t, sp, rule.ID); status != watchBatchStatusCancelled ||
		reason != watchBatchCancelExecutionChanged {
		t.Fatalf("once update left old batch status=%q reason=%q", status, reason)
	}

	now = base.Add(time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_once_change", 2, now))
	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("new once batch flush: n=%d err=%v", n, err)
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 1 ||
		triggers[0].WatchBatchMsgs[0].MsgKey != "oc_once_change:m2" {
		t.Fatalf("old and new once windows were not separated: %+v", triggers)
	}
	hits := watchBatchHitsByKey(t, sp, rule.ID)
	if first := hits["oc_once_change:m1"]; first.ReplyKind != watchReplyCancelledChanged || first.TriggerID != "" {
		t.Fatalf("old once-window hit=%+v", first)
	}
	if second := hits["oc_once_change:m2"]; second.TriggerID != triggers[0].ID || second.ReplyKind != "" {
		t.Fatalf("new once-window hit=%+v, want trigger %s", second, triggers[0].ID)
	}
}

func TestWatchBatchRenewAfterExpiryDoesNotReviveOldWindow(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 14, 40, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	expiresAt := base.Add(2 * time.Second).Format(time.RFC3339)
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Expires: &expiresAt}); err != nil {
		t.Fatal(err)
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_expiry_renew", 1, now))

	now = base.Add(2500 * time.Millisecond)
	_, current := sp.watchByIDLocked(rule.ID)
	if !current.Enabled || current.ExpiresAt.After(now) {
		t.Fatalf("test requires the pre-housekeeping expired window: enabled=%v expires=%s now=%s",
			current.Enabled, current.ExpiresAt, now)
	}
	renewed := "1h"
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Expires: &renewed}); err != nil {
		t.Fatal(err)
	}
	if status, reason := watchBatchRuleStatus(t, sp, rule.ID); status != watchBatchStatusCancelled ||
		reason != watchBatchCancelExpired {
		t.Fatalf("renewal revived expired batch: status=%q reason=%q", status, reason)
	}

	now = base.Add(2600 * time.Millisecond)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_expiry_renew", 2, now))
	now = base.Add(3 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
		t.Fatalf("expired old window flushed after renewal: n=%d err=%v", n, err)
	}
	if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
		t.Fatalf("expired m1 created a stale trigger: %d", got)
	}

	now = base.Add(5600 * time.Millisecond)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("new window after renewal flush: n=%d err=%v", n, err)
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 1 ||
		triggers[0].WatchBatchMsgs[0].MsgKey != "oc_expiry_renew:m2" {
		t.Fatalf("renewed rule did not start a fresh batch for m2: %+v", triggers)
	}
	hits := watchBatchHitsByKey(t, sp, rule.ID)
	if first := hits["oc_expiry_renew:m1"]; first.ReplyKind != watchReplyCancelledExpired || first.TriggerID != "" {
		t.Fatalf("expired m1 hit=%+v", first)
	}
	if second := hits["oc_expiry_renew:m2"]; second.TriggerID != triggers[0].ID {
		t.Fatalf("m2 hit=%+v, want trigger %s", second, triggers[0].ID)
	}
}

func TestWatchBatchRenameConsumedOnceRuleKeepsAcceptedBatch(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 14, 30, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	once := true
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Once: &once}); err != nil {
		t.Fatal(err)
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_once_rename", 1, now))

	name := "renamed after consumption"
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Name: &name}); err != nil {
		t.Fatal(err)
	}
	now = base.Add(3 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("renamed consumed once batch flush: n=%d err=%v", n, err)
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 1 {
		t.Fatalf("rename cancelled accepted once batch: %+v", triggers)
	}
}
