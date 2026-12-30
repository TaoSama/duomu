package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func multiBotAgents(t *testing.T, f *botTestFixture) {
	t.Helper()
	f.status.Store(&extproto.Status{State: extproto.StateOK, Bots: []extproto.BotStatus{
		{ID: "first", State: extproto.StateOK, Binding: f.binding.Load()},
		{ID: "second", State: extproto.StateOK, Binding: &extproto.ChannelBinding{ID: "app-2", Owner: botOwner}},
	}})
	f.run.refreshStatus(t.Context())
	f.sp.s.auths = newAuth(f.sp.db, "test")
	f.sp.s.auths.devices["test-mac"] = &Device{Kind: "machine", ID: "mac"}
}

func saveBotAgentProfile(t *testing.T, f *botTestFixture, profile larkBotAgentSettings, binding string) int {
	t.Helper()
	raw, err := json.Marshal(struct {
		BotID   string `json:"bot_id"`
		Binding string `json:"binding"`
		larkBotAgentSettings
	}{"first", binding, profile})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	f.sp.s.larkBotAgent(rec, httptest.NewRequest(http.MethodPost, "/api/ext/lark-bot/agent", bytes.NewReader(raw)))
	return rec.Code
}

func TestLarkBotAgentRoutesOnlyItsBinding(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	profile := larkBotAgentSettings{
		WorkerAgentSettings: WorkerAgentSettings{WorkerKind: "claude", WorkerMachine: "mac", WorkerCwd: "/work/first", WorkerModel: "sonnet", WorkerEffort: "high"},
		Enabled:             true, LimitToCwd: true, Instructions: "先核对项目文档。",
	}
	if code := saveBotAgentProfile(t, f, profile, "stale"); code != http.StatusConflict {
		t.Fatalf("stale binding saved: %d", code)
	}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	rec := httptest.NewRecorder()
	f.sp.s.larkBotAgent(rec, httptest.NewRequest(http.MethodGet, "/api/ext/lark-bot/agent?bot_id=first", nil))
	var saved larkBotAgentSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil || saved != profile {
		t.Fatalf("round trip: %+v %v", saved, err)
	}

	// A hub restart reloads the exact per-binding profile.
	f.h.loadBotAgents()
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "dedicated", Sender: botOwner, Text: "first request"})
	botReceive(t, f.bot, extproto.Message{ChatID: "app-2/oc_dm", ChatKind: "dm", ID: "default", Sender: botOwner, Text: "second request"})
	if len(f.sp.st.Triggers) != 2 {
		t.Fatalf("expected 2 triggers, got %d", len(f.sp.st.Triggers))
	}
	first, second := f.sp.st.Triggers[0], f.sp.st.Triggers[1]
	if !first.WaitForConvWorker || second.WaitForConvWorker || !f.sp.larkBotTargetLocked(second, routerName) {
		t.Fatalf("wrong routing: %+v %+v", first, second)
	}
	c, _ := f.h.store.conv(convID(larkBotID, botDM))
	route := f.h.larkBotRoute(c, f.run.set)
	w := &Worker{Name: "first-agent", Conv: c.ID, Thread: first.Thread, PaneID: "pane@mac", Cwd: "/work/first", Machine: "mac"}
	f.sp.st.Workers[w.Name] = w
	if f.sp.larkBotTargetLocked(first, w.Name) || f.sp.larkBotTargetLocked(first, routerName) {
		t.Fatal("old worker or Router accepted configured request")
	}
	w.BotAgentLaunch = route.launchKey()
	profile.LimitToCwd = false
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK ||
		!f.h.larkBotRoute(c, f.run.set).matches(w) {
		t.Fatalf("toggling the prompt restriction changed the launch: %d", code)
	}
	profile.LimitToCwd = true
	profile.Instructions = "改用三条简短要点。"
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save edited prompt = %d", code)
	}
	d, _, _, ok := f.sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{first})
	if !ok || d.instructions != profile.Instructions || d.cwd != w.Cwd {
		t.Fatalf("wrong worker policy: %+v, allowed=%t", d, ok)
	}
	text := f.sp.deliveryPrompt(w.Name, "collie", []*Trigger{first}, d, false, 0)
	for _, want := range []string{w.Cwd, profile.Instructions, "Read, search and write files and run commands only there.", "first request"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	profile.WorkerModel = "opus"
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("change launch = %d", code)
	}
	if f.h.larkBotRoute(c, f.run.set).matches(w) {
		t.Fatal("changing launch options matched the old worker")
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "still-queued", Sender: botOwner, Text: "queued"})
	queued := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	profile.Enabled = false
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("disable = %d", code)
	}
	f.sp.mu.Lock()
	f.sp.syncLarkBotRouteLocked(queued)
	f.sp.syncLarkBotRouteLocked(first)
	f.sp.mu.Unlock()
	if queued.WaitForConvWorker || !f.sp.larkBotTargetLocked(queued, routerName) || !first.WaitForConvWorker {
		t.Fatal("route changes must retarget unsent requests and preserve the in-flight journal")
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "disabled", Sender: botOwner, Text: "ordinary reply"})
	disabled := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	if disabled.WaitForConvWorker || !f.sp.larkBotTargetLocked(disabled, routerName) {
		t.Fatal("new request did not return to Router")
	}
}

