package duomu

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReceiptReadBackAndManualResend(t *testing.T) {
	f, sp, pane := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, PaneID: "wA:p1"}
	w := httptest.NewRecorder()
	sp.s.superSend(w, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"核对索引"}`)))
	if w.Code != 202 || len(sp.st.Entries) != 1 {
		t.Fatalf("send: %d %s, entries %v", w.Code, w.Body, sp.st.Entries)
	}
	e := sp.st.Entries[0]
	first := sp.st.trigger(e.TriggerID)
	pane.dropPrompts = 1
	sp.deliver(context.Background(), "worker-1", []*Trigger{first})
	expireTestReceipt(t, sp, first, "worker-1")
	if first.Status != "failed" || first.Receipt.State != "unknown" || first.Receipt.Confirmed != nil ||
		f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
		t.Fatalf("ambiguous prompt was retried or shown as received: %+v", first.Receipt)
	}
	action := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		sp.s.superReceiptAction(w, httptest.NewRequest("POST", "/api/super/receipts",
			strings.NewReader(`{"action":"resend","ids":["`+e.ID+`"]}`)))
		return w
	}
	if w := action(); w.Code != 200 {
		t.Fatalf("resend: %d %s", w.Code, w.Body)
	}
	if w := action(); w.Code != 409 {
		t.Fatalf("stale resend: %d %s", w.Code, w.Body)
	}
	row := sp.st.Entries[0]
	latest := sp.st.trigger(row.TriggerID)
	if row.ID != e.ID || latest.ID == first.ID || latest.Text != first.Text {
		t.Fatalf("retry should keep its row and allocate a fresh trigger: %+v, %+v", row, latest)
	}
	sp.deliver(context.Background(), "worker-1", []*Trigger{latest})
	if r := latest.Receipt; r.State != "in_session" || r.Confirmed == nil || r.Submitted == nil || r.Started == nil {
		t.Fatalf("missing observed milestones: %+v", r)
	}
	saved, err := triggerByID(sp.db, latest.ID)
	if err != nil || saved == nil || saved.Receipt.State != "in_session" {
		t.Fatalf("receipt was not durable: %+v %v", saved, err)
	}
}

func TestReceiptOfflineCancelDoesNotClaimOrDeliver(t *testing.T) {
	f, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, Machine: "macbook"}
	sp.s.herdr.remote["macbook"] = &Machine{ID: "macbook", Name: "MacBook"}
	for _, text := range []string{"补升级指南", "跑单测"} {
		w := httptest.NewRecorder()
		sp.s.superSend(w, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"`+text+`"}`)))
		if w.Code != 202 {
			t.Fatalf("queue: %d %s", w.Code, w.Body)
		}
	}
	rows := sp.offlineReceiptsLocked(sp.s.receiptMachines())
	if len(rows) != 2 || rows[0].Reason != "MacBook 离线" || rows[1].State != "offline" {
		t.Fatalf("offline queue: %+v", rows)
	}
	w := httptest.NewRecorder()
	sp.s.superReceiptAction(w, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(`{"action":"cancel","ids":["`+rows[0].EntryID+`","`+rows[1].EntryID+`"]}`)))
	if w.Code != 200 || len(sp.offlineReceiptsLocked(sp.s.receiptMachines())) != 0 {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	// Simulate a tick that copied the batch before the cancellation.
	sp.deliver(context.Background(), "worker-1", sp.st.Triggers)
	if f.count("agent.prompt") != 0 {
		t.Fatal("a stale batch sent cancelled messages")
	}
	for _, item := range sp.st.Triggers {
		tr, err := triggerByID(sp.db, item.ID)
		if err != nil || tr.Status != "ignored" || tr.Receipt.State != "removed" {
			t.Fatalf("cancel was not durable: %+v %v", tr, err)
		}
	}
}

