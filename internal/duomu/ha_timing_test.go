package duomu

import (
	"compress/gzip"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stepNames(steps []HASwitchStep) (names []string) {
	for _, s := range steps {
		names = append(names, s.Name)
	}
	return names
}

func captureHALog(t *testing.T) *syncLogBuffer {
	out := &syncLogBuffer{}
	before := log.Writer()
	log.SetOutput(out)
	t.Cleanup(func() { log.SetOutput(before) })
	return out
}

func TestHASwitchTimings(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	const slow = 120 * time.Millisecond
	old := true
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if old && noCopyBefore(w, req) {
			return true
		}
		if strings.HasPrefix(req.URL.Path, "/api/ha/sync/") {
			time.Sleep(slow)
		}
		return false
	}
	out := captureHALog(t)

	check := func(action string, want, wantParts []string, partsOf string, inTransfer ...string) {
		t.Helper()
		r.failover(t, action)
		got := r.primary.ha.Status().SwitchTimings[action]
		if names := stepNames(got.Steps); !slices.Equal(names, want) {
			t.Fatalf("%s: %v", action, names)
		}
		var sum, stopped int64
		counting := false
		for _, s := range got.Steps {
			sum += s.MS
			if counting && s.Name != "finish" {
				stopped += s.MS
			}
			counting = counting || s.Name == "prepare"
			var parts int64
			for _, p := range s.Parts {
				parts += p.MS
			}
			if s.Name == "transfer" && (s.MS < slow.Milliseconds() || !slices.Equal(stepNames(s.Parts), inTransfer) || parts < 1 || parts > s.MS-slow.Milliseconds()+2) {
				t.Fatalf("%s: the slow transfer is %+v", action, s)
			}
			if s.Name == partsOf && !slices.Equal(stepNames(s.Parts), wantParts) {
				t.Fatalf("%s: the parts are %v", action, s.Parts)
			}
		}
		if slack := int64(len(got.Steps) + 1); got.TotalMS < sum || got.TotalMS > sum+slack || got.StoppedMS < stopped || got.StoppedMS > stopped+slack {
			t.Fatalf("%s: %+v, the steps add up to %d, those without writes to %d", action, got, sum, stopped)
		}
		if !strings.Contains(out.String(), "ha: "+action+": took ") {
			t.Fatal(out.String())
		}
	}
	install := []string{"stop_tasks", "check", "router", "copy", "check_copy", "load"}
	check("drill", []string{"prepare", "stop_tasks", "build", "transfer", "take_over", "finish"},
		slices.Concat([]string{"verify"}, install, []string{"start", "finish"}), "take_over", "check")
	check("failback", slices.Concat([]string{"prepare", "stop_standby", "transfer", "uploads"}, install, []string{"start", "finish"}),
		[]string{"build"}, "transfer", "build")

	old = false // now with a copy made before
	check("drill", []string{"prepare", "stop_tasks", "transfer", "take_over", "finish"},
		slices.Concat([]string{"verify"}, install, []string{"start", "finish"}), "take_over", "transfer", "apply", "commit", "uploads", "finish")
	check("failback", slices.Concat([]string{"prepare", "stop_standby", "transfer", "apply", "uploads"}, install, []string{"start", "finish"}),
		[]string{"build"}, "transfer", "build")

	restartTestHub(r.primary)
	if got := r.primary.ha.Status().SwitchTimings; len(got) != 2 || got["drill"].StoppedMS == 0 {
		t.Fatalf("after a restart: %+v", got)
	}
}

// What did not stop the writes is no switch, and what failed says nothing about
// how long the next one takes.
func TestHASwitchTimingsOfFailedSwitches(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	fail := haSwitchPath
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == fail {
			http.Error(w, "no", http.StatusBadGateway)
			return true
		}
		return false
	}
	out := captureHALog(t)
	for _, stops := range []bool{false, true} {
		if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"}); code == http.StatusOK {
			t.Fatal(body)
		}
		if got := strings.Contains(out.String(), `ha: drill FAILED after "stop_tasks": `); got != stops {
			t.Fatalf("logged %v, want %v: %s", got, stops, out.String())
		}
		if got := r.primary.ha.Status().SwitchTimings; len(got) != 0 {
			t.Fatal(got)
		}
		fail = haLiveFinishPath
	}
}

// The standby has taken over. What it says about its steps never changes that.
func TestHASwitchDoesNotDependOnTheTimings(t *testing.T) {
	short := func(w http.ResponseWriter, b []byte) {
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b[:5])
	}
	for _, tc := range []struct {
		name   string
		answer func(http.ResponseWriter, *http.Request, []byte)
		lost   bool
	}{
		{"an older version", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		}, false},
		{"another format", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "steps": map[string]any{"verify": 3}})
		}, false},
		{"cut off", func(w http.ResponseWriter, _ *http.Request, b []byte) { short(w, b) }, false},
		{"stalled", func(w http.ResponseWriter, req *http.Request, b []byte) {
			short(w, b)
			w.(http.Flusher).Flush()
			<-req.Context().Done()
		}, false},
		{"lost", func(http.ResponseWriter, *http.Request, []byte) { panic(http.ErrAbortHandler) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			kept := HASwitchTiming{StoppedMS: 1234}
			r.primary.ha.timings = map[string]HASwitchTiming{"drill": kept}
			var promoted atomic.Bool
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/api/ha/promote":
					rec := httptest.NewRecorder()
					r.standby.ts.Config.Handler.ServeHTTP(rec, req)
					promoted.Store(rec.Code == http.StatusOK)
					tc.answer(w, req, rec.Body.Bytes())
				case promoted.Load() && !tc.lost && req.URL.Path == haSwitchPath: // it must not need to ask
					http.Error(w, "no", http.StatusBadGateway)
				default:
					return false
				}
				return true
			}
			out := captureHALog(t)
			started := time.Now()
			r.failover(t, "drill")
			if !r.standby.ha.AcceptsBusinessWrites() || r.primary.ha.AcceptsBusinessWrites() || time.Since(started) > 4*haStepsWait {
				t.Fatal("not switched as before", time.Since(started))
			}
			got := r.primary.ha.Status().SwitchTimings["drill"]
			if tc.lost {
				if got.StoppedMS != kept.StoppedMS || !strings.Contains(out.String(), "no writes for an unknown time") {
					t.Fatalf("%+v\n%s", got, out.String())
				}
			} else if got.StoppedMS <= 0 || got.StoppedMS == kept.StoppedMS {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// As with a standby behind a gateway, where the answer comes packed over HTTP/2.
func TestHAStalledStepsArePacked(t *testing.T) {
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		if _, err := io.WriteString(z, `{"ok":true,`); err != nil {
			t.Error(err)
		}
		if err := errors.Join(z.Flush(), http.NewResponseController(w).Flush()); err != nil {
			t.Error(err)
		}
		<-req.Context().Done()
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	p := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer"})
	started := time.Now()
	if err := p.ha.callPeer(t.Context(), ts.Client(), WarmStandby{URL: ts.URL}, http.MethodPost, ts.URL, nil, &haPromoted{}); err != nil || time.Since(started) > 2*haStepsWait {
		t.Fatal(err, time.Since(started))
	}
}

// Only the second part of it was measured.
func TestHASwitchTimingsOfAResumedSwitch(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	out := captureHALog(t)
	r.primary.ha.keepTiming("drill", HASwitchTiming{StoppedMS: 5}, true, nil)
	if len(r.primary.ha.Status().SwitchTimings) != 0 || !strings.Contains(out.String(), "the rest of one that was broken off") {
		t.Fatal(out.String())
	}
}
