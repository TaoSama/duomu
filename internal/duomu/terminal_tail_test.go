package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func tailTestWorker(t *testing.T, sp *Super, fh *fakeHerdr, name, session, screen string) (pane string) {
	t.Helper()
	ws := "ws-" + name
	pane = fh.add(ws, name, name, "claude", sp.s.home)
	fh.mu.Lock()
	fh.panes[pane].screen = screen
	if session != "" {
		fh.panes[pane].sessionPath = true
		fh.panes[pane].log = "/test/" + session + ".jsonl"
	}
	fh.mu.Unlock()
	sp.mu.Lock()
	sp.st.Workers[name] = &Worker{
		Name: name, Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "idle", CreatedBy: "collie", Session: session,
		PaneID: pane, WorkspaceID: ws, CreatedAt: sp.now(),
	}
	sp.threadLocked(mainThread).Subscribers = append(sp.threadLocked(mainThread).Subscribers, name)
	sp.mu.Unlock()
	return pane
}

func TestCaptureTerminalTailBoundsAndLines(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	pane := fh.add("ws-bounds", "w", "w", "claude", sp.s.home)

	// Trailing newlines are trimmed and lines are counted from the kept text.
	fh.panes[pane].screen = "line one\nline two\n\n"
	text, lines, err := sp.s.captureTerminalTail(context.Background(), pane)
	if err != nil {
		t.Fatal(err)
	}
	if text != "line one\nline two" || lines != 2 {
		t.Fatalf("trim/count = %q %d", text, lines)
	}

	// Byte cap: keep the tail (newest output), not the head. A unique marker
	// at the very end must survive while the head is dropped, with no half rune.
	headMarker := "FIRST-LINE-MARKER"
	tailMarker := "LAST-LINE-MARKER final error"
	fh.panes[pane].screen = headMarker + "\n" + strings.Repeat("汉字内容\n", terminalTailMaxBytes/3) + tailMarker
	text, lines, err = sp.s.captureTerminalTail(context.Background(), pane)
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > terminalTailMaxBytes {
		t.Fatalf("tail length %d exceeds cap %d", len(text), terminalTailMaxBytes)
	}
	if !strings.HasSuffix(text, tailMarker) {
		t.Fatalf("newest tail was clipped away: %q", text)
	}
	if strings.Contains(text, headMarker) {
		t.Fatal("head marker must be dropped when the screen exceeds the byte cap")
	}
	if strings.ContainsRune(text, '�') {
		t.Fatal("clipping cut a rune in half and left a replacement character")
	}
	if lines != strings.Count(text, "\n")+1 {
		t.Fatalf("line count %d does not match text", lines)
	}

	// clipTailBytes directly: multibyte boundary and line alignment.
	direct := clipTailBytes("start\n"+strings.Repeat("界", terminalTailMaxBytes)+"\nend", terminalTailMaxBytes)
	if len(direct) > terminalTailMaxBytes {
		t.Fatalf("direct clip length %d over cap", len(direct))
	}
	if !strings.HasSuffix(direct, "end") || strings.ContainsRune(direct, '�') {
		t.Fatalf("direct clip lost the tail or split a rune: %q", direct)
	}
	if under := clipTailBytes("short", terminalTailMaxBytes); under != "short" {
		t.Fatalf("clipTailBytes altered an in-budget string: %q", under)
	}

	// A missing pane is not an error worth keeping: callers decide on empty.
	if _, _, err := sp.s.captureTerminalTail(context.Background(), "ws-gone:p1"); err == nil {
		t.Fatal("expected an error for a missing pane")
	}
}

