package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A Machine is one computer whose herdr Duomu can drive: the hub's own
// machine, or a computer whose node has dialed in (see node.go).
type Machine struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	OS    string `json:"os,omitempty"`
	Cores int    `json:"cores,omitempty"`
	// Version of duomu it runs; "" for nodes from before v0.2.5.
	Version          string `json:"version,omitempty"`
	diagnostics      bool
	xferUploads      bool
	diskScan         bool
	nativeArchives   bool
	autoArchiveCheck bool
	sessionSearch    bool   // node maintains local FTS5 session index and serves /api/node/search/sessions
	sessionSearchErr      string // node reported local session search index initialization failure
	wbPrivate             bool   // node can filter private Router questions from its structured transcript responses
	smallModelLocalImages bool   // node can read local larkx media-cache images inside /api/internal/small-model/http
	smallModelMixedImages bool   // node can append local media-cache images to array content (mixed Hub + Node images)
	kbModelRoute          bool   // node reports which knowledge-base model channel failed, and why
	// Agents it has installed (herdr kinds); nil when not known.
	Agents []string `json:"agents"`
	Home   string `json:"home,omitempty"`
	// RealHome is the symlink-resolved Home reported by the node ("" for
	// older nodes); recovery folds physical cwds back onto Home with it.
	RealHome       string    `json:"real_home,omitempty"`
	hubURL         string    // remote only: hub base URL this node connects to
	dataDir        string    // remote only: node's DUOMU_HOME data directory
	Bin            string    `json:"-"`
	Local          bool      `json:"local"`
	Online         bool      `json:"online"`
	ConnState      string    `json:"conn_state,omitempty"`
	ConnReason     string    `json:"conn_reason,omitempty"`
	ConnSince      time.Time `json:"conn_since,omitempty"`
	Migrated       bool      `json:"migrated,omitempty"`
	MigrationError string    `json:"migration_error,omitempty"`
	Since          time.Time `json:"since,omitempty"`

	conn      *herdrConn
	socket    string                                      // local only: herdr API socket path
	ext       func(ctx context.Context) (net.Conn, error) // remote only: an extension's stream (ext_proc.go)
	marketGit func(ctx context.Context) (net.Conn, error) // remote Git marketplace reads
	client    *http.Client                                // remote only: the node's own API, through the tunnel
	snap      *listSnap                                   // cached watch lists & per-machine pane.list ordering (node_watch.go)
	epoch     uint64                                      // attachment generation for cross-reconnect ordering
	ip        string                                      // remote only: where it connects from
	ui        string                                      // remote only: its local web UI (http://127.0.0.1:port), if any
	close     func()
}

// Herdr is the herdr API across every connected machine. It speaks herdr's
// own protocol, so callers never care where a pane lives:
//
//   - IDs on remote machines carry a suffix: pane "w1:p1" on machine "mac"
//     is "w1:p1@mac". IDs on the hub's own machine stay bare.
//   - Calls that name a pane, workspace or agent go to that machine, with the
//     suffix removed; IDs in the result get the suffix added back.
//   - List calls fan out to every machine and merge.
//   - workspace.create takes an extra "_machine" parameter.
type Herdr struct {
	mu       sync.RWMutex
	local    *Machine
	remote   map[string]*Machine
	names          map[string]string // agent name → its pane id, suffixed on remote machines
	located        map[agentLocation]string
	locatedEntries map[agentLocation][]locatedPane // ordered live panes (winner first) with original rawCwd
	onChange func()
	closeMu  sync.Mutex
	closes   map[string]*machineCloses // per-machine recent workspace.close/pane.close records
	// orphanReaps tracks reapWorkerOrphans running after a worker pane closed.
	orphanReaps sync.WaitGroup
	// logged finds a prompt in the agent's own log (Server.promptLogged);
	// nil leaves Prompt with the screen alone.
	logged func(ctx context.Context, pane, probe string, since int64) (size int64, found, ok bool)

	// named remembers the names Duomu gave the agents it started. herdr 0.8
	// drops an agent's name once the launch is confirmed; newer versions keep
	// it, and their answer wins.
	named     map[string]string // pane id → name
	nameSeq   uint64
	nameRev   map[string]uint64 // agent name → latest Remember/forget sequence
	saveNames func(map[string]string)

	// runs: the model and effort Duomu started an agent with ("" = the
	// agent's own default), by pane id. What it runs now may differ if the
	// human switched models inside the agent.
	runs          map[string][2]string
	runSwitchedAt map[string][2]time.Time // pane id → [model, effort] explicit in-session switch times
	saveRunsState func(map[string][2]string, map[string][2]time.Time)

	asks       map[string]askCheck      // pane → recent status from a dialog screen
	askGen     map[string]uint64        // pane → bumped on send_keys/send_text/prompt
	askProbing map[string]bool          // pane → async blocked refresh in flight
	compactChk map[string]compactCheck  // pane → recent clean compaction check for working panes
	reading    map[string]*inflightRead // pane → in-flight detection/text/0 read
	unfolded   map[string]time.Time     // pane → when Codex's queued question was last opened
	nowFn      func() time.Time         // test clock; nil uses time.Now

	writeLocks sync.Map // pane → *paneRWLock: checked writes hold it alone, others share it (writePane)

	listWake paneWake               // the state streams, woken when a node's lists change
	listsSeq atomic.Uint64          // bumped whenever listsChanged fires
	listVer  map[string]listVersion // machine -> newest pane.list version used for named pruning
}

