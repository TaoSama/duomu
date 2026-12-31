package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// votesRig is a primary and a standby with the clocks in the hands of the test,
// and a voter that both can lose.
type votesRig struct {
	*keysRig
	t                     *testing.T
	mu                    sync.Mutex
	at                    time.Duration
	voterDir              string
	voter                 atomic.Pointer[haVoter]
	noStandby, noVoter    atomic.Bool // for the primary
	noPrimary, voterAlone atomic.Bool // for the standby: no primary, no voter
}

func (r *votesRig) clock() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.at
}

func (r *votesRig) now() time.Time {
	return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC).Add(r.clock())
}

func newVotesRig(t *testing.T) *votesRig {
	t.Helper()
	r := &votesRig{keysRig: newKeysRig(t), t: t, voterDir: t.TempDir()}
	for _, h := range []*testHAHub{r.primary, r.standby} {
		h.ha.mu.Lock()
		h.ha.nowFn, h.ha.clock = r.now, r.clock
		h.ha.promised, h.ha.claim.at = 0, -time.Hour
		h.ha.mu.Unlock()
	}
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		cut := &r.noStandby
		switch {
		case req.URL.Path == haVoterAskPath:
			cut = &r.voterAlone
		case req.URL.Path == "/api/ha/probe" && req.Host == hostOfHAURL(r.standby.ha.opts.PrimaryURL),
			req.URL.Path == "/api/ha/sync/snapshot":
			cut = &r.noPrimary
		}
		if cut.Load() {
			http.Error(w, "cut", http.StatusBadGateway)
		}
		return cut.Load()
	}
	r.startVoter()
	t.Cleanup(r.stopVoter)
	r.connect()
	r.sync(t)
	return r
}

// connect is the voter joining the primary, which drops it when it stops writing.
func (r *votesRig) connect() {
	r.primary.addWorkingMachine("voter", "voter", "linux/amd64", true, &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		v := r.voter.Load()
		if r.noVoter.Load() || v == nil {
			return nil, errHAVoterGone
		}
		w := httptest.NewRecorder()
		(&Server{haVoter: v, home: r.voterDir, dataDir: r.voterDir}).NodeRoutes().ServeHTTP(w, req)
		return w.Result(), nil
	})})
}

func (r *votesRig) startVoter() {
	v := newHAVoter(r.voterDir)
	v.mu.Lock()
	v.arbiter = NewHALeaseArbiterHandler("", r.now, r.voterDir)
	v.mu.Unlock()
	r.voter.Store(v)
}

func (r *votesRig) stopVoter() {
	if v := r.voter.Swap(nil); v != nil {
		v.mu.Lock()
		v.stopLocked()
		v.mu.Unlock()
	}
	r.voterStopped()
}

// voterStopped comes when it no longer asks. The standby then need not wait
// until it is sure of that.
func (r *votesRig) voterStopped() {
	r.t.Helper()
	l := &r.standby.ha.voterLine
	waitFor(r.t, "the voter stops asking", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.asking > 0 {
			return false
		}
		l.seen = time.Time{}
		return true
	})
}

