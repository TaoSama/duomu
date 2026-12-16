package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSessionActivityAt(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}

	if got := sessionActivityAt("", mt); !got.IsZero() {
		t.Fatalf("empty path = %v, want zero", got)
	}
	if got := sessionActivityAt(filepath.Join(dir, "missing.jsonl"), mt); !got.IsZero() {
		t.Fatalf("missing file = %v, want zero", got)
	}
	older := mt.Add(-5 * time.Minute)
	if got := sessionActivityAt(p, older); !got.Equal(mt) {
		t.Fatalf("mtime > human = %v, want %v", got, mt)
	}
	newer := mt.Add(5 * time.Minute)
	if got := sessionActivityAt(p, newer); !got.Equal(newer) {
		t.Fatalf("human > mtime = %v, want %v", got, newer)
	}
}

func TestSeenPanesSameCompletionSeqToleratesSessionWobble(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	const pane = "w1:p1@mac"
	act := now.Add(-time.Minute)

	sp.observeAt(pane, "done", seenRound{Session: "sess-a", CompletionSeq: 8860, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Reconnect where session lookup temporarily resolves a different ID while
	// herdr's monotonic CompletionSeq is unchanged: must stay idle.
	now = now.Add(10 * time.Minute)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "sess-b", CompletionSeq: 8860, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 1})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("same CompletionSeq with session wobble = (%q, %v), want (idle, zero)", st, ds)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

	// If a genuinely different session has ActivityAt > SeenAt even with a colliding seq, surface done.
	now = now.Add(2 * time.Minute)
	st, _ = sp.observeAt(pane, "done", seenRound{Session: "sess-c", CompletionSeq: 8860, HasAgent: true, ActivityAt: now.Add(-10 * time.Second)}, listVersion{Epoch: 2, Seq: 2})
	if st != "done" {
		t.Fatalf("different session with newer ActivityAt = %q, want done", st)
	}
}

