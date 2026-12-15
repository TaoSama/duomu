package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAutoApproveCommandDedupeAndReset(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.panes[w.PaneID].screen = agyCommandDialog
	sp.st.Settings.AutoApproveCommand = true
	ctx := context.Background()

	sp.workerDialog(ctx, w)
	// Simulate dialog still visible after dialogRedraw window without leaving blocked.
	sp.mu.Lock()
	w.Status = "blocked"
	sp.lastAnswer[w.PaneID] = time.Now().Add(-time.Minute)
	sp.mu.Unlock()
	sp.s.dialogs.mu.Lock()
	delete(sp.s.dialogs.panes, w.PaneID)
	sp.s.dialogs.mu.Unlock()

	sp.workerDialog(ctx, w)
	f.mu.Lock()
	firstKeys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if len(firstKeys) != 2 {
		t.Fatalf("dedupe failed: sentKeys = %v, want single submission [down enter]", firstKeys)
	}
	if len(sp.st.Entries) != 0 || len(sp.st.Triggers) != 0 {
		t.Fatalf("slow redraw must not create chat card or router trigger: entries=%d triggers=%d", len(sp.st.Entries), len(sp.st.Triggers))
	}
	if got := countActivityKind(t, sp.db, "auto_approve"); got != 1 {
		t.Fatalf("slow redraw must record exactly one auto_approve activity row, got %d", got)
	}

	// After the pane leaves blocked, cleanup clears lastAutoApprove so a later dialog works.
	sp.mu.Lock()
	sp.cleanupBlockedDialogsLocked([]Agent{{PaneID: w.PaneID, AgentStatus: "working"}}, map[string]bool{"": true})
	w.Status = "blocked"
	sp.mu.Unlock()

	sp.workerDialog(ctx, w)
	f.mu.Lock()
	afterKeys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if len(afterKeys) != 4 {
		t.Fatalf("expected second approval after leaving blocked, sentKeys = %v", afterKeys)
	}
}

func TestAutoApproveCommandSettingsPatchPreservesValue(t *testing.T) {
	sp, _, _, _ := decisionTestSuper(t)
	sp.st.Settings.AutoApproveCommand = true
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
		}
		return rec
	}

	post(`{"settings":{"reply_chars":240}}`)
	if got := sp.settings(); !got.AutoApproveCommand || got.ReplyChars != 240 {
		t.Fatalf("partial update reset auto-approve: %+v", got)
	}
	post(`{"settings":{"auto_approve_command":false}}`)
	if sp.settings().AutoApproveCommand {
		t.Fatal("explicit opt-out was not applied")
	}
	post(`{"settings":{"quiet_chat":true}}`)
	if got := sp.settings(); got.AutoApproveCommand || !got.QuietChat {
		t.Fatalf("partial update must preserve explicit opt-out: %+v", got)
	}
}

func TestAutoApproveCommandHotEnableViaAPIAndSettleOpenAsk(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.panes[w.PaneID].screen = agyCommandDialog
	ctx := context.Background()

	// Start with setting off: open DialogAsk is recorded.
	sp.st.Settings.AutoApproveCommand = false
	sp.workerDialog(ctx, w)
	openAsk := sp.lastAskLocked(w.PaneID)
	if openAsk == nil || openAsk.Ask.Done != nil {
		t.Fatalf("expected open DialogAsk while feature is off, got %+v", openAsk)
	}

	// Save auto_approve_command=true via settings API: must hot-enable without router relaunch.
	cur := sp.settings()
	cur.AutoApproveCommand = true
	body, _ := json.Marshal(map[string]any{"settings": cur})
	rec := httptest.NewRecorder()
	sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
	}
	if !sp.settings().AutoApproveCommand {
		t.Fatal("AutoApproveCommand not persisted in settings")
	}
	if sp.routerLaunchLocked().Options != nil {
		t.Fatalf("toggling AutoApproveCommand alone must not mark router launch options pending")
	}

	// Next blocked observation settles the already-open DialogAsk automatically.
	sp.workerDialog(ctx, w)
	if openAsk.Ask.Done == nil || openAsk.Ask.Done.By != byCollie {
		t.Fatalf("expected open DialogAsk settled by Collie, got %+v", openAsk.Ask.Done)
	}
}

func TestAutoApproveOtherPaneTrust(t *testing.T) {
	sp, f, _, _ := decisionTestSuper(t)
	sp.st.Settings.AutoApproveCommand = true
	pane := f.add("w2", "dev", "codex-1", "codex", "/workspace")
	f.panes[pane].screen = readDialogFixture(t, "codex-folder-trust")
	f.panes[pane].status = "blocked"
	kind, name, dir := "codex", "codex-1", "/workspace"

	sp.autoApproveOtherPanes(context.Background(), []Agent{{
		PaneID: pane, Name: &name, Agent: &kind, Cwd: &dir, AgentStatus: "blocked",
	}}, "")

	f.mu.Lock()
	keys := slices.Clone(f.panes[pane].sentKeys)
	f.mu.Unlock()
	if !slices.Equal(keys, []string{"enter"}) {
		t.Fatalf("trust sentKeys = %v, want [enter]", keys)
	}
}