func (h *Herdr) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func newHerdr(socket, hostname, home string) *Herdr {
	ms := currentMigrationStatus()
	h := &Herdr{
		local:         &Machine{ID: "", Name: hostname, OS: runtime.GOOS + "/" + runtime.GOARCH, Cores: runtime.NumCPU(), Home: home, RealHome: resolveRealHome(home), Local: true, Version: version, Migrated: ms.Migrated, MigrationError: ms.Error, socket: socket, conn: &herdrConn{}, snap: &listSnap{}, epoch: machineEpoch.Add(1)},
		remote:        map[string]*Machine{},
		names:         map[string]string{},
		named:         map[string]string{},
		runs:          map[string][2]string{},
		runSwitchedAt: map[string][2]time.Time{},
		asks:          map[string]askCheck{},
		unfolded:      map[string]time.Time{},
	}
	h.local.conn.dial = h.localReconnectDialer(unixDialer(socket))
	return h
}

// localReconnectDialer watches the local herdr socket lifecycle. A refused or
// absent socket means the local herdr process is gone; the first successful
// dial afterwards starts a fresh attachment generation, so cached per-pane
// verification (e.g. permission-bypass flags) cannot survive a herdr restart
// that reuses pane ids.
func (h *Herdr) localReconnectDialer(dial func(ctx context.Context) (net.Conn, error)) func(ctx context.Context) (net.Conn, error) {
	var down atomic.Bool
	return func(ctx context.Context) (net.Conn, error) {
		c, err := dial(ctx)
		if err != nil {
			if herdrNotListening(err) {
				down.Store(true)
			}
			return c, err
		}
		if down.Swap(false) {
			h.bumpLocalEpoch()
		}
		return c, nil
	}
}

// bumpLocalEpoch invalidates every state keyed by the local attachment
// generation after the local herdr process comes back.
func (h *Herdr) bumpLocalEpoch() {
	h.mu.Lock()
	h.local.epoch = machineEpoch.Add(1)
	h.mu.Unlock()
}

// BumpLocalEpoch is the test seam for a local herdr restart.
func (h *Herdr) BumpLocalEpoch() { h.bumpLocalEpoch() }

