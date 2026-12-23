package duomu

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServerBeginRestartNotifiesSSEAndClosesCleanly(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	s := sp.s
	s.sup = sp

	ts := httptest.NewServer(http.HandlerFunc(s.streamState))
	defer ts.Close()

	resp, err := ts.Client().Get(ts.URL + "/api/events?workers=summary")
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	seenSuper := make(chan struct{})
	allBody := make(chan string, 1)
	go func() {
		var buf strings.Builder
		sc := bufio.NewScanner(resp.Body)
		signaled := false
		for sc.Scan() {
			line := sc.Text()
			buf.WriteString(line)
			buf.WriteByte('\n')
			if !signaled && line == "event: super" {
				signaled = true
				close(seenSuper)
			}
		}
		allBody <- buf.String()
	}()

	select {
	case <-seenSuper:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial super SSE event")
	}

	s.beginRestart("upgrade")

	var body string
	select {
	case body = <-allBody:
	case <-time.After(3 * time.Second):
		t.Fatal("SSE stream did not close promptly after beginRestart")
	}

	if !strings.Contains(body, "retry: 1000\n") {
		t.Fatalf("expected retry hint before restarting event, got:\n%s", body)
	}
	if !strings.Contains(body, "event: restarting\n") {
		t.Fatalf("expected restarting SSE event, got:\n%s", body)
	}
	if !strings.Contains(body, `"reason":"upgrade"`) {
		t.Fatalf("expected upgrade reason in restarting event, got:\n%s", body)
	}
	if !strings.Contains(body, `"grace_ms":`) {
		t.Fatalf("expected grace_ms in restarting event, got:\n%s", body)
	}

	// A new SSE client connecting while restart is already underway also receives
	// the restarting event immediately and closes cleanly.
	resp2, err := ts.Client().Get(ts.URL + "/api/events?workers=summary")
	if err != nil {
		t.Fatalf("second GET /api/events: %v", err)
	}
	defer resp2.Body.Close()
	b2, err := io.ReadAll(resp2.Body)
	if err != nil {
		t.Fatalf("read second SSE body: %v", err)
	}
	if !strings.Contains(string(b2), "event: restarting\n") || !strings.Contains(string(b2), `"reason":"upgrade"`) {
		t.Fatalf("expected immediate restarting event on already-restarting server, got:\n%s", string(b2))
	}
}

func TestNodePlannedUpgradeSuppressesShortDisconnectLogs(t *testing.T) {
	base := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }
	addNodeWorker(sp, "node-up", "working", nil)

	sp.nodeConnected("node-up", "UpBox", 1, base.Add(-time.Minute))
	sp.markNodeUpgrading("node-up", base)

	// Node execs and tunnel drops 1s later, reconnects 12s later.
	cur = base.Add(time.Second)
	sp.nodeDisconnected("node-up", 1, cur)
	sp.maybeSurfaceOfflineAlerts(base.Add(10 * time.Second))
	if views := sp.nodeAlertViews(base.Add(10 * time.Second)); len(views) != 0 {
		t.Fatalf("planned upgrade disconnect must not surface alert view: %+v", views)
	}

	cur = base.Add(13 * time.Second)
	sp.nodeConnected("node-up", "UpBox", 2, cur)

	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 || kinds["node_reconnect"] != 0 {
		t.Fatalf("planned short upgrade should not emit node_offline/node_reconnect alert logs, got %v", kinds)
	}
	if views := sp.nodeAlertViews(cur); len(views) != 0 {
		t.Fatalf("reconnected node must have no alert view: %+v", views)
	}
}

