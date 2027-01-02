package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestR2SuperAPICapabilityGateAndDeviceUnpairRevocation(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	s := sp.s
	if s.token == "" {
		s.token = "test-master-token"
	}
	s.auths = newAuth(sp.db, s.token)
	now := time.Now().Truncate(time.Second)

	// Pair a remote machine so we can verify machine-bound credentials and unpair revocation.
	code, _ := s.auths.newCode("machine")
	nodeDev, nodeToken, err := s.auths.redeem(code, "machine", "node-a", "linux")
	if err != nil {
		t.Fatalf("redeem machine: %v", err)
	}

	const convA = "larkx:chat_example_r2a"
	const convB = "larkx:chat_example_r2b"
	putTestConv(host.store, InboxConv{
		ID: convA, Ext: larkxID, Chat: "chat_example_r2a", Name: "群 A",
		On: true, Anyone: true, LarkPublicEpoch: 1,
	})
	putTestConv(host.store, InboxConv{
		ID: convB, Ext: larkxID, Chat: "chat_example_r2b", Name: "群 B",
		On: true,
	})

	attachFakeLarkActionRun(t, host, func(name string, args map[string]any) (*extproto.ActionResult, error) {
		return &extproto.ActionResult{Text: "ok"}, nil
	})

	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers,
		&Trigger{
			ID: "t_r2_a", Source: larkSource, Thread: extThreadPrefix + convA, From: "member",
			Text: "群 A 合法内容", At: now,
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1},
		},
		&Trigger{
			ID: "t_r2_secret", Source: "user", Thread: mainThread, From: "owner",
			Text: "GLOBAL_MAIN_CHAT_SECRET_PAYLOAD", At: now.Add(time.Second),
		},
	)
	wLocal := &Worker{
		Name: "w-r2-local", Machine: "", Thread: extThreadPrefix + convA,
		Conv: convA, ConvTrigger: "t_r2_a", Restricted: true,
		InstanceID: uuid.NewString(), CreatedAt: now,
	}
	wRemote := &Worker{
		Name: "w-r2-remote", Machine: nodeDev.ID, Thread: extThreadPrefix + convA,
		Conv: convA, ConvTrigger: "t_r2_a", Restricted: true,
		InstanceID: uuid.NewString(), CreatedAt: now,
	}
	wEnded := &Worker{
		Name: "w-r2-ended", Machine: "", Thread: extThreadPrefix + convA,
		Conv: convA, ConvTrigger: "t_r2_a", Restricted: true, Ended: true,
		InstanceID: uuid.NewString(), CreatedAt: now,
	}
	sp.st.Workers[wLocal.Name] = wLocal
	sp.st.Workers[wRemote.Name] = wRemote
	sp.st.Workers[wEnded.Name] = wEnded

	tokLocal, err := sp.issueWorkerCallerTokenLocked(wLocal)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("issue local worker token: %v", err)
	}
	tokRemote, err := sp.issueWorkerCallerTokenLocked(wRemote)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("issue remote worker token: %v", err)
	}
	tokEnded, err := sp.issueWorkerCallerTokenLocked(wEnded)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("issue ended worker token: %v", err)
	}
	sp.mu.Unlock()
	tokRemoteRouter := launchRouterTokenForTest(t, sp, nodeDev.ID)

	mux := http.NewServeMux()
	s.superRoutes(mux)
	s.extRoutes(mux)

	doReq := func(method, target, tok, body string) *httptest.ResponseRecorder {
		var rd *strings.Reader
		if body != "" {
			rd = strings.NewReader(body)
		} else {
			rd = strings.NewReader("")
		}
		req := httptest.NewRequest(method, target, rd)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, pane := range []string{"", "?pane=unknown"} {
		if rec := doReq(http.MethodGet, "/api/super/triggers"+pane, nodeToken, ""); rec.Code != http.StatusForbidden {
			t.Errorf("machine trigger access %q: status=%d, want 403", pane, rec.Code)
		}
		if rec := doReq(http.MethodPost, "/api/super/subscribe"+pane, nodeToken, `{"worker":"w-r2-local","thread":"chat:main"}`); rec.Code != http.StatusForbidden {
			t.Errorf("machine subscription write %q: status=%d, want 403", pane, rec.Code)
		}
	}

	// 1. Restricted external worker MUST be blocked (403) on Super API control/global endpoints.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/super/triggers", ""},
		{http.MethodPost, "/api/super/spawn", `{"kind":"claude","task":"escape"}`},
		{http.MethodPost, "/api/super/send", `{"to":"w-r2-local","text":"hi"}`},
		{http.MethodPost, "/api/super/subscribe", `{"worker":"w-r2-local","thread":"ext:larkx:chat_example_r2b"}`},
		{http.MethodPost, "/api/super/stop", `{"worker":"w-r2-local"}`},
		{http.MethodGet, "/api/super/list", ""},
		{http.MethodGet, "/api/super/search?q=SECRET", ""},
		{http.MethodGet, "/api/super/watches", ""},
		{http.MethodPost, "/api/super/reply", `{"thread":"chat:main","text":"hi"}`},
		{http.MethodGet, "/api/super/settings", ""},
	} {
		rec := doReq(tc.method, tc.path, tokLocal, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("scoped worker %s %s: status=%d, want 403 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "GLOBAL_MAIN_CHAT_SECRET_PAYLOAD") {
			t.Fatalf("scoped worker %s %s leaked global trigger text!", tc.method, tc.path)
		}
	}

	// v1 report impersonating another worker name must be rejected.
	if rec := doReq(http.MethodPost, "/api/super/report", tokLocal, `{"worker":"w-r2-remote","text":"spoof"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("v1 report worker spoof: status=%d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. Restricted external worker IS allowed on its explicitly authorized endpoints.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/super/report", ""},
		{http.MethodGet, "/api/super/context?re=t_r2_a", ""},
		{http.MethodGet, "/api/super/show/t_r2_a", ""},
		{http.MethodGet, "/api/super/ext-actions", ""},
		{http.MethodPost, "/api/super/ext/larkx/do", `{"action":"get_chat","args":{"chat":"chat_example_r2a"}}`},
	} {
		rec := doReq(tc.method, tc.path, tokLocal, tc.body)
		if rec.Code != http.StatusOK {
			t.Errorf("scoped worker allowed endpoint %s %s: status=%d, want 200 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Ended worker generation: blocked on context/show/ext/triggers, allowed on report/v2 for stale_instance/replay.
	for _, path := range []string{"/api/super/context?re=t_r2_a", "/api/super/show/t_r2_a", "/api/super/ext-actions", "/api/super/triggers"} {
		if rec := doReq(http.MethodGet, path, tokEnded, ""); rec.Code != http.StatusForbidden {
			t.Errorf("ended worker GET %s: status=%d, want 403", path, rec.Code)
		}
	}
	if rec := doReq(http.MethodGet, "/api/super/report", tokEnded, ""); rec.Code != http.StatusOK {
		t.Errorf("ended worker GET /api/super/report: status=%d, want 200", rec.Code)
	}
	staleReportPayload, _ := json.Marshal(map[string]any{
		"instance_id": wEnded.InstanceID, "report_id": newReportID(t), "worker": wEnded.Name, "text": "late report",
	})
	if rec := doReq(http.MethodPost, "/api/super/report/v2", tokEnded, string(staleReportPayload)); rec.Code != http.StatusConflict {
		t.Errorf("ended worker POST /api/super/report/v2: status=%d, want 409 stale_instance (body=%s)", rec.Code, rec.Body.String())
	}

	// 4. Remote bound tokens work while machine is paired, then immediately fail 401 when machine is unpaired.
	if rec := doReq(http.MethodGet, "/api/super/context?re=t_r2_a", tokRemote, ""); rec.Code != http.StatusOK {
		t.Fatalf("remote worker before unpair: status=%d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, "/api/super/triggers", tokRemoteRouter, ""); rec.Code != http.StatusOK {
		t.Fatalf("remote router before unpair: status=%d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	if _, err := s.auths.removeByHashAndSave(nodeDev.ID, nodeDev.Hash); err != nil {
		t.Fatalf("remove machine: %v", err)
	}
	s.revokeDevice(nodeDev)

	if rec := doReq(http.MethodGet, "/api/super/context?re=t_r2_a", tokRemote, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("remote worker after unpair: status=%d, want 401", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/api/super/report", tokRemote, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("remote worker report after unpair: status=%d, want 401", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/api/super/triggers", tokRemoteRouter, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("remote router after unpair: status=%d, want 401", rec.Code)
	}
}

func TestR4RouterTokenRestartAndRetainedPane(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := sp.s
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	tok1 := launchRouterTokenForTest(t, sp, "")
	sp.mu.Lock()
	retained := sp.lastRouterLive.agent
	launch := sp.routerLaunchLocked()
	sp.mu.Unlock()

	valid := func(tok string) bool {
		r := httptest.NewRequest(http.MethodGet, "/api/super/context", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		_, _, ok := s.boundCaller(r)
		return ok
	}
	if !valid(tok1) {
		t.Fatal("initial live Router credential rejected")
	}

	// Reopen persistent state with a new Super instance and no live cache.
	reopened, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	restarted := &Super{s: s, db: reopened, dir: sp.dir, st: sp.st, nowFn: sp.nowFn}
	restarted.loadRouterCallerTokensLocked()
	s.setSuper(restarted)
	if valid(tok1) {
		t.Fatal("persisted Router credential was valid before live confirmation")
	}
	confirmRouterForTest(restarted, retained)
	if !valid(tok1) {
		t.Fatal("the same retained Router pane must regain its credential after confirmation")
	}

	restarted.mu.Lock()
	pending, pendingToken, err := restarted.issueRouterCallerTokenWithIDLocked("")
	restarted.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !valid(tok1) || valid(pendingToken) {
		t.Fatal("a pending launch affected the current credential")
	}
	restarted.mu.Lock()
	restarted.revokeRouterCallerTokenByIDLocked(pending)
	restarted.mu.Unlock()

	tok2 := launchRouterTokenForTest(t, restarted, "")
	if !valid(tok1) || !valid(tok2) {
		t.Fatal("handoff must allow the previous and current tokens")
	}
	now = now.Add(routerCallerTokenGrace)
	if valid(tok1) || !valid(tok2) {
		t.Fatal("the previous token must expire at the handoff deadline")
	}
	restarted.mu.Lock()
	current := restarted.lastRouterLive.agent
	restarted.saveRouterLaunchLocked(launch)
	restarted.mu.Unlock()
	confirmRouterForTest(restarted, current)
	if valid(tok2) {
		t.Fatal("credential for a different persisted launch generation accepted")
	}

	tok3 := launchRouterTokenForTest(t, restarted, "")
	restarted.mu.Lock()
	changed := restarted.lastRouterLive.agent
	restarted.mu.Unlock()
	changed.Session = "different-session"
	confirmRouterForTest(restarted, changed)
	if valid(tok3) {
		t.Fatal("credential remained valid after a different session took over the same pane")
	}
	tok4 := launchRouterTokenForTest(t, restarted, "")
	restarted.mu.Lock()
	restarted.revokeAllRouterCallerTokensLocked()
	restarted.mu.Unlock()
	if valid(tok4) {
		t.Fatal("revoked credential remained valid")
	}
}

func TestR2RemoteWorkerIsolatedHomeAndCodexPaneEnv(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := sp.s
	s.herdr.attach(&Machine{
		ID:      "node-r2",
		Name:    "remote-box",
		Home:    "/home/remote-user",
		dataDir: "/home/remote-user/.duomu",
		hubURL:  "https://hub.example.test:7788",
		Online:  true,
	})

	wRemoteExt := &Worker{
		Name:       "w-remote-ext",
		Machine:    "node-r2",
		Thread:     extThreadPrefix + "larkx:chat_example_r2",
		Conv:       "larkx:chat_example_r2",
		Restricted: true,
		InstanceID: uuid.NewString(),
		CreatedAt:  time.Now(),
	}
	env, err := sp.workerProcessEnv(wRemoteExt, false)
	if err != nil {
		t.Fatalf("workerProcessEnv(remote): %v", err)
	}
	wantHome := "/home/remote-user/.duomu/worker-homes/" + wRemoteExt.InstanceID
	if env["DUOMU_HOME"] != wantHome || env["COLLIE_HOME"] != wantHome {
		t.Fatalf("remote isolated home = (%q, %q), want %q", env["DUOMU_HOME"], env["COLLIE_HOME"], wantHome)
	}
	if env[hubURLEnv] != "https://hub.example.test:7788" {
		t.Fatalf("remote DUOMU_HUB_URL = %q, want https://hub.example.test:7788", env[hubURLEnv])
	}
	if !strings.HasPrefix(env[callerTokenEnv], workerCallerTokenPrefix+wRemoteExt.InstanceID+".") {
		t.Fatalf("unexpected remote DUOMU_CALLER_TOKEN = %q", env[callerTokenEnv])
	}
	if gotID := workerInstanceIDFromCallerToken(env[callerTokenEnv]); gotID != wRemoteExt.InstanceID {
		t.Fatalf("workerInstanceIDFromCallerToken = %q, want %q", gotID, wRemoteExt.InstanceID)
	}

	// Verify shared Codex app-server argv carries isolated home, hub URL, and scoped caller token,
	// while still excluding leader capabilities and standalone instance/master env vars.
	env["DUOMU_LEADER_CAPABILITY"] = "run1.leader-secret"
	env["DUOMU_TOKEN"] = "master-secret"
	got := codexPaneEnvArgs("codex", "w1:p5@node-r2", []string{"--dangerously-bypass-approvals-and-sandbox"}, env)
	joined := strings.Join(got, " ")
	for _, wantSub := range []string{
		`shell_environment_policy.set.HERDR_PANE_ID="w1:p5"`,
		`shell_environment_policy.set.DUOMU_HOME="` + wantHome + `"`,
		`shell_environment_policy.set.DUOMU_HUB_URL="https://hub.example.test:7788"`,
		`shell_environment_policy.set.DUOMU_CALLER_TOKEN="` + env[callerTokenEnv] + `"`,
	} {
		if !strings.Contains(joined, wantSub) {
			t.Errorf("codexPaneEnvArgs missing %q in %q", wantSub, got)
		}
	}
	for _, forbidden := range []string{"leader-secret", "master-secret", "LEADER_CAPABILITY", "WORKER_INSTANCE_ID"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("codexPaneEnvArgs leaked %q into %q", forbidden, got)
		}
	}
}

func TestR2OwnerRouterBoundTokenWatchAndReplyWake(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	s := sp.s
	const convID = "larkx:chat_example_watch"
	putTestConv(host.store, InboxConv{
		ID: convID, Ext: larkxID, Chat: "chat_example_watch", Name: "观察群", On: true,
	})

	routerTok := issueRouterTokenForTest(t, sp)
	sp.mu.Lock()
	wExt := &Worker{
		Name: "w-watch-deny", Thread: extThreadPrefix + convID, Conv: convID,
		Restricted: true, InstanceID: uuid.NewString(), CreatedAt: time.Now(),
	}
	sp.st.Workers[wExt.Name] = wExt
	workerTok, err := sp.issueWorkerCallerTokenLocked(wExt)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.superRoutes(mux)
	s.extRoutes(mux)

	call := func(method, path, tok, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Active owner Router rct.* passes watch list, watch add, reply --wake auth, and super search (NOT 401!).
	if rec := call(http.MethodGet, "/api/super/watches", routerTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("owner router rct.* GET /api/super/watches: status=%d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	watchSpec := `{"filter":{"channel":"larkx:chat_example_watch"},"note":"等测试回复","timeout":"10m"}`
	if rec := call(http.MethodPost, "/api/super/watches", routerTok, watchSpec); rec.Code != http.StatusOK {
		t.Fatalf("owner router rct.* POST /api/super/watches: status=%d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	// reply --wake: must pass authorizeWatch (NOT 401/403); reply to disconnected ext returns 400 or 200/202, never 401/403.
	wakeReply := `{"thread":"ext:larkx:chat_example_watch","text":"好的","wake_timeout":"10m","wake_note":"等待后续"}`
	if rec := call(http.MethodPost, "/api/super/reply", routerTok, wakeReply); rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
		t.Fatalf("owner router rct.* POST /api/super/reply --wake rejected with auth error %d: %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/super/search?q=hello", routerTok, ""); rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
		t.Fatalf("owner router rct.* GET /api/super/search rejected with auth error %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Worker wct.* and invalid rct.* are rejected appropriately.
	if rec := call(http.MethodGet, "/api/super/watches", workerTok, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("worker wct.* GET /api/super/watches: status=%d, want 403", rec.Code)
	}
	if rec := call(http.MethodGet, "/api/super/watches", "rct.invalid.badsecret", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid rct.* GET /api/super/watches: status=%d, want 401", rec.Code)
	}

	// 3. Router handling a non-owner external turn is forbidden from watches (403, not 200).
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{
		ID: "t_nonowner_watch", Source: larkSource, Thread: extThreadPrefix + convID,
		From: "member", Status: "delivered", At: time.Now(),
		LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1},
	})
	sp.routerTurn = &routerTurn{Pane: "w1:p0", Triggers: []string{"t_nonowner_watch"}}
	sp.mu.Unlock()
	if rec := call(http.MethodGet, "/api/super/watches", routerTok, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("router in non-owner external turn GET /api/super/watches: status=%d, want 403", rec.Code)
	}
}

func TestR2ReportOutboxDisconnectedWorkerClaimAndResign(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := sp.s
	if s.token == "" {
		s.token = "test-master-token"
	}
	s.auths = newAuth(sp.db, s.token)
	now := time.Now().Truncate(time.Second)

	mux := http.NewServeMux()
	s.superRoutes(mux)
	var hubDown atomic.Bool
	hubDown.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hubDown.Load() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hub temporarily unavailable"})
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()

	// Write addr & master token into sp.dir (hub service home).
	if err := os.WriteFile(filepath.Join(sp.dir, "addr"), []byte(ts.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sp.dir, "token"), []byte(s.token), 0o600); err != nil {
		t.Fatal(err)
	}

	w := &Worker{
		Name:       "w-outbox-r2",
		Machine:    "",
		Thread:     extThreadPrefix + "larkx:chat_example_outbox",
		Conv:       "larkx:chat_example_outbox",
		Restricted: true,
		InstanceID: uuid.NewString(),
		CreatedAt:  now,
	}
	sp.mu.Lock()
	sp.threadLocked(w.Thread)
	sp.st.Workers[w.Name] = w
	if err := sp.persistWorkerRegistrationLocked(w); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	env1, err := sp.workerProcessEnv(w, true)
	if err != nil {
		t.Fatalf("workerProcessEnv #1: %v", err)
	}
	workerHome := env1["DUOMU_HOME"]
	if workerHome == sp.dir || !strings.HasPrefix(workerHome, filepath.Join(sp.dir, "worker-homes")) {
		t.Fatalf("expected isolated worker home under %s/worker-homes, got %q", sp.dir, workerHome)
	}

	// Enqueue report into the isolated worker home while hub is unreachable, using wct.* #1.
	reportID := newReportID(t)
	req := reportRequest{InstanceID: w.InstanceID, RequestID: reportID, Worker: w.Name, Text: "offline isolated report"}
	payload, err := encodeReportPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	wStore, err := openReportOutboxStore(workerHome)
	if err != nil {
		t.Fatal(err)
	}
	item := reportOutboxItem{
		ReportID: reportID, InstanceID: w.InstanceID, Hub: ts.URL,
		Scope: reportOutboxScopeForToken(env1[callerTokenEnv]), Payload: payload, CreatedAt: now,
	}
	if _, _, err := wStore.enqueue(item); err != nil {
		wStore.close()
		t.Fatal(err)
	}
	// Re-signing wct.* for the same worker instance must preserve scope & deduplicate seamlessly.
	env2, err := sp.workerProcessEnv(w, true)
	if err != nil {
		wStore.close()
		t.Fatal(err)
	}
	if reportOutboxScopeForToken(env1[callerTokenEnv]) != reportOutboxScopeForToken(env2[callerTokenEnv]) {
		wStore.close()
		t.Fatalf("re-signed wct.* changed outbox scope")
	}
	item2 := item
	item2.Scope = reportOutboxScopeForToken(env2[callerTokenEnv])
	if _, created, err := wStore.enqueue(item2); err != nil || created {
		wStore.close()
		t.Fatalf("re-enqueue after token re-sign: created=%v err=%v", created, err)
	}
	if err := wStore.close(); err != nil {
		t.Fatal(err)
	}

	// Hub comes back online; long-lived reportOutboxService (running in hub sp.dir with master token) scans.
	hubDown.Store(false)
	service, err := newReportOutboxServiceIn(sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer service.store.close()
	service.target = func() (string, string, error) { return ts.URL, s.token, nil }
	service.scan(t.Context(), true)

	assertR4OutboxDrained(t, workerHome, w.InstanceID, reportID)
	sp.mu.Lock()
	foundReport := false
	for _, tr := range sp.st.Triggers {
		if tr.Source == "worker" && tr.From == w.Name && strings.Contains(tr.Text, "offline isolated report") {
			foundReport = true
			break
		}
	}
	sp.mu.Unlock()
	if !foundReport {
		t.Fatalf("hub did not receive redelivered report from isolated worker outbox")
	}

	// Also verify remote Node service draining a remote worker's isolated outbox using the paired machine token.
	code, _ := s.auths.newCode("machine")
	nodeDev, nodeTok, err := s.auths.redeem(code, "machine", "node-outbox", "linux")
	if err != nil {
		t.Fatal(err)
	}
	nodeDir := t.TempDir()
	s.herdr.attach(&Machine{ID: nodeDev.ID, Name: "node-outbox", dataDir: nodeDir, hubURL: ts.URL, Online: true})
	wRem := &Worker{
		Name: "w-outbox-remote", Machine: nodeDev.ID, Thread: extThreadPrefix + "larkx:chat_example_outbox",
		Conv: "larkx:chat_example_outbox", Restricted: true, InstanceID: uuid.NewString(), CreatedAt: now,
	}
	sp.mu.Lock()
	sp.st.Workers[wRem.Name] = wRem
	if err := sp.persistWorkerRegistrationLocked(wRem); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	remEnv, err := sp.workerProcessEnv(wRem, false)
	if err != nil {
		t.Fatal(err)
	}
	remReportID := newReportID(t)
	remPayload, err := encodeReportPayload(reportRequest{
		InstanceID: wRem.InstanceID, RequestID: remReportID, Worker: wRem.Name, Text: "remote offline isolated report",
	})
	if err != nil {
		t.Fatal(err)
	}
	remStore, err := openReportOutboxStore(remEnv["DUOMU_HOME"])
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := remStore.enqueue(reportOutboxItem{
		ReportID: remReportID, InstanceID: wRem.InstanceID, Hub: ts.URL,
		Scope: reportOutboxScopeForToken(remEnv[callerTokenEnv]), Payload: remPayload, CreatedAt: now,
	}); err != nil {
		remStore.close()
		t.Fatal(err)
	}
	if err := remStore.close(); err != nil {
		t.Fatal(err)
	}
	nodeSvc, err := newReportOutboxServiceIn(nodeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer nodeSvc.store.close()
	nodeSvc.target = func() (string, string, error) { return ts.URL, nodeTok, nil }
	nodeSvc.scan(t.Context(), true)
	assertR4OutboxDrained(t, remEnv["DUOMU_HOME"], wRem.InstanceID, remReportID)
	sp.mu.Lock()
	foundRemote := false
	for _, tr := range sp.st.Triggers {
		if tr.Source == "worker" && tr.From == wRem.Name && strings.Contains(tr.Text, "remote offline isolated report") {
			foundRemote = true
			break
		}
	}
	sp.mu.Unlock()
	if !foundRemote {
		t.Fatalf("hub did not receive redelivered report from remote node isolated worker outbox")
	}
}

func TestR2RemoteBoundCallerReplyOrigin(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := sp.s
	if s.token == "" {
		s.token = "test-master-token"
	}
	s.auths = newAuth(sp.db, s.token)

	code, _ := s.auths.newCode("machine")
	nodeDev, _, err := s.auths.redeem(code, "machine", "remote-dev", "linux")
	if err != nil {
		t.Fatal(err)
	}
	s.herdr.attach(&Machine{ID: nodeDev.ID, Name: "remote-dev", Online: true})

	remoteRouterTok := launchRouterTokenForTest(t, sp, nodeDev.ID)
	sp.mu.Lock()
	wRemote := &Worker{Name: "w-origin", Machine: nodeDev.ID, InstanceID: uuid.NewString(), CreatedAt: time.Now()}
	sp.st.Workers[wRemote.Name] = wRemote
	remoteWorkerTok, err := sp.issueWorkerCallerTokenLocked(wRemote)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	for name, tok := range map[string]string{"remote-router": remoteRouterTok, "remote-worker": remoteWorkerTok} {
		req := httptest.NewRequest(http.MethodPost, "/api/super/reply", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		origin := s.replyOrigin(req)
		if origin != nodeDev.ID {
			t.Fatalf("%s replyOrigin = %q, want %q", name, origin, nodeDev.ID)
		}
		// A bare path that does not exist on hub disk must resolve to the remote machine ID, not fail as missing local file.
		files, err := s.replyFiles(origin, []string{"/nonexistent/on-hub/remote-report.pdf"})
		if err != nil {
			t.Fatalf("%s replyFiles(origin=%q): %v", name, origin, err)
		}
		if len(files) != 1 || files[0].Machine != nodeDev.ID || files[0].Path != "/nonexistent/on-hub/remote-report.pdf" {
			t.Fatalf("%s replyFiles = %+v, want Machine=%q", name, files, nodeDev.ID)
		}
	}
}

func TestR2ExtProcKeyAndUnnegotiatedReadMessageFallback(t *testing.T) {
	man := &ExtManifest{ID: larkxID, Version: "0.4.94"}
	k1 := extKey(extStartHeader{Manifest: man, HostVersion: "v1.0.0", BundledHash: "hash-a"})
	k2 := extKey(extStartHeader{Manifest: man, HostVersion: "v1.0.1", BundledHash: "hash-a"})
	k3 := extKey(extStartHeader{Manifest: man, HostVersion: "v1.0.0", BundledHash: "hash-b"})
	if k1 == k2 {
		t.Fatalf("extKey must change when HostVersion changes")
	}
	if k1 == k3 {
		t.Fatalf("extKey must change when BundledHash changes")
	}

	_, host, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	const cid = "larkx:chat_example_cap"
	putTestConv(host.store, InboxConv{ID: cid, Ext: larkxID, Chat: "chat_example_cap", Name: "群", On: true})
	host.store.addMsg(InboxMsg{
		ID: "m_cached_secret", Conv: cid, Sender: "u1", SenderName: "甲", Text: "CACHED_ORIGINAL_TEXT", At: now.Add(-time.Minute),
	})

	attachFakeLarkInboxRun(t, host, func(req extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
		return extproto.InboxLarkActionResult{}, extproto.Errorf(extproto.ErrInternal, "飞书拒绝操作（状态 500）")
	})

	// 1. Old running subprocess (PID > 0, no negotiated read_message_status capability):
	//    MUST NOT fall back to local cache on single-message RPC error.
	run := host.run(larkxID)
	run.mu.Lock()
	run.proc.PID = 4321
	run.proc.Capabilities = nil
	run.mu.Unlock()

	win, err := host.contextResolver().ResolveMessage(t.Context(), ContextQuery{
		ConvID: cid, MessageID: "m_cached_secret", AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("ResolveMessage (unnegotiated): %v", err)
	}
	if win.Source != contextSourceUnavailable || len(win.Items) != 0 {
		t.Fatalf("unnegotiated runtime must block local fallback: got source=%q items=%+v", win.Source, win.Items)
	}

	// 2. Upgraded subprocess with negotiated read_message_status capability:
	//    non-authoritative gateway status error falls back to local cache WITHOUT writing a recall tombstone.
	run.mu.Lock()
	run.proc.Capabilities = []string{capLarkReadMessageStatus}
	run.proc.Generation = "current"
	run.mu.Unlock()

	win2, err := host.contextResolver().ResolveMessage(t.Context(), ContextQuery{
		ConvID: cid, MessageID: "m_cached_secret", AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("ResolveMessage (negotiated gateway error): %v", err)
	}
	if win2.Source != contextSourceLocal || len(win2.Items) != 1 || win2.Items[0].Text != "CACHED_ORIGINAL_TEXT" {
		t.Fatalf("negotiated gateway error should fall back without tombstone: got source=%q items=%+v", win2.Source, win2.Items)
	}
	rec, err := host.store.recalledMsgIDsContext(t.Context(), cid, now)
	if err != nil {
		t.Fatal(err)
	}
	if rec["m_cached_secret"] {
		t.Fatalf("gateway status error must NOT create a recall tombstone")
	}
}

func TestR2ScopedReadMessagesBudgetWindowOriginalStripAndContextLinkedTopic(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	s := sp.s
	if s.token == "" {
		s.token = "test-master-token"
	}
	s.auths = newAuth(sp.db, s.token)
	now := time.Now().Truncate(time.Second)

	const cid = "larkx:chat_example_tg_r2"
	putTestConv(host.store, InboxConv{
		ID: cid, Ext: larkxID, Chat: "chat_example_tg_r2", Name: "话题群 R2",
		TopicGroup: true, On: true, Anyone: true, LarkPublicEpoch: 1,
		LarkPublicOpenedAt: now.Add(-24 * time.Hour),
	})
	// Record one message as recalled in 48h SQLite recall table.
	if err := host.store.recordObservedRecalls(t.Context(), cid, []string{"m_db_recalled"}, now); err != nil {
		t.Fatal(err)
	}

	// Build 25 messages: 1 older than public open time, 1 recalled with view.original,
	// 1 SQLite-recalled, and 22 valid recent messages (should cap at contextDefaultLimit=20).
	rawMsgs := []map[string]any{
		{"id": "m_before_open", "text": "BEFORE_PUBLIC_OPEN_LEAK", "at": now.Add(-48 * time.Hour).Format(time.RFC3339)},
		{
			"id": "m_view_recalled", "text": "已撤回", "at": now.Add(-10 * time.Minute).Format(time.RFC3339),
			"view": map[string]any{
				"kind":     "recalled",
				"original": map[string]any{"kind": "post", "nodes": []any{map[string]any{"kind": "text", "text": "RECALLED_ORIGINAL_SECRET"}}},
			},
		},
		{"id": "m_db_recalled", "text": "SQLITE_RECALLED_SECRET", "at": now.Add(-9 * time.Minute).Format(time.RFC3339)},
	}
	for i := 1; i <= 22; i++ {
		rawMsgs = append(rawMsgs, map[string]any{
			"id":   fmt.Sprintf("m_ok_%02d", i),
			"text": fmt.Sprintf("正常消息 %02d", i),
			"at":   now.Add(-time.Duration(25-i) * time.Minute).Format(time.RFC3339),
			"view": map[string]any{
				"kind":     "post",
				"original": map[string]any{"kind": "post", "nodes": []any{map[string]any{"kind": "text", "text": "NESTED_ORIGINAL_SECRET"}}},
			},
		})
	}
	rawMsgs = append(rawMsgs,
		map[string]any{"id": "m_no_time", "text": "MISSING_MESSAGE_TIME"},
		map[string]any{"id": "m_bad_time", "at": "unknown", "text": "INVALID_MESSAGE_TIME"},
		map[string]any{"id": "m_future", "at": now.Add(time.Hour).Format(time.RFC3339), "text": "FUTURE_MESSAGE_TIME"},
	)
	attachFakeLarkActionRun(t, host, func(name string, args map[string]any) (*extproto.ActionResult, error) {
		payload, _ := json.Marshal(map[string]any{
			"messages":    rawMsgs,
			"before":      "m:infinite_cursor",
			"next_before": "m:infinite_next",
			"has_more":    true,
		})
		return &extproto.ActionResult{
			Text:  "会话 chat_example_tg_r2 最近 25 条消息：BEFORE_PUBLIC_OPEN_LEAK；SQLITE_RECALLED_SECRET",
			Items: []json.RawMessage{payload},
		}, nil
	})

	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers,
		&Trigger{
			ID: "t_topic_a", Source: larkSource, Thread: extThreadPrefix + cid + "#root_a", From: "member",
			At: now, LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1},
		},
		&Trigger{
			ID: "t_topic_b", Source: larkSource, Thread: extThreadPrefix + cid + "#root_b", From: "member",
			At: now, LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1},
		},
		&Trigger{
			// Dispatch trigger pointing to t_topic_b in another topic!
			ID: "t_linked_dispatch", Source: "router", Thread: mainThread, From: routerName,
			LarkRequestTrigger: "t_topic_b", Targets: []string{"w-tg-r2"}, At: now,
		},
	)
	wTG := &Worker{
		Name: "w-tg-r2", Thread: extThreadPrefix + cid + "#root_a",
		Conv: cid + "#root_a", ConvTrigger: "t_topic_a", Restricted: true,
		InstanceID: uuid.NewString(), CreatedAt: now,
	}
	sp.st.Workers[wTG.Name] = wTG
	tokTG, err := sp.issueWorkerCallerTokenLocked(wTG)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.superRoutes(mux)
	s.extRoutes(mux)

	// 1. Scoped caller passing `before` pagination cursor to larkx.read_messages must be rejected (403).
	reqBefore := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do",
		strings.NewReader(`{"action":"read_messages","args":{"chat":"chat_example_tg_r2","before":"m:100"}}`))
	reqBefore.Header.Set("Authorization", "Bearer "+tokTG)
	reqBefore.Header.Set("Content-Type", "application/json")
	recBefore := httptest.NewRecorder()
	mux.ServeHTTP(recBefore, reqBefore)
	if recBefore.Code != http.StatusForbidden {
		t.Fatalf("read_messages with before cursor: status=%d, want 403 (body=%s)", recBefore.Code, recBefore.Body.String())
	}

	// 2. Scoped caller without `before` gets sanitized, window+budget-bounded, cursor-stripped messages.
	reqOK := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do",
		strings.NewReader(`{"action":"read_messages","args":{"chat":"chat_example_tg_r2"}}`))
	reqOK.Header.Set("Authorization", "Bearer "+tokTG)
	reqOK.Header.Set("Content-Type", "application/json")
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("read_messages without before: status=%d, want 200 (body=%s)", recOK.Code, recOK.Body.String())
	}
	bodyStr := recOK.Body.String()
	for _, secret := range []string{"BEFORE_PUBLIC_OPEN_LEAK", "RECALLED_ORIGINAL_SECRET", "SQLITE_RECALLED_SECRET", "NESTED_ORIGINAL_SECRET", "infinite_cursor", "infinite_next", "MISSING_MESSAGE_TIME", "INVALID_MESSAGE_TIME", "FUTURE_MESSAGE_TIME"} {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("read_messages response leaked %q: %s", secret, bodyStr)
		}
	}
	var out actionOut
	if err := json.Unmarshal(recOK.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode actionOut: %v", err)
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
		Before   string           `json:"before"`
		HasMore  bool             `json:"has_more"`
	}
	if err := json.Unmarshal(out.Items[0], &payload); err != nil {
		t.Fatalf("decode read_messages item: %v", err)
	}
	if len(payload.Messages) != contextDefaultLimit {
		t.Fatalf("read_messages returned %d messages, want capped %d", len(payload.Messages), contextDefaultLimit)
	}
	if payload.Before != "" || payload.HasMore {
		t.Fatalf("read_messages did not strip pagination: before=%q has_more=%v", payload.Before, payload.HasMore)
	}

	// 3. superContext?re=t_linked_dispatch (whose linked LarkRequestTrigger is in #root_b) MUST be rejected with 403.
	reqCtx := httptest.NewRequest(http.MethodGet, "/api/super/context?re=t_linked_dispatch", nil)
	reqCtx.Header.Set("Authorization", "Bearer "+tokTG)
	recCtx := httptest.NewRecorder()
	mux.ServeHTTP(recCtx, reqCtx)
	if recCtx.Code != http.StatusForbidden {
		t.Fatalf("superContext via linked cross-topic trigger: status=%d, want 403 (body=%s)", recCtx.Code, recCtx.Body.String())
	}
}

func TestR2TopicPlaceholderVsRealNativeThreadID(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	const cid = "larkx:chat_example_placeholder"
	conv := InboxConv{ID: cid, Ext: larkxID, Chat: "chat_example_placeholder", Name: "话题群", TopicGroup: true, On: true}
	putTestConv(host.store, conv)

	// 1. Cache has placeholder row FIRST (thread_id == root_id), followed by a real native thread_id row LATER.
	localMsgs := []InboxMsg{
		{ID: "m_root_1", Conv: cid, LarkMessage: extproto.LarkMessage{RootID: "m_root_1", ThreadID: "m_root_1"}, Text: "根帖", At: now.Add(-5 * time.Minute)},
		{ID: "m_reply_1", Conv: cid, LarkMessage: extproto.LarkMessage{RootID: "m_root_1", ThreadID: "omt_real_99"}, Text: "回复", At: now.Add(-4 * time.Minute)},
	}
	norm := normalizeTopicQuery(conv, ContextQuery{TopicID: "m_root_1"}, localMsgs, nil, false)
	if norm.TopicID != "m_root_1" || norm.ThreadID != "omt_real_99" {
		t.Fatalf("normalizeTopicQuery(placeholder then real) = (%q, %q), want (m_root_1, omt_real_99)", norm.TopicID, norm.ThreadID)
	}

	// 2. Cache has ONLY the root placeholder row -> ThreadID MUST stay empty so larkx resolves from root message_id!
	onlyPlaceholder := localMsgs[:1]
	normOnly := normalizeTopicQuery(conv, ContextQuery{TopicID: "m_root_1"}, onlyPlaceholder, nil, false)
	if normOnly.TopicID != "m_root_1" || normOnly.ThreadID != "" {
		t.Fatalf("normalizeTopicQuery(only placeholder) = (%q, %q), want (m_root_1, \"\")", normOnly.TopicID, normOnly.ThreadID)
	}

	// 3. Live topic RPC: stale ThreadID + root MessageID fails once, then retries with ThreadID="" & MessageID="m_root_1".
	var calls []extproto.InboxLarkActionRequest
	attachFakeLarkInboxRun(t, host, func(req extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
		calls = append(calls, req)
		if req.Action == "topic" && req.ThreadID == "omt_stale" {
			return extproto.InboxLarkActionResult{}, extproto.Errorf(extproto.ErrInternal, "stale thread_id")
		}
		return extproto.InboxLarkActionResult{
			Messages: []extproto.Message{
				{ID: "m_root_1", ChatID: conv.Chat, Sender: "u1", SenderName: "甲", Text: "根帖正文", At: now.Add(-5 * time.Minute).Format(time.RFC3339),
					LarkMessage: extproto.LarkMessage{RootID: "m_root_1", ThreadID: "omt_real_99"}},
				{ID: "m_reply_1", ChatID: conv.Chat, Sender: "u2", SenderName: "乙", Text: "话题回复", At: now.Add(-4 * time.Minute).Format(time.RFC3339),
					LarkMessage: extproto.LarkMessage{RootID: "m_root_1", ThreadID: "omt_real_99"}},
			},
		}, nil
	})
	host.store.addMsg(localMsgs[0])

	win, err := host.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: cid, Scope: ScopeTopic, TopicID: "m_root_1", ThreadID: "omt_stale",
		AllowLive: true, MaxMsgs: 10, Now: now,
	})
	if err != nil {
		t.Fatalf("Resolve(stale thread fallback): %v", err)
	}
	if win.Source != contextSourceLive || len(win.Items) != 2 {
		t.Fatalf("Resolve(stale thread fallback) = source=%q items=%+v, want live with 2 items", win.Source, win.Items)
	}
	if len(calls) != 2 || calls[0].ThreadID != "omt_stale" || calls[1].ThreadID != "" || calls[1].MessageID != "m_root_1" {
		t.Fatalf("expected stale retry by root message_id, got calls=%+v", calls)
	}
	if !slices.ContainsFunc(win.Items, func(it ContextItem) bool { return it.ID == "m_root_1" && it.IsRoot }) {
		t.Fatalf("expected root item tagged IsRoot=true, got %+v", win.Items)
	}
}

func attachFakeLarkInboxRun(t *testing.T, h *extHost, fn func(extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error)) {
	t.Helper()
	attachFakeLarkPeer(t, h, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			return fn(req)
		case extproto.MInboxRecent:
			return extproto.InboxRecentResult{}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	})
}

func attachFakeLarkActionRun(t *testing.T, h *extHost, fn func(name string, args map[string]any) (*extproto.ActionResult, error)) {
	t.Helper()
	attachFakeLarkPeer(t, h, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MActionsDo:
			var req extproto.ActionsDo
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			return fn(req.Name, req.Args)
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	})
}

func attachFakeLarkPeer(t *testing.T, h *extHost, handler func(context.Context, string, json.RawMessage) (any, error)) {
	t.Helper()
	m := loadBuiltinLarkxManifest(t, h)
	left, right := netPipeForTest(t)
	hostPeer := extproto.NewPeer(left, left, "h", nil, nil)
	adapterPeer := extproto.NewPeer(right, right, "p", handler, nil)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go hostPeer.Serve(ctx)
	go adapterPeer.Serve(ctx)

	h.mu.Lock()
	set := h.sets[larkxID]
	set.Enabled = true
	h.sets[larkxID] = set
	h.runs[larkxID] = &extRun{h: h, man: m, peer: hostPeer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
}

func netPipeForTest(t *testing.T) (a, b *bytesPipeConn) {
	t.Helper()
	c1, c2 := newPipePair()
	t.Cleanup(func() { c1.Close(); c2.Close() })
	return c1, c2
}

type bytesPipeConn struct {
	r *os.File
	w *os.File
}

func newPipePair() (*bytesPipeConn, *bytesPipeConn) {
	r1, w1, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	r2, w2, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	return &bytesPipeConn{r: r1, w: w2}, &bytesPipeConn{r: r2, w: w1}
}

func (c *bytesPipeConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *bytesPipeConn) Write(p []byte) (int, error) { return c.w.Write(p) }
func (c *bytesPipeConn) Close() error {
	_ = c.w.Close()
	return c.r.Close()
}

var _ = bytes.NewReader

func putTestConv(st *extStore, c InboxConv) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cp := c
	if st.convs == nil {
		st.convs = map[string]*InboxConv{}
	}
	st.convs[cp.ID] = &cp
	st.putConvLocked(&cp)
}
