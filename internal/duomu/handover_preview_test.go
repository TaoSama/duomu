package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type handoverPreviewResp struct {
	Brief    handoverBrief `json:"brief"`
	Revision string        `json:"revision"`
}

func previewHandoverHTTP(t *testing.T, s *Server, req agentSwitchRequest) (int, handoverPreviewResp, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	s.previewHandover(w, httptest.NewRequest(http.MethodPost, "/api/handover/preview", bytes.NewReader(body)))
	var resp handoverPreviewResp
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("bad json %q: %v", w.Body.String(), err)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return w.Code, resp, raw
}

// idleClaudePane is an idle pane whose transcript has a goal and one reply.
func idleClaudePane(t *testing.T, s *Server, f *fakeHerdr, goal string) string {
	t.Helper()
	pane := f.add("w1", "ws-label", "old-agent", "claude", handoverProj(t, s))
	f.panes[pane].log = writeClaudeGoalFixture(t, t.TempDir(), goal)
	f.panes[pane].sessionPath = true
	f.onCreate = func(p *fakePane) { p.sim = true }
	return pane
}

func turnIndex(t *testing.T, b handoverBrief, role string) int {
	t.Helper()
	for i, turn := range b.Turns {
		if turn.Role == role {
			return i
		}
	}
	t.Fatalf("no %s turn in %+v", role, b.Turns)
	return -1
}

func TestHandoverPreviewThenSwitchCarriesOnlySelection(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	pane := idleClaudePane(t, s, f, "把交接功能的后端做完")
	code, prev, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	if code, _, raw := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane}); code != http.StatusOK || raw["max_chars"] != float64(handoverBriefMaxRunes) {
		t.Fatalf("preview must report the brief limit: %v", raw)
	}
	if code != http.StatusOK || prev.Revision == "" || prev.Brief.Goal != "把交接功能的后端做完" {
		t.Fatalf("preview = %d %+v", code, prev)
	}
	if f.count("pane.close") != 0 {
		t.Fatal("preview must not stop the source")
	}
	keep := turnIndex(t, prev.Brief, "assistant")
	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "codex", Note: "先补测试",
		Selection: &handoverSelection{Revision: prev.Revision, Goal: "只做后端，图表不改", Turns: []int{keep}},
	})
	if he != nil || status != http.StatusOK {
		t.Fatalf("switch = %d %v %+v", status, body, he)
	}
	prompt := strings.Join(f.panes[body["pane_id"].(string)].said, "\n")
	want, _ := renderHandoverPrompt(handoverBrief{Goal: "只做后端，图表不改", GoalEdited: true, Turns: []handoverTurn{prev.Brief.Turns[keep]}, Note: "先补测试"})
	if strings.TrimSpace(prompt) != strings.TrimSpace(want) {
		t.Fatalf("prompt =\n%s\nwant\n%s", prompt, want)
	}
	if strings.Contains(prompt, "把交接功能的后端做完") {
		t.Fatal("unselected turn leaked into the prompt")
	}
}

func TestHandoverSelectionStaleRevisionIs409WithoutSideEffects(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	pane := idleClaudePane(t, s, f, "原目标")
	_, prev, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	// The transcript moves on after the preview.
	f.panes[pane].log = writeClaudeGoalFixture(t, t.TempDir(), "新的目标")
	_, _, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "codex",
		Selection: &handoverSelection{Revision: prev.Revision, Goal: "原目标"},
	})
	if he == nil || he.status != http.StatusConflict || he.code != handoverCodeSourceChanged {
		t.Fatalf("want 409 source_changed, got %+v", he)
	}
	if f.count("pane.close") != 0 || f.panes[pane] == nil || len(f.panes) != 1 {
		t.Fatal("a stale selection must not stop the source or start a new agent")
	}
}

func TestHandoverSelectionRejectsInvalidAndEmpty(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	pane := idleClaudePane(t, s, f, "目标")
	_, prev, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	n := len(prev.Brief.Turns)
	for name, sel := range map[string]handoverSelection{
		"out of range":  {Revision: prev.Revision, Goal: "g", Turns: []int{n}},
		"not ascending": {Revision: prev.Revision, Goal: "g", Turns: []int{1, 0}},
		"empty":         {Revision: prev.Revision},
		"goal too long": {Revision: prev.Revision, Goal: strings.Repeat("长", handoverGoalMaxRunes+1)},
	} {
		sel := sel
		_, _, he := callSwitch(s, agentSwitchRequest{SourceKind: "pane", SourceID: pane, TargetKind: "codex", Selection: &sel})
		if he == nil || he.status != http.StatusBadRequest {
			t.Fatalf("%s: want 400, got %+v", name, he)
		}
	}
	if f.count("pane.close") != 0 {
		t.Fatal("rejected selections must not stop the source")
	}
}

func TestHandoverSelectionNoteOnlyIsAllowed(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	pane := idleClaudePane(t, s, f, "目标")
	_, prev, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "codex", Note: "只看补充说明",
		Selection: &handoverSelection{Revision: prev.Revision},
	})
	if he != nil || status != http.StatusOK {
		t.Fatalf("switch = %d %+v", status, he)
	}
	prompt := strings.Join(f.panes[body["pane_id"].(string)].said, "\n")
	if !strings.Contains(prompt, "只看补充说明") || strings.Contains(prompt, "## First goal in the old session") {
		t.Fatalf("note-only prompt = %s", prompt)
	}
}

func TestHandoverPreviewHTTPContract(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	code, _, raw := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "shell", SourceID: "x"})
	if code != http.StatusBadRequest || raw["error_code"] != handoverCodeInvalidRequest {
		t.Fatalf("bad kind = %d %v", code, raw)
	}
	code, _, raw = previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: "w9:missing"})
	if code < 400 || raw["error_code"] == nil {
		t.Fatalf("missing source = %d %v", code, raw)
	}
	// Same source, same transcript: the revision is stable across previews.
	pane := idleClaudePane(t, s, f, "稳定")
	_, a, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	_, b, _ := previewHandoverHTTP(t, s, agentSwitchRequest{SourceKind: "pane", SourceID: pane})
	if a.Revision == "" || a.Revision != b.Revision {
		t.Fatalf("revision unstable: %q vs %q", a.Revision, b.Revision)
	}
}

// The web preview counts characters on its own copy of renderHandoverPrompt
// (web/app-handover-preview.js); both sides check against this fixture.
func TestHandoverPromptMatchesWebFixture(t *testing.T) {
	data, err := os.ReadFile("../../scripts/test/fixtures/handover-prompt.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Goal   string         `json:"goal"`
		Edited bool           `json:"goal_edited"`
		Turns  []handoverTurn `json:"turns"`
		Note   string         `json:"note"`
		Want   string         `json:"want"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		got, _ := renderHandoverPrompt(handoverBrief{Goal: compactHandoverText(c.Goal), GoalEdited: c.Edited, Turns: c.Turns, Note: compactHandoverText(c.Note)})
		if got != c.Want {
			t.Fatalf("case %d drifted from the web fixture:\n%q\nwant\n%q", i, got, c.Want)
		}
	}
}
