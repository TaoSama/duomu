package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// The process side of an extension, on the computer it runs on (the hub's
// own or a node's): install it, run it, keep it healthy, answer its
// connector.secrets.* from this computer's disk, and pass every other frame
// to and from the hub (extensions/README.md §5, §8). The hub reaches it over
// an "ext" tunnel stream, or a pipe for the hub's own computer.

const (
	extPingEvery    = 30 * time.Second
	extPingWait     = 10 * time.Second
	extPingMisses   = 3
	extInitWait     = 60 * time.Second
	extBackoffFirst = 2 * time.Second
	extBackoffMost  = 5 * time.Minute
	extRecovered    = time.Minute
	extStopGrace    = 5 * time.Second
	// extLease: with no hub attached this long, the program stops, so one
	// moved to another computer never runs twice (two pollers steal messages).
	extLease           = 10 * time.Minute
	extLogLines        = 40
	extLogPush         = time.Second // new log lines reach 接入 within this
	extHubSendQueue    = 256
	extNonJSONLogLimit = 5
)

// Process states, sent to the hub as "$proc.state" events.
const (
	extInstalling = "installing"
	extStarting   = "starting"
	extRunning    = "running"
	extFailed     = "error"
	extStopped    = "stopped"
)

// extStartHeader is the first line on an ext stream.
type extStartHeader struct {
	ID               string         `json:"id"`
	Manifest         *ExtManifest   `json:"manifest"`
	Config           map[string]any `json:"config"`
	HostVersion      string         `json:"host_version"`
	BundledHash      string         `json:"bundled_hash,omitempty"`
	HostCapabilities []string       `json:"host_capabilities,omitempty"`
	// Proxy: its own proxy, ExtSetting.Proxy (ext_proxy.go).
	Proxy string `json:"proxy,omitempty"`
	// MemoryLimitMB optionally overrides the default soft memory limit (0: default, -1: off).
	MemoryLimitMB int `json:"memory_limit_mb,omitempty"`
	// Gzip: this hub reads compressed answers (extproto.Frame.ResultGzip). About
	// the connection, not the program, so it is not part of extKey.
	Gzip bool `json:"gzip,omitempty"`
	// Purge: stop it and delete its folder on this computer, then answer
	// "purged" and close (uninstalling).
	Purge bool `json:"purge,omitempty"`
}

type extProcState struct {
	State        string            `json:"state"`
	Error        string            `json:"error,omitempty"`
	PID          int               `json:"pid,omitempty"`
	Since        string            `json:"since,omitempty"`
	Logs         []string          `json:"logs,omitempty"`
	Paused       bool              `json:"paused,omitempty"`
	Capabilities []string          `json:"capabilities,omitempty"`
	Generation   string            `json:"generation,omitempty"`
	Isolation    *extIsolationInfo `json:"isolation,omitempty"`
	LastCrash    *extCrashRef      `json:"last_crash,omitempty"`
}

type extProcs struct {
	mu   sync.Mutex
	byID map[string]*extProc
}

var localExtProcs = &extProcs{byID: map[string]*extProc{}}

type extHubSend struct {
	prog *lineWriter
	f    extproto.Frame
	req  bool
}

// lineWriter writes frames to one side, one at a time.
type lineWriter struct {
	mu   sync.Mutex
	w    io.Writer
	send chan extHubSend // optional bounded queue for async program->hub frames
	stop chan struct{}   // closed when this hub attachment ends
	gzip bool            // the hub reads compressed answers
	// Requests for pictures and files, under extProc.mu: compressing those
	// again takes time and gains nothing.
	media map[string]struct{}
}

func (l *lineWriter) frame(f extproto.Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.w.Write(append(b, '\n'))
	return err
}

type extProc struct {
	home, id, key string
	hdr           extStartHeader

	statePush sync.Mutex // orders state snapshots as they go on the wire

	mu           sync.Mutex
	hub          *lineWriter         // nil while no hub is attached
	inflight     map[string]struct{} // program->hub request IDs awaiting hub's reply
	detached     time.Time
	state        extProcState
	capabilities []string
	isolation    extIsolationInfo
	lastCrash    *extCrashRef
	lastRSSBytes uint64
	peakRSSBytes uint64
	prog         *lineWriter // the program's stdin, while it runs
	own          map[string]chan extproto.Frame
	next         int
	logs         []string
	logsSent     bool // a push of new log lines is on its way
	quit         chan struct{}
	done         chan struct{}
	stopOnce     sync.Once

	// Supervision state and optional timing overrides (used only by run/tests).
	oomCircuit     extOOMCircuit
	backoffFirst   time.Duration
	backoffMost    time.Duration
	recoveredAfter time.Duration
	memSampleEvery time.Duration
	stdoutMaxFrame int
}

func extKey(h extStartHeader) string {
	b, _ := json.Marshal(struct {
		M             *ExtManifest
		C             map[string]any
		HostVersion   string   `json:",omitempty"`
		BundledHash   string   `json:",omitempty"`
		Capabilities  []string `json:",omitempty"`
		Proxy         string   `json:",omitempty"` // a new proxy, a new environment
		MemoryLimitMB int      `json:",omitempty"`
	}{h.Manifest, h.Config, h.HostVersion, h.BundledHash, h.HostCapabilities, h.Proxy, h.MemoryLimitMB})
	return sha256Hex(b)
}

