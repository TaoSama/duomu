package duomu

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	codexTurnStarted = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"1"}}` + "\n"
	codexTurnEnded   = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1"}}` + "\n"
	codexTurnAborted = `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"1"}}` + "\n"
)

func codexAssistantLine(text string) string {
	return `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}}` + "\n"
}

// openTurnWorker is a hub with one Codex pane whose log the test writes.
func openTurnWorker(t *testing.T, w *Worker) (sp *Super, h *extHost, write func(string)) {
	t.Helper()
	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	sp, h, _ = newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}
	f.panes[pane].screen = "❯"
	w.Kind, w.PaneID, w.Session = "codex", pane, "open-turn"
	sp.st.Workers[w.Name] = w
	return sp, h, func(body string) {
		writeFiles(t, s.home, map[string]string{"sessions/2026/12/12/rollout-fixture-open-turn.jsonl": body})
	}
}

// A new session's screen can rest before Codex answers its first request. The
// request stays open until the log ends the turn, and only its answer goes out.
func TestCodexConversationWaitsForOpenTurn(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	for _, tc := range []struct {
		name, during, end, want string
	}{
		{name: "nothing written yet", end: codexAssistantLine("the answer") + codexTurnEnded, want: "the answer"},
		{name: "a progress line", during: codexAssistantLine("looking"), end: codexAssistantLine("the answer") + codexTurnEnded, want: "the answer"},
		{name: "aborted without an answer", end: codexTurnAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conv := larkxID + ":c_open"
			w := &Worker{Name: "larkx-open", Thread: "ext:" + conv, Conv: conv, Status: "done"}
			sp, h, write := openTurnWorker(t, w)
			seedTestConv(h.store, &InboxConv{ID: conv, Ext: larkxID, Chat: "c_open", Name: "示例"})
			request := sp.Ingest(larkSource, w.Thread, "owner", "request", "", w.Name, "ask")
			request.LarkRequest = &larkRequest{Actor: larkOwner}
			w.ConvTrigger = request.ID
			log := codexTurnStarted + strings.Replace(emptyTurnRollout, "#t2", "#"+request.ID, 1) + tc.during
			write(log)
			errors := func() (n int) {
				for _, e := range sp.st.Entries {
					if e.Tone == "error" {
						n++
					}
				}
				return n
			}

			sp.workerSettled(t.Context(), w, false)
			if w.ConvTrigger != request.ID || w.Background == nil || errors() != 0 || len(h.store.outs("conv = ?", conv)) != 0 {
				t.Fatalf("open turn settled: trigger=%q background=%v errors=%d", w.ConvTrigger, w.Background, errors())
			}

			write(log + tc.end)
			w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
			sp.workerSettled(t.Context(), w, false)
			outs := h.store.outs("conv = ?", conv)
			if tc.want == "" {
				if len(outs) != 0 || errors() != 1 {
					t.Fatalf("aborted turn: outs=%d errors=%d, want one notice", len(outs), errors())
				}
				return
			}
			if len(outs) != 1 || !strings.Contains(outs[0].Text, tc.want) || errors() != 0 {
				t.Fatalf("finished turn: outs=%+v errors=%d", outs, errors())
			}
		})
	}
}

func TestRemoteOpenTurnKeepsRequest(t *testing.T) {
	f := newBotTestFixture(t)
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/panes/pane/last" {
			w.Header().Set(nodeTurnOpenHeader, "1")
			if r.URL.Query().Get("trigger") == "" { // nothing written yet
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "no transcript"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"trigger": r.URL.Query().Get("trigger"), "no_reply": true})
			return
		}
		http.NotFound(w, r)
	})
	f.sp.s.herdr, _ = remoteNode(t, f.terminal, node, true)
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "ask", Sender: botOwner, Text: "hello"})
	request := f.sp.st.Triggers[0]
	w := &Worker{Name: "bot-open", Thread: request.Thread, PaneID: "pane@mac",
		Conv: convID(larkBotID, botDM), ConvTrigger: request.ID, Status: "done"}
	f.sp.st.Workers[w.Name] = w
	before := len(f.sp.st.Entries)
	f.sp.workerSettled(t.Context(), w, false)
	if w.ConvTrigger != request.ID || w.Background == nil || len(f.sp.st.Entries) != before {
		t.Fatalf("remote open turn settled: %+v", w)
	}
	if got := workerDisplayStatus(w); got != "waiting" {
		t.Errorf("shown as %q, want waiting", got)
	}
	if reply := f.sp.convLastReplyDetails(t.Context(), w, ""); !reply.running {
		t.Errorf("a turn without a request id = %+v, want running", reply)
	}
}