func TestTerminalTailSaveLoadMetaAndUpsert(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	key := "|claude|sess-save"
	at := time.Date(2026, 12, 9, 20, 14, 32, 0, time.UTC)

	if err := sp.s.saveTerminalTail(key, "first screen", terminalTailReasonStopped, 2, at); err != nil {
		t.Fatal(err)
	}
	tail, err := sp.s.loadTerminalTail(key)
	if err != nil || tail == nil || tail.Text != "first screen" || tail.Reason != terminalTailReasonStopped ||
		tail.Lines != 2 || !tail.CapturedAt.Equal(at) {
		t.Fatalf("load = %+v, err %v", tail, err)
	}

	// Upsert replaces the previous capture for the same session.
	later := at.Add(time.Minute)
	if err := sp.s.saveTerminalTail(key, "second screen", terminalTailReasonHibernated, 5, later); err != nil {
		t.Fatal(err)
	}
	tail, _ = sp.s.loadTerminalTail(key)
	if tail.Text != "second screen" || tail.Reason != terminalTailReasonHibernated || tail.Lines != 5 {
		t.Fatalf("upsert did not replace: %+v", tail)
	}

	other := "|codex|sess-other"
	if err := sp.s.saveTerminalTail(other, "other screen", terminalTailReasonStopped, 1, later); err != nil {
		t.Fatal(err)
	}
	metas := sp.s.terminalTailMetas([]string{key, other, "|agy|missing"})
	if len(metas) != 2 {
		t.Fatalf("metas = %v, want 2 entries", metas)
	}
	if m := metas[key]; m.Lines != 5 || m.Reason != terminalTailReasonHibernated || !m.CapturedAt.Equal(later) {
		t.Fatalf("meta mismatch: %+v", m)
	}
	if _, ok := metas["|agy|missing"]; ok {
		t.Fatal("missing session must not produce metadata")
	}
}

func TestWorkerGCHibernatesWithTerminalTail(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	const marker = "FAIL: TestAuthRefresh expired token\n[codex] error: API auth token expired"
	pane := tailTestWorker(t, sp, fh, "w-tail", "sess-tail", workerIdleScreen("claude")+"\n"+marker)
	sp.mu.Lock()
	sp.st.Workers["w-tail"].CreatedAt = now.Add(-150 * time.Minute)
	sp.mu.Unlock()

	if n := sp.runWorkerGC(context.Background(), nil, nil, now, workerGCOpts{reason: "idle"}); n != 1 {
		t.Fatal("expected one hibernation")
	}
	fh.mu.Lock()
	_, paneOpen := fh.panes[pane]
	fh.mu.Unlock()
	if paneOpen {
		t.Fatal("pane was not closed after hibernation")
	}
	key, ok := terminalTailKey("", "claude", "sess-tail")
	if !ok {
		t.Fatal("tail key rejected")
	}
	tail, err := sp.s.loadTerminalTail(key)
	if err != nil {
		t.Fatal(err)
	}
	if tail == nil || !strings.Contains(tail.Text, marker) {
		t.Fatalf("tail not persisted: %+v", tail)
	}
	if tail.Reason != terminalTailReasonHibernated || !tail.CapturedAt.Equal(now) || tail.Lines == 0 {
		t.Fatalf("tail metadata mismatch: %+v", tail)
	}
}

func TestWorkerGCFailsafeKeepsPaneWhenTailReadFails(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	pane := tailTestWorker(t, sp, fh, "w-safe", "sess-safe", workerIdleScreen("claude")+"\nevidence line")
	sp.mu.Lock()
	sp.st.Workers["w-safe"].CreatedAt = now.Add(-150 * time.Minute)
	sp.mu.Unlock()

	// The first pane.read (the stop-view probe) succeeds; the second one
	// (the tail capture) fails, so the pane must stay open.
	entered := make(chan struct{}, 8)
	fh.mu.Lock()
	fh.readEntered = entered
	fh.mu.Unlock()
	go func() {
		<-entered
		fh.mu.Lock()
		fh.readError = errHangUp
		fh.mu.Unlock()
	}()

	if n := sp.runWorkerGC(context.Background(), nil, nil, now, workerGCOpts{reason: "idle"}); n != 0 {
		t.Fatal("failed tail capture must abort hibernation")
	}
	sp.mu.Lock()
	w := sp.st.Workers["w-safe"]
	notEnded := !w.Ended && w.PaneID == pane
	sp.mu.Unlock()
	if !notEnded {
		t.Fatalf("worker was ended despite capture failure: %+v", w)
	}
	fh.mu.Lock()
	_, paneOpen := fh.panes[pane]
	fh.mu.Unlock()
	if !paneOpen {
		t.Fatal("fail-safe violated: pane closed without a persisted tail")
	}
	key, _ := terminalTailKey("", "claude", "sess-safe")
	if tail, _ := sp.s.loadTerminalTail(key); tail != nil {
		t.Fatalf("no tail row expected after capture failure: %+v", tail)
	}
}

