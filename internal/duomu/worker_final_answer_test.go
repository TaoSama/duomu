package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	finalAnswerSession = "5e55-1d"
	codexTurnNoReply   = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1","last_agent_message":null,"error":{"message":"boom"}}}` + "\n"
	claudeTurnTime     = `{"type":"system","subtype":"turn_duration","durationMs":5}` + "\n"
	claudeAPIError     = `{"type":"assistant","isApiErrorMessage":true,"message":{"stop_reason":"stop_sequence","content":[{"type":"text","text":"boom"}]}}` + "\n"
)

func claudeSaid(stop, text string) string {
	return `{"type":"assistant","message":{"id":"` + text + `","stop_reason":` + stop + `,"content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
}

func agySaid(status, tools, text string) string {
	return `{"type":"PLANNER_RESPONSE","status":"` + status + `","content":"` + text + `","tool_calls":[` + tools + `]}` + "\n"
}

func askedLine(t *testing.T, kind, trigger string) string {
	t.Helper()
	prompt, err := json.Marshal(singleEventMark + trigger + " · ext:larkx · 10:00\n  question")
	if err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "claude":
		return `{"type":"user","message":{"content":` + string(prompt) + `}}` + "\n"
	case "agy":
		return `{"type":"USER_INPUT","content":` + string(prompt) + `}` + "\n"
	}
	return codexTurnStarted + `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + string(prompt) + `}]}}` + "\n"
}

// midTurn is a log's progress text with the turn still going; ended is one
// that a turn finished on.
func midTurn(kind string) string {
	switch kind {
	case "claude":
		return claudeSaid(`"tool_use"`, "MID")
	case "agy":
		return agySaid("DONE", `{"name":"run","args":{}}`, "MID")
	}
	return codexAssistantLine("MID")
}

func ended(kind, text string) string {
	switch kind {
	case "claude":
		return claudeSaid(`"end_turn"`, text) + claudeTurnTime
	case "agy":
		return agySaid("DONE", "", text)
	}
	return codexAssistantLine(text) + `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1","last_agent_message":"` + text + `"}}` + "\n"
}

type settleFixture struct {
	pane    *fakePane
	sp      *Super
	h       *extHost
	w       *Worker
	request *Trigger
	machine *Machine
	write   func(string)
}

// newSettleFixture is a chat request handed to an agent, on this computer or
// with node through a node running this version.
func newSettleFixture(t *testing.T, kind string, node bool) *settleFixture {
	t.Helper()
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, terminal, pane := chatServer(t, 0, kind)
	home := t.TempDir()
	s.home = home
	t.Setenv("CODEX_HOME", home)
	terminal.panes[pane].screen = "❯"
	f := &settleFixture{pane: terminal.panes[pane]}
	hub := s
	if node {
		hub = &Server{home: t.TempDir()}
		hub.herdr, f.machine = remoteNode(t, terminal, s.NodeRoutes(), true)
		pane = join(pane, f.machine.ID)
	}
	f.sp, f.h, _ = newExtTestHubOn(t, hub)
	f.sp.transcripts = map[string]*transcript{}
	f.request = larkNoAnswerRequest(t, f.sp, f.h, "worker")
	f.w = &Worker{Name: "worker", Kind: kind, Thread: f.request.Thread, PaneID: pane, Conv: "larkx:example",
		Status: "done", Session: finalAnswerSession, ConvTrigger: f.request.ID}
	if f.machine != nil {
		f.w.Machine = f.machine.ID
	}
	f.sp.st.Workers[f.w.Name] = f.w
	path := map[string]string{
		"claude": filepath.Join(claudeRoot(home), "projects", "fixture", finalAnswerSession+".jsonl"),
		"codex":  filepath.Join(home, "sessions/2026/12/12/rollout-fixture-"+finalAnswerSession+".jsonl"),
		"agy":    filepath.Join(home, ".gemini/antigravity-cli/brain", finalAnswerSession, ".system_generated/logs/transcript.jsonl"),
	}[kind]
	f.write = func(turn string) {
		t.Helper()
		writeFiles(t, filepath.Dir(path), map[string]string{
			filepath.Base(path): askedLine(t, kind, "t-earlier") + ended(kind, "OLD") + askedLine(t, kind, f.request.ID) + turn,
		})
	}
	return f
}