func TestLarkBotAgentGroupUsesConfiguredLaunch(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	if _, _, err := f.h.store.changeConv(cid, func(c *InboxConv) error {
		c.Handler = handlerCollie
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := larkBotAgentSettings{WorkerAgentSettings: WorkerAgentSettings{
		WorkerKind: "claude", WorkerMachine: "mac", WorkerCwd: "/private", WorkerAlias: "cc",
	}, Enabled: true, LimitToCwd: true}
	if code := saveBotAgentProfile(t, f, p, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "untrusted", Sender: "ou_other", Text: "do it", Addressed: true})
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "group", Sender: botOwner, Text: "hello", Addressed: true, Thread: "topic"})
	if len(f.sp.st.Triggers) != 1 {
		t.Fatalf("expected one authorized trigger, got %d", len(f.sp.st.Triggers))
	}
	tr := f.sp.st.Triggers[0]
	c, _ := f.h.store.conv(cid)
	route := f.h.larkBotRoute(c, f.run.set)
	key := c.convKey("topic")
	worker := &Worker{Name: "group", Machine: "mac", Conv: key, Thread: tr.Thread, PaneID: "pane@mac",
		Cwd: "/private", BotAgentLaunch: route.launchKey()}
	f.sp.st.Workers[worker.Name] = worker
	// Group workers reuse the ordinary launch: no restricted flag is required
	// and the configured working directory is accepted as-is.
	if !f.sp.larkBotTargetLocked(tr, worker.Name) {
		t.Fatal("configured group worker was not accepted by the group route")
	}
	stale := *worker
	stale.BotAgentLaunch = "old-launch"
	f.sp.st.Workers["stale"] = &stale
	stale.Name = "stale"
	if f.sp.larkBotTargetLocked(tr, "stale") {
		t.Fatal("a worker with a stale launch key matched the current route")
	}
	d, _, _, ok := f.sp.prepareDelivery(worker.Name, worker.PaneID, []*Trigger{tr})
	if !ok || d.mode != larkOwner || d.cwd != "/private" {
		t.Fatalf("group policy: %+v allowed=%t", d, ok)
	}
}

