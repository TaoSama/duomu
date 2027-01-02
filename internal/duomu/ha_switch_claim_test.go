package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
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

// secondPrimary is another hub started from the state of the primary.
func (r *keysRig) secondPrimary(t *testing.T) *testHAHub {
	t.Helper()
	other := newTestHAHub(t, "hub-other", "o-tok", HAOptions{PeerToken: "peer"})
	b, err := os.ReadFile(r.primary.ha.localStatePath())
	must(t, err)
	must(t, os.WriteFile(other.ha.localStatePath(), b, 0o600))
	restartTestHub(other)
	return other
}

func editState(t *testing.T, h *testHAHub, edit func(map[string]any)) {
	t.Helper()
	b, err := os.ReadFile(h.ha.localStatePath())
	must(t, err)
	var state map[string]any
	must(t, json.Unmarshal(b, &state))
	edit(state)
	must(t, os.WriteFile(h.ha.localStatePath(), mustMarshalJSON(t, state), 0o600))
	restartTestHub(h)
}

func takesWrites(t *testing.T, h *testHAHub) bool {
	t.Helper()
	code, _ := h.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"})
	return code != http.StatusServiceUnavailable
}

// The promotion fails, and the standby says it is on standby. Before that
// arrives another hub with the same configuration claims the standby.
func TestHAStandbyHasOneOwner(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	var other *testHAHub
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == haInstallPath:
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				if req.URL.Path != haSwitchPath {
					return false
				}
				r.answer = nil
				answer := httptest.NewRecorder()
				r.standby.ts.Config.Handler.ServeHTTP(answer, req)
				other = r.secondPrimary(t)
				for _, action := range []string{"drill", "failback"} {
					if code, body := other.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action}); code == http.StatusOK || !strings.Contains(string(mustMarshalJSON(t, body)), "belongs to primary hub-primary") {
						t.Errorf("%s from the other hub: %d %v", action, code, body)
					}
				}
				w.WriteHeader(answer.Code)
				_, _ = w.Write(answer.Body.Bytes())
				return true
			}
			http.Error(w, "", http.StatusBadGateway)
			return true
		}
		return false
	}
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK {
		t.Fatalf("went through: %s", body)
	}
	if !takesWrites(t, r.primary) || takesWrites(t, r.standby) || takesWrites(t, other) {
		t.Fatal("not only the owner takes writes")
	}

	// The same goes for a copy of a hub that takes writes, when it starts.
	copied := r.secondPrimary(t)
	if err := copied.ha.ArbitrateLeaseOnce(t.Context()); err == nil || takesWrites(t, copied) {
		t.Fatalf("the copy takes writes: %v", err)
	}
	if w := copied.ha.Status().BootWait; w == nil || w.Reason != "owned" || w.Owner != "hub-primary" || w.Standby != "standby" {
		t.Fatalf("%+v", w)
	}

	// A person gives the standby to it, as the runbook says.
	runbookJQ(t, r.standby, ".owner")
	must(t, copied.ha.ArbitrateLeaseOnce(t.Context()))
	if !takesWrites(t, copied) || copied.ha.Status().BootWait != nil {
		t.Fatal("the new owner does not take writes")
	}
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK || !strings.Contains(body, "belongs to primary hub-other") {
		t.Fatalf("the old owner: %d %s", code, body)
	}

	// An older version, after a rollback, drops the record.
	editState(t, r.standby, func(state map[string]any) { delete(state, "owner"); state["version"] = 1 })
	if r.standby.ha.cfg.Owner != nil {
		t.Fatalf("%+v", r.standby.ha.cfg.Owner)
	}
	_, err := r.standby.ha.claimSwitch(haClaimRequest{haOwner: primaryOf(t, r)})
	must(t, err)

	// A record that went missing is not a first pairing.
	editState(t, r.standby, func(state map[string]any) { delete(state, "owner") })
	for range 2 {
		if _, err := r.standby.ha.claimSwitch(haClaimRequest{haOwner: primaryOf(t, r)}); err != errHAOwnerLost {
			t.Fatal(err)
		}
		r.standby.ha.mu.Lock()
		must(t, r.standby.ha.saveConfigLocked())
		r.standby.ha.mu.Unlock()
		restartTestHub(r.standby)
	}
}

