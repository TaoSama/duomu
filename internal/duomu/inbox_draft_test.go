package duomu

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInboxDraftViaRouterNeverAutoSends(t *testing.T) {
	sp, h, dir := newExtTestHub(t)

	// Seed a Feishu conversation with a recent message.
	now := time.Now()
	c := InboxConv{ID: "fake:g2", Ext: "fake", Chat: "g2", Name: "发布值班群", Kind: "group", LastAt: now, On: true, Handler: handlerCollie}
	h.store.mu.Lock()
	h.store.convs[c.ID] = &c
	h.store.putConvLocked(&c)
	h.store.mu.Unlock()
	h.store.addMsg(InboxMsg{ID: "m1", Conv: c.ID, At: now.Add(-2 * time.Minute), SenderName: "参与者", Text: "@你 今晚 20:00 灰度帮忙盯下？"})

	// Request AI draft (refining with shorter tone + hub-uploaded image context).
	upDir := filepath.Join(dir, "uploads", "20261127")
	if err := os.MkdirAll(upDir, 0o700); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(upDir, "ref.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G'}, 0o600); err != nil {
		t.Fatal(err)
	}
	reqBytes, _ := json.Marshal(map[string]any{
		"id":            "fake:g2",
		"hint":          "说我会在线盯监控",
		"tone":          "shorter",
		"current_draft": "好的，今晚八点我会全程关注灰度情况并随时同步。",
		"files":         []string{imgPath},
	})
	rec := httptest.NewRecorder()
	sp.s.inboxDraftStart(rec, httptest.NewRequest("POST", "/api/inbox/draft", bytes.NewReader(reqBytes)))
	if rec.Code != 200 {
		t.Fatalf("POST /api/inbox/draft: %d %s", rec.Code, rec.Body)
	}
	var started inboxDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.ID == "" || started.Status != "pending" || started.Via != "Duomu" {
		t.Fatalf("unexpected draft start: %+v", started)
	}
	// Verify trigger targets Collie Router with Action=respond and instructs draft-only reply.
	sp.mu.Lock()
	var trig *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == inboxDraftSource && tr.Ref == started.ID {
			trig = tr
			break
		}
	}
	entriesBefore := len(sp.st.Entries)
	sp.mu.Unlock()
	if trig == nil {
		t.Fatalf("no inbox-draft trigger created")
	}
	if trig.Action != "respond" || trig.Thread != draftThreadPrefix+started.ID {
		t.Fatalf("unexpected trigger routing: %+v", trig)
	}
	prompt := sp.deliveryPrompt(routerName, "/opt/bin/collie", []*Trigger{trig}, larkDelivery{}, false, 100)
	if !strings.Contains(trig.Text, "更简短") || !strings.Contains(trig.Text, "今晚 20:00 灰度") || !strings.Contains(prompt, "/opt/bin/collie reply --thread "+draftThreadPrefix+started.ID+" <<'EOF'\n<草稿正文>\nEOF") || !strings.Contains(trig.Text, "ref.png") {
		t.Fatalf("draft prompt missing context, attachment, or reply command:\n%s", trig.Text)
	}
	// Verify busy-Router filtering prioritizes inbox-draft triggers.
	if got := fromHumanDelivery([]*Trigger{trig}, false); len(got) != 1 {
		t.Fatalf("fromHumanDelivery should include inbox-draft triggers")
	}

	// Simulate Router answering via `collie reply --thread draft:<id>`.
	replyBody, _ := json.Marshal(map[string]any{
		"thread": draftThreadPrefix + started.ID,
		"text":   "收到，今晚 20:00 我在线盯监控，有问题随时喊我。",
	})
	replyRec := httptest.NewRecorder()
	sp.s.superReply(replyRec, httptest.NewRequest("POST", "/api/super/reply", bytes.NewReader(replyBody)))
	if replyRec.Code != 200 {
		t.Fatalf("superReply for draft: %d %s", replyRec.Code, replyRec.Body)
	}

	// Poll GET /api/inbox/draft?id=... -> done with draft text.
	pollRec := httptest.NewRecorder()
	sp.s.inboxDraftGet(pollRec, httptest.NewRequest("GET", "/api/inbox/draft?id="+started.ID, nil))
	if pollRec.Code != 200 {
		t.Fatalf("GET /api/inbox/draft: %d %s", pollRec.Code, pollRec.Body)
	}
	var done inboxDraft
	if err := json.Unmarshal(pollRec.Body.Bytes(), &done); err != nil {
		t.Fatal(err)
	}
	if done.Status != "done" || done.Draft != "收到，今晚 20:00 我在线盯监控，有问题随时喊我。" {
		t.Fatalf("unexpected completed draft: %+v", done)
	}
	// Crucially: nothing was sent to the extension and nothing was appended to chat:main!
	if _, err := os.Stat(filepath.Join(dir, "ext", "fake", "data", "sent.jsonl")); err == nil {
		t.Fatalf("drafting must never auto-send to extension")
	}
	sp.mu.Lock()
	entriesAfter := len(sp.st.Entries)
	sp.mu.Unlock()
	if entriesAfter != entriesBefore {
		t.Fatalf("draft reply must not pollute chat:main entries (%d -> %d)", entriesBefore, entriesAfter)
	}
}