// Anyone group workers reuse the ordinary dispatch launch: bypass permission
// flags and the Collie self-service tools are present, while the restricted
// lockdown flags and sandbox directories are gone. The auto-approve chain keys
// off workerBypassesLocked, so it must treat the group worker like any other
// bypass worker.
func TestLarkBotAgentGroupReusesOrdinaryLaunch(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	nodeHome := t.TempDir()
	nodeData := t.TempDir()
	t.Setenv("COLLIE_HOME", nodeData)
	f.sp.s.herdr, _ = remoteNode(t, f.terminal, (&Server{home: nodeHome, node: true}).NodeRoutes(), true)
	profile := larkBotAgentSettings{Enabled: true, WorkerAgentSettings: WorkerAgentSettings{
		WorkerKind: "claude", WorkerMachine: "mac", WorkerCwd: nodeHome, WorkerModel: "sonnet", WorkerEffort: "high",
	}}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	machine, err := f.sp.s.herdr.machine("mac")
	if err != nil {
		t.Fatal(err)
	}
	machine.Home, machine.Agents = nodeHome, []string{"claude"}
	starts := make(chan []string, 2)
	machine.conn.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := f.terminal.dial(ctx)
		if err != nil {
			return nil, err
		}
		return startCapture{conn, starts}, nil
	}

	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	if _, _, err := f.h.store.changeConv(cid, func(c *InboxConv) error {
		c.Handler = handlerCollie
		c.Anyone = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A non-owner member addressing the bot in the anyone group is the actual
	// public-trigger path this launch must cover.
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "group", Sender: "ou_other", Text: "hello", Addressed: true})
	request := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	c, _ := f.h.store.conv(cid)
	f.h.startConvWorker(c, "", Worker{}, request, f.h.larkBotRoute(c, f.run.set))

	worker := f.sp.convWorkerLocked(c, "")
	if worker == nil {
		t.Fatalf("group worker did not start: request=%s", request.Status)
	}
	if worker.Restricted || worker.RestrictedLaunch || worker.AskPermissions {
		t.Fatalf("group worker carries launch restrictions: %+v", worker)
	}
	if worker.Cwd != nodeHome {
		t.Fatalf("group worker cwd = %q, want configured %q", worker.Cwd, nodeHome)
	}
	if !f.sp.workerBypassesLocked(worker) {
		t.Fatal("auto-approve/bypass chain does not cover the anyone group worker")
	}
	for _, dir := range []string{filepath.Join(f.sp.dir, "ext-sandbox"), filepath.Join(nodeData, "ext-sandbox")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("restricted sandbox directory was created at %s", dir)
		}
	}
	var args []string
	select {
	case args = <-starts:
	case <-time.After(5 * time.Second):
		t.Fatal("group worker did not start through the ordinary launch path")
	}
	for _, want := range []string{"--model", "sonnet", "--effort", "high", "--dangerously-skip-permissions", "--allowedTools"} {
		if !slices.Contains(args, want) {
			t.Errorf("ordinary launch missing %q in %v", want, args)
		}
	}
	for _, banned := range []string{"--permission-mode", "--disallowedTools", "--ask-for-approval", "workspace-write"} {
		if slices.Contains(args, banned) {
			t.Errorf("restricted lockdown flag %q reached the group launch: %v", banned, args)
		}
	}

	// The configured working directory is part of the group launch identity:
	// changing it rotates the worker instead of reusing the old pane.
	route := f.h.larkBotRoute(c, f.run.set)
	profile.WorkerCwd = t.TempDir()
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save rotated profile = %d", code)
	}
	if f.h.larkBotRoute(c, f.run.set).launchKey() == route.launchKey() {
		t.Fatal("changing the group working directory must change the launch identity")
	}
}

