package duomu

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func coldRouterTest(t *testing.T, state string) (*Super, *fakeHerdr, string) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	const gen = 7
	target := routerTargetRef{SlotID: "backup", Kind: "claude", Model: "backup-model", Effort: "high", Args: []string{"--verbose"}}
	sp.routerFallback = routerFallbackRuntime{
		HubInstanceID: "fafacafe", SwitchGen: gen, Phase: fallbackSwitching,
		Intent: &routerSwitchIntent{Gen: gen, State: state, Target: target,
			TargetActive: true, TargetSlotID: target.SlotID, LaunchStartedAt: now.Add(-2 * coldSwitchLaunchGrace)},
		PendingTail: &coldSwitchTailRef{Gen: gen, CreatedAt: now},
	}
	saveColdRouterTest(t, sp)
	return sp, f, routerGenLabel(sp.routerFallback.HubInstanceID, gen)
}

func saveColdRouterTest(t *testing.T, sp *Super) {
	t.Helper()
	if err := sp.saveRouterFallbackLocked(); err != nil {
		t.Fatal(err)
	}
	sp.routerFallback = routerFallbackRuntime{}
	if err := sp.loadRouterFallback(); err != nil {
		t.Fatal(err)
	}
}

func coldRouterPass(t *testing.T, sp *Super) error {
	t.Helper()
	return sp.reconcileColdSwitchPass(t.Context(), sp.routerFallback.HubInstanceID, *sp.routerFallback.Intent)
}

func assertPublishedColdRouter(t *testing.T, sp *Super, f *fakeHerdr, gen uint64, name string) {
	t.Helper()
	rt := sp.routerFallback
	i := rt.Intent
	if i.State != coldSwitchAwaitingReceipt || i.Gen != gen || rt.SwitchGen != gen ||
		rt.PendingTail == nil || rt.PendingTail.Gen != gen || !rt.Active || rt.CurrentSlotID != "backup" ||
		rt.Current.Model != "backup-model" || rt.Phase != fallbackActive {
		t.Fatalf("published runtime = %+v; intent = %+v", rt, i)
	}
	if p := f.panes[i.NewPane]; p == nil || p.name != name || f.ws[p.ws] != routerGenLabel(rt.HubInstanceID, gen) {
		t.Fatalf("published wrong pane or workspace: %+v", p)
	}
	var launch routerLaunch
	var saved string
	if err := sp.db.QueryRow("SELECT v FROM kv WHERE k='router_on'").Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(saved), &launch); err != nil {
		t.Fatal(err)
	}
	run := sp.routerRunLocked()
	if sp.routerAgent() != name || launch.Options == nil ||
		len(launch.Options.Args) != 1 || launch.Options.Args[0] != "--verbose" ||
		run == nil || *run != [2]string{"backup-model", "high"} {
		t.Fatalf("actual launch not published: %+v, run %+v", launch, run)
	}
}

func bareColdPane(p *fakePane) {
	p.shellPID, p.fgGroup, p.foregroundPID = 101, 101, 101
	p.foregroundName = "bash"
}

func TestColdRouterCloseOldAndLaunchKeepsSharedPane(t *testing.T) {
	sp, f, _ := coldRouterTest(t, coldSwitchPlanned)
	ws := "old"
	old := f.add(ws, routerLabel, routerName, "claude", sp.routerCwd(""))
	f.panes[old].session = "previous-session"
	sibling := ws + ":p2"
	f.panes[sibling] = &fakePane{ws: ws, cwd: filepath.Dir(sp.routerCwd(""))}
	sp.routerFallback.Intent.OldPane, sp.routerFallback.Intent.OldSession = old, "previous-session"
	saveColdRouterTest(t, sp)
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	assertPublishedColdRouter(t, sp, f, 7, routerName)
	if f.panes[old] != nil || f.panes[sibling] == nil || sp.routerFallback.PreservedWorkspaces[ws] != routerLabel {
		t.Fatalf("old pane was not closed separately: %+v", f.panes)
	}
	sp.closeStaleRouterWorkspaces(t.Context())
	if f.panes[sibling] == nil {
		t.Fatal("ordinary cleanup closed the preserved sibling")
	}
}

