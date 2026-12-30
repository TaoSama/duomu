package duomu

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const blockedOutput = "Output blocked by content filtering policy"
const blockedTool = "Not run: the response that made this tool call was stopped by a safety classifier."

func TestRouterRefusal(t *testing.T) {
	isolateHistory(t)
	for _, tc := range []struct {
		name, screen, log     string
		notice, restart, rate bool
	}{
		{"filtered", blockedOutput, "clean", true, true, false},
		{"no diagnostic", "❯", "clean", true, true, false},
		{"Codex quote", "• Ran cat err.log\n  └ line 1\n    API Error: " + blockedOutput, "codex", false, false, false},
		{"Antigravity quote", "The error was:\n" + blockedOutput, "agy", false, false, false},
		{"launching", blockedOutput, "launching", true, false, false},
		{"cold", blockedOutput, "cold", true, false, false},
		{"retiring", blockedOutput, "retiring", true, false, false},
		{"classifier", "  ⎿  " + blockedTool, "blocked", true, false, false},
		{"retry answered", blockedOutput, "clean", true, true, false},
		{"retry rate limit", blockedOutput, "clean", true, true, false},
		{"rate then refusal", blockedOutput, "rate", true, false, false},
		{"unknown tool", blockedOutput, "unknown", true, false, false},
		{"synthetic error", "API Error: " + blockedOutput, "api", false, false, true},
		{"connection dropped", "API Error: Connection dropped", "api", false, false, true},
		{"overloaded", "API Error: Overloaded", "api", false, false, true},
		{"unmarked error", "❯", "api", false, false, false},
		{"quoted continuation", "⏺ The error reads:\n" + blockedOutput, "quote", false, false, false},
		{"rate limit", "429", "api", false, false, true},
		{"quotation", "⏺ The error reads:\n  " + blockedOutput, "reply", false, false, false},
		{"external action", blockedOutput, "sent", true, false, false},
		{"quiet chat", "⏺ API Error: " + blockedOutput, "quiet", true, true, false},
		{"truncated record", blockedOutput, "truncated", false, false, false},
		{"unknown", blockedOutput, "missing", false, false, false},
		{"interrupted", "Interrupted: the response that made this tool call was stopped by a safety classifier while the call was running; it may have partially or fully completed.", "sent", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("refusal", routerLabel, routerName, "claude", sp.routerDir())
			agent := f.panes[pane]
			agent.sim = true
			sp.st.Settings.QuietChat = tc.log == "quiet"
			if tc.log != "missing" {
				withLog(t, sp, agent)
			}
			session := strings.TrimSuffix(filepath.Base(agent.log), ".jsonl")
			if agent.log == "" {
				session = "missing"
			}
			f.onCreate = func(p *fakePane) { p.sim = true }
			e, tr, err := sp.sayLocked("check the status", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			if sp.routerTurn == nil || tr.Status != "delivered" {
				t.Fatal("missing delivery")
			}
			if tc.log == "reply" {
				sp.Reply(mainThread, "I saw "+blockedOutput, tr.ID, nil)
			}
			if tc.log == "truncated" {
				appendLog(t, agent.log, `{"type":"assistant"`)
			}
			if tc.log == "sent" || tc.log == "blocked" {
				appendLog(t, agent.log, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{"command":"send"}}]}}`+"\n")
				result := `"is_error":false,"content":"sent"`
				if tc.log == "blocked" {
					result = `"is_error":true,"content":"` + blockedTool + `"`
				}
				appendLog(t, agent.log, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a",`+result+`}]}}`+"\n")
			}
			agent.sim, agent.status = false, "idle"
			if tc.log == "rate" {
				agent.screen = "429\n❯"
				ageRouterTurn(t, sp, false)
				sp.routerSettled(t.Context(), pane, session)
				if sp.routerTurn == nil || sp.routerTurn.RetryAt.IsZero() {
					t.Fatal("expected scheduled rate retry")
				}
			}
			if tc.log == "unknown" {
				appendLog(t, agent.log, `{"type":"assistant","message":{"content":[{"type":"server_tool_use"}]}}`+"\n")
			}
			switch tc.log {
			case "api":
				appendLog(t, agent.log, `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[]}}`+"\n")
			case "missing", "truncated", "quote", "reply":
			default:
				appendLog(t, agent.log, `{"type":"assistant","message":{"stop_reason":"refusal","content":[]}}`+"\n")
			}
			switch tc.log {
			case "codex", "agy":
				sp.st.Settings.RouterKind = tc.log
			case "launching":
				sp.routerLaunching = true
			case "cold":
				sp.routerFallback.Intent = &routerSwitchIntent{State: coldSwitchAwaitingReceipt, NewPane: pane, Target: sp.effectiveRouterSettingsLocked()}
			case "retiring":
				sp.closingRetiredRouters = map[string]*retiredRouter{sp.routerMachineLocked(): {}}
			}
			agent.screen = agent.simScreen() + "\n" + tc.screen + "\n❯"
			ageRouterTurn(t, sp, false)
			sp.routerSettled(t.Context(), pane, session)
			check := func(sp *Super) {
				row, _ := sp.entryLocked(e.ID)
				if row == nil || row.ModelRefused != tc.notice || row.SilentAck {
					t.Errorf("receipt %+v", row)
				}
			}
			check(sp)
			sp.routerLaunching = false
			if (sp.routerSwitch != nil) != tc.restart {
				t.Errorf("switch = %+v", sp.routerSwitch)
			}
			if (sp.routerTurn != nil && !sp.routerTurn.RetryAt.IsZero()) != tc.rate {
				t.Errorf("retry = %+v", sp.routerTurn)
			}
			if !tc.restart && !tc.rate && sp.routerTurn != nil {
				t.Error("turn still blocks delivery")
			}
			if !tc.restart {
				check(reopenRouterHub(t, sp))
				return
			}
			sp.tick(t.Context())
			launchRouter(t, sp)
			sp.tick(t.Context())
			turn := sp.routerTurn
			if turn == nil || turn.Pane == pane || turn.Failed || !turn.RefusalRetried || turn.HandoffTrigger == "" {
				t.Fatalf("no replacement turn: %+v", turn)
			}
			fresh := f.panes[turn.Pane]
			if len(agent.said) != 1 || len(fresh.said) != 1 || !strings.Contains(fresh.said[0], tr.ID) {
				t.Fatalf("unexpected handoff: %q", fresh.said)
			}
			fresh.sim, fresh.status, fresh.screen = false, "idle", tc.screen+"\n❯"
			if tc.name == "filtered" {
				withLog(t, sp, fresh)
				appendReceiptTestLog(t, fresh.log, "user", fresh.said[0])
				appendLog(t, fresh.log, `{"type":"assistant","message":{"stop_reason":"refusal","content":[]}}`+"\n")
				session = strings.TrimSuffix(filepath.Base(fresh.log), ".jsonl")
			} else {
				session = "replacement"
			}
			switch tc.name {
			case "retry answered":
				sp.Reply(mainThread, "All done", "", nil)
				fresh.screen = "⏺ All done\n❯"
				tc.notice = false
			case "retry rate limit":
				fresh.screen = "429\n❯"
			}
			ageRouterTurn(t, sp, false)
			sp.routerSettled(t.Context(), turn.Pane, session)
			if sp.routerTurn != nil || sp.routerSwitch != nil {
				t.Fatalf("retry did not stop: %+v", sp.routerTurn)
			}
			check(reopenRouterHub(t, sp))
		})
	}
}

