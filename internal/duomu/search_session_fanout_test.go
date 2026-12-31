package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSearchP1Over40HistoryOver30DaysAndArchivedSearchable(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	now := time.Now()
	oldTime := now.Add(-65 * 24 * time.Hour)

	// Create 45 historical Claude sessions on disk (>40 maxEnded, >30 days old).
	projDir := filepath.Join(srv.home, "claude-home", "projects", "demo-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var targetSessionID string
	for i := 0; i < 45; i++ {
		sessID := fmt.Sprintf("11111111-2222-3333-4444-%012d", i+1)
		ts := oldTime.Add(time.Duration(i) * time.Minute)
		line := fmt.Sprintf(`{"type":"user","cwd":"/projects/demo","timestamp":%q,"message":{"content":"historical batch session %02d marker_over40_old_%02d 中文归档历史检索"}}`+"\n",
			ts.UTC().Format(time.RFC3339), i, i)
		p := filepath.Join(projDir, sessID+".jsonl")
		if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, ts, ts)
		if i == 0 {
			targetSessionID = sessID
		}
	}

	// Mark the oldest session archived in session_lifecycle.
	archivedKey := sessionKey("", "claude", targetSessionID)
	if err := writeLocalArchive(context.Background(), sp.db, archivedKey, &sessionArchive{
		Name: "Archived Old Session",
		Cwd:  "/projects/demo",
	}, oldTime.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Run local background indexing pass.
	srv.runSessionSearchIndexPass(2*time.Second, false)

	// Must find the oldest (>40, >60 days old, archived) session and preserve archived=true.
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "marker_over40_old_00",
	})
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("want 1 hit for >40/>30d/archived session, got %d (indexed=%d)", len(res.Results), res.Coverage.IndexedSessions)
	}
	if !res.Results[0].Archived {
		t.Fatalf("expected archived=true on archived session hit: %+v", res.Results[0])
	}
	if res.Coverage.IndexedSessions < 45 {
		t.Fatalf("want at least 45 indexed sessions, got %d", res.Coverage.IndexedSessions)
	}

	// Verify CJK Chinese query works across all 45 historical sessions.
	cjkRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "归档历史检索",
		Limit: 10,
	})
	if err != nil {
		t.Fatalf("CJK SearchSessions: %v", err)
	}
	if cjkRes.Total != 45 || !cjkRes.HasMore {
		t.Fatalf("want 45 CJK matches with has_more=true, got total=%d has_more=%v", cjkRes.Total, cjkRes.HasMore)
	}
}

func TestWorkerSearchFallsBackToSessionLifecycleBeyond40(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	created := now.Add(-10 * 24 * time.Hour)
	stopped := now.Add(-9 * 24 * time.Hour)

	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = nil // evicted beyond maxEnded=40
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})

	sessID := "22222222-3333-4444-5555-000000000042"
	if err := writeStopped(context.Background(), sp.db, &Ended{
		Kind:    "claude",
		Machine: "node-alpha",
		Session: sessID,
		Name:    "old-worker-42",
		Title:   "历史迁移验收",
		Cwd:     "/projects/migrate",
		Ended:   stopped,
	}); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	sp.st.Workers = map[string]*Worker{
		"old-worker-42": {
			Name:      "old-worker-42",
			Task:      "排查超过40条的历史迁移任务",
			Machine:   "node-alpha",
			Session:   sessID,
			Kind:      "claude",
			Ended:     true,
			CreatedAt: created,
			Thread:    mainThread,
		},
	}
	sp.mu.Unlock()

	rec := call(http.MethodGet, "/api/super/search?q="+url.QueryEscape("历史迁移")+"&workers=1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got SearchResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 {
		t.Fatalf("expected 1 worker hit from session_lifecycle fallback, got %+v", got.Workers)
	}
	wantID := lifecycleID(sessionKey("node-alpha", "claude", sessID))
	if got.Workers[0].HistoryID != wantID {
		t.Fatalf("HistoryID = %q, want %q", got.Workers[0].HistoryID, wantID)
	}
}

