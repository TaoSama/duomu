package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// Regressions around manually closed topics: cold-start undo with a lazily
// allocated held cache, dirty-flag durability when a flush transaction fails,
// trigger reopen predicate/ordering and early wake-on timer reopens.

// After a cold start heldCache is still nil; undoing a close that restores an
// out-of-window held decision must not panic on a nil map.
func TestR3_UndoWithNilHeldCacheRestoresWithoutPanic(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	heldOnlyDecision(t, sp, "e-held", "冷启动话题", base)

	sp.mu.Lock()
	if _, err := sp.closeTopicLocked("冷启动话题"); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Simulate a hub restart: the held entry was never read back, so no code
	// path has lazily allocated heldCache yet.
	sp.heldCache = nil
	if changed, err := sp.undoCloseTopicLocked("冷启动话题"); err != nil || !changed {
		t.Fatalf("undo changed=%v err=%v", changed, err)
	}
	held := sp.st.Held
	cache := sp.heldCache
	sp.mu.Unlock()

	if !slices.Contains(held, "e-held") {
		t.Fatalf("held decision not restored: %v", held)
	}
	if cache == nil || cache["e-held"] == nil {
		t.Fatalf("heldCache must be lazily allocated and hold the restored entry: %+v", cache)
	}
	sp.mu.Lock()
	pending := sp.pendingLocked(base.Add(time.Minute))
	sp.mu.Unlock()
	if len(pending) != 1 || pending[0].ID != "e-held" {
		t.Fatalf("pending after undo = %+v, want e-held", pending)
	}
}

