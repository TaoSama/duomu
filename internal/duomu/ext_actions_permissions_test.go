package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
	"github.com/google/uuid"
)

// do executes an action from a test fixture without an HTTP caller.
func (h *extHost) do(ctx context.Context, id, name string, args map[string]any) (*actionOut, error) {
	return h.doAs(ctx, id, name, args, false)
}

func newExtActionCLITest(t *testing.T) (*Super, *extHost, *fakeHerdr) {
	t.Helper()
	dir := t.TempDir()
	f := newFakeHerdr(t)
	s := &Server{web: web.FS, token: "test-token", herdr: newHerdr("", "test", dir)}
	s.herdr.local.conn.dial = f.dial
	sp, h, home := newExtTestHubOn(t, s)
	s.auths = newAuth(sp.db, s.token)
	mux := http.NewServeMux()
	s.extRoutes(mux)
	httpd := httptest.NewServer(mux)
	t.Cleanup(httpd.Close)
	for name, content := range map[string]string{"token": s.token, "addr": httpd.URL} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return sp, h, f
}

func TestExtActionCallerPermissions(t *testing.T) {
	sp, h, f := newExtActionCLITest(t)
	router := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	const outsideThread = "ext:example:public"
	const worker, outside, subscribed = "worker:p1", "outside:p1", "subscribed:p1"
	const dispatched, request = "dispatched:p1", "t1"
	const endedOutside, endedSubscribed = "ended-outside:p1", "ended-subscribed:p1"
	sp.st.Workers["worker"] = &Worker{Name: "worker", PaneID: worker, Thread: mainThread}
	sp.st.Workers["outside"] = &Worker{Name: "outside", PaneID: outside, Thread: outsideThread}
	sp.st.Workers["subscribed"] = &Worker{Name: "subscribed", PaneID: subscribed, Thread: mainThread}
	sp.st.Workers["dispatched"] = &Worker{Name: "dispatched", PaneID: dispatched, Thread: mainThread, LarkRequestTrigger: request}
	sp.st.Workers["ended-outside"] = &Worker{Name: "ended-outside", PaneID: endedOutside, Thread: outsideThread, Ended: true}
	sp.st.Workers["ended-subscribed"] = &Worker{Name: "ended-subscribed", PaneID: endedSubscribed, Thread: mainThread, Ended: true}
	sp.st.Threads[outsideThread] = &Thread{ID: outsideThread, Subscribers: []string{"subscribed", "ended-subscribed"}}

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
	m := h.manifest(featureUsage)
	if m == nil {
		t.Fatal("missing usage manifest")
	}
	focus := m.action("set_header_focus")
	if focus == nil || focus.Readonly || focus.Destructive == nil || *focus.Destructive || focus.OpenWorld {
		t.Fatalf("set_header_focus must describe a local, non-destructive write: %+v", focus)
	}
	if set := h.setting(featureUsage); !set.Enabled || set.NoWrites {
		t.Fatalf("usage writes must be allowed by default: %+v", set)
	}
	t.Run("header status endpoint", func(t *testing.T) {
		body := map[string]any{"action": focus.Name, "args": map[string]any{"focus": "codex"}}
		if _, err := cliCall(http.MethodPost, "/api/ext/usage/do", body); err != nil {
			t.Fatal(err)
		}
		if got := h.store.kv(usageFocusKVKey); got != "codex" {
			t.Fatalf("saved focus = %q, want codex", got)
		}
	})
	base, _, err := cliTarget()
	if err != nil {
		t.Fatal(err)
	}
	code, _ := sp.s.auths.newCode("machine")
	device, token, err := sp.s.auths.redeem(code, "machine", "runner", "linux")
	if err != nil {
		t.Fatal(err)
	}
	node, err := json.Marshal(nodeConfig{Hub: base, ID: device.ID, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	const remoteOwner, remoteDispatched = "remote-owner:p1", "remote-dispatched:p1"
	sp.st.Workers["remote-owner"] = &Worker{Name: "remote-owner", PaneID: join(remoteOwner, device.ID), Thread: mainThread, Machine: device.ID, InstanceID: uuid.NewString()}
	sp.st.Workers["remote-dispatched"] = &Worker{Name: "remote-dispatched", PaneID: join(remoteDispatched, device.ID), Thread: mainThread, Machine: device.ID, InstanceID: uuid.NewString(), LarkRequestTrigger: request}

	remoteTokens := map[string]string{
		remoteOwner:      issueWorkerTokenForTest(t, sp, sp.st.Workers["remote-owner"]),
		remoteDispatched: issueWorkerTokenForTest(t, sp, sp.st.Workers["remote-dispatched"]),
	}

	now := time.Now()
	for _, tc := range []struct {
		name, pane, thread, request, wantError     string
		noWrites, machine, hideRouter, staleRouter bool
	}{
		{name: "main chat Router", pane: router, thread: mainThread},
		{name: "ordinary worker", pane: worker},
		{name: "local shell"},
		{name: "external worker", pane: outside, wantError: "外部会话"},
		{name: "subscribed worker", pane: subscribed, wantError: "外部会话"},
		{name: "Feishu-dispatched worker", pane: dispatched, wantError: "外部会话"},
		{name: "Router receiving a Feishu worker report", pane: router, thread: mainThread, request: request, wantError: "外部会话"},
		{name: "machine token without pane", machine: true, wantError: "forbidden"},
		{name: "remote ordinary worker", pane: remoteOwner, machine: true},
		{name: "remote Feishu-dispatched worker", pane: remoteDispatched, machine: true, wantError: "外部会话"},
		{name: "Router serving outside", pane: router, thread: outsideThread, wantError: "外部会话"},
		{name: "Router absent from live list", pane: router, thread: outsideThread, wantError: "外部会话", hideRouter: true},
		{name: "outside worker reuses old Router pane", pane: outside, staleRouter: true, wantError: "外部会话"},
		{name: "ended outside worker retains pane", pane: endedOutside, staleRouter: true, wantError: "外部会话"},
		{name: "ended subscribed worker retains pane", pane: endedSubscribed, wantError: "外部会话"},
		{name: "unknown pane", pane: "unknown:p1"},
		{name: "writes turned off", pane: router, thread: mainThread, noWrites: true, wantError: "turned off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", tc.pane)
			if tc.machine {
				t.Setenv("COLLIE_HOME", t.TempDir())
				if err := os.WriteFile(nodeConfigPath(), node, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if callerToken := remoteTokens[tc.pane]; callerToken != "" {
				t.Setenv("DUOMU_CALLER_TOKEN", callerToken)
				t.Setenv("DUOMU_HUB_URL", base)
			}
			sp.mu.Lock()
			sp.routerTurn = &routerTurn{Pane: router, StartedAt: now, Triggers: []string{"t3"}}
			if tc.staleRouter {
				sp.routerTurn.Pane, sp.routerTurn.Failed = tc.pane, true
			}
			sp.st.Triggers = []*Trigger{
				{ID: "t1", Thread: outsideThread, Status: "delivered", At: now.Add(-20 * time.Minute),
					Deliveries: map[string]deliveryAttempt{"outside": {Pane: outside}}},
				{ID: "t2", Thread: mainThread, LarkRequestTrigger: request, Status: "delivered", At: now.Add(-10 * time.Minute)},
				{ID: "t3", Thread: tc.thread, Status: "delivered", At: now, LarkRequestTrigger: tc.request,
					Deliveries: map[string]deliveryAttempt{routerName: {Pane: router}}},
			}
			sp.mu.Unlock()
			h.mu.Lock()
			delete(h.sets, featureUsage)
			if tc.noWrites {
				h.sets[featureUsage] = ExtSetting{ID: featureUsage, Enabled: true, NoWrites: true}
			}
			h.mu.Unlock()
			if err := h.store.writeKV(usageFocusKVKey, "auto"); err != nil {
				t.Fatal(err)
			}

			if tc.hideRouter {
				f.mu.Lock()
				f.hidden = 1
				f.mu.Unlock()
			}
			err := cliExt([]string{"do", featureUsage, "set_header_focus", "--arg", "focus=all"})
			wantFocus := "all"
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Errorf("error = %v, want %q", err, tc.wantError)
				}
				wantFocus = "auto"
			} else if err != nil {
				t.Fatal(err)
			}
			if got := h.store.kv(usageFocusKVKey); got != wantFocus {
				t.Errorf("saved focus = %q, want %q", got, wantFocus)
			}
			if tc.machine && tc.pane == "" {
				req := httptest.NewRequest(http.MethodGet, "/api/super/wb/read/shared", nil)
				req.Header.Set("Authorization", "Bearer "+token)
				if who, _, err := sp.s.wbCaller(req, ""); err == nil {
					t.Errorf("workbench accepted a machine token without pane as %q", who)
				}
			}
			if tc.staleRouter {
				req := httptest.NewRequest(http.MethodGet, "/api/super/wb/read/shared", nil)
				who, external, err := sp.s.wbCaller(req, tc.pane)
				if tc.pane == endedOutside {
					if err == nil {
						t.Fatalf("ended worker must be refused workbench reads, caller = %q", who)
					}
				} else {
					if err != nil || who != "outside" {
						t.Fatalf("workbench caller = %q, err = %v, want outside worker", who, err)
					}
					module := WBModule{Title: "Shared", Share: wbShareRead, Sensitive: true}
					if err := wbAllowed(module, false, external); err == nil {
						t.Fatal("outside worker must be refused sensitive workbench reads")
					}
				}
			}
		})
	}
}