// serveExtStream runs one hub attachment: a header line, then frames both ways.
func (ps *extProcs) serve(conn io.ReadWriteCloser, home string) {
	defer conn.Close()
	br := bufio.NewReaderSize(conn, 64<<10)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var h extStartHeader
	if err := json.Unmarshal(line, &h); err != nil || h.Manifest == nil || !extIDRe.MatchString(h.ID) || h.ID != h.Manifest.ID ||
		(h.Manifest.Local && h.Manifest.Source != nil) {
		log.Printf("ext: bad start header")
		return
	}
	if h.Purge {
		ps.mu.Lock()
		p := ps.byID[h.ID]
		delete(ps.byID, h.ID)
		ps.mu.Unlock()
		if p != nil {
			p.shutdown()
		}
		answer := "purged"
		if err := os.RemoveAll(extDir(home, h.ID)); err != nil {
			answer = err.Error()
		}
		conn.Write([]byte(answer + "\n"))
		return
	}
	hub := &lineWriter{
		w:    conn,
		send: make(chan extHubSend, extHubSendQueue),
		stop: make(chan struct{}),
		gzip: h.Gzip,
	}
	p := ps.attach(home, h, hub)
	defer close(hub.stop)
	go p.drainHubSend(hub)
	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, 0, 64<<10), extproto.MaxFrame)
	for sc.Scan() {
		var f extproto.Frame
		if json.Unmarshal(sc.Bytes(), &f) != nil {
			continue
		}
		if strings.HasPrefix(f.Method, "$proc.") {
			p.control(hub, f)
			continue
		}
		p.toProgram(hub, f)
	}
	p.detach(hub)
}

// attach finds the running program for h, or starts it; a changed manifest
// or config restarts it. After shutting a stale program down it re-checks
// the map: another attachment may have installed a replacement while the
// shutdown ran, and overwriting it here would orphan a second live process.
func (ps *extProcs) attach(home string, h extStartHeader, hub *lineWriter) *extProc {
	key := extKey(h)
	var p *extProc
	for {
		ps.mu.Lock()
		p = ps.byID[h.ID]
		if p == nil {
			p = &extProc{home: home, id: h.ID, key: key, hdr: h, inflight: map[string]struct{}{}, own: map[string]chan extproto.Frame{},
				quit: make(chan struct{}), done: make(chan struct{})}
			p.state = extProcState{State: extStarting, Since: time.Now().Format(time.RFC3339)}
			ps.byID[h.ID] = p
			ps.mu.Unlock()
			go p.run(ps)
			go p.leaseWatch(ps)
			break
		}
		if p.key == key {
			ps.mu.Unlock()
			break
		}
		delete(ps.byID, h.ID)
		ps.mu.Unlock()
		p.shutdown()
	}
	p.mu.Lock()
	var orphaned []string
	var prog *lineWriter
	if p.hub != nil && p.hub != hub {
		orphaned = p.takeInflightLocked()
		prog = p.prog
	}
	p.hub = hub
	p.mu.Unlock()
	p.failInflight(prog, orphaned)
	p.sendState(hub)
	return p
}

func (p *extProc) detach(hub *lineWriter) {
	p.mu.Lock()
	var orphaned []string
	var prog *lineWriter
	if p.hub == hub {
		p.hub = nil
		p.detached = time.Now()
		orphaned = p.takeInflightLocked()
		prog = p.prog
	}
	p.mu.Unlock()
	p.failInflight(prog, orphaned)
}

func (p *extProc) takeInflightLocked() []string {
	if len(p.inflight) == 0 {
		return nil
	}
	ids := make([]string, 0, len(p.inflight))
	for id := range p.inflight {
		ids = append(ids, id)
	}
	clear(p.inflight)
	return ids
}

func (p *extProc) failInflight(prog *lineWriter, ids []string) {
	if prog == nil {
		return
	}
	for _, id := range ids {
		prog.frame(extproto.Frame{ID: id, Error: extproto.Errorf(extproto.ErrHubUnavailable, "duomu is not reachable right now")})
	}
}

func (p *extProc) leaseWatch(ps *extProcs) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
			p.mu.Lock()
			gone := p.hub == nil && time.Since(p.detached) > extLease
			p.mu.Unlock()
			if gone {
				log.Printf("ext %s: no hub for %s, stopping", p.id, extLease)
				ps.remove(p)
				p.shutdown()
				return
			}
		}
	}
}

func (ps *extProcs) remove(p *extProc) {
	ps.mu.Lock()
	if ps.byID[p.id] == p {
		delete(ps.byID, p.id)
	}
	ps.mu.Unlock()
}

