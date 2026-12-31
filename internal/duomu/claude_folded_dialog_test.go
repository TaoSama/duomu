package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func foldedDialogAnswer(t *testing.T, sp *Super, worker, choice, lang string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"worker": worker, "choice": choice, "lang": lang})
	if err != nil {
		t.Fatal(err)
	}
	resp := httptest.NewRecorder()
	sp.s.superAnswer(resp, httptest.NewRequest(http.MethodPost, "/api/super/answer", strings.NewReader(string(body))))
	return resp
}

func TestClaudeFoldedDialogAnswer(t *testing.T) {
	const en = "Not shown in full. Confirm in the terminal."
	const zh = "内容没有显示完整，请在终端里确认"
	for _, fixture := range []string{"claude-folded-t115303", "claude-folded-t115459"} {
		t.Run(fixture, func(t *testing.T) {
			screen := readDialogFixture(t, fixture)
			for _, tc := range []struct {
				choice, lang, message string
				keys                  []string
			}{
				{choice: "1", lang: "en", message: en},
				{choice: "Yes", lang: "zh", message: zh},
				{choice: "No", keys: []string{"down", "enter"}},
				{choice: "2", keys: []string{"down", "enter"}},
				{choice: "esc", keys: []string{"esc"}},
			} {
				t.Run(tc.choice, func(t *testing.T) {
					sp, f, worker, _ := decisionTestSuper(t)
					pane := f.panes[worker.PaneID]
					pane.screen = screen
					sp.workerDialog(t.Context(), worker)
					entry := sp.lastAskLocked(worker.PaneID)
					if entry == nil || len(sp.st.Triggers) != 1 || !strings.Contains(sp.st.Triggers[0].Text, "is BLOCKED") {
						t.Fatalf("blocked event and card missing: entry=%+v triggers=%v", entry, sp.st.Triggers)
					}
					pane.screen = strings.NewReplacer("in 1:54,", "in 1:44,", "in 1:58,", "in 1:48,").Replace(screen)
					resp := foldedDialogAnswer(t, sp, worker.Name, tc.choice, tc.lang)
					if tc.message != "" {
						if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), tc.message) ||
							!strings.Contains(resp.Body.String(), `"truncated":true`) || entry.Ask.Done != nil || len(pane.sentKeys) != 0 {
							t.Fatalf("approval = %d %s, decision=%+v, keys=%v", resp.Code, resp.Body, entry.Ask.Done, pane.sentKeys)
						}
					} else if resp.Code != http.StatusOK || entry.Ask.Done == nil || !slices.Equal(pane.sentKeys, tc.keys) {
						t.Fatalf("rejection = %d %s, decision=%+v, keys=%v", resp.Code, resp.Body, entry.Ask.Done, pane.sentKeys)
					}
					if !strings.Contains(sp.st.Triggers[0].Text, en) || len(sp.notifyBuf) != 1 {
						t.Fatalf("missing truncated notice: triggers=%v notices=%v", sp.st.Triggers, sp.notifyBuf)
					}
					if note := noticeNote(sp.notifyBuf[0]); !strings.Contains(note.Body, zh) || !strings.Contains(note.bodyEN, en) || note.Answer != nil {
						t.Fatalf("truncated push = %+v", note)
					}
				})
			}
		})
	}
}

// Highlighting a lasting approval removes "tab to amend" from the key hint, and
// the command box shows the fold marker below the hint instead of above it.
func TestClaudeFoldedDialogAtEveryCursor(t *testing.T) {
	for _, box := range []struct {
		name    string
		options int
	}{{"command", 4}, {"edit", 3}, {"edit-v21330", 3}, {"create", 3}} {
		for cursor := 1; cursor <= box.options; cursor++ {
			fixture := fmt.Sprintf("claude-folded-%s-cursor%d", box.name, cursor)
			t.Run(fixture, func(t *testing.T) {
				sp, f, worker, _ := decisionTestSuper(t)
				pane := f.panes[worker.PaneID]
				pane.screen = readDialogFixture(t, fixture)
				a, visible := visibleApproval(pane.screen)
				if !visible || !a.Truncated || len(a.Choices) != box.options || !a.Choices[cursor-1].Current {
					t.Fatalf("visible=%v approval=%+v", visible, a)
				}
				mark := "改文件 · 显示不全"
				if box.name == "command" {
					mark = "执行命令 · 显示不全"
				}
				if got := classifyApproval(a); got == nil || got.Label != mark {
					t.Fatalf("mark = %+v, want %s", got, mark)
				}
				if slices.ContainsFunc(a.Choices[:box.options-1], func(c Choice) bool { return c.Reject }) || !a.Choices[box.options-1].Reject {
					t.Fatalf("only No is safe without the hidden rows: %+v", a.Choices)
				}
				sp.workerDialog(t.Context(), worker)
				for choice := 1; choice < box.options; choice++ {
					resp := foldedDialogAnswer(t, sp, worker.Name, strconv.Itoa(choice), "zh")
					if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), dialogTruncatedText) || len(pane.sentKeys) != 0 {
						t.Fatalf("approval %d = %d %s, keys=%v", choice, resp.Code, resp.Body, pane.sentKeys)
					}
				}
				keys := moveKeys(cursor-1, box.options-1)
				if resp := foldedDialogAnswer(t, sp, worker.Name, "No", "zh"); resp.Code != http.StatusOK || !slices.Equal(pane.sentKeys, keys) {
					t.Fatalf("rejection = %d %s, keys=%v, want %v", resp.Code, resp.Body, pane.sentKeys, keys)
				}
			})
		}
	}
}