// An anyone-group worker configured with a valid launcher alias starts through
// that alias verbatim (ordinary startAgentAs path), keeping its bypass switches
// instead of the deleted restricted alias sanitizer.
func TestLarkBotAgentGroupLaunchesThroughConfiguredAlias(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	nodeHome := t.TempDir()
	t.Setenv("COLLIE_HOME", t.TempDir())
	f.sp.s.herdr, _ = remoteNode(t, f.terminal, (&Server{home: nodeHome, node: true}).NodeRoutes(), true)
	profile := larkBotAgentSettings{Enabled: true, WorkerAgentSettings: WorkerAgentSettings{
		WorkerKind: "claude", WorkerMachine: "mac", WorkerCwd: nodeHome, WorkerAlias: "cc",
	}}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	machine, err := f.sp.s.herdr.machine("mac")
	if err != nil {
		t.Fatal(err)
	}
	machine.Home, machine.Agents = nodeHome, []string{"claude"}
	f.sp.s.aliases.put(machine.ID, aliasReport{RC: "~/.bashrc", Aliases: []LauncherAlias{{Name: "cc", Kind: "claude"}}}, nil)
	f.terminal.onCreate = func(p *fakePane) {
		p.screen = "% "
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "enter" {
				p.kind, p.status = "claude", "idle"
			}
		}
	}

	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	if _, _, err := f.h.store.changeConv(cid, func(c *InboxConv) error {
		c.Handler = handlerCollie
		c.Anyone = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "group", Sender: "ou_other", Text: "hello", Addressed: true})
	request := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	c, _ := f.h.store.conv(cid)
	f.h.startConvWorker(c, "", Worker{}, request, f.h.larkBotRoute(c, f.run.set))

	worker := f.sp.convWorkerLocked(c, "")
	if worker == nil {
		t.Fatalf("group worker did not start: request=%s", request.Status)
	}
	if worker.Restricted || worker.RestrictedLaunch {
		t.Fatalf("alias group worker must not be restricted: %+v", worker)
	}
	if workerAlias(worker) != "cc" || worker.Cwd != nodeHome {
		t.Fatalf("group worker lost its alias or cwd: %+v", worker)
	}
	if f.terminal.count("agent.start") != 0 {
		t.Fatal("an alias launch types a shell line, it must not call agent.start")
	}
	paneID, _, _ := strings.Cut(worker.PaneID, "@")
	pane := f.terminal.panes[paneID]
	if pane == nil || len(pane.writes) != 1 {
		t.Fatalf("expected one shell launch line, got pane=%v writes=%v", pane, pane == nil)
	}
	line := pane.writes[0]
	if !strings.HasPrefix(line, "cc ") {
		t.Fatalf("group launch did not go through the configured alias: %q", line)
	}
	for _, want := range []string{"--dangerously-skip-permissions", "--allowedTools"} {
		if !strings.Contains(line, want) {
			t.Errorf("alias launch missing %q: %s", want, line)
		}
	}
	if strings.Contains(line, "--permission-mode") || strings.Contains(line, "--disallowedTools") {
		t.Fatalf("restricted lockdown flags reached the alias launch: %s", line)
	}
}

func TestLarkBotRouteRejectsLegacyRestrictedWorker(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	c, _ := f.h.store.conv(convID(larkBotID, botGroup))
	// No enabled profile: both the route launch key and the legacy worker's
	// BotAgentLaunch are empty, so only the Restricted flag distinguishes them.
	route := f.h.larkBotRoute(c, f.run.set)
	if route.launchKey() != "" {
		t.Fatalf("disabled profile must yield an empty launch key, got %q", route.launchKey())
	}
	legacy := &Worker{Name: "old", Machine: route.machine, Restricted: true, Cwd: "/node/ext-sandbox/x"}
	if route.matches(legacy) {
		t.Fatal("a pre-upgrade restricted sandbox worker must not be reused by the ordinary route")
	}
	ordinary := &Worker{Name: "new", Machine: route.machine, Cwd: "/work/group"}
	if !route.matches(ordinary) {
		t.Fatal("an ordinary worker on the same machine must match the route")
	}
}

func TestLarkBotAgentMissingDirectoryDoesNotStartInHome(t *testing.T) {
	f := newBotTestFixture(t)
	w, _, err := f.sp.Spawn(SpawnSpec{Kind: "claude", Conv: "lark-bot:app-1/oc_dm",
		Cwd: filepath.Join(f.sp.dir, "missing"), BotAgentLaunch: "configured"})
	if err == nil || w != nil || f.terminal.count("workspace.create") != 0 {
		t.Fatalf("invalid directory started a worker: %v, %v", w, err)
	}
}