func (r *votesRig) setGrace(min int) (int, map[string]any) {
	return r.primary.doJSON(r.t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": min})
}

func (r *votesRig) turnOn(min int) {
	r.t.Helper()
	if code, body := r.primary.doJSON(r.t, http.MethodPut, "/api/ha/voter", map[string]any{"machine_id": "voter"}); code != http.StatusOK {
		r.t.Fatal(code, body)
	}
	if code, body := r.setGrace(min); code != http.StatusOK {
		r.t.Fatal(code, body)
	}
	r.sync(r.t)
	waitFor(r.t, "the voter asks the standby", func() bool {
		l := &r.standby.ha.voterLine
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.asking > 0
	})
	r.pass(5 * time.Second)
}

// pass has both hubs do what they do as time goes by, and looks after each step
// that they never both take writes.
func (r *votesRig) pass(d time.Duration) {
	r.t.Helper()
	const step = 5 * time.Second
	for ; d > 0; d -= step {
		r.mu.Lock()
		r.at += step
		r.mu.Unlock()
		_ = r.primary.ha.ArbitrateLeaseOnce(context.Background())
		if _, err := r.primary.srv.herdr.Client("voter"); err != nil && r.primary.ha.AcceptsBusinessWrites() {
			r.connect()
		}
		r.standby.ha.standbyHealthTickOnce(context.Background(), r.standby.ha.opts.PrimaryURL)
		if r.primary.ha.AcceptsBusinessWrites() && r.standby.ha.AcceptsBusinessWrites() {
			r.t.Fatalf("both take writes at %s", r.clock())
		}
	}
}

func (r *votesRig) want(primary, standby bool) {
	r.t.Helper()
	writes := func(h *testHAHub) bool {
		code, _ := h.doJSON(r.t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"})
		return code == http.StatusOK
	}
	if p, s := writes(r.primary), writes(r.standby); p != primary || s != standby {
		r.t.Fatalf("at %s: primary writes %v, standby writes %v; want %v and %v", r.clock(), p, s, primary, standby)
	}
}

func (r *votesRig) cutOffPrimary(cut bool) {
	r.noStandby.Store(cut)
	r.noVoter.Store(cut)
	r.noPrimary.Store(cut)
}

func TestHAVotesOffByDefault(t *testing.T) {
	r := newVotesRig(t)
	if code, body := r.setGrace(10); code != http.StatusOK {
		t.Fatal(code, body)
	}
	r.sync(t)
	r.cutOffPrimary(true)
	r.pass(30 * time.Minute)
	r.want(true, false)
	if st := r.primary.ha.Status(); st.Votes != nil {
		t.Fatalf("votes without a voter: %+v", st.Votes)
	}
	// Choosing the computer alone changes nothing either.
	must(t, r.primary.ha.SetVoter("voter"))
	r.pass(30 * time.Minute)
	r.want(true, false)
}

func TestHAVotesOneIsEnough(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.noVoter.Store(true)
	r.pass(20 * time.Minute)
	r.want(true, false)
	r.noVoter.Store(false)
	r.pass(time.Minute)
	r.noStandby.Store(true)
	r.pass(20 * time.Minute)
	r.want(true, false)
}

// The network between the hubs is gone, but the primary has the voter, which
// restarts now and then. The standby must not get that vote.
func TestHAVotesOnlyOneHubGetsTheVoter(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.noStandby.Store(true)
	r.noPrimary.Store(true)
	for range 4 {
		r.pass(5 * time.Minute)
		r.stopVoter()
		r.pass(time.Minute)
		r.startVoter()
	}
	r.want(true, false)
	if r.standby.ha.Role() != "standby" {
		t.Fatal(r.standby.ha.Role())
	}
}

func TestHAVotesTakeover(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.cutOffPrimary(true)
	r.pass(4*time.Minute + 50*time.Second)
	r.want(true, false)
	r.pass(15 * time.Second)
	r.want(false, false)
	if r.primary.runtimeRunning.Load() {
		t.Fatal("the background work goes on without votes")
	}
	r.stopVoter() // it still knows whom it voted for
	r.startVoter()
	r.pass(4*time.Minute + 45*time.Second)
	r.want(false, false)
	r.pass(20 * time.Second)
	r.want(false, true)

	r.cutOffPrimary(false)
	r.pass(20 * time.Minute)
	r.want(false, true)
	if r.primary.ha.Role() != "fenced" {
		t.Fatal(r.primary.ha.Role())
	}
	r.failover(t, "failback")
	r.want(true, false)
	if wait := r.primary.ha.Status().BootWait; wait != nil {
		t.Fatalf("it writes, but still says why it does not: %+v", wait)
	}
	r.pass(20 * time.Minute)
	r.want(true, false)
	if !r.primary.ha.votesOn() {
		t.Fatal("the failback ended the voting")
	}
}

func TestHAVotesResumeAfterShortOutage(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.cutOffPrimary(true)
	r.pass(6 * time.Minute)
	r.want(false, false)
	r.cutOffPrimary(false)
	r.pass(10 * time.Second)
	r.want(true, false)
	if !r.primary.runtimeRunning.Load() {
		t.Fatal("the background work did not start again")
	}
	r.pass(20 * time.Minute)
	r.want(true, false)
}

// The primary was frozen and its clocks with it, so its lease still looks good.
func TestHAVotesPrimaryFrozenWithItsClocks(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	frozen := r.clock()
	r.primary.ha.mu.Lock()
	r.primary.ha.nowFn = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC).Add(frozen) }
	r.primary.ha.mu.Unlock()
	r.noPrimary.Store(true)
	for range 126 { // the standby alone
		r.mu.Lock()
		r.at += 5 * time.Second
		r.mu.Unlock()
		r.standby.ha.standbyHealthTickOnce(context.Background(), r.standby.ha.opts.PrimaryURL)
	}
	if !takesWrites(t, r.standby) {
		t.Fatal("the standby did not take over")
	}
	r.noPrimary.Store(false)
	r.voterAlone.Store(true)
	if err := r.primary.ha.ArbitrateLeaseOnce(context.Background()); err == nil {
		t.Fatal("it still has a vote")
	}
	r.want(false, true)

	// Without the standby the refusal of the voter is enough.
	r = newVotesRig(t)
	r.turnOn(10)
	other := r.standby.ha
	r.pass(5 * time.Second)
	grant, _, err := func() (HALeaseGrant, int, error) {
		r.mu.Lock()
		r.at += 11 * time.Minute
		r.mu.Unlock()
		return other.callLeaseArbiter(context.Background(), "/acquire", map[string]any{"holder_id": other.leaseHolderID(), "holder_name": other.primaryName(), "holder_url": other.selfURL(), "min_epoch": 9, "ttl_ms": 1000, "reason": "auto_failover", "policy_version": other.policyVersion})
	}()
	must(t, err)
	if !grant.OK {
		t.Fatal(grant)
	}
	r.primary.ha.mu.Lock()
	r.primary.ha.leaseExpiresAt = r.now().Add(4 * time.Minute)
	r.primary.ha.mu.Unlock()
	r.noStandby.Store(true)
	if err := r.primary.ha.ArbitrateLeaseOnce(context.Background()); err == nil || takesWrites(t, r.primary) {
		t.Fatal("it goes on although the voter has voted for the standby", err)
	}
	// The standby never took over with that vote, so the primary gets it back.
	r.noStandby.Store(false)
	r.pass(time.Minute)
	r.want(true, false)
	r.noStandby.Store(true)
	r.pass(20 * time.Minute)
	r.want(true, false)
}

