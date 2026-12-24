package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNeedsLinuxHeadlessAgyKeyring(t *testing.T) {
	emptyHome := t.TempDir()
	tokenHome := t.TempDir()
	tokenDir := filepath.Join(tokenHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokenDir, "antigravity-oauth-token"), []byte(`{"token":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		goos string
		home string
		env  []string
		want bool
	}{
		{
			name: "linux headless no display no ssh",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"},
			want: true,
		},
		{
			name: "linux display without dbus and no file token stays native desktop",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "DISPLAY=:0"},
			want: false,
		},
		{
			name: "linux wayland without dbus and no file token stays native desktop",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "WAYLAND_DISPLAY=wayland-0"},
			want: false,
		},
		{
			name: "linux desktop with display and dbus and no file token",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "DISPLAY=:0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"},
			want: false,
		},
		{
			name: "linux wayland desktop with dbus and no file token",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "WAYLAND_DISPLAY=wayland-0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"},
			want: false,
		},
		{
			name: "linux desktop with ssh file oauth token on disk",
			goos: "linux",
			home: tokenHome,
			env:  []string{"PATH=/usr/bin", "DISPLAY=:0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"},
			want: true,
		},
		{
			name: "linux already has SSH_CONNECTION",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "SSH_CONNECTION=192.0.2.1 12345 192.0.2.2 22"},
			want: false,
		},
		{
			name: "linux already has SSH_CLIENT",
			goos: "linux",
			home: emptyHome,
			env:  []string{"PATH=/usr/bin", "SSH_CLIENT=192.0.2.1 12345 22"},
			want: false,
		},
		{
			name: "darwin never injects even headless with file token",
			goos: "darwin",
			home: tokenHome,
			env:  []string{"PATH=/usr/bin"},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := needsLinuxHeadlessAgyKeyring(tc.goos, tc.home, tc.env); got != tc.want {
				t.Fatalf("needsLinuxHeadlessAgyKeyring(%q, ..., %v) = %v, want %v", tc.goos, tc.env, got, tc.want)
			}
			env, changed := applyLinuxHeadlessKeyringEnv(tc.goos, tc.home, tc.env)
			if changed != tc.want {
				t.Fatalf("applyLinuxHeadlessKeyringEnv changed = %v, want %v", changed, tc.want)
			}
			if tc.want {
				if envLookup(env, "SSH_CONNECTION") == "" {
					t.Fatalf("expected SSH_CONNECTION to be injected, got %v", env)
				}
			} else if envLookup(tc.env, "SSH_CONNECTION") != envLookup(env, "SSH_CONNECTION") {
				t.Fatalf("expected SSH_CONNECTION unchanged: before=%q after=%q", envLookup(tc.env, "SSH_CONNECTION"), envLookup(env, "SSH_CONNECTION"))
			}
		})
	}
}

func TestAgyModelsProbeEnvAndDiagnostics(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "agy")
	oldBin, hadBin := binCache.Swap("agy", bin)
	oldVariants := agyKnownVariants()
	t.Cleanup(func() {
		if hadBin {
			binCache.Store("agy", oldBin)
		} else {
			binCache.Delete("agy")
		}
		agyListCache.Lock()
		agyListCache.list = oldVariants
		agyListCache.Unlock()
		resetShellProxyCache()
	})

	// Clear ambient proxy and desktop variables so tests control them explicitly.
	for _, k := range []string{
		"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
		"all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY",
		"DISPLAY", "WAYLAND_DISPLAY", "SSH_CONNECTION", "SSH_CLIENT",
	} {
		t.Setenv(k, "")
	}

	t.Run("inherits shell rc proxy and injects headless SSH_CONNECTION on linux", func(t *testing.T) {
		resetShellProxyCache()
		rcHome := t.TempDir()
		rcContent := "export http_proxy=http://127.0.0.1:17890\nexport https_proxy=http://127.0.0.1:17890\nexport NO_PROXY=127.0.0.1,localhost\n"
		for _, rc := range []string{".bashrc", ".zshrc"} {
			if err := os.WriteFile(filepath.Join(rcHome, rc), []byte(rcContent), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		envDump := filepath.Join(rcHome, "env.txt")
		script := "#!/bin/sh\n" +
			"printf 'SSH_CONNECTION=%s\\nhttp_proxy=%s\\nhttps_proxy=%s\\nNO_PROXY=%s\\nNO_OPEN_BROWSER=%s\\n' \"$SSH_CONNECTION\" \"$http_proxy\" \"$https_proxy\" \"$NO_PROXY\" \"$NO_OPEN_BROWSER\" > " + shellQuote(envDump) + "\n" +
			"printf 'gemini-4-neon-high\\tGemini 4 Neon (High)\\n'\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		s := &Server{home: rcHome}
		rec := httptest.NewRecorder()
		s.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=agy", nil))
		var info ModelInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); rec.Code != 200 || err != nil {
			t.Fatalf("GET /api/models failed: %d %s (%v)", rec.Code, rec.Body, err)
		}
		if info.Stale || info.ErrorCode != "" || len(info.Models) != 1 || info.Models[0].ID != "gemini-4-neon" {
			t.Fatalf("unexpected model info: %+v", info)
		}
		raw, err := os.ReadFile(envDump)
		if err != nil {
			t.Fatal(err)
		}
		gotEnv := string(raw)
		if !strings.Contains(gotEnv, "http_proxy=http://127.0.0.1:17890\n") ||
			!strings.Contains(gotEnv, "https_proxy=http://127.0.0.1:17890\n") ||
			!strings.Contains(gotEnv, "NO_PROXY=127.0.0.1,localhost\n") {
			t.Fatalf("expected shell rc proxy vars in agy models env, got:\n%s", gotEnv)
		}
		if runtime.GOOS == "linux" && !strings.Contains(gotEnv, "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 0\n") {
			t.Fatalf("expected headless SSH_CONNECTION on linux, got:\n%s", gotEnv)
		}
	})

	t.Run("inherits alias proxy when process and shell rc have no proxy", func(t *testing.T) {
		resetShellProxyCache()
		aliasHome := t.TempDir()
		envDump := filepath.Join(aliasHome, "alias-env.txt")
		script := "#!/bin/sh\n" +
			"printf 'https_proxy=%s\\nNO_PROXY=%s\\n' \"$https_proxy\" \"$NO_PROXY\" > " + shellQuote(envDump) + "\n" +
			"printf 'gemini-4-carbon-medium\\tGemini 4 Carbon (Medium)\\n'\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		al, ok := parseLauncher("agyn", "https_proxy=http://127.0.0.1:18888 NO_PROXY=.example.test agy --model gemini-4-carbon")
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		s := &Server{home: aliasHome}
		s.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
		rec := httptest.NewRecorder()
		s.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=agy", nil))
		if rec.Code != 200 {
			t.Fatalf("status = %d %s", rec.Code, rec.Body)
		}
		raw, err := os.ReadFile(envDump)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "https_proxy=http://127.0.0.1:18888\n") ||
			!strings.Contains(string(raw), "NO_PROXY=.example.test\n") {
			t.Fatalf("expected alias proxy vars in agy models env, got:\n%s", raw)
		}
	})

	t.Run("classifies failures and redacts credentials", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			script   string
			wantCode string
		}{
			{
				name:     "empty json array means auth_required",
				script:   "printf '[]\\n'",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "gnome-keyring error means auth_required",
				script:   "echo 'Error: gnome-keyring returned empty secret; not logged in (ya29.secret-token-12345)' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "proxy dial error means network_error without leaking proxy credentials",
				script:   "echo 'Post https://cloudcode-pa.googleapis.com: proxyconnect tcp: dial tcp http://user:topsecret@127.0.0.1:7890: connection refused' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "proxy 407 authentication required means network_error without leaking proxy credentials",
				script:   "echo 'Error: 407 Proxy Authentication Required via http://user:topsecret@127.0.0.1:7890' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "proxyconnect 403 forbidden means network_error without leaking proxy credentials",
				script:   "echo 'Post https://cloudcode-pa.googleapis.com: proxyconnect tcp: dial tcp http://user:topsecret@127.0.0.1:7890: 403 Forbidden' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "proxy 403 rejection without proxyconnect means network_error without leaking proxy credentials",
				script:   "echo 'Received HTTP code 403 from proxy http://user:topsecret@127.0.0.1:7890 after CONNECT' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "proxy CONNECT 403 tunnel rejection means network_error without leaking proxy credentials",
				script:   "echo 'proxy http://user:topsecret@127.0.0.1:7890: CONNECT cloudcode-pa.googleapis.com:443: 403 Forbidden' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "tunneling statusCode=407 means network_error",
				script:   "echo 'Error: tunneling socket could not be established, statusCode=407' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "CONNECT rejection without a proxy prefix means network_error",
				script:   "echo 'CONNECT example.test:443: 403 Forbidden' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "upstream 403 on the same line as a successful CONNECT means auth_required",
				script:   "echo 'proxy CONNECT 200 tunnel connection established; upstream HTTP 403 Forbidden' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "tunneling statusCode=403 means network_error",
				script:   "echo 'Error: tunneling socket could not be established, statusCode=403' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "genuine 401 unauthorized still means auth_required",
				script:   "echo 'Error: HTTP 401 Unauthorized (Bearer supersecrettoken999)' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "genuine 403 forbidden without proxy still means auth_required",
				script:   "echo 'Error: 403 Forbidden - authentication required' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "mixed proxy config log with genuine upstream 401 still means auth_required",
				script:   "printf 'DEBUG: using proxy http://user:topsecret@127.0.0.1:7890\\nError: HTTP 401 Unauthorized\\n' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "mixed proxy config log with genuine upstream 403 on same line still means auth_required",
				script:   "echo 'Request via proxy http://user:topsecret@127.0.0.1:7890 failed: HTTP 403 Forbidden' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "verbose proxy-authorization request header with CONNECT 200 and upstream 401 still means auth_required",
				script:   "printf '> CONNECT cloudcode-pa.googleapis.com:443 HTTP/1.1\\n> Proxy-Authorization: [redacted]\\n< HTTP/1.1 200 Connection established\\n< HTTP/1.1 401 Unauthorized\\n' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "verbose proxy-authorization request header with CONNECT 200 and upstream 403 still means auth_required",
				script:   "printf '> CONNECT cloudcode-pa.googleapis.com:443 HTTP/1.1\\n> Proxy-Authorization: [redacted]\\n< HTTP/1.1 200 Connection established\\n< HTTP/1.1 403 Forbidden\\n' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "standalone 407 means network_error",
				script:   "echo '407' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "proxy-authenticate response header means network_error",
				script:   "printf '< HTTP/1.1 407 Proxy Authentication Required\\n< Proxy-Authenticate: Basic realm=\"proxy\"\\n' >&2; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "genuine not logged in mentioning proxy port 4030 still means auth_required",
				script:   "echo 'Error: not logged in (http_proxy=http://user:topsecret@127.0.0.1:4030)' >&2; exit 1",
				wantCode: modelErrAuthRequired,
			},
			{
				name:     "generic failure means command_failed",
				script:   "echo 'unexpected panic Bearer supersecrettoken999' >&2; exit 2",
				wantCode: modelErrCommandFailed,
			},
			{
				name:     "nonzero exit stdout two-space diagnostic with credentials is never parsed as model",
				script:   "printf 'proxy_error  http://user:topsecret@127.0.0.1:7890 connection refused\\n'; exit 1",
				wantCode: modelErrNetworkError,
			},
			{
				name:     "nonzero exit stdout generic diagnostic with token is never parsed as model",
				script:   "printf 'fatal_err  Bearer supersecrettoken999 unexpected failure\\n'; exit 1",
				wantCode: modelErrCommandFailed,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				s := &Server{home: t.TempDir()}
				rec := httptest.NewRecorder()
				s.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=agy", nil))
				var info ModelInfo
				if err := json.Unmarshal(rec.Body.Bytes(), &info); rec.Code != 200 || err != nil {
					t.Fatalf("GET /api/models failed: %d %s (%v)", rec.Code, rec.Body, err)
				}
				if !info.Stale || info.ErrorCode != tc.wantCode || len(info.Models) != 0 {
					t.Fatalf("got stale=%v code=%q models=%+v err=%q, want stale=true code=%q models=[]", info.Stale, info.ErrorCode, info.Models, info.Error, tc.wantCode)
				}
				if info.Error == "" {
					t.Fatalf("expected non-empty sanitized error summary for %q", tc.wantCode)
				}
				body := rec.Body.String()
				for _, leak := range []string{"topsecret", "ya29.secret", "supersecrettoken999", "user:"} {
					if strings.Contains(body, leak) {
						t.Fatalf("credential/raw stderr leaked into API response: %s", body)
					}
				}
			})
		}
	})

	t.Run("propagates error_code across remote node /api/models", func(t *testing.T) {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'dial tcp 127.0.0.1:7890: connection refused' >&2\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		node := &Server{home: t.TempDir(), node: true}
		h, machine := remoteNode(t, newFakeHerdr(t), http.HandlerFunc(node.listModels), true)
		hub := &Server{home: t.TempDir(), herdr: h}
		rec := httptest.NewRecorder()
		hub.routed(hub.listModels)(rec, httptest.NewRequest(http.MethodGet, "/api/models?kind=agy&machine="+machine.ID, nil))
		var info ModelInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); rec.Code != 200 || err != nil {
			t.Fatalf("remote /api/models failed: %d %s (%v)", rec.Code, rec.Body, err)
		}
		if !info.Stale || info.ErrorCode != modelErrNetworkError || info.Error == "" {
			t.Fatalf("expected remote network_error diagnostics, got %+v", info)
		}
	})

	t.Run("router quota probe receives alias proxy and headless SSH_CONNECTION", func(t *testing.T) {
		resetShellProxyCache()
		probeHome := t.TempDir()
		probeBinDir := filepath.Join(probeHome, "bin")
		if err := os.MkdirAll(probeBinDir, 0o700); err != nil {
			t.Fatal(err)
		}
		probeBin := filepath.Join(probeBinDir, "agy")
		t.Setenv("PATH", probeBinDir+":/usr/bin:/bin")
		envDump := filepath.Join(probeHome, "probe-env.txt")
		script := "#!/bin/sh\n" +
			"printf 'SSH_CONNECTION=%s\\nhttps_proxy=%s\\nNO_PROXY=%s\\n' \"$SSH_CONNECTION\" \"$https_proxy\" \"$NO_PROXY\" > " + shellQuote(envDump) + "\n" +
			`printf '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remainingFraction":0.8},{"id":"gemini-weekly","window":"weekly","remainingFraction":0.9}]}]}}}\n'` + "\n"
		if err := os.WriteFile(probeBin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		al, ok := parseLauncher("agyn", "https_proxy=http://127.0.0.1:19999 NO_PROXY=localhost agy --model gemini-4-neon")
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		s := &Server{home: probeHome}
		s.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)
		got := s.runRouterQuotaProbe(t.Context(), routerTargetRef{Kind: "antigravity", Alias: "agyn"})
		if got.Status != probeHealthy {
			t.Fatalf("probe status = %+v, want healthy", got)
		}
		raw, err := os.ReadFile(envDump)
		if err != nil {
			t.Fatal(err)
		}
		gotEnv := string(raw)
		if !strings.Contains(gotEnv, "https_proxy=http://127.0.0.1:19999\n") ||
			!strings.Contains(gotEnv, "NO_PROXY=localhost\n") {
			t.Fatalf("expected alias proxy in agy usage env, got:\n%s", gotEnv)
		}
		if runtime.GOOS == "linux" && !strings.Contains(gotEnv, "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 0\n") {
			t.Fatalf("expected headless SSH_CONNECTION in agy usage env, got:\n%s", gotEnv)
		}
	})

	t.Run("aside agy receives headless SSH_CONNECTION on linux", func(t *testing.T) {
		asideHome := t.TempDir()
		envDump := filepath.Join(asideHome, "aside-env.txt")
		script := "#!/bin/sh\n" +
			"cat >/dev/null\n" +
			"printf 'SSH_CONNECTION=%s\\n' \"$SSH_CONNECTION\" > " + shellQuote(envDump) + "\n" +
			"printf '%s\\n' '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"ok\"}}'\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		s := &Server{home: asideHome}
		reply, err := s.runAside(t.Context(), asideRun{Kind: "agy", Prompt: "hello"})
		if err != nil || reply != "ok" {
			t.Fatalf("runAside = %q, %v", reply, err)
		}
		raw, err := os.ReadFile(envDump)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "linux" && string(raw) != "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 0\n" {
			t.Fatalf("expected headless SSH_CONNECTION in aside agy env, got %q", string(raw))
		}
	})
}
