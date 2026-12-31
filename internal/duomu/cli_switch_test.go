package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// cliHub is a hub that notes what it gets.
type cliHub struct {
	*httptest.Server
	mu     sync.Mutex
	got    []string
	answer http.HandlerFunc
}

func newCLIHub(t *testing.T, answer http.HandlerFunc) *cliHub {
	h := &cliHub{answer: answer}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.got = append(h.got, r.Method+" "+r.URL.Path+" "+string(body)+" "+r.Header.Get("Authorization"))
		h.mu.Unlock()
		h.answer(w, r)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *cliHub) took() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	got := h.got
	h.got = nil
	return got
}

func hubWrites(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"from":"writer"}`) }

func hubDrops(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func hubGateway(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }

func hubFenced(writer string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(haNotWritingHeader, writer)
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"from":"old"}`)
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "fenced", "code": "ha_fenced"})
	}
}

func pairCLI(t *testing.T, dir, hub string, hubs ...string) {
	t.Helper()
	b, err := json.Marshal(nodeConfig{Hub: hub, Hubs: hubs, Token: "node-token"})
	must(t, err)
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "node.json"), b, 0o600))
}

func TestCLIGoesToTheHubThatWrites(t *testing.T) {
	const send = "/api/super/send"
	for _, tc := range []struct {
		name         string
		hub, other   http.HandlerFunc // a nil hub is down
		method, path string
		moves, fails bool
	}{
		{"write, fenced", hubFenced("unknown"), hubWrites, "POST", send, true, false},
		{"read, fenced", hubFenced("unknown"), hubWrites, "GET", send, true, false},
		{"write, down", nil, hubWrites, "POST", send, true, false},
		{"read, down", nil, hubWrites, "GET", send, true, false},
		{"write, neither writes", hubFenced("unknown"), hubFenced("unknown"), "POST", send, true, true},
		{"read, neither writes", hubFenced("unknown"), hubFenced("unknown"), "GET", send, true, false},
		{"write, it may have been carried out", hubDrops, hubWrites, "POST", send, false, true},
		{"write, gateway", hubGateway, hubWrites, "POST", send, false, true},
		{"read, no answer", hubDrops, hubWrites, "GET", send, true, false},
		{"report, no answer", hubDrops, hubWrites, "POST", reportV2Path, true, false},
		{"report, gateway", hubGateway, hubWrites, "POST", reportV2Path, true, false},
		{"write, no switch", hubWrites, hubFenced("unknown"), "POST", send, false, false},
		{"ledger of this computer", hubFenced("unknown"), hubWrites, "POST", ledgerWritePath, false, true},
	} {
		for _, relayed := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", relayed"}[relayed], func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv("DUOMU_HOME", dir)
				answer := tc.hub
				if answer == nil {
					answer = hubWrites
				}
				hub, other := newCLIHub(t, answer), newCLIHub(t, tc.other)
				if tc.hub == nil {
					hub.Close()
				}
				pairCLI(t, dir, hub.URL, hub.URL, other.URL)
				if relayed {
					ctx, stop := context.WithCancel(t.Context())
					defer stop()
					publishNodeUI(hub.URL, startLocalUI(ctx, "127.0.0.1:0", hub.URL, &Server{}, nil))
				}
				var rd io.Reader
				sent := ""
				if tc.method == "POST" {
					sent = `{"text":"once"}`
					rd = strings.NewReader(sent)
				}
				base, tok, err := cliTarget()
				must(t, err)
				out, err := cliDoTo(base, tok, tc.method, tc.path, rd, int64(len(sent)), "application/json", cliHubConnectTimeout*3, nil)
				if (err != nil) != tc.fails {
					t.Fatalf("%s, %v", out, err)
				}
				want := []string{tc.method + " " + tc.path + " " + sent + " Bearer node-token"}
				if got := hub.took(); tc.hub != nil && !slices.Equal(slices.Compact(got), want) {
					t.Fatalf("the paired hub got %q", got)
				}
				if !tc.moves {
					want = nil
				}
				if got := other.took(); !slices.Equal(got, want) {
					t.Fatalf("the other hub got %q", got)
				}
			})
		}
	}
}