// A standby that is busy writing to a slow disk does not answer in time.
func TestHAVotesSlowStandby(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.standby.ha.syncCommitMu.Lock()
	r.pass(15 * time.Second)
	r.want(true, false)
	r.noVoter.Store(true) // one round without any vote is no reason to stop either
	r.pass(5 * time.Second)
	r.want(true, false)
	r.standby.ha.syncCommitMu.Unlock()
	r.pass(5 * time.Minute)
	r.want(true, false)
}

func TestHAVotesWithOlderVersions(t *testing.T) {
	t.Run("standby", func(t *testing.T) {
		r := newVotesRig(t)
		cut := r.answer
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == haVotePath || req.URL.Path == haVoterAskPath {
				http.NotFound(w, req)
				return true
			}
			return cut(w, req)
		}
		must(t, r.primary.ha.SetVoter("voter"))
		if code, body := r.setGrace(10); code != http.StatusConflict || body["code"] != "no_votes" {
			t.Fatal(code, body)
		}
		if st := r.primary.ha.Status(); st.GraceMin != 0 || st.Votes.On {
			t.Fatalf("it says that it is on: %d min, %+v", st.GraceMin, st.Votes)
		}
		r.cutOffPrimary(true)
		r.pass(30 * time.Minute)
		r.want(true, false)
	})
	t.Run("primary put back to one", func(t *testing.T) {
		r := newVotesRig(t)
		r.turnOn(10)
		r.primary.ha.mu.Lock()
		r.primary.ha.stopVotesLocked() // it knows nothing of votes, and its answers do not say otherwise
		r.primary.ha.mu.Unlock()
		r.pass(5 * time.Second)
		r.cutOffPrimary(true)
		r.pass(30 * time.Minute)
		r.want(true, false)
	})
}

