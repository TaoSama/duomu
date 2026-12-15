package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestGithubReleaseTokenSources(t *testing.T) {
	writeGH := func(t *testing.T, script string) {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "gh")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")
	}

	t.Run("GH_TOKEN takes precedence", func(t *testing.T) {
		t.Setenv("GH_TOKEN", " fixture-gh-token ")
		t.Setenv("GITHUB_TOKEN", "other-token")
		got, err := githubReleaseToken(context.Background())
		if err != nil || got != "fixture-gh-token" {
			t.Fatalf("token = %q, err = %v", got, err)
		}
	})
	t.Run("GITHUB_TOKEN fallback", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "fixture-github-token")
		got, err := githubReleaseToken(context.Background())
		if err != nil || got != "fixture-github-token" {
			t.Fatalf("token = %q, err = %v", got, err)
		}
	})
	t.Run("existing gh login", func(t *testing.T) {
		writeGH(t, `[ "$*" = "auth token --hostname github.com" ] || exit 9
printf 'fixture-cli-token\n'`)
		got, err := githubReleaseToken(context.Background())
		if err != nil || got != "fixture-cli-token" {
			t.Fatalf("token = %q, err = %v", got, err)
		}
	})
	t.Run("gh logged out falls back to anonymous", func(t *testing.T) {
		writeGH(t, "exit 1")
		got, err := githubReleaseToken(context.Background())
		if err != nil || got != "" {
			t.Fatalf("token = %q, err = %v", got, err)
		}
	})
	t.Run("gh absent falls back to anonymous", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")
		got, err := githubReleaseToken(context.Background())
		if err != nil || got != "" {
			t.Fatalf("token = %q, err = %v", got, err)
		}
	})
}

func TestReleasesSendsConfiguredTokenAndCachesIt(t *testing.T) {
	resetReleaseCache(t)
	var providerCalls atomic.Int32
	setReleaseVar(t, &releaseTokenProvider, func(context.Context) (string, error) {
		providerCalls.Add(1)
		return "fixture-request-token", nil
	})
	var gotAuth atomic.Value
	var hits atomic.Int32
	ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		fmt.Fprint(w, `[{"tag_name":"v1.0.0"}]`)
	})
	useReleaseRepo(t, ts.URL)

	for range 2 {
		rec := httptest.NewRecorder()
		(&Server{}).getReleases(rec, releaseReq("1"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
	}
	if got := gotAuth.Load(); got != "Bearer fixture-request-token" {
		t.Fatalf("Authorization = %q", got)
	}
	if hits.Load() != 1 || providerCalls.Load() != 1 {
		t.Fatalf("hits = %d, token lookups = %d; want one upstream fetch", hits.Load(), providerCalls.Load())
	}
}
