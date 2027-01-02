package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHerdr is a herdr server with workspaces and agents in memory. The
// first `hidden` list calls answer empty, like a computer still reconnecting.
type fakeHerdr struct {
	mu            sync.Mutex
	ws            map[string]string // id → label
	panes         map[string]*fakePane
	next          int
	hidden        int
	paneGetError  *HerdrError
	agentGetError *HerdrError
	// onAgentGet runs with f.mu held, so a test can change fakePane state for
	// the next authoritative read without re-entering the fake lock.
	onAgentGet       func()
	processInfoError *HerdrError
	readError        *HerdrError
	readErrorAfter   int // this many pane.read calls succeed before readError applies
	// recentUnwrappedError fails only recent_unwrapped reads, letting a test
	// keep the detection footer readable while the settlement screen is not.
	recentUnwrappedError *HerdrError
	promptError          *HerdrError
	promptWorking        int // fail this many first prompts with the transient working state
	createError          *HerdrError
	startError           *HerdrError
	closeError           *HerdrError
	startDelay           time.Duration // agent.start blocks this long, simulating a slow resume
	beforeClose          func()
	calls                []string
	reads                []string
	// afterList runs once a list call has its answer, before it is sent.
	afterList func()
	onCreate  func(*fakePane)
	createEnv map[string]string
	// onStart runs inside agent.start (while f.mu is held), letting a test
	// deterministically interleave work before the launching caller resumes.
	onStart func()
	// readEntered is signaled once per pane.read call before the optional
	// readGate wait, letting a test wait until a reconcile reaches its read.
	readEntered chan struct{}
	// readGate, when non-nil, blocks every pane.read until the channel closes.
	readGate chan struct{}
	// beforeWrite runs (f.mu held) before each agent.prompt or pane.send_text
	// lands; afterSendText after a send_text has.
	beforeWrite   func(method string)
	afterSendText func()
}

type fakePane struct {
	ws, name, kind, cwd string
	title               string
	// screen is what pane.read shows; ⇧← turns it into unfolded.
	screen, unfolded string
	sentKeys         []string
	onPrompt         func(string)
	onKeys           func([]string)
	// detection, when set, is what a "detection" read shows instead.
	detection     string
	status        string // "" is idle
	focused       bool
	revision      uint64
	scrollback    uint64
	shellPID      int
	foregroundPID int
	// foregroundName/foregroundArgv customize the pane.process_info foreground
	// agent; when empty, the response carries a pid-only process like older
	// herdr versions.
	foregroundName string
	foregroundArgv []string
	// groupChildPID adds a child sharing the foreground group, as a shell
	// without job control runs its commands.
	groupChildPID int
	// fgGroup is pane.process_info's foreground_process_group_id (0: absent,
	// like older herdr); session is a reported agent_session id.
	fgGroup       int
	session       string
	emptyName     bool
	launchPending bool
	// sim makes the pane an agent with an input box: its screen shows what
	// it took (said) above what is typed (box). drop counts make it lose
	// prompts or Enters; quiet ones take a message without changing state.
	sim                     bool
	box                     string
	writes                  []string // each pane.send_text, as sent
	said                    []string
	seq, completionSeq      uint64
	dropPrompts, dropEnters int
	quiet                   bool
	// hangUp: the next agent.prompt types its text, then the connection
	// drops before herdr answers (a node going away mid-call).
	hangUp bool
	// log is the agent's Claude session log, which gets what it takes;
	// staleBox keeps drawing a taken message in the input box.
	log               string
	sessionPath       bool
	staleBox          bool
	boxOnContinuation bool
	drawn             string
}