func TestStopWorkerPersistsTerminalTail(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	const marker = "sh scripts/check.sh\nok go vet passed"
	pane := tailTestWorker(t, sp, fh, "w-stop", "sess-stop", workerIdleScreen("claude")+"\n"+marker)

	if err := sp.s.stopWorker(context.Background(), "w-stop"); err != nil {
		t.Fatalf("stopWorker: %v", err)
	}
	fh.mu.Lock()
	_, paneOpen := fh.panes[pane]
	fh.mu.Unlock()
	if paneOpen {
		t.Fatal("stop did not close the pane")
	}
	key, ok := terminalTailKey("", "claude", "sess-stop")
	if !ok {
		t.Fatal("tail key rejected")
	}
	tail, err := sp.s.loadTerminalTail(key)
	if err != nil {
		t.Fatal(err)
	}
	if tail == nil || !strings.Contains(tail.Text, marker) || tail.Reason != terminalTailReasonStopped {
		t.Fatalf("stopped tail mismatch: %+v", tail)
	}
}

func TestHistoryTailMetadataAndEndpoint(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 9, 19, 40, 11, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// A fresh record without a tail: metadata stays zero and the tail API 404s.
	old := &Ended{Kind: "claude", Cwd: sp.s.home, Session: "sess-old", Ended: now.Add(-time.Hour)}
	sp.s.remember(old)
	if old.ID == "" {
		t.Fatal("remember did not assign an id")
	}

	// A stopped session with a persisted tail, in both history stores.
	sp.s.recordStopped(&Ended{Kind: "codex", Machine: "node-1", Cwd: "/work", Session: "sess-new", Ended: now})
	lcKey, ok := terminalTailKey("node-1", "codex", "sess-new")
	if !ok {
		t.Fatal("lifecycle tail key rejected")
	}
	if err := sp.s.saveTerminalTail(lcKey, "tail body", terminalTailReasonStopped, 4, now); err != nil {
		t.Fatal(err)
	}
	ended := &Ended{Kind: "codex", Machine: "node-1", Cwd: "/work", Session: "sess-new", Ended: now}
	sp.s.remember(ended)

	// /api/history carries only metadata, never the text.
	w := httptest.NewRecorder()
	sp.s.listHistory(w, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("listHistory: %d %s", w.Code, w.Body)
	}
	var list struct {
		Sessions []*Ended `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var found *Ended
	for _, e := range list.Sessions {
		if e.Session == "sess-new" {
			found = e
		}
		if strings.Contains(w.Body.String(), "tail body") {
			t.Fatal("history list must not embed tail text")
		}
	}
	if found == nil || !found.TailCapturedAt.Equal(now) || found.TailReason != terminalTailReasonStopped || found.TailLines != 4 {
		t.Fatalf("tail metadata missing in list: %+v", found)
	}

	// Ended-record id resolves to the tail.
	req := httptest.NewRequest(http.MethodGet, "/api/history/x/tail", nil)
	req.SetPathValue("id", ended.ID)
	rec := httptest.NewRecorder()
	sp.s.getHistoryTail(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("getHistoryTail by ended id: %d %s", rec.Code, rec.Body)
	}
	var payload struct {
		Text   string    `json:"text"`
		Reason string    `json:"reason"`
		Lines  int       `json:"lines"`
		At     time.Time `json:"captured_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Text != "tail body" || payload.Reason != terminalTailReasonStopped || payload.Lines != 4 || !payload.At.Equal(now) {
		t.Fatalf("tail payload mismatch: %+v", payload)
	}

	// Lifecycle id resolves the same row.
	lcReq := httptest.NewRequest(http.MethodGet, "/api/history/x/tail", nil)
	lcReq.SetPathValue("id", lifecycleID(lcKey))
	lcRec := httptest.NewRecorder()
	sp.s.getHistoryTail(lcRec, lcReq)
	if lcRec.Code != http.StatusOK {
		t.Fatalf("getHistoryTail by lifecycle id: %d %s", lcRec.Code, lcRec.Body)
	}

	// The lifecycle detail itself now exposes the metadata columns.
	detail := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, sessionLifecyclePath+"/"+lifecycleID(lcKey), nil)
	req2.SetPathValue("id", lifecycleID(lcKey))
	sp.s.getLifecycle(detail, req2)
	if detail.Code != http.StatusOK {
		t.Fatalf("getLifecycle: %d %s", detail.Code, detail.Body)
	}
	var row sessionLifecycle
	if err := json.Unmarshal(detail.Body.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	if row.TailReason != terminalTailReasonStopped || row.TailLines != 4 || row.TailCapturedAt.IsZero() {
		t.Fatalf("lifecycle detail tail columns mismatch: %+v", row)
	}

	// Old records and unknown ids get a 404, driving the frontend empty state.
	miss := httptest.NewRecorder()
	missReq := httptest.NewRequest(http.MethodGet, "/api/history/x/tail", nil)
	missReq.SetPathValue("id", old.ID)
	sp.s.getHistoryTail(miss, missReq)
	if miss.Code != http.StatusNotFound {
		t.Fatalf("missing tail = %d, want 404", miss.Code)
	}
	unknown := httptest.NewRecorder()
	unknownReq := httptest.NewRequest(http.MethodGet, "/api/history/x/tail", nil)
	unknownReq.SetPathValue("id", "does-not-exist")
	sp.s.getHistoryTail(unknown, unknownReq)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404", unknown.Code)
	}
}