func TestClaudeFoldedDialogSignedReadback(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "hub"
		if remote {
			name = "node"
		}
		t.Run(name, func(t *testing.T) {
			sp, f, worker, _ := decisionTestSuper(t)
			pane := f.panes[worker.PaneID]
			if remote {
				node := &Server{herdr: sp.s.herdr, node: true}
				hub, machine := remoteNode(t, f, node.NodeRoutes(), true)
				sp.s.herdr = hub
				worker.PaneID = join(worker.PaneID, machine.ID)
			}
			screen := readDialogFixture(t, "claude-folded-t115459")
			screen = strings.Replace(screen, "\n │ Dangerous", "\n"+dialogRule+"\n │ Dangerous", 1)
			pane.screen = screen
			sp.workerDialog(t.Context(), worker)
			sig, a := readAsk(t, sp, worker.PaneID)
			if !a.Truncated || !slices.Equal(choiceLabels(a), []string{"Yes", "No"}) {
				t.Fatalf("card = %+v", a)
			}
			pane.screen = strings.Replace(screen, "in 1:58,", "in 1:48,", 1)
			if latest, _ := readAsk(t, sp, worker.PaneID); latest != sig {
				t.Fatalf("countdown changed signature: %s → %s", sig, latest)
			}
			if code, out := decide(t, sp, map[string]any{"pane": worker.PaneID, "sig": sig, "choice": "Yes"}); code != 409 || out["truncated"] != true {
				t.Fatalf("card approval = %d %v, want 409 truncated", code, out)
			}

			// A separator below a command segment must not exclude that segment from the signature.
			pane.screen = strings.Replace(pane.screen, "find /tmp", "find /var/tmp", 1)
			if latest, _ := readAsk(t, sp, worker.PaneID); latest == sig {
				t.Fatal("changed command kept the signature")
			}
			if code, _ := decide(t, sp, map[string]any{"pane": worker.PaneID, "sig": sig, "choice": "No"}); code != 409 {
				t.Fatalf("stale card rejection = %d, want 409", code)
			}
			if resp := foldedDialogAnswer(t, sp, worker.Name, "esc", "en"); resp.Code != 409 || len(pane.sentKeys) != 0 {
				t.Fatalf("stale CLI rejection = %d %s, keys=%v", resp.Code, resp.Body, pane.sentKeys)
			}
			// A newly displayed dialog must be observed before the CLI can reject it.
			sp.workerDialog(t.Context(), worker)
			if resp := foldedDialogAnswer(t, sp, worker.Name, "No", "en"); resp.Code != 200 || !slices.Equal(pane.sentKeys, []string{"down", "enter"}) {
				t.Fatalf("fresh CLI rejection = %d %s, keys=%v", resp.Code, resp.Body, pane.sentKeys)
			}
		})
	}
}

