package duomu

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestClaudeSessionContextUsesLaunch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFiles(t, dir, map[string]string{"session.jsonl": `{"type":"assistant","requestedModel":"claude-sonnet-4-6","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":2000,"cache_read_input_tokens":38000}}}
`})
	s := &Server{home: t.TempDir()}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_CODE_DISABLE_1M_CONTEXT", "1")
	t.Setenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW", "100000")
	t.Setenv("CLAUDE_AUTOCOMPACT_PCT_OVERRIDE", "50")
	const oneM = "claude-sonnet-4-6[1m]"
	for _, tc := range []struct {
		name   string
		args   []string
		env    map[string]string
		window int
	}{
		{"launch suffix stripped in the log", []string{"--model", oneM}, nil, 1_000_000},
		{"alias environment", []string{"--model", oneM}, map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "500000", "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "95"}, 475_000},
		{"beta flag", []string{"--betas", claudeExtendedBeta}, nil, 1_000_000},
		{"launch flag", []string{"--model", oneM, "--autocompact", "500k"}, nil, 500_000},
		{"disable 1M", []string{"--model", oneM, "--autocompact", "500k"}, map[string]string{"CLAUDE_CODE_DISABLE_1M_CONTEXT": "1"}, 200_000},
		{"disabled compaction", []string{"--model", oneM, "--autocompact", "500k"}, map[string]string{"DISABLE_COMPACT": "1"}, 1_000_000},
		{"switched model", []string{"--model", "claude-opus-4-6[1m]"}, nil, 200_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := s.usageFromLaunch(path, "claude", "", 0, &procLaunch{args: tc.args, env: tc.env})
			if u.Used != 40_000 || u.Window != tc.window {
				t.Fatalf("usage = %+v, want 40000/%d", u, tc.window)
			}
		})
	}
}

func TestClaudeNativeExtendedContext(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	s := &Server{home: t.TempDir()}
	for _, model := range []string{"claude-opus-5-5", "claude-fable-5-2", "claude-haiku-5-5", "claude-sonnet-5"} {
		u := s.claudeContext(ctxUsage{Model: model}, &procLaunch{}, "")
		if u.Window != 1_000_000 {
			t.Errorf("%s window = %d", model, u.Window)
		}
	}
}

func TestCodexContextUsesRolloutAndCompactionConfig(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"config.toml": "model_catalog_json = 'models.json'\nmodel_context_window = 500_000\n[profiles.short]\nmodel_auto_compact_token_limit = 300_000\n",
		"models.json": `{"models":[{"slug":"test-model","context_window":400000,"max_context_window":500000,"effective_context_window_percent":95,"auto_compact_token_limit":420000}]}`,
		"rollout.jsonl": `{"type":"turn_context","payload":{"model":"test-model"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":47500},"model_context_window":475000}}}
`,
	})
	s := &Server{home: t.TempDir()}
	for _, tc := range []struct {
		name   string
		args   []string
		window int
	}{
		{"catalog default", nil, 420_000},
		{"selected profile", []string{"--profile=short"}, 300_000},
		{"CLI override", []string{"-p", "short", "-c", "model_auto_compact_token_limit=525000"}, 450_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := s.usageFromLaunch(filepath.Join(dir, "rollout.jsonl"), "codex", t.TempDir(), 0, &procLaunch{args: tc.args, env: map[string]string{"CODEX_HOME": dir}})
			if u.Used != 47_500 || u.Window != tc.window || u.Pct() != 47_500*100/tc.window {
				t.Fatalf("usage = %+v, wanted 47500/%d", u, tc.window)
			}
		})
	}
}

func TestPaneContextUsesSessionConfigDirectory(t *testing.T) {
	s := &Server{home: t.TempDir()}
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			var key, path, transcript string
			var want int
			switch kind {
			case "claude":
				key, path, want = "CLAUDE_CONFIG_DIR", "projects/sample/session.jsonl", 350_000
				transcript = `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1234}}}` + "\n"
				writeFiles(t, dir, map[string]string{"settings.json": `{"autoCompactWindow":450000,"modelSettings":{"CLAUDE-OPUS-5-5[1M]":{"autoCompactWindow":350000}}}`})
				writeFiles(t, filepath.Join(dir, ".claude"), map[string]string{"settings.json": `{"autoCompactWindow":null}`})
			case "codex":
				key, path, want = "CODEX_HOME", "sessions/2026/12/02/rollout-fixture-session.jsonl", 400_000
				transcript = `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":1234},"model_context_window":475000}}}` + "\n"
				writeFiles(t, dir, map[string]string{"config.toml": "profile = 'short'\n[profiles.short]\nmodel_auto_compact_token_limit = 400000\n"})
			}
			writeFiles(t, dir, map[string]string{path: transcript})
			s.contextLaunches.Store("pane", contextLaunch{pid: os.Getpid(), kind: kind, session: "session", at: time.Now(), launch: &procLaunch{env: map[string]string{key: dir}}})
			if launch := s.paneLaunch(t.Context(), "pane", kind, ""); launch == nil || launch.env[key] != dir {
				t.Fatalf("launch without a session ID = %+v", launch)
			}
			for range 2 {
				gotPath, u := s.paneContext(t.Context(), kind, "session", "pane", dir, 0)
				if wantPath := filepath.Join(dir, path); gotPath != wantPath || u.Window != want || u.Used != 1234 {
					t.Fatalf("path = %q, usage = %+v; want %q and 1234/%d", gotPath, u, wantPath, want)
				}
			}
		})
	}
}

func TestContextConfigCacheInvalidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	writeFiles(t, dir, map[string]string{"config.toml": "model_context_window = 500000\n"})
	value := func() string { return readCodexConfig(path).value("", "model_context_window") }
	if got := value(); got != "500000" {
		t.Fatalf("initial value = %q", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"config.toml": "model_context_window = 600000\n"})
	if err := os.Chtimes(path, info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := value(); got != "600000" {
		t.Fatalf("after mtime change = %q", got)
	}
	writeFiles(t, dir, map[string]string{"config.toml": "model_context_window = 700000\n\n"})
	mtime := info.ModTime().Add(time.Second)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if got := value(); got != "700000" {
		t.Fatalf("after size change = %q", got)
	}
}

func TestContextPrefersOuterCLIProcess(t *testing.T) {
	group := []proc{{pid: 13, args: []string{"/bin/codex"}}, {pid: 11, args: []string{"node", "/bin/codex.js", "-c", "model_context_window=500000"}}}
	tree := map[int]*proc{0: {pid: 0}, 2: {pid: 2}, 11: {pid: 11, ppid: 2}, 12: {pid: 12, ppid: 11}, 13: {pid: 13, ppid: 12}}
	if got := outerForeground(group, tree); got == nil || got.pid != 11 {
		t.Fatalf("wrapped launch: %+v", got)
	}
	tree[13].ppid = 2
	if got := outerForeground(group, tree); got != nil {
		t.Fatalf("chose one of two unrelated launches: %+v", got)
	}
}

func TestPaneContextReadLaunchFailureUsesConfiguredRootAndDoesNotCache(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			customDir := t.TempDir()
			aliasDir := t.TempDir()
			var key, defaultDir, relPath string
			var customWindow, aliasWindow int
			writeFixture := func(root string, tokens, compact int) {
				switch kind {
				case "claude":
					writeFiles(t, root, map[string]string{
						"settings.json": `{"autoCompactWindow":` + strconv.Itoa(compact) + `}`,
						relPath:         `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":` + strconv.Itoa(tokens) + `}}}` + "\n",
					})
				case "codex":
					writeFiles(t, root, map[string]string{
						"config.toml": "model_auto_compact_token_limit = " + strconv.Itoa(compact) + "\n",
						relPath:       `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":` + strconv.Itoa(tokens) + `},"model_context_window":475000}}}` + "\n",
					})
				}
			}
			switch kind {
			case "claude":
				key, defaultDir, relPath = "CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"), "projects/sample/session.jsonl"
				customWindow, aliasWindow = 350_000, 320_000
			case "codex":
				key, defaultDir, relPath = "CODEX_HOME", filepath.Join(home, ".codex"), "sessions/2026/12/08/rollout-fixture-session.jsonl"
				customWindow, aliasWindow = 360_000, 310_000
			}
			writeFixture(defaultDir, 9999, 250_000)
			writeFixture(customDir, 1234, customWindow)
			writeFixture(aliasDir, 5678, aliasWindow)
			t.Setenv(key, customDir)

			h := fakePaneForegroundHerdr(t, func() (int, string) { return os.Getpid(), kind })
			s := &Server{home: home, herdr: h}

			// Empty pane falls back to claudeRoot / codexRoot rather than ~/.claude / ~/.codex.
			if gotPath, u := s.paneContext(t.Context(), kind, "session", "", "", 0); gotPath != filepath.Join(customDir, relPath) || u.Used != 1234 || u.Window != customWindow {
				t.Fatalf("pane=\"\": path=%q usage=%+v; want %q 1234/%d", gotPath, u, filepath.Join(customDir, relPath), customWindow)
			}

			// Explicit process env without the override still resolves relative to HOME.
			if got := s.launchConfigRoot(kind, map[string]string{"HOME": home}); got != defaultDir {
				t.Fatalf("launchConfigRoot with explicit env = %q, want %q", got, defaultDir)
			}

			origRead := readPaneLaunch
			t.Cleanup(func() { readPaneLaunch = origRead })
			var readCalls int
			readPaneLaunch = func(pid int) *procLaunch {
				readCalls++
				switch readCalls {
				case 1:
					return nil
				case 2:
					return &procLaunch{}
				default:
					return &procLaunch{env: map[string]string{key: aliasDir, "UNRELATED_SECRET": "drop"}}
				}
			}

			// Calls 1 & 2 fail to read env: must use customDir and must not cache for 20s.
			for attempt := 1; attempt <= 2; attempt++ {
				gotPath, u := s.paneContext(t.Context(), kind, "session", "pane-1", "", 0)
				if wantPath := filepath.Join(customDir, relPath); gotPath != wantPath || u.Used != 1234 || u.Window != customWindow {
					t.Fatalf("attempt %d: path=%q usage=%+v; want %q 1234/%d", attempt, gotPath, u, wantPath, customWindow)
				}
				if _, cached := s.contextLaunches.Load("pane-1"); cached {
					t.Fatalf("attempt %d: failed launch read was cached", attempt)
				}
			}
			if readCalls != 2 {
				t.Fatalf("readCalls after two failures = %d, want 2", readCalls)
			}

			// Call 3 succeeds immediately without waiting 20s, switches to aliasDir, and caches.
			gotPath, u := s.paneContext(t.Context(), kind, "session", "pane-1", "", 0)
			if wantPath := filepath.Join(aliasDir, relPath); gotPath != wantPath || u.Used != 5678 || u.Window != aliasWindow {
				t.Fatalf("recovered call: path=%q usage=%+v; want %q 5678/%d", gotPath, u, wantPath, aliasWindow)
			}
			cached, ok := s.contextLaunches.Load("pane-1")
			if !ok {
				t.Fatal("successful launch read was not cached")
			}
			if _, leaked := cached.(contextLaunch).launch.env["UNRELATED_SECRET"]; leaked {
				t.Fatal("non-context env key remained in cache")
			}

			// Call 4 hits the cache and does not re-read process launch.
			if gotPath, u := s.paneContext(t.Context(), kind, "session", "pane-1", "", 0); gotPath != filepath.Join(aliasDir, relPath) || u.Used != 5678 || u.Window != aliasWindow {
				t.Fatalf("cached call: path=%q usage=%+v", gotPath, u)
			}
			if readCalls != 3 {
				t.Fatalf("readCalls after cached call = %d, want 3", readCalls)
			}
		})
	}
}