func TestHAPrimaryStarts(t *testing.T) {
	answer := func(code int, body string) func(*testing.T, *keysRig) {
		return func(_ *testing.T, r *keysRig) {
			r.answer = func(w http.ResponseWriter, _ *http.Request) bool {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(body))
				return true
			}
		}
	}
	for _, c := range []struct {
		name   string
		set    func(*testing.T, *keysRig)
		starts bool
		wait   string // the reason on the page
	}{
		{"the standby is on standby", func(*testing.T, *keysRig) {}, true, ""},
		{"an older standby is on standby", func(_ *testing.T, r *keysRig) { r.answer = isOlderHub }, false, "old"},
		{"no standby", func(t *testing.T, r *keysRig) {
			must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), "", false))
		}, true, ""},
		{"the standby is off", answer(http.StatusBadGateway, ""), false, "unreachable"},
		{"the standby says nothing", answer(http.StatusOK, "{}"), false, "unreachable"},
		{"no role", answer(http.StatusOK, `{"id":"x","epoch":1}`), false, "unreachable"},
		{"no epoch", answer(http.StatusOK, `{"id":"x","role":"standby"}`), false, "unreachable"},
		{"its standby is not in the state", func(t *testing.T, r *keysRig) {
			editState(t, r.primary, func(state map[string]any) { state["warm_standbys"] = []any{} })
		}, false, "config"},
		{"the state is not readable", func(t *testing.T, r *keysRig) {
			must(t, os.WriteFile(r.primary.ha.localStatePath(), []byte("{"), 0o600))
		}, false, "config"},
		{"the standby takes writes", func(t *testing.T, r *keysRig) {
			_, err := r.standby.ha.PromoteLocal(9, "outage-promote", "", "")
			must(t, err)
		}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			c.set(t, r)
			restartTestHub(r.primary)
			if takesWrites(t, r.primary) != (c.name == "no standby") {
				t.Fatal("before the standby answered")
			}
			err := r.primary.ha.ArbitrateLeaseOnce(t.Context())
			if got := takesWrites(t, r.primary); got != c.starts || (err == nil) != c.starts {
				t.Fatalf("takes writes: %v, %v", got, err)
			}
			wait := r.primary.ha.Status().BootWait
			if c.wait == "" && wait != nil || c.wait != "" && (wait == nil || wait.Reason != c.wait) {
				t.Fatalf("the page says %+v", wait)
			}
			if c.name == "the state is not readable" { // the runbook has it moved away, and there is a copy
				must(t, os.Remove(r.primary.ha.localStatePath()))
				restartTestHub(r.primary)
				if takesWrites(t, r.primary) {
					t.Fatal("before the standby answered")
				}
				must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
				if !takesWrites(t, r.primary) {
					t.Fatal("does not start from the copy")
				}
			}
			if c.wait == "unreachable" || c.wait == "old" {
				id := r.primary.ha.cfg.ActiveWarmID
				if r.primary.ha.DeleteWarmStandby(id, false) == nil || r.primary.ha.SetActiveWarmStandby(t.Context(), "", false) == nil {
					t.Fatal("the standby changed before it was known what it does")
				}
				r.answer = nil
				must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
				if !takesWrites(t, r.primary) || r.primary.ha.Status().BootWait != nil {
					t.Fatal("does not go on by itself")
				}
			}
		})
	}
}

