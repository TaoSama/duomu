package duomu

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const handoverNode = "router-node"

type haRouterRig struct {
	primary, standby *testHAHub
	client           *http.Client
	node             string
}

// Exercise the real HA push, promotion, reverse pull and DB replacement.
// Drive each router tick explicitly so every intermediate tree is observable.
func newHARouterRig(t *testing.T) *haRouterRig {
	t.Helper()
	return newHARouterRigWith(t, nil)
}

func newHARouterRigWith(t *testing.T, wrap func(http.Handler) http.Handler) *haRouterRig {
	t.Helper()
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	t.Setenv("COLLIE_HOME", home)
	srv := &Server{node: true, home: home}
	handler := srv.NodeRoutes()
	if wrap != nil {
		handler = wrap(handler)
	}
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	target, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	token := randomToken()
	a := newTestHAHub(t, "primary", randomToken(), HAOptions{PeerToken: token})
	b := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PeerToken: token, PrimaryURL: a.ts.URL})
	r := &haRouterRig{a, b, &http.Client{Transport: rewriteHost{target.Host}}, nodeRouterDir()}
	t.Cleanup(func() { stopRouterDeletionWatch(r.node) })
	for _, h := range []*testHAHub{a, b} {
		st, err := loadState(h.ha.db)
		if err != nil {
			t.Fatal(err)
		}
		sp := &Super{s: h.srv, dir: h.dir, db: h.ha.db, st: st, bin: "duomu"}
		h.srv.setSuper(sp)
		t.Cleanup(func() { h.srv.currentSuper().releaseHubLiveLock() })
	}
	a.addWorkingMachine(handoverNode, handoverNode, "linux/amd64", true, r.client)
	sp := a.srv.currentSuper()
	sp.st.Settings.RouterMachine = handoverNode
	sp.st.Settings.DreamAt = "off"
	if err := saveState(sp.db, sp.st, nil); err != nil {
		t.Fatal(err)
	}
	sp.setRouterOn(handoverNode, "")
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *haRouterRig) api(t *testing.T, method, path string, body map[string]any) {
	t.Helper()
	if code, resp := r.primary.doJSON(t, method, "/api/ha/"+path, body); code != http.StatusOK {
		t.Fatalf("%s %s: %d %v", method, path, code, resp)
	}
}

func (r *haRouterRig) pair(t *testing.T) {
	t.Helper()
	r.api(t, "POST", "warm", map[string]any{"name": "standby", "url": r.standby.ts.URL, "enable": true})
	r.api(t, "PUT", "grace", map[string]any{"grace_min": 0})
}

