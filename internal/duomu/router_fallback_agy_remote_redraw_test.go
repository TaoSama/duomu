package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRouterAgyQuotaRemoteRedrawSurvivesUncertainSubmission(t *testing.T) {
	for _, fault := range []struct {
		name string
		fail func(http.ResponseWriter)
	}{
		{"500", func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }},
		{"disconnect", func(http.ResponseWriter) { panic(http.ErrAbortHandler) }},
	} {
		t.Run(fault.name, func(t *testing.T) {
			var decides atomic.Int32
			f, sp, local, pane := newRemoteAgyQuotaPane(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/decide") && decides.Add(1) == 2 {
						fault.fail(w)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			sigA := remoteAgyQuotaSig(t, agyScreenshotTruncatedQuotaDialog)
			sigB := remoteAgyQuotaSig(t, agyFullQuotaDialogOpus)
			if sigA == sigB {
				t.Fatal("expected distinct quota dialog signatures")
			}
			if got := decideRemoteAgyQuota(t, sp, pane, sigA); got != http.StatusOK {
				t.Fatalf("first manual decision: HTTP %d, want 200", got)
			}
			g := &sp.s.dialogs
			g.mu.Lock()
			aUntil := g.panes[pane].redraw[sigA]
			g.mu.Unlock()
			if got := decideRemoteAgyQuota(t, sp, pane, sigB); got != http.StatusBadGateway {
				t.Fatalf("second manual decision: HTTP %d, want 502", got)
			}
			router := liveAgent{Pane: pane, Kind: "agy", Status: "blocked"}
			handled := sp.checkRouterQuotaDialog(t.Context(), router)
			state := persistedRemoteAgyQuotaFallback(t, sp)
			f.mu.Lock()
			keys := slices.Clone(f.panes[local].sentKeys)
			f.mu.Unlock()
			writes := f.count("pane.send_keys")
			if handled || state.Intent != nil || writes != 1 || !slices.Equal(keys, []string{"up", "up", "enter"}) {
				t.Fatalf("A still visible after B failed: handled=%v intent=%+v send_keys=%d keys=%v", handled, state.Intent, writes, keys)
			}
			g.mu.Lock()
			d := g.panes[pane]
			gotA, gotB := d.redraw[sigA], d.redraw[sigB]
			g.mu.Unlock()
			if d.busy || !gotA.Equal(aUntil) || !gotB.After(aUntil) {
				t.Fatalf("expected independent redraw windows, got busy=%v A=%v B=%v (original A=%v)", d.busy, gotA, gotB, aUntil)
			}
			if got := decideRemoteAgyQuota(t, sp, pane, sigA); got != http.StatusConflict {
				t.Fatalf("duplicate A: HTTP %d, want 409", got)
			}
			if got := decideRemoteAgyQuota(t, sp, pane, sigB); got != http.StatusConflict {
				t.Fatalf("duplicate B: HTTP %d, want 409", got)
			}
			if got := decides.Load(); got != 2 {
				t.Fatalf("forwarded %d node requests, want 2", got)
			}

			g.mu.Lock()
			d.redraw[sigA] = time.Now().Add(-time.Second)
			g.mu.Unlock()
			handled = sp.checkRouterQuotaDialog(t.Context(), router)
			state = persistedRemoteAgyQuotaFallback(t, sp)
			if !handled || state.Intent == nil || state.Intent.State != coldSwitchPlanned || f.count("pane.send_keys") != 2 {
				t.Fatalf("expected planned intent and one Esc after A expired: handled=%v intent=%+v send_keys=%d", handled, state.Intent, f.count("pane.send_keys"))
			}
			g.mu.Lock()
			bUntil := g.panes[pane].redraw[sigB]
			g.mu.Unlock()
			if !bUntil.Equal(gotB) {
				t.Fatalf("A's expiry and Esc changed B's redraw window: got %v, want %v", bUntil, gotB)
			}
		})
	}
}

func newRemoteAgyQuotaPane(t *testing.T, wrap func(http.Handler) http.Handler) (*fakeHerdr, *Super, string, string) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.RouterKind = "antigravity"
	sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
	sp.st.Settings.RouterFailover.Enabled = true
	sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{
		{ID: "backup", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle},
	}
	local := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
	f.mu.Lock()
	f.panes[local].status = "blocked"
	f.panes[local].screen = agyScreenshotTruncatedQuotaDialog
	f.mu.Unlock()
	node := &Server{herdr: sp.s.herdr, node: true}
	hub, machine := remoteNode(t, f, wrap(node.NodeRoutes()), true)
	sp.s.herdr = hub
	sp.st.Settings.RouterMachine = machine.ID
	return f, sp, local, join(local, machine.ID)
}

func remoteAgyQuotaSig(t *testing.T, screen string) string {
	t.Helper()
	dlg, ok := visibleApproval(screen)
	if !ok {
		t.Fatal("quota dialog fixture did not parse")
	}
	return askSig(dlg)
}

