package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAttentionSummaryEmpty(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp := &Super{st: defaultState(), nowFn: func() time.Time { return now }}

	got, err := sp.attentionSummary(t.Context(), 7)
	if err != nil {
		t.Fatalf("attentionSummary: %v", err)
	}
	if got.Days != 7 || got.CollieHandled != 0 || got.CollieDialogs != 0 || got.SilentAcks != 0 ||
		got.HumanDecisions != 0 || got.ClosedTasks != 0 || got.ResponseSamples != 0 ||
		got.ResponseMedianSec != nil || got.PendingTotal != 0 || got.PendingOver24h != 0 {
		t.Fatalf("unexpected non-zero summary: %+v", got)
	}
}

func TestAttentionSummaryMetricsAndWindows(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed historical rows into SQLite (including rows older than 7d and inside 30d).
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	dbEntries := []*Entry{
		// 1. Quiet dialog resolved by Collie within 7d -> CollieDialogs (+1), NOT HumanDecisions.
		{
			ID: "e1", Role: "event", Thread: mainThread, At: now.Add(-48 * time.Hour), Ref: "w1",
			Ask: &DialogAsk{
				Pane: "p1", GraceUntil: now.Add(-48*time.Hour + 28*time.Second),
				Done: &Answer{Choice: "Continue", By: byCollie, At: now.Add(-48*time.Hour + 5*time.Second)},
			},
		},
		// 2. Non-quiet auto-trust dialog resolved by Collie within 7d -> CollieDialogs (+1), NOT HumanDecisions.
		{
			ID: "e2", Role: "event", Thread: mainThread, At: now.Add(-24 * time.Hour), Ref: "w2",
			Ask: &DialogAsk{
				Pane: "p2",
				Done: &Answer{Choice: "Yes, I trust this folder", By: byCollie, At: now.Add(-24*time.Hour + 2*time.Second)},
			},
		},
		// 3. Exposed dialog answered by human within 7d -> HumanDecisions (+1), sample = 120s.
		{
			ID: "e3", Role: "event", Thread: mainThread, At: now.Add(-10 * time.Hour), Ref: "w3",
			Ask: &DialogAsk{
				Pane: "p3",
				Done: &Answer{Choice: "Allow", By: byYou, At: now.Add(-10*time.Hour + 120*time.Second)},
			},
		},
		// 4. SilentAck in DB that stays active -> SilentAcks (+1).
		{
			ID: "e4", Role: "user", Thread: mainThread, Text: "noted", At: now.Add(-6 * time.Hour), SilentAck: true,
		},
		// 5. SilentAck in DB that will be cleared in memory -> must NOT be counted.
		{
			ID: "e5", Role: "user", Thread: mainThread, Text: "later replied", At: now.Add(-5 * time.Hour), SilentAck: true,
		},
		// 6. --opt prompt within 7d, answered twice -> HumanDecisions (+1), only FIRST valid reply counts (600s).
		{
			ID: "e6", Role: "collie", Thread: mainThread, Text: "pick plan", Options: []string{"Plan A", "Plan B"},
			At: now.Add(-4 * time.Hour),
		},
		// Non-settling quote on --opt (doesn't match option, Answer=false) -> ignored for timing.
		{
			ID: "e7", Role: "user", Thread: mainThread, Text: "tell me more", Re: &Quote{Entry: "e6"},
			At: now.Add(-4*time.Hour + 60*time.Second),
		},
		// First settling reply -> 600s.
		{
			ID: "e8", Role: "user", Thread: mainThread, Text: "Plan A", Re: &Quote{Entry: "e6"},
			At: now.Add(-4*time.Hour + 600*time.Second),
		},
		// Second follow-up reply -> ignored.
		{
			ID: "e9", Role: "user", Thread: mainThread, Text: "Plan A", Re: &Quote{Entry: "e6"},
			At: now.Add(-4*time.Hour + 1800*time.Second),
		},
		// 7. --check prompt created 10d ago, already settled 9d ago, quoted again 1d ago ->
		//    must NOT count in 7d window (first reply was 9d ago), counts in 30d window (24h = 86400s).
		{
			ID: "e10", Role: "collie", Thread: mainThread, Text: "old check", Check: true,
			At: now.Add(-10 * 24 * time.Hour),
		},
		{
			ID: "e11", Role: "user", Thread: mainThread, Text: "ok", Re: &Quote{Entry: "e10"},
			At: now.Add(-9 * 24 * time.Hour),
		},
		{
			ID: "e12", Role: "user", Thread: mainThread, Text: "re-checking", Re: &Quote{Entry: "e10"},
			At: now.Add(-24 * time.Hour),
		},
		// 8. --check prompt within 7d, answered in 300s -> HumanDecisions (+1), sample = 300s.
		{
			ID: "e13", Role: "collie", Thread: mainThread, Text: "please review", Check: true,
			At: now.Add(-3 * time.Hour),
		},
		{
			ID: "e14", Role: "user", Thread: mainThread, Text: "looks good", Re: &Quote{Entry: "e13"},
			At: now.Add(-3*time.Hour + 300*time.Second),
		},
		// 9. --opt prompt dismissed (no timestamp) -> HumanDecisions (+1), NO response time sample.
		{
			ID: "e15", Role: "collie", Thread: mainThread, Text: "dismissed opt", Options: []string{"Go"},
			At: now.Add(-2 * time.Hour),
		},
		// 10. Leader decision prompt still pending (> 24h) -> HumanDecisions (+1), PendingTotal (+1), PendingOver24h (+1).
		{
			ID: "e16", Role: "collie", Thread: mainThread, Tone: "leader-decision", Text: "extend run?",
			Options: []string{"继续", "停止"}, At: now.Add(-30 * time.Hour),
		},
		// 11. Fresh pending --check (< 24h) -> HumanDecisions (+1), PendingTotal (+1).
		{
			ID: "e17", Role: "collie", Thread: mainThread, Text: "fresh check", Check: true,
			At: now.Add(-2 * time.Hour),
		},
		// 12. Removed entry in DB -> ignored.
		{
			ID: "e18", Role: "collie", Thread: mainThread, Text: "removed", Check: true, Removed: true,
			At: now.Add(-1 * time.Hour),
		},
		// 13. 12d old Collie-resolved dialog -> excluded from 7d, included in 30d.
		{
			ID: "e19", Role: "event", Thread: mainThread, At: now.Add(-12 * 24 * time.Hour), Ref: "w9",
			Ask: &DialogAsk{
				Pane: "p9",
				Done: &Answer{Choice: "Yes", By: byCollie, At: now.Add(-12*24*time.Hour + 4*time.Second)},
			},
		},
	}
	for _, e := range dbEntries {
		if err := writeEntry(tx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	st := defaultState()
	st.Dismissed["e15"] = true
	// In-memory working set contains recent entries including cleared e5 and live blocked worker dialog e20.
	st.Entries = []*Entry{
		{ID: "e5", Role: "user", Thread: mainThread, Text: "later replied", At: now.Add(-5 * time.Hour), SilentAck: false},
		dbEntries[14], // e15 (dismissed)
		dbEntries[15], // e16 (pending >24h, leader-decision)
		dbEntries[16], // e17 (pending <24h)
		// Exposed blocked worker dialog waiting 26h -> HumanDecisions (+1), PendingTotal (+1), PendingOver24h (+1).
		{
			ID: "e20", Role: "event", Thread: mainThread, At: now.Add(-26 * time.Hour), Ref: "w-blocked",
			Ask: &DialogAsk{Pane: "p-blocked", Choices: []string{"Yes", "No"}},
		},
		// Quiet blocked worker dialog -> NOT HumanDecisions, NOT PendingTotal.
		{
			ID: "e21", Role: "event", Thread: mainThread, At: now.Add(-5 * time.Second), Ref: "w-quiet",
			Ask: &DialogAsk{Pane: "p-quiet", GraceUntil: now.Add(20 * time.Second)},
		},
	}
	st.Workers["w-blocked"] = &Worker{Name: "w-blocked", PaneID: "p-blocked", Status: "blocked"}
	st.Workers["w-quiet"] = &Worker{Name: "w-quiet", PaneID: "p-quiet", Status: "blocked"}
	st.TaskFollowups = map[string]*TaskFollowup{
		"tasks/a.md": {Path: "tasks/a.md", Outcome: taskOutcomeDone, ClosedAt: now.Add(-2 * 24 * time.Hour)},
		"tasks/b.md": {Path: "tasks/b.md", Outcome: taskOutcomeDone, ClosedAt: now.Add(-5 * 24 * time.Hour)},
		"tasks/c.md": {Path: "tasks/c.md", Outcome: "abandoned", ClosedAt: now.Add(-1 * 24 * time.Hour)},
		"tasks/d.md": {Path: "tasks/d.md", Outcome: taskOutcomeDone, ClosedAt: now.Add(-15 * 24 * time.Hour)},
		"tasks/e.md": {Path: "tasks/e.md"}, // open
	}

	sp := &Super{
		db:    db,
		st:    st,
		nowFn: func() time.Time { return now },
		leaders: leaderBook{
			runs: map[string]leaderRun{
				"run-1": {ID: "run-1", State: "waiting_human", Decision: "e16"},
			},
		},
	}
	// Mark e16 Ref so leaderDecisionPendingLocked matches run-1.
	st.Entries[2].Ref = "run-1"

	got7, err := sp.attentionSummary(t.Context(), 7)
	if err != nil {
		t.Fatalf("attentionSummary(7): %v", err)
	}
	// 7d expectations:
	// CollieDialogs: e1, e2 = 2
	// SilentAcks: e4 = 1 (e5 cleared in memory)
	// CollieHandled: 3
	// HumanDecisions: e3, e6, e13, e15, e16, e17, e20 = 7
	// ClosedTasks: tasks/a.md, tasks/b.md = 2
	// Samples: e3 (120s), e13 (300s), e6 (600s) -> n=3, nearest-rank index (3-1)/2 = 1 -> 300s
	// PendingTotal: e16 (>24h), e17 (<24h), e20 (>24h) = 3; PendingOver24h = 2
	if got7.CollieDialogs != 2 || got7.SilentAcks != 1 || got7.CollieHandled != 3 {
		t.Fatalf("7d collie handled = %+v, want dialogs=2 silent=1 total=3", got7)
	}
	if got7.HumanDecisions != 7 {
		t.Fatalf("7d human_decisions = %d, want 7", got7.HumanDecisions)
	}
	if got7.ClosedTasks != 2 {
		t.Fatalf("7d closed_tasks = %d, want 2", got7.ClosedTasks)
	}
	if got7.ResponseSamples != 3 || got7.ResponseMedianSec == nil || *got7.ResponseMedianSec != 300 {
		t.Fatalf("7d response = samples:%d median:%v, want 3 / 300", got7.ResponseSamples, got7.ResponseMedianSec)
	}
	if got7.PendingTotal != 3 || got7.PendingOver24h != 2 {
		t.Fatalf("7d pending = %d (over24h %d), want 3 (2)", got7.PendingTotal, got7.PendingOver24h)
	}

	got30, err := sp.attentionSummary(t.Context(), 30)
	if err != nil {
		t.Fatalf("attentionSummary(30): %v", err)
	}
	// 30d adds: e19 (CollieDialogs +1 -> 3), e10 (HumanDecisions +1 -> 8, sample 86400s -> n=4, samples=[120,300,600,86400], idx=(4-1)/2=1 -> 300s), tasks/d.md (ClosedTasks +1 -> 3).
	if got30.CollieDialogs != 3 || got30.CollieHandled != 4 {
		t.Fatalf("30d collie handled = %+v, want dialogs=3 total=4", got30)
	}
	if got30.HumanDecisions != 8 {
		t.Fatalf("30d human_decisions = %d, want 8", got30.HumanDecisions)
	}
	if got30.ClosedTasks != 3 {
		t.Fatalf("30d closed_tasks = %d, want 3", got30.ClosedTasks)
	}
	if got30.ResponseSamples != 4 || got30.ResponseMedianSec == nil || *got30.ResponseMedianSec != 300 {
		t.Fatalf("30d response = samples:%d median:%v, want 4 / 300", got30.ResponseSamples, got30.ResponseMedianSec)
	}
}

func TestSuperAttentionSummaryHTTP(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp := &Super{st: defaultState(), nowFn: func() time.Time { return now }}
	s := withTestSuper(&Server{}, sp)

	for _, tc := range []struct {
		name     string
		query    string
		wantCode int
		wantDays int
	}{
		{name: "default7", query: "", wantCode: http.StatusOK, wantDays: 7},
		{name: "explicit7", query: "?days=7", wantCode: http.StatusOK, wantDays: 7},
		{name: "explicit30", query: "?days=30", wantCode: http.StatusOK, wantDays: 30},
		{name: "invalidNumber", query: "?days=14", wantCode: http.StatusBadRequest},
		{name: "invalidZero", query: "?days=0", wantCode: http.StatusBadRequest},
		{name: "invalidText", query: "?days=week", wantCode: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/super/attention-summary"+tc.query, nil)
			s.superAttentionSummary(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", cc)
			}
			var got AttentionSummary
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got.Days != tc.wantDays {
				t.Fatalf("days = %d, want %d", got.Days, tc.wantDays)
			}
		})
	}
}

func TestAttentionSummaryConcurrentRace(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	st := defaultState()
	st.TaskFollowups = map[string]*TaskFollowup{}
	st.Entries = []*Entry{
		{
			ID: "e1", Role: "event", Thread: mainThread, At: now.Add(-time.Hour), Ref: "w1",
			Ask: &DialogAsk{Pane: "p1", Choices: []string{"Yes", "No"}},
		},
	}
	sp := &Super{st: st, nowFn: func() time.Time { return now }}

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 40 {
				if _, err := sp.attentionSummary(t.Context(), 7); err != nil {
					t.Errorf("attentionSummary: %v", err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 40 {
			sp.mu.Lock()
			e := sp.st.Entries[0]
			if i%2 == 0 {
				e.Ask.Done = &Answer{Choice: "Yes", By: byCollie, At: now}
			} else {
				e.Ask.Done = nil
			}
			sp.st.TaskFollowups["tasks/race.md"] = &TaskFollowup{
				Path: "tasks/race.md", Outcome: taskOutcomeDone, ClosedAt: now,
			}
			sp.mu.Unlock()
		}
	}()
	wg.Wait()
}
