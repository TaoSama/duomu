package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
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

func TestTopLevelUsageListsAllCLICommands(t *testing.T) {
	if !strings.Contains(serveUsageHeader, "duomu ext list") {
		t.Fatalf("top-level usage header missing dedicated ext usage:\n%s", serveUsageHeader)
	}
	if !strings.Contains(serveUsageHeader, "|ext|") {
		t.Fatalf("top-level usage header missing |ext| in subcommand list:\n%s", serveUsageHeader)
	}
	for cmd := range cliCommands {
		if cmd == "pair" {
			continue // listed on its own top-level line
		}
		if !strings.Contains(serveUsageHeader, cmd) {
			t.Errorf("top-level usage header missing registered CLI command %q:\n%s", cmd, serveUsageHeader)
		}
	}
}

func TestDedicatedConvExtHintsAndBoundaries(t *testing.T) {
	brief := convBrief("微信", InboxConv{Ext: "wechat", Name: "测试群", Anyone: true})
	for _, want := range []string{"duomu ext list", "duomu ext do", "只读"} {
		if !strings.Contains(brief, want) {
			t.Errorf("convBrief missing %q:\n%s", want, brief)
		}
	}

	for _, tc := range []struct {
		name     string
		mode     string
		wantHint bool
	}{
		{name: "owner Feishu dedicated worker gets ext hint", mode: larkOwner, wantHint: true},
		{name: "restricted third-party dedicated worker does not get ext hint", mode: larkRestricted, wantHint: false},
		{name: "allowed non-owner dedicated worker does not get owner write hint", mode: larkAllowed, wantHint: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			tr := &Trigger{
				ID:                "t100",
				Source:            larkSource,
				Thread:            "ext:larkx:chat1#topic1",
				WaitForConvWorker: true,
			}
			d := larkDelivery{actor: larkOwner, mode: tc.mode}
			if tc.mode != larkOwner {
				d.actor = larkMember
			}
			d.writePromptForAnchor(&b, tr, tr.ID, nil, "larkx-test", "duomu")
			prompt := b.String()
			hasExt := strings.Contains(prompt, "ext list") && strings.Contains(prompt, "ext do")
			if hasExt != tc.wantHint {
				t.Fatalf("mode=%s hasExt=%v, want %v\nprompt:\n%s", tc.mode, hasExt, tc.wantHint, prompt)
			}
			if tc.mode == larkRestricted && !strings.Contains(prompt, "当前是受限请求") {
				t.Fatalf("restricted prompt lost boundary header:\n%s", prompt)
			}
		})
	}
}

