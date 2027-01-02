package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func createTestAutoPick(t *testing.T, sp *Super, text string) *Entry {
	t.Helper()
	index := 1
	action := autoPickActionLocalFixRound
	rollback := "停止后续改动；若已产生本地修改则新建还原提交并回报，不推送"
	declaration, err := parseAutoPickDeclaration(&index, &action, &rollback, []string{"继续修清（推荐）", "先暂停"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	entry, warning, err := sp.replyWithAutoPick(mainThread, text, "", []string{"继续修清（推荐）", "先暂停"}, false, nil, nil, "", "", "", declaration)
	if err != nil {
		t.Fatalf("replyWithAutoPick: %v", err)
	}
	if warning != "" {
		t.Fatalf("unexpected warning: %s", warning)
	}
	return entry
}

func fireTestAutoPick(t *testing.T, sp *Super, entry *Entry) error {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	if timer == nil {
		t.Fatal("auto-pick timer is missing")
	}
	timer.NextRun = sp.now().Add(-time.Second)
	return sp.fireAutoPickTimerLocked(timer, sp.now())
}

func TestAutoPickReplySchedulesDurableTimer(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	rec := call(http.MethodPost, "/api/super/reply", map[string]any{
		"text": "主链路已通过，是否继续修清？", "options": []string{"继续修清（推荐）", "先暂停"},
		"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止后续改动；若已修改则本地还原并回报",
	})
	if rec.Code != 200 {
		t.Fatalf("reply = %d: %s", rec.Code, rec.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	id, _ := response["entry"].(string)
	entry, _ := sp.entryLocked(id)
	if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickScheduled || entry.AutoPick.Action != autoPickActionLocalFixRound {
		t.Fatalf("auto-pick was not scheduled: %+v", entry)
	}
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	if timer == nil || timer.DecisionID != id || !timer.Enabled {
		t.Fatalf("invalid internal timer: %+v", timer)
	}
	if got := timer.NextRun.Sub(entry.At); got != 15*time.Minute {
		t.Fatalf("deadline = %v, want 15m", got)
	}
	if countActivityKind(t, db, "auto-pick-scheduled") != 1 {
		t.Fatal("scheduled audit was not persisted")
	}
	if rec := call(http.MethodGet, "/api/super/timers", nil); rec.Code != 200 || strings.Contains(rec.Body.String(), id) || strings.Contains(rec.Body.String(), timer.ID) {
		t.Fatalf("internal timer leaked into ordinary list: %d %s", rec.Code, rec.Body.String())
	}
	var snap superView
	if rec := call(http.MethodGet, "/api/super", nil); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &snap) != nil {
		t.Fatalf("snapshot: %d %s", rec.Code, rec.Body.String())
	}
	if len(snap.Pending) != 1 || snap.Pending[0].AutoPick == nil || !snap.Pending[0].AutoPick.Deadline.Equal(timer.NextRun) {
		t.Fatalf("pending auto-pick projection = %+v", snap.Pending)
	}

	bad := call(http.MethodPost, "/api/super/reply", map[string]any{
		"text": "缺撤回说明", "options": []string{"A", "B"}, "auto_pick": 1, "auto_pick_action": "local_fix_round",
	})
	if bad.Code != 400 {
		t.Fatalf("missing rollback = %d: %s", bad.Code, bad.Body.String())
	}
	if countActivityKind(t, db, "auto-pick-rejected-hard") != 1 {
		t.Fatalf("hard reject audit = %d, want 1", countActivityKind(t, db, "auto-pick-rejected-hard"))
	}
	highRisk := call(http.MethodPost, "/api/super/reply", map[string]any{
		"text": "是否购买云真机？", "options": []string{"租用一小时（推荐）", "不租用"},
		"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "取消租用",
	})
	if highRisk.Code != 200 || !strings.Contains(highRisk.Body.String(), "auto-pick not scheduled") {
		t.Fatalf("high-risk fallback = %d: %s", highRisk.Code, highRisk.Body.String())
	}
	if countActivityKind(t, db, "auto-pick-rejected-soft") != 1 {
		t.Fatalf("soft reject audit = %d, want 1", countActivityKind(t, db, "auto-pick-rejected-soft"))
	}
}

func TestAutoPickHumanAndTimerHaveOneWinner(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "主链路已通过，是否继续修清？")
	sp.mu.Lock()
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	timer.NextRun = sp.now().Add(-time.Second)
	sp.mu.Unlock()

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		sp.mu.Lock()
		defer sp.mu.Unlock()
		_, _, err := sp.sayWithOptionsLocked("继续修清（推荐）", entry.ID, "", "", "", false, true, "", false)
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		sp.mu.Lock()
		defer sp.mu.Unlock()
		results <- sp.fireAutoPickTimerLocked(timer, sp.now())
	}()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("successful settlements = %d, want exactly one", successes)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := reloaded.entryByIDForTest(entry.ID)
	if stored == nil || stored.AutoPick == nil {
		t.Fatalf("missing stored auto-pick: %+v", stored)
	}
	if stored.AutoPick.State != autoPickFired && stored.AutoPick.State != autoPickCancelled {
		t.Fatalf("unexpected final state: %s", stored.AutoPick.State)
	}
	for _, timer := range reloaded.Timers {
		if timer.DecisionID == entry.ID && timer.Enabled {
			t.Fatal("timer survived settlement")
		}
	}
}

func (st *State) entryByIDForTest(id string) (*Entry, int) {
	for i, entry := range st.Entries {
		if entry.ID == id {
			return entry, i
		}
	}
	return nil, -1
}

func TestAutoPickCancelAndGlobalCloseSurviveReload(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	first := createTestAutoPick(t, sp, "第一张卡")
	second := createTestAutoPick(t, sp, "第二张卡")
	if rec := call(http.MethodPost, "/api/super/auto-pick/cancel", map[string]string{"id": first.ID}); rec.Code != 200 {
		t.Fatalf("cancel = %d: %s", rec.Code, rec.Body.String())
	}
	// Repeat cancel on an already-cancelled open decision (e.g. another device
	// cancelled first or the first response was lost) succeeds idempotently so
	// custom-reply takeover can open immediately.
	if rec := call(http.MethodPost, "/api/super/auto-pick/cancel", map[string]string{"id": first.ID}); rec.Code != 200 {
		t.Fatalf("idempotent repeat cancel = %d: %s", rec.Code, rec.Body.String())
	}
	if countActivityKind(t, db, "auto-pick-cancelled") != 1 {
		t.Fatalf("repeat cancel wrote duplicate audit: %d", countActivityKind(t, db, "auto-pick-cancelled"))
	}
	// Once the open card is actually dismissed/settled, cancel must return 409.
	sp.mu.Lock()
	sp.st.Dismissed[first.ID] = true
	sp.mu.Unlock()
	if rec := call(http.MethodPost, "/api/super/auto-pick/cancel", map[string]string{"id": first.ID}); rec.Code != http.StatusConflict {
		t.Fatalf("cancel settled card = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	delete(sp.st.Dismissed, first.ID)
	sp.mu.Unlock()
	settings := map[string]any{"auto_pick_seconds": 0}
	body, _ := json.Marshal(map[string]any{"settings": settings})
	if rec := call(http.MethodPost, "/api/super/settings", json.RawMessage(body)); rec.Code != 200 {
		t.Fatalf("close settings = %d: %s", rec.Code, rec.Body.String())
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Settings.AutoPickSeconds != 0 {
		t.Fatalf("auto_pick_seconds = %d", reloaded.Settings.AutoPickSeconds)
	}
	for _, id := range []string{first.ID, second.ID} {
		entry, _ := reloaded.entryByIDForTest(id)
		if entry == nil || entry.AutoPick.State != autoPickCancelled {
			t.Fatalf("%s was not durably cancelled: %+v", id, entry)
		}
	}
	for _, timer := range reloaded.Timers {
		if timer.DecisionID != "" && timer.Enabled {
			t.Fatalf("enabled internal timer after close: %+v", timer)
		}
	}
}

func TestAutoPickDisabledSettingLeavesManualCardWithWarning(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	body, err := json.Marshal(map[string]any{"settings": map[string]any{"auto_pick_seconds": 0}})
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(http.MethodPost, "/api/super/settings", json.RawMessage(body)); rec.Code != 200 {
		t.Fatalf("disable auto-pick = %d: %s", rec.Code, rec.Body.String())
	}
	rec := call(http.MethodPost, "/api/super/reply", map[string]any{
		"text": "设置关闭后仍应保留人工选择", "options": []string{"继续修清（推荐）", "先暂停"},
		"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止后续改动；若已修改则本地还原并回报",
	})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "auto-pick not scheduled: disabled by settings; the question remains a manual decision") {
		t.Fatalf("disabled warning = %d: %s", rec.Code, rec.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	id, _ := response["entry"].(string)
	entry, _ := sp.entryLocked(id)
	if entry == nil || entry.AutoPick != nil || len(entry.Options) != 2 {
		t.Fatalf("manual fallback entry = %+v", entry)
	}
	for _, timer := range sp.st.Timers {
		if timer.DecisionID == id {
			t.Fatalf("disabled setting created a timer: %+v", timer)
		}
	}
	if countActivityKind(t, db, "auto-pick-scheduled") != 0 {
		t.Fatal("disabled setting wrote a scheduled audit")
	}
	if countActivityKind(t, db, "auto-pick-rejected-soft") != 1 {
		t.Fatalf("disabled setting soft reject audit = %d, want 1", countActivityKind(t, db, "auto-pick-rejected-soft"))
	}
}

func TestAutoPickHeldEntryFiresAfterStrictReload(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "一张已经挤出最近消息窗口的卡")
	sp.mu.Lock()
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	timer.NextRun = sp.now().Add(-time.Second)
	if err := writeTimerRow(db, timer); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	reloaded.Entries = nil
	reloaded.Held = []string{entry.ID}
	restarted := &Super{s: sp.s, db: db, st: reloaded, subs: map[chan struct{}]bool{}}
	restarted.mu.Lock()
	restarted.cacheHeldEntryLocked(entry.ID, nil)
	restartedTimer := restarted.autoPickTimerLocked(timer.ID)
	if restartedTimer == nil {
		t.Fatal("timer did not survive reload")
	}
	if err := restarted.fireAutoPickTimerLocked(restartedTimer, restarted.now()); err != nil {
		restarted.mu.Unlock()
		t.Fatal(err)
	}
	restarted.mu.Unlock()
	if pending := restarted.pendingLocked(restarted.now()); len(pending) != 0 {
		t.Fatalf("fired held card is still pending: %+v", pending)
	}
	stored, _ := restarted.entryLocked(entry.ID)
	if stored.AutoPick.State != autoPickFired {
		t.Fatalf("held card state = %s", stored.AutoPick.State)
	}
}

func TestLoadTimersStrictRejectsMalformedJSON(t *testing.T) {
	_, db, _ := newPendingTestEnv(t)
	if _, err := db.Exec(`INSERT INTO timers(id,data) VALUES('broken-auto-pick','{')`); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(db); err == nil || !strings.Contains(err.Error(), "broken-auto-pick") {
		t.Fatalf("malformed timer was not rejected with its ID: %v", err)
	}
}

func TestAutoPickReceiptCursorAndPagination(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	base := time.Now()
	for i := 0; i < 51; i++ {
		entry := &Entry{ID: fmt.Sprintf("e%d", i+1), Role: "collie", Thread: mainThread, Text: "receipt", At: base, Options: []string{"A"}, AutoPick: &AutoPick{Choice: "A", State: autoPickFired, SettledAt: base, ReceiptSeq: int64(i + 1)}}
		if err := writeEntryForAutoPickTest(db, entry); err != nil {
			t.Fatal(err)
		}
	}
	var page struct {
		Receipts []AutoPickReceipt `json:"receipts"`
		Cursor   int64             `json:"cursor"`
		HasMore  bool              `json:"has_more"`
	}
	if rec := call(http.MethodGet, "/api/super/auto-picks?after=0", nil); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
		t.Fatalf("receipts page 1: %d %s", rec.Code, rec.Body.String())
	}
	if len(page.Receipts) != 50 || !page.HasMore || page.Cursor != 50 {
		t.Fatalf("page 1 = %+v", page)
	}
	page.Receipts = nil
	if rec := call(http.MethodGet, fmt.Sprintf("/api/super/auto-picks?after=%d", page.Cursor), nil); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
		t.Fatalf("receipts page 2: %d %s", rec.Code, rec.Body.String())
	}
	if len(page.Receipts) != 1 || page.HasMore || page.Cursor != 51 {
		t.Fatalf("page 2 = %+v", page)
	}
	page.Receipts = nil
	if rec := call(http.MethodGet, "/api/super/auto-picks", nil); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
		t.Fatalf("receipt initialization: %d %s", rec.Code, rec.Body.String())
	}
	if len(page.Receipts) != 0 || page.Cursor != 51 || page.HasMore {
		t.Fatalf("initialization replayed history: %+v", page)
	}
	_ = sp
}

func TestAutoPickReceiptCursorFollowsFireOrder(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	longCard := createTestAutoPick(t, sp, "先创建但后到期的卡")
	shortCard := createTestAutoPick(t, sp, "后创建但先到期的卡")
	if err := fireTestAutoPick(t, sp, shortCard); err != nil {
		t.Fatal(err)
	}
	var first struct {
		Receipts []AutoPickReceipt `json:"receipts"`
		Cursor   int64             `json:"cursor"`
	}
	rec := call(http.MethodGet, "/api/super/auto-picks?after=0", nil)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &first) != nil {
		t.Fatalf("first receipt page = %d: %s", rec.Code, rec.Body.String())
	}
	if len(first.Receipts) != 1 || first.Receipts[0].ID != shortCard.ID || first.Cursor <= 0 {
		t.Fatalf("first receipt page = %+v, want only %s", first, shortCard.ID)
	}
	if err := fireTestAutoPick(t, sp, longCard); err != nil {
		t.Fatal(err)
	}
	var second struct {
		Receipts []AutoPickReceipt `json:"receipts"`
		Cursor   int64             `json:"cursor"`
		HasMore  bool              `json:"has_more"`
	}
	rec = call(http.MethodGet, fmt.Sprintf("/api/super/auto-picks?after=%d", first.Cursor), nil)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &second) != nil {
		t.Fatalf("second receipt page = %d: %s", rec.Code, rec.Body.String())
	}
	if len(second.Receipts) != 1 || second.Receipts[0].ID != longCard.ID || second.Cursor <= first.Cursor || second.HasMore {
		t.Fatalf("late-firing older card was skipped: first=%+v second=%+v want %s", first, second, longCard.ID)
	}
	var initial struct {
		Receipts []AutoPickReceipt `json:"receipts"`
		Cursor   int64             `json:"cursor"`
	}
	rec = call(http.MethodGet, "/api/super/auto-picks", nil)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &initial) != nil {
		t.Fatalf("receipt initialization = %d: %s", rec.Code, rec.Body.String())
	}
	if len(initial.Receipts) != 0 || initial.Cursor != second.Cursor {
		t.Fatalf("initialization = %+v, want empty page at cursor %d", initial, second.Cursor)
	}
}

