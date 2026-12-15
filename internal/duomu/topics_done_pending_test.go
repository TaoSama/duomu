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

func TestTopicDoneAtAuthoritativeAndStableAcrossOrdinaryChat(t *testing.T) {
	sp := topicsTestSuper(t)
	t1 := time.Date(2026, 12, 8, 1, 1, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 8, 2, 1, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 8, 3, 1, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Text: "start", At: t1, Topic: "worker-topic"},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "chat only", At: t1, Topic: "chat-only"},
		{ID: "e3", Role: "collie", Thread: mainThread, Text: "legacy", At: t1, Topic: "legacy-worker"},
	}
	wDone := &Worker{Name: "w-done", Status: "gone", CreatedAt: t1, Topic: "worker-topic"}
	wDone.markEnded(t2)
	sp.st.Workers = map[string]*Worker{
		"w-done":   wDone,
		"w-legacy": {Name: "w-legacy", Status: "done", Ended: true, CreatedAt: t1, Topic: "legacy-worker"},
	}
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	byName := map[string]topicView{}
	for _, v := range views {
		byName[v.Name] = v
	}
	if got := byName["worker-topic"]; got.State != topicDone || !got.LastChatAt.Equal(t1) || !got.DoneAt.Equal(t2) {
		t.Fatalf("worker-topic = %+v, want state=done last=%v done=%v", got, t1, t2)
	}
	if got := byName["chat-only"]; got.State != topicDone || !got.DoneAt.IsZero() {
		t.Fatalf("chat-only should omit DoneAt: %+v", got)
	}
	if got := byName["legacy-worker"]; got.State != topicDone || !got.DoneAt.IsZero() {
		t.Fatalf("legacy-worker without EndedAt should omit DoneAt: %+v", got)
	}
	raw, err := json.Marshal(byName["chat-only"])
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "" && json.Valid(raw) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if _, exists := m["done_at"]; exists {
			t.Fatalf("chat-only JSON must omit done_at: %s", raw)
		}
	}

	// Appending an ordinary message at t3 updates LastChatAt, never DoneAt.
	sp.mu.Lock()
	sp.appendEntryLocked(&Entry{ID: "e4", Role: "user", Thread: mainThread, Text: "thanks", At: t3, Topic: "worker-topic"})
	viewsAfter := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	for _, v := range viewsAfter {
		if v.Name == "worker-topic" {
			if v.State != topicDone || !v.LastChatAt.Equal(t3) || !v.DoneAt.Equal(t2) {
				t.Fatalf("ordinary message drifted DoneAt: %+v (want last=%v done=%v)", v, t3, t2)
			}
		}
	}

	// Reopening with a running worker clears DoneAt; ending that worker sets the newer DoneAt.
	t4 := t3.Add(30 * time.Minute)
	sp.mu.Lock()
	wNew := &Worker{Name: "w-new", Status: "working", CreatedAt: t3, Topic: "worker-topic"}
	sp.st.Workers["w-new"] = wNew
	whileDoing := sp.topicViewsLocked(nil)
	wNew.markEnded(t4)
	wNew.Status = "gone"
	afterSecondEnd := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	for _, v := range whileDoing {
		if v.Name == "worker-topic" && (v.State != topicDoing || !v.DoneAt.IsZero()) {
			t.Fatalf("reopened doing topic kept DoneAt: %+v", v)
		}
	}
	for _, v := range afterSecondEnd {
		if v.Name == "worker-topic" && (v.State != topicDone || !v.DoneAt.Equal(t4)) {
			t.Fatalf("second worker end did not update DoneAt: %+v (want %v)", v, t4)
		}
	}
}