func TestTerminalTailPruneAndExplicitDeletes(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	keepKey, _ := terminalTailKey("", "claude", "sess-keep")
	freshOrphan := "|codex|sess-fresh-orphan"
	oldOrphan := "|agy|sess-old-orphan"
	if err := sp.s.saveTerminalTail(keepKey, "kept", terminalTailReasonStopped, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := sp.s.saveTerminalTail(freshOrphan, "fresh", terminalTailReasonStopped, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := sp.s.saveTerminalTail(oldOrphan, "old", terminalTailReasonHibernated, 1, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// remember() prunes: the referenced tail stays, the fresh orphan is inside
	// the grace window, the stale orphan is gone.
	sp.s.remember(&Ended{Kind: "claude", Cwd: sp.s.home, Session: "sess-keep", Ended: now})
	if t1, _ := sp.s.loadTerminalTail(keepKey); t1 == nil {
		t.Fatal("referenced tail was pruned")
	}
	if t2, _ := sp.s.loadTerminalTail(freshOrphan); t2 == nil {
		t.Fatal("fresh orphan tail was pruned inside the grace window")
	}
	if t3, _ := sp.s.loadTerminalTail(oldOrphan); t3 != nil {
		t.Fatal("stale orphan tail survived pruning")
	}

	// forgetSession drops the tail when the session goes live again.
	sp.s.forgetSession("claude", "", "sess-keep")
	if t1, _ := sp.s.loadTerminalTail(keepKey); t1 != nil {
		t.Fatalf("forgetSession left tail behind: %+v", t1)
	}

	// deleteHistory removes the tail of the removed record.
	delKey, _ := terminalTailKey("", "codex", "sess-del")
	if err := sp.s.saveTerminalTail(delKey, "doomed", terminalTailReasonStopped, 1, now); err != nil {
		t.Fatal(err)
	}
	e := &Ended{Kind: "codex", Cwd: sp.s.home, Session: "sess-del", Ended: now}
	sp.s.remember(e)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/history/x/delete", nil)
	req.SetPathValue("id", e.ID)
	sp.s.deleteHistory(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("deleteHistory: %d %s", w.Code, w.Body)
	}
	if tail, _ := sp.s.loadTerminalTail(delKey); tail != nil {
		t.Fatalf("deleteHistory left tail behind: %+v", tail)
	}
}
