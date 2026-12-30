package duomu

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestExtMarketAnonymousQuota(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Minute)
	for _, tc := range []struct {
		name      string
		status    int
		remaining string
		reset     string
		token     string
		want      string
	}{
		{"forbidden", 403, "0", strconv.FormatInt(reset.Unix(), 10), "", "GitHub 匿名额度用完，约 " + reset.Format("15:04") + " 恢复"},
		{"too many requests", 429, "0", strconv.FormatInt(reset.Unix(), 10), "", "GitHub 匿名额度用完，约 " + reset.Format("15:04") + " 恢复"},
		{"missing reset", 429, "0", "", "", "GitHub 匿名额度用完，请稍后重试"},
		{"other forbidden", 403, "5", "", "", "403 Forbidden"},
		{"authenticated", 403, "0", "", "test-token", "403 Forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Remaining", tc.remaining)
				w.Header().Set("X-RateLimit-Reset", tc.reset)
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(server.Close)
			_, err := marketGET(context.Background(), server.URL, "", tc.token, 1024)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
}

func TestExtMarketPublicRelease(t *testing.T) {
	payload := string(makeTgz(t, tarEntry{name: "bin/run", body: "example", mode: 0o755}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("direct download sent authorization")
		}
		switch r.URL.Path {
		case "/example/tools/releases/download/v1/example.tar.gz":
			http.Redirect(w, r, "/blob", http.StatusFound)
		case "/blob":
			if _, err := io.WriteString(w, payload); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected download path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	oldWeb := marketWeb
	marketWeb = server.URL
	t.Cleanup(func() { marketWeb = oldWeb })
	pkg := &MarketPackage{URL: "release:v1/example.tar.gz", Size: int64(len(payload)), SHA256: sha256Hex([]byte(payload))}
	home := t.TempDir()
	dst := t.TempDir()
	if err := downloadMarketRelease(context.Background(), home, "example/tools", "", pkg, dst); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, dst, "bin/run"); string(got) != "example" {
		t.Fatalf("public release: %q", got)
	}
	pkg.SHA256 = strings.Repeat("0", 64)
	if err := downloadMarketRelease(context.Background(), home, "example/tools", "", pkg, t.TempDir()); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("wrong checksum: %v", err)
	}
	pkg.SHA256 = sha256Hex([]byte(payload))
	pkg.Size++
	if err := downloadMarketRelease(context.Background(), home, "example/tools", "", pkg, t.TempDir()); err == nil || !strings.Contains(err.Error(), "字节") {
		t.Fatalf("wrong size: %v", err)
	}
}
