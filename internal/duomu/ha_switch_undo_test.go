package duomu

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (r *keysRig) writers(t *testing.T) (names []string) {
	t.Helper()
	for _, h := range []*testHAHub{r.primary, r.standby} {
		code, _ := h.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"})
		if code != http.StatusServiceUnavailable { // after a restart the test server writes to the old database
			names = append(names, h.ha.primaryName())
		}
	}
	return names
}

func (r *keysRig) tryFailover(t *testing.T, action string) (int, string) {
	t.Helper()
	code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action})
	return code, string(mustMarshalJSON(t, body))
}

func restartTestHub(h *testHAHub) {
	ha := newHAManager(h.srv, h.ha.db, h.dir, h.ha.opts)
	ha.nowFn = h.ha.nowFn
	h.ha, h.srv.ha = ha, ha
}

// heldRequest is one that the network delivers later.
type heldRequest struct {
	method, path string
	header       http.Header
	body         []byte
}

func holdRequest(t *testing.T, req *http.Request) heldRequest {
	t.Helper()
	b, err := io.ReadAll(req.Body)
	if err != nil {
		t.Error(err)
	}
	return heldRequest{req.Method, req.URL.RequestURI(), req.Header.Clone(), b}
}

func (h heldRequest) deliver(to *testHAHub) int {
	req := httptest.NewRequest(h.method, h.path, bytes.NewReader(h.body))
	req.Header = h.header
	w := httptest.NewRecorder()
	to.ts.Config.Handler.ServeHTTP(w, req)
	return w.Code
}

// Each step of a switch fails, and then the standby answers or not. There is
// never more than one hub that takes writes, and one if that can be known.
func TestHASwitchFailsAtEachStep(t *testing.T) {
	const (
		answers = "answers"
		silent  = "does not answer"
		late    = "gets the requests late"
		older   = "has an older version"
	)
	steps := []struct{ action, name, path string }{
		{"drill", "keys", haKeysPath},
		{"drill", "snapshot", "/api/ha/sync/push"},
		{"drill", "uploads", haUploadsPath},
		{"drill", "promotion", "/api/ha/promote"},
		{"promote", "promotion", "/api/ha/promote"},
		{"failback", "keys", haKeysPath},
		{"failback", "demotion", "/api/ha/demote"},
		{"failback", "snapshot", "/api/ha/sync/snapshot"},
		{"failback", "uploads", haUploadsPath},
	}
	for _, step := range steps {
		for _, standby := range []string{answers, silent, late, older} {
			for _, restart := range []string{"", "primary", "standby", "arbiter"} {
				name := strings.Join([]string{step.action, step.name, standby}, "/")
				if restart != "" {
					name += "/with " + restart + map[bool]string{true: "", false: " restarted"}[restart == "arbiter"]
				}
				t.Run(name, func(t *testing.T) {
					leaseURL := ""
					if restart == "arbiter" {
						arbiter := httptest.NewServer(NewHALeaseArbiterHandler("peer", nil, t.TempDir()))
						defer arbiter.Close()
						leaseURL = arbiter.URL
					}
					r := newKeysRigWithLease(t, leaseURL)
					setTestKeys(t, r.primary, "first")
					r.sync(t)
					if step.action == "failback" {
						r.failover(t, "drill")
					}
					check := func(when string, want int) {
						t.Helper()
						if w := r.writers(t); len(w) > 1 || want >= 0 && len(w) != want {
							t.Fatalf("%s: %q take writes, want %d", when, w, want)
						}
					}
					failed := false
					var held []heldRequest
					r.answer = func(w http.ResponseWriter, req *http.Request) bool {
						undo := req.URL.Path == haUndoPath
						switch {
						case req.URL.Path == step.path && !failed:
							failed = true
						case failed && standby == silent:
						case failed && standby == late && undo:
						case undo && standby == older:
							http.Error(w, "", http.StatusMethodNotAllowed)
							return true
						default:
							return false
						}
						if standby == late && req.Method == http.MethodPut {
							held = append(held, holdRequest(t, req))
						}
						http.Error(w, "", http.StatusBadGateway)
						return true
					}
					code, body := r.tryFailover(t, step.action)
					if code == http.StatusOK || !failed {
						t.Fatalf("went through: %d %s", code, body)
					}
					// Before a hub stopped writing, or when nothing was asked of
					// the standby that it might still do.
					known := standby == answers || step.name == "keys" ||
						standby == older && step.action == "drill" && step.name != "promotion"
					// The demotion never came: the standby goes on.
					known = known || step.name == "demotion" && standby != late
					want := -1
					if known {
						want = 1
					}
					check("after the failure", want)
					switch restart {
					case "primary":
						restartTestHub(r.primary)
						if err := r.primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil && standby != silent {
							t.Error(err)
						}
					case "standby":
						restartTestHub(r.standby)
						if err := r.standby.ha.ArbitrateLeaseOnce(t.Context()); err != nil && standby != silent {
							t.Error(err)
						}
					}
					check("after the restart", -1)
					for i, h := range held {
						if i%2 == 0 {
							h.deliver(r.standby) // twice
						}
						h.deliver(r.standby)
						check("after "+h.path+" came late", -1)
					}
					state := fmt.Sprintf("%+v and %+v", r.primary.ha.Status().Failover, r.standby.ha.cfg.LastTransition)

					// The network is fine again, the version is as before.
					r.answer = func(w http.ResponseWriter, req *http.Request) bool {
						if standby == older && req.URL.Path == haUndoPath {
							http.Error(w, "", http.StatusMethodNotAllowed)
							return true
						}
						return false
					}
					must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
					again := "failback"
					if w := r.writers(t); len(w) == 1 && w[0] == r.primary.ha.primaryName() || standby == older && step.action != "failback" {
						again = "drill"
						r.sync(t)
						r.primary.ha.pollActiveStandbyOnce(t.Context())
					}
					if code, body := r.tryFailover(t, again); code != http.StatusOK {
						t.Fatalf("%s after %s: %d %s", again, state, code, body)
					}
					check("after another "+again, 1)
					for _, h := range held { // very late
						h.deliver(r.standby)
						check("after "+h.path+" came very late", 1)
					}
				})
			}
		}
	}
}

