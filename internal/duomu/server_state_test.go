package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTasksVersionStream(t *testing.T, url, token string) <-chan string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		t.Fatalf("SSE returned %s", res.Status)
	}
	ch := make(chan string, 16)
	go func() {
		defer close(ch)
		reader := bufio.NewReader(res.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if line != "event: tasks-version\n" {
				continue
			}
			dataLine, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			raw := strings.TrimSpace(strings.TrimPrefix(dataLine, "data:"))
			var val string
			if err := json.Unmarshal([]byte(raw), &val); err != nil {
				return
			}
			select {
			case ch <- val:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

func TestStreamStateEmitsTasksVersionOnAPIAndDiskChanges(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	srv := httptest.NewServer(sp.s.Routes())
	t.Cleanup(srv.Close)

	versions := openTasksVersionStream(t, srv.URL, sp.s.token)
	waitVersion := func(timeout time.Duration, prev string) string {
		t.Helper()
		deadline := time.After(timeout)
		for {
			select {
			case v, ok := <-versions:
				if !ok {
					t.Fatal("SSE closed unexpectedly")
				}
				if v != prev {
					return v
				}
			case <-deadline:
				t.Fatalf("timed out waiting for tasks-version change after %s (prev=%q)", timeout, prev)
			}
		}
	}

	// Initial snapshot emits once.
	v0 := waitVersion(2*time.Second, "")

	// No change must not re-emit tasks-version over a quiet tick.
	select {
	case extra := <-versions:
		t.Fatalf("unexpected duplicate tasks-version %q without changes", extra)
	case <-time.After(1200 * time.Millisecond):
	}

	// 1. superSaveMemory("tasks/foo.md") emits within 500ms.
	res := call(http.MethodPost, "/api/super/memory", map[string]any{
		"path": "tasks/foo.md",
		"text": "# foo\n",
	})
	if res.Code != http.StatusOK {
		t.Fatalf("superSaveMemory status=%d body=%s", res.Code, res.Body.String())
	}
	v1 := waitVersion(500*time.Millisecond, v0)

	// 2. saveTaskLocked emits within 500ms.
	sp.mu.Lock()
	err := sp.saveTaskLocked(&TaskFollowup{Path: "tasks/foo.md", Status: "work"}, nil, nil, nil)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	v2 := waitVersion(500*time.Millisecond, v1)

	// 3. Direct disk move into tasks/done/ emits within 1.5s via the 500ms stat digest.
	doneDir := filepath.Join(sp.memDir(), "tasks", "done")
	if err := os.MkdirAll(doneDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(
		filepath.Join(sp.memDir(), "tasks", "foo.md"),
		filepath.Join(doneDir, "foo.md"),
	); err != nil {
		t.Fatal(err)
	}
	_ = waitVersion(1500*time.Millisecond, v2)
}

func TestStreamStateEmitsTasksVersionOnGoalFileChanges(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	srv := httptest.NewServer(sp.s.Routes())
	t.Cleanup(srv.Close)

	split := func(v string) (tasksPart, goalsPart string) {
		t.Helper()
		p, g, ok := strings.Cut(v, "|")
		if !ok || p == "" || g == "" {
			t.Fatalf("tasks-version %q missing tasks|goals separator", v)
		}
		return p, g
	}

	versions := openTasksVersionStream(t, srv.URL, sp.s.token)
	waitVersion := func(timeout time.Duration, prev string) string {
		t.Helper()
		deadline := time.After(timeout)
		for {
			select {
			case v, ok := <-versions:
				if !ok {
					t.Fatal("SSE closed unexpectedly")
				}
				if v != prev {
					return v
				}
			case <-deadline:
				t.Fatalf("timed out waiting for tasks-version change after %s (prev=%q)", timeout, prev)
			}
		}
	}

	v0 := waitVersion(2*time.Second, "")
	t0, g0 := split(v0)

	// 1. API save of okr.md changes ONLY the goals part within 500ms.
	res := call(http.MethodPost, "/api/super/memory", map[string]any{
		"path": "okr.md",
		"text": "## O1\n- [~] **Alpha**：50%\n",
	})
	if res.Code != http.StatusOK {
		t.Fatalf("superSaveMemory(okr.md) status=%d body=%s", res.Code, res.Body.String())
	}
	v1 := waitVersion(500*time.Millisecond, v0)
	t1, g1 := split(v1)
	if t1 != t0 || g1 == g0 {
		t.Fatalf("okr.md API save: got %q -> %q, want tasks unchanged and goals changed", v0, v1)
	}

	// 2. Unrelated tasks/foo.md save changes ONLY the tasks part.
	res = call(http.MethodPost, "/api/super/memory", map[string]any{
		"path": "tasks/foo.md",
		"text": "# foo\n",
	})
	if res.Code != http.StatusOK {
		t.Fatalf("superSaveMemory(tasks/foo.md) status=%d body=%s", res.Code, res.Body.String())
	}
	v2 := waitVersion(500*time.Millisecond, v1)
	t2, g2 := split(v2)
	if t2 == t1 || g2 != g1 {
		t.Fatalf("tasks/foo.md API save: got %q -> %q, want tasks changed and goals unchanged", v1, v2)
	}

	// 3. Direct disk edit to okr.md changes ONLY the goals part within 1.5s.
	okrPath := filepath.Join(sp.memDir(), "okr.md")
	if err := os.WriteFile(okrPath, []byte("## O1\n- [~] **Alpha**：75% edited on disk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v3 := waitVersion(1500*time.Millisecond, v2)
	t3, g3 := split(v3)
	if t3 != t2 || g3 == g2 {
		t.Fatalf("okr.md disk edit: got %q -> %q, want tasks unchanged and goals changed", v2, v3)
	}

	// 4. Atomic replace of okr.md changes ONLY the goals part within 1.5s.
	tmpPath := filepath.Join(sp.memDir(), "okr.md.tmp")
	if err := os.WriteFile(tmpPath, []byte("## O1\n- [x] **Alpha**：100% atomic replace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, okrPath); err != nil {
		t.Fatal(err)
	}
	v4 := waitVersion(1500*time.Millisecond, v3)
	t4, g4 := split(v4)
	if t4 != t3 || g4 == g3 {
		t.Fatalf("okr.md atomic replace: got %q -> %q, want tasks unchanged and goals changed", v3, v4)
	}

	// 5. API delete of okr.md changes ONLY the goals part within 500ms.
	res = call(http.MethodPost, "/api/super/memory/delete", map[string]any{"path": "okr.md"})
	if res.Code != http.StatusOK {
		t.Fatalf("superDeleteMemory(okr.md) status=%d body=%s", res.Code, res.Body.String())
	}
	v5 := waitVersion(500*time.Millisecond, v4)
	t5, g5 := split(v5)
	if t5 != t4 || g5 == g4 {
		t.Fatalf("okr.md API delete: got %q -> %q, want tasks unchanged and goals changed", v4, v5)
	}
}