func (p *fakePane) enter() {
	if p.dropEnters > 0 {
		p.dropEnters--
		return
	}
	if p.box == "" {
		return
	}
	if p.log != "" {
		line := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": p.box}}
		if p.status == "working" { // queued until the turn ends
			line = map[string]any{"type": "queue-operation", "operation": "enqueue", "content": p.box}
		}
		b, _ := json.Marshal(line)
		f, err := os.OpenFile(p.log, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		f.Write(append(b, '\n'))
		f.Close()
	}
	if p.staleBox {
		p.drawn = p.box
	}
	p.said, p.box = append(p.said, p.box), ""
	if !p.quiet {
		p.status = "working"
		p.seq++
	}
}

func (p *fakePane) simScreen() string {
	var b strings.Builder
	for _, m := range p.said {
		b.WriteString("❯ " + m + "\n")
	}
	box := p.box
	if box == "" {
		box = p.drawn
	}
	if strings.Contains(box, "\n") {
		box = fmt.Sprintf("[Pasted text #1 +%d lines]", strings.Count(box, "\n"))
		if p.boxOnContinuation {
			box = "[collie] 1 new event\n\n  " + box
		}
	}
	// herdr reads lines without their trailing spaces: an empty box is "❯".
	b.WriteString(strings.TrimRight("────\n❯ "+box, " ") + "\n────\n")
	return b.String()
}

var errHangUp = &HerdrError{Code: "hang_up"}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	return &fakeHerdr{ws: map[string]string{}, panes: map[string]*fakePane{}}
}

func (f *fakeHerdr) add(ws, label, name, kind, cwd string) string {
	f.ws[ws] = label
	pane := ws + ":p1"
	f.panes[pane] = &fakePane{ws: ws, name: name, kind: kind, cwd: cwd}
	return pane
}

// set changes a pane under the lock requests read it with: a listing or a
// dialog check may still be reading it in the background.
func (f *fakeHerdr) set(pane string, change func(*fakePane)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.panes[pane])
}

func (f *fakeHerdr) nameHolder(name, except string) string {
	for id, p := range f.panes {
		if p.name == name && id != except {
			return id
		}
	}
	return ""
}