// Automation stays on here: neither kind of hidden command may be approved by it.
func TestClaudeHiddenCommandIsNeverAutoApproved(t *testing.T) {
	for fixture, mark := range map[string]string{
		"claude-folded-edit-cursor1":     "改文件 · 显示不全",
		"claude-withheld-command":        "执行命令 · 显示不全",
		"claude-withheld-command-narrow": "执行命令 · 显示不全",
	} {
		t.Run(fixture, func(t *testing.T) {
			sp, f, worker, _ := decisionTestSuper(t)
			sp.st.Settings.AutoApproveCommand = true
			pane := f.panes[worker.PaneID]
			pane.screen = readDialogFixture(t, fixture)
			a, _ := visibleApproval(pane.screen)
			if got := classifyApproval(a); got == nil || got.Label != mark || !a.Truncated {
				t.Fatalf("mark = %+v, approval = %+v", got, a)
			}
			sp.workerDialog(t.Context(), worker)
			if len(pane.sentKeys) != 0 || len(sp.lastAutoApprove) != 0 || sp.lastAskLocked(worker.PaneID) == nil {
				t.Fatalf("keys=%v attempts=%v ask=%+v", pane.sentKeys, sp.lastAutoApprove, sp.lastAskLocked(worker.PaneID))
			}
			sig := askSig(a)
			if code, out := decide(t, sp, map[string]any{"pane": worker.PaneID, "sig": sig, "choice": "Yes"}); code != http.StatusConflict || len(pane.sentKeys) != 0 {
				t.Fatalf("card approval = %d %v, keys=%v", code, out, pane.sentKeys)
			}
			if code, out := decide(t, sp, map[string]any{"pane": worker.PaneID, "sig": sig, "choice": "No"}); code != http.StatusOK || !slices.Equal(pane.sentKeys, moveKeys(0, len(a.Choices)-1)) {
				t.Fatalf("card rejection = %d %v, keys=%v", code, out, pane.sentKeys)
			}
		})
	}
}

// Claude's scroll hint can cover the options: esc is the only answer that needs no guess.
func TestClaudeWithheldCommandWithCoveredNo(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	pane := f.panes[worker.PaneID]
	pane.screen = strings.Replace(readDialogFixture(t, "claude-withheld-command"), "  2. No", "  2. No       Waiting for your answer (ctrl+end) ↓", 1)
	a, visible := visibleApproval(pane.screen)
	if !visible || slices.ContainsFunc(a.Choices, func(c Choice) bool { return c.Reject }) {
		t.Fatalf("visible=%v choices=%+v", visible, a.Choices)
	}
	sp.workerDialog(t.Context(), worker)
	for _, choice := range []string{"1", "2", "No"} {
		if resp := foldedDialogAnswer(t, sp, worker.Name, choice, "zh"); resp.Code != http.StatusConflict || len(pane.sentKeys) != 0 {
			t.Fatalf("answer %s = %d %s, keys=%v", choice, resp.Code, resp.Body, pane.sentKeys)
		}
	}
	if resp := foldedDialogAnswer(t, sp, worker.Name, "esc", "zh"); resp.Code != http.StatusOK || !slices.Equal(pane.sentKeys, []string{"esc"}) {
		t.Fatalf("esc = %d %s, keys=%v", resp.Code, resp.Body, pane.sentKeys)
	}
	if a, visible := visibleApproval(readDialogFixture(t, "claude-withheld-options-covered")); visible {
		t.Fatalf("no option can be read: %+v", a)
	}
}

func TestClaudeCommandQuotingTheWithheldNotice(t *testing.T) {
	a, visible := visibleApproval(readDialogFixture(t, "claude-withheld-notice-quoted"))
	if !visible || a.Truncated || slices.ContainsFunc(a.Choices, func(c Choice) bool { return c.Reject }) {
		t.Fatalf("visible=%v approval=%+v", visible, a)
	}
}

func TestClaudeFoldedDialogWithWrappedQuestion(t *testing.T) {
	screen := strings.Replace(readDialogFixture(t, "claude-folded-edit-cursor2"), "make this edit to sample.txt?", "make this edit to\n a-rather-long-file-name.txt?", 1)
	a, visible := visibleApproval(screen)
	if mark := classifyApproval(a); !visible || !a.Truncated || mark == nil || mark.Label != "改文件 · 显示不全" {
		t.Fatalf("visible=%v mark=%+v approval=%+v", visible, mark, a)
	}
}

func TestClaudeFoldedCommandNamesVisibleDeletion(t *testing.T) {
	a, _ := visibleApproval(strings.Replace(readDialogFixture(t, "claude-folded-t115303"), "│  ) & wait", "│ rm -rf build", 1))
	if mark := classifyApproval(a); mark == nil || mark.Tone != "danger" {
		t.Fatalf("mark = %+v", mark)
	}
}

