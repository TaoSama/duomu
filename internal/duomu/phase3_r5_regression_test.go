package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestR5RouterCallerWithoutUI(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "bound"
		if legacy {
			name = "legacy device"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			s := sp.s
			s.token = "fixture-master"
			s.auths = newAuth(sp.db, s.token)
			var machine, token string
			if legacy {
				code, _ := s.auths.newCode("machine")
				device, credential, err := s.auths.redeem(code, "machine", "fixture", "linux")
				if err != nil {
					t.Fatal(err)
				}
				machine, token = device.ID, credential
				sp.rsync.machine, sp.rsync.dir = machine, t.TempDir()
				s.herdr.local.conn.dial = newFakeHerdr(t).dial
				addOnlineRemoteMachine(s.herdr, machine, sp.rsync.dir, f.dial)
			}
			const workspace = "w123"
			localPane := f.add(workspace, "Router", routerName, "claude", sp.routerCwd(machine))
			f.panes[localPane].status = "working"
			sp.mu.Lock()
			launch := routerLaunch{Machine: machine}
			if legacy {
				sp.saveRouterLaunchLocked(launch)
			} else {
				id, credential, err := sp.issueRouterCallerTokenWithIDLocked(machine)
				if err == nil {
					err = sp.commitRouterCallerLaunchLocked(&launch, id, localPane, workspace)
				}
				if err != nil {
					sp.mu.Unlock()
					t.Fatal(err)
				}
				token = credential
			}
			sp.mu.Unlock()

			mux := http.NewServeMux()
			s.superRoutes(mux)
			call := func(pane string) int {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/super/triggers", nil)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set(watchPaneHeader, pane)
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, r)
				return w.Code
			}
			assertAllowed := func(stage string) {
				t.Helper()
				if status := call(localPane); status != http.StatusOK {
					t.Fatalf("%s: status %d", stage, status)
				}
			}
			assertAllowed("immediately after launch publication")
			expireCache := func() {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				if sp.lastRouterLive == nil {
					t.Fatal("missing live observation")
				}
				sp.lastRouterLive.at = time.Now().Add(-2 * routerLiveCacheTTL)
			}
			expireCache()
			sp.tick(t.Context())
			sp.mu.Lock()
			_, live := sp.cachedRouterLiveLocked(time.Now())
			sp.mu.Unlock()
			if !live {
				t.Fatal("scheduler tick did not refresh the expired observation")
			}
			before := f.count("agent.list")
			assertAllowed("after tick without UI")
			if f.count("agent.list") != before {
				t.Fatal("authenticated request polled despite the tick observation")
			}
			expireCache()
			assertAllowed("after cache expiry without another tick")
			if legacy && call("w987:p1") != http.StatusForbidden {
				t.Fatal("device accessed the API from a different pane")
			}

			db, err := openDB(filepath.Join(sp.dir, "herd.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			restarted := &Super{s: s, db: db, dir: sp.dir, st: sp.st}
			restarted.rsync.machine, restarted.rsync.dir = sp.rsync.machine, sp.rsync.dir
			restarted.loadRouterCallerTokensLocked()
			s.setSuper(restarted)
			before = f.count("agent.list")
			var requests sync.WaitGroup
			for range 12 {
				requests.Go(func() {
					if status := call(localPane); status != http.StatusOK {
						t.Errorf("immediately after hub restart: status %d", status)
					}
				})
			}
			requests.Wait()
			if got := f.count("agent.list") - before; got != 1 {
				t.Fatalf("concurrent cold requests used %d live probes, want 1", got)
			}
		})
	}
}

func TestR5RouterFallbackCredentialSurvivesPublicationFailure(t *testing.T) {
	for _, abort := range []bool{false, true} {
		name := "retry from tick"
		if abort {
			name = "abort"
		}
		t.Run(name, func(t *testing.T) {
			sp, f, _ := coldRouterTest(t, coldSwitchLaunching)
			f.onStart = func() { f.paneGetError = &HerdrError{Code: "machine_offline"} }
			if err := coldRouterPass(t, sp); err == nil {
				t.Fatal("cold publication succeeded despite the failed pane read")
			}
			intent := *sp.routerFallback.Intent
			if intent.NewCallerID == "" || intent.NewPane == "" || intent.NewWorkspace == "" {
				t.Fatalf("missing cold launch anchors: %+v", intent)
			}
			var saved string
			if err := sp.db.QueryRow("SELECT v FROM kv WHERE k=?", routerFallbackKey).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			var runtime routerFallbackRuntime
			if err := json.Unmarshal([]byte(saved), &runtime); err != nil || runtime.Intent == nil || runtime.Intent.NewCallerID != intent.NewCallerID {
				t.Fatalf("cold launch credential was not anchored on disk: %v", err)
			}
			f.mu.Lock()
			f.paneGetError, f.onStart = nil, nil
			credential := f.createEnv[callerTokenEnv]
			f.mu.Unlock()
			if abort {
				sp.mu.Lock()
				err := sp.commitRouterFallbackLocked(sp.routerFallback.cleared())
				sp.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				sp.loadRouterCallerTokensLocked()
				for _, rec := range sp.routerCallerTokens {
					if rec.ID == intent.NewCallerID {
						t.Fatal("aborted launch retained its reserved credential")
					}
				}
				return
			}
			sp.tick(t.Context())
			waitRouterLaunch(t, sp)
			if f.count("workspace.create") != 1 || sp.routerLaunchLocked().CallerID != intent.NewCallerID {
				t.Fatalf("retry did not publish the anchored Router: %+v", sp.routerFallback.Intent)
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/super/triggers", nil)
			r.Header.Set("Authorization", "Bearer "+credential)
			if status := sp.s.authorizeRequest(r); status != 0 {
				t.Fatalf("published credential rejected: %d", status)
			}
			sp.mu.Lock()
			err := sp.commitRouterFallbackLocked(sp.routerFallback.cleared())
			sp.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if status := sp.s.authorizeRequest(r); status != 0 {
				t.Fatalf("clearing the published intent revoked the active credential: %d", status)
			}
		})
	}
}
