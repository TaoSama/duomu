package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Changelog page. The hub reads the fixed Duomu repository's GitHub Releases
// JSON API once per page and serves it to authenticated browsers. Caching
// keeps many open tabs from spending the anonymous GitHub quota (60 requests
// an hour per hub IP). Only stable "vX.Y.Z" tags are shown, which naturally
// leaves out the android-v* tags and every draft/prerelease.

const (
	releasesPageSize = 10  // fixed number of upstream releases asked per page
	releasesMaxPage  = 100 // bounded page number (1000 releases at 10/page)
	// CI opens the notes with this while they list commit titles, and replaces
	// them with proper copy within minutes (scripts/release-copy.mjs).
	releasePendingMarker = "<!-- duomu-release:pending -->"
)

var (
	releasesCacheTTL           = time.Hour
	releasesPendingTTL         = 5 * time.Minute
	releasesFetchTimeout       = 12 * time.Second
	releasesMaxBodyBytes int64 = 8 << 20 // release markdown is the bulk; 8 MiB is ample
	releaseTokenProvider       = githubReleaseToken
)

// githubReleaseToken uses standard GitHub environment credentials first, then
// the hub's existing gh login. No login is a valid anonymous configuration.
// Command output and stderr are never included in errors, logs or responses.
func githubReleaseToken(ctx context.Context) (string, error) {
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(key)); token != "" {
			return token, nil
		}
	}
	path, err := exec.LookPath("gh")
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("查找 GitHub CLI 失败: %w", err)
	}
	output, err := exec.CommandContext(ctx, path, "auth", "token", "--hostname", "github.com").Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// gh exits non-zero when this host has no GitHub login.
			return "", nil
		}
		return "", fmt.Errorf("读取 GitHub CLI 凭证失败: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

// releasesListURL maps the human repo base (releaseRepoURL, which tests swap
// for an httptest server) to the JSON API endpoint. The real base is
// github.com, whose /releases page is HTML; the JSON API lives at
// api.github.com/repos/<owner>/<repo>. A test base is used verbatim so the
// same releaseRepoURL replacement convention as updates.go applies.
func releasesListURL() string {
	base := releaseRepoURL
	if rest, ok := strings.CutPrefix(base, "https://github.com/"); ok {
		base = "https://api.github.com/repos/" + rest
	}
	return strings.TrimSuffix(base, "/") + "/releases"
}

// githubRelease is the subset of the GitHub Releases JSON the changelog uses.
type githubRelease struct {
	TagName     string `json:"tag_name"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
}

// Release is one changelog entry returned to the web app.
type Release struct {
	Tag         string `json:"tag"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	URL         string `json:"url"`
}

// releasesResponse is the GET /api/releases payload. The array key is "items"
// to match the changelog web page's contract.
type releasesResponse struct {
	Page     int       `json:"page"`
	PageSize int       `json:"page_size"`
	HasMore  bool      `json:"has_more"`
	Items    []Release `json:"items"`
	// Stale is set only when the upstream refresh failed and an older cached
	// page is served instead of an error.
	Stale bool `json:"stale,omitempty"`
}

// releaseFetchError carries a timeout flag for the handler's status code.
type releaseFetchError struct {
	timeout bool
	msg     string
}

func (e *releaseFetchError) Error() string { return e.msg }

// releaseTagURL is the fixed, safe page URL for a validated tag. parseVersion
// already restricted the tag to v + three numeric segments, so it cannot carry
// path traversal or an arbitrary host.
func releaseTagURL(tag string) string {
	return releaseRepoURL + "/releases/tag/" + tag
}

// visibleRelease keeps only published stable releases.
func visibleRelease(r githubRelease) bool {
	if r.Draft || r.Prerelease {
		return false
	}
	return parseVersion(r.TagName) != nil
}

// mapReleases filters and maps raw GitHub items into API entries.
func mapReleases(items []githubRelease) []Release {
	out := make([]Release, 0, len(items))
	for _, r := range items {
		if !visibleRelease(r) {
			continue
		}
		out = append(out, Release{
			Tag:         r.TagName,
			Body:        r.Body,
			PublishedAt: r.PublishedAt,
			URL:         releaseTagURL(r.TagName),
		})
	}
	return out
}

// hasNextLink reports whether a GitHub Link header advertises rel="next".
func hasNextLink(link string) bool {
	for _, part := range strings.Split(link, ",") {
		if strings.Contains(part, `rel="next"`) {
			return true
		}
	}
	return false
}

// releaseHasMore decides whether another upstream page exists. The Link header
// is authoritative when present; without it (plain test servers) a full page
// is the conservative signal that more may follow.
func releaseHasMore(link string, rawCount int) bool {
	if link != "" {
		return hasNextLink(link)
	}
	return rawCount >= releasesPageSize
}

// parseReleasesPage validates the page query parameter. An empty value means
// page 1; invalid or out-of-bound values return a Chinese error message.
func parseReleasesPage(raw string) (int, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 1, ""
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, "page 必须是正整数"
	}
	if n > releasesMaxPage {
		return 0, fmt.Sprintf("page 超出范围（1–%d）", releasesMaxPage)
	}
	return n, ""
}

