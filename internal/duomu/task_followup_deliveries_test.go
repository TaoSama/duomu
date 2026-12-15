package duomu

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func nudgeSend(t *testing.T, sp *Super, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	sp.s.superSend(w, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(body)))
	return w
}

func startNudgeTask(t *testing.T, sp *Super, path string) {
	t.Helper()
	if _, err := sp.updateTaskAt(TaskUpdate{Path: path, Action: "start"}, time.Now()); err != nil {
		t.Fatalf("start %s: %v", path, err)
	}
}

func followupDeliveries(sp *Super, path string) []taskFollowupDelivery {
	return sp.findFollowupDeliveriesLocked(sp.s.receiptMachines())[path]
}

func TestTaskNudgeSendValidationAndBinding(t *testing.T) {
	_, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, PaneID: "wA:p1"}
	startNudgeTask(t, sp, followupTestPath)

	if w := nudgeSend(t, sp, `{"to":"worker-1","text":"催一下","task":"tasks/../escape.md"}`); w.Code != 400 {
		t.Fatalf("bad task path = %d %s", w.Code, w.Body)
	}
	if w := nudgeSend(t, sp, `{"to":"worker-1","text":"催一下","task":"tasks/missing.md"}`); w.Code != 404 {
		t.Fatalf("missing task = %d %s", w.Code, w.Body)
	}
	closed := "tasks/done-closed.md"
	startNudgeTask(t, sp, closed)
	if _, err := sp.updateTaskAt(TaskUpdate{Path: closed, Action: "close", Detail: "finished"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if w := nudgeSend(t, sp, `{"to":"worker-1","text":"催一下","task":"`+closed+`"}`); w.Code != 404 {
		t.Fatalf("closed task = %d %s", w.Code, w.Body)
	}

	w := nudgeSend(t, sp, `{"to":"worker-1","text":"先看下失败的用例","task":"`+followupTestPath+`"}`)
	if w.Code != 202 {
		t.Fatalf("bound send = %d %s", w.Code, w.Body)
	}
	tr := sp.st.Triggers[len(sp.st.Triggers)-1]
	if tr.Ref != followupTestPath || tr.Receipt == nil || tr.Receipt.Target != "worker-1" {
		t.Fatalf("nudge trigger not bound to task: ref=%q receipt=%+v", tr.Ref, tr.Receipt)
	}
	got := followupDeliveries(sp, followupTestPath)
	if len(got) != 1 || got[0].Kind != taskFollowupDeliveryNudge {
		t.Fatalf("projection = %+v", got)
	}
	if got[0].TriggerID != tr.ID || got[0].Target != "worker-1" || got[0].Receipt.State != "queued" {
		t.Fatalf("unexpected projected nudge: %+v", got[0])
	}

	// A plain send without --task stays unbound and never reaches the panel.
	if w := nudgeSend(t, sp, `{"to":"worker-1","text":"普通 steer"}`); w.Code != 202 {
		t.Fatalf("plain send = %d %s", w.Code, w.Body)
	}
	if len(followupDeliveries(sp, followupTestPath)) != 1 {
		t.Fatal("plain send leaked into the follow-up projection")
	}
}

func TestTaskNudgeOnWorkerThreadTracksDeliveryWithoutChatEntry(t *testing.T) {
	_, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: "thread-worker-1", PaneID: "wA:p1"}
	startNudgeTask(t, sp, followupTestPath)

	entriesBefore := len(sp.st.Entries)
	w := nudgeSend(t, sp, `{"to":"worker-1","text":"看下日志再重试","task":"`+followupTestPath+`"}`)
	if w.Code != 202 {
		t.Fatalf("send = %d %s", w.Code, w.Body)
	}
	tr := sp.st.Triggers[len(sp.st.Triggers)-1]
	if tr.Receipt == nil || tr.Receipt.EntryID != "" {
		t.Fatalf("worker-thread nudge should carry an entry-less receipt: %+v", tr.Receipt)
	}
	if len(sp.st.Entries) != entriesBefore {
		t.Fatal("worker-thread nudge created a chat entry")
	}

	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	got := followupDeliveries(sp, followupTestPath)[0].Receipt
	if got.State != "in_session" || got.Confirmed == nil {
		t.Fatalf("nudge not confirmed in session: %+v", got)
	}
}

func TestTaskNudgeOfflineStaysOutOfBanner(t *testing.T) {
	_, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: "thread-worker-1", Machine: "macbook", PaneID: "wA:p1"}
	sp.s.herdr.remote["macbook"] = &Machine{ID: "macbook", Name: "MacBook"}
	startNudgeTask(t, sp, followupTestPath)

	if w := nudgeSend(t, sp, `{"to":"worker-1","text":"机器上线后先跑测试","task":"`+followupTestPath+`"}`); w.Code != 202 {
		t.Fatalf("send = %d %s", w.Code, w.Body)
	}
	if got := followupDeliveries(sp, followupTestPath)[0].Receipt.State; got != "offline" {
		t.Fatalf("state = %q, want offline", got)
	}
	if rows := sp.offlineReceiptsLocked(sp.s.receiptMachines()); len(rows) != 0 {
		t.Fatalf("entry-less nudge leaked into the offline banner: %+v", rows)
	}
}

