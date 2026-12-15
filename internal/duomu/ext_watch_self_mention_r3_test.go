package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// installHeldUpdateFault makes every UPDATE that moves a trigger out of the
// held status fail, simulating an I/O/SQLite fault exactly on the held-wake
// finalization (the same injection point used in the R3 review). The pool is
// single-connection, so the TEMP trigger fires on every write.
func installHeldUpdateFault(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TEMP TRIGGER fail_held_finalize BEFORE UPDATE ON triggers
		WHEN OLD.status = 'held'
		BEGIN SELECT RAISE(ABORT, 'injected held finalization failure'); END`); err != nil {
		t.Fatal(err)
	}
}

func dropHeldUpdateFault(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`DROP TRIGGER IF EXISTS fail_held_finalize`); err != nil {
		t.Fatal(err)
	}
}

// installWorkingRun registers a running, working-capable extension whose peer
// records every channel.working call, so the "working" hint can be asserted.
func installWorkingRun(t *testing.T, h *extHost, extID string) chan extproto.Working {
	t.Helper()
	man := fakeManifest(extID, "archive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	return installWorkingRunOnHost(t, h, extID, man, make(chan extproto.Working, 32))
}

// installWorkingRunOnHost is the shared harness: it registers the given manifest
// as a running extension on an arbitrary extHost and returns the working channel.
func installWorkingRunOnHost(t *testing.T, h *extHost, extID string, man *ExtManifest, working chan extproto.Working) chan extproto.Working {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	local := extproto.NewPeer(left, left, "hub", nil, nil)
	remote := extproto.NewPeer(right, right, extID, func(_ context.Context, _ string, raw json.RawMessage) (any, error) {
		var w extproto.Working
		if json.Unmarshal(raw, &w) == nil && w.MessageID != "" {
			select {
			case working <- w:
			default:
			}
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go local.Serve(ctx)
	go remote.Serve(ctx)
	r := &extRun{h: h, man: man, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.runs[extID] = r
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.runs, extID)
		h.mu.Unlock()
	})
	return working
}

func drainWorking(ch chan extproto.Working, want, timeoutMs int) []extproto.Working {
	deadline := time.After(time.Duration(timeoutMs) * time.Millisecond)
	got := make([]extproto.Working, 0, want)
	for len(got) < want {
		select {
		case w := <-ch:
			got = append(got, w)
		case <-deadline:
			return got
		}
	}
	return got
}

// R3 P1-1 (backstop): startup recovery reconciles a leftover held wake against
// the durable hit ledger instead of blindly releasing it. A recorded takeover
// revokes the held wake (no double wake); no takeover releases it as before.
func TestR3HeldRecoveryReconcilesTakeoverLedger(t *testing.T) {
	cases := []struct {
		name     string
		takeover bool
		want     string
	}{
		{name: "takeover recorded revokes held", takeover: true, want: "ignored"},
		{name: "no takeover releases held", takeover: false, want: "queued"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			authorizeLarkGroupForTest(t, h, "oc_rb", "RB")
			msgID := "self_" + tc.name
			msgKey := convID(larkxID, "oc_rb") + ":" + msgID
			key := "ext:larkx:oc_rb:" + msgID

			sp.mu.Lock()
			held, hth := sp.prepareTriggerLocked("ext:larkx", "ext:larkx:oc_rb", "you", "wake me", key, "", msgID)
			held.Status = triggerStatusHeld
			sp.st.Triggers = append(sp.st.Triggers, held)
			*sp.threadLocked(hth.ID) = *hth
			tx, err := sp.db.Begin()
			if err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			if err := writeStateSeq(tx, sp.st.Seq); err != nil {
				t.Fatal(err)
			}
			if err := writeTrigger(tx, held); err != nil {
				t.Fatal(err)
			}
			if err := writeThread(tx, hth); err != nil {
				t.Fatal(err)
			}
			if tc.takeover {
				// A rule durably committed its own wake plus a takeover hit row.
				if _, err := claimWatchHit(tx, "ruleX", msgKey, watchActionWake, time.Now()); err != nil {
					t.Fatal(err)
				}
				wt, wth := sp.prepareTriggerLocked(watchSource, mainThread, "ruleX", "rule wake",
					"watch:ruleX:"+msgKey, "ruleX", "ruleX")
				if err := writeTrigger(tx, wt); err != nil {
					t.Fatal(err)
				}
				if err := writeThread(tx, wth); err != nil {
					t.Fatal(err)
				}
				sp.st.Triggers = append(sp.st.Triggers, wt)
			}
			if err := tx.Commit(); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			sp.mu.Unlock()

			// Restart: reload durable state with an empty in-memory coordination map.
			reloaded, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			sp2 := &Super{db: sp.db, st: reloaded, subs: map[chan struct{}]bool{}}
			sp2.recoverHeldSelfMentionTriggers()

			var settled *Trigger
			for _, tr := range reloaded.Triggers {
				if tr.Key == key {
					settled = tr
				}
			}
			if settled == nil || settled.Status != tc.want {
				t.Fatalf("reconciled held status=%+v want %s", settled, tc.want)
			}
			// When a takeover exists the rule's wake is the only active trigger.
			if tc.takeover {
				queuedWakes := 0
				for _, tr := range reloaded.Triggers {
					if tr.Status == "queued" && tr.Key == "watch:ruleX:"+msgKey {
						queuedWakes++
					}
				}
				if queuedWakes != 1 {
					t.Fatalf("want exactly the rule wake queued, got %d (double wake risk)", queuedWakes)
				}
			}
		})
	}
}

// R3 P1-1 (atomicity): a fault while revoking the held wake inside the rule's
// decision transaction rolls back the whole takeover, so a wake can never commit
// without its held revoke and later surface as a double wake after recovery.
func TestR3TakeoverAndHeldRevokeCommitAtomically(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	authorizeLarkGroupForTest(t, h, "oc_at", "Atomic Group")
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Deploy Regex", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_at"}, AtMe: true},
		Semantic: map[string]any{
			"filter_mode": "regex", "filter_pattern": `^/deploy\b`,
			"llm_prompt": "run deploy", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	installHeldUpdateFault(t, sp.db)
	msgID := "self_atomic"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_at", ChatName: "Atomic Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/deploy now", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	key := "ext:larkx:oc_at:" + msgID
	sp.mu.Lock()
	held := findTriggerByKeyLocked(t, sp, key)
	watchWakes := 0
	for _, tr := range sp.st.Triggers {
		if strings.HasPrefix(tr.Key, "watch:") {
			watchWakes++
		}
	}
	entry, entryPresent := sp.selfMentionTakeovers[convID(larkxID, "oc_at")+":"+msgID]
	sp.mu.Unlock()
	if held == nil || held.Status != triggerStatusHeld {
		t.Fatalf("after a revoke fault the legacy wake must stay held, got %+v", held)
	}
	if watchWakes != 0 {
		t.Fatalf("takeover must have rolled back with the failed revoke, but %d watch wakes committed", watchWakes)
	}
	if !entryPresent || !entry.ready {
		t.Fatal("retry coordination must survive the failed finalization")
	}

	// Once the database is writable again, runtime retry releases the single wake;
	// no separate rule wake ever existed, so there is exactly one legacy trigger.
	dropHeldUpdateFault(t, sp.db)
	sp.mu.Lock()
	sp.retryReadyHeldSelfMentionsLocked()
	sp.mu.Unlock()
	sp.mu.Lock()
	released := findTriggerByKeyLocked(t, sp, key)
	_, stillPending := sp.selfMentionTakeovers[convID(larkxID, "oc_at")+":"+msgID]
	sp.mu.Unlock()
	if released == nil || released.Status != "queued" {
		t.Fatalf("retry must release the held wake to queued, got %+v", released)
	}
	if stillPending {
		t.Fatal("retry coordination must be cleared after a durable release")
	}
}

// R3 P1-2: a failed release keeps its retry coordination; once the database
// recovers the run loop settles the held wake without any hub restart.
func TestR3FailedReleaseRetriesInProcess(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	authorizeLarkGroupForTest(t, h, "oc_p2", "P2 Group")
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "noise"}, nil
	}
	sp.mu.Unlock()
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "AtMe Ignore", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_p2"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	installHeldUpdateFault(t, sp.db)
	msgID := "self_p2"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_p2", ChatName: "P2 Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/help", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	msgKey := convID(larkxID, "oc_p2") + ":" + msgID
	key := "ext:larkx:oc_p2:" + msgID
	sp.mu.Lock()
	entry := sp.selfMentionTakeovers[msgKey]
	held := findTriggerByKeyLocked(t, sp, key)
	sp.mu.Unlock()
	if entry == nil || !entry.ready {
		t.Fatalf("coordination must be retained (ready) after a write failure: %+v", entry)
	}
	if held == nil || held.Status != triggerStatusHeld {
		t.Fatalf("wake must remain held after a failed release: %+v", held)
	}

	// Database becomes writable again; the run-loop retry settles it in-process.
	dropHeldUpdateFault(t, sp.db)
	sp.mu.Lock()
	sp.retryReadyHeldSelfMentionsLocked()
	sp.mu.Unlock()

	sp.mu.Lock()
	released := findTriggerByKeyLocked(t, sp, key)
	_, stillPending := sp.selfMentionTakeovers[msgKey]
	sp.mu.Unlock()
	if released == nil || released.Status != "queued" {
		t.Fatalf("in-process retry must release the held wake, got %+v", released)
	}
	if stillPending {
		t.Fatal("retryable coordination must be removed once durable")
	}
}

// R3 P1-3: a regex rule and an LLM rule matched by the same message each use
// their own hook, so the LLM rule is never evaluated by an empty regex and the
// model is actually invoked exactly once for its rule.
func TestR3MixedRegexAndLLMRulesUsePerRuleHooks(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	authorizeLarkGroupForTest(t, h, "oc_mix", "Mixed Group")
	var llmCalls atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		llmCalls.Add(1)
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "model says noise"}, nil
	}
	sp.mu.Unlock()

	sem := func(name string, m map[string]any) watchCreateSpec {
		return watchCreateSpec{
			Kind: "rule", Name: name, Enabled: boolPtr(true), Action: "semantic",
			Filter:   WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_mix"}, AtMe: true},
			Semantic: m,
		}
	}
	// Regex rule created first; its pattern does not match the message.
	if _, _, err := sp.addWatch(sem("Regex First", map[string]any{
		"filter_mode": "regex", "filter_pattern": `^/deploy\b`,
		"llm_prompt": "deploy", "reply_mode": "approval",
	})); err != nil {
		t.Fatal(err)
	}
	// LLM rule created second; it must keep its own model hook.
	if _, _, err := sp.addWatch(sem("LLM Second", map[string]any{
		"provider_id": pid, "model": "gpt-luna-mini",
		"filter_prompt": "judge", "llm_prompt": "handle", "reply_mode": "approval",
	})); err != nil {
		t.Fatal(err)
	}

	msgID := "self_mix"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_mix", ChatName: "Mixed Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "hello team", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	if got := llmCalls.Load(); got != 1 {
		t.Fatalf("LLM hook calls=%d want 1 (the LLM rule must use its own hook)", got)
	}
	watchWakes := 0
	sp.mu.Lock()
	for _, tr := range sp.st.Triggers {
		if strings.HasPrefix(tr.Key, "watch:") {
			watchWakes++
		}
	}
	legacy := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_mix:"+msgID)
	sp.mu.Unlock()
	if watchWakes != 0 {
		t.Fatalf("an empty regex must not wake the LLM rule; watch wakes=%d", watchWakes)
	}
	if legacy == nil || legacy.Status != "queued" {
		t.Fatalf("both rules declining must release the legacy wake (not ignore it): %+v", legacy)
	}
}

// R3 P1-4: production incoming() snapshots the trigger status under sp.mu, so
// its read cannot race the async verdict writing the same trigger. Run with
// -race; the yielding LLM hook keeps the finalization window open.
func TestR3IncomingStatusReadHasNoDataRace(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	authorizeLarkGroupForTest(t, h, "oc_race", "Race Group")
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		for i := 0; i < 5; i++ {
			runtime.Gosched()
			time.Sleep(time.Millisecond)
		}
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "noise"}, nil
	}
	sp.mu.Unlock()
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "AtMe Yield", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_race"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	const n = 40
	for i := 0; i < n; i++ {
		msgID := fmt.Sprintf("race_%d", i)
		if err := h.incoming(larkM, incomingMsg{
			Chat: "oc_race", ChatName: "Race Group", ChatKind: "group",
			ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
			AtMe: false, Mention: true, Text: "/help", At: time.Now(), Live: true,
		}); err != nil {
			t.Fatalf("incoming %s: %v", msgID, err)
		}
	}
	sp.semanticWg.Wait()

	sp.mu.Lock()
	released := 0
	for i := 0; i < n; i++ {
		if tr := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_race:race_"+fmt.Sprintf("%d", i)); tr != nil && tr.Status == "queued" {
			released++
		}
	}
	sp.mu.Unlock()
	if released != n {
		t.Fatalf("released=%d want %d held wakes settled without a race", released, n)
	}
}

// R3 P1-5: a held wake that resumes after the rules decline sends the ordinary
// channel.working hint exactly once; a takeover that revokes the wake sends none.
func TestR3ReleasedHeldWakeSendsWorkingHintOnce(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	working := installWorkingRun(t, h, larkxID)
	authorizeLarkGroupForTest(t, h, "oc_work", "Working Group")
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "noise"}, nil
	}
	sp.mu.Unlock()
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "AtMe Ignore", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_work"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Decline path: held -> queued must produce exactly one working hint.
	declineID := "self_work_release"
	if err := h.incoming(larkM, incomingMsg{
		Chat: "oc_work", ChatName: "Working Group", ChatKind: "group",
		ID: declineID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/help", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	hints := drainWorking(working, 1, 2000)
	count := 0
	for _, w := range hints {
		if w.Chat == "oc_work" && w.MessageID == declineID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("released held wake wants exactly 1 working hint, got %d (%+v)", count, hints)
	}

	// Takeover path: a regex match revokes the held wake and sends no working hint.
	wakeID := "self_work_wake"
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Deploy Regex", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_work"}, AtMe: true},
		Semantic: map[string]any{
			"filter_mode": "regex", "filter_pattern": `^/deploy\b`,
			"llm_prompt": "deploy", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.incoming(larkM, incomingMsg{
		Chat: "oc_work", ChatName: "Working Group", ChatKind: "group",
		ID: wakeID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/deploy now", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	extra := drainWorking(working, 1, 400)
	for _, w := range extra {
		if w.MessageID == wakeID {
			t.Fatalf("a revoked (taken-over) held wake must not send a working hint: %+v", w)
		}
	}
}