func TestRouterDocumentsInboxDraft(t *testing.T) {
	if !strings.Contains(routerDoc, "inbox-draft") || !strings.Contains(routerDoc, "draft:<id>") {
		t.Fatal("routerDoc must document inbox-draft / draft:<id> handling")
	}
}

type draftWorkerTest struct {
	sp       *Super
	h        *extHost
	herdr    *fakeHerdr
	worker   *Worker
	pane     *fakePane
	dir, log string
}

const draftWorkerLog = "sessions/2026/11/26/rollout-date-id.jsonl"

func newDraftWorkerTest(t *testing.T) *draftWorkerTest {
	t.Helper()
	s, f, pane := chatServer(t, 0, "codex")
	sp, h, dir := newExtTestHubOn(t, s)
	sp.transcripts, sp.lastScreen = map[string]*transcript{}, map[string]screenMark{}
	sp.unanswered = map[string]time.Time{}
	t.Setenv("CODEX_HOME", dir)
	w := &Worker{Name: "larkx-draft", Kind: "codex", PaneID: pane, Conv: "larkx:chat", Thread: "ext:larkx:chat", Status: "idle"}
	sp.st.Workers[w.Name] = w
	p := f.panes[pane]
	p.name, p.title, p.sim = w.Name, "Topic | me", true
	f.add("w-router", routerLabel, routerName, "codex", sp.routerCwd(""))
	conv := InboxConv{ID: w.Conv, Ext: larkxID, Chat: "chat", Worker: w.Name}
	h.store.mu.Lock()
	h.store.convs[conv.ID] = &conv
	h.store.mu.Unlock()
	log := strings.Replace(zstRollout, `"payload":{}`, `"payload":{"cwd":"/tmp"}`, 1) +
		`{"type":"turn_context","payload":{"model":"gpt-5","effort":"low"}}` + "\n"
	writeFiles(t, dir, map[string]string{
		"session_index.jsonl": `{"id":"id","thread_name":"Topic"}` + "\n",
		draftWorkerLog:        log,
	})
	return &draftWorkerTest{sp: sp, h: h, herdr: f, worker: w, pane: p, dir: dir, log: log}
}

func (f *draftWorkerTest) start(t *testing.T) string {
	t.Helper()
	rec := httptest.NewRecorder()
	f.sp.s.inboxDraftStart(rec, httptest.NewRequest("POST", "/api/inbox/draft", strings.NewReader(`{"id":"larkx:chat"}`)))
	var d inboxDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || d.Via != f.worker.Name || d.Status != "pending" {
		t.Fatalf("start returned %d %s", rec.Code, rec.Body)
	}
	return d.ID
}

