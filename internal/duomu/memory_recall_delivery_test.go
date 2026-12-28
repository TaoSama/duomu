package duomu

import (
	"testing"
	"time"
)

func TestRouterRecallReopensPendingAndUnknownAttempts(t *testing.T) {
	for _, awaiting := range []bool{true, false} {
		name := "unknown receipt"
		if awaiting {
			name = "pending readback"
		}
		t.Run(name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			id := journalRecallTestTurn(t, sp, "earlier turn", "previous citation", awaiting, false)
			sp.waitForSearchBackfill()
			sp = reopenRouterHub(t, sp)

			reply := recallTestReply(t, sp, "#"+id)
			assertRecallCitation(t, reply, "previous citation")
			tr := sp.st.trigger(id)
			if tr == nil || tr.Receipt == nil || tr.Receipt.Confirmed == nil || tr.Status != "delivered" {
				t.Fatalf("prefixed reply did not confirm its original receipt: %+v", tr)
			}
			sp.waitForSearchBackfill()
			sp = reopenRouterHub(t, sp)
			assertRecallCitation(t, loadEntryByID(sp.db, reply.ID), "previous citation")
			assertRecallCitation(t, recallTestReply(t, sp, id), "")
			assertRecallCitation(t, recallTestReply(t, sp, ""), "")
			sp.waitForSearchBackfill()
		})
	}
}

func TestLateRouterRecallCannotReplaceNewerTurnAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name, old, latest string
	}{
		{"late recall", "old citation", "new citation"},
		{"late empty", "", "new citation"},
		{"newer empty", "old citation", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			id := journalRecallTestTurn(t, sp, "older turn", tc.old, false, false)
			journalRecallTestTurn(t, sp, "newer turn", tc.latest, false, true)
			sp.waitForSearchBackfill()
			sp = reopenRouterHub(t, sp)

			sp.mu.Lock()
			sp.confirmReceiptFromPaneLocked(sp.st.trigger(id), "router-pane", time.Now())
			sp.mu.Unlock()
			assertRecallCitation(t, recallTestReply(t, sp, "#"+id), tc.old)
			assertRecallCitation(t, recallTestReply(t, sp, ""), tc.latest)
			assertRecallCitation(t, recallTestReply(t, sp, ""), "")
			sp.waitForSearchBackfill()
		})
	}
}

func journalRecallTestTurn(t *testing.T, sp *Super, text, citation string, awaiting, delivered bool) string {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	_, tr, err := sp.sayWithOptionsLocked(text, "", "history", "", "", false, false, "", false)
	must(t, err)
	const pane = "router-pane"
	list := []*Trigger{tr}
	if !sp.beginDeliveryLocked(routerName, pane, list, false) {
		t.Fatal("journal delivery attempt")
	}
	var meta *AutoRecallMeta
	if citation != "" {
		meta = &AutoRecallMeta{Scope: "topic:history", CiteLabel: citation, At: time.Now()}
	}
	if !sp.stageRouterRecallLocked(list, pane, tr.Deliveries[routerName].At, meta) {
		t.Fatal("stage recall")
	}
	switch {
	case awaiting:
		if !sp.deferDeliveryReadBackLocked(routerName, list, "uncertain", nil) {
			t.Fatal("journal deferred readback")
		}
	case delivered:
		sp.finishDeliveryLocked(routerName, list, false, "", deliveryReceipt{Confirmed: receiptTime(), PaneID: pane})
	default:
		sp.finishDeliveryLocked(routerName, list, false, "uncertain")
		if tr.Receipt == nil || tr.Receipt.State != "unknown" {
			t.Fatalf("expected unknown receipt, got %+v", tr.Receipt)
		}
	}
	return tr.ID
}

func recallTestReply(t *testing.T, sp *Super, ref string) *Entry {
	t.Helper()
	reply, _, err := sp.reply(mainThread, "Reply", ref, nil, false, nil, nil, "", "", "history")
	must(t, err)
	return reply
}

func assertRecallCitation(t *testing.T, e *Entry, want string) {
	t.Helper()
	if e == nil {
		t.Fatal("missing reply")
	}
	var got string
	if e.AutoRecall != nil {
		got = e.AutoRecall.CiteLabel
	}
	if got != want {
		t.Fatalf("reply %s citation = %q, want %q", e.ID, got, want)
	}
}