func TestRouterRefusalRemoteEvidence(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	session := strings.TrimSuffix(filepath.Base(pane.log), ".jsonl")
	appendReceiptTestLog(t, pane.log, "user", "[collie] 1 new event\n\n"+receiptProbe("t1")+"chat")
	sp.s.herdr.attach(&Machine{ID: "node", Online: true, conn: &herdrConn{dial: f.dial}, client: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			sp.s.paneLogged(w, r)
			return w.Result(), nil
		}),
	}})
	check := func(ids ...string) bool {
		return sp.s.refusalEvidence(t.Context(), "wA:p1@node", session, ids).NoAction
	}
	if !check("t1") || check("t1", "t2") {
		t.Fatal("expected evidence only for the recorded event")
	}
	appendLog(t, pane.log, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Write","input":{}}]}}`+"\n")
	appendReceiptTestLog(t, pane.log, "user", "[collie] 1 new event\n\n"+receiptProbe("t2")+"chat")
	if check("t1", "t2") {
		t.Fatal("later delivery hid an earlier write")
	}
}

func TestRefusalQuotedOutput(t *testing.T) {
	for _, screen := range []string{"⏺ Read(file)\n  ⎿  " + blockedOutput, "⏺ Example\n  API Error: " + blockedOutput, "• Read\n  ⎿  " + blockedTool} {
		if msg, _ := routerScreenError(screen+"\n❯", false); msg != "" {
			t.Errorf("quoted output classified as %q", msg)
		}
	}
	tr := newTranscript("", "claude")
	tr.claudeLine([]byte(`{"type":"user","message":{"content":"[collie] 1 new event\n\n#t1 · chat"}}`))
	tr.claudeLine([]byte(`{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"private API failure"}]}}`))
	if text, no := tr.replyStateForTrigger("t1"); text != "" || !no {
		t.Errorf("API error forwarded %q, noReply=%v", text, no)
	}
}

