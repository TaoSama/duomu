package duomu

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestWorkerReplyModelFromCurrentSession(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	sp, _, home := newExtTestHub(t)
	session := "test-session"
	writeFiles(t, filepath.Join(home, ".codex"), map[string]string{
		"sessions/2026/12/02/rollout-fixture-" + session + ".jsonl": `{"type":"turn_context","payload":{"model":"test-live-model","effort":"high"}}` + "\n",
	})
	sp.s.herdr.RememberRun("test-pane", "test-config-model", "low")
	info := sp.workerRunInfo(t.Context(), &Worker{Kind: "codex", PaneID: "test-pane", Session: session})
	if info.Model != "test-live-model" || info.Effort != "high" {
		t.Fatalf("run info = %+v", info)
	}
}

func TestRouterReplyUsesLiveModelAndExplicitLarkAnchor(t *testing.T) {
	f := newBotTestFixture(t)
	sp := f.sp
	pane := f.terminal.add("router-workspace", routerLabel, sp.routerAgent(), "claude", sp.routerCwd(""))
	f.terminal.panes[pane].log = "router-session"
	writeFiles(t, claudeRoot(sp.s.home), map[string]string{
		filepath.Join("projects", "fixture", "router-session.jsonl"): `{"type":"assistant","message":{"model":"test-router-live","usage":{"input_tokens":1}}}` + "\n",
	})
	sp.s.herdr.RememberRun(pane, "test-router-config", "")
	yes := true
	botReceive(t, f.account, extproto.Message{
		ID: "ask", ChatID: "chat", ChatKind: "dm", Owner: &yes, Text: "/ai question",
	})
	request := extTriggers(sp, larkSource)[0]
	sp.Ingest("timer", request.Thread, "timer", "unrelated timer", "", "", "timer")
	reply := httptest.NewRecorder()
	sp.s.superReply(reply, httptest.NewRequest(http.MethodPost, "/api/super/reply",
		strings.NewReader(fmt.Sprintf(`{"thread":%q,"text":"answer","re":%q}`, request.Thread, request.ID))))
	if reply.Code != http.StatusOK {
		t.Fatalf("reply = %d %s", reply.Code, reply.Body)
	}
	select {
	case sent := <-f.sends:
		if sent.Kind != extproto.KindAnswer || sent.ReplyTo != request.Ref ||
			!strings.Contains(sent.Footer, "Claude Code · test-router-live") {
			t.Fatalf("sent %+v", sent)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reply did not reach the connector")
	}
}

func TestNoFooterRepliesSkipRunProbes(t *testing.T) {
	f := newBotTestFixture(t)
	sp := f.sp
	m := fakeManifest("footerless", "receive")
	m.Contributes.Channel.NoFooter = true
	f.h.cat[m.ID] = m
	c, _, err := f.h.fileIncoming(m, incomingMsg{ID: "seed", Chat: "chat", ChatKind: "dm", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	thread := c.thread()
	rec := httptest.NewRecorder()
	sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply",
		strings.NewReader(fmt.Sprintf(`{"thread":%q,"text":"router answer"}`, thread))))
	if rec.Code != http.StatusOK {
		t.Fatalf("reply = %d %s", rec.Code, rec.Body)
	}
	if calls := f.terminal.count("agent.list"); calls != 0 {
		t.Errorf("router reply made %d live agent lookups", calls)
	}

	var contextCalls atomic.Int32
	hub, machine := remoteNode(t, f.terminal, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/panes/pane/last":
			writeJSON(w, http.StatusOK, map[string]string{"text": "worker answer"})
		case "/api/context":
			contextCalls.Add(1)
			writeJSON(w, http.StatusOK, ctxUsage{Model: "test-live-model"})
		default:
			http.NotFound(w, r)
		}
	}), true)
	sp.s.herdr = hub
	w := &Worker{Name: "worker", Kind: "codex", Thread: thread, Conv: c.ID, PaneID: join("pane", machine.ID)}
	sp.workerSettled(t.Context(), w, false)
	if calls := contextCalls.Load(); calls != 0 {
		t.Errorf("worker reply made %d live context lookups", calls)
	}

	outs := f.h.store.outs("conv = ?", c.ID)
	if len(outs) != 2 {
		t.Fatalf("queued %d replies, want 2", len(outs))
	}
	pending := map[string]bool{"router answer": true, "worker answer": true}
	for _, o := range outs {
		if !pending[o.Text] || o.Footer != "" {
			t.Fatalf("unexpected queued reply: %+v", o)
		}
		delete(pending, o.Text)
	}
}

