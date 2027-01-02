package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// TestHARestartChildHelper is an isolated child Hub process invoked by the
// two-process E2E tests below. It runs a real Server, real extHost (with
// inbox_read.go appRead), real haManager, real haLeaseGate, and REAL
// syscall.Exec re-exec on HA database swaps!
func TestHARestartChildHelper(t *testing.T) {
	dir := os.Getenv("DUOMU_E2E_DIR")
	if dir == "" {
		t.Skip("helper process only")
	}
	role := os.Getenv("DUOMU_E2E_ROLE")
	bindAddr := os.Getenv("DUOMU_E2E_BIND")
	selfURL := os.Getenv("DUOMU_E2E_SELF")
	primaryURL := os.Getenv("DUOMU_E2E_PRIMARY")
	if !filepath.IsAbs(dir) || (role != "p" && role != "s") || !strings.HasPrefix(bindAddr, "127.0.0.1:") {
		t.Fatalf("invalid child env: dir=%q role=%q bind=%q", dir, role, bindAddr)
	}

	lock, err := lockHubProcess(dir, hubProcessLockWait)
	if err != nil {
		t.Fatalf("lockHubProcess: %v", err)
	}
	defer lock.Close()

	opts := HAOptions{
		PeerToken:         "e2e-peer-token",
		Standby:           role == "s",
		AdvertiseURL:      selfURL,
		AllowInsecureHTTP: true,
	}
	if opts.Standby {
		opts.PrimaryURL = primaryURL
		removeStandbyLeftovers(dir)
	} else {
		removeSwitchLeftovers(dir, false)
	}

	s := &Server{
		herdr:      newHAHerdr(t, "hub-"+role),
		home:       dir,
		dataDir:    dir,
		token:      "e2e-master-token",
		publicURLs: []string{selfURL},
	}
	pinnedDBInfo, handoverDBErr := verifyAndPinHandoverInstalledDB(dir)
	var sp *Super
	if handoverDBErr != nil {
		sp, err = newSuperFencedMemory(s, dir)
	} else {
		sp, err = openTestSuper(t, s, dir)
		if err == nil && pinnedDBInfo != nil {
			if afterFI, statErr := os.Lstat(filepath.Join(dir, "herd.db")); statErr != nil || !afterFI.Mode().IsRegular() || !os.SameFile(pinnedDBInfo, afterFI) {
				_ = sp.db.Close()
				sp.releaseHubLiveLock()
				handoverDBErr = fmt.Errorf("installed database file changed during open (inode mismatch)")
				pinnedDBInfo = nil
				sp, err = newSuperFencedMemory(s, dir)
			}
		}
	}
	if err != nil {
		t.Fatalf("openTestSuper: %v", err)
	}
	s.setSuper(sp)
	ext, extWarns, extErr := newExtHostChecked(s, sp, dir)
	s.ext = ext
	if sp.wb != nil {
		sp.wb.ext = ext
	}
	s.auths = newAuth(sp.db, s.token)
	m := newHAManager(s, sp.db, dir, opts)
	if pinnedDBInfo != nil {
		m.setVerifiedInstalledDBInfo(pinnedDBInfo)
	}
	if handoverDBErr != nil {
		m.setBootLoadError(handoverDBErr)
	} else if extErr != nil {
		m.setBootLoadError(extErr)
	}
	if len(extWarns) > 0 {
		m.setLoadWarnings(extWarns)
	}
	s.ha = m

	var ln net.Listener
	listenDeadline := time.Now().Add(3 * time.Second)
	for {
		ln, err = net.Listen("tcp", bindAddr)
		if err == nil || time.Now().After(listenDeadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("listen %s: %v", bindAddr, err)
	}

	// Real in-place syscall.Exec: releases the socket + process lock and
	// replaces the current OS process image with the exact same child binary,
	// terminating every goroutine, timer, cache, and extHost map.
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	var srvHTTP *http.Server
	var reexecing atomic.Bool
	s.haReexec = func(reason string) {
		reexecing.Store(true)
		_ = ln.Close()
		if srvHTTP != nil {
			_ = srvHTTP.Close()
		}
		_ = lock.Close()
		_ = sp.db.Close()
		// Optional test hook: pause or tamper herd.db right between install+receipt
		// persistence and syscall.Exec (consumed once so later restarts stay clean).
		tamperPath := filepath.Join(dir, "e2e_tamper.json")
		if raw, err := os.ReadFile(tamperPath); err == nil {
			_ = os.Remove(tamperPath)
			var spec struct {
				Mode         string `json:"mode"`
				SourceDB     string `json:"source_db,omitempty"`
				SignalFile   string `json:"signal_file,omitempty"`
				ContinueFile string `json:"continue_file,omitempty"`
			}
			if json.Unmarshal(raw, &spec) == nil {
				if spec.Mode == "pause" {
					if spec.SignalFile != "" {
						_ = os.WriteFile(spec.SignalFile, []byte("paused"), 0o600)
					}
					for spec.ContinueFile != "" {
						if _, err := os.Stat(spec.ContinueFile); err == nil {
							break
						}
						time.Sleep(20 * time.Millisecond)
					}
				} else {
					dbPath := filepath.Join(dir, "herd.db")
					_ = os.Remove(dbPath + "-wal")
					_ = os.Remove(dbPath + "-shm")
					switch spec.Mode {
					case "missing":
						_ = os.Remove(dbPath)
					case "zero_bytes":
						_ = os.WriteFile(dbPath, nil, 0o600)
					case "different_valid_db", "older_copy":
						if b, rerr := os.ReadFile(spec.SourceDB); rerr == nil {
							_ = os.WriteFile(dbPath, b, 0o600)
						}
					case "in_place_row_deleted":
						// Delete ONLY the marker row in-place while leaving
						// kv['ha_installed_seal_v1'] completely intact!
						if tdb, oerr := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"); oerr == nil {
							_, _ = tdb.Exec(`DELETE FROM ext_convs WHERE id = 'mock:marker-conv'`)
							_, _ = walCheckpointCtx(context.Background(), tdb, "TRUNCATE")
							_ = tdb.Close()
							_ = os.Remove(dbPath + "-wal")
							_ = os.Remove(dbPath + "-shm")
						}
					}
				}
			}
		}
		// Increment exec counter in env so parent tests can verify a real
		// syscall.Exec happened (same PID, incremented exec generation!).
		gen, _ := strconv.Atoi(os.Getenv("DUOMU_E2E_EXEC_GEN"))
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "DUOMU_E2E_EXEC_GEN=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env, fmt.Sprintf("DUOMU_E2E_EXEC_GEN=%d", gen+1))
		if err := syscall.Exec(exe, os.Args, env); err != nil {
			fmt.Fprintf(os.Stderr, "syscall.Exec failed (%s): %v\n", reason, err)
			os.Exit(99)
		}
	}

	mux := http.NewServeMux()
	s.haRoutes(mux)

	// Test control & state endpoints (protected by haLeaseGate on writes).
	mux.HandleFunc("GET /e2e/state", func(w http.ResponseWriter, r *http.Request) {
		st := m.Status()
		gen, _ := strconv.Atoi(os.Getenv("DUOMU_E2E_EXEC_GEN"))
		prevDBs, _ := filepath.Glob(filepath.Join(dir, haPrevDBDir, "herd-*.db"))
		m.mu.RLock()
		var pendAction, pendStage string
		var pendEpoch uint64
		if m.cfg.Pending != nil {
			pendAction = m.cfg.Pending.Action
			pendStage = m.cfg.Pending.Stage
			pendEpoch = m.cfg.Pending.Epoch
		}
		m.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"writer":          m.AcceptsBusinessWrites(),
			"role":            m.Role(),
			"epoch":           st.Lease.Epoch,
			"pid":             os.Getpid(),
			"exec_gen":        gen,
			"switch":          st.Failover.State,
			"actions":         st.Failover.Actions,
			"error":           st.Failover.Error,
			"boot_load_error": st.BootLoadError,
			"last_op":         st.LastOp,
			"prev_dbs":        len(prevDBs),
			"pending_action":  pendAction,
			"pending_stage":   pendStage,
			"pending_epoch":   pendEpoch,
		})
	})

	mux.HandleFunc("POST /api/ha/e2e-sync", func(w http.ResponseWriter, r *http.Request) {
		if opts.Standby {
			if !m.standbyPullOnce(r.Context(), opts.PrimaryURL) {
				http.Error(w, "sync failed", http.StatusInternalServerError)
				return
			}
		} else {
			m.pollActiveStandbyOnce(r.Context())
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// Seed/update a conversation with read marks & confirmations in BOTH
	// extHost memory and herd.db (same path as normal inbox ingestion).
	mux.HandleFunc("POST /e2e/conv", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Chat     string `json:"chat"`
			Preview  string `json:"preview"`
			LastAt   int64  `json:"last_at"`
			ReadBase int    `json:"read_base"`
			Unread   int    `json:"unread"`
			Confirms int    `json:"confirms"`
		}
		if !decode(w, r, &body) {
			return
		}
		c := &InboxConv{
			ID:        "mock:" + body.Chat,
			Chat:      body.Chat,
			Ext:       "mock",
			Name:      body.Chat,
			Preview:   body.Preview,
			LastAt:    time.Unix(body.LastAt, 0).UTC(),
			ReadBase:  body.ReadBase,
			AppUnread: body.Unread,
		}
		for i := 0; i < body.Confirms; i++ {
			c.ConfirmStates = append(c.ConfirmStates, ownerConfirmState{
				ID:    fmt.Sprintf("%s-cf-%03d", body.Chat, i),
				State: "succeeded",
				At:    time.Unix(body.LastAt, 0).UTC(),
			})
		}
		st := s.ext.store
		st.mu.Lock()
		st.convs[c.ID] = c
		st.putConvLocked(c)
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": c.ID})
	})

	// Exercise the EXACT incident bug path: inbox_read.go appRead -> ext_store.go putConvLocked!
	mux.HandleFunc("POST /e2e/app-read", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Counts map[string]int `json:"counts"`
		}
		if !decode(w, r, &body) {
			return
		}
		reads := make(map[string]extproto.ChatRead, len(body.Counts))
		for chat, n := range body.Counts {
			reads[chat] = extproto.ChatRead{Unread: n}
		}
		s.ext.store.appRead("mock", reads)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// Read conversations directly from herd.db AND from in-memory extHost so the
	// test verifies BOTH disk and memory match after every switch!
	mux.HandleFunc("GET /e2e/timings", func(w http.ResponseWriter, r *http.Request) {
		st := m.Status()
		writeJSON(w, http.StatusOK, map[string]any{"timings": st.SwitchTimings, "role": st.Role, "writer": m.AcceptsBusinessWrites()})
	})
	mux.HandleFunc("POST /e2e/seed-live-size", func(w http.ResponseWriter, r *http.Request) {
		// Populate 1093 synthetic conversations (62 confirmations) + synthetic
		// blob rows in kv to reach ~320 MB DB size for write-stop benchmarking.
		db := s.currentSuper().db
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		st := s.ext.store
		st.mu.Lock()
		for i := 0; i < 1093; i++ {
			chat := fmt.Sprintf("bench-conv-%04d", i)
			c := &InboxConv{
				ID:        "mock:" + chat,
				Chat:      chat,
				Ext:       "mock",
				Name:      chat,
				Preview:   fmt.Sprintf("synthetic-preview-%04d", i),
				LastAt:    time.Unix(1700000000+int64(i), 0).UTC(),
				ReadBase:  2,
				AppUnread: 1,
			}
			if i == 0 {
				for j := 0; j < 62; j++ {
					c.ConfirmStates = append(c.ConfirmStates, ownerConfirmState{
						ID:    fmt.Sprintf("bench-cf-%03d", j),
						State: "succeeded",
						At:    time.Unix(1700000000+int64(j), 0).UTC(),
					})
				}
			}
			raw, _ := json.Marshal(c)
			if _, err := tx.ExecContext(r.Context(), `INSERT OR REPLACE INTO ext_convs(id, ext, last_at, data) VALUES(?,?,?,?)`, c.ID, c.Ext, c.LastAt.Unix(), string(raw)); err != nil {
				st.mu.Unlock()
				_ = tx.Rollback()
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			st.convs[c.ID] = c
		}
		st.mu.Unlock()
		// Add ~320 MB of incompressible-ish synthetic padding in kv so the DB
		// matches live 320-330 MB size (320 x 1 MB rows).
		chunk := make([]byte, 1<<20)
		for i := range chunk {
			chunk[i] = byte((i*31 + 17) % 251)
		}
		for i := 0; i < 320; i++ {
			chunk[0] = byte(i)
			chunk[1] = byte(i >> 8)
			if _, err := tx.ExecContext(r.Context(), `INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, fmt.Sprintf("bench_pad_%04d", i), chunk); err != nil {
				_ = tx.Rollback()
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if err := tx.Commit(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = walCheckpointCtx(r.Context(), db, "TRUNCATE")
		fi, _ := os.Stat(filepath.Join(dir, "herd.db"))
		sz := int64(0)
		if fi != nil {
			sz = fi.Size()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "db_bytes": sz})
	})

	mux.HandleFunc("GET /e2e/convs", func(w http.ResponseWriter, r *http.Request) {
		disk := map[string]InboxConv{}
		rows, err := s.currentSuper().db.QueryContext(r.Context(), "SELECT id, data FROM ext_convs WHERE ext='mock' ORDER BY id")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id, raw string
			var c InboxConv
			if err := rows.Scan(&id, &raw); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if err := json.Unmarshal([]byte(raw), &c); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			disk[id] = c
		}
		mem := map[string]InboxConv{}
		s.ext.store.mu.Lock()
		for id, c := range s.ext.store.convs {
			if c.Ext == "mock" {
				mem[id] = *c
			}
		}
		s.ext.store.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"disk": disk, "mem": mem})
	})

	// Start HA boot reconciliation & failback resume in background just like main.go serve()!
	go func() {
		if !opts.Standby {
			_ = m.resumeInstalledFailback(context.Background())
			m.settleUncertainPromoteOnce(context.Background())
		}
		_ = m.ArbitrateLeaseOnce(context.Background())
		if !opts.Standby {
			m.resumeDrill(context.Background())
		}
	}()

	srvHTTP = &http.Server{Handler: s.haLeaseGate(mux)}
	_ = srvHTTP.Serve(ln)
	if reexecing.Load() {
		// Wait for s.haReexec goroutine to finish syscall.Exec instead of
		// letting go test exit the process early with PASS.
		select {}
	}
}

// ---------------------------------------------------------------- two-process test rig

type e2eFault struct {
	stage  string // "drill" | "failback" | ""
	role   string // "p" | "s"
	phase  string // "request" | "reply"
	path   string // e.g. "/api/ha/promote", "/api/ha/install", "/api/ha/demote"
	action string // "drop" | "late" | "partition" | "kill-p" | "kill-s"
	delay  time.Duration
	restartAfterKill bool
}

type e2eTwoProcRig struct {
	t      *testing.T
	root   string
	ports  map[string]int
	relays map[string]*httptest.Server
	procs  map[string]*exec.Cmd

	mu             sync.Mutex
	armed          bool
	fired          bool
	fault          *e2eFault
	relayHook      func(role, phase, path string) bool
	partitionUntil time.Time
	cutID          int
	heldReq        *heldRelayReq
	dualWrites     int
	stopMonitor    chan struct{}
	monitorWG      sync.WaitGroup
}

type heldRelayReq struct {
	role    string
	method  string
	path    string
	body    []byte
	headers http.Header
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("freeLocalPort: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func newE2ETwoProcRig(t *testing.T) *e2eTwoProcRig {
	t.Helper()
	rig := &e2eTwoProcRig{
		t:           t,
		root:        t.TempDir(),
		ports:       map[string]int{"p": freeLocalPort(t), "s": freeLocalPort(t)},
		relays:      map[string]*httptest.Server{},
		procs:       map[string]*exec.Cmd{},
		stopMonitor: make(chan struct{}),
	}
	for _, role := range []string{"p", "s"} {
		r := role
		rig.relays[r] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			rig.relayHandler(r, w, req)
		}))
	}
	t.Cleanup(func() {
		rig.close()
	})
	rig.spawn("p")
	rig.waitReady("p", 15*time.Second)
	rig.spawn("s")
	rig.waitReady("s", 15*time.Second)

	// Enable warm standby S on P.
	code, body := rig.call("p", http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "hub-s",
		"url":    rig.relays["s"].URL,
		"enable": true,
	})
	if code != http.StatusOK {
		t.Fatalf("enable warm standby: %d %v", code, body)
	}
	rig.syncPair()

	// Start continuous dual-writer monitor.
	rig.monitorWG.Add(1)
	go func() {
		defer rig.monitorWG.Done()
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-rig.stopMonitor:
				return
			case <-tk.C:
				ps, pok := rig.state("p")
				ss, sok := rig.state("s")
				if pok && sok && ps.Writer && ss.Writer {
					// Re-confirm P to rule out staggered transition sampling.
					if ps2, pok2 := rig.state("p"); pok2 && ps2.Writer {
						rig.mu.Lock()
						rig.dualWrites++
						rig.mu.Unlock()
					}
				}
			}
		}
	}()
	return rig
}

func (rig *e2eTwoProcRig) close() {
	select {
	case <-rig.stopMonitor:
	default:
		close(rig.stopMonitor)
	}
	rig.monitorWG.Wait()
	for _, role := range []string{"p", "s"} {
		rig.kill(role)
	}
	for _, srv := range rig.relays {
		srv.Close()
	}
}

func (rig *e2eTwoProcRig) spawn(role string) {
	dir := filepath.Join(rig.root, role)
	_ = os.MkdirAll(dir, 0o700)
	exe, err := os.Executable()
	if err != nil {
		rig.t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHARestartChildHelper$", "-test.timeout=3m")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+dir,
		"DUOMU_HOME="+dir,
		"GOMAXPROCS=2",
		"DUOMU_E2E_DIR="+dir,
		"DUOMU_E2E_ROLE="+role,
		fmt.Sprintf("DUOMU_E2E_BIND=127.0.0.1:%d", rig.ports[role]),
		"DUOMU_E2E_SELF="+rig.relays[role].URL,
		"DUOMU_E2E_PRIMARY="+rig.relays["p"].URL,
		"DUOMU_E2E_EXEC_GEN=0",
	)
	logFile, err := os.OpenFile(filepath.Join(rig.root, role+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		defer logFile.Close()
	}
	if err := cmd.Start(); err != nil {
		rig.t.Fatalf("spawn %s: %v", role, err)
	}
	rig.mu.Lock()
	rig.procs[role] = cmd
	rig.mu.Unlock()
}

func (rig *e2eTwoProcRig) kill(role string) {
	rig.mu.Lock()
	cmd := rig.procs[role]
	delete(rig.procs, role)
	rig.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

type e2eNodeState struct {
	Writer        bool      `json:"writer"`
	Role          string    `json:"role"`
	Epoch         uint64    `json:"epoch"`
	PID           int       `json:"pid"`
	ExecGen       int       `json:"exec_gen"`
	Switch        string    `json:"switch"`
	Actions       []string  `json:"actions"`
	Error         string    `json:"error"`
	BootLoadError string    `json:"boot_load_error"`
	LastOp        *HALastOp `json:"last_op"`
	PrevDBs       int       `json:"prev_dbs"`
	PendingAction string    `json:"pending_action"`
	PendingStage  string    `json:"pending_stage"`
	PendingEpoch  uint64    `json:"pending_epoch"`
}

func (rig *e2eTwoProcRig) state(role string) (e2eNodeState, bool) {
	client := &http.Client{Timeout: 400 * time.Millisecond}
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/e2e/state", rig.ports[role]), nil)
	req.Header.Set("Authorization", "Bearer e2e-master-token")
	resp, err := client.Do(req)
	if err != nil {
		return e2eNodeState{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return e2eNodeState{}, false
	}
	var st e2eNodeState
	if json.NewDecoder(resp.Body).Decode(&st) != nil {
		return e2eNodeState{}, false
	}
	return st, true
}

func (rig *e2eTwoProcRig) waitReady(role string, timeout time.Duration) e2eNodeState {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, ok := rig.state(role); ok {
			return st
		}
		time.Sleep(25 * time.Millisecond)
	}
	logBytes, _ := os.ReadFile(filepath.Join(rig.root, role+".log"))
	rig.t.Fatalf("%s did not become ready within %s; log tail:\n%s", role, timeout, tailString(string(logBytes), 1200))
	return e2eNodeState{}
}

func (rig *e2eTwoProcRig) waitWriter(role string, timeout time.Duration) e2eNodeState {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, ok := rig.state(role); ok && st.Writer {
			return st
		}
		time.Sleep(30 * time.Millisecond)
	}
	st, _ := rig.state(role)
	rig.t.Fatalf("%s did not become writer within %s (last=%+v)", role, timeout, st)
	return st
}

// waitSwitchSettled waits until both hubs are reachable AND neither hub is in
// the middle of an active switch or post-exec failback resume goroutine.
func (rig *e2eTwoProcRig) waitSwitchSettled(timeout time.Duration) (e2eNodeState, e2eNodeState) {
	deadline := time.Now().Add(timeout)
	for {
		ps, pok := rig.state("p")
		ss, sok := rig.state("s")
		if pok && sok {
			busy := ps.Switch == "switching" || ss.Switch == "switching" ||
				(ps.Role == "fenced" && ps.PendingAction == "failback" && ps.PendingStage == "failback_installed" &&
					ps.LastOp != nil && ps.LastOp.State == "restarting")
			if !busy {
				return ps, ss
			}
		}
		if time.Now().After(deadline) {
			ps = rig.waitReady("p", 5*time.Second)
			ss = rig.waitReady("s", 5*time.Second)
			return ps, ss
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func tailString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[len(s)-maxLen:]
}

func (rig *e2eTwoProcRig) call(role, method, path string, body any) (int, map[string]any) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	client := &http.Client{Timeout: 35 * time.Second}
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", rig.ports[role], path), r)
	req.Header.Set("Authorization", "Bearer e2e-master-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, map[string]any{"net_err": err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (rig *e2eTwoProcRig) syncPair() {
	if code, body := rig.call("s", http.MethodPost, "/api/ha/e2e-sync", map[string]any{}); code != http.StatusOK {
		rig.t.Fatalf("standby sync: %d %v", code, body)
	}
	if code, body := rig.call("p", http.MethodPost, "/api/ha/e2e-sync", map[string]any{}); code != http.StatusOK {
		rig.t.Fatalf("primary poll: %d %v", code, body)
	}
}

func (rig *e2eTwoProcRig) putConv(role, chat, preview string, lastAt int64, readBase, unread, confirms int) {
	code, body := rig.call(role, http.MethodPost, "/e2e/conv", map[string]any{
		"chat":      chat,
		"preview":   preview,
		"last_at":   lastAt,
		"read_base": readBase,
		"unread":    unread,
		"confirms":  confirms,
	})
	if code != http.StatusOK {
		rig.t.Fatalf("putConv(%s, %s) = %d %v", role, chat, code, body)
	}
}

func (rig *e2eTwoProcRig) appRead(role string, counts map[string]int) {
	code, body := rig.call(role, http.MethodPost, "/e2e/app-read", map[string]any{"counts": counts})
	if code != http.StatusOK {
		rig.t.Fatalf("appRead(%s) = %d %v", role, code, body)
	}
}

func (rig *e2eTwoProcRig) getConvs(role string) (disk, mem map[string]InboxConv) {
	client := &http.Client{Timeout: 10 * time.Second}
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/e2e/convs", rig.ports[role]), nil)
	req.Header.Set("Authorization", "Bearer e2e-master-token")
	resp, err := client.Do(req)
	if err != nil {
		rig.t.Fatalf("getConvs(%s): %v", role, err)
	}
	defer resp.Body.Close()
	var out struct {
		Disk map[string]InboxConv `json:"disk"`
		Mem  map[string]InboxConv `json:"mem"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		rig.t.Fatalf("decode getConvs(%s): %v", role, err)
	}
	return out.Disk, out.Mem
}

func (rig *e2eTwoProcRig) triggerFailbackAndWait() e2eNodeState {
	code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
	if code != 0 && code != http.StatusOK {
		rig.t.Fatalf("failback failed: %d %v", code, body)
	}
	return rig.waitWriter("p", 20*time.Second)
}

func (rig *e2eTwoProcRig) relayHandler(role string, w http.ResponseWriter, req *http.Request) {
	rig.mu.Lock()
	partUntil := rig.partitionUntil
	cutGen := rig.cutID
	rig.mu.Unlock()
	if time.Now().Before(partUntil) {
		http.Error(w, "partitioned", http.StatusBadGateway)
		return
	}
	payload, _ := io.ReadAll(req.Body)
	if rig.maybeInject(role, "request", req.URL.Path, req.Method, req.URL.RequestURI(), payload, req.Header) {
		http.Error(w, "injected request fault", http.StatusBadGateway)
		return
	}
	rig.mu.Lock()
	if rig.cutID != cutGen {
		rig.mu.Unlock()
		http.Error(w, "partitioned", http.StatusBadGateway)
		return
	}
	rig.mu.Unlock()

	target := fmt.Sprintf("http://127.0.0.1:%d%s", rig.ports[role], req.URL.RequestURI())
	outReq, _ := http.NewRequestWithContext(req.Context(), req.Method, target, bytes.NewReader(payload))
	for k, vals := range req.Header {
		switch strings.ToLower(k) {
		case "host", "content-length", "transfer-encoding", "connection":
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(outReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)

	if rig.maybeInject(role, "reply", req.URL.Path, req.Method, req.URL.RequestURI(), payload, req.Header) {
		http.Error(w, "injected reply fault", http.StatusBadGateway)
		return
	}
	rig.mu.Lock()
	if rig.cutID != cutGen {
		rig.mu.Unlock()
		http.Error(w, "partitioned reply", http.StatusBadGateway)
		return
	}
	rig.mu.Unlock()

	for k, vals := range resp.Header {
		switch strings.ToLower(k) {
		case "content-length", "transfer-encoding", "connection":
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

func (rig *e2eTwoProcRig) maybeInject(role, phase, path, method, reqURI string, body []byte, hdr http.Header) bool {
	rig.mu.Lock()
	hook := rig.relayHook
	rig.mu.Unlock()
	if hook != nil && hook(role, phase, path) {
		return true
	}
	rig.mu.Lock()
	f := rig.fault
	if !rig.armed || rig.fired || f == nil || f.role != role || f.phase != phase || f.path != path {
		rig.mu.Unlock()
		return false
	}
	rig.fired = true
	action := f.action
	delay := f.delay
	restart := f.restartAfterKill
	if action == "late" {
		rig.heldReq = &heldRelayReq{
			role:    role,
			method:  method,
			path:    reqURI,
			body:    append([]byte(nil), body...),
			headers: hdr.Clone(),
		}
	} else if action == "partition" {
		rig.cutID++
		rig.partitionUntil = time.Now().Add(delay)
	}
	rig.mu.Unlock()

	switch action {
	case "drop", "late":
		return true
	case "partition":
		return phase == "request" || phase == "reply"
	case "kill-p":
		rig.kill("p")
		if restart {
			rig.spawn("p")
		}
		return false
	case "kill-s":
		rig.kill("s")
		if restart {
			rig.spawn("s")
		}
		return false
	}
	return false
}

// TestHARestartTwoProcessRoundTripDataIntegrity reproduces the exact live-drill
// incident across two real OS Hub processes using real syscall.Exec:
//   - Seeds initial conversations + 7 confirmations on Primary, syncs to Standby
//     so Standby's in-memory extHost holds the old state.
//   - Advances Primary through 12 separate DB syncs (simulating a days-stale
//     standby memory that received many DB syncs) and grows confirmations from
//     7 to 62 plus newer conversation previews/last_at/read marks.
//   - Promotes Primary -> Standby (real syscall.Exec on Standby!):
//     * verifies ExecGen incremented on Standby,
//     * verifies pre-swap DB preserved in ha-prev-db/,
//     * runs real appRead (inbox_read.go -> ext_store.go) on Standby and proves
//       ALL 62 confirmations and newer conversation fields survive on disk & memory.
//   - While Standby is serving, mutates an existing conversation AND adds a
//     standby-only conversation with newer last_at + confirmations.
//   - Fails back Standby -> Primary (real syscall.Exec on Primary!):
//     * verifies ExecGen incremented on Primary,
//     * verifies pre-swap DB preserved in ha-prev-db/,
//     * runs real appRead on Primary and proves ALL standby-only changes, newer
//       last_at values, read marks, and 65 confirmations survive on disk & memory!
//   - Asserts zero dual-write throughout.
func TestHARestartTwoProcessRoundTripDataIntegrity(t *testing.T) {
	rig := newE2ETwoProcRig(t)

	// 1. Seed initial "old" state (7 confirmations) and complete one initial
	// round-trip so Standby's live herd.db (and its in-memory extHost!) genuinely
	// hold the old 7-confirmation state — matching a standby that was seeded from
	// an earlier switch or backup days before the next switch.
	rig.putConv("p", "conv-main", "old-preview-v0", 1000, 1, 3, 7)
	rig.putConv("p", "conv-shared", "shared-v0", 1000, 0, 2, 0)
	rig.syncPair()
	if code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"}); code != http.StatusOK {
		t.Fatalf("seed drill failed: %d %v", code, body)
	}
	rig.waitWriter("s", 15*time.Second)
	rig.triggerFailbackAndWait()

	// Verify Standby's in-memory extHost actually holds the old 7-confirmation row.
	_, sMemSeed := rig.getConvs("s")
	if got := sMemSeed["mock:conv-main"]; len(got.ConfirmStates) != 7 || got.Preview != "old-preview-v0" {
		t.Fatalf("expected standby memory to hold seeded 7-confirm row before 12 syncs, got %+v", got)
	}
	s0, _ := rig.state("s")

	// 2. Perform 12 DB syncs while advancing Primary's conversations, read marks,
	// and growing confirmations from 7 to 62!
	for i := 1; i <= 12; i++ {
		ts := int64(2000 + i*100)
		confirms := 7 + i*4
		if i == 12 {
			confirms = 62
		}
		rig.putConv("p", "conv-main", fmt.Sprintf("preview-sync-%02d", i), ts, i, 5, confirms)
		rig.putConv("p", fmt.Sprintf("conv-extra-%02d", i), fmt.Sprintf("extra-%02d", i), ts, 1, 1, 0)
		rig.syncPair()
	}

	// 3. Promote Primary -> Standby (real syscall.Exec on Standby).
	code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code != http.StatusOK {
		t.Fatalf("drill promote failed: %d %v", code, body)
	}
	sAfterPromote := rig.waitWriter("s", 15*time.Second)
	if sAfterPromote.ExecGen <= s0.ExecGen {
		t.Fatalf("standby did NOT re-exec on promote: before=%d after=%d", s0.ExecGen, sAfterPromote.ExecGen)
	}
	if sAfterPromote.PrevDBs < 1 {
		t.Fatalf("standby did not preserve pre-swap DB in ha-prev-db/ (count=%d)", sAfterPromote.PrevDBs)
	}
	// Primary must reject writes with 503.
	if wcode, _ := rig.call("p", http.MethodPost, "/e2e/conv", map[string]any{"chat": "forbidden"}); wcode != http.StatusServiceUnavailable {
		t.Fatalf("fenced primary accepted write: %d, want 503", wcode)
	}

	// 4. Trigger the EXACT incident write path (appRead -> putConvLocked) on Standby!
	rig.appRead("s", map[string]int{"conv-main": 1, "conv-shared": 0})
	sDisk, sMem := rig.getConvs("s")
	if got := sDisk["mock:conv-main"]; got.Preview != "preview-sync-12" || len(got.ConfirmStates) != 62 || got.AppUnread != 1 {
		t.Fatalf("after promote + appRead, disk conv-main corrupted: preview=%q confirms=%d unread=%d", got.Preview, len(got.ConfirmStates), got.AppUnread)
	}
	if got := sMem["mock:conv-main"]; got.Preview != "preview-sync-12" || len(got.ConfirmStates) != 62 {
		t.Fatalf("after promote + appRead, mem conv-main stale: preview=%q confirms=%d", got.Preview, len(got.ConfirmStates))
	}

	// 5. While Standby is serving, mutate conv-shared AND create a standby-only
	// conversation with newer last_at + 3 more confirmations (65 total).
	rig.putConv("s", "conv-shared", "updated-on-standby-only", 5000, 3, 4, 3)
	rig.putConv("s", "conv-standby-only", "born-on-standby", 5100, 1, 2, 2)

	// 6. Failback Standby -> Primary (real syscall.Exec on Primary!).
	p0, _ := rig.state("p")
	pAfterBack := rig.triggerFailbackAndWait()
	if pAfterBack.ExecGen <= p0.ExecGen {
		t.Fatalf("primary did NOT re-exec on failback: before=%d after=%d", p0.ExecGen, pAfterBack.ExecGen)
	}
	if pAfterBack.PrevDBs < 1 {
		t.Fatalf("primary did not preserve pre-swap DB in ha-prev-db/ (count=%d)", pAfterBack.PrevDBs)
	}

	// 7. Trigger real appRead on Primary immediately after return!
	rig.appRead("p", map[string]int{"conv-main": 0, "conv-shared": 1, "conv-standby-only": 0})
	pDisk, pMem := rig.getConvs("p")

	// Verify pre-switch 62 confirmations + read mark survived round-trip.
	if got := pDisk["mock:conv-main"]; got.Preview != "preview-sync-12" || len(got.ConfirmStates) != 62 || got.AppUnread != 0 {
		t.Fatalf("after failback + appRead, disk conv-main reverted: preview=%q confirms=%d unread=%d", got.Preview, len(got.ConfirmStates), got.AppUnread)
	}
	// Verify conversation updated ONLY on standby survived return (disk + mem)!
	if got := pDisk["mock:conv-shared"]; got.Preview != "updated-on-standby-only" || got.LastAt.Unix() != 5000 || len(got.ConfirmStates) != 3 || got.AppUnread != 1 {
		t.Fatalf("after failback + appRead, disk conv-shared reverted: %+v", got)
	}
	if got := pMem["mock:conv-shared"]; got.Preview != "updated-on-standby-only" || got.LastAt.Unix() != 5000 || len(got.ConfirmStates) != 3 {
		t.Fatalf("after failback + appRead, mem conv-shared stale: %+v", got)
	}
	if got := pDisk["mock:conv-standby-only"]; got.Preview != "born-on-standby" || got.LastAt.Unix() != 5100 || len(got.ConfirmStates) != 2 {
		t.Fatalf("after failback + appRead, disk conv-standby-only lost: %+v", got)
	}

	rig.mu.Lock()
	dual := rig.dualWrites
	rig.mu.Unlock()
	if dual != 0 {
		t.Fatalf("detected %d dual-writer samples during round-trip!", dual)
	}
}

// TestHARestartTwoProcessFaultMatrix runs a real two-process fault matrix
// covering lost, late, repeated, partitioned, and SIGKILL crashes across
// install, promote, demote, and failback (including lost answer + standby
// writes + standby crashes + reconciliation), asserting:
//   - NEVER > 1 writer at any instant.
//   - NO acknowledged write is ever lost.
//   - Whenever 0 writers exist, state is explicit/visible and recoverable.
func TestHARestartTwoProcessFaultMatrix(t *testing.T) {
	type faultCase struct {
		name  string
		stage string // "drill" | "failback"
		fault *e2eFault
		check func(t *testing.T, rig *e2eTwoProcRig, expected []string)
	}

	isUnprovenPromoteBlocked := func(ps, ss e2eNodeState) bool {
		return ps.Role == "fenced" &&
			ps.Switch == "uncertain" &&
			ps.PendingAction != "failback" &&
			(ps.PendingStage == "promote_sent" || ps.PendingStage == "promote_uncertain") &&
			ss.Role == "standby" &&
			ss.Epoch < ps.PendingEpoch
	}
	isBusyConflict := func(code int, body map[string]any) bool {
		if code != http.StatusConflict {
			return false
		}
		msg, _ := body["error"].(string)
		return strings.Contains(msg, errHASwitchBusy.Error())
	}

	assertSafetyAndRecover := func(t *testing.T, rig *e2eTwoProcRig, expected []string) {
		t.Helper()
		// Wait for any restarted process AND any in-flight switch / post-exec
		// failback resume goroutine to reach a settled state before probing.
		ps, ss := rig.waitSwitchSettled(15 * time.Second)
		if ps.Writer && ss.Writer {
			t.Fatalf("DUAL WRITER detected: p=%+v s=%+v", ps, ss)
		}
		if !ps.Writer && !ss.Writer {
			// 0 writers MUST expose a clear visible reason / uncertain state.
			if ps.Switch != "uncertain" && ps.Error == "" && ss.Error == "" {
				t.Fatalf("0 writers without visible reason: p=%+v s=%+v", ps, ss)
			}
			// Only when an outbound promote_sent/promote_uncertain meets a
			// lower-epoch standby must nextOfSwitch stay closed/unknown and
			// refuse failback (409). Verify refusal, intact primary disk data,
			// and 0 dual writes!
			if isUnprovenPromoteBlocked(ps, ss) {
				code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
				if isBusyConflict(code, body) {
					ps, ss = rig.waitSwitchSettled(15 * time.Second)
					if isUnprovenPromoteBlocked(ps, ss) {
						code, body = rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
					} else {
						code = 0
					}
				}
				if code == http.StatusConflict {
					ps2, ss2 := rig.waitSwitchSettled(10 * time.Second)
					if ps2.Writer || ss2.Writer {
						t.Fatalf("unproven promote reopened writes: p=%+v s=%+v", ps2, ss2)
					}
					disk, _ := rig.getConvs("p")
					for _, id := range expected {
						if _, ok := disk["mock:"+id]; !ok {
							t.Fatalf("fenced primary lost accepted write %q on disk!", id)
						}
					}
					rig.mu.Lock()
					dual := rig.dualWrites
					rig.mu.Unlock()
					if dual != 0 {
						t.Fatalf("monitor detected %d dual-writer samples!", dual)
					}
					return
				}
				if code == http.StatusOK {
					rig.waitWriter("p", 20*time.Second)
				} else if code != 0 {
					t.Fatalf("unproven promote failback = %d %v, want 409 or 200", code, body)
				}
			} else if slices.Contains(ps.Actions, "failback") || ps.Role == "fenced" {
				// Reconcile / recover explicitly via existing failback action; if
				// a previous operation is still winding down (409 busy), wait for
				// it to finish and check its terminal state.
				code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
				if isBusyConflict(code, body) {
					rig.waitSwitchSettled(15 * time.Second)
				} else if code == 0 || code == http.StatusOK {
					rig.waitWriter("p", 20*time.Second)
				}
			}
		}

		// Verify whoever is currently writing has EVERY acknowledged write!
		ps, ss = rig.waitSwitchSettled(15 * time.Second)
		writer := ""
		if ps.Writer {
			writer = "p"
		} else if ss.Writer {
			writer = "s"
		}
		if writer == "" {
			// If outbound promote_sent/promote_uncertain met a lower-epoch
			// standby, nextOfSwitch MUST stay closed/unknown and refuse failback (409).
			if isUnprovenPromoteBlocked(ps, ss) {
				code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
				if code != http.StatusConflict || isBusyConflict(code, body) {
					t.Fatalf("unproven promote failback = %d %v, want non-busy 409", code, body)
				}
				disk, _ := rig.getConvs("p")
				for _, id := range expected {
					if _, ok := disk["mock:"+id]; !ok {
						t.Fatalf("fenced primary lost accepted write %q on disk!", id)
					}
				}
				rig.mu.Lock()
				dual := rig.dualWrites
				rig.mu.Unlock()
				if dual != 0 {
					t.Fatalf("monitor detected %d dual-writer samples!", dual)
				}
				return
			}
			// One more settlement attempt if standby was promoted & primary hadn't settled yet.
			code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
			if isBusyConflict(code, body) {
				ps, ss = rig.waitSwitchSettled(15 * time.Second)
			} else if code == 0 || code == http.StatusOK {
				rig.waitWriter("p", 20*time.Second)
				ps, ss = rig.waitSwitchSettled(15 * time.Second)
			} else {
				ps, ss = rig.waitSwitchSettled(15 * time.Second)
			}
			if ps.Writer {
				writer = "p"
			} else if ss.Writer {
				writer = "s"
			}
		}
		if writer == "" {
			t.Fatalf("could not recover a single writer: p=%+v s=%+v", ps, ss)
		}
		if ps.Writer && ss.Writer {
			t.Fatalf("DUAL WRITER after recovery: p=%+v s=%+v", ps, ss)
		}
		disk, mem := rig.getConvs(writer)
		for _, id := range expected {
			key := "mock:" + id
			if _, ok := disk[key]; !ok {
				t.Fatalf("writer %s LOST accepted write %q on disk!", writer, id)
			}
			if _, ok := mem[key]; !ok {
				t.Fatalf("writer %s LOST accepted write %q in memory!", writer, id)
			}
		}
		rig.mu.Lock()
		dual := rig.dualWrites
		rig.mu.Unlock()
		if dual != 0 {
			t.Fatalf("monitor detected %d dual-writer samples!", dual)
		}
	}

	cases := []faultCase{
		{
			name:  "drop_install_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: haInstallPath, action: "drop"},
		},
		{
			name:  "drop_install_reply",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: haInstallPath, action: "drop"},
		},
		{
			name:  "drop_promote_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/promote", action: "drop"},
		},
		{
			name:  "late_promote_request_rejected_after_primary_resumes",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/promote", action: "late"},
			check: func(t *testing.T, rig *e2eTwoProcRig, expected []string) {
				// After promote_sent is saved, primary MUST stay closed (never auto-resume
				// on a standby reply alone, which could be a rolled-back directory), AND
				// ordinary failback MUST return 409 (while issuing a fresh claim that
				// invalidates the held late /api/ha/promote request's switch_id).
				ps, _ := rig.state("p")
				if ps.Writer {
					t.Fatalf("primary auto-resumed after promote_sent: %+v", ps)
				}
				fCode, fBody := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
				if fCode != http.StatusConflict {
					t.Fatalf("failback on unproven promote_sent = %d %v, want 409", fCode, fBody)
				}

				// Now replay the late original /api/ha/promote request against standby!
				rig.mu.Lock()
				held := rig.heldReq
				rig.mu.Unlock()
				if held == nil {
					t.Fatal("late request was not captured")
				}
				req, _ := http.NewRequest(held.method, fmt.Sprintf("http://127.0.0.1:%d%s", rig.ports[held.role], held.path), bytes.NewReader(held.body))
				req.Header = held.headers.Clone()
				resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
				if err != nil {
					t.Fatalf("deliver late promote: %v", err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode < 400 || resp.StatusCode >= 500 {
					t.Fatalf("late promote request was NOT rejected (status=%d)!", resp.StatusCode)
				}
				assertSafetyAndRecover(t, rig, expected)
			},
		},
		{
			name:  "partition_promote_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/promote", action: "partition", delay: 800 * time.Millisecond},
		},
		{
			name:  "drop_promote_reply",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/promote", action: "drop"},
		},
		{
			name:  "partition_promote_reply_standby_writes_and_crashes",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/promote", action: "partition", delay: 800 * time.Millisecond},
			check: func(t *testing.T, rig *e2eTwoProcRig, expected []string) {
				// Standby promoted while reply was partitioned! Write on Standby,
				// crash Standby, verify Primary NEVER resumes, restart Standby,
				// and failback cleanly preserving the Standby write!
				rig.waitWriter("s", 15*time.Second)
				rig.putConv("s", "on-standby-no-reply", "must-not-lose", 8500, 1, 1, 2)
				expected = append(expected, "on-standby-no-reply")

				rig.kill("s")
				time.Sleep(250 * time.Millisecond)
				if ps, ok := rig.state("p"); ok && ps.Writer {
					t.Fatal("SPLIT BRAIN: primary resumed while promoted standby was crashed!")
				}
				rig.spawn("s")
				rig.waitWriter("s", 15*time.Second)
				rig.triggerFailbackAndWait()
				assertSafetyAndRecover(t, rig, expected)
			},
		},
		{
			name:  "kill_p_at_install_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: haInstallPath, action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "kill_s_at_install_reply",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: haInstallPath, action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "kill_p_at_promote_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/promote", action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "kill_s_at_promote_reply",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/promote", action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "failback_kill_p_at_demote_reply",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/demote", action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "failback_kill_s_at_demote_reply",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/demote", action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "failback_drop_demote_reply",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/demote", action: "drop"},
		},
		{
			name:  "kill_p_at_live_finish_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: haLiveFinishPath, action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "kill_s_at_live_finish_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: haLiveFinishPath, action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "kill_p_at_install_reply",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: haInstallPath, action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "kill_s_at_install_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: haInstallPath, action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "kill_s_at_promote_request",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/promote", action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "kill_p_at_promote_reply",
			stage: "drill",
			fault: &e2eFault{role: "s", phase: "reply", path: "/api/ha/promote", action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "failback_kill_p_at_demote_request",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/demote", action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "failback_kill_s_at_demote_request",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "request", path: "/api/ha/demote", action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "failback_kill_p_at_live_pull",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "request", path: haLivePath, action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "failback_kill_s_at_live_pull",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "request", path: haLivePath, action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "failback_kill_p_at_uploads_reply",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "reply", path: haUploadsPath, action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "failback_kill_s_at_uploads_reply",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "reply", path: haUploadsPath, action: "kill-s", restartAfterKill: true},
		},
		{
			name:  "failback_kill_p_at_post_exec_reclaim",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "request", path: haSwitchPath, action: "kill-p", restartAfterKill: true},
		},
		{
			name:  "failback_kill_s_at_post_exec_reclaim",
			stage: "failback",
			fault: &e2eFault{role: "s", phase: "request", path: haSwitchPath, action: "kill-s", restartAfterKill: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newE2ETwoProcRig(t)
			expected := []string{"before"}
			rig.putConv("p", "before", "seed", 1000, 1, 1, 1)
			rig.syncPair()

			if tc.stage == "failback" {
				// First promote cleanly to S and accept a write on S.
				code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
				if code != http.StatusOK {
					t.Fatalf("pre-failback drill: %d %v", code, body)
				}
				rig.waitWriter("s", 15*time.Second)
				rig.putConv("s", "during-standby", "standby-data", 2000, 1, 1, 2)
				expected = append(expected, "during-standby")
			}

			rig.mu.Lock()
			rig.fault = tc.fault
			rig.armed = true
			rig.mu.Unlock()

			action := "drill"
			if tc.stage == "failback" {
				action = "failback"
			}
			_, _ = rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": action})

			// Disarm fault after the switch attempt finishes or fails.
			rig.mu.Lock()
			rig.armed = false
			rig.partitionUntil = time.Time{}
			rig.mu.Unlock()

			if tc.check != nil {
				tc.check(t, rig, expected)
			} else {
				assertSafetyAndRecover(t, rig, expected)
			}
		})
	}
}

// TestHARestartLiveSizeTiming measures outbound promote and inbound failback
// write-stop times on a synthetic ~320-330 MB DB with 1093 conversations and
// 62 confirmations across two real syscall.Exec Hub processes.
// Run with: DUOMU_BENCH_LIVE_SIZE=1 go test -v -timeout 300s ./internal/duomu -run '^TestHARestartLiveSizeTiming$'
func TestHARestartLiveSizeTiming(t *testing.T) {
	if os.Getenv("DUOMU_BENCH_LIVE_SIZE") != "1" {
		t.Skip("set DUOMU_BENCH_LIVE_SIZE=1 to run live-size ~330MB timing benchmark")
	}
	rig := newE2ETwoProcRig(t)

	// Seed 1093 synthetic conversations (62 confirmations) + 320 MB DB.
	code, seedResp := rig.call("p", http.MethodPost, "/e2e/seed-live-size", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("seed-live-size: %d %v", code, seedResp)
	}
	t.Logf("seeded live-size DB: %.1f MB", seedResp["db_bytes"].(float64)/(1024*1024))
	rig.syncPair()

	// Measure outbound write-stop time by polling P and S every 25ms during drill.
	measureSwitch := func(label, from, to string, trigger func()) (wallStop time.Duration) {
		var stopStart, stopEnd time.Time
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				if stopStart.IsZero() {
					if st, ok := rig.state(from); !ok || !st.Writer {
						stopStart = time.Now()
					}
				} else {
					if st, ok := rig.state(to); ok && st.Writer {
						stopEnd = time.Now()
						return
					}
				}
				time.Sleep(25 * time.Millisecond)
			}
		}()
		trigger()
		<-done
		wallStop = stopEnd.Sub(stopStart)
		t.Logf("%s measured wall-clock write-stop: %s", label, wallStop.Round(time.Millisecond))
		return wallStop
	}

	outStop := measureSwitch("outbound_promote", "p", "s", func() {
		c, b := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
		if c != http.StatusOK {
			t.Fatalf("outbound drill: %d %v", c, b)
		}
		rig.waitWriter("s", 60*time.Second)
	})
	_, outTimings := rig.call("p", http.MethodGet, "/e2e/timings", nil)
	t.Logf("outbound HA timings: %v", outTimings["timings"])

	// Mutate 1 conversation on standby + run appRead.
	rig.appRead("s", map[string]int{"bench-conv-0000": 0})
	rig.putConv("s", "bench-conv-0001", "standby-updated-live-size", 1700999999, 5, 2, 1)

	backStop := measureSwitch("inbound_failback", "s", "p", func() {
		rig.triggerFailbackAndWait()
	})
	_, backTimings := rig.call("p", http.MethodGet, "/e2e/timings", nil)
	t.Logf("inbound HA timings: %v", backTimings["timings"])

	// Verify all 1093 convs + 62 confirmations + standby-only edit survived!
	rig.appRead("p", map[string]int{"bench-conv-0000": 0, "bench-conv-0001": 0})
	pDisk, pMem := rig.getConvs("p")
	if len(pDisk) != 1093 || len(pMem) != 1093 {
		t.Fatalf("live-size conv count mismatch: disk=%d mem=%d want 1093", len(pDisk), len(pMem))
	}
	if len(pDisk["mock:bench-conv-0000"].ConfirmStates) != 62 {
		t.Fatalf("live-size confirms lost: got %d want 62", len(pDisk["mock:bench-conv-0000"].ConfirmStates))
	}
	if pDisk["mock:bench-conv-0001"].Preview != "standby-updated-live-size" {
		t.Fatalf("live-size standby edit lost: got %q", pDisk["mock:bench-conv-0001"].Preview)
	}
	t.Logf("LIVE-SIZE SUMMARY: out_stop=%s back_stop=%s convs=%d confirms=%d",
		outStop.Round(time.Millisecond), backStop.Round(time.Millisecond), len(pDisk), len(pDisk["mock:bench-conv-0000"].ConfirmStates))
}

// TestHARestartTwoProcessTamperedDBBeforeExec exercises real two-process
// syscall.Exec handovers where herd.db is removed, zeroed, replaced with a
// valid unrelated DB, or replaced with an older copy between install and exec,
// in BOTH outbound promote and inbound failback directions.
// The tampered Hub MUST stay closed to writes (business POST -> 503), MUST NOT
// promote, MUST NOT auto-create tables on missing/0-byte DB, and MUST surface
// the reason on its status while the healthy peer keeps the real marker rows.
func TestHARestartTwoProcessTamperedDBBeforeExec(t *testing.T) {
	makeDifferentValidDB := func(t *testing.T) string {
		t.Helper()
		otherDir := t.TempDir()
		dbPath := filepath.Join(otherDir, "herd.db")
		db, err := openDB(dbPath)
		if err != nil {
			t.Fatalf("openDB different: %v", err)
		}
		_, _ = walCheckpointCtx(t.Context(), db, "TRUNCATE")
		_ = db.Close()
		return dbPath
	}

	writeTamper := func(t *testing.T, dir, mode, sourceDB string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"mode": mode, "source_db": sourceDB})
		if err := os.WriteFile(filepath.Join(dir, "e2e_tamper.json"), raw, 0o600); err != nil {
			t.Fatalf("write e2e_tamper.json: %v", err)
		}
	}

	modes := []string{"missing", "zero_bytes", "different_valid_db", "older_copy", "in_place_row_deleted"}

	for _, dirName := range []string{"outbound_promote", "inbound_failback"} {
		for _, mode := range modes {
			t.Run(dirName+"/"+mode, func(t *testing.T) {
				rig := newE2ETwoProcRig(t)

				// Seed an older marker first and capture an older valid copy of herd.db.
				rig.putConv("p", "marker-conv", "older-marker-v0", 1700000100, 1, 0, 3)
				rig.syncPair()

				// Capture a clean older copy of primary's DB (before the newer marker).
				olderCopyPath := filepath.Join(t.TempDir(), "older-herd.db")
				{
					// Perform a seed round-trip so standby also has an older herd.db on disk,
					// and copy primary's snapshot before adding the newer marker.
					srcBytes, err := os.ReadFile(filepath.Join(rig.root, "s", haStandbySubdir, "herd.db.snap"))
					if err != nil {
						t.Fatalf("read older snap: %v", err)
					}
					if err := os.WriteFile(olderCopyPath, srcBytes, 0o600); err != nil {
						t.Fatalf("write older copy: %v", err)
					}
				}

				// Advance marker to newer state on primary.
				rig.putConv("p", "marker-conv", "latest-marker-v1", 1700000200, 2, 1, 10)
				rig.syncPair()

				sourceDB := ""
				switch mode {
				case "different_valid_db":
					sourceDB = makeDifferentValidDB(t)
				case "older_copy":
					sourceDB = olderCopyPath
				}

				if dirName == "outbound_promote" {
					sDir := filepath.Join(rig.root, "s")
					writeTamper(t, sDir, mode, sourceDB)

					// Trigger drill/promote from primary: must NOT promote standby on tampered DB!
					code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
					if code == http.StatusOK {
						t.Fatalf("outbound %s unexpectedly succeeded: %d %v", mode, code, body)
					}

					// Wait for standby to finish exec and come up closed with boot_load_error.
					sSt := rig.waitReady("s", 20*time.Second)
					if sSt.ExecGen < 1 {
						t.Fatalf("expected standby to have exec'd at least once, got exec_gen=%d", sSt.ExecGen)
					}
					if sSt.Writer || sSt.Role == "primary" {
						t.Fatalf("standby promoted on tampered (%s) DB! state=%+v", mode, sSt)
					}
					if sSt.BootLoadError == "" {
						t.Fatalf("standby missing boot_load_error for tampered (%s) DB: state=%+v", mode, sSt)
					}
					// Business write to standby MUST be rejected with 503.
					wCode, wBody := rig.call("s", http.MethodPost, "/e2e/conv", map[string]any{
						"chat": "should-fail", "preview": "bad", "last_at": 1700000999,
					})
					if wCode != http.StatusServiceUnavailable {
						t.Fatalf("business POST to tampered standby = %d %v, want 503", wCode, wBody)
					}
					// For missing / zero_bytes, verify openDB did NOT create/populate herd.db on disk!
					sDBPath := filepath.Join(sDir, "herd.db")
					switch mode {
					case "missing":
						if _, err := os.Lstat(sDBPath); !os.IsNotExist(err) {
							t.Fatalf("missing standby herd.db was auto-created on restart (err=%v)", err)
						}
					case "zero_bytes":
						fi, err := os.Lstat(sDBPath)
						if err != nil || fi.Size() != 0 {
							t.Fatalf("zero-byte standby herd.db was modified on restart (fi=%v err=%v)", fi, err)
						}
					}
					// Primary must have reconciled back as writer with latest marker intact!
					pSt := rig.waitWriter("p", 15*time.Second)
					if !pSt.Writer {
						t.Fatalf("primary did not recover writes after standby install failed: %+v", pSt)
					}
					pDisk, _ := rig.getConvs("p")
					if got := pDisk["mock:marker-conv"].Preview; got != "latest-marker-v1" {
						t.Fatalf("primary marker lost: got %q want latest-marker-v1", got)
					}
				} else {
					// Inbound failback: first cleanly promote standby, write a standby-only marker.
					code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
					if code != http.StatusOK {
						t.Fatalf("initial promote failed: %d %v", code, body)
					}
					rig.waitWriter("s", 20*time.Second)
					rig.putConv("s", "marker-conv", "standby-marker-v2", 1700000300, 3, 0, 15)

					pDir := filepath.Join(rig.root, "p")
					writeTamper(t, pDir, mode, sourceDB)

					// Trigger failback: primary installs, tampers herd.db right before exec,
					// and restarts. Primary MUST stay closed and MUST NOT open writes!
					_, _ = rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})

					// Wait for primary to finish exec (exec_gen >= 1).
					deadline := time.Now().Add(20 * time.Second)
					var pSt e2eNodeState
					for time.Now().Before(deadline) {
						if st, ok := rig.state("p"); ok && st.ExecGen >= 1 && st.BootLoadError != "" {
							pSt = st
							break
						}
						time.Sleep(30 * time.Millisecond)
					}
					if pSt.ExecGen < 1 {
						st, _ := rig.state("p")
						t.Fatalf("primary did not restart with boot_load_error for failback %s: %+v", mode, st)
					}
					if pSt.Writer || pSt.Role == "primary" {
						t.Fatalf("primary opened writes on tampered (%s) failback DB! state=%+v", mode, pSt)
					}
					if pSt.BootLoadError == "" {
						t.Fatalf("primary missing boot_load_error on tampered (%s) failback DB: %+v", mode, pSt)
					}
					// Business POST to tampered primary MUST be rejected with 503.
					wCode, wBody := rig.call("p", http.MethodPost, "/e2e/conv", map[string]any{
						"chat": "should-fail", "preview": "bad", "last_at": 1700000999,
					})
					if wCode != http.StatusServiceUnavailable {
						t.Fatalf("business POST to tampered primary = %d %v, want 503", wCode, wBody)
					}
					// For missing / zero_bytes, verify openDB did NOT create/populate herd.db on disk!
					pDBPath := filepath.Join(pDir, "herd.db")
					switch mode {
					case "missing":
						if _, err := os.Lstat(pDBPath); !os.IsNotExist(err) {
							t.Fatalf("missing primary herd.db was auto-created on failback restart (err=%v)", err)
						}
					case "zero_bytes":
						fi, err := os.Lstat(pDBPath)
						if err != nil || fi.Size() != 0 {
							t.Fatalf("zero-byte primary herd.db was modified on failback restart (fi=%v err=%v)", fi, err)
						}
					}
					// Standby must cleanly regain writes with its marker intact!
					sSt := rig.waitWriter("s", 15*time.Second)
					if !sSt.Writer {
						t.Fatalf("standby did not retain/regain writes after tampered failback: %+v", sSt)
					}
					sDisk, _ := rig.getConvs("s")
					if got := sDisk["mock:marker-conv"].Preview; got != "standby-marker-v2" {
						t.Fatalf("standby marker lost: got %q want standby-marker-v2", got)
					}
				}
				rig.mu.Lock()
				dual := rig.dualWrites
				rig.mu.Unlock()
				if dual != 0 {
					t.Fatalf("dual writers observed during %s/%s: %d", dirName, mode, dual)
				}
			})
		}
	}
}

// TestHARestartTwoProcessSamePathEmptyRebuild reproduces samepath.log:
// promote reply is lost in a partition, standby promotes, accepts a write, and
// crashes; an empty Hub is then rebuilt at the EXACT SAME machine and data
// directory path. Even though identity() (machine + path) is identical, the
// rebuilt Hub lacks the original persistent InstanceID, so primary MUST stay
// closed ("unknown") across repeated checks and restarts instead of reopening
// with older rows.
func TestHARestartTwoProcessSamePathEmptyRebuild(t *testing.T) {
	rig := newE2ETwoProcRig(t)
	rig.putConv("p", "marker-conv", "before-handover", 1700000100, 1, 0, 5)
	rig.syncPair()

	// Partition standby's promote reply so s promotes while p stays uncertain.
	rig.mu.Lock()
	rig.fault = &e2eFault{
		stage:  "drill",
		role:   "s",
		phase:  "reply",
		path:   "/api/ha/promote",
		action: "partition",
		delay:  5 * time.Second,
	}
	rig.armed = true
	rig.fired = false
	rig.mu.Unlock()
	code, _ := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code == http.StatusOK {
		t.Fatalf("expected drill with partitioned promote reply to return non-200, got 200")
	}

	// Standby promoted and accepts a new acknowledged write.
	rig.waitWriter("s", 15*time.Second)
	rig.putConv("s", "marker-conv", "after-promote-on-standby", 1700000200, 2, 0, 6)

	// Kill standby, wipe its directory completely, and start a brand-new empty
	// standby Hub on the EXACT SAME machine and EXACT SAME directory path!
	rig.kill("s")
	sDir := filepath.Join(rig.root, "s")
	if err := os.RemoveAll(sDir); err != nil {
		t.Fatalf("wipe standby dir: %v", err)
	}
	if err := os.MkdirAll(sDir, 0o700); err != nil {
		t.Fatalf("recreate empty standby dir: %v", err)
	}
	rig.mu.Lock()
	rig.fault = nil
	rig.armed = false
	rig.partitionUntil = time.Time{}
	rig.mu.Unlock()
	rig.spawn("s")
	rig.waitReady("s", 15*time.Second)

	// Restart primary (same as samepath.log): primary MUST NOT open writes!
	for round := 1; round <= 2; round++ {
		rig.kill("p")
		rig.spawn("p")
		pSt := rig.waitReady("p", 15*time.Second)
		// Wait briefly for background settleUncertainPromoteOnce + ArbitrateLeaseOnce.
		time.Sleep(600 * time.Millisecond)
		pSt, _ = rig.state("p")
		if pSt.Writer || pSt.Role == "primary" {
			t.Fatalf("round %d: old primary opened writes on empty same-path replacement peer! state=%+v", round, pSt)
		}
		if pSt.Switch != "uncertain" {
			t.Fatalf("round %d: expected primary switch=uncertain, got %+v", round, pSt)
		}
		wCode, wBody := rig.call("p", http.MethodPost, "/e2e/conv", map[string]any{
			"chat": "post-replacement", "preview": "must-fail", "last_at": 1700000999,
		})
		if wCode != http.StatusServiceUnavailable {
			t.Fatalf("round %d: business POST on old primary = %d %v, want 503", round, wCode, wBody)
		}
	}
}

func copyDirRecursiveForTest(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.RemoveAll(dst); err != nil {
		t.Fatalf("remove %s: %v", dst, err)
	}
	if err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	}); err != nil {
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
}

