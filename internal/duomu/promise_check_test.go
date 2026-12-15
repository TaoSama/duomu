package duomu

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func promiseTestTurn(reply string) *promiseTurn {
	return &promiseTurn{Pane: "router:p1", DeliveredAt: time.Now().Add(-time.Minute), Reply: reply}
}

func promiseReminderTriggers(sp *Super) []*Trigger {
	var out []*Trigger
	for _, trigger := range sp.st.Triggers {
		if trigger.From == promiseCheckSender {
			out = append(out, trigger)
		}
	}
	return out
}

func promiseReceiptRaw(t *testing.T, db *sql.DB) (string, bool) {
	t.Helper()
	prefix := promiseReceiptKey(mainThread) + ":"
	rows, err := db.Query(`SELECT k FROM kv WHERE substr(k,1,?)=? ORDER BY k`, len(prefix), prefix)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(keys, "\n"), len(keys) > 0
}

func TestPromiseCheckQueuesOnceAcrossRestart(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	turn := promiseTestTurn("我会跟进")
	if err := sp.runPromiseCheck(turn, sp.ingestDurableLocked); err != nil {
		t.Fatal(err)
	}
	reminders := promiseReminderTriggers(sp)
	if len(reminders) != 1 {
		t.Fatalf("reminders = %d, want 1", len(reminders))
	}
	got := reminders[0]
	if got.Source != "system" || got.Thread != mainThread || got.Status != "queued" || got.Text != promiseReminderText ||
		!slices.Equal(got.Targets, []string{routerName}) || got.Key == "" {
		t.Fatalf("invalid reminder trigger: %+v", got)
	}
	raw, ok := promiseReceiptRaw(t, db)
	if !ok || strings.Contains(raw, "我会跟进") || !strings.Contains(raw, promiseFingerprint("我会跟进")) {
		t.Fatalf("receipt contains wrong data: present=%v raw=%q", ok, raw)
	}

	state, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	restarted := &Super{s: sp.s, db: db, st: state, subs: map[chan struct{}]bool{}}
	if err := restarted.runPromiseCheck(turn, restarted.ingestDurableLocked); err != nil {
		t.Fatal(err)
	}
	if got := len(promiseReminderTriggers(restarted)); got != 1 {
		t.Fatalf("same promise after restart produced %d reminders", got)
	}
	if err := restarted.runPromiseCheck(promiseTestTurn("我明天复查"), restarted.ingestDurableLocked); err != nil {
		t.Fatal(err)
	}
	if got := len(promiseReminderTriggers(restarted)); got != 2 {
		t.Fatalf("different promise produced %d total reminders, want 2", got)
	}
}

func TestPromiseCheckSuppressesSuccessfulActions(t *testing.T) {
	for _, action := range []string{promiseActionTimer, promiseActionSpawn, promiseActionTask, promiseActionAsk} {
		t.Run(action, func(t *testing.T) {
			sp, db, _ := newPendingTestEnv(t)
			at := time.Now()
			sp.st.Entries = []*Entry{{ID: "reply", Role: routerName, Thread: mainThread, Text: "我会跟进", At: at}}
			turn := &routerTurn{Pane: "router:p1", StartedAt: at.Add(-time.Second), LastAt: at, PromiseActions: []string{action}}
			sample, err := sp.promiseSnapshotLocked(turn)
			if err != nil {
				t.Fatal(err)
			}
			if sample != nil {
				t.Fatal("successful action did not suppress snapshot")
			}
			if len(promiseReminderTriggers(sp)) != 0 {
				t.Fatal("successful action did not suppress reminder")
			}
			if _, ok := promiseReceiptRaw(t, db); ok {
				t.Fatal("suppressed promise should not consume its fingerprint")
			}
		})
	}
}

func TestPromiseCheckDisabled(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	disabled := false
	sp.st.Settings.PromiseCheck = &disabled
	if err := sp.runPromiseCheck(promiseTestTurn("我会跟进"), sp.ingestDurableLocked); err != nil {
		t.Fatal(err)
	}
	if len(promiseReminderTriggers(sp)) != 0 {
		t.Fatal("disabled check queued a reminder")
	}
	if _, ok := promiseReceiptRaw(t, db); ok {
		t.Fatal("disabled check wrote a receipt")
	}
}