func TestColdRouterB1RecoversCreationWithoutAnchorsWithSpareName(t *testing.T) {
	sp, f, label := coldRouterTest(t, coldSwitchLaunching)
	another := f.add("foreign", routerGenLabel("cafef00d", 7), routerName, "claude", sp.routerCwd(""))
	newPane := f.add("target", label, "", "claude", sp.routerCwd(""))
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	assertPublishedColdRouter(t, sp, f, 7, "collie-2")
	if sp.routerFallback.Intent.NewPane != newPane || f.panes[another] == nil || f.count("workspace.create") != 0 {
		t.Fatal("B1 launched again or adopted a different instance's pane")
	}
}

func TestColdRouterB2LeavesLaunchingAndUnknownShellsAlone(t *testing.T) {
	for _, tc := range []string{"grace", "pending-agent", "foreground", "unavailable-process-info"} {
		t.Run(tc, func(t *testing.T) {
			sp, f, label := coldRouterTest(t, coldSwitchLaunching)
			pane := f.add("target", label, "", "", sp.routerCwd(""))
			p := f.panes[pane]
			bareColdPane(p)
			switch tc {
			case "grace":
				sp.routerFallback.Intent.LaunchStartedAt = sp.now().Add(-coldSwitchLaunchGrace)
			case "pending-agent":
				p.kind, p.launchPending = "claude", true
			case "foreground":
				p.fgGroup, p.foregroundPID, p.foregroundName = 102, 102, "agent-start"
			case "unavailable-process-info":
				f.processInfoError = &HerdrError{Code: "unknown_method"}
			}
			if err := coldRouterPass(t, sp); err != nil {
				t.Fatal(err)
			}
			if sp.routerFallback.Intent.State != coldSwitchLaunching || f.count("pane.close") != 0 || f.count("workspace.close") != 0 {
				t.Fatalf("B2 closed or published a launch: %+v", sp.routerFallback.Intent)
			}
			sp.closeStaleRouterWorkspaces(t.Context())
			if f.panes[pane] == nil {
				t.Fatal("ordinary cleanup touched the active intent's workspace")
			}
		})
	}
}

func TestColdRouterB3SinglePaneLossAfterCloseRebuildsAtB4(t *testing.T) {
	sp, f, label := coldRouterTest(t, coldSwitchLaunching)
	pane := f.add("target", label, "", "", sp.routerCwd(""))
	bareColdPane(f.panes[pane])
	foreign := f.add("foreign", routerGenLabel("cafef00d", 7), "", "", sp.routerCwd(""))
	wrapHerdrDial(sp, f, func(method string, _ map[string]any) bool { return method == "workspace.close" })
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	if sp.routerFallback.Intent.NewPane != pane || sp.routerFallback.Intent.NewWorkspace != "target" || f.count("workspace.create") != 0 {
		t.Fatalf("lost ACK cleared anchors or attempted a rebuild: %+v", sp.routerFallback.Intent)
	}
	saveColdRouterTest(t, sp)
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	assertPublishedColdRouter(t, sp, f, 7, routerName)
	if f.panes[foreign] == nil {
		t.Fatal("B4 touched another instance workspace")
	}
}

