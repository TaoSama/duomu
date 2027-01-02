package duomu

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestServerBeginRestartNotifiesSSEAndClosesCleanly(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	s := sp.s
	s.setSuper(sp)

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

// R1 P1-1 (backend): repeated SSE connects while server is alreadyRestarting
// must report the remaining grace rather than resetting to a fresh 45s.
func TestServerBeginRestartRemainingGraceDecays(t *testing.T) {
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
	s := sp.s
	s.setSuper(sp)

	s.beginRestart("upgrade")
	ts := httptest.NewServer(http.HandlerFunc(s.streamState))
	defer ts.Close()

	readGrace := func(at time.Time) int {
		mu.Lock()
		cur = at
		mu.Unlock()
		resp, err := ts.Client().Get(ts.URL + "/api/events?workers=summary")
		if err != nil {
			t.Fatalf("GET /api/events: %v", err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read SSE body: %v", err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var payload struct {
					GraceMS int    `json:"grace_ms"`
					Reason  string `json:"reason"`
				}
				if err := json.Unmarshal([]byte(data), &payload); err != nil {
					t.Fatalf("unmarshal restarting payload %q: %v", data, err)
				}
				return payload.GraceMS
			}
		}
		t.Fatalf("missing restarting data frame in:\n%s", string(b))
		return -1
	}

	if got := readGrace(base.Add(10 * time.Second)); got != 35000 {
		t.Fatalf("grace_ms at +10s = %d, want 35000", got)
	}
	if got := readGrace(base.Add(46 * time.Second)); got != 0 {
		t.Fatalf("grace_ms at +46s = %d, want 0", got)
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
	s.setSuper(sp)
	s.beginRestart("shutdown")
	s.nodeTunnelClosed(m, base.Add(time.Second))

	if kinds := nodeKinds(t, sp); kinds["node_offline"] != 0 {
		t.Fatalf("hub shutdown must suppress node_offline logs, got %v", kinds)
	}
	if views := sp.nodeAlertViews(base.Add(5 * time.Minute)); len(views) != 0 {
		t.Fatalf("hub shutdown must not leave offline alerts: %+v", views)
	}
}