// LoadNames restores remembered agent names and sets how to persist them.
func (h *Herdr) LoadNames(m map[string]string, save func(map[string]string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	oldNamed := h.named
	h.named = make(map[string]string, len(m))
	for k, v := range m {
		h.named[k] = v
	}
	for pane, name := range oldNamed {
		if h.names[name] == pane && h.named[pane] != name {
			delete(h.names, name)
		}
	}
	if len(h.named) > 0 {
		ensureMap(&h.names)
		for pane, name := range h.named {
			if name != "" {
				h.names[name] = pane
			}
		}
	}
	h.saveNames = save
}

// Remember records the name of an agent Duomu started in pane.
func (h *Herdr) Remember(pane, name string) {
	if pane == "" || name == "" {
		return
	}
	h.mu.Lock()
	h.named[pane] = name
	h.names[name] = pane
	h.bumpNameRevLocked(name)
	h.persistNamesLocked()
	h.mu.Unlock()
}

// LoadRunsWithSwitches restores both launch/current runs and per-field explicit
// switch timestamps, and registers an atomic callback to persist both together.
func (h *Herdr) LoadRunsWithSwitches(runs map[string][2]string, switches map[string][2]time.Time, save func(map[string][2]string, map[string][2]time.Time)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs = make(map[string][2]string, len(runs))
	for k, v := range runs {
		h.runs[k] = v
	}
	h.runSwitchedAt = make(map[string][2]time.Time, len(switches))
	for k, v := range switches {
		if !v[0].IsZero() || !v[1].IsZero() {
			h.runSwitchedAt[k] = v
		}
	}
	h.saveRunsState = save
}

// RememberRun records what model and effort an agent in pane was started with.
func (h *Herdr) RememberRun(pane, model, effort string) {
	if pane == "" {
		return
	}
	h.mu.Lock()
	h.runs[pane] = [2]string{model, effort}
	delete(h.runSwitchedAt, pane)
	h.persistRunsLocked()
	h.mu.Unlock()
}

// RememberRunSwitch records an explicit in-session model+effort switch (e.g.
// Codex /model) and stamps both fields so state() keeps the switched values
// until a newer turn logs its own turn_context.
func (h *Herdr) RememberRunSwitch(pane, model, effort string) {
	if pane == "" {
		return
	}
	h.mu.Lock()
	h.runs[pane] = [2]string{model, effort}
	ensureMap(&h.runSwitchedAt)
	now := h.now()
	h.runSwitchedAt[pane] = [2]time.Time{now, now}
	h.persistRunsLocked()
	h.mu.Unlock()
}

// RememberEffortSwitch records an explicit in-session effort-only switch (e.g.
// Claude /effort) without marking the launch model as freshly switched, so a
// transcript-reported model change inside the terminal is preserved.
func (h *Herdr) RememberEffortSwitch(pane, effort string) {
	if pane == "" {
		return
	}
	h.mu.Lock()
	cur := h.runs[pane]
	cur[1] = effort
	h.runs[pane] = cur
	ensureMap(&h.runSwitchedAt)
	sw := h.runSwitchedAt[pane]
	sw[1] = h.now()
	h.runSwitchedAt[pane] = sw
	h.persistRunsLocked()
	h.mu.Unlock()
}

// Run returns what RememberRun recorded for pane.
func (h *Herdr) Run(pane string) (*[2]string, bool) {
	r, _, ok := h.RunWithSwitch(pane)
	return r, ok
}

// RunWithSwitch returns the recorded run for pane along with per-field
// explicit switch timestamps ([model, effort]; zero if only recorded at launch).
func (h *Herdr) RunWithSwitch(pane string) (*[2]string, [2]time.Time, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	r, ok := h.runs[pane]
	if !ok {
		return nil, [2]time.Time{}, false
	}
	return &r, h.runSwitchedAt[pane], true
}

// pruneRuns forgets panes that are gone (herdr reuses pane ids), on the
// machines it has a full list from.
func (h *Herdr) pruneRuns(alive map[string]bool, listed func(machine string) bool) {
	// A writer may still hold a pruned pane's lock; that only matters if
	// herdr reused the id at once, and its workspace ids only grow.
	h.writeLocks.Range(func(key, _ any) bool {
		if p := key.(string); !alive[p] {
			if _, m := split(p); listed(m) {
				h.writeLocks.Delete(key)
			}
		}
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(h.runs)
	nsw := len(h.runSwitchedAt)
	for p := range h.runs {
		if _, m := split(p); !alive[p] && listed(m) {
			delete(h.runs, p)
			delete(h.runSwitchedAt, p)
		}
	}
	for p := range h.runSwitchedAt {
		if _, m := split(p); !alive[p] && listed(m) {
			delete(h.runSwitchedAt, p)
		}
	}
	if len(h.runs) != n || len(h.runSwitchedAt) != nsw {
		h.persistRunsLocked()
	}
}

func (h *Herdr) persistRunsLocked() {
	if h.saveRunsState == nil {
		return
	}
	runsCp := make(map[string][2]string, len(h.runs))
	for k, v := range h.runs {
		runsCp[k] = v
	}
	swCp := make(map[string][2]time.Time, len(h.runSwitchedAt))
	for k, v := range h.runSwitchedAt {
		if !v[0].IsZero() || !v[1].IsZero() {
			swCp[k] = v
		}
	}
	h.saveRunsState(runsCp, swCp)
}

func (h *Herdr) persistNamesLocked() {
	if h.saveNames == nil {
		return
	}
	cp := make(map[string]string, len(h.named))
	for k, v := range h.named {
		cp[k] = v
	}
	h.saveNames(cp)
}

// split turns "w1:p1@mac" into ("w1:p1", "mac").
func split(id string) (local, machine string) {
	if i := strings.LastIndexByte(id, '@'); i >= 0 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

func join(id, machine string) string {
	if machine == "" || id == "" {
		return id
	}
	return id + "@" + machine
}

func (h *Herdr) machine(id string) (*Machine, error) {
	h.mu.RLock()
	m := h.local
	if id != "" {
		m = h.remote[id]
		if m == nil || !m.Online {
			h.mu.RUnlock()
			return nil, &HerdrError{Code: "machine_offline", Message: fmt.Sprintf("machine %q is not connected", id)}
		}
	}
	ready := m.epoch != 0 && m.snap != nil
	h.mu.RUnlock()
	if ready {
		return m, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m = h.local
	if id != "" {
		m = h.remote[id]
		if m == nil || !m.Online {
			return nil, &HerdrError{Code: "machine_offline", Message: fmt.Sprintf("machine %q is not connected", id)}
		}
	}
	initMachineListStateLocked(m, false)
	return m, nil
}

// Machines lists the hub's machine first, then the others by name.
func (h *Herdr) Machines() []Machine {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := []Machine{*h.local}
	out[0].Agents = localAgents(h.local.Home, false)
	var rs []Machine
	for _, m := range h.remote {
		rs = append(rs, *m)
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].Name < rs[j].Name })
	return append(out, rs...)
}

func (h *Herdr) attach(m *Machine) {
	h.mu.Lock()
	if old := h.remote[m.ID]; old != nil && old.close != nil {
		old.close()
	}
	initMachineListStateLocked(m, true)
	if m.ID != "" {
		forgetMachineTitles(m.ID)
	}
	h.remote[m.ID] = m
	h.rekeyLocatedLocked(m.ID)
	cb := h.onChange
	h.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (h *Herdr) detach(id string, m *Machine) {
	h.mu.Lock()
	if cur := h.remote[id]; cur == m || m == nil {
		if cur != nil {
			cur.Online = false
			if cur.close != nil && m == nil {
				cur.close()
			}
		}
		if m == nil {
			delete(h.remote, id)
		}
	}
	cb := h.onChange
	h.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// Client returns the HTTP client for a remote machine's node API.
func (h *Herdr) Client(machine string) (*http.Client, error) {
	m, err := h.machine(machine)
	if err != nil {
		return nil, err
	}
	if m.client == nil {
		return nil, fmt.Errorf("machine %q has no node API", machine)
	}
	return m.client, nil
}

var routeKeys = []string{"pane_id", "workspace_id", "tab_id", "target"}

// Call routes one herdr request and decodes its result into out.
func (h *Herdr) Call(ctx context.Context, method string, params any, out any) error {
	raw, err := h.call(ctx, method, params)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (h *Herdr) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	switch method {
	case "workspace.list", "pane.list", "agent.list":
		return h.fanOut(ctx, method)
	}
	p := map[string]any{}
	if params != nil {
		b, _ := json.Marshal(params)
		json.Unmarshal(b, &p)
	}
	target, found := "", false
	if v, ok := p["_machine"].(string); ok {
		target, found = v, true
		delete(p, "_machine")
	}
	for _, k := range routeKeys {
		v, ok := p[k].(string)
		if !ok || v == "" {
			continue
		}
		if k == "target" && !strings.Contains(v, ":") {
			// An agent name. Older herdr (0.8) only resolves pane ids, and
			// the name may live on another machine: resolve it here.
			if pane := h.paneOfName(ctx, v); pane != "" {
				v = pane
			}
		}
		id, m := split(v)
		if found && m != target {
			return nil, &HerdrError{Code: "cross_machine", Message: "ids from different machines in one call"}
		}
		target, found = m, true
		p[k] = id
	}
	mc, err := h.machine(target)
	if err != nil {
		return nil, err
	}
	var closeLocalID string
	var closeWildcard bool
	if method == "workspace.close" || method == "pane.close" {
		idKey := "workspace_id"
		if method == "pane.close" {
			idKey = "pane_id"
		}
		localID, _ := p[idKey].(string)
		closeLocalID = localID
		if method == "workspace.close" {
			if cg, _ := p["close_group"].(bool); cg {
				closeWildcard = true
			}
		}
		if localID != "" && !isCanonicalCloseID(method, localID) {
			if resolved, authoritative, ok := h.resolveCloseTarget(ctx, mc, method, localID); ok {
				closeLocalID = resolved
				if authoritative {
					p[idKey] = resolved
				}
			} else {
				closeWildcard = true
			}
		}
	}
	raw, err := mc.conn.call(ctx, method, p)
	if err != nil {
		return raw, err
	}
	if method == herdrPaneSendKeys || method == herdrPaneSendText || method == "agent.prompt" {
		id, _ := p["pane_id"].(string)
		if id == "" && method == "agent.prompt" {
			id, _ = p["target"].(string)
		}
		if id != "" {
			h.mu.Lock()
			ensureMap(&h.askGen)
			delete(h.asks, id)
			delete(h.compactChk, id)
			h.askGen[id]++
			if full := join(id, target); full != id {
				delete(h.asks, full)
				delete(h.compactChk, full)
				h.askGen[full]++
			}
			h.mu.Unlock()
		}
	}
	if method == "workspace.close" || method == "pane.close" {
		fullID := ""
		if !closeWildcard && closeLocalID != "" {
			fullID = join(closeLocalID, target)
		}
		mc.snap.invalidateWatch()
		h.recordClose(target, method, fullID)
	}
	if target != "" {
		raw = suffixIDs(raw, target)
	}
	if method == "agent.get" || method == "pane.get" {
		key := map[string]string{"agent.get": "agent", "pane.get": "pane"}[method]
		var body map[string]json.RawMessage
		var item map[string]any
		if json.Unmarshal(raw, &body) == nil && json.Unmarshal(body[key], &item) == nil && item != nil {
			changed := h.fixStatus(ctx, item)
			if !rawAgentNames(ctx) {
				pane, _ := item["pane_id"].(string)
				current, _ := item["name"].(string)
				if name := h.namedFor(pane); current == "" && name != "" {
					item["name"], changed = name, true
				}
			}
			if changed {
				body[key], err = json.Marshal(item)
				if err != nil {
					return nil, err
				}
				return json.Marshal(body)
			}
		}
	}
	return raw, nil
}

func (h *Herdr) namedFor(pane string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.named[pane]
}

func (h *Herdr) listedPaneOfName(name string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.names[name]
}

// agentLocation distinguishes same-named agents owned by different instances.
type agentLocation struct{ name, machine, cwd string }

func (h *Herdr) listedPaneAt(location agentLocation) string {
	if h == nil {
		return ""
	}
	if location.machine != "" {
		h.mu.RLock()
		defer h.mu.RUnlock()
		home, realHome := h.machineHomesLocked(location.machine)
		want := normalizeMachinePath(location.machine, home, realHome, location.cwd)
		if pane := h.locatedPaneLocked(agentLocation{location.name, location.machine, want}); pane != "" {
			return pane
		}
		if want == "" {
			return ""
		}
		var bestCwd, bestPane string
		checkCand := func(loc agentLocation, pane string) {
			if pane == "" || loc.name != location.name || loc.machine != location.machine || loc.cwd == "" {
				return
			}
			if normalizeMachinePath(location.machine, home, realHome, loc.cwd) != want {
				return
			}
			if bestPane == "" || loc.cwd < bestCwd {
				bestCwd, bestPane = loc.cwd, pane
			}
		}
		for loc, pane := range h.located {
			checkCand(loc, pane)
		}
		for loc, entries := range h.locatedEntries {
			if len(entries) > 0 && h.located[loc] == "" {
				checkCand(loc, entries[0].pane)
			}
		}
		return bestPane
	}

	// Local machine (""): keep OS symlink resolution outside h.mu, re-reading if
	// local home/realHome changes concurrently so want and located always use the
	// same metadata snapshot.
	type candidate struct{ cwd, pane string }
	var (
		home, realHome string
		want           string
		cands          []candidate
	)
	for {
		h.mu.RLock()
		home, realHome = h.machineHomesLocked("")
		h.mu.RUnlock()
		want = normalizeMachinePath("", home, realHome, location.cwd)
		h.mu.RLock()
		if curHome, curRealHome := h.machineHomesLocked(""); curHome != home || curRealHome != realHome {
			h.mu.RUnlock()
			continue
		}
		if pane := h.locatedPaneLocked(agentLocation{location.name, "", want}); pane != "" {
			h.mu.RUnlock()
			return pane
		}
		if want == "" {
			h.mu.RUnlock()
			return ""
		}
		cands = cands[:0]
		for loc, pane := range h.located {
			if pane != "" && loc.name == location.name && loc.machine == "" && loc.cwd != "" {
				cands = append(cands, candidate{cwd: loc.cwd, pane: pane})
			}
		}
		for loc, entries := range h.locatedEntries {
			if len(entries) > 0 && h.located[loc] == "" && loc.name == location.name && loc.machine == "" && loc.cwd != "" {
				cands = append(cands, candidate{cwd: loc.cwd, pane: entries[0].pane})
			}
		}
		h.mu.RUnlock()
		break
	}
	if len(cands) > 1 {
		sort.Slice(cands, func(i, j int) bool { return cands[i].cwd < cands[j].cwd })
	}
	for _, c := range cands {
		if normalizeMachinePath("", home, realHome, c.cwd) == want {
			return c.pane
		}
	}
	return ""
}

func (h *Herdr) paneOfName(ctx context.Context, name string) string {
	if pane := h.listedPaneOfName(name); pane != "" {
		return pane
	}
	h.Agents(context.WithValue(ctx, cachedListsKey{}, false)) // refreshes the live name index
	return h.listedPaneOfName(name)
}

func (h *Herdr) SupportsSmallModelLocalImages(machine string) bool {
	if h == nil || machine == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	m := h.remote[machine]
	return m != nil && m.Online && m.smallModelLocalImages
}

func (h *Herdr) SupportsSmallModelMixedImages(machine string) bool {
	if h == nil || machine == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	m := h.remote[machine]
	return m != nil && m.Online && m.smallModelLocalImages && m.smallModelMixedImages
}

// SupportsKBModelRoute reports whether the hub may move a knowledge base
// running on this node to a backup model.
func (h *Herdr) SupportsKBModelRoute(machine string) bool {
	if h == nil || machine == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	m := h.remote[machine]
	return m != nil && m.kbModelRoute
}

func machineOf(id string) string { _, m := split(id); return m }

// suffixIDs appends "@machine" to every id-like string in a herdr result.
func suffixIDs(raw json.RawMessage, machine string) json.RawMessage {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				if s, ok := val.(string); ok && s != "" && (k == "pane_id" || k == "workspace_id" || k == "tab_id") {
					t[k] = join(s, machine)
				} else {
					t[k] = walk(val)
				}
			}
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		}
		return x
	}
	b, _ := json.Marshal(walk(v))
	return b
}

// DisconnectAllRemotes tears down every active remote node tunnel when this Hub
// transitions to fenced/standby mode so nodes reconnect to the active primary.
func (h *Herdr) DisconnectAllRemotes() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	var closers []func()
	for _, m := range h.remote {
		if m != nil && m.Online {
			m.Online = false
			if m.close != nil {
				closers = append(closers, m.close)
			}
		}
	}
	h.mu.Unlock()
	for _, fn := range closers {
		fn()
	}
	return len(closers)
}

// OnlineRemoteCount returns the number of currently online remote working machines.
func (h *Herdr) OnlineRemoteCount() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, m := range h.remote {
		if m != nil && m.Online {
			n++
		}
	}
	return n
}
