package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSubUsageClaudeMeUsage(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	oauthSecret := "sk-ant-oat01-official-secret-token"
	creds := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"expiresAt":%d,"subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}}`,
		oauthSecret, now.Add(2*time.Hour).UnixMilli())
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"alice@example.com","accountUuid":"uuid-claude-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))

	authToken := "sk-endpoint-auth-token-value"
	var meHits, officialHits atomic.Int32
	var meMissing atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/usage":
			meHits.Add(1)
			if meMissing.Load() {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+authToken {
				http.Error(w, "unauthorized", 401)
				return
			}
			current := r.Header.Get("X-Claude-Code-Session-Id") == "sess-live"
			fmt.Fprintf(w, `{"accounts":[
				{"account_id":"other","provider":"claude","plan":"pro","current":false,"windows":[{"kind":"five_hour","used_ratio":0.9}]},
				{"account_id":"acct-1","provider":"claude","plan":"max","plan_raw":"default_claude_max_5x","current":%t,"windows":[
					{"kind":"five_hour","scope":"account","used_ratio":0.23,"resets_at":%q,"checked_at":%q},
					{"kind":"weekly","scope":"account","used_ratio":0.91,"resets_at":%q,"checked_at":%q},
					{"kind":"weekly_fable","scope":"model","scoped_model":"Fable","used_ratio":0,"resets_at":%q,"checked_at":%q}]}]}`,
				current,
				now.Add(2*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339),
				now.Add(18*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339),
				now.Add(18*time.Hour).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))
		case "/api/oauth/usage":
			officialHits.Add(1)
			fmt.Fprintf(w, `{"five_hour":{"utilization":10,"resets_at":%q}}`, now.Add(time.Hour).Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	session := "sess-live"
	c := newSubUsageCollector(home, nil)
	c.readKeychainMetaFn = nil
	c.client = srv.Client()
	c.now = func() time.Time { return now }
	c.claudeURL = srv.URL + "/api/oauth/usage"
	c.claudeEnvFn = func(context.Context) (map[string]string, bool) {
		return map[string]string{"ANTHROPIC_BASE_URL": srv.URL + "/", "ANTHROPIC_AUTH_TOKEN": authToken}, true
	}
	c.claudeSessionFn = func() string { return session }
	ctx := context.Background()
	c.claudeEndpoint()
	waitClaudeEndpoint(t, c)

	// No live session: nothing to ask about, the official account as before.
	session = ""
	if inv := c.inventory(ctx); inv.ClaudeEndpoint || len(inv.Accounts) != 1 || inv.Accounts[0].AccountHash == "" {
		t.Fatalf("no session: inventory = %+v, want the official account", inv)
	}
	session = "sess-live"

	// The endpoint's current account stands in for the official reading.
	if inv := c.inventory(ctx); !inv.ClaudeEndpoint || len(inv.Accounts) != 1 || inv.Accounts[0].AccountHash == "" {
		t.Fatalf("inventory = %+v, want endpoint flag and official account", inv)
	}
	res := c.probeOne(ctx, claudeEndpointProvider, "", "")
	a := res.Account
	if a == nil || a.Status != "ok" || a.PlanDisplay != "Max 5x ($100)" || a.AccountHash != hashAccountKey("claude", "acct-1") || len(a.Windows) != 3 {
		t.Fatalf("probe = %+v", a)
	}
	want := []subUsageWindow{
		{Kind: "five_hour", Label: "5H", UsedPercent: 23},
		{Kind: "seven_day", Label: "7D", UsedPercent: 91},
		{Kind: "seven_day_fable", Label: "Fable 7D", Scope: "model", ScopedModel: "fable", UsedPercent: 0},
	}
	for i, w := range want {
		got := a.Windows[i]
		if got.Kind != w.Kind || got.Label != w.Label || got.Scope != w.Scope || got.ScopedModel != w.ScopedModel || got.UsedPercent != w.UsedPercent || got.ResetsAt == "" {
			t.Fatalf("window %d = %+v, want %+v", i, got, w)
		}
	}
	if officialHits.Load() != 0 {
		t.Fatalf("official usage queried %d times with a current account", officialHits.Load())
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), authToken) || strings.Contains(string(b), srv.URL) {
		t.Fatalf("probe leaked endpoint details: %s", b)
	}

	// No current account for the session: the official reading answers.
	session = ""
	if res := c.probeOne(ctx, claudeEndpointProvider, "", ""); !res.Skip || res.Account != nil {
		t.Fatalf("session disappeared after inventory: %+v", res)
	}
	session = "sess-other"
	if res := c.probeOne(ctx, claudeEndpointProvider, "", ""); !res.Skip || res.Account != nil || officialHits.Load() != 0 {
		t.Fatalf("endpoint with no current account: %+v, official hits %d", res, officialHits.Load())
	}
	if a := c.probeOne(ctx, "claude", "", "").Account; a == nil || a.PlanDisplay != "Max 20x ($200)" || officialHits.Load() != 1 {
		t.Fatalf("no current account: probe = %+v, official hits %d", a, officialHits.Load())
	}

	// The path doesn't exist: official from then on, inventory included.
	session = "sess-live"
	meMissing.Store(true)
	if res := c.probeOne(ctx, claudeEndpointProvider, "", ""); !res.Skip || res.Account != nil {
		t.Fatalf("endpoint returned 404: %+v", res)
	}
	if a := c.probeOne(ctx, "claude", "", "").Account; a == nil || a.PlanDisplay != "Max 20x ($200)" {
		t.Fatalf("404: probe = %+v", a)
	}
	hits := meHits.Load()
	if inv := c.inventory(ctx); inv.ClaudeEndpoint || len(inv.Accounts) != 1 || inv.Accounts[0].Email != "alice@example.com" {
		t.Fatalf("404: inventory = %+v, want the official account", inv)
	}
	c.probeOne(ctx, claudeEndpointProvider, "", "")
	if meHits.Load() != hits {
		t.Fatalf("/me/usage asked again after 404")
	}

	// Only one of the pair set: official as before.
	c2 := newSubUsageCollector(home, nil)
	c2.readKeychainMetaFn = nil
	c2.claudeEnvFn = func(context.Context) (map[string]string, bool) {
		return map[string]string{"ANTHROPIC_BASE_URL": srv.URL}, true
	}
	c2.claudeSessionFn = func() string { return "sess-live" }
	c2.claudeEndpoint()
	waitClaudeEndpoint(t, c2)
	if inv := c2.inventory(ctx); inv.ClaudeEndpoint || len(inv.Accounts) != 1 || inv.Accounts[0].AccountHash == "" {
		t.Fatalf("base URL only: inventory = %+v, want the official account", inv)
	}
}

func TestReadClaudeEnvShellAndSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("ANTHROPIC_BASE_URL", "https://env.test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-tok")
	if env, ok := readClaudeEnv(context.Background(), home); !ok ||
		env["ANTHROPIC_BASE_URL"] != "https://env.test" || env["ANTHROPIC_AUTH_TOKEN"] != "env-tok" {
		t.Fatalf("process env = %v", env)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rc := range []string{".bashrc", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte("export ANTHROPIC_BASE_URL=https://shell.test ANTHROPIC_AUTH_TOKEN=shell-tok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://settings.test"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env, ok := readClaudeEnv(context.Background(), home)
	if !ok || env["ANTHROPIC_BASE_URL"] != "https://settings.test" || env["ANTHROPIC_AUTH_TOKEN"] != "shell-tok" {
		t.Fatalf("env = %v", env)
	}
}

// waitClaudeEndpoint waits for the background read to finish.
func waitClaudeEndpoint(t *testing.T, c *subUsageCollector) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		c.mu.Lock()
		done := !c.claudeEPRead
		c.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("endpoint read didn't finish")
		}
	}
}

func TestClaudeEndpointReadInBackgroundAndRetried(t *testing.T) {
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	release := make(chan struct{})
	var reads atomic.Int32
	c := newSubUsageCollector(t.TempDir(), nil)
	c.now = func() time.Time { return now }
	c.claudeEnvFn = func(context.Context) (map[string]string, bool) {
		<-release
		if reads.Add(1) == 1 {
			return nil, false // the shell timed out
		}
		return map[string]string{"ANTHROPIC_BASE_URL": "https://example.test", "ANTHROPIC_AUTH_TOKEN": "tok"}, true
	}

	// The read doesn't hold up the caller, and one runs at a time.
	if _, ok := c.claudeEndpoint(); ok {
		t.Fatal("endpoint before the first read landed")
	}
	c.claudeEndpoint()
	close(release)
	waitClaudeEndpoint(t, c)
	if reads.Load() != 1 {
		t.Fatalf("after a failed read: reads %d", reads.Load())
	}
	// A failed read isn't kept: the next call reads again.
	c.claudeEndpoint()
	waitClaudeEndpoint(t, c)
	if ep, ok := c.claudeEndpoint(); !ok || ep.baseURL != "https://example.test" || reads.Load() != 2 {
		t.Fatalf("after retry: %+v %v, reads %d", ep, ok, reads.Load())
	}
	// Kept for the TTL, then read again.
	c.claudeEndpoint()
	if reads.Load() != 2 {
		t.Fatalf("read again within the TTL: %d", reads.Load())
	}
	now = now.Add(claudeEndpointTTL)
	c.claudeEndpoint()
	waitClaudeEndpoint(t, c)
	if reads.Load() != 3 {
		t.Fatalf("not read again after the TTL: %d", reads.Load())
	}
}

func TestLatestClaudeSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	write := func(dir string, pid int, id string, updated int64) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		b := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"updatedAt":%d}`, pid, id, updated)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{home: home}
	if got := s.latestClaudeSession(); got != "" {
		t.Fatalf("no sessions: %q", got)
	}
	sessions := filepath.Join(home, ".claude", "sessions")
	write(sessions, os.Getpid(), "sess-old", 100)
	write(sessions, os.Getppid(), "sess-new", 200)
	write(sessions, 1<<22+12345, "sess-dead", 900) // no such process
	if got := s.latestClaudeSession(); got != "sess-new" {
		t.Fatalf("latest = %q, want sess-new", got)
	}
	// Same updatedAt: the higher pid, every time.
	write(sessions, os.Getpid(), "sess-old", 200)
	want := "sess-new"
	if os.Getpid() > os.Getppid() {
		want = "sess-old"
	}
	for range 5 {
		if got := s.latestClaudeSession(); got != want {
			t.Fatalf("tie = %q, want %q", got, want)
		}
	}
}

// The hub's two phases: an endpoint with nothing for this machine shows what
// main shows, and an expired official login doesn't keep it from recovering.
func TestSubUsageHubClaudeEndpointFallback(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	curNow := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	var current, missing atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me/usage" {
			http.Error(w, "unauthorized", 401)
			return
		}
		if missing.Load() {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"accounts":[{"account_id":"acct-1","plan":"max","plan_raw":"default_claude_max_5x","current":%t,"windows":[{"kind":"five_hour","used_ratio":0.5,"resets_at":%q}]}]}`,
			current.Load(), curNow.Add(time.Hour).Format(time.RFC3339))
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	c := h.s.localSubUsageCollector()
	c.readClaudeKeychainFn = nil
	c.readKeychainMetaFn = nil
	c.home = home
	c.client = srv.Client()
	c.now = func() time.Time { return curNow }
	c.claudeURL = srv.URL + "/api/oauth/usage"
	c.claudeEnvFn = func(context.Context) (map[string]string, bool) {
		return map[string]string{"ANTHROPIC_BASE_URL": srv.URL, "ANTHROPIC_AUTH_TOKEN": "tok"}, true
	}
	c.claudeSessionFn = func() string { return "sess-live" }
	c.mu.Lock()
	c.claudeEPAt = time.Time{}
	c.mu.Unlock()
	c.claudeEndpoint()
	waitClaudeEndpoint(t, c)
	u := h.s.usageHub()
	u.now = func() time.Time { return curNow }
	cfg := parseSubUsageConfig(nil)
	claudeCard := func() *subUsageAccount {
		t.Helper()
		snap := u.runTwoPhase(context.Background(), cfg, true)
		for _, m := range snap.Machines {
			if !m.Local {
				continue
			}
			for _, a := range m.Report.Accounts {
				if a.Provider == "claude" {
					return &a
				}
			}
		}
		return nil
	}

	// No official login and no current account: no Claude card, as on main.
	if a := claudeCard(); a != nil {
		t.Fatalf("no current, no login: card %+v", a)
	}

	// An expired official login answers for it, without blocking the machine.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCreds := func(expires time.Time) {
		t.Helper()
		creds := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"official-token","expiresAt":%d,"subscriptionType":"max"}}`, expires.UnixMilli())
		if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(creds), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCreds(curNow.Add(-time.Hour))
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"alice@example.com","accountUuid":"official-account"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wantHiddenExpired := func() {
		t.Helper()
		if a := claudeCard(); a != nil {
			t.Fatalf("expired login with no readable quota must be hidden, got %+v", a)
		}
		k := accountGroupKey("claude", hashAccountKey("claude", "official-account"), "", cfg.DedupeAccounts)
		u.mu.Lock()
		st := u.acctState[k]
		u.mu.Unlock()
		if st == nil || st.acct.Status != "expired" || st.acct.Email != "alice@example.com" || st.acct.Plan != "max" {
			t.Fatalf("internal expired state mismatch: %+v", st)
		}
	}
	curNow = curNow.Add(time.Minute)
	wantHiddenExpired()
	u.mu.Lock()
	blocked := len(u.authBlocked)
	u.mu.Unlock()
	if blocked != 0 {
		t.Fatalf("machine blocked: %d", blocked)
	}

	// A 401 blocks only the official identity. The endpoint remains eligible.
	writeCreds(curNow.Add(time.Hour))
	curNow = curNow.Add(subUsageManualCool)
	wantHiddenExpired()
	u.mu.Lock()
	blocked = len(u.authBlocked)
	u.mu.Unlock()
	if blocked != 1 {
		t.Fatalf("expected an official auth block, got %d", blocked)
	}

	// The session gets a current account on the next manual refresh.
	current.Store(true)
	curNow = curNow.Add(subUsageManualCool)
	if a := claudeCard(); a == nil || a.Status != "ok" || a.PlanDisplay != "Max 5x ($100)" || len(a.Windows) != 1 {
		t.Fatalf("current account: card %+v", a)
	}

	// Both no-current and a first 404 discard the previous endpoint reading.
	current.Store(false)
	curNow = curNow.Add(subUsageManualCool)
	wantHiddenExpired()
	missing.Store(true)
	curNow = curNow.Add(subUsageManualCool)
	wantHiddenExpired()
}

func TestSubUsageClaudeEndpointErrorFallbackAndHide(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	curNow := time.Date(2026, 12, 7, 7, 30, 0, 0, time.UTC)

	var meCode atomic.Int32
	var officialCode atomic.Int32
	meCode.Store(http.StatusBadGateway)
	officialCode.Store(http.StatusOK)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/usage":
			code := int(meCode.Load())
			if code != http.StatusOK {
				http.Error(w, "upstream failure", code)
				return
			}
			fmt.Fprintf(w, `{"accounts":[
				{"account_id":"acct-ep-1","plan":"max","plan_raw":"default_claude_max_5x","current":true,"windows":[
					{"kind":"five_hour","scope":"account","used_ratio":0.4,"resets_at":%q,"checked_at":%q}]}]}`,
				curNow.Add(2*time.Hour).Format(time.RFC3339),
				curNow.Format(time.RFC3339))
		case "/api/oauth/usage":
			code := int(officialCode.Load())
			if code != http.StatusOK {
				http.Error(w, "official failure", code)
				return
			}
			fmt.Fprintf(w, `{"five_hour":{"utilization":22,"resets_at":%q}}`, curNow.Add(2*time.Hour).Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	c := h.s.localSubUsageCollector()
	c.readClaudeKeychainFn = nil
	c.readKeychainMetaFn = nil
	c.home = home
	c.client = upstream.Client()
	c.now = func() time.Time { return curNow }
	c.claudeURL = upstream.URL + "/api/oauth/usage"
	c.claudeEnvFn = func(context.Context) (map[string]string, bool) {
		return map[string]string{"ANTHROPIC_BASE_URL": upstream.URL, "ANTHROPIC_AUTH_TOKEN": "sk-endpoint-tok"}, true
	}
	c.claudeSessionFn = func() string { return "sess-live" }
	c.mu.Lock()
	c.claudeEPAt = time.Time{}
	c.mu.Unlock()
	c.claudeEndpoint()
	waitClaudeEndpoint(t, c)

	u := h.s.usageHub()
	u.now = func() time.Time { return curNow }
	cfg := parseSubUsageConfig(nil)
	findClaude := func(fresh bool) *subUsageAccount {
		t.Helper()
		snap := u.runTwoPhase(context.Background(), cfg, fresh)
		for _, m := range snap.Machines {
			if !m.Local {
				continue
			}
			for _, a := range m.Report.Accounts {
				if a.Provider == "claude" {
					cp := a
					return &cp
				}
			}
		}
		return nil
	}

	// 1. /me/usage returns 502 and no official Claude login exists -> hide Claude (no error card).
	if a := findClaude(true); a != nil {
		t.Fatalf("failed /me/usage with no official login must hide Claude, got %+v", a)
	}

	// 2. Add a valid official Claude login: failed /me/usage falls back to official subscription.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	creds := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"official-token","expiresAt":%d,"subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}}`,
		curNow.Add(4*time.Hour).UnixMilli())
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"alice@example.com","accountUuid":"official-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := findClaude(false); a == nil || a.Status != "ok" || a.PlanDisplay != "Max 20x ($200)" {
		t.Fatalf("failed /me/usage must fall back to official Claude, got %+v", a)
	}

	// 3. When official Claude ALSO fails (502, no lastGood after reset) -> hide Claude (no error card).
	u.resetCache()
	officialCode.Store(http.StatusBadGateway)
	if a := findClaude(true); a != nil {
		t.Fatalf("both /me/usage and official failing must hide Claude, got %+v", a)
	}

	// 4. Advance past 1m transient backoff (< 5m RefreshEvery!) with /me/usage now 200 ->
	//    auto-retries without waiting 5m and recovers endpoint reading.
	meCode.Store(http.StatusOK)
	curNow = curNow.Add(65 * time.Second)
	a := findClaude(false)
	if a == nil || a.Status != "ok" || a.PlanDisplay != "Max 5x ($100)" || a.AccountHash != hashAccountKey("claude", "acct-ep-1") {
		t.Fatalf("post-backoff /me/usage recovery mismatch: %+v", a)
	}

	// 5. Subsequent transient 502 within 30m stale window keeps lastGood instead of hiding/erroring.
	meCode.Store(http.StatusBadGateway)
	curNow = curNow.Add(6 * time.Minute)
	if cached := findClaude(false); cached == nil || cached.AccountHash != hashAccountKey("claude", "acct-ep-1") || cached.Status != "ok" {
		t.Fatalf("transient 502 after success should retain lastGood, got %+v", cached)
	}

	// 6. Local probeAll matches hub semantics: keeps endpoint lastGood on transient 502
	//    instead of jumping to official subscription, and falls back when no cache exists.
	meCode.Store(http.StatusOK)
	officialCode.Store(http.StatusOK)
	rep1 := c.probeAll(context.Background())
	if len(rep1.Accounts) != 1 || rep1.Accounts[0].AccountHash != hashAccountKey("claude", "acct-ep-1") {
		t.Fatalf("local probeAll initial = %+v", rep1.Accounts)
	}
	meCode.Store(http.StatusBadGateway)
	rep2 := c.probeAll(context.Background())
	if len(rep2.Accounts) != 1 || rep2.Accounts[0].AccountHash != hashAccountKey("claude", "acct-ep-1") || !strings.HasPrefix(rep2.Accounts[0].Error, "使用缓存：") {
		t.Fatalf("local probeAll transient 502 should keep endpoint lastGood, got %+v", rep2.Accounts)
	}

	// 7. HTTP 405 Method Not Allowed marks endpoint unsupported and falls back immediately.
	meCode.Store(http.StatusMethodNotAllowed)
	curNow = curNow.Add(2 * time.Minute)
	if fb := findClaude(false); fb == nil || fb.PlanDisplay != "Max 20x ($200)" {
		t.Fatalf("405 on /me/usage must fall back to official Claude, got %+v", fb)
	}
	if inv := c.inventory(context.Background()); inv.ClaudeEndpoint {
		t.Fatalf("405 on /me/usage should disable endpoint flag in inventory")
	}
}