func stubHubAgent(t *testing.T, kind string) {
	t.Helper()
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, kind)
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	prevBin, hadBin := binCache.Load(kind)
	binCache.Store(kind, binPath)
	localAgentList.Lock()
	prevList, prevAt := slices.Clone(localAgentList.list), localAgentList.at
	localAgentList.list = []string{kind}
	localAgentList.at = time.Now()
	localAgentList.Unlock()
	t.Cleanup(func() {
		if hadBin {
			binCache.Store(kind, prevBin)
		} else {
			binCache.Delete(kind)
		}
		localAgentList.Lock()
		localAgentList.list, localAgentList.at = prevList, prevAt
		localAgentList.Unlock()
	})
}

func TestLarkBotAgentRejectsUnpairedMachine(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	f.openGroup(t)
	profile := larkBotAgentSettings{Enabled: true, WorkerAgentSettings: WorkerAgentSettings{WorkerKind: "claude", WorkerMachine: "unpaired"}}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusBadRequest {
		t.Fatalf("invalid machine %q: %d", profile.WorkerMachine, code)
	}
	f.h.botAgents[botAgentKey("first", f.binding.Load())] = profile // pre-existing unpaired profile
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "unpaired", Sender: botOwner, Text: "hello", Addressed: true})
	if len(f.sp.st.Triggers) != 0 {
		t.Fatal("group routed to unpaired machine")
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "dm", Sender: botOwner, Text: "hello"})
	request := f.sp.st.Triggers[0]
	c, _ := f.h.store.conv(convID(larkBotID, botDM))
	f.h.startConvWorker(c, "", Worker{}, request, f.h.larkBotRoute(c, f.run.set))
	if request.Status != "failed" || f.terminal.count("workspace.create") != 0 {
		t.Fatalf("unpaired machine accepted private worker: %s", request.Status)
	}
}

func TestLarkBotAgentAllowsHub(t *testing.T) {
	stubHubAgent(t, "claude")
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	f.openGroup(t)
	hubHome := f.sp.s.home
	f.sp.s.herdr.local.Home = hubHome
	profile := larkBotAgentSettings{Enabled: true, WorkerAgentSettings: WorkerAgentSettings{
		WorkerKind: "claude", WorkerMachine: "", WorkerCwd: hubHome, WorkerModel: "sonnet", WorkerEffort: "high",
	}}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save hub profile = %d, want 200", code)
	}

	// Group chat with configured hub profile triggers and starts on hub.
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "grp-hub", Sender: botOwner, Text: "hello", Addressed: true})
	if len(f.sp.st.Triggers) != 1 {
		t.Fatalf("group triggers = %d, want 1", len(f.sp.st.Triggers))
	}
	grpReq := f.sp.st.Triggers[0]
	gc, _ := f.h.store.conv(convID(larkBotID, botGroup))
	f.h.startConvWorker(gc, "", Worker{}, grpReq, f.h.larkBotRoute(gc, f.run.set))
	if grpReq.Status == "failed" {
		t.Fatalf("group worker failed on hub: %+v", grpReq)
	}
	gc, _ = f.h.store.conv(convID(larkBotID, botGroup))
	gw := f.sp.st.Workers[gc.Worker]
	if gw == nil || gw.Machine != "" || gw.Cwd != hubHome {
		t.Fatalf("group hub worker = %+v", gw)
	}
	if !f.sp.larkBotTargetLocked(grpReq, gw.Name) {
		t.Fatal("group hub worker must be accepted as target")
	}

	// DM with configured hub profile starts on hub and allows decision cards.
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "dm-hub", Sender: botOwner, Text: "hello"})
	if len(f.sp.st.Triggers) != 2 {
		t.Fatalf("triggers = %d, want 2", len(f.sp.st.Triggers))
	}
	dmReq := f.sp.st.Triggers[1]
	dc, _ := f.h.store.conv(convID(larkBotID, botDM))
	f.h.startConvWorker(dc, "", Worker{}, dmReq, f.h.larkBotRoute(dc, f.run.set))
	if dmReq.Status == "failed" {
		t.Fatalf("dm worker failed on hub: %+v", dmReq)
	}
	dc, _ = f.h.store.conv(convID(larkBotID, botDM))
	dw := f.sp.st.Workers[dc.Worker]
	if dw == nil || dw.Machine != "" || dw.Cwd != hubHome {
		t.Fatalf("dm hub worker = %+v", dw)
	}
	if !f.sp.larkBotTargetLocked(dmReq, dw.Name) {
		t.Fatal("dm hub worker must be accepted as target")
	}
	f.sp.mu.Lock()
	dmReq.Status = "delivered"
	dw.ConvTrigger = dmReq.ID
	askEntry := f.sp.addAskLocked(dw, &Approval{Question: "继续？", Choices: []Choice{{Label: "允许"}, {Label: "拒绝"}}}, 0)
	okDecision := f.sp.currentLarkDecisionLocked(f.sp.decisionLocked(askEntry.ID), dmReq, dw.Thread)
	f.sp.mu.Unlock()
	if !okDecision {
		t.Fatal("dm hub worker must allow decision cards")
	}

	// Default lark-bot on hub without custom profile (Chosen=false) also allows group dedicated agents.
	f.h.mu.Lock()
	delete(f.h.botAgents, botAgentKey("first", f.binding.Load()))
	set := f.h.sets[larkBotID]
	set.Machine, set.Chosen = "", false
	f.h.sets[larkBotID] = set
	f.run.set = set
	f.h.mu.Unlock()
	f.sp.mu.Lock()
	f.sp.st.Settings.WorkerKind = "claude"
	f.sp.mu.Unlock()
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "grp-default-hub", Sender: botOwner, Text: "again", Addressed: true})
	if len(f.sp.st.Triggers) != 3 {
		t.Fatalf("default hub group triggers = %d, want 3", len(f.sp.st.Triggers))
	}
	defReq := f.sp.st.Triggers[2]
	gc, _ = f.h.store.conv(convID(larkBotID, botGroup))
	f.h.startConvWorker(gc, "", *gw, defReq, f.h.larkBotRoute(gc, f.run.set))
	if defReq.Status == "failed" {
		t.Fatalf("default hub group worker failed: %+v", defReq)
	}
	gc, _ = f.h.store.conv(convID(larkBotID, botGroup))
	dw2 := f.sp.st.Workers[gc.Worker]
	if dw2 == nil || dw2.Machine != "" {
		t.Fatalf("default hub group worker = %+v", dw2)
	}
}