// memSummaries returns a lock-safe snapshot of active extension RSS counters
// for host high-memory diagnostics.
func (ps *extProcs) memSummaries() []extProcMemSummary {
	ps.mu.Lock()
	list := make([]*extProc, 0, len(ps.byID))
	for _, p := range ps.byID {
		list = append(list, p)
	}
	ps.mu.Unlock()
	out := make([]extProcMemSummary, 0, len(list))
	for _, p := range list {
		p.mu.Lock()
		out = append(out, extProcMemSummary{
			ID:           p.id,
			State:        p.state.State,
			PID:          p.state.PID,
			LastRSSBytes: p.lastRSSBytes,
			PeakRSSBytes: p.peakRSSBytes,
		})
		p.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func stateFrame(st extProcState) extproto.Frame {
	b, _ := json.Marshal(st)
	return extproto.Frame{Event: "$proc.state", Params: b}
}

func (p *extProc) stateLocked() extProcState {
	st := p.state
	st.Logs = append([]string(nil), p.logs...)
	if len(p.capabilities) > 0 {
		st.Capabilities = append([]string(nil), p.capabilities...)
	}
	if p.isolation.ProcessGroup != 0 || p.isolation.GoMemLimit != "" || p.isolation.OOMScoreAdj != nil || p.isolation.OOMNote != "" {
		iso := p.isolation
		if iso.OOMScoreAdj != nil {
			v := *iso.OOMScoreAdj
			iso.OOMScoreAdj = &v
		}
		st.Isolation = &iso
	}
	if p.lastCrash != nil {
		cp := *p.lastCrash
		if cp.ExitCode != nil {
			v := *cp.ExitCode
			cp.ExitCode = &v
		}
		st.LastCrash = &cp
	}
	return st
}

func (p *extProc) setState(state, errText string, pid int) {
	p.mu.Lock()
	if state != extRunning {
		p.capabilities = nil
	}
	p.state = extProcState{State: state, Error: errText, PID: pid, Since: time.Now().Format(time.RFC3339)}
	hub := p.hub
	p.mu.Unlock()
	p.sendState(hub)
}

func (p *extProc) setRunning(pid int, capabilities []string) {
	p.mu.Lock()
	p.capabilities = append([]string(nil), capabilities...)
	p.state = extProcState{State: extRunning, PID: pid, Since: time.Now().Format(time.RFC3339), Generation: randomToken()[:16]}
	hub := p.hub
	p.mu.Unlock()
	p.sendState(hub)
}

func (p *extProc) setStatePaused(errText string) {
	p.mu.Lock()
	p.capabilities = nil
	p.state = extProcState{State: extFailed, Error: errText, Paused: true, Since: time.Now().Format(time.RFC3339)}
	hub := p.hub
	p.mu.Unlock()
	p.sendState(hub)
}

func (p *extProc) appendLogLine(line string) {
	line = clip(line, 4096)
	p.mu.Lock()
	p.logs = append(p.logs, line)
	if n := len(p.logs); n > extLogLines {
		p.logs = p.logs[n-extLogLines:]
	}
	p.mu.Unlock()
}

// Take the snapshot after acquiring the send lock so an attach or log push
// cannot publish an older state after a newer transition.
func (p *extProc) sendState(hub *lineWriter) {
	if hub == nil {
		return
	}
	p.statePush.Lock()
	defer p.statePush.Unlock()
	p.mu.Lock()
	st, attached := p.stateLocked(), p.hub == hub
	p.mu.Unlock()
	if attached {
		if err := hub.frame(stateFrame(st)); err != nil {
			log.Printf("ext %s: unable to send process state: %v", p.id, err)
		}
	}
}

func (p *extProc) control(hub *lineWriter, f extproto.Frame) {
	switch f.Method {
	case "$proc.stop":
		localExtProcs.remove(p)
		p.shutdown()
		hub.frame(extproto.Frame{ID: f.ID, Result: json.RawMessage("{}")})
	case "$proc.state":
		p.mu.Lock()
		st := p.stateLocked()
		p.mu.Unlock()
		b, _ := json.Marshal(st)
		hub.frame(extproto.Frame{ID: f.ID, Result: b})
	case "$proc.keep":
		var params struct {
			Versions []string `json:"versions"`
		}
		if err := json.Unmarshal(f.Params, &params); err != nil {
			hub.frame(extproto.Frame{ID: f.ID, Error: extproto.Errorf(extproto.ErrInvalidParams, "bad package versions")})
			return
		}
		if err := cleanPackageVersions(filepath.Join(extDir(p.home, p.id), "pkg"), params.Versions); err != nil {
			hub.frame(extproto.Frame{ID: f.ID, Error: extproto.Errorf(extproto.ErrInternal, "%s", err)})
			return
		}
		hub.frame(extproto.Frame{ID: f.ID, Result: json.RawMessage("{}")})
	default:
		hub.frame(extproto.Frame{ID: f.ID, Error: extproto.Errorf(extproto.ErrUnknownMethod, "%s", f.Method)})
	}
}

// toProgram passes a hub frame on; a request while the program is down is
// answered here.
func (p *extProc) toProgram(hub *lineWriter, f extproto.Frame) {
	p.mu.Lock()
	if f.Method == "" && f.ID != "" && p.hub == hub {
		delete(p.inflight, f.ID)
	}
	prog, state, generation := p.prog, p.state.State, p.state.Generation
	attached := p.hub == hub
	p.mu.Unlock()
	// The supervisor can replace its subprocess while keeping the stream open.
	if f.Method == extproto.MInboxLarkAction {
		var read struct {
			Generation string `json:"_proc_generation"`
		}
		if json.Unmarshal(f.Params, &read) == nil && read.Generation != "" && (!attached || read.Generation != generation) {
			if err := hub.frame(extproto.Frame{ID: f.ID, Error: extproto.Errorf(extproto.ErrNotRunning, "extension generation changed")}); err != nil {
				log.Printf("ext %s: send generation error: %v", p.id, err)
			}
			return
		}
	}
	if prog != nil && (state == extRunning || f.Method == "") {
		if f.Method == extproto.MInboxMedia && f.ID != "" {
			p.mu.Lock()
			if hub.media == nil {
				hub.media = map[string]struct{}{}
			}
			hub.media[f.ID] = struct{}{}
			p.mu.Unlock()
		}
		if prog.frame(f) == nil {
			return
		}
	}
	if f.Method != "" && f.ID != "" {
		hub.frame(extproto.Frame{ID: f.ID, Error: extproto.Errorf(extproto.ErrNotRunning, "the extension is %s", state)})
	}
}

// fromProgram handles one frame the program wrote.
func (p *extProc) fromProgram(prog *lineWriter, f extproto.Frame) {
	if f.Method == "" && strings.HasPrefix(f.ID, "$") {
		p.mu.Lock()
		ch := p.own[f.ID]
		delete(p.own, f.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- f
		}
		return
	}
	if strings.HasPrefix(f.Method, "connector.secrets.") {
		res, err := p.secrets(f.Method, f.Params)
		out := extproto.Frame{ID: f.ID}
		if err != nil {
			out.Error = extproto.Errorf(extproto.ErrInternal, "secrets: %v", err)
		} else {
			out.Result, _ = json.Marshal(res)
		}
		prog.frame(out)
		return
	}
	req := f.Method != "" && f.ID != ""
	p.mu.Lock()
	hub := p.hub
	if hub != nil && req {
		p.inflight[f.ID] = struct{}{}
	}
	p.mu.Unlock()
	if hub == nil {
		if req {
			prog.frame(extproto.Frame{ID: f.ID, Error: extproto.Errorf(extproto.ErrHubUnavailable, "duomu is not reachable right now")})
		}
		return
	}
	if hub.send == nil {
		p.writeToHub(hub, prog, f, req)
		return
	}
	select {
	case <-hub.stop:
		p.failHubReq(hub, prog, f.ID, req)
	case hub.send <- extHubSend{prog: prog, f: f, req: req}:
	default:
		log.Printf("ext %s: hub send queue full (%d), dropping frame method=%q id=%q", p.id, cap(hub.send), f.Method, f.ID)
		p.failHubReq(hub, prog, f.ID, req)
	}
}

func (p *extProc) drainHubSend(hub *lineWriter) {
	for {
		select {
		case <-hub.stop:
			return
		default:
		}
		select {
		case <-hub.stop:
			return
		case item := <-hub.send:
			p.mu.Lock()
			attached := p.hub == hub
			p.mu.Unlock()
			if !attached {
				p.failHubReq(hub, item.prog, item.f.ID, item.req)
				continue
			}
			p.writeToHub(hub, item.prog, item.f, item.req)
		}
	}
}

func (p *extProc) writeToHub(hub, prog *lineWriter, f extproto.Frame, req bool) {
	p.mu.Lock()
	_, media := hub.media[f.ID]
	if f.Method == "" {
		delete(hub.media, f.ID)
	}
	p.mu.Unlock()
	if hub.gzip && !media {
		f = f.Compressed()
	}
	if hub.frame(f) == nil {
		return
	}
	p.failHubReq(hub, prog, f.ID, req)
}

func (p *extProc) failHubReq(hub, prog *lineWriter, id string, req bool) {
	if !req {
		return
	}
	p.mu.Lock()
	still := false
	if p.hub == hub {
		_, still = p.inflight[id]
		delete(p.inflight, id)
	}
	p.mu.Unlock()
	if still {
		prog.frame(extproto.Frame{ID: id, Error: extproto.Errorf(extproto.ErrHubUnavailable, "duomu is not reachable right now")})
	}
}

// call asks the program itself (initialize, ping), with "$" ids.
func (p *extProc) call(ctx context.Context, prog *lineWriter, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	p.mu.Lock()
	p.next++
	id := "$" + strconv.Itoa(p.next)
	ch := make(chan extproto.Frame, 1)
	p.own[id] = ch
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.own, id); p.mu.Unlock() }()
	if err := prog.frame(extproto.Frame{ID: id, Method: method, Params: raw}); err != nil {
		return err
	}
	select {
	case f := <-ch:
		if f.Error != nil {
			return f.Error
		}
		if out != nil {
			return json.Unmarshal(f.Result, out)
		}
		return nil
	case <-ctx.Done():
		return extproto.Errorf(extproto.ErrTimeout, "%s", method)
	}
}