func TestColdRouterB3B0SharedPaneRecovery(t *testing.T) {
	for _, reuse := range []string{"gone", "other-workspace", "other-label", "foreground", "still-bare"} {
		t.Run(reuse, func(t *testing.T) {
			sp, f, label := coldRouterTest(t, coldSwitchLaunching)
			pane := f.add("target", label, "", "", sp.routerCwd(""))
			bareColdPane(f.panes[pane])
			sibling := "target:p2"
			f.panes[sibling] = &fakePane{ws: "target", cwd: "/work/elsewhere"}
			sp.routerFallback.Intent.NewWorkspace, sp.routerFallback.Intent.NewPane = "target", pane
			saveColdRouterTest(t, sp)
			f.closeError = &HerdrError{Code: "close_failed"}
			if err := coldRouterPass(t, sp); err == nil {
				t.Fatal("B3 did not report the close failure")
			}
			i := sp.routerFallback.Intent
			if i.ClosingPaneID != pane || i.ClosingWorkspaceID != "target" ||
				sp.routerFallback.PreservedWorkspaces["target"] != label || f.count("workspace.close") != 0 {
				t.Fatalf("missing durable B0/preservation record: %+v", i)
			}
			f.closeError = nil
			switch reuse {
			case "gone":
				delete(f.panes, pane)
			case "other-workspace":
				f.ws["unrelated"] = "other"
				f.panes[pane].ws = "unrelated"
			case "other-label":
				f.ws["target"] = "unrelated"
			case "foreground":
				p := f.panes[pane]
				p.fgGroup, p.foregroundPID, p.foregroundName = 102, 102, "script"
			}
			saveColdRouterTest(t, sp)
			if err := coldRouterPass(t, sp); err != nil {
				t.Fatal(err)
			}
			assertPublishedColdRouter(t, sp, f, 8, routerName)
			wantCloses := 1
			if reuse == "still-bare" {
				wantCloses++
			}
			if n := f.count("pane.close"); n != wantCloses {
				t.Fatalf("B0 made %d pane.close calls", n)
			}
			wantPreserved := label
			if reuse == "other-label" {
				wantPreserved = ""
			}
			if sp.routerFallback.Intent.ClosingPaneID != "" || sp.routerFallback.Intent.ClosingWorkspaceID != "" ||
				sp.routerFallback.PreservedWorkspaces["target"] != wantPreserved {
				t.Fatal("new generation did not retain the sibling protection")
			}
			// Apply the same cleanup used by Dream to the preserved workspace.
			sp.closeOwnRouterWorkspaces(context.Background(), "", "", "")
			if f.panes[sibling] == nil || (reuse == "other-workspace" || reuse == "other-label" || reuse == "foreground") && f.panes[pane] == nil {
				t.Fatal("cleanup touched the surviving sibling or a reused pane")
			}
		})
	}
}

func TestColdRouterUnansweredTargetDoesNotAdvance(t *testing.T) {
	sp, f, _ := coldRouterTest(t, coldSwitchLaunching)
	sp.routerFallback.Intent.Target.Machine = "absent"
	sp.routerFallback.Intent.NewPane = "w1:p1@absent"
	sp.routerFallback.Intent.NewWorkspace = "w1@absent"
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	if f.count("workspace.create") != 0 || sp.routerFallback.Intent.NewPane != "w1:p1@absent" ||
		sp.routerFallback.Intent.State != coldSwitchLaunching {
		t.Fatal("missing list responses triggered a launch or cleared stale anchors")
	}
}

func TestColdRouterRestartRetainsPublishedTargetPendingReceipt(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "shared"}[shared], func(t *testing.T) {
			sp, f, label := coldRouterTest(t, coldSwitchLaunching)
			before := f.add("first", label, routerName, "claude", sp.routerCwd(""))
			if err := coldRouterPass(t, sp); err != nil {
				t.Fatal(err)
			}
			if shared {
				f.panes["first:p2"] = &fakePane{ws: "first", cwd: "/work/elsewhere"}
			}
			activated := sp.routerFallback.ActivatedAt
			if !activated.Equal(sp.now()) {
				t.Fatal("backup stability began before publication")
			}
			later := sp.now().Add(time.Hour)
			sp.nowFn = func() time.Time { return later }
			if err := sp.RestartRouter(t.Context()); err != nil {
				t.Fatal(err)
			}
			if f.panes[before] != nil || f.count("workspace.create") != 0 || sp.routerFallback.PendingTail == nil {
				t.Fatal("restart bypassed cold reconciliation")
			}
			if err := coldRouterPass(t, sp); err != nil {
				t.Fatal(err)
			}
			wantGen := uint64(7)
			if shared {
				wantGen++
				if f.panes["first:p2"] == nil {
					t.Fatal("restart closed the shared workspace")
				}
			}
			assertPublishedColdRouter(t, sp, f, wantGen, routerName)
			if sp.routerFallback.Intent.NewPane == before {
				t.Fatal("new launch did not update the receipt anchor")
			}
			if !sp.routerFallback.ActivatedAt.Equal(activated) {
				t.Fatal("restarting the same backup changed its activation time")
			}
			var notices int
			for _, e := range sp.st.Entries {
				if strings.Contains(e.Text, "已切至备用") {
					notices++
				}
			}
			if notices != 1 {
				t.Fatalf("restarting the same channel published %d switch notices, want 1", notices)
			}
		})
	}
}