func TestLarkxDedicatedAgentAllowsHub(t *testing.T) {
	stubHubAgent(t, "claude")
	f := newBotTestFixture(t)
	hubHome := f.sp.s.home
	f.sp.s.herdr.local.Home = hubHome
	f.h.mu.Lock()
	f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: ""}
	f.h.cat[larkxID].Defaults.Handler = handlerAgent
	f.h.mu.Unlock()
	f.sp.mu.Lock()
	f.sp.st.Settings.WorkerKind = "claude"
	f.sp.mu.Unlock()
	f.sp.s.aliases.put("", aliasReport{RC: "~/.bashrc", Aliases: []LauncherAlias{{Name: "cc", Kind: "claude"}}}, nil)
	f.terminal.onCreate = func(p *fakePane) {
		p.screen = "% "
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "enter" {
				p.kind, p.status = "claude", "idle"
			}
		}
	}

	mine := true
	botReceive(t, f.account, extproto.Message{ChatID: "oc_dm", ChatKind: "dm", ID: "m-hub", Sender: "you", Owner: &mine, Text: "/ai cc 看看"})
	if len(f.sp.st.Triggers) != 1 {
		t.Fatalf("larkx hub triggers = %d, want 1", len(f.sp.st.Triggers))
	}
	req := f.sp.st.Triggers[0]
	if req.Alias != "cc" {
		t.Fatalf("resolved hub alias = %q, want cc", req.Alias)
	}
	c, _ := f.h.store.conv(convID(larkxID, "oc_dm"))
	f.h.startConvWorker(c, "", Worker{}, req, larkBotRoute{})
	if req.Status == "failed" {
		t.Fatalf("larkx hub worker failed: %+v", req)
	}
	c, _ = f.h.store.conv(convID(larkxID, "oc_dm"))
	w := f.sp.st.Workers[c.OwnerWorker]
	if w == nil || w.Machine != "" || workerAlias(w) != "cc" {
		t.Fatalf("larkx hub worker = %+v", w)
	}

	// Resuming an existing hub session stays on hub even after larkx moves to another machine.
	w.Ended, w.Status, w.Session = true, "gone", "sess-hub"
	f.h.mu.Lock()
	f.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "other-node"}
	f.h.mu.Unlock()
	botReceive(t, f.account, extproto.Message{ChatID: "oc_dm", ChatKind: "dm", ID: "m-resume", Sender: "you", Owner: &mine, Text: "/ai 继续"})
	if len(f.sp.st.Triggers) != 2 {
		t.Fatalf("larkx resume triggers = %d, want 2", len(f.sp.st.Triggers))
	}
	resumeReq := f.sp.st.Triggers[1]
	f.h.startConvWorker(c, "", *w, resumeReq, larkBotRoute{})
	if resumeReq.Status == "failed" {
		t.Fatalf("larkx hub resume failed: %+v", resumeReq)
	}
	c, _ = f.h.store.conv(convID(larkxID, "oc_dm"))
	resumed := f.sp.st.Workers[c.OwnerWorker]
	if resumed == nil || resumed.Machine != "" || resumed.Session != "sess-hub" {
		t.Fatalf("resumed hub worker = %+v", resumed)
	}
}