// A primary that takes writes goes on when its standby goes away.
func TestHAPrimaryGoesOnWithoutItsStandby(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	restartTestHub(r.primary)
	must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
	r.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	r.primary.ha.pollActiveStandbyOnce(t.Context())
	_ = r.primary.ha.ArbitrateLeaseOnce(t.Context())
	r.wantWritable(t, r.primary)
}

func (r *keysRig) askStandby(t *testing.T, path, body string) (int, map[string]any) {
	t.Helper()
	return askTakeover(t, r.standby.ts.URL, r.standby.ha.OutagePromoteToken("peer"), path, body)
}

func askTakeover(t *testing.T, url, token, path, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+path, strings.NewReader(body))
	must(t, err)
	req.Header.Set("X-Duomu-Outage-Token", token)
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	var out map[string]any
	must(t, json.NewDecoder(resp.Body).Decode(&out))
	return resp.StatusCode, out
}

func takeoverTicket(t *testing.T, url, token string) string {
	t.Helper()
	code, out := askTakeover(t, url, token, haTicketPath, "{}")
	if code != http.StatusOK {
		t.Fatalf("ticket: %d %v", code, out)
	}
	return out["ticket"].(string)
}

func confirmed(ticket string) string {
	return `{"action":"promote","out_of_band_fenced":true,"ticket":"` + ticket + `"}`
}

// takeOver is what the page does.
func (r *keysRig) takeOver(t *testing.T) (int, map[string]any) {
	t.Helper()
	code, out := r.askStandby(t, haTicketPath, "{}")
	if code != http.StatusOK {
		return code, out
	}
	return r.askStandby(t, "/api/ha/outage-promote", confirmed(out["ticket"].(string)))
}

func passTime(h *testHAHub, by time.Duration) {
	h.ha.mu.Lock()
	defer h.ha.mu.Unlock()
	clock := h.ha.clock
	h.ha.clock = func() time.Duration { return clock() + by }
}

// The standby says that it is on standby. Before that arrives a person has it
// take over.
func TestHATakeoverWhileAnAnswerIsLate(t *testing.T) {
	for _, start := range []string{"failed promotion", "restart"} {
		t.Run(start, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			down := func(w http.ResponseWriter) bool {
				http.Error(w, "", http.StatusBadGateway)
				return true
			}
			var late []heldRequest
			took := false
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/api/ha/promote":
					late = append(late, holdRequest(t, req))
					return down(w)
				case strings.HasPrefix(req.URL.Path, "/api/ha/probe"):
					return down(w)
				case req.URL.Path != haSwitchPath || start != "restart" && len(late) == 0 || took:
					return false
				}
				answer := httptest.NewRecorder()
				r.standby.ts.Config.Handler.ServeHTTP(answer, req)
				code, body := r.takeOver(t)
				if sec, _ := body["wait_sec"].(float64); code != http.StatusConflict || sec < 1 || sec > haClaimQuiet.Seconds() {
					t.Errorf("right after the claim: %d %v", code, body)
				}
				for _, h := range []*testHAHub{r.primary, r.standby} {
					passTime(h, haClaimQuiet+time.Second)
				}
				if code, body := r.takeOver(t); code != http.StatusOK {
					t.Errorf("when the time is over: %d %v", code, body)
				}
				took = true
				w.WriteHeader(answer.Code)
				_, _ = w.Write(answer.Body.Bytes())
				return true
			}
			if start == "restart" {
				restartTestHub(r.primary)
				if err := r.primary.ha.ArbitrateLeaseOnce(t.Context()); err == nil {
					t.Error("started on an old answer")
				}
			} else {
				_, _ = r.tryFailover(t, "drill")
			}
			onlyStandby := func() {
				t.Helper()
				if got := r.writers(t); !slices.Equal(got, []string{"standby"}) {
					t.Fatalf("%q take writes", got)
				}
			}
			onlyStandby()
			for _, h := range late {
				h.deliver(r.standby)
			}
			onlyStandby()
			_ = r.primary.ha.ArbitrateLeaseOnce(t.Context())
			r.answer = nil
			r.clickUntilSwitched(t)
			if got := r.writers(t); !slices.Equal(got, []string{"hub-primary"}) {
				t.Fatalf("%q take writes at the end", got)
			}
		})
	}
}