// Even if a locked section panics, deferred unlock must release sp.mu so the
// hub keeps serving requests instead of deadlocking.
func TestR3_HTTPUndoWithNilHeldCacheReleasesLock(t *testing.T) {
	s, sp, _ := newWatchTestServer(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return base }

	sp.mu.Lock()
	heldOnlyDecision(t, sp, "e-held", "冷启动话题", base)
	if _, err := sp.closeTopicLocked("冷启动话题"); err != nil {
		t.Fatalf("close: %v", err)
	}
	sp.heldCache = nil
	sp.mu.Unlock()

	mux := http.NewServeMux()
	s.superRoutes(mux)
	post := func(path string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"name": "冷启动话题"})
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("/api/super/topic/undo-close"); rec.Code != http.StatusOK {
		t.Fatalf("undo-close = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	// The marker is gone after undo, so reopen reports changed=false but must
	// still be served: a held mutex would make every request hang/fail.
	if rec := post("/api/super/topic/reopen"); rec.Code != http.StatusOK {
		t.Fatalf("follow-up request after undo = %d, hub mutex likely held", rec.Code)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !slices.Contains(sp.st.Held, "e-held") {
		t.Fatal("held decision not restored through the HTTP undo path")
	}
	if sp.heldCache == nil || sp.heldCache["e-held"] == nil {
		t.Fatal("heldCache not allocated after HTTP undo")
	}
}

// A failed KV write rolls SQLite back; the dirty flags must survive so a later
// flush retries instead of silently dropping the pending state.
func TestR3_SaveTopicChatAtKeepsDirtyFlagsOnTxFailure(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.topicChatAt = map[string]time.Time{"改版": base}
	sp.topicChatDirty = true
	sp.setManualCloseLocked("改版", manualCloseRecord{ClosedAt: base})

	if _, err := sp.db.Exec(`CREATE TRIGGER r3_fail_manual_kv BEFORE INSERT ON kv
		WHEN NEW.k = 'topic_manual_close'
		BEGIN SELECT RAISE(ABORT, 'simulated r3 manual kv failure'); END;`); err != nil {
		t.Fatal(err)
	}
	err := sp.saveTopicChatAtLocked()
	if err == nil {
		t.Fatal("want the injected KV write failure")
	}
	if !sp.topicChatDirty || !sp.topicManualDirty {
		t.Fatalf("dirty flags swallowed on failed tx: chat=%v manual=%v", sp.topicChatDirty, sp.topicManualDirty)
	}

	if _, err := sp.db.Exec(`DROP TRIGGER r3_fail_manual_kv`); err != nil {
		t.Fatal(err)
	}
	if err := sp.saveTopicChatAtLocked(); err != nil {
		t.Fatalf("retry after fault cleared: %v", err)
	}
	if sp.topicChatDirty || sp.topicManualDirty {
		t.Fatalf("flags must clear after a successful commit: chat=%v manual=%v", sp.topicChatDirty, sp.topicManualDirty)
	}
	rec := loadTopicManualCloseLocked(sp.db)["改版"]
	if rec.ClosedAt.IsZero() {
		t.Fatal("manual close marker not persisted by the retried flush")
	}
}

// The trigger transaction shares the reopen predicate with appendEntry, and
// applies the committed reopen before appending so no stray manualDirty
// triggers a pointless second KV flush.
func TestR3_TriggerCommitPredicateAndOrdering(t *testing.T) {
	sp := manualCloseTestSuper(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "改版", Text: "开工", At: base},
	}
	if _, err := sp.closeTopicLocked("改版"); err != nil {
		t.Fatalf("close: %v", err)
	}

	// An informational stop-worker entry commits through the same path but must
	// not reopen the closed topic.
	infoTrig, infoTh := sp.prepareTriggerLocked("chat", mainThread, "hub", "stop", "r3-info-key", "", "")
	if infoTrig == nil {
		t.Fatal("info trigger not prepared")
	}
	infoEntry := &Entry{ID: "e-info", Role: "event", Tone: "info", Thread: mainThread, Topic: "改版", Text: "w1 已停止", At: base.Add(time.Minute), Ref: "w1"}
	if err := sp.commitTriggerLocked(infoTrig, infoTh, infoEntry, nil); err != nil {
		t.Fatalf("commit info entry: %v", err)
	}
	if _, ok := sp.topicManualClosed["改版"]; !ok {
		t.Fatal("informational event reopened the manually closed topic")
	}

	// A substantive worker report reopens; the marker removal is committed in
	// the same transaction and applied before appendEntryLocked runs.
	doneTrig, doneTh := sp.prepareTriggerLocked("chat", mainThread, "hub", "done", "r3-done-key", "", "")
	if doneTrig == nil {
		t.Fatal("done trigger not prepared")
	}
	doneEntry := &Entry{ID: "e-done", Role: "event", Tone: "done", Thread: mainThread, Topic: "改版", Text: "w1 回报：完成", At: base.Add(2 * time.Minute), Ref: "w1"}
	if err := sp.commitTriggerLocked(doneTrig, doneTh, doneEntry, nil); err != nil {
		t.Fatalf("commit done entry: %v", err)
	}
	if _, ok := sp.topicManualClosed["改版"]; ok {
		t.Fatal("substantive worker report did not reopen the topic")
	}
	if sp.topicManualDirty {
		t.Fatal("committed reopen must clear manualDirty immediately, not leave a stray flush")
	}
	sp.mu.Unlock()

	if rec, ok := loadTopicManualCloseLocked(sp.db)["改版"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("reopen not persisted in the trigger transaction: %+v", rec)
	}
}

// An external event hitting a main-thread wake-on timer reopens the manually
// closed topic inside the ingress transaction, and the post-commit apply
// mirrors the marker removal into memory.
func TestR3_WakeOnTimerEarlyHitReopensManualCloseInTx(t *testing.T) {
	sp := manualCloseTestSuper(t)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "早唤醒", Text: "等着", At: now.Add(-time.Minute)},
	}
	sp.st.Timers = []*Timer{
		{
			ID: "w1", Spec: "in 1h", Thread: mainThread, Topic: "早唤醒", Text: "提前唤醒",
			Enabled: true, CreatedAt: now.Add(-time.Minute), NextRun: now.Add(time.Hour),
			WakeOn: &WatchFilter{},
		},
	}
	if _, err := sp.closeTopicLocked("早唤醒"); err != nil {
		t.Fatalf("close: %v", err)
	}
	sp.mu.Unlock()

	ev := IngressEvent{
		Channel: larkxID, Chat: "oc_r3_wake", ChatKind: "dm",
		MsgID: "r3-wake-msg", MsgKey: "r3-wake-key", SenderName: "Peer",
		Text: "peer replied early", At: now, Live: true,
	}
	sp.mu.Lock()
	semanticGates := sp.semanticGatesLocked()
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stagedThreads := map[string]*Thread{}
	res, err := sp.evalIngressInTxLocked(tx, ev, now, false, stagedThreads, semanticGates)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("eval ingress: %v", err)
	}
	if !slices.Contains(res.manualReopenTopics, "早唤醒") {
		_ = tx.Rollback()
		t.Fatalf("manual reopen topic not carried in result: %+v", res.manualReopenTopics)
	}
	if len(res.triggers) != 1 {
		_ = tx.Rollback()
		t.Fatalf("want one early-wake trigger, got %d", len(res.triggers))
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	sp.applyIngressEvalLocked(res, stagedThreads)
	if _, ok := sp.topicManualClosed["早唤醒"]; ok {
		t.Fatal("marker still in memory after applyIngressEvalLocked")
	}
	sp.mu.Unlock()

	if rec, ok := loadTopicManualCloseLocked(sp.db)["早唤醒"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("wake-on reopen not persisted: %+v", rec)
	}
}

