package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestDeleteThreadsThroughCLI(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	const thread = "github:org/repo#test"
	const other = "chat:keep"
	const second = "test:second"
	first := sp.Ingest("system", thread, "", "old test event", "", "", "")
	queued := sp.Ingest("system", thread, "", "queued test event", "", "", "")
	alsoDeleted := sp.Ingest("system", second, "", "another test event", "", "", "")
	keep := sp.Ingest("system", other, "", "keep event", "", "", "")
	sp.st.Workers["retired"] = &Worker{Name: "retired", Thread: thread, Ended: true}
	sp.st.Threads[thread].Subscribers = []string{"retired", "unrelated"}
	sp.st.Threads[other].Subscribers = []string{"retired", "unrelated"}
	entry := sp.addEntryLocked("event", thread, "test event entry", "retired", "")
	keptEntry := sp.addEntryLocked("event", other, "keep event entry", "", "")
	sp.st.Pinned = []string{entry.ID, keptEntry.ID}
	sp.st.Dismissed[entry.ID] = true
	sp.st.Timers = []*Timer{{ID: "m1", Thread: thread}, {ID: "m2", Thread: other}}

	sp.flush()
	sp.st.Triggers = slices.DeleteFunc(sp.st.Triggers, func(t *Trigger) bool { return t == first })
	delete(sp.st.Threads, thread)
	if _, err := db.Exec(`INSERT INTO wb_asks
		(id, owner, client_id, trigger_id, reply_ref, question, module_title, summary)
		VALUES ('ask', 'owner', 'client', ?, 'ref', '', '', '')`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO wb_ask_replies(ask_id, at, text) VALUES ('ask', 0, 'test reply')`); err != nil {
		t.Fatal(err)
	}
	attachment := filepath.Join(t.TempDir(), "sent.txt")
	if err := os.WriteFile(attachment, []byte("test attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := putOut(db, &OutboxItem{Ref: "test-ref", Conv: "other:chat", Trigger: first.ID, State: "sent",
		Files: []OutFile{{Path: attachment}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO lark_doc_floors(doc,comment,reply,trigger,outref) VALUES ('d','c','r',?,'test-ref')`, first.ID); err != nil {
		t.Fatal(err)
	}
	sp.s.setExt(&extHost{store: newExtStore(db)})
	sp.s.currentExt().store.convs["other:chat"] = &InboxConv{ID: "other:chat", Worker: "retired", Name: "Keep inbox conversation"}
	sp.s.currentExt().store.addMsg(InboxMsg{ID: "out:test-ref", Conv: "other:chat", Ref: "test-ref", At: time.Now()})
	sp.s.currentExt().store.addMsg(InboxMsg{ID: "external-message", Conv: "other:chat", Text: "Independent message", At: time.Now()})

	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	hub := httptest.NewServer(mux)
	defer hub.Close()
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv("HERDR_PANE_ID", "")
	for name, value := range map[string]string{"addr": hub.URL, "token": sp.s.token} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := cliThread([]string{"rm", thread, second, thread}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(attachment); !os.IsNotExist(err) {
		t.Fatalf("deleted reply attachment still exists: %v", err)
	}
	if queued.Status != "ignored" {
		t.Fatal("a stale delivery batch still holds a queued event")
	}
	for _, id := range []string{thread, first.ID, queued.ID, second, alsoDeleted.ID, "retired"} {
		if rec := call("GET", "/api/super/show/"+url.PathEscape(id), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("show %q = %d: %s", id, rec.Code, rec.Body)
		}
	}
	if rec := call("GET", "/api/super/show/"+keep.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("unrelated trigger disappeared: %s", rec.Body)
	}
	snapshot := call("GET", "/api/super/triggers", nil)
	if snapshot.Code != http.StatusOK || strings.Contains(snapshot.Body.String(), thread) {
		t.Fatalf("deleted thread still in list: %s", snapshot.Body)
	}
	if msgs := sp.s.currentExt().store.msgs("other:chat", time.Time{}); len(msgs) != 1 || msgs[0].ID != "external-message" {
		t.Fatalf("unexpected inbox messages following deletion: %+v", msgs)
	}
	for _, table := range []string{"wb_asks", "wb_ask_replies", "ext_outbox", "lark_doc_floors"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s count = %d, %v", table, count, err)
		}
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Threads[thread] != nil || reloaded.trigger(first.ID) != nil || reloaded.Workers["retired"] != nil ||
		len(reloaded.Timers) != 1 || reloaded.Timers[0].ID != "m2" || !slices.Equal(reloaded.Pinned, []string{keptEntry.ID}) ||
		reloaded.Dismissed[entry.ID] || len(threadEntries(db, thread)) != 0 || len(threadEntries(db, other)) != 1 ||
		!slices.Equal(reloaded.Threads[other].Subscribers, []string{"unrelated"}) {
		t.Fatalf("persisted state after deletion is inconsistent: %+v", reloaded)
	}
	if conv, ok := newExtStore(db).conv("other:chat"); !ok || conv.Worker != "" || conv.Name != "Keep inbox conversation" {
		t.Fatalf("inbox conversation changed unexpectedly: %+v", conv)
	}

	rec := call("POST", threadDeletePath, threadDeleteRequest{IDs: []string{thread}})
	var result threadDeleteResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 ||
		len(result.Deleted) != 0 || !slices.Equal(result.Missing, []string{thread}) {
		t.Fatalf("retry result = %d %s", rec.Code, rec.Body)
	}
}

func TestDeleteThreadsRejectsWholeBatch(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	const first = "test:first"
	const second = "test:second"
	sp.Ingest("system", mainThread, "", "main", "", "", "")
	sp.Ingest("system", first, "", "test", "", "", "")
	active := sp.Ingest("system", second, "", "active", "", "", "")
	sp.flush()
	assertFailure := func(want int, ids ...string) {
		t.Helper()
		if rec := call("POST", threadDeletePath, threadDeleteRequest{IDs: ids}); rec.Code != want {
			t.Fatalf("delete %v = %d, want %d: %s", ids, rec.Code, want, rec.Body)
		}
		counts, err := threadTriggerCounts(db, []string{first, second, mainThread})
		if err != nil || counts[first] != 1 || counts[second] != 1 || counts[mainThread] != 1 {
			t.Fatalf("batch partially deleted: %v, %v", counts, err)
		}
	}
	assertFailure(http.StatusBadRequest, first, mainThread)
	assertFailure(http.StatusBadRequest, first, "")
	sp.st.Workers["active"] = &Worker{Name: "active", Thread: second, Status: "working"}
	assertFailure(http.StatusConflict, first, second)
	sp.st.Workers["active"].Ended = true
	active.Deliveries = map[string]deliveryAttempt{"active": {Pane: "pane", At: time.Now()}}
	assertFailure(http.StatusConflict, first, second)
	active.Deliveries = nil
	if err := putOut(db, &OutboxItem{Ref: "pending", Trigger: active.ID, State: outPending}); err != nil {
		t.Fatal(err)
	}
	assertFailure(http.StatusConflict, first, second)

	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, threadDeletePath, strings.NewReader(`{"ids":["test:first"]}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated delete = %d", rec.Code)
	}
}

func TestDeleteThreadsBlocksRetainedExternalPane(t *testing.T) {
	for _, subscribed := range []bool{false, true} {
		name := "worker on thread"
		if subscribed {
			name = "worker subscribed from main"
		}
		t.Run(name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			f := newFakeHerdr(t)
			sp.s.herdr = newHerdr("", "test", t.TempDir())
			sp.s.herdr.local.conn.dial = f.dial
			const thread = "ext:example:public"
			sp.Ingest("system", thread, "", "event", "", "", "")
			pane := f.add("worker", "Worker", "worker", "", "")
			worker := &Worker{Name: "worker", Thread: thread, Ended: true, PaneID: pane}
			sp.st.Workers[worker.Name] = worker
			if subscribed {
				worker.Thread = mainThread
				sp.st.Threads[thread].Subscribers = []string{worker.Name}
			}
			request := threadDeleteRequest{IDs: []string{thread}}
			if rec := call(http.MethodPost, threadDeletePath, request); rec.Code != http.StatusConflict {
				t.Fatalf("open worker pane = %d %s", rec.Code, rec.Body)
			}
			f.mu.Lock()
			delete(f.panes, pane)
			f.paneGetError = &HerdrError{Code: "machine_offline"}
			f.mu.Unlock()
			if rec := call(http.MethodPost, threadDeletePath, request); rec.Code != http.StatusConflict {
				t.Fatalf("unconfirmed pane closure = %d %s", rec.Code, rec.Body)
			}
			f.mu.Lock()
			f.paneGetError = nil
			f.mu.Unlock()
			if rec := call(http.MethodPost, threadDeletePath, request); rec.Code != http.StatusOK {
				t.Fatalf("closed worker pane = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestDeleteThreadsIdentifiesCLIPane(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	f := newFakeHerdr(t)
	sp.s.herdr = newHerdr("", "test", t.TempDir())
	sp.s.herdr.local.conn.dial = f.dial
	const thread = "test:remove"
	sp.Ingest("system", thread, "", "event", "", "", "")
	worker := f.add("worker", "Worker", "worker", "codex", "")
	sp.st.Workers["worker"] = &Worker{Name: "worker", Thread: mainThread, PaneID: worker}
	router := f.add("router", "Collie", routerName, "codex", sp.routerDir())
	shell := f.add("shell", "Shell", "", "", "")

	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	hub := httptest.NewServer(mux)
	defer hub.Close()
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	for name, value := range map[string]string{"addr": hub.URL, "token": sp.s.token} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HERDR_PANE_ID", worker)
	if err := cliThread([]string{"rm", thread}); err == nil || !strings.Contains(err.Error(), "only the Router") {
		t.Fatalf("worker CLI result = %v", err)
	}
	sp.st.Workers["worker"].Ended = true
	if rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{thread}, Pane: worker}); rec.Code != http.StatusForbidden {
		t.Fatalf("ended worker pane = %d %s", rec.Code, rec.Body)
	}

	external := sp.Ingest("system", "ext:example:public", "", "external event", "", "", "")
	sp.routerTurn = &routerTurn{Pane: router, StartedAt: time.Now(), Triggers: []string{external.ID}}
	if rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{thread}, Pane: router}); rec.Code != http.StatusForbidden {
		t.Fatalf("external Router turn = %d %s", rec.Code, rec.Body)
	}
	sp.routerTurn = nil
	t.Setenv("HERDR_PANE_ID", shell)
	if err := cliThread([]string{"rm", thread}); err != nil {
		t.Fatalf("unmanaged shell CLI result = %v", err)
	}

	sp.s.herdr = newHerdr("", "test", t.TempDir())
	sp.s.herdr.local.conn.dial = func(context.Context) (net.Conn, error) { return nil, errors.New("herdr unavailable") }
	sp.Ingest("system", thread, "", "event", "", "", "")
	sp.routerTurn = &routerTurn{Pane: router, StartedAt: time.Now(), Triggers: []string{external.ID}}
	// A caller on a pane absent from the unavailable list still inherits the
	// external Router turn's restriction.
	if rec := call(http.MethodPost, threadDeletePath, threadDeleteRequest{IDs: []string{thread}, Pane: shell}); rec.Code != http.StatusForbidden {
		t.Fatalf("caller during external turn and list failure = %d %s", rec.Code, rec.Body)
	}
	sp.routerTurn = nil
	t.Setenv("HERDR_PANE_ID", router)
	if err := cliThread([]string{"rm", thread}); err != nil {
		t.Fatalf("Router CLI result without a turn or agent list = %v", err)
	}
}

func TestDeleteThreadsRejectsMachineToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"without pane", `{"ids":["test:remove"]}`},
		{"managed remote pane", `{"ids":["test:remove"],"pane":"worker:p1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			f := newFakeHerdr(t)
			sp.s.herdr = newHerdr("", "test", t.TempDir())
			sp.s.herdr.local.conn.dial = f.dial
			sp.s.auths = newAuth(db, sp.s.token)
			code, _ := sp.s.auths.newCode("machine")
			device, token, err := sp.s.auths.redeem(code, "machine", "runner", "linux")
			if err != nil {
				t.Fatal(err)
			}
			sp.st.Workers["worker"] = &Worker{Name: "worker", Thread: mainThread, PaneID: join("worker:p1", device.ID)}
			sp.Ingest("system", "test:remove", "", "event", "", "", "")

			mux := http.NewServeMux()
			sp.s.superRoutes(mux)
			req := httptest.NewRequest(http.MethodPost, threadDeletePath, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("machine CLI = %d %s, want 403", rec.Code, rec.Body)
			}
			if rec := call(http.MethodGet, "/api/super/show/test:remove", nil); rec.Code != http.StatusOK {
				t.Fatalf("thread lookup after rejected delete = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestThreadDeleteDropsStaleReplyAttachments(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const thread = "ext:fakew:chat"
	conv := &InboxConv{ID: "fakew:chat", Ext: "fakew", Chat: "chat", Kind: "dm", On: true}
	h.store.mu.Lock()
	h.store.convs[conv.ID] = conv
	h.store.mu.Unlock()
	trigger := sp.Ingest("ext:fakew", thread, "", "original request", "", "", "")
	var deleteErr error
	var deleted threadDeleteResult
	out, err := h.sendOutMessage(thread, "answer", extproto.KindAnswer, runInfo{}, trigger.ID,
		[]sendFile{{Name: "sample.txt", Mime: "text/plain", Data: "aGk="}}, func() runInfo {
			// Delete after the first anchor lookup, before the outbox saves the reply.
			deleted, deleteErr = sp.deleteThreads(context.Background(), []string{thread}, nil)
			return runInfo{}
		})
	if deleteErr != nil || !slices.Equal(deleted.Deleted, []string{thread}) {
		t.Fatalf("delete = %+v, %v", deleted, deleteErr)
	}
	if out != nil || err == nil || !strings.Contains(err.Error(), "outside this conversation") {
		t.Fatalf("stale reply = %+v, %v", out, err)
	}
	entries, err := os.ReadDir(filepath.Join(h.home, "ext-outbox"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("unsent attachment directory = %v, %v", entries, err)
	}
}

func TestDeleteThreadChecksPreviewAndEnabledTimers(t *testing.T) {
	for _, change := range []string{"trigger", "entry", "recreated", "enabled timer"} {
		t.Run(change, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			const thread = "test:reviewed"
			original := sp.Ingest("system", thread, "", "original event", "", "", "")
			request := threadDeleteRequest{IDs: []string{thread}}
			preview := request
			preview.Preview = true
			readPreview := func() threadDeleteSnapshot {
				t.Helper()
				rec := call(http.MethodPost, threadDeletePath, preview)
				if rec.Code != http.StatusOK {
					t.Fatalf("preview = %d: %s", rec.Code, rec.Body)
				}
				var snap threadDeleteSnapshot
				must(t, json.Unmarshal(rec.Body.Bytes(), &snap))
				return snap
			}
			snap := readPreview()
			if !snap.Exists || snap.Count != 1 {
				t.Fatalf("unexpected preview: %+v", snap)
			}
			request.Snapshot = &snap
			switch change {
			case "trigger":
				sp.Ingest("system", thread, "", "new after confirmation", "", "", "")
			case "entry":
				sp.addEntryLocked("event", thread, "new entry", "", "")
			case "recreated":
				if rec := call(http.MethodPost, threadDeletePath, request); rec.Code != http.StatusOK {
					t.Fatalf("delete original = %d: %s", rec.Code, rec.Body)
				}
				original = sp.Ingest("system", thread, "", "new generation, same count", "", "", "")
			case "enabled timer":
				sp.st.Timers = []*Timer{{ID: "m1", Thread: thread, Enabled: true, NextRun: time.Now().Add(time.Hour)}}
				if rec := call(http.MethodPost, threadDeletePath, preview); rec.Code != http.StatusConflict {
					t.Fatalf("preview with timer = %d: %s", rec.Code, rec.Body)
				}
			}
			rec := call(http.MethodPost, threadDeletePath, request)
			if rec.Code != http.StatusConflict {
				t.Fatalf("delete with %s changed = %d: %s", change, rec.Code, rec.Body)
			}
			if rec := call(http.MethodGet, "/api/super/show/"+original.ID, nil); rec.Code != http.StatusOK {
				t.Fatalf("event was deleted despite the conflict: %d: %s", rec.Code, rec.Body)
			}
			if change == "enabled timer" {
				if len(sp.st.Timers) != 1 || !sp.st.Timers[0].Enabled {
					t.Fatalf("timer was changed: %+v", sp.st.Timers)
				}
				sp.st.Timers[0].Enabled = false
			}
			fresh := readPreview()
			request.Snapshot = &fresh
			if rec := call(http.MethodPost, threadDeletePath, request); rec.Code != http.StatusOK {
				t.Fatalf("delete after review = %d: %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestPairedBrowserCannotDeleteThreadWithoutSnapshot(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	const thread = "test:reviewed"
	original := sp.Ingest("system", thread, "", "original event", "", "", "")
	sp.s.auths = newAuth(db, sp.s.token)
	code, _ := sp.s.auths.newCode("browser")
	_, token, err := sp.s.auths.redeem(code, "browser", "test browser", "")
	must(t, err)

	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, threadDeletePath, strings.NewReader(`{"ids":["test:reviewed"]}`))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errThreadChanged.Error()) {
		t.Fatalf("delete without preview snapshot = %d: %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, "/api/super/show/"+original.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("event was deleted despite the conflict: %d: %s", rec.Code, rec.Body)
	}
}
