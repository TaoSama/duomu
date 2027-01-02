package duomu

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A claim may have reached the standby even if its reply was lost. Neither
// case authorizes a promotion or requires the prepared WAL after we return.
func TestHALiveAbandonedBeforeFinish(t *testing.T) {
	for _, stage := range []string{"claim", "claim reply", "keys", "replaced during claim"} {
		t.Run(stage, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			src := r.primary.ha
			defer src.closeLive("")
			defer r.standby.ha.dropLiveCopy()
			var failed, advanced atomic.Bool
			var replacement atomic.Value
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				if sendsLastData(req) || req.URL.Path == "/api/ha/promote" {
					advanced.Store(true)
				}
				path := haSwitchPath
				if stage == "keys" {
					path = haKeysPath
				}
				if req.URL.Path != path || req.Method != http.MethodPost || !src.sendingLive() {
					return false
				}
				failed.Store(true)
				if stage == "claim reply" {
					rec := httptest.NewRecorder()
					r.standby.ts.Config.Handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("claim response %d", rec.Code)
					}
				}
				if stage == "replaced during claim" {
					rec := httptest.NewRecorder()
					if err := src.sendLiveDatabase(rec, httptest.NewRequest(http.MethodGet, haLivePath, nil)); err != nil {
						t.Error(err)
					}
					replacement.Store(rec.Header().Get(haLiveIDHeader))
				}
				http.Error(w, "lost reply", http.StatusBadGateway)
				return true
			}
			code, body := r.tryFailover(t, "drill")
			if code == 200 || !failed.Load() || advanced.Load() {
				t.Fatalf("failure=%v advanced=%v %d %s", failed.Load(), advanced.Load(), code, body)
			}
			r.wantWritable(t, r.primary)
			src.liveMu.Lock()
			defer src.liveMu.Unlock()
			if id, ok := replacement.Load().(string); ok {
				if id == "" || src.live == nil || src.live.id != id || !r.primary.srv.copyingForSwitch.Load() {
					t.Fatal("released a newer source")
				}
			} else if src.live != nil || r.primary.srv.copyingForSwitch.Load() {
				t.Fatal("abandoned switch still pins the primary WAL")
			}
		})
	}
}

// After finish has been sent, a failed recovery claim leaves the outcome
// uncertain. Keep the source available to a delayed finish, and stay fenced.
func TestHALiveUnconfirmedFinishKeepsSource(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	src := r.primary.ha
	defer src.closeLive("")
	defer r.standby.ha.dropLiveCopy()
	var sent, rechecked atomic.Bool
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == haLiveFinishPath:
			sent.Store(true)
		case req.URL.Path == haSwitchPath && sent.Load():
			rechecked.Store(true)
		default:
			return false
		}
		http.Error(w, "outcome unknown", http.StatusBadGateway)
		return true
	}
	code, body := r.tryFailover(t, "drill")
	if code == 200 || !sent.Load() || !rechecked.Load() || src.Status().Failover.State != "uncertain" || !src.sendingLive() {
		t.Fatalf("sent=%v rechecked=%v source=%v %d %s", sent.Load(), rechecked.Load(), src.sendingLive(), code, body)
	}
	r.wantWritable(t, nil)
}