func (f *fakeHerdr) handle(method string, params map[string]any) (any, *HerdrError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method)
	str := func(k string) string { s, _ := params[k].(string); return s }
	taken := func(name, pane string) *HerdrError {
		if h := f.nameHolder(name, pane); h != "" {
			return &HerdrError{Code: "agent_name_taken", Message: fmt.Sprintf("agent name %s is already used; pane_id=%s", name, h)}
		}
		return nil
	}
	agentView := func(id string, p *fakePane) map[string]any {
		status := p.status
		if status == "" {
			status = "idle"
		}
		v := map[string]any{"pane_id": id, "workspace_id": p.ws, "cwd": p.cwd, "agent_status": status, "interactive_ready": true, "launch_pending": p.launchPending, "focused": p.focused, "state_change_seq": p.seq, "completion_seq": p.completionSeq}
		if p.kind != "" {
			v["agent"] = p.kind
		}
		if p.name != "" || p.emptyName {
			v["name"] = p.name
		}
		if p.title != "" {
			v["terminal_title_stripped"] = p.title
		}
		if p.session != "" && p.log == "" {
			v["agent_session"] = map[string]any{"kind": "id", "value": p.session}
		}
		if p.log != "" {
			if p.sessionPath {
				v["agent_session"] = map[string]any{"kind": "path", "value": p.log}
			} else {
				v["agent_session"] = map[string]any{"kind": "id", "value": strings.TrimSuffix(filepath.Base(p.log), ".jsonl")}
			}
		}
		return v
	}
	switch method {
	case "workspace.list", "agent.list", "pane.list":
		hide := f.hidden > 0
		if hide {
			f.hidden--
		}
		out := []map[string]any{}
		if method == "workspace.list" && !hide {
			for id, label := range f.ws {
				paneCount := 0
				status := "unknown"
				focused := false
				for _, p := range f.panes {
					if p.ws != id {
						continue
					}
					paneCount++
					if p.focused {
						focused = true
					}
					if p.status != "" && status == "unknown" {
						status = p.status
					}
				}
				out = append(out, map[string]any{
					"workspace_id": id,
					"label":        label,
					"pane_count":   paneCount,
					"agent_status": status,
					"focused":      focused,
				})
			}
		}
		if method != "workspace.list" && !hide {
			for id, p := range f.panes {
				if method == "pane.list" || p.kind != "" {
					out = append(out, agentView(id, p))
				}
			}
		}
		key := map[string]string{"workspace.list": "workspaces", "agent.list": "agents", "pane.list": "panes"}[method]
		if f.afterList != nil {
			f.afterList()
		}
		return map[string]any{key: out}, nil
	case "workspace.create":
		if f.createError != nil {
			return nil, f.createError
		}
		f.createEnv = map[string]string{}
		switch env := params["env"].(type) {
		case map[string]any:
			for key, value := range env {
				if text, ok := value.(string); ok {
					f.createEnv[key] = text
				}
			}
		case map[string]string:
			for key, value := range env {
				f.createEnv[key] = value
			}
		}
		f.next++
		ws := fmt.Sprintf("wN%d", f.next)
		pane := f.add(ws, str("label"), "", "", str("cwd"))
		if f.onCreate != nil {
			f.onCreate(f.panes[pane])
		}
		return map[string]any{"workspace": map[string]any{"workspace_id": ws}, "root_pane": map[string]any{"pane_id": pane}}, nil
	case "workspace.close":
		if f.closeError != nil {
			return nil, f.closeError
		}
		ws := str("workspace_id")
		delete(f.ws, ws)
		for id, p := range f.panes {
			if p.ws == ws {
				delete(f.panes, id)
			}
		}
		return map[string]any{}, nil
	case "pane.close":
		if f.beforeClose != nil {
			f.beforeClose()
		}
		if f.closeError != nil {
			return nil, f.closeError
		}
		id := str("pane_id")
		p := f.panes[id]
		if p == nil {
			return nil, &HerdrError{Code: "pane_not_found"}
		}
		delete(f.panes, id)
		for _, other := range f.panes {
			if other.ws == p.ws {
				return map[string]any{}, nil
			}
		}
		delete(f.ws, p.ws)
		return map[string]any{}, nil
	case "pane.get":
		if f.paneGetError != nil {
			return nil, f.paneGetError
		}
		p := f.panes[str("pane_id")]
		if p == nil {
			return nil, &HerdrError{Code: "pane_not_found"}
		}
		v := agentView(str("pane_id"), p)
		v["revision"] = p.revision
		v["scroll"] = map[string]any{"max_offset_from_bottom": p.scrollback}
		return map[string]any{"type": "pane_info", "pane": v}, nil
	case "agent.get":
		if f.agentGetError != nil {
			return nil, f.agentGetError
		}
		p := f.panes[str("target")]
		if p == nil || p.kind == "" {
			return nil, &HerdrError{Code: "agent_not_found"}
		}
		if f.onAgentGet != nil {
			f.onAgentGet()
		}
		return map[string]any{"type": "agent_info", "agent": agentView(str("target"), p)}, nil
	case "pane.process_info":
		if f.processInfoError != nil {
			return nil, f.processInfoError
		}
		pane := str("pane_id")
		p := f.panes[pane]
		if p == nil {
			return nil, &HerdrError{Code: "pane_not_found"}
		}
		proc := map[string]any{"pid": p.foregroundPID}
		if p.foregroundName != "" {
			proc["name"] = p.foregroundName
		}
		if p.foregroundArgv != nil {
			proc["argv"] = p.foregroundArgv
		}
		procs := []map[string]any{proc}
		if p.groupChildPID != 0 {
			procs = append(procs, map[string]any{"pid": p.groupChildPID, "name": "sleep"})
		}
		info := map[string]any{
			"pane_id": pane, "shell_pid": p.shellPID,
			"foreground_processes": procs,
		}
		if p.fgGroup != 0 {
			info["foreground_process_group_id"] = p.fgGroup
		}
		return map[string]any{"process_info": info}, nil
	case "pane.read":
		if f.readError != nil && len(f.reads) >= f.readErrorAfter {
			return nil, f.readError
		}
		if f.recentUnwrappedError != nil && str("source") == "recent_unwrapped" {
			return nil, f.recentUnwrappedError
		}
		if f.readEntered != nil {
			select {
			case f.readEntered <- struct{}{}:
			default:
			}
		}
		if f.readGate != nil {
			<-f.readGate
		}
		p := f.panes[str("pane_id")]
		if p == nil {
			return nil, &HerdrError{Code: "pane_not_found"}
		}
		f.reads = append(f.reads, str("source")+"/"+str("format"))
		if str("source") == "detection" && p.detection != "" {
			return map[string]any{"read": map[string]any{"text": p.detection}}, nil
		}
		if p.sim {
			return map[string]any{"read": map[string]any{"text": p.simScreen()}}, nil
		}
		text := p.screen
		if str("format") != "ansi" {
			text = plainClaudeEffort(text)
		}
		return map[string]any{"read": map[string]any{"text": text}}, nil
	case "pane.send_keys":
		p := f.panes[str("pane_id")]
		if keys, ok := params["keys"].([]any); p != nil && ok {
			sent := make([]string, 0, len(keys))
			for _, key := range keys {
				sent = append(sent, fmt.Sprint(key))
			}
			p.sentKeys = append(p.sentKeys, sent...)
			if p.onKeys != nil {
				p.onKeys(sent)
			}
		}
		if keys, _ := params["keys"].([]any); p != nil && len(keys) == 1 && keys[0] == "shift+left" && p.unfolded != "" {
			p.screen = p.unfolded
		}
		if keys, _ := params["keys"].([]any); p != nil && p.sim && len(keys) == 1 && keys[0] == "enter" {
			p.enter()
		}
		return map[string]any{}, nil
	case "pane.send_text":
		p := f.panes[str("pane_id")]
		if p == nil {
			return nil, &HerdrError{Code: "pane_not_found"}
		}
		if f.beforeWrite != nil {
			f.beforeWrite(method)
		}
		if f.afterSendText != nil {
			defer f.afterSendText()
		}
		p.writes = append(p.writes, str("text"))
		p.box += strings.TrimSuffix(strings.TrimPrefix(str("text"), "\x1b[200~"), "\x1b[201~")
		return map[string]any{}, nil
	case "agent.prompt":
		if f.promptWorking > 0 {
			f.promptWorking--
			return nil, &HerdrError{Code: "agent_blocked", Message: "agent is working"}
		}
		if f.promptError != nil {
			return nil, f.promptError
		}
		p := f.panes[str("target")]
		if p == nil || p.kind == "" {
			return nil, &HerdrError{Code: "agent_not_found"}
		}
		if f.beforeWrite != nil {
			f.beforeWrite(method)
		}
		if p.launchPending {
			return nil, &HerdrError{Code: "agent_not_ready"}
		}
		if p.dropPrompts > 0 {
			p.dropPrompts--
			return map[string]any{}, nil
		}
		if p.onPrompt != nil {
			p.onPrompt(str("text"))
			return map[string]any{}, nil
		}
		p.box += str("text")
		p.enter()
		if p.hangUp {
			p.hangUp = false
			return nil, errHangUp
		}
		return map[string]any{}, nil
	case "agent.start":
		if f.startDelay > 0 {
			time.Sleep(f.startDelay)
		}
		if f.onStart != nil {
			f.onStart()
		}
		if f.startError != nil {
			return nil, f.startError
		}
		// Like the alias path: the agent is up before herdr refuses the name.
		p := f.panes[str("pane_id")]
		p.kind = str("kind")
		if err := taken(str("name"), str("pane_id")); err != nil {
			return nil, err
		}
		p.name = str("name")
		return map[string]any{}, nil
	case "agent.rename":
		if err := taken(str("name"), str("target")); err != nil {
			return nil, err
		}
		f.panes[str("target")].name = str("name")
		return map[string]any{}, nil
	}
	return nil, &HerdrError{Code: "unexpected_method", Message: method}
}

