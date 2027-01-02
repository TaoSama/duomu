package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func attachForwardedNode(t *testing.T, sp *Super, id, name string, connectedAt time.Time, transport http.RoundTripper) *Machine {
	t.Helper()
	m := &Machine{
		ID:     id,
		Name:   name,
		Online: true,
		epoch:  1,
		client: &http.Client{Transport: transport},
	}
	sp.s.herdr.mu.Lock()
	sp.s.herdr.remote[m.ID] = m
	sp.s.herdr.mu.Unlock()
	sp.nodeConnected(m.ID, m.Name, 1, connectedAt)
	sp.s.setSuper(sp)
	return m
}

func httpForwardTransport(targetURL string) http.RoundTripper {
	host := strings.TrimPrefix(targetURL, "http://")
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = host
		clone.RequestURI = ""
		return http.DefaultTransport.RoundTrip(clone)
	})
}

func TestNodePlannedUpgradeSuppressesShortDisconnectLogs(t *testing.T) {
	base := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	cur := base
	sp.nowFn = func() time.Time { return cur }
	addNodeWorker(sp, "node-up", "working", nil)

	sp.nodeConnected("node-up", "UpBox", 1, base.Add(-time.Minute))
	sp.markNodeUpgrading("node-up", base)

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

	sp.maybeSurfaceOfflineAlerts(disconnectAt.Add(30 * time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 {
		t.Fatalf("within upgrade grace must not log node_offline yet, got %v", kinds)
	}
	if views := sp.nodeAlertViews(disconnectAt.Add(30 * time.Second)); len(views) != 0 {
		t.Fatalf("within upgrade grace must not surface alert view: %+v", views)
	}

	sp.maybeSurfaceOfflineAlerts(disconnectAt.Add(nodeUpgradeGrace + time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 1 {
		t.Fatalf("stuck upgrade past grace must log 1 node_offline, got %v", kinds)
	}
	if views := sp.nodeAlertViews(disconnectAt.Add(nodeUpgradeGrace + time.Second)); len(views) != 0 {
		t.Fatalf("before 2m surface delay must not surface top bar yet: %+v", views)
	}

	atSurface := disconnectAt.Add(nodeOfflineSurfaceDelay + time.Second)
	sp.maybeSurfaceOfflineAlerts(atSurface)
	views := sp.nodeAlertViews(atSurface)
	if len(views) != 1 || views[0].Kind != "node_offline" || views[0].Severity != "danger" {
		t.Fatalf("stuck upgrade past 2m must surface real offline alert, got %+v", views)
	}

	cur = disconnectAt.Add(3 * time.Minute)
	sp.nodeConnected("node-stuck", "StuckBox", 2, cur)
	if views := sp.nodeAlertViews(cur); len(views) != 0 {
		t.Fatalf("reconnected node must clear alert: %+v", views)
	}
	if kinds := nodeKinds(t, sp); kinds["node_reconnect"] != 1 {
		t.Fatalf("recovery after escalated outage must log node_reconnect, got %v", kinds)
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
			name:           "already latest does not arm upgrading grace",
			status:         http.StatusOK,
			body:           map[string]any{"ok": true, "version": "v2026.1223.2", "latest": true},
			wantSuppressed: false,
		},
		{
			name:           "failed download does not arm upgrading grace",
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

			m := attachForwardedNode(t, sp, "node-fwd", "FwdBox", base.Add(-time.Minute), httpForwardTransport(nodeSrv.URL))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
			sp.s.forward(rec, req, m.ID, "/api/update", nil, nil)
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

// R1 P1-3: while update request A is in flight (or just returned 200), a
// concurrent request B returning 409 must NEVER clear A's upgrade grace.
func TestForwardedUpdateConcurrent409DoesNotClearGrace(t *testing.T) {
	base := time.Date(2026, 12, 23, 23, 0, 0, 0, time.UTC)
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	sp.nowFn = func() time.Time { return base }

	reqAStarted := make(chan struct{})
	releaseReqA := make(chan struct{})
	var reqCount int
	var reqMu sync.Mutex
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqMu.Lock()
		reqCount++
		n := reqCount
		reqMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			close(reqAStarted)
			<-releaseReqA
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "from": "v2026.1223.1", "version": "v2026.1223.2"})
			return
		}
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "升级已在进行中，请稍候"})
	}))
	defer nodeSrv.Close()

	m := attachForwardedNode(t, sp, "node-p13", "BoxP13", base.Add(-time.Minute), httpForwardTransport(nodeSrv.URL))

	doneA := make(chan int, 1)
	go func() {
		recA := httptest.NewRecorder()
		reqA := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
		sp.s.forward(recA, reqA, m.ID, "/api/update", nil, nil)
		doneA <- recA.Code
	}()
	<-reqAStarted

	recB := httptest.NewRecorder()
	reqB := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
	sp.s.forward(recB, reqB, m.ID, "/api/update", nil, nil)
	if recB.Code != http.StatusConflict {
		t.Fatalf("request B status = %d, want 409", recB.Code)
	}

	close(releaseReqA)
	if codeA := <-doneA; codeA != http.StatusOK {
		t.Fatalf("request A status = %d, want 200", codeA)
	}

	recC := httptest.NewRecorder()
	reqC := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
	sp.s.forward(recC, reqC, m.ID, "/api/update", nil, nil)
	if recC.Code != http.StatusConflict {
		t.Fatalf("request C status = %d, want 409", recC.Code)
	}

	sp.nodeDisconnected(m.ID, 1, base.Add(time.Second))
	sp.nodeConnected(m.ID, m.Name, 2, base.Add(9*time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 || kinds["node_reconnect"] != 0 {
		t.Fatalf("409 sibling must not clear A's upgrade grace, got %v", kinds)
	}
}

// R1 P1-4: a POST /api/update canceled before reaching the node (returning 502)
// must NOT leave stale upgrading grace that swallows an independent disconnect.
func TestForwardedUpdateCanceled502BeforeNodeLeavesNoStaleGrace(t *testing.T) {
	base := time.Date(2026, 12, 23, 23, 0, 0, 0, time.UTC)
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	sp.nowFn = func() time.Time { return base }

	m := attachForwardedNode(t, sp, "node-p14", "BoxP14", base.Add(-time.Minute), roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("dial canceled before reaching node")
	}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil).WithContext(ctx)
	sp.s.forward(rec, req, m.ID, "/api/update", nil, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("canceled forward status = %d, want 502", rec.Code)
	}

	sp.nodeDisconnected(m.ID, 1, base.Add(2*time.Second))
	sp.nodeConnected(m.ID, m.Name, 2, base.Add(10*time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 1 || kinds["node_reconnect"] != 1 {
		t.Fatalf("pre-node 502 must not leave stale grace, want offline=1 reconnect=1, got %v", kinds)
	}
}

// R1 P1-5: a slow download taking 95s before returning 200 must start the 90s
// restart grace when 200 is returned, not when the request began.
func TestForwardedUpdateSlowDownload95sStartsGraceAt200(t *testing.T) {
	base := time.Date(2026, 12, 23, 23, 0, 0, 0, time.UTC)
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	var mu sync.Mutex
	cur := base
	sp.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}

	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cur = base.Add(95 * time.Second)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "from": "v2026.1223.1", "version": "v2026.1223.2"})
	}))
	defer nodeSrv.Close()

	m := attachForwardedNode(t, sp, "node-p15", "BoxP15", base.Add(-time.Minute), httpForwardTransport(nodeSrv.URL))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
	sp.s.forward(rec, req, m.ID, "/api/update", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("slow update status = %d, want 200", rec.Code)
	}

	sp.nodeDisconnected(m.ID, 1, base.Add(96*time.Second))
	sp.nodeConnected(m.ID, m.Name, 2, base.Add(104*time.Second))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 || kinds["node_reconnect"] != 0 {
		t.Fatalf("slow 95s download followed by 8s restart must be suppressed, got %v", kinds)
	}
}

