package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

func TestAPNSStatusRequiresExplicitTransport(t *testing.T) {
	for _, suffix := range []string{"RELAY", "KEY_PATH", "KEY_PEM", "KEY_ID", "TEAM_ID"} {
		t.Setenv("DUOMU_APNS_"+suffix, "")
	}
	for _, tc := range []struct {
		name, relay, mode string
	}{
		{"unset", "", apnsModeDisabled},
		{"off", "off", apnsModeDisabled},
		{"missing direct key", "direct", apnsModeDisabled},
		{"invalid scheme", "ftp://relay.example/v1/apns", apnsModeDisabled},
		{"empty hostname", "https://:443/v1/apns", apnsModeDisabled},
		{"relay", "https://relay.example/v1/apns", apnsModeRelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUOMU_APNS_RELAY", tc.relay)
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			sp.s.token = "master"
			var err error
			sp.apns, err = newAPNSPush(sp.db, "test")
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/push/apns", nil)
			req.Header.Set("Authorization", "Bearer master")
			rec := httptest.NewRecorder()
			sp.s.Routes().ServeHTTP(rec, req)
			var status struct {
				Configured bool   `json:"configured"`
				Mode       string `json:"mode"`
				RelayURL   string `json:"relay_url"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &status); rec.Code != http.StatusOK || err != nil {
				t.Fatalf("status = %d %s (%v)", rec.Code, rec.Body, err)
			}
			wantRelay := tc.mode == apnsModeRelay
			if status.Mode != tc.mode || status.Configured != wantRelay ||
				(wantRelay && status.RelayURL != tc.relay) || (!wantRelay && status.RelayURL != "") {
				t.Fatalf("status = %+v, want mode=%s configured=%v", status, tc.mode, wantRelay)
			}
		})
	}
}

func TestAPNSDisabledRegistrationReportsUnavailable(t *testing.T) {
	t.Setenv("DUOMU_APNS_RELAY", "off")
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.token = "master"
	var err error
	sp.apns, err = newAPNSPush(sp.db, "test")
	if err != nil {
		t.Fatal(err)
	}

	body := fmt.Sprintf(`{"device_token":%q}`, strings.Repeat("ab", 32))
	req := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer master")
	rec := httptest.NewRecorder()
	sp.s.Routes().ServeHTTP(rec, req)
	// The iOS coordinator treats 501 as unsupported and marks any 2xx as registered.
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("register = %d %s, want 501", rec.Code, rec.Body)
	}
}

func TestAPNSRelayUsesConfiguredBundleWhenRegistrationOmitsIt(t *testing.T) {
	const customBundle = "org.example.duomu"
	t.Setenv("DUOMU_APNS_BUNDLE_ID", customBundle)
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	relay := withAPNSRelay(t, sp, "", "")
	for _, tc := range []struct{ requested, want string }{
		{"", customBundle},
		{"org.example.duomu.dev", "org.example.duomu.dev"},
	} {
		if _, err := sp.apns.sendEnvelope(t.Context(), apns.RelayRequest{BundleID: tc.requested}); err != nil {
			t.Fatal(err)
		}
		if got := relay.wait(1)[0].BundleID; got != tc.want {
			t.Fatalf("relayed topic = %q, want %q", got, tc.want)
		}
	}
}

func TestAPNSLiveStateCountsTaskDocuments(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.FixedZone("test", 8*60*60))
	for path, body := range map[string]string{
		"tasks/b.md":                 "# Another active task",
		"tasks/a.md":                 "# Active",
		"tasks/closed.md":            "# Closed before move",
		"tasks/done/today.md":        "# Completed",
		"tasks/done/yesterday.md":    "# Previous day",
		"tasks/done/abandoned.md":    "# Abandoned",
		"tasks/done/unregistered.md": "# No completion record",
		"tasks/nested/ignored.md":    "# Nested",
		"tasks/index.md":             taskIndexHeader,
	} {
		writeTaskProjectFixture(t, sp, path, body)
	}
	sp.mu.Lock()
	sp.st.Workers["working"] = &Worker{Name: "working", Status: "working"}
	sp.st.Workers["done"] = &Worker{Name: "done", Ended: true, EndedAt: now}
	for _, task := range []TaskFollowup{
		{Path: "tasks/today.md", Outcome: taskOutcomeDone, ClosedAt: now},
		{Path: "tasks/closed.md", Outcome: taskOutcomeDone, ClosedAt: now},
		{Path: "tasks/yesterday.md", Outcome: taskOutcomeDone, ClosedAt: now.Add(-2 * time.Hour)},
		{Path: "tasks/abandoned.md", Outcome: "abandoned", ClosedAt: now},
	} {
		sp.st.TaskFollowups[task.Path] = &task
	}
	sp.mu.Unlock()

	if state := sp.buildAPNSLiveState(now); state.Kind != "running" || state.Running != 2 || state.Completed != 2 {
		t.Fatalf("Live Activity state = %+v, want running=2 completed=2", state)
	}
}

func TestCompactSnapshotIncludesOtherPending(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	reply := call(http.MethodPost, "/api/super/reply", map[string]any{
		"thread": "chat:secondary", "text": "Review the draft", "check": true,
	})
	if reply.Code != http.StatusOK {
		t.Fatalf("reply = %d %s", reply.Code, reply.Body)
	}
	full := deferSnapshot(t, call)
	compact := call(http.MethodGet, "/api/super?workers=summary&entries=0", nil)
	var snapshot superView
	if err := json.Unmarshal(compact.Body.Bytes(), &snapshot); compact.Code != http.StatusOK || err != nil {
		t.Fatalf("compact = %d %s (%v)", compact.Code, compact.Body, err)
	}
	if len(full.OtherPending) != 1 || len(snapshot.OtherPending) != 1 ||
		full.OtherPending[0].ID != snapshot.OtherPending[0].ID || len(snapshot.Pending) != 0 {
		t.Fatalf("full other=%+v, compact other=%+v main=%+v", full.OtherPending, snapshot.OtherPending, snapshot.Pending)
	}
}
