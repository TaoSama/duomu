package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func watchTestManifest(id string) *ExtManifest {
	return &ExtManifest{ID: id, Name: id, Label: id}
}

func newWatchTestServer(t *testing.T) (*Server, *Super, *extHost) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	if s == nil {
		s = withTestSuper(&Server{}, sp)
		s.setExt(h)
		sp.s = s
		h.s = s
	} else {
		s.setExt(h)
	}
	if s.token == "" {
		s.token = "tok"
	}
	if s.auths == nil {
		s.auths = newAuth(sp.db, s.token)
	}
	return s, sp, h
}

func TestExtWatchZeroTokenFilteringAndDirectNotify(t *testing.T) {
	_, sp, h := newWatchTestServer(t)
	ps := withPush(t, sp)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	rule, timer, err := sp.addWatch(watchCreateSpec{
		Name: "Release Alerts",
		Filter: WatchFilter{
			Thread:   "ext:larkx:oc_release",
			Senders:  []string{"Alice"},
			Keywords: []string{"rollback", "incident"},
		},
		Action: watchActionNotify,
		Note:   "check release status immediately",
	})
	if err != nil {
		t.Fatalf("addWatch: %v", err)
	}
	if timer != nil {
		t.Fatalf("expected no linked timer, got %+v", timer)
	}

	m := watchTestManifest(larkxID)

	// 1. Noise message (wrong keyword) -> 0 tokens, 0 triggers, 0 pushes.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-noise-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "good morning everyone", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Noise message (wrong sender) -> 0 tokens, 0 triggers, 0 pushes.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-noise-2", Sender: "ou_bob", SenderName: "Bob",
		Text: "rollback completed", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	// 3. History catch-up (Live: false) -> ignored.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-hist-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "rollback started", At: now, Live: false,
	}); err != nil {
		t.Fatal(err)
	}
	// 4. Stale message (> extFresh old) -> ignored.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-stale-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "rollback started", At: now.Add(-extFresh - time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	// 5. Own message -> skipped by default to prevent self-loop.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-mine-1", Sender: "ou_alice", SenderName: "Alice", Mine: true,
		Text: "rollback started", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	trigCount := len(sp.st.Triggers)
	sp.mu.Unlock()
	if trigCount != 0 {
		t.Fatalf("noise/history/self messages created %d trigger(s), want 0", trigCount)
	}
	if got := ps.take(); len(got) != 0 {
		t.Fatalf("noise/history/self messages pushed %d notification(s), want 0", len(got))
	}

	// 6. Matching live message -> direct Web Push with inbox deep link, still 0 triggers (0 tokens).
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-hit-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "Urgent: ROLLBACK required on service-a", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	notes := ps.waitPush(1)
	if notes[0].Hash != "#/inbox/larkx/oc_release" {
		t.Fatalf("push hash = %q, want #/inbox/larkx/oc_release", notes[0].Hash)
	}
	if !strings.Contains(notes[0].Body, "ROLLBACK required") || !strings.Contains(notes[0].Body, "Alice") {
		t.Fatalf("push body missing context: %q", notes[0].Body)
	}
	sp.mu.Lock()
	trigCount = len(sp.st.Triggers)
	sp.mu.Unlock()
	if trigCount != 0 {
		t.Fatalf("notify-only watch created %d trigger(s), want 0 (zero tokens)", trigCount)
	}

	// 7. Exact duplicate message delivery -> deduplicated by ext_watch_hits (even with c.On == false).
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_release", ChatName: "Release Group", ChatKind: chatGroup,
		ID: "msg-hit-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "Urgent: ROLLBACK required on service-a", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if extra := ps.take(); len(extra) != 0 {
		t.Fatalf("duplicate message produced extra push: %+v", extra)
	}

	watches, _ := sp.listWatches(true, larkxID, watchKindWatch)
	if len(watches) != 1 || watches[0].ID != rule.ID || watches[0].HitCount != 1 {
		t.Fatalf("watches = %+v, want 1 rule with hit_count=1", watches)
	}
}