func TestSuperSearchScopeAllExcludesKBAndSessionTurn(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	nowMS := time.Now().UnixMilli()
	token := "scopeall_consistency_marker_9911"

	// Insert one entry + one kb doc + one session_turn doc with the same token.
	sp.mu.Lock()
	sp.st.Entries = []*Entry{{ID: "e-scope-1", Role: "user", Thread: mainThread, Text: "主对话记录 " + token, At: time.UnixMilli(nowMS)}}
	sp.mu.Unlock()
	if err := upsertSearchDoc(sp.db, searchDoc{
		DocID:     "entry:e-scope-1",
		Kind:      searchKindEntry,
		Title:     "主对话",
		Body:      "主对话记录 " + token,
		RouteJSON: `{"thread":"chat:main","role":"user","n":1}`,
		TS:        nowMS,
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	if err := upsertSearchDoc(sp.db, searchDoc{
		DocID:     "kb:doc-1",
		Kind:      "kb",
		Title:     "知识库条目",
		Body:      "知识库 " + token,
		RouteJSON: `{}`,
		TS:        nowMS,
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	if err := upsertSearchDoc(sp.db, searchDoc{
		DocID:     "st:|claude|s1:10:0",
		Kind:      searchKindSessionTurn,
		Title:     "会话轮次",
		Body:      "会话 " + token,
		RouteJSON: `{"session_key":"|claude|s1","kind":"claude","role":"tool"}`,
		TS:        nowMS,
	}.withHash()); err != nil {
		t.Fatal(err)
	}

	res, err := sp.SearchScoped(mainThread, token, 10, searchScopeAll, "")
	if err != nil {
		t.Fatalf("SearchScoped: %v", err)
	}
	if res.Total != 1 || len(res.Results) != 1 || res.Results[0].Kind != searchKindEntry {
		t.Fatalf("scope=all should only return/count hub kinds (got total=%d len=%d results=%+v)", res.Total, len(res.Results), res.Results)
	}
}

// startRealSearchNode launches a real node Server with its own isolated local
// FTS5 SQLite DB and connects it to the Hub over a real yamux tunnel.
func startRealSearchNode(
	t *testing.T,
	hubURL string,
	machineID, machineName, token, nodeHome string,
	seedFn func(nodeSrv *Server),
) (*Server, func()) {
	t.Helper()
	return startRealSearchNodeWithMiddleware(t, hubURL, machineID, machineName, token, nodeHome, seedFn, nil)
}

func startRealSearchNodeWithMiddleware(
	t *testing.T,
	hubURL string,
	machineID, machineName, token, nodeHome string,
	seedFn func(nodeSrv *Server),
	wrap func(http.Handler) http.Handler,
) (*Server, func()) {
	t.Helper()
	// Next to nodeHome the path outgrows what a socket may have under a long test name.
	socket := filepath.Join(newShortHerdrHome(t), "herdr.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	dbPath := filepath.Join(nodeHome, ".duomu", nodeSessionSearchDBFilename)
	db, err := openNodeSearchDB(dbPath)
	if err != nil {
		listener.Close()
		t.Fatalf("openNodeSearchDB: %v", err)
	}
	nodeSrv := &Server{
		node:            true,
		home:            nodeHome,
		herdr:           newHerdr(socket, machineName, nodeHome),
		sessionSearchDB: db,
	}
	skipAliasShell(nodeSrv)
	if seedFn != nil {
		seedFn(nodeSrv)
	}
	nodeSrv.runSessionSearchIndexPass(2*time.Second, false)

	handler := nodeSrv.NodeRoutes()
	if wrap != nil {
		handler = wrap(handler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	connected := make(chan struct{})
	done := make(chan error, 1)
	cfg := nodeConfig{Hub: hubURL, ID: machineID, Name: machineName, Token: token}
	go func() {
		done <- nodeSessionForServer(ctx, cfg, machineName, nodeHome, os.Args[0], socket, nodeSrv, handler, func() {
			select {
			case <-connected:
			default:
				close(connected)
			}
		})
	}()
	select {
	case <-connected:
	case err := <-done:
		cancel()
		listener.Close()
		nodeSrv.stopSessionSearchIndexer()
		_ = db.Close()
		t.Fatalf("node %s failed to connect: %v", machineID, err)
	case <-time.After(5 * time.Second):
		cancel()
		listener.Close()
		nodeSrv.stopSessionSearchIndexer()
		_ = db.Close()
		t.Fatalf("node %s connect timeout", machineID)
	}

	cleanup := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("node %s tunnel did not exit", machineID)
		}
		listener.Close()
		nodeSrv.stopSessionSearchIndexer()
		_ = db.Close()
	}
	return nodeSrv, cleanup
}

// waitMachineSearchReady polls until Hub has attached the node machine with an
// active FTS5 search client (avoiding the post-101 handshake attach race).
func waitMachineSearchReady(t *testing.T, hubSrv *Server, machineID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hubSrv != nil && hubSrv.herdr != nil {
			if m, err := hubSrv.herdr.machine(machineID); err == nil && m != nil && m.Online && m.sessionSearch && m.client != nil {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("machine %s did not register sessionSearch on Hub within timeout", machineID)
}

func TestSearchSessionsMultiNodeRealTunnelFanoutDegradationAndRace(t *testing.T) {
	// Tighten per-node fan-out timeout for deterministic fast slow-node degradation tests.
	origTimeout := nodeSessionSearchTimeout
	nodeSessionSearchTimeout = 200 * time.Millisecond
	t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

	hubSrv, sp := newTestSessionSearchServer(t)
	// Ensure Codex/Claude env vars do not leak into node disk discovery.
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	hubSrv.herdr = newHerdr("", "hub-local", hubSrv.home)
	hubSrv.herdr.local.conn.dial = (&fakeHerdr{ws: map[string]string{}, panes: map[string]*fakePane{}}).dial
	hubSrv.auths = newAuth(sp.db, hubSrv.token)
	hubSrv.auths.devices[hashToken("tok-alpha")] = &Device{ID: "node-alpha", Name: "Alpha Box", Kind: "machine"}
	hubSrv.auths.devices[hashToken("tok-beta")] = &Device{ID: "node-beta", Name: "Beta Box", Kind: "machine"}

	// Seed one Hub-local session so Hub + remote nodes are merged together.
	now := time.Now()
	hubSessID := "aaaa0000-1111-2222-3333-000000000001"
	hubProj := filepath.Join(hubSrv.home, ".claude", "projects", "hub-app")
	if err := os.MkdirAll(hubProj, 0o700); err != nil {
		t.Fatal(err)
	}
	hubLine := fmt.Sprintf(`{"type":"user","cwd":"/projects/hub-app","timestamp":%q,"message":{"content":"Hub本机排查 分布式扇出检索 fanout_shared_token_88"}}`+"\n",
		now.Add(-5*time.Minute).UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(hubProj, hubSessID+".jsonl"), []byte(hubLine), 0o600); err != nil {
		t.Fatal(err)
	}
	hubSrv.runSessionSearchIndexPass(2*time.Second, false)

	// Start Hub HTTP server with nodeConnect + /api/search/sessions + /api/super/search.
	hubMux := http.NewServeMux()
	hubMux.HandleFunc("GET "+nodeConnectPath, hubSrv.nodeConnect)
	hubMux.HandleFunc("POST /api/search/sessions", hubSrv.searchSessionsAuth)
	hubMux.HandleFunc("GET /api/super/search", hubSrv.superSearchAuth)
	hubHTTP := httptest.NewServer(hubMux)
	defer hubHTTP.Close()

	// Node Alpha: has 42 old (>45 days) Claude sessions, 1 archived Codex session,
	// 1 Antigravity session, and 1 restricted worker session (blocked by Hub).
	alphaHome := t.TempDir()
	oldTime := now.Add(-45 * 24 * time.Hour)
	alphaArchivedCodexID := "bbbb0000-1111-2222-3333-000000000009"
	alphaAgyID := "cccc0000-1111-2222-3333-000000000007"
	alphaRestrictedID := "dddd0000-1111-2222-3333-000000000008"
	alphaDeleteID := "eeee0000-1111-2222-3333-000000000006"

	nodeAlpha, stopAlpha := startRealSearchNode(t, hubHTTP.URL, "node-alpha", "Alpha Box", "tok-alpha", alphaHome, func(ns *Server) {
		claudeDir := filepath.Join(ns.home, ".claude", "projects", "alpha-proj")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 42; i++ {
			id := fmt.Sprintf("11110000-1111-2222-3333-%012d", i+1)
			ts := oldTime.Add(time.Duration(i) * time.Minute)
			msg := fmt.Sprintf("远端旧历史会话 %02d alpha_old_marker_%02d", i, i)
			if i == 0 {
				msg += " fanout_shared_token_88 分布式扇出检索"
			}
			line := fmt.Sprintf(`{"type":"user","cwd":"/projects/alpha","timestamp":%q,"message":{"content":%q}}`+"\n", ts.UTC().Format(time.RFC3339), msg)
			p := filepath.Join(claudeDir, id+".jsonl")
			if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(p, ts, ts)
		}
		// Restricted worker session on Node Alpha (must be filtered by Hub ExcludeKeys).
		rLine := fmt.Sprintf(`{"type":"user","cwd":"/projects/alpha-secret","timestamp":%q,"message":{"content":"restricted_secret_token_xyz fanout_shared_token_88"}}`+"\n", now.UTC().Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(claudeDir, alphaRestrictedID+".jsonl"), []byte(rLine), 0o600); err != nil {
			t.Fatal(err)
		}
		// Deletable session on Node Alpha.
		dLine := fmt.Sprintf(`{"type":"user","cwd":"/projects/alpha-del","timestamp":%q,"message":{"content":"explicit_delete_target_token_555"}}`+"\n", now.UTC().Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(claudeDir, alphaDeleteID+".jsonl"), []byte(dLine), 0o600); err != nil {
			t.Fatal(err)
		}

		// Archived Codex session under ~/.codex/archived_sessions/.
		codexArchDir := filepath.Join(ns.home, ".codex", "archived_sessions")
		if err := os.MkdirAll(codexArchDir, 0o700); err != nil {
			t.Fatal(err)
		}
		codexLines := strings.Join([]string{
			fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/projects/codex-arch","timestamp":%q}}`, alphaArchivedCodexID, oldTime.UTC().Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"归档的 Codex 会话 fanout_shared_token_88 codex_archived_only_77"}]}}`, oldTime.UTC().Format(time.RFC3339)),
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(codexArchDir, "rollout-2026-10-01T00-00-00-"+alphaArchivedCodexID+".jsonl"), []byte(codexLines), 0o600); err != nil {
			t.Fatal(err)
		}

		// Antigravity transcript on Node Alpha.
		agyLogPath := filepath.Join(ns.home, ".gemini", "antigravity-cli", "brain", alphaAgyID, agyTranscriptRelPath)
		if err := os.MkdirAll(filepath.Dir(agyLogPath), 0o700); err != nil {
			t.Fatal(err)
		}
		agyLines := fmt.Sprintf(`{"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>\nAGY远端对话 agy_remote_only_66 分布式扇出检索\n</USER_REQUEST>"}`+"\n", now.Add(-2*time.Hour).UTC().Format(time.RFC3339))
		if err := os.WriteFile(agyLogPath, []byte(agyLines), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	defer stopAlpha()

	// Node Beta: online with its own Claude session.
	betaHome := t.TempDir()
	betaSessID := "ffff0000-1111-2222-3333-000000000002"
	_, stopBeta := startRealSearchNode(t, hubHTTP.URL, "node-beta", "Beta Box", "tok-beta", betaHome, func(ns *Server) {
		claudeDir := filepath.Join(ns.home, ".claude", "projects", "beta-proj")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf(`{"type":"user","cwd":"/projects/beta","timestamp":%q,"message":{"content":"Beta节点调试 fanout_shared_token_88 beta_only_marker_33 分布式扇出检索"}}`+"\n",
			now.Add(-1*time.Minute).UTC().Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(claudeDir, betaSessID+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	defer stopBeta()

	// Wait until both real yamux nodes are attached to Hub with sessionSearch capability.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mA, errA := hubSrv.herdr.machine("node-alpha")
		mB, errB := hubSrv.herdr.machine("node-beta")
		if errA == nil && mA.sessionSearch && errB == nil && mB.sessionSearch {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Register a restricted worker on Hub pointing to alphaRestrictedID so Hub must block it.
	sp.mu.Lock()
	sp.st.Workers["ext-restricted"] = &Worker{
		Name:       "ext-restricted",
		Machine:    "node-alpha",
		Kind:       "claude",
		Session:    alphaRestrictedID,
		Restricted: true,
		Thread:     "ext:restricted",
	}
	sp.mu.Unlock()

	// Attach one slow/hanging online node + one offline node to test degradation.
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slowSrv.Close()
	hubSrv.herdr.attach(&Machine{
		ID:            "node-slow",
		Name:          "Slow Box",
		Online:        true,
		sessionSearch: true,
		client: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", slowSrv.Listener.Addr().String())
			},
		}},
	})
	hubSrv.herdr.attach(&Machine{
		ID:            "node-offline",
		Name:          "Offline Box",
		Online:        false,
		sessionSearch: true,
	})

	// 1. Cross-machine fan-out search via HTTP POST /api/search/sessions.
	// Must return Hub + Node Alpha (Claude old + Codex archived) + Node Beta,
	// excluding restricted worker, without blocking on Slow Box or Offline Box!
	postSearch := func(req sessionSearchRequest) (sessionSearchResponse, time.Duration) {
		t.Helper()
		b, _ := json.Marshal(req)
		httpReq, _ := http.NewRequest(http.MethodPost, hubHTTP.URL+"/api/search/sessions", bytes.NewReader(b))
		httpReq.Header.Set("Authorization", "Bearer "+hubSrv.token)
		httpReq.Header.Set("Content-Type", "application/json")
		start := time.Now()
		resp, err := http.DefaultClient.Do(httpReq)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("POST /api/search/sessions: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d", resp.StatusCode)
		}
		var out sessionSearchResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out, elapsed
	}

	res, elapsed := postSearch(sessionSearchRequest{
		Query: "fanout_shared_token_88",
		Limit: 2,
	})
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("fan-out blocked too long on slow node: %v", elapsed)
	}
	if res.Total != 4 || len(res.Results) != 2 || !res.HasMore || res.NextCursor == "" {
		t.Fatalf("page1 unexpected: total=%d len=%d hasMore=%v cursor=%q results=%+v",
			res.Total, len(res.Results), res.HasMore, res.NextCursor, res.Results)
	}
	if res.Coverage.TimedOutMachines != 1 || len(res.Coverage.TimedOutMachineNames) != 1 || res.Coverage.TimedOutMachineNames[0] != "Slow Box" {
		t.Fatalf("expected Slow Box in timed_out_machines, got %+v", res.Coverage)
	}
	if res.Coverage.OfflineMachines != 1 || len(res.Coverage.OfflineMachineNames) != 1 || res.Coverage.OfflineMachineNames[0] != "Offline Box" {
		t.Fatalf("expected Offline Box in offline_machines, got %+v", res.Coverage)
	}
	// Total indexed sessions across Hub(1) + Alpha(42+1 del + 1 codex + 1 agy = 45, minus 1 restricted excluded) + Beta(1) = 47!
	if res.Coverage.IndexedSessions < 46 {
		t.Fatalf("expected >=46 indexed sessions across hub+nodes, got %d", res.Coverage.IndexedSessions)
	}

	// Page 2 via cursor: collect all 4 unique hits without duplicates.
	page2, _ := postSearch(sessionSearchRequest{
		Query:  "fanout_shared_token_88",
		Limit:  2,
		Cursor: res.NextCursor,
	})
	if len(page2.Results) != 2 || page2.HasMore {
		t.Fatalf("page2 unexpected: len=%d hasMore=%v results=%+v", len(page2.Results), page2.HasMore, page2.Results)
	}
	allHits := append(append([]sessionSearchHit{}, res.Results...), page2.Results...)
	seenDocs := map[string]bool{}
	seenMachines := map[string]int{}
	sawArchivedCodex := false
	for _, h := range allHits {
		if seenDocs[h.DocID] {
			t.Fatalf("duplicate doc across pages: %s", h.DocID)
		}
		seenDocs[h.DocID] = true
		seenMachines[h.Machine]++
		if h.Session == alphaArchivedCodexID {
			sawArchivedCodex = true
			if !h.Archived || h.Kind != "codex" || h.Machine != "node-alpha" {
				t.Fatalf("archived remote codex hit metadata wrong: %+v", h)
			}
		}
		if h.Session == alphaRestrictedID {
			t.Fatalf("restricted remote worker leaked in search hits: %+v", h)
		}
	}
	if !sawArchivedCodex {
		t.Fatalf("missing archived codex hit from node-alpha: %+v", allHits)
	}
	if seenMachines[""] != 1 || seenMachines["node-alpha"] != 2 || seenMachines["node-beta"] != 1 {
		t.Fatalf("unexpected hit distribution by machine: %+v", seenMachines)
	}

	// 2. Verify data stays strictly local: Hub SQLite DB must contain ZERO remote
	// session_turn docs for node-alpha or node-beta!
	var remoteDocCount int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE kind='session_turn' AND COALESCE(json_extract(route_json,'$.machine'),'') != ''`).Scan(&remoteDocCount); err != nil {
		t.Fatal(err)
	}
	if remoteDocCount != 0 {
		t.Fatalf("Hub DB must not store remote node transcripts (found %d remote docs)", remoteDocCount)
	}

	// 3. Verify CJK Chinese tokenization across remote nodes + Hub.
	cjkRes, _ := postSearch(sessionSearchRequest{Query: "分布式扇出检索", Limit: 10})
	if cjkRes.Total != 4 {
		t.Fatalf("CJK fan-out want 4 hits (hub + alpha claude + alpha agy + beta claude), got total=%d hits=%+v", cjkRes.Total, cjkRes.Results)
	}

	// 4. Verify restricted worker secret is completely unsearchable.
	secRes, _ := postSearch(sessionSearchRequest{Query: "restricted_secret_token_xyz"})
	if secRes.Total != 0 || len(secRes.Results) != 0 {
		t.Fatalf("restricted remote worker leaked: %+v", secRes)
	}

	// 5. Verify session filter targets one remote node while preserving other nodes in Sessions dropdown.
	targetKey := sessionKey("node-alpha", "agy", alphaAgyID)
	scopedRes, _ := postSearch(sessionSearchRequest{
		Query:   "agy_remote_only_66",
		Session: targetKey,
	})
	if scopedRes.Total != 1 || len(scopedRes.Results) != 1 || scopedRes.Results[0].Machine != "node-alpha" {
		t.Fatalf("session-scoped remote search failed: %+v", scopedRes)
	}
	hasBetaInDropdown := false
	for _, opt := range scopedRes.Sessions {
		if opt.Machine == "node-beta" {
			hasBetaInDropdown = true
			break
		}
	}
	if !hasBetaInDropdown {
		t.Fatalf("session dropdown lost node-beta options when filtering by node-alpha session")
	}

	// 6. Verify GET /api/super/search?scope=session also fans out to remote nodes.
	superReq, _ := http.NewRequest(http.MethodGet, hubHTTP.URL+"/api/super/search?scope=session&q="+url.QueryEscape("beta_only_marker_33"), nil)
	superReq.Header.Set("Authorization", "Bearer "+hubSrv.token)
	superResp, err := http.DefaultClient.Do(superReq)
	if err != nil {
		t.Fatal(err)
	}
	defer superResp.Body.Close()
	if superResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/super/search?scope=session status=%d", superResp.StatusCode)
	}
	var superParsed SearchResult
	if err := json.NewDecoder(superResp.Body).Decode(&superParsed); err != nil {
		t.Fatal(err)
	}
	if superParsed.Total != 1 || len(superParsed.Results) != 1 {
		t.Fatalf("scope=session super search did not fan out to node-beta: %+v", superParsed)
	}

	// 7. Verify explicit delete removes index on remote node.
	beforeDel, _ := postSearch(sessionSearchRequest{Query: "explicit_delete_target_token_555"})
	if beforeDel.Total != 1 {
		t.Fatalf("expected 1 hit before explicit delete, got %d", beforeDel.Total)
	}
	if err := hubSrv.recordAndDeleteSessionSearch(context.Background(), "node-alpha", "claude", alphaDeleteID); err != nil {
		t.Fatalf("recordAndDeleteSessionSearch: %v", err)
	}
	afterDel, _ := postSearch(sessionSearchRequest{Query: "explicit_delete_target_token_555"})
	if afterDel.Total != 0 || len(afterDel.Results) != 0 {
		t.Fatalf("deleted remote session still searchable: %+v", afterDel)
	}

	// 8. Concurrent -race stress: parallel fan-out queries + concurrent node indexing pass.
	// Remove the intentionally hanging slow node and restore normal timeout so
	// concurrent stress tests verify full accuracy under -race load.
	hubSrv.herdr.detach("node-slow", nil)
	nodeSessionSearchTimeout = 2 * time.Second
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				r, _ := postSearch(sessionSearchRequest{Query: "分布式扇出检索", Limit: 10})
				if r.Total < 4 {
					t.Errorf("concurrent fan-out got total=%d, want >=4", r.Total)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		nodeAlpha.runSessionSearchIndexPass(50*time.Millisecond, true)
	}()
	wg.Wait()
}

func TestSessionSearchPaneExcludeBeforeSessionSynced(t *testing.T) {
	hubSrv, sp := newTestSessionSearchServer(t)
	t.Cleanup(func() { hubSrv.stopSessionSearchIndexer() })
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	now := time.Now()

	localPublicID := "aaaa1111-1111-2222-3333-000000000001"
	localSecretID := "aaaa1111-1111-2222-3333-000000000002"
	localPaneID := "p-local-secret"

	// Set up Hub local fakeHerdr pane for localSecretID so Hub indexes it with pane_id = p-local-secret.
	hubProj := filepath.Join(hubSrv.home, ".claude", "projects", "-projects-local-pane")
	if err := os.MkdirAll(hubProj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubProj, localPublicID+".jsonl"), []byte(fmt.Sprintf(
		`{"type":"user","cwd":"/projects/local-pane","timestamp":%q,"message":{"content":"公开普通会话 pane_privacy_common_tok public_only_tok"}}`+"\n",
		now.Add(-2*time.Minute).UTC().Format(time.RFC3339),
	)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubProj, localSecretID+".jsonl"), []byte(fmt.Sprintf(
		`{"type":"user","cwd":"/projects/local-pane","timestamp":%q,"message":{"content":"本机隐私窗格 pane_privacy_common_tok local_secret_pane_tok"}}`+"\n",
		now.Add(-1*time.Minute).UTC().Format(time.RFC3339),
	)), 0o600); err != nil {
		t.Fatal(err)
	}
	hubSrv.herdr = newHerdr("", "hub-local", hubSrv.home)
	hubSrv.herdr.local.conn.dial = (&fakeHerdr{
		ws: map[string]string{"ws1": "main"},
		panes: map[string]*fakePane{
			localPaneID: {ws: "ws1", name: "priv-local", kind: "claude", cwd: "/projects/local-pane", session: localSecretID},
		},
	}).dial
	// Index BEFORE registering the restricted worker so the local DB holds the session with pane_id = p-local-secret.
	hubSrv.runSessionSearchIndexPass(2*time.Second, false)

	hubSrv.auths = newAuth(sp.db, hubSrv.token)
	hubSrv.auths.devices[hashToken("tok-pane-node")] = &Device{ID: "node-pane", Name: "Pane Node", Kind: "machine"}
	hubSrv.auths.devices[hashToken("tok-legacy-node")] = &Device{ID: "node-legacy", Name: "Legacy Node", Kind: "machine"}

	hubMux := http.NewServeMux()
	hubMux.HandleFunc("GET "+nodeConnectPath, hubSrv.nodeConnect)
	hubMux.HandleFunc("POST /api/search/sessions", hubSrv.searchSessionsAuth)
	hubHTTP := httptest.NewServer(hubMux)
	defer hubHTTP.Close()

	// Remote node with a restricted pane session (node does not have Super so it indexes all panes).
	remoteSecretID := "bbbb2222-1111-2222-3333-000000000001"
	remotePublicID := "bbbb2222-1111-2222-3333-000000000002"
	remotePaneID := "p-remote-secret"
	nodePaneSrv, stopPaneNode := startRealSearchNode(t, hubHTTP.URL, "node-pane", "Pane Node", "tok-pane-node", t.TempDir(), func(ns *Server) {
		cdir := filepath.Join(ns.home, ".claude", "projects", "-projects-remote-pane")
		if err := os.MkdirAll(cdir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(cdir, remotePublicID+".jsonl"), []byte(fmt.Sprintf(
			`{"type":"user","cwd":"/projects/remote-pane","timestamp":%q,"message":{"content":"远端普通会话 pane_privacy_common_tok remote_public_tok"}}`+"\n",
			now.Add(-3*time.Minute).UTC().Format(time.RFC3339),
		)), 0o600)
		_ = os.WriteFile(filepath.Join(cdir, remoteSecretID+".jsonl"), []byte(fmt.Sprintf(
			`{"type":"user","cwd":"/projects/remote-pane","timestamp":%q,"message":{"content":"远端隐私窗格 pane_privacy_common_tok remote_secret_pane_tok"}}`+"\n",
			now.Add(-30*time.Second).UTC().Format(time.RFC3339),
		)), 0o600)
		ns.herdr.local.conn.dial = (&fakeHerdr{
			ws: map[string]string{"ws1": "main"},
			panes: map[string]*fakePane{
				remotePaneID: {ws: "ws1", name: "priv-remote", kind: "claude", cwd: "/projects/remote-pane", session: remoteSecretID},
			},
		}).dial
	})
	defer stopPaneNode()

	// Simulated older remote node that ignores ExcludeKeys, testing Hub qualifyOption/qualifyHit defense-in-depth.
	legacySecretID := "cccc3333-1111-2222-3333-000000000001"
	legacyPaneID := "p-legacy-secret"
	stripExcludeKeys := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nodeSessionSearchPath && r.Method == http.MethodPost {
				raw, _ := io.ReadAll(r.Body)
				var payload map[string]any
				if json.Unmarshal(raw, &payload) == nil {
					delete(payload, "exclude_keys")
					rewritten, _ := json.Marshal(payload)
					r.Body = io.NopCloser(bytes.NewReader(rewritten))
					r.ContentLength = int64(len(rewritten))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	_, stopLegacyNode := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "node-legacy", "Legacy Node", "tok-legacy-node", t.TempDir(), func(ns *Server) {
		cdir := filepath.Join(ns.home, ".claude", "projects", "-projects-legacy-pane")
		if err := os.MkdirAll(cdir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(cdir, legacySecretID+".jsonl"), []byte(fmt.Sprintf(
			`{"type":"user","cwd":"/projects/legacy-pane","timestamp":%q,"message":{"content":"旧节点隐私窗格 pane_privacy_common_tok legacy_secret_pane_tok"}}`+"\n",
			now.Add(-20*time.Second).UTC().Format(time.RFC3339),
		)), 0o600)
		ns.herdr.local.conn.dial = (&fakeHerdr{
			ws: map[string]string{"ws1": "main"},
			panes: map[string]*fakePane{
				legacyPaneID: {ws: "ws1", name: "priv-legacy", kind: "claude", cwd: "/projects/legacy-pane", session: legacySecretID},
			},
		}).dial
	}, stripExcludeKeys)
	defer stopLegacyNode()

	waitMachineSearchReady(t, hubSrv, "node-pane")
	waitMachineSearchReady(t, hubSrv, "node-legacy")

	// Register restricted/external-subscribed workers with PaneID populated and Session EMPTY (initial spawn window).
	sp.mu.Lock()
	sp.st.Workers["priv-local"] = &Worker{
		Name:       "priv-local",
		Kind:       "claude",
		PaneID:     localPaneID,
		Session:    "",
		Restricted: true,
		Status:     "running",
	}
	sp.st.Workers["priv-remote"] = &Worker{
		Name:    "priv-remote",
		Machine: "node-pane",
		Kind:    "claude",
		PaneID:  join(remotePaneID, "node-pane"),
		Session: "",
		Thread:  "ext:larkx:oc_private_chat",
		Status:  "running",
	}
	sp.st.Workers["priv-legacy"] = &Worker{
		Name:       "priv-legacy",
		Machine:    "node-legacy",
		Kind:       "claude",
		PaneID:     join(legacyPaneID, "node-legacy"),
		Session:    "",
		Restricted: true,
		Status:     "running",
	}
	sp.mu.Unlock()

	postSearch := func(req sessionSearchRequest) sessionSearchResponse {
		t.Helper()
		b, _ := json.Marshal(req)
		httpReq, err := http.NewRequest(http.MethodPost, hubHTTP.URL+"/api/search/sessions", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		httpReq.Header.Set("Authorization", "Bearer "+hubSrv.token)
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/search/sessions status=%d", resp.StatusCode)
		}
		var out sessionSearchResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	assertNoSecretLeak := func(label string, resp sessionSearchResponse) {
		t.Helper()
		for _, h := range resp.Results {
			if h.Session == localSecretID || h.Session == remoteSecretID || h.Session == legacySecretID ||
				strings.Contains(h.Snippet, "secret_pane_tok") {
				t.Fatalf("%s leaked restricted pane hit: %+v", label, h)
			}
		}
		for _, o := range resp.Sessions {
			if o.Session == localSecretID || o.Session == remoteSecretID || o.Session == legacySecretID {
				t.Fatalf("%s leaked restricted pane session option: %+v", label, o)
			}
		}
	}

	// 1. Keyword search across all machines must only return the 2 public sessions.
	kw := postSearch(sessionSearchRequest{Query: "pane_privacy_common_tok", Limit: 20})
	assertNoSecretLeak("keyword", kw)
	if len(kw.Results) != 2 {
		t.Fatalf("keyword hits = %d, want 2 public hits; hits=%+v", len(kw.Results), kw.Results)
	}
	if len(kw.Sessions) != 2 {
		t.Fatalf("keyword sessions = %d, want 2 public sessions; sessions=%+v", len(kw.Sessions), kw.Sessions)
	}

	// 2. Empty-state browse must exclude restricted panes from both Hits and Sessions.
	browse := postSearch(sessionSearchRequest{Browse: true, Limit: 20})
	assertNoSecretLeak("browse", browse)
	if len(browse.Results) != 2 {
		t.Fatalf("browse hits = %d, want 2 public hits; hits=%+v", len(browse.Results), browse.Results)
	}

	// 3. Direct queries targeting the secret tokens or real session_key must return 0 hits.
	for _, q := range []string{"local_secret_pane_tok", "remote_secret_pane_tok", "legacy_secret_pane_tok"} {
		r := postSearch(sessionSearchRequest{Query: q, Limit: 10})
		assertNoSecretLeak("direct-"+q, r)
		if len(r.Results) != 0 {
			t.Fatalf("direct search %q leaked %d hits: %+v", q, len(r.Results), r.Results)
		}
	}
	directByKey := postSearch(sessionSearchRequest{Query: "local_secret_pane_tok", Session: sessionKey("", "claude", localSecretID), Limit: 10})
	if len(directByKey.Results) != 0 {
		t.Fatalf("direct local session_key search leaked restricted pane: %+v", directByKey.Results)
	}
	directRemoteByKey := postSearch(sessionSearchRequest{Query: "remote_secret_pane_tok", Session: sessionKey("node-pane", "claude", remoteSecretID), Limit: 10})
	if len(directRemoteByKey.Results) != 0 {
		t.Fatalf("direct remote session_key search leaked restricted pane: %+v", directRemoteByKey.Results)
	}

	// 4. Verify local and node-side coverage counts & session hashes also exclude blocked panes.
	localResp, err := hubSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 20}, localSearchOptions{IncludeMeta: true})
	if err != nil {
		t.Fatal(err)
	}
	if localResp.Coverage.IndexedSessions != 1 || len(localResp.IndexedSessionHashes) != 1 || len(localResp.Sessions) != 1 {
		t.Fatalf("local coverage leaked restricted pane: indexed=%d hashes=%d sessions=%d", localResp.Coverage.IndexedSessions, len(localResp.IndexedSessionHashes), len(localResp.Sessions))
	}
	nodeResp, err := nodePaneSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 20}, localSearchOptions{
		IncludeMeta:  true,
		ExtraBlocked: map[string]bool{"pane:" + remotePaneID: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if nodeResp.Coverage.IndexedSessions != 1 || len(nodeResp.IndexedSessionHashes) != 1 || len(nodeResp.Sessions) != 1 {
		t.Fatalf("node coverage leaked restricted pane: indexed=%d hashes=%d sessions=%d", nodeResp.Coverage.IndexedSessions, len(nodeResp.IndexedSessionHashes), len(nodeResp.Sessions))
	}
}

func TestSessionSearchRestrictedPaneBackfillBlockedWithoutHistoryLeak(t *testing.T) {
	hubSrv, sp := newTestSessionSearchServer(t)
	t.Cleanup(func() { hubSrv.stopSessionSearchIndexer() })
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	now := time.Now()
	secretID := "dddd4444-1111-2222-3333-000000000001"
	publicID := "dddd4444-1111-2222-3333-000000000002"
	secretPaneID := "p-restricted-backfill"

	projDir := filepath.Join(hubSrv.home, ".claude", "projects", "-projects-backfill-priv")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, secretID+".jsonl"), []byte(fmt.Sprintf(
		`{"type":"user","cwd":"/projects/backfill-priv","timestamp":%q,"message":{"content":"受限窗格回填隐私 backfill_secret_leak_tok backfill_common_tok"}}`+"\n",
		now.Add(-1*time.Minute).UTC().Format(time.RFC3339),
	)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, publicID+".jsonl"), []byte(fmt.Sprintf(
		`{"type":"user","cwd":"/projects/backfill-priv","timestamp":%q,"message":{"content":"公开普通回填会话 backfill_public_ok_tok backfill_common_tok"}}`+"\n",
		now.Add(-2*time.Minute).UTC().Format(time.RFC3339),
	)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Register restricted worker FIRST (with PaneID only, Session still empty) BEFORE any indexing pass.
	sp.mu.Lock()
	sp.st.Workers["restricted-backfill"] = &Worker{
		Name:       "restricted-backfill",
		Kind:       "claude",
		PaneID:     secretPaneID,
		Session:    "",
		Restricted: true,
		Status:     "running",
	}
	sp.mu.Unlock()

	// Herdr reports the live pane with its real Claude session ID.
	hubSrv.herdr = newHerdr("", "hub-local", hubSrv.home)
	hubSrv.herdr.local.conn.dial = (&fakeHerdr{
		ws: map[string]string{"ws1": "main"},
		panes: map[string]*fakePane{
			secretPaneID: {ws: "ws1", name: "restricted-backfill", kind: "claude", cwd: "/projects/backfill-priv", session: secretID},
		},
	}).dial

	// Run indexing pass: disk backfill must NOT index secretID as source=history.
	hubSrv.runSessionSearchIndexPass(2*time.Second, false)

	resp, err := hubSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: "backfill_secret_leak_tok", Limit: 10}, localSearchOptions{IncludeMeta: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("restricted pane leaked into history backfill search: %+v", resp.Results)
	}
	browse, err := hubSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 20}, localSearchOptions{IncludeMeta: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(browse.Results) != 1 || browse.Results[0].Session != publicID {
		t.Fatalf("browse results = %+v, want only public session %s", browse.Results, publicID)
	}
	if browse.Coverage.IndexedSessions != 1 || len(browse.Sessions) != 1 {
		t.Fatalf("browse coverage leaked restricted pane: indexed=%d sessions=%+v", browse.Coverage.IndexedSessions, browse.Sessions)
	}
}