func TestTopicDoneAtFromDecisionResolutionPersistsAcrossRestart(t *testing.T) {
	sp := topicsTestSuper(t)
	t1 := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 8, 4, 15, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Text: "pick one", At: t1, Topic: "dec-topic", Options: []string{"Go", "Wait"}},
	}
	sp.st.Workers = map[string]*Worker{}
	before := sp.topicViewsLocked(sp.pendingLocked(t1))
	if len(before) != 1 || before[0].State != topicPending || !before[0].DoneAt.IsZero() {
		sp.mu.Unlock()
		t.Fatalf("before answer = %+v", before)
	}
	// Answering the sole pending decision closes the topic at t2.
	sp.appendEntryLocked(&Entry{
		ID: "e2", Role: "user", Thread: mainThread, Text: "Go", At: t2, Topic: "dec-topic",
		Re: &Quote{Entry: "e1"}, Answer: true,
	})
	afterAnswer := sp.topicViewsLocked(sp.pendingLocked(t2))
	// Subsequent ordinary message at t3 must not move DoneAt.
	sp.appendEntryLocked(&Entry{ID: "e3", Role: "collie", Thread: mainThread, Text: "noted", At: t3, Topic: "dec-topic"})
	afterChat := sp.topicViewsLocked(sp.pendingLocked(t3))
	sp.mu.Unlock()
	sp.flush()

	if len(afterAnswer) != 1 || afterAnswer[0].State != topicDone || !afterAnswer[0].DoneAt.Equal(t2) {
		t.Fatalf("after answer = %+v, want done at %v", afterAnswer, t2)
	}
	if len(afterChat) != 1 || !afterChat[0].DoneAt.Equal(t2) || !afterChat[0].LastChatAt.Equal(t3) {
		t.Fatalf("after chat = %+v, want done=%v last=%v", afterChat, t2, t3)
	}

	// Restart reloads persisted kv['topic_done_at'].
	restarted, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	reloaded := restarted.topicViewsLocked(restarted.pendingLocked(t3))
	restarted.mu.Unlock()
	if len(reloaded) != 1 || reloaded[0].State != topicDone || !reloaded[0].DoneAt.Equal(t2) {
		t.Fatalf("after restart = %+v, want done at %v", reloaded, t2)
	}
}

func TestTopicPendingIDsIncludeHeldOutOfWindowAndMultiplePending(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)

	heldSolo := &Entry{
		ID: "e10", Role: "collie", Thread: mainThread, Text: "old solo decision",
		At: base, Topic: "远端待拍板", Options: []string{"继续"},
	}
	heldFirst := &Entry{
		ID: "e11", Role: "collie", Thread: mainThread, Text: "first decision",
		At: base.Add(time.Minute), Topic: "双待拍板", Options: []string{"A", "B"},
	}
	inWinSecond := &Entry{
		ID: "e12", Role: "collie", Thread: mainThread, Text: "second decision",
		At: base.Add(2 * time.Minute), Topic: "双待拍板", Options: []string{"X", "Y"},
	}

	sp.mu.Lock()
	sp.st.Entries = []*Entry{heldSolo, heldFirst, inWinSecond}
	sp.st.Workers = map[string]*Worker{}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	// Evict held entries out of the in-memory window.
	sp.st.Entries = []*Entry{inWinSecond}
	sp.st.Held = []string{heldSolo.ID, heldFirst.ID}
	pending := sp.pendingLocked(base.Add(5 * time.Minute))
	views := sp.topicViewsLocked(pending)
	sp.mu.Unlock()

	byName := map[string]topicView{}
	for _, v := range views {
		byName[v.Name] = v
	}
	solo := byName["远端待拍板"]
	if solo.State != topicPending || solo.PendingID != "e10" || !slices.Equal(solo.PendingIDs, []string{"e10"}) {
		t.Fatalf("solo held pending view = %+v, want pending_id=e10 pending_ids=[e10]", solo)
	}
	multi := byName["双待拍板"]
	if multi.State != topicPending || multi.PendingID != "e12" || !slices.Equal(multi.PendingIDs, []string{"e11", "e12"}) {
		t.Fatalf("multi pending view = %+v, want pending_id=e12 pending_ids=[e11 e12]", multi)
	}
}