// dial answers one herdr request over a pipe, as the socket does.
func (f *fakeHerdr) dial(context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		var req struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		line, rerr := bufio.NewReader(server).ReadBytes('\n')
		if rerr != nil {
			return
		}
		if uerr := json.Unmarshal(line, &req); uerr != nil {
			return
		}
		resp := map[string]any{"id": req.ID}
		out, err := f.handle(req.Method, req.Params)
		if err == errHangUp {
			return
		}
		if err != nil {
			resp["error"] = err
		} else {
			resp["result"] = out
		}
		json.NewEncoder(server).Encode(resp)
	}()
	return client, nil
}

func (f *fakeHerdr) hasRead(source, format string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := source + "/" + format
	for _, r := range f.reads {
		if r == want {
			return true
		}
	}
	return false
}

func (f *fakeHerdr) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

// tickFully runs a tick to its end. A tick waits only a moment for two things
// and then leaves them to the background: an agent list, which the next tick
// reads, and the context check before a worker's message, which then sends the
// message itself. A busy computer hits both, so wait for them to finish.
func tickFully(t *testing.T, sp *Super) {
	t.Helper()
	for {
		sp.tick(t.Context())
		sp.mu.Lock()
		var checks []chan struct{}
		for _, st := range sp.workerCompacts {
			if st.active {
				checks = append(checks, st.done)
			}
		}
		sp.mu.Unlock()
		for _, done := range checks {
			<-done
		}
		sp.tickAgentPolls.mu.Lock()
		pending := slices.Collect(maps.Values(sp.tickAgentPolls.poll))
		sp.tickAgentPolls.mu.Unlock()
		if len(pending) == 0 {
			return
		}
		for _, poll := range pending {
			<-poll.done
		}
	}
}