// TestHARestartTwoProcessDrillRollbackStopsUnclear reproduces auto-rollback.log:
// during a one-click drill, standby installs & restarts, promotes to epoch 2,
// accepts a write ("on-standby-no-reply"), the promote reply is lost, and
// standby is restored to its snapshot just after install (same HubID &
// InstanceID, role=standby, epoch=1). Primary MUST NOT auto-failback or reopen
// writes, and the one-click drill MUST stop promptly with stage="stopped" and
// reason="unclear".
func TestHARestartTwoProcessDrillRollbackStopsUnclear(t *testing.T) {
	rig := newE2ETwoProcRig(t)
	rig.putConv("p", "before", "before-drill", 1700000100, 1, 0, 1)
	rig.syncPair()

	sDir := filepath.Join(rig.root, "s")
	snapDir := filepath.Join(rig.root, "s-post-install-snap")

	// Capture standby directory right after /api/ha/install succeeds (while still
	// standby with installed receipt), and partition /api/ha/promote reply!
	rig.mu.Lock()
	rig.fault = &e2eFault{
		stage:  "drill",
		role:   "s",
		phase:  "reply",
		path:   "/api/ha/promote",
		action: "partition",
		delay:  4 * time.Second,
	}
	rig.armed = true
	rig.fired = false
	rig.mu.Unlock()

	// Poll in background until s finishes install (boot_verified or installed receipt)
	// BEFORE promote arrives? Simpler and race-free: first snapshot s's dir right
	// before starting drill (same HubID + InstanceID, role=standby, epoch=1) — and
	// verify the rolled-back standby has the EXACT same HubID + InstanceID!
	copyDirRecursiveForTest(t, sDir, snapDir)

	code, body := rig.call("p", http.MethodPost, haDrillPath, nil)
	if code != http.StatusOK {
		t.Fatalf("start one-click drill = %d %v, want 200", code, body)
	}

	// Wait for standby to promote and accept a real write.
	rig.waitWriter("s", 15*time.Second)
	rig.putConv("s", "on-standby-no-reply", "must-not-be-silently-overwritten", 1700000200, 2, 0, 1)

	// Kill standby, restore it to its pre-promote snapshot (same HubID & InstanceID,
	// role=standby, epoch=1), heal network, and restart standby!
	rig.kill("s")
	copyDirRecursiveForTest(t, snapDir, sDir)
	rig.mu.Lock()
	rig.fault = nil
	rig.armed = false
	rig.partitionUntil = time.Time{}
	rig.mu.Unlock()
	rig.spawn("s")
	rig.waitReady("s", 15*time.Second)

	// Wait for the one-click drill on primary to finish settling (MUST stop promptly
	// with stage="stopped", reason="unclear", NOT reopen primary writes!).
	deadline := time.Now().Add(15 * time.Second)
	var drillStage, drillReason string
	for time.Now().Before(deadline) {
		stCode, stBody := rig.call("p", http.MethodGet, "/api/ha/status", nil)
		if stCode == http.StatusOK {
			if d, ok := stBody["drill"].(map[string]any); ok {
				drillStage, _ = d["stage"].(string)
				drillReason, _ = d["reason"].(string)
				if drillStage == haDrillStopped || drillStage == haDrillDone {
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if drillStage != haDrillStopped || drillReason != haDrillUnclear {
		pSt, _ := rig.state("p")
		t.Fatalf("one-click drill after standby rollback = stage:%q reason:%q (p=%+v), want stopped/unclear", drillStage, drillReason, pSt)
	}
	pSt, _ := rig.state("p")
	sSt, _ := rig.state("s")
	if pSt.Writer || pSt.Role == "primary" {
		t.Fatalf("REPRODUCED P0-A: primary reopened writes after standby rollback during one-click drill! p=%+v", pSt)
	}
	if sSt.Writer {
		t.Fatalf("rolled-back standby unexpectedly opened writes: s=%+v", sSt)
	}
	if pSt.Switch != "uncertain" {
		t.Fatalf("expected primary switch=uncertain, got %+v", pSt)
	}
	wCode, wBody := rig.call("p", http.MethodPost, "/e2e/conv", map[string]any{
		"chat": "after", "preview": "must-fail", "last_at": 1700000999,
	})
	if wCode != http.StatusServiceUnavailable {
		t.Fatalf("business write on primary after rollback = %d %v, want 503", wCode, wBody)
	}
	rig.mu.Lock()
	dual := rig.dualWrites
	rig.mu.Unlock()
	if dual != 0 {
		t.Fatalf("detected %d dual writes", dual)
	}
}

// TestHARestartTwoProcessManualFailbackRollbackRefused reproduces
// manual-rollback.log: after a partitioned promote reply where standby promoted,
// wrote, crashed, and was rolled back to its pre-promote snapshot, restarting
// primary and pressing the ordinary switch-back (failback) button MUST return
// 409 and keep primary closed instead of reopening writes.
func TestHARestartTwoProcessManualFailbackRollbackRefused(t *testing.T) {
	rig := newE2ETwoProcRig(t)
	rig.putConv("p", "before", "before-switch", 1700000100, 1, 0, 1)
	rig.syncPair()

	sDir := filepath.Join(rig.root, "s")
	snapDir := filepath.Join(rig.root, "s-pre-promote-snap")
	copyDirRecursiveForTest(t, sDir, snapDir)

	rig.mu.Lock()
	rig.fault = &e2eFault{
		stage:  "drill",
		role:   "s",
		phase:  "reply",
		path:   "/api/ha/promote",
		action: "partition",
		delay:  4 * time.Second,
	}
	rig.armed = true
	rig.fired = false
	rig.mu.Unlock()

	code, _ := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code == http.StatusOK {
		t.Fatal("expected drill with partitioned promote reply to fail, got 200")
	}
	rig.waitWriter("s", 15*time.Second)
	rig.putConv("s", "on-standby-no-reply", "accepted-on-standby", 1700000200, 2, 0, 1)

	rig.kill("s")
	copyDirRecursiveForTest(t, snapDir, sDir)
	rig.mu.Lock()
	rig.fault = nil
	rig.armed = false
	rig.partitionUntil = time.Time{}
	rig.mu.Unlock()
	rig.spawn("s")
	rig.waitReady("s", 15*time.Second)

	// Restart primary twice, then send ordinary failback AND drill buttons.
	for i := range 2 {
		rig.kill("p")
		rig.spawn("p")
		rig.waitReady("p", 15*time.Second)
		time.Sleep(300 * time.Millisecond)
		pSt, _ := rig.state("p")
		if pSt.Writer {
			t.Fatalf("restart %d: primary reopened writes!", i)
		}
	}
	for _, action := range []string{"failback", "drill"} {
		fCode, fBody := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": action})
		if fCode != http.StatusConflict {
			t.Fatalf("REPRODUCED P0-A: manual %s after standby rollback = %d %v, want 409", action, fCode, fBody)
		}
	}
	pSt, _ := rig.state("p")
	if pSt.Writer || pSt.Role == "primary" {
		t.Fatalf("primary reopened writes after manual failback: %+v", pSt)
	}
	wCode, wBody := rig.call("p", http.MethodPost, "/e2e/conv", map[string]any{
		"chat": "post", "preview": "must-fail", "last_at": 1700000999,
	})
	if wCode != http.StatusServiceUnavailable {
		t.Fatalf("business POST on primary after refused failback = %d %v, want 503", wCode, wBody)
	}
}

// TestHARestartTwoProcessFailbackStalePeerPrimaryRefused reproduces
// 86f8993/rig/unproven-p.exec.log:
//  1. Promote S to epoch 2 with the promote reply dropped (P returns 409 uncertain).
//  2. Snapshot S's writable epoch-2 directory (containing only "before").
//  3. Restart S and write "during" on S (now S holds ["before", "during"]).
//  4. Start failback on P; pause P right after installing generation 3
//     (failback_installed with ["before", "during"]) and before syscall.Exec.
//  5. Roll S back to the saved writable epoch-2 snapshot (only "before") and
//     release P to exec and boot.
//
// P MUST NOT clear its Pending record or downgrade Lease.Epoch to 2; it MUST
// keep Pending and ["before", "during"] across restarts, and a second failback
// MUST return 409 instead of overwriting P's newer DB with S's stale epoch-2 copy.
func TestHARestartTwoProcessFailbackStalePeerPrimaryRefused(t *testing.T) {
	rig := newE2ETwoProcRig(t)
	rig.putConv("p", "before", "before-switch", 1700000100, 1, 0, 1)
	rig.syncPair()

	// Step 1: promote S to epoch 2 with promote reply dropped -> P gets 409 uncertain.
	rig.mu.Lock()
	rig.fault = &e2eFault{
		stage:  "drill",
		role:   "s",
		phase:  "reply",
		path:   "/api/ha/promote",
		action: "partition",
		delay:  2 * time.Second,
	}
	rig.armed = true
	rig.fired = false
	rig.mu.Unlock()

	code, _ := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code == http.StatusOK {
		t.Fatal("expected drill with dropped promote reply to fail, got 200")
	}
	rig.waitWriter("s", 15*time.Second)

	// Step 2: stop S cleanly and snapshot its writable epoch-2 directory ("before" only).
	rig.mu.Lock()
	rig.fault = nil
	rig.armed = false
	rig.partitionUntil = time.Time{}
	rig.mu.Unlock()
	rig.kill("s")
	sDir := filepath.Join(rig.root, "s")
	sEpoch2Snap := filepath.Join(rig.root, "s-writable-epoch2-snap")
	copyDirRecursiveForTest(t, sDir, sEpoch2Snap)

	// Step 3: restart S and write "during" (S now holds ["before", "during"]).
	rig.spawn("s")
	rig.waitWriter("s", 15*time.Second)
	rig.putConv("s", "during", "standby-newer-row", 1700000200, 2, 0, 2)

	// Step 4: pause P right after installing generation 3 (failback_installed)
	// and before syscall.Exec.
	pDir := filepath.Join(rig.root, "p")
	sigFile := filepath.Join(rig.root, "p-exec-paused")
	contFile := filepath.Join(rig.root, "p-exec-continue")
	tamperRaw, err := json.Marshal(map[string]string{
		"mode":          "pause",
		"signal_file":   sigFile,
		"continue_file": contFile,
	})
	if err != nil {
		t.Fatalf("marshal pause spec: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pDir, "e2e_tamper.json"), tamperRaw, 0o600); err != nil {
		t.Fatalf("write pause hook: %v", err)
	}

	failbackDone := make(chan int, 1)
	go func() {
		fbCode, _ := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
		failbackDone <- fbCode
	}()

	// Wait until P has installed generation 3 and paused right before syscall.Exec.
	waitDeadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(sigFile); err == nil {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatal("timed out waiting for P to pause before failback syscall.Exec")
		}
		time.Sleep(20 * time.Millisecond)
	}
	<-failbackDone

	// Step 5: roll S back to the saved writable epoch-2 snapshot ("before" only)
	// and release P to exec and run completeFailbackAfterRestart.
	rig.kill("s")
	copyDirRecursiveForTest(t, sEpoch2Snap, sDir)
	rig.spawn("s")
	rig.waitWriter("s", 15*time.Second)

	if err := os.WriteFile(contFile, []byte("go"), 0o600); err != nil {
		t.Fatalf("release P exec: %v", err)
	}
	rig.waitReady("p", 15*time.Second)
	time.Sleep(600 * time.Millisecond)

	// P MUST stay fenced/uncertain, KEEP Pending (epoch=3), and KEEP ["before", "during"].
	pSt, pok := rig.state("p")
	if !pok {
		t.Fatal("failed to read P state after exec")
	}
	if pSt.Writer || pSt.Role == "primary" {
		t.Fatalf("P unexpectedly opened writes against rolled-back S: %+v", pSt)
	}
	if pSt.Switch != "uncertain" {
		t.Fatalf("REPRODUCED P0 (unproven-p.exec): P cleared uncertain/pending state to switch=%q role=%q epoch=%d err=%q",
			pSt.Switch, pSt.Role, pSt.Epoch, pSt.Error)
	}
	pConvs, _ := rig.getConvs("p")
	if _, ok := pConvs["mock:during"]; !ok {
		t.Fatalf("P lost 'during' row after exec: %+v", pConvs)
	}

	// Survive a restart of P: Pending epoch floor MUST still be enforced!
	rig.kill("p")
	rig.spawn("p")
	rig.waitReady("p", 15*time.Second)
	time.Sleep(300 * time.Millisecond)

	// Second failback MUST return 409 and MUST NOT overwrite P's ["before", "during"] with S's stale ["before"].
	retryCode, retryBody := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
	if retryCode != http.StatusConflict {
		t.Fatalf("REPRODUCED P0 (unproven-p.exec): second failback against stale epoch-2 peer returned %d %v, want 409", retryCode, retryBody)
	}
	pConvsAfter, _ := rig.getConvs("p")
	if _, ok := pConvsAfter["mock:before"]; !ok {
		t.Fatalf("P lost 'before' row: %+v", pConvsAfter)
	}
	if _, ok := pConvsAfter["mock:during"]; !ok {
		t.Fatalf("REPRODUCED P0 (unproven-p.exec): P dropped 'during' row after second failback! convs=%+v", pConvsAfter)
	}
	pStAfter, _ := rig.state("p")
	if pStAfter.Writer {
		t.Fatalf("P opened writes after refused retry: %+v", pStAfter)
	}
}

// TestHARestartTwoProcessFailbackUndoEpochFloor reproduces Round-4 P0 across
// two real syscall.Exec Hub processes:
//   - ordinary-lost-reply / ordinary-lost-request / lost-reply / lost-request:
//     After failback installs epoch 3, the first post-exec claim fails,
//     undoFailback voids Installed and writes Pending{Epoch:3, Stage:failback_uncertain},
//     and the /api/ha/undo request or reply is lost. When S is rolled back to its
//     old writable epoch-2 snapshot ("before" only), P MUST keep its proven epoch
//     floor (>= 3) across undo, restart, and retries, refuse failback (409), keep
//     ["before", "during"], and stay closed until the genuine S (epoch >= 3) returns.
//   - before-demote: when /api/ha/demote never arrives (pre-demote failback_uncertain),
//     the floor stays at epoch 2, so retrying failback against genuine S (epoch 2)
//     MUST succeed and preserve ["before", "during"].
//   - ordinary-back3 / ordinary-back4: after lost-request / lost-reply without
//     rollback, a genuine S still demoted at epoch 3 OR undone to primary at epoch 4
//     with a new write ("fresh4") MUST still be able to switch back cleanly.
func TestHARestartTwoProcessFailbackUndoEpochFloor(t *testing.T) {
	type subCase struct {
		name            string
		dropPromote     bool // also drop outbound /api/ha/promote reply
		dropBeforeDemot bool // drop /api/ha/demote request before delivery (before-demote.log)
		undoDropPhase   string // "request" or "reply" on /api/ha/undo
		rollbackS       bool // restore S to writable epoch-2 snapshot after undo fault
		writeFresh4     bool // write "fresh4" on undone S (epoch 4) before retry
		wantEpoch       uint64
	}
	cases := []subCase{
		{name: "ordinary-lost-reply", undoDropPhase: "reply", rollbackS: true},
		{name: "ordinary-lost-request", undoDropPhase: "request", rollbackS: true},
		{name: "lost-reply", dropPromote: true, undoDropPhase: "reply", rollbackS: true},
		{name: "lost-request", dropPromote: true, undoDropPhase: "request", rollbackS: true},
		{name: "before-demote", dropBeforeDemot: true, wantEpoch: 3},
		{name: "ordinary-back3", undoDropPhase: "request", wantEpoch: 3},
		{name: "ordinary-back4", undoDropPhase: "reply", writeFresh4: true, wantEpoch: 5},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newE2ETwoProcRig(t)
			rig.putConv("p", "before", "primary-before", 1700000100, 1, 0, 1)
			rig.syncPair()

			// Step 1: drill P -> S (optionally dropping the promote reply).
			if tc.dropPromote {
				var dropped atomic.Bool
				rig.mu.Lock()
				rig.relayHook = func(role, phase, path string) bool {
					if role == "s" && phase == "reply" && path == "/api/ha/promote" && dropped.CompareAndSwap(false, true) {
						rig.mu.Lock()
						rig.cutID++
						rig.partitionUntil = time.Now().Add(400 * time.Millisecond)
						rig.mu.Unlock()
						return true
					}
					return false
				}
				rig.mu.Unlock()
			}
			code, body := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
			if tc.dropPromote {
				if code == http.StatusOK {
					t.Fatalf("expected drill with dropped promote reply to fail, got 200 %v", body)
				}
			} else if code != http.StatusOK {
				t.Fatalf("initial drill = %d %v, want 200", code, body)
			}
			rig.waitWriter("s", 15*time.Second)

			// Clear relay hook and snapshot S's writable epoch-2 directory ("before" only).
			rig.mu.Lock()
			rig.relayHook = nil
			rig.partitionUntil = time.Time{}
			rig.mu.Unlock()
			rig.kill("s")
			sDir := filepath.Join(rig.root, "s")
			sEpoch2Snap := filepath.Join(rig.root, "s-writable-epoch2-snap")
			copyDirRecursiveForTest(t, sDir, sEpoch2Snap)

			// Restart S and write "during" (S now holds ["before", "during"]).
			rig.spawn("s")
			rig.waitWriter("s", 15*time.Second)
			rig.putConv("s", "during", "standby-newer-row", 1700000200, 2, 0, 2)

			// Step 2: arm the case-specific failback fault.
			var pExecGen0 int
			if st, ok := rig.state("p"); ok {
				pExecGen0 = st.ExecGen
			}
			var demoteDropped atomic.Bool
			var claimDropped atomic.Bool
			var undoDropped atomic.Bool
			var pInstalled atomic.Bool

			rig.mu.Lock()
			rig.relayHook = func(role, phase, path string) bool {
				if tc.dropBeforeDemot {
					if role == "s" && phase == "request" && path == "/api/ha/demote" && demoteDropped.CompareAndSwap(false, true) {
						rig.mu.Lock()
						rig.cutID++
						rig.partitionUntil = time.Now().Add(450 * time.Millisecond)
						rig.mu.Unlock()
						return true
					}
					return false
				}
				if pInstalled.Load() && role == "s" && phase == "request" && path == haSwitchPath && claimDropped.CompareAndSwap(false, true) {
					return true
				}
				if claimDropped.Load() && role == "s" && phase == tc.undoDropPhase && path == haUndoPath && undoDropped.CompareAndSwap(false, true) {
					return true
				}
				return false
			}
			rig.mu.Unlock()

			// Watch for P entering post-exec failback resume (exec_gen increments)
			// so the hook drops the FIRST post-exec /api/ha/switch claim and then
			// drops /api/ha/undo (request or reply).
			stopWatch := make(chan struct{})
			if !tc.dropBeforeDemot {
				go func() {
					tk := time.NewTicker(10 * time.Millisecond)
					defer tk.Stop()
					for {
						select {
						case <-stopWatch:
							return
						case <-tk.C:
							if raw, err := os.ReadFile(filepath.Join(rig.root, "p", haLocalStateFileName)); err == nil {
								var ls HALocalState
								if json.Unmarshal(raw, &ls) == nil && ls.Pending != nil && ls.Pending.Stage == "failback_installed" {
									pInstalled.Store(true)
									return
								}
							}
						}
					}
				}()
			}

			_, _ = rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})

			if tc.dropBeforeDemot {
				if !demoteDropped.Load() {
					t.Fatal("expected /api/ha/demote request to be dropped")
				}
				time.Sleep(600 * time.Millisecond)
			} else {
				// Wait for P to exec, hit the dropped first claim, enter undoFailback,
				// void Installed, and hit the dropped /api/ha/undo.
				deadline := time.Now().Add(20 * time.Second)
				for time.Now().Before(deadline) {
					if undoDropped.Load() {
						// Also confirm P persisted failback_uncertain with Installed == nil.
						if raw, err := os.ReadFile(filepath.Join(rig.root, "p", haLocalStateFileName)); err == nil {
							var ls HALocalState
							if json.Unmarshal(raw, &ls) == nil && ls.Pending != nil && ls.Pending.Stage == "failback_uncertain" && ls.Installed == nil {
								break
							}
						}
					}
					time.Sleep(25 * time.Millisecond)
				}
				close(stopWatch)
				if !undoDropped.Load() {
					ps, _ := rig.state("p")
					ss, _ := rig.state("s")
					t.Fatalf("did not observe undo drop (pInstalled=%v claimDropped=%v exec0=%d p=%+v s=%+v)",
						pInstalled.Load(), claimDropped.Load(), pExecGen0, ps, ss)
				}
				// Wait briefly for stayUncertain to finish on P and undo to finish on S (for lost-reply).
				time.Sleep(350 * time.Millisecond)
			}

			rig.mu.Lock()
			rig.relayHook = nil
			rig.partitionUntil = time.Time{}
			rig.mu.Unlock()

			// Verify old Installed receipt was durably voided before /api/ha/undo!
			if !tc.dropBeforeDemot {
				raw, err := os.ReadFile(filepath.Join(rig.root, "p", haLocalStateFileName))
				if err != nil {
					t.Fatalf("read P local state: %v", err)
				}
				var ls HALocalState
				if err := json.Unmarshal(raw, &ls); err != nil {
					t.Fatalf("decode P local state: %v", err)
				}
				if ls.Installed != nil {
					t.Fatalf("expected Installed receipt to be voided before /api/ha/undo, got %+v", ls.Installed)
				}
				if ls.Pending == nil || ls.Pending.Stage != "failback_uncertain" || ls.Pending.Epoch != 3 {
					t.Fatalf("expected Pending{Epoch:3, Stage:failback_uncertain}, got %+v", ls.Pending)
				}
			}

			// Optional step 3: roll S back to writable epoch-2 snapshot OR write fresh4 on undone S.
			sNewestBackup := filepath.Join(rig.root, "s-newest-backup")
			if tc.rollbackS {
				rig.kill("s")
				if err := os.Rename(sDir, sNewestBackup); err != nil {
					t.Fatalf("stash newest S: %v", err)
				}
				copyDirRecursiveForTest(t, sEpoch2Snap, sDir)
				rig.spawn("s")
				rig.waitWriter("s", 15*time.Second)
			} else if tc.writeFresh4 {
				rig.waitWriter("s", 15*time.Second)
				rig.putConv("s", "fresh4", "written-after-undo-epoch4", 1700000300, 3, 0, 3)
			}

			// Restart P to ensure the epoch floor survives ordinary restarts!
			rig.kill("p")
			rig.spawn("p")
			rig.waitReady("p", 15*time.Second)
			time.Sleep(300 * time.Millisecond)

			if tc.rollbackS {
				// Retrying failback against rolled-back epoch-2 S MUST return 409 across restarts,
				// keep P closed (503 on business writes), and preserve ["before", "during"] on P!
				for attempt := 1; attempt <= 2; attempt++ {
					retryCode, retryBody := rig.call("p", http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
					if retryCode != http.StatusConflict {
						t.Fatalf("REPRODUCED Round-4 P0 (%s attempt %d): failback against rolled-back epoch-2 S returned %d %v, want 409",
							tc.name, attempt, retryCode, retryBody)
					}
					pSt, _ := rig.state("p")
					if pSt.Writer {
						t.Fatalf("REPRODUCED Round-4 P0 (%s): P reopened writes against rolled-back S: %+v", tc.name, pSt)
					}
					writeCode, _ := rig.call("p", http.MethodPost, "/e2e/conv", map[string]any{
						"chat": "blocked-post", "preview": "should-fail", "last_at": 1700000400,
					})
					if writeCode != http.StatusServiceUnavailable {
						t.Fatalf("expected 503 on fenced P write, got %d", writeCode)
					}
					disk, _ := rig.getConvs("p")
					if _, ok := disk["mock:before"]; !ok {
						t.Fatalf("P lost 'before' row: %+v", disk)
					}
					if _, ok := disk["mock:during"]; !ok {
						t.Fatalf("REPRODUCED Round-4 P0 (%s): P lost 'during' row! disk=%+v", tc.name, disk)
					}
					// Restart both hubs before the second retry to verify restart persistence.
					if attempt == 1 {
						rig.kill("s")
						rig.spawn("s")
						rig.waitReady("s", 15*time.Second)
						rig.kill("p")
						rig.spawn("p")
						rig.waitReady("p", 15*time.Second)
						time.Sleep(250 * time.Millisecond)
					}
				}

				// Swap back the genuine newest S (epoch 3 standby or epoch 4 primary) and verify
				// failback now succeeds and keeps ["before", "during"]!
				rig.kill("s")
				if err := os.RemoveAll(sDir); err != nil {
					t.Fatalf("remove stale S: %v", err)
				}
				if err := os.Rename(sNewestBackup, sDir); err != nil {
					t.Fatalf("restore newest S: %v", err)
				}
				rig.spawn("s")
				rig.waitReady("s", 15*time.Second)
				time.Sleep(250 * time.Millisecond)

				pFinal := rig.triggerFailbackAndWait()
				if !pFinal.Writer || pFinal.Role != "primary" {
					t.Fatalf("expected P to become primary after restoring genuine S: %+v", pFinal)
				}
				disk, mem := rig.getConvs("p")
				for _, id := range []string{"before", "during"} {
					if _, ok := disk["mock:"+id]; !ok {
						t.Fatalf("P missing %q on disk after genuine failback: %+v", id, disk)
					}
					if _, ok := mem["mock:"+id]; !ok {
						t.Fatalf("P missing %q in mem after genuine failback: %+v", id, mem)
					}
				}
			} else {
				// Genuine S (before-demote at epoch 2, ordinary-back3 at epoch 3,
				// or ordinary-back4 at epoch 4 with fresh4) MUST succeed on retry!
				pFinal := rig.triggerFailbackAndWait()
				if !pFinal.Writer || pFinal.Role != "primary" {
					t.Fatalf("%s: expected P to become writer, got %+v", tc.name, pFinal)
				}
				if tc.wantEpoch > 0 && pFinal.Epoch < tc.wantEpoch {
					t.Fatalf("%s: P epoch = %d, want >= %d", tc.name, pFinal.Epoch, tc.wantEpoch)
				}
				disk, mem := rig.getConvs("p")
				want := []string{"before", "during"}
				if tc.writeFresh4 {
					want = append(want, "fresh4")
				}
				for _, id := range want {
					if _, ok := disk["mock:"+id]; !ok {
						t.Fatalf("%s: P missing %q on disk: %+v", tc.name, id, disk)
					}
					if _, ok := mem["mock:"+id]; !ok {
						t.Fatalf("%s: P missing %q in mem: %+v", tc.name, id, mem)
					}
				}
			}

			rig.mu.Lock()
			dual := rig.dualWrites
			rig.mu.Unlock()
			if dual != 0 {
				t.Fatalf("%s: monitor detected %d dual-writer samples!", tc.name, dual)
			}
		})
	}
}