func TestColdRouterPublishedSameAliasNoticeLinksPreviousSession(t *testing.T) {
	sp, f, _ := coldRouterTest(t, coldSwitchPlanned)
	old := f.add("old", routerLabel, routerName, "claude", sp.routerCwd(""))
	f.panes[old].session = "previous-session"
	intent := sp.routerFallback.Intent
	intent.OldPane, intent.OldSession = old, "previous-session"
	intent.TargetActive, intent.TargetSlotID, intent.SameAlias = false, "", true
	intent.Target.SlotID = ""
	sp.st.Settings.NotifyWebhook = "https://example.invalid/test"
	saveColdRouterTest(t, sp)
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	intent = sp.routerFallback.Intent
	if !intent.Published || intent.OldHistoryID == "" || sp.routerFallback.Phase != fallbackRotated ||
		!sp.routerFallback.LastSameAliasAt.Equal(sp.now()) {
		t.Fatalf("same-alias result missing archive or notice: %+v", intent)
	}
	if len(sp.notifyBuf) != 0 {
		t.Fatal("same-alias rotation sent an external notice")
	}
	entries := sp.st.Entries
	if len(entries) != 1 || entries[0].Ref != "h:"+intent.OldHistoryID || entries[0].Tone != "info" {
		t.Fatalf("same-alias result did not link the old conversation: %+v", entries)
	}
	var stored string
	if err := sp.db.QueryRow("SELECT data FROM entries WHERE id=?", entries[0].ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var persisted Entry
	if err := json.Unmarshal([]byte(stored), &persisted); err != nil || persisted.Ref != entries[0].Ref {
		t.Fatalf("same-alias link was not persisted with publication: %q, %v", stored, err)
	}
}

func TestColdRouterPrimaryRecoveryResetsOutageAfterPublish(t *testing.T) {
	sp, f, _ := coldRouterTest(t, coldSwitchLaunching)
	rt := &sp.routerFallback
	rt.Active, rt.HopsThisOutage = true, 3
	rt.SameAliasAttempts, rt.SameAliasConsecutiveFails = 2, 3
	rt.ActivatedAt = sp.now().Add(-time.Hour)
	rt.PrimaryReadyNotifiedAt, rt.ReadyDismissedAt = sp.now(), sp.now()
	rt.RecentTransitions = []routerTransitionStamp{{At: sp.now(), Kind: fallbackCrossSlot}}
	rt.Intent.TargetActive, rt.Intent.TargetSlotID = false, ""
	rt.Intent.Target.SlotID = ""
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	rt = &sp.routerFallback
	if rt.Active || rt.Phase != "" || rt.HopsThisOutage != 0 || rt.SameAliasAttempts != 0 || rt.SameAliasConsecutiveFails != 0 ||
		!rt.ActivatedAt.IsZero() || !rt.PrimaryReadyNotifiedAt.IsZero() || !rt.ReadyDismissedAt.IsZero() ||
		len(rt.RecentTransitions) != 1 || len(sp.st.Entries) != 0 || f.count("workspace.create") != 1 {
		t.Fatalf("primary recovery retained the old outage or dropped the hourly budget: %+v", rt)
	}
}

func TestColdRouterB1RecordsOriginalLaunchOptions(t *testing.T) {
	sp, f, label := coldRouterTest(t, coldSwitchLaunching)
	pane := f.add("new", label, routerName, "claude", sp.routerCwd(""))
	askAtLaunch := false
	sp.st.Settings.AskPermissions = true
	intent := sp.routerFallback.Intent
	intent.Target.Alias, intent.Target.Model = "backup", ""
	intent.LaunchAskPermissions, intent.LaunchModel = &askAtLaunch, "alias-model"
	saveColdRouterTest(t, sp)
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	launch := sp.routerLaunchLocked()
	actual, ok := sp.s.herdr.Run(pane)
	if launch.Options == nil || launch.Options.AskPermissions || !ok || actual[0] != "alias-model" {
		t.Fatalf("B1 replaced actual launch metadata with current preferences: options=%+v actual=%+v", launch.Options, actual)
	}
	configured := sp.routerRunLocked()
	if configured == nil || configured[0] != "" {
		t.Fatalf("launch-settings comparison would see a spurious model change: %+v", configured)
	}
}