func TestLegacyChatReceiptUsesItsOwnTrigger(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	e, tr, err := sp.sayLocked("check", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	e.TriggerID = ""
	tr.Receipt, tr.Status = nil, "delivered"
	entries := sp.receiptEntriesLocked([]*Entry{e}, sp.s.receiptMachines(), nil)
	raw, err := json.Marshal(entries[0])
	if err != nil || entries[0].Receipt == nil || entries[0].Receipt.State != "delivered" ||
		strings.Contains(string(raw), "confirmed") {
		t.Fatalf("legacy state overclaims evidence or is missing: %s %v", raw, err)
	}
	e2 := &Entry{ID: "e1234", Role: "user", At: time.Now()}
	if got := sp.receiptEntriesLocked([]*Entry{e2}, sp.s.receiptMachines(), nil)[0]; got.Receipt != nil {
		t.Fatalf("invented a receipt: %+v", got.Receipt)
	}
}

func TestSpawnReceiptTracksTheInitialBrief(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w, started, err := sp.Spawn(SpawnSpec{Kind: "claude", Name: "receipt-worker", Cwd: sp.dir, Task: "检查列表", Thread: mainThread})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	row := sp.st.Entries[0]
	tr := sp.st.trigger(row.TriggerID)
	if row.Tone != "spawn" || tr.Receipt.State != "" || !strings.Contains(tr.Text, "检查列表") {
		t.Fatalf("initial brief is missing: %+v %+v", row, tr)
	}
	saved, err := loadState(sp.db)
	if err != nil || saved.trigger(tr.ID).Receipt.State != "" || saved.Workers[w.Name].PaneID != w.PaneID {
		t.Fatalf("start result should be durable before ACK: %+v %v", saved, err)
	}
	f.mu.Lock()
	f.panes[w.PaneID].sim = true
	f.mu.Unlock()
	sp.deliver(context.Background(), w.Name, []*Trigger{tr})
	if tr.Receipt.State != "in_session" {
		t.Fatalf("initial brief was not read back: %+v", tr.Receipt)
	}
}

func TestDeleteReceiptRemovesUnreadAndSearchHit(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	e, tr, err := sp.sayLocked("只用于删除测试", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.failReceiptsLocked([]*Trigger{tr}, "发送失败", "")
	sp.rememberReceiptLocked(tr)
	w := httptest.NewRecorder()
	sp.s.superReceiptAction(w, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(`{"action":"delete","ids":["`+e.ID+`"]}`)))
	searchRes, searchErr := sp.Search(mainThread, e.Text, 1)
	if searchErr != nil {
		t.Fatalf("search after receipt delete: %v", searchErr)
	}
	if w.Code != 200 || sp.mainRead.Unread != 0 || searchRes.Total != 0 {
		t.Fatalf("delete: %d %s, unread=%d", w.Code, w.Body, sp.mainRead.Unread)
	}
	if late := sp.lateReceiptViewsLocked(time.Now(), nil); len(late) != 0 || len(sp.lateReceipts) != 0 {
		t.Fatal("deleted receipt remained in the late-update cache")
	}
	reloaded, err := loadState(sp.db)
	if err != nil || !reloaded.Entries[0].Removed {
		t.Fatalf("deletion was not durable: %+v %v", reloaded, err)
	}
}

func TestLocalIgnoredChatDecisionOmitsSyntheticReceipt(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	ignoredEntry := &Entry{ID: "e-local-ignore", Thread: mainThread, Role: "user", Text: "跳过", TriggerID: "t-local-ignore"}
	ignoredTrigger := &Trigger{ID: "t-local-ignore", Source: "chat", Action: "ignore", Status: "ignored", Ref: ignoredEntry.ID}
	sp.st.Entries = append(sp.st.Entries, ignoredEntry)
	sp.st.Triggers = append(sp.st.Triggers, ignoredTrigger)

	failedEntry, failedTrigger, err := sp.sayLocked("真实投递失败消息", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.failReceiptsLocked([]*Trigger{failedTrigger}, "目标电脑离线", "")

	rows := sp.receiptEntriesLocked([]*Entry{ignoredEntry, failedEntry}, nil, nil)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0].Receipt != nil {
		t.Fatalf("local ignored chat decision should omit synthetic receipt, got %+v", rows[0].Receipt)
	}
	if rows[1].Receipt == nil || rows[1].Receipt.State != "failed" || rows[1].Receipt.Reason != "目标电脑离线" {
		t.Fatalf("real failed delivery must keep failure receipt, got %+v", rows[1].Receipt)
	}
}
