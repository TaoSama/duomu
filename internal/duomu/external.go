package duomu

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// External sessions are claude / codex / agy running in an ordinary terminal
// (iTerm, VS Code, tmux, an SSH session…) rather than inside herdr. Collie
// cannot type into those terminals, but every agent keeps its conversation on
// disk, so it can show them read-only, and take one over: stop the original
// process and resume the same conversation in a herdr pane, where it becomes
// a normal agent you can talk to from anywhere.
type External struct {
	ID      string    `json:"id"` // "<kind>-<pid>", plus "@machine" on the hub
	Kind    string    `json:"kind"`
	PID     int       `json:"pid"`
	Cwd     string    `json:"cwd"`
	App     string    `json:"app,omitempty"`     // the terminal it runs in
	Surface string    `json:"surface,omitempty"` // the agent's client: "cli", "desktop", or "" when its record doesn't say
	Started time.Time `json:"started"`
	Session string    `json:"session,omitempty"`
	Title   string    `json:"title,omitempty"`
	Updated time.Time `json:"updated,omitempty"`
	// SourceUpdated is the transcript file's mtime, shared with transcript patches.
	SourceUpdated time.Time `json:"source_updated,omitzero"`
	HumanAt       time.Time `json:"human_at,omitzero"` // the human's last message in it, else its start
	Machine       string    `json:"machine,omitempty"`
	Status        string    `json:"status,omitempty"` // working | idle | blocked, when the agent says
	// CanSend: a message can go to it natively where it runs (Claude's peer
	// inbox, Codex's shared daemon, a desktop app) or via a native headless
	// turn for exited CLI sessions; otherwise ReadOnly says why.
	CanSend  bool   `json:"can_send,omitempty"`
	SendVia  string `json:"send_via,omitempty"` // "queue-cli" | "headless" | "app" | "queue" | ""
	ReadOnly string `json:"read_only,omitempty"`
	// Live: it runs right now (a process, or a turn the app is running). A
	// desktop app's conversation is listed while it rests too.
	Live bool `json:"live"`
	// CanTakeOver: it can be continued in a herdr pane from here.
	CanTakeOver bool `json:"can_take_over,omitempty"`
	// CanStop: an active Collie-started headless turn can be stopped here.
	CanStop bool `json:"can_stop,omitempty"`
	// Alias: the launcher alias it was started through, to take it over
	// through; AliasChoices: the aliases that fit as well, when they differ.
	Alias        string   `json:"alias,omitempty"`
	AliasChoices []string `json:"alias_choices,omitempty"`
	Model        string   `json:"model,omitempty"`
	Effort       string   `json:"effort,omitempty"`
	Scheduled    bool     `json:"scheduled,omitempty"`
	Pinned       bool     `json:"pinned,omitempty"`
	ProjectDir   string   `json:"project_dir,omitempty"` // sidebar grouping for a reassigned desktop task
	ProjectPath  string   `json:"project_path,omitempty"`
	WorkDir      string   `json:"work_dir,omitempty"` // the checkout its transcript last worked in (session_workdir.go)

	Git *sessionGit `json:"git,omitempty"`

	path, format string
	// startDir: where it was started, to resume it there (empty: Cwd).
	startDir           string
	reg                *claudeReg
	launch             *procLaunch // how its process was started; nil if unknown
	desktop            bool        // listed from a desktop app's or CLI's index (desktop.go)
	agySharedWorkspace bool        // more than one live AGY process uses this directory
	agyCandidate       bool        // workspace match, useful for reading only
	agyStarted         time.Time   // process start confirmed for takeover
}

type proc struct {
	pid, ppid int
	tty       string
	age       time.Duration
	args      []string
	name      string // what the process is, by its program name
}

// externalKinds maps program names to agent kinds.
var externalKinds = map[string]string{"claude": "claude", "codex": "codex", "agy": "agy", "antigravity": "agy"}

func listProcs() (map[int]*proc, error) {
	return listProcsContext(context.Background())
}

func listProcsContext(ctx context.Context) (map[int]*proc, error) {
	out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "pid=,ppid=,tty=,etime=,command=").Output()
	if err != nil {
		return nil, err
	}
	ps := map[int]*proc{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		p := &proc{pid: pid, ppid: ppid, tty: f[2], age: parseEtime(f[3]), args: f[4:]}
		p.name = progName(p.args)
		ps[pid] = p
	}
	return ps, sc.Err()
}

