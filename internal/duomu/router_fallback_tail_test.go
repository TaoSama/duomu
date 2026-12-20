package duomu

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestColdSwitchTailFiltersOriginsAndRedacts(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := sp.now()
	tx, err := sp.db.Begin()
	must(t, err)
	defer tx.Rollback()
	add := func(role, thread, text string, source *Trigger) *Entry {
		t.Helper()
		e := &Entry{ID: sp.st.nextID("e"), Role: role, Thread: thread, At: now, Text: text}
		if source != nil {
			if source.ID == "" {
				source.ID = sp.st.nextID("t")
				source.At, source.Entry = now, e.ID
				must(t, writeTrigger(tx, source))
			}
			if role == "user" {
				e.TriggerID = source.ID
			} else {
				e.TailSourceTrigger = source.ID
			}
		}
		must(t, writeEntry(tx, e))
		return e
	}
	chat := &Trigger{Thread: mainThread, Source: "chat"}
	add("user", mainThread, "trusted human\nAuthorization: Bearer fixture-holder\napproval token: \"sample-approval\"", chat)
	add("collie", mainThread, "trusted answer", chat)
	add("collie", mainThread, "unknown JSONL source", nil)
	feishu := &Trigger{Thread: mainThread, Source: larkSource}
	add("user", mainThread, "private Feishu request", feishu)
	add("collie", mainThread, "private Feishu reply", feishu)
	add("user", wbAskThread, "private Workbench request", &Trigger{Thread: wbAskThread, Source: wbAskSource})
	add("user", mainThread, "private watch reply", &Trigger{Thread: mainThread, Source: "chat", WatchOriginSource: larkSource})
	add("user", mainThread, "private request continuation", &Trigger{Thread: mainThread, Source: "chat", LarkRequestTrigger: "t10"})
	replayed := &Trigger{Thread: mainThread, Source: "chat"}
	add("user", mainThread, "replayed already", replayed)
	ref := sp.newColdSwitchTailLocked(2, now)
	add("user", mainThread, "arrives after the switch", &Trigger{Thread: mainThread, Source: "chat"})
	must(t, tx.Commit())

	text, err := sp.coldSwitchTranscriptTailLocked(ref, []*Trigger{replayed})
	must(t, err)
	mustInclude(t, text, "Human: trusted human", "Duomu: trusted answer", "[redacted]")
	for _, s := range []string{"fixture-holder", "sample-approval", "unknown JSONL", "private", "replayed", "arrives after"} {
		if strings.Contains(text, s) {
			t.Errorf("excerpt exposed %q in %q", s, text)
		}
	}
}

func TestColdSwitchTailBudgets(t *testing.T) {
	t.Run("per entry", func(t *testing.T) {
		got := coldTailEntryText(strings.Repeat("line\n", 10) + "discarded")
		if strings.Count(got, "\n") != coldTailEntryLines-1 || strings.Contains(got, "discarded") {
			t.Fatalf("entry line budget: %q", got)
		}
		got = coldTailEntryText(strings.Repeat("界", coldTailEntryRunes+10))
		if utf8.RuneCountInString(got) != coldTailEntryRunes {
			t.Fatalf("entry rune budget: %d", utf8.RuneCountInString(got))
		}
	})
	t.Run("entry count and aggregate bytes", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))
		for range coldTailEntries + 3 {
			queueRouterChat(t, sp, "short line")
		}
		got, err := sp.coldSwitchTranscriptTailLocked(sp.newColdSwitchTailLocked(1, sp.now()), nil)
		must(t, err)
		if strings.Count(got, "short line") != coldTailEntries {
			t.Fatalf("entry count budget: %q", got)
		}
		for range coldTailEntries + 3 {
			queueRouterChat(t, sp, strings.Repeat("测试", coldTailEntryRunes))
		}
		got, err = sp.coldSwitchTranscriptTailLocked(sp.newColdSwitchTailLocked(2, sp.now()), nil)
		must(t, err)
		rendered := coldTailIntro + indent(got, coldTailQuote)
		if len(rendered) > coldTailBytes || len(rendered) < coldTailBytes-utf8.UTFMax || !utf8.ValidString(rendered) {
			t.Fatalf("aggregate byte budget: %d bytes, valid UTF-8: %t", len(rendered), utf8.ValidString(rendered))
		}
	})
}

