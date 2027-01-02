package duomu

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func assertThreadDeleteConflict(t *testing.T, db *sql.DB, call func(string, string, any) *httptest.ResponseRecorder, triggerThreads ...string) {
	t.Helper()
	rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: triggerThreads})
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete %v = %d, want conflict: %s", triggerThreads, rec.Code, rec.Body)
	}
	counts, err := threadTriggerCounts(db, triggerThreads)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range triggerThreads {
		if counts[id] != 1 {
			t.Fatalf("delete %v changed %s: got %d events, want 1", triggerThreads, id, counts[id])
		}
	}
}

func TestDeleteThreadsPreservesActiveExternalSubscription(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	const candidate = "test:safe"
	const external = "ext:fixture:room#topic"
	const internal = "test:subscribed"
	sp.Ingest("system", candidate, "", "unrelated thread", "", "", "")
	sp.Ingest("system", external, "", "external event", "", "", "")
	sp.Ingest("system", internal, "", "internal event", "", "", "")
	worker := &Worker{Name: "subscriber", Thread: mainThread, Status: "idle"}
	sp.st.Workers[worker.Name] = worker
	thread := sp.st.Threads[external]
	thread.Subscribers = []string{worker.Name, "absent-subscriber"}
	sp.st.Threads[internal].Subscribers = []string{worker.Name}

	assertThreadDeleteConflict(t, db, call, candidate, external)
	assertThreadDeleteConflict(t, db, call, candidate, internal)
	if !slices.Equal(thread.Subscribers, []string{worker.Name, "absent-subscriber"}) ||
		!sp.workerOnExternalLocked(worker, true) || !sp.workerOnExternalLocked(worker, false) {
		t.Fatalf("routing or external isolation changed, subscribers = %v", thread.Subscribers)
	}

	worker.Ended = true
	for _, flag := range []*bool{&worker.launching, &worker.stopping, &worker.resumeSending, &worker.BotAgentRetiring} {
		*flag = true
		assertThreadDeleteConflict(t, db, call, candidate, external)
		*flag = false
	}
	rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{candidate, external, internal}})
	if rec.Code != http.StatusOK || sp.st.Threads[external] != nil || sp.st.Threads[internal] != nil ||
		sp.st.Workers[worker.Name] != worker {
		t.Fatalf("ended and absent subscribers should allow deletion without removing the other thread's worker: %d %s", rec.Code, rec.Body)
	}
}