func TestNodePlannedUpgradeFailureEscalatesToRealAlert(t *testing.T) {
	base := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }
	addNodeWorker(sp, "node-stuck", "working", nil)

	sp.nodeConnected("node-stuck", "StuckBox", 1, base.Add(-time.Minute))
	sp.markNodeUpgrading("node-stuck", base)

	disconnectAt := base.Add(time.Second)
	sp.nodeDisconnected("node-stuck", 1, disconnectAt)

	// Within upgrade grace: completely silent.
	sp.maybeSurfaceOfflineAlerts(disconnectAt.Add(30 * time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 {
		t.Fatalf("within upgrade grace must not log node_offline yet, got %v", kinds)
	}
	if views := sp.nodeAlertViews(disconnectAt.Add(30 * time.Second)); len(views) != 0 {
		t.Fatalf("within upgrade grace must not surface alert view: %+v", views)
	}

	// Past upgrade grace (90s), before top-bar surface delay (2m): logs real node_offline.
	sp.maybeSurfaceOfflineAlerts(disconnectAt.Add(nodeUpgradeGrace + time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 1 {
		t.Fatalf("stuck upgrade past grace must log 1 node_offline, got %v", kinds)
	}
	if views := sp.nodeAlertViews(disconnectAt.Add(nodeUpgradeGrace + time.Second)); len(views) != 0 {
		t.Fatalf("before 2m surface delay must not surface top bar yet: %+v", views)
	}

	// Past 2m surface delay: surfaces real danger alert view.
	atSurface := disconnectAt.Add(nodeOfflineSurfaceDelay + time.Second)
	sp.maybeSurfaceOfflineAlerts(atSurface)
	views := sp.nodeAlertViews(atSurface)
	if len(views) != 1 || views[0].Kind != "node_offline" || views[0].Severity != "danger" {
		t.Fatalf("stuck upgrade past 2m must surface real offline alert, got %+v", views)
	}

	// Recovery later clears alert and records reconnect.
	cur = disconnectAt.Add(3 * time.Minute)
	sp.nodeConnected("node-stuck", "StuckBox", 2, cur)
	if views := sp.nodeAlertViews(cur); len(views) != 0 {
		t.Fatalf("reconnected node must clear alert: %+v", views)
	}
	if kinds := nodeKinds(t, sp); kinds["node_reconnect"] != 1 {
		t.Fatalf("recovery after escalated outage must log node_reconnect, got %v", kinds)
	}
}

func TestHubShutdownSuppressesNodeDisconnectAlerts(t *testing.T) {
	base := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	sp.nowFn = func() time.Time { return base }
	addNodeWorker(sp, "node-hubdown", "working", nil)

	m := &Machine{ID: "node-hubdown", Name: "Box", Online: true, epoch: 1}
	sp.s.herdr.mu.Lock()
	sp.s.herdr.remote[m.ID] = m
	sp.s.herdr.mu.Unlock()
	sp.nodeConnected(m.ID, m.Name, m.epoch, base)

	s := sp.s
	s.sup = sp
	s.beginRestart("shutdown")
	s.nodeTunnelClosed(m, base.Add(time.Second))

	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 {
		t.Fatalf("hub shutdown must suppress node_offline logs, got %v", kinds)
	}
	if views := sp.nodeAlertViews(base.Add(5 * time.Minute)); len(views) != 0 {
		t.Fatalf("hub shutdown must not leave offline alerts: %+v", views)
	}
}

func TestForwardedUpdateSetsAndClearsNodeUpgradingGrace(t *testing.T) {
	base := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
	cases := []struct {
		name           string
		status         int
		body           map[string]any
		wantSuppressed bool
	}{
		{
			name:           "successful update suppresses short disconnect",
			status:         http.StatusOK,
			body:           map[string]any{"ok": true, "from": "v2026.1223.1", "version": "v2026.1223.2"},
			wantSuppressed: true,
		},
		{
			name:           "already latest clears upgrading grace",
			status:         http.StatusOK,
			body:           map[string]any{"ok": true, "version": "v2026.1223.2", "latest": true},
			wantSuppressed: false,
		},
		{
			name:           "failed download clears upgrading grace",
			status:         http.StatusBadGateway,
			body:           map[string]any{"error": "download failed"},
			wantSuppressed: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFakeHerdr(t)
			sp := newRouterTestSuper(t, fh)
			cur := base
			sp.nowFn = func() time.Time { return cur }

			nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(tc.body)
			}))
			defer nodeSrv.Close()

			m := &Machine{
				ID:     "node-fwd",
				Name:   "FwdBox",
				Online: true,
				epoch:  1,
				client: &http.Client{
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						clone := req.Clone(req.Context())
						clone.URL.Scheme = "http"
						clone.URL.Host = strings.TrimPrefix(nodeSrv.URL, "http://")
						clone.RequestURI = ""
						return http.DefaultTransport.RoundTrip(clone)
					}),
				},
			}
			sp.s.herdr.mu.Lock()
			sp.s.herdr.remote[m.ID] = m
			sp.s.herdr.mu.Unlock()
			sp.nodeConnected(m.ID, m.Name, 1, base.Add(-time.Minute))

			s := sp.s
			s.sup = sp
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
			s.forward(rec, req, m.ID, "/api/update", nil, nil)
			if rec.Code != tc.status {
				t.Fatalf("forward status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}

			cur = base.Add(2 * time.Second)
			sp.nodeDisconnected(m.ID, 1, cur)
			cur = base.Add(10 * time.Second)
			sp.nodeConnected(m.ID, m.Name, 2, cur)

			gotOffline := nodeKinds(t, sp)["node_offline"]
			if tc.wantSuppressed && gotOffline != 0 {
				t.Fatalf("expected disconnect suppressed, got node_offline=%d", gotOffline)
			}
			if !tc.wantSuppressed && gotOffline != 1 {
				t.Fatalf("expected disconnect logged normally, got node_offline=%d", gotOffline)
			}
		})
	}
}
