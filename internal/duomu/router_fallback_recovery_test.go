package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/web"
)

func TestColdRouterRecoveryFlagWrittenWithFirstIntent(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	if err := sp.loadRouterFallback(); err != nil {
		t.Fatal(err)
	}
	// Once an intent exists, an additional transaction cannot repair it.
	if _, err := sp.db.Exec(
		`CREATE TRIGGER require_first_recovery_write BEFORE UPDATE ON kv
		WHEN OLD.k = 'router_fallback' AND json_type(OLD.v, '$.intent') IS NOT NULL
		BEGIN SELECT RAISE(ABORT, 'intent already written'); END`); err != nil {
		t.Fatal(err)
	}
	if err := sp.planRouterPrimaryRecoveryLocked(sp.st.Settings, "", ""); err != nil {
		t.Fatalf("first recovery commit: %v", err)
	}
	if err := sp.loadRouterFallback(); err != nil {
		t.Fatal(err)
	}
	if it := sp.routerFallback.Intent; it == nil || !it.Recovery {
		t.Fatalf("first intent persisted without Recovery: %+v", it)
	}
}

func TestColdRouterRecoveryAliasReplacementRetainsFlag(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	attachFakeRemoteMachine(t, sp, "target", t.TempDir(), "", newFakeHerdr(t), t.TempDir())
	sp.st.Settings.RouterAlias = "missing"
	sp.st.Settings.RouterMachine = "target"
	sp.st.Settings.RouterFailover.Enabled = true
	sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "alternate", Enabled: true, Kind: "claude"}}
	if err := sp.planRouterPrimaryRecoveryLocked(sp.st.Settings, "", ""); err != nil {
		t.Fatal(err)
	}
	// The node responds with a fresh but empty alias list.
	sp.s.herdr.remote["target"].client = rewriteHTTPClient(aliasServer(t).URL, nil)
	gen := sp.routerFallback.Intent.Gen
	if err := coldRouterPass(t, sp); !errors.Is(err, errAliasMissing) {
		t.Fatalf("cold pass returned %v, want a missing alias", err)
	}
	if err := sp.loadRouterFallback(); err != nil {
		t.Fatal(err)
	}
	it := sp.routerFallback.Intent
	if it == nil || it.Gen <= gen || it.Target.SlotID != "alternate" || !it.Recovery {
		t.Fatalf("replacement intent did not retain Recovery: %+v", it)
	}
}

func aliasServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/aliases" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, aliasReport{})
	}))
	t.Cleanup(server.Close)
	return server
}

