package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIReportRetriesLocalProxyFailure(t *testing.T) {
	const payload = `{"text":"ready","request_id":"fixture-report"}`
	for _, tc := range []struct {
		name      string
		drops     int32
		gateway   int
		hubError  bool
		wantPosts int32
	}{
		{name: "replays the same ID", drops: 1, wantPosts: 2},
		{name: "gives recovery ID after retry fails", drops: 2, wantPosts: 2},
		{name: "retries upstream HTML 502", gateway: http.StatusBadGateway, drops: 1, wantPosts: 2},
		{name: "retries upstream HTML 503", gateway: http.StatusServiceUnavailable, drops: 1, wantPosts: 2},
		{name: "gives recovery ID after upstream HTML 504", gateway: http.StatusGatewayTimeout, drops: 2, wantPosts: 2},
		{name: "preserves hub 502", hubError: true, wantPosts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUOMU_HOME", t.TempDir())
			dir := collieDir()
			t.Setenv("DUOMU_LEADER_CAPABILITY", "")
			t.Setenv("COLLIE_LEADER_CAPABILITY", "")
			unsetDuomuEnv("LEADER_CAPABILITY")
			var posts atomic.Int32
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					writeJSON(w, http.StatusOK, map[string]bool{"request_id": true})
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload {
					t.Errorf("report body = %q, err = %v", body, err)
				}
				if posts.Add(1) <= tc.drops {
					if tc.gateway == 0 {
						panic(http.ErrAbortHandler)
					}
					w.Header().Set("Content-Type", "text/html")
					w.WriteHeader(tc.gateway)
					if _, err := io.WriteString(w, "<html>gateway unavailable</html>"); err != nil {
						t.Error(err)
					}
					return
				}
				if tc.hubError {
					w.Header().Set(localProxyErrorHeader, "1")
					writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream rejected report"})
					return
				}
				writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			}))
			defer hub.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			local := startLocalUI(ctx, "127.0.0.1:0", hub.URL, &Server{}, nil)
			if local == "" {
				t.Fatal("node proxy did not start")
			}
			for name, value := range map[string]string{"addr": hub.URL, "token": "fixture-token"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			publishNodeUI(hub.URL, local)

			err := cliPostReport([]byte(payload), "fixture-report")
			switch {
			case tc.hubError:
				var status *cliHTTPError
				if !errors.As(err, &status) || status.Status != http.StatusBadGateway || status.Message != "upstream rejected report" {
					t.Fatalf("hub application error = %v", err)
				}
			case tc.drops > 1:
				var transport *cliTransportError
				if !errors.As(err, &transport) || !strings.Contains(err.Error(), "--request-id fixture-report") {
					t.Fatalf("transport recovery message = %v", err)
				}
			case err != nil:
				t.Fatal(err)
			}
			if got := posts.Load(); got != tc.wantPosts {
				t.Fatalf("report sent %d times, want %d", got, tc.wantPosts)
			}
		})
	}
}

func TestLocalReportBodyCanBeReopened(t *testing.T) {
	const payload = `{"text":"汇报","request_id":"fixture-report"}`
	for _, path := range []string{"/api/super/report", "/api/super/report/v2", "/api/leader/report", "/upload"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
		if err := bufferLocalReport(req); err != nil {
			t.Fatal(err)
		}
		if path == "/upload" {
			if req.GetBody != nil {
				t.Fatal("non-report body should remain streaming")
			}
			continue
		}
		replay, err := req.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		for _, body := range []io.ReadCloser{req.Body, replay} {
			got, readErr := io.ReadAll(body)
			if err := errors.Join(readErr, body.Close()); err != nil || string(got) != payload {
				t.Fatalf("%s: body = %q, err = %v", path, got, err)
			}
		}
	}
}