// A person confirmed the takeover, and that arrives after the primary is back
// and the network is gone again.
func TestHATakeoverComesLate(t *testing.T) {
	down := func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	stale := func(t *testing.T, r *keysRig, ticket string) {
		t.Helper()
		if code, body := r.askStandby(t, "/api/ha/outage-promote", confirmed(ticket)); code != http.StatusConflict || body["code"] != "stale_ticket" {
			t.Fatalf("%d %v", code, body)
		}
		if takesWrites(t, r.standby) {
			t.Fatal("the standby takes writes")
		}
	}
	start := func(t *testing.T) (*keysRig, string) {
		r := newKeysRig(t)
		r.sync(t)
		passTime(r.standby, haClaimQuiet+time.Second)
		return r, takeoverTicket(t, r.standby.ts.URL, r.standby.ha.OutagePromoteToken("peer"))
	}
	t.Run("after a claim", func(t *testing.T) {
		r, ticket := start(t)
		restartTestHub(r.primary)
		must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
		for _, h := range []*testHAHub{r.primary, r.standby} {
			passTime(h, haClaimQuiet+time.Second)
		}
		r.answer = down
		stale(t, r, ticket)
		if !takesWrites(t, r.primary) {
			t.Fatal("the primary stopped")
		}
	})
	t.Run("after a restart", func(t *testing.T) {
		r, ticket := start(t)
		r.answer = down
		restartTestHub(r.standby)
		if code, body := r.askStandby(t, haTicketPath, "{}"); code != http.StatusConflict || body["wait_sec"] == nil {
			t.Fatalf("a claim from before the restart may be under way: %d %v", code, body)
		}
		passTime(r.standby, haClaimQuiet+time.Second)
		stale(t, r, ticket)
	})
	t.Run("too late, none, wrong or an older one", func(t *testing.T) {
		r, ticket := start(t)
		r.answer = down
		stale(t, r, "")
		stale(t, r, "wrong")
		again := takeoverTicket(t, r.standby.ts.URL, r.standby.ha.OutagePromoteToken("peer"))
		stale(t, r, ticket)
		passTime(r.standby, haTicketValid+time.Second)
		stale(t, r, again)
	})
	t.Run("two pages at once", func(t *testing.T) {
		r, first := start(t)
		r.answer = down
		token := r.standby.ha.OutagePromoteToken("peer")
		second := takeoverTicket(t, r.standby.ts.URL, token)
		epoch := r.standby.ha.cfg.Lease.Epoch
		var wg sync.WaitGroup
		for _, ticket := range []string{first, second, second} {
			wg.Go(func() { askTakeover(t, r.standby.ts.URL, token, "/api/ha/outage-promote", confirmed(ticket)) })
		}
		wg.Wait()
		if got := r.standby.ha.cfg.Lease.Epoch; !takesWrites(t, r.standby) || got != epoch+1 {
			t.Fatalf("epoch %d after %d", got, epoch)
		}
	})
	t.Run("used before", func(t *testing.T) {
		r, ticket := start(t)
		r.primary.ts.Close()
		r.answer = down
		if code, body := r.askStandby(t, "/api/ha/outage-promote", confirmed(ticket)); code != http.StatusOK {
			t.Fatalf("the primary is gone: %d %v", code, body)
		}
		_, err := r.standby.ha.DemoteLocal(9, "failback", "hub-primary")
		must(t, err)
		stale(t, r, ticket)
	})
}

