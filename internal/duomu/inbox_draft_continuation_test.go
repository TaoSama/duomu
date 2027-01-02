package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func draftActionTestHost(t *testing.T) (*Super, *extHost) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	enableDraftActionTest(t, sp, h, "chat")
	return sp, h
}

func enableDraftActionTest(t *testing.T, sp *Super, h *extHost, chat string) {
	t.Helper()
	m := loadBuiltinLarkxManifest(t, h)
	if _, ok := h.store.conv("larkx:" + chat); !ok {
		putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:" + chat, Ext: larkxID, Chat: chat, Kind: "group"})
	}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{Enabled: true}
	h.runs[larkxID] = &extRun{h: h, man: m, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
}

func callDraftAction(t *testing.T, sp *Super, query, body string, limit time.Duration) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/super/ext/larkx/do"+query, strings.NewReader(body))
	req.SetPathValue("id", larkxID)
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	rec := httptest.NewRecorder()
	sp.s.extDo(rec, req.WithContext(ctx))
	return rec
}

func decodeDraftAction(t *testing.T, rec *httptest.ResponseRecorder) inboxDraft {
	t.Helper()
	var out actionOut
	var d inboxDraft
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || json.Unmarshal([]byte(out.Text), &d) != nil || d.ID == "" {
		t.Fatalf("draft action returned %d %s", rec.Code, rec.Body)
	}
	return d
}

func pollActionDraft(t *testing.T, sp *Super, id string) inboxDraft {
	t.Helper()
	rec := callDraftAction(t, sp, "", `{"action":"get_draft","args":{"id":"`+id+`"}}`, time.Second)
	return decodeDraftAction(t, rec)
}

func TestDraftTokenCallerGetsPollContract(t *testing.T) {
	sp, h := draftActionTestHost(t)
	rec := callDraftAction(t, sp, "", `{"action":"draft_message","args":{"chat":"chat"}}`, 750*time.Millisecond)
	d := decodeDraftAction(t, rec)
	if d.Status != "pending" || d.WaitFor != "poll" {
		t.Fatalf("want pending draft ID and poll contract, got %+v", d)
	}
	fillRouterDraft(t, sp, d.ID, "Draft for review", 200)
	got := pollActionDraft(t, sp, d.ID)
	if got.Status != "done" || got.Draft != "Draft for review" || got.WaitFor != "" {
		t.Fatalf("want completed draft, got %+v", got)
	}
	if results := draftReceipts(t, sp, d.ID); len(results) != 0 {
		t.Fatalf("token caller got unexpected continuation: %+v", results)
	}
	if outs := h.store.outs("conv = ?", d.Conv); len(outs) != 0 {
		t.Fatalf("draft automatically sent: %+v", outs)
	}
}

