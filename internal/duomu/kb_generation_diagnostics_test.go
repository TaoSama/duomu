package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestKBGenerationExposesSafeJobErrors(t *testing.T) {
	const privateEcho = "synthetic-private-upstream-echo"
	const providerID = "diagnostic-provider"
	const model = "diagnostic-model"
	modelReply := func(content string) string {
		return `{"choices":[{"message":{"content":` + strconv.Quote(content) + `}}]}`
	}
	for _, tc := range []struct {
		name, code, body string
		status           int
		transportErr     error
	}{
		{name: "401", code: "unauthorized", status: http.StatusUnauthorized, body: privateEcho},
		{name: "403", code: "forbidden", status: http.StatusForbidden, body: privateEcho},
		{name: "429", code: "rate_limited", status: http.StatusTooManyRequests, body: privateEcho},
		{name: "unknown model", code: "model_not_found", status: http.StatusNotFound,
			body: `{"error":{"code":"model_not_found","message":"` + privateEcho + `"}}`},
		{name: "unknown endpoint", code: "upstream_not_found", status: http.StatusNotFound,
			body: `{"error":{"message":"model_not_found ` + privateEcho + `"}}`},
		{name: "timeout", code: "timeout", transportErr: fmt.Errorf("%s: %w", privateEcho, context.DeadlineExceeded)},
		{name: "connection reset", code: "network_error", transportErr: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}},
		{name: "connection refused", code: "network_error", transportErr: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}},
		{name: "unresolvable host", code: "network_error", transportErr: &net.DNSError{Err: "no such host", Name: "provider.example", IsNotFound: true}},
		{name: "truncated response", code: "network_error", transportErr: io.ErrUnexpectedEOF},
		{name: "unclassified transport", code: "generation_failed", transportErr: errors.New("synthetic transport fault")},
		{name: "malformed provider reply", code: "invalid_json", status: http.StatusOK, body: "{" + privateEcho},
		{name: "malformed model reply", code: "invalid_json", status: http.StatusOK, body: modelReply("{" + privateEcho)},
		{name: "invalid summary", code: "invalid_result", status: http.StatusOK,
			body: modelReply(`{"summary":"","importance":"P1","one_line":"` + privateEcho + `"}`)},
		{name: "completed summary", status: http.StatusOK,
			body: modelReply(`{"summary":"synthetic summary","importance":"P1","relevance":80,"points":[]}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, call := newKBTestEnv(t)
			host := &extHost{home: sp.dir}
			host.smallModel = &smallModelHost{
				h: host,
				providers: []SmallModelProvider{{
					ID: providerID, Models: []string{model}, Protocol: smallModelProtoOpenAIChat,
					BaseURL: "https://provider.example/v1",
				}},
				httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodPost || req.URL.Path != "/v1/chat/completions" {
						t.Errorf("unexpected upstream request: %s %s", req.Method, req.URL.Path)
					}
					if tc.transportErr != nil {
						return nil, tc.transportErr
					}
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				})},
			}
			sp.s.setExt(host)
			startKBEngine(t, sp)
			// Drive one production job synchronously to get a deterministic status snapshot.
			sp.kb.cancel()
			sp.kb.wg.Wait()
			if res := call(http.MethodPost, "/api/super/kb/model", kbModelSelection{
				ProviderID: providerID, Model: model,
			}); res.Code != http.StatusOK {
				t.Fatalf("model binding: %d %s", res.Code, res.Body)
			}
			obj := kbJobObject(t, sp)
			if err := sp.kb.ingest.runDueJobs(context.Background(), 1); err != nil {
				t.Fatal(err)
			}

			var status, lastError string
			var updatedAt int64
			if err := sp.db.QueryRow(`SELECT status,last_error,updated_at FROM kb_jobs WHERE object_id=? AND lane=?`,
				obj.ID, kbLaneCompress).Scan(&status, &lastError, &updatedAt); err != nil {
				t.Fatal(err)
			}
			if tc.code != "" {
				// An automatic retry can update the row before this diagnosis is read.
				if _, err := sp.db.Exec(`UPDATE kb_jobs SET updated_at=? WHERE object_id=? AND lane=?`,
					updatedAt+10, obj.ID, kbLaneCompress); err != nil {
					t.Fatal(err)
				}
			}
			res := call(http.MethodGet, "/api/super/kb/settings", nil)
			if res.Code != http.StatusOK || strings.Contains(res.Body.String(), privateEcho) || strings.Contains(lastError, privateEcho) {
				t.Fatalf("expected a redacted settings response and persisted error, status=%d", res.Code)
			}
			var response struct {
				StatusError string `json:"status_error"`
				Generation  struct {
					State      string `json:"state"`
					Pending    int    `json:"pending"`
					Failed     int    `json:"failed"`
					LastRun    int64  `json:"last_run_at"`
					LastCode   string `json:"last_error_code"`
					LastAt     int64  `json:"last_error_at"`
					HTTPStatus int    `json:"last_error_http_status"`
				} `json:"generation"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			got := response.Generation
			if response.StatusError != "" || got.LastCode != tc.code {
				t.Fatalf("wrong job diagnosis: %+v", response)
			}
			if tc.code == "" {
				if status != kbJobDone || got.LastRun != updatedAt || got.LastAt != 0 || lastError != "" {
					t.Fatalf("success should update last_run_at without an error: status=%q updated_at=%d generation=%+v", status, updatedAt, got)
				}
				return
			}
			wantHTTP := 0
			if tc.status >= http.StatusBadRequest {
				wantHTTP = tc.status
			}
			if status != kbJobPending || !strings.Contains(lastError, tc.code) ||
				got.State != "error" || got.Pending != 1 || got.Failed != 0 || got.LastRun != 0 ||
				got.LastAt != updatedAt || got.LastAt == 0 || got.HTTPStatus != wantHTTP {
				t.Fatalf("wrong backoff diagnosis: status=%q stored=%q updated_at=%d generation=%+v", status, lastError, updatedAt, got)
			}
		})
	}
}