//  1. Answering the sole decision via sayAnswerLocked persists done_at atomically (survives immediate restart before flush).
//  2. A second client answering the same already-resolved decision 60s later must NOT push done_at forward,
//     and neither answer may collide with or overwrite the original Collie decision card.
func TestTopicDoneAtDuplicateAnswerIdempotentAndAtomicRestart(t *testing.T) {
	sp := topicsTestSuper(t)
	t0 := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	t2 := t1.Add(60 * time.Second)
	curNow := t0
	sp.nowFn = func() time.Time { return curNow }

	sp.mu.Lock()
	cardID := sp.st.nextID("e")
	sp.st.Entries = []*Entry{
		{ID: cardID, Role: "collie", Thread: mainThread, Text: "choose one", At: t0, Topic: "idemp-topic", Options: []string{"A", "B"}},
	}
	sp.st.Workers = map[string]*Worker{}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	// Client 1 answers at t1 via real sayAnswerLocked (commits atomically without calling flush!).
	curNow = t1
	ans1, _, err := sp.sayAnswerLocked("A", cardID, "", "client-1", true)
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	if ans1.ID == cardID {
		t.Fatalf("first answer collided with card ID %s", cardID)
	}
	if ans1.Re == nil || ans1.Re.Entry != cardID || ans1.Re.Who != "Collie" || ans1.Re.Text != "choose one" {
		t.Fatalf("first answer quote = %+v, want Collie card %s", ans1.Re, cardID)
	}

	// Immediate restart BEFORE any periodic flush must preserve done_at == t1 and the original Collie card.
	restarted1, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	restarted1.mu.Lock()
	v1 := restarted1.topicViewsLocked(restarted1.pendingLocked(t1))
	orig1, _ := restarted1.entryLocked(cardID)
	restarted1.mu.Unlock()
	restarted1.db.Close()
	if orig1 == nil || orig1.Role != "collie" || orig1.Text != "choose one" {
		t.Fatalf("original card overwritten after first answer: %+v", orig1)
	}
	if len(v1) != 1 || v1[0].State != topicDone || !v1[0].DoneAt.Equal(t1) {
		t.Fatalf("immediate restart after sayAnswerLocked = %+v, want state=done done_at=%v", v1, t1)
	}

	// Client 2 submits a second answer to the same already-resolved card 60s later with a different client ID.
	sp.mu.Lock()
	curNow = t2
	ans2, _, err := sp.sayAnswerLocked("B", cardID, "", "client-2", true)
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	vAfterDup := sp.topicViewsLocked(sp.pendingLocked(t2))
	sp.mu.Unlock()
	if ans2.ID == cardID || ans2.ID == ans1.ID {
		t.Fatalf("second answer ID %s collided with card=%s or first=%s", ans2.ID, cardID, ans1.ID)
	}
	if ans2.Re == nil || ans2.Re.Entry != cardID || ans2.Re.Who != "Collie" || ans2.Re.Text != "choose one" {
		t.Fatalf("second answer quote = %+v, want Collie card %s", ans2.Re, cardID)
	}
	sp.flush()

	if len(vAfterDup) != 1 || vAfterDup[0].State != topicDone || !vAfterDup[0].DoneAt.Equal(t1) {
		t.Fatalf("duplicate answer pushed done_at: got %+v, want %v", vAfterDup, t1)
	}
	restarted2, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted2.db.Close()
	restarted2.mu.Lock()
	v2 := restarted2.topicViewsLocked(restarted2.pendingLocked(t2))
	orig2, _ := restarted2.entryLocked(cardID)
	restarted2.mu.Unlock()
	if orig2 == nil || orig2.Role != "collie" || orig2.Text != "choose one" {
		t.Fatalf("original card overwritten after second answer: %+v", orig2)
	}
	if len(v2) != 1 || v2[0].State != topicDone || !v2[0].DoneAt.Equal(t1) {
		t.Fatalf("after duplicate answer + restart = %+v, want done_at=%v", v2, t1)
	}
}

