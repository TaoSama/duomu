package duomu

import (
	"strings"
	"testing"
	"time"
)

func toolOnly(kind string) string {
	switch kind {
	case "claude":
		return `{"type":"assistant","message":{"id":"tool","stop_reason":"tool_use","content":[{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"ls"}}]}}` + "\n"
	case "agy":
		return agySaid("DONE", `{"name":"run","args":{}}`, "")
	}
	return `{"type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"u1","arguments":"{}"}}` + "\n"
}

// A message that lands after the answer, before the request settles, takes
// nothing from it: not while its own turn runs, nor once that has an answer.
func TestAnswerSurvivesLaterMessage(t *testing.T) {
	later := map[string]func(kind string) string{
		"just sent": func(string) string { return "" },
		"running":   midTurn,
		"answered":  func(kind string) string { return ended(kind, "NEXT") },
	}
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		for name, turn := range later {
			t.Run(name, func(t *testing.T) {
				f := newSettleFixture(t, kind, node)
				f.write(midTurn(kind) + ended(kind, "FINAL") + askedLine(t, kind, "t-next") + turn(kind))
				draft := *f.w
				draft.DraftTrigger, draft.ConvTrigger = f.request.ID, ""
				for _, w := range []*Worker{f.w, &draft} {
					if text, ok := f.sp.convLastReplyDetails(t.Context(), w, "").finalAnswer(); !ok || text != "FINAL" {
						t.Fatalf("answer = %q %t, want FINAL", text, ok)
					}
				}
				f.wantOnce(t, "FINAL")
			})
		}
	})
}

// A request cut off by the next message has no answer of its own. Unchecked,
// the turn that carried on answers it; checked by number, nothing does.
func TestLaterMessageCarriesRequestOn(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write(midTurn(kind) + askedLine(t, kind, "t-next") + ended(kind, "FINAL"))
		if text, ok := f.sp.convLastReplyDetails(t.Context(), f.w, "").finalAnswer(); !ok || text != "FINAL" {
			t.Fatalf("answer = %q %t, want FINAL", text, ok)
		}
		if text, ok := f.sp.convLastReplyDetails(t.Context(), f.w, f.request.ID).finalAnswer(); ok {
			t.Fatalf("another request's answer %q went out", text)
		}
	})
}

// "Waiting for the job" ends a turn too, but once the job has woken the agent
// it is only progress, whoever writes next.
func TestLaterMessageDuringWokenWork(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write(ended(kind, "WAITING") + toolOnly(kind) + askedLine(t, kind, "t-next") + ended(kind, "FINAL"))
		if text, ok := f.sp.convLastReplyDetails(t.Context(), f.w, "").finalAnswer(); !ok || text != "FINAL" {
			t.Fatalf("answer = %q %t, want FINAL", text, ok)
		}
	})
}

// Work done after the text shows it was said on the way, however the turn is
// marked as over.
func TestSettleHoldsProgressPastTurnMark(t *testing.T) {
	for _, tc := range []struct{ name, kind, turn string }{
		{"codex without the last message", "codex", codexAssistantLine("MID") + toolOnly("codex") + codexTurnEnded},
		{"codex naming the progress text", "codex", codexAssistantLine("MID") + toolOnly("codex") + `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1","last_agent_message":"MID"}}` + "\n"},
		{"claude paused", "claude", claudeSaid(`"pause_turn"`, "MID") + claudeTurnTime},
		{"claude stopped for a tool", "claude", claudeSaid(`"tool_use"`, "MID") + claudeTurnTime},
	} {
		for _, node := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/local", true: "/node"}[node], func(t *testing.T) {
				f := newSettleFixture(t, tc.kind, node)
				f.write(tc.turn)
				f.wantWaiting(t)
				f.write(tc.turn + ended(tc.kind, "FINAL"))
				f.wantOnce(t, "FINAL")
			})
		}
	}
}

