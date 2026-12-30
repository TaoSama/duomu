package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const emptyTurnRollout = `{"type":"session_meta","payload":{"cwd":"/tmp"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"[collie] 1 new event\n\n#t2 · ext:larkx · 10:00\n  question"}]}}
`

func TestLastMessageMarksCurrentTurnWithoutReply(t *testing.T) {
	s, _, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	writeFiles(t, s.home, map[string]string{
		"sessions/2026/12/12/rollout-fixture-empty-turn.jsonl": emptyTurnRollout,
	})

	req := httptest.NewRequest(http.MethodGet,
		"/api/panes/"+pane+"/last?screen=0&session=empty-turn&trigger=t2", nil)
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	s.lastMessage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty current turn status = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		Text    string `json:"text"`
		Trigger string `json:"trigger"`
		NoReply bool   `json:"no_reply"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Text != "" || out.Trigger != "t2" || !out.NoReply {
		t.Fatalf("empty current turn response = %+v, want verified no_reply", out)
	}
}

func TestLastMessageMarksCodexTurn(t *testing.T) {
	s, _, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	for body, want := range map[string]turnState{
		codexTurnStarted + emptyTurnRollout:                    turnOpen,
		codexTurnStarted + emptyTurnRollout + codexTurnEnded:   turnUnmarked,
		codexTurnStarted + emptyTurnRollout + codexTurnAborted: turnCut,
	} {
		writeFiles(t, s.home, map[string]string{"sessions/2026/12/12/rollout-fixture-empty-turn.jsonl": body})
		req := httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/last?screen=0&session=empty-turn&trigger=t2", nil)
		req.SetPathValue("id", pane)
		rec := httptest.NewRecorder()
		s.lastMessage(rec, req)
		// An older hub reads only the body, which is the same either way.
		if got := turnState(rec.Header().Get(nodeTurnHeader)); got != want || !strings.Contains(rec.Body.String(), `"no_reply":true`) {
			t.Errorf("turn header = %q, want %q; body %s", got, want, rec.Body.String())
		}
	}
}

func TestConvWorkerEmptyTurnReportsNoAnswer(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}

	conv := larkxID + ":c_empty"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "c_empty", Name: "空轮示例"}
	h.store.mu.Unlock()
	w := &Worker{Name: "larkx-empty", Kind: "codex", Thread: thread, PaneID: pane,
		Session: "empty-turn", Conv: conv, Status: "done"}
	request := sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask")
	request.LarkRequest = &larkRequest{Actor: larkOwner}
	w.ConvTrigger = request.ID
	writeFiles(t, s.home, map[string]string{
		"sessions/2026/12/12/rollout-fixture-empty-turn.jsonl": strings.Replace(emptyTurnRollout, "#t2", "#"+request.ID, 1),
	})
	sp.st.Workers[w.Name] = w
	f.panes[pane].screen = "Worked for 3s\n❯"

	sp.workerSettled(t.Context(), w, false)
	if outs := h.store.outs("conv = ?", conv); len(outs) != 0 {
		t.Fatalf("empty turn leaked %d message(s) to external chat: %+v", len(outs), outs)
	}
	sp.mu.Lock()
	entries := append([]*Entry(nil), sp.st.Entries...)
	sp.mu.Unlock()
	if len(entries) != 1 || entries[0].Tone != "error" ||
		!strings.Contains(entries[0].Text, "这条没有答上来") || strings.Contains(entries[0].Text, "没读到这一轮的完整记录") {
		t.Fatalf("empty turn notice = %+v, want a distinct no-answer error", entries)
	}
}

func TestRemoteEmptyTurnSettlementReportsNoAnswer(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	for _, tc := range []struct {
		name         string
		nodeTrigger  string
		omitTrigger  bool
		want, reject string
	}{
		{name: "matching trigger", want: "这条没有答上来", reject: "没读到这一轮的完整记录"},
		{name: "wrong trigger", nodeTrigger: "t-other", want: "没读到这一轮的完整记录", reject: "这条没有答上来"},
		{name: "missing trigger", omitTrigger: true, want: "没读到这一轮的完整记录", reject: "这条没有答上来"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBotTestFixture(t)
			node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/panes/pane/last" {
					out := map[string]any{"no_reply": true}
					if !tc.omitTrigger {
						out["trigger"] = tc.nodeTrigger
						if tc.nodeTrigger == "" {
							out["trigger"] = r.URL.Query().Get("trigger")
						}
					}
					writeJSON(w, http.StatusOK, out)
					return
				}
				http.NotFound(w, r)
			})
			f.sp.s.herdr, _ = remoteNode(t, f.terminal, node, true)
			botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "ask", Sender: botOwner, Text: "hello"})
			request := f.sp.st.Triggers[0]
			w := &Worker{Name: "bot-empty", Thread: request.Thread, PaneID: "pane@mac",
				Conv: convID(larkBotID, botDM), ConvTrigger: request.ID, Status: "done"}
			f.sp.st.Workers[w.Name] = w

			f.sp.workerSettled(t.Context(), w, false)
			if outs := f.h.store.outs("conv = ?", w.Conv); len(outs) != 0 {
				t.Fatalf("remote empty turn leaked %d message(s): %+v", len(outs), outs)
			}
			f.sp.mu.Lock()
			entries := append([]*Entry(nil), f.sp.st.Entries...)
			f.sp.mu.Unlock()
			if len(entries) == 0 {
				t.Fatal("remote empty turn produced no error notice")
			}
			last := entries[len(entries)-1]
			if last.Tone != "error" || !strings.Contains(last.Text, tc.want) || strings.Contains(last.Text, tc.reject) {
				t.Fatalf("remote empty turn notice = %q, want %q and not %q", last.Text, tc.want, tc.reject)
			}
		})
	}
}