func TestCodexPaneEnvArgsInjectionAndSafety(t *testing.T) {
	t.Run("remote Codex pane strips machine suffix and skips secrets", func(t *testing.T) {
		env := map[string]string{
			"DUOMU_HOME":                "/tmp/duomu home",
			"COLLIE_HOME":               "/tmp/duomu home",
			"DUOMU_LEADER_CAPABILITY":   "run1.super-secret-token",
			"COLLIE_LEADER_CAPABILITY":  "run1.super-secret-token",
			workerInstanceEnv:           "11111111-2222-4333-8444-555555555555",
			"COLLIE_WORKER_INSTANCE_ID": "11111111-2222-4333-8444-555555555555",
			"DUOMU_TOKEN":               "secret-bearer",
		}
		orig := []string{"resume", "01a2a214-2733-7222-99bf-f5018fc9d5b7", "--dangerously-bypass-approvals-and-sandbox"}
		got := codexPaneEnvArgs("codex", "w1:p2@node-a", orig, env)
		want := []string{
			"resume", "01a2a214-2733-7222-99bf-f5018fc9d5b7",
			"--dangerously-bypass-approvals-and-sandbox",
			"-c", `shell_environment_policy.set.HERDR_PANE_ID="w1:p2"`,
			"-c", `shell_environment_policy.set.DUOMU_HOME="/tmp/duomu home"`,
			"-c", `shell_environment_policy.set.COLLIE_HOME="/tmp/duomu home"`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got  %q\nwant %q", got, want)
		}
		joined := strings.Join(got, " ")
		for _, forbidden := range []string{"super-secret-token", "11111111-2222", "secret-bearer", "LEADER_CAPABILITY", "WORKER_INSTANCE_ID"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("secret/internal env %q leaked into codex argv: %q", forbidden, got)
			}
		}
	})

	t.Run("non-Codex agents are untouched", func(t *testing.T) {
		orig := []string{"--dangerously-skip-permissions"}
		for _, kind := range []string{"claude", "agy", ""} {
			got := codexPaneEnvArgs(kind, "w1:p1", orig, map[string]string{"DUOMU_HOME": "/tmp/d"})
			if !slices.Equal(got, orig) {
				t.Fatalf("kind=%q modified args: got %q, want %q", kind, got, orig)
			}
		}
	})

	t.Run("inserts before -- and replaces spoofed caller HERDR_PANE_ID override", func(t *testing.T) {
		orig := []string{
			"-c", `shell_environment_policy.set.HERDR_PANE_ID="spoof:p9"`,
			"--config=shell_environment_policy.set.HERDR_PANE_ID=\"spoof:p8\"",
			"-c", `model_reasoning_effort="high"`,
			"--", "prompt text",
		}
		got := codexPaneEnvArgs("codex", "w2:p3", orig, nil)
		want := []string{
			"-c", `model_reasoning_effort="high"`,
			"-c", `shell_environment_policy.set.HERDR_PANE_ID="w2:p3"`,
			"--", "prompt text",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got  %q\nwant %q", got, want)
		}
	})

	t.Run("aliasArgs preserves codex pane override alongside alias -c flags", func(t *testing.T) {
		a := &LauncherAlias{
			Name: "cx",
			Kind: "codex",
			Args: []string{"-m", "gpt-6", "-c", `model_reasoning_effort="high"`},
		}
		args := codexPaneEnvArgs("codex", "w3:p4@node-a", []string{"resume", "abc"}, nil)
		forwarded := aliasArgs(a, args)
		want := []string{"resume", "abc", "-c", `shell_environment_policy.set.HERDR_PANE_ID="w3:p4"`}
		if !slices.Equal(forwarded, want) {
			t.Fatalf("aliasArgs = %q, want %q", forwarded, want)
		}
	})

	t.Run("malformed pane ID with whitespace or control chars is rejected", func(t *testing.T) {
		for _, bad := range []string{"", "w1:p1 extra", "w1:p1\nbad"} {
			got := codexPaneEnvArgs("codex", bad, []string{"--no-alt-screen"}, nil)
			if !slices.Equal(got, []string{"--no-alt-screen"}) {
				t.Fatalf("bad pane %q unexpectedly injected args: %q", bad, got)
			}
		}
	})
}

type startSpyConn struct {
	net.Conn
	mu    sync.Mutex
	buf   bytes.Buffer
	onReq func(method string, params map[string]any)
}

