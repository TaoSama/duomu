package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// pageActions are the switches that the page has buttons for, in web/app-ha.js.
func (r *keysRig) pageActions() []string {
	st := r.primary.ha.Status()
	switch {
	case st.Sys == "switching" && st.Failover.State == "uncertain":
		if st.Failover.Action == "failback" || st.Failover.StandbyRole == "primary" {
			return []string{"failback"}
		}
		return []string{"failback", "drill"}
	case st.Sys == "standby":
		return []string{"failback"}
	}
	return []string{"drill"}
}

// clickUntilSwitched goes through the buttons of the page until one works.
func (r *keysRig) clickUntilSwitched(t *testing.T) {
	t.Helper()
	var tried []string
	for _, action := range r.pageActions() {
		code, body := r.tryFailover(t, action)
		if code == http.StatusOK {
			return
		}
		tried = append(tried, action+": "+body)
	}
	t.Fatalf("no button helps: %q", tried)
}

// isOlderHub makes the standby one that knows of no switch numbers.
func isOlderHub(w http.ResponseWriter, req *http.Request) bool {
	switch req.URL.Path {
	case haUndoPath, haSwitchPath:
		http.Error(w, "", http.StatusMethodNotAllowed)
		return true
	case "/api/ha/promote", "/api/ha/demote":
		var body map[string]any
		if json.NewDecoder(req.Body).Decode(&body) == nil {
			delete(body, "switch_op")
			b, _ := json.Marshal(body)
			req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		}
	}
	return false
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
					if standby == older {
						r.answer = isOlderHub
					}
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
						if standby == older && isOlderHub(w, req) {
							return true
						}
						undo := req.URL.Path == haUndoPath || req.URL.Path == haSwitchPath
						switch {
						case req.URL.Path == step.path && !failed:
							failed = true
						case failed && standby == silent:
						case failed && standby == late && undo:
						default:
							return false
						}
						if standby == late && (undo || req.Method == http.MethodPut) {
							held = append(held, holdRequest(t, req))
						}
						http.Error(w, "", http.StatusBadGateway)
						return true
					}
					code, body := r.tryFailover(t, step.action)
					if code == http.StatusOK || !failed {
						t.Fatalf("went through: %d %s", code, body)
					}
					// Before a hub stopped writing, or the demotion never came.
					before := step.name == "keys" || step.name == "demotion" && standby != late
					want := -1
					if standby == answers || before {
						want = 1
					} else if standby == older || standby == silent {
						want = 0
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

					// The network is fine again, the version is as before.
					r.answer = nil
					if standby == older {
						r.answer = isOlderHub
					}
					must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
					if r.primary.ha.Role() == "primary" {
						r.sync(t)
						r.primary.ha.pollActiveStandbyOnce(t.Context())
					}
					r.clickUntilSwitched(t)
					check("after another click", 1)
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

// A second switch is asked for at each request that the hubs exchange. It is
// turned away, whether or not that request gets through.
func TestHASwitchTwiceAtOnce(t *testing.T) {
	for _, action := range []string{"drill", "failback"} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, lost %v", action, lost), func(t *testing.T) {
				r := newKeysRig(t)
				setTestKeys(t, r.primary, "first")
				for at, more := 1, true; more; at++ {
					r.answer = nil
					for want := map[string]string{"drill": "primary", "failback": "fenced"}[action]; r.primary.ha.Role() != want; {
						r.sync(t)
						r.primary.ha.pollActiveStandbyOnce(t.Context())
						r.clickUntilSwitched(t)
					}
					if action == "drill" {
						r.sync(t)
						r.primary.ha.pollActiveStandbyOnce(t.Context())
					}
					n, path := 0, ""
					var held heldRequest
					r.answer = func(w http.ResponseWriter, req *http.Request) bool {
						if n++; n != at {
							return false
						}
						path = req.Method + " " + req.URL.Path
						if _, err := r.primary.ha.TriggerFailover(t.Context(), []string{"drill", "failback"}[at%2]); !errors.Is(err, errHASwitchBusy) {
							t.Errorf("at %s the second one gets: %v", path, err)
						}
						if w := r.writers(t); len(w) > 1 {
							t.Errorf("at %s: %q take writes", path, w)
						}
						if !lost {
							return false
						}
						held = holdRequest(t, req)
						http.Error(w, "", http.StatusBadGateway)
						return true
					}
					code, body := r.tryFailover(t, action)
					r.answer = nil
					if more = n >= at; !more {
						break
					}
					if code != http.StatusOK && !lost {
						t.Fatalf("at %s: %d %s", path, code, body)
					}
					if w := r.writers(t); len(w) != 1 {
						t.Fatalf("after %s: %q take writes", path, w)
					}
					if lost && held.method != http.MethodGet {
						restartTestHub(r.standby)
						must(t, r.standby.ha.ArbitrateLeaseOnce(t.Context()))
						for range 2 {
							held.deliver(r.standby)
							if w := r.writers(t); len(w) != 1 {
								t.Fatalf("after %s came late: %q take writes", path, w)
							}
						}
					}
				}
			})
		}
	}
}