func TestTaskFollowupReviewProjectsDelivery(t *testing.T) {
	_, sp, _ := simAgent(t)
	startNudgeTask(t, sp, followupTestPath)
	task := sp.st.TaskFollowups[followupTestPath]

	view := taskTick(sp, task.NextAt, nil)
	if view.Review == "" {
		t.Fatalf("tick did not schedule a review: %+v", view)
	}
	got := followupDeliveries(sp, followupTestPath)
	if len(got) != 1 {
		t.Fatalf("projection = %+v", got)
	}
	row := got[0]
	if row.Kind != taskFollowupDeliveryReview || row.Target != routerName || row.TriggerID != view.Review {
		t.Fatalf("review row = %+v", row)
	}
	if row.Receipt.State != "queued" {
		t.Fatalf("review receipt = %+v, want queued", row.Receipt)
	}
}

func TestTaskFollowupDeliveryRecordsTriggerMatchingBothBindingsTwice(t *testing.T) {
	_, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, PaneID: "wA:p1"}
	startNudgeTask(t, sp, followupTestPath)

	w := nudgeSend(t, sp, `{"to":"worker-1","text":"这条同时充当本轮核查","task":"`+followupTestPath+`"}`)
	if w.Code != 202 {
		t.Fatalf("send = %d %s", w.Code, w.Body)
	}
	tr := sp.st.Triggers[len(sp.st.Triggers)-1]

	// Simulate a flow where the same trigger is both the task's current review
	// event and a task-bound Router nudge. The two bindings must not collapse.
	task := *sp.st.TaskFollowups[followupTestPath]
	task.Review = tr.ID
	sp.st.TaskFollowups[followupTestPath] = &task

	got := followupDeliveries(sp, followupTestPath)
	if len(got) != 2 {
		t.Fatalf("expected review + nudge rows, got %+v", got)
	}
	kinds := map[string]bool{}
	for _, row := range got {
		if row.TriggerID != tr.ID {
			t.Fatalf("unexpected trigger %q in %+v", row.TriggerID, got)
		}
		kinds[row.Kind] = true
	}
	if !kinds[taskFollowupDeliveryReview] || !kinds[taskFollowupDeliveryNudge] {
		t.Fatalf("both bindings expected, got %+v", got)
	}
}

func TestTaskFollowupDeliveryOrderLimitAndClose(t *testing.T) {
	_, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, PaneID: "wA:p1"}
	startNudgeTask(t, sp, followupTestPath)

	const total = taskFollowupDeliveryLimit + 2
	var firstID string
	for i := range total {
		w := nudgeSend(t, sp, `{"to":"worker-1","text":"nudge `+strings.Repeat("x", i+1)+`","task":"`+followupTestPath+`"}`)
		if w.Code != 202 {
			t.Fatalf("send %d = %d %s", i, w.Code, w.Body)
		}
		if i == 0 {
			firstID = sp.st.Triggers[len(sp.st.Triggers)-1].ID
		}
	}
	views := followupDeliveries(sp, followupTestPath)
	if len(views) != taskFollowupDeliveryLimit {
		t.Fatalf("limit = %d, want %d", len(views), taskFollowupDeliveryLimit)
	}
	// Newest first: the first trigger must have been trimmed, the last one leads.
	lastID := sp.st.Triggers[len(sp.st.Triggers)-1].ID
	if views[0].TriggerID != lastID || views[len(views)-1].TriggerID == firstID {
		t.Fatalf("projection not newest-first: %+v", views)
	}

	if _, err := sp.updateTaskAt(TaskUpdate{Path: followupTestPath, Action: "close", Detail: "done"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(sp.findFollowupDeliveriesLocked(sp.s.receiptMachines())) != 0 {
		t.Fatal("closed task still projects follow-up deliveries")
	}
}

// TestTaskFollowupDeliveryProjectionRace keeps real superSend writes racing
// with the tasks memory handler's projection read. Run with -race; the
// projection must only touch shared state while holding sp.mu.
func TestTaskFollowupDeliveryProjectionRace(t *testing.T) {
	_, sp, _ := simAgent(t)
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, PaneID: "wA:p1"}
	startNudgeTask(t, sp, followupTestPath)

	const writers, readers, rounds = 3, 3, 40
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rounds {
				w := nudgeSend(t, sp, `{"to":"worker-1","text":"race nudge `+strings.Repeat("x", i%8+1)+`","task":"`+followupTestPath+`"}`)
				if w.Code != 202 {
					t.Errorf("send = %d %s", w.Code, w.Body)
					return
				}
			}
		}()
	}
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				w := httptest.NewRecorder()
				sp.s.superMemory(w, httptest.NewRequest("GET", "/api/super/memory?area=tasks", nil))
				if w.Code != 200 {
					t.Errorf("memory = %d %s", w.Code, w.Body)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Every committed nudge must be visible once the race settles.
	rows := followupDeliveries(sp, followupTestPath)
	if len(rows) != taskFollowupDeliveryLimit {
		t.Fatalf("projection after race = %d rows, want %d", len(rows), taskFollowupDeliveryLimit)
	}
}