func newRouterTestSuper(t *testing.T, f *fakeHerdr) *Super {
	t.Helper()
	dir := t.TempDir()
	h := newHerdr("", "test", dir)
	h.local.conn.dial = f.dial
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	st.Settings.RouterKind, st.Settings.RouterMachine, st.Settings.RouterAlias = "claude", "", ""
	// Scheduled dreams depend on the wall clock; dream tests start them explicitly.
	st.Settings.DreamAt = "off"
	// Most fixtures exercise manual dialogs; automation tests opt in explicitly.
	st.Settings.AutoApproveCommand = false
	// The installed-CLI list is process-wide: an earlier test's background look
	// (in a home without any CLI) must not decide what this fixture can launch.
	localAgentList.Lock()
	localAgentList.list, localAgentList.at = nil, time.Now()
	localAgentList.Unlock()
	srv := &Server{herdr: h, home: dir}
	h.logged = srv.promptLogged
	sp := &Super{s: srv, db: db, dir: dir, bin: "collie", st: st, subs: map[chan struct{}]bool{},
		routerWakeCh: make(chan struct{}, 1), routerDebounceDisabled: true,
		lastScreen: map[string]screenMark{}, transcripts: map[string]*transcript{}, noAgent: map[string]time.Time{},
		unanswered:   map[string]time.Time{},
		workerMissed: map[string]int{}, workerMissingSince: map[string]time.Time{}, workerSeenLive: map[string]bool{},
		bypassVerified: map[string]bypassVerifyStamp{}, workerNeedsBypassRelaunch: map[string]bool{},
		bypassRelaunching: map[string]bool{}, bypassRelaunchAt: map[string]time.Time{},
		bypassRelaunchAttempts: map[string]int{}}
	srv.setSuper(sp)
	sp.tickAgentPolls.wait = tickListWait
	waitRouterFilesAtEnd(t, sp)
	return sp
}

