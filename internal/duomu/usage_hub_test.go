package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// usageSilentClock is a controllable clock for backoff/throttle tests.
type usageSilentClock struct {
	mu sync.Mutex
	t  time.Time
}

func newUsageSilentClock() *usageSilentClock {
	return &usageSilentClock{t: time.Date(2026, 12, 9, 10, 0, 0, 0, time.Local)}
}

func (c *usageSilentClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *usageSilentClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// captureUsageLogs redirects the standard logger to a buffer for the duration
// of the test, matching the package's existing log-capture convention.
func captureUsageLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

func usageLogLines(buf *bytes.Buffer) []string {
	raw := strings.TrimSpace(buf.String())
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\n")
}

// fakeUsageNodeClient builds an http.Client whose transport dispatches every
// request to a ResponseRecorder-backed handler, the same in-package harness
// used by the remote-node recovery tests, without opening real sockets.
func fakeUsageNodeClient(h http.HandlerFunc) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Result(), nil
	})}
}

func newUsageTestDB(t *testing.T) *usageDB {
	t.Helper()
	udb, err := openUsageDB(filepath.Join(t.TempDir(), usageDBFilename))
	if err != nil {
		t.Fatalf("openUsageDB: %v", err)
	}
	t.Cleanup(func() { _ = udb.Close() })
	return udb
}

func usageHubWithNodeClient(t *testing.T, client *http.Client, clock *usageSilentClock) *usageHub {
	t.Helper()
	herdr := &Herdr{
		local:  &Machine{ID: "", Name: "hub", Local: true, Online: true},
		remote: map[string]*Machine{"node-b": {ID: "node-b", Name: "node-b", Online: true, client: client}},
	}
	return &usageHub{
		s:                 &Server{herdr: herdr},
		db:                newUsageTestDB(t),
		now:               clock.Now,
		lastCursor:        map[string]usageCursor{},
		backfilling:       map[string]bool{},
		lastErrLog:        map[string]time.Time{},
		backfillNotBefore: map[string]time.Time{},
		backfillFails:     map[string]int{},
	}
}