func TestPaneLaunchSessionSwitchFailureEvictsStaleCache(t *testing.T) {
	home := t.TempDir()
	fallbackDir := t.TempDir()
	dirA := t.TempDir()
	dirB := t.TempDir()
	t.Setenv("CODEX_HOME", fallbackDir)

	h := fakePaneForegroundHerdr(t, func() (int, string) { return os.Getpid(), "codex" })
	s := &Server{home: home, herdr: h}

	origRead := readPaneLaunch
	t.Cleanup(func() { readPaneLaunch = origRead })
	var readCalls int
	readPaneLaunch = func(pid int) *procLaunch {
		readCalls++
		switch readCalls {
		case 1:
			return &procLaunch{env: map[string]string{"CODEX_HOME": dirA}}
		case 2:
			return nil
		case 3:
			return &procLaunch{}
		default:
			return &procLaunch{env: map[string]string{"CODEX_HOME": dirB}}
		}
	}

	// Session A is read and cached with an alive PID.
	if got := s.paneLaunch(t.Context(), "pane-switch", "codex", "session-a"); got == nil || got.env["CODEX_HOME"] != dirA {
		t.Fatalf("session-a launch = %+v, want CODEX_HOME=%q", got, dirA)
	}

	// Session B misses cache and fails readLaunch: stale A entry must be evicted.
	if got := s.paneLaunch(t.Context(), "pane-switch", "codex", "session-b"); got == nil || got.env != nil {
		t.Fatalf("session-b failed launch = %+v, want nil env", got)
	}
	if _, cached := s.contextLaunches.Load("pane-switch"); cached {
		t.Fatal("stale session-a cache entry survived session-b read failure")
	}

	// Empty-session lookup (like Codex contextFor) must not reacquire session A.
	if got := s.paneLaunch(t.Context(), "pane-switch", "codex", ""); got == nil || got.env != nil {
		t.Fatalf("empty-session lookup after failure = %+v, want nil env", got)
	}
	if root := s.launchConfigRoot("codex", nil); root != fallbackDir {
		t.Fatalf("fallback root = %q, want %q", root, fallbackDir)
	}
	if readCalls != 3 {
		t.Fatalf("readCalls after empty-session retry = %d, want 3", readCalls)
	}

	// Next empty-session lookup succeeds and caches session B's config dir.
	if got := s.paneLaunch(t.Context(), "pane-switch", "codex", ""); got == nil || got.env["CODEX_HOME"] != dirB {
		t.Fatalf("recovered empty-session launch = %+v, want CODEX_HOME=%q", got, dirB)
	}
	if readCalls != 4 {
		t.Fatalf("readCalls after recovery = %d, want 4", readCalls)
	}
}

