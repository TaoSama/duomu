package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

// ---------------------------------------------------------------- helpers

func resetReleaseCache(t *testing.T) {
	t.Helper()
	old := releaseCache
	releaseCache = newReleasePageCache()
	t.Cleanup(func() { releaseCache = old })
	// Never read or forward this machine's real GitHub credentials in tests.
	setReleaseVar(t, &releaseTokenProvider, func(context.Context) (string, error) { return "", nil })
}

func setReleaseVar[T any](t *testing.T, dst *T, v T) {
	t.Helper()
	old := *dst
	*dst = v
	t.Cleanup(func() { *dst = old })
}

func useReleaseRepo(t *testing.T, base string) {
	t.Helper()
	setReleaseVar(t, &releaseRepoURL, strings.TrimSuffix(base, "/"))
}

func releaseReq(page string) *http.Request {
	target := "/api/releases"
	if page != "" {
		target += "?page=" + url.QueryEscape(page)
	}
	return httptest.NewRequest(http.MethodGet, target, nil)
}

func serveReleases(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

// ---------------------------------------------------------------- mapping/filter

const releaseFixtureJSON = `[
  {"tag_name":"v2026.1208.14","name":"标题 B","body":"# 更新\n- 第一项","published_at":"2026-12-08T10:00:00Z","draft":false,"prerelease":false},
  {"tag_name":"v2026.1208.13","name":null,"body":"","published_at":"2026-12-07T10:00:00Z","draft":false,"prerelease":false},
  {"tag_name":"v2026.1208.12","name":"草稿","body":"x","draft":true},
  {"tag_name":"v2026.1208.11","name":"预发布","body":"x","prerelease":true},
  {"tag_name":"android-v1.2.3","name":"安卓","body":"x"},
  {"tag_name":"v1.2","name":"两段版本"},
  {"tag_name":"v1.2.3.4","name":"四段版本"},
  {"tag_name":"v1.2.3-rc1","name":"后缀版本"},
  {"tag_name":"dev","name":"源码构建"}
]`

func TestReleasesMapAndFilter(t *testing.T) {
	resetReleaseCache(t)
	var gotPath string
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("anonymous request unexpectedly sent Authorization: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, releaseFixtureJSON)
	})
	useReleaseRepo(t, ts.URL)

	rec := httptest.NewRecorder()
	(&Server{}).getReleases(rec, releaseReq("1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/releases" {
		t.Fatalf("upstream path = %q, want /releases", gotPath)
	}

	var resp releasesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Page != 1 || resp.PageSize != releasesPageSize || resp.HasMore {
		t.Fatalf("page meta = %+v", resp)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("len(releases) = %d, want 2: %s", len(resp.Items), rec.Body.String())
	}
	first := resp.Items[0]
	if first.Tag != "v2026.1208.14" ||
		first.Body != "# 更新\n- 第一项" || first.PublishedAt != "2026-12-08T10:00:00Z" {
		t.Fatalf("first release mismatch: %+v", first)
	}
	if want := ts.URL + "/releases/tag/v2026.1208.14"; first.URL != want {
		t.Fatalf("url = %q, want %q", first.URL, want)
	}
	second := resp.Items[1]
	if second.Tag != "v2026.1208.13" {
		t.Fatalf("second release tag = %q", second.Tag)
	}
	if second.Body != "" {
		t.Fatalf("null body should map to empty string, got %q", second.Body)
	}

	// Empty filtered result must serialize as [] not null.
	rec2 := httptest.NewRecorder()
	ts2 := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"tag_name":"android-v9.9.9"},{"tag_name":"draft","draft":true}]`)
	})
	useReleaseRepo(t, ts2.URL)
	releaseCache = newReleasePageCache()
	(&Server{}).getReleases(rec2, releaseReq("1"))
	if rec2.Code != 200 {
		t.Fatalf("status = %d: %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), `"items":[]`) {
		t.Fatalf("filtered body should be [], got %s", rec2.Body.String())
	}
}

func TestReleasesFixedDefaults(t *testing.T) {
	if releasesCacheTTL != time.Hour {
		t.Fatalf("cache TTL = %v, want one hour", releasesCacheTTL)
	}
	if repo != "TaoSama/duomu" {
		t.Fatalf("repo = %q", repo)
	}
	if got := releasesListURL(); got != "https://api.github.com/repos/TaoSama/duomu/releases" {
		t.Fatalf("releasesListURL = %q", got)
	}
	if got := releaseTagURL("v2026.1208.14"); got != "https://github.com/TaoSama/duomu/releases/tag/v2026.1208.14" {
		t.Fatalf("fixed tag url = %q", got)
	}
}

// The rename-style replacement (releaseRepoURL pointing at a test server with
// an owner/repo prefix) is used verbatim, matching updates_test.go.
func TestReleasesListURLFollowsRepoBaseReplacement(t *testing.T) {
	setReleaseVar(t, &releaseRepoURL, "http://127.0.0.1:9/TaoSama/collie")
	if got := releasesListURL(); got != "http://127.0.0.1:9/TaoSama/collie/releases" {
		t.Fatalf("releasesListURL = %q", got)
	}
}

// ---------------------------------------------------------------- pagination

func TestReleasesPaginationHasMoreAndForwardedPage(t *testing.T) {
	resetReleaseCache(t)
	items := make([]string, releasesPageSize)
	for i := range items {
		items[i] = fmt.Sprintf(`{"tag_name":"v1.0.%d","name":"r%d"}`, i, i)
	}
	body := "[" + strings.Join(items, ",") + "]"

	var gotQuery atomic.Value // string
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery.Store(r.URL.RawQuery)
		w.Header().Set("Link", `<https://api.github.com/repos/TaoSama/duomu/releases?page=3>; rel="next", <https://api.github.com/repos/TaoSama/duomu/releases?page=10>; rel="last"`)
		fmt.Fprint(w, body)
	})
	useReleaseRepo(t, ts.URL)

	rec := httptest.NewRecorder()
	(&Server{}).getReleases(rec, releaseReq("2"))
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if q := gotQuery.Load().(string); !strings.Contains(q, "page=2") || !strings.Contains(q, "per_page=10") {
		t.Fatalf("upstream query = %q", q)
	}
	var resp releasesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Page != 2 || !resp.HasMore || len(resp.Items) != releasesPageSize {
		t.Fatalf("page2 meta = %+v", resp)
	}

	// Link header without rel=next (only last) -> no more, even on a full page.
	resetReleaseCache(t)
	tsLast := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<https://x/releases?page=10>; rel="last"`)
		fmt.Fprint(w, body)
	})
	useReleaseRepo(t, tsLast.URL)
	recLast := httptest.NewRecorder()
	(&Server{}).getReleases(recLast, releaseReq("1"))
	var lastResp releasesResponse
	json.Unmarshal(recLast.Body.Bytes(), &lastResp)
	if lastResp.HasMore {
		t.Fatalf("rel=last only must not imply has_more: %s", recLast.Body.String())
	}

	// No Link header: short page => no more.
	resetReleaseCache(t)
	tsShort := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"tag_name":"v1.0.0"}]`)
	})
	useReleaseRepo(t, tsShort.URL)
	recShort := httptest.NewRecorder()
	(&Server{}).getReleases(recShort, releaseReq("1"))
	var shortResp releasesResponse
	json.Unmarshal(recShort.Body.Bytes(), &shortResp)
	if shortResp.HasMore || len(shortResp.Items) != 1 {
		t.Fatalf("short page = %+v", shortResp)
	}
}

// ---------------------------------------------------------------- cache

func TestReleasesCachePerPageTTL(t *testing.T) {
	resetReleaseCache(t)
	var hits atomic.Int32
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `[{"tag_name":"v1.0.0"}]`)
	})
	useReleaseRepo(t, ts.URL)

	call := func(page string) int {
		rec := httptest.NewRecorder()
		(&Server{}).getReleases(rec, releaseReq(page))
		return rec.Code
	}
	if call("1") != 200 || call("1") != 200 {
		t.Fatal("first two page-1 calls should succeed")
	}
	if call("2") != 200 {
		t.Fatal("page 2 should succeed")
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream hits = %d, want 2 (page1 cached, page2 separate)", got)
	}

	// Within TTL page 1 stays cached.
	if call("1") != 200 || hits.Load() != 2 {
		t.Fatalf("page 1 should stay cached within TTL, hits=%d", hits.Load())
	}

	// Expire the TTL: a fresh fetch happens.
	setReleaseVar(t, &releasesCacheTTL, 20*time.Millisecond)
	time.Sleep(45 * time.Millisecond)
	if call("1") != 200 {
		t.Fatal("refetch after TTL failed")
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("upstream hits after expiry = %d, want 3", got)
	}
}

func TestReleasesCacheCoalescesConcurrentColdRequests(t *testing.T) {
	resetReleaseCache(t)
	var hits atomic.Int32
	started := make(chan struct{})
	var startOnce sync.Once
	gate := make(chan struct{})
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		startOnce.Do(func() { close(started) })
		<-gate
		fmt.Fprint(w, `[{"tag_name":"v1.0.0"}]`)
	})
	useReleaseRepo(t, ts.URL)

	const n = 8
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			(&Server{}).getReleases(rec, releaseReq("1"))
			codes[i] = rec.Code
		}(i)
	}
	<-started
	time.Sleep(60 * time.Millisecond) // let the followers park on inflight
	close(gate)
	wg.Wait()

	if got := hits.Load(); got != 1 {
		t.Fatalf("concurrent cold requests produced %d upstream hits, want 1", got)
	}
	for i, c := range codes {
		if c != 200 {
			t.Fatalf("goroutine %d status = %d", i, c)
		}
	}
}

func TestReleasesSharedRefreshOutlivesLeaderCancellation(t *testing.T) {
	cache := newReleasePageCache()
	started := make(chan struct{})
	gate := make(chan struct{})
	var hits atomic.Int32
	load := func(ctx context.Context, page int) (releasesResponse, error) {
		hits.Add(1)
		close(started)
		<-gate
		if err := ctx.Err(); err != nil {
			return releasesResponse{}, err
		}
		return releasesResponse{Page: page, Items: []Release{{Tag: "v1.0.0"}}}, nil
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, _, err := cache.get(leaderCtx, 1, load)
		leaderDone <- err
	}()
	<-started
	followerDone := make(chan error, 1)
	go func() {
		_, _, err := cache.get(context.Background(), 1, load)
		followerDone <- err
	}()
	time.Sleep(30 * time.Millisecond) // let the follower join the inflight call
	cancelLeader()
	close(gate)
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader refresh failed after browser cancellation: %v", err)
	}
	if err := <-followerDone; err != nil {
		t.Fatalf("follower inherited leader cancellation: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want one shared refresh", got)
	}
}

// ---------------------------------------------------------------- stale fallback

func TestReleasesRateLimitServesLastGoodPage(t *testing.T) {
	resetReleaseCache(t)
	setReleaseVar(t, &releaseTokenProvider, func(context.Context) (string, error) {
		return "fixture-rate-limit-token", nil
	})
	var fail atomic.Bool
	var hits atomic.Int32
	var gotAuth atomic.Value
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		if fail.Load() {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `[{"tag_name":"v1.0.0","name":"good"}]`)
	})
	useReleaseRepo(t, ts.URL)

	rec := httptest.NewRecorder()
	(&Server{}).getReleases(rec, releaseReq("1"))
	if rec.Code != 200 {
		t.Fatalf("prime status = %d: %s", rec.Code, rec.Body.String())
	}

	// Force the entry past its TTL without sleeping.
	releaseCache.mu.Lock()
	releaseCache.entries[1] = releaseCacheEntry{
		resp:    releasesResponse{Page: 1, Items: []Release{{Tag: "v1.0.0"}}},
		fetched: time.Now().Add(-time.Hour),
	}
	releaseCache.mu.Unlock()

	fail.Store(true)
	recStale := httptest.NewRecorder()
	(&Server{}).getReleases(recStale, releaseReq("1"))
	if recStale.Code != 200 {
		t.Fatalf("stale status = %d, want 200: %s", recStale.Code, recStale.Body.String())
	}
	var staleResp releasesResponse
	if err := json.Unmarshal(recStale.Body.Bytes(), &staleResp); err != nil {
		t.Fatal(err)
	}
	if !staleResp.Stale || len(staleResp.Items) != 1 || staleResp.Items[0].Tag != "v1.0.0" {
		t.Fatalf("stale payload wrong: %+v", staleResp)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits after stale refresh = %d, want 2", hits.Load())
	}
	if got := gotAuth.Load(); got != "Bearer fixture-rate-limit-token" {
		t.Fatalf("Authorization = %q", got)
	}

	// The renewed stale window serves without another upstream call.
	recAgain := httptest.NewRecorder()
	(&Server{}).getReleases(recAgain, releaseReq("1"))
	if recAgain.Code != 200 || hits.Load() != 2 {
		t.Fatalf("stale window should be cached: code=%d hits=%d", recAgain.Code, hits.Load())
	}

	// A page never fetched has no stale copy: explicit error.
	recMissing := httptest.NewRecorder()
	(&Server{}).getReleases(recMissing, releaseReq("2"))
	if recMissing.Code != 502 {
		t.Fatalf("missing page status = %d, want 502: %s", recMissing.Code, recMissing.Body.String())
	}
	if strings.Contains(recMissing.Body.String(), "匿名") {
		t.Fatalf("authenticated rate limit must not blame anonymous quota: %s", recMissing.Body.String())
	}
}

// ---------------------------------------------------------------- auth/routing

func TestRoutedReleasesRequiresAuthAndReturnsJSON(t *testing.T) {
	resetReleaseCache(t)
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"tag_name":"v2026.1208.14","name":"n","body":"b","published_at":"2026-12-08T00:00:00Z"}]`)
	})
	useReleaseRepo(t, ts.URL)

	h := (&Server{
		token: "test-tok",
		auths: &Auth{master: "test-tok"},
		web:   fstest.MapFS{"index.html": {Data: []byte("ok")}},
	}).Routes()

	recUnauth := httptest.NewRecorder()
	h.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/api/releases", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", recUnauth.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/releases?page=1", nil)
	req.Header.Set("Authorization", "Bearer test-tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authed status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Fatalf("cache-control = %q, want private", cc)
	}
	var resp releasesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 1 || resp.Items[0].Tag != "v2026.1208.14" {
		t.Fatalf("routed response = %+v", resp)
	}
}