// R1 P1-6: if a planned-upgrade disconnect crosses the 90s grace boundary
// between periodic scans (89.9s scan, 90.1s reconnect), reconnect backfills
// node_offline and records node_reconnect.
func TestNodePlannedUpgradeReconnectPastGraceBetweenTicksBackfillsLogs(t *testing.T) {
	base := time.Date(2026, 12, 23, 23, 0, 0, 0, time.UTC)
	sp := newNodeActivitySuper(t)
	addNodeWorker(sp, "node-p16", "working", nil)

	sp.nodeConnected("node-p16", "BoxP16", 1, base.Add(-time.Minute))
	sp.markNodeUpgrading("node-p16", base)

	disconnectAt := base.Add(time.Second)
	sp.nodeDisconnected("node-p16", 1, disconnectAt)

	sp.maybeSurfaceOfflineAlerts(disconnectAt.Add(89*time.Second + 900*time.Millisecond))
	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 {
		t.Fatalf("at 89.9s must still be inside grace, got %v", kinds)
	}

	sp.nodeConnected("node-p16", "BoxP16", 2, disconnectAt.Add(90*time.Second+100*time.Millisecond))
	sp.maybeSurfaceOfflineAlerts(disconnectAt.Add(91 * time.Second))

	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 1 || kinds["node_reconnect"] != 1 {
		t.Fatalf("reconnect past 90s grace between ticks must backfill offline=1 and reconnect=1, got %v", kinds)
	}
}