func TestPaneLaunchConcurrentSwitchPreventsStaleWriteBack(t *testing.T) {
	home := t.TempDir()
	dirA, fallbackDir, dirB := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, dirA, map[string]string{"config.toml": "model_auto_compact_token_limit = 200000\n"})
	writeFiles(t, fallbackDir, map[string]string{"config.toml": "model_auto_compact_token_limit = 300000\n"})
	writeFiles(t, dirB, map[string]string{"config.toml": "model_auto_compact_token_limit = 400000\n"})
	t.Setenv("CODEX_HOME", fallbackDir)

	pidA := os.Getpid()
	pidB := os.Getppid()
	if pidB <= 0 || pidB == pidA || !alive(pidB) {
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		pidB = cmd.Process.Pid
	}

	var fgPID atomic.Int64
	fgPID.Store(int64(pidA))
	h := fakePaneForegroundHerdr(t, func() (int, string) { return int(fgPID.Load()), "codex" })
	s := &Server{home: home, herdr: h}

	origRead := readPaneLaunch
	t.Cleanup(func() { readPaneLaunch = origRead })
	aReading, releaseA := make(chan struct{}), make(chan struct{})
	bReading, releaseB := make(chan struct{}), make(chan struct{})
	var readCalls atomic.Int32
	readPaneLaunch = func(pid int) *procLaunch {
		call := readCalls.Add(1)
		switch pid {
		case pidA:
			close(aReading)
			<-releaseA
			return &procLaunch{env: map[string]string{"CODEX_HOME": dirA}}
		case pidB:
			if call == 2 {
				close(bReading)
				<-releaseB
				return nil
			}
			if call == 3 {
				return nil
			}
			return &procLaunch{env: map[string]string{"CODEX_HOME": dirB}}
		default:
			return nil
		}
	}

	aDone := make(chan *procLaunch, 1)
	go func() {
		aDone <- s.paneLaunch(t.Context(), "pane-race", "codex", "session-a")
	}()
	<-aReading

	fgPID.Store(int64(pidB))
	bDone := make(chan *procLaunch, 1)
	go func() {
		bDone <- s.paneLaunch(t.Context(), "pane-race", "codex", "session-b")
	}()
	<-bReading

	// Let stale A finish before B fails: A must not publish over B's generation.
	close(releaseA)
	if got := <-aDone; got == nil || got.env["CODEX_HOME"] != dirA {
		t.Fatalf("stale A return = %+v, want CODEX_HOME=%q", got, dirA)
	}
	close(releaseB)
	if got := <-bDone; got == nil || got.env != nil {
		t.Fatalf("failed B return = %+v, want nil env", got)
	}
	if _, cached := s.contextLaunches.Load("pane-race"); cached {
		t.Fatal("stale or failed launch remained cached after concurrent switch")
	}

	// Empty-session lookup must retry pidB and fall back to CODEX_HOME (300000), never A (200000).
	launch := s.paneLaunch(t.Context(), "pane-race", "codex", "")
	if compact := s.codexCompactWindow("", "test-model", 475_000, launch); compact != 300_000 {
		t.Fatalf("empty-session lookup compact = %d, want fallback 300000 (reads=%d)", compact, readCalls.Load())
	}
	if got := readCalls.Load(); got != 3 {
		t.Fatalf("readCalls after fallback retry = %d, want 3", got)
	}

	// Next empty-session lookup immediately recovers pidB (400000) and caches it.
	launch = s.paneLaunch(t.Context(), "pane-race", "codex", "")
	if compact := s.codexCompactWindow("", "test-model", 475_000, launch); compact != 400_000 {
		t.Fatalf("recovered lookup compact = %d, want 400000 (reads=%d)", compact, readCalls.Load())
	}
	launch = s.paneLaunch(t.Context(), "pane-race", "codex", "")
	if compact := s.codexCompactWindow("", "test-model", 475_000, launch); compact != 400_000 || readCalls.Load() != 4 {
		t.Fatalf("cached lookup compact = %d, reads = %d; want 400000 and 4", compact, readCalls.Load())
	}
}

func fakePaneForegroundHerdr(t *testing.T, next func() (int, string)) *Herdr {
	t.Helper()
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(server).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			pid, kind := next()
			reply := map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"process_info": map[string]any{
						"foreground_processes": []map[string]any{{
							"pid":  pid,
							"name": kind,
							"argv": []string{kind},
						}},
					},
				},
			}
			if err := json.NewEncoder(server).Encode(reply); err != nil {
				t.Error(err)
			}
		}()
		return client, nil
	}
	return h
}