func TestAutoPickReceiptMigrationDeliversUnreadLegacyReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	legacy, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	entry := &Entry{ID: "e20", Role: "collie", Thread: mainThread, Text: "升级前已触发", At: at, Options: []string{"A"}, AutoPick: &AutoPick{Choice: "A", State: autoPickFired, SettledAt: at}}
	if err := writeEntryForAutoPickTest(legacy, entry); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	sp := &Super{db: db}
	srv := withTestSuper(&Server{}, sp)
	rec := httptest.NewRecorder()
	srv.superAutoPickReceipts(rec, httptest.NewRequest(http.MethodGet, "/api/super/auto-picks?after=10", nil))
	var page struct {
		Receipts []AutoPickReceipt `json:"receipts"`
		Cursor   int64             `json:"cursor"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
		t.Fatalf("upgraded receipt page = %d: %s", rec.Code, rec.Body.String())
	}
	if len(page.Receipts) != 1 || page.Receipts[0].ID != entry.ID || page.Cursor != 20 {
		t.Fatalf("saved cursor 10 missed legacy receipt after upgrade: %+v", page)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var receiptSeq int64
	if err := reopened.QueryRow(`SELECT data->>'$.auto_pick.receipt_seq' FROM entries WHERE id='e20'`).Scan(&receiptSeq); err != nil {
		t.Fatal(err)
	}
	if receiptSeq != 20 {
		t.Fatalf("idempotent migration changed receipt_seq to %d", receiptSeq)
	}
}

func writeEntryForAutoPickTest(db *sql.DB, entry *Entry) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES(?,?,?,?,?)`, entry.ID, idNum(entry.ID), entry.At.Unix(), entry.Thread, string(data))
	return err
}

