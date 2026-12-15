package duomu

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAutomaticWorkerLimitSaturates(t *testing.T) {
	tests := []struct {
		name  string
		cores int
		want  int
	}{
		{name: "four cores", cores: 4, want: 8},
		{name: "largest exact double", cores: math.MaxInt / 2, want: math.MaxInt - 1},
		{name: "overflow saturates", cores: math.MaxInt/2 + 1, want: math.MaxInt},
		{name: "maximum saturates", cores: math.MaxInt, want: math.MaxInt},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := automaticWorkerLimit(tc.cores); got != tc.want {
				t.Fatalf("automaticWorkerLimit(%d) = %d, want %d", tc.cores, got, tc.want)
			}
		})
	}
}

func TestAutomaticWorkerLimitSpawnBoundaries(t *testing.T) {
	tests := []struct {
		name       string
		running    int
		wantStatus int
		wantError  string
	}{
		{name: "above former core limit", running: 4, wantStatus: http.StatusAccepted},
		{name: "last available slot", running: 7, wantStatus: http.StatusAccepted},
		{name: "at doubled limit", running: 8, wantStatus: http.StatusTooManyRequests, wantError: "8/8"},
		{name: "above doubled limit", running: 9, wantStatus: http.StatusTooManyRequests, wantError: "9/8"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			sp.s.herdr.local.Cores = 4
			now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			sp.nowFn = func() time.Time { return now }
			sp.mu.Lock()
			for i := 0; i < tc.running; i++ {
				name := fmt.Sprintf("existing-%d", i)
				sp.st.Workers[name] = &Worker{
					Name: name, Kind: "claude", Thread: "capacity-test", Status: "working", CreatedAt: now,
				}
			}
			sp.mu.Unlock()

			info := sp.machineCapacitySnapshot([]Machine{*sp.s.herdr.local})[""]
			if info.Cores != 4 || info.Running != tc.running || info.Limit != 8 || info.LimitCustom {
				t.Fatalf("capacity snapshot = %+v, want cores=4 running=%d limit=8 custom=false", info, tc.running)
			}

			body := fmt.Sprintf(`{"name":"boundary-new","kind":"claude","cwd":%q,"task":"boundary","thread":"capacity-test","by":"collie"}`, sp.s.home)
			req := httptest.NewRequest(http.MethodPost, "/api/super/spawn", strings.NewReader(body))
			rec := httptest.NewRecorder()
			sp.s.superSpawn(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("HTTP status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus == http.StatusAccepted {
				if !strings.Contains(rec.Body.String(), `"status":"started"`) {
					t.Fatalf("spawn did not start through the normal API: %s", rec.Body.String())
				}
				return
			}
			for _, want := range []string{"capacity", tc.wantError} {
				if !strings.Contains(rec.Body.String(), want) {
					t.Fatalf("error response %q missing %q", rec.Body.String(), want)
				}
			}
		})
	}
}