// If SQLite rejects topic_done_at during Dismiss, both memory and DB must stay pending and return an error;
// retrying Dismiss after recovery commits both dismissed and done_at atomically.
func TestTopicDoneAtDismissAtomicWithSQLiteFailure(t *testing.T) {
	sp := topicsTestSuper(t)
	t0 := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	tDismiss := t0.Add(5 * time.Minute)
	sp.nowFn = func() time.Time { return tDismiss }

	sp.mu.Lock()
	cardID := sp.st.nextID("e")
	sp.st.Entries = []*Entry{
		{ID: cardID, Role: "collie", Thread: mainThread, Text: "confirm?", At: t0, Topic: "dismiss-topic", Check: true},
	}
	sp.st.Workers = map[string]*Worker{}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Inject a SQLite trigger rejecting writes to kv['topic_done_at'].
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_topic_done BEFORE INSERT ON kv WHEN NEW.k = 'topic_done_at' BEGIN SELECT RAISE(ABORT, 'injected topic_done_at failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := sp.Dismiss(cardID); err == nil {
		t.Fatal("Dismiss should fail when topic_done_at write is rejected")
	}

	// Both original in-memory state and restarted DB must stay pending without done_at.
	sp.mu.Lock()
	vMem := sp.topicViewsLocked(sp.pendingLocked(tDismiss))
	stillDismissed := sp.st.Dismissed[cardID]
	sp.mu.Unlock()
	if stillDismissed || len(vMem) != 1 || vMem[0].State != topicPending || !vMem[0].DoneAt.IsZero() {
		t.Fatalf("in-memory state mutated on failed Dismiss: dismissed=%v views=%+v", stillDismissed, vMem)
	}
	restartedFail, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	restartedFail.mu.Lock()
	vFail := restartedFail.topicViewsLocked(restartedFail.pendingLocked(tDismiss))
	restartedFail.mu.Unlock()
	restartedFail.db.Close()
	if len(vFail) != 1 || vFail[0].State != topicPending {
		t.Fatalf("after failed topic_done_at write, DB must stay pending: %+v", vFail)
	}

	// Remove injected failure and retry Dismiss: both dismissed and done_at commit atomically.
	if _, err := sp.db.Exec(`DROP TRIGGER temp.fail_topic_done;`); err != nil {
		t.Fatal(err)
	}
	if err := sp.Dismiss(cardID); err != nil {
		t.Fatalf("retry Dismiss after recovery: %v", err)
	}

	restartedOK, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restartedOK.db.Close()
	restartedOK.mu.Lock()
	vOK := restartedOK.topicViewsLocked(restartedOK.pendingLocked(tDismiss))
	restartedOK.mu.Unlock()
	if len(vOK) != 1 || vOK[0].State != topicDone || !vOK[0].DoneAt.Equal(tDismiss) {
		t.Fatalf("after recovery Dismiss + restart = %+v, want state=done done_at=%v", vOK, tDismiss)
	}
}

