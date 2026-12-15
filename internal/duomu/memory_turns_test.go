package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// deliverChatBatch drives the real sayLocked -> deliveryBatch -> beginDeliveryLocked ->
// finishDeliveryLocked lifecycle so t.Deliveries[routerName] is cleared and only the
// persisted deliveryReceipt survives.
func deliverChatBatch(t *testing.T, sp *Super, pane string, texts []string, failure string) []*Entry {
	t.Helper()
	var entries []*Entry
	var triggers []*Trigger
	sp.mu.Lock()
	for _, txt := range texts {
		e, tr, err := sp.sayLocked(txt, "", "", "")
		if err != nil {
			sp.mu.Unlock()
			t.Fatalf("sayLocked(%q): %v", txt, err)
		}
		entries = append(entries, e)
		triggers = append(triggers, tr)
	}
	batch, _ := deliveryBatch(triggers, routerName)
	if len(batch) != len(triggers) {
		sp.mu.Unlock()
		t.Fatalf("deliveryBatch returned %d of %d triggers", len(batch), len(triggers))
	}
	if !sp.beginDeliveryLocked(routerName, pane, batch, false) {
		sp.mu.Unlock()
		t.Fatalf("beginDeliveryLocked failed for %d triggers", len(batch))
	}
	sp.finishDeliveryLocked(routerName, batch, false, failure)
	for _, tr := range batch {
		if _, stillPresent := tr.Deliveries[routerName]; stillPresent {
			sp.mu.Unlock()
			t.Fatalf("expected finishDeliveryLocked to clear Deliveries[%q]", routerName)
		}
	}
	sp.mu.Unlock()
	return entries
}

func TestWriteMessagesRealFinishDeliveryBatchAndSeparateBatches(t *testing.T) {
	t.Run("same_batch_explicit_re_counts_as_one_turn", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))
		batchEntries := deliverChatBatch(t, sp, "pane-1", []string{"同批A", "同批B"}, "")
		if _, warn := sp.Reply(mainThread, "合并答复AB", batchEntries[0].ID, nil); warn != "" {
			t.Fatalf("Reply warn: %s", warn)
		}

		sp.mu.Lock()
		snap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		turns, err := collectConversationTurns(snap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) != 1 || len(turns[0].Users) != 2 || turns[0].Collie == nil {
			t.Fatalf("expected 1 turn [A,B -> reply], got %d turns: %+v", len(turns), turns)
		}
	})

	t.Run("eleven_bubble_real_batch_preserves_nine_earlier_turns", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))
		for turn := 1; turn <= 9; turn++ {
			es := deliverChatBatch(t, sp, "pane-1", []string{fmt.Sprintf("早期提问-%02d", turn)}, "")
			sp.Reply(mainThread, fmt.Sprintf("早期回复-%02d", turn), es[0].ID, nil)
		}
		texts := make([]string, 11)
		for i := range texts {
			texts[i] = fmt.Sprintf("批内消息-%02d", i+1)
		}
		batchEntries := deliverChatBatch(t, sp, "pane-1", texts, "")
		sp.Reply(mainThread, "合并处理全部11条", batchEntries[1].ID, nil)

		sp.ensureMemory()
		raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}
		got := string(raw)
		for turn := 1; turn <= 9; turn++ {
			for _, want := range []string{fmt.Sprintf("早期提问-%02d", turn), fmt.Sprintf("早期回复-%02d", turn)} {
				if !strings.Contains(got, want) {
					t.Fatalf("earlier turn %d evicted after real finishDeliveryLocked (%q missing):\n%s", turn, want, got)
				}
			}
		}
		// Keeps explicitly referenced bubble #2 and newest bubble #11, capping the 11-bubble batch to 2 displayed bubbles.
		for _, want := range []string{"批内消息-02", "批内消息-11", "合并处理全部11条"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in messages.md:\n%s", want, got)
			}
		}
		if strings.Contains(got, "批内消息-05") {
			t.Fatalf("expected extra batch bubbles beyond display cap to be omitted:\n%s", got)
		}
	})

	t.Run("two_separate_real_batches_stay_separate_on_unquoted_reply", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))
		deliverChatBatch(t, sp, "pane-1", []string{"第一批A"}, "")
		time.Sleep(time.Millisecond)
		deliverChatBatch(t, sp, "pane-1", []string{"第二批B"}, "")
		sp.Reply(mainThread, "无引用答复", "", nil)

		sp.mu.Lock()
		snap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		turns, err := collectConversationTurns(snap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) != 2 {
			t.Fatalf("expected 2 separate turns ([A], [B->reply]), got %d: %+v", len(turns), turns)
		}
		if turns[0].Collie != nil || len(turns[0].Users) != 1 || turns[0].Users[0].Text != "第一批A" {
			t.Fatalf("turn 0 should keep batch 1 standalone, got %+v", turns[0])
		}
		if turns[1].Collie == nil || len(turns[1].Users) != 1 || turns[1].Users[0].Text != "第二批B" {
			t.Fatalf("turn 1 should pair only batch 2 with reply, got %+v", turns[1])
		}
	})

	t.Run("unknown_receipt_never_merges_with_delivered_batch", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))
		deliverChatBatch(t, sp, "pane-1", []string{"已送达A"}, "")
		time.Sleep(time.Millisecond)
		deliverChatBatch(t, sp, "pane-1", []string{"未知状态B"}, "confirm timeout")
		sp.Reply(mainThread, "答复已送达的A", "", nil)

		sp.mu.Lock()
		snap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		turns, err := collectConversationTurns(snap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) != 2 {
			t.Fatalf("expected 2 turns ([A->reply], [B]), got %d: %+v", len(turns), turns)
		}
		if turns[0].Collie == nil || len(turns[0].Users) != 1 || turns[0].Users[0].Text != "已送达A" {
			t.Fatalf("turn 0 should pair delivered A with reply, got %+v", turns[0])
		}
		if turns[1].Collie != nil || len(turns[1].Users) != 1 || turns[1].Users[0].Text != "未知状态B" {
			t.Fatalf("turn 1 should keep unknown-receipt B separate, got %+v", turns[1])
		}
	})
}