func TestDeleteThreadsProtectsWorkerTriggerReferencesOutsideWorkingSet(t *testing.T) {
	cases := []struct {
		name, thread, status string
		reference            func(*Worker, string)
	}{
		{"failed draft", "draft:fixture", "failed", func(w *Worker, id string) { w.DraftTrigger = id }},
		{"Lark request", "ext:larkx:fixture", "delivered", func(w *Worker, id string) { w.LarkRequestTrigger = id }},
		{"conversation request", "ext:larkx:fixture#topic", "delivered", func(w *Worker, id string) { w.ConvTrigger = id }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			const candidate = "test:safe"
			sp.Ingest("system", candidate, "", "unrelated thread", "", "", "")
			event := sp.Ingest("system", tc.thread, "", "referenced event", "", "", "")
			event.Status = tc.status
			worker := &Worker{Name: "other-worker", Thread: "ext:fixture:worker-home", Status: "idle"}
			tc.reference(worker, event.ID)
			sp.st.Workers[worker.Name] = worker
			sp.flush()
			sp.st.Triggers = slices.DeleteFunc(sp.st.Triggers, func(item *Trigger) bool { return item == event })
			if sp.st.trigger(event.ID) != nil {
				t.Fatal("fixture event should be present only in SQLite")
			}

			assertThreadDeleteConflict(t, db, call, candidate, tc.thread)
			worker.Ended = true
			rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{candidate, tc.thread}})
			if rec.Code != http.StatusOK || sp.st.Workers[worker.Name] != worker {
				t.Fatalf("ended worker should no longer block deletion: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestDeleteThreadsProtectsRouterOriginalLarkRequest(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		name := "delivered report"
		if rejected {
			name = "rejected report"
		}
		t.Run(name, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			const candidate = "test:safe"
			const originalThread = "ext:larkx:fixture#topic"
			sp.Ingest("system", candidate, "", "unrelated thread", "", "", "")
			original := sp.Ingest("system", originalThread, "", "original request", "", "", "")
			report := sp.Ingest("worker", mainThread, "", "worker report", "", "", "")
			original.Status, report.Status = "delivered", "delivered"
			report.LarkRequestTrigger = original.ID
			sp.routerTurn = &routerTurn{Triggers: []string{report.ID}}
			if rejected {
				report.Status = "queued"
				sp.routerTurn.Triggers = nil
				sp.routerTurn.Rejected = []string{report.ID}
			}
			sp.flush()
			sp.st.Triggers = slices.DeleteFunc(sp.st.Triggers, func(item *Trigger) bool {
				return item == original || item == report
			})

			assertThreadDeleteConflict(t, db, call, candidate, originalThread)
			sp.routerTurn = nil
			rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{candidate, originalThread}})
			if rec.Code != http.StatusOK {
				t.Fatalf("settled turn should allow deletion: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestDeleteThreadsProtectsQueuedWorkerReportAnchor(t *testing.T) {
	for _, removeReport := range []bool{false, true} {
		name, reportThread := "report resolved", mainThread
		if removeReport {
			name, reportThread = "report removed in same batch", "test:worker-report"
		}
		t.Run(name, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			const candidate = "test:safe"
			const originalThread = "ext:larkx:fixture#topic"
			sp.Ingest("system", candidate, "", "unrelated event", "", "", "")
			original := sp.Ingest(larkSource, originalThread, "", "original request", "", "", "")
			original.Status = "delivered"
			worker := &Worker{Name: "ended", Thread: reportThread, LarkRequestTrigger: original.ID, Ended: true}
			sp.st.Workers[worker.Name] = worker
			report := sp.Ingest("worker", reportThread, worker.Name, "worker report", "", routerName, "")
			report.LarkRequestTrigger = original.ID
			if report.Status != "queued" || sp.routerTurn != nil {
				t.Fatal("fixture report must be queued outside a Router turn")
			}
			sp.flush()
			sp.st.Triggers = slices.DeleteFunc(sp.st.Triggers, func(item *Trigger) bool { return item == original })

			assertThreadDeleteConflict(t, db, call, candidate, originalThread)
			ids := []string{candidate, originalThread}
			if removeReport {
				ids = append(ids, reportThread)
			} else {
				report.Status = "delivered"
				sp.changed()
			}
			rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: ids})
			if rec.Code != http.StatusOK {
				t.Fatalf("delete %v = %d, want success: %s", ids, rec.Code, rec.Body)
			}
			counts, err := threadTriggerCounts(db, []string{candidate, originalThread, reportThread})
			if err != nil {
				t.Fatal(err)
			}
			wantReport := 1
			if removeReport {
				wantReport = 0
			}
			if counts[candidate] != 0 || counts[originalThread] != 0 || counts[reportThread] != wantReport {
				t.Fatalf("unexpected counts after delete: %v", counts)
			}
		})
	}
}

func TestDeleteThreadsLimitsRetainedPaneProbes(t *testing.T) {
	for _, paneOpen := range []bool{true, false} {
		name := "stop at the first open pane"
		if !paneOpen {
			name = "probe a shared closed pane once"
		}
		t.Run(name, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			f := newFakeHerdr(t)
			sp.s.herdr = newHerdr("", "test", t.TempDir())
			sp.s.herdr.local.conn.dial = f.dial
			const thread = "ext:fixture:retained"
			sp.Ingest("system", thread, "", "event", "", "", "")
			sharedPane := "shared:p1"
			if paneOpen {
				sharedPane = f.add("shared", "Shared pane", "", "", "")
				otherPane := f.add("other", "Other open pane", "", "", "")
				sp.st.Workers["third"] = &Worker{Name: "third", Thread: thread, Ended: true, PaneID: otherPane}
			}
			sp.st.Workers["first"] = &Worker{Name: "first", Thread: thread, Ended: true, PaneID: sharedPane}
			sp.st.Workers["second"] = &Worker{Name: "second", Thread: thread, Ended: true, PaneID: sharedPane}
			sp.flush()
			if paneOpen {
				assertThreadDeleteConflict(t, db, call, thread)
			} else {
				rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{thread}})
				if rec.Code != http.StatusOK {
					t.Fatalf("closed shared pane = %d, want success: %s", rec.Code, rec.Body)
				}
			}
			if probes := f.count("pane.get"); probes != 1 {
				t.Fatalf("pane.get calls = %d, want 1", probes)
			}
		})
	}
}