func decideRemoteAgyQuota(t *testing.T, sp *Super, pane, sig string) int {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"pane": pane, "sig": sig, "choice": "Continue with another available model (/model)",
	})
	must(t, err)
	w := httptest.NewRecorder()
	sp.s.superDecide(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/super/decide", strings.NewReader(string(body))))
	return w.Code
}

func persistedRemoteAgyQuotaFallback(t *testing.T, sp *Super) routerFallbackRuntime {
	t.Helper()
	var raw string
	err := sp.db.QueryRow("SELECT v FROM kv WHERE k=?", routerFallbackKey).Scan(&raw)
	var state routerFallbackRuntime
	if errors.Is(err, sql.ErrNoRows) {
		return state
	}
	must(t, err)
	must(t, json.Unmarshal([]byte(raw), &state))
	return state
}

func TestRouterAgyQuotaRemoteRedrawFaultMatrix(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		nodePicks bool
		protected bool
	}{
		{name: "bad request", status: http.StatusBadRequest},
		{name: "applying", status: http.StatusConflict, body: "{\"applying\":true}"},
		{name: "needs human", status: http.StatusConflict, body: "{\"needs_human\":true}"},
		{name: "choices", status: http.StatusConflict, body: "{\"choices\":[\"Other\"]}"},
		{name: "not asking", status: http.StatusConflict, body: "{}"},
		{name: "old node", status: http.StatusNotFound, protected: true},
		{name: "truncated conflict", status: http.StatusConflict, body: "{", protected: true},
		{name: "server error", status: http.StatusInternalServerError, nodePicks: true, protected: true},
		{name: "timeout", nodePicks: true, protected: true},
		{name: "cancel", nodePicks: true, protected: true},
		{name: "disconnect", nodePicks: true, protected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f, sp, local, pane := newRemoteAgyQuotaPane(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !strings.HasSuffix(r.URL.Path, "/decide") {
						next.ServeHTTP(w, r)
						return
					}
					if tc.nodePicks {
						recorded := httptest.NewRecorder()
						next.ServeHTTP(recorded, r)
						if recorded.Code != http.StatusOK {
							t.Errorf("node failed to pick: HTTP %d, body %s", recorded.Code, recorded.Body)
						}
					}
					switch tc.name {
					case "timeout":
						<-r.Context().Done()
					case "cancel":
						cancel()
						<-r.Context().Done()
					case "disconnect":
						panic(http.ErrAbortHandler)
					default:
						w.WriteHeader(tc.status)
						if _, err := w.Write([]byte(tc.body)); err != nil {
							t.Errorf("writing fault response: %v", err)
						}
					}
				})
			})
			sig := remoteAgyQuotaSig(t, agyScreenshotTruncatedQuotaDialog)
			if tc.name == "timeout" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, time.Second)
				defer stop()
			}
			picked, err := sp.answerPane(ctx, pane, byYou, dialogSelection{
				Sig: sig, Choice: "Continue with another available model (/model)",
			})
			if tc.status == http.StatusNotFound {
				must(t, err)
				if picked == "" {
					t.Fatal("expected legacy node fallback to pick a choice")
				}
			} else if err == nil {
				t.Fatal("expected an injected submission error")
			}
			if tc.name == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected deadline exceeded, got %v", err)
			}
			if tc.name == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("expected cancellation, got %v", err)
			}
			sp.mu.Lock()
			answering := sp.answering[pane]
			sp.mu.Unlock()
			if answering || sp.paneDialogBusy(pane) {
				t.Fatal("submission reservation leaked after the remote request returned")
			}

			wantKeys := []string{"esc"}
			if tc.nodePicks || tc.status == http.StatusNotFound {
				wantKeys = []string{"up", "up", "enter"}
			} else if tc.protected {
				wantKeys = nil
			}
			router := liveAgent{Pane: pane, Kind: "agy", Status: "blocked"}
			handled := sp.checkRouterQuotaDialog(t.Context(), router)
			state := persistedRemoteAgyQuotaFallback(t, sp)
			f.mu.Lock()
			keys := slices.Clone(f.panes[local].sentKeys)
			f.mu.Unlock()
			wantWrites := 1
			if len(wantKeys) == 0 {
				wantWrites = 0
			}
			if handled == tc.protected || (state.Intent != nil) == tc.protected ||
				(state.Intent != nil && state.Intent.State != coldSwitchPlanned) ||
				f.count("pane.send_keys") != wantWrites || !slices.Equal(keys, wantKeys) {
				t.Fatalf("handled=%v intent=%+v send_keys=%d keys=%v, want protected=%v send_keys=%d keys=%v",
					handled, state.Intent, f.count("pane.send_keys"), keys, tc.protected, wantWrites, wantKeys)
			}
		})
	}
}