// waitRouterFilesAtEnd: a tick or a settings change writes the manual and
// memory in the background. That has to finish before TempDir removes them.
func waitRouterFilesAtEnd(t *testing.T, sp *Super) {
	t.Helper()
	t.Cleanup(func() {
		sp.routerFilesWG.Wait()
		stopRouterDeletionWatch(sp.routerDir())
	})
	t.Cleanup(func() { waitRouterLaunch(t, sp) }) // first, and its failure does not skip the rest
}

func launchRouter(t *testing.T, sp *Super) {
	t.Helper()
	sp.ensureRouter(context.Background())
	waitRouterLaunch(t, sp)
}

func waitRouterLaunch(t testing.TB, sp *Super) {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); ; {
		sp.mu.Lock()
		busy := sp.routerLaunching
		sp.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(until) {
			t.Fatal("router launch did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func chatEvents(sp *Super) string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var b strings.Builder
	for _, e := range sp.st.Entries {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

// The Router was alive but out of sight when the tick looked (its computer
// reconnecting after a hub restart): the launch finds it and starts nothing.
func TestEnsureRouterKeepsRouterBackInSight(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("wA", routerLabel, routerName, "claude", sp.routerCwd(""))
	sp.mu.Lock()
	sp.saveRouterLaunchLocked(routerLaunch{Alias: "old"}) // how the running one was started
	sp.mu.Unlock()
	launchRouter(t, sp)
	if n := f.count("workspace.create"); n != 0 {
		t.Errorf("started %d new Routers next to the live one", n)
	}
	sp.mu.Lock()
	l := sp.routerLaunchLocked()
	sp.mu.Unlock()
	if l.Alias != "old" {
		t.Errorf("launch record alias = %q, want the running Router's %q", l.Alias, "old")
	}
	if ev := chatEvents(sp); ev != "" {
		t.Errorf("chat got %q, want nothing", ev)
	}
}

// Out of sight until the new one asks for the name: the old Router is kept
// and the one just started is closed, so only one takes events.
func TestEnsureRouterNameTakenByLiveRouter(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	old := f.add("wA", routerLabel, routerName, "claude", sp.routerCwd(""))
	f.hidden = 2 // the launch's own look, then the stale-workspace sweep
	launchRouter(t, sp)
	if n := f.count("workspace.create"); n != 1 {
		t.Fatalf("workspace.create calls = %d, want 1", n)
	}
	if len(f.panes) != 1 || f.panes[old] == nil {
		t.Errorf("panes left = %v, want only the old Router %s", f.panes, old)
	}
	if ev := chatEvents(sp); strings.Contains(ev, "失败") || strings.Contains(ev, "已唤醒") {
		t.Errorf("chat got %q, want nothing", ev)
	}
	live, _ := sp.liveAgents(context.Background())
	if live[routerName].Pane != old {
		t.Errorf("Router pane = %q, want %q", live[routerName].Pane, old)
	}
}

// Another agent (not a Router) has "collie" and a worker has "collie-2": the
// new Router becomes collie-3, and Collie, the sidebar and delivery know it.
func TestEnsureRouterTakesSpareName(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.RouterModel, sp.st.Settings.RouterEffort = "test-model", "medium"
	other := f.add("w1", "mine", routerName, "claude", "/work/elsewhere")
	f.add("w2", "collie-2", "collie-2", "codex", "/work/task")
	f.hidden = 2
	launchRouter(t, sp)
	if ev := chatEvents(sp); !strings.Contains(ev, "已唤醒") {
		t.Fatalf("chat got %q, want the Router up", ev)
	}
	var pane string
	for id, p := range f.panes {
		if p.name == "collie-3" {
			pane = id
		}
	}
	if pane == "" || f.panes[pane].cwd != sp.routerCwd("") {
		t.Fatalf("no Router named collie-3 in the Router's folder: %+v", f.panes)
	}
	if run, ok := sp.s.herdr.Run(pane); !ok || *run != [2]string{"test-model", "medium"} {
		t.Fatalf("spare Router pane has no launch settings: %v", run)
	}
	if got := sp.routerAgent(); got != "collie-3" {
		t.Errorf("routerAgent() = %q, want collie-3", got)
	}
	if got := sp.routerPane(t.Context()); got != pane {
		t.Errorf("routerPane() = %q, want %q", got, pane)
	}
	live, _ := sp.liveAgents(context.Background())
	if live[routerName].Pane != pane {
		t.Errorf("live Router pane = %q, want %q (not %q)", live[routerName].Pane, pane, other)
	}
	if _, ok := live["collie-2"]; !ok {
		t.Error("the worker collie-2 went missing")
	}
	st := sp.s.state(context.Background())
	for _, a := range st.Agents {
		if want := a.PaneID == pane; a.IsRouter != want {
			t.Errorf("pane %s is_router = %t, want %t", a.PaneID, a.IsRouter, want)
		}
	}

	// A hub restart reads the name back.
	sp2 := &Super{s: sp.s, db: sp.db, st: sp.st}
	if got := sp2.routerAgent(); got != "collie-3" {
		t.Errorf("after restart routerAgent() = %q, want collie-3", got)
	}

	// The next launch asks for "collie" again: a changed setting keeps the
	// running Router's name until then.
	sp.mu.Lock()
	sp.setRouterOn("", "")
	sp.mu.Unlock()
	if got := sp.routerAgent(); got != "collie-3" {
		t.Errorf("after setRouterOn routerAgent() = %q, want collie-3", got)
	}
}

// A dev Collie sharing herdr started a "collie" pane in a temp folder: the hub
// must not adopt it in liveAgents or state, must not close its workspace, and
// must launch its own Router in the real router folder under a spare name.
func TestRouterIgnoresSameNameInOtherFolder(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	dev := f.add("wDev", routerLabel, routerName, "claude", "/tmp/dev-collie/router")

	live, ok := sp.liveAgents(context.Background())
	if !ok {
		t.Fatal("liveAgents failed")
	}
	if _, found := live[routerName]; found {
		t.Fatalf("liveAgents adopted wrong-cwd agent %s as Router", dev)
	}
	st := sp.s.state(context.Background())
	for _, a := range st.Agents {
		if a.IsRouter {
			t.Errorf("state marked wrong-cwd pane %s as is_router", a.PaneID)
		}
	}

	launchRouter(t, sp)
	if f.panes[dev] == nil {
		t.Fatal("closeStaleRouterWorkspaces closed another Collie's live router workspace")
	}
	if got := sp.routerAgent(); got != "collie-2" {
		t.Fatalf("routerAgent() = %q, want collie-2", got)
	}
	live, _ = sp.liveAgents(context.Background())
	got, found := live[routerName]
	if !found || got.Pane == dev || f.panes[got.Pane].cwd != sp.routerCwd("") {
		t.Fatalf("live Router = %+v (found=%t), want new pane in %q", got, found, sp.routerCwd(""))
	}
	st = sp.s.state(context.Background())
	for _, a := range st.Agents {
		if want := a.PaneID == got.Pane; a.IsRouter != want {
			t.Errorf("pane %s is_router = %t, want %t", a.PaneID, a.IsRouter, want)
		}
	}
}

func TestRouterStateUsesPublicTitle(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	router := f.add("wRouter", routerLabel, routerName, "claude", sp.routerCwd(""))
	worker := f.add("wWorker", "work", "worker", "claude", "/tmp")
	shell := f.add("wShell", routerLabel, "", "", sp.routerCwd(""))
	f.panes[router].title, f.panes[worker].title = "private question", "worker title"
	f.panes[shell].title = "private shell title"
	state := sp.s.state(context.Background())
	if !state.OK || len(state.Agents) != 2 {
		t.Fatalf("state = %+v", state)
	}
	for _, a := range state.Agents {
		if a.PaneID == router && (a.Title != "Duomu" || a.Topic != "") {
			t.Errorf("Router title leaked into shared state: %+v", a)
		}
		if a.PaneID == worker && a.Title != "worker title" {
			t.Errorf("worker title changed: %+v", a)
		}
	}
	if len(state.Shells) != 1 || state.Shells[0].Title != "Duomu" {
		t.Fatalf("Router shell shared state: %+v", state.Shells)
	}
	sessions := sp.s.localSessions(t.Context(), projectPaths{}, nil)
	if sessions[router].Title != "Duomu" || sessions[worker].Title != "worker title" {
		t.Fatalf("native session titles: %+v", sessions)
	}
}

// Router identity checks the computer as well as the folder, and stays unset
// for a remote computer until its router folder has been synced.
func TestByNameChecksRouterMachineAndCwd(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.mu.Lock()
	sp.setRouterOn("sample-mac", "")
	sp.mu.Unlock()
	router, claude := routerName, "claude"
	dir, wrong := "/Users/me/.collie/router", "/tmp/dev/router"
	list := []Agent{
		{Name: &router, PaneID: "w1:p1", Agent: &claude, Cwd: &dir},
		{Name: &router, PaneID: "w2:p1@other", Agent: &claude, Cwd: &dir},
		{Name: &router, PaneID: "w3:p1@sample-mac", Agent: &claude, Cwd: &wrong},
		{Name: &router, PaneID: "w4:p1@sample-mac", Agent: &claude, Cwd: &dir},
	}

	// Before first sync, routerCwd("sample-mac") is unknown: match nothing.
	if live := sp.byName(list); len(live) != 0 {
		t.Fatalf("before sync live = %+v, want empty", live)
	}

	sp.rsync.mu.Lock()
	sp.rsync.machine, sp.rsync.dir = "sample-mac", dir
	sp.rsync.mu.Unlock()
	if live := sp.byName(list); live[routerName].Pane != "w4:p1@sample-mac" {
		t.Fatalf("matched Router = %+v, want w4:p1@sample-mac", live[routerName])
	}
	if live := sp.byName(list[:3]); len(live) != 0 {
		t.Fatalf("without the real Router, live = %+v, want empty", live)
	}
}

func TestCloseStaleRouterWorkspaces(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("wOrphan", routerLabel, "", "", sp.routerCwd(""))
	f.add("wForeignOrphan", routerLabel, "", "", "/tmp/elsewhere")
	f.add("wOwn", routerLabel, routerName, "claude", sp.routerCwd(""))
	f.add("wOther", routerLabel, routerName, "claude", "/tmp/dev-collie/router")
	f.add("wShell", "work", "", "", sp.routerCwd(""))

	sp.closeStaleRouterWorkspaces(context.Background())

	if f.ws["wOrphan"] != "" {
		t.Error("orphan router workspace (no live agent) was not closed")
	}
	if f.ws["wOwn"] != "" {
		t.Error("own-folder router workspace was not closed")
	}
	if f.ws["wOther"] == "" || f.ws["wForeignOrphan"] == "" {
		t.Error("other-folder Router workspaces should have been kept")
	}
	if f.ws["wShell"] == "" {
		t.Error("non-router workspace should have been kept")
	}
}

func TestInboxDraftCompletedWhilePaneWasGoneIsNotSent(t *testing.T) {
	f := newDraftWorkerTest(t)
	f.pane.completionSeq = 5
	id := f.start(t)
	f.tick(t)
	delete(f.herdr.panes, f.worker.PaneID)
	f.tick(t)
	f.finish(t, "Completed draft while gone.")
	f.pane.completionSeq++
	f.herdr.panes[f.worker.PaneID] = f.pane
	f.tick(t) // restore the pane in done state
	f.tick(t) // do not replay the completion as an ordinary reply
	f.check(t, id, "pending", "", 0)
	f.restoreState(t)
	if f.worker.DraftTrigger != "" || f.worker.CompletionSeq != f.pane.completionSeq {
		t.Fatalf("persisted worker retained draft %q or old completion %d", f.worker.DraftTrigger, f.worker.CompletionSeq)
	}
}
