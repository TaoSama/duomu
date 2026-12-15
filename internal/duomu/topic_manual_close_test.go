package duomu

import (
	"testing"
	"time"
)

func manualCloseTestSuper(t *testing.T) *Super {
	t.Helper()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.st.Workers = map[string]*Worker{}
	sp.st.Entries = nil
	sp.st.Timers = nil
	return sp
}

func topicViewByName(sp *Super, name string) topicView {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, v := range sp.topicViewsLocked(sp.pendingLocked(time.Now())) {
		if v.Name == name {
			return v
		}
	}
	return topicView{}
}

func TestManualCloseKeepsBusyTopicInDoneGroupAndPersists(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "改版", Text: "开工", At: base},
	}
	sp.st.Workers = map[string]*Worker{
		"w1": {Name: "w1", Topic: "改版", Status: "working", CreatedAt: base},
	}
	if _, err := sp.closeTopicLocked("改版"); err != nil {
		t.Fatalf("close: %v", err)
	}
	view := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	var got topicView
	for _, v := range view {
		if v.Name == "改版" {
			got = v
		}
	}
	if got.State != topicDone || !got.ManualClosed || got.DoneAt.IsZero() {
		t.Fatalf("manual close view = %+v, want manual done with close time", got)
	}

	// The marker survives a fresh load from SQLite.
	reloaded := loadTopicManualCloseLocked(sp.db)
	rec, ok := reloaded["改版"]
	if !ok || rec.ClosedAt.IsZero() {
		t.Fatalf("manual close not persisted, got %+v", reloaded)
	}
}

func TestManualCloseDismissesDecisionsAndUndoRestores(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "评审", Text: "选个方案", At: base, Options: []string{"A", "B"}},
	}
	before := sp.pendingLocked(base.Add(time.Minute))
	if len(before) != 1 || before[0].ID != "e1" {
		t.Fatalf("setup pending = %+v", before)
	}
	if _, err := sp.closeTopicLocked("评审"); err != nil {
		t.Fatalf("close: %v", err)
	}
	if pending := sp.pendingLocked(base.Add(time.Minute)); len(pending) != 0 {
		t.Fatalf("pending after close = %+v, want empty", pending)
	}
	if !sp.st.Dismissed["e1"] {
		t.Fatal("close did not dismiss the decision entry")
	}
	closedView := sp.topicViewsLocked(sp.pendingLocked(base.Add(time.Minute)))
	sp.mu.Unlock()
	for _, v := range closedView {
		if v.Name == "评审" && (v.State != topicDone || !v.ManualClosed) {
			t.Fatalf("closed topic view = %+v", v)
		}
	}

	sp.mu.Lock()
	changed, err := sp.undoCloseTopicLocked("评审")
	sp.mu.Unlock()
	if err != nil || !changed {
		t.Fatalf("undo changed=%v err=%v", changed, err)
	}
	sp.mu.Lock()
	if sp.st.Dismissed["e1"] {
		t.Fatal("undo left the decision dismissed")
	}
	pending := sp.pendingLocked(base.Add(2 * time.Minute))
	views := sp.topicViewsLocked(pending)
	sp.mu.Unlock()
	if len(pending) != 1 || pending[0].ID != "e1" {
		t.Fatalf("pending after undo = %+v", pending)
	}
	for _, v := range views {
		if v.Name == "评审" {
			if v.State != topicPending || v.ManualClosed {
				t.Fatalf("view after undo = %+v, want derived pending without marker", v)
			}
		}
	}
	if loadTopicManualCloseLocked(sp.db)["评审"].ClosedAt.IsZero() == false {
		t.Fatal("undo did not remove the persisted marker")
	}
}

func TestManualCloseReopenDropsMarkerButKeepsDecisionsDismissed(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "评审", Text: "选个方案", At: base, Options: []string{"A"}},
	}
	if _, err := sp.closeTopicLocked("评审"); err != nil {
		t.Fatalf("close: %v", err)
	}
	changed, err := sp.reopenTopicLocked("评审")
	sp.mu.Unlock()
	if err != nil || !changed {
		t.Fatalf("reopen changed=%v err=%v", changed, err)
	}
	sp.mu.Lock()
	if !sp.st.Dismissed["e1"] {
		t.Fatal("reopen must not restore dismissed decisions; only undo does")
	}
	if _, marked := sp.topicManualClosed["评审"]; marked {
		t.Fatal("reopen left the manual marker in memory")
	}
	sp.mu.Unlock()
	if rec, ok := loadTopicManualCloseLocked(sp.db)["评审"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("reopen left persisted marker %+v", rec)
	}

	// No marker to begin with: reopen and undo are no-ops.
	sp.mu.Lock()
	changed, err = sp.reopenTopicLocked("评审")
	changedUndo, errUndo := sp.undoCloseTopicLocked("评审")
	sp.mu.Unlock()
	if changed || changedUndo || err != nil || errUndo != nil {
		t.Fatalf("no-marker ops = reopen(%v,%v) undo(%v,%v)", changed, err, changedUndo, errUndo)
	}
}