func TestCLISendsAFileToTheHubThatWrites(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DUOMU_HOME", dir)
	hub, other := newCLIHub(t, hubFenced("unknown")), newCLIHub(t, hubWrites)
	pairCLI(t, dir, hub.URL, other.URL)
	path := filepath.Join(dir, "f")
	must(t, os.WriteFile(path, []byte("the file"), 0o600))
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	resp, err := cliXferDo(t.Context(), "PUT", "/api/x", f, 8, nil)
	must(t, err)
	resp.Body.Close()
	f, err = os.Open(path) // the first one has been read
	must(t, err)
	defer f.Close()
	_, err = cliDo("POST", "/api/y", f, 8, "application/octet-stream", cliHubConnectTimeout)
	must(t, err)
	if got := other.took(); len(got) != 2 || !strings.Contains(got[0], "the file") || !strings.Contains(got[1], "the file") {
		t.Fatalf("%q", got)
	}
}

func TestCLIFindsTheOtherHub(t *testing.T) {
	hub, other := newCLIHub(t, nil), newCLIHub(t, hubWrites)
	id := uuid.NewString()
	callerToken := workerCallerTokenPrefix + id + ".fixture"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string)
		moves bool
	}{
		{"a worker with its own home", func(t *testing.T, dir string) {
			hub.answer = hubFenced("unknown")
			pairCLI(t, dir, hub.URL, other.URL)
			t.Setenv("DUOMU_HOME", filepath.Join(dir, "worker-homes", id))
			t.Setenv(callerTokenEnv, callerToken)
			t.Setenv(hubURLEnv, hub.URL)
		}, true},
		{"a session started while the other hub wrote", func(t *testing.T, dir string) {
			hub.answer = hubFenced("unknown")
			pairCLI(t, dir, other.URL, hub.URL)
			t.Setenv(callerTokenEnv, callerToken)
			t.Setenv(hubURLEnv, hub.URL)
		}, true},
		{"on the computer of the hub", func(t *testing.T, dir string) {
			hub.answer = hubFenced(other.URL)
			t.Setenv(callerTokenEnv, callerToken)
			t.Setenv(hubURLEnv, hub.URL)
		}, true},
		{"the token of the hub itself stays there", func(t *testing.T, dir string) {
			hub.answer = hubFenced(other.URL)
			must(t, os.WriteFile(filepath.Join(dir, "token"), []byte("master"), 0o600))
			must(t, os.WriteFile(filepath.Join(dir, "addr"), []byte(hub.URL), 0o600))
		}, false},
		{"a hub that this computer is not paired with", func(t *testing.T, dir string) {
			hub.answer = hubFenced(other.URL)
			pairCLI(t, dir, "https://paired.invalid", other.URL)
			t.Setenv(callerTokenEnv, callerToken)
			t.Setenv(hubURLEnv, hub.URL)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DUOMU_HOME", dir)
			tc.setup(t, dir)
			_, err := cliCall("POST", "/api/super/send", map[string]string{"text": "once"})
			if (err == nil) != tc.moves {
				t.Fatal(err)
			}
			if got := other.took(); len(got) != map[bool]int{true: 1}[tc.moves] {
				t.Fatalf("the other hub got %q", got)
			}
		})
	}
}

func TestCLIFollowsASwitchThereAndBack(t *testing.T) {
	r := newKeysRig(t)
	dir := t.TempDir()
	t.Setenv("DUOMU_HOME", dir)
	primary, standby := r.standby.ha.opts.PrimaryURL, r.primary.ha.Status().WarmStandbys[0].URL
	pairCLI(t, dir, primary, primary, standby)
	r.sync(t)
	write := func(val string, on *testHAHub) {
		t.Helper()
		if _, err := cliCall("POST", "/api/test/biz-write", map[string]any{"key": "cli", "val": val}); err != nil {
			t.Fatal(err)
		}
		if got := testKVGet(on.ha.db, "cli"); got != val {
			t.Fatalf("got %q, want %q", got, val)
		}
	}
	for _, p := range []string{"/api/ha/status", "/api/none"} {
		resp, err := http.Get(primary + p)
		must(t, err)
		resp.Body.Close()
		if notWriting(resp) {
			t.Fatal(p, "is marked on the hub that writes")
		}
	}
	write("before", r.primary)
	r.failover(t, "drill")
	write("on the standby", r.standby)
	for p, marked := range map[string]bool{"/api/none": true, "/api/ha/status": false} {
		resp, err := http.Get(primary + p)
		must(t, err)
		resp.Body.Close()
		if notWriting(resp) != marked {
			t.Fatal(p, resp.Header)
		}
	}
	r.failover(t, "failback")
	write("back", r.primary)
}

func TestCLIRewindable(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	cliRewindable(req, io.NewSectionReader(bytes.NewReader([]byte("0123456789")), 2, 3), 3)
	for range 2 {
		b, err := req.GetBody()
		must(t, err)
		if got, _ := io.ReadAll(b); string(got) != "234" {
			t.Fatalf("%q", got)
		}
	}
}