// progName is the program a command line runs; for "node …/codex.js" it is
// the script.
func progName(args []string) string {
	n := strings.TrimPrefix(filepath.Base(args[progIndex(args)]), "-")
	return strings.TrimSuffix(strings.TrimSuffix(n, ".js"), ".mjs")
}

// progIndex: where the program is in a command line, past node or bun.
func progIndex(args []string) int {
	if n := filepath.Base(args[0]); (n == "node" || n == "bun") && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		return 1
	}
	return 0
}

// parseEtime reads ps's [[dd-]hh:]mm:ss.
func parseEtime(s string) time.Duration {
	var d, h, m, sec int
	if i := strings.IndexByte(s, '-'); i >= 0 {
		d, _ = strconv.Atoi(s[:i])
		s = s[i+1:]
	}
	parts := strings.Split(s, ":")
	switch len(parts) {
	case 3:
		h, _ = strconv.Atoi(parts[0])
		m, _ = strconv.Atoi(parts[1])
		sec, _ = strconv.Atoi(parts[2])
	case 2:
		m, _ = strconv.Atoi(parts[0])
		sec, _ = strconv.Atoi(parts[1])
	}
	return time.Duration(((d*24+h)*60+m)*60+sec) * time.Second
}

var shells = map[string]bool{"zsh": true, "bash": true, "fish": true, "sh": true, "login": true, "sudo": true, "su": true, "nu": true, "env": true, "script": true}

// terminalApp names what an agent process runs in, from its ancestors.
func terminalApp(ps map[int]*proc, p *proc) (app string, inHerdr bool) {
	for q, n := ps[p.ppid], 0; q != nil && n < 30; q, n = ps[q.ppid], n+1 {
		name := strings.ToLower(q.name)
		if strings.HasPrefix(name, "herdr") {
			return "", true
		}
		if app == "" && !shells[name] && externalKinds[name] == "" {
			app = q.name
			switch {
			case strings.HasPrefix(name, "sshd"):
				app = "SSH"
			case strings.HasPrefix(name, "tmux"):
				app = "tmux"
			case strings.HasPrefix(name, "code") || strings.Contains(name, "electron"):
				app = "VS Code"
			case name == "iterm2":
				app = "iTerm2"
			}
		}
		if q.ppid <= 1 {
			break
		}
	}
	return app, false
}

// launchShell is the shell a Claude was typed into, on the same terminal, or
// nil. Claude Code moves its own process into the worktrees it enters, so
// where it is now is not where it should resume: the shell's directory is.
func launchShell(ps map[int]*proc, p *proc) *proc {
	if q := ps[p.ppid]; q != nil && q.tty == p.tty && shells[strings.ToLower(q.name)] {
		return q
	}
	return nil
}

func cwdOf(pids []int) map[int]string {
	return cwdOfContext(context.Background(), pids)
}

func cwdOfContext(ctx context.Context, pids []int) map[int]string {
	m := map[int]string{}
	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			if c, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil {
				m[pid] = c
			}
		}
		return m
	}
	if len(pids) == 0 {
		return m
	}
	ids := make([]string, len(pids))
	for i, p := range pids {
		ids[i] = strconv.Itoa(p)
	}
	out, _ := exec.CommandContext(ctx, "lsof", "-a", "-d", "cwd", "-p", strings.Join(ids, ","), "-Fpn").Output()
	pid := 0
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(l, "p"):
			pid, _ = strconv.Atoi(l[1:])
		case strings.HasPrefix(l, "n") && pid != 0:
			m[pid] = decodeLsofPath(l[1:])
		}
	}
	return m
}