func TestPromiseCheckRollsBackOnEnqueueFailure(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	if err := sp.runPromiseCheck(promiseTestTurn("我会跟进"), sp.ingestDurableLocked); err != nil {
		t.Fatal(err)
	}
	before, _ := promiseReceiptRaw(t, db)
	queueErr := errors.New("queue failed")
	fail := func(string, string, string, string, string, string, string) (*Trigger, error) {
		return nil, queueErr
	}
	next := promiseTestTurn("我明天复查")
	if err := sp.runPromiseCheck(next, fail); !errors.Is(err, queueErr) {
		t.Fatalf("error = %v, want queue failure", err)
	}
	after, _ := promiseReceiptRaw(t, db)
	if after != before {
		t.Fatalf("receipt changed after failed enqueue:\nbefore %s\nafter  %s", before, after)
	}
	if got := len(promiseReminderTriggers(sp)); got != 1 {
		t.Fatalf("failed enqueue left %d reminders", got)
	}
	if err := sp.runPromiseCheck(next, sp.ingestDurableLocked); err != nil {
		t.Fatal(err)
	}
	if got := len(promiseReminderTriggers(sp)); got != 2 {
		t.Fatalf("retry after rollback produced %d reminders, want 2", got)
	}
}

func TestPromiseCheckSkipsNewerTurn(t *testing.T) {
	t.Run("active", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		sp.routerTurn = &routerTurn{Pane: "router:p2"}
		called := false
		ingest := func(string, string, string, string, string, string, string) (*Trigger, error) {
			called = true
			return nil, nil
		}
		if err := sp.runPromiseCheck(promiseTestTurn("我会跟进"), ingest); err != nil {
			t.Fatal(err)
		}
		if called || len(promiseReminderTriggers(sp)) != 0 {
			t.Fatal("new active turn did not suppress stale reminder")
		}
		if _, ok := promiseReceiptRaw(t, db); ok {
			t.Fatal("stale check did not roll back its new receipt")
		}
	})
	t.Run("already completed", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		turn := promiseTestTurn("我会跟进")
		sp.st.Triggers = []*Trigger{{ID: "new-turn", Deliveries: map[string]deliveryAttempt{
			routerName: {At: turn.DeliveredAt.Add(time.Second)},
		}}}
		if err := sp.runPromiseCheck(turn, sp.ingestDurableLocked); err != nil {
			t.Fatal(err)
		}
		if len(promiseReminderTriggers(sp)) != 0 {
			t.Fatal("completed newer turn did not suppress stale reminder")
		}
		if _, ok := promiseReceiptRaw(t, db); ok {
			t.Fatal("stale completed check did not roll back its receipt")
		}
	})
}

func TestPromiseSnapshotScopeAndReminderRecursion(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	base := time.Now()
	turn := &routerTurn{Pane: "router:p1", StartedAt: base, LastAt: base.Add(3 * time.Second), Triggers: []string{"ordinary"}}
	sp.st.Triggers = []*Trigger{{ID: "ordinary", From: "human"}}
	sp.st.Entries = []*Entry{
		{ID: "old", Role: routerName, Thread: mainThread, Text: "我会跟进旧消息", At: base.Add(-time.Second)},
		{ID: "other", Role: routerName, Thread: "chat:other", Text: "我会跟进其他线程", At: base.Add(time.Second)},
		{ID: "removed", Role: routerName, Thread: mainThread, Text: "我会跟进已删除消息", At: base.Add(time.Second), Removed: true},
		{ID: "event", Role: "event", Thread: mainThread, Text: "我会跟进事件", At: base.Add(time.Second)},
		{ID: "first", Role: routerName, Thread: mainThread, Text: "我会跟进第一件事", At: base.Add(time.Second)},
		{ID: "second", Role: routerName, Thread: mainThread, Text: "明天再复查", At: base.Add(2 * time.Second)},
	}
	sample, err := sp.promiseSnapshotLocked(turn)
	if err != nil {
		t.Fatal(err)
	}
	if sample == nil || sample.Reply != "我会跟进第一件事\n明天再复查" {
		t.Fatalf("sample = %+v", sample)
	}
	actionTurn := *turn
	actionTurn.PromiseActions = []string{promiseActionTimer}
	sample, err = sp.promiseSnapshotLocked(&actionTurn)
	if err != nil || sample != nil {
		t.Fatalf("action-bearing turn should skip snapshot work: sample=%+v err=%v", sample, err)
	}

	reminderTurn := &routerTurn{Pane: turn.Pane, StartedAt: base, LastAt: base, Triggers: []string{"reminder"}}
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "reminder", From: promiseCheckSender})
	sample, err = sp.promiseSnapshotLocked(reminderTurn)
	if err != nil || sample != nil {
		t.Fatalf("reminder-only turn sample = %+v, err=%v", sample, err)
	}
	reminderTurn.Triggers = append(reminderTurn.Triggers, "ordinary")
	sample, err = sp.promiseSnapshotLocked(reminderTurn)
	if err != nil || sample == nil {
		t.Fatalf("mixed human turn should remain eligible: sample=%+v err=%v", sample, err)
	}
}