func TestExtWatchIgnoreAndLayer1SemanticFunnel(t *testing.T) {
	_, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	var semMu sync.Mutex
	var semHits []string
	semCh := make(chan string, 4)
	sp.SetIngressSemanticHook(func(_ context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		semMu.Lock()
		semHits = append(semHits, rule.ID+":"+ev.MsgID)
		semMu.Unlock()
		semCh <- rule.ID + ":" + ev.MsgID
		return IngressSemanticResult{Verdict: watchActionIgnore}, nil
	})

	// Explicit noise-ignore rule for automated bot announcements.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Name:   "Ignore Bot Noise",
		Filter: WatchFilter{Channel: larkxID, Senders: []string{"ci-bot"}},
		Action: watchActionIgnore,
	}); err != nil {
		t.Fatal(err)
	}
	// Deterministic Layer-0 wake rule for urgent regex.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Name:   "Urgent P0",
		Filter: WatchFilter{Channel: larkxID, Regex: `(?i)\bP0\b`},
		Action: watchActionWake,
		Target: "ops-worker",
		Note:   "handle P0 immediately",
	}); err != nil {
		t.Fatal(err)
	}
	// Layer-1 semantic rule for general group messages.
	semRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:     watchKindRule,
		Name:     "Semantic Group Classifier",
		Filter:   WatchFilter{Channel: larkxID, Scope: watchScopeGroup},
		Action:   watchActionSemantic,
		Semantic: map[string]any{"model": "small-fast"},
	})
	if err != nil {
		t.Fatal(err)
	}

	m := watchTestManifest(larkxID)

	// 1. Message from ignored sender -> suppressed before Layer-0 wake & Layer-1 semantic.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_team", ChatName: "Team", ChatKind: chatGroup,
		ID: "m-ignored", Sender: "ci-bot", SenderName: "ci-bot",
		Text: "P0 synthetic healthcheck", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 0 {
		t.Fatalf("ignored sender created triggers: %+v", sp.st.Triggers)
	}
	sp.mu.Unlock()

	// 2. Message matching deterministic Layer-0 P0 rule -> wakes ops-worker immediately and bypasses Layer-1 semantic!
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_team", ChatName: "Team", ChatKind: chatGroup,
		ID: "m-p0", Sender: "ou_bob", SenderName: "Bob",
		Text: "P0 outage in checkout", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 1 {
		t.Fatalf("want 1 trigger from P0 watch, got %d", len(sp.st.Triggers))
	}
	tr := sp.st.Triggers[0]
	if tr.Source != watchSource || !tr.Immediate || len(tr.Targets) != 1 || tr.Targets[0] != "ops-worker" {
		t.Fatalf("unexpected wake trigger: %+v", tr)
	}
	sp.mu.Unlock()

	// 3. Regular group message (not ignored, not deterministic) -> forwarded to Layer-1 semantic hook once.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_team", ChatName: "Team", ChatKind: chatGroup,
		ID: "m-sem-1", Sender: "ou_carol", SenderName: "Carol",
		Text: "can someone take a look at this schedule?", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Redeliver same message -> deduplicated, must NOT invoke semantic hook twice.
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_team", ChatName: "Team", ChatKind: chatGroup,
		ID: "m-sem-1", Sender: "ou_carol", SenderName: "Carol",
		Text: "can someone take a look at this schedule?", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-semCh:
		if got != semRule.ID+":m-sem-1" {
			t.Fatalf("semantic hit = %q, want %s:m-sem-1", got, semRule.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Layer-1 semantic hook")
	}
	time.Sleep(40 * time.Millisecond)
	semMu.Lock()
	gotAll := append([]string(nil), semHits...)
	semMu.Unlock()
	if len(gotAll) != 1 {
		t.Fatalf("semantic hits = %v, want only [m-sem-1] (ignored and deterministic P0 must bypass Layer-1)", gotAll)
	}
}