func TestLastTurnReplyRequiresPromptAndReturnsFinalText(t *testing.T) {
	old := &Message{Kind: "assistant", Text: "old answer"}
	request := &Message{Kind: "user", Text: "[collie] 1 new event\n\n#t2 · ext:larkx · 10:00\n  question"}
	progress := &Message{Kind: "assistant", Text: "checking"}
	final := &Message{Kind: "assistant", Text: "first paragraph\n\nsecond paragraph"}
	for _, tt := range []struct {
		name string
		msgs []*Message
		want string
	}{
		{name: "stale transcript", msgs: []*Message{old}},
		{name: "empty turn", msgs: []*Message{old, request}},
		{name: "final text", msgs: []*Message{old, request, progress, final}, want: final.Text},
		{name: "other prompt", msgs: []*Message{request, final, {Kind: "user", Text: "manual"}, old}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTranscript("", "codex")
			for _, msg := range tt.msgs {
				copy := *msg
				tr.add(&copy)
			}
			if got := tr.replyForTrigger("t2"); got != tt.want {
				t.Fatalf("replyForTrigger = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestQueuedLarkxReplyChecksOriginalPublicAccess(t *testing.T) {
	f := newBotTestFixture(t)
	m := f.h.manifest(larkxID)
	c, _, err := f.h.fileIncoming(m, incomingMsg{ID: "seed", Chat: "test-chat", ChatKind: chatGroup, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	update := func(on bool) {
		t.Helper()
		_, ok, err := f.h.store.changeConv(c.ID, func(c *InboxConv) error {
			prev := *c
			c.On, c.Anyone = on, on
			return c.setLarkAccess(prev, nil)
		})
		if !ok || err != nil {
			t.Fatalf("update conversation: %t %v", ok, err)
		}
	}
	update(true)
	yes, no := true, false
	_, request, err := f.h.fileIncoming(m, incomingMsg{
		ID: "request", Chat: c.Chat, ChatKind: chatGroup, Sender: "test-member", Text: "/ai question", At: time.Now(), Live: true,
		HumanSender: &yes, OtherMention: &no,
	})
	if err != nil || request == nil {
		t.Fatalf("submit request: %+v %v", request, err)
	}
	if allowed, err := f.h.larkxReplyAllowed(&OutboxItem{Trigger: "missing-request"}); err != nil || allowed {
		t.Fatalf("missing anchor: allowed=%t err=%v", allowed, err)
	}
	run := f.h.run(larkxID)
	f.h.mu.Lock()
	delete(f.h.runs, larkxID) // leave the send pending until access changes
	f.h.mu.Unlock()
	o, err := f.h.sendOut(request.Thread, "answer", extproto.KindAnswer, runInfo{}, request.ID)
	if err != nil {
		t.Fatal(err)
	}
	update(false)
	update(true)
	f.h.trySend(run, o)
	saved, err := f.h.store.readOut(o.Ref)
	if err != nil || saved == nil || saved.State != extproto.DeliveryFailed {
		t.Fatalf("pending reply after revocation: %+v %v", saved, err)
	}
	select {
	case sent := <-f.sends:
		t.Fatalf("revoked reply reached connector: %+v", sent)
	default:
	}
}

func TestFeishuLongTurnReplyFromTranscript(t *testing.T) {
	s, terminal, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	const prompt = `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"[collie] 1 new event\n\n#t2 · ext:larkx · 10:00\n  question"}]}}`
	const result = `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"final answer"}]}}`
	var rollout strings.Builder
	rollout.WriteString(prompt + "\n")
	for i := 0; i < 2*maxMessages+1; i++ {
		fmt.Fprintf(&rollout, `{"type":"response_item","payload":{"type":"function_call","name":"read","call_id":"call-%d","arguments":"{}"}}`+"\n", i)
	}
	rollout.WriteString(result + "\n" + codexTurnEnded)
	writeFiles(t, s.home, map[string]string{"sessions/2026/12/02/rollout-fixture-long-turn.jsonl": rollout.String()})

	w := &Worker{Name: "test-worker", PaneID: pane, Session: "long-turn"}
	sp := &Super{s: s, transcripts: map[string]*transcript{}}
	if got := sp.lastReply(t.Context(), w, 0, false, "t2"); got != "final answer" {
		t.Fatalf("local long reply = %q", got)
	}
	hub, machine := remoteNode(t, terminal, s.NodeRoutes(), true)
	remote := &Super{s: &Server{herdr: hub}}
	w.PaneID = join(pane, machine.ID)
	if got := remote.lastReply(t.Context(), w, 0, false, "t2"); got != "final answer" {
		t.Fatalf("remote long reply = %q", got)
	}
}

func TestFeishuReplyOnMixedNodeVersions(t *testing.T) {
	for _, tc := range []struct{ name, response, want string }{
		{"node that names no request", `{"text":"answer"}`, ""},
		{"matching trigger", `{"text":"answer","trigger":"t2"}`, "answer"},
		{"wrong trigger", `{"text":"answer","trigger":"t3"}`, ""},
		{"empty trigger field", `{"text":"answer","trigger":""}`, ""},
		{"null trigger field", `{"text":"answer","trigger":null}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terminal := newFakeHerdr(t)
			hub, machine := remoteNode(t, terminal, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if q := r.URL.Query(); q.Get("trigger") != "t2" || q.Get("screen") != "0" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				fmt.Fprint(w, tc.response)
			}), true)
			sp := &Super{s: &Server{herdr: hub}}
			w := &Worker{Name: "test-worker", PaneID: join("w1:p1", machine.ID)}
			if got := sp.lastReply(t.Context(), w, 0, false, "t2"); got != tc.want {
				t.Fatalf("lastReply = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReplyModelFindsCodexSessionByTitleOnNode(t *testing.T) {
	s, terminal, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	terminal.panes[pane].title = "Fixture title | test"
	writeFiles(t, s.home, map[string]string{
		"session_index.jsonl": `{"id":"title-session","thread_name":"Fixture title"}` + "\n",
		"sessions/2026/12/02/rollout-fixture-title-session.jsonl": `{"type":"session_meta","payload":{"cwd":"/tmp"}}
{"type":"turn_context","payload":{"model":"test-live-model","effort":"high"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":25},"model_context_window":100}}}
`,
	})
	hub, machine := remoteNode(t, terminal, s.NodeRoutes(), true)
	worker := &Worker{Kind: "codex", PaneID: join(pane, machine.ID), Machine: machine.ID}
	hub.RememberRun(worker.PaneID, "test-config-model", "low")
	for _, host := range []*Super{{s: &Server{herdr: hub}}, {s: s}} {
		info := host.workerRunInfo(t.Context(), worker)
		if info.Model != "test-live-model" || info.Effort != "high" || info.Ctx != "25%" {
			t.Fatalf("run info = %+v", info)
		}
		worker.PaneID, worker.Machine = pane, ""
	}
}

func TestAntigravityReplyModelFromNodeMetadata(t *testing.T) {
	s, terminal, pane := chatServer(t, 0, "agy")
	s.home = t.TempDir()
	const session = "test-agy-session"
	log := filepath.Join(s.agyCLIHome(), "brain", session, agyTranscriptRelPath)
	writeFiles(t, s.home, map[string]string{
		filepath.Join(".gemini", "antigravity", "brain", session, agyTranscriptRelPath): "{}\n",
		filepath.Join(".gemini", "antigravity", "conversations", session+".db"):         "",
	})
	db, err := sql.Open("sqlite", agyDB(log))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE gen_metadata (idx INTEGER, data BLOB)"); err != nil {
		t.Fatal(err)
	}
	field := func(n uint64, value []byte) []byte {
		return append(binary.AppendUvarint(binary.AppendUvarint(nil, n<<3|2), uint64(len(value))), value...)
	}
	row := field(3, field(28, []byte("gemini-4-fixture-high")))
	if _, err := db.Exec("INSERT INTO gen_metadata VALUES (1, ?)", row); err != nil {
		t.Fatal(err)
	}
	hub, machine := remoteNode(t, terminal, s.NodeRoutes(), true)
	sp := &Super{s: &Server{herdr: hub}}
	info := sp.workerRunInfo(t.Context(), &Worker{
		Kind: "agy", PaneID: join(pane, machine.ID), Machine: machine.ID, Session: session,
	})
	if info.Agent != "Antigravity" || info.Model != "Gemini 4 Fixture" || info.Effort != "high" {
		t.Fatalf("run info = %+v", info)
	}
}

func TestLegacyFeishuReportKeepsAnchorWithoutRouterProbe(t *testing.T) {
	f := newBotTestFixture(t)
	yes := true
	botReceive(t, f.account, extproto.Message{
		ID: "ask", ChatID: "chat", ChatKind: "dm", Owner: &yes, Text: "/ai question",
	})
	request := extTriggers(f.sp, larkSource)[0]
	report := f.sp.Ingest("worker", mainThread, "test-worker", "answer", "", "", "test-worker")
	f.sp.mu.Lock()
	report.LarkRequestTrigger = request.ID
	f.sp.mu.Unlock()
	o, err := f.h.sendOutMessage(request.Thread, "answer", extproto.KindAnswer, runInfo{}, report.ID, nil, func() runInfo {
		t.Fatal("worker relay probed the Router")
		return runInfo{}
	})
	if err != nil || o.ReplyTo != "ask" || o.Trigger != request.ID ||
		!strings.HasPrefix(o.Footer, "🤖 AI 代答，仅供参考") ||
		strings.Contains(o.Footer, "助手未知") || strings.Contains(o.Footer, "模型未知") {
		t.Fatalf("legacy reply = %+v, err = %v", o, err)
	}
}

func TestRouterReplyMergesLiveUsageWithoutErasingModel(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	f := newBotTestFixture(t)
	sp := f.sp
	pane := f.terminal.add("router-workspace", routerLabel, sp.routerAgent(), "codex", sp.routerCwd(""))
	f.terminal.panes[pane].log = "router-session"
	writeFiles(t, filepath.Join(sp.s.home, ".codex"), map[string]string{
		"sessions/2026/12/02/rollout-fixture-router-session.jsonl": `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":25},"model_context_window":100}}}` + "\n",
	})
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "test-cached-model", Effort: "medium", Used: 10, Window: 100}
	sp.mu.Unlock()
	got := sp.routerReplyRunInfo(t.Context())
	if got.Model != "test-cached-model" || got.Effort != "medium" || got.Ctx != "25%" {
		t.Fatalf("run info = %+v", got)
	}
}

func TestRouterContextMatchesPaneAndReplyFooters(t *testing.T) {
	f := newBotTestFixture(t)
	sp := f.sp
	const session = "router-context-session"
	pane := f.terminal.add("router-workspace", routerLabel, sp.routerAgent(), "claude", sp.routerCwd(""))
	f.terminal.panes[pane].log = session
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"projects/fixture/" + session + ".jsonl": `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":19163}}}` + "\n",
	})
	sp.s.contextLaunches.Store(pane, contextLaunch{
		pid: os.Getpid(), kind: "claude", session: session, at: time.Now(),
		launch: &procLaunch{env: map[string]string{
			"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_AUTO_COMPACT_WINDOW": "500000", "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "95",
		}},
	})
	t.Setenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW", "100000")
	sp.checkHandover(t.Context(), map[string]liveAgent{
		routerName: {Pane: pane, Session: session, Kind: "claude", Status: "working"},
	}, nil, false)
	got := sp.s.localSessions(t.Context(), projectPaths{}, nil)[pane].Context
	if got == nil || got.Window != 475_000 || got.Pct() != 4 || sp.routerUsage.Window != got.Window || sp.routerUsage.Pct() != got.Pct() {
		t.Fatalf("pane usage = %+v, Router usage = %+v", got, sp.routerUsage)
	}
	if cached, live := sp.routerRunInfo().Ctx, sp.routerReplyRunInfo(t.Context()).Ctx; cached != "4%" || live != cached {
		t.Fatalf("cached footer %q, live footer %q", cached, live)
	}
}
