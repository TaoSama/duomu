package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestCodexThreadHeaderCLIFallbackAndPrecedence(t *testing.T) {
	const threadID = "01a2a214-2733-7222-99bf-f5018fc9d5b7"
	var gotPane, gotThread, gotLegacyThread string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPane = getDualHeader(r.Header, watchPaneHeader)
		gotThread = r.Header.Get(codexThreadHeader)
		gotLegacyThread = r.Header.Get("X-Collie-Codex-Thread")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	t.Setenv("COLLIE_HOME", "")
	if err := os.WriteFile(filepath.Join(home, "token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "addr"), []byte(srv.URL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("missing HERDR_PANE_ID sends CODEX_THREAD_ID header", func(t *testing.T) {
		gotPane, gotThread, gotLegacyThread = "", "", ""
		t.Setenv("HERDR_PANE_ID", "")
		t.Setenv("CODEX_THREAD_ID", threadID)
		if _, err := cliCall(http.MethodGet, "/api/super/list", nil); err != nil {
			t.Fatal(err)
		}
		if gotPane != "" {
			t.Fatalf("expected empty pane header, got %q", gotPane)
		}
		if gotThread != threadID || gotLegacyThread != threadID {
			t.Fatalf("codex thread headers = (%q, %q), want %q", gotThread, gotLegacyThread, threadID)
		}
	})

	t.Run("explicit HERDR_PANE_ID takes precedence over CODEX_THREAD_ID", func(t *testing.T) {
		gotPane, gotThread, gotLegacyThread = "", "", ""
		t.Setenv("HERDR_PANE_ID", "w1:p1")
		t.Setenv("CODEX_THREAD_ID", threadID)
		if _, err := cliCall(http.MethodGet, "/api/super/list", nil); err != nil {
			t.Fatal(err)
		}
		if gotPane != "w1:p1" {
			t.Fatalf("pane header = %q, want w1:p1", gotPane)
		}
		if gotThread != "" || gotLegacyThread != "" {
			t.Fatalf("unexpected codex thread header when HERDR_PANE_ID is set: (%q, %q)", gotThread, gotLegacyThread)
		}
	})

	t.Run("invalid CODEX_THREAD_ID is not forwarded", func(t *testing.T) {
		gotPane, gotThread, gotLegacyThread = "", "", ""
		t.Setenv("HERDR_PANE_ID", "")
		t.Setenv("CODEX_THREAD_ID", "not-a-valid-thread-id")
		if _, err := cliCall(http.MethodGet, "/api/super/list", nil); err != nil {
			t.Fatal(err)
		}
		if gotThread != "" || gotLegacyThread != "" {
			t.Fatalf("unexpected invalid codex thread header: (%q, %q)", gotThread, gotLegacyThread)
		}
	})
}