func TestExtActionHintsThroughCLI(t *testing.T) {
	sp, h, _ := newExtActionCLITest(t)
	const manifest = `{
		"manifest_version":1,"id":"fakea","name":"Example","version":"1.0.0",
		"runtime":{"builtin":"fake"},
		"contributes":{"connector":{"id":"fakea","capabilities":["actions","status"],"actions":[
			{"name":"echo","description":"Read an example","readonly":true,"open_world":true,"params":{"text":{"type":"string"}}},
			{"name":"write","description":"Write an example","destructive":true,"open_world":true},
			{"name":"legacy","description":"Write without hints"},
			{"name":"local","description":"Set a preference","destructive":false,"open_world":false}
		]}}
	}`
	m, err := decodeExtManifest(strings.NewReader(manifest))
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	m.Configuration = h.cat[m.ID].Configuration
	h.cat[m.ID] = m
	h.mu.Unlock()
	startExt(t, h, m.ID)

	var out bytes.Buffer
	if err := cliExtList(&out); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"echo [reaches others] — Read an example",
		"write [writes, destructive, reaches others] — Write an example",
		"legacy [writes, possibly destructive] — Write without hints",
		"local [writes] — Set a preference",
	} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("missing %q in:\n%s", line, out.String())
		}
	}

	const pane = "outside:p1"
	sp.st.Workers["outside"] = &Worker{Name: "outside", PaneID: pane, Thread: "ext:example:public"}
	t.Setenv("HERDR_PANE_ID", pane)
	if err := cliExt([]string{"do", m.ID, "echo", "--arg", "text=hello"}); err != nil {
		t.Fatalf("external read with open_world=true: %v", err)
	}
	if err := cliExt([]string{"do", m.ID, "write"}); err == nil || !strings.Contains(err.Error(), "外部会话") {
		t.Fatalf("external write: %v", err)
	}
	t.Setenv("HERDR_PANE_ID", "unknown:p1")
	if err := cliExt([]string{"do", m.ID, "echo", "--arg", "text=hello"}); err != nil {
		t.Fatalf("unknown pane read: %v", err)
	}
	t.Setenv("HERDR_PANE_ID", "")
	if err := cliExt([]string{"do", m.ID, "write"}); err != nil {
		t.Fatalf("local write with destructive=true and open_world=true: %v", err)
	}
}