func TestColdRouterRecoveryDisconnectAfterCreateAllowsManualReplacement(t *testing.T) {
	isolateHistory(t)
	const machine = "target"
	for _, action := range []string{"restart", "switch", "settings"} {
		t.Run(action, func(t *testing.T) {
			f, target := newFakeHerdr(t), newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.s.web, sp.s.token = web.FS, "test-token"
			nodeDir := t.TempDir()
			attachFakeRemoteMachine(t, sp, machine, t.TempDir(), "", target, nodeDir)
			node := sp.s.herdr.remote[machine]
			sp.setRouterOn(machine, "")
			sp.st.Settings.RouterMachine = machine
			if err := sp.planRouterPrimaryRecoveryLocked(sp.st.Settings, "", ""); err != nil {
				t.Fatal(err)
			}
			if action == "switch" {
				target.onCreate = func(p *fakePane) {
					bareColdPane(p)
					sp.s.herdr.detach(machine, node)
				}
			} else {
				target.onStart = func() { sp.s.herdr.detach(machine, node) }
			}
			if err := coldRouterPass(t, sp); err == nil {
				t.Fatal("lost node published the just-created Router")
			}
			old := *sp.routerFallback.Intent
			oldTail := *sp.routerFallback.PendingTail
			if old.NewPane == "" || old.NewWorkspace == "" {
				t.Fatalf("failure lost workspace anchors: %+v", old)
			}
			if err := sp.loadRouterFallback(); err != nil {
				t.Fatal(err)
			}
			if loaded := sp.routerFallback.Intent; loaded == nil || loaded.NewPane != old.NewPane || loaded.NewWorkspace != old.NewWorkspace {
				t.Fatalf("workspace anchors not persisted: %+v", loaded)
			}
			if sp.routerFallback.Phase != "" {
				t.Errorf("interrupted recovery retained phase %q", sp.routerFallback.Phase)
			}
			// The persisted intent must still fence automatic retry after a hub restart.
			sp.routerStartupCancelled = false
			var sibling string
			if action == "settings" {
				workspace, _ := split(old.NewWorkspace)
				sibling = workspace + ":p2"
				target.mu.Lock()
				target.panes[sibling] = &fakePane{ws: workspace, cwd: t.TempDir()}
				target.mu.Unlock()
			}
			routes := http.NewServeMux()
			sp.s.superRoutes(routes)
			post := func(path, body string) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(http.MethodPost, "/api/super/"+path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+sp.s.token)
				rec := httptest.NewRecorder()
				routes.ServeHTTP(rec, req)
				return rec
			}
			reconnect := func() {
				target.mu.Lock()
				target.onStart, target.onCreate = nil, nil
				target.mu.Unlock()
				attachFakeRemoteMachine(t, sp, machine, node.Home, "", target, nodeDir)
			}
			var rec *httptest.ResponseRecorder
			switch action {
			case "restart":
				rec = post("router/restart", "")
				if rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("offline restart = %d (%s), want 503", rec.Code, rec.Body)
				}
				reconnect()
				sp.tickRouterFallback(t.Context())
				waitRouterLaunch(t, sp)
				if cur := sp.routerFallback.Intent; cur == nil || cur.Gen != old.Gen || cur.State != old.State {
					t.Fatalf("old generation resumed without a manual choice: %+v", cur)
				}
				rec = post("router/restart", "")
			case "switch":
				rec = post("router/switch-agent", `{"kind":"claude","machine":"","model":"replacement","confirm":true}`)
			case "settings":
				settings := cloneSettings(sp.st.Settings)
				settings.RouterMachine, settings.RouterModel = "", "replacement"
				payload, err := json.Marshal(map[string]Settings{"settings": settings})
				if err != nil {
					t.Fatal(err)
				}
				rec = post("settings", string(payload))
			}
			wantStatus := http.StatusOK
			if action != "settings" {
				wantStatus = http.StatusAccepted
			}
			if rec.Code != wantStatus {
				t.Fatalf("%s = %d (%s), want %d", action, rec.Code, rec.Body, wantStatus)
			}
			newIntent, tail := *sp.routerFallback.Intent, *sp.routerFallback.PendingTail
			if newIntent.Gen <= old.Gen || !newIntent.Recovery || tail.Gen != newIntent.Gen ||
				!tail.CreatedAt.Equal(oldTail.CreatedAt) || tail.CutoffEntryN != oldTail.CutoffEntryN {
				t.Fatalf("manual choice failed to transfer pending tail: intent=%+v tail=%+v", newIntent, tail)
			}
			if action != "restart" {
				reconnect()
			}
			if err := sp.reconcileColdSwitchPass(t.Context(), sp.routerFallback.HubInstanceID, old); err == nil {
				t.Fatal("superseded generation passed reconciliation")
			}
			if err := coldRouterPass(t, sp); err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			waitRouterLaunch(t, sp)
			cur := sp.routerFallback.Intent
			if cur == nil || cur.Gen != newIntent.Gen || cur.State != coldSwitchAwaitingReceipt || cur.NewPane == old.NewPane {
				t.Fatalf("wrong active generation after reconnect: %+v", cur)
			}
			wantStarts := map[string]int{"restart": 2, "switch": 0, "settings": 1}[action]
			if starts := target.count("agent.start"); starts != wantStarts {
				t.Fatalf("agent.start count = %d, want %d", starts, wantStarts)
			}
			if sibling != "" {
				if target.panes[sibling] == nil || target.count("pane.close") != 1 || target.count("workspace.close") != 0 {
					t.Fatal("cleanup did not preserve the sibling pane")
				}
			} else if target.count("workspace.close") != 1 {
				t.Fatal("cleanup did not close the abandoned workspace")
			}
			if len(sp.routerFallback.RetiredRecoveryPanes) != 0 {
				t.Fatalf("cleanup retained completed anchors: %+v", sp.routerFallback.RetiredRecoveryPanes)
			}
		})
	}
}