func TestParseReplyAutoPickFlags(t *testing.T) {
	body, err := parseReply([]string{
		"--opt", "A", "--opt", "B",
		"--auto-pick=1", "--auto-pick-action=local_fix_round", "--auto-pick-rollback=本地还原",
		"--evidence-file", "/tmp/report.md", "继续？",
	}, strings.NewReader(""), false)
	if err != nil {
		t.Fatal(err)
	}
	if body["auto_pick"] != 1 || body["auto_pick_action"] != "local_fix_round" || body["auto_pick_rollback"] != "本地还原" {
		t.Fatalf("auto-pick flags = %+v", body)
	}
	ev, _ := body["evidence_files"].([]string)
	if len(ev) != 1 || ev[0] != "/tmp/report.md" {
		t.Fatalf("evidence_files = %+v", body["evidence_files"])
	}
	if _, err := parseReply([]string{"--opt", "A", "--auto-pick=1", "--auto-pick=2", "继续？"}, strings.NewReader(""), false); err == nil {
		t.Fatal("duplicate auto-pick flag was accepted")
	}
	if _, err := parseReply([]string{"--thread", "ext:larkx:oc_1", "--evidence-file", "/tmp/a.md", "hi"}, strings.NewReader(""), false); err == nil {
		t.Fatal("--evidence-file on external thread was accepted")
	}
}