// Nothing written on the standby may get lost when a failback breaks off.
func TestHAFailbackBrokenOffKeepsAllWrites(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	r.failover(t, "drill")
	write := func(h *testHAHub, key string) {
		t.Helper()
		if code, body := h.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": key, "val": "kept"}); code != http.StatusOK {
			t.Fatalf("write %s: %d %v", key, code, body)
		}
		must(t, os.MkdirAll(filepath.Join(h.dir, "router", "memory"), 0o700))
		must(t, os.WriteFile(filepath.Join(h.dir, "router", "memory", key+".md"), []byte(key), 0o600))
	}
	write(r.standby, "before")
	for i, path := range []string{"/api/ha/sync/snapshot", haUploadsPath} {
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path != path {
				return false
			}
			http.Error(w, "", http.StatusBadGateway)
			return true
		}
		if code, body := r.tryFailover(t, "failback"); code == http.StatusOK || !strings.Contains(body, "takes writes again") {
			t.Fatalf("%d %s", code, body)
		}
		r.wantWritable(t, r.standby)
		if st := r.primary.ha.Status(); st.Sys != "standby" || st.Failover.State != "standby" {
			t.Errorf("the page says %s, %s", st.Sys, st.Failover.State)
		}
		restartTestHub(r.standby)
		if st := r.standby.ha.routerStatus; st.ReadOnly || st.Error != "" {
			t.Errorf("Router after a restart: %+v", st)
		}
		must(t, r.standby.ha.ArbitrateLeaseOnce(t.Context()))
		write(r.standby, fmt.Sprintf("after%d", i))
	}
	r.answer = nil
	r.failover(t, "failback")
	r.wantWritable(t, r.primary)
	for _, key := range []string{"before", "after0", "after1"} {
		if got := testKVGet(r.primary.ha.db, key); got != "kept" {
			t.Errorf("%s is %q", key, got)
		}
		assertFileExists(t, filepath.Join(r.primary.dir, "router", "memory", key+".md"), true)
	}
}

func TestHAUndoRefusesOtherEpochs(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	s := r.standby
	epoch := s.ha.cfg.Lease.Epoch
	ask := func(what string, epoch uint64) int {
		t.Helper()
		code, _ := s.doJSONWithBearer(t, http.MethodPut, haUndoPath, "peer", haUndoRequest{What: what, Epoch: epoch})
		return code
	}
	if code := ask(haUndoDemote, epoch); code == http.StatusOK {
		t.Fatal("a standby that never took writes starts to")
	}
	for range 2 {
		if code := ask(haUndoPromote, epoch+1); code != http.StatusOK {
			t.Fatalf("rule out a promotion: %d", code)
		}
		restartTestHub(s)
	}
	if code := ask(haUndoPromote, epoch); code != http.StatusConflict {
		t.Errorf("an earlier epoch: %d", code)
	}
	for e := epoch; e <= epoch+2; e++ {
		if _, err := s.ha.PromoteLocal(e, "drill", "", ""); err == nil {
			t.Fatalf("promoted at %d", e)
		}
	}
	r.wantWritable(t, r.primary)

	r.primary.ha.cfg.Lease.Epoch = epoch + 1 // as after a drill that failed
	r.failover(t, "drill")
	demote := func(epoch uint64) {
		t.Helper()
		if _, err := s.ha.DemoteLocal(epoch, "failback", "hub-primary"); err != nil {
			t.Fatal(err)
		}
	}
	e := s.ha.cfg.Lease.Epoch + 1
	demote(e)
	demote(e + 2) // the primary tried again
	if code := ask(haUndoDemote, e); code != http.StatusConflict || s.ha.Role() != "standby" {
		t.Fatalf("an earlier demotion undone: %d", code)
	}
	for range 2 {
		if code := ask(haUndoDemote, e+2); code != http.StatusOK || s.ha.Role() != "primary" {
			t.Fatalf("the demotion not undone: %d", code)
		}
	}
	demote(e + 4)
	if code := ask(haUndoDemote, e+2); code != http.StatusConflict || s.ha.Role() != "standby" {
		t.Fatalf("came late and undid a later demotion: %d", code)
	}
}

// A snapshot leaves nothing behind that keeps later leases from committing.
func TestHASnapshotKeepsTheCommitLease(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	m := &haManager{db: db}
	m.cfg.Lease.Epoch = 1
	m.setCommitLeaseLocked(m.now().Add(time.Hour))
	write := func() error {
		_, err := db.Exec("INSERT INTO kv(k, v) VALUES('k', 'v') ON CONFLICT(k) DO UPDATE SET v = excluded.v")
		return err
	}
	must(t, write())
	if _, err := db.Exec("VACUUM INTO ?", filepath.Join(t.TempDir(), "copy.db")); err != nil {
		t.Fatal(err)
	}
	m.setCommitLeaseLocked(time.Time{})
	if write() == nil {
		t.Fatal("wrote without a lease")
	}
	if _, err := db.Exec("VACUUM INTO ?", filepath.Join(t.TempDir(), "copy.db")); err != nil {
		t.Fatal(err)
	}
	m.cfg.Lease.Epoch = 2
	m.setCommitLeaseLocked(m.now().Add(time.Hour))
	must(t, write())
}