// putBack restarts the primary with a version that knows nothing of votes.
func (r *votesRig) putBack() {
	r.t.Helper()
	m := r.primary.ha
	m.mu.Lock()
	m.votes, m.needsBootArbitration = HAVoteStatus{}, true
	m.setLeaseDeadlineLocked(time.Time{})
	m.mu.Unlock()
	must(r.t, m.ArbitrateLeaseOnce(r.t.Context()))
	r.want(true, false)
}

// The standby cannot ask the primary, but the primary still gets to it.
func TestHAVotesPrimaryPutBackUnseen(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.noPrimary.Store(true)
	r.pass(time.Minute)
	r.putBack()
	r.pass(30 * time.Minute)
	r.want(true, false)
}

// An answer from before the restart comes after the claim.
func TestHAVotesPrimaryPutBackDuringProbe(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	cut := r.answer
	var once sync.Once
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == "/api/ha/probe" && req.Host == hostOfHAURL(r.standby.ha.opts.PrimaryURL) {
			once.Do(r.putBack)
			r.noPrimary.Store(true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ready": true, "role": "primary", "votes": true})
			r.answer = cut
			return true
		}
		return cut(w, req)
	}
	r.pass(30 * time.Minute)
	r.want(true, false)
}

// Once a restart is over the standby still takes over, also when the primary
// is gone before the standby has asked it again.
func TestHAVotesPrimaryRestartedThenGone(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.primary.ha.pauseWriting()
	must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
	r.connect()
	r.want(true, false)
	r.cutOffPrimary(true)
	r.pass(11 * time.Minute)
	r.want(false, true)
}

func TestHAVotesTurnedOffThenSwitchFails(t *testing.T) {
	for _, paused := range []bool{false, true} {
		r := newVotesRig(t)
		r.turnOn(10)
		if paused {
			r.cutOffPrimary(true)
			r.pass(6 * time.Minute)
			r.cutOffPrimary(false)
			r.pass(10 * time.Second)
		}
		if code, body := r.setGrace(0); code != http.StatusOK {
			t.Fatal(code, body)
		}
		r.pass(5 * time.Second)
		if r.primary.ha.votesOn() {
			t.Fatal("still voting")
		}
		cut := r.answer
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/api/ha/sync/push" {
				http.Error(w, "no", http.StatusBadGateway)
				return true
			}
			return cut(w, req)
		}
		if code, body := r.tryFailover(t, "drill"); code == http.StatusOK {
			t.Fatal(body)
		}
		r.want(true, false)
		r.answer = cut
		r.failover(t, "drill")
		r.want(false, true)
		r.failover(t, "failback")
		r.want(true, false)
	}
}

// A switch that was stopped while voting was on, and goes back after it was
// turned off, starts to write without a lease too.
func TestHAVotesTurnedOffDuringSwitch(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.primary.ha.mu.Lock()
	r.primary.ha.setCommitLeaseLocked(time.Time{})
	r.primary.ha.role, r.primary.ha.votes.On = "fenced", false
	r.primary.ha.mu.Unlock()
	must(t, r.primary.ha.commitWriting(2, time.Time{}, 0, func() error { return nil }, func(uint64) {}))
	r.want(true, false)
}

func TestHAVotesTurnedOff(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	if err := r.primary.ha.SetVoter(""); err == nil {
		t.Fatal("the voter changed while it is needed")
	}
	r.cutOffPrimary(true)
	if code, body := r.setGrace(0); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if !r.primary.ha.votesOn() {
		t.Fatal("nobody knows yet that the standby must not take over")
	}
	r.noVoter.Store(false)
	r.pass(5 * time.Second)
	if r.primary.ha.votesOn() {
		t.Fatal("the voter knows")
	}
	r.voterStopped()
	r.noVoter.Store(true)
	r.pass(30 * time.Minute)
	r.want(true, false)
	must(t, r.primary.ha.SetVoter(""))
}