func TestClaudeFoldedFooterDoesNotReviveStaleChoices(t *testing.T) {
	screen := readDialogFixture(t, "claude-folded-t115303")
	for _, s := range []string{
		screen + "\n❯\n? for shortcuts\n",
		screen + "\nA different question follows:\n",
		strings.Replace(screen, "tab to amend · esc to cancel", "Enter to confirm · Esc to cancel", 1),
		strings.Replace(screen, "❯ 1. Yes", "  1. Yes", 1),
	} {
		if a, visible := visibleApproval(s); visible {
			t.Fatalf("stale choices became actionable: %+v", a)
		}
	}
}

func TestClaudeLongDialogCanBeAnsweredWhenFullyVisible(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	pane := f.panes[worker.PaneID]
	pane.screen = readDialogFixture(t, "claude-long-command-expanded")
	sig, a := readAsk(t, sp, worker.PaneID)
	if a.Truncated || !strings.Contains(a.Question, "Duomu dialog probe 01") || !strings.Contains(a.Question, "Duomu dialog probe 20") {
		t.Fatalf("expanded card should show the whole command: %+v", a)
	}
	body := map[string]any{"pane": worker.PaneID, "sig": sig, "choice": "Yes"}
	original := pane.screen
	pane.screen = strings.Replace(original, "Duomu dialog probe 01", "Duomu dialog probe A1", 1)
	if code, _ := decide(t, sp, body); code != 409 || len(pane.sentKeys) != 0 {
		t.Fatalf("first command line changed: status=%d keys=%v", code, pane.sentKeys)
	}
	pane.screen = original
	if code, out := decide(t, sp, body); code != 200 || out["picked"] != "Yes" || !slices.Equal(pane.sentKeys, []string{"enter"}) {
		t.Fatalf("expanded approval = %d %v, keys=%v", code, out, pane.sentKeys)
	}
}

func TestClaudeFoldedDialogRejectsCursorChangeBeforeWriting(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	pane := f.panes[worker.PaneID]
	pane.screen = readDialogFixture(t, "claude-folded-t115303")
	sig, _ := readAsk(t, sp, worker.PaneID)
	selection := dialogSelection{Sig: sig, By: byYou, Choice: "No", beforeSend: func() error {
		f.mu.Lock()
		pane.screen = strings.NewReplacer("❯ 1. Yes", "  1. Yes", "  2. No", "❯ 2. No").Replace(pane.screen)
		f.mu.Unlock()
		return nil
	}}
	if _, err := sp.s.submitDialog(t.Context(), worker.PaneID, selection, false); !errors.Is(err, errNotAsking) || len(pane.sentKeys) != 0 {
		t.Fatalf("moved cursor = %v, keys=%v", err, pane.sentKeys)
	}
	selection.beforeSend = nil
	if _, err := sp.s.submitDialog(t.Context(), worker.PaneID, selection, false); err != nil || !slices.Equal(pane.sentKeys, []string{"enter"}) {
		t.Fatalf("re-read cursor = %v, keys=%v", err, pane.sentKeys)
	}
}

func TestClaudeFoldedDialogRejectsReplacementBeforeWriting(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	pane := f.panes[worker.PaneID]
	pane.screen = readDialogFixture(t, "claude-folded-t115459")
	sig, _ := readAsk(t, sp, worker.PaneID)
	selection := dialogSelection{Sig: sig, By: byYou, Choice: "No", beforeSend: func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		// The replacement has the same options, cursor position and rejection keys.
		pane.screen = strings.Replace(pane.screen, "find /tmp", "find /var/tmp", 1)
		return nil
	}}
	if _, err := sp.s.submitDialog(t.Context(), worker.PaneID, selection, false); !errors.Is(err, errNotAsking) || len(pane.sentKeys) != 0 {
		t.Fatalf("replacement dialog = %v, keys=%v", err, pane.sentKeys)
	}
}

func TestClaudeFoldedDialogSessionPushOmitsOptions(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("session", "ordinary", "agent", "claude", "/work")
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = readDialogFixture(t, "claude-folded-t115459")
	push, err := newWebPush(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.push = push
	notes := sp.dialogNotes(t.Context(), []string{pane})
	if len(notes) != 1 {
		t.Fatalf("expected one session notification, got %+v", notes)
	}
	note := notes[0]
	if len(note.Choices) != 0 || note.Answer != nil || strings.Contains(note.Body, "Yes") || strings.Contains(note.bodyEN, "Yes") ||
		!strings.Contains(note.Body, dialogTruncatedText) || !strings.Contains(note.bodyEN, dialogTruncatedTextEN) || note.Hash != "#/d/pane/"+pane {
		t.Fatalf("folded session notification = %+v", note)
	}
}