func TestDeleteThreadsRejectsOtherLiveLinks(t *testing.T) {
	cases := []struct {
		name string
		link func(*testing.T, *Super, *Worker, *Trigger)
	}{
		{"open task", func(_ *testing.T, sp *Super, worker *Worker, _ *Trigger) {
			sp.st.TaskFollowups["tasks/current.md"] = &TaskFollowup{Path: "tasks/current.md", Worker: worker.Name}
		}},
		{"cross-thread timer", func(_ *testing.T, sp *Super, worker *Worker, _ *Trigger) {
			sp.st.Timers = []*Timer{{ID: "m1", Thread: mainThread, Target: worker.Name, Enabled: true}}
		}},
		{"cross-thread queued event", func(_ *testing.T, sp *Super, worker *Worker, _ *Trigger) {
			sp.Ingest("system", mainThread, "", "another thread's event", "", worker.Name, "")
		}},
		{"Router turn", func(_ *testing.T, sp *Super, _ *Worker, event *Trigger) {
			sp.routerTurn = &routerTurn{Triggers: []string{event.ID}}
		}},
		{"launching external worker", func(_ *testing.T, sp *Super, _ *Worker, _ *Trigger) {
			conv := &InboxConv{ID: "fixture:room", Ext: "fixture"}
			sp.s.setExt(&extHost{store: newExtStore(sp.db)})
			sp.s.currentExt().store.convs[conv.ID] = conv
			sp.s.currentExt().starting.Store(conv.convKey("topic"), struct{}{})
		}},
		{"deferred external reply", func(t *testing.T, sp *Super, _ *Worker, event *Trigger) {
			if err := putOut(sp.db, &OutboxItem{Ref: "deferred", Trigger: event.ID, State: "deferred"}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			const candidate = "test:safe"
			const linked = "ext:fixture:room#topic"
			sp.Ingest("system", candidate, "", "unrelated thread", "", "", "")
			event := sp.Ingest("system", linked, "", "linked event", "", "", "")
			worker := &Worker{Name: "retired", Thread: linked, Ended: true}
			sp.st.Workers[worker.Name] = worker
			tc.link(t, sp, worker, event)

			assertThreadDeleteConflict(t, db, call, candidate, linked)
		})
	}
}

func TestDeleteThreadsClearsOnlyAffectedInboxTopicLinks(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	conv := &InboxConv{
		ID: "fixture:room", Ext: "fixture", Name: "Group", On: true,
		Topics: map[string]*ConvAsk{
			"deleted": {Worker: "retired", AskMsg: "message-to-delete"},
			"sibling": {Worker: "retired", AskMsg: "keep-message", AskBy: "another user"},
			"other":   {Worker: "other-worker", AskMsg: "unrelated"},
		},
	}
	sp.s.setExt(&extHost{store: newExtStore(db)})
	sp.s.currentExt().store.convs[conv.ID] = conv
	thread := conv.threadOf("deleted")
	sp.Ingest("system", thread, "", "topic event", "", "", "")
	sp.st.Workers["retired"] = &Worker{Name: "retired", Thread: thread, Ended: true}

	rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{thread}})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete %s = %d %s", thread, rec.Code, rec.Body)
	}
	for _, store := range []*extStore{sp.s.currentExt().store, newExtStore(db)} {
		got, ok := store.conv(conv.ID)
		if !ok || got.Name != conv.Name || !got.On || got.Topics["deleted"] != nil ||
			!reflect.DeepEqual(got.askOf("sibling"), ConvAsk{AskMsg: "keep-message", AskBy: "another user"}) ||
			!reflect.DeepEqual(got.askOf("other"), ConvAsk{Worker: "other-worker", AskMsg: "unrelated"}) {
			t.Fatalf("unexpected inbox topic links after deletion: %+v", got)
		}
	}
	if len(conv.Topics) != 3 || conv.Topics["sibling"].Worker != "retired" {
		t.Fatal("deletion mutated a previously published conversation snapshot")
	}
}

func TestThreadDeleteCLIHelpAndUsage(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	for _, args := range [][]string{{"--help"}, {"rm", "--help"}} {
		if err := cliThread(args); err != nil {
			t.Fatalf("help %v: %v", args, err)
		}
	}
	for _, args := range [][]string{nil, {"rm"}, {"unknown", "test:thread"}} {
		if err := cliThread(args); err == nil || !strings.Contains(err.Error(), "usage: duomu thread rm") {
			t.Fatalf("invalid arguments %v: got %v, want usage", args, err)
		}
	}
}