func transcriptSourceModTime(path, format string) time.Time {
	if path == "" {
		return time.Time{}
	}
	fi, err := os.Stat(resolveTranscriptPath(path, format))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// externalCache keeps discovery cheap when several viewers poll. A non-nil
// ready channel marks a refresh in flight: concurrent callers wait for it
// instead of each running their own process scan, so a burst of requests can
// never pile up blocked discoveries. gen is the invalidation generation: a
// refresh that lost a forgetExternal() while scanning must not publish its
// stale snapshot over the invalidation.
type externalCacheEntry struct {
	at   time.Time
	list []*External
}

var externalCache struct {
	sync.Mutex
	// Legacy/direct test-seeding fields (never written by externalSessions itself).
	at        time.Time
	list      []*External
	byHome    map[string]externalCacheEntry
	gen       uint64
	ready     chan struct{}
	readyHome string
}

const externalCacheTTL = 4 * time.Second

// listExternalProcs is the process-scan seam for externalSessions tests.
var listExternalProcs = listProcs

func forgetExternal() {
	externalCache.Lock()
	externalCache.at = time.Time{}
	externalCache.list = nil
	clear(externalCache.byHome)
	externalCache.gen++
	externalCache.Unlock()
}

func claudeProcessRegistrations(ps map[int]*proc, regs map[int]*claudeReg) map[int]*claudeReg {
	regOf := map[int]*claudeReg{}
	for pid, r := range regs {
		for q, n := ps[pid], 0; q != nil && n < 4; q, n = ps[q.ppid], n+1 {
			if externalKinds[q.name] == "claude" {
				regOf[q.pid] = r
			}
		}
	}
	return regOf
}

// externalSessions finds interactive agents on this machine outside herdr.
// Cache reads and the singleflight decision take the lock only briefly; the
// process scan and all its I/O run in discoverExternalSessions without it.
func (s *Server) externalSessions() []*External {
	externalCache.Lock()
	if time.Since(externalCache.at) < externalCacheTTL && externalCache.list != nil {
		list := externalCache.list
		externalCache.Unlock()
		return list
	}
	if ent, ok := externalCache.byHome[s.home]; ok && time.Since(ent.at) < externalCacheTTL && ent.list != nil {
		list := ent.list
		externalCache.Unlock()
		return list
	}
	ready := externalCache.ready
	if ready != nil && externalCache.readyHome != s.home {
		externalCache.Unlock()
		list, ok := s.discoverExternalSessions()
		if !ok {
			return []*External{}
		}
		sortSessions(list)
		return list
	}
	if ready == nil {
		ready = make(chan struct{})
		externalCache.ready = ready
		externalCache.readyHome = s.home
		gen := externalCache.gen
		externalCache.Unlock()

		var list []*External
		ok := false
		// Publication and waiter release run in a defer so a panicking
		// discovery still clears ready: a dead leader must not park every
		// later caller on a channel that never closes.
		defer func() {
			externalCache.Lock()
			if ok && externalCache.gen == gen {
				if externalCache.byHome == nil {
					externalCache.byHome = map[string]externalCacheEntry{}
				}
				externalCache.byHome[s.home] = externalCacheEntry{at: time.Now(), list: list}
			}
			if externalCache.ready == ready {
				externalCache.ready = nil
				externalCache.readyHome = ""
			}
			close(ready)
			externalCache.Unlock()
		}()
		list, ok = s.discoverExternalSessions()
		if ok {
			externalCache.Lock()
			var previous []*External
			if ent, exists := externalCache.byHome[s.home]; exists {
				previous = ent.list
			}
			externalCache.Unlock()
			stabilizeProcessStarts(list, previous)
			sortSessions(list)
		}
		if !ok {
			return []*External{}
		}
		return list
	}
	externalCache.Unlock()
	<-ready
	// The leader may have failed, been fenced by an invalidation, or its
	// snapshot may already have aged out; re-entering either takes the fresh
	// snapshot or starts the next refresh.
	return s.externalSessions()
}

// ps reports elapsed time in whole seconds. Reuse the prior start for
// the same running PID while the difference fits that sampling jitter.
func stabilizeProcessStarts(current, previous []*External) {
	starts := make(map[string]time.Time, len(previous))
	for _, e := range previous {
		if e.Live && e.PID > 0 && !e.desktop {
			starts[e.ID] = e.Started
		}
	}
	for _, e := range current {
		if start := starts[e.ID]; e.Live && e.PID > 0 && !e.desktop && !start.IsZero() && e.Started.Sub(start).Abs() <= 2*time.Second {
			e.Started = start
		}
	}
}

// discoverExternalSessions scans the machine's processes and sessions. It does
// no cache locking: callers coordinate through externalSessions.
func (s *Server) discoverExternalSessions() ([]*External, bool) {
	ps, err := listExternalProcs()
	if err != nil {
		return nil, false
	}
	var cands []*proc
	children := map[int][]int{}
	for _, p := range ps {
		kind := externalKinds[p.name]
		if kind == "" || p.tty == "" || strings.HasPrefix(p.tty, "?") {
			continue
		}
		// One agent can be a wrapper plus its real process; keep the outer one.
		if parent := ps[p.ppid]; parent != nil && externalKinds[parent.name] == kind {
			children[parent.pid] = append(children[parent.pid], p.pid)
			continue
		}
		cands = append(cands, p)
	}
	pids := make([]int, 0, len(cands))
	for _, p := range cands {
		pids = append(pids, p.pid)
		if q := launchShell(ps, p); q != nil && externalKinds[p.name] == "claude" {
			pids = append(pids, q.pid)
		}
	}
	cwds := cwdOf(pids)
	agyProcesses := make(map[string]int)
	for _, p := range cands {
		if externalKinds[p.name] == "agy" {
			agyProcesses[cwds[p.pid]]++
		}
	}
	now := time.Now()
	list := []*External{}
	// Claude registers each interactive process (maybe a wrapper's child).
	regs := s.claudeRegs()
	regOf := claudeProcessRegistrations(ps, regs)
	var herdrAgyChildren []*proc
	for _, p := range cands {
		app, inHerdr := terminalApp(ps, p)
		if inHerdr {
			if externalKinds[p.name] == "agy" && hasAgentAncestor(ps, p) {
				herdrAgyChildren = append(herdrAgyChildren, p)
			}
			continue
		}
		kind := externalKinds[p.name]
		e := &External{ID: fmt.Sprintf("%s-%d", kind, p.pid), Kind: kind, PID: p.pid, Cwd: cwds[p.pid], App: app, Surface: surfaceCLI, Started: now.Add(-p.age), Live: true}
		if q := launchShell(ps, p); q != nil && kind == "claude" {
			e.startDir = cwds[q.pid]
		}
		if kind != "agy" {
			e.launch = memoFor(p.pid, e.Started).launch
		} else {
			e.agySharedWorkspace = agyProcesses[e.Cwd] > 1
		}
		e.reg = regOf[p.pid]
		s.locateExternal(e, p, children[p.pid]...)
		s.reachable(e)
		if e.path != "" {
			e.SourceUpdated = transcriptSourceModTime(e.path, e.format)
			if fi, err := os.Stat(e.path); err == nil {
				e.Updated = fi.ModTime()
			}
			e.Title = firstUserLine(e.path, e.format)
		}
		list = append(list, e)
	}
	// The desktop apps' conversations, running or resting (desktop.go),
	// less those listed already: here, or running in a herdr pane (a Codex
	// in herdr on the shared daemon shows in the App too).
	listed := map[string]*External{}
	if s.herdr != nil {
		for _, pane := range s.titlesFor("", context.Background()) {
			if pane.Session != "" {
				listed[pane.Session] = nil
			}
		}
	}
	aliases, aliasesAt := s.localAliasesAt()
	for _, e := range list {
		e.CanTakeOver = e.Session != "" && e.path != "" && e.Cwd != "" && !e.agyCandidate
		if e.CanTakeOver && e.Kind == "agy" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			e.agyStarted = agyProcessStart(ctx, e.PID)
			cancel()
			e.CanTakeOver = !e.agyStarted.IsZero()
		}
		if e.Session != "" {
			listed[e.Session] = e
		}
		if m := launchMemos[e.PID]; m != nil && e.Session != "" {
			if !m.aliasesAt.Equal(aliasesAt) {
				m.alias, m.choices = guessAlias(e, aliases, s.home)
				m.aliasesAt = aliasesAt
			}
			e.Alias, e.AliasChoices = m.alias, m.choices
		}
	}
	forgetLaunches(ps)
	// Hide nested agy processes spawned inside a worker's herdr pane (e.g. an
	// interactive review child or a print run before raw_summary is flushed).
	if len(herdrAgyChildren) > 0 {
		match := s.agyTranscriptMatcher()
		recordHerdrAgyListed(herdrAgyChildren, children, listed, func(pid int, kids []int) string {
			sess, _, _ := matchingWritableTranscript(pid, kids, match)
			return sess
		})
	}
	desktopRegs := filterExternalClaudeRegs(ps, regs, listed, s.headless.running)
	list = append(list, s.desktopSessions(desktopRegs, listed, now)...)
	// Collie's own workers (a herdr pane while they run, its history after)
	// are listed as Collie's, not as the computer's other sessions.
	var codexAuto, codexPin map[string]bool
	claudeSched := map[string]map[string]bool{}
	claudeScheduled := func(dir, session string) bool {
		if dir == "" || session == "" {
			return false
		}
		m, ok := claudeSched[dir]
		if !ok {
			m = claudeScheduledIn(dir)
			claudeSched[dir] = m
		}
		return m[session]
	}
	kept := list[:0]
	for _, e := range list {
		if collieSession(e.Title) || (e.path != "" && collieSession(firstUserLine(e.path, e.format))) {
			continue
		}
		if e.Session != "" && s.headless.running(e.Session) {
			e.Live = true
			e.Status = "working"
			e.CanSend = true
			e.SendVia = "headless"
			e.ReadOnly = ""
			e.CanTakeOver = false
			e.CanStop = true
		}
		e.HumanAt = humanAt(e.path, e.format)
		if e.path != "" {
			u := contextUsage(e.path, e.format, 0)
			e.Model, e.Effort = u.Model, u.Effort
		}
		if e.Session != "" {
			switch e.Kind {
			case "codex":
				if !e.desktop {
					if codexAuto == nil {
						codexAuto = s.codexScheduledIDs()
						codexPin = s.codexPinnedIDs()
					}
					e.Scheduled = codexAuto[e.Session]
					e.Pinned = codexPin[e.Session]
				}
			case "claude":
				if !e.Scheduled {
					e.Scheduled = claudeScheduled(e.Cwd, e.Session) || claudeScheduled(e.startDir, e.Session)
				}
			}
		}
		e.ProjectPath = s.projectPath(firstNonEmpty(e.ProjectDir, e.Cwd))
		if e.ProjectDir == "" {
			if work := s.sidebarWorkDir(e.path, e.format, e.Cwd, now); work.Checkout != "" {
				e.WorkDir, e.ProjectPath = work.Checkout, work.Repo
			}
		}
		kept = append(kept, e)
	}
	return kept, true
}