// tick runs one full tick. A tick only waits a moment for the agent list and
// leaves a slower one to the next tick, so finish that list and tick again.
func (f *draftWorkerTest) tick(t *testing.T) {
	t.Helper()
	for {
		f.sp.tick(t.Context())
		f.sp.tickAgentPolls.mu.Lock()
		pending := slices.Collect(maps.Values(f.sp.tickAgentPolls.poll))
		f.sp.tickAgentPolls.mu.Unlock()
		if len(pending) == 0 {
			return
		}
		for _, poll := range pending {
			<-poll.done
		}
	}
}

func (f *draftWorkerTest) finish(t *testing.T, reply string) {
	t.Helper()
	f.tick(t) // observe the running turn before it finishes
	line, err := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{"type": "message", "role": "assistant",
			"content": []map[string]string{{"text": reply}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.log += string(line) + "\n" + codexTurnEnded
	writeFiles(t, f.dir, map[string]string{draftWorkerLog: f.log})
	f.pane.status = "done"
	f.tick(t)
	// A completed draft turn now parks through the same background wait as an
	// ordinary turn; expire the footer grace so the next tick settles it.
	f.sp.mu.Lock()
	if f.worker.Background != nil {
		f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	}
	f.sp.mu.Unlock()
	f.tick(t)
	f.tick(t) // let a coexisting conversation turn settle too
}

func (f *draftWorkerTest) restoreState(t *testing.T) {
	t.Helper()
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	saved, err := loadState(f.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	f.sp.st, f.worker = saved, saved.Workers[f.worker.Name]
	f.sp.transcripts = map[string]*transcript{}
}

func (f *draftWorkerTest) check(t *testing.T, id, status, text string, outCount int) {
	t.Helper()
	d, ok := f.h.getDraft(id)
	if (!ok && status != "") || (ok && (d.Status != status || d.Draft != text)) {
		t.Errorf("draft = %+v, want %q, %q", d, status, text)
	}
	if outs := f.h.store.outs("conv = ?", f.worker.Conv); len(outs) != outCount {
		t.Errorf("outbox entries = %d, want %d", len(outs), outCount)
	}
}

func TestInboxDraftDedicatedTurn(t *testing.T) {
	t.Run("previous turn finishes before draft is delivered", func(t *testing.T) {
		f := newDraftWorkerTest(t)
		f.pane.status, f.worker.Status = "working", "working"
		f.sp.mu.Lock()
		request := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "request", "", f.worker.Name, "ask")
		request.Status, f.worker.ConvTrigger = "delivered", request.ID
		f.sp.mu.Unlock()
		id := f.start(t)
		f.pane.status = "done"
		f.pane.detection = "● Previous final answer\n❯" // no background footer
		f.tick(t)
		// The completed turn parks in the background wait and the delivery gate
		// keeps the draft out of the pane while the conversation trigger is live.
		if f.worker.Background == nil || f.worker.ConvTrigger == "" {
			t.Fatalf("the overlapping completion must park and keep its trigger: bg=%+v conv=%q", f.worker.Background, f.worker.ConvTrigger)
		}
		f.check(t, id, "pending", "", 0)

		f.sp.mu.Lock()
		f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		f.sp.mu.Unlock()
		f.tick(t) // settle the conversation turn first
		outs := f.h.store.outs("conv = ?", f.worker.Conv)
		if len(outs) != 1 || !strings.Contains(outs[0].Text, "Two files.") {
			t.Fatalf("the previous turn's final answer must survive the draft overlap: %+v", outs)
		}
		// The draft is still pending review; only the conversation answer went out.
		f.check(t, id, "pending", "", 1)
	})
	t.Run("draft finishes after timeout and restart", func(t *testing.T) {
		f := newDraftWorkerTest(t)
		id := f.start(t)
		f.tick(t)
		f.tick(t)
		f.h.draftMu.Lock()
		f.h.drafts[id].CreatedAt = time.Now().Add(-draftTimeout - time.Second)
		f.h.draftMu.Unlock()
		f.check(t, id, "error", "", 0)
		f.h.draftMu.Lock()
		clear(f.h.drafts)
		f.h.draftMu.Unlock()
		f.sp.flush()
		f.restoreState(t)
		tr := f.sp.st.trigger(f.worker.DraftTrigger)
		if tr == nil || tr.Ref != id || tr.Status != "delivered" {
			t.Fatalf("persisted draft turn = %+v, want delivered trigger for %s", tr, id)
		}
		f.finish(t, "Late draft.")
		f.check(t, id, "", "", 0)
	})
	t.Run("draft settles on cancellation", func(t *testing.T) {
		f := newDraftWorkerTest(t)
		id := f.start(t)
		f.tick(t)
		f.pane.status = "blocked"
		f.tick(t)
		f.pane.status = "idle"
		f.tick(t)
		f.check(t, id, "error", "", 0)
		f.restoreState(t)
		if f.worker.DraftTrigger != "" {
			t.Fatalf("cancelled draft remains attached: %s", f.worker.DraftTrigger)
		}
	})
}

func TestInboxDraftClearSurvivesRestartBeforeFlush(t *testing.T) {
	f := newDraftWorkerTest(t)
	id := f.start(t)
	f.tick(t)
	f.finish(t, "Draft for review.")
	f.check(t, id, "done", "Draft for review.", 0)
	f.restoreState(t) // no flush after the draft settled
	if f.worker.DraftTrigger != "" || f.worker.Status != "done" {
		t.Fatalf("restarted worker has draft %q and status %q", f.worker.DraftTrigger, f.worker.Status)
	}
	f.sp.Ingest("router", f.worker.Thread, routerName, "ordinary", "", f.worker.Name, "")
	f.tick(t)
	if len(f.pane.said) != 2 || !strings.Contains(f.pane.said[1], "ordinary") {
		t.Fatalf("ordinary turn not delivered after restart: %q", f.pane.said)
	}
	f.finish(t, "Ordinary reply.")
	f.check(t, id, "done", "Draft for review.", 0)
}

func TestInboxDraftDedicatedTurnsAreSeparate(t *testing.T) {
	f := newDraftWorkerTest(t)
	first, second := f.start(t), f.start(t)
	f.tick(t)
	if len(f.pane.said) != 1 || !strings.Contains(f.pane.said[0], first) || strings.Contains(f.pane.said[0], second) {
		t.Fatalf("first prompt contains wrong drafts: %q", f.pane.said)
	}
	f.finish(t, "First draft.")
	f.check(t, first, "done", "First draft.", 0)
	f.check(t, second, "pending", "", 0)
	if len(f.pane.said) != 2 || !strings.Contains(f.pane.said[1], second) || strings.Contains(f.pane.said[1], first) {
		t.Fatalf("second prompt contains wrong drafts: %q", f.pane.said)
	}
	f.finish(t, "Second draft.")
	f.check(t, second, "done", "Second draft.", 0)
}

func TestInboxDraftRestoredWorkingTurnKeepsDraft(t *testing.T) {
	f := newDraftWorkerTest(t)
	id := f.start(t)
	f.tick(t)
	f.herdr.mu.Lock()
	delete(f.herdr.panes, f.worker.PaneID)
	f.herdr.mu.Unlock()
	f.tick(t)
	f.herdr.mu.Lock()
	f.herdr.panes[f.worker.PaneID] = f.pane
	f.herdr.mu.Unlock()
	f.tick(t)
	f.finish(t, "Restored draft reply.")
	f.check(t, id, "done", "Restored draft reply.", 0)
	if f.worker.DraftTrigger != "" {
		t.Fatalf("restored worker still owns a finished draft: %s", f.worker.DraftTrigger)
	}
}
