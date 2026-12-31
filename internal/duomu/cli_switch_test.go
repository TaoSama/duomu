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
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// cliHub is a hub that notes what it gets.
type cliHub struct {
	*httptest.Server
	writing time.Duration // what it says to a probe
	mu      sync.Mutex
	got     []string
	answer  http.HandlerFunc
}

func newCLIHub(t *testing.T, answer http.HandlerFunc) *cliHub {
	h := &cliHub{answer: answer}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ha/probe" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "writing_ms": h.writing.Milliseconds()})
			return
		}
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
	marked := func(path, auth string) bool {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, primary+path, nil)
		must(t, err)
		req.Header.Set("Authorization", auth)
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		resp.Body.Close()
		return notWriting(resp)
	}
	if marked("/api/none", "Bearer x") {
		t.Fatal("the hub that writes says that it does not")
	}
	write("before", r.primary)
	r.failover(t, "drill")
	write("on the standby", r.standby)
	if !marked("/api/none", "Bearer x") || marked("/api/none", "") || marked("/api/ha/status", "Bearer x") {
		t.Fatal("only commands are told, and not about the switch itself")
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

// The standby carried it out and its answer got lost.
func TestCLIWriteIsNotRepeatedAfterALostAnswer(t *testing.T) {
	for _, down := range []bool{false, true} {
		for _, addresses := range []int{1, 2} {
			dir := t.TempDir()
			t.Setenv("DUOMU_HOME", dir)
			hub, other, alias := newCLIHub(t, hubFenced("unknown")), newCLIHub(t, hubDrops), newCLIHub(t, hubWrites)
			if down {
				hub.Close()
			}
			pairCLI(t, dir, hub.URL, []string{other.URL, alias.URL}[:addresses]...)
			_, err := cliCall("POST", "/api/super/reply", map[string]string{"text": "once"})
			if !errors.Is(err, errCLIUnknownResult) || strings.Contains(err.Error(), "fenced") || strings.Contains(err.Error(), "unreachable") {
				t.Fatalf("down %v, %d addresses: %v", down, addresses, err)
			}
			if got := len(other.took()) + len(alias.took()); got != 1 {
				t.Fatalf("down %v, %d addresses: sent %d times", down, addresses, got)
			}
		}
	}
}

func TestCLIGatewayOfAHubThatIsDown(t *testing.T) {
	timeout := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGatewayTimeout) }
	for _, tc := range []struct {
		name    string
		hub     http.HandlerFunc
		writing time.Duration
		moves   bool
	}{
		{"it has written for long", hubGateway, time.Hour, true},
		{"it took over just now", hubGateway, cliWroteBeforeMargin - time.Second, false},
		{"it does not write, or is an older version", hubGateway, 0, false},
		{"the hub may still be at it", timeout, time.Hour, false},
		{"the hub broke off", hubDrops, time.Hour, false},
	} {
		for _, relayed := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", relayed"}[relayed], func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv("DUOMU_HOME", dir)
				hub, other := newCLIHub(t, tc.hub), newCLIHub(t, hubWrites)
				other.writing = tc.writing
				pairCLI(t, dir, hub.URL, other.URL)
				if relayed {
					publishNodeUI(hub.URL, startLocalUI(t.Context(), "127.0.0.1:0", hub.URL, &Server{}, nil))
				}
				_, err := cliCall("POST", "/api/super/reply", map[string]string{"text": "once"})
				if got := len(other.took()); (err == nil) != tc.moves || got != map[bool]int{true: 1}[tc.moves] {
					t.Fatalf("sent %d times, %v", got, err)
				}
			})
		}
	}
	t.Run("a slow answer counts", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("DUOMU_HOME", dir)
		hub := newCLIHub(t, func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(300 * time.Millisecond)
			hubGateway(w, r)
		})
		other := newCLIHub(t, hubWrites)
		other.writing = cliWroteBeforeMargin + 200*time.Millisecond // it took over meanwhile
		pairCLI(t, dir, hub.URL, other.URL)
		if _, err := cliCall("POST", "/api/super/reply", map[string]string{"text": "once"}); err == nil || len(other.took()) != 0 {
			t.Fatal("sent again", err)
		}
	})
}