func (p *extProc) shutdown() {
	p.stopOnce.Do(func() { close(p.quit) })
	<-p.done
}

// run keeps the program going until shutdown: install, start, handshake,
// ping; after an exit start it again with backoff, or pause auto-restart when
// repeated suspected OOM exits trip the circuit breaker.
func (p *extProc) run(ps *extProcs) {
	defer close(p.done)
	backoffFirst := p.backoffFirst
	if backoffFirst <= 0 {
		backoffFirst = extBackoffFirst
	}
	backoffMost := p.backoffMost
	if backoffMost <= 0 {
		backoffMost = extBackoffMost
	}
	recoveredAfter := p.recoveredAfter
	if recoveredAfter <= 0 {
		recoveredAfter = extRecovered
	}
	backoff := backoffFirst
	for {
		started := time.Now()
		snap, err := p.once()
		select {
		case <-p.quit:
			p.setState(extStopped, "", 0)
			return
		default:
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		tripped := false
		if snap != nil {
			if snap.SuspectedOOM {
				recent, trip := p.oomCircuit.record(time.Now())
				snap.OOMRecentCount = recent
				snap.CircuitTripped = trip
				tripped = trip
			}
			if _, saveErr := saveExtCrashSnapshot(p.home, snap); saveErr != nil {
				log.Printf("ext %s: save crash snapshot: %v", p.id, saveErr)
			}
			summary := formatExtCrashSummary(snap, p.oomCircuit.window)
			ref := &extCrashRef{
				At:             snap.Timestamp,
				Summary:        summary,
				Path:           snap.SnapshotPath,
				SuspectedOOM:   snap.SuspectedOOM,
				OOMReason:      snap.OOMReason,
				ErrorCategory:  snap.ErrorCategory,
				Signal:         snap.Signal,
				PeakRSSBytes:   snap.Memory.effectivePeakBytes(),
				CircuitTripped: snap.CircuitTripped,
			}
			if snap.ExitCode != nil {
				v := *snap.ExitCode
				ref.ExitCode = &v
			}
			p.mu.Lock()
			p.lastCrash = ref
			p.mu.Unlock()
			msg = formatExtCrashError(snap, p.oomCircuit.window)
			if snap.SnapshotPath != "" {
				p.appendLogLine(fmt.Sprintf("[duomu] crash snapshot: %s (%s)", snap.SnapshotPath, summary))
			}
		}
		log.Printf("ext %s: exited: %s", p.id, msg)
		if tripped {
			p.setStatePaused(msg)
			<-p.quit
			p.setState(extStopped, "", 0)
			return
		}
		if time.Since(started) >= recoveredAfter {
			backoff = backoffFirst
		}
		p.setState(extFailed, msg, 0)
		select {
		case <-p.quit:
			p.setState(extStopped, "", 0)
			return
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > backoffMost {
			backoff = backoffMost
		}
	}
}

type ringLines struct {
	mu   sync.Mutex
	max  int
	data []string
}

func (r *ringLines) add(line string) {
	if line == "" {
		return
	}
	r.mu.Lock()
	r.data = append(r.data, line)
	if len(r.data) > r.max {
		r.data = r.data[len(r.data)-r.max:]
	}
	r.mu.Unlock()
}

func (r *ringLines) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.data...)
}

