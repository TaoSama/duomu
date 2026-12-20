package duomu

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDreamSkillLedgerLifecycle(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	day := time.Date(2026, time.January, 2, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return day }
	ingest := func(candidates, fixes, landed string) {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if err := sp.ingestDreamSkillsLocked(journalName(day)+".md", candidates, fixes, landed, day); err != nil {
			t.Fatal(err)
		}
	}
	reload := func() {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		st, err := loadState(db)
		if err != nil {
			t.Fatal(err)
		}
		sp.st = st
	}

	sp.checkDreamSkillCard(day)
	if len(sp.st.Entries) != 0 {
		t.Fatal("an empty ledger published a card")
	}
	ingest("Build report、`build  REPORT`、整理日志。", "", "")
	reload()
	sp.checkDreamSkillCard(day.Add(-time.Minute))
	sp.checkDreamSkillCard(day.Add(9 * time.Hour))
	if len(sp.st.Entries) != 0 {
		t.Fatal("a card was published outside the day window")
	}
	sp.checkDreamSkillCard(day)
	card := sp.st.Entries[0].ID
	reload() // the card and its candidate bindings must survive without a flush
	sp.checkDreamSkillCard(day)
	if got := pendingIDs(t, call); !slices.Equal(got, []string{card}) {
		t.Fatalf("pending after restart = %v", got)
	}
	ingest("归档巡检", "build report（补充示例）", "")
	e, _ := sp.entryLocked(card)
	if !strings.Contains(e.Text, "整理日志") || strings.Contains(e.Text, "Build report") || strings.Contains(e.Text, "归档巡检") {
		t.Fatalf("partially landed card was not refreshed in place: %q", e.Text)
	}
	day = day.AddDate(0, 0, 1)
	sp.checkDreamSkillCard(day)
	if old, _ := sp.reminderItemsLocked(day); len(old) != 0 {
		t.Fatalf("candidate reappeared in the daily reminder: %+v", old)
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{card}) {
		t.Fatalf("queued candidate produced a second active card: %v", got)
	}

	ingest("", "", "整理日志")
	rec := call("GET", "/api/super/decision?id="+card, nil)
	var decision Decision
	if err := json.Unmarshal(rec.Body.Bytes(), &decision); err != nil || decision.Status != decisionDone ||
		decision.Answer == nil || decision.Answer.By != byCollie {
		t.Fatalf("journal confirmation did not close the decision: %s (%v)", rec.Body, err)
	}
	if rec = call("POST", "/api/super/decide", map[string]string{"id": card, "choice": dreamSkillPersonal}); rec.Code != http.StatusConflict {
		t.Fatalf("stale card accepted a choice: %d %s", rec.Code, rec.Body)
	}
	sp.checkDreamSkillCard(day)
	second := sp.st.Entries[len(sp.st.Entries)-1].ID
	if got := pendingIDs(t, call); second == card || !slices.Equal(got, []string{second}) {
		t.Fatalf("pending = %v, want new card %s", got, second)
	}
	if rec := call("POST", "/api/super/decide", map[string]string{"id": second, "reply": "随便"}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("free-text decision status = %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", "/api/super/decide", map[string]string{"id": second, "choice": dreamSkillSkip}); rec.Code != http.StatusOK {
		t.Fatalf("skip status = %d %s", rec.Code, rec.Body)
	}
	skipped := sp.st.Triggers[len(sp.st.Triggers)-1]
	if skipped.Status != "ignored" || len(skipped.Targets) != 0 {
		t.Fatalf("skip routed a task: %+v", skipped)
	}
	checkSkip := func() {
		t.Helper()
		reply, _ := sp.entryLocked(skipped.Ref)
		if reply == nil || reply.Text != dreamSkillSkip {
			t.Fatalf("missing local skip reply: %+v", reply)
		}
		entries := []*Entry{reply}
		rows := sp.receiptEntriesLocked(entries, nil, sp.historicalReceiptTriggers(entries))
		if len(rows) != 1 || rows[0].Removed || rows[0].Receipt != nil {
			t.Fatalf("local decision should stay visible without a delivery action: %+v", rows)
		}
	}
	checkSkip()
	ingest("Build report、整理日志、归档巡检", "", "")
	day = day.AddDate(0, 0, 1)
	reload()
	checkSkip()
	sp.checkDreamSkillCard(day)
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("closed candidates returned as pending: %v", got)
	}
}

func TestDreamSkillChoiceCommitsWithRouterDelivery(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	day := time.Date(2026, time.January, 2, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return day }
	sp.mu.Lock()
	err := sp.ingestDreamSkillsLocked(journalName(day)+".md", "整理日志、归档巡检", "", "", day)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	sp.checkDreamSkillCard(day)
	card := sp.st.Entries[0].ID
	if _, err := db.Exec(`CREATE TRIGGER fail_skill_choice BEFORE UPDATE OF outcome ON dream_skill_candidates
		BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"text": dreamSkillProject, "re": card, "pick": true, "client_id": "test-choice"}
	if rec := call("POST", "/api/super/say", body); rec.Code < 500 {
		t.Fatalf("expected a storage failure, got %d %s", rec.Code, rec.Body)
	}
	var triggers int
	if err := db.QueryRow(`SELECT count(*) FROM triggers`).Scan(&triggers); err != nil || triggers != 0 {
		t.Fatalf("failed choice committed %d triggers: %v", triggers, err)
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{card}) {
		t.Fatalf("failed choice closed the card: %v", got)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_skill_choice`); err != nil {
		t.Fatal(err)
	}
	ack := call("POST", "/api/super/say", body)
	if ack.Code != http.StatusOK {
		t.Fatalf("approval failed: %d %s", ack.Code, ack.Body)
	}
	retry := call("POST", "/api/super/say", body)
	if retry.Code != http.StatusOK || retry.Body.String() != ack.Body.String() {
		t.Fatalf("approval replay = %d %s, want %s", retry.Code, retry.Body, ack.Body)
	}
	if len(sp.st.Triggers) != 1 {
		t.Fatalf("approval published %d triggers", len(sp.st.Triggers))
	}
	if got := sp.st.Triggers[0]; got.Status != "queued" || !strings.Contains(got.Text, "再告诉我仓库名") ||
		!strings.Contains(got.Text, "- 整理日志\n- 归档巡检") {
		t.Fatalf("Router did not receive the approval and candidates: %+v", got)
	}
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("approval left a pending card: %v", got)
	}
}