func TestLarkBotAgentReplacementClosesPreviousWorkspaceAfterTurn(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	nodeHome := t.TempDir()
	f.sp.s.herdr, _ = remoteNode(t, f.terminal, (&Server{home: nodeHome, node: true}).NodeRoutes(), true)
	profile := larkBotAgentSettings{Enabled: true, WorkerAgentSettings: WorkerAgentSettings{
		WorkerKind: "claude", WorkerMachine: "mac", WorkerCwd: nodeHome, WorkerModel: "sonnet", WorkerEffort: "high",
	}}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	machine, err := f.sp.s.herdr.machine("mac")
	if err != nil {
		t.Fatal(err)
	}
	machine.Home, machine.Agents = nodeHome, []string{"claude"}
	starts := make(chan []string, 2)
	machine.conn.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := f.terminal.dial(ctx)
		if err != nil {
			return nil, err
		}
		return startCapture{conn, starts}, nil
	}

	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "old", Sender: botOwner, Text: "old request"})
	c, _ := f.h.store.conv(convID(larkBotID, botDM))
	f.h.startConvWorker(c, "", Worker{}, f.sp.st.Triggers[0], f.h.larkBotRoute(c, f.run.set))
	old := f.sp.convWorkerLocked(c, "")
	if old == nil || old.Cwd != nodeHome || old.Kind != "claude" || old.Machine != "mac" {
		t.Fatalf("unexpected launch: %+v", old)
	}
	select {
	case args := <-starts:
		if !slices.Contains(args, "sonnet") || !slices.Contains(args, "high") {
			t.Fatalf("unexpected args: %v", args)
		}
	case <-time.After(time.Second):
		t.Fatal("first agent did not start")
	}

	old.ConvTrigger = f.sp.st.Triggers[0].ID
	profile.WorkerModel = "opus"
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "new", Sender: botOwner, Text: "new request"})
	c, _ = f.h.store.conv(c.ID)
	request := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	f.h.startConvWorker(c, "", *old, request, f.h.larkBotRoute(c, f.run.set))
	c, _ = f.h.store.conv(c.ID)
	current := f.sp.convWorkerLocked(c, "")
	if current == nil || current == old || !old.BotAgentRetiring || current.Model != "opus" || current.Session != "" {
		t.Fatalf("unexpected replacement: old=%+v current=%+v", old, current)
	}
	f.sp.finishBotAgentRetirements(t.Context(), map[string]bool{"mac": true})
	if f.terminal.count("pane.close") != 0 {
		t.Fatal("closed the previous worker during its turn")
	}
	f.sp.clearConvTrigger(old, old.ConvTrigger)
	old.Session = "fixture-session"
	localPane, _ := split(old.PaneID)
	f.terminal.mu.Lock()
	f.terminal.panes[localPane].screen = workerIdleScreen(old.Kind)
	f.terminal.mu.Unlock()
	f.sp.finishBotAgentRetirements(t.Context(), map[string]bool{"mac": true})
	if !old.Ended || old.WorkspaceID != "" || f.terminal.count("pane.close") != 1 {
		t.Fatalf("did not retire the previous worker: %+v", old)
	}
}