// A standby is new, this hub's from before, or another hub's.
func TestHAEnablingAStandby(t *testing.T) {
	r := newKeysRig(t)
	id := r.primary.ha.cfg.ActiveWarmID
	owner := r.standby.ha.cfg.Owner
	if owner == nil || owner.ID != primaryOf(t, r).ID {
		t.Fatalf("a new one belongs to %+v", owner)
	}
	must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), "", false))
	must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), id, false))

	other := newTestHAHub(t, "hub-other", "o-tok", HAOptions{PeerToken: "peer"})
	sha := r.standby.ha.standbySnapSHA
	code, body := other.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{"name": "s", "url": r.standby.ts.URL, "enable": true})
	if code != http.StatusConflict || body["owner"] != "hub-primary" {
		t.Fatalf("%d %v", code, body)
	}
	if _, _, _, _, err := other.ha.pushSnapshotToStandby(t.Context(), WarmStandby{Name: "s", URL: r.standby.ts.URL}, 99); err == nil || r.standby.ha.standbySnapSHA != sha {
		t.Fatalf("it took the data of another hub: %v", err)
	}
	// One that was on its way when the standby got its owner, and one that is there.
	otherID, err := other.ha.identity()
	must(t, err)
	snap, _, err := other.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
	must(t, err)
	defer snap.cleanup()
	dir := filepath.Join(r.standby.dir, haStandbySubdir)
	late := filepath.Join(dir, "late")
	b, err := os.ReadFile(snap.path)
	must(t, err)
	must(t, os.WriteFile(late, b, 0o600))
	if err := r.standby.ha.commitStagedSyncSnapshot(t.Context(), otherID.ID, dir, late, snap.epoch, snap.seq, snap.sha256, snap.size); !errors.As(err, new(haOwnedError)) {
		t.Fatal(err)
	}
	r.standby.ha.standbySnapFrom = otherID.ID
	r.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	passTime(r.standby, haClaimQuiet+time.Second)
	if code, body := r.takeOver(t); code == http.StatusOK || !strings.Contains(fmt.Sprint(body["error"]), "not from the primary") {
		t.Fatalf("%d %v", code, body)
	}
	r.answer = nil
	r.sync(t) // even if it is unchanged
	if got := r.standby.ha.standbySnapFrom; got != primaryOf(t, r).ID {
		t.Fatal(got)
	}

	r.answer = isOlderHub
	must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), "", false))
	if err := r.primary.ha.SetActiveWarmStandby(t.Context(), id, false); !errors.Is(err, errHAPeerTooOld) {
		t.Fatal(err)
	}
}

func TestHAStandbyUpdatesFirst(t *testing.T) {
	origVersion := version
	t.Cleanup(func() { version = origVersion })
	r := newKeysRig(t)
	r.sync(t)
	version = "v2026.1231.2" // both run in this process
	ask := func() string { return r.primary.srv.standbyGoesFirst(t.Context(), "v2026.1231.3") }
	if msg := ask(); !strings.Contains(msg, "请先把备站 standby 从 v2026.1231.2 升到 v2026.1231.3") {
		t.Fatal(msg)
	}
	if msg := r.primary.srv.standbyGoesFirst(t.Context(), "v2026.1231.2"); msg != "" {
		t.Fatal(msg)
	}
	w := httptest.NewRecorder()
	r.primary.srv.selfUpdate(w, httptest.NewRequest(http.MethodPost, "/api/update?tag=v2026.1231.3", nil))
	if w.Code != http.StatusPreconditionFailed || !strings.Contains(w.Body.String(), updateFailedCode) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	if msg := ask(); !strings.Contains(msg, "联系不上备站 standby") || !strings.Contains(msg, "关闭温备") {
		t.Fatal(msg)
	}
	must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), "", true)) // the way out, with the standby gone
	if msg := ask(); msg != "" {
		t.Fatal(msg)
	}
	if msg := newTestHAHub(t, "alone", "tok", HAOptions{}).srv.standbyGoesFirst(t.Context(), "v2026.1231.3"); msg != "" {
		t.Fatal(msg)
	}
}