// A text message that also matches a legacy trigger still hits the wake-on
// timer; the duplicate wake trigger is suppressed but the topic must reopen in
// the same transaction rather than waiting for a later router report.
func TestR3_WakeOnTimerReopensEvenWhenLegacyTriggerSuppressed(t *testing.T) {
	sp := manualCloseTestSuper(t)
	now := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "文本唤醒", Text: "等着", At: now.Add(-time.Minute)},
	}
	sp.st.Timers = []*Timer{
		{
			ID: "w1", Spec: "in 1h", Thread: mainThread, Topic: "文本唤醒", Text: "提前唤醒",
			Enabled: true, CreatedAt: now.Add(-time.Minute), NextRun: now.Add(time.Hour),
			WakeOn: &WatchFilter{},
		},
	}
	if _, err := sp.closeTopicLocked("文本唤醒"); err != nil {
		t.Fatalf("close: %v", err)
	}
	sp.mu.Unlock()

	ev := IngressEvent{
		Channel: larkxID, Chat: "oc_r3_legacy", ChatKind: "dm",
		MsgID: "r3-legacy-msg", MsgKey: "r3-legacy-key", SenderName: "Peer",
		Text: "peer replied with a real message", At: now, Live: true,
	}
	sp.mu.Lock()
	semanticGates := sp.semanticGatesLocked()
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stagedThreads := map[string]*Thread{}
	res, err := sp.evalIngressInTxLocked(tx, ev, now, true, stagedThreads, semanticGates)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("eval ingress: %v", err)
	}
	if len(res.triggers) != 0 {
		_ = tx.Rollback()
		t.Fatalf("legacy candidate must suppress the wake trigger, got %d", len(res.triggers))
	}
	if !slices.Contains(res.manualReopenTopics, "文本唤醒") {
		_ = tx.Rollback()
		t.Fatalf("reopen skipped on the legacy path: %+v", res.manualReopenTopics)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	sp.applyIngressEvalLocked(res, stagedThreads)
	if _, ok := sp.topicManualClosed["文本唤醒"]; ok {
		t.Fatal("marker still in memory after legacy-path reopen")
	}
	sp.mu.Unlock()

	if rec, ok := loadTopicManualCloseLocked(sp.db)["文本唤醒"]; ok && !rec.ClosedAt.IsZero() {
		t.Fatalf("legacy-path reopen not persisted: %+v", rec)
	}
}