func TestSeenPanesSameCompletionSeqSurvivesTransientNonDone(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	const seenPane = "w1:p1@mac"
	const unseenPane = "w1:p2@mac"
	sp.observeAt(seenPane, "done", seenRound{Session: "s1", CompletionSeq: 114, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.observeAt(unseenPane, "done", seenRound{Session: "s2", CompletionSeq: 200, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(
		map[string]bool{seenPane: true, unseenPane: true},
		map[string]bool{"mac": true},
		map[string]listVersion{"mac": {Epoch: 1, Seq: 1}},
		1,
		map[string]bool{"mac": true},
	)
	now = now.Add(time.Minute)
	if err := sp.mark(seenPane); err != nil {
		t.Fatal(err)
	}

	// Simulate hub restart reloading pane_seen before reconnect glitch.
	sp = &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	// Transient working/blocked (e.g. cold dialog check on reconnect) then back to done with same CompletionSeq.
	now = now.Add(5 * time.Minute)
	sp.observeAt(seenPane, "blocked", seenRound{Session: "s1", CompletionSeq: 114, HasAgent: true}, listVersion{Epoch: 2, Seq: 1})
	sp.observeAt(unseenPane, "working", seenRound{Session: "s2", CompletionSeq: 200, HasAgent: true}, listVersion{Epoch: 2, Seq: 1})
	sp.finishSyncAt(
		map[string]bool{seenPane: true, unseenPane: true},
		map[string]bool{"mac": true},
		map[string]listVersion{"mac": {Epoch: 2, Seq: 1}},
		2,
		map[string]bool{"mac": true},
	)

	now = now.Add(2 * time.Second)
	stSeen, dsSeen := sp.observeAt(seenPane, "done", seenRound{Session: "s1", CompletionSeq: 114, HasAgent: true}, listVersion{Epoch: 2, Seq: 2})
	if stSeen != "idle" || !dsSeen.IsZero() {
		t.Fatalf("seen pane returning to same CompletionSeq after transient non-done = (%q, %v), want (idle, zero)", stSeen, dsSeen)
	}
	stUnseen, _ := sp.observeAt(unseenPane, "done", seenRound{Session: "s2", CompletionSeq: 200, HasAgent: true}, listVersion{Epoch: 2, Seq: 2})
	if stUnseen != "done" {
		t.Fatalf("unseen pane returning to same CompletionSeq = %q, want done", stUnseen)
	}

	// A real new turn advances CompletionSeq -> becomes unread.
	now = now.Add(time.Minute)
	sp.observeAt(seenPane, "working", seenRound{Session: "s1", CompletionSeq: 114, HasAgent: true}, listVersion{Epoch: 2, Seq: 3})
	now = now.Add(3 * time.Second)
	stNew, dsNew := sp.observeAt(seenPane, "done", seenRound{Session: "s1", CompletionSeq: 115, HasAgent: true}, listVersion{Epoch: 2, Seq: 4})
	if stNew != "done" || !dsNew.Equal(now) {
		t.Fatalf("genuine new CompletionSeq = (%q, %v), want (done, %v)", stNew, dsNew, now)
	}
}

func TestSeenPanesHerdrRestartSeqCollision(t *testing.T) {
	t.Run("restart clears lastSeenSeq when non-done reports seq 0", func(t *testing.T) {
		now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		sp := &seenPanes{now: func() time.Time { return now }}
		const pane = "w1:p1@mac"
		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
		now = now.Add(time.Minute)
		if err := sp.mark(pane); err != nil {
			t.Fatal(err)
		}

		// herdr restarted: restored pane reports working with CompletionSeq=0,
		// then its first genuine completion collides with old seq 3.
		now = now.Add(time.Hour)
		sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 0, HasAgent: true}, listVersion{Epoch: 1, Seq: 2})
		now = now.Add(time.Minute)
		st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true, ActivityAt: now}, listVersion{Epoch: 1, Seq: 3})
		if st != "done" {
			t.Fatalf("genuine completion after herdr restart swallowed: %q, want done", st)
		}
	})

	t.Run("restart seq collision without ActivityAt still surfaces done", func(t *testing.T) {
		now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		sp := &seenPanes{now: func() time.Time { return now }}
		const pane = "w1:p1@mac"
		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
		now = now.Add(time.Minute)
		if err := sp.mark(pane); err != nil {
			t.Fatal(err)
		}

		now = now.Add(time.Hour)
		sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 0, HasAgent: true}, listVersion{Epoch: 1, Seq: 2})
		now = now.Add(time.Minute)
		st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true}, listVersion{Epoch: 1, Seq: 3})
		if st != "done" {
			t.Fatalf("seq collision without ActivityAt swallowed: %q, want done", st)
		}
	})

	t.Run("newer ActivityAt overrides matching lastSeenSeq even with same Session", func(t *testing.T) {
		now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		sp := &seenPanes{now: func() time.Time { return now }}
		const pane = "w1:p1@mac"
		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
		now = now.Add(time.Minute)
		if err := sp.mark(pane); err != nil {
			t.Fatal(err)
		}

		now = now.Add(time.Minute)
		sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true}, listVersion{Epoch: 1, Seq: 2})
		now = now.Add(time.Minute)
		st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 3, HasAgent: true, ActivityAt: now}, listVersion{Epoch: 1, Seq: 3})
		if st != "done" {
			t.Fatalf("same-seq completion with ActivityAt > SeenAt swallowed: %q, want done", st)
		}
	})
}

func TestSeenPanesGenuineTurnAfterReconnectWithCachedActivity(t *testing.T) {
	t.Run("post-grace short turn with stale cached ActivityAt", func(t *testing.T) {
		now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		sp := &seenPanes{now: func() time.Time { return now }}
		const pane = "w1:p1@mac"
		act := now.Add(-time.Minute)

		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 1, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
		now = now.Add(time.Minute)
		if err := sp.mark(pane); err != nil {
			t.Fatal(err)
		}

		// Reconnect with herdr unchanged.
		now = now.Add(10 * time.Minute)
		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

		// 1 hour later: genuine 3s turn finishes while 4s title cache still holds old ActivityAt.
		now = now.Add(time.Hour)
		sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 2})
		now = now.Add(3 * time.Second)
		st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 7, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 3})
		now = now.Add(5 * time.Second)
		st2, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 7, HasAgent: true, ActivityAt: now.Add(-6 * time.Second)}, listVersion{Epoch: 2, Seq: 4})
		if st != "done" || st2 != "done" {
			t.Fatalf("genuine new completion swallowed: first=%q later=%q, want done", st, st2)
		}
	})

	t.Run("inside-grace short turn with stale cached ActivityAt", func(t *testing.T) {
		now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		sp := &seenPanes{now: func() time.Time { return now }}
		const pane = "w1:p1@mac"
		act := now.Add(-time.Minute)

		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 1, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
		now = now.Add(time.Minute)
		if err := sp.mark(pane); err != nil {
			t.Fatal(err)
		}

		// Reconnect, then 5s later (still inside reconnectSeenGrace) a real 3s turn runs.
		now = now.Add(10 * time.Minute)
		sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 1})
		sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

		now = now.Add(5 * time.Second)
		sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 2})
		now = now.Add(3 * time.Second)
		st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 7, HasAgent: true, ActivityAt: act}, listVersion{Epoch: 2, Seq: 3})
		if st != "done" {
			t.Fatalf("genuine in-grace turn after working = %q, want done", st)
		}
	})
}

