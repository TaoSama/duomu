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
	"slices"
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
		return st.Failover.Actions
	case st.Sys == "standby":
		return []string{"failback"}
	}
	return []string{"drill"}
}

// clickUntilSwitched goes through the buttons of the page until one works.
// releasePrimaryManually simulates an operator completing the manual isolation
// check in docs/runbook/ha-router.md to reopen a primary fenced in promote_uncertain
// so multi-iteration fault-loop tests can proceed to subsequent steps.
func (r *keysRig) releasePrimaryManually(t *testing.T) {
	t.Helper()
	p := r.primary.ha
	p.mu.Lock()
	nextEpoch := max(p.cfg.Lease.Epoch, 1)
	if p.cfg.Pending != nil && p.cfg.Pending.Epoch > nextEpoch {
		nextEpoch = p.cfg.Pending.Epoch
	}
	nextEpoch++
	p.role = "primary"
	p.cfg.PersistedRole = "primary"
	p.cfg.Pending = nil
	p.installed = nil
	p.cfg.Lease = HALease{Epoch: nextEpoch, Holder: p.primaryName(), HolderID: "primary", HolderURL: p.primaryURL(), UpdatedAt: p.now()}
	p.cfg.LastTransition = &HATransition{Epoch: nextEpoch, Action: haTransitionByHand, Holder: p.primaryName(), Stage: "committed", CommittedAt: p.now()}
	p.failover = HAFailoverState{State: "idle", UpdatedAt: p.now()}
	p.startWritingLocked()
	must(t, p.saveConfigLocked())
	p.mu.Unlock()
}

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
			delete(body, "switch_id")
			b, _ := json.Marshal(body)
			req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		}
	}
	return false
}

