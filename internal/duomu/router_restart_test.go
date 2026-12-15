package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

func requestSettingsRestart(sp *Super) *httptest.ResponseRecorder {
	sp.s.web = web.FS
	sp.s.token = "test-token"
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/super/router/restart-with-handover", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+sp.s.token)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestSettingsRestartWithHandover(t *testing.T) {
	isolateHistory(t)
	for _, status := range []string{"idle", "working", "stopped"} {
		t.Run(status, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.RouterModel = "new-model"
			sp.st.Settings.RouterArgs = []string{"--permission-mode", "plan"}
			sp.st.Settings.AskPermissions = true
			var pane string
			if status != "stopped" {
				pane = f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
				f.panes[pane].status, f.panes[pane].sim = status, true
				f.panes[pane].log = filepath.Join(t.TempDir(), "old-session.jsonl")
				if err := os.WriteFile(f.panes[pane].log, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			w := requestSettingsRestart(sp)
			wantHandover := status != "stopped"
			wantWaiting := status == "working"
			if w.Code != http.StatusAccepted ||
				strings.Contains(w.Body.String(), `"handover":true`) != wantHandover ||
				strings.Contains(w.Body.String(), `"waiting":true`) != wantWaiting {
				t.Fatalf("restart: %d %s", w.Code, w.Body)
			}
			if status == "working" {
				if f.count("workspace.close") != 0 || sp.routerSwitch == nil {
					t.Fatalf("busy session should queue handover: %d %s", w.Code, w.Body)
				}
				sp.tick(t.Context())
				if sp.handover != nil || f.count("workspace.close") != 0 {
					t.Fatal("busy session should stay open until idle")
				}
				f.panes[pane].status = "idle"
				completeSettingsHandover(t, sp)
			} else if status == "idle" {
				if f.count("workspace.close") != 0 || sp.routerSwitch == nil {
					t.Fatal("restart should reserve handover before closing the old session")
				}
				if again := requestSettingsRestart(sp); again.Code != http.StatusAccepted {
					t.Fatalf("idempotent restart while queued: %d %s", again.Code, again.Body)
				}
				sp.tick(t.Context())
				if sp.handover == nil {
					t.Fatal("handover did not start")
				}
				if again := requestSettingsRestart(sp); again.Code != http.StatusConflict {
					t.Fatalf("duplicate restart during handover: %d %s", again.Code, again.Body)
				}
				sp.handover.at = time.Now().Add(-6 * time.Second)
				f.panes[pane].status = "idle"
				f.panes[pane].completionSeq++
				sp.tick(t.Context())
			}
			launchRouter(t, sp)
			if f.count("agent.start") != 1 || sp.routerRunLocked()[0] != "new-model" ||
				strings.Join(sp.st.Settings.RouterArgs, " ") != "--permission-mode plan" {
				t.Fatalf("saved launch options were not applied: %+v", sp.st.Settings)
			}
			if v := sp.s.superState(t.Context()).Router; !v.Alive || v.Pending {
				t.Fatalf("router after restart = %+v, want alive and up to date", v)
			}
		})
	}
}

func TestRouterPendingLaunchOptions(t *testing.T) {
	isolateHistory(t)
	for _, tc := range []struct {
		name string
		edit func(*Settings)
		want bool
	}{
		{"arguments", func(s *Settings) { s.RouterArgs = []string{"--example"} }, true},
		{"permissions", func(s *Settings) { s.AskPermissions = true }, true},
		{"worker settings", func(s *Settings) { s.WorkerCwd = "~/projects" }, false},
	} {
		for _, legacy := range []bool{false, true} {
			name := tc.name
			if legacy {
				name += " (legacy launch)"
			}
			t.Run(name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				initial := sp.st.Settings
				if legacy {
					f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
					sp.setRouterRun([2]string{initial.RouterModel, initial.RouterEffort})
				} else {
					launchRouter(t, sp)
				}
				save := func(settings Settings) {
					t.Helper()
					payload, err := json.Marshal(map[string]any{"settings": settings})
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(string(payload)))
					w := httptest.NewRecorder()
					sp.s.superSaveSettings(w, req)
					if w.Code != http.StatusOK {
						t.Fatalf("save status %d: %s", w.Code, w.Body)
					}
				}
				edited := initial
				tc.edit(&edited)
				save(edited)
				sp.mu.Lock()
				sp.routerLaunched = nil // Reload the launch record as a new hub would.
				sp.mu.Unlock()
				if got := sp.s.superState(t.Context()).Router; !got.Alive || got.Pending != tc.want {
					t.Fatalf("router after save = %+v, want alive and pending=%t", got, tc.want)
				}
				save(initial)
				if sp.s.superState(t.Context()).Router.Pending {
					t.Fatal("restoring the launched settings should clear pending")
				}
			})
		}
	}
}

func completeSettingsHandover(t *testing.T, sp *Super) {
	t.Helper()
	ctx := context.Background()
	list, answered, ok := sp.agentsListed(ctx)
	if !ok {
		t.Fatal("agent list failed")
	}
	live := sp.byName(list)
	sp.checkHandover(ctx, live, answered, false)
	if sp.handover == nil {
		t.Fatal("handover prompt was not accepted")
	}
	sp.handover.at = time.Now().Add(-6 * time.Second)
	a := live[routerName]
	a.CompletionSeq++
	live[routerName] = a
	sp.checkHandover(ctx, live, answered, false)
}