type oomSigTracker struct {
	mu   sync.Mutex
	seen map[string]bool
	list []string
}

func (t *oomSigTracker) observe(line string) {
	if pat := matchOOMLogPattern(line); pat != "" {
		t.mu.Lock()
		ensureMap(&t.seen)
		if !t.seen[pat] {
			t.seen[pat] = true
			t.list = append(t.list, pat)
		}
		t.mu.Unlock()
	}
}

func (t *oomSigTracker) snapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.list...)
}

// extSampleGate coordinates process reaping with periodic OOM/RSS sampling so
// sampling never runs against a PID after cmd.Wait can reap it.
type extSampleGate struct {
	mu     sync.Mutex
	reaped bool
}

func (g *extSampleGate) markReaped() {
	g.mu.Lock()
	g.reaped = true
	g.mu.Unlock()
}

func (g *extSampleGate) runIfAlive(exited <-chan struct{}, fn func()) bool {
	select {
	case <-exited:
		return false
	default:
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reaped {
		return false
	}
	fn()
	return true
}

func errOrQuit(err error) error {
	if err == nil {
		return errors.New("it quit")
	}
	return err
}

func (p *extProc) once() (*extCrashSnapshot, error) {
	m := p.hdr.Manifest
	p.setState(extInstalling, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-p.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := ensureInstalled(ctx, p.home, m); err != nil {
		return nil, fmt.Errorf("install: %v", err)
	}
	dirs, miss := findRequires(m)
	if len(miss) > 0 {
		return nil, fmt.Errorf("this computer has no %s", strings.Join(miss, ", "))
	}
	bin, args, dir, err := extCommand(p.home, m)
	if err != nil {
		return nil, err
	}
	data := filepath.Join(extDir(p.home, m.ID), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	isoCfg := resolveExtIsolation(m, p.hdr.MemoryLimitMB)
	env := extEnv(m, dir, data, p.hdr.Proxy, dirs)
	env, goMemLimit := extApplyMemLimitEnv(env, isoCfg.MemLimitMB)

	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = extSysProcAttr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	p.setState(extStarting, "", 0)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start: %v", err)
	}
	startedAt := time.Now()
	pid := cmd.Process.Pid
	procID := captureExtProcIdentity(pid)
	var sampleGate extSampleGate
	defer func() {
		sampleGate.mu.Lock()
		sampleGate.reaped = true
		procID.close()
		sampleGate.mu.Unlock()
	}()

	isoInfo := extIsolationInfo{
		ProcessGroup: pid,
		MemLimitMB:   isoCfg.MemLimitMB,
		GoMemLimit:   goMemLimit,
	}
	if isoCfg.OOMScoreAdjEnabled {
		score := isoCfg.OOMScoreAdj
		isoInfo.OOMScoreAdj = &score
		applied, note := applyExtOOMScoreAdjWithIdentity(procID, score)
		isoInfo.OOMApplied = applied > 0
		isoInfo.OOMAdjustedPIDs = applied
		isoInfo.OOMNote = note
	} else {
		isoInfo.OOMNote = "disabled"
	}

	cgEventsPath := extCgroupMemEventsPath(pid)
	cgBefore, cgOK := readCgroupOOMKillsFile(cgEventsPath)

	var memMu sync.Mutex
	var memObs extMemObservation
	if cgOK {
		memObs.CgroupOOMKillsBefore = cgBefore
	}
	var (
		exitErr error
		exited  = make(chan struct{})
	)
	sampleAndTag := func(reapplyOOM bool) {
		var (
			applied int
			note    string
			rss     uint64
			nproc   int
		)
		if !sampleGate.runIfAlive(exited, func() {
			if reapplyOOM && isoCfg.OOMScoreAdjEnabled {
				applied, note = applyExtOOMScoreAdjWithIdentity(procID, isoCfg.OOMScoreAdj)
			}
			rss, nproc = observeExtMemoryWithIdentity(procID)
		}) {
			return
		}

		if reapplyOOM && isoCfg.OOMScoreAdjEnabled {
			p.mu.Lock()
			if applied > 0 {
				p.isolation.OOMApplied = true
				p.isolation.OOMAdjustedPIDs = applied
				p.isolation.OOMNote = ""
			} else if note != "" && !p.isolation.OOMApplied {
				p.isolation.OOMNote = note
			}
			p.mu.Unlock()
		}
		if rss == 0 && nproc == 0 {
			return
		}
		nowStr := time.Now().UTC().Format(time.RFC3339Nano)
		memMu.Lock()
		memObs.LastRSSBytes = rss
		if rss > memObs.PeakRSSBytes {
			memObs.PeakRSSBytes = rss
		}
		memObs.ObservedAt = nowStr
		memObs.ProcessCount = nproc
		peak := memObs.PeakRSSBytes
		memMu.Unlock()
		p.mu.Lock()
		p.lastRSSBytes = rss
		p.peakRSSBytes = peak
		p.mu.Unlock()
	}
	sampleAndTag(false)

	prog := &lineWriter{w: stdin}
	p.mu.Lock()
	p.prog = prog
	p.isolation = isoInfo
	p.mu.Unlock()

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	var (
		stderrLines   atomic.Int64
		stdoutNonJSON atomic.Int64
		oomSigs       oomSigTracker
		stdoutErrMu   sync.Mutex
		stdoutErr     error
		stdoutFailed  = make(chan struct{})
	)
	runStdout := &ringLines{max: extStdoutTailLines}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); p.readStderrInto(stderr, &stderrLines, &oomSigs) }()
	go func() {
		defer readers.Done()
		sc := bufio.NewScanner(stdout)
		maxFrame := p.stdoutMaxFrame
		if maxFrame <= 0 {
			maxFrame = extproto.MaxFrame
		}
		sc.Buffer(make([]byte, 0, min(64<<10, maxFrame)), maxFrame)
		for sc.Scan() {
			rawBytes := sc.Bytes()
			var f extproto.Frame
			if json.Unmarshal(rawBytes, &f) == nil {
				if sum := summarizeExtFrame(f); sum != "" {
					runStdout.add(sum)
				}
				p.fromProgram(prog, f)
			} else if len(bytes.TrimSpace(rawBytes)) > 0 {
				n := stdoutNonJSON.Add(1)
				line := string(rawBytes)
				oomSigs.observe(line)
				if n <= extNonJSONLogLimit {
					log.Printf("ext %s: non-json stdout (#%d): %s", p.id, n, clip(strings.TrimSpace(line), 256))
				}
			}
		}
		if err := sc.Err(); err != nil {
			log.Printf("ext %s: stdout read error: %v", p.id, err)
			p.appendLogLine(fmt.Sprintf("[duomu] stdout read error: %v", err))
			stdoutErrMu.Lock()
			stdoutErr = err
			stdoutErrMu.Unlock()
			close(stdoutFailed)
			cancelRun()
		}
	}()
	go func() {
		readers.Wait()
		sampleGate.markReaped()
		exitErr = cmd.Wait()
		close(exited)
	}()
	defer func() {
		p.mu.Lock()
		p.prog = nil
		p.lastRSSBytes = 0
		p.peakRSSBytes = 0
		clear(p.inflight)
		p.mu.Unlock()
	}()

	buildCrashSnapshot := func(finalErr error, stopReason string) *extCrashSnapshot {
		memMu.Lock()
		obs := memObs
		memMu.Unlock()
		if maxRSS := rusageMaxRSSBytes(cmd.ProcessState); maxRSS > 0 {
			obs.MaxRSSBytes = maxRSS
			if maxRSS > obs.PeakRSSBytes {
				obs.PeakRSSBytes = maxRSS
			}
		}
		if cgOK {
			if cgAfter, ok := readCgroupOOMKillsFile(cgEventsPath); ok {
				obs.CgroupOOMKillsAfter = cgAfter
				if cgAfter >= cgBefore {
					obs.CgroupOOMKillsDelta = cgAfter - cgBefore
				}
			}
		}
		obs.HostMemUsedBytes, obs.HostMemTotalBytes = readHostMemSummary()

		matchedSigs := oomSigs.snapshot()
		diag := classifyExtExit(finalErr, stopReason, obs, isoCfg.MemLimitMB, matchedSigs)

		p.mu.Lock()
		isoSnap := p.isolation
		p.mu.Unlock()

		now := time.Now()
		return &extCrashSnapshot{
			Timestamp:           now.UTC().Format(time.RFC3339Nano),
			ExtensionID:         m.ID,
			ExtensionVersion:    m.Version,
			HostOS:              runtime.GOOS,
			HostArch:            runtime.GOARCH,
			PID:                 pid,
			StartedAt:           startedAt.UTC().Format(time.RFC3339Nano),
			UptimeSeconds:       now.Sub(startedAt).Seconds(),
			ExitCode:            diag.ExitCode,
			Signal:              diag.Signal,
			SignalNum:           diag.SignalNum,
			ErrorCategory:       diag.ErrorCategory,
			StopReason:          stopReason,
			SuspectedOOM:        diag.SuspectedOOM,
			OOMReason:           diag.OOMReason,
			OOMSignature:        diag.OOMSignature,
			OOMEvidence:         diag.Evidence,
			Isolation:           isoSnap,
			Memory:              obs,
			StderrLineCount:     int(stderrLines.Load()),
			StderrOOMSignatures: matchedSigs,
			StdoutFrameSummary:  runStdout.snapshot(),
			StdoutNonJSONCount:  int(stdoutNonJSON.Load()),
		}
	}

	abortStdoutErr := func() (*extCrashSnapshot, error) {
		stopProcess(cmd, stdin, exited)
		select {
		case <-p.quit:
			return nil, nil
		default:
		}
		stdoutErrMu.Lock()
		readErr := fmt.Errorf("stdout read: %w", stdoutErr)
		stdoutErrMu.Unlock()
		return buildCrashSnapshot(readErr, "stdout_error"), readErr
	}

	ictx, icancel := context.WithTimeout(runCtx, extInitWait)
	go func() {
		select {
		case <-exited:
			icancel()
		case <-ictx.Done():
		}
	}()
	var init extproto.InitializeResult
	err = p.call(ictx, prog, extproto.MInitialize, extproto.InitializeParams{
		Protocol:  extproto.Protocol,
		Host:      extproto.HostInfo{Name: "duomu", Version: p.hdr.HostVersion, Capabilities: p.hdr.HostCapabilities},
		Extension: extproto.ExtensionInfo{ID: m.ID, Version: m.Version, Dir: dir, DataDir: data},
		Config:    p.hdr.Config,
	}, &init)
	icancel()
	if err != nil {
		select {
		case <-p.quit:
			stopProcess(cmd, stdin, exited)
			return nil, nil
		case <-stdoutFailed:
			return abortStdoutErr()
		case <-exited:
			return buildCrashSnapshot(exitErr, ""), errOrQuit(exitErr)
		default:
		}
		stopProcess(cmd, stdin, exited)
		select {
		case <-p.quit:
			return nil, nil
		default:
		}
		initErr := fmt.Errorf("initialize: %w", err)
		return buildCrashSnapshot(initErr, "init_failed"), initErr
	}
	p.setRunning(pid, init.Capabilities)
	misses := 0
	tick := time.NewTicker(extPingEvery)
	defer tick.Stop()
	memEvery := p.memSampleEvery
	if memEvery <= 0 {
		memEvery = extMemSampleEvery
	}
	memTick := time.NewTicker(memEvery)
	defer memTick.Stop()
	for {
		select {
		case <-exited:
			select {
			case <-p.quit:
				return nil, nil
			default:
			}
			return buildCrashSnapshot(exitErr, ""), errOrQuit(exitErr)
		case <-stdoutFailed:
			return abortStdoutErr()
		case <-p.quit:
			stopProcess(cmd, stdin, exited)
			return nil, nil
		case <-memTick.C:
			sampleAndTag(true)
		case <-tick.C:
			pctx, pcancel := context.WithTimeout(runCtx, extPingWait)
			err := p.call(pctx, prog, extproto.MPing, struct{}{}, nil)
			pcancel()
			if err == nil {
				misses = 0
				continue
			}
			select {
			case <-stdoutFailed:
				return abortStdoutErr()
			default:
			}
			if misses++; misses >= extPingMisses {
				select {
				case <-exited:
					select {
					case <-p.quit:
						return nil, nil
					default:
					}
					return buildCrashSnapshot(exitErr, ""), errOrQuit(exitErr)
				default:
				}
				stopProcess(cmd, stdin, exited)
				select {
				case <-p.quit:
					return nil, nil
				default:
				}
				pingErr := fmt.Errorf("no answer to %d pings", misses)
				return buildCrashSnapshot(pingErr, "ping_timeout"), pingErr
			}
		}
	}
}