// The reported order: the session starts, the request goes in, the screen rests
// 8 seconds into the turn, works again, and rests for good once it has answered.
// Each status is seen through the regular tick, on its own clock.
func TestCodexFirstAnswerSurvivesStartupRest(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	opened := time.Now().Truncate(time.Minute)
	at := func(sec int) time.Time { return opened.Add(time.Duration(sec) * time.Second) }
	now := at(0)
	conv := larkxID + ":c_first"
	w := &Worker{Name: "larkx-first", Thread: "ext:" + conv, Conv: conv, Status: "working", CreatedAt: at(0), TurnAt: at(16)}
	sp, h, write := openTurnWorker(t, w)
	sp.nowFn = func() time.Time { return now }
	seedTestConv(h.store, &InboxConv{ID: conv, Ext: larkxID, Chat: "c_first", Name: "示例"})
	request := sp.Ingest(larkSource, w.Thread, "owner", "request", "", w.Name, "ask")
	request.Status, request.LarkRequest = "delivered", &larkRequest{Actor: larkOwner}
	w.ConvTrigger, w.ConvStartedAt = request.ID, at(16)
	log := codexTurnStarted + strings.Replace(emptyTurnRollout, "#t2", "#"+request.ID, 1)
	write(log)

	step := func(sec int, status string) {
		t.Helper()
		now = at(sec)
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: w.Kind, Session: w.Session, Status: status}}
		sp.mu.Lock()
		fin, _, _, _ := sp.tickWorkersLocked(now, false, map[string]*Worker{}, live, map[string]bool{"": true}, map[string]bool{}, map[string]bool{})
		sp.mu.Unlock()
		for _, r := range fin {
			sp.workerSettled(t.Context(), r.w, false)
		}
	}
	quiet := func(when string) {
		t.Helper()
		for _, e := range sp.st.Entries {
			if e.Tone == "error" {
				t.Fatalf("%s: %s", when, e.Text)
			}
		}
		if outs := h.store.outs("conv = ?", conv); len(outs) != 0 || w.ConvTrigger != request.ID {
			t.Fatalf("%s: sent %d, request %q", when, len(outs), w.ConvTrigger)
		}
	}
	step(23, "idle")
	step(29, "idle")
	quiet("rested during the turn")
	sp.mu.Lock()
	_, _, showing := sp.prepareConvProgressLocked(w.Name, at(16+41))
	sp.mu.Unlock()
	if !showing {
		t.Error("the chat should still show that the request is being worked on")
	}
	step(40, "working")
	quiet("working again")
	write(log + codexAssistantLine("the answer") + codexTurnEnded)
	for _, sec := range []int{78, 84, 90, 96} {
		step(sec, "idle")
	}
	outs := h.store.outs("conv = ?", conv)
	if len(outs) != 1 || !strings.HasPrefix(outs[0].Text, "the answer") || outs[0].Trigger != request.ID || outs[0].Conv != conv {
		t.Fatalf("sent %d, want the answer once: %+v", len(outs), outs)
	}
}

// An ordinary worker's report to the Router waits for the same mark.
func TestCodexWorkerReportsOnlyFinishedTurn(t *testing.T) {
	w := &Worker{Name: "worker-open", Thread: mainThread, Status: "idle"}
	sp, _, write := openTurnWorker(t, w)
	write(codexTurnStarted + emptyTurnRollout + codexAssistantLine("looking"))
	sp.workerSettled(t.Context(), w, false)
	if len(sp.st.Triggers) != 0 || w.Background == nil {
		t.Fatalf("open turn reported: %+v", sp.st.Triggers)
	}
	write(codexTurnStarted + emptyTurnRollout + codexAssistantLine("looking") + codexAssistantLine("finished") + codexTurnEnded)
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.workerSettled(t.Context(), w, false)
	if len(sp.st.Triggers) != 1 || !strings.Contains(sp.st.Triggers[0].Text, "finished") {
		t.Fatalf("finished turn = %+v, want one report", sp.st.Triggers)
	}
}
