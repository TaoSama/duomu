package collie

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func larkGroupBatchEvent(conv, root, topic string, n int, now time.Time) IngressEvent {
	ev := watchBatchTestEvent(conv, n, now)
	ev.Channel = larkxID
	ev.ChatKind = chatGroup
	ev.Topic = topic
	ev.RootID = root
	c := InboxConv{Ext: larkxID, ID: convID(larkxID, conv)}
	ev.ConvID = c.ID
	ev.Thread = c.threadOf(topic)
	ev.InboxHref = inboxHrefForEvent(ev)
	if ev.LarkReq != nil {
		ev.LarkReq.Actor = larkOwner
	}
	return ev
}

func TestWatchBatchQuietLarkRootlessGroupBurst(t *testing.T) {
	for _, mode := range []string{watchBatchModeOff, watchBatchModeQuiet} {
		t.Run(mode, func(t *testing.T) {
			sp, _, _ := newExtTestHub(t)
			base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
			now := base
			sp.nowFn = func() time.Time { return now }
			rule := newWatchBatchTestRule(t, sp, mode, mainThread, watchReplyModeApproval)

			for i := 1; i <= 6; i++ {
				now = base.Add(time.Duration(i-1) * time.Second)
				ev := larkGroupBatchEvent("oc_group", "", fmt.Sprintf("top-%d", i), i, now)
				finishWatchBatchTestEvent(t, sp, rule.ID, ev)
			}

			if mode == watchBatchModeOff {
				triggers := watchRuleTriggers(sp, rule.ID)
				if len(triggers) != 6 {
					t.Fatalf("off mode: got %d triggers, want 6", len(triggers))
				}
				for _, trig := range triggers {
					if trig.WatchBatchID != "" {
						t.Fatalf("off trigger %s unexpectedly belongs to batch %q", trig.ID, trig.WatchBatchID)
					}
				}
				return
			}

			if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
				t.Fatalf("quiet mode flushed before the quiet deadline: %d triggers", got)
			}
			now = base.Add(8 * time.Second)
			if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
				t.Fatalf("flush at 8s: n=%d err=%v, want 1", n, err)
			}
			triggers := watchRuleTriggers(sp, rule.ID)
			if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 6 {
				t.Fatalf("quiet group burst: triggers=%d, items=%d, want 1/6", len(triggers), batchItemCount(triggers))
			}
			trig := triggers[0]
			if trig.WatchMsgKey != "oc_group:m6" {
				t.Fatalf("latest reply anchor=%q, want oc_group:m6", trig.WatchMsgKey)
			}
			for i, ref := range trig.WatchBatchMsgs {
				wantTopic := fmt.Sprintf("top-%d", i+1)
				wantThread := "ext:larkx:oc_group#" + wantTopic
				wantHref := "#/inbox/larkx/oc_group/" + wantTopic
				if ref.Thread != wantThread || ref.InboxHref != wantHref {
					t.Fatalf("member %d attribution changed: thread=%q href=%q, want %q/%q",
						i, ref.Thread, ref.InboxHref, wantThread, wantHref)
				}
			}
		})
	}
}

