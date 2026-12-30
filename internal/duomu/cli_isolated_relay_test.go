package duomu

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/google/uuid"
)

func TestIsolatedCLIWorkerRelayScope(t *testing.T) {
	for _, owner := range []bool{true, false} {
		name := "Claude-member"
		if owner {
			name = "Codex-owner"
		}
		t.Run(name, func(t *testing.T) {
			f := newBotTestFixture(t)
			f.openGroup(t)
			sp := f.sp
			yes, no := true, false
			botReceive(t, f.account, extproto.Message{ID: "request", ChatID: "oc_group", ChatKind: chatGroup, OtherMention: &no, HumanSender: &yes, Owner: &owner, Sender: "sender", Text: "/ai check"})
			triggers := extTriggers(sp, larkSource)
			if len(triggers) != 1 {
				t.Fatalf("got %d triggers", len(triggers))
			}
			tr := triggers[0]
			w := &Worker{Name: "asked", Machine: "node", PaneID: "asked:p1", Thread: tr.Thread, Conv: convID(larkxID, "oc_group"), ConvTrigger: tr.ID, OwnerSession: true, InstanceID: uuid.NewString()}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()
			root := t.TempDir()
			var expected string
			var directCalls, relayCalls atomic.Int32
			check := func(out http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+expected || requestPane(r) != w.PaneID {
					t.Error("changed worker identity or pane")
				}
				if status := sp.s.authorizeRequest(r); status != 0 {
					out.WriteHeader(status)
					return
				}
				out.WriteHeader(http.StatusNoContent)
			}
			direct := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) { directCalls.Add(1); check(out, r) }))
			defer direct.Close()
			hub := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) { relayCalls.Add(1); check(out, r) }))
			defer hub.Close()
			sp.s.herdr.attach(&Machine{ID: w.Machine, Name: "node", dataDir: root, hubURL: direct.URL, Online: true})
			env, err := sp.workerProcessEnv(w, false)
			if err != nil {
				t.Fatal(err)
			}
			expected = env[callerTokenEnv]
			if owner {
				for _, kv := range codexAllowedPaneEnv(w.PaneID, env) {
					t.Setenv(kv[0], kv[1])
				}
			} else {
				for k, v := range env {
					t.Setenv(k, v)
				}
				t.Setenv("HERDR_PANE_ID", w.PaneID)
				t.Setenv("NO_PROXY", "127.0.0.1")
				t.Setenv("no_proxy", "127.0.0.1")
			}
			run := func() {
				t.Helper()
				if _, err := cliCall("POST", "/api/super/ext/larkx/do", map[string]string{"action": "read"}); err != nil {
					t.Fatalf("extension: %v", err)
				}
				_, err := cliCall("POST", "/api/super/spawn", nil)
				var he *cliHTTPError
				if owner && err != nil || !owner && (!errors.As(err, &he) || he.Status != http.StatusForbidden) {
					t.Fatalf("spawn permission: owner=%v err=%v", owner, err)
				}
			}
			run()
			for range 2 {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				local := startLocalUI(ctx, "127.0.0.1:0", hub.URL, &Server{}, nil)
				if local == "" {
					t.Fatal("relay not listening")
				}
				if err := os.WriteFile(filepath.Join(root, "node-ui"), []byte(direct.URL+"\n"+local), 0600); err != nil {
					t.Fatal(err)
				}
				if localNodeProxy(direct.URL) != local {
					t.Error("did not discover current node address")
				}
				run()
			}
			if relayCalls.Load() != 4 || directCalls.Load() != 2 {
				t.Fatalf("relay=%d direct=%d", relayCalls.Load(), directCalls.Load())
			}
		})
	}
}