func TestWriteMessagesPairingRespectsQuoteDeliveryAndThread(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	eA := &Entry{ID: "e1", Role: "user", Thread: mainThread, Text: "问题A", At: base, TriggerID: "t1"}
	eB := &Entry{ID: "e2", Role: "user", Thread: mainThread, Text: "问题B-排队中", At: base.Add(time.Minute), TriggerID: "t2"}
	eReplyA := &Entry{
		ID:     "e3",
		Role:   "collie",
		Thread: mainThread,
		Text:   "针对A的回答",
		At:     base.Add(2 * time.Minute),
		Re:     &Quote{Entry: "e1", Who: "你", Text: "问题A"},
	}
	eWorkerSide := &Entry{
		ID:     "e4",
		Role:   "collie",
		Thread: "t-worker",
		Text:   "构建任务已完成",
		At:     base.Add(3 * time.Minute),
		Re:     &Quote{Worker: "build-w", Who: "build-w", Text: "跑构建"},
	}
	eMainC := &Entry{ID: "e5", Role: "user", Thread: mainThread, Text: "主聊天问题C", At: base.Add(4 * time.Minute)}
	eSideCrossQuote := &Entry{
		ID:     "e6",
		Role:   "collie",
		Thread: "t-side",
		Text:   "侧线程跨线程引用C",
		At:     base.Add(5 * time.Minute),
		Re:     &Quote{Entry: "e5", Who: "你", Text: "主聊天问题C"},
	}
	eSideUnquoted := &Entry{ID: "e7", Role: "collie", Thread: "t-side", Text: "侧线程独立通知", At: base.Add(6 * time.Minute)}
	eTimer := &Entry{
		ID:     "e8",
		Role:   "collie",
		Thread: mainThread,
		Text:   "晨报定时触发",
		At:     base.Add(7 * time.Minute),
		Re:     &Quote{Who: "定时", Text: "每日晨报"},
	}
	sp.st.Entries = []*Entry{eA, eB, eReplyA, eWorkerSide, eMainC, eSideCrossQuote, eSideUnquoted, eTimer}
	startedA := base.Add(10 * time.Second)
	sp.st.Triggers = []*Trigger{
		{
			ID: "t1", Source: "chat", Thread: mainThread, Status: "delivered", Ref: "e1",
			Receipt: &deliveryReceipt{EntryID: "e1", Target: routerName, State: "delivered", PaneID: "p1", Started: &startedA},
		},
		{ID: "t2", Source: "chat", Thread: mainThread, Status: "queued", Ref: "e2"},
	}
	snap := sp.snapshotForMessagesLocked()
	sp.mu.Unlock()

	turns, err := collectConversationTurns(snap, recentMessages)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 7 {
		t.Fatalf("expected 7 distinct turns, got %d: %+v", len(turns), turns)
	}
	if turns[0].Collie == nil || turns[0].Collie.ID != "e3" || len(turns[0].Users) != 1 || turns[0].Users[0].ID != "e1" {
		t.Fatalf("turn 0 should pair e1->e3 only, got %+v", turns[0])
	}
	if turns[1].Collie != nil || len(turns[1].Users) != 1 || turns[1].Users[0].ID != "e2" {
		t.Fatalf("turn 1 should keep queued e2 standalone, got %+v", turns[1])
	}
	if turns[2].Collie == nil || turns[2].Collie.ID != "e4" || len(turns[2].Users) != 0 {
		t.Fatalf("turn 2 worker reply should not absorb human entries, got %+v", turns[2])
	}
	if turns[3].Collie != nil || len(turns[3].Users) != 1 || turns[3].Users[0].ID != "e5" {
		t.Fatalf("turn 3 main-chat e5 must remain standalone despite cross-thread quote, got %+v", turns[3])
	}
	if turns[4].Collie == nil || turns[4].Collie.ID != "e6" || len(turns[4].Users) != 0 {
		t.Fatalf("turn 4 side-thread reply with cross-thread quote must NOT absorb main-chat e5, got %+v", turns[4])
	}
	if turns[5].Collie == nil || turns[5].Collie.ID != "e7" || len(turns[5].Users) != 0 {
		t.Fatalf("turn 5 unquoted side-thread reply should stay standalone, got %+v", turns[5])
	}
	if turns[6].Collie == nil || turns[6].Collie.ID != "e8" || len(turns[6].Users) != 0 {
		t.Fatalf("turn 6 timer reply should stay standalone, got %+v", turns[6])
	}

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	iA, iReplyA, iB := strings.Index(got, "问题A"), strings.Index(got, "针对A的回答"), strings.Index(got, "问题B-排队中")
	if !(iA >= 0 && iReplyA > iA && iB > iReplyA) {
		t.Fatalf("expected A -> replyA -> pending B order:\n%s", got)
	}
	if !strings.Contains(got, "[Collie] [t-worker] [worker: build-w] 构建任务已完成") {
		t.Fatalf("expected worker source marker in messages.md:\n%s", got)
	}
	if !strings.Contains(got, "[Collie] [chat:main] [timer] 晨报定时触发") {
		t.Fatalf("expected timer source marker in messages.md:\n%s", got)
	}
}
