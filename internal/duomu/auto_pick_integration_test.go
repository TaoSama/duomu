package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

type failingTimerQuerier struct{ err error }

func (q failingTimerQuerier) Query(string, ...any) (*sql.Rows, error) { return nil, q.err }

func TestLoadTimersStrictPropagatesQueryAndScanErrors(t *testing.T) {
	sentinel := errors.New("query failed")
	if err := loadTimersStrict(failingTimerQuerier{sentinel}, func(*Timer) {}); !errors.Is(err, sentinel) {
		t.Fatalf("query error was hidden: %v", err)
	}
	_, db, _ := newPendingTestEnv(t)
	if _, err := db.Exec(`DROP TABLE timers; CREATE TABLE timers(id TEXT, data TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO timers(id,data) VALUES('null-data',NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := loadTimersStrict(db, func(*Timer) {}); err == nil || !strings.Contains(err.Error(), "scan timer") {
		t.Fatalf("scan error was hidden: %v", err)
	}
}

func TestAutoPickDismissCancelsInTheSameTransaction(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "忽略这张卡也要取消倒计时")
	if err := sp.Dismiss(entry.ID); err != nil {
		t.Fatal(err)
	}
	assertStoredAutoPickCancelled(t, db, entry.ID)

	second := createTestAutoPick(t, sp, "事务失败时不能留下半份状态")
	if _, err := db.Exec(`CREATE TRIGGER reject_auto_pick_audit BEFORE INSERT ON activity_logs
		WHEN NEW.kind='auto-pick-cancelled' BEGIN SELECT RAISE(ABORT,'forced audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := sp.Dismiss(second.ID); err == nil || !strings.Contains(err.Error(), "forced audit failure") {
		t.Fatalf("dismiss did not surface the transaction failure: %v", err)
	}
	if sp.st.Dismissed[second.ID] {
		t.Fatal("failed dismiss mutated in-memory dismissed state")
	}
	current, _ := sp.entryLocked(second.ID)
	if current.AutoPick.State != autoPickScheduled || !sp.autoPickTimerLocked(current.AutoPick.TimerID).Enabled {
		t.Fatal("failed dismiss partially cancelled the in-memory countdown")
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := reloaded.entryByIDForTest(second.ID)
	if stored.AutoPick.State != autoPickScheduled {
		t.Fatalf("failed dismiss changed stored state: %s", stored.AutoPick.State)
	}
}

func TestAutoPickTaskResolutionCancelsDurably(t *testing.T) {
	for _, action := range []string{"resolve", "close"} {
		t.Run(action, func(t *testing.T) {
			sp, db, _ := newPendingTestEnv(t)
			entry := createTestAutoPick(t, sp, "任务结束时不再允许倒计时到点")
			now := sp.now()
			changeTask(t, sp, now, TaskUpdate{Action: "start"})
			changeTask(t, sp, now.Add(time.Second), TaskUpdate{Action: "wait", Decision: entry.ID})
			update := TaskUpdate{Action: action, Detail: "业务结果已由人确认"}
			if action == "close" {
				update.Outcome = taskOutcomeDone
			}
			changeTask(t, sp, now.Add(2*time.Second), update)
			assertStoredAutoPickCancelled(t, db, entry.ID)
			reloaded, err := loadState(db)
			if err != nil {
				t.Fatal(err)
			}
			if task := reloaded.TaskFollowups[followupTestPath]; task == nil || task.Waiting || action == "close" && task.ClosedAt.IsZero() {
				t.Fatalf("task transaction did not commit: %+v", task)
			}
		})
	}
}

func assertStoredAutoPickCancelled(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := reloaded.entryByIDForTest(id)
	if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickCancelled {
		t.Fatalf("stored auto-pick is not cancelled: %+v", entry)
	}
	for _, timer := range reloaded.Timers {
		if timer.DecisionID == id && timer.Enabled {
			t.Fatalf("stored timer is still enabled: %+v", timer)
		}
	}
}

func markAutoPickTriggerAttempted(t *testing.T, db *sql.DB, trigger *Trigger, at time.Time) {
	t.Helper()
	trigger.FirstDeliveryAttemptAt = at
	trigger.Deliveries = nil
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTrigger(tx, trigger); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestAutoPickTaskInvalidationAfterFire(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		t.Run(fmt.Sprintf("attempted=%v", attempted), func(t *testing.T) {
			sp, db, _ := newPendingTestEnv(t)
			entry := createTestAutoPick(t, sp, "任务失效后不能重放自动选择")
			now := sp.now()
			changeTask(t, sp, now, TaskUpdate{Action: "start"})
			changeTask(t, sp, now.Add(time.Second), TaskUpdate{Action: "wait", Decision: entry.ID})
			if err := fireTestAutoPick(t, sp, entry); err != nil {
				t.Fatal(err)
			}
			original := sp.latestAutoPickTriggerLocked(entry)
			if original == nil {
				t.Fatal("missing original trigger")
			}
			if attempted {
				markAutoPickTriggerAttempted(t, db, original, now.Add(2*time.Second))
			}
			changeTask(t, sp, now.Add(3*time.Second), TaskUpdate{Action: "resolve", Detail: "人已确认另一个业务结果"})
			reloaded, err := loadState(db)
			if err != nil {
				t.Fatal(err)
			}
			stored, _ := reloaded.entryByIDForTest(entry.ID)
			if stored.AutoPick.InvalidatedAt.IsZero() {
				t.Fatal("task invalidation was not persisted")
			}
			corrections := 0
			for _, trigger := range reloaded.Triggers {
				if trigger.ID == original.ID && !attempted && trigger.Status != "ignored" {
					t.Fatalf("unattempted original trigger status = %s", trigger.Status)
				}
				if trigger.Source == autoPickCorrectionSource && trigger.Entry == entry.ID {
					corrections++
				}
			}
			wantCorrections := 0
			if attempted {
				wantCorrections = 1
			}
			if corrections != wantCorrections {
				t.Fatalf("correction triggers = %d, want %d", corrections, wantCorrections)
			}
			sp.mu.Lock()
			current := sp.autoPickTriggerCurrentLocked(original)
			sp.mu.Unlock()
			if current {
				t.Fatal("invalidated original trigger can still be delivered")
			}
		})
	}
}

func TestAutoPickTaskWaitRebindInvalidatesFiredDecision(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		t.Run(fmt.Sprintf("attempted=%v", attempted), func(t *testing.T) {
			sp, db, _ := newPendingTestEnv(t)
			entry := createTestAutoPick(t, sp, "改绑任务后旧自动选择必须失效")
			now := sp.now()
			changeTask(t, sp, now, TaskUpdate{Action: "start"})
			changeTask(t, sp, now.Add(time.Second), TaskUpdate{Action: "wait", Decision: entry.ID})
			if err := fireTestAutoPick(t, sp, entry); err != nil {
				t.Fatal(err)
			}
			original := sp.latestAutoPickTriggerLocked(entry)
			if original == nil {
				t.Fatal("missing original trigger")
			}
			if attempted {
				markAutoPickTriggerAttempted(t, db, original, now.Add(2*time.Second))
			}
			replacement, warning := sp.Reply(mainThread, "后续人工问题", "", []string{"继续", "暂停"})
			if warning != "" || replacement == nil {
				t.Fatalf("replacement reply: warning=%q entry=%+v", warning, replacement)
			}
			changeTask(t, sp, now.Add(3*time.Second), TaskUpdate{Action: "wait", Decision: replacement.ID, Detail: "改绑后续问题"})

			reloaded, err := loadState(db)
			if err != nil {
				t.Fatal(err)
			}
			stored, _ := reloaded.entryByIDForTest(entry.ID)
			if stored.AutoPick.InvalidatedAt.IsZero() {
				t.Fatal("wait rebind did not persist auto-pick invalidation")
			}
			task := reloaded.TaskFollowups[followupTestPath]
			if task == nil || task.Decision != replacement.ID || len(task.PastDecisions) != 1 || task.PastDecisions[0] != entry.ID {
				t.Fatalf("task rebind did not commit: %+v", task)
			}
			corrections := 0
			for _, trigger := range reloaded.Triggers {
				if trigger.ID == original.ID && !attempted && trigger.Status != "ignored" {
					t.Fatalf("unattempted original trigger status = %s", trigger.Status)
				}
				if trigger.Source == autoPickCorrectionSource && trigger.Entry == entry.ID {
					corrections++
				}
			}
			wantCorrections := 0
			if attempted {
				wantCorrections = 1
			}
			if corrections != wantCorrections {
				t.Fatalf("correction triggers = %d, want %d", corrections, wantCorrections)
			}
			var auditAction string
			if err := db.QueryRow(`SELECT detail_json->>'$.action' FROM activity_logs
				WHERE kind='auto-pick-invalidated' AND detail_json->>'$.decision_id'=?`, entry.ID).Scan(&auditAction); err != nil {
				t.Fatalf("wait rebind invalidation audit: %v", err)
			}
			if auditAction != "wait" {
				t.Fatalf("invalidation audit action = %q, want wait", auditAction)
			}
			sp.mu.Lock()
			current := sp.autoPickTriggerCurrentLocked(original)
			sp.mu.Unlock()
			if current {
				t.Fatal("rebound task still allows the old automatic trigger")
			}
		})
	}
}

func TestAutoPickCorrectionRejectsInvalidatedDecision(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "任务改绑后旧代选不能再改选")
	now := sp.now()
	changeTask(t, sp, now, TaskUpdate{Action: "start"})
	changeTask(t, sp, now.Add(time.Second), TaskUpdate{Action: "wait", Decision: entry.ID})
	if err := fireTestAutoPick(t, sp, entry); err != nil {
		t.Fatal(err)
	}
	changeTask(t, sp, now.Add(2*time.Second), TaskUpdate{Action: "resolve", Detail: "人已确认另一个业务结果"})
	before := len(sp.st.Triggers)
	rec := call(http.MethodPost, "/api/super/auto-pick/correct", map[string]string{"id": entry.ID, "choice": "先暂停"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("invalidated correction = %d: %s", rec.Code, rec.Body.String())
	}
	if len(sp.st.Triggers) != before {
		t.Fatalf("invalidated correction created a trigger: before=%d after=%d", before, len(sp.st.Triggers))
	}
	current, _ := sp.entryLocked(entry.ID)
	if current.AutoPick.Correction != nil {
		t.Fatalf("invalidated correction mutated the card: %+v", current.AutoPick.Correction)
	}
}

func TestAutoPickBulkDismissAlsoCancels(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "批量处理也要取消计时")
	sp.mu.Lock()
	err := sp.commitClearPendingLocked([]string{entry.ID}, nil, sp.now())
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	assertStoredAutoPickCancelled(t, db, entry.ID)
}

func TestAutoPickSettingsPreserveOmittedFieldAndValidateChoices(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	if rec := call(http.MethodPost, "/api/super/settings", map[string]any{
		"settings": map[string]any{"notify_level": "quiet"},
	}); rec.Code != 200 {
		t.Fatalf("settings update = %d: %s", rec.Code, rec.Body.String())
	}
	if got := sp.st.Settings.AutoPickSeconds; got != defaultAutoPickSeconds {
		t.Fatalf("omitted auto-pick setting changed to %d", got)
	}
	if rec := call(http.MethodPost, "/api/super/settings", map[string]any{
		"settings": map[string]any{"auto_pick_seconds": 42},
	}); rec.Code != 400 {
		t.Fatalf("invalid setting = %d: %s", rec.Code, rec.Body.String())
	}
	if got := sp.st.Settings.AutoPickSeconds; got != defaultAutoPickSeconds {
		t.Fatalf("rejected setting mutated state to %d", got)
	}
}