func TestSeenPanesReconnectSuppressesBaselineReplayAndRespectsGrace(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	const pane = "w1:p1@mac"
	actT := now.Add(-1 * time.Minute)

	sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 4, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})

	now = now.Add(time.Minute)
	if st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 1, Seq: 2}); st != "done" {
		t.Fatalf("round 5 before seen = %q, want done", st)
	}
	now = now.Add(time.Minute)
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Reconnect on Epoch 2 where herdr restarted and reset CompletionSeq to 1 with unchanged ActivityAt.
	now = now.Add(20 * time.Minute)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true, ActivityAt: actT, ActivityFetchedAt: now}, listVersion{Epoch: 2, Seq: 1})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("reconnect reset seq with old ActivityAt = (%q, %v), want (idle, zero)", st, ds)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

	// Reload from SQLite: adopted CompletionSeq=1 and seen=1 persist cleanly.
	reloaded := &seenPanes{now: func() time.Time { return now.Add(time.Minute) }}
	reloaded.attachDB(db)
	st, ds = reloaded.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 2})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("after reload = (%q, %v), want (idle, zero)", st, ds)
	}

	// After reconnectSeenGrace expires, a new CompletionSeq is NEVER suppressed even if ActivityAt is still cached old.
	now = now.Add(reconnectSeenGrace + time.Second)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 3})
	if st != "done" || !ds.Equal(now) {
		t.Fatalf("post-grace new CompletionSeq = (%q, %v), want (done, %v)", st, ds, now)
	}
}

func TestSeenPanesReconnectSuppressedFlipsToUnreadOnFreshActivity(t *testing.T) {
	now := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	const pane = "w1:p1@mac"
	act1 := now.Add(-time.Minute)

	sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: act1}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	seenAt := now
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Case 1: Baseline suppressed with stale cached ActivityAt (fetched BEFORE suppression),
	// followed by a second stale poll 1s later, then a fresh fetch 5s later with ActivityAt > SeenAt.
	// Must NOT swallow the fresh activity!
	now = now.Add(10 * time.Minute)
	staleFetched := now.Add(-2 * time.Second)
	st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 6, HasAgent: true, ActivityAt: act1, ActivityFetchedAt: staleFetched}, listVersion{Epoch: 2, Seq: 1})
	if st != "idle" {
		t.Fatalf("baseline with stale cached ActivityAt = %q, want idle", st)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

	now = now.Add(time.Second)
	st, _ = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 6, HasAgent: true, ActivityAt: act1, ActivityFetchedAt: staleFetched}, listVersion{Epoch: 2, Seq: 2})
	if st != "idle" {
		t.Fatalf("second poll with same stale fetch = %q, want idle", st)
	}

	now = now.Add(4 * time.Second)
	act2 := seenAt.Add(9 * time.Minute)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 6, HasAgent: true, ActivityAt: act2, ActivityFetchedAt: now}, listVersion{Epoch: 2, Seq: 3})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("fresh ActivityAt > seenAt after stale suppression = (%q, %v), want (done, zero)", st, ds)
	}
	now = now.Add(time.Minute)
	seenAt = now
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Case 2: Missing ActivityAt (e.g. unsupported agent kind or failed titles fetch) fails open
	// on seq reset rather than trapping the pane in a suppressed state with no verification exit.
	now = now.Add(10 * time.Minute)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 3, Seq: 1})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("reset seq without ActivityAt = (%q, %v), want (done, zero)", st, ds)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 3, Seq: 1}}, 3, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	act3 := now.Add(-time.Minute)
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Case 3: Post-suppression fresh fetch confirms ActivityAt <= seenAt, clearing verification
	// so unrelated transcript metadata touches 30 minutes later cannot falsely wake an idle pane.
	now = now.Add(10 * time.Minute)
	st, _ = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: act3, ActivityFetchedAt: now.Add(-time.Second)}, listVersion{Epoch: 4, Seq: 1})
	if st != "idle" {
		t.Fatalf("baseline replay = %q, want idle", st)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 4, Seq: 1}}, 4, map[string]bool{"mac": true})

	now = now.Add(5 * time.Second)
	st, _ = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: act3, ActivityFetchedAt: now}, listVersion{Epoch: 4, Seq: 2})
	if st != "idle" {
		t.Fatalf("confirmed old ActivityAt = %q, want idle", st)
	}
	now = now.Add(30 * time.Minute)
	st, _ = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: now, ActivityFetchedAt: now}, listVersion{Epoch: 4, Seq: 3})
	if st != "idle" {
		t.Fatalf("later metadata touch on already-verified same CompletionSeq = %q, want idle", st)
	}
}

