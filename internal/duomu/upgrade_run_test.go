package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func upgradeRunHandler(srv *Server, reached *[]string) http.Handler {
	mux := http.NewServeMux()
	record := srv.routed(func(w http.ResponseWriter, r *http.Request) {
		*reached = append(*reached, r.URL.Path+"?"+r.URL.Query().Get("tag"))
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/update", record)
	mux.HandleFunc("POST "+stageUpdatePath, record)
	mux.HandleFunc("POST "+upgradeRunPath, srv.claimUpgradeRunAPI)
	mux.HandleFunc("DELETE "+upgradeRunPath, srv.releaseUpgradeRunAPI)
	return srv.haLeaseGate(mux)
}

func upgradeRunCall(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// Two deployments, or a deployment and the update button, must not restart the
// same computers together or mix two versions.
func TestOnlyOneUpgradeRunsAtATime(t *testing.T) {
	const v17, v18, v19 = "v2026.1229.17", "v2026.1229.18", "v2026.1229.19"
	srv, clock, _, _ := newUpgradeProgressTestServer(t, v17)
	var reached []string
	h := upgradeRunHandler(srv, &reached)
	expect := func(want int, method, target string) {
		t.Helper()
		before := len(reached)
		rec := upgradeRunCall(h, method, target)
		if rec.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, target, rec.Code, want, rec.Body)
		}
		if want == http.StatusConflict && (len(reached) != before || !strings.Contains(rec.Body.String(), "正在升级")) {
			t.Fatalf("refused %s reached %v and said %s", target, reached[before:], rec.Body)
		}
	}

	expect(200, "POST", upgradeRunPath+"?run=a&tag="+v18)
	expect(200, "POST", "/api/update?run=a&tag="+v18)
	expect(409, "POST", upgradeRunPath+"?run=b&tag="+v18)
	expect(409, "POST", "/api/update?run=b&tag="+v18)
	expect(409, "POST", stageUpdatePath+"?run=b&tag="+v18)
	expect(409, "POST", "/api/update?machine=node-a&tag="+v18)
	expect(409, "POST", "/api/update?run=a&tag="+v19) // the same run keeps its version

	// The hub's own restart does not let another run in.
	restarted := withTestSuper(&Server{ha: srv.ha, herdr: srv.herdr, auths: srv.auths}, srv.currentSuper())
	h = upgradeRunHandler(restarted, &reached)
	expect(409, "POST", "/api/update?run=b&tag="+v18)
	expect(200, "DELETE", upgradeRunPath+"?run=b")
	expect(409, "POST", "/api/update?run=b&tag="+v18)
	expect(200, "DELETE", upgradeRunPath+"?run=a")
	expect(200, "POST", "/api/update?run=b&tag="+v19)

	// A run that died frees the fleet by itself.
	clock.Advance(upgradeRunLease - time.Second)
	expect(409, "POST", upgradeRunPath+"?run=c&tag="+v19)
	clock.Advance(time.Second)
	expect(200, "POST", upgradeRunPath+"?run=c&tag="+v19)
	clock.Advance(upgradeRunLease)

	// Requests without a run share one per version, as older callers send them.
	expect(200, "POST", "/api/update?tag="+v18)
	expect(200, "POST", "/api/update?tag="+v18)
	expect(409, "POST", "/api/update?tag="+v19)
	expect(400, "POST", upgradeRunPath+"?run=a")
}

// A download may take longer than the lease.
func TestUpgradeRequestUnderWayKeepsItsRun(t *testing.T) {
	srv, clock, _, _ := newUpgradeProgressTestServer(t, "v2026.1229.17")
	const tag = "v2026.1229.18"
	r := httptest.NewRequest("POST", "/api/update?run=a&tag="+tag, nil)
	leave, ok := srv.enterUpgradeRun(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("the first run was refused")
	}
	clock.Advance(upgradeRunLease * 3)
	if err := srv.claimUpgradeRun("b", tag, 0); err == nil {
		t.Fatal("another run started during a download")
	}
	leave()
	clock.Advance(upgradeRunLease)
	if err := srv.claimUpgradeRun("b", tag, 0); err != nil {
		t.Fatal(err)
	}
}

// A computer already on the named version must not look for a newer one.
func TestNamedVersionIsNeverReplaced(t *testing.T) {
	asked := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = true
		http.Redirect(w, r, "/releases/tag/v2026.1229.19", http.StatusFound)
	}))
	defer ts.Close()
	origVersion, origURL := version, releaseRepoURL
	version, releaseRepoURL = "v2026.1229.18", ts.URL
	t.Cleanup(func() { version, releaseRepoURL = origVersion, origURL })

	for _, tc := range []struct {
		tag  string
		want int
	}{{"v2026.1229.18", 200}, {"v2026.1229.17", 200}, {"latest", 400}} {
		rec := httptest.NewRecorder()
		(&Server{}).selfUpdate(rec, httptest.NewRequest("POST", "/api/update?tag="+tc.tag, nil))
		if rec.Code != tc.want || asked {
			t.Fatalf("update to %s = %d, want %d (asked for the latest: %v): %s", tc.tag, rec.Code, tc.want, asked, rec.Body)
		}
	}
}

// Only a standby may update outside the primary's lease. A fenced primary would
// write its progress into a database that another hub now owns.
func TestFencedPrimaryRefusesUpdates(t *testing.T) {
	const tag = "v2026.1229.18"
	srv, _, _, _ := newUpgradeProgressTestServer(t, "v2026.1229.17")
	var reached []string
	h := upgradeRunHandler(srv, &reached)
	setRole := func(role string) {
		srv.ha.mu.Lock()
		defer srv.ha.mu.Unlock()
		srv.ha.role = role
		srv.ha.cfg.Lease.Fenced = role == "fenced"
	}
	for _, path := range []string{"/api/update", stageUpdatePath} {
		for _, tc := range []struct {
			role string
			want int
		}{{"fenced", 503}, {"standby", 200}, {"primary", 200}} {
			setRole(tc.role)
			if rec := upgradeRunCall(h, "POST", path+"?tag="+tag); rec.Code != tc.want {
				t.Fatalf("%s as %s = %d, want %d: %s", path, tc.role, rec.Code, tc.want, rec.Body)
			}
		}
	}

	// On the primary, fencing waits for an update under way.
	setRole("primary")
	entered, finish := make(chan struct{}), make(chan struct{})
	gate := srv.haLeaseGate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-finish
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		upgradeRunCall(gate, "POST", "/api/update?tag="+tag)
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("the primary refused the update")
	}
	if srv.haWriteMu.TryLock() {
		srv.haWriteMu.Unlock()
		t.Error("the update did not hold haWriteMu")
	}
	close(finish)
	<-done
}