// Two failbacks at once: the second one has seen the standby demoted by the
// first, which then breaks off. Its request to undo that arrives last.
func TestHAFailbackTwiceWithALateUndo(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	r.failover(t, "drill")
	var (
		mu       sync.Mutex
		held     []heldRequest
		started  bool
		blocked  = make(chan struct{})
		goOn     = make(chan struct{})
		finished = make(chan struct{})
	)
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		first := !started && req.URL.Path == "/api/ha/sync/snapshot"
		started = started || first
		mu.Unlock()
		switch {
		case first:
			go func() {
				defer close(finished)
				_, _ = r.primary.ha.TriggerFailover(context.Background(), "failback")
			}()
			select {
			case <-blocked:
			case <-finished:
			}
			http.Error(w, "", http.StatusBadGateway)
			return true
		case req.URL.Path == haUndoPath:
			held = append(held, holdRequest(t, req))
			http.Error(w, "", http.StatusGatewayTimeout)
			return true
		case started && req.URL.Path == "/api/ha/health":
			select {
			case <-blocked:
			default: // the second one gets an answer that is outdated by then
				answer := httptest.NewRecorder()
				r.standby.ts.Config.Handler.ServeHTTP(answer, req)
				close(blocked)
				<-goOn
				w.WriteHeader(answer.Code)
				_, _ = w.Write(answer.Body.Bytes())
				return true
			}
		}
		return false
	}
	if code, body := r.tryFailover(t, "failback"); code == http.StatusOK {
		t.Fatalf("went through: %s", body)
	}
	close(goOn)
	<-finished
	for _, h := range held {
		h.deliver(r.standby)
		if w := r.writers(t); len(w) > 1 {
			t.Fatalf("%q take writes", w)
		}
	}
	r.answer = nil
	r.clickUntilSwitched(t)
	r.wantWritable(t, r.primary)
}

// That nothing is noted of a promotion is no proof that none is on the way.
func TestHAPromotionOnTheWayToAnOlderHub(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	var held heldRequest
	broken := "/api/ha/promote"
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if isOlderHub(w, req) {
			return true
		}
		if req.URL.Path != broken {
			return false
		}
		if broken == "/api/ha/promote" {
			held = holdRequest(t, req)
		}
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK {
		t.Fatalf("went through: %s", body)
	}
	r.primary.ha.cfg.Pending = nil
	broken = "/api/ha/sync/push"
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK {
		t.Fatalf("went through: %s", body)
	}
	if w := r.writers(t); len(w) != 0 {
		t.Fatalf("%q take writes", w)
	}
	held.deliver(r.standby)
	if w := r.writers(t); len(w) > 1 {
		t.Fatalf("%q take writes", w)
	}
	r.answer = isOlderHub
	r.clickUntilSwitched(t)
	if w := r.writers(t); len(w) != 1 {
		t.Fatalf("%q take writes", w)
	}
}