func TestTimerWakeOnEarlyWakeCancelsFallback(t *testing.T) {
	_, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	wf, re, err := normalizeWatchFilter(WatchFilter{
		Thread:  "ext:larkx:oc_dm_alice",
		Senders: []string{"ou_alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tm, err := sp.addTimerDurable("in 2h", mainThread, "", "remind Alice about deploy sign-off", "router", "", now.Add(2*time.Hour), &wf, re)
	if err != nil {
		t.Fatal(err)
	}

	m := watchTestManifest(larkxID)
	// Reply arrives 5 minutes later (well before 2h deadline).
	now = now.Add(5 * time.Minute)
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_dm_alice", ChatName: "Alice", ChatKind: "dm",
		ID: "reply-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "Approved, go ahead with the release!", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	if len(sp.st.Triggers) != 1 {
		t.Fatalf("want 1 early-wake trigger, got %d", len(sp.st.Triggers))
	}
	tr := sp.st.Triggers[0]
	if tr.Source != "timer" || tr.Ref != tm.ID || !tr.Immediate {
		t.Fatalf("unexpected early-wake trigger: %+v", tr)
	}
	if tr.Title == "" || tr.Title != tm.Title {
		t.Fatalf("early-wake trigger title = %q, want timer title %q", tr.Title, tm.Title)
	}
	if got := persistedTriggerTitle(t, sp, tr.ID); got != tm.Title {
		t.Fatalf("persisted early-wake trigger title = %q", got)
	}
	if !strings.Contains(tr.Text, "提前唤醒") || !strings.Contains(tr.Text, "Approved, go ahead with the release!") || !strings.Contains(tr.Text, "remind Alice") {
		t.Fatalf("early-wake trigger text missing context:\n%s", tr.Text)
	}
	_, storedTimer := sp.timerByIDLocked(tm.ID)
	if storedTimer == nil || storedTimer.Enabled {
		t.Fatalf("timer should be disabled after early wake: %+v", storedTimer)
	}
	sp.mu.Unlock()

	// Advance clock past original deadline and invoke timeout firing -> must NOT fire again!
	now = now.Add(3 * time.Hour)
	sp.mu.Lock()
	for _, x := range sp.st.Timers {
		if x.Enabled && !x.NextRun.After(now) {
			sp.fireWatchTimerTimeoutLocked(x, now)
		}
	}
	if len(sp.st.Triggers) != 1 {
		t.Fatalf("fallback deadline fired after early wake: got %d triggers, want 1", len(sp.st.Triggers))
	}
	sp.mu.Unlock()
}

func TestTimerWakeOnTimeoutFiresAndSuppressesLateReply(t *testing.T) {
	_, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Test linked watch + fallback timer created via addWatch(--timeout).
	rule, tm, err := sp.addWatch(watchCreateSpec{
		Name:    "Wait for Alice",
		Filter:  WatchFilter{Thread: "ext:larkx:oc_dm_alice", Senders: []string{"ou_alice"}},
		Action:  watchActionWake,
		Note:    "follow up with Alice if no reply",
		Timeout: "in 1h",
	})
	if err != nil {
		t.Fatalf("addWatch with timeout: %v", err)
	}
	if tm == nil || rule.LinkedTimerID != tm.ID || tm.LinkedWatchID != rule.ID || !rule.Once {
		t.Fatalf("unexpected linked watch/timer: rule=%+v timer=%+v", rule, tm)
	}

	// Advance past deadline without any reply -> timeout fires and disables temporary watch.
	now = now.Add(61 * time.Minute)
	sp.mu.Lock()
	_, liveTimer := sp.timerByIDLocked(tm.ID)
	sp.fireWatchTimerTimeoutLocked(liveTimer, now)
	if len(sp.st.Triggers) != 1 {
		t.Fatalf("want 1 timeout trigger, got %d", len(sp.st.Triggers))
	}
	if !strings.Contains(sp.st.Triggers[0].Text, "超时兜底") || !strings.Contains(sp.st.Triggers[0].Text, "follow up with Alice") {
		t.Fatalf("unexpected timeout text:\n%s", sp.st.Triggers[0].Text)
	}
	if got := sp.st.Triggers[0].Title; got == "" || got != liveTimer.displayTitle() {
		t.Fatalf("timeout trigger title = %q, want %q", got, liveTimer.displayTitle())
	}
	if got := persistedTriggerTitle(t, sp, sp.st.Triggers[0].ID); got != liveTimer.displayTitle() {
		t.Fatalf("persisted timeout trigger title = %q", got)
	}
	_, liveWatch := sp.watchByIDLocked(rule.ID)
	if liveWatch == nil || liveWatch.Enabled {
		t.Fatalf("linked temporary watch should be disabled on timeout: %+v", liveWatch)
	}
	sp.mu.Unlock()

	// Late reply arrives 2 minutes after timeout -> must NOT wake a second time.
	now = now.Add(2 * time.Minute)
	if _, _, err := h.fileIncoming(watchTestManifest(larkxID), incomingMsg{
		Chat: "oc_dm_alice", ChatName: "Alice", ChatKind: "dm",
		ID: "late-reply-1", Sender: "ou_alice", SenderName: "Alice",
		Text: "Sorry, just saw this!", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 1 {
		t.Fatalf("late reply after timeout created extra trigger: got %d, want 1", len(sp.st.Triggers))
	}
	sp.mu.Unlock()
}

func TestWatchTimeoutEarlyWakeRaceAndDedup(t *testing.T) {
	// Run multiple rounds racing incoming reply vs deadline timeout simultaneously under -race.
	for round := 0; round < 12; round++ {
		_, sp, h := newWatchTestServer(t)
		base := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		now := base
		sp.nowFn = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		// Case A: Timer with WakeOn.
		wf, re, err := normalizeWatchFilter(WatchFilter{Thread: "ext:larkx:oc_race"})
		if err != nil {
			t.Fatal(err)
		}
		tmA, err := sp.addTimerDurable("in 10m", mainThread, "", "race timer A", "router", "", base.Add(10*time.Minute), &wf, re)
		if err != nil {
			t.Fatal(err)
		}
		// Case B: Watch with linked fallback timeout.
		_, tmB, err := sp.addWatch(watchCreateSpec{
			Filter:  WatchFilter{Thread: "ext:larkx:oc_race_b"},
			Action:  watchActionWake,
			Note:    "race watch B",
			Timeout: "in 10m",
		})
		if err != nil {
			t.Fatal(err)
		}

		clockMu.Lock()
		now = base.Add(10*time.Minute + time.Second)
		clockMu.Unlock()

		m := watchTestManifest(larkxID)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var errs atomic.Int32

		// Race duplicate incoming messages against concurrent deadline timeout for both A and B.
		for g := 0; g < 3; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, _, err := h.fileIncoming(m, incomingMsg{
					Chat: "oc_race", ChatName: "RaceA", ChatKind: "dm",
					ID: "race-msg-a", Sender: "ou_peer", SenderName: "Peer",
					Text: "reply A", At: base.Add(10 * time.Minute), Live: true,
				}); err != nil {
					errs.Add(1)
				}
				if _, _, err := h.fileIncoming(m, incomingMsg{
					Chat: "oc_race_b", ChatName: "RaceB", ChatKind: "dm",
					ID: "race-msg-b", Sender: "ou_peer", SenderName: "Peer",
					Text: "reply B", At: base.Add(10 * time.Minute), Live: true,
				}); err != nil {
					errs.Add(1)
				}
			}()
		}
		for g := 0; g < 2; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				sp.mu.Lock()
				for _, id := range []string{tmA.ID, tmB.ID} {
					if _, x := sp.timerByIDLocked(id); x != nil && x.Enabled {
						sp.fireWatchTimerTimeoutLocked(x, sp.now())
					}
				}
				sp.mu.Unlock()
			}()
		}

		close(start)
		wg.Wait()
		if errs.Load() != 0 {
			t.Fatalf("round %d: %d incoming error(s)", round, errs.Load())
		}

		sp.mu.Lock()
		countA, countB := 0, 0
		for _, tr := range sp.st.Triggers {
			switch {
			case tr.Ref == tmA.ID:
				countA++
			case tr.Ref == tmB.ID || tr.Ref == tmB.LinkedWatchID:
				countB++
			}
		}
		sp.mu.Unlock()
		if countA != 1 || countB != 1 {
			t.Fatalf("round %d: want exactly 1 trigger each for A and B, got A=%d B=%d", round, countA, countB)
		}
	}
}