func (f *settleFixture) settle(t *testing.T) []*OutboxItem {
	t.Helper()
	f.sp.mu.Lock()
	if f.w.Background != nil {
		f.w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	}
	f.sp.mu.Unlock()
	f.sp.workerSettled(t.Context(), f.w, false)
	return f.h.store.outs("conv = ?", f.w.Conv)
}

func (f *settleFixture) wantOnce(t *testing.T, text string) {
	t.Helper()
	for range 2 { // seeing the same finished turn again sends nothing more
		outs := f.settle(t)
		if len(outs) != 1 || outs[0].Kind != extproto.KindAnswer || outs[0].Trigger != f.request.ID || !strings.HasPrefix(outs[0].Text, text) {
			for _, o := range outs {
				t.Logf("sent %+v", *o)
			}
			t.Fatalf("sent %d, want %q once", len(outs), text)
		}
	}
}

func (f *settleFixture) wantWaiting(t *testing.T) {
	t.Helper()
	if outs := f.settle(t); len(outs) != 0 || f.w.ConvTrigger != f.request.ID || f.w.Background == nil {
		t.Fatalf("unfinished turn settled: sent %+v, request %q", outs, f.w.ConvTrigger)
	}
}

func eachAgent(t *testing.T, run func(*testing.T, string, bool)) {
	for _, kind := range []string{"claude", "codex", "agy"} {
		for _, node := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "/local", true: "/node"}[node], func(t *testing.T) { run(t, kind, node) })
		}
	}
}

func TestSettleSendsFinishedAnswerOnce(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write(midTurn(kind) + ended(kind, "FINAL"))
		f.wantOnce(t, "FINAL")
	})
}

// Text on the way to an answer waits, and the answer that follows still goes.
func TestSettleHoldsProgressUntilAnswer(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write(midTurn(kind))
		f.wantWaiting(t)
		f.wantWaiting(t)
		f.write(midTurn(kind) + ended(kind, "FINAL"))
		f.wantOnce(t, "FINAL")
	})
}

// A log from a session whose turn marks were never written says nothing about
// the text being an answer.
func TestSettleHoldsUnmarkedCodexText(t *testing.T) {
	f := newSettleFixture(t, "codex", false)
	f.write("")
	writeFiles(t, f.sp.s.home, map[string]string{"sessions/2026/12/12/rollout-fixture-" + finalAnswerSession + ".jsonl": strings.ReplaceAll(askedLine(t, "codex", f.request.ID), codexTurnStarted, "") + codexAssistantLine("MID")})
	f.wantWaiting(t)
}

func TestSettleTurnEndings(t *testing.T) {
	for _, tc := range []struct{ name, kind, turn, want string }{
		{"claude hit its length limit", "claude", claudeSaid(`"max_tokens"`, "FINAL"), "FINAL"},
		{"claude hit a stop word", "claude", claudeSaid(`"stop_sequence"`, "FINAL"), "FINAL"},
		{"claude log without a stop reason", "claude", claudeSaid("null", "FINAL") + claudeTurnTime, "FINAL"},
		{"claude log without any end", "claude", claudeSaid("null", "MID"), "wait"},
		{"claude failed", "claude", midTurn("claude") + claudeAPIError, ""},
		{"codex failed", "codex", midTurn("codex") + codexTurnFailed + codexTurnNoReply, ""},
		{"codex compacted after answering", "codex", ended("codex", "FINAL") + codexTurnStarted + `{"type":"compacted","payload":{}}` + "\n" + strings.Replace(codexTurnNoReply, `,"error":{"message":"boom"}`, "", 1), "FINAL"},
		{"codex aborted", "codex", midTurn("codex") + codexTurnAborted, ""},
		{"agy broke off", "agy", agySaid("ERROR", "", "MID"), "wait"},
	} {
		for _, node := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/local", true: "/node"}[node], func(t *testing.T) {
				f := newSettleFixture(t, tc.kind, node)
				f.write(tc.turn)
				switch tc.want {
				case "wait":
					f.wantWaiting(t)
				case "":
					checkLarkNoAnswer(t, f.settle(t), f.request)
				default:
					f.wantOnce(t, tc.want)
				}
			})
		}
	}
}

