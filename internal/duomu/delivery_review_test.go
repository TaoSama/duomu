package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkerSendReroutesAfterExit(t *testing.T) {
	f, sp, _ := simAgent(t)
	routerPane := f.add("router", "Collie", routerName, "claude", sp.routerDir())
	f.panes[routerPane].sim = true
	sp.st.Workers["exited"] = &Worker{Name: "exited", Thread: mainThread, Status: "idle", CreatedAt: time.Now().Add(-time.Hour)}
	w := httptest.NewRecorder()
	sp.s.superSend(w, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"exited","text":"补测试"}`)))
	if w.Code != 202 {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	e := sp.st.Entries[0]
	tr := sp.st.trigger(e.TriggerID)
	sp.tick(context.Background())
	if tr.Status != "queued" || len(tr.Targets) != 1 || tr.Targets[0] != routerName ||
		tr.Receipt.State != "failed" || !tr.Receipt.RoutedBack || sp.receiptViewLocked(tr, sp.s.receiptMachines()).Retry {
		t.Fatalf("missing Router fallback or original worker receipt: %+v %+v", tr, tr.Receipt)
	}
	w = httptest.NewRecorder()
	sp.s.superReceiptAction(w, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(fmt.Sprintf(`{"action":"delete","ids":[%q]}`, e.ID))))
	if w.Code != 200 || tr.Status != "queued" {
		t.Fatalf("deleting the failed receipt cancelled the fallback: %d %s, %s", w.Code, w.Body, tr.Status)
	}
	sp.deliver(context.Background(), routerName, []*Trigger{tr})
	got := f.panes[routerPane].said
	if strings.Count(strings.Join(got, "\n"), "#"+tr.ID+" · ") != 1 ||
		!strings.Contains(strings.Join(got, "\n"), "补测试") ||
		tr.Status != "delivered" || tr.Receipt.State != "removed" {
		t.Fatalf("Router got %q, trigger %s, receipt %+v", got, tr.Status, tr.Receipt)
	}
}

func TestSuperSayClientIDSurvivesLostResponse(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	post := func(reportReplay bool) string {
		w := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/api/super/say", strings.NewReader(fmt.Sprintf(`{"text":"看下会话","client_id":"browser-send-1","report_replay":%t}`, reportReplay)))
		sp.s.superSay(w, request)
		if w.Code != 200 {
			t.Fatalf("say: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	first := post(false)
	if got := post(false); got != first {
		t.Fatalf("unmarked replay: %q, want %q", got, first)
	}
	replay := strings.Replace(first, `,"text"`, `,"replayed":true,"text"`, 1) // the same answer, marked
	if got := post(true); got != replay || replay == first {
		t.Fatalf("replay: %q, want %q", got, replay)
	}
	sp.st.Entries, sp.st.Triggers = nil, nil // the first request is no longer in memory
	if got := post(true); got != replay || len(sp.st.Entries) != 0 || len(sp.st.Triggers) != 0 {
		t.Fatalf("database-only replay appended another message: %q", got)
	}
	var entries, triggers int
	if err := sp.db.QueryRow("SELECT (SELECT count(*) FROM entries), (SELECT count(*) FROM triggers)").Scan(&entries, &triggers); err != nil || entries != 1 || triggers != 1 {
		t.Fatalf("entries=%d triggers=%d error=%v", entries, triggers, err)
	}
}

func TestVisibleReceiptRetainedAfterHistoryTrim(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	e, tr, err := sp.sayLocked("保留回执", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tr.Status = "delivered"
	for range keepTriggers + 1 {
		sp.Ingest("system", mainThread, routerName, "background", "", routerName, "").Status = "delivered"
	}
	sp.flush()
	check := func() {
		t.Helper()
		row := sp.receiptEntriesLocked([]*Entry{e}, sp.s.receiptMachines(), nil)[0]
		if row.Receipt == nil || row.Receipt.State != "delivered" {
			t.Fatalf("visible receipt lost after trim: %+v", row)
		}
	}
	check()
	sp.st, err = loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	check()
}

func TestInterruptedLaunchResumesExistingWorker(t *testing.T) {
	f, sp, pane := simAgent(t)
	delete(f.panes, "wA:p1")
	now := time.Now()
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "starting", CreatedAt: now}
	sp.st.Workers[w.Name] = w
	tr := sp.Ingest("system", mainThread, routerName, "恢复这条任务", "", w.Name, w.Name)
	tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
	sp.recoverReceiptLaunches()
	if w.Ended || w.Status != "starting" || tr.Status != "queued" || tr.Receipt.State != "launching" {
		t.Fatalf("startup recovery dropped starting/launching before reconciliation: %+v %+v", w, tr)
	}
	sp.tick(t.Context())
	sp.waitStartingRecovery(t.Context())
	if w.Ended || tr.Status != "queued" {
		t.Fatalf("first list without an agent retired an interrupted launch: %+v %+v", w, tr)
	}
	f.mu.Lock()
	f.panes["wA:p1"] = pane
	f.mu.Unlock()
	sp.mu.Lock()
	sp.startingRecovery.retryAt = time.Time{}
	sp.mu.Unlock()
	sp.tick(t.Context())
	sp.waitStartingRecovery(t.Context())
	sp.tick(t.Context())
	if w.Ended || w.PaneID != "wA:p1" || tr.Receipt.State == "launching" || len(pane.said) != 1 || !strings.Contains(pane.said[0], tr.Text) {
		t.Fatalf("existing worker did not receive its task: %+v, receipt=%+v, %q", w, tr.Receipt, pane.said)
	}
}

func TestFailedLaunchCannotBeRetriedFromReceipt(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	w := &Worker{Name: "failed", Ended: true, Status: "failed"}
	sp.st.Workers[w.Name] = w
	e := sp.addEntryLocked("event", mainThread, "派出 failed", w.Name, "spawn")
	tr := sp.Ingest("system", mainThread, routerName, "initial task", "", w.Name, w.Name)
	trackReceipt(e, tr, w.Name, "")
	sp.failReceiptsLocked([]*Trigger{tr}, "启动失败", "")
	row := sp.receiptEntriesLocked([]*Entry{e}, sp.s.receiptMachines(), nil)[0]
	if row.Receipt.State != "failed" || row.Receipt.Retry {
		t.Fatalf("launch failure can be retried while Router owns recovery: %+v", row.Receipt)
	}
	rec := httptest.NewRecorder()
	sp.s.superReceiptAction(rec, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(fmt.Sprintf(`{"action":"retry","ids":[%q]}`, e.ID))))
	if rec.Code != 409 {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
}

func TestReceiptAndOrdinaryDeliveriesKeepTheirOwnRetryPolicy(t *testing.T) {
	f, sp, pane := simAgent(t)
	plain := sp.Ingest("system", mainThread, routerName, "普通事件", "", "worker-1", "")
	tracked := sp.Ingest("router", mainThread, routerName, "带回执的后续", "", "worker-1", "")
	tracked.Receipt = &deliveryReceipt{Target: "worker-1"}
	pane.dropPrompts = 1
	sp.deliver(context.Background(), "worker-1", []*Trigger{plain, tracked})
	if plain.Status != "delivered" || tracked.Status != "queued" || f.count("pane.send_text") != 1 {
		t.Fatalf("ordinary trigger lost its retry or pulled a tracked trigger into it: %s %s", plain.Status, tracked.Status)
	}
	pane.status = "idle"
	pane.dropPrompts = 1
	sp.deliver(context.Background(), "worker-1", []*Trigger{tracked})
	expireTestReceipt(t, sp, tracked, "worker-1")
	if tracked.Receipt.State != "unknown" || f.count("pane.send_text") != 1 {
		t.Fatalf("ambiguous tracked delivery was retried: %+v", tracked.Receipt)
	}
}

func TestHistoricalReceiptLookupAfterTriggerLeavesMemory(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	e, tr, err := sp.sayLocked("老消息", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tr.Status = "delivered"
	sp.flush()
	sp.st.Triggers = nil
	w := httptest.NewRecorder()
	sp.s.superEarlier(w, httptest.NewRequest("GET", "/api/super/earlier?before=e10", nil))
	var page struct{ Entries []*Entry }
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Entries) != 1 ||
		page.Entries[0].ID != e.ID || page.Entries[0].Receipt == nil || page.Entries[0].Receipt.State != "delivered" {
		t.Fatalf("history: %s (%v)", w.Body, err)
	}
}

func TestTickSendsHumanChatDespiteEarlierEvents(t *testing.T) {
	for _, status := range []string{"idle", "working"} {
		t.Run(status, func(t *testing.T) {
			f, sp, _ := simAgent(t)
			paneID := f.add("router", "Collie", routerName, "claude", sp.routerDir())
			pane := f.panes[paneID]
			pane.sim, pane.quiet, pane.status = true, true, status
			for range maxDeliveryBatch {
				sp.Ingest("system", mainThread, routerName, "后台事件", "", routerName, "")
			}
			draft := sp.Ingest(inboxDraftSource, mainThread, "you", "起草回复", "", routerName, "")
			_, first, err := sp.sayLocked("先看订单", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.Ingest("system", mainThread, routerName, "中间的后台事件", "", routerName, "")
			_, second, err := sp.sayLocked("再看结算", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.tick(context.Background())
			if first.Status != "delivered" || second.Status != "delivered" || draft.Status != "queued" ||
				len(pane.said) != 1 || !strings.Contains(pane.said[0], "先看订单") ||
				!strings.Contains(pane.said[0], "再看结算") ||
				strings.Index(pane.said[0], "先看订单") >= strings.Index(pane.said[0], "再看结算") {
				t.Fatalf("human chat did not arrive in order in this tick: %s, %s, draft %s, prompts %q",
					first.Status, second.Status, draft.Status, pane.said)
			}
		})
	}
}