func TestWatchBatchQuietLarkTopicsRemainSeparate(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	for i, root := range []string{"root_a", "root_b"} {
		ev := larkGroupBatchEvent("oc_group", root, root, i+1, base)
		finishWatchBatchTestEvent(t, sp, rule.ID, ev)
	}
	now = base.Add(time.Second)
	for i, root := range []string{"root_a", "root_b"} {
		ev := larkGroupBatchEvent("oc_group", root, root, i+3, now)
		finishWatchBatchTestEvent(t, sp, rule.ID, ev)
	}

	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 2 {
		t.Fatalf("flush topics: n=%d err=%v, want 2", n, err)
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 2 {
		t.Fatalf("got %d topic triggers, want 2", len(triggers))
	}
	byRoot := map[string]*Trigger{}
	for _, trig := range triggers {
		if len(trig.WatchBatchMsgs) != 2 {
			t.Fatalf("topic batch %s has %d messages, want 2", trig.ID, len(trig.WatchBatchMsgs))
		}
		root := topicOf(trig.WatchBatchMsgs[0].Thread)
		byRoot[root] = trig
		for _, msg := range trig.WatchBatchMsgs {
			if topicOf(msg.Thread) != root {
				t.Fatalf("topic %q mixed with %q", root, topicOf(msg.Thread))
			}
		}
	}
	if byRoot["root_a"] == nil || byRoot["root_b"] == nil {
		t.Fatalf("missing topic batches: %+v", byRoot)
	}
}

func TestWatchBatchSourceScope(t *testing.T) {
	rule := &ExtWatchRule{ID: "w1", TargetThread: mainThread}
	first := watchBatchTestEvent("oc_one", 1, time.Now())
	first.ChatKind = chatGroup
	second := first
	second.MsgID = "m2"
	second.Thread = "ext:fakew:oc_one#m2"
	if watchBatchScopeKey(rule, watchReplyModeApproval, first) ==
		watchBatchScopeKey(rule, watchReplyModeApproval, second) {
		t.Fatal("non-Lark rootless group events must keep their existing source-thread scope")
	}

	larkFirst := larkGroupBatchEvent("oc_one", "", "top-1", 1, time.Now())
	larkSecond := larkGroupBatchEvent("oc_one", "", "top-2", 2, time.Now())
	if watchBatchScopeKey(rule, watchReplyModeApproval, larkFirst) !=
		watchBatchScopeKey(rule, watchReplyModeApproval, larkSecond) {
		t.Fatal("Lark rootless top-level messages in one group must share a scope")
	}
	larkTopic := larkGroupBatchEvent("oc_one", "root_a", "root_a", 3, time.Now())
	if watchBatchScopeKey(rule, watchReplyModeApproval, larkFirst) ==
		watchBatchScopeKey(rule, watchReplyModeApproval, larkTopic) {
		t.Fatal("group and topic scopes must remain distinct")
	}
}

func TestLarkRootIDFromProtocolReachesQuietBatchScope(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	authorizeLarkGroupForTest(t, h, "oc_duty", "Duty Group")
	spec := regexRuleSpec(`WB_PROTO`)
	spec.WakePolicy = &WatchWakePolicy{Batch: WatchBatchPolicy{
		Mode: watchBatchModeQuiet, Quiet: "3600s", MaxWait: "3600s",
	}}
	rule, _, err := sp.addWatch(spec)
	if err != nil {
		t.Fatal(err)
	}
	run := &extRun{man: larkM}
	receive := func(id, thread, root string) {
		t.Helper()
		msg := extproto.Message{
			ID: id, ChatID: "oc_duty", Chat: "Duty Group", ChatKind: chatGroup,
			Sender: "u_other", SenderName: "Bob", Text: "WB_PROTO " + id,
			Thread: thread, At: time.Now().Format(time.RFC3339),
			LarkMessage: extproto.LarkMessage{RootID: root},
		}
		if err := h.received(context.Background(), run, msg); err != nil {
			t.Fatalf("receive %s: %v", id, err)
		}
	}

	receive("m_top_1", "top_1", "")
	receive("m_top_2", "top_2", "")
	receive("m_topic", "root_a", "root_a")
	sp.semanticWg.Wait()

	var topBatches int
	if err := sp.db.QueryRow(`SELECT COUNT(DISTINCT batch_id) FROM ext_watch_batch_items
		WHERE rule_id=? AND msg_key IN (?,?)`, rule.ID,
		"larkx:oc_duty:m_top_1", "larkx:oc_duty:m_top_2").Scan(&topBatches); err != nil {
		t.Fatal(err)
	}
	if topBatches != 1 {
		t.Fatalf("two rootless top-level messages used %d batches, want 1", topBatches)
	}

	var topicBatch, topBatch string
	if err := sp.db.QueryRow(`SELECT batch_id FROM ext_watch_batch_items
		WHERE rule_id=? AND msg_key=?`, rule.ID, "larkx:oc_duty:m_topic").Scan(&topicBatch); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT batch_id FROM ext_watch_batch_items
		WHERE rule_id=? AND msg_key=?`, rule.ID, "larkx:oc_duty:m_top_1").Scan(&topBatch); err != nil {
		t.Fatal(err)
	}
	if topicBatch == topBatch {
		t.Fatal("topic reply joined the rootless group batch")
	}

	var eventJSON string
	if err := sp.db.QueryRow(`SELECT event_json FROM ext_watch_batch_items
		WHERE rule_id=? AND msg_key=?`, rule.ID, "larkx:oc_duty:m_topic").Scan(&eventJSON); err != nil {
		t.Fatal(err)
	}
	var event IngressEvent
	if err := json.Unmarshal([]byte(eventJSON), &event); err != nil {
		t.Fatal(err)
	}
	if event.RootID != "root_a" || event.Thread != "ext:larkx:oc_duty#root_a" {
		t.Fatalf("protocol root/thread not preserved: root=%q thread=%q", event.RootID, event.Thread)
	}
}
