package duomu

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func setLarkCommandDialog(f *fakeHerdr, w *Worker, command string) {
	f.panes[w.PaneID].screen = strings.Replace(agyCommandDialog, "go test ./...", command, 1)
	f.panes[w.PaneID].status = "blocked"
}

func TestLarkPresentationAddsFamilyAndBoundaries(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	choices := []Choice{{Label: "Yes, allow once", Text: "1"}, {Label: "Yes, and always allow in this conversation", Text: "2"}, {Label: "No, suggest changes", Text: "3"}}
	for _, tc := range []struct {
		name, command, boundary string
		count                   int
		family                  string
	}{
		{"grantable", "lark-cli base +record-list --base-token app --table-id tbl", "", 4, "lark-cli:base"},
		{"outbound", `lark-cli im +messages-send --chat-id oc_1 --text "hello"`, commandBoundaryOutbound, 2, ""},
		{"unknown", `lark-cli api --data '{"path":"/im/v1/messages"}'`, commandBoundaryUnknown, 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Approval{Title: "Run this command?", Question: "Run this command?\n  " + tc.command, Choices: slices.Clone(choices)}
			got := sp.s.presentApproval(a, w.PaneID)
			if got.CommandBoundary != tc.boundary || len(got.Choices) != tc.count {
				t.Fatalf("presentation = boundary %q choices %+v", got.CommandBoundary, got.Choices)
			}
			if tc.boundary != "" {
				for _, c := range got.Choices {
					if isAlwaysAllowChoice(c) {
						t.Fatalf("persistent choice survived: %+v", c)
					}
				}
			}
			for _, c := range got.Choices {
				if tc.family == "" && c.Family != "" {
					t.Fatalf("unexpected family choice: %+v", c)
				}
			}
			if tc.family != "" && (got.Choices[2].Family != tc.family || !isNegativeChoice(got.Choices[3])) {
				t.Fatalf("family must precede rejection: %+v", got.Choices)
			}
		})
	}
}

func TestLarkPresentationPlacesFamilyBeforeChineseRejection(t *testing.T) {
	choices := []Choice{{Label: "允许"}, {Label: "允许，这个会话里不再问"}, {Label: "不允许，告诉它怎么做"}}
	got := presentedCommandChoices(choices, "lark-cli:base", "")
	if len(got) != 4 || got[2].Family != "lark-cli:base" || got[3].Label != "不允许，告诉它怎么做" {
		t.Fatalf("Chinese family order = %+v", got)
	}
}

func TestLarkFamilyChoiceGrantsAndSendsAllowOnce(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	setLarkCommandDialog(f, w, "lark-cli base +record-list --base-token app --table-id tbl")
	sp.workerSettled(context.Background(), w, true)
	entry := sp.st.Entries[len(sp.st.Entries)-1]
	if entry.Ask.Family != "lark-cli:base" || len(entry.Ask.Choices) != 4 {
		t.Fatalf("recorded choices = %+v", entry.Ask)
	}
	label := commandFamilyChoice("lark-cli:base").Label
	if entry.Ask.Choices[2] != label || !isNegativeChoice(Choice{Label: entry.Ask.Choices[3]}) {
		t.Fatalf("recorded family choice must precede rejection: %+v", entry.Ask.Choices)
	}
	code, out := decide(t, sp, map[string]any{"id": entry.ID, "choice": label})
	if code != 200 || out["picked"] != label {
		t.Fatalf("family decision = %d %v", code, out)
	}
	if got := sp.settings().CommandFamilies; !slices.Equal(got, []string{"lark-cli:base"}) {
		t.Fatalf("grants = %v", got)
	}
	f.mu.Lock()
	keys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if !slices.Equal(keys, []string{"enter"}) {
		t.Fatalf("terminal keys = %v; family choice must submit allow-once", keys)
	}
	if d := decisionOf(t, sp, "id="+entry.ID); d.Answer == nil || d.Answer.Choice != label {
		t.Fatalf("recorded answer = %+v", d.Answer)
	}
}

func TestLarkFamilyChoicePreservesCursorlessNumber(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	setLarkCommandDialog(f, w, "lark-cli base +record-list --base-token app --table-id tbl")
	pane := f.panes[w.PaneID]
	pane.screen = strings.Replace(pane.screen, "> 1.", "  1.", 1)
	raw, asking := visibleApproval(pane.screen)
	if !asking || len(raw.Choices) == 0 || raw.Choices[0].Text != "1" || len(raw.Choices[0].Keys) != 0 {
		t.Fatalf("cursorless fixture = %+v", raw.Choices)
	}
	sp.workerSettled(context.Background(), w, true)
	entry := sp.st.Entries[len(sp.st.Entries)-1]
	label := commandFamilyChoice("lark-cli:base").Label
	if code, out := decide(t, sp, map[string]any{"id": entry.ID, "choice": label}); code != 200 {
		t.Fatalf("numbered family decision = %d %v", code, out)
	}
	if !slices.Equal(pane.writes, []string{"1"}) || len(pane.sentKeys) != 0 {
		t.Fatalf("numbered family writes = %v keys = %v, want text 1", pane.writes, pane.sentKeys)
	}
}