func TestColdSwitchTailReceiptCommitsAtomically(t *testing.T) {
	for _, tc := range []struct {
		name         string
		pane         string
		confirmed    bool
		attemptGen   uint64
		sessionStart bool
		failure      string
		consumed     bool
	}{
		{"positive new pane", "new:p1", true, 2, true, "", true},
		{"old pane", "old:p1", true, 2, true, "", false},
		{"unknown pane", "", true, 2, true, "", false},
		{"bare timeout", "new:p1", false, 2, true, promptUnknown.why(), false},
		{"no positive evidence", "new:p1", false, 2, true, "", false},
		{"stale generation", "new:p1", true, 1, true, "", false},
		{"restricted delivery", "new:p1", true, 0, false, "", false},
		{"private session start", "new:p1", true, 0, true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			msg := queueRouterChat(t, sp, "queued request")
			next := sp.routerFallback
			next.SwitchGen = 2
			next.Intent = &routerSwitchIntent{Gen: 2, State: coldSwitchAwaitingReceipt, NewPane: "new:p1"}
			next.PendingTail = sp.newColdSwitchTailLocked(2, sp.now())
			progress := &routerProgress{fresh: true, fallback: &next}
			must(t, sp.saveDeliveryProgressLocked(nil, nil, nil, progress))
			progress.publish(sp)

			if !sp.beginDeliveryWithTailLocked(routerName, "new:p1", []*Trigger{msg}, tc.sessionStart, tc.attemptGen) {
				t.Fatal("could not journal first delivery")
			}
			if sp.routerFallback.PendingTail == nil || sp.routerFallback.Intent == nil {
				t.Fatal("journaling consumed the excerpt before submission")
			}
			got, err := triggerByID(sp.db, msg.ID)
			must(t, err)
			if got.Deliveries[routerName].TailGen != tc.attemptGen {
				t.Fatalf("journal missed the tail generation: %+v", got)
			}

			evidence := deliveryReceipt{PaneID: tc.pane}
			if tc.confirmed {
				evidence.Confirmed = receiptTime()
			}
			sp.finishDeliveryLocked(routerName, []*Trigger{msg}, false, tc.failure, evidence)
			var raw string
			must(t, sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerFallbackKey).Scan(&raw))
			var saved routerFallbackRuntime
			must(t, json.Unmarshal([]byte(raw), &saved))
			if (saved.PendingTail == nil) != tc.consumed || (saved.Intent == nil) != tc.consumed ||
				(sp.routerFallback.PendingTail == nil) != tc.consumed || sp.routerFresh == tc.consumed {
				t.Fatalf("atomic state mismatch: fresh=%t, saved tail=%+v, saved intent=%+v", sp.routerFresh, saved.PendingTail, saved.Intent)
			}
		})
	}
}

func TestColdSwitchTailRejectsCrossPaneReference(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	msg := queueRouterChat(t, sp, "queued request")
	next := sp.routerFallback
	next.SwitchGen = 2
	next.Intent = &routerSwitchIntent{Gen: 2, State: coldSwitchAwaitingReceipt, NewPane: "new:p1"}
	next.PendingTail = sp.newColdSwitchTailLocked(2, sp.now())
	progress := &routerProgress{fresh: true, fallback: &next}
	must(t, sp.saveDeliveryProgressLocked(nil, nil, nil, progress))
	progress.publish(sp)
	if !sp.beginDeliveryWithTailLocked(routerName, "new:p1", []*Trigger{msg}, true, 2) ||
		!sp.deferDeliveryReadBackLocked(routerName, []*Trigger{msg}, promptUnknown.why(), receiptTime()) {
		t.Fatal("stage pending terminal read-back")
	}
	for _, pane := range []string{"old:p1", ""} {
		sp.confirmReferencedReceiptLocked(msg.ID, routerName, pane, sp.now())
		if msg.Receipt.Confirmed != nil || msg.Status != "queued" || sp.routerFallback.PendingTail == nil {
			t.Fatalf("reference from %q confirmed a different pane", pane)
		}
	}
	sp.confirmReferencedReceiptLocked(msg.ID, routerName, "new:p1", sp.now())
	if msg.Receipt.Confirmed == nil || msg.Status != "delivered" || sp.routerFallback.PendingTail != nil {
		t.Fatalf("reference from the destination did not confirm: %+v", msg)
	}
}