func TestDraftCLIWithoutManagedPaneUsesPoll(t *testing.T) {
	sp, _, _ := newDraftRouterTest(t)
	sp.s.auths = newAuth(sp.db, "test-master")
	code, _ := sp.s.auths.newCode("machine")
	_, token, err := sp.s.auths.redeem(code, "machine", "test-node", "linux")
	if err != nil {
		t.Fatal(err)
	}
	otherCode, _ := sp.s.auths.newCode("machine")
	_, otherToken, err := sp.s.auths.redeem(otherCode, "machine", "other-node", "linux")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sp.s.extRoutes(mux)
	call := func(token, query, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do"+query, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct{ name, query, token string }{
		{"machine", "", token},
		{"unknown-pane", "?pane=unmanaged-pane", "test-master"},
		{"unknown-machine-pane", "?pane=stale-pane", token},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decodeDraftAction(t, call(tc.token, tc.query, `{"action":"draft_message","args":{"chat":"chat"}}`))
			if d.Status != "pending" || d.WaitFor != "poll" {
				t.Fatalf("want poll contract, got %+v", d)
			}
			fillRouterDraft(t, sp, d.ID, "Completed", 200)
			got := decodeDraftAction(t, call(tc.token, tc.query, `{"action":"get_draft","args":{"id":"`+d.ID+`"}}`))
			if got.Status != "done" || got.Draft != "Completed" || len(draftReceipts(t, sp, d.ID)) != 0 {
				t.Fatalf("poll caller did not get its completed draft: %+v", got)
			}
			poll := `{"action":"get_draft","args":{"id":"` + d.ID + `"}}`
			if rec := call(otherToken, "", poll); rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "Completed") {
				t.Fatalf("another node could read the draft: %d %s", rec.Code, rec.Body)
			}
			rec := call(tc.token, tc.query, `{"action":"draft_message","args":{"chat":"chat"},"re":"t999"}`)
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), "--re") {
				t.Fatalf("unowned --re returned %d %s", rec.Code, rec.Body)
			}
		})
	}
	if rec := call(token, "", `{"action":"list_chats"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("non-draft action returned %d %s", rec.Code, rec.Body)
	}
}

func TestDraftPollRetentionStartsAfterLongWriteFailure(t *testing.T) {
	sp, h := draftActionTestHost(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	start := func() inboxDraft {
		return decodeDraftAction(t, callDraftAction(t, sp, "", `{"action":"draft_message","args":{"chat":"chat"}}`, time.Second))
	}
	old := start()
	fillRouterDraft(t, sp, old.ID, "Old draft", 200)
	if _, err := sp.db.Exec(`UPDATE inbox_drafts SET data=json_remove(data,'$.settled_at') WHERE id=?`, old.ID); err != nil {
		t.Fatal(err)
	}
	d := start()
	if _, err := sp.db.Exec(`
		CREATE TRIGGER reject_draft_update BEFORE UPDATE ON inbox_drafts
		BEGIN SELECT RAISE(FAIL, 'test: result write unavailable'); END;
		CREATE TRIGGER reject_draft_delete BEFORE DELETE ON inbox_drafts
		BEGIN SELECT RAISE(FAIL, 'test: draft delete unavailable'); END;
	`); err != nil {
		t.Fatal(err)
	}
	fillRouterDraft(t, sp, d.ID, "Accepted draft", 503)
	now = now.Add(draftKeep + time.Minute)
	h.advanceActionDrafts(now)
	if got := pollActionDraft(t, sp, d.ID); got.Status != "pending" {
		t.Fatalf("uncommitted result = %+v, want pending", got)
	}
	if _, err := sp.db.Exec(`DROP TRIGGER reject_draft_update; DROP TRIGGER reject_draft_delete`); err != nil {
		t.Fatal(err)
	}
	h.advanceActionDrafts(now) // retry and prune in the same tick
	if got := pollActionDraft(t, sp, d.ID); got.Status != "done" || got.Draft != "Accepted draft" {
		t.Fatalf("recovered result = %+v", got)
	}
	if got, err := h.lookupDraft(old.ID); err != nil || got != nil {
		t.Fatalf("old committed draft should have been pruned, got %+v, %v", got, err)
	}
	now = now.Add(draftKeep - time.Second)
	reopened := reopenDraftHub(t, sp)
	reopened.s.currentExt().advanceActionDrafts(now)
	if got := pollActionDraft(t, reopened, d.ID); got.Draft != "Accepted draft" {
		t.Fatalf("draft was lost during the polling window: %+v", got)
	}
	now = now.Add(2 * time.Second)
	h.advanceActionDrafts(now)
	if got, err := h.lookupDraft(d.ID); err != nil || got != nil {
		t.Fatalf("expired poll draft should be pruned, got %+v, %v", got, err)
	}
}

func TestInboxDraftWaitConcurrentSettlement(t *testing.T) {
	sp, h := draftActionTestHost(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 40 {
		d, err := h.newDraft("larkx:chat", "Collie")
		if err != nil {
			t.Fatal(err)
		}
		id := d.ID
		finished := make(chan bool, 1)
		go func() { finished <- h.completeDraft(id, "Draft", "") }()
		snapshot, _, err := sp.s.waitInboxDraft(ctx, d)
		completed := <-finished
		if err != nil || snapshot == nil || snapshot.ID != id || !completed {
			t.Fatalf("wait and settlement failed: %+v, %v", snapshot, err)
		}
	}
}

func installDraftRouter(t *testing.T, sp *Super, fake *fakeHerdr, requests ...*Trigger) string {
	t.Helper()
	pane := fake.add("router", routerLabel, routerName, "agy", sp.routerCwd(""))
	fake.panes[pane].status, fake.panes[pane].sim = "working", true
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.routerTurn = &routerTurn{Pane: pane, StartedAt: sp.now()}
	for _, request := range requests {
		sp.routerTurn.Triggers = append(sp.routerTurn.Triggers, request.ID)
	}
	return "?pane=" + url.QueryEscape(pane)
}

func newDraftRouterTest(t *testing.T) (*Super, *extHost, *fakeHerdr) {
	t.Helper()
	srv, fake, _ := chatServer(t, 0, "agy")
	sp, h, _ := newExtTestHubOn(t, srv)
	enableDraftActionTest(t, sp, h, "chat")
	return sp, h, fake
}

func ingestDraftTestRequest(t *testing.T, sp *Super, source, thread, ref string) *Trigger {
	t.Helper()
	trigger, err := sp.ingestDurable(source, thread, "human", "Please write a draft", "", routerName, ref)
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked(routerName, []*Trigger{trigger}, false, "")
	sp.mu.Unlock()
	return trigger
}

func fillRouterDraft(t *testing.T, sp *Super, id, body string, wantCode int) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"thread": draftThreadPrefix + id, "text": body})
	if err != nil {
		t.Fatal(err)
	}
	reply := httptest.NewRecorder()
	sp.s.superReply(reply, httptest.NewRequest("POST", "/api/super/reply", strings.NewReader(string(payload))))
	if reply.Code != wantCode {
		t.Fatalf("fill draft returned %d %s, want %d", reply.Code, reply.Body, wantCode)
	}
}

func draftReceipts(t *testing.T, sp *Super, id string) []*Trigger {
	t.Helper()
	var receipts []*Trigger
	err := loadRows(sp.db, `SELECT data FROM triggers WHERE source='inbox-draft-result' AND data->>'ref'=?`, func(row *Trigger) {
		receipts = append(receipts, row)
	}, id)
	if err != nil {
		t.Fatal(err)
	}
	return receipts
}

func requireDraftReceipt(t *testing.T, sp *Super, id string, origin *Trigger) *Trigger {
	t.Helper()
	receipts := draftReceipts(t, sp, id)
	if len(receipts) != 1 {
		t.Fatalf("got %d receipts for %s, want one", len(receipts), id)
	}
	r := receipts[0]
	if r.DraftRequest == nil || r.DraftRequest.ID != origin.ID || r.Thread != origin.Thread || !slices.Equal(r.Targets, []string{routerName}) {
		t.Fatalf("receipt crossed origin: receipt %+v, origin %+v", r, origin)
	}
	return r
}

func TestDraftRouterYieldsAndResumesOriginalChat(t *testing.T) {
	sp, h, fake := newDraftRouterTest(t)
	sp.mu.Lock()
	entry := sp.addEntryLocked("user", mainThread, "Please draft for another conversation", "", "")
	sp.mu.Unlock()
	origin := ingestDraftTestRequest(t, sp, "chat", mainThread, entry.ID)
	query := installDraftRouter(t, sp, fake, origin)
	d := decodeDraftAction(t, callDraftAction(t, sp, query, `{"action":"draft_message","args":{"chat":"chat"}}`, 750*time.Millisecond))
	if d.Status != "pending" || d.WaitFor != "event" || d.Via != "Duomu" {
		t.Fatalf("want deferred Router draft, got %+v", d)
	}
	internal, ok := h.getDraft(d.ID)
	if !ok {
		t.Fatal("draft not found")
	}
	sp.tick(t.Context())
	generation, err := triggerByID(sp.db, internal.triggerID)
	if err != nil || generation == nil || generation.Status != "queued" {
		t.Fatalf("busy Router must retain queued generation: %+v, %v", generation, err)
	}

	sp.mu.Lock()
	pane := sp.routerTurn.Pane
	sp.mu.Unlock()
	fake.mu.Lock()
	fake.panes[pane].status = "idle"
	fake.mu.Unlock()
	sp.tick(t.Context())
	generation, err = triggerByID(sp.db, internal.triggerID)
	if err != nil || generation == nil || generation.Status != "delivered" {
		t.Fatalf("idle Router did not receive generation: %+v, %v", generation, err)
	}
	fillRouterDraft(t, sp, d.ID, "Only for review", 200)
	r := requireDraftReceipt(t, sp, d.ID, origin)
	prompt := sp.deliveryPrompt(routerName, "collie", []*Trigger{r}, larkDelivery{}, false, 100)
	if !strings.Contains(prompt, "get_draft --arg id="+d.ID) || !strings.Contains(prompt, "--thread chat:main --re "+r.ID) ||
		strings.Contains(prompt, "Only for review") {
		t.Fatalf("wrong continuation prompt: %s", prompt)
	}
	fake.mu.Lock()
	fake.panes[pane].status = "idle"
	fake.mu.Unlock()
	sp.mu.Lock()
	sp.routerTurn.LastAt = time.Now().Add(-5 * time.Second) // past the Router settlement grace
	sp.mu.Unlock()
	sp.tick(t.Context())
	delivered, err := triggerByID(sp.db, r.ID)
	if err != nil || delivered == nil || delivered.Status != "delivered" {
		t.Fatalf("Router did not receive the continuation: %+v, %v", delivered, err)
	}
	e, warning := sp.Reply(mainThread, "Draft ready for review", r.ID, nil)
	if e == nil || e.Re == nil || e.Re.Entry != entry.ID || warning != "" {
		t.Fatalf("reply did not quote original chat entry: %+v %q", e, warning)
	}
}

func TestDraftContinuationKeepsExternalReplyTo(t *testing.T) {
	for _, ext := range []string{wechatExt, larkxID} {
		t.Run(ext, func(t *testing.T) {
			sp, h, fake := newDraftRouterTest(t)
			c := InboxConv{ID: ext + ":origin", Ext: ext, Chat: "origin", Kind: "group"}
			putLarkActionConv(t, sp, h, c)
			origin := ingestDraftTestRequest(t, sp, extThreadPrefix+ext, c.thread(), "original-message")
			other := ingestDraftTestRequest(t, sp, "chat", mainThread, "other")
			query := installDraftRouter(t, sp, fake, other, origin)
			for _, re := range []string{"", "t999999"} {
				rec := callDraftAction(t, sp, query, `{"action":"draft_message","args":{"chat":"chat"},"re":"`+re+`"}`, time.Second)
				if rec.Code != 400 || !strings.Contains(rec.Body.String(), "--re") {
					t.Fatalf("ambiguous or unrelated anchor %q returned %d %s", re, rec.Code, rec.Body)
				}
			}
			d := decodeDraftAction(t, callDraftAction(t, sp, query, `{"action":"draft_message","args":{"chat":"chat"},"re":"`+origin.ID+`"}`, time.Second))
			fillRouterDraft(t, sp, d.ID, "Private draft text", 200)
			r := requireDraftReceipt(t, sp, d.ID, origin)
			if outs := h.store.outs("conv = ?", d.Conv); len(outs) != 0 {
				t.Fatalf("draft was sent to the target: %+v", outs)
			}
			// A newer timer must not turn the anchored continuation into an unquoted push.
			if _, err := sp.ingestDurable("timer", r.Thread, "timer", "Timer", "", routerName, "timer"); err != nil {
				t.Fatal(err)
			}
			kind := h.replyKind(r.Thread, false, false)
			if kind != extproto.KindResult {
				t.Fatalf("fixture should infer a timer result, got %s", kind)
			}
			out, err := h.sendOut(r.Thread, "Draft ready for review", kind, runInfo{}, r.ID)
			if err != nil || out == nil || out.ReplyTo != "original-message" || out.Trigger != origin.ID {
				t.Fatalf("anchored %s reply = %+v, %v", ext, out, err)
			}
		})
	}
}

func reopenDraftHub(t *testing.T, sp *Super) *Super {
	t.Helper()
	db, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{home: sp.dir}
	reopened := &Super{s: srv, db: db, st: st, dir: sp.dir, subs: map[chan struct{}]bool{}}
	srv.setSuper(reopened)
	srv.setExt(newExtHost(srv, reopened, sp.dir))
	srv.currentExt().mu.Lock()
	srv.currentExt().sets[larkxID] = ExtSetting{Enabled: true}
	srv.currentExt().mu.Unlock()
	return reopened
}

func TestDraftRetryWinsOverTimeoutAndSurvivesHubRestart(t *testing.T) {
	sp, h, fake := newDraftRouterTest(t)
	origin := ingestDraftTestRequest(t, sp, "chat", mainThread, "original")
	query := installDraftRouter(t, sp, fake, origin)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	d := decodeDraftAction(t, callDraftAction(t, sp, query, `{"action":"draft_message","args":{"chat":"chat"}}`, time.Second))
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_draft_result BEFORE INSERT ON triggers
		WHEN NEW.source='inbox-draft-result'
		BEGIN SELECT RAISE(FAIL, 'test: storage temporarily unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	fillRouterDraft(t, sp, d.ID, "Already accepted", 503)
	fillRouterDraft(t, sp, d.ID, " Already accepted ", 503)
	fillRouterDraft(t, sp, d.ID, "Different result", 409)
	if len(draftReceipts(t, sp, d.ID)) != 0 {
		t.Fatal("failed transaction leaked a receipt")
	}
	now = now.Add(draftTimeout + time.Second)
	if _, err := sp.db.Exec(`DROP TRIGGER reject_draft_result`); err != nil {
		t.Fatal(err)
	}
	if got := pollActionDraft(t, sp, d.ID); got.Status != "pending" || got.Error != "" {
		t.Fatalf("lookup changed accepted result after deadline: %+v", got)
	}
	h.advanceActionDrafts(now)
	h.advanceActionDrafts(now)
	r := requireDraftReceipt(t, sp, d.ID, origin)

	reopened := reopenDraftHub(t, sp)
	requireDraftReceipt(t, reopened, d.ID, origin)
	got := pollActionDraft(t, reopened, r.Ref)
	if got.Status != "done" || got.Draft != "Already accepted" || got.Error != "" {
		t.Fatalf("reloaded receipt could not read original draft: %+v", got)
	}
}

func TestDraftContinuationDiesWithDeletedThread(t *testing.T) {
	sp, h, fake := newDraftRouterTest(t)
	c := InboxConv{ID: "larkx:chat", Ext: larkxID, Chat: "chat", Kind: "group"}
	putLarkActionConv(t, sp, h, c)
	thread := c.thread()
	origin := ingestDraftTestRequest(t, sp, extThreadPrefix+larkxID, thread, "original-message")
	query := installDraftRouter(t, sp, fake, origin)
	d := decodeDraftAction(t, callDraftAction(t, sp, query,
		`{"action":"draft_message","args":{"chat":"chat"},"re":"`+origin.ID+`"}`, time.Second))
	if d.Status != "pending" || d.WaitFor != "event" {
		t.Fatalf("want deferred continuation draft, got %+v", d)
	}
	internal, ok := h.getDraft(d.ID)
	if !ok || internal.triggerID == "" {
		t.Fatalf("draft missing queued trigger: %+v", internal)
	}

	// Persisted drafts outlive the hub process; after restart no router turn
	// blocks deletion of the destination thread.
	reopened := reopenDraftHub(t, sp)
	rh := reopened.s.currentExt()
	if result, err := reopened.deleteThreads(t.Context(), []string{thread}, nil); err != nil {
		t.Fatalf("delete thread: %v", err)
	} else if !slices.Contains(result.Deleted, thread) {
		t.Fatalf("thread not deleted: %+v", result)
	}

	// The in-flight draft delivery is canceled together with the thread.
	generation, err := triggerByID(reopened.db, internal.triggerID)
	if err != nil || generation == nil || generation.Status != "ignored" {
		t.Fatalf("draft trigger after thread delete: %+v, %v", generation, err)
	}

	rh.advanceActionDrafts(time.Now().Add(draftTimeout + time.Second))
	if reopened.st.Threads[thread] != nil {
		t.Fatalf("draft settlement revived deleted thread %s", thread)
	}
	if receipts := draftReceipts(t, reopened, d.ID); len(receipts) != 0 {
		t.Fatalf("deleted thread received draft receipts: %+v", receipts)
	}
	var triggerCount int
	if err := reopened.db.QueryRow(`SELECT COUNT(*) FROM triggers WHERE thread=?`, thread).Scan(&triggerCount); err != nil || triggerCount != 0 {
		t.Fatalf("triggers resurrected on deleted thread: %d, %v", triggerCount, err)
	}

	// Manual lookup still returns the terminal draft instead of losing it.
	rec := callDraftAction(t, reopened, "", `{"action":"get_draft","args":{"id":"`+d.ID+`"}}`, time.Second)
	got := decodeDraftAction(t, rec)
	if got.Status != "error" || got.Error == "" || got.ID != d.ID {
		t.Fatalf("manual draft query after delete: %+v", got)
	}
}

// A thread recreated with the same ID after deletion must not let a stale
// in-memory draft settle: the database pending state is the precondition.
func TestDraftSettlementRequiresPersistedPendingAfterThreadRecreate(t *testing.T) {
	sp, h, fake := newDraftRouterTest(t)
	c := InboxConv{ID: "larkx:chat", Ext: larkxID, Chat: "chat", Kind: "group"}
	putLarkActionConv(t, sp, h, c)
	thread := c.thread()
	origin := ingestDraftTestRequest(t, sp, extThreadPrefix+larkxID, thread, "original-message")
	query := installDraftRouter(t, sp, fake, origin)
	d := decodeDraftAction(t, callDraftAction(t, sp, query,
		`{"action":"draft_message","args":{"chat":"chat"},"re":"`+origin.ID+`"}`, time.Second))

	reopened := reopenDraftHub(t, sp)
	rh := reopened.s.currentExt()
	rh.advanceActionDrafts(time.Now())
	stale, ok := rh.getDraft(d.ID)
	if !ok || stale.Status != "pending" {
		t.Fatalf("restored draft: %+v %v", stale, ok)
	}

	if _, err := reopened.deleteThreads(t.Context(), []string{thread}, nil); err != nil {
		t.Fatalf("delete thread: %v", err)
	}
	// A new event recreates the same thread ID in memory and the database.
	reopened.Ingest("system", thread, "", "recreated thread", "", "", "")
	if reopened.st.Threads[thread] == nil {
		t.Fatal("thread was not recreated")
	}

	// Simulate a stale in-memory pending copy surviving the invalidation.
	rh.draftMu.Lock()
	rh.drafts[d.ID] = stale
	rh.draftMu.Unlock()

	if accepted := rh.completeDraft(d.ID, "late settlement", ""); accepted {
		t.Fatal("stale cached draft was allowed to settle")
	}
	if receipts := draftReceipts(t, reopened, d.ID); len(receipts) != 0 {
		t.Fatalf("recreated thread received a stale receipt: %+v", receipts)
	}
	rh.draftMu.Lock()
	_, cached := rh.drafts[d.ID]
	rh.draftMu.Unlock()
	if cached {
		t.Fatal("stale in-memory draft was not dropped")
	}
	var status string
	if err := reopened.db.QueryRow(`SELECT status FROM inbox_drafts WHERE id=?`, d.ID).Scan(&status); err != nil || status != "error" {
		t.Fatalf("persisted draft status=%q, %v", status, err)
	}
}

func TestDedicatedDraftReceipts(t *testing.T) {
	for _, result := range []string{"success", "failure", "timeout"} {
		t.Run(result, func(t *testing.T) {
			f := newDraftWorkerTest(t)
			sp, h := f.sp, f.h
			enableDraftActionTest(t, sp, h, "chat")
			origin := ingestDraftTestRequest(t, sp, "chat", mainThread, "original")
			query := installDraftRouter(t, sp, f.herdr, origin)
			d := decodeDraftAction(t, callDraftAction(t, sp, query, `{"action":"draft_message","args":{"chat":"chat"}}`, time.Second))
			if d.Via != f.worker.Name || d.WaitFor != "event" || d.Status != "pending" {
				t.Fatalf("want a deferred dedicated worker draft, got %+v", d)
			}
			sp.tick(t.Context())
			sp.mu.Lock()
			ownerID := f.worker.DraftTrigger
			sp.mu.Unlock()
			if ownerID == "" {
				t.Fatal("dedicated worker did not receive the draft")
			}
			wantStatus, wantText, wantErr := "error", "", ""
			switch result {
			case "success":
				wantStatus, wantText = "done", "Dedicated draft"
				f.finish(t, wantText)
			case "failure":
				wantErr = "AI 起草已中断"
				f.herdr.mu.Lock()
				delete(f.herdr.panes, f.worker.PaneID)
				f.herdr.mu.Unlock()
				for range workerMissThreshold {
					sp.tick(t.Context())
				}
			case "timeout":
				wantErr = draftExpired
				sp = reopenDraftHub(t, sp)
				sp.s.currentExt().advanceActionDrafts(time.Now().Add(draftTimeout + time.Second))
				fillRouterDraft(t, sp, d.ID, "Late draft", 404)
			}
			requireDraftReceipt(t, sp, d.ID, origin)
			got := pollActionDraft(t, sp, d.ID)
			if got.Status != wantStatus || got.Draft != wantText || got.Error != wantErr {
				t.Fatalf("want status %q text %q error %q, got %+v", wantStatus, wantText, wantErr, got)
			}
			if outs := h.store.outs("conv = ?", d.Conv); len(outs) != 0 {
				t.Fatalf("draft automatically sent: %+v", outs)
			}
		})
	}
}

// A thread-delete transaction that fails after canceling the drafts must roll
// back without dropping their in-memory copies: the staged result still has to
// retry its write instead of degrading into an empty timeout settlement.
func TestThreadDeleteRollbackKeepsStagedDraft(t *testing.T) {
	sp, h, fake := newDraftRouterTest(t)
	c := InboxConv{ID: "larkx:chat", Ext: larkxID, Chat: "chat", Kind: "group"}
	putLarkActionConv(t, sp, h, c)
	thread := c.thread()
	origin := ingestDraftTestRequest(t, sp, extThreadPrefix+larkxID, thread, "original-message")
	query := installDraftRouter(t, sp, fake, origin)
	d := decodeDraftAction(t, callDraftAction(t, sp, query,
		`{"action":"draft_message","args":{"chat":"chat"},"re":"`+origin.ID+`"}`, time.Second))
	if d.Status != "pending" || d.WaitFor != "event" {
		t.Fatalf("want deferred continuation draft, got %+v", d)
	}

	// The first settlement write fails after the result was staged in memory.
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_draft_result BEFORE INSERT ON triggers
		WHEN NEW.source='inbox-draft-result'
		BEGIN SELECT RAISE(FAIL, 'test: storage temporarily unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	fillRouterDraft(t, sp, d.ID, "Accepted draft", 503)
	internal, ok := h.getDraft(d.ID)
	if !ok || internal.staged == nil || internal.staged.Draft != "Accepted draft" {
		t.Fatalf("accepted result should stay staged: %+v %v", internal, ok)
	}

	// End the managed turn so the same in-memory host can run the deletion while
	// still holding the staged draft (a restart would only restore pending rows).
	sp.mu.Lock()
	sp.routerTurn = nil
	sp.mu.Unlock()

	// Make the delete transaction fail after the draft cancellation SQL runs.
	if _, err := sp.db.Exec(`
		CREATE TRIGGER fail_search_gen_insert BEFORE INSERT ON kv
		WHEN NEW.k='search_delete_gen'
		BEGIN SELECT RAISE(FAIL, 'test: search delete gen unavailable'); END;
		CREATE TRIGGER fail_search_gen_update BEFORE UPDATE ON kv
		WHEN NEW.k='search_delete_gen'
		BEGIN SELECT RAISE(FAIL, 'test: search delete gen unavailable'); END;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.deleteThreads(t.Context(), []string{thread}, nil); err == nil {
		t.Fatal("delete thread should have failed after the draft cancellation")
	}

	// Rollback restores the persisted draft and keeps the cached staged result.
	var status string
	if err := sp.db.QueryRow(`SELECT status FROM inbox_drafts WHERE id=?`, d.ID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("persisted draft after rollback status=%q, %v", status, err)
	}
	internal, ok = h.getDraft(d.ID)
	if !ok || internal.staged == nil || internal.staged.Draft != "Accepted draft" {
		t.Fatalf("rollback lost the staged draft: %+v %v", internal, ok)
	}
	if sp.st.Threads[thread] == nil {
		t.Fatal("rollback still removed the thread from memory")
	}

	// Once storage recovers, the staged result retries with its original text.
	if _, err := sp.db.Exec(`DROP TRIGGER reject_draft_result;
		DROP TRIGGER fail_search_gen_insert; DROP TRIGGER fail_search_gen_update`); err != nil {
		t.Fatal(err)
	}
	h.advanceActionDrafts(sp.now())
	got := pollActionDraft(t, sp, d.ID)
	if got.Status != "done" || got.Draft != "Accepted draft" || got.Error != "" {
		t.Fatalf("staged result did not retry into the accepted draft: %+v", got)
	}
	requireDraftReceipt(t, sp, d.ID, origin)
}