func TestColdRouterRecoveryResumesCancelledStartupOnSpare(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.RouterFailover.Enabled = true
	sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "claude", Model: "backup-model"}}
	sp.routerFallback.Phase = fallbackRotated
	sp.routerFallback.Primary = primaryRouterTarget(sp.st.Settings)
	sp.routerStartupCancelled = true
	sp.routerCancelledPane = "wOld:p1"
	if err := sp.recoverRouterTargetLocked("backup", nil); err != nil {
		t.Fatal(err)
	}
	if sp.routerStartupCancelled || sp.routerCancelledPane != "" {
		t.Error("selecting a backup did not resume startup")
	}
	if err := sp.loadRouterFallback(); err != nil {
		t.Fatal(err)
	}
	if it := sp.routerFallback.Intent; it == nil || !it.Recovery || it.TargetSlotID != "backup" {
		t.Errorf("backup recovery intent was not persisted: %+v", it)
	}
	sp.tickRouterFallback(t.Context())
	waitRouterLaunch(t, sp)
	if it := sp.routerFallback.Intent; it == nil || it.State != coldSwitchAwaitingReceipt {
		t.Errorf("backup recovery did not publish: %+v", it)
	}
}

func TestColdRouterRecoveryLaunchFailureReleasesManualOperation(t *testing.T) {
	for _, created := range []bool{false, true} {
		name := "before creation with old pane recorded"
		if created {
			name = "after creation with a non-retryable error"
		}
		t.Run(name, func(t *testing.T) {
			sp, f, _ := coldRouterTest(t, coldSwitchPlanned)
			it := sp.routerFallback.Intent
			it.Recovery, it.OldPane = true, "old:p1"
			failure := &HerdrError{Code: "agent_cli_missing", Message: "launch configuration rejected"}
			if created {
				f.startError = failure
			} else {
				f.createError = failure
			}
			tail := *sp.routerFallback.PendingTail
			if err := coldRouterPass(t, sp); err == nil || !strings.Contains(err.Error(), failure.Message) {
				t.Fatalf("cold pass = %v, want launch failure", err)
			}
			failed := sp.routerFallback.Intent
			if err := sp.loadRouterFallback(); err != nil {
				t.Fatal(err)
			}
			rt := sp.routerFallback
			if !sp.routerStartupCancelled || rt.Phase != "" || rt.PendingTail == nil || rt.PendingTail.Gen != tail.Gen || rt.PendingTail.CutoffEntryN != tail.CutoffEntryN || !rt.PendingTail.CreatedAt.Equal(tail.CreatedAt) {
				t.Fatalf("recovery did not settle with its tail preserved: %+v", rt)
			}
			if !created {
				if rt.Intent != nil {
					t.Fatalf("unlaunched intent still blocks manual operation: %+v", rt.Intent)
				}
				return
			}
			if it := rt.Intent; it == nil || it.State != coldSwitchInterrupted || failed == nil || it.NewPane == "" || it.NewWorkspace == "" || it.NewPane != failed.NewPane || it.NewWorkspace != failed.NewWorkspace {
				t.Fatalf("created workspace anchors were not preserved: %+v", it)
			}
			if !sp.routerRecoveryRetryableLocked() {
				t.Fatal("manual replacement remains blocked")
			}
		})
	}
}