func TestExtWatchRestartRecovery(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)

	st1, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp1 := &Super{db: db, st: st1, subs: map[chan struct{}]bool{}, routerWakeCh: make(chan struct{}, 1), nowFn: func() time.Time { return base }}
	if err := sp1.loadWatchRules(); err != nil {
		t.Fatal(err)
	}

	// Create: (1) active regex watch, (2) expired watch, (3) one-shot wake-on timer.
	activeRule, _, err := sp1.addWatch(watchCreateSpec{
		Name:   "Regex Watch",
		Filter: WatchFilter{Channel: larkxID, Chats: []string{"oc_persist"}, Regex: `deploy-\d+`},
		Action: watchActionWake,
		Once:   true,
		Note:   "track deploy tag",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp1.addWatch(watchCreateSpec{
		Name:    "Short Lived",
		Filter:  WatchFilter{Channel: larkxID, Chats: []string{"oc_persist"}},
		Action:  watchActionWake,
		Expires: "5m",
	}); err != nil {
		t.Fatal(err)
	}
	wf, re, err := normalizeWatchFilter(WatchFilter{Thread: "ext:larkx:oc_wait"})
	if err != nil {
		t.Fatal(err)
	}
	wakeTimer, err := sp1.addTimerDurable("in 2h", mainThread, "", "wait after restart", "router", "", base.Add(2*time.Hour), &wf, re)
	if err != nil {
		t.Fatal(err)
	}
	// Close DB without calling sp1.flush() to prove immediate durability!
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate Hub restart 10 minutes later (short-lived watch is now expired; activeRule & wakeTimer are still valid).
	afterRestart := base.Add(10 * time.Minute)
	db2, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	st2, err := loadState(db2)
	if err != nil {
		t.Fatal(err)
	}
	sp2 := &Super{db: db2, st: st2, subs: map[chan struct{}]bool{}, routerWakeCh: make(chan struct{}, 1), nowFn: func() time.Time { return afterRestart }}
	if err := sp2.loadWatchRules(); err != nil {
		t.Fatal(err)
	}
	h2 := &extHost{sp: sp2, store: newExtStore(db2)}
	m := watchTestManifest(larkxID)

	// Incoming message matching regex hits ONLY activeRule (short-lived watch expired).
	if _, _, err := h2.fileIncoming(m, incomingMsg{
		Chat: "oc_persist", ChatName: "Persist", ChatKind: chatGroup,
		ID: "post-restart-1", Sender: "ou_dev", SenderName: "Dev",
		Text: "starting deploy-42 now", At: afterRestart, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Incoming reply for wakeTimer triggers early wake after restart.
	if _, _, err := h2.fileIncoming(m, incomingMsg{
		Chat: "oc_wait", ChatName: "Peer", ChatKind: "dm",
		ID: "post-restart-2", Sender: "ou_peer", SenderName: "Peer",
		Text: "confirmed!", At: afterRestart, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	sp2.mu.Lock()
	if len(sp2.st.Triggers) != 2 {
		t.Fatalf("after restart want 2 triggers (regex watch + wake timer), got %d: %+v", len(sp2.st.Triggers), sp2.st.Triggers)
	}
	if sp2.st.Triggers[0].Ref != activeRule.ID {
		t.Fatalf("trigger[0].Ref = %q, want %q", sp2.st.Triggers[0].Ref, activeRule.ID)
	}
	if sp2.st.Triggers[1].Ref != wakeTimer.ID {
		t.Fatalf("trigger[1].Ref = %q, want %q", sp2.st.Triggers[1].Ref, wakeTimer.ID)
	}
	sp2.mu.Unlock()
}

func TestExtWatchDocNoticeScope(t *testing.T) {
	_, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	if _, _, err := sp.addWatch(watchCreateSpec{
		Name:   "Doc Review Watch",
		Filter: WatchFilter{Channel: larkxID, Scope: watchScopeDoc, Keywords: []string{"LGTM"}},
		Action: watchActionWake,
		Note:   "doc comment approved",
	}); err != nil {
		t.Fatal(err)
	}

	src := extproto.LarkDocSource{Account: "acct1", FeedID: "1001", Token: "doc_token_1", Type: 22}
	chatID := larkDocChat(src)

	// Non-live doc notice must not wake.
	if err := h.receiveLarkDocNotice(extproto.Message{
		ID: "doc:2001", ChatID: chatID, Chat: "Design Doc", ChatKind: "doc",
		Sender: "ou_rev", SenderName: "Reviewer", Text: "LGTM", At: now.Format(time.RFC3339),
		Doc: &extproto.LarkDocEvent{
			Live:   false,
			Source: src,
			Notice: extproto.LarkDocNotice{ID: "2001", FeedID: "1001", CommentID: "c1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 0 {
		t.Fatalf("non-live doc notice created trigger: %+v", sp.st.Triggers)
	}
	sp.mu.Unlock()

	// Live doc notice wakes Router once.
	if err := h.receiveLarkDocNotice(extproto.Message{
		ID: "doc:2002", ChatID: chatID, Chat: "Design Doc", ChatKind: "doc",
		Sender: "ou_rev", SenderName: "Reviewer", Text: "LGTM, ready to merge", At: now.Format(time.RFC3339),
		Doc: &extproto.LarkDocEvent{
			Live:   true,
			Source: src,
			Notice: extproto.LarkDocNotice{ID: "2002", FeedID: "1001", CommentID: "c1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 1 || sp.st.Triggers[0].Source != watchSource {
		t.Fatalf("live doc notice triggers = %+v, want 1 watch trigger", sp.st.Triggers)
	}
	sp.mu.Unlock()
}

func TestExtWatchHTTPAndCLIRoundTrip(t *testing.T) {
	s, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Seed an extension conversation for reply --wake-timeout test.
	if _, _, err := h.fileIncoming(watchTestManifest(larkxID), incomingMsg{
		Chat: "oc_conv_1", ChatName: "Peer", ChatKind: "dm", ID: "seed-1", Text: "hi", At: now, Live: false,
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/super/watches", s.superWatches)
	mux.HandleFunc("POST /api/super/watches", s.superAddWatch)
	mux.HandleFunc("POST /api/super/watches/{id}", s.superUpdateWatch)
	mux.HandleFunc("POST /api/super/watches/{id}/delete", s.superDeleteWatch)
	mux.HandleFunc("GET /api/super/timers", s.superTimers)
	mux.HandleFunc("POST /api/super/timers", s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", s.superUpdateTimer)
	mux.HandleFunc("POST /api/super/timers/{id}/delete", s.superDeleteTimer)
	mux.HandleFunc("POST /api/super/reply", s.superReply)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	for name, val := range map[string]string{"addr": srv.URL, "token": "tok"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(val), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+s.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Reject wake_on on recurring timer.
	if rec := call(http.MethodPost, "/api/super/timers", map[string]any{
		"spec": "every 1h", "text": "bad", "wake_on": map[string]any{"channel": larkxID},
	}); rec.Code != 400 {
		t.Fatalf("recurring wake_on status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	// Reject empty filter.
	if rec := call(http.MethodPost, "/api/super/watches", map[string]any{
		"filter": map[string]any{}, "action": "notify",
	}); rec.Code != 400 {
		t.Fatalf("empty watch filter status = %d, want 400", rec.Code)
	}
	// Reject wake_timeout on chat:main.
	if rec := call(http.MethodPost, "/api/super/reply", map[string]any{
		"thread": mainThread, "text": "hello", "wake_timeout": "1h",
	}); rec.Code != 400 {
		t.Fatalf("main thread wake_timeout status = %d, want 400", rec.Code)
	}
	// Reject invalid wake_timeout before sending external message.
	if rec := call(http.MethodPost, "/api/super/reply", map[string]any{
		"thread": "ext:larkx:oc_conv_1", "text": "hello", "wake_timeout": "every 1h",
	}); rec.Code != 400 {
		t.Fatalf("invalid wake_timeout status = %d, want 400", rec.Code)
	}

	// CLI: collie watch add with --timeout creates watch + linked timer.
	if err := cliCommands["watch"]([]string{
		"add", "--thread", "ext:larkx:oc_conv_1", "--from", "Alice", "--timeout", "2h", "--name", "Wait Alice", "check back",
	}); err != nil {
		t.Fatalf("cli watch add: %v", err)
	}
	// CLI: collie timer add with --wake-on.
	if err := cliCommands["timer"]([]string{
		"add", "--wake-on", "ext:larkx:oc_conv_1", "--wake-keyword", "done", "in 30m", "check status",
	}); err != nil {
		t.Fatalf("cli timer add --wake-on: %v", err)
	}

	// Verify via GET /api/super/watches.
	rec := call(http.MethodGet, "/api/super/watches", nil)
	if rec.Code != 200 {
		t.Fatalf("GET watches status = %d: %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Watches    []*ExtWatchRule `json:"watches"`
		WakeTimers []*Timer        `json:"wake_timers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Watches) != 1 || listed.Watches[0].LinkedTimerID == "" {
		t.Fatalf("watches = %+v, want 1 linked watch", listed.Watches)
	}
	if len(listed.WakeTimers) != 1 || listed.WakeTimers[0].WakeOn == nil {
		t.Fatalf("wake_timers = %+v, want 1 wake timer", listed.WakeTimers)
	}

	// Update watch note & disable/re-enable via HTTP.
	wID := listed.Watches[0].ID
	linkedTID := listed.Watches[0].LinkedTimerID
	if rec := call(http.MethodPost, "/api/super/watches/"+wID, map[string]any{
		"note": "updated note", "enabled": false,
	}); rec.Code != 200 {
		t.Fatalf("update watch status = %d: %s", rec.Code, rec.Body.String())
	}

	// CLI: collie watch ls & collie timer ls succeed cleanly.
	if err := cliCommands["watch"]([]string{"ls", "--all"}); err != nil {
		t.Fatalf("cli watch ls: %v", err)
	}
	if err := cliCommands["timer"]([]string{"ls"}); err != nil {
		t.Fatalf("cli timer ls: %v", err)
	}

	// CLI: collie watch rm deletes BOTH watch AND its linked fallback timer!
	if err := cliCommands["watch"]([]string{"rm", wID}); err != nil {
		t.Fatalf("cli watch rm: %v", err)
	}
	sp.mu.Lock()
	if _, w := sp.watchByIDLocked(wID); w != nil {
		t.Fatalf("watch %s still present after rm", wID)
	}
	if _, tm := sp.timerByIDLocked(linkedTID); tm != nil {
		t.Fatalf("linked timer %s still present after watch rm", linkedTID)
	}
	sp.mu.Unlock()
}

func TestReplyWakeTimeoutCreatesEarlyWakeTimer(t *testing.T) {
	s, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	if _, _, err := h.fileIncoming(watchTestManifest(larkxID), incomingMsg{
		Chat: "oc_send_1", ChatName: "Bob", ChatKind: "dm", ID: "seed", Text: "hi", At: now, Live: false,
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/reply", s.superReply)

	// Send reply with --wake-timeout; outbox queues the send even while extension is offline
	// and registers the companion early-wake timer.
	body, _ := json.Marshal(map[string]any{
		"thread":       "ext:larkx:oc_send_1",
		"text":         "Please confirm today's deployment window.",
		"wake_timeout": "2h",
		"wake_from":    []string{"ou_bob"},
		"wake_note":    "continue deployment after Bob replies",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("reply status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK        bool   `json:"ok"`
		Sent      string `json:"sent"`
		WakeTimer string `json:"wake_timer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Sent == "" || resp.WakeTimer == "" {
		t.Fatalf("unexpected reply response: %+v", resp)
	}

	// Bob replies 3 minutes later -> wakes Router early and cancels fallback timer!
	now = now.Add(3 * time.Minute)
	if _, _, err := h.fileIncoming(watchTestManifest(larkxID), incomingMsg{
		Chat: "oc_send_1", ChatName: "Bob", ChatKind: "dm",
		ID: "bob-reply-1", Sender: "ou_bob", SenderName: "Bob",
		Text: "20:00 works for me", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 1 || sp.st.Triggers[0].Ref != resp.WakeTimer {
		t.Fatalf("want 1 early-wake trigger for %s, got %+v", resp.WakeTimer, sp.st.Triggers)
	}
	_, tm := sp.timerByIDLocked(resp.WakeTimer)
	if tm == nil || tm.Enabled {
		t.Fatalf("wake timer %s should be consumed/disabled: %+v", resp.WakeTimer, tm)
	}
	sp.mu.Unlock()
}

func TestExtWatchEchoSuppressionAndTimerRmCleansWatch(t *testing.T) {
	s, sp, h := newWatchTestServer(t)
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Even with IncludeSelf: true, Collie's own sent echo (footer or outbox) must NEVER fire.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Name:        "Self Echo Guard",
		Filter:      WatchFilter{Thread: "ext:larkx:oc_echo"},
		Action:      watchActionWake,
		IncludeSelf: true,
	}); err != nil {
		t.Fatal(err)
	}
	m := watchTestManifest(larkxID)
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_echo", ChatName: "Echo", ChatKind: "dm",
		ID: "echo-1", Sender: "me", SenderName: "Me", Mine: true,
		Text: "Done.\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if len(sp.st.Triggers) != 0 {
		t.Fatalf("Collie footer echo created trigger: %+v", sp.st.Triggers)
	}
	sp.mu.Unlock()

	// Deleting a linked fallback timer via POST /api/super/timers/{id}/delete cleans up its temporary watch.
	rule, tm, err := sp.addWatch(watchCreateSpec{
		Filter:  WatchFilter{Thread: "ext:larkx:oc_link_del"},
		Action:  watchActionWake,
		Timeout: "1h",
		Note:    "wait for reply",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers/{id}/delete", s.superDeleteTimer)
	rec := httptest.NewRecorder()
	delReq := httptest.NewRequest(http.MethodPost, "/api/super/timers/"+tm.ID+"/delete", nil)
	delReq.Header.Set("Authorization", "Bearer "+s.token)
	mux.ServeHTTP(rec, delReq)
	if rec.Code != 200 {
		t.Fatalf("delete timer status = %d: %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	if _, w := sp.watchByIDLocked(rule.ID); w != nil {
		t.Fatalf("linked watch %s remained after deleting timer %s", rule.ID, tm.ID)
	}
	sp.mu.Unlock()
}
