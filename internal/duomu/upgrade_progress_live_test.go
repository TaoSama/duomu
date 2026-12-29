package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// TestUpgradeProgress_LiveServerHarness spins up a real isolated Hub Server
// (real SQLite herd.db, real SSE /api/events, real /api/update forwarding, real
// web/ assets, 1 Primary Hub + 3 online remote nodes + 1 offline node) when
// DUOMU_UPGRADE_LIVE_HARNESS=1 is set, for multi-browser Playwright E2E.
func TestUpgradeProgress_LiveServerHarness(t *testing.T) {
	if os.Getenv("DUOMU_UPGRADE_LIVE_HARNESS") != "1" {
		t.Skip("set DUOMU_UPGRADE_LIVE_HARNESS=1 to launch live multi-browser harness")
	}
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"

	origVer, origURL, origExe, origExec := version, releaseRepoURL, executablePath, execUpdated
	version = oldVer
	t.Cleanup(func() {
		version, releaseRepoURL, executablePath, execUpdated = origVer, origURL, origExe, origExec
		if !selfUpdateMu.TryLock() {
			selfUpdateMu.Unlock()
		} else {
			selfUpdateMu.Unlock()
		}
	})

	dataDir := t.TempDir()
	db, err := openDB(filepath.Join(dataDir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	token := "live-verify-admin-token"
	hA, hB, hC, hD := hashToken("tok-a"), hashToken("tok-b"), hashToken("tok-c"), hashToken("tok-d")
	auths := &Auth{
		master: token,
		devices: map[string]*Device{
			hA: {ID: "node-alpha", Name: "node-alpha", Kind: "machine", Hash: hA},
			hB: {ID: "node-beta", Name: "node-beta", Kind: "machine", Hash: hB},
			hC: {ID: "node-gamma", Name: "node-gamma", Kind: "machine", Hash: hC},
			hD: {ID: "node-delta", Name: "node-delta", Kind: "machine", Hash: hD},
		},
	}

	fh := newFakeHerdr(t)
	fh.add("w1", "work", "duomu", "claude", dataDir)
	h := newHerdr("/nonexistent-herdr.sock", "hub-primary", dataDir)
	h.local.conn = &herdrConn{dial: fh.dial}
	h.local.Online = true
	h.local.Version = oldVer

	var ctrlMu sync.Mutex
	releaseCh := map[string]chan struct{}{}
	failNext := map[string]string{}
	getReleaseCh := func(id string) chan struct{} {
		ctrlMu.Lock()
		defer ctrlMu.Unlock()
		if releaseCh[id] == nil {
			releaseCh[id] = make(chan struct{})
		}
		return releaseCh[id]
	}

	// Mock release server for Hub self-update.
	exe := filepath.Join(dataDir, "duomu")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho duomu "+oldVer+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	newScript := "#!/bin/sh\necho duomu " + newVer + "\n"
	sum := sha256.Sum256([]byte(newScript))
	asset := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH
	var relSrv *httptest.Server
	relSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			w.Header().Set("Location", relSrv.URL+"/releases/tag/"+newVer)
			w.WriteHeader(http.StatusFound)
		case "/releases/download/" + newVer + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
		case "/releases/download/" + newVer + "/" + asset:
			<-getReleaseCh("")
			_, _ = w.Write([]byte(newScript))
		default:
			http.NotFound(w, r)
		}
	}))
	defer relSrv.Close()
	releaseRepoURL = relSrv.URL
	executablePath = func() (string, error) { return exe, nil }
	execUpdated = func(string) {}
	latestRel.Lock()
	latestRel.tag = newVer
	latestRel.checked = time.Now()
	latestRel.Unlock()

	makeNodeSrv := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/update" && r.Method == http.MethodPost {
				ctrlMu.Lock()
				errMsg := failNext[id]
				delete(failNext, id)
				ctrlMu.Unlock()
				if errMsg != "" {
					writeJSON(w, 502, map[string]any{"error": errMsg})
					return
				}
				<-getReleaseCh(id)
				writeJSON(w, 200, map[string]any{"ok": true, "from": oldVer, "version": newVer})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true})
		}))
	}
	nodeSrvs := map[string]*httptest.Server{
		"node-alpha": makeNodeSrv("node-alpha"),
		"node-beta":  makeNodeSrv("node-beta"),
		"node-gamma": makeNodeSrv("node-gamma"),
	}
	for _, ns := range nodeSrvs {
		defer ns.Close()
	}

	buildSrv := func(boot time.Time) *Server {
		srv := &Server{
			herdr:  h,
			auths:  auths,
			token:  token,
			web:    os.DirFS("../../web"),
			bootAt: boot,
		}
		sp := &Super{s: srv, db: db, st: &State{}, subs: map[chan struct{}]bool{}}
		srv.sup = sp
		srv.ha = newHAManager(srv, db, dataDir, HAOptions{})
		return srv
	}

	var curMu sync.RWMutex
	curSrv := buildSrv(time.Now().Add(-time.Minute))
	curHandler := curSrv.Routes()
	defer func() {
		curMu.RLock()
		curSrv.connExpiry.stopAll()
		curMu.RUnlock()
	}()

	remoteMachines := map[string]*Machine{}
	for _, id := range []string{"node-alpha", "node-beta", "node-gamma"} {
		m := &Machine{
			ID:      id,
			Name:    id,
			Online:  true,
			Version: oldVer,
			conn:    &herdrConn{dial: fh.dial},
			client:  &http.Client{Transport: httpForwardTransport(nodeSrvs[id].URL)},
			snap:    &listSnap{},
		}
		h.attach(m)
		curSrv.sup.nodeConnected(m.ID, m.Name, m.epoch, time.Now().Add(-time.Minute))
		remoteMachines[id] = m
	}

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		curMu.RLock()
		handler := curHandler
		curMu.RUnlock()
		handler.ServeHTTP(w, r)
	}))
	defer hubSrv.Close()

	doneCh := make(chan struct{})
	ctrlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ctrl/release-download":
			id := r.URL.Query().Get("machine")
			ctrlMu.Lock()
			if ch := releaseCh[id]; ch != nil {
				close(ch)
				releaseCh[id] = nil
			} else {
				ch := make(chan struct{})
				close(ch)
				releaseCh[id] = ch
			}
			ctrlMu.Unlock()
			if id != "" {
				h.mu.RLock()
				var beforeEp uint64
				if m := remoteMachines[id]; m != nil {
					beforeEp = m.epoch
				}
				h.mu.RUnlock()
				go func(mid string, ep0 uint64) {
					time.Sleep(120 * time.Millisecond)
					curMu.RLock()
					s := curSrv
					curMu.RUnlock()
					h.mu.Lock()
					if m := remoteMachines[mid]; m != nil && m.epoch == ep0 {
						m.Online = false
						ep := m.epoch
						h.mu.Unlock()
						s.sup.nodeDisconnected(mid, ep, time.Now())
					} else {
						h.mu.Unlock()
					}
					h.listsChanged()
				}(id, beforeEp)
			}
			writeJSON(w, 200, map[string]any{"ok": true})
		case "/ctrl/fail-next":
			id := r.URL.Query().Get("machine")
			msg := r.URL.Query().Get("msg")
			ctrlMu.Lock()
			failNext[id] = msg
			ctrlMu.Unlock()
			writeJSON(w, 200, map[string]any{"ok": true})
		case "/ctrl/reconnect":
			id := r.URL.Query().Get("machine")
			ver := r.URL.Query().Get("version")
			curMu.RLock()
			s := curSrv
			curMu.RUnlock()
			h.mu.Lock()
			if m := remoteMachines[id]; m != nil {
				m.Online = true
				m.Version = ver
				m.epoch++
				ep := m.epoch
				h.mu.Unlock()
				h.attach(m)
				s.sup.nodeConnected(id, m.Name, ep, time.Now())
				s.onMachineUpgradeReconcile(id)
			} else {
				h.mu.Unlock()
			}
			h.listsChanged()
			writeJSON(w, 200, map[string]any{"ok": true})
		case "/ctrl/restart-hub":
			ver := r.URL.Query().Get("version")
			version = ver
			h.mu.Lock()
			h.local.Version = ver
			// Simulate real Hub reboot: remote tunnels detach and trickle back in.
			for k := range h.remote {
				delete(h.remote, k)
			}
			h.mu.Unlock()
			if !selfUpdateMu.TryLock() {
				selfUpdateMu.Unlock()
			} else {
				selfUpdateMu.Unlock()
			}
			next := buildSrv(time.Now())
			nextHandler := next.Routes()
			curMu.Lock()
			old := curSrv
			curSrv = next
			curHandler = nextHandler
			curMu.Unlock()
			old.beginRestart("upgrade")
			old.connExpiry.stopAll()
			h.listsChanged()
			writeJSON(w, 200, map[string]any{"ok": true, "version": ver})
		case "/ctrl/quit":
			writeJSON(w, 200, map[string]any{"ok": true})
			select {
			case <-doneCh:
			default:
				close(doneCh)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ctrlSrv.Close()

	fmt.Printf("HARNESS_READY url=%s ctrl=%s token=%s\n", hubSrv.URL, ctrlSrv.URL, token)
	select {
	case <-doneCh:
	case <-time.After(3 * time.Minute):
		t.Fatal("harness timed out")
	}
}