func TestLarkRemoteRouterAnswerUsesHubGrant(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	setLarkCommandDialog(f, w, "lark-cli base +record-list --base-token app --table-id tbl")
	node := &Server{herdr: sp.s.herdr, node: true}
	hub, machine := remoteNode(t, f, node.NodeRoutes(), true)
	sp.s.herdr = hub
	localPane := w.PaneID
	w.PaneID = join(localPane, machine.ID)
	w.Machine = machine.ID
	a, asking := visibleApproval(f.panes[localPane].screen)
	if !asking {
		t.Fatal("remote fixture lost its dialog")
	}
	sp.mu.Lock()
	sp.addAskLocked(w, &a, 0)
	sp.mu.Unlock()
	sp.st.Settings.CommandFamilies = []string{"lark-cli:base"}
	sp.mu.Lock()
	current := sp.lastAskLocked(w.PaneID)
	sp.mu.Unlock()
	if current == nil || current.Ask.Family != "lark-cli:base" {
		t.Fatalf("remote fixture ask = %+v", current)
	}
	if _, err := sp.answerPane(context.Background(), w.PaneID, byCollie, dialogSelection{Choice: "Yes, allow once"}); err != nil {
		t.Fatalf("remote granted Router answer: %v", err)
	}
	if keys := f.panes[localPane].sentKeys; !slices.Equal(keys, []string{"enter"}) {
		t.Fatalf("remote granted keys = %v", keys)
	}
}

func TestLarkPresentationWithoutAllowOnceOmitsFamily(t *testing.T) {
	a := Approval{Question: "lark-cli base +record-list --base-token app --table-id tbl", Choices: []Choice{{Label: "允许运行该命令"}, {Label: "不允许"}}}
	if family, boundary := commandPresentation(a); family != "" || boundary != "" {
		t.Fatalf("unrecognized allow-once presentation = %q %q", family, boundary)
	}
}

func TestDialogOriginNilWorker(t *testing.T) {
	if got := (&Super{}).dialogOriginLocked(nil); got != nil {
		t.Fatalf("nil worker origin = %+v", got)
	}
}

func TestLarkAutoApproveRequiresExplicitFamily(t *testing.T) {
	for _, tc := range []struct {
		name, command                    string
		global, grant, paused, automatic bool
	}{
		{name: "grant independent of global", command: "lark-cli base +record-list --base-token app --table-id tbl", grant: true, automatic: true},
		{name: "global alone is not enough", command: "lark-cli base +record-list --base-token app --table-id tbl", global: true},
		{name: "paused overrides grant", command: "lark-cli base +record-list --base-token app --table-id tbl", grant: true, paused: true},
		{name: "outbound stays manual", command: `lark-cli im +messages-send --chat-id oc_1 --text "hello"`, global: true, grant: true},
		{name: "unknown stays manual", command: "lark-cli unknown +future-action", global: true, grant: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			setLarkCommandDialog(f, w, tc.command)
			sp.st.Settings.AutoApproveCommand = tc.global
			sp.st.Settings.Paused = tc.paused
			if tc.grant {
				sp.st.Settings.CommandFamilies = []string{"lark-cli:base", "lark-cli:im", "lark-cli:unknown"}
			}
			sp.workerDialog(context.Background(), w)
			if keys := f.panes[w.PaneID].sentKeys; tc.automatic != (len(keys) > 0) {
				t.Fatalf("automatic = %v, keys = %v", tc.automatic, keys)
			}
			if tc.automatic && len(sp.st.Entries) != 0 {
				t.Fatalf("automatic command created a human card: %+v", sp.st.Entries)
			}
			if !tc.automatic && len(sp.st.Entries) == 0 {
				t.Fatal("manual command did not leave a human decision")
			}
		})
	}
}