// reachable works out whether a message can reach e where it runs.
func (s *Server) reachable(e *External) {
	switch e.Kind {
	case "claude":
		if e.reg == nil || e.Session != e.reg.SessionID {
			e.ReadOnly = "找不到这个 Claude 会话的登记信息，只能看"
			return
		}
		e.Status = e.reg.state()
		e.CanSend, e.ReadOnly = e.reg.canSend()
	case "codex":
		if e.path == "" {
			e.ReadOnly = "还没有确认这个 Codex 进程对应的会话记录"
			return
		}
		ids, err := s.codexLoaded()
		switch {
		case err != nil:
			e.ReadOnly = err.Error()
		case !ids[e.Session]:
			e.ReadOnly = "这个 Codex 会话没有在共享后台里运行（旧版本，或用了独立的后台），只能看"
		default:
			e.CanSend = true
			e.SendVia = "queue-cli"
		}
	default:
		if e.path == "" {
			e.ReadOnly = "还没有确认这个 Antigravity 进程对应的会话记录"
			return
		}
		e.ReadOnly = "Antigravity 不支持从外面发消息；要对话可以在 herdr 里接管"
	}
}

// launchEnv: a variable as the agent was started with it; an alias may point
// it at another config directory.
func (e *External) launchEnv(name string) string {
	if e.launch == nil {
		return ""
	}
	return e.launch.env[name]
}

