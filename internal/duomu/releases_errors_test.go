package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------- errors

func TestReleasesUpstreamErrors(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(t *testing.T)
		wantStatus int
		wantSubstr string
	}{
		{
			name: "500",
			setup: func(t *testing.T) {
				ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				})
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 502, wantSubstr: "失败",
		},
		{
			name: "rate limited",
			setup: func(t *testing.T) {
				ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
					w.WriteHeader(http.StatusForbidden)
				})
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 502, wantSubstr: "额度",
		},
		{
			name: "bad json",
			setup: func(t *testing.T) {
				ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `{not json`)
				})
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 502, wantSubstr: "解析",
		},
		{
			name: "empty body",
			setup: func(t *testing.T) {
				ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {})
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 502, wantSubstr: "解析",
		},
		{
			name: "too large",
			setup: func(t *testing.T) {
				setReleaseVar(t, &releasesMaxBodyBytes, int64(16))
				ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `[{"tag_name":"v1.0.0","body":"xxxxxxxxxx"}]`)
				})
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 502, wantSubstr: "上限",
		},
		{
			name: "connection refused",
			setup: func(t *testing.T) {
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
				ts.Close()
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 502, wantSubstr: "无法连接",
		},
		{
			name: "timeout",
			setup: func(t *testing.T) {
				setReleaseVar(t, &releasesFetchTimeout, 30*time.Millisecond)
				ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(250 * time.Millisecond)
				})
				useReleaseRepo(t, ts.URL)
			},
			wantStatus: 504, wantSubstr: "超时",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetReleaseCache(t)
			tc.setup(t)
			rec := httptest.NewRecorder()
			(&Server{}).getReleases(rec, releaseReq("1"))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantSubstr) {
				t.Fatalf("body %q does not contain %q", rec.Body.String(), tc.wantSubstr)
			}
		})
	}
}

// ---------------------------------------------------------------- input bounds

func TestReleasesPageInputBounds(t *testing.T) {
	resetReleaseCache(t)
	var hits atomic.Int32
	var gotPage atomic.Value
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotPage.Store(r.URL.Query().Get("page"))
		fmt.Fprint(w, `[]`)
	})
	useReleaseRepo(t, ts.URL)

	for _, tc := range []struct {
		raw        string
		wantStatus int
		wantUpPage string
	}{
		{"", 200, "1"},
		{"1", 200, "1"},
		{" 2 ", 200, "2"},
		{"100", 200, "100"},
		{"0", 400, ""},
		{"-3", 400, ""},
		{"abc", 400, ""},
		{"1.5", 400, ""},
		{"99999999999999999999", 400, ""},
		{"101", 400, ""},
	} {
		before := hits.Load()
		rec := httptest.NewRecorder()
		(&Server{}).getReleases(rec, releaseReq(tc.raw))
		if rec.Code != tc.wantStatus {
			t.Errorf("page=%q status=%d, want %d body=%s", tc.raw, rec.Code, tc.wantStatus, rec.Body.String())
			continue
		}
		if tc.wantStatus == 400 {
			if hits.Load() != before {
				t.Errorf("page=%q must not hit upstream on invalid input", tc.raw)
			}
			if !strings.Contains(rec.Body.String(), "error") {
				t.Errorf("page=%q error body = %s", tc.raw, rec.Body.String())
			}
		} else if got := gotPage.Load().(string); got != tc.wantUpPage {
			t.Errorf("page=%q upstream page = %q, want %q", tc.raw, got, tc.wantUpPage)
		}
	}
}
