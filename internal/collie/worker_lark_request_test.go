package collie

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestResumedWorkerReportsQuoteOriginalFeishuRequest(t *testing.T) {
	for _, tc := range []struct {
		name, source, chat, kind, topic, mode string
		settled                               bool
	}{
		{name: "bot DM", source: larkBotSource, chat: botDM, kind: "dm"},
		{name: "account DM", source: larkSource, chat: "dm", kind: "dm", mode: "quote"},
		{name: "account group", source: larkSource, chat: "group", kind: chatGroup, mode: "quote"},
		{name: "account group topic", source: larkSource, chat: "group", kind: chatGroup, topic: "topic-a", mode: "comment", settled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBotTestFixture(t)
			sp := f.sp
			peer := f.bot
			yes, no := true, false
			msg := extproto.Message{ID: "original-message", ChatID: tc.chat, ChatKind: tc.kind, Thread: tc.topic, Sender: botOwner, Text: "/ai start work"}
			if tc.source == larkSource {
				peer = f.account
				msg.Owner, msg.OtherMention = &yes, &no
			}
			botReceive(t, peer, msg)
			requests := extTriggers(sp, tc.source)
			if len(requests) != 1 {
				t.Fatalf("incoming requests: %+v", requests)
			}
			original := requests[0]
			original.At = time.Now().Add(-90 * time.Second)
			wrongThread := ""
			if tc.topic != "" {
				msg.ID, msg.Thread = "other-topic-message", "topic-b"
				botReceive(t, peer, msg)
				other := extTriggers(sp, tc.source)
				if len(other) != 2 || other[1].Thread == original.Thread {
					t.Fatalf("expected a second topic in the same group: %+v", other)
				}
				wrongThread = other[1].Thread
			} else if tc.source == larkBotSource {
				f.openGroup(t)
				wrongThread = larkBotSource + ":" + botGroup
			}

			setupLarkWorkerCLI(t, sp)
			const worker = "feishu-worker"
			if wrongThread != "" {
				local := sp.Ingest("chat", mainThread, "you", "unrelated", "", "", "")
				if err := cliSpawn([]string{"--re", local.ID, "--name", worker, "invalid dispatch"}); err == nil || !strings.Contains(err.Error(), "not a Feishu request event") {
					t.Fatalf("expected invalid request error, got %v", err)
				}
			}
			if err := cliSpawn([]string{"--kind", "claude", "--name", worker, "--re", "#" + original.ID, "start work"}); err != nil {
				t.Fatal(err)
			}
			sp.mu.Lock()
			sp.st.Workers[worker].Session = "test-session"
			sp.mu.Unlock()
			if err := sp.s.stopWorker(t.Context(), worker); err != nil {
				t.Fatal(err)
			}
			sp.mu.Lock()
			err := sp.flushLocked()
			sp.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			reloaded, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			if got := reloaded.Workers[worker]; got == nil || got.LarkRequestTrigger != original.ID || !got.Ended {
				t.Fatalf("saved worker: %+v", got)
			}
			sp.mu.Lock()
			sp.st = reloaded
			sp.mu.Unlock()

			const resumedWorker = "feishu-resumed"
			if err := cliSpawn([]string{"--resume", worker, "--name", resumedWorker, "carry on"}); err != nil {
				t.Fatal(err)
			}
			if shown, ok := sp.Show(t.Context(), resumedWorker, 0); !ok || !strings.Contains(shown, "original Feishu request: #"+original.ID) {
				t.Fatalf("missing request in worker recall: %s", shown)
			}
			w := sp.st.Workers[resumedWorker]
			sp.s.herdr.RememberRun(w.PaneID, "test-worker-model", "high")
			if tc.settled {
				f.terminal.mu.Lock()
				f.terminal.panes[w.PaneID].screen = "finished the work"
				f.terminal.mu.Unlock()
				sp.workerSettled(t.Context(), w, false)
				sp.mu.Lock()
				err := sp.flushLocked()
				sp.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			} else if err := sp.Report(t.Context(), resumedWorker, "finished the work"); err != nil {
				t.Fatal(err)
			}
			saved, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			report := saved.Triggers[len(saved.Triggers)-1]
			if report.Source != "worker" || report.Ref != resumedWorker || report.Thread != mainThread || report.LarkRequestTrigger != original.ID {
				t.Fatalf("saved report: %+v", report)
			}
			if report.LarkReplyRun == nil || report.LarkReplyRun.Model != "test-worker-model" {
				t.Fatalf("missing launch model in saved report: %+v", report.LarkReplyRun)
			}
			sp.s.herdr.RememberRun(w.PaneID, "changed-worker-model", "low")
			sp.mu.Lock()
			sp.st.Settings.RouterKind = "codex"
			sp.setRouterRun([2]string{"test-router-model", "medium"})
			sp.mu.Unlock()
			if tc.settled && !strings.Contains(report.Text, "finished a turn. Last message:\nfinished the work") {
				t.Fatalf("missing automatic completion and last message: %+v", report)
			}
			if prompt := sp.deliveryPrompt(routerName, "collie", []*Trigger{report}, larkDelivery{}, false, 100); !strings.Contains(prompt, "Original Feishu request: #"+original.ID) ||
				!strings.Contains(prompt, "reply --thread THREAD --re "+report.ID) {
				t.Fatalf("missing anchor in Router delivery: %s", prompt)
			}
			if shown, ok := sp.Show(t.Context(), original.ID, 0); !ok || !strings.Contains(shown, "thread: "+original.Thread) {
				t.Fatalf("missing reply thread in recall: %s", shown)
			}

			// A subsequent request or timer must not claim an earlier report.
			msg.ID, msg.Thread = "newer-message", tc.topic
			botReceive(t, peer, msg)
			sp.Ingest("timer", original.Thread, "timer", "unrelated timer", "", "", "timer-1")
			unanchored := sp.Ingest("worker", mainThread, "another-worker", "other report", "", "", "another-worker")
			reply := func(thread, ref string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				body := fmt.Sprintf(`{"text":"result","thread":%q,"re":%q}`, thread, "#"+ref)
				sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(body)))
				return rec
			}
			if rec := reply(mainThread, report.ID); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"entry"`) {
				t.Fatalf("local reply: %d %s", rec.Code, rec.Body)
			}
			if wrongThread != "" {
				if rec := reply(wrongThread, report.ID); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "outside this conversation") {
					t.Fatalf("cross-thread reply: %d %s", rec.Code, rec.Body)
				}
			}
			if rec := reply(original.Thread, unanchored.ID); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "outside this conversation") {
				t.Fatalf("unanchored report: %d %s", rec.Code, rec.Body)
			}
			if rec := reply(original.Thread, report.ID); rec.Code != http.StatusOK {
				t.Fatalf("Feishu reply: %d %s", rec.Code, rec.Body)
			}
			select {
			case sent := <-f.sends:
				if !strings.Contains(sent.Footer, "Claude Code · test-worker-model · 1分") {
					t.Fatalf("reply footer should use the historical worker and original request time: %q", sent.Footer)
				}
				if sent.Chat != tc.chat || sent.Kind != extproto.KindAnswer || sent.ReplyTo != original.Ref || sent.ReplyMode != tc.mode {
					t.Fatalf("sent message: %+v", sent)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Feishu extension did not receive the reply")
			}
			if tc.source == larkBotSource {
				_, ok, err := f.h.store.changeConv(convID(larkBotID, tc.chat), func(c *InboxConv) error {
					previous := *c
					c.On = false
					return c.setLarkAccess(previous, nil)
				})
				if err != nil || !ok {
					t.Fatalf("revoke bot authorization: found=%t, err=%v", ok, err)
				}
				rec := reply(original.Thread, report.ID)
				var res struct{ Sent string }
				if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusBadGateway || res.Sent == "" ||
					!strings.Contains(rec.Body.String(), "授权已变更") {
					t.Fatalf("reply after revocation should report the refused send: %d %s (%v)", rec.Code, rec.Body, err)
				}
				waitFor(t, "authorized send to be refused after revocation", func() bool {
					o := f.h.store.out(res.Sent)
					return o != nil && o.Trigger == original.ID && o.State == extproto.DeliveryFailed &&
						strings.Contains(o.Reason, "授权已变更")
				})
			}
		})
	}
}

func TestResumeFeishuWorkerWithoutRequest(t *testing.T) {
	for _, tc := range []struct {
		name, request string
		flags         []string
	}{
		{name: "explicitly clear saved request", request: "t100", flags: []string{"--re", ""}},
		{name: "legacy worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			setupLarkWorkerCLI(t, sp)

			old := &Worker{Name: "old-worker", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
				Ended: true, Session: "test-session", LarkRequestTrigger: tc.request}
			sp.st.Workers[old.Name] = old
			if err := saveState(sp.db, sp.st, nil); err != nil {
				t.Fatal(err)
			}
			reloaded, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			sp.st = reloaded

			args := append([]string{"--resume", old.Name, "--name", "resumed-worker"}, tc.flags...)
			if err := cliSpawn(append(args, "carry on")); err != nil {
				t.Fatal(err)
			}
			if err := sp.Report(t.Context(), "resumed-worker", "finished"); err != nil {
				t.Fatal(err)
			}
			saved, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			worker := saved.Workers["resumed-worker"]
			report := saved.Triggers[len(saved.Triggers)-1]
			if worker == nil || worker.LarkRequestTrigger != "" || report.Ref != "resumed-worker" || report.LarkRequestTrigger != "" {
				t.Fatalf("unexpected saved request: worker=%+v report=%+v", worker, report)
			}
		})
	}
}

func setupLarkWorkerCLI(t *testing.T, sp *Super) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/super/spawn", sp.s.superSpawn)
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)
	for name, data := range map[string]string{"token": "test-token", "addr": hub.URL} {
		if err := os.WriteFile(filepath.Join(sp.dir, name), []byte(data+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("COLLIE_HOME", sp.dir)
}