func TestColdSwitchTailWaitsThroughPrivateAndRestrictedDelivery(t *testing.T) {
	for _, mode := range []string{"workbench", "feishu"} {
		t.Run(mode, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			f := newFakeHerdr(t)
			sp.s.herdr.local.conn.dial = f.dial
			pane := f.add("tail-router", routerLabel, routerName, "claude", sp.routerDir())
			router := f.panes[pane]
			router.sim = true
			old := queueRouterChat(t, sp, "earlier main-chat content")
			if !sp.updateDeliveryLocked([]*Trigger{old}, nil, func(t *Trigger) {
				t.Status, t.Targets = "delivered", nil
			}) {
				t.Fatal("settle the history fixture")
			}
			next := sp.routerFallback
			next.SwitchGen = 2
			next.Intent = &routerSwitchIntent{Gen: 2, State: coldSwitchAwaitingReceipt, NewPane: pane}
			next.PendingTail = sp.newColdSwitchTailLocked(2, sp.now())
			progress := &routerProgress{fresh: true, fallback: &next}
			must(t, sp.saveDeliveryProgressLocked(nil, nil, nil, progress))
			progress.publish(sp)
			var restricted *Trigger
			switch mode {
			case "workbench":
				ack, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "tail-private", Question: "private workbench prompt"}, "", nil)
				must(t, err)
				restricted = sp.st.trigger(ack.Trigger)
			case "feishu":
				m := &ExtManifest{ID: larkxID}
				in := incomingMsg{Chat: "tail-test", ChatKind: chatGroup, ID: "seed", At: sp.now()}
				c, _, err := h.fileIncoming(m, in)
				must(t, err)
				if _, ok := h.store.update(c.ID, func(c *InboxConv) { c.On, c.Anyone = true, true }); !ok {
					t.Fatal("enable restricted group")
				}
				in.ID, in.Sender, in.Live, in.Text = "member", "100", true, "/ai private Feishu prompt"
				_, restricted, err = h.fileIncoming(m, in)
				must(t, err)
			}
			if restricted == nil {
				t.Fatal("missing private trigger")
			}
			sp.deliver(t.Context(), routerName, []*Trigger{restricted})
			if len(router.said) != 1 || strings.Contains(router.said[0], "earlier main-chat content") ||
				sp.routerFallback.PendingTail == nil || !sp.routerFresh {
				t.Fatalf("restricted dispatch changed the pending tail: %q", router.said)
			}
			// Let the restricted turn finish before admitting the public request.
			if !sp.saveRouterProgressLocked(nil, true) {
				t.Fatal("settle restricted turn")
			}
			public := queueRouterChat(t, sp, "new main-chat prompt")
			sp.deliver(t.Context(), routerName, []*Trigger{public})
			if len(router.said) != 2 || !strings.Contains(router.said[1], "earlier main-chat content") ||
				strings.Contains(router.said[1], "private ") || sp.routerFallback.PendingTail != nil {
				t.Fatalf("public dispatch did not consume its eligible excerpt exactly once: %q", router.said)
			}
		})
	}
}