func TestIsolatedCLIWorkerRelayFallback(t *testing.T) {
	id := uuid.NewString()
	root := t.TempDir()
	t.Setenv("DUOMU_HOME", filepath.Join(root, "worker-homes", id))
	t.Setenv(callerTokenEnv, workerCallerTokenPrefix+id+".fixture")
	var writes atomic.Int32
	write := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != "once" {
			t.Errorf("body: %q %v", data, err)
		}
		if r.Header.Get("X-Drop") != "" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	hub := httptest.NewServer(write)
	defer hub.Close()
	t.Setenv(hubURLEnv, hub.URL)
	relay := httptest.NewServer(write)
	defer relay.Close()
	publish := func(target, local string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "node-ui"), []byte(target+"\n"+local), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"http://other.invalid:8080", "https://127.0.0.1:123", "http://127.0.0.1", "http://127.0.0.1:123/path", "http://user@127.0.0.1:123"} {
		publish(hub.URL, bad)
		if localNodeProxy(hub.URL) != "" {
			t.Fatal("accepted invalid relay")
		}
	}
	publish("https://other.invalid", relay.URL)
	if localNodeProxy(hub.URL) != "" {
		t.Fatal("accepted another hub")
	}
	publish(hub.URL, relay.URL)
	t.Setenv(callerTokenEnv, workerCallerTokenPrefix+uuid.NewString()+".other")
	if localNodeProxy(hub.URL) != "" {
		t.Fatal("accepted another instance")
	}
	t.Setenv(callerTokenEnv, workerCallerTokenPrefix+id+".fixture")
	if localNodeProxy(hub.URL) != relay.URL {
		t.Fatal("missing relay")
	}
	post := func(drop string) error {
		resp, err := cliXferDo(t.Context(), "POST", "/api/super/send", strings.NewReader("once"), 4, map[string]string{"X-Drop": drop})
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}
	if err := post("yes"); err == nil || writes.Load() != 1 {
		t.Fatalf("lost response: writes=%d err=%v", writes.Load(), err)
	}
	relay.Close()
	if err := post(""); err != nil || writes.Load() != 2 {
		t.Fatalf("closed relay: writes=%d err=%v", writes.Load(), err)
	}
}

// Observe the dial destinations without making any external network requests.
func TestIsolatedCLIWorkerRelayRoutes(t *testing.T) {
	const hub = "https://hub.example.test"
	const proxy = "http://proxy.example.test:8118"
	id := uuid.NewString()
	t.Setenv("DUOMU_HOME", filepath.Join(t.TempDir(), "worker-homes", id))
	t.Setenv(callerTokenEnv, workerCallerTokenPrefix+id+".fixture")
	t.Setenv(hubURLEnv, hub)
	for _, tc := range []struct {
		name       string
		firstProxy bool
		configured string
		want       []string
	}{
		{"direct then proxy", false, proxy, []string{"hub.example.test:443", "proxy.example.test:8118"}},
		{"proxy then direct", true, proxy, []string{"proxy.example.test:8118", "hub.example.test:443"}},
		{"no proxy available", false, "", []string{"hub.example.test:443", "hub.example.test:443"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", tc.configured)
			t.Setenv("https_proxy", "")
			old := http.DefaultTransport
			tr := old.(*http.Transport).Clone()
			tr.Proxy = func(r *http.Request) (*url.URL, error) {
				if tc.firstProxy {
					return url.Parse(proxy)
				}
				return nil, nil
			}
			var got []string
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				got = append(got, addr)
				return nil, errors.New("test dial refused")
			}
			http.DefaultTransport = tr
			t.Cleanup(func() { http.DefaultTransport = old; tr.CloseIdleConnections() })
			if _, err := cliCall("POST", "/api/super/send", map[string]string{"text": "once"}); err == nil {
				t.Fatal("expected dial failure")
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("dials=%v want %v", got, tc.want)
			}
		})
	}
}

