package duomu

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func writeSessionLookupFixture(t *testing.T, root, day, name string) string {
	t.Helper()
	dir := filepath.Join(root, "sessions", day[:4], day[5:7], day[8:10])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexSessionLogFindsNewestDatedRollout(t *testing.T) {
	root := t.TempDir()
	const id = "12345678-1234-1234-1234-123456789abc"
	writeSessionLookupFixture(t, root, "2025-01-01", "rollout-old-"+id+".jsonl")
	newest := writeSessionLookupFixture(t, root, "2026-12-09", "rollout-new-"+id+".jsonl")
	if got := codexSessionLog(root, id); got != newest {
		t.Fatalf("codexSessionLog = %q, want newest %q", got, newest)
	}
}

func TestWalkCodexDatedLogsPrunesAndStops(t *testing.T) {
	root := t.TempDir()
	writeSessionLookupFixture(t, root, "2026-12-04", "rollout-old.jsonl")
	writeSessionLookupFixture(t, root, "2026-12-05", "rollout-floor.jsonl")
	writeSessionLookupFixture(t, root, "2026-12-06", "rollout-new.jsonl")
	since := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var visited []string
	walkCodexDatedLogs(filepath.Join(root, "sessions"), since, func(path string, _ os.DirEntry) bool {
		visited = append(visited, filepath.Base(path))
		return true
	})
	want := []string{"rollout-new.jsonl", "rollout-floor.jsonl"}
	if !reflect.DeepEqual(visited, want) {
		t.Fatalf("visited = %v, want %v", visited, want)
	}
	visits := 0
	walkCodexDatedLogs(filepath.Join(root, "sessions"), time.Time{}, func(string, os.DirEntry) bool {
		visits++
		return false
	})
	if visits != 1 {
		t.Fatalf("early stop visited %d files", visits)
	}
}

func TestExplicitSessionLookupsSharePathCache(t *testing.T) {
	root := t.TempDir()
	claudePath := filepath.Join(root, "claude-cached.jsonl")
	codexPath := filepath.Join(root, "codex-cached.jsonl")
	for _, path := range []string{claudePath, codexPath} {
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const claudeID = "claude-shared-cache"
	const codexID = "codex-shared-cache"
	sessionLogs.Store(sessionLogCacheKey("claude", root, claudeID), claudePath)
	sessionLogs.Store(sessionLogCacheKey("codex", root, codexID), codexPath)
	s := &Server{}
	for _, tc := range []struct {
		kind, id, want string
		direct         func() string
	}{
		{"claude", claudeID, claudePath, func() string { return claudeSessionLog(root, claudeID) }},
		{"codex", codexID, codexPath, func() string { return codexSessionLog(root, codexID) }},
	} {
		if got := tc.direct(); got != tc.want {
			t.Fatalf("direct %s lookup = %q, want cached %q", tc.kind, got, tc.want)
		}
		if got := s.sessionLog(tc.kind, root, tc.id); got != tc.want {
			t.Fatalf("server %s lookup = %q, want cached %q", tc.kind, got, tc.want)
		}
	}
}

func TestSessionLogCacheRechecksMissingFiles(t *testing.T) {
	root := t.TempDir()
	const id = "cache-miss-after-delete"
	stale := filepath.Join(root, "stale.jsonl")
	if err := os.WriteFile(stale, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionLogs.Store(sessionLogCacheKey("codex", root, id), stale)
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	fresh := writeSessionLookupFixture(t, root, "2026-12-09", "rollout-fresh-"+id+".jsonl")
	if got := codexSessionLog(root, id); got != fresh {
		t.Fatalf("lookup after deletion = %q, want fresh %q", got, fresh)
	}
}

func TestSessionLogCacheConcurrentReaders(t *testing.T) {
	root := t.TempDir()
	const id = "concurrent-session-cache"
	want := writeSessionLookupFixture(t, root, "2026-12-09", "rollout-concurrent-"+id+".jsonl")
	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := codexSessionLog(root, id); got != want {
				errs <- got
			}
		}()
	}
	wg.Wait()
	close(errs)
	for got := range errs {
		t.Errorf("concurrent lookup = %q, want %q", got, want)
	}
}

func TestSessionLogCacheMissKeepsConcurrentUpdate(t *testing.T) {
	root := t.TempDir()
	const id = "concurrent-cache-update"
	key := sessionLogCacheKey("codex", root, id)
	stale := filepath.Join(root, "missing.jsonl")
	fresh := writeSessionLookupFixture(t, root, "2026-12-09", "rollout-fresh-"+id+".jsonl")
	sessionLogs.Store(key, stale)
	if got := cachedSessionLog("codex", root, id, func() string {
		sessionLogs.Store(key, fresh)
		return ""
	}); got != "" {
		t.Fatalf("failed lookup = %q, want empty", got)
	}
	if got, _ := sessionLogs.Load(key); got != fresh {
		t.Fatalf("cache after concurrent update = %v, want %q", got, fresh)
	}
}

func TestCodexSessionLogRequiresIDBoundary(t *testing.T) {
	root := t.TempDir()
	const id = "abc123"
	writeSessionLookupFixture(t, root, "2026-12-09", "rollout-partial-xxabc123.jsonl")
	if got := codexSessionLog(root, id); got != "" {
		t.Fatalf("partial ID suffix matched %q", got)
	}
	want := writeSessionLookupFixture(t, root, "2026-12-09", "rollout-exact-"+id+".jsonl")
	if got := codexSessionLog(root, id); got != want {
		t.Fatalf("exact ID lookup = %q, want %q", got, want)
	}
}

func TestCodexSessionLogPlainAndCompressedPriority(t *testing.T) {
	t.Run("plain wins over compressed fallback", func(t *testing.T) {
		root := t.TempDir()
		const id = "plain-before-compressed"
		plain := writeSessionLookupFixture(t, root, "2026-12-08", "rollout-old-"+id+".jsonl")
		writeSessionLookupFixture(t, root, "2026-12-09", "rollout-new-"+id+".jsonl"+codexZstSuffix)
		if got := codexSessionLog(root, id); got != plain {
			t.Fatalf("mixed lookup = %q, want plain %q", got, plain)
		}
	})
	t.Run("compressed fallback is returned", func(t *testing.T) {
		root := t.TempDir()
		const id = "compressed-only"
		compressed := writeSessionLookupFixture(t, root, "2026-12-09", "rollout-new-"+id+".jsonl"+codexZstSuffix)
		if got := codexSessionLog(root, id); got != compressed {
			t.Fatalf("compressed lookup = %q, want %q", got, compressed)
		}
	})
}

func TestSessionLogRejectsInvalidIDBeforeCache(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "cached.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"claude", "codex"} {
		for _, id := range []string{"", "bad*id", "bad/id", `bad\id`} {
			sessionLogs.Store(sessionLogCacheKey(kind, root, id), path)
			var got string
			if kind == "claude" {
				got = claudeSessionLog(root, id)
			} else {
				got = codexSessionLog(root, id)
			}
			if got != "" {
				t.Fatalf("%s invalid ID %q returned cached path %q", kind, id, got)
			}
		}
	}
}