// Codex marks its answer. What it calls after that, to report or tidy up,
// doesn't unsay it.
func TestSettleSendsMarkedAnswerBeforeTools(t *testing.T) {
	final := strings.Replace(codexAssistantLine("FINAL"), `"assistant"`, `"assistant","phase":"final_answer"`, 1)
	result := func(code string) string {
		return `{"type":"response_item","payload":{"type":"function_call_output","call_id":"u1","output":"Process exited with code ` + code + `\nOutput:\nx"}}` + "\n"
	}
	complete := `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1","last_agent_message":"FINAL"}}` + "\n"
	for name, tools := range map[string]string{
		"one":     toolOnly("codex") + result("0"),
		"failed":  toolOnly("codex") + result("1"),
		"several": toolOnly("codex") + result("0") + toolOnly("codex") + result("0"),
	} {
		for _, node := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/local", true: "/node"}[node], func(t *testing.T) {
				f := newSettleFixture(t, "codex", node)
				f.write(codexAssistantLine("MID") + toolOnly("codex") + result("0") + final + tools)
				f.wantWaiting(t)
				f.write(codexAssistantLine("MID") + toolOnly("codex") + result("0") + final + tools + complete)
				f.wantOnce(t, "FINAL")
			})
		}
	}
}

// The screen shows the turn that followed: an error there is not about the
// answer already given.
func TestLaterTurnErrorSparesAnswer(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write(ended(kind, "FINAL") + askedLine(t, kind, "t-next"))
		f.pane.screen = agyIndividualQuotaScreen
		f.wantOnce(t, "FINAL")

		draft := newSettleFixture(t, kind, node)
		d, err := draft.h.newDraft(draft.w.Conv, "")
		if err != nil {
			t.Fatal(err)
		}
		draft.sp.mu.Lock()
		request := draft.sp.ingestLocked(inboxDraftSource, draftThreadPrefix+d.ID, "you", "write a draft", "", draft.w.Name, d.ID)
		draft.w.ConvTrigger, draft.w.DraftTrigger = "", request.ID
		draft.sp.mu.Unlock()
		draft.request = request
		draft.write(ended(kind, "FINAL") + askedLine(t, kind, "t-next"))
		draft.pane.screen = agyIndividualQuotaScreen
		draft.sp.finishDraftTurn(t.Context(), draft.w, request.ID, false)
		if got, ok := draft.h.getDraft(d.ID); !ok || got.Draft != "FINAL" {
			t.Fatalf("draft = %+v, want FINAL", got)
		}
	})
}

// A turn that has only called tools is still working; one that is over without
// a word is empty, and says so at once.
func TestSettleTellsToolWorkFromEmptyTurn(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		f := newSettleFixture(t, kind, node)
		f.write(toolOnly(kind))
		f.wantWaiting(t)
		f.write(toolOnly(kind) + ended(kind, "FINAL"))
		f.wantOnce(t, "FINAL")

		over := map[string]string{
			"claude": `{"type":"assistant","message":{"id":"end","stop_reason":"end_turn","content":[{"type":"thinking","thinking":""}]}}` + "\n" + claudeTurnTime,
			"codex":  codexTurnNoReply,
			"agy":    `{"type":"PLANNER_RESPONSE","status":"CANCELED"}` + "\n",
		}[kind]
		for _, turn := range []string{"", toolOnly(kind) + over, midTurn(kind) + over} {
			if turn == "" && kind == "codex" {
				continue // its start mark alone means it is running
			}
			empty := newSettleFixture(t, kind, node)
			empty.write(turn)
			checkLarkNoAnswer(t, empty.settle(t), empty.request)
		}
	})
}

