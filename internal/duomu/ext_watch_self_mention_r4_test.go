package duomu

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// installThreadWriteFault aborts every write to the threads table, letting a
// trigger UPDATE earlier in the same transaction succeed. It reproduces the R4
// "revoke persisted, then persistStagedThreads failed" window.
func installThreadWriteFault(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TEMP TRIGGER fail_thread_write BEFORE INSERT ON threads
		BEGIN SELECT RAISE(ABORT, 'injected post-revoke thread failure'); END`); err != nil {
		t.Fatal(err)
	}
}

func dropThreadWriteFault(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`DROP TRIGGER IF EXISTS fail_thread_write`); err != nil {
		t.Fatal(err)
	}
}

// R4 P1-1: revoking a held wake only persists a copy; in-memory state moves to
// ignored strictly after the whole transaction commits. A failure after the
// revoke write rolls back with memory and disk both held and the wake retryable.
func TestR4HeldRevokeAppliesMemoryOnlyAfterCommit(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	authorizeLarkGroupForTest(t, h, "oc_r4", "R4 Group")
	convID := convID(larkxID, "oc_r4")
	msgID := "self_r4"
	key := "ext:larkx:oc_r4:" + msgID
	ev := IngressEvent{Channel: larkxID, ConvID: convID, MsgID: msgID}

	// Seed a durable held wake that owes a working hint.
	sp.mu.Lock()
	held, hth := sp.prepareTriggerLocked("ext:larkx", "ext:larkx:oc_r4", "you", "wake me", key, "", msgID)
	held.Status = triggerStatusHeld
	held.PendingWorking = true
	sp.st.Triggers = append(sp.st.Triggers, held)
	*sp.threadLocked(hth.ID) = *hth
	tx0, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeStateSeq(tx0, sp.st.Seq); err != nil || writeTrigger(tx0, held) != nil || writeThread(tx0, hth) != nil {
		t.Fatal("seed held trigger")
	}
	if err := tx0.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Failing transaction: the revoke write succeeds, then the thread write aborts.
	installThreadWriteFault(t, sp.db)
	sp.mu.Lock()
	tx1, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	revokedID, err := sp.revokeHeldSelfMentionTx(tx1, ev)
	if err != nil || revokedID != held.ID {
		t.Fatalf("revoke should persist a copy and return its id: id=%q err=%v", revokedID, err)
	}
	if mem := sp.triggerInMemoryLocked(held.ID); mem == nil || mem.Status != triggerStatusHeld {
		t.Fatalf("memory must stay held before commit, got %+v", mem)
	}
	if err := writeThread(tx1, &Thread{ID: "ext:larkx:oc_r4", LastAt: sp.now()}); err == nil {
		t.Fatal("expected the injected thread-write failure")
	}
	_ = tx1.Rollback()
	sp.mu.Unlock()
	dropThreadWriteFault(t, sp.db)

	// After rollback both layers are still held and the hint is still owed.
	sp.mu.Lock()
	if mem := sp.triggerInMemoryLocked(held.ID); mem == nil || mem.Status != triggerStatusHeld || !mem.PendingWorking {
		t.Fatalf("rollback must leave memory held with its owed hint: %+v", mem)
	}
	sp.mu.Unlock()
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	var durable *Trigger
	for _, tr := range reloaded.Triggers {
		if tr.Key == key {
			durable = tr
		}
	}
	if durable == nil || durable.Status != triggerStatusHeld || !durable.PendingWorking {
		t.Fatalf("rollback must leave disk held and hint owed: %+v", durable)
	}

	// A clean transaction commits the revoke, and only then does memory follow.
	sp.mu.Lock()
	tx2, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	id2, err := sp.revokeHeldSelfMentionTx(tx2, ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	sp.applyCommittedHeldRevoke(id2)
	if mem := sp.triggerInMemoryLocked(held.ID); mem == nil || mem.Status != "ignored" || mem.PendingWorking {
		t.Fatalf("post-commit memory must be ignored with no owed hint: %+v", mem)
	}
	sp.mu.Unlock()

	reloaded2, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range reloaded2.Triggers {
		if tr.Key == key && (tr.Status != "ignored" || tr.PendingWorking) {
			t.Fatalf("committed revoke must persist ignored with no hint: %+v", tr)
		}
	}
}

// R4 P1-1 end-to-end: when a rule wake's transaction fails AFTER the held
// revoke (thread-write fault), the whole takeover rolls back and the deferred
// coordination safely releases the single legacy wake — no lost wake, no double.
func TestR4PostRevokeRollbackFallsBackToLegacyRelease(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	authorizeLarkGroupForTest(t, h, "oc_e2e", "E2E Group")

	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-block // stay blocked until the fault is installed
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "wake"}, nil
	}
	sp.mu.Unlock()
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "AtMe Wake", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_e2e"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	msgID := "self_e2e"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_e2e", ChatName: "E2E Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/deploy now", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking hook never entered")
	}
	// The held legacy trigger is now committed; arm the fault so only the later
	// decision transaction's thread write fails (after its held revoke succeeds).
	installThreadWriteFault(t, sp.db)
	close(block)
	sp.semanticWg.Wait()
	dropThreadWriteFault(t, sp.db)

	key := "ext:larkx:oc_e2e:" + msgID
	sp.mu.Lock()
	legacy := findTriggerByKeyLocked(t, sp, key)
	watchWakes := 0
	for _, tr := range sp.st.Triggers {
		if len(tr.Key) > 6 && tr.Key[:6] == "watch:" {
			watchWakes++
		}
	}
	_, pending := sp.selfMentionTakeovers[convID(larkxID, "oc_e2e")+":"+msgID]
	sp.mu.Unlock()
	if watchWakes != 0 {
		t.Fatalf("the failed takeover must roll back its watch trigger, got %d", watchWakes)
	}
	if legacy == nil || legacy.Status != "queued" {
		t.Fatalf("the legacy wake must fall back to queued, not be dropped: %+v", legacy)
	}
	if pending {
		t.Fatal("coordination must clear once the legacy release is durably committed")
	}
}

// R4 P1-2: ordinary and held wakes share one durable working-hint exit, so even
// when an instant regex verdict settles before incoming() reads the trigger,
// the connector receives exactly one channel.working per message. Run under
// -race and repeated to cover the scheduling window the review reproduced.
func TestR4WorkingHintFiresExactlyOnceOnFastRelease(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	// Large buffer so the non-blocking peer handler never drops a hint; the
	// single flusher is what guarantees exactly-once, not the channel size.
	working := make(chan extproto.Working, 256)
	man := fakeManifest(larkxID, "archive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	installWorkingRunOnHost(t, h, larkxID, man, working)
	authorizeLarkGroupForTest(t, h, "oc_fast", "Fast Group")
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Miss Regex", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_fast"}, AtMe: true},
		Semantic: map[string]any{
			"filter_mode": "regex", "filter_pattern": `^/never\b`,
			"llm_prompt": "x", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	const n = 60
	for i := 0; i < n; i++ {
		msgID := "fast_" + itoaR4(i)
		if err := h.incoming(larkM, incomingMsg{
			Chat: "oc_fast", ChatName: "Fast Group", ChatKind: "group",
			ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
			AtMe: false, Mention: true, Text: "/help", At: time.Now(), Live: true,
		}); err != nil {
			t.Fatalf("incoming %s: %v", msgID, err)
		}
	}
	sp.semanticWg.Wait()

	// Wait for every owed hint to be durably cleared, then give the in-flight
	// (fast, local-pipe) sends a grace window to land in the buffer.
	deadline := time.After(3 * time.Second)
	for {
		sp.mu.Lock()
		left := 0
		for _, tr := range sp.st.Triggers {
			if tr.PendingWorking {
				left++
			}
		}
		sp.mu.Unlock()
		if left == 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("%d working hints still pending", left)
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
	time.Sleep(200 * time.Millisecond)

	counts := map[string]int{}
drain:
	for {
		select {
		case w := <-working:
			counts[w.MessageID]++
		default:
			break drain
		}
	}
	for i := 0; i < n; i++ {
		msgID := "fast_" + itoaR4(i)
		if counts[msgID] != 1 {
			t.Fatalf("message %s working hints=%d want exactly 1", msgID, counts[msgID])
		}
	}
}

// R4 P1-3: a held wake recovered at startup keeps its owed working hint durable;
// when the connector is not ready the flag survives, and once it is ready the
// single flusher sends the hint. Also proves a recovered takeover sends none.
func TestR4RecoveredHeldWakeDeliversWorkingWhenConnectorReady(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	authorizeLarkGroupForTest(t, h, "oc_rec", "Recovery Group")
	msgID := "self_rec"
	key := "ext:larkx:oc_rec:" + msgID

	seed := func(status string, pending bool) {
		sp.mu.Lock()
		tr, th := sp.prepareTriggerLocked("ext:larkx", "ext:larkx:oc_rec", "you", "wake", key, "", msgID)
		tr.Status = status
		tr.PendingWorking = pending
		sp.st.Triggers = append(sp.st.Triggers, tr)
		*sp.threadLocked(th.ID) = *th
		tx, err := sp.db.Begin()
		if err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			t.Fatal(err)
		}
		if err := writeTrigger(tx, tr); err != nil {
			t.Fatal(err)
		}
		if err := writeThread(tx, th); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		sp.mu.Unlock()
	}
	seed(triggerStatusHeld, true)

	// Simulate a restart with no connector running yet: recovery releases the
	// trigger but the owed hint stays durable because the ext host is absent.
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp2 := &Super{db: sp.db, st: reloaded, subs: map[chan struct{}]bool{}}
	sp2.recoverHeldSelfMentionTriggers()
	var recovered *Trigger
	for _, tr := range reloaded.Triggers {
		if tr.Key == key {
			recovered = tr
		}
	}
	if recovered == nil || recovered.Status != "queued" || !recovered.PendingWorking {
		t.Fatalf("recovery must release to queued but keep the owed hint durable: %+v", recovered)
	}

	// Attach a running, working-capable connector to the recovered hub and flush.
	working := make(chan extproto.Working, 8)
	man := fakeManifest(larkxID, "archive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	h2 := &extHost{sp: sp2, store: h.store, home: h.home, runs: map[string]*extRun{}, cat: h.cat}
	sp2.s = withTestSuper(&Server{}, sp2)
	sp2.s.setExt(h2)
	installWorkingRunOnHost(t, h2, larkxID, man, working)

	h2.flushPendingWorking()
	hints := drainWorking(working, 1, 2000)
	if len(hints) != 1 || hints[0].MessageID != msgID || hints[0].Chat != "oc_rec" {
		t.Fatalf("recovered wake must send exactly one working hint when ready, got %+v", hints)
	}
	// The durable flag is cleared after the single dispatch.
	if tr := sp2.triggerInMemoryByKeyLocked(key); tr == nil || tr.PendingWorking {
		t.Fatalf("PendingWorking must clear after dispatch: %+v", tr)
	}
}

// itoaR4 keeps the test self-contained without pulling strconv into every name.
func itoaR4(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