func TestSettingsRestartSyncsOldComputer(t *testing.T) {
	isolateHistory(t)
	for _, scenario := range []string{"idle", "stopped", "sync failed", "offline", "unresponsive", "recovered reply", "reconnected before handover"} {
		t.Run(scenario, func(t *testing.T) {
			remote, _, nodeDir := remoteRig(t)
			f, old := newFakeHerdr(t), newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			node := remote.s.herdr.remote["mac"]
			node.conn = &herdrConn{dial: old.dial}
			sp.s.herdr.attach(node)
			sp.setRouterOn("mac", "")
			if err := sp.syncRouter(context.Background()); err != nil {
				t.Fatal(err)
			}
			if scenario != "stopped" {
				pane := old.add("wOld", routerLabel, routerName, "claude", nodeDir)
				old.panes[pane].log, old.panes[pane].sim = filepath.Join(t.TempDir(), "old-session.jsonl"), true
				if err := os.WriteFile(old.panes[pane].log, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			const note = "memory/notes/handoff.md"
			offline := scenario == "offline" || scenario == "unresponsive"
			hubNote := filepath.Join(sp.routerDir(), note)
			if offline {
				if err := os.MkdirAll(filepath.Dir(hubNote), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(hubNote, []byte("last saved snapshot"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(nodeDir, note)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nodeDir, note), []byte("open task on old computer"), 0o600); err != nil {
				t.Fatal(err)
			}
			rt := node.client.Transport
			node.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/context":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				case "/api/router/files":
					if offline {
						t.Error("contacted the unavailable source for memory")
					}
					if old.count("workspace.close") != 0 || f.count("workspace.create") != 0 {
						t.Error("Router closed or launched before the old computer synced")
					}
					if scenario == "sync failed" {
						return nil, errors.New("test sync failure")
					}
				}
				return rt.RoundTrip(r)
			})
			var sourceLists atomic.Int32
			if scenario == "offline" || scenario == "reconnected before handover" {
				sp.s.herdr.detach("mac", node)
			} else if scenario == "unresponsive" || scenario == "recovered reply" {
				node.conn = &herdrConn{dial: func(context.Context) (net.Conn, error) {
					sourceLists.Add(1)
					return nil, errors.New("source herdr did not answer")
				}}
			}

			var w *httptest.ResponseRecorder
			if scenario == "unresponsive" {
				sp.unanswered["mac"] = time.Now().Add(-awayGrace)
				w = requestTestRouterSwitch(sp, "")
			} else {
				w = requestSettingsRestart(sp)
			}
			if w.Code != http.StatusAccepted || sp.routerSwitch == nil || old.count("workspace.close") != 0 {
				t.Fatalf("restart should wait for sync: %d %s", w.Code, w.Body)
			}
			if offline {
				if !strings.Contains(w.Body.String(), `"handover":false`) {
					t.Fatalf("offline source should skip handover: %s", w.Body)
				}
				sp.tick(t.Context())
			} else if scenario == "recovered reply" || scenario == "reconnected before handover" {
				if scenario == "recovered reply" {
					sp.tick(t.Context())
					if f.count("workspace.create") != 0 || sp.routerSwitch == nil || !strings.Contains(w.Body.String(), `"handover":true`) {
						t.Fatalf("a connected source should remain pending during a brief loss: %s", w.Body)
					}
				}
				node.conn = &herdrConn{dial: old.dial}
				node.Online = true
				sp.s.herdr.attach(node)
				completeSettingsHandover(t, sp)
			} else if scenario == "stopped" {
				sp.checkHandover(context.Background(), nil, map[string]bool{"mac": true}, false)
			} else {
				completeSettingsHandover(t, sp)
			}
			if scenario == "sync failed" {
				if old.count("workspace.close") != 0 || f.count("workspace.create") != 0 ||
					!strings.Contains(chatEvents(sp), "未重启 Collie。无法同步原会话的记忆") {
					t.Fatal("failed sync should leave the source running and explain the failure")
				}
				return
			}
			launchRouter(t, sp)
			if scenario == "unresponsive" && sourceLists.Load() != 2 {
				t.Fatalf("source probes = %d, want only the request and tick probes", sourceLists.Load())
			}
			wantNote := "open task on old computer"
			if offline {
				wantNote = "last saved snapshot"
				if !strings.Contains(chatEvents(sp), "原电脑离线或未响应，已跳过原电脑的记忆交接与同步") || old.count("pane.send_keys") != 0 {
					t.Fatalf("offline switch should explain the skipped handover: %s", chatEvents(sp))
				}
			}
			got, err := os.ReadFile(hubNote)
			if err != nil || string(got) != wantNote || f.count("agent.start") != 1 ||
				sp.routerOn() != "" || (old.count("workspace.close") == 1) != (scenario == "idle" || scenario == "recovered reply" || scenario == "reconnected before handover") {
				t.Fatalf("new Router started without old memory: note=%q err=%v", got, err)
			}
			if scenario == "offline" {
				sp.flush()
				saved, err := loadState(sp.db)
				if err != nil {
					t.Fatal(err)
				}
				sp.st = saved
				unrelated := old.add("wOther", routerLabel, routerName, "claude", t.TempDir())
				node.Online = true
				sp.s.herdr.attach(node)
				tr := sp.Ingest("chat", mainThread, "you", "after reconnect", "", routerName, "")
				sp.tick(t.Context())
				if old.count("workspace.close") != 1 || old.panes[unrelated] == nil ||
					tr.Status != "delivered" || sp.routerTurn == nil || machineOf(sp.routerTurn.Pane) != "" {
					t.Fatalf("old Router was not retired or message went to the wrong pane: closed=%d status=%s turn=%+v", old.count("workspace.close"), tr.Status, sp.routerTurn)
				}
			}
		})
	}
}