func TestSeenPanesReconnectPreservesUnreadAndPreDisconnectWork(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}

	const paneA = "w1:p1@mac" // round 1 read, round 2 UNREAD -> must stay unread
	const paneB = "w1:p2@mac" // clicked while working -> must become unread when done
	const paneC = "w1:p3@mac" // round 1 read, working before disconnect, finishes after reconnect

	act1 := now.Add(-time.Minute)
	sp.observeAt(paneA, "done", seenRound{Session: "sa", CompletionSeq: 1, HasAgent: true, ActivityAt: act1}, listVersion{Epoch: 1, Seq: 1})
	sp.observeAt(paneB, "working", seenRound{Session: "sb", CompletionSeq: 0, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.observeAt(paneC, "done", seenRound{Session: "sc", CompletionSeq: 1, HasAgent: true, ActivityAt: act1}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(
		map[string]bool{paneA: true, paneB: true, paneC: true},
		map[string]bool{"mac": true},
		map[string]listVersion{"mac": {Epoch: 1, Seq: 1}},
		1,
		map[string]bool{"mac": true},
	)

	now = now.Add(time.Minute)
	_ = sp.mark(paneA)
	_ = sp.mark(paneB)
	_ = sp.mark(paneC)

	now = now.Add(time.Minute)
	if st, _ := sp.observeAt(paneA, "done", seenRound{Session: "sa", CompletionSeq: 2, HasAgent: true, ActivityAt: now}, listVersion{Epoch: 1, Seq: 2}); st != "done" {
		t.Fatalf("paneA round 2 = %q, want done", st)
	}
	sp.observeAt(paneC, "working", seenRound{Session: "sc", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 1, Seq: 2})

	now = now.Add(2 * time.Minute)
	if st, _ := sp.observeAt(paneA, "done", seenRound{Session: "sa", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 2, Seq: 1}); st != "done" {
		t.Fatalf("unread paneA suppressed on reconnect: got %q, want done", st)
	}
	if st, _ := sp.observeAt(paneB, "done", seenRound{Session: "sb", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 2, Seq: 1}); st != "done" {
		t.Fatalf("working-clicked paneB suppressed on reconnect: got %q, want done", st)
	}
	if st, _ := sp.observeAt(paneC, "done", seenRound{Session: "sc", CompletionSeq: 2, HasAgent: true}, listVersion{Epoch: 2, Seq: 1}); st != "done" {
		t.Fatalf("pre-disconnect working paneC suppressed on reconnect: got %q, want done", st)
	}
}

func TestSeenPanesReconnectEndToEndStateAndTitles(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	machineID := "mac-reconn-e2e-" + t.Name()
	t.Cleanup(func() {
		titles.Lock()
		delete(titles.by, machineID)
		titles.Unlock()
	})

	var (
		mu         sync.Mutex
		now        = time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
		remStatus  = "done"
		remSeq     = uint64(5)
		remSession = "sess-1"
		remActAt   = now.Add(-2 * time.Minute)
		remHumanAt = now.Add(-3 * time.Minute)
	)
	codex := "codex"
	localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"workspaces": []Workspace{}}, nil
		case "pane.list":
			return map[string]any{"panes": []Pane{}}, nil
		case "agent.list":
			return map[string]any{"agents": []Agent{}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	remoteDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		st, seq := remStatus, remSeq
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"workspaces": []Workspace{{ID: "w1", Label: "mac", Number: 1}}}, nil
		case "pane.list":
			return map[string]any{"panes": []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st}}}, nil
		case "agent.list":
			return map[string]any{"agents": []Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/titles" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		sess, act, hum := remSession, remActAt, remHumanAt
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessions": map[string]paneSession{
				"w1:p1": {Title: "demo", Session: sess, HumanAt: hum, ActivityAt: act},
			},
		})
	}))
	defer nodeSrv.Close()

	nodeClient := &http.Client{Transport: rewriteNodeTransport{target: nodeSrv.URL, base: nodeSrv.Client().Transport}}
	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = localDial
	attachNode := func() *Machine {
		m := &Machine{
			ID: machineID, Name: "macbook", Online: true, Since: time.Now(),
			conn:   &herdrConn{dial: remoteDial},
			client: nodeClient,
		}
		herdr.attach(m)
		return m
	}

	s := &Server{
		herdr: herdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
	}

	waitTitlesSince := func(since time.Time) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			_, _, fetched := s.titlesForVersionAt(machineID, context.Background())
			if !fetched.Before(since) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("titles for %s did not refresh after %v", machineID, since)
	}

	paneID := "w1:p1@" + machineID
	findPane := func(ps PaneState) AgentView {
		for _, a := range ps.Agents {
			if a.PaneID == paneID {
				return a
			}
		}
		t.Fatalf("pane %s missing from state: %+v", paneID, ps.Agents)
		return AgentView{}
	}

	// 1. Connect, observe unread round 5, mark seen via /api/seen.
	m1 := attachNode()
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("initial status = %q, want done", a.Status)
	}
	waitTitlesSince(m1.Since)
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	rec := httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after seen = %q, want idle", a.Status)
	}

	// 2. Reconnect with session wobble while CompletionSeq stays 5 -> stays idle.
	herdr.detach(machineID, m1)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSession = "sess-wobble"
	mu.Unlock()
	m2 := attachNode()
	_ = s.state(context.Background())
	waitTitlesSince(m2.Since)
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after reconnect with session wobble = %q, want idle", a.Status)
	}

	// 3. Reconnect with herdr CompletionSeq reset (5 -> 1) and fresh /api/titles carrying unchanged ActivityAt -> stays idle.
	herdr.detach(machineID, m2)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSession = "sess-1"
	remSeq = 1
	mu.Unlock()
	m3 := attachNode()
	_, _, _ = s.titlesForVersionAt(machineID, context.Background())
	waitTitlesSince(m3.Since)
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after reconnect with reset CompletionSeq and unchanged ActivityAt = %q, want idle", a.Status)
	}

	// 4. Genuine short turn after grace window with stale cached ActivityAt -> immediately done.
	mu.Lock()
	now = now.Add(time.Hour)
	remStatus = "working"
	mu.Unlock()
	_ = s.state(context.Background())
	mu.Lock()
	now = now.Add(3 * time.Second)
	remStatus = "done"
	remSeq = 2
	mu.Unlock()
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("genuine post-grace short turn with cached ActivityAt = %q, want done", a.Status)
	}

	// 5. Mark seen, disconnect; while offline a REAL new turn modifies transcript (ActivityAt > SeenAt).
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	rec = httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	herdr.detach(machineID, m3)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSeq = 3
	remActAt = now.Add(-time.Minute)
	mu.Unlock()
	m4 := attachNode()
	_ = s.state(context.Background())
	waitTitlesSince(m4.Since)
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("real offline activity after titles refresh = %q, want done", a.Status)
	}
}

type rewriteNodeTransport struct {
	target string
	base   http.RoundTripper
}

func (rt rewriteNodeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	u, err := http.NewRequestWithContext(r.Context(), r.Method, rt.target+r.URL.RequestURI(), r.Body)
	if err != nil {
		return nil, err
	}
	clone.URL = u.URL
	clone.Host = u.Host
	return rt.base.RoundTrip(clone)
}