func (r *haRouterRig) switchTo(t *testing.T, dst *testHAHub, online bool) *Super {
	t.Helper()
	action := "failback"
	if dst == r.standby {
		action = "drill"
		r.api(t, "POST", "health-check", map[string]any{})
	}
	r.api(t, "POST", "failover", map[string]any{"action": action})
	sp := dst.srv.currentSuper()
	waitSearchBackfillEnd(t, sp)
	if got := sp.routerOn(); got != handoverNode {
		t.Fatalf("%s: router_on=%q", action, got)
	}
	if online {
		dst.setWorkingMachine(&Machine{ID: handoverNode, Name: handoverNode, Online: true, client: r.client, Version: version})
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	return sp
}

// Disconnect before the final pre-fence sync. The next owner will have to
// reconcile the outstanding receipt or offline changes after reconnect.
func disconnectHandoverNode(h *testHAHub) {
	fleet := h.srv.herdr
	fleet.mu.Lock()
	defer fleet.mu.Unlock()
	delete(fleet.remote, handoverNode)
}

func checkHandoverFile(t *testing.T, dir, p string, want []byte) {
	t.Helper()
	if b := readTestFile(t, dir, p); !bytes.Equal(b, want) {
		t.Fatalf("%s/%s: got %.32q (%d bytes), want %.32q (%d bytes)", dir, p, b, len(b), want, len(want))
	}
}

// Promotion can start a background listing before the router node reconnects.
// Exercise the same list path explicitly, independent of scheduler timing.
func TestHARouterHandoverHerdrLists(t *testing.T) {
	r := newHARouterRig(t)
	check := func(h *testHAHub, id string) {
		t.Helper()
		_, answered, err := h.srv.herdr.AgentsListed(t.Context(), id)
		if err != nil || !answered[id] {
			t.Fatalf("agent.list on %q: answered=%v err=%v", id, answered, err)
		}
	}
	check(r.standby, "")
	check(r.primary, handoverNode)
	r.pair(t)
	r.switchTo(t, r.standby, true)
	check(r.standby, "")
	check(r.standby, handoverNode)
}

func TestHARouterHandoverMemory(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	files := map[string][]byte{
		"memory/instructions.md":   []byte("persisted human instructions"),
		"memory/notes/index.md":    []byte("# Notes\n- alpha"),
		"memory/tasks/open.md":     []byte("open"),
		"memory/tasks/done/old.md": []byte("closed"),
		"memory/ledger.json":       []byte("{}"),
		"wb/snapshot.md":           []byte("daily"),
	}
	for i := range 2000 {
		files[fmt.Sprintf("memory/notes/n%04d.md", i)] = fmt.Appendf(nil, "note %d", i)
	}
	for p, body := range files {
		writeTestFile(t, a.routerDir(), p, body)
	}
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	// The new hub must already be complete before the node can repair it.
	for p, body := range files {
		checkHandoverFile(t, b.routerDir(), p, body)
	}
	mustSyncRouter(t, b)
	for p, body := range files {
		checkHandoverFile(t, r.node, p, body)
	}
	a = r.switchTo(t, r.primary, true)
	mustSyncRouter(t, a)
	for _, dir := range []string{r.node, a.routerDir()} {
		for p, body := range files {
			checkHandoverFile(t, dir, p, body)
		}
	}
}

func TestHARouterHandoverNodeChanges(t *testing.T) {
	for _, mode := range []string{"before-first-sync", "during", "unsynced", "no-base", "twice", "preseeded", "both", "full"} {
		t.Run(mode, func(t *testing.T) {
			r := newHARouterRig(t)
			a := r.primary.srv.currentSuper()
			const note = "memory/notes/original.md"
			const added = "memory/notes/new.md"
			const removed = "memory/notes/removed.md"
			for _, path := range []string{note, removed} {
				writeTestFile(t, a.routerDir(), path, []byte("old"))
			}
			mustSyncRouter(t, a)
			if mode == "preseeded" || mode == "both" || mode == "full" {
				for _, path := range []string{note, removed} {
					writeTestFile(t, r.standby.srv.currentSuper().routerDir(), path, []byte("old"))
				}
			}
			if mode == "no-base" {
				a.saveSyncBase(handoverNode, nil)
				disconnectHandoverNode(r.primary)
			}
			r.pair(t)
			b := r.switchTo(t, r.standby, true)
			if mode == "no-base" && len(b.loadSyncBase(handoverNode)) != 0 {
				t.Fatal("unexpected baseline before first contact")
			}
			if mode != "before-first-sync" && mode != "no-base" && mode != "preseeded" && mode != "both" {
				mustSyncRouter(t, b)
			}
			if mode == "full" {
				a = r.switchTo(t, r.primary, true)
				mustSyncRouter(t, a)
				for _, dir := range []string{a.routerDir(), r.node} {
					checkHandoverFile(t, dir, note, []byte("old"))
					checkHandoverFile(t, dir, removed, []byte("old"))
				}
				return
			}
			writeTestFile(t, r.node, note, []byte("new"))
			writeTestFile(t, r.node, added, []byte("created"))
			if err := os.Remove(filepath.Join(r.node, removed)); err != nil {
				t.Fatal(err)
			}
			if mode == "unsynced" {
				disconnectHandoverNode(r.standby)
			} else {
				mustSyncRouter(t, b)
			}
			if mode == "both" {
				writeTestFile(t, a.routerDir(), note, []byte("new"))
				writeTestFile(t, a.routerDir(), added, []byte("created"))
			}
			a = r.switchTo(t, r.primary, true)
			mustSyncRouter(t, a)
			if mode == "twice" {
				b = r.switchTo(t, r.standby, true)
				mustSyncRouter(t, b)
				a = r.switchTo(t, r.primary, true)
				mustSyncRouter(t, a)
			}
			for _, dir := range []string{a.routerDir(), r.node} {
				checkHandoverFile(t, dir, added, []byte("created"))
				if mode == "no-base" {
					// No common generation can authorize a deletion or identify
					// the newer writer. Both bodies must remain recoverable.
					checkHandoverVersions(t, dir, note, "old", "new")
					checkHandoverFile(t, dir, removed, []byte("old"))
					continue
				}
				checkHandoverFile(t, dir, note, []byte("new"))
				if _, err := os.Stat(filepath.Join(dir, removed)); !os.IsNotExist(err) {
					t.Fatalf("%s/%s resurrected, stat: %v", dir, removed, err)
				}
			}
		})
	}
}

// Neither the first successful tick nor the passage of time may allow an
// incomplete tree to take over. Advance one interval at a time without sleeps.
func TestHARouterHandoverTickMatrix(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		offline  bool
	}{
		{"instant", 0, false}, {"minute", time.Minute, false}, {"long", 10 * time.Minute, false}, {"offline", 2 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHARouterRig(t)
			a := r.primary.srv.currentSuper()
			const name = "memory/notes/tick.md"
			body := []byte("keep")
			writeTestFile(t, a.routerDir(), name, body)
			mustSyncRouter(t, a)
			r.pair(t)
			b := r.switchTo(t, r.standby, !tc.offline && tc.interval > 0)
			for elapsed := time.Duration(0); elapsed < tc.interval; elapsed += routerSyncEvery {
				err := b.syncRouter(t.Context())
				if tc.offline {
					if err == nil || !strings.Contains(err.Error(), "machine_offline") {
						t.Fatalf("offline sync: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				checkHandoverFile(t, r.node, name, body)
				checkHandoverFile(t, b.routerDir(), name, body)
			}
			a = r.switchTo(t, r.primary, true)
			mustSyncRouter(t, a)
			checkHandoverFile(t, r.node, name, body)
			checkHandoverFile(t, a.routerDir(), name, body)
		})
	}
}

func TestHARouterHandoverLarge(t *testing.T) {
	r := newHARouterRig(t)
	const name = "memory/notes/large.md"
	a := r.primary.srv.currentSuper()
	body := bytes.Repeat([]byte("data"), (1<<18)+1)
	writeTestFile(t, a.routerDir(), name, body)
	mustSyncRouter(t, a)
	checkHandoverFile(t, r.node, name, body)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	checkHandoverFile(t, b.routerDir(), name, body)
	body[len(body)-1] = 'X'
	writeTestFile(t, r.node, name, body)
	mustSyncRouter(t, b)
	checkHandoverFile(t, b.routerDir(), name, body)
	a = r.switchTo(t, r.primary, true)
	checkHandoverFile(t, a.routerDir(), name, body)
	mustSyncRouter(t, a)
	checkHandoverFile(t, r.node, name, body)
}

func TestHARouterHandoverThreeWriters(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	const shared = "memory/notes/shared.md"
	const prefix = "memory/notes/"
	for _, owner := range []string{"a", "b", "node"} {
		for _, op := range []string{"edit", "remove"} {
			writeTestFile(t, a.routerDir(), prefix+owner+"-"+op, []byte("base"))
		}
	}
	writeTestFile(t, a.routerDir(), shared, []byte("base"))
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	mustSyncRouter(t, b)
	// Simulate independent edits while the original hub is fenced.
	for owner, dir := range map[string]string{"a": a.routerDir(), "b": b.routerDir(), "node": r.node} {
		writeTestFile(t, dir, shared, []byte(owner))
		writeTestFile(t, dir, prefix+owner+"-new", []byte(owner))
		writeTestFile(t, dir, prefix+owner+"-edit", []byte(owner))
		if err := os.Remove(filepath.Join(dir, prefix+owner+"-remove")); err != nil {
			t.Fatal(err)
		}
	}
	mustSyncRouter(t, b)
	a = r.switchTo(t, r.primary, true)
	mustSyncRouter(t, a)
	mustSyncRouter(t, a)
	checkTree := func(dir string) {
		t.Helper()
		checkHandoverVersions(t, dir, shared, "a", "b", "node")
		for _, owner := range []string{"a", "b", "node"} {
			checkHandoverFile(t, dir, prefix+owner+"-new", []byte(owner))
			checkHandoverFile(t, dir, prefix+owner+"-edit", []byte(owner))
			if _, err := os.Stat(filepath.Join(dir, prefix+owner+"-remove")); !os.IsNotExist(err) {
				t.Errorf("removal by %s lost in %s: stat %v", owner, dir, err)
			}
		}
	}
	checkTree(a.routerDir())
	checkTree(r.node)
	// Reusing the old standby must not resurrect its stale copy of a file
	// removed on the other hub, even before the next node connection.
	b = r.switchTo(t, r.standby, true)
	checkTree(b.routerDir())
	mustSyncRouter(t, b)
	a = r.switchTo(t, r.primary, true)
	mustSyncRouter(t, a)
	checkTree(a.routerDir())
	checkTree(r.node)
}

func checkHandoverVersions(t *testing.T, dir, name string, want ...string) {
	t.Helper()
	seen := map[string]bool{string(readTestFile(t, dir, name)): true}
	paths, err := filepath.Glob(filepath.Join(dir, ".conflicts", "*", name))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		v, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		seen[string(v)] = true
	}
	for _, body := range want {
		if !seen[body] {
			t.Errorf("lost %q version of %s in %s, retained %v", body, name, dir, seen)
		}
	}
}