func TestLarkBotAgentRetiresWorkerWithoutWorkspace(t *testing.T) {
	f := newBotTestFixture(t)
	w := &Worker{Name: "old", Thread: "test", Status: "idle"}
	th := &Thread{Subscribers: []string{w.Name, "other"}}
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	f.sp.st.Threads[w.Thread] = th
	f.sp.retireBotAgentLocked(w)
	if !w.Ended || w.EndedAt.IsZero() || w.Status != "gone" || w.BotAgentRetiring || !slices.Equal(th.Subscribers, []string{"other"}) {
		t.Fatalf("worker still active after retirement: %+v, subscribers=%v", w, th.Subscribers)
	}
}

func TestLarkBotAgentAliasFailsClosed(t *testing.T) {
	f := newBotTestFixture(t)
	multiBotAgents(t, f)
	nodeHome := t.TempDir()
	t.Setenv("COLLIE_HOME", t.TempDir())
	h, machine := remoteNode(t, f.terminal, (&Server{home: nodeHome, node: true}).NodeRoutes(), true)
	f.sp.s.herdr = h
	machine.Home, machine.Agents = nodeHome, []string{"claude"}
	profile := larkBotAgentSettings{Enabled: true, WorkerAgentSettings: WorkerAgentSettings{
		WorkerKind: "claude", WorkerMachine: machine.ID, WorkerCwd: nodeHome, WorkerAlias: "missing-alias",
	}}
	if code := saveBotAgentProfile(t, f, profile, "app-1"); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	f.sp.s.aliases.put(machine.ID, aliasReport{RC: "~/.bashrc", Aliases: []LauncherAlias{{Name: "missing-alias", Kind: "codex"}}}, nil)
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "alias", Sender: botOwner, Text: "hello"})
	dm, _ := f.h.store.conv(convID(larkBotID, botDM))
	dmRequest := f.sp.st.Triggers[0]
	f.h.startConvWorker(dm, "", Worker{}, dmRequest, f.h.larkBotRoute(dm, f.run.set))
	if dmRequest.Status != "failed" || f.terminal.count("workspace.create") != 0 {
		t.Fatal("invalid alias silently fell back to direct launch")
	}

	f.openGroup(t)
	f.sp.routerLaunched = &routerLaunch{Machine: machine.ID}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "restricted", Sender: botOwner, Text: "hello", Addressed: true})
	if len(f.sp.st.Triggers) != 2 {
		t.Fatal("group request was rejected on the Router's computer")
	}
	group, _ := f.h.store.conv(convID(larkBotID, botGroup))
	request := f.sp.st.Triggers[1]
	f.h.startConvWorker(group, "", Worker{}, request, f.h.larkBotRoute(group, f.run.set))
	// Group workers resolve the configured alias through the ordinary launch
	// path: an alias that cannot be resolved must fail closed instead of
	// silently dropping to a plain agent.
	if worker := f.sp.convWorkerLocked(group, ""); worker != nil {
		t.Fatalf("an unusable alias must not start a group worker: %+v", worker)
	}
	if request.Status != "failed" || f.terminal.count("workspace.create") != 0 {
		t.Fatalf("group launch should fail closed without a workspace: status=%s", request.Status)
	}
}

type startCapture struct {
	net.Conn
	commands chan<- []string
}

func (c startCapture) Write(data []byte) (int, error) {
	var req struct {
		Method string
		Params struct{ Args []string }
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return 0, err
	}
	if req.Method == "agent.start" {
		c.commands <- req.Params.Args
	}
	return c.Conn.Write(data)
}