func TestManualCloseAutoReopensOnFreshActivity(t *testing.T) {
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		entry *Entry
	}{
		{"human message", &Entry{ID: "n1", Role: "user", Thread: mainThread, Topic: "改版", Text: "继续", At: base.Add(time.Minute)}},
		{"worker report event", &Entry{ID: "n1", Role: "event", Thread: mainThread, Topic: "改版", Text: "w 回报：完成", At: base.Add(time.Minute), Ref: "w1", Tone: "done"}},
		{"fresh decision", &Entry{ID: "n1", Role: "collie", Thread: mainThread, Topic: "改版", Text: "要继续吗", At: base.Add(time.Minute), Options: []string{"好"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp := manualCloseTestSuper(t)
			sp.mu.Lock()
			sp.st.Entries = []*Entry{{ID: "e1", Role: "collie", Thread: mainThread, Topic: "改版", Text: "开工", At: base}}
			if _, err := sp.closeTopicLocked("改版"); err != nil {
				t.Fatalf("close: %v", err)
			}
			if _, ok := sp.topicManualClosed["改版"]; !ok {
				t.Fatal("marker missing after close")
			}
			sp.appendEntryLocked(tc.entry)
			if err := sp.flushLocked(); err != nil {
				t.Fatalf("flush after reopen: %v", err)
			}
			if _, ok := sp.topicManualClosed["改版"]; ok {
				t.Fatalf("%s did not reopen the manually closed topic", tc.name)
			}
			sp.mu.Unlock()
			if rec, ok := loadTopicManualCloseLocked(sp.db)["改版"]; ok && !rec.ClosedAt.IsZero() {
				t.Fatalf("%s left persisted marker", tc.name)
			}
		})
	}
}

func TestManualCloseReopenDerivesDoingWhileWorkerRuns(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "改版", Text: "开工", At: base},
	}
	sp.st.Workers = map[string]*Worker{
		"w1": {Name: "w1", Topic: "改版", Status: "working", CreatedAt: base},
	}
	if _, err := sp.closeTopicLocked("改版"); err != nil {
		t.Fatalf("close: %v", err)
	}
	// New human message reopens; the worker is still running, so derivation
	// returns to doing instead of restoring any pre-close snapshot.
	sp.appendEntryLocked(&Entry{ID: "e2", Role: "user", Thread: mainThread, Topic: "改版", Text: "进展如何", At: base.Add(time.Minute)})
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	for _, v := range views {
		if v.Name == "改版" {
			if v.State != topicDoing || v.ManualClosed {
				t.Fatalf("after reopen view = %+v, want derived doing", v)
			}
			return
		}
	}
	t.Fatal("topic missing after reopen")
}

func TestManualCloseRejectsUnknownTopic(t *testing.T) {
	sp := manualCloseTestSuper(t)
	sp.mu.Lock()
	_, err := sp.closeTopicLocked("不存在的话题")
	sp.mu.Unlock()
	if err == nil {
		t.Fatal("close of an unknown topic must fail")
	}
}

func TestManualCloseAutoReopensWhenTimerFires(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Now().Add(-2 * time.Minute)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "提醒线", Text: "等着", At: base},
	}
	sp.st.Timers = []*Timer{
		{ID: "m1", Spec: "in 30m", Thread: mainThread, Topic: "提醒线", Text: "到点提醒", NextRun: base, Enabled: true, CreatedAt: base},
	}
	if _, err := sp.closeTopicLocked("提醒线"); err != nil {
		t.Fatalf("close: %v", err)
	}
	sp.mu.Unlock()

	// The tick fires the due one-shot timer and queues its trigger.
	sp.tick(t.Context())
	sp.mu.Lock()
	var fired *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == "timer" && tr.Thread == mainThread {
			fired = tr
		}
	}
	if fired == nil {
		sp.mu.Unlock()
		t.Fatal("timer fire did not queue a trigger")
	}
	// Router delivery lands a main-thread entry on the timer's topic: the same
	// commit path production uses (trigger_db.go appendEntryLocked).
	entry := &Entry{ID: "e2", Role: "collie", Thread: mainThread, Topic: "提醒线", Text: "定时唤醒", At: time.Now()}
	th := sp.threadLocked(mainThread)
	if err := sp.commitTriggerLocked(fired, th, entry, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("commit timer delivery: %v", err)
	}
	if _, ok := sp.topicManualClosed["提醒线"]; ok {
		sp.mu.Unlock()
		t.Fatal("timer delivery did not reopen the manually closed topic")
	}
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatalf("flush: %v", err)
	}
	sp.mu.Unlock()
	if rec, ok := loadTopicManualCloseLocked(sp.db)["提醒线"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("timer reopen left persisted marker %+v", rec)
	}
}