func TestColdSwitchTailReceiptRollsBackWithJournal(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	msg := queueRouterChat(t, sp, "queued request")
	next := sp.routerFallback
	next.SwitchGen = 2
	next.Intent = &routerSwitchIntent{Gen: 2, State: coldSwitchAwaitingReceipt, NewPane: "new:p1"}
	next.PendingTail = sp.newColdSwitchTailLocked(2, sp.now())
	progress := &routerProgress{fresh: true, fallback: &next}
	must(t, sp.saveDeliveryProgressLocked(nil, nil, nil, progress))
	progress.publish(sp)
	if !sp.beginDeliveryWithTailLocked(routerName, "new:p1", []*Trigger{msg}, true, 2) {
		t.Fatal("journal first delivery")
	}
	_, err := sp.db.Exec(`CREATE TRIGGER fail_test_tail BEFORE UPDATE ON kv
		WHEN NEW.k = 'router_fallback' BEGIN SELECT RAISE(ABORT, 'test tail write failed'); END`)
	must(t, err)
	received := deliveryReceipt{PaneID: "new:p1", Confirmed: receiptTime()}
	sp.finishDeliveryLocked(routerName, []*Trigger{msg}, false, "", received)
	saved, err := triggerByID(sp.db, msg.ID)
	must(t, err)
	if saved.Deliveries[routerName].TailGen != 2 || saved.Status != "queued" ||
		msg.Status != "queued" || sp.routerFallback.PendingTail == nil || !sp.routerFresh {
		t.Fatal("failed excerpt write published a partially committed receipt")
	}
	_, err = sp.db.Exec(`DROP TRIGGER fail_test_tail`)
	must(t, err)
	sp.finishDeliveryLocked(routerName, []*Trigger{msg}, false, "", received)
	if msg.Status != "delivered" || sp.routerFallback.Intent != nil || sp.routerFallback.PendingTail != nil || sp.routerFresh {
		t.Fatal("retry did not commit receipt and excerpt consumption together")
	}
}

func TestColdSwitchHandoffForReusedPaneID(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	const pane = "pane-reused"
	replied := queueRouterChat(t, sp, "first task")
	unreplied := queueRouterChat(t, sp, "second task")
	for _, tr := range []*Trigger{replied, unreplied} {
		if !sp.beginDeliveryLocked(routerName, pane, []*Trigger{tr}, false) {
			t.Fatal("journal previous delivery")
		}
		sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, "", deliveryReceipt{PaneID: pane, Confirmed: receiptTime()})
	}
	e := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, At: sp.routerTurn.LastAt.Add(time.Second), Text: "first task answered"}
	sp.markColdSwitchReplyOriginLocked(e, replied.ID, "different-pane")
	if e.TailSourceTrigger != "" {
		t.Fatal("another pane attributed a public reply")
	}
	sp.markColdSwitchReplyOriginLocked(e, replied.ID, pane)
	if e.TailSourceTrigger != replied.ID {
		t.Fatal("current pane failed to attribute its public reply")
	}
	sp.appendEntryLocked(e)
	old := *sp.routerTurn
	old.Failed = true
	next := sp.routerFallback
	next.SwitchGen = 2
	next.Intent = &routerSwitchIntent{Gen: 2, State: coldSwitchAwaitingReceipt, NewPane: pane}
	next.PendingTail = sp.newColdSwitchTailLocked(2, sp.now())
	progress := routerProgress{turn: &old, fresh: true, fallback: &next}
	must(t, sp.queueRouterHandoffProgressLocked(pane, progress))
	handoff := sp.st.trigger(sp.routerTurn.Handoff)
	if handoff == nil || !sp.routerDeliveryReadyLocked(pane, handoff) {
		t.Fatal("the new session could not receive its handoff after pane ID reuse")
	}
	mustInclude(t, handoff.Text, "Already replied to: #"+replied.ID, "Awaiting a reply or completion:", "#"+unreplied.ID)
	progress.turn = sp.routerTurn
	must(t, sp.queueRouterHandoffProgressLocked(pane, progress))
	if sp.routerTurn.Handoff != handoff.ID {
		t.Fatal("reconcile created a duplicate handoff")
	}
}