// fetchReleasePage asks GitHub for one page, bounds the response, and maps it.
func fetchReleasePage(ctx context.Context, page int) (releasesResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, releasesFetchTimeout)
	defer cancel()

	u := releasesListURL() + "?per_page=" + strconv.Itoa(releasesPageSize) +
		"&page=" + strconv.Itoa(page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return releasesResponse{}, &releaseFetchError{msg: "构造 Release 请求失败：" + err.Error()}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "duomu-hub")
	token, err := releaseTokenProvider(ctx)
	if err != nil {
		return releasesResponse{}, &releaseFetchError{
			timeout: errors.Is(err, context.DeadlineExceeded),
			msg:     "读取 GitHub 凭证失败，请稍后重试",
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return releasesResponse{}, &releaseFetchError{timeout: true, msg: "获取更新日志超时，请稍后重试"}
		}
		return releasesResponse{}, &releaseFetchError{msg: "无法连接 GitHub：" + err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return releasesResponse{}, &releaseFetchError{
			msg: "获取 GitHub Releases 失败：" + marketHTTPError(resp, token == "").Error(),
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, releasesMaxBodyBytes+1))
	if err != nil {
		return releasesResponse{}, &releaseFetchError{msg: "读取 Release 响应失败：" + err.Error()}
	}
	if int64(len(raw)) > releasesMaxBodyBytes {
		return releasesResponse{}, &releaseFetchError{
			msg: fmt.Sprintf("Release 响应超过 %d 字节上限", releasesMaxBodyBytes),
		}
	}

	var items []githubRelease
	if err := json.Unmarshal(raw, &items); err != nil {
		return releasesResponse{}, &releaseFetchError{msg: "解析 Release 响应失败：" + err.Error()}
	}

	return releasesResponse{
		Page:     page,
		PageSize: releasesPageSize,
		HasMore:  releaseHasMore(resp.Header.Get("Link"), len(items)),
		Items:    mapReleases(items),
	}, nil
}

// ----------------------------------------------------------------- per-page cache

type releaseCacheEntry struct {
	resp    releasesResponse
	fetched time.Time
	stale   bool
}

type releaseCall struct {
	done  chan struct{}
	resp  releasesResponse
	stale bool
	err   error
}

func (e releaseCacheEntry) ttl() time.Duration {
	for _, item := range e.resp.Items {
		if strings.HasPrefix(item.Body, releasePendingMarker) {
			return releasesPendingTTL
		}
	}
	return releasesCacheTTL
}

// releasePageCache stores one entry per page. The inflight map coalesces
// concurrent requests for the same cold page so a browser burst costs one
// upstream call.
type releasePageCache struct {
	mu       sync.Mutex
	entries  map[int]releaseCacheEntry
	inflight map[int]*releaseCall
}

var releaseCache = newReleasePageCache()

func newReleasePageCache() *releasePageCache {
	return &releasePageCache{
		entries:  map[int]releaseCacheEntry{},
		inflight: map[int]*releaseCall{},
	}
}

// get returns the cached page when fresh, coalesces a concurrent refresh, or
// fetches through load. A failed refresh with a last-good entry serves that
// entry as stale and renews its window so an outage does not turn every
// browser request into an upstream call.
func (c *releasePageCache) get(ctx context.Context, page int, load func(context.Context, int) (releasesResponse, error)) (releasesResponse, bool, error) {
	c.mu.Lock()
	if e, ok := c.entries[page]; ok && time.Now().Sub(e.fetched) < e.ttl() {
		c.mu.Unlock()
		return e.resp, e.stale, nil
	}
	if call, ok := c.inflight[page]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return releasesResponse{}, false, ctx.Err()
		}
		return call.resp, call.stale, call.err
	}
	call := &releaseCall{done: make(chan struct{})}
	c.inflight[page] = call
	c.mu.Unlock()

	// One upstream refresh belongs to all waiting requests. A browser leaving
	// the page must not cancel the result for every other tab; the loader still
	// applies its own bounded timeout.
	resp, err := load(context.WithoutCancel(ctx), page)

	c.mu.Lock()
	delete(c.inflight, page)
	switch {
	case err == nil:
		c.entries[page] = releaseCacheEntry{resp: resp, fetched: time.Now()}
		call.resp = resp
	default:
		if old, ok := c.entries[page]; ok {
			old.fetched = time.Now()
			old.stale = true
			c.entries[page] = old
			call.resp, call.stale = old.resp, true
		} else {
			call.err = err
		}
	}
	close(call.done)
	c.mu.Unlock()

	return call.resp, call.stale, call.err
}

// getReleases serves GET /api/releases?page=N (auth required by the route).
func (s *Server) getReleases(w http.ResponseWriter, r *http.Request) {
	page, bad := parseReleasesPage(r.URL.Query().Get("page"))
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": bad})
		return
	}
	resp, stale, err := releaseCache.get(r.Context(), page, fetchReleasePage)
	if err != nil {
		code := http.StatusBadGateway
		var fe *releaseFetchError
		if errors.As(err, &fe) && fe.timeout {
			code = http.StatusGatewayTimeout
		}
		log.Printf("releases: page %d: %v", page, err)
		writeJSON(w, code, map[string]any{"error": err.Error()})
		return
	}
	if stale {
		resp.Stale = true
	}
	// The hub caches each page for an hour; browsers only keep a brief copy.
	w.Header().Set("Cache-Control", "private, max-age=300")
	writeJSON(w, http.StatusOK, resp)
}
