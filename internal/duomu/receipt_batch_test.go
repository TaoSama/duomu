package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func queueBatchReceipt(t *testing.T, sp *Super, pane string) *Trigger {
	t.Helper()
	const worker = "worker-1"
	sp.st.Workers[worker] = &Worker{Name: worker, Thread: mainThread, PaneID: pane, Machine: machineOf(pane)}
	rec := httptest.NewRecorder()
	sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"check the list"}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	return sp.st.Triggers[len(sp.st.Triggers)-1]
}

func failBatchReceipt(t *testing.T, sp *Super, tr *Trigger, pane string) {
	t.Helper()
	list := []*Trigger{tr}
	if !sp.beginDeliveryLocked("worker-1", pane, list, false) {
		t.Fatal("could not start delivery")
	}
	sp.finishDeliveryLocked("worker-1", list, false, "no evidence yet")
	if tr.Receipt.State != "unknown" {
		t.Fatalf("receipt did not enter late reconciliation: %+v", tr.Receipt)
	}
}

func TestUnknownReceiptBatchesPaneAndLogByEventID(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	const paneID = "wA:p1"
	live := map[string]liveAgent{"worker-1": {Pane: paneID, Kind: "claude"}}
	screen, logged, unrelated, later := queueBatchReceipt(t, sp, paneID), queueBatchReceipt(t, sp, paneID), queueBatchReceipt(t, sp, paneID), queueBatchReceipt(t, sp, paneID)
	for _, tr := range []*Trigger{screen, logged, unrelated} {
		failBatchReceipt(t, sp, tr, paneID)
	}

	pane.said = []string{"[collie]\n" + receiptProbe(screen.ID) + "screen", "[collie]\n#" + unrelated.ID + "0 · other"}
	pane.box = receiptProbe(unrelated.ID) + "draft"
	appendReceiptTestLog(t, pane.log, "assistant", "[collie]\n"+receiptProbe(unrelated.ID)+"quoted")
	appendReceiptTestLog(t, pane.log, "user", "[collie]\n"+receiptProbe(logged.ID)+"log")
	appendReceiptTestLog(t, pane.log, "user", "[collie]\n"+receiptProbe(later.ID)+"old log")

	now := time.Now()
	reads, lookups := f.count("pane.read"), f.count("agent.get")
	sp.reconcileUnknownReceipts(t.Context(), now, live)
	if got := f.count("pane.read") - reads; got != 1 {
		t.Fatalf("read the same pane %d times", got)
	}
	if got := f.count("agent.get") - lookups; got != 1 {
		t.Fatalf("looked up the same pane log %d times", got)
	}
	assertReconciledReceipt(t, sp, screen, "in_session")
	assertReconciledReceipt(t, sp, logged, "in_session")
	if unrelated.Receipt.State != "unknown" {
		t.Fatalf("a different event, agent reply or draft confirmed %s", unrelated.ID)
	}
	if sp.receiptEventMarks[unrelated.ID].Offset == 0 {
		t.Fatal("no cursor saved for a missing event")
	}

	// This receipt joins after the pane cursor has passed its input record.
	failBatchReceipt(t, sp, later, paneID)
	appendReceiptTestLog(t, pane.log, "user", "[collie]\n"+receiptProbe(unrelated.ID)+"late log")
	sp.reconcileUnknownReceipts(t.Context(), now.Add(receiptReconcileEvery), live)
	assertReconciledReceipt(t, sp, unrelated, "in_session")
	assertReconciledReceipt(t, sp, later, "in_session")
}

func TestUnknownReceiptBatchNodeCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name       string
		single     int
		old, exact bool
	}{
		{name: "batch", exact: true},
		{name: "per-event", single: 2, old: true, exact: true},
		{name: "raw-substring", single: 2, old: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			withLog(t, sp, pane)
			const paneID = "wA:p1@node"
			a, b := queueBatchReceipt(t, sp, paneID), queueBatchReceipt(t, sp, paneID)
			for _, tr := range []*Trigger{a, b} {
				failBatchReceipt(t, sp, tr, paneID)
				appendReceiptTestLog(t, pane.log, "user", "[collie]\n"+receiptProbe(tr.ID)+"log")
			}

			var batch, single int
			sp.s.herdr.attach(&Machine{ID: "node", Online: true, conn: &herdrConn{dial: f.dial}, client: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					q := r.URL.Query()
					if ids := q["event"]; len(ids) != 0 {
						batch++
						if !slices.Equal(ids, []string{a.ID, b.ID}) {
							t.Errorf("batched IDs = %v", ids)
						}
						if tc.old {
							q.Del("event")
							r.URL.RawQuery = q.Encode()
						}
					} else {
						single++
					}
					w := httptest.NewRecorder()
					if !tc.exact {
						writeJSON(w, 200, map[string]any{"size": 100, "found": true})
					} else {
						r.SetPathValue("id", "wA:p1")
						sp.s.paneLogged(w, r)
					}
					return w.Result(), nil
				}),
			}})

			live := map[string]liveAgent{"worker-1": {Pane: paneID, Kind: "claude"}}
			before := f.count("pane.read")
			sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
			if batch != 1 || single != tc.single || f.count("pane.read")-before != 1 {
				t.Fatalf("read calls: batch=%d single=%d pane=%d", batch, single, f.count("pane.read")-before)
			}
			for _, tr := range []*Trigger{a, b} {
				if tc.exact {
					assertReconciledReceipt(t, sp, tr, "in_session")
				} else if tr.Receipt.State != "unknown" {
					t.Fatalf("raw substring confirmed %s", tr.ID)
				}
			}
		})
	}
}

func TestReceiptBatchLogCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	const first = `{"type":"user","message":{"content":"brief\n#t1 · one"}}` + "\n"
	const second = `{"type":"queue-operation","operation":"enqueue","content":"brief\n#t2 · two"}` + "\n"
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{"t1", "t2"}
	write(path, first+second[:len(second)/2])
	one := logPromptEvents(path, ids, promptEventCursor{})
	if !slices.Equal(one.Found, []string{"t1"}) || one.Cursor.Offset != int64(len(first)) {
		t.Fatalf("initial cursor did not stop at the complete record: %+v", one)
	}
	write(path, first+second)
	two := logPromptEvents(path, ids, one.Cursor)
	if !slices.Equal(two.Found, []string{"t2"}) || two.Cursor.Offset != int64(len(first+second)) {
		t.Fatalf("cursor did not resume at the partial record: %+v", two)
	}

	write(path+".new", first+second+first)
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if got := logPromptEvents(path, ids, two.Cursor); !slices.Equal(got.Found, ids) {
		t.Fatalf("replacement log reused the old cursor: %+v", got)
	}
	write(path, first)
	if got := logPromptEvents(path, ids, two.Cursor); !slices.Equal(got.Found, []string{"t1"}) {
		t.Fatalf("truncated log reused the old cursor: %+v", got)
	}
}

func TestReceiptLogIgnoresUnmarkedClaudeCompaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	const log = `{"type":"user","message":{"content":"This session is being continued from a previous conversation that ran out of context.\n#t1 · quoted event"}}
{"type":"user","message":{"content":[{"type":"text","text":"This session is being continued from a previous conversation that ran out of context.\n#t2 · quoted event"}]}}
{"type":"user","message":{"content":"[collie]\n#t3 · real event"}}
`
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t1", "t2", "t3"} {
		if _, found, ok := logHas(path, "\n"+receiptProbe(id), 0); !ok || found != (id == "t3") {
			t.Errorf("single lookup %s = %t (log readable: %t)", id, found, ok)
		}
	}
	got := logPromptEvents(path, []string{"t1", "t2", "t3"}, promptEventCursor{})
	if !slices.Equal(got.Found, []string{"t3"}) || got.Cursor.Offset != int64(len(log)) {
		t.Fatalf("batch lookup = %+v", got)
	}
}

func TestPendingReceiptBatchesDistinctPayloadsOnOnePane(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	const paneID = "wA:p1"
	anchor := queueBatchReceipt(t, sp, paneID)
	samePayload := queueBatchReceipt(t, sp, paneID)
	independent := queueBatchReceipt(t, sp, paneID)
	missing := queueBatchReceipt(t, sp, paneID)
	batches := [][]*Trigger{{anchor, samePayload}, {independent}, {missing}}
	for _, batch := range batches {
		if !sp.beginDeliveryLocked("worker-1", paneID, batch, false) {
			t.Fatal("could not journal a payload")
		}
	}
	for _, batch := range batches {
		if !sp.deferDeliveryReadBackLocked("worker-1", batch, "no evidence yet", nil) {
			t.Fatal("could not defer a payload")
		}
	}
	appendReceiptTestLog(t, pane.log, "user", "[collie]\n"+receiptProbe(anchor.ID)+"first payload")
	appendReceiptTestLog(t, pane.log, "user", "[collie]\n"+receiptProbe(independent.ID)+"second payload")

	live := map[string]liveAgent{"worker-1": {Pane: paneID, Kind: "claude"}}
	reads, lookups := f.count("pane.read"), f.count("agent.get")
	deadline := missing.Deliveries["worker-1"].ReadBack.Until
	sp.reconcilePendingReceipts(t.Context(), deadline.Add(-time.Second), live, nil)
	if f.count("pane.read")-reads != 1 || f.count("agent.get")-lookups != 1 {
		t.Fatalf("read calls: pane=%d log lookup=%d", f.count("pane.read")-reads, f.count("agent.get")-lookups)
	}
	for _, tr := range []*Trigger{anchor, samePayload, independent} {
		assertReconciledReceipt(t, sp, tr, "in_session")
	}
	if got := sp.receiptViewLocked(missing, nil).State; got != "sending" {
		t.Fatalf("unmatched payload settled early: %s", got)
	}
	sp.reconcilePendingReceipts(t.Context(), deadline, live, nil)
	if got := sp.receiptViewLocked(missing, nil).State; got != "unknown" {
		t.Fatalf("unmatched payload did not expire: %s", got)
	}
}