// forgetSwitches restarts the hub without what it knew of switches, as on a new
// machine or from a backup.
func forgetSwitches(t *testing.T, h *testHAHub) {
	t.Helper()
	strip := func(b []byte) []byte {
		var state map[string]any
		must(t, json.Unmarshal(b, &state))
		for k := range state {
			if k == "owner" {
				delete(state, k)
			}
		}
		return mustMarshalJSON(t, state)
	}
	b, err := os.ReadFile(h.ha.localStatePath())
	must(t, err)
	must(t, os.WriteFile(h.ha.localStatePath(), strip(b), 0o600))
	if cfg := testKVGet(h.ha.db, haConfigKVKey); cfg != "" {
		if err := testKVSet(h.ha.db, haConfigKVKey, string(strip([]byte(cfg)))); err != nil {
			t.Logf("the copy in the database stays: %v", err)
		}
	}
	restartTestHub(h)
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
		{"drill", "log", haLiveFinishPath},
		{"drill", "uploads", haUploadsPath},
		{"drill", "promotion", "/api/ha/promote"},
		{"promote", "promotion", "/api/ha/promote"},
		{"failback", "keys", haKeysPath},
		{"failback", "demotion", "/api/ha/demote"},
		{"failback", "snapshot", "/api/ha/sync/snapshot"},
		{"failback", "log", haLivePath},
		{"failback", "uploads", haUploadsPath},
	}
	early := map[string]bool{haLivePath: true, haUploadsPath: true} // inject only after the stop to exercise rollback
	for _, step := range steps {
		for _, standby := range []string{answers, silent, late, older} {
			for _, restart := range []string{"", "primary", "standby", "arbiter", "primary forgets", "standby forgets"} {
				name := strings.Join([]string{step.action, step.name, standby}, "/")
				if restart != "" {
					name += "/with " + restart + map[string]string{"primary": " restarted", "standby": " restarted"}[restart]
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel() // mostly waits for the disk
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
						if standby == older && isOlderHub(w, req) {
							return true
						}
						if step.name == "snapshot" && noCopyBefore(w, req) {
							return true
						}
						undo := req.URL.Path == haUndoPath || req.URL.Path == haSwitchPath
						switch {
						case req.URL.Path == step.path && !failed && (!early[step.path] || req.URL.Query().Has("final")):
							failed = true
						case failed && standby == silent:
						case failed && standby == late && undo:
						default:
							return false
						}
						if standby == late && (undo || req.Method == http.MethodPut || req.URL.Path == haLiveFinishPath) {
							held = append(held, holdRequest(t, req))
						}
						http.Error(w, "", http.StatusBadGateway)
						return true
					}
					code, body := r.tryFailover(t, step.action)
					if code == http.StatusOK || !failed && standby != older {
						t.Fatalf("went through: %d %s", code, body)
					}
					// Before a hub stopped writing, or the demotion never came.
					before := step.name == "keys" || standby == older || step.name == "demotion" && standby != late
					// Once promote_sent is saved (step.name == "promotion"), primary MUST
					// stay closed (never auto-resume on a standby reply that could be a
					// rolled-back directory) until settled/recovered explicitly.
					want := -1
					if step.name == "promotion" && standby != older {
						want = 0
					} else if standby == answers || before {
						want = 1
					} else if standby == silent {
						want = 0
					}
					check("after the failure", want)
					switch restart {
					case "primary", "primary forgets":
						if restart == "primary" {
							restartTestHub(r.primary)
						} else {
							forgetSwitches(t, r.primary)
						}
						if err := r.primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil && standby == answers {
							t.Error(err)
						}
					case "standby", "standby forgets":
						if restart == "standby" {
							restartTestHub(r.standby)
						} else {
							forgetSwitches(t, r.standby)
						}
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

					// The network is fine again, and the standby up to date.
					r.answer = nil
					must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
					if r.primary.ha.Role() == "primary" {
						r.sync(t)
						r.primary.ha.pollActiveStandbyOnce(t.Context())
					}
					if step.name == "promotion" && standby != older && r.standby.ha.Role() != "primary" {
						// Promote was already sent and standby answers lower-epoch standby:
						// nextOfSwitch MUST stay closed/unknown on every button.
						for _, act := range []string{"failback", "drill"} {
							if code, body := r.tryFailover(t, act); code != http.StatusConflict {
								t.Fatalf("%s after unproven promote = %d %s, want 409", act, code, body)
							}
						}
						check("after unproven promote buttons refused", 0)
						return
					}
					r.clickUntilSwitched(t)
					check("after another click", 1)
					for _, h := range held { // very late, and twice
						for range 2 {
							h.deliver(r.standby)
							check("after "+h.path+" came very late", 1)
						}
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
	finalUploads := func(req *http.Request) bool {
		return req.URL.Path == haUploadsPath && req.URL.Query().Has("final")
	}
	for i, breaks := range []func(*http.Request) bool{sendsLastData, finalUploads} {
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if !breaks(req) {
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

// A second switch, or another standby, is asked for at each request that the
// hubs exchange. It is turned away, whether or not that request gets through.
func TestHASwitchTwiceAtOnce(t *testing.T) {
	for _, action := range []string{"drill", "failback"} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, lost %v", action, lost), func(t *testing.T) {
				r := newKeysRig(t)
				p := r.primary.ha
				setTestKeys(t, r.primary, "first")
				other := newTestHAHub(t, "other", "o-tok", HAOptions{Standby: true, PrimaryURL: r.primary.ts.URL, PeerToken: "peer"})
				spare, err := p.AddWarmStandby(t.Context(), "spare", other.ts.URL, "peer", false, false)
				must(t, err)
				used := p.cfg.ActiveWarmID
				changes := map[string]func() error{
					"switching": func() error { _, err := p.TriggerFailover(t.Context(), "drill"); return err },
					"back":      func() error { _, err := p.TriggerFailover(t.Context(), "failback"); return err },
					"selecting": func() error { return p.SetActiveWarmStandby(t.Context(), spare.ID, false) },
					"none":      func() error { return p.SetActiveWarmStandby(t.Context(), "", false) },
					"deleting":  func() error { return p.DeleteWarmStandby(used, false) },
					"moving": func() error {
						_, err := p.UpdateWarmStandby(t.Context(), used, "standby", other.ts.URL, "peer", false)
						return err
					},
					"adding": func() error {
						_, err := p.AddWarmStandby(t.Context(), "third", other.ts.URL, "peer", true, false)
						return err
					},
				}
				for at, more := 1, true; more; at++ {
					r.answer = nil
					for want := map[string]string{"drill": "primary", "failback": "fenced"}[action]; r.primary.ha.Role() != want; {
						if r.primary.ha.Role() == "fenced" && r.standby.ha.Role() != "primary" && !slices.Contains(r.pageActions(), "drill") {
							// Previous iteration stopped at unproven promote_sent: verify
							// automatic switch-back is refused, then manually release for
							// the next loop iteration.
							if code, body := r.tryFailover(t, "failback"); code != http.StatusConflict {
								t.Fatalf("failback on unproven promote = %d %s, want 409", code, body)
							}
							r.releasePrimaryManually(t)
							continue
						}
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
						for name, change := range changes {
							if err := change(); !errors.Is(err, errHASwitchBusy) {
								t.Errorf("%s at %s gets: %v", name, path, err)
							}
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
					wantWriters := 1
					if lost && strings.HasSuffix(path, " /api/ha/promote") {
						// Once promote_sent is persisted, primary stays closed (0 writers)
						// rather than auto-resuming on a peer reply that could be rolled back.
						wantWriters = 0
					}
					if w := r.writers(t); len(w) != wantWriters {
						t.Fatalf("after %s: %q take writes, want %d", path, w, wantWriters)
					}
					if lost && held.method != http.MethodGet {
						restartTestHub(r.standby)
						must(t, r.standby.ha.ArbitrateLeaseOnce(t.Context()))
						for range 2 {
							held.deliver(r.standby)
							if w := r.writers(t); len(w) > 1 {
								t.Fatalf("after %s came late: %q take writes", path, w)
							}
						}
					}
				}
			})
		}
	}
}

// A claim of an earlier switch comes late, at each request of this one. That may
// break it off, but never leaves both hubs writing or the page without a button.
func TestHASwitchWithALateClaim(t *testing.T) {
	for _, action := range []string{"drill", "failback"} {
		broken := 0
		for at, more := 1, true; more; at++ {
			r := newKeysRig(t)
			r.sync(t)
			if action == "failback" {
				r.failover(t, "drill")
			}
			n, path := 0, ""
			r.answer = func(_ http.ResponseWriter, req *http.Request) bool {
				if n++; n == at {
					path = req.URL.Path
					if _, err := r.standby.ha.claimSwitch(haClaimRequest{haOwner: primaryOf(t, r)}); err != nil {
						t.Error(err)
					}
				}
				return false
			}
			code, body := r.tryFailover(t, action)
			r.answer = nil
			if more = n >= at; !more {
				break
			}
			wantWriters := 1
			if path == "/api/ha/promote" && code != http.StatusOK {
				wantWriters = 0
			}
			if w := r.writers(t); len(w) != wantWriters {
				t.Fatalf("%s, claimed at %s: %q take writes, want %d", action, path, w, wantWriters)
			}
			if code == http.StatusOK {
				continue
			}
			broken++
			if st := r.primary.ha.Status(); st.Failover.Error == "" {
				t.Errorf("%s, claimed at %s: %s, but the page says nothing", action, path, body)
			}
			if r.primary.ha.Role() == "primary" {
				r.sync(t)
				r.primary.ha.pollActiveStandbyOnce(t.Context())
			}
			if path == "/api/ha/promote" && r.standby.ha.Role() != "primary" {
				// Promote was already sent and standby stayed standby: buttons must NOT reopen writes.
				for _, act := range []string{"failback", "drill"} {
					if code, body := r.tryFailover(t, act); code != http.StatusConflict {
						t.Fatalf("%s after late claim on promote = %d %s, want 409", act, code, body)
					}
				}
				if w := r.writers(t); len(w) != 0 {
					t.Fatalf("after refused buttons on promote: %q take writes, want none", w)
				}
				r.releasePrimaryManually(t)
				continue
			}
			r.clickUntilSwitched(t)
			if w := r.writers(t); len(w) != 1 {
				t.Fatalf("%s, claimed at %s, then clicked: %q take writes", action, path, w)
			}
		}
		if broken == 0 {
			t.Errorf("no claim broke a %s off", action)
		}
	}
}

// A failback goes to the standby that takes writes or not at all.
func TestHAFailbackFromAnotherStandby(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	p := r.primary.ha
	other := newTestHAHub(t, "other", "o-tok", HAOptions{Standby: true, PrimaryURL: r.primary.ts.URL, PeerToken: "peer"})
	spare, err := p.AddWarmStandby(t.Context(), "spare", other.ts.URL, "peer", false, false)
	must(t, err)
	r.failover(t, "drill")
	used, at := p.cfg.ActiveWarmID, p.findWarmLocked(p.cfg.ActiveWarmID)
	for _, change := range []func(){
		func() { p.cfg.ActiveWarmID = spare.ID },
		func() { p.cfg.ActiveWarmID, p.cfg.WarmStandbys[at].URL = used, other.ts.URL },
	} {
		url := p.cfg.WarmStandbys[at].URL
		change()
		if code, body := r.tryFailover(t, "failback"); code == http.StatusOK || !strings.Contains(body, "standby takes writes, but") {
			t.Fatalf("%d %s", code, body)
		}
		r.wantWritable(t, r.standby)
		p.cfg.ActiveWarmID, p.cfg.WarmStandbys[at].URL = used, url
	}
	r.failover(t, "failback")
	r.wantWritable(t, r.primary)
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
		first := !started && sendsLastData(req)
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

// The only requests to come late are the last ones of a switch: nothing told the
// standby since that it is over, and the primary has forgotten it.
func TestHASwitchForgottenByThePrimary(t *testing.T) {
	for _, c := range []struct{ action, path string }{
		{"drill", "/api/ha/promote"},
		{"promote", "/api/ha/promote"},
		{"failback", "/api/ha/demote"},
		{"failback", haUndoPath},
	} {
		t.Run(c.action+c.path, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			if c.action == "failback" {
				r.failover(t, "drill")
			}
			var held []heldRequest
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == c.path:
					held = append(held, holdRequest(t, req))
				case c.action == "failback" && sendsLastData(req):
				case req.URL.Path == haSwitchPath && len(held) > 0:
				default:
					return false
				}
				http.Error(w, "", http.StatusBadGateway)
				return true
			}
			if code, body := r.tryFailover(t, c.action); code == http.StatusOK || len(held) == 0 {
				t.Fatalf("went through: %d %s", code, body)
			}
			forgetSwitches(t, r.primary)
			must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
			r.answer = nil
			if c.path == "/api/ha/promote" {
				for _, act := range []string{"failback", "drill"} {
					if code, body := r.tryFailover(t, act); code != http.StatusConflict {
						t.Fatalf("%s after forgotten promote = %d %s, want 409", act, code, body)
					}
				}
				if w := r.writers(t); len(w) != 0 {
					t.Fatalf("unproven promote reopened writes: %q", w)
				}
				for _, h := range held {
					for range 2 {
						h.deliver(r.standby)
						if w := r.writers(t); len(w) > 1 {
							t.Fatalf("after %s came late: %q take writes", h.path, w)
						}
					}
				}
				return
			}
			r.clickUntilSwitched(t)
			for _, h := range held {
				for range 2 {
					h.deliver(r.standby)
					if w := r.writers(t); len(w) != 1 {
						t.Fatalf("after %s came late: %q take writes", h.path, w)
					}
				}
			}
		})
	}
}

func TestHASwitchIDs(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	p, s := r.primary, r.standby
	claim := func() string {
		t.Helper()
		got, err := s.ha.claimSwitch(haClaimRequest{haOwner: primaryOf(t, r)})
		must(t, err)
		if got.ID == "" || got.Role != "standby" {
			t.Fatalf("%+v", got)
		}
		return got.ID
	}
	refused := func(id string) {
		t.Helper()
		epoch := s.ha.cfg.Lease.Epoch
		for path, body := range map[string]map[string]any{
			"/api/ha/promote": {"epoch": epoch + 1, "action": "drill", "switch_id": id},
			"/api/ha/demote":  {"epoch": epoch + 9, "action": "failback", "switch_id": id},
			haUndoPath:        {"epoch": epoch, "id": id},
		} {
			if code, _ := s.doJSONWithBearer(t, http.MethodPut, path, "peer", body); code != http.StatusConflict {
				t.Errorf("%s with %q: %d", path, id, code)
			}
		}
	}

	// A primary claims it and goes away. It is a standby as before.
	first := claim()
	r.sync(t)
	owner := *s.ha.cfg.Owner
	restartTestHub(s) // nothing from before may still come through
	must(t, s.ha.ArbitrateLeaseOnce(t.Context()))
	refused(first)
	refused("")
	if s.ha.cfg.Owner == nil || *s.ha.cfg.Owner != owner {
		t.Fatalf("%+v owns it after a restart, %+v did before", s.ha.cfg.Owner, owner)
	}
	r.sync(t)
	r.wantWritable(t, p)

	second := claim()
	refused(first)
	refused("") // from an older version
	forgetSwitches(t, s)
	refused(second)

	r.failover(t, "drill")
	r.failover(t, "failback") // installs the database of the other hub
	third := s.ha.claim.id
	claim()
	for _, id := range []string{first, second, third} {
		refused(id)
	}
	r.wantWritable(t, p)
}

func primaryOf(t *testing.T, r *keysRig) haOwner {
	t.Helper()
	id, err := r.primary.ha.identity()
	must(t, err)
	return id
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