// R2 P1-1: if the node's tunnel closes slightly BEFORE Hub's ReverseProxy
// receives/processes the 200 {ok:true,!latest} response, the disconnect must
// still be folded into the 90s upgrade grace; if instead the in-flight update
// ends with 502/409/latest:true, the real disconnect must be backfilled.
func TestForwardedUpdateTunnelClosesBefore200Outcome(t *testing.T) {
	base := time.Date(2026, 12, 23, 23, 30, 0, 0, time.UTC)
	cases := []struct {
		name           string
		status         int
		body           map[string]any
		transportErr   error
		reconnectEarly bool
		wantOffline    int
		wantReconnect  int
	}{
		{
			name:          "tunnel drops before 200 ok upgrade -> suppressed",
			status:        http.StatusOK,
			body:          map[string]any{"ok": true, "from": "v2026.1223.1", "version": "v2026.1223.2"},
			wantOffline:   0,
			wantReconnect: 0,
		},
		{
			name:           "tunnel drops and reconnects before 200 ok upgrade -> suppressed",
			status:         http.StatusOK,
			body:           map[string]any{"ok": true, "from": "v2026.1223.1", "version": "v2026.1223.2"},
			reconnectEarly: true,
			wantOffline:    0,
			wantReconnect:  0,
		},
		{
			name:          "tunnel drops before 502 transport failure -> logged",
			transportErr:  errors.New("tunnel reset during download"),
			wantOffline:   1,
			wantReconnect: 1,
		},
		{
			name:          "tunnel drops before 200 latest=true -> logged",
			status:        http.StatusOK,
			body:          map[string]any{"ok": true, "version": "v2026.1223.2", "latest": true},
			wantOffline:   1,
			wantReconnect: 1,
		},
		{
			name:           "tunnel drops and reconnects before 502 failure -> both backfilled",
			transportErr:   errors.New("tunnel reset during download"),
			reconnectEarly: true,
			wantOffline:    1,
			wantReconnect:  1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFakeHerdr(t)
			sp := newRouterTestSuper(t, fh)
			var mu sync.Mutex
			cur := base
			sp.nowFn = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return cur
			}

			inFlight := make(chan struct{})
			release := make(chan struct{})
			var transport http.RoundTripper
			if tc.transportErr != nil {
				transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
					close(inFlight)
					<-release
					return nil, tc.transportErr
				})
			} else {
				nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(inFlight)
					<-release
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(tc.body)
				}))
				defer nodeSrv.Close()
				transport = httpForwardTransport(nodeSrv.URL)
			}

			m := attachForwardedNode(t, sp, "node-r2p11", "RaceBox", base.Add(-time.Minute), transport)

			done := make(chan int, 1)
			go func() {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/update?machine="+m.ID, nil)
				sp.s.forward(rec, req, m.ID, "/api/update", nil, nil)
				done <- rec.Code
			}()
			<-inFlight

			// Microsecond race: tunnel closes BEFORE forward() receives/processes response.
			mu.Lock()
			cur = base.Add(time.Second)
			mu.Unlock()
			sp.nodeDisconnected(m.ID, 1, base.Add(time.Second))

			if tc.reconnectEarly {
				mu.Lock()
				cur = base.Add(9 * time.Second)
				mu.Unlock()
				sp.nodeConnected(m.ID, m.Name, 2, base.Add(9*time.Second))
			}

			close(release)
			<-done

			if !tc.reconnectEarly {
				mu.Lock()
				cur = base.Add(9 * time.Second)
				mu.Unlock()
				sp.nodeConnected(m.ID, m.Name, 2, base.Add(9*time.Second))
			}

			kinds := nodeKinds(t, sp)
			if kinds["node_offline"] != tc.wantOffline || kinds["node_reconnect"] != tc.wantReconnect {
				t.Fatalf("got %v, want node_offline=%d node_reconnect=%d", kinds, tc.wantOffline, tc.wantReconnect)
			}
		})
	}
}