func (c *startSpyConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.buf.Write(p)
	for {
		line, err := c.buf.ReadBytes('\n')
		if err != nil {
			c.buf.Write(line)
			break
		}
		var req struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(line, &req) == nil && c.onReq != nil {
			c.onReq(req.Method, req.Params)
		}
	}
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func TestStartPreparedAgentInjectsCodexPaneEnv(t *testing.T) {
	f := newFakeHerdr(t)
	var mu sync.Mutex
	var startArgs []string
	var startKind string
	sp := newRouterTestSuper(t, f)
	origDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := origDial(ctx)
		if err != nil {
			return nil, err
		}
		return &startSpyConn{
			Conn: conn,
			onReq: func(method string, params map[string]any) {
				if method != "agent.start" {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				startKind, _ = params["kind"].(string)
				startArgs = nil
				if raw, ok := params["args"].([]any); ok {
					for _, v := range raw {
						if s, ok := v.(string); ok {
							startArgs = append(startArgs, s)
						}
					}
				}
			},
		}, nil
	}
	ctx := context.Background()

	pane, _, err := sp.s.startPreparedAgent(ctx, "", "codex", "w-codex", t.TempDir(), "w-codex", nil,
		[]string{"--dangerously-bypass-approvals-and-sandbox"},
		map[string]string{
			"DUOMU_HOME":              "/tmp/duomu-dev",
			"DUOMU_LEADER_CAPABILITY": "run1.secret",
		})
	if err != nil {
		t.Fatalf("startPreparedAgent codex: %v", err)
	}
	mu.Lock()
	gotKind, gotArgs := startKind, slices.Clone(startArgs)
	mu.Unlock()
	if gotKind != "codex" {
		t.Fatalf("startKind = %q, want codex", gotKind)
	}
	wantOverride := `shell_environment_policy.set.HERDR_PANE_ID="` + pane + `"`
	if !slices.Contains(gotArgs, wantOverride) {
		t.Fatalf("codex agent.start args missing %q: %q", wantOverride, gotArgs)
	}
	if !slices.Contains(gotArgs, `shell_environment_policy.set.DUOMU_HOME="/tmp/duomu-dev"`) {
		t.Fatalf("codex agent.start args missing DUOMU_HOME override: %q", gotArgs)
	}
	if strings.Contains(strings.Join(gotArgs, " "), "secret") {
		t.Fatalf("leader capability leaked into codex agent.start args: %q", gotArgs)
	}

	mu.Lock()
	startArgs = nil
	mu.Unlock()
	_, _, err = sp.s.startPreparedAgent(ctx, "", "claude", "w-claude", t.TempDir(), "w-claude", nil,
		[]string{"--dangerously-skip-permissions"}, map[string]string{"DUOMU_HOME": "/tmp/duomu-dev"})
	if err != nil {
		t.Fatalf("startPreparedAgent claude: %v", err)
	}
	mu.Lock()
	gotClaudeArgs := slices.Clone(startArgs)
	mu.Unlock()
	if strings.Contains(strings.Join(gotClaudeArgs, " "), codexShellEnvSetPrefix) {
		t.Fatalf("claude agent.start unexpectedly got codex override: %q", gotClaudeArgs)
	}
}

func TestCodexAmbientThreadIDAndSpoofedHeadersFailClosed(t *testing.T) {
	// 1. Ambient CODEX_THREAD_ID must NEVER be forwarded by CLI requests.
	for _, ambient := range []string{"test-ambient-thread", "01a2a214-2733-7222-99bf-f5018fc9d5b7"} {
		t.Run("CLI ignores ambient CODEX_THREAD_ID="+ambient, func(t *testing.T) {
			var gotHeaders http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotHeaders = r.Header.Clone()
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer srv.Close()

			home := t.TempDir()
			t.Setenv("DUOMU_HOME", home)
			t.Setenv("COLLIE_HOME", "")
			t.Setenv("HERDR_PANE_ID", "")
			t.Setenv("CODEX_THREAD_ID", ambient)
			if err := os.WriteFile(filepath.Join(home, "token"), []byte("tok\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "addr"), []byte(srv.URL+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := cliCall(http.MethodGet, "/api/super/list", nil); err != nil {
				t.Fatal(err)
			}
			for _, hdr := range []string{"X-Duomu-Codex-Thread", "X-Collie-Codex-Thread", watchPaneHeader} {
				if v := gotHeaders.Get(hdr); v != "" {
					t.Fatalf("unexpected header %s=%q with ambient CODEX_THREAD_ID", hdr, v)
				}
			}
		})
	}

	// 2. Spoofed X-Duomu-Codex-Thread on a paired node must NEVER impersonate
	// Router or a worker, and w.Restricted must remain strictly external.
	sp, h, _ := newExtActionCLITest(t)
	s := sp.s
	cat, err := extCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range cat {
		if m.ID == featureUsage {
			h.mu.Lock()
			h.cat[m.ID] = m
			h.mu.Unlock()
		}
	}

	code, _ := s.auths.newCode("machine")
	dev, tok, err := s.auths.redeem(code, "machine", "node-a", "linux")
	if err != nil {
		t.Fatal(err)
	}
	remote := newFakeHerdr(t)
	s.herdr.attach(&Machine{
		ID: dev.ID, Name: "node-a", Online: true,
		conn: &herdrConn{dial: remote.dial},
		snap: &listSnap{},
	})

	const routerSess = "01a2a214-0006-7000-8000-000000000006"
	sp.rsync.machine, sp.rsync.dir = dev.ID, t.TempDir()
	sp.setRouterOn(dev.ID, "")
	routerLocal := remote.add("router", "Router", sp.routerAgent(), "codex", sp.routerCwd(dev.ID))
	remote.mu.Lock()
	remote.panes[routerLocal].session = routerSess
	remote.mu.Unlock()
	routerFull := join(routerLocal, dev.ID)

	restLocal := remote.add("w-rest", "w-rest", "hard-rest", "codex", "/tmp")
	restFull := join(restLocal, dev.ID)
	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t-main", Thread: mainThread, Status: "delivered", At: time.Now(), Deliveries: map[string]deliveryAttempt{routerName: {Pane: routerFull}}},
	}
	sp.routerTurn = &routerTurn{Pane: routerFull, StartedAt: time.Now(), Triggers: []string{"t-main"}}
	sp.st.Workers["hard-rest"] = &Worker{Name: "hard-rest", Kind: "codex", Machine: dev.ID, PaneID: restFull, Thread: mainThread, Restricted: true}
	sp.mu.Unlock()

	t.Run("forged X-Duomu-Codex-Thread header without HERDR_PANE_ID fails closed across endpoints", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/super/wb/ls", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("X-Duomu-Codex-Thread", routerSess)

		if who, _, err := s.wbCaller(r, ""); err == nil || who != "" {
			t.Fatalf("wbCaller = (%q, %v), want 403 fail-closed", who, err)
		}
		if who, external := s.paneCaller(r, "", true); who != "" || !external {
			t.Fatalf("paneCaller(extWrite=true) = (%q, %v), want (\"\", true)", who, external)
		}
		// extDo write action must be refused (400) when pane is missing even with forged header.
		extReq := httptest.NewRequest(http.MethodPost, "/api/super/ext/usage/do", strings.NewReader(`{"action":"set_header_focus","args":{"provider":"auto"}}`))
		extReq.SetPathValue("id", featureUsage)
		extReq.Header.Set("Authorization", "Bearer "+tok)
		extReq.Header.Set("X-Duomu-Codex-Thread", routerSess)
		extRec := httptest.NewRecorder()
		s.extDo(extRec, extReq)
		if extRec.Code != http.StatusBadRequest {
			t.Fatalf("extDo write without pane = %d %s, want 400 refused", extRec.Code, extRec.Body)
		}
		srec := httptest.NewRecorder()
		if s.authorizeSuperSearch(srec, r) || srec.Code != http.StatusForbidden {
			t.Fatalf("authorizeSuperSearch = %d, want 403", srec.Code)
		}
		if _, status := s.watchCaller(r); status != http.StatusForbidden {
			t.Fatalf("watchCaller = %d, want 403", status)
		}
		if !s.kbCallerExternal(r) {
			t.Fatal("kbCallerExternal must be true")
		}
		// superDeleteThreads must return 403 when pane is missing on a paired node.
		delReq := httptest.NewRequest(http.MethodPost, threadDeletePath, strings.NewReader(`{"ids":["ext:larkx:x"]}`))
		delReq.Header.Set("Authorization", "Bearer "+tok)
		delReq.Header.Set("X-Duomu-Codex-Thread", routerSess)
		delRec := httptest.NewRecorder()
		s.superDeleteThreads(delRec, delReq)
		if delRec.Code != http.StatusForbidden {
			t.Fatalf("superDeleteThreads = %d %s, want 403", delRec.Code, delRec.Body)
		}
		// superReport without --worker and without HERDR_PANE_ID fails closed (400).
		body, _ := json.Marshal(map[string]any{"text": "spoofed report"})
		repReq := httptest.NewRequest(http.MethodPost, "/api/super/report", strings.NewReader(string(body)))
		repReq.Header.Set("Authorization", "Bearer "+tok)
		repReq.Header.Set("X-Duomu-Codex-Thread", routerSess)
		repRec := httptest.NewRecorder()
		s.superReport(repRec, repReq)
		if repRec.Code != http.StatusBadRequest {
			t.Fatalf("superReport without pane/worker = %d %s, want 400", repRec.Code, repRec.Body)
		}
	})

	t.Run("hard-restricted worker stays external even with real HERDR_PANE_ID", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/super/wb/ls", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		setDualHeader(r.Header, watchPaneHeader, restLocal)
		who, external, err := s.wbCaller(r, restLocal)
		if err != nil || who != "hard-rest" || !external {
			t.Fatalf("wbCaller(hard-rest) = (%q, %v, %v), want (hard-rest, true, nil)", who, external, err)
		}
		if _, extWrite := s.paneCaller(r, restLocal, true); !extWrite {
			t.Fatal("hard-rest worker must be blocked from extension writes")
		}
	})
}