// stopProcess: close stdin, then SIGTERM, then SIGKILL the process group.
func stopProcess(cmd *exec.Cmd, stdin io.Closer, exited <-chan struct{}) {
	stdin.Close()
	select {
	case <-exited:
		return
	case <-time.After(extStopGrace):
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-exited:
		return
	case <-time.After(extStopGrace):
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	<-exited
}

func (p *extProc) readStderr(r io.Reader) {
	p.readStderrInto(r, nil, nil)
}

func (p *extProc) readStderrInto(r io.Reader, lineCount *atomic.Int64, oomSigs *oomSigTracker) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		line := clip(sc.Text(), 4096)
		if lineCount != nil {
			lineCount.Add(1)
		}
		if oomSigs != nil {
			oomSigs.observe(line)
		}
		log.Printf("ext %s: %s", p.id, line)
		p.mu.Lock()
		p.logs = append(p.logs, line)
		if n := len(p.logs); n > extLogLines {
			p.logs = p.logs[n-extLogLines:]
		}
		push := p.hub != nil && !p.logsSent
		p.logsSent = p.logsSent || push
		p.mu.Unlock()
		if push {
			time.AfterFunc(extLogPush, p.pushLogs)
		}
	}
}

// pushLogs sends the hub the lines that came since: the state carries them,
// and only a change of state used to go out, so 接入 showed the lines from
// the last start or stop. At most once per extLogPush.
func (p *extProc) pushLogs() {
	p.mu.Lock()
	p.logsSent = false
	hub := p.hub
	p.mu.Unlock()
	p.sendState(hub)
}