func TestUsageBackfillBackoffDelaySequence(t *testing.T) {
	want := []time.Duration{
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		16 * time.Minute,
		usageBackfillBackoffMax,
		usageBackfillBackoffMax,
	}
	for i, w := range want {
		if got := usageBackfillBackoffDelay(i + 1); got != w {
			t.Errorf("usageBackfillBackoffDelay(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestFetchNodeBucketsReturnsExplicitErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("server without herdr", func(t *testing.T) {
		h := &usageHub{db: newUsageTestDB(t), now: time.Now}
		_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, 0)
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("expected unavailable error, got %v", err)
		}
	})

	t.Run("unknown machine", func(t *testing.T) {
		herdr := &Herdr{
			local:  &Machine{ID: "", Name: "hub", Local: true, Online: true},
			remote: map[string]*Machine{},
		}
		h := &usageHub{s: &Server{herdr: herdr}, db: newUsageTestDB(t), now: newUsageSilentClock().Now}
		_, err := h.fetchNodeBuckets(ctx, "ghost", usageCursor{}, 0)
		if err == nil || !strings.Contains(err.Error(), "client") {
			t.Fatalf("expected client lookup error, got %v", err)
		}
	})

	t.Run("machine has no node client", func(t *testing.T) {
		h := usageHubWithNodeClient(t, nil, newUsageSilentClock())
		_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, 0)
		if err == nil || !strings.Contains(err.Error(), "no node API") {
			t.Fatalf("expected missing client error, got %v", err)
		}
	})

	t.Run("transport error", func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset by peer")
		})}
		h := usageHubWithNodeClient(t, client, newUsageSilentClock())
		_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{seq: 3, instanceID: "inst-old"}, 0)
		if err == nil || !strings.Contains(err.Error(), "request buckets") ||
			!strings.Contains(err.Error(), "connection reset by peer") {
			t.Fatalf("expected wrapped transport error, got %v", err)
		}
	})

	for _, code := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		code := code
		t.Run(fmt.Sprintf("non-200 status %d", code), func(t *testing.T) {
			client := fakeUsageNodeClient(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
			})
			h := usageHubWithNodeClient(t, client, newUsageSilentClock())
			_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, 0)
			want := fmt.Sprintf("unexpected status %d", code)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected error containing %q, got %v", want, err)
			}
		})
	}

	t.Run("response over 16MiB cap reported as truncation", func(t *testing.T) {
		client := fakeUsageNodeClient(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte("x"), usageMaxRespBytes+1))
		})
		h := usageHubWithNodeClient(t, client, newUsageSilentClock())
		_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, usageBackfillDays)
		want := fmt.Sprintf("exceeds %d-byte limit", usageMaxRespBytes)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected truncation error containing %q, got %v", want, err)
		}
	})

	t.Run("body exactly at cap passes size check to json", func(t *testing.T) {
		client := fakeUsageNodeClient(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte("z"), usageMaxRespBytes))
		})
		h := usageHubWithNodeClient(t, client, newUsageSilentClock())
		_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, 0)
		if err == nil || !strings.Contains(err.Error(), "decode buckets") {
			t.Fatalf("expected JSON decode error (cap boundary accepted), got %v", err)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		client := fakeUsageNodeClient(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("{not-json"))
		})
		h := usageHubWithNodeClient(t, client, newUsageSilentClock())
		_, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, 0)
		if err == nil || !strings.Contains(err.Error(), "decode buckets") {
			t.Fatalf("expected decode error, got %v", err)
		}
	})

	t.Run("success decodes and builds query", func(t *testing.T) {
		var lastQuery url.Values
		client := fakeUsageNodeClient(func(w http.ResponseWriter, r *http.Request) {
			lastQuery = r.URL.Query()
			resp := tokenBucketsResponse{
				InstanceID: "inst-b",
				Seq:        9,
				Buckets:    []usageBucket{{TS: 1796000000, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 10}},
			}
			_ = json.NewEncoder(w).Encode(resp)
		})
		h := usageHubWithNodeClient(t, client, newUsageSilentClock())

		out, err := h.fetchNodeBuckets(ctx, "node-b", usageCursor{seq: 4, instanceID: "inst-old"}, 0)
		if err != nil {
			t.Fatalf("incremental fetch: %v", err)
		}
		if out.Seq != 9 || out.InstanceID != "inst-b" || len(out.Buckets) != 1 {
			t.Fatalf("unexpected response: %+v", out)
		}
		if lastQuery.Get("since") != "4" || lastQuery.Get("instance") != "inst-old" {
			t.Fatalf("incremental query = %v, want since=4 instance=inst-old", lastQuery)
		}

		out, err = h.fetchNodeBuckets(ctx, "node-b", usageCursor{}, usageBackfillDays)
		if err != nil {
			t.Fatalf("backfill fetch: %v", err)
		}
		if out.Seq != 9 {
			t.Fatalf("backfill response seq = %d, want 9", out.Seq)
		}
		if lastQuery.Get("backfill_days") != "7" {
			t.Fatalf("backfill query = %v, want backfill_days=7", lastQuery)
		}
	})
}

