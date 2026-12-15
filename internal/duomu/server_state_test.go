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
