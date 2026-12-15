package duomu

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestModelCatalogRefreshKeepsLastAgyList(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "agy")
	oldBin, hadBin := binCache.Swap("agy", bin)
	oldVariants := agyKnownVariants()
	t.Cleanup(func() {
		if hadBin {
			binCache.Store("agy", oldBin)
		} else {
			binCache.Delete("agy")
		}
		agyListCache.Lock()
		agyListCache.list = oldVariants
		agyListCache.Unlock()
	})
	setProbe := func(script string) {
		t.Helper()
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{home: home}
	read := func(s *Server, query string) ModelInfo {
		t.Helper()
		rec := httptest.NewRecorder()
		s.listModels(rec, httptest.NewRequest("GET", "/api/models?"+query, nil))
		var info ModelInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); rec.Code != 200 || err != nil {
			t.Fatalf("model response %d, %q: %v", rec.Code, rec.Body, err)
		}
		return info
	}
	setProbe("exit 1")
	if got := read(s, "kind=agy"); !got.Stale || got.Cached || got.Models == nil || len(got.Models) != 0 {
		t.Fatalf("first failure should give a retryable empty catalog: %+v", got)
	}
	setProbe("printf '\\033[36mgemini-test-low\\033[0m  Gemini Test (Low)\\r\\n'")
	if got := read(s, "kind=agy"); got.Stale || len(got.Models) != 1 || got.Models[0].ID != "gemini-test" {
		t.Fatalf("ordinary request after initial failure: %+v", got)
	}
	setProbe("exit 0") // Empty successful output is also a failed discovery.
	if got := read(s, "kind=agy&refresh=1"); !got.Stale || !got.Cached || len(got.Models) != 1 || got.Models[0].ID != "gemini-test" {
		t.Fatalf("failed refresh: %+v", got)
	}
	if got := agyKnownVariants(); len(got) != 1 || got[0].ID != "gemini-test-low" {
		t.Fatalf("launch-time variant list lost: %+v", got)
	}
	if got := read(&Server{home: home}, "kind=agy"); !got.Stale || got.Cached || len(got.Models) != 0 {
		t.Fatalf("unrelated server should not inherit a cached catalog: %+v", got)
	}
	if got := read(s, "kind=claude"); got.Stale || len(got.Models) == 0 {
		t.Fatalf("agy failures should not affect Claude: %+v", got)
	}
	setProbe("printf 'gemini-next-high\\tGemini Next (High)\\n'")
	if got := read(s, "kind=agy"); got.Stale || got.Cached || len(got.Models) != 1 || got.Models[0].ID != "gemini-next" {
		t.Fatalf("ordinary request after failed refresh should re-probe: %+v", got)
	}
}

func TestModelCatalogSharesProbeAcrossCanceledWaiters(t *testing.T) {
	c := &modelCache{}
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	probeDone := make(chan error, 1)
	go func() {
		_, err := c.get(request, "codex", false, func(ctx context.Context) (*ModelInfo, bool) {
			close(started)
			<-release
			return &ModelInfo{Models: []ModelOpt{{ID: "model-one"}}}, ctx.Err() == nil
		})
		probeDone <- err
	}()
	<-started
	cancel()
	if err := <-probeDone; err != context.Canceled {
		t.Fatal(err)
	}
	unexpected := make(chan struct{}, 1)
	noProbe := func(context.Context) (*ModelInfo, bool) {
		unexpected <- struct{}{}
		return &ModelInfo{}, false
	}
	if _, err := c.get(request, "codex", true, noProbe); err != context.Canceled {
		t.Fatal(err)
	}
	close(release)
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	info, err := c.get(ctx, "codex", false, noProbe)
	if err != nil || info.Stale || len(info.Models) != 1 || info.Models[0].ID != "model-one" {
		t.Fatalf("shared probe result: %+v, %v", info, err)
	}
	if len(unexpected) > 0 {
		t.Fatal("started a second probe for the same kind")
	}
}