// extCommand is how to start m on this computer.
func extCommand(home string, m *ExtManifest) (bin string, args []string, dir string, err error) {
	if m.Runtime.Builtin != "" {
		exe, err := os.Executable()
		if err != nil {
			return "", nil, "", err
		}
		dir = filepath.Join(extDir(home, m.ID), "data")
		return exe, append([]string{"ext-" + m.Runtime.Builtin}, m.Runtime.Args...), dir, nil
	}
	rel, err := m.command(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", nil, "", err
	}
	dir = extPackageDir(home, m)
	return filepath.Join(dir, filepath.FromSlash(rel)), m.Runtime.Args, dir, nil
}

// extEnvKeep is what an extension inherits (§7): never Duomu's token or herdr.
var extEnvKeep = []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TZ", "TMPDIR",
	"http_proxy", "https_proxy", "no_proxy", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// extEnv: proxy is its own proxy, which replaces this computer's ("" keeps them).
func extEnv(m *ExtManifest, dir, data, proxy string, pathDirs []string) []string {
	var env []string
	keep := extEnvKeep
	// For development: DUOMU_EXT_PASS_ENV / COLLIE_EXT_PASS_ENV names more variables to pass on
	// (DUOMU_LARKX_FAKE=1 / COLLIE_LARKX_FAKE=1 runs larkx without an account).
	keep = append(keep, strings.Fields(strings.ReplaceAll(duomuEnv("EXT_PASS_ENV"), ",", " "))...)
	for _, k := range keep {
		if proxy != "" && extProxyVar(k) {
			continue
		}
		v, ok := os.LookupEnv(k)
		if k == "PATH" && len(pathDirs) > 0 {
			v, ok = strings.Join(append(pathDirs, v), string(os.PathListSeparator)), true
		}
		if ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, extProxyEnv(proxy)...)
	return append(env,
		"DUOMU_EXTENSION_ID="+m.ID, "DUOMU_EXTENSION_DIR="+dir, "DUOMU_EXTENSION_DATA="+data,
		"COLLIE_EXTENSION_ID="+m.ID, "COLLIE_EXTENSION_DIR="+dir, "COLLIE_EXTENSION_DATA="+data,
	)
}

// secrets answers connector.secrets.* from secrets.json on this computer.
func (p *extProc) secrets(method string, raw json.RawMessage) (any, error) {
	var in extproto.Secrets
	json.Unmarshal(raw, &in)
	name := in.Contribution
	if name == "" {
		name = p.hdr.Manifest.Contributes.Connector.ID
	}
	file := filepath.Join(extDir(p.home, p.id), "secrets.json")
	all := map[string]string{}
	if b, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(b, &all); err != nil {
			return nil, fmt.Errorf("secrets.json is damaged")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	switch method {
	case extproto.MSecretsLoad:
		return extproto.Secrets{Data: all[name]}, nil
	case extproto.MSecretsSave:
		all[name] = in.Data
	case extproto.MSecretsDelete:
		delete(all, name)
	default:
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
	}
	return struct{}{}, writePrivate(file, all)
}

// writePrivate writes v as JSON, 0600, replacing the file in one step.
func writePrivate(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// localExtConn is the hub's own computer: the process side on a pipe.
func localExtConn(home string) net.Conn {
	a, b := net.Pipe()
	go localExtProcs.serve(a, home)
	return b
}