func TestHAVotesTurnedOffWhilePaused(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.cutOffPrimary(true)
	r.pass(6 * time.Minute)
	r.want(false, false)
	r.cutOffPrimary(false)
	if code, body := r.setGrace(0); code != http.StatusOK {
		t.Fatal(code, body)
	}
	r.pass(10 * time.Second)
	if r.primary.ha.votesOn() {
		t.Fatal("still voting")
	}
	r.want(true, false)
}

func TestHAVotesSwitchAndBack(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.failover(t, "drill")
	r.want(false, true)
	r.pass(20 * time.Minute)
	r.want(false, true)
	r.failover(t, "failback")
	r.want(true, false)
	r.noVoter.Store(true)
	r.pass(20 * time.Minute)
	r.want(true, false)
}

// It is on, but the standby could not take over: the primary says so.
func TestHAVotesBlocked(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	blocked := func(want string) {
		t.Helper()
		r.pass(5 * time.Second)
		if got := r.primary.ha.Status().Votes; !got.On || got.Blocked != want {
			t.Fatalf("%+v, want %q", got, want)
		}
	}
	blocked("")
	r.stopVoter()
	blocked(haBlockedByVoter)
	r.voterAlone.Store(true) // the primary still gets to it
	r.startVoter()
	blocked(haBlockedByVoter)
	r.standby.ha.mu.Lock()
	r.standby.ha.opts.AdvertiseURL = "https://standby.example.com"
	r.standby.ha.mu.Unlock()
	blocked(haBlockedByAddress)
	if code, body := r.setGrace(0); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if got := r.primary.ha.Status().Votes; got.On || got.Blocked != "" {
		t.Fatalf("%+v", got)
	}
}

func TestHAVotesShorterGrace(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(15)
	r.noStandby.Store(true)
	r.noVoter.Store(true)
	if code, body := r.setGrace(5); code != http.StatusOK {
		t.Fatal(code, body)
	}
	r.noPrimary.Store(true)
	r.pass(2*time.Minute + 35*time.Second)
	r.want(false, false)
}

// The primary asks for the longer lease while a person shortens the grace
// period, and is cut off right after that.
func TestHAVotesShorterGraceDuringRound(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(15)
	r.cutOffPrimary(true)
	r.pass(9 * time.Minute)
	r.want(false, false)
	r.cutOffPrimary(false)
	r.connect()
	cut := r.answer
	var once sync.Once
	done := make(chan struct{})
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == haVotePath {
			once.Do(func() {
				go func() {
					defer close(done)
					r.setGrace(5)
				}()
				time.Sleep(300 * time.Millisecond) // enough if it does not wait for this round
			})
		}
		return cut(w, req)
	}
	must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
	<-done
	r.sync(t)
	r.standby.ha.standbyHealthTickOnce(t.Context(), r.standby.ha.opts.PrimaryURL)
	r.cutOffPrimary(true)
	r.pass(10 * time.Minute)
	r.want(false, true)
}

func TestHAVotesEndWithTheStandby(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	if code, body := r.primary.doJSON(t, http.MethodPut, "/api/ha/warm/active", map[string]any{"id": ""}); code != http.StatusOK {
		t.Fatal(code, body)
	}
	r.cutOffPrimary(true)
	r.pass(30 * time.Minute)
	r.want(true, false)
	if r.primary.ha.votesOn() {
		t.Fatal("still voting")
	}
}

// The runbook has a person take the standby out of the state of a primary that
// waits for it. No computer can join before it writes, so there is no vote.
func TestHAVotesEndWhenReleasedByHand(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	r.cutOffPrimary(true)
	editState(t, r.primary, func(state map[string]any) {
		state["active_warm_id"], state["warm_standbys"] = "", []any{}
		delete(state, "lease_expires_at")
	})
	r.want(false, false)
	r.pass(10 * time.Second)
	r.want(true, false)
}
