package duomu

import (
	"net/http"
	"strings"
	"testing"
)

// What the user writes for this handover outranks the old session: the note
// first, then a goal changed in the preview. An unchanged goal stays old.
func TestHandoverEditedGoalOutranksOldConversation(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	pane := idleClaudePane(t, s, f, "改完就上线")
	_, prev, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	oldTurn := turnIndex(t, prev.Brief, "user")
	for _, tc := range []struct{ goal, heading string }{
		{"只评审，不上线", "\n## New goal set for this handover\n"},
		{prev.Brief.Goal + " \r\n", "\n## First goal in the old session\n"},
	} {
		src, herr := s.resolveSwitchSource(t.Context(), "pane", pane, "")
		if herr != nil {
			t.Fatal(herr)
		}
		b, herr := (&handoverSelection{Revision: prev.Revision, Goal: tc.goal, Turns: []int{oldTurn}}).apply(src, s.extractHandoverBrief(t.Context(), src, "先别合并"))
		if herr != nil {
			t.Fatal(herr)
		}
		prompt, _ := renderHandoverPrompt(b)
		at := -1
		for _, want := range []string{"added instructions come first, then the new goal, then the old session", "先别合并", tc.heading + compactHandoverText(tc.goal), "User: 改完就上线"} {
			i := strings.Index(prompt, want)
			if i <= at {
				t.Fatalf("%q is missing or out of order:\n%s", want, prompt)
			}
			at = i
		}
	}
	status, body, he := callSwitch(s, agentSwitchRequest{SourceKind: "pane", SourceID: pane, TargetKind: "codex",
		Selection: &handoverSelection{Revision: prev.Revision, Goal: "只评审，不上线", Turns: []int{oldTurn}}})
	if he != nil || status != http.StatusOK {
		t.Fatalf("switch = %d %+v", status, he)
	}
	if said := strings.Join(f.panes[body["pane_id"].(string)].said, "\n"); !strings.Contains(said, "## New goal set for this handover\n只评审，不上线") {
		t.Fatalf("the new session did not get the new goal as such:\n%s", said)
	}
}

// A worker's first delivery is cut at workerTaskLimit. What the user wrote for
// the handover, and the order to read the rest first, must be inside the cut.
func TestHandoverFirstDeliveryKeepsNewInstructions(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	pane := idleClaudePane(t, s, f, "合并")
	src, herr := s.resolveSwitchSource(t.Context(), "pane", pane, "")
	if herr != nil {
		t.Fatal(herr)
	}
	b := buildHandoverBrief("合并", []*Message{
		{Kind: "user", Text: strings.Repeat("旧", 900)}, {Kind: "assistant", Text: strings.Repeat("旧", 900)},
		{Kind: "user", Text: strings.Repeat("旧", 900)}, {Kind: "user", Text: "旧对话结尾"},
	}, "暂缓合并")
	b, herr = (&handoverSelection{Revision: briefRevision(src, b), Goal: "只评审", Turns: []int{0, 1, 2, 3}}).apply(src, b)
	if herr != nil {
		t.Fatal(herr)
	}
	task, _ := renderHandoverPrompt(b)
	const bin = "duomu"
	sp := s.currentSuper()
	w := &Worker{Name: "worker-test", Thread: mainThread, Task: task}
	tr := sp.Ingest("system", w.Thread, routerName, workerBrief(bin, w), "", w.Name, w.Name)
	prompt := sp.deliveryPrompt(w.Name, bin, []*Trigger{tr}, larkDelivery{}, false, 0)
	if strings.Contains(prompt, "旧对话结尾") || strings.Count(prompt, "… [spilled; run `") != 1 {
		t.Fatalf("the fixture must exceed the first delivery:\n%s", prompt)
	}
	mustInclude(t, prompt, "暂缓合并", "只评审", "read the full text before you do anything else")
}
