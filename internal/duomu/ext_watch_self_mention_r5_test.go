package duomu

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// seedDurableExtTriggerR5 persists one extension trigger and its thread
// directly. When pending is false the omitempty flag serializes exactly like a
// row written before PendingWorking existed: the JSON has no pending_working
// key, so the old-data upgrade paths can be exercised faithfully.
func seedDurableExtTriggerR5(t *testing.T, sp *Super, chat, msgID, status string, pending bool) *Trigger {
	t.Helper()
	key := "ext:larkx:" + chat + ":" + msgID
	sp.mu.Lock()
	tr, th := sp.prepareTriggerLocked("ext:larkx", "ext:larkx:"+chat, "you", "wake", key, "", msgID)
	tr.Status = status
	tr.PendingWorking = pending
	sp.st.Triggers = append(sp.st.Triggers, tr)
	*sp.threadLocked(th.ID) = *th
	if !pending {
		raw, err := json.Marshal(tr)
		if err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("pending_working")) {
			sp.mu.Unlock()
			t.Fatalf("the old-row shape must omit pending_working, got %s", raw)
		}
	}
	tx, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeTrigger(tx, tr); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeThread(tx, th); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	return tr
}

// restartSuperR5 reloads durable state like a hub restart, with none of the
// old in-memory coordination carried over.
func restartSuperR5(t *testing.T, sp *Super) *Super {
	t.Helper()
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	return &Super{db: sp.db, st: reloaded, subs: map[chan struct{}]bool{}}
}

// attachWorkingHostR5 wires a running, working-capable connector onto a
// rebuilt Super and returns the host plus the channel collecting its hints.
func attachWorkingHostR5(t *testing.T, sp2 *Super, base *extHost) (*extHost, chan extproto.Working) {
	t.Helper()
	working := make(chan extproto.Working, 16)
	man := fakeManifest(larkxID, "archive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	h2 := &extHost{sp: sp2, store: base.store, home: base.home, runs: map[string]*extRun{}, cat: base.cat}
	sp2.s = withTestSuper(&Server{}, sp2)
	sp2.s.setExt(h2)
	installWorkingRunOnHost(t, h2, larkxID, man, working)
	return h2, working
}

// R5 P1-1: a held row persisted before PendingWorking existed (the flag is
// absent from its JSON) must have its owed hint recorded when startup recovery
// releases it, while an ordinary old queued row is not retroactively replayed.
func TestR5OldHeldRowRecoveryRecordsOwedHint(t *testing.T) {
	t.Run("old held row gets the owed hint after recovery", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		authorizeLarkGroupForTest(t, h, "oc_r5h", "R5 Held")
		const msgID = "old_held"
		key := "ext:larkx:oc_r5h:" + msgID
		seedDurableExtTriggerR5(t, sp, "oc_r5h", msgID, triggerStatusHeld, false)

		sp2 := restartSuperR5(t, sp)
		sp2.recoverHeldSelfMentionTriggers()
		rec := sp2.triggerInMemoryByKeyLocked(key)
		if rec == nil || rec.Status != "queued" || !rec.PendingWorking {
			t.Fatalf("old held row must recover to queued with its hint owed: %+v", rec)
		}
		// The recorded debt is durable: another restart before the connector is
		// up must still carry it instead of silently dropping the hint.
		sp3 := restartSuperR5(t, sp2)
		if rec3 := sp3.triggerInMemoryByKeyLocked(key); rec3 == nil || rec3.Status != "queued" || !rec3.PendingWorking {
			t.Fatalf("recovered debt must survive another restart: %+v", rec3)
		}

		h3, working := attachWorkingHostR5(t, sp3, h)
		h3.flushPendingWorking()
		hints := drainWorking(working, 1, 2000)
		if len(hints) != 1 || hints[0].MessageID != msgID || hints[0].Chat != "oc_r5h" {
			t.Fatalf("old held row must send exactly one hint when ready, got %+v", hints)
		}
		if tr := sp3.triggerInMemoryByKeyLocked(key); tr == nil || tr.PendingWorking {
			t.Fatalf("the flag must clear in memory after dispatch: %+v", tr)
		}
		// The cleared flag is persisted, so a later restart never replays it.
		sp4 := restartSuperR5(t, sp3)
		if tr := sp4.triggerInMemoryByKeyLocked(key); tr == nil || tr.PendingWorking {
			t.Fatalf("the cleared flag must persist across restart: %+v", tr)
		}
		h3.flushPendingWorking()
		if extra := drainWorking(working, 1, 300); len(extra) != 0 {
			t.Fatalf("the hint must not replay after its flag cleared: %+v", extra)
		}
	})

	t.Run("old queued row is not replayed", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		authorizeLarkGroupForTest(t, h, "oc_r5q", "R5 Queued")
		const msgID = "old_queued"
		key := "ext:larkx:oc_r5q:" + msgID
		seedDurableExtTriggerR5(t, sp, "oc_r5q", msgID, "queued", false)

		sp2 := restartSuperR5(t, sp)
		if tr := sp2.triggerInMemoryByKeyLocked(key); tr == nil || tr.PendingWorking {
			t.Fatalf("an old queued row must not gain a retroactively owed hint: %+v", tr)
		}
		h2, working := attachWorkingHostR5(t, sp2, h)
		h2.flushPendingWorking()
		if hints := drainWorking(working, 1, 400); len(hints) != 0 {
			t.Fatalf("already-handled old messages must not replay working hints: %+v", hints)
		}
	})
}