func TestAutoApproveTrustDoesNotUnfoldReplacementQuestion(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.AutoApproveCommand = true
	pane := f.add("w2", "codex-1", "codex-1", "codex", "/tmp/work")
	f.panes[pane].screen = readDialogFixture(t, "codex-question-queued")
	f.panes[pane].unfolded = readDialogFixture(t, "codex-question-expanded")
	trust, visible := visibleApproval(readDialogFixture(t, "codex-folder-trust"))
	if !visible {
		t.Fatal("trust fixture is not visible")
	}

	sp.autoApproveTrust(context.Background(), pane, nil, trust)

	f.mu.Lock()
	keys := slices.Clone(f.panes[pane].sentKeys)
	f.mu.Unlock()
	if len(keys) != 0 {
		t.Fatalf("replacement question must not be unfolded or answered, keys=%v", keys)
	}
}

func TestTrustOwnDirLegacyFallback(t *testing.T) {
	for _, tc := range []struct {
		name     string
		auto     bool
		paused   bool
		wantKeys []string
	}{
		{name: "automatic approval", auto: true, wantKeys: []string{"down", "enter"}},
		{name: "legacy own-directory bypass", wantKeys: []string{"down", "enter"}},
		{name: "paused automatic approval", auto: true, paused: true},
		{name: "paused legacy bypass", paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.AutoApproveCommand = tc.auto
			sp.st.Settings.Paused = tc.paused
			pane := f.add("w0", "router", routerName, "claude", sp.routerDir())
			f.panes[pane].screen = strings.Replace(readDialogFixture(t, "claude-folder-trust"), "/workspaces/project", sp.routerDir(), 1)

			sp.trustOwnDir(context.Background(), pane)

			f.mu.Lock()
			keys := slices.Clone(f.panes[pane].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, tc.wantKeys) {
				t.Fatalf("sentKeys = %v, want %v", keys, tc.wantKeys)
			}
		})
	}
}

func TestAutoApproveOtherPanesAndConcurrentRace(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	sp.st.Settings.AutoApproveCommand = true
	f.panes[w.PaneID].screen = agyCommandDialog

	routerPane := f.add("w0", "collie", "collie", "claude", sp.routerDir())
	f.panes[routerPane].screen, f.panes[routerPane].status = agyCommandDialog, "blocked"

	otherPane := f.add("w2", "dev", "codex-1", "codex", "/tmp/work")
	f.panes[otherPane].screen = "Would you like to run the following command?\n  $ go test ./...\n" +
		"› 1. Yes, proceed\n" +
		"  2. Yes, and don't ask again for this command in this session\n" +
		"  3. No, and tell Codex what to do differently\n" +
		"  Press enter to confirm or esc to cancel"
	f.panes[otherPane].status = "blocked"

	agentKind := "codex"
	routerKind := "claude"
	otherName := "codex-1"
	routerStr := "collie"
	list := []Agent{
		{PaneID: routerPane, Name: &routerStr, Agent: &routerKind, AgentStatus: "blocked"},
		{PaneID: w.PaneID, Name: &w.Name, Agent: &routerKind, AgentStatus: "blocked"},
		{PaneID: otherPane, Name: &otherName, Agent: &agentKind, AgentStatus: "blocked"},
	}

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() { sp.autoApproveOtherPanes(context.Background(), list, routerPane) })
	}
	wg.Wait()

	f.mu.Lock()
	otherKeys := slices.Clone(f.panes[otherPane].sentKeys)
	routerKeys := slices.Clone(f.panes[routerPane].sentKeys)
	workerKeys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()

	if !slices.Equal(otherKeys, []string{"down", "enter"}) {
		t.Fatalf("non-worker pane sentKeys = %v, want single [down enter]", otherKeys)
	}
	if len(routerKeys) != 0 {
		t.Fatalf("router pane must not be auto-approved, got %v", routerKeys)
	}
	if len(workerKeys) != 0 {
		t.Fatalf("worker pane must be left to the worker loop, got %v", workerKeys)
	}
}

// Anyone-group lark-bot workers are ordinary workers now: the auto-approve
// chain must answer their permission dialogs exactly like a dispatched worker.
func TestAutoApproveCoversLarkBotGroupWorker(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	w.Conv = convID(larkBotID, botGroup)
	w.Thread = extThreadPrefix + w.Conv
	w.Restricted = false
	f.panes[w.PaneID].screen = agyCommandDialog

	if !sp.workerBypassesLocked(w) {
		t.Fatal("lark-bot group worker must be treated as a bypass worker")
	}

	// Automation off: dialogs are left for a human, nothing is sent.
	sp.workerDialog(context.Background(), w)
	f.mu.Lock()
	if keys := slices.Clone(f.panes[w.PaneID].sentKeys); len(keys) != 0 {
		f.mu.Unlock()
		t.Fatalf("dialog auto-approved with automation off: %v", keys)
	}
	f.mu.Unlock()

	// Automation on: the always-allow choice is submitted through the same
	// chain every other worker uses.
	sp.st.Settings.AutoApproveCommand = true
	sp.workerDialog(context.Background(), w)
	f.mu.Lock()
	keys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if len(keys) == 0 {
		t.Fatal("lark-bot group worker dialog was not auto-approved")
	}
	attempt, ok := sp.lastAutoApprove[w.PaneID]
	if !ok || !attempt.approved {
		t.Fatalf("auto-approve record missing for group worker: %+v", sp.lastAutoApprove)
	}
}
