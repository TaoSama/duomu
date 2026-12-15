package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExtMarketETagNotModifiedSkipsIndex(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	var indexCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/HEAD"):
			if got := r.Header.Get("If-None-Match"); got != `"commit-v1"` {
				t.Errorf("If-None-Match: %q", got)
			}
			w.WriteHeader(http.StatusNotModified)
		case strings.HasSuffix(r.URL.Path, "/contents/collie-marketplace.json"):
			indexCalls.Add(1)
			t.Error("304 must not download the index")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := marketAPI
	marketAPI = server.URL
	defer func() { marketAPI = old }()
	m := ExtMarket{Repo: "owner/repo", ETag: `"commit-v1"`, Commit: "abc", Checked: time.Now().Add(-time.Hour),
		Index: []MarketEntry{{ID: "tool", Path: "tool", Version: "1.0.0"}}, FailCount: 3, NextCheckAt: time.Now().Add(time.Hour)}
	before := m.Checked
	h.readIndex(context.Background(), &m)
	if m.Error != "" || !m.Checked.After(before) || m.FailCount != 0 || !m.NextCheckAt.IsZero() {
		t.Fatalf("304 state: %+v", m)
	}
	if len(m.Index) != 1 || m.Commit != "abc" || indexCalls.Load() != 0 {
		t.Fatalf("304 discarded cached index: %+v calls=%d", m, indexCalls.Load())
	}
}

func TestExtMarketSameCommitSkipsIndexAndRefreshesETag(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	var indexCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/HEAD"):
			w.Header().Set("ETag", `"new-validator"`)
			fmt.Fprint(w, "abc")
		case strings.HasSuffix(r.URL.Path, "/contents/collie-marketplace.json"):
			indexCalls.Add(1)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := marketAPI
	marketAPI = server.URL
	defer func() { marketAPI = old }()
	m := ExtMarket{Repo: "owner/repo", Commit: "abc", Index: []MarketEntry{{ID: "tool", Path: "tool", Version: "1.0.0"}}}
	h.readIndex(context.Background(), &m)
	if m.Error != "" || m.ETag != `"new-validator"` || indexCalls.Load() != 0 {
		t.Fatalf("same commit state: %+v calls=%d", m, indexCalls.Load())
	}
}

func TestExtMarketRateLimitAndFailureBackoff(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	var status atomic.Int32
	status.Store(http.StatusTooManyRequests)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()
	old := marketAPI
	marketAPI = server.URL
	defer func() { marketAPI = old }()
	m := ExtMarket{Repo: "owner/repo"}
	h.readIndex(context.Background(), &m)
	if m.FailCount != 1 || !m.RateLimitReset.Equal(reset) {
		t.Fatalf("rate limit state: %+v", m)
	}
	delay := m.NextCheckAt.Sub(reset)
	if delay < 30*time.Second || delay > 120*time.Second {
		t.Fatalf("rate-limit jitter outside bounds: %s", delay)
	}

	status.Store(http.StatusInternalServerError)
	m.NextCheckAt = time.Time{}
	h.readIndex(context.Background(), &m)
	if m.FailCount != 2 {
		t.Fatalf("failure count: %+v", m)
	}
	delay = time.Until(m.NextCheckAt)
	if delay < 12*time.Minute || delay > 18*time.Minute {
		t.Fatalf("second failure should back off around 15m: %s", delay)
	}
}

func TestExtMarketAutomaticRefreshHonorsNextCheck(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	old := marketAPI
	marketAPI = server.URL
	defer func() { marketAPI = old }()
	next := time.Now().Add(time.Hour)
	if err := h.saveMarkets([]ExtMarket{{Repo: "owner/repo", NextCheckAt: next}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.refreshMarketsAutomatic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("backoff window made %d requests", calls.Load())
	}
}

func TestExtMarketManualChecksCoalesce(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	if err := h.saveMarkets([]ExtMarket{{Repo: "owner/repo"}}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/HEAD"):
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			fmt.Fprint(w, "abc")
		case strings.HasSuffix(r.URL.Path, "/contents/collie-marketplace.json"):
			fmt.Fprint(w, `{"extensions":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := marketAPI
	marketAPI = server.URL
	defer func() { marketAPI = old }()

	firstDone := make(chan error, 1)
	go func() {
		_, err := h.checkMarkets(context.Background())
		firstDone <- err
	}()
	<-started
	secondStarted := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		close(secondStarted)
		_, err := h.checkMarkets(context.Background())
		secondDone <- err
	}()
	<-secondStarted
	time.Sleep(20 * time.Millisecond)
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("duplicate manual check fetched %d times", got)
	}
}