func TestRouterRefusalLark(t *testing.T) {
	for _, mode := range []string{"synthetic", "empty", "candidate", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			s, f, pane := chatServer(t, 0, "claude")
			sp, h, _ := newExtTestHubOn(t, s)
			withLog(t, sp, f.panes[pane])
			request := larkNoAnswerRequest(t, sp, h, "")
			sp.mu.Lock()
			sp.st.Settings.RouterKind = "claude"
			request.Status = "delivered"
			if mode == "candidate" {
				request.Action = "candidate"
			}
			sp.routerTurn = &routerTurn{Pane: pane, Triggers: []string{request.ID}}
			sp.mu.Unlock()
			appendReceiptTestLog(t, f.panes[pane].log, "user", "[collie] 1 new event\n\n"+receiptProbe(request.ID)+"ext:larkx")
			if mode != "empty" {
				appendLog(t, f.panes[pane].log, `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: Output blocked by content filtering policy"}]}}`+"\n")
			}
			f.panes[pane].screen = "API Error: " + blockedOutput + "\n❯"
			if mode == "disconnect" {
				f.panes[pane].screen = "API Error: Stream disconnected\n❯"
			}
			sp.routerSettled(t.Context(), pane, "5e55-1d")
			sp.routerSettled(t.Context(), pane, "5e55-1d")
			outs := h.store.outs("conv = ?", "larkx:example")
			if mode == "disconnect" {
				if len(outs) != 0 || sp.routerTurn == nil || sp.routerTurn.RetryAt.IsZero() {
					t.Fatalf("lost retry, outs=%d turn=%+v", len(outs), sp.routerTurn)
				}
				return
			}
			if mode == "candidate" {
				if len(outs) != 0 {
					t.Fatal("notified optional request")
				}
				return
			}
			checkLarkNoAnswer(t, outs, request)
			if sp.routerTurn != nil {
				t.Fatalf("outbox=%+v turn=%+v", outs, sp.routerTurn)
			}
		})
	}
}

func TestRouterRefusalRejectedQuota(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("replacement", routerLabel, routerName, "claude", sp.routerDir())
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Settings.RouterFailover.Enabled = true
	_, request, err := sp.sayLocked("check status", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	list := []*Trigger{request}
	if !sp.beginDeliveryLocked(routerName, pane, list, false) {
		t.Fatal("begin delivery")
	}
	sp.routerTurn = &routerTurn{Pane: pane, RefusalRetried: true}
	sp.deliveryRejectedLocked(routerName, pane, list, "API Error: 429 account pool exhausted")
	if request.Status != "failed" || sp.routerFallback.Intent != nil || sp.routerSwitch != nil || sp.routerTurn != nil {
		t.Fatalf("quota retry after refusal: status=%s turn=%+v", request.Status, sp.routerTurn)
	}
}

func TestClaudeRefusalBelongsToLatestRequest(t *testing.T) {
	_, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	session := strings.TrimSuffix(filepath.Base(pane.log), ".jsonl")
	appendReceiptTestLog(t, pane.log, "user", singleEventMark+"t1 · chat")
	appendLog(t, pane.log, `{"type":"assistant","message":{"stop_reason":"content_filter","content":[]}}`+"\n")
	if got := sp.s.claudeTurnEvidence(session, []string{"t1"}); got.Stop != turnRefused || !got.NoAction {
		t.Fatal(got)
	}
	appendReceiptTestLog(t, pane.log, "user", singleEventMark+"t2 · chat\n  "+blockedOutput)
	appendLog(t, pane.log, `{"type":"assistant","message":{"content":[{"type":"text","text":"Output blocked by content filtering policy"}]}}`+"\n")
	for _, id := range []string{"t1", "t2"} {
		if got := sp.s.claudeTurnEvidence(session, []string{id}); got.Stop != turnUnmarked {
			t.Fatalf("%s: %+v", id, got)
		}
	}
}

func TestNoAnswerPreservesProviderFailures(t *testing.T) {
	for _, msg := range []string{
		"API Error: Connection dropped", "API Error: Overloaded", "API Error: Stream disconnected",
		"API Error: Fetch failed", "API Error: ECONNRESET", "API Error: Request timed out",
		"API Error: Internal server error", "API Error: Bad gateway", "API Error: Service unavailable",
		"API Error: Gateway timeout", "operation canceled", "API Error: Invalid API key",
		"API Error: User location is not supported", "API Error: 429 Too Many Requests",
	} {
		_, kind := classifyRouterFailure(msg)
		if noSpecificFailure(msg, kind) {
			t.Errorf("lost failure %q", msg)
		}
	}
}