// The standby restarts before or after it saved what it was asked for, and its
// answer is lost.
func TestHASwitchWithARestartAroundTheSave(t *testing.T) {
	for _, c := range []struct {
		action, path string
		saved        bool
		writes       []string
		actions      []string
	}{
		{"drill", "/api/ha/promote", false, nil, []string{"failback", "drill"}},
		{"drill", "/api/ha/promote", true, []string{"standby"}, []string{"failback"}},
		{"failback", "/api/ha/demote", false, []string{"standby"}, []string{"failback"}},
		{"failback", "/api/ha/demote", true, nil, []string{"failback"}},
		{"failback", haUndoPath, false, nil, []string{"failback"}},
		{"failback", haUndoPath, true, []string{"standby"}, []string{"failback"}},
	} {
		name := c.path + " not saved"
		if c.saved {
			name = c.path + " saved"
		}
		t.Run(name, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			if c.action == "failback" {
				r.failover(t, "drill")
			}
			var held []heldRequest
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == c.path && len(held) == 0:
					held = append(held, holdRequest(t, req))
					if c.saved {
						held[0].deliver(r.standby)
					}
					restartTestHub(r.standby)
				case len(held) > 0: // it is not back yet
				case c.path == haUndoPath && sendsLastData(req):
				default:
					return false
				}
				http.Error(w, "", http.StatusBadGateway)
				return true
			}
			if code, body := r.tryFailover(t, c.action); code == http.StatusOK || len(held) == 0 {
				t.Fatalf("went through: %d %s", code, body)
			}
			if got := r.writers(t); !slices.Equal(got, c.writes) {
				t.Fatalf("%q take writes, want %q", got, c.writes)
			}
			// Once promote_sent is saved and standby did not promote, standby answers
			// lower-epoch standby which cannot rule out a rollback -> primary stays
			// closed ("unknown") and refuses both failback and drill until manual check.
			if c.path == "/api/ha/promote" && !c.saved {
				r.answer = nil
				held[0].deliver(r.standby)
				if got := r.writers(t); len(got) != 0 {
					t.Fatalf("after held promote delivered to restarted standby: %q take writes, want none", got)
				}
				for _, act := range []string{"failback", "drill"} {
					if code, body := r.tryFailover(t, act); code != http.StatusConflict {
						t.Fatalf("%s after unproven promote = %d %s, want 409", act, code, body)
					}
				}
				if got := r.writers(t); len(got) != 0 {
					t.Fatalf("after refused buttons: %q take writes, want none", got)
				}
				return
			}
			if got := r.primary.ha.Status().Failover.Actions; !slices.Equal(got, c.actions) && !c.saved {
				t.Fatalf("the page offers %q, want %q", got, c.actions)
			}
			demoted := r.standby.ha.Role() == "standby" && c.action == "failback"
			r.answer = nil
			if demoted {
				if code, body := r.tryFailover(t, "drill"); code == http.StatusOK || r.standby.ha.standbySnapSHA != "" {
					t.Fatalf("sent old data to the demoted standby: %d %s", code, body)
				}
			}
			held[0].deliver(r.standby)
			if got := r.writers(t); len(got) > 1 {
				t.Fatalf("%q take writes", got)
			}
			r.clickUntilSwitched(t)
			if got := r.writers(t); len(got) != 1 {
				t.Fatalf("%q take writes at the end", got)
			}
		})
	}
}