func TestHASwitchNumbers(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	p, s := r.primary, r.standby
	claim := func(op uint64) (got haSwitchState) {
		t.Helper()
		got, err := s.ha.claimSwitch(op)
		must(t, err)
		return got
	}
	put := func(path string, body map[string]any) int {
		t.Helper()
		code, _ := s.doJSONWithBearer(t, http.MethodPut, path, "peer", body)
		return code
	}
	epoch := s.ha.cfg.Lease.Epoch
	promotion := func(op uint64) map[string]any {
		return map[string]any{"epoch": epoch + 1, "action": "drill", "switch_op": op}
	}

	// A primary claims it and goes away. It is a standby as before.
	if got := claim(7); got.Op != 7 || got.Role != "standby" {
		t.Fatalf("%+v", got)
	}
	r.sync(t)
	restartTestHub(s)
	must(t, s.ha.ArbitrateLeaseOnce(t.Context()))
	r.sync(t)
	r.wantWritable(t, p)

	if got := claim(3); got.Op != 7 { // came late
		t.Fatalf("%+v", got)
	}
	for _, op := range []uint64{0, 3, 6, 8} { // 0 is from an older version, nobody claimed it with 8
		if code := put("/api/ha/promote", promotion(op)); code != http.StatusConflict {
			t.Errorf("promoted by %d: %d", op, code)
		}
		if code := put("/api/ha/demote", map[string]any{"epoch": epoch + 9, "action": "failback", "switch_op": op}); code != http.StatusConflict {
			t.Errorf("demoted by %d: %d", op, code)
		}
		if code := put(haUndoPath, map[string]any{"epoch": epoch, "op": op}); code != http.StatusConflict {
			t.Errorf("undone by %d: %d", op, code)
		}
	}

	// The primary has lost its numbers, on a new machine or from a backup.
	p.ha.cfg.SwitchOp = 0
	must(t, p.ha.saveLocalStateLocked())
	r.failover(t, "drill")
	last := p.ha.cfg.SwitchOp
	if last <= 7 || s.ha.cfg.SwitchOp != last {
		t.Fatalf("%d and %d after 7", last, s.ha.cfg.SwitchOp)
	}
	r.failover(t, "failback") // installs the database of the other hub
	restartTestHub(p)
	if got := p.ha.cfg.SwitchOp; got <= last {
		t.Fatalf("%d after %d", got, last)
	}

	// Of two hubs that claim it, the later one counts.
	mine, _, err := p.ha.claimStandby(t.Context(), p.ha.cfg.WarmStandbys[0])
	must(t, err)
	claim(mine.Op + 1)
	epoch = max(epoch, s.ha.cfg.Lease.Epoch)
	if code := put("/api/ha/promote", promotion(mine.Op)); code != http.StatusConflict {
		t.Errorf("promoted by the earlier hub: %d", code)
	}
}

// Of two hubs that take writes the one with the later epoch goes on.
func TestHASwitchWithTwoHubsWriting(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	r.primary.ha.pollActiveStandbyOnce(t.Context())
	epoch := r.primary.ha.cfg.Lease.Epoch
	if _, err := r.standby.ha.PromoteLocal(epoch+1, "outage-promote", "", ""); err != nil {
		t.Fatal(err)
	}
	r.primary.ha.cfg.Lease.Epoch = epoch + 1
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK || !strings.Contains(body, "takes writes too") {
		t.Fatalf("the same epoch: %d %s", code, body)
	}
	r.primary.ha.cfg.Lease.Epoch = epoch
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK || !strings.Contains(body, "has taken over") {
		t.Fatalf("an earlier epoch: %d %s", code, body)
	}
	r.wantWritable(t, r.standby)
	r.clickUntilSwitched(t)
	r.wantWritable(t, r.primary)
}

type deadTransport struct{}

func (deadTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the node hangs up")
}

// The last sync of the Router directory fails before the hub stops writing, so
// it goes on, and the page says so.
func TestHASwitchWithoutTheLastRouterSync(t *testing.T) {
	r := newHARouterRig(t)
	r.pair(t)
	r.api(t, "POST", "health-check", map[string]any{})
	before := r.primary.ha.Status()
	alive := r.client.Transport
	r.client.Transport = deadTransport{}
	code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if answer := string(mustMarshalJSON(t, body)); code == http.StatusOK || !strings.Contains(answer, "not switched") {
		t.Fatalf("%d %s", code, answer)
	}
	st := r.primary.ha.Status()
	if st.Sys != before.Sys || st.Failover.State != before.Failover.State || st.Failover.Error == "" {
		t.Errorf("the page says %s, %+v; before %s, %+v", st.Sys, st.Failover, before.Sys, before.Failover)
	}
	if code, _ := r.primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"}); code != http.StatusOK {
		t.Errorf("a write gets %d", code)
	}
	r.client.Transport = alive
	r.switchTo(t, r.standby, true)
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