func TestAutoPickCorrectionReplacesOnlyBeforeFirstAttempt(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "尚未投递时可以替换自动选择")
	if err := fireTestAutoPick(t, sp, entry); err != nil {
		t.Fatal(err)
	}
	var original *Trigger
	for _, trigger := range sp.st.Triggers {
		if trigger.Source == autoPickSource && trigger.Entry == entry.ID {
			original = trigger
		}
	}
	rec := call(http.MethodPost, "/api/super/auto-pick/correct", map[string]string{"id": entry.ID, "choice": "先暂停"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"mode":"replaced"`) {
		t.Fatalf("replace = %d: %s", rec.Code, rec.Body.String())
	}
	if original == nil || original.Status != "ignored" {
		t.Fatalf("unattempted original was not ignored: %+v", original)
	}
}

func TestAutoPickFirstAttemptSurvivesRetryAndReload(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "重试也要保留首次投递证据")
	if err := fireTestAutoPick(t, sp, entry); err != nil {
		t.Fatal(err)
	}
	var original *Trigger
	for _, trigger := range sp.st.Triggers {
		if trigger.Source == autoPickSource && trigger.Entry == entry.ID {
			original = trigger
		}
	}
	sp.mu.Lock()
	if !sp.beginDeliveryLocked(routerName, "router:p1", []*Trigger{original}, false) {
		sp.mu.Unlock()
		t.Fatal("could not begin automatic delivery")
	}
	attemptAt := original.FirstDeliveryAttemptAt
	sp.finishDeliveryLocked(routerName, []*Trigger{original}, true, "")
	sp.mu.Unlock()
	if attemptAt.IsZero() || !original.FirstDeliveryAttemptAt.Equal(attemptAt) {
		t.Fatalf("first attempt changed across retry: %v -> %v", attemptAt, original.FirstDeliveryAttemptAt)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	stored := reloaded.trigger(original.ID)
	if stored == nil || !stored.FirstDeliveryAttemptAt.Equal(attemptAt) {
		t.Fatalf("persisted first attempt = %+v, want %v", stored, attemptAt)
	}
}

func TestAutoPickTimerPruning(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-30 * 24 * time.Hour)
	old := now.Add(-45 * 24 * time.Hour)
	recent := now.Add(-5 * 24 * time.Hour)
	tests := []struct {
		name  string
		timer *Timer
		want  bool
	}{
		{name: "cancelled before firing", timer: &Timer{DecisionID: "e1", Spec: "auto-pick", NextRun: old}, want: true},
		{name: "fired", timer: &Timer{DecisionID: "e2", Spec: "auto-pick", NextRun: old, LastRun: &old}, want: true},
		{name: "recently cancelled", timer: &Timer{DecisionID: "e3", Spec: "auto-pick", NextRun: recent}, want: false},
		{name: "still enabled", timer: &Timer{DecisionID: "e4", Spec: "auto-pick", NextRun: old, Enabled: true}, want: false},
		{name: "missing timestamp evidence", timer: &Timer{DecisionID: "e5", Spec: "auto-pick"}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isStaleDisabledTimer(test.timer, cutoff); got != test.want {
				t.Fatalf("isStaleDisabledTimer() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestAutoPickCorrectionHonoursPermanentAttemptMarker(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "自动选择后可改选")
	if err := fireTestAutoPick(t, sp, entry); err != nil {
		t.Fatal(err)
	}
	var original *Trigger
	for _, trigger := range sp.st.Triggers {
		if trigger.Source == autoPickSource && trigger.Entry == entry.ID {
			original = trigger
		}
	}
	if original == nil {
		t.Fatal("automatic trigger is missing")
	}
	original.FirstDeliveryAttemptAt = sp.now()
	original.Status = "queued"
	original.Deliveries = nil
	body := map[string]string{"id": entry.ID, "choice": "先暂停"}
	rec := call(http.MethodPost, "/api/super/auto-pick/correct", body)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"mode":"correction"`) {
		t.Fatalf("correction = %d: %s", rec.Code, rec.Body.String())
	}
	if original.Status != "queued" {
		t.Fatalf("attempted trigger was incorrectly cancelled: %s", original.Status)
	}
	updated, _ := sp.entryLocked(entry.ID)
	if updated.AutoPick.Choice != "继续修清（推荐）" || updated.AutoPick.Correction == nil || updated.AutoPick.Correction.Choice != "先暂停" {
		t.Fatalf("correction did not preserve history: %+v", updated.AutoPick)
	}
}
