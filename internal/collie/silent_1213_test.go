package collie

import (
	"database/sql"
	"net/http"
	"testing"
	"time"
)

// closedTestDB returns a handle whose queries always fail, standing in for a
// transient SQLite read error without corrupting the real test database.
func closedTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return db
}

func publishDreamTestCard(t *testing.T, sp *Super, day time.Time) string {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if err := sp.ingestDreamSkillsLocked(journalName(day)+".md", "整理日志、归档巡检", "", "", day); err != nil {
		t.Fatal(err)
	}
	if err := sp.publishDreamSkillCardLocked(day); err != nil {
		t.Fatal(err)
	}
	if len(sp.st.Entries) == 0 {
		t.Fatal("no dream skill card published")
	}
	return sp.st.Entries[len(sp.st.Entries)-1].ID
}

func TestDreamSkillOutcomeDistinguishesMissingRowFromReadError(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	day := time.Date(2026, time.January, 2, 9, 0, 0, 0, time.Local)
	card := publishDreamTestCard(t, sp, day)

	sp.mu.Lock()
	status, _, err := sp.dreamSkillOutcomeLocked(card)
	sp.mu.Unlock()
	if err != nil || status != decisionOpen {
		t.Fatalf("healthy outcome = %q %v, want open", status, err)
	}

	realDB := sp.db
	sp.db = closedTestDB(t)
	sp.mu.Lock()
	status, _, err = sp.dreamSkillOutcomeLocked(card)
	sp.mu.Unlock()
	if err == nil || status != "" {
		t.Fatalf("read failure = %q %v, want non-nil error without a gone/open verdict", status, err)
	}
	sp.db = realDB

	sp.mu.Lock()
	status, _, err = sp.dreamSkillOutcomeLocked("e-does-not-exist")
	sp.mu.Unlock()
	if err != nil || status != decisionGone {
		t.Fatalf("missing row = %q %v, want decisionGone with no error", status, err)
	}
}

func TestDreamSkillReadErrorKeepsHeldCardAndRecovers(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	day := time.Date(2026, time.January, 2, 9, 0, 0, 0, time.Local)
	card := publishDreamTestCard(t, sp, day)
	sp.mu.Lock()
	sp.st.Held = []string{card}
	realDB := sp.db
	sp.mu.Unlock()

	sp.db = closedTestDB(t)
	sp.mu.Lock()
	keep, drop := sp.nextHeldLocked(day, sp.st.Dismissed, sp.heldEntryLocked)
	sp.mu.Unlock()
	if len(drop) != 0 || len(keep) != 1 || keep[0] != card {
		t.Fatalf("read error evicted the held card: keep=%v drop=%v", keep, drop)
	}

	sp.db = realDB
	sp.mu.Lock()
	keep, drop = sp.nextHeldLocked(day, sp.st.Dismissed, sp.heldEntryLocked)
	sp.mu.Unlock()
	if len(drop) != 0 || len(keep) != 1 {
		t.Fatalf("recovered database should still hold the open card: keep=%v drop=%v", keep, drop)
	}

	// A real settlement after recovery still releases the card.
	sp.mu.Lock()
	if err := sp.ingestDreamSkillsLocked(journalName(day)+".md", "", "", "整理日志、归档巡检", day); err != nil {
		t.Fatal(err)
	}
	keep, drop = sp.nextHeldLocked(day, sp.st.Dismissed, sp.heldEntryLocked)
	sp.mu.Unlock()
	if len(keep) != 0 || len(drop) != 1 || drop[0] != card {
		t.Fatalf("settled card was not released: keep=%v drop=%v", keep, drop)
	}
}

func TestDreamSkillReadErrorSurfaces503AndRecovers(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	day := time.Date(2026, time.January, 2, 9, 0, 0, 0, time.Local)
	card := publishDreamTestCard(t, sp, day)

	realDB := sp.db
	sp.db = closedTestDB(t)
	rec := call("GET", "/api/super/decision?id="+card, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET under read failure = %d %s, want 503", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	triggersBefore := len(sp.st.Triggers)
	sp.mu.Unlock()
	rec = call("POST", "/api/super/decide", map[string]string{"id": card, "choice": dreamSkillSkip})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("decide under read failure = %d %s, want 503", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	triggersAfter := len(sp.st.Triggers)
	sp.mu.Unlock()
	if triggersAfter != triggersBefore {
		t.Fatal("a failed read must not dispatch the choice as a trigger")
	}

	sp.db = realDB
	rec = call("GET", "/api/super/decision?id="+card, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recovered GET = %d %s", rec.Code, rec.Body)
	}
	rec = call("POST", "/api/super/decide", map[string]string{"id": card, "choice": dreamSkillSkip})
	if rec.Code != http.StatusOK {
		t.Fatalf("recovered decide = %d %s", rec.Code, rec.Body)
	}
}

func TestDraftPolicyReadErrorDelaysInsteadOfCancelling(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	now := time.Now()
	// The original request lives only in SQLite, so its lookup goes through
	// triggerByID and actually exercises the read-error path.
	origin := &Trigger{ID: "t-origin", Source: larkSource, Thread: extThreadPrefix + larkxID + ":chat",
		Status: "delivered", At: now, Targets: []string{routerName}}
	cont := &Trigger{ID: "t-cont", Source: inboxDraftResultSource, Thread: origin.Thread,
		Status: "queued", At: now, Targets: []string{routerName},
		DraftRequest: &draftRequestAnchor{ID: origin.ID, Source: larkSource}}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTrigger(tx, origin); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, cont)
	sp.mu.Unlock()

	sp.mu.Lock()
	got, err := sp.draftPolicyTriggerLocked(cont)
	sp.mu.Unlock()
	if err != nil || got == nil || got.ID != origin.ID {
		t.Fatalf("healthy lookup = %+v %v, want the original trigger", got, err)
	}

	realDB := sp.db
	sp.db = closedTestDB(t)
	sp.mu.Lock()
	got, err = sp.draftPolicyTriggerLocked(cont)
	_, allowed := sp.larkDeliveryLocked(cont)
	sp.mu.Unlock()
	if err == nil || got != nil {
		t.Fatalf("read failure = %+v %v, want error without a policy trigger", got, err)
	}
	if allowed {
		t.Fatal("a continuation whose policy cannot be read must fail closed")
	}
	// prepareDelivery takes sp.mu itself; the read error must leave the
	// continuation queued instead of dispatching or cancelling it.
	_, _, _, prepared := sp.prepareDelivery(routerName, "fixture-pane", []*Trigger{cont})
	statusDuringFailure := cont.Status
	if prepared || statusDuringFailure != "queued" {
		t.Fatalf("read failure prepared=%v status=%q, want queued and not delivered", prepared, statusDuringFailure)
	}

	sp.db = realDB
	if _, err := sp.db.Exec(`DELETE FROM triggers WHERE id=?`, origin.ID); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	got, err = sp.draftPolicyTriggerLocked(cont)
	sp.mu.Unlock()
	if err != nil || got != nil {
		t.Fatalf("missing original = %+v %v, want (nil, nil) so the cancel path still fires", got, err)
	}
	sp.mu.Lock()
	sp.cancelLarkDeliveryLocked(cont)
	cancelled := cont.Status
	sp.mu.Unlock()
	if cancelled != "ignored" {
		t.Fatalf("genuinely missing original still cancels: status=%q", cancelled)
	}
}