// externalByID looks a session up in a list at most a few seconds old.
func (s *Server) externalByID(id string) *External {
	for _, e := range s.externalSessions() {
		if e.ID == id {
			return e
		}
	}
	return nil
}

// viewableByID is for reading only: the list the page just showed is almost
// always still there, so use it rather than look at every process again.
func (s *Server) viewableByID(id string) *External {
	externalCache.Lock()
	cached, at := externalCache.list, externalCache.at
	if cached == nil {
		if ent, ok := externalCache.byHome[s.home]; ok {
			cached, at = ent.list, ent.at
		}
	}
	externalCache.Unlock()
	if time.Since(at) < time.Minute {
		for _, e := range cached {
			if e.ID == id {
				return e
			}
		}
	}
	for _, e := range s.externalSessions() {
		if e.ID == id {
			return e
		}
	}
	return nil
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// ---------------------------------------------------------------- HTTP

// listExternal answers for this machine; the hub adds every connected node's.
func (s *Server) listExternal(w http.ResponseWriter, r *http.Request) {
	local := s.externalSessions()
	list := make([]*External, len(local))
	for i, row := range local {
		cp := *row
		cp.Git = s.sessionGitAt(firstNonEmpty(row.WorkDir, row.Cwd))
		list[i] = &cp
	}
	if s.node {
		writeJSON(w, 200, map[string]any{"sessions": list})
		return
	}
	all := append([]*External{}, list...)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range s.herdr.Machines() {
		if m.Local || !m.Online {
			continue
		}
		// Answer from the last copy and refresh it behind the scenes: the
		// link to a computer can take a good part of a second each way.
		if cached, fresh := remoteExternal.get(m.ID); cached != nil {
			all = append(all, cached...)
			if !fresh {
				go s.refreshRemoteExternal(m)
			}
			continue
		}
		wg.Add(1)
		go func(m Machine) {
			defer wg.Done()
			got := s.refreshRemoteExternal(m)
			mu.Lock()
			all = append(all, got...)
			mu.Unlock()
		}(m)
	}
	wg.Wait()
	all = s.filterCollieExternal(all)
	sortSessions(all)
	writeJSON(w, 200, map[string]any{"sessions": all})
}

// filterCollieExternal removes sessions dispatched or owned by Collie (active
// and ended workers, dedicated extension workers, Router, and Collie-owned
// history/lifecycle rows) so /api/external only reports external sessions.
func (s *Server) filterCollieExternal(list []*External) []*External {
	if len(list) == 0 {
		return list
	}
	owned := s.collieDispatchedSessions(list)
	kept := make([]*External, 0, len(list))
	for _, e := range list {
		if e == nil || collieSession(e.Title) {
			continue
		}
		if e.Session != "" && owned[e.Session] {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

func (s *Server) collieDispatchedSessions(candidates []*External) map[string]bool {
	owned := map[string]bool{}
	var panes []string
	if s.sup != nil {
		s.sup.mu.Lock()
		if s.sup.st != nil {
			for _, w := range s.sup.st.Workers {
				if w == nil {
					continue
				}
				if w.Session != "" {
					owned[w.Session] = true
				}
				if w.PaneID != "" && !w.Ended {
					panes = append(panes, w.PaneID)
				}
			}
		}
		if s.sup.s != nil && s.sup.s.herdr != nil {
			if rp := s.sup.listedRouterPaneLocked(); rp != "" {
				panes = append(panes, rp)
			}
		}
		s.sup.mu.Unlock()
	}
	for _, sess := range s.seen.sessionsFor(panes) {
		owned[sess] = true
	}
	if db := s.supDB(); db != nil {
		history.Lock()
		s.loadHistory()
		for _, h := range history.list {
			if h != nil && h.Session != "" && (h.WorkerOwned || (h.IsRouter != nil && *h.IsRouter)) {
				owned[h.Session] = true
			}
		}
		history.Unlock()

		keyToSession := map[string]string{}
		var keys []any
		for _, e := range candidates {
			if e == nil || e.Session == "" || owned[e.Session] {
				continue
			}
			kind := externalKinds[e.Kind]
			if kind == "" {
				kind = e.Kind
			}
			k := sessionKey(e.Machine, kind, e.Session)
			if _, dup := keyToSession[k]; !dup {
				keyToSession[k] = e.Session
				keys = append(keys, k)
			}
		}
		const chunk = 500
		for start := 0; start < len(keys); start += chunk {
			end := min(start+chunk, len(keys))
			batch := keys[start:end]
			marks := strings.Repeat("?,", len(batch))
			marks = marks[:len(marks)-1]
			rows, err := db.Query(`SELECT key FROM session_lifecycle WHERE owned = 1 AND key IN (`+marks+`)`, batch...)
			if err != nil {
				log.Printf("external owned lookup: %v", err)
				break
			}
			for rows.Next() {
				var k string
				if rows.Scan(&k) == nil {
					if sess := keyToSession[k]; sess != "" {
						owned[sess] = true
					}
				}
			}
			if err := rows.Err(); err != nil {
				log.Printf("external owned scan: %v", err)
			}
			rows.Close()
		}
	}
	return owned
}

// remoteExternal is the hub's last copy of each computer's session list.
var remoteExternal = &remoteLists{m: map[string]*remoteList{}}

type remoteLists struct {
	sync.Mutex
	m map[string]*remoteList
}

type remoteList struct {
	at   time.Time
	list []*External
	busy bool
}

const (
	remoteFresh = 2 * time.Second  // younger copies are served as they are
	remoteStale = 60 * time.Second // older ones are not served at all
)

// get: the copy (nil if there is none or it is too old) and whether it is fresh.
func (r *remoteLists) get(machine string) ([]*External, bool) {
	r.Lock()
	defer r.Unlock()
	c := r.m[machine]
	if c == nil || c.list == nil || time.Since(c.at) > remoteStale {
		return nil, false
	}
	return c.list, time.Since(c.at) < remoteFresh || c.busy
}

// Replace the snapshot so a refresh started before the deletion cannot
// republish the old row. Keep the other sessions visible while it refreshes.
func (r *remoteLists) dropSession(machine, kind, session string) {
	r.Lock()
	defer r.Unlock()
	if c := r.m[machine]; c != nil {
		list := make([]*External, 0, len(c.list))
		for _, row := range c.list {
			if row.Session != session || externalKinds[row.Kind] != kind {
				list = append(list, row)
			}
		}
		r.m[machine] = &remoteList{at: c.at, list: list}
	}
}

// refreshRemoteExternal asks a computer for its sessions and keeps the answer.
func (s *Server) refreshRemoteExternal(m Machine) []*External {
	r := remoteExternal
	r.Lock()
	c := r.m[m.ID]
	if c == nil {
		c = &remoteList{}
		r.m[m.ID] = c
	}
	if c.busy {
		list := c.list
		r.Unlock()
		return list
	}
	c.busy = true
	r.Unlock()
	list := s.fetchRemoteExternal(m)
	r.Lock()
	defer r.Unlock()
	if current := r.m[m.ID]; current != c {
		return current.list
	}
	c.busy = false
	if list != nil {
		c.at, c.list = time.Now(), list
	}
	return list
}

func (s *Server) fetchRemoteExternal(m Machine) []*External {
	list, err := s.fetchRemoteExternalChecked(context.Background(), m)
	if err != nil {
		return nil
	}
	return list
}

// fetchRemoteExternalChecked is the safety-critical variant used when a history
// handover must prove whether a restored session is still held by a process.
func (s *Server) fetchRemoteExternalChecked(ctx context.Context, m Machine) ([]*External, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	client, err := s.herdr.Client(m.ID)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/api/external", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("node %s external sessions: HTTP %d", m.ID, resp.StatusCode)
	}
	var body struct {
		Sessions []*External `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	for _, e := range body.Sessions {
		e.ID, e.Machine = join(e.ID, m.ID), m.ID
	}
	if body.Sessions == nil {
		body.Sessions = []*External{}
	}
	return body.Sessions, nil
}

// takeOverExternal stops an external agent and resumes its conversation in a
// new herdr pane on the same machine, in the same directory.
func (s *Server) takeOverExternal(w http.ResponseWriter, r *http.Request) {
	e := s.externalByID(r.PathValue("id"))
	if e == nil {
		writeJSON(w, 404, map[string]any{"error": "这个会话已经结束了"})
		return
	}
	if e.Session == "" || e.Cwd == "" || (!e.desktop && e.path == "") {
		writeJSON(w, 409, map[string]any{"error": "找不到这个会话的记录，没法在 herdr 里续上"})
		return
	}
	if !e.CanTakeOver {
		message := "无法确认这个进程对应的会话，不能接管"
		if e.desktop {
			message = "这个会话要在 " + e.App + " 里继续"
		}
		writeJSON(w, 409, map[string]any{"error": message})
		return
	}
	var body struct {
		Alias *string `json:"alias"` // nil: the one it was started through
	}
	if !decode(w, r, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	pane, ws, name, usedAlias, status, err := s.resumeExternal(ctx, e, body.Alias)
	var he *HerdrError
	if err != nil && !(errors.As(err, &he) && he.Code == "agent_not_ready") {
		if status != 0 {
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"pane_id": pane, "workspace_id": ws, "name": name, "alias": usedAlias})
}

// resumeExternal stops a live external process (if any) and resumes its
// conversation in a new herdr pane on this machine, in the same directory.
func (s *Server) resumeExternal(ctx context.Context, e *External, aliasName *string) (pane, ws, name, usedAlias string, status int, err error) {
	herdrKind := kinds[e.Kind]
	releaseSession, ok := s.sessionLaunches.tryAcquire("", herdrKind, e.Session)
	if !ok {
		return "", "", "", "", 409, errors.New("这个会话正在接管或启动中，请稍候")
	}
	defer releaseSession()
	chosen := e.Alias
	if aliasName != nil {
		chosen = *aliasName
	} else if e.launch != nil {
		chosen, _ = guessAlias(e, s.localAliases(ctx, true), s.home)
	}
	var alias *LauncherAlias
	if chosen != "" {
		a, err := s.aliasOn(ctx, "", chosen, herdrKind)
		if err != nil {
			return "", "", "", "", 400, err
		}
		alias = a
	}
	if e.Kind == "agy" && e.PID > 0 && !s.sameExternalAgy(ctx, e) {
		return "", "", "", "", 409, errors.New("原来的 Antigravity 进程或会话已经变化，请刷新后再接管")
	}
	args := resumeArgs(e.Kind, e.Session)
	// Two processes writing one conversation would garble it: stop the
	// original first, the way Ctrl-C would, and give it a moment to save.
	if err := s.interruptExternalProcess(ctx, e); err != nil {
		status := 0
		var he *handoverError
		if errors.As(err, &he) {
			status = he.status
		}
		return "", "", "", "", status, err
	}
	forgetExternal()
	forgetDesktopRows()
	name = e.Kind + "-" + strconv.Itoa(e.PID)
	if e.PID == 0 {
		name = e.Kind + "-" + strings.SplitN(e.Session, "-", 2)[0]
	}
	pane, ws, err = s.startAgentAs(ctx, "", herdrKind, name, cmp.Or(e.startDir, e.Cwd), name, alias, args)
	return pane, ws, name, chosen, 0, err
}

// sortSessions puts running sessions first, then the most recently active.
func sortSessions(list []*External) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Live != list[j].Live {
			return list[i].Live
		}
		return lastActive(list[i]).After(lastActive(list[j]))
	})
}

func lastActive(e *External) time.Time {
	if e.Updated.After(e.Started) {
		return e.Updated
	}
	return e.Started
}

func isNonInteractiveClaudeEntrypoint(entrypoint string) bool {
	return strings.TrimSpace(entrypoint) == "sdk-cli"
}

// hasAgentAncestor reports whether p was spawned under another agent process
// (for example, a worker running a review child process inside its herdr pane).
func hasAgentAncestor(ps map[int]*proc, p *proc) bool {
	if p == nil {
		return false
	}
	cur := ps[p.ppid]
	for depth := 0; cur != nil && depth < 16; depth++ {
		if externalKinds[cur.name] != "" {
			return true
		}
		if cur.ppid == cur.pid {
			break
		}
		cur = ps[cur.ppid]
	}
	return false
}

func recordHerdrAgyListed(herdrAgy []*proc, children map[int][]int, listed map[string]*External, resolve func(pid int, kids []int) string) {
	for _, p := range herdrAgy {
		if p == nil {
			continue
		}
		if sess := resolve(p.pid, children[p.pid]); sess != "" {
			listed[sess] = nil
		}
	}
}

// filterExternalClaudeRegs drops live Claude registrations that belong to
// herdr's process tree (e.g. a worker pane or a review subprocess spawned by a
// worker) or non-interactive print/SDK runs (sdk-cli). Herdr-owned sessions
// that are not running a user headless follow-up are also added to listed so
// desktopSessions does not surface them from disk while running.
func filterExternalClaudeRegs(ps map[int]*proc, regs map[int]*claudeReg, listed map[string]*External, headlessRunning func(string) bool) map[int]*claudeReg {
	out := make(map[int]*claudeReg, len(regs))
	for pid, r := range regs {
		if r == nil {
			continue
		}
		if p := ps[pid]; p != nil {
			if _, inHerdr := terminalApp(ps, p); inHerdr {
				if r.SessionID != "" && (headlessRunning == nil || !headlessRunning(r.SessionID)) {
					listed[r.SessionID] = nil
				}
				continue
			}
		}
		if isNonInteractiveClaudeEntrypoint(r.Entrypoint) {
			continue
		}
		out[pid] = r
	}
	return out
}

// collieSession: a conversation Collie started, recognised by its first
// message (a worker's brief, or the event batches Collie delivers).
func collieSession(title string) bool {
	t := strings.TrimSpace(title)
	return strings.HasPrefix(t, "[collie]") || strings.HasPrefix(t, workerBriefStart)
}

// revealExternal brings the session up in the app it runs in, on this
// computer: Claude's desktop app opens it where it waits for you (its own
// dialogs can only be answered there), the Codex App opens the thread.
func (s *Server) revealExternal(w http.ResponseWriter, r *http.Request) {
	e := s.viewableByID(r.PathValue("id"))
	if e == nil {
		writeJSON(w, 404, map[string]any{"error": "这个会话已经结束了"})
		return
	}
	if runtime.GOOS != "darwin" {
		writeJSON(w, 409, map[string]any{"error": "只能在 Mac 上打开 " + e.App})
		return
	}
	var link string
	switch {
	case e.Kind == "claude" && strings.HasPrefix(e.ID, "cd-"):
		link = "claude://code/needs-input?source=collie&session=" + url.QueryEscape("local_"+strings.TrimPrefix(e.ID, "cd-"))
	case e.Kind == "codex" && e.SendVia == "app" && e.Session != "":
		link = "codex://threads/" + url.PathEscape(e.Session)
	default:
		writeJSON(w, 409, map[string]any{"error": "这个会话没法从这里在 " + e.App + " 里打开"})
		return
	}
	if err := exec.CommandContext(r.Context(), "open", link).Run(); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