// The primary gets back what it knew of the switch before the last one.
func TestHASwitchAfterARestoredState(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	broken := haLiveFinishPath
	var held []heldRequest
	fails := false
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == broken {
			fails = true
			held = append(held, holdRequest(t, req))
		}
		if fails {
			http.Error(w, "", http.StatusBadGateway)
		}
		return fails
	}
	if code, _ := r.tryFailover(t, "drill"); code == http.StatusOK {
		t.Fatal("went through")
	}
	before, err := os.ReadFile(r.primary.ha.localStatePath())
	must(t, err)
	fails, held, broken = false, nil, "/api/ha/promote"
	if code, _ := r.tryFailover(t, "drill"); code == http.StatusOK || len(held) != 1 {
		t.Fatalf("%d requests on the way", len(held))
	}
	must(t, os.WriteFile(r.primary.ha.localStatePath(), before, 0o600))
	restartTestHub(r.primary)
	restartTestHub(r.standby)
	fails, broken = false, ""
	r.failover(t, "failback")
	for range 2 {
		if code := held[0].deliver(r.standby); code != http.StatusConflict {
			t.Fatal(code)
		}
		if got := r.writers(t); !slices.Equal(got, []string{"hub-primary"}) {
			t.Fatalf("%q take writes", got)
		}
	}
	r.sync(t)
	r.failover(t, "drill")
	if !takesWrites(t, r.standby) || takesWrites(t, r.primary) {
		t.Fatal("the standby should take writes")
	}
}

// A hub that cannot save its role does not act on it, nor say that it has it.
func TestHASwitchNotSaved(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	path := r.standby.ha.localStatePath()
	aside := filepath.Join(t.TempDir(), "state")
	r.answer = func(_ http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == "/api/ha/promote" {
			must(t, os.Rename(path, aside))
			must(t, os.Mkdir(path, 0o700))
		}
		return false
	}
	if code, body := r.tryFailover(t, "drill"); code == http.StatusOK {
		t.Fatalf("went through: %s", body)
	}
	if got := r.writers(t); len(got) > 0 {
		t.Fatalf("%q take writes", got)
	}
	r.answer = nil
	must(t, os.Remove(path))
	must(t, os.Rename(aside, path))
	restartTestHub(r.standby)
	// Promote was already sent and standby could not prove it never wrote/rolled
	// back: neither failback nor drill may reopen writes automatically.
	for _, act := range []string{"failback", "drill"} {
		if code, body := r.tryFailover(t, act); code != http.StatusConflict {
			t.Fatalf("%s after failed promote save = %d %s, want 409", act, code, body)
		}
	}
	if got := r.writers(t); len(got) != 0 {
		t.Fatalf("%q take writes, want none until manual recovery", got)
	}
}

func TestHubProcessLock(t *testing.T) {
	dir := t.TempDir()
	first, err := lockHubProcess(dir, 0)
	must(t, err)
	if second, err := lockHubProcess(dir, 0); err == nil {
		second.Close()
		t.Fatal("two hubs on one directory")
	}
	time.AfterFunc(200*time.Millisecond, func() { first.Close() })
	second, err := lockHubProcess(dir, 10*time.Second)
	must(t, err)
	must(t, second.Close())
}

