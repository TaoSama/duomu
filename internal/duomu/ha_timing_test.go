package duomu

import (
	"log"
	"net/http"
	"slices"
	"strings"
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
	r.answer = func(_ http.ResponseWriter, req *http.Request) bool {
		if strings.HasPrefix(req.URL.Path, "/api/ha/sync/") {
			time.Sleep(slow)
		}
		return false
	}
	out := captureHALog(t)

	check := func(action string, want, wantParts []string, partsOf, inTransfer string) {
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
			if s.Name == "transfer" && (s.MS < slow.Milliseconds() || len(s.Parts) != 1 || s.Parts[0].Name != inTransfer || s.Parts[0].MS < 1 || s.Parts[0].MS > s.MS-slow.Milliseconds()+2) {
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
		if got := strings.Contains(out.String(), "ha: drill: took "); got != stops {
			t.Fatalf("logged %v, want %v: %s", got, stops, out.String())
		}
		if got := r.primary.ha.Status().SwitchTimings; len(got) != 0 {
			t.Fatal(got)
		}
		fail = "/api/ha/sync/push"
	}
}