// An agent that exits right after answering still has its answer sent, once.
// Anything it had not finished, or that belongs to another request, does not go.
func TestExitedAgentSettlesFinishedAnswer(t *testing.T) {
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		for _, tc := range []struct{ name, turn, want string }{
			{"finished", midTurn(kind) + ended(kind, "FINAL"), "FINAL"},
			{"then another message", ended(kind, "FINAL") + askedLine(t, kind, "t-next"), "FINAL"},
			{"midway", midTurn(kind), ""},
			{"only the next one finished", midTurn(kind) + askedLine(t, kind, "t-next") + ended(kind, "NEXT"), ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newSettleFixture(t, kind, node)
				f.write(tc.turn)
				f.pane.kind = "" // herdr has nothing left to say about it
				f.sp.mu.Lock()
				f.w.Cwd = "/tmp"
				f.w.markEnded(time.Now())
				f.w.Status, f.w.CompletionSeq = "failed", 1
				f.sp.mu.Unlock()
				for range 2 {
					f.sp.workerDead(t.Context(), f.w)
				}
				outs := f.h.store.outs("conv = ?", f.w.Conv)
				if f.w.ConvTrigger != "" {
					t.Fatalf("request %q still held", f.w.ConvTrigger)
				}
				if tc.want == "" {
					if len(outs) != 0 {
						t.Fatalf("sent %+v", *outs[0])
					}
					return
				}
				f.wantOnce(t, tc.want)
			})
		}
	})
}

// "Started, waiting for it" is not the answer when the agent exits before the
// work it waits for is done. Only work seen on its screen counts: the short
// wait every turn ends with holds nothing back.
func TestExitDuringBackgroundWork(t *testing.T) {
	footers := map[string]string{"claude": "⏵⏵ bypass permissions on · 1 background task", "codex": "1 background terminal running", "agy": agyTaskFooter}
	exits := map[string]func(*testing.T, *settleFixture){
		"process": func(t *testing.T, f *settleFixture) { f.sp.workerDead(t.Context(), f.w) },
		"pane":    func(t *testing.T, f *settleFixture) { f.sp.settleExitedConvTurn(t.Context(), f.w) },
	}
	eachAgent(t, func(t *testing.T, kind string, node bool) {
		for name, exit := range exits {
			for _, tc := range []struct {
				name, footer, then string
				want               string
			}{
				{"still running", footers[kind], "", ""},
				{"done", footers[kind], ended(kind, "SECOND"), "SECOND"},
				{"none seen", "", "", "FIRST"},
			} {
				t.Run(name+"/"+tc.name, func(t *testing.T) {
					f := newSettleFixture(t, kind, node)
					f.w.Background, f.w.Cwd, f.w.CompletionSeq = newWorkerBackgroundWait(f.w, time.Now()), "/tmp", 1
					f.pane.detection = "❯\n" + tc.footer
					f.write(ended(kind, "FIRST"))
					f.sp.workerSettled(t.Context(), f.w, false)
					if outs := f.h.store.outs("conv = ?", f.w.Conv); len(outs) != 0 || f.w.Background == nil {
						t.Fatalf("settled during the wait: %+v", outs)
					}
					f.write(ended(kind, "FIRST") + tc.then)
					f.pane.kind, f.w.Background = "", nil
					f.w.markEnded(time.Now())
					exit(t, f)
					outs := f.h.store.outs("conv = ?", f.w.Conv)
					if tc.want == "" && len(outs) == 0 {
						return
					}
					if tc.want == "" || len(outs) != 1 || !strings.HasPrefix(outs[0].Text, tc.want) {
						t.Fatalf("sent %+v, want %q", outs, tc.want)
					}
				})
			}
		}
	})
}

// A pane that disappears takes the same path.
func TestGonePaneSettlesFinishedAnswer(t *testing.T) {
	f := newSettleFixture(t, "claude", false)
	f.write(ended("claude", "FINAL"))
	f.w.Status, f.w.CompletionSeq, f.w.Cwd = "working", 1, "/tmp"
	var fin []workerTickResult
	for range workerMissThreshold {
		f.sp.mu.Lock()
		fin, _, _, _ = f.sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{f.w.Name: f.w}, nil, nil, nil, nil)
		f.sp.mu.Unlock()
	}
	if len(fin) != 1 || !fin[0].exited || !f.w.Ended {
		t.Fatalf("gone pane: %+v", fin)
	}
	f.sp.settleExitedConvTurn(t.Context(), f.w)
	if f.w.ConvTrigger != "" {
		t.Fatalf("request %q still held", f.w.ConvTrigger)
	}
	f.wantOnce(t, "FINAL")
}
