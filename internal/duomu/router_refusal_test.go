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
		{"classifier", "  ⎿  " + blockedTool, "blocked", true, true, false},
		{"retry answered", blockedOutput, "clean", true, true, false},
		{"retry rate limit", blockedOutput, "clean", true, true, false},
		{"rate then refusal", blockedOutput, "rate", true, false, false},
		{"quoted continuation", "⏺ The error reads:\n" + blockedOutput, "clean", false, false, false},
		{"rate limit", "429", "clean", false, false, true},
		{"quotation", "⏺ The error reads:\n  " + blockedOutput, "reply", false, false, false},
		{"external action", blockedOutput, "sent", true, false, false},
		{"quiet chat", "⏺ API Error: " + blockedOutput, "quiet", true, false, false},
		{"truncated record", blockedOutput, "truncated", true, false, false},
		{"unknown", blockedOutput, "missing", true, false, false},
		{"interrupted", "Interrupted: the response that made this tool call was stopped by a safety classifier while the call was running; it may have partially or fully completed.", "clean", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("refusal", routerLabel, routerName, "claude", sp.routerDir())
			agent := f.panes[pane]
			agent.sim = true
			sp.st.Settings.QuietChat = tc.log == "quiet"
			if tc.log != "missing" && tc.log != "quiet" {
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
			if turn == nil || turn.Pane == pane || turn.Failed || !turn.RefusalRetried {
				t.Fatalf("no replacement turn: %+v", turn)
			}
			fresh := f.panes[turn.Pane]
			if len(agent.said) != 1 || len(fresh.said) != 1 || !strings.Contains(fresh.said[0], tr.ID) {
				t.Fatalf("unexpected handoff: %q", fresh.said)
			}
			fresh.sim, fresh.status, fresh.screen = false, "idle", tc.screen+"\n❯"
			switch tc.name {
			case "retry answered":
				sp.Reply(mainThread, "All done", "", nil)
				fresh.screen = "⏺ All done\n❯"
				tc.notice = false
			case "retry rate limit":
				fresh.screen = "429\n❯"
			}
			ageRouterTurn(t, sp, false)
			sp.routerSettled(t.Context(), turn.Pane, "replacement")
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
	check := func(ids ...string) bool { return sp.s.refusalNoAction(t.Context(), "wA:p1@node", session, ids) }
	if !check("t1") || check("t1", "t2") {
		t.Fatal("expected evidence only for the recorded event")
	}
	appendLog(t, pane.log, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Write","input":{}}]}}`+"\n")
	appendReceiptTestLog(t, pane.log, "user", "[collie] 1 new event\n\n"+receiptProbe("t2")+"chat")
	if check("t1", "t2") {
		t.Fatal("later delivery hid an earlier write")
	}
}