// The primary changes to another standby. A page from before asks the old one
// to take over later, while the primary is off.
func TestHAOldStandbyDoesNotTakeOver(t *testing.T) {
	type rig struct {
		*keysRig
		next *testHAHub
	}
	off := func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	start := func(t *testing.T) rig {
		r := newKeysRig(t)
		r.sync(t)
		return rig{r, newTestHAHub(t, "standby-b", "b-tok", HAOptions{Standby: true, PrimaryURL: r.primary.ts.URL, PeerToken: "peer"})}
	}
	change := func(r rig, oldOff bool) (int, map[string]any) {
		return r.primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{"name": "standby-b", "url": r.next.ts.URL, "enable": true, "old_standby_off": oldOff})
	}
	refuses := func(t *testing.T, r rig) {
		t.Helper()
		r.answer = off
		passTime(r.standby, haClaimQuiet+time.Second)
		if code, body := r.takeOver(t); code != http.StatusConflict || body["code"] != "unpaired" {
			t.Fatalf("%d %v", code, body)
		}
		if _, err := r.standby.ha.PromoteLocal(9, "auto-promote", "", ""); !errors.Is(err, errHAUnpaired) {
			t.Fatal(err)
		}
		if takesWrites(t, r.standby) {
			t.Fatal("the old standby takes writes")
		}
		r.answer = nil
	}
	t.Run("changed", func(t *testing.T) {
		r := start(t)
		if code, body := change(r, false); code != http.StatusOK {
			t.Fatalf("%d %v", code, body)
		}
		refuses(t, r)
		restartTestHub(r.standby)
		refuses(t, r)
		r.standby.ha.standbyTickOnce(t.Context(), r.standby.ha.opts.PrimaryURL)
		refuses(t, r)

		// Used again.
		for _, w := range r.primary.ha.cfg.WarmStandbys {
			if w.Name == "standby" {
				must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), w.ID, false))
			}
		}
		r.sync(t)
		passTime(r.standby, haClaimQuiet+time.Second)
		r.answer = off
		if code, body := r.takeOver(t); code != http.StatusOK {
			t.Fatalf("%d %v", code, body)
		}
	})
	t.Run("disabled or deleted", func(t *testing.T) {
		for _, how := range []func(rig) error{
			func(r rig) error { return r.primary.ha.SetActiveWarmStandby(t.Context(), "", false) },
			func(r rig) error { return r.primary.ha.DeleteWarmStandby(r.primary.ha.cfg.ActiveWarmID, false) },
		} {
			r := start(t)
			r.answer = off
			before := r.primary.ha.cfg.ActiveWarmID
			if err := how(r); !errors.As(err, new(haStillThereError)) || r.primary.ha.cfg.ActiveWarmID != before || len(r.primary.ha.cfg.WarmStandbys) != 1 {
				t.Fatalf("changed without the old one: %v", err)
			}
			r.answer = nil
			must(t, how(r))
			refuses(t, r)
		}
	})
	t.Run("the old one is off", func(t *testing.T) {
		r := start(t)
		r.answer = off
		before := r.primary.ha.cfg.ActiveWarmID
		if code, body := change(r, false); code != http.StatusConflict || body["code"] != "old_standby" || body["standby"] != "standby" || r.primary.ha.cfg.ActiveWarmID != before {
			t.Fatalf("%d %v", code, body)
		}
		if code, body := change(r, true); code != http.StatusOK || r.primary.ha.cfg.ActiveWarmID == before {
			t.Fatalf("%d %v", code, body)
		}
		if owner := r.next.ha.cfg.Owner; owner == nil || owner.ID != primaryOf(t, r.keysRig).ID {
			t.Fatalf("%+v", owner)
		}
		restartTestHub(r.primary)
		must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))

		// Back later, with what the runbook has a person do first.
		runbookJQ(t, r.standby, ".owner")
		refuses(t, r)
	})
	t.Run("another address of the same one", func(t *testing.T) {
		r := start(t)
		id := r.primary.ha.cfg.ActiveWarmID
		if _, err := r.primary.ha.UpdateWarmStandby(t.Context(), id, "standby", r.standby.ts.URL, "", false); err != nil {
			t.Fatal(err)
		}
		if r.standby.ha.unpairedLocked() {
			t.Fatal("released, and still in use")
		}
		must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), id, false))
		r.answer = off // the old address is gone
		if _, err := r.primary.ha.UpdateWarmStandby(t.Context(), id, "standby", "http://localhost"+strings.TrimPrefix(r.standby.ts.URL, "http://127.0.0.1"), "", false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another hub's", func(t *testing.T) {
		r := start(t)
		r.standby.ha.cfg.Owner = &haOwner{ID: "x", Name: "hub-other"}
		must(t, r.primary.ha.SetActiveWarmStandby(t.Context(), "", false))
		if got := r.standby.ha.cfg.Owner.Name; got != "hub-other" {
			t.Fatal(got)
		}
	})
}
