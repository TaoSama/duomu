package duomu

import (
	"testing"
	"time"
)

// r2 review regressions. Each test reproduces one P1/P2 finding from
// review-r1.md and locks the fix against regressions.

// heldOnlyDecision writes a decision entry to SQLite, then removes it from the
// live entries and keeps it only in Held — the state topicViewsLocked surfaces
// but the r1 close path used to reject / fail to restore.
func heldOnlyDecision(t *testing.T, sp *Super, id, topic string, at time.Time) {
	t.Helper()
	e := &Entry{ID: id, Role: "collie", Thread: mainThread, Topic: topic, Text: "请选择", At: at, Options: []string{"A", "B"}}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := writeEntry(tx, e); err != nil {
		t.Fatalf("write entry: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	sp.st.Entries = nil
	sp.st.Held = []string{id}
	sp.heldCache = map[string]*Entry{}
}

// P1-1: a held-only decision dismissed by close must come back on undo.
func TestR2_HeldDecisionRestoredOnUndo(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	heldOnlyDecision(t, sp, "e-held", "仅Held话题", base)

	sp.mu.Lock()
	if pending := sp.pendingLocked(base.Add(time.Minute)); len(pending) != 1 || pending[0].ID != "e-held" {
		t.Fatalf("setup pending = %+v", pending)
	}
	if changed, err := sp.closeTopicLocked("仅Held话题"); err != nil || !changed {
		t.Fatalf("close changed=%v err=%v", changed, err)
	}
	if pending := sp.pendingLocked(base.Add(2 * time.Minute)); len(pending) != 0 {
		t.Fatalf("pending after close = %+v", pending)
	}
	if changed, err := sp.undoCloseTopicLocked("仅Held话题"); err != nil || !changed {
		t.Fatalf("undo changed=%v err=%v", changed, err)
	}
	pending := sp.pendingLocked(base.Add(3 * time.Minute))
	held := sp.st.Held
	sp.mu.Unlock()
	if len(pending) != 1 || pending[0].ID != "e-held" {
		t.Fatalf("pending after undo = %+v, want e-held back", pending)
	}
	if !containsString(held, "e-held") {
		t.Fatalf("e-held not restored into Held: %v", held)
	}
}

// P1-2: closing an already-closed topic is idempotent and keeps the original
// decision IDs so undo still works.
func TestR2_CloseIsIdempotentAndPreservesPendingIDs(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "评审", Text: "选方案", At: base, Options: []string{"A"}},
	}
	changed1, err := sp.closeTopicLocked("评审")
	if err != nil || !changed1 {
		t.Fatalf("first close changed=%v err=%v", changed1, err)
	}
	rec1 := sp.topicManualClosed["评审"]
	changed2, err := sp.closeTopicLocked("评审")
	if err != nil {
		t.Fatalf("second close error: %v", err)
	}
	if changed2 {
		t.Fatal("second close must report changed=false")
	}
	rec2 := sp.topicManualClosed["评审"]
	if len(rec2.PendingIDs) != 1 || rec2.PendingIDs[0] != "e1" {
		t.Fatalf("PendingIDs wiped by repeat close: %+v", rec2)
	}
	if !rec2.ClosedAt.Equal(rec1.ClosedAt) {
		t.Fatal("ClosedAt must not move on an idempotent close")
	}
	// Undo still restores the decision because the record survived.
	if changed, err := sp.undoCloseTopicLocked("评审"); err != nil || !changed {
		t.Fatalf("undo after idempotent close changed=%v err=%v", changed, err)
	}
	if pending := sp.pendingLocked(base.Add(time.Minute)); len(pending) != 1 || pending[0].ID != "e1" {
		t.Fatalf("pending after undo = %+v", pending)
	}
	sp.mu.Unlock()
}

// P1-3: an unrelated dismiss commit after a reopen must not strand the marker
// removal in memory; flushLocked has to write the manual KV.
func TestR2_ReopenFlushedThroughUnrelatedDismiss(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "改版", Text: "开工", At: base},
	}
	if _, err := sp.closeTopicLocked("改版"); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Human activity reopens: marker only dirty in memory.
	sp.appendEntryLocked(&Entry{ID: "e2", Role: "user", Thread: mainThread, Topic: "改版", Text: "继续", At: base.Add(time.Minute)})
	if _, ok := sp.topicManualClosed["改版"]; ok {
		t.Fatal("reopen did not clear in-memory marker")
	}
	if !sp.topicManualDirty {
		t.Fatal("reopen must mark the manual KV dirty")
	}
	// An unrelated dismiss commits and clears sp.dirty.
	sp.st.Dismissed["e9"] = true
	sp.dirty = false
	if err := sp.flushLocked(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	sp.mu.Unlock()
	if rec, ok := loadTopicManualCloseLocked(sp.db)["改版"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("marker stranded in SQLite after reopen flush: %+v", rec)
	}
}

// P1-4: a real timer firing through tick reopens the closed topic, and
// triggerTopicLocked resolves the timer's topic for a later reply.
func TestR2_RealTimerFireReopensAndResolvesTopic(t *testing.T) {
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

	sp.tick(t.Context())

	sp.mu.Lock()
	var fired *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == "timer" {
			fired = tr
		}
	}
	if fired == nil {
		t.Fatal("timer did not fire")
	}
	if topic := sp.triggerTopicLocked(fired); topic != "提醒线" {
		t.Fatalf("triggerTopicLocked = %q, want 提醒线", topic)
	}
	if _, stillClosed := sp.topicManualClosed["提醒线"]; stillClosed {
		t.Fatal("real timer fire did not reopen the manually closed topic")
	}
	// The removal must already be durable, not waiting on a later flush.
	if rec, ok := loadTopicManualCloseLocked(sp.db)["提醒线"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("timer reopen not persisted: %+v", rec)
	}
	sp.mu.Unlock()
}

// P1-5: a topic backed only by a held decision is closeable.
func TestR2_HeldOnlyTopicIsCloseable(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	heldOnlyDecision(t, sp, "e-held", "仅Held话题", base)

	sp.mu.Lock()
	views := sp.topicViewsLocked(sp.pendingLocked(base.Add(time.Minute)))
	found := false
	for _, v := range views {
		if v.Name == "仅Held话题" {
			found = true
		}
	}
	if !found {
		t.Fatal("held-only topic not visible in topic views")
	}
	changed, err := sp.closeTopicLocked("仅Held话题")
	sp.mu.Unlock()
	if err != nil || !changed {
		t.Fatalf("held-only close changed=%v err=%v", changed, err)
	}
}

// P2-1: an informational stop-worker event must not reopen the closed topic.
func TestR2_StopWorkerInfoEventDoesNotReopen(t *testing.T) {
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
	sp.addEntryLocked("event", mainThread, "w1 已停止", "w1", "info")
	if _, ok := sp.topicManualClosed["改版"]; !ok {
		t.Fatal("informational stop event reopened the manually closed topic")
	}
	// A real worker report (tone done) still reopens.
	sp.appendEntryLocked(&Entry{ID: "e3", Role: "event", Thread: mainThread, Topic: "改版", Text: "w1 回报：完成", At: base.Add(time.Minute), Ref: "w1", Tone: "done"})
	if _, ok := sp.topicManualClosed["改版"]; ok {
		t.Fatal("a substantive worker report must reopen the topic")
	}
	sp.mu.Unlock()
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