// If SQLite rejects kv['dismissed'], the card stays pending in memory and DB so a subsequent answer to
// another card in the same topic cannot commit topic_done_at prematurely.
func TestTopicDoneAtDismissFailureThenAnswerStaysConsistentAcrossRestart(t *testing.T) {
	sp := topicsTestSuper(t)
	t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	tAnswer := t0.Add(2 * time.Minute)
	tRetry := t0.Add(5 * time.Minute)
	curNow := t0.Add(time.Minute)
	sp.nowFn = func() time.Time { return curNow }

	sp.mu.Lock()
	checkID := sp.st.nextID("e")
	optID := sp.st.nextID("e")
	otherID := sp.st.nextID("e")
	sp.st.Entries = []*Entry{
		{ID: checkID, Role: "collie", Thread: mainThread, Text: "confirm?", At: t0, Topic: "same", Check: true},
		{ID: optID, Role: "collie", Thread: mainThread, Text: "pick one", At: t0, Topic: "same", Options: []string{"Go", "Wait"}},
		{ID: otherID, Role: "collie", Thread: mainThread, Text: "other?", At: t0, Topic: "other", Check: true},
	}
	sp.st.Workers = map[string]*Worker{}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_dismissed BEFORE INSERT ON kv WHEN NEW.k = 'dismissed' BEGIN SELECT RAISE(ABORT, 'injected dismiss write failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := sp.Dismiss(checkID); err == nil {
		t.Fatal("Dismiss should return an error when kv['dismissed'] write fails")
	}

	// HTTP callers must also surface the write error and keep the card pending.
	for _, tc := range []struct {
		path string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"/api/super/dismiss", sp.s.superDismiss},
		{"/api/super/decide", sp.s.superDecide},
	} {
		rec := httptest.NewRecorder()
		body, _ := json.Marshal(map[string]string{"id": checkID})
		tc.fn(rec, httptest.NewRequest("POST", tc.path, bytes.NewReader(body)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("POST %s status = %d, want 503 (%s)", tc.path, rec.Code, rec.Body.String())
		}
	}

	// Answering the other card in the same topic must NOT mark "same" done while checkID is still pending.
	sp.mu.Lock()
	curNow = tAnswer
	ans, _, err := sp.sayAnswerLocked("Go", optID, "", "client-1", true)
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	if ans.ID == checkID || ans.ID == optID || ans.ID == otherID || ans.Re == nil || ans.Re.Entry != optID || ans.Re.Who != "Collie" {
		t.Fatalf("unexpected answer entry: %+v", ans)
	}

	// Immediate restart without flush: optID is resolved, checkID & otherID remain pending, no topic_done_at["same"].
	restarted, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	restarted.mu.Lock()
	pending := restarted.pendingLocked(tAnswer)
	views := restarted.topicViewsLocked(pending)
	dismissedAfter := restarted.st.Dismissed[checkID]
	doneAtAfter := restarted.topicDoneAt["same"]
	restarted.mu.Unlock()
	restarted.db.Close()

	var pendingIDs []string
	for _, p := range pending {
		pendingIDs = append(pendingIDs, p.ID)
	}
	if dismissedAfter || !slices.Equal(pendingIDs, []string{checkID, otherID}) || !doneAtAfter.IsZero() {
		t.Fatalf("restart mismatch: dismissed[%s]=%v pending=%v topic_done_at[same]=%v", checkID, dismissedAfter, pendingIDs, doneAtAfter)
	}
	for _, v := range views {
		if v.Name == "same" && (v.State != topicPending || !v.DoneAt.IsZero()) {
			t.Fatalf("topic same after restart = %+v, want pending with zero done_at", v)
		}
	}

	// Recover SQLite and retry Dismiss: now checkID closes "same" atomically at tRetry.
	if _, err := sp.db.Exec(`DROP TRIGGER temp.fail_dismissed;`); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	curNow = tRetry
	sp.mu.Unlock()
	if err := sp.Dismiss(checkID); err != nil {
		t.Fatalf("retry Dismiss after recovery: %v", err)
	}

	restarted2, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted2.db.Close()
	restarted2.mu.Lock()
	pending2 := restarted2.pendingLocked(tRetry)
	views2 := restarted2.topicViewsLocked(pending2)
	dismissed2 := restarted2.st.Dismissed[checkID]
	restarted2.mu.Unlock()
	if !dismissed2 || len(pending2) != 1 || pending2[0].ID != otherID {
		t.Fatalf("after recovery restart: dismissed=%v pending=%+v", dismissed2, pending2)
	}
	for _, v := range views2 {
		if v.Name == "same" && (v.State != topicDone || !v.DoneAt.Equal(tRetry)) {
			t.Fatalf("topic same after recovery restart = %+v, want done at %v", v, tRetry)
		}
	}
}