func TestIsolatedCLIWorkerRelayConnectBudget(t *testing.T) {
	id := uuid.NewString()
	t.Setenv("DUOMU_HOME", filepath.Join(t.TempDir(), "worker-homes", id))
	t.Setenv(callerTokenEnv, workerCallerTokenPrefix+id+".fixture")
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Connect budgets must not cut off valid work after GotConn.
		time.Sleep(cliRelayConnectTimeout + 100*time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hub.Close()
	t.Setenv(hubURLEnv, hub.URL)
	old := http.DefaultTransport
	tr := old.(*http.Transport).Clone()
	dial := tr.DialContext
	release := make(chan struct{})
	defer close(release)
	const stale = "127.0.0.1:1"
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == stale {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return nil, errors.New("closed")
			}
		}
		return dial(ctx, network, addr)
	}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = old; tr.CloseIdleConnections() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "/api/super/send", strings.NewReader("once"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cliConnect(req, hub.URL, "http://"+stale, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatal(resp.Status)
	}
}

func TestIsolatedCLIWorkerRelayUpstreamFailure(t *testing.T) {
	id := uuid.NewString()
	root := t.TempDir()
	t.Setenv("DUOMU_HOME", filepath.Join(root, "worker-homes", id))
	t.Setenv(callerTokenEnv, workerCallerTokenPrefix+id+".fixture")
	var direct, relayed atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		if r.Method != http.MethodGet {
			t.Error("replayed a write after relay accepted it")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hub.Close()
	t.Setenv(hubURLEnv, hub.URL)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayed.Add(1)
		if r.URL.Path != "/hub-error" {
			w.Header().Set(localProxyErrorHeader, "1")
		}
		http.Error(w, "unreachable", http.StatusBadGateway)
	}))
	defer relay.Close()
	if err := os.WriteFile(filepath.Join(root, "node-ui"), []byte(hub.URL+"\n"+relay.URL), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cliCall("GET", "/relay-error", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cliCall("GET", "/hub-error", nil); err == nil {
		t.Fatal("masked upstream status")
	}
	for _, path := range []string{"/api/super/send", "/api/super/spawn", "/api/super/ext/larkx/do"} {
		if _, err := cliCall("POST", path, map[string]string{"action": "write"}); err == nil {
			t.Fatalf("masked ambiguous write: %s", path)
		}
	}
	if direct.Load() != 1 || relayed.Load() != 5 {
		t.Fatalf("direct=%d relay=%d", direct.Load(), relayed.Load())
	}
}

// A POST with no body is still a write. Losing its response must not make
// either the relay or the CLI try the operation again.
func TestIsolatedCLIWorkerRelayNoBodyPostNotReplayed(t *testing.T) {
	for _, dropAt := range []string{"relay", "hub"} {
		t.Run(dropAt, func(t *testing.T) {
			root := t.TempDir()
			id := uuid.NewString()
			t.Setenv("DUOMU_HOME", filepath.Join(root, "worker-homes", id))
			t.Setenv(callerTokenEnv, workerCallerTokenPrefix+id+".fixture")

			var writes, direct atomic.Int32
			var warmPeer atomic.Value
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					warmPeer.Store(r.RemoteAddr)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				writes.Add(1)
				if r.Method != http.MethodPost || r.Body != http.NoBody || r.ContentLength != 0 {
					t.Errorf("expected a bodyless POST, got %s with length %d", r.Method, r.ContentLength)
				}
				if warmPeer.Load() != r.RemoteAddr {
					t.Error("write did not use the warmed connection")
				}
				panic(http.ErrAbortHandler)
			}))
			defer receiver.Close()
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				direct.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer fallback.Close()
			t.Setenv(hubURLEnv, fallback.URL)
			local := receiver.URL
			if dropAt == "hub" {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				local = startLocalUI(ctx, "127.0.0.1:0", receiver.URL, &Server{}, nil)
				if local == "" {
					t.Fatal("relay not listening")
				}
			}
			if err := os.WriteFile(filepath.Join(root, "node-ui"), []byte(fallback.URL+"\n"+local), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := cliCall(http.MethodGet, "/warm", nil); err != nil {
				t.Fatal(err)
			}
			_, err := cliCall(http.MethodPost, "/api/super/send", nil)
			var transportErr *cliTransportError
			if !errors.As(err, &transportErr) || writes.Load() != 1 || direct.Load() != 0 {
				t.Fatalf("writes=%d fallback=%d err=%v", writes.Load(), direct.Load(), err)
			}
		})
	}
}