// Two addresses of a computer can be of the same hub. Then a gateway that lost the
// answer is no reason to send the command to the other one.
func TestCLIGatewayOfTheSameHub(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DUOMU_HOME", dir)
			r := newKeysRig(t)
			r.sync(t)
			writer := r.primary
			if !same {
				r.failover(t, "drill")
				writer = r.standby
			}
			writer.ha.mu.Lock()
			writer.ha.writingSince = writer.ha.clock() - time.Hour
			writer.ha.mu.Unlock()
			gateway := r.standby.ha.opts.PrimaryURL
			var got atomic.Int32
			hub := func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost {
					got.Add(1)
				}
				writer.ts.Config.Handler.ServeHTTP(w, req)
			}
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				if same {
					hub(httptest.NewRecorder(), req)
				}
				hubGateway(w, req)
				return true
			}
			other := httptest.NewServer(http.HandlerFunc(hub))
			defer other.Close()
			pairCLI(t, dir, gateway, other.URL)
			_, err := cliCall("POST", "/api/super/timers", map[string]string{"text": "once"})
			if got.Load() != 1 {
				t.Fatalf("the hub got it %d times: %v", got.Load(), err)
			}
		})
	}
}

// How long a hub has taken writes starts over with every break, and does not go
// by the time of day.
func TestHAProbeTellsForHowLongItWrites(t *testing.T) {
	r := newVotesRig(t)
	r.turnOn(10)
	writing := func(h *testHAHub, insteadOf string) time.Duration {
		t.Helper()
		_, body := h.doJSON(t, http.MethodGet, "/api/ha/probe?instead_of="+url.QueryEscape(insteadOf), nil)
		ms, ok := body["writing_ms"].(float64)
		if !ok {
			t.Fatal(body)
		}
		return time.Duration(ms) * time.Millisecond
	}
	want := func(h *testHAHub, from, to time.Duration) {
		t.Helper()
		peer, own := r.standby.ha.opts.PrimaryURL, r.primary.ha.cfg.WarmStandbys[0].URL
		if h == r.primary {
			peer, own = own, peer
		}
		if got := writing(h, peer); got < from || got > to {
			t.Fatalf("at %s it says %s, want %s to %s", r.clock(), got, from, to)
		}
		for _, other := range []string{"", own, h.ts.URL} {
			if got := writing(h, other); got != 0 {
				t.Fatalf("it says %s to one that asked %q before", got, other)
			}
		}
	}
	r.pass(2 * time.Minute)
	want(r.primary, 2*time.Minute, 2*time.Minute+10*time.Second) // renewals are no break
	want(r.standby, 0, 0)
	r.primary.ha.mu.Lock()
	r.primary.ha.nowFn = func() time.Time { return r.now().Add(time.Second) }
	r.primary.ha.mu.Unlock()
	want(r.primary, 2*time.Minute, 2*time.Minute+10*time.Second)
	r.primary.ha.mu.Lock()
	r.primary.ha.nowFn = r.now
	r.primary.ha.mu.Unlock()

	r.failover(t, "drill")
	want(r.primary, 0, 0)
	want(r.standby, 0, 0)
	r.pass(time.Minute)
	want(r.standby, time.Minute, time.Minute)
	r.failover(t, "failback")
	want(r.standby, 0, 0)
	want(r.primary, 0, 0)
	r.pass(time.Minute)
	want(r.primary, time.Minute, time.Minute)

	r.noStandby.Store(true) // both votes are lost for a while
	r.noVoter.Store(true)
	r.pass(6 * time.Minute)
	want(r.primary, 0, 0)
	r.noStandby.Store(false)
	r.noVoter.Store(false)
	r.pass(30 * time.Second)
	want(r.primary, 5*time.Second, 30*time.Second)
}