func TestLarkOutboundAndUnknownRejectNonHumanAndPersistentChoices(t *testing.T) {
	for _, command := range []string{
		`lark-cli im +messages-send --chat-id oc_1 --text "hello"`,
		`lark-cli api --data '{"path":"/im/v1/messages"}'`,
	} {
		sp, f, w, _ := decisionTestSuper(t)
		setLarkCommandDialog(f, w, command)
		_, err := sp.answerPane(context.Background(), w.PaneID, byCollie, dialogSelection{Choice: "Yes, allow once"})
		if !errors.Is(err, errDialogNeedsHuman) {
			t.Fatalf("Router answer error = %v", err)
		}
		if keys := f.panes[w.PaneID].sentKeys; len(keys) != 0 {
			t.Fatalf("non-human sent keys: %v", keys)
		}
		sig := askSig(parseApproval(f.panes[w.PaneID].screen))
		if code, _ := decide(t, sp, map[string]any{"pane": w.PaneID, "sig": sig, "choice": "Yes, and always allow in this conversation for commands that start with 'go test'"}); code != 409 {
			t.Fatalf("persistent human choice status = %d", code)
		}
		if keys := f.panes[w.PaneID].sentKeys; len(keys) != 0 {
			t.Fatalf("persistent choice sent keys: %v", keys)
		}
		if code, _ := decide(t, sp, map[string]any{"pane": w.PaneID, "sig": sig, "choice": "Yes, allow once"}); code != 200 {
			t.Fatalf("human allow-once status = %d", code)
		}
	}
}

func TestLarkFamilyChoiceRollsBackOnlyNewGrantOnUncertainWrite(t *testing.T) {
	for _, existing := range []bool{false, true} {
		sp, f, w, _ := decisionTestSuper(t)
		setLarkCommandDialog(f, w, "lark-cli base +record-list --base-token app --table-id tbl")
		if existing {
			if _, err := sp.addCommandFamily("lark-cli:base"); err != nil {
				t.Fatal(err)
			}
		}
		sp.st.Settings.Paused = true // record the human card without consuming a pre-existing grant
		sp.workerSettled(context.Background(), w, true)
		sp.st.Settings.Paused = false
		entry := sp.st.Entries[len(sp.st.Entries)-1]
		wrapHerdrDial(sp, f, func(method string, _ map[string]any) bool {
			return method == "pane.send_keys"
		})
		label := commandFamilyChoice("lark-cli:base").Label
		if code, _ := decide(t, sp, map[string]any{"id": entry.ID, "choice": label}); code != 502 {
			t.Fatalf("uncertain write status = %d", code)
		}
		got := sp.settings().CommandFamilies
		if existing != slices.Contains(got, "lark-cli:base") {
			t.Fatalf("existing=%v grants after rollback = %v", existing, got)
		}
	}
}

func TestLarkFamilyRevokedDuringFinalReadSendsNoKeys(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	setLarkCommandDialog(f, w, "lark-cli base +record-list --base-token app --table-id tbl")
	sp.st.Settings.AutoApproveCommand = false
	if _, err := sp.addCommandFamily("lark-cli:base"); err != nil {
		t.Fatal(err)
	}
	inSecondRead, releaseRead := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	wrapHerdrDial(sp, f, func(method string, params map[string]any) bool {
		if method == "pane.read" && params["pane_id"] == w.PaneID && reads.Add(1) == 2 {
			close(inSecondRead)
			<-releaseRead
		}
		return false
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.workerDialog(context.Background(), w)
	}()
	<-inSecondRead
	if err := sp.revokeCommandFamily("lark-cli:base"); err != nil {
		t.Fatal(err)
	}
	close(releaseRead)
	<-done
	if keys := f.panes[w.PaneID].sentKeys; len(keys) != 0 {
		t.Fatalf("revoked grant sent keys: %v", keys)
	}
}

func TestRouterOwnPaneUsesOnlyExplicitLarkFamilyGrant(t *testing.T) {
	for _, tc := range []struct {
		name, command            string
		global, grant, automatic bool
	}{
		{name: "granted family with global off", command: "lark-cli base +record-list --base-token app --table-id tbl", grant: true, automatic: true},
		{name: "generic command with global on", command: "go test ./...", global: true},
		{name: "outbound with global and grant", command: `lark-cli im +messages-send --chat-id oc_1 --text "hello"`, global: true, grant: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, _, _ := decisionTestSuper(t)
			pane := f.add("w9", "router", routerName, "claude", "/")
			w := &Worker{PaneID: pane}
			setLarkCommandDialog(f, w, tc.command)
			sp.st.Settings.AutoApproveCommand = tc.global
			if tc.grant {
				sp.st.Settings.CommandFamilies = []string{"lark-cli:base", "lark-cli:im"}
			}
			sp.autoSkipRouterUpdate(context.Background(), pane)
			if keys := f.panes[pane].sentKeys; tc.automatic != (len(keys) > 0) {
				t.Fatalf("automatic = %v, keys = %v", tc.automatic, keys)
			}
		})
	}
}