// R5 P1-2: the hint debt belongs to request acceptance, not the queued router
// state. Once a working-capable connector exists, triggers the router already
// delivered or marked failed still receive their one hint; an ignored trigger
// only has its durable debt cleared and never sends.
func TestR5TerminalTriggerStatusesStillFlushWorkingHint(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	authorizeLarkGroupForTest(t, h, "oc_r5t", "R5 Terminal")
	seedDurableExtTriggerR5(t, sp, "oc_r5t", "msg_delivered", "delivered", true)
	seedDurableExtTriggerR5(t, sp, "oc_r5t", "msg_failed", "failed", true)
	seedDurableExtTriggerR5(t, sp, "oc_r5t", "msg_ignored", "ignored", true)

	sp2 := restartSuperR5(t, sp)
	h2, working := attachWorkingHostR5(t, sp2, h)
	h2.flushPendingWorking()

	hints := drainWorking(working, 2, 2000)
	if len(hints) != 2 {
		t.Fatalf("delivered and failed triggers each owe one hint, got %+v", hints)
	}
	counts := map[string]int{}
	for _, w := range hints {
		counts[w.MessageID]++
	}
	for _, id := range []string{"msg_delivered", "msg_failed"} {
		if counts[id] != 1 {
			t.Fatalf("message %s working hints=%d want exactly 1", id, counts[id])
		}
	}
	if _, ok := counts["msg_ignored"]; ok {
		t.Fatalf("an ignored trigger must never send a working hint: %+v", hints)
	}

	// Every debt, including the ignored one, is cleared in memory and on disk.
	sp3 := restartSuperR5(t, sp2)
	for _, id := range []string{"msg_delivered", "msg_failed", "msg_ignored"} {
		tr := sp3.triggerInMemoryByKeyLocked("ext:larkx:oc_r5t:" + id)
		if tr == nil {
			t.Fatalf("trigger %s missing after reload", id)
		}
		if tr.PendingWorking {
			t.Fatalf("trigger %s keeps a stuck PendingWorking debt: %+v", id, tr)
		}
	}
	h2.flushPendingWorking()
	if extra := drainWorking(working, 1, 300); len(extra) != 0 {
		t.Fatalf("terminal triggers must not replay hints: %+v", extra)
	}
}

// R5 P1-2 timing window: the router may settle a trigger between the flusher's
// snapshot and its locked re-check. A queued -> delivered transition still
// delivers the one hint, while queued -> ignored must not and leaves the debt
// for a later flush to classify as clear-only.
func TestR5FlushReclassifiesStatusChangedSinceSnapshot(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	authorizeLarkGroupForTest(t, h, "oc_r5c", "R5 Change")
	seedDurableExtTriggerR5(t, sp, "oc_r5c", "msg_change_delivered", "queued", true)
	seedDurableExtTriggerR5(t, sp, "oc_r5c", "msg_change_ignored", "queued", true)

	sp2 := restartSuperR5(t, sp)
	h2, working := attachWorkingHostR5(t, sp2, h)

	// Reproduce the router settling both triggers after they would have been
	// snapshotted as queued candidates.
	delivered2 := sp2.triggerInMemoryByKeyLocked("ext:larkx:oc_r5c:msg_change_delivered")
	ignored2 := sp2.triggerInMemoryByKeyLocked("ext:larkx:oc_r5c:msg_change_ignored")
	if delivered2 == nil || ignored2 == nil {
		t.Fatalf("reloaded triggers missing: %+v %+v", delivered2, ignored2)
	}
	sp2.mu.Lock()
	delivered2.Status = "delivered"
	ignored2.Status = "ignored"
	sp2.mu.Unlock()
	h2.flushPendingWorking()

	hints := drainWorking(working, 1, 2000)
	if len(hints) != 1 || hints[0].MessageID != "msg_change_delivered" {
		t.Fatalf("only the delivered trigger should hint once, got %+v", hints)
	}
	if tr := sp2.triggerInMemoryLocked(delivered2.ID); tr == nil || tr.PendingWorking {
		t.Fatalf("delivered trigger debt must clear: %+v", tr)
	}
	// The ignored debt is self-cleaning on the same flush, with no hint sent.
	if tr := sp2.triggerInMemoryLocked(ignored2.ID); tr == nil || tr.PendingWorking {
		t.Fatalf("ignored trigger debt must clear without a hint: %+v", tr)
	}
}