func TestCodexThreadCallerResolutionAndSecurityBoundaries(t *testing.T) {
	sp, h, f := newExtActionCLITest(t)
	s := sp.s
	now := time.Now()

	// Enable usage extension for ext write checks.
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

	// Pair two remote machines: node-a and node-b.
	pairMachine := func(name string) (*Device, string, *fakeHerdr) {
		t.Helper()
		code, _ := s.auths.newCode("machine")
		dev, tok, err := s.auths.redeem(code, "machine", name, "linux")
		if err != nil {
			t.Fatal(err)
		}
		remote := newFakeHerdr(t)
		s.herdr.attach(&Machine{
			ID: dev.ID, Name: name, Online: true,
			conn: &herdrConn{dial: remote.dial},
			snap: &listSnap{},
		})
		return dev, tok, remote
	}
	devA, tokA, herdrA := pairMachine("node-a")
	devB, tokB, herdrB := pairMachine("node-b")
	_ = tokB

	// Configure Feishu conversation (group with owner & restricted member requests).
	conv := InboxConv{ID: "larkx:group1", Ext: larkxID, On: true, Anyone: true}
	h.store.mu.Lock()
	h.store.convs[conv.ID] = &conv
	h.store.mu.Unlock()

	const (
		sessMainWorker       = "01a2a214-0001-7000-8000-000000000001"
		sessOwnerFeishu      = "01a2a214-0002-7000-8000-000000000002"
		sessRestrictedFeishu = "01a2a214-0003-7000-8000-000000000003"
		sessHardRestricted   = "01a2a214-0004-7000-8000-000000000004"
		sessEndedRestricted  = "01a2a214-0005-7000-8000-000000000005"
		sessEndedInternal    = "01a2a214-0016-7000-8000-000000000016"
		sessRouterNodeA      = "01a2a214-0006-7000-8000-000000000006"
		sessOtherMachine     = "01a2a214-0007-7000-8000-000000000007"
		sessHubRestricted    = "01a2a214-0008-7000-8000-000000000008"
		sessUnknown          = "01a2a214-0009-7000-8000-000000000009"
		sessNonCodex         = "01a2a214-0010-7000-8000-000000000010"
		sessStaleWorker      = "01a2a214-0011-7000-8000-000000000011"
		sessLiveNewer        = "01a2a214-0012-7000-8000-000000000012"
		sessDuplicate        = "01a2a214-0013-7000-8000-000000000013"
		sessHerdrOnly        = "01a2a214-0014-7000-8000-000000000014"
	)

	// Place Router on node-a as a live Codex agent.
	sp.rsync.machine, sp.rsync.dir = devA.ID, t.TempDir()
	sp.setRouterOn(devA.ID, "")
	routerLocalPane := herdrA.add("router", "Router", sp.routerAgent(), "codex", sp.routerCwd(devA.ID))
	herdrA.mu.Lock()
	herdrA.panes[routerLocalPane].session = sessRouterNodeA
	herdrA.mu.Unlock()
	routerFullPane := join(routerLocalPane, devA.ID)

	// Add live Codex worker panes on node-a and node-b.
	pMain := join(herdrA.add("w-main", "w-main", "codex-main", "codex", "/tmp"), devA.ID)
	pOwner := join(herdrA.add("w-owner", "w-owner", "larkx-owner", "codex", "/tmp"), devA.ID)
	pRestricted := join(herdrA.add("w-rest", "w-rest", "larkx-rest", "codex", "/tmp"), devA.ID)
	pHardRest := join(herdrA.add("w-hard", "w-hard", "hard-rest", "codex", "/tmp"), devA.ID)
	pEnded := join("ended:p1", devA.ID)
	pOther := join(herdrB.add("w-other", "w-other", "other-codex", "codex", "/tmp"), devB.ID)
	pHubRest := f.add("w-hub-rest", "w-hub-rest", "hub-rest", "codex", "/tmp")
	pNonCodex := join(herdrA.add("w-claude", "w-claude", "claude-w", "claude", "/tmp"), devA.ID)
	pStaleLocal := herdrA.add("w-stale", "w-stale", "stale-codex", "codex", "/tmp")
	herdrA.mu.Lock()
	herdrA.panes[pStaleLocal].session = sessLiveNewer
	herdrA.mu.Unlock()
	pStale := join(pStaleLocal, devA.ID)
	pDup1 := join(herdrA.add("w-dup1", "w-dup1", "dup-1", "codex", "/tmp"), devA.ID)
	pDup2 := join(herdrA.add("w-dup2", "w-dup2", "dup-2", "codex", "/tmp"), devA.ID)
	pHerdrOnlyLocal := herdrA.add("w-honly", "w-honly", "herdr-only", "codex", "/tmp")
	herdrA.mu.Lock()
	herdrA.panes[pHerdrOnlyLocal].session = sessHerdrOnly
	herdrA.mu.Unlock()
	pHerdrOnly := join(pHerdrOnlyLocal, devA.ID)

	ownerThread := conv.threadOf("owner-topic")
	restThread := conv.threadOf("rest-topic")
	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t-main", Thread: mainThread, Status: "delivered", At: now, Deliveries: map[string]deliveryAttempt{routerName: {Pane: routerFullPane}}},
		{ID: "t-owner", Source: larkSource, Thread: ownerThread, LarkRequest: &larkRequest{Actor: larkOwner}, Status: "delivered", At: now},
		{ID: "t-rest", Source: larkSource, Thread: restThread, LarkRequest: &larkRequest{Actor: larkMember}, Status: "delivered", At: now},
	}
	sp.routerTurn = &routerTurn{Pane: routerFullPane, StartedAt: now, Triggers: []string{"t-main"}}
	sp.st.Workers["codex-main"] = &Worker{Name: "codex-main", Kind: "codex", Machine: devA.ID, PaneID: pMain, Thread: mainThread, Session: sessMainWorker}
	sp.st.Workers["larkx-owner"] = &Worker{Name: "larkx-owner", Kind: "codex", Machine: devA.ID, PaneID: pOwner, Thread: ownerThread, Conv: conv.convKey("owner-topic"), ConvTrigger: "t-owner", Session: sessOwnerFeishu}
	sp.st.Workers["larkx-rest"] = &Worker{Name: "larkx-rest", Kind: "codex", Machine: devA.ID, PaneID: pRestricted, Thread: restThread, Conv: conv.convKey("rest-topic"), ConvTrigger: "t-rest", Session: sessRestrictedFeishu}
	sp.st.Workers["hard-rest"] = &Worker{Name: "hard-rest", Kind: "codex", Machine: devA.ID, PaneID: pHardRest, Thread: mainThread, Restricted: true, Session: sessHardRestricted}
	sp.st.Workers["ended-rest"] = &Worker{Name: "ended-rest", Kind: "codex", Machine: devA.ID, PaneID: pEnded, Thread: restThread, Conv: conv.convKey("rest-topic"), ConvTrigger: "t-rest", Session: sessEndedRestricted, Ended: true}
	sp.st.Workers["ended-main"] = &Worker{Name: "ended-main", Kind: "codex", Machine: devA.ID, PaneID: join("ended:p2", devA.ID), Thread: mainThread, Session: sessEndedInternal, Ended: true}
	sp.st.Workers["other-codex"] = &Worker{Name: "other-codex", Kind: "codex", Machine: devB.ID, PaneID: pOther, Thread: mainThread, Session: sessOtherMachine}
	sp.st.Workers["hub-rest"] = &Worker{Name: "hub-rest", Kind: "codex", Machine: "", PaneID: pHubRest, Thread: restThread, Conv: conv.convKey("rest-topic"), ConvTrigger: "t-rest", Restricted: true, Session: sessHubRestricted}
	sp.st.Workers["claude-w"] = &Worker{Name: "claude-w", Kind: "claude", Machine: devA.ID, PaneID: pNonCodex, Thread: mainThread, Session: sessNonCodex}
	sp.st.Workers["stale-codex"] = &Worker{Name: "stale-codex", Kind: "codex", Machine: devA.ID, PaneID: pStale, Thread: mainThread, Session: sessStaleWorker}
	sp.st.Workers["dup-1"] = &Worker{Name: "dup-1", Kind: "codex", Machine: devA.ID, PaneID: pDup1, Thread: mainThread, Session: sessDuplicate}
	sp.st.Workers["dup-2"] = &Worker{Name: "dup-2", Kind: "codex", Machine: devA.ID, PaneID: pDup2, Thread: mainThread, Session: sessDuplicate}
	sp.st.Workers["herdr-only"] = &Worker{Name: "herdr-only", Kind: "codex", Machine: devA.ID, PaneID: pHerdrOnly, Thread: mainThread, Session: ""}
	sp.st.Threads[ownerThread] = &Thread{ID: ownerThread, Subscribers: []string{"larkx-owner"}}
	sp.st.Threads[restThread] = &Thread{ID: restThread, Subscribers: []string{"larkx-rest"}}
	sp.mu.Unlock()

	makeReq := func(tok, codexThread string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/super/wb/ls", nil)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		if codexThread != "" {
			setDualHeader(r.Header, codexThreadHeader, codexThread)
		}
		return r
	}

	sensitiveMod := WBModule{Title: "Private", Share: wbShareRead, Sensitive: true}

	t.Run("main-chat Codex worker on node resolves cleanly via CODEX_THREAD_ID", func(t *testing.T) {
		r := makeReq(tokA, sessMainWorker)
		who, external, err := s.wbCaller(r, "")
		if err != nil || who != "codex-main" || external {
			t.Fatalf("wbCaller = (%q, %v, %v), want (codex-main, false, nil)", who, external, err)
		}
		if err := wbAllowed(sensitiveMod, false, external); err != nil {
			t.Fatalf("main-chat worker should read sensitive module: %v", err)
		}
		rec := httptest.NewRecorder()
		if !s.authorizeSuperSearch(rec, r) {
			t.Fatalf("main-chat worker search refused: %d %s", rec.Code, rec.Body)
		}
		if _, status := s.watchCaller(r); status != http.StatusForbidden {
			t.Fatalf("worker watchCaller status = %d, want 403", status)
		}
		if s.kbCallerExternal(r) {
			t.Fatal("main-chat Codex worker should be internal for KB")
		}
	})

	t.Run("fresh Codex worker with empty w.Session resolves from live herdr session", func(t *testing.T) {
		r := makeReq(tokA, sessHerdrOnly)
		who, external, err := s.wbCaller(r, "")
		if err != nil || who != "herdr-only" || external {
			t.Fatalf("wbCaller = (%q, %v, %v), want (herdr-only, false, nil)", who, external, err)
		}
	})

	t.Run("owner Feishu dedicated Codex worker resolves for wb non-sensitive and ext write, stays isolated from sensitive/search/watch", func(t *testing.T) {
		r := makeReq(tokA, sessOwnerFeishu)
		who, external, err := s.wbCaller(r, "")
		if err != nil || who != "larkx-owner" || !external {
			t.Fatalf("wbCaller = (%q, %v, %v), want (larkx-owner, true, nil)", who, external, err)
		}
		if err := wbAllowed(sensitiveMod, false, external); err == nil {
			t.Fatal("Feishu dedicated worker must not read sensitive workbench module")
		}
		// Extension write allowed for owner Feishu request.
		wWho, wExt := s.paneCaller(r, "", true)
		if wWho != "larkx-owner" || wExt {
			t.Fatalf("paneCaller(extWrite=true) = (%q, %v), want (larkx-owner, false)", wWho, wExt)
		}
		// Search and watch stay 403.
		rec := httptest.NewRecorder()
		if s.authorizeSuperSearch(rec, r) || rec.Code != http.StatusForbidden {
			t.Fatalf("Feishu worker search must be 403, got %d %s", rec.Code, rec.Body)
		}
		if _, status := s.watchCaller(r); status != http.StatusForbidden {
			t.Fatalf("Feishu worker watchCaller = %d, want 403", status)
		}
		if !s.kbCallerExternal(r) {
			t.Fatal("Feishu dedicated worker must be external for KB")
		}
	})

	t.Run("Codex Router on node resolves for wb, search, watch, extWrite, and promiseActionScope", func(t *testing.T) {
		r := makeReq(tokA, sessRouterNodeA)
		who, external, err := s.wbCaller(r, "")
		if err != nil || who != routerName || external {
			t.Fatalf("Router wbCaller = (%q, %v, %v), want (%s, false, nil)", who, external, err, routerName)
		}
		rec := httptest.NewRecorder()
		if !s.authorizeSuperSearch(rec, r) {
			t.Fatalf("Router search refused: %d %s", rec.Code, rec.Body)
		}
		if owner, status := s.watchCaller(r); status != http.StatusOK || owner != routerName {
			t.Fatalf("Router watchCaller = (%q, %d), want (%s, 200)", owner, status, routerName)
		}
		if scope := s.promiseActionScope(r); !scope.Valid || scope.Pane != routerFullPane {
			t.Fatalf("Router promiseActionScope = %+v, want valid pane %s", scope, routerFullPane)
		}
		// Bookmarks remain 403 for all agents including Codex Router.
		brec := httptest.NewRecorder()
		if s.authorizeBookmarks(brec, r) || brec.Code != http.StatusForbidden {
			t.Fatalf("Router bookmarks must be 403, got %d", brec.Code)
		}
	})

	// Adversarial / security negative tests.
	for _, tc := range []struct {
		name           string
		tok            string
		thread         string
		wantWBRefused  bool
		wantExtWriteOK bool
	}{
		{name: "restricted Feishu third-party worker on node", tok: tokA, thread: sessRestrictedFeishu, wantWBRefused: false},
		{name: "hard-restricted worker on node", tok: tokA, thread: sessHardRestricted, wantWBRefused: false},
		{name: "restricted Feishu worker on Hub master token cannot bypass as hub/human", tok: s.token, thread: sessHubRestricted, wantWBRefused: false},
		{name: "ended restricted Codex worker on node", tok: tokA, thread: sessEndedRestricted, wantWBRefused: true},
		{name: "ended internal Codex worker on node cannot replay historical thread ID", tok: tokA, thread: sessEndedInternal, wantWBRefused: true},
		{name: "unknown/forged CODEX_THREAD_ID on node", tok: tokA, thread: sessUnknown, wantWBRefused: true},
		{name: "unknown/forged CODEX_THREAD_ID on Hub master token fails closed", tok: s.token, thread: sessUnknown, wantWBRefused: true},
		{name: "malformed CODEX_THREAD_ID on Hub master token fails closed", tok: s.token, thread: "../collie", wantWBRefused: true},
		{name: "cross-machine spoofing (nodeA uses nodeB worker thread)", tok: tokA, thread: sessOtherMachine, wantWBRefused: true},
		{name: "non-Codex worker session cannot be claimed via CODEX_THREAD_ID", tok: tokA, thread: sessNonCodex, wantWBRefused: true},
		{name: "stale w.Session rejected when live herdr reports different session", tok: tokA, thread: sessStaleWorker, wantWBRefused: true},
		{name: "ambiguous duplicate session across two live workers fails closed", tok: tokA, thread: sessDuplicate, wantWBRefused: true},
	} {
		t.Run("adversarial: "+tc.name, func(t *testing.T) {
			r := makeReq(tc.tok, tc.thread)
			// 1. Workbench: either wbCaller itself returns 403, or sensitive module is 403.
			who, external, err := s.wbCaller(r, "")
			if tc.wantWBRefused {
				if err == nil || who != "" {
					t.Fatalf("wbCaller should fail closed, got who=%q external=%v err=%v", who, external, err)
				}
			} else {
				if err != nil || !external {
					t.Fatalf("wbCaller = (%q, %v, %v), want external=true", who, external, err)
				}
			}
			if err := wbAllowed(sensitiveMod, false, external || err != nil); err == nil {
				t.Fatal("sensitive workbench module must be refused")
			}
			// 2. Extension write action must be refused (external=true).
			_, extWrite := s.paneCaller(r, "", true)
			if extWrite == tc.wantExtWriteOK {
				t.Fatalf("paneCaller(extWrite=true) external = %v, want %v", extWrite, !tc.wantExtWriteOK)
			}
			// 3. Super search must be 403.
			srec := httptest.NewRecorder()
			if s.authorizeSuperSearch(srec, r) || srec.Code != http.StatusForbidden {
				t.Fatalf("authorizeSuperSearch must return 403, got %d %s", srec.Code, srec.Body)
			}
			// 4. Watch API must be 403.
			if owner, status := s.watchCaller(r); status != http.StatusForbidden {
				t.Fatalf("watchCaller must return 403, got (%q, %d)", owner, status)
			}
			// 5. Thread delete must be 403.
			delReq := httptest.NewRequest(http.MethodPost, threadDeletePath, strings.NewReader(`{"ids":["ext:larkx:x"]}`))
			delReq.Header.Set("Authorization", "Bearer "+tc.tok)
			setDualHeader(delReq.Header, codexThreadHeader, tc.thread)
			drec := httptest.NewRecorder()
			s.superDeleteThreads(drec, delReq)
			if drec.Code != http.StatusForbidden {
				t.Fatalf("superDeleteThreads must return 403, got %d %s", drec.Code, drec.Body)
			}
			// 6. KB must force external=true.
			if !s.kbCallerExternal(r) {
				t.Fatal("kbCallerExternal must return true")
			}
			// 7. Bookmarks must return 403.
			brec := httptest.NewRecorder()
			if s.authorizeBookmarks(brec, r) || brec.Code != http.StatusForbidden {
				t.Fatalf("authorizeBookmarks must return 403, got %d", brec.Code)
			}
		})
	}

	t.Run("superReport resolves Codex worker without --worker or HERDR_PANE_ID", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{"text": "progress via codex thread"})
		req := httptest.NewRequest(http.MethodPost, "/api/super/report", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+tokA)
		setDualHeader(req.Header, codexThreadHeader, sessMainWorker)
		rec := httptest.NewRecorder()
		s.superReport(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("superReport status = %d: %s", rec.Code, rec.Body)
		}
		sp.mu.Lock()
		gotReport := sp.st.Workers["codex-main"].LastReport
		sp.mu.Unlock()
		if gotReport != "progress via codex thread" {
			t.Fatalf("LastReport = %q, want progress via codex thread", gotReport)
		}
	})

	t.Run("on-demand codexSessions fallback resolves worker when w.Session and herdr Session are empty", func(t *testing.T) {
		const remoteFallbackSess = "01a2a214-0015-7000-8000-000000000015"
		pRemoteLocal := herdrA.add("w-remote-cb", "w-remote-cb", "remote-cb-w", "codex", "/tmp")
		pRemoteFull := join(pRemoteLocal, devA.ID)
		sp.mu.Lock()
		sp.st.Workers["remote-cb-w"] = &Worker{Name: "remote-cb-w", Kind: "codex", Machine: devA.ID, PaneID: pRemoteFull, Thread: mainThread, Session: ""}
		sp.mu.Unlock()

		// Attach a mock node HTTP client for devA that answers /api/codex/sessions.
		nodeMux := http.NewServeMux()
		nodeMux.HandleFunc("GET "+nodeCodexSessionsPath, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]codexPaneBinding{
				pRemoteLocal: {Name: "remote-cb-w", Session: remoteFallbackSess},
			})
		})
		nodeSrv := httptest.NewServer(nodeMux)
		defer nodeSrv.Close()
		s.herdr.mu.Lock()
		s.herdr.remote[devA.ID].client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			u := *req.URL
			u.Scheme, u.Host = "http", strings.TrimPrefix(nodeSrv.URL, "http://")
			cloned := req.Clone(req.Context())
			cloned.URL, cloned.Host = &u, u.Host
			return http.DefaultTransport.RoundTrip(cloned)
		})}
		s.herdr.mu.Unlock()

		r := makeReq(tokA, remoteFallbackSess)
		who, external, err := s.wbCaller(r, "")
		if err != nil || who != "remote-cb-w" || external {
			t.Fatalf("remote codexSessions fallback wbCaller = (%q, %v, %v), want (remote-cb-w, false, nil)", who, external, err)
		}
		// Mismatched agent name from node must not hijack another worker.
		rBad := makeReq(tokA, sessUnknown)
		if who, _, err := s.wbCaller(rBad, ""); err == nil || who != "" {
			t.Fatalf("unmatched thread with remote codexSessions must still fail closed: who=%q err=%v", who, err)
		}
	})
}
