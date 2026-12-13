package collie

import "testing"

func TestKBHistoryWidenRequiresReapproval(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)

	state, err := sp.kb.kbPlanBackfill([]kbHistoryPlan{{Source: "ext:larkx", Read: true, Store: false, Days: 7}})
	if err != nil || state.Status != kbHistoryPaused {
		t.Fatalf("plan: status=%q err=%v", state.Status, err)
	}

	// A resume within the approved scope starts the backfill.
	ok, err := sp.kb.kbResumeBackfill(map[string]kbHistoryPlan{
		"ext:larkx": {Source: "ext:larkx", Read: true, Store: false, Days: 7},
	})
	if err != nil || ok.Status != kbHistoryRunning {
		t.Fatalf("resume within scope: %+v err=%v", ok, err)
	}

	// Widening the days must be rejected until a human re-approves.
	if _, err := sp.kb.kbResumeBackfill(map[string]kbHistoryPlan{
		"ext:larkx": {Source: "ext:larkx", Read: true, Store: false, Days: 30},
	}); err == nil {
		t.Fatal("widened backfill must require re-approval")
	}
	// Switching on store without approval is likewise rejected.
	if _, err := sp.kb.kbResumeBackfill(map[string]kbHistoryPlan{
		"ext:larkx": {Source: "ext:larkx", Read: true, Store: true, Days: 7},
	}); err == nil {
		t.Fatal("unapproved store scope must be rejected")
	}

	stopped, err := sp.kb.kbStopBackfill()
	if err != nil || stopped.Status != kbHistoryStopping {
		t.Fatalf("stop: %+v err=%v", stopped, err)
	}
}

func TestKBHistoryRejectsUnknownSourceAndBadDays(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	if _, err := sp.kb.kbPlanBackfill([]kbHistoryPlan{{Source: "ext:larkx", Read: true, Days: 7}}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.kbResumeBackfill(map[string]kbHistoryPlan{
		"ext:unknown": {Source: "ext:unknown", Read: true, Days: 1},
	}); err == nil {
		t.Fatal("a source outside the approved plan must be rejected")
	}
	if _, err := sp.kb.kbPlanBackfill([]kbHistoryPlan{{Source: "ext:larkx", Days: -1}}); err == nil {
		t.Fatal("negative days must be rejected")
	}
}