func TestUsageSyncRemoteErrorLogThrottle(t *testing.T) {
	ctx := context.Background()
	clock := newUsageSilentClock()
	logBuf := captureUsageLogs(t)
	client := fakeUsageNodeClient(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	h := usageHubWithNodeClient(t, client, clock)

	h.syncRemote(ctx, "node-b", clock.Now())
	h.syncRemote(ctx, "node-b", clock.Now())
	lines := usageLogLines(logBuf)
	if len(lines) != 1 {
		t.Fatalf("log lines at fixed clock = %d, want 1 (per-machine 5m throttle): %q", len(lines), logBuf.String())
	}
	if !strings.Contains(lines[0], "node-b") || !strings.Contains(lines[0], "503") {
		t.Fatalf("throttled log line missing machine/status: %q", lines[0])
	}
	if cur := h.cursor("node-b"); cur.seq != 0 || cur.instanceID != "" {
		t.Fatalf("cursor advanced after fetch failure: %+v", cur)
	}

	clock.Advance(usageErrLogCooldown + time.Second)
	h.syncRemote(ctx, "node-b", clock.Now())
	if lines := usageLogLines(logBuf); len(lines) != 2 {
		t.Fatalf("log lines after cooldown = %d, want 2: %q", len(lines), logBuf.String())
	}
}

func TestUsageBackfillFailureBackoffThenRetrySuccess(t *testing.T) {
	ctx := context.Background()
	clock := newUsageSilentClock()
	logBuf := captureUsageLogs(t)
	var calls atomic.Int32
	client := fakeUsageNodeClient(func(w http.ResponseWriter, _ *http.Request) {
		if n := calls.Add(1); n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		resp := tokenBucketsResponse{
			Now:        clock.Now().Unix(),
			InstanceID: "inst-node-b",
			Seq:        1,
			Buckets: []usageBucket{{
				TS:        clock.Now().Truncate(time.Hour).Unix(),
				Step:      3600,
				Agent:     "claude",
				Model:     "claude-opus-4",
				Dir:       "/work/a",
				InTok:     123,
				OutTok:    45,
				CacheRead: 600,
				Req:       2,
			}},
			Dirs: []usageDirInfo{{Dir: "/work/a", Project: "git:github.com/acme/demo", Name: "demo", Place: "dev"}},
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode backfill response: %v", err)
		}
	})
	h := usageHubWithNodeClient(t, client, clock)
	key := usageBackfillPrefix + "node-b"

	// The first attempt runs synchronously and fails with 503, arming the
	// first exponential backoff (1m) with per-machine state.
	h.runBackfill(ctx, "node-b", key)
	if calls.Load() != 1 {
		t.Fatalf("node calls after first attempt = %d, want 1", calls.Load())
	}
	h.mu.Lock()
	fails := h.backfillFails["node-b"]
	until := h.backfillNotBefore["node-b"]
	h.mu.Unlock()
	if fails != 1 {
		t.Fatalf("backfill failure count = %d, want 1", fails)
	}
	if want := clock.Now().Add(usageBackfillBackoffBase); !until.Equal(want) {
		t.Fatalf("backoff until = %v, want %v", until, want)
	}
	if !strings.Contains(logBuf.String(), "503") {
		t.Fatalf("expected failure log containing status 503, got %q", logBuf.String())
	}

	// The maybeBackfill gate is evaluated synchronously: triggers inside the
	// backoff window (including a +30s tick) must not spawn another attempt,
	// so a broken node no longer burns a 45s request every collection minute.
	h.maybeBackfill(ctx, "node-b")
	h.maybeBackfill(ctx, "node-b")
	clock.Advance(30 * time.Second)
	h.maybeBackfill(ctx, "node-b")
	if calls.Load() != 1 {
		t.Fatalf("node calls while backoff armed = %d, want 1", calls.Load())
	}

	// Past the 1m backoff the scheduler spawns a retry; the node now answers
	// 200. Wait for the marker and cleared backoff state instead of a hook.
	clock.Advance(40 * time.Second) // total +70s since failure
	h.maybeBackfill(ctx, "node-b")
	waitFor(t, "backfill marker persisted and backoff state cleared", func() bool {
		v, done, err := h.db.GetMeta(ctx, key)
		if err != nil || !done || v == "" {
			return false
		}
		h.mu.Lock()
		cleared := h.backfillFails["node-b"] == 0 && h.backfillNotBefore["node-b"].IsZero()
		h.mu.Unlock()
		return cleared
	})
	if calls.Load() != 2 {
		t.Fatalf("node calls after retry = %d, want 2", calls.Load())
	}

	// The backfill marker is persisted and the rows landed; later triggers are
	// no-ops and never call the node.
	v, done, err := h.db.GetMeta(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !done || v == "" {
		t.Fatalf("backfill marker not set: done=%v value=%q", done, v)
	}
	var rows int
	if err := h.db.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM usage_buckets WHERE machine_id = 'node-b'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("persisted node-b bucket rows = %d, want 1", rows)
	}
	h.maybeBackfill(ctx, "node-b")
	if calls.Load() != 2 {
		t.Fatalf("node calls after marker = %d, want still 2", calls.Load())
	}
}

func TestUsageDBQueryErrorsThrottledAndCancelSilent(t *testing.T) {
	ctx := context.Background()
	clock := newUsageSilentClock()
	logBuf := captureUsageLogs(t)
	udb := newUsageTestDB(t)
	if err := udb.Close(); err != nil {
		t.Fatal(err)
	}
	h := &usageHub{
		db:                udb,
		now:               clock.Now,
		lastCursor:        map[string]usageCursor{},
		backfilling:       map[string]bool{},
		lastErrLog:        map[string]time.Time{},
		backfillNotBefore: map[string]time.Time{},
		backfillFails:     map[string]int{},
	}

	// Closed DB makes both aggregate queries fail; the local meter is absent so
	// queryRecentPerMinute still returns its local total (0).
	if got := h.queryRecentPerMinute(ctx, clock.Now(), nil); got != 0 {
		t.Fatalf("queryRecentPerMinute on closed db = %d, want 0", got)
	}
	if pace := h.TodayPace(ctx, clock.Now()); pace != nil {
		t.Fatalf("TodayPace on closed db = %+v, want nil", pace)
	}
	if lines := usageLogLines(logBuf); len(lines) != 2 {
		t.Fatalf("initial DB error log lines = %d, want 2: %q", len(lines), logBuf.String())
	}
	joined := logBuf.String()
	if !strings.Contains(joined, "query recent per-minute") ||
		!strings.Contains(joined, "query today pace") {
		t.Fatalf("missing expected DB log lines: %q", joined)
	}

	// Same clock: repeats for both keys are throttled.
	h.queryRecentPerMinute(ctx, clock.Now(), nil)
	h.TodayPace(ctx, clock.Now())
	if lines := usageLogLines(logBuf); len(lines) != 2 {
		t.Fatalf("throttled DB log lines = %d, want 2", len(lines))
	}

	// After the cooldown each key logs once more.
	clock.Advance(usageErrLogCooldown + time.Second)
	h.queryRecentPerMinute(ctx, clock.Now(), nil)
	h.TodayPace(ctx, clock.Now())
	if lines := usageLogLines(logBuf); len(lines) != 4 {
		t.Fatalf("DB log lines after cooldown = %d, want 4", len(lines))
	}

	// Canceled contexts (hub shutdown / client disconnect) must stay silent.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	h.queryRecentPerMinute(cancelCtx, clock.Now(), nil)
	if pace := h.TodayPace(cancelCtx, clock.Now()); pace != nil {
		t.Fatalf("TodayPace with canceled ctx = %+v, want nil", pace)
	}
	if lines := usageLogLines(logBuf); len(lines) != 4 {
		t.Fatalf("canceled-context log lines = %d, want still 4", len(lines))
	}

	// maybeBackfill marker read failures are throttled per machine as well.
	h.maybeBackfill(ctx, "node-b")
	h.maybeBackfill(ctx, "node-b")
	if lines := usageLogLines(logBuf); len(lines) != 5 {
		t.Fatalf("backfill marker error log lines = %d, want 5: %q", len(lines), logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "read backfill marker") {
		t.Fatalf("missing backfill marker log line: %q", logBuf.String())
	}
}