// Background work holds the answer only while the screen shows it: then the
// text it led to goes out, and otherwise the first one goes at once.
func TestSettleBackgroundWork(t *testing.T) {
	footers := map[string]string{"claude": "⏵⏵ bypass permissions on · 1 background task", "codex": "1 background terminal running", "agy": agyTaskFooter}
	wake := map[string]string{
		"claude": `{"type":"user","message":{"content":"<task-notification>done</task-notification>"}}` + "\n",
		"codex":  codexTurnStarted,
		"agy":    `{"type":"SYSTEM_MESSAGE","status":"DONE","content":"task done"}` + "\n",
	}
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		shown := newSettleFixture(t, kind, node)
		shown.w.Background = newWorkerBackgroundWait(shown.w, time.Now())
		shown.pane.detection = "❯\n" + footers[kind]
		shown.write(ended(kind, "FIRST"))
		shown.wantWaiting(t)
		shown.pane.detection = "❯"
		shown.write(ended(kind, "FIRST") + wake[kind] + ended(kind, "SECOND"))
		shown.wantOnce(t, "SECOND")

		hidden := newSettleFixture(t, kind, node)
		hidden.write(ended(kind, "FIRST"))
		hidden.wantOnce(t, "FIRST")
		hidden.write(ended(kind, "FIRST") + wake[kind] + ended(kind, "SECOND"))
		hidden.wantOnce(t, "FIRST")
	})
}

// A chat whose requests carry no id to check still never gets the last turn's text.
func TestUnanchoredReplySkipsEarlierTurn(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write("")
		if text, ok := f.sp.convLastReplyDetails(t.Context(), f.w, "").finalAnswer(); ok {
			t.Fatalf("answer = %q, want none", text)
		}
		f.write(midTurn(kind) + ended(kind, "FINAL"))
		if text, ok := f.sp.convLastReplyDetails(t.Context(), f.w, "").finalAnswer(); !ok || text != "FINAL" {
			t.Fatalf("answer = %q %t, want FINAL", text, ok)
		}
	})
}

// A node from before turn marks still answers when it names the request; text
// it can't tie to the request may be an earlier turn's.
func TestSettleOlderNode(t *testing.T) {
	for _, named := range []bool{true, false} {
		t.Run(map[bool]string{true: "names the request", false: "names none"}[named], func(t *testing.T) {
			f := newSettleFixture(t, "codex", true)
			f.machine.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if !strings.HasSuffix(r.URL.Path, "/last") {
					http.NotFound(rec, r)
					return rec.Result(), nil
				}
				out := map[string]any{"text": "TEXT"}
				if named {
					out["trigger"] = r.URL.Query().Get("trigger")
				}
				writeJSON(rec, http.StatusOK, out)
				return rec.Result(), nil
			})}
			if named {
				f.wantOnce(t, "TEXT")
				return
			}
			checkLarkNoAnswer(t, f.settle(t), f.request)
		})
	}
}

// An answer finished while its node was away goes out once the node is back.
func TestSettleAfterNodeReconnects(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "agy"} {
		t.Run(kind, func(t *testing.T) {
			f := newSettleFixture(t, kind, true)
			f.write(midTurn(kind))
			f.wantWaiting(t)
			conn, client := f.machine.conn, f.machine.client
			f.machine.conn = &herdrConn{dial: func(context.Context) (net.Conn, error) { return nil, errors.New("node away") }}
			f.machine.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("node away") })}
			f.write(midTurn(kind) + ended(kind, "LATE"))
			f.wantWaiting(t)
			f.machine.conn, f.machine.client = conn, client
			f.wantOnce(t, "LATE")
		})
	}
}
