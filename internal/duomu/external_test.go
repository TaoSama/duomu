package duomu

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestParseEtime(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"05:07":      5*time.Minute + 7*time.Second,
		"01:06:25":   time.Hour + 6*time.Minute + 25*time.Second,
		"2-03:00:01": 51*time.Hour + time.Second,
	} {
		if got := parseEtime(in); got != want {
			t.Errorf("%s: %v, want %v", in, got, want)
		}
	}
}

func TestProgName(t *testing.T) {
	for want, args := range map[string][]string{
		"claude": {"/Users/x/.local/bin/claude", "--resume", "id"},
		"codex":  {"node", "/usr/lib/node_modules/@openai/codex/bin/codex.js"},
		"zsh":    {"-zsh"},
	} {
		if got := progName(args); got != want {
			t.Errorf("%v: %q, want %q", args, got, want)
		}
	}
}

type externalStreamRecorder struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (w externalStreamRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.onFlush()
}

func testExternalStream(t *testing.T, e *External, timeout time.Duration, onFlush func(string, func(...*External), context.CancelFunc)) string {
	t.Helper()
	externalCache.Lock()
	oldList, oldAt := externalCache.list, externalCache.at
	externalCache.Unlock()
	defer func() {
		externalCache.Lock()
		externalCache.list, externalCache.at = oldList, oldAt
		externalCache.Unlock()
	}()
	cache := func(sessions ...*External) {
		externalCache.Lock()
		externalCache.list = append([]*External{}, sessions...)
		externalCache.at = time.Now().Add(timeout)
		externalCache.Unlock()
	}
	cache(e)

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/external/"+e.ID+"/chat", nil).WithContext(ctx)
	req.SetPathValue("id", e.ID)
	w := httptest.NewRecorder()
	(&Server{}).streamExternal(externalStreamRecorder{w, func() {
		onFlush(w.Body.String(), cache, cancel)
	}}, req)
	return w.Body.String()
}

func TestExternalTranscriptRecovers(t *testing.T) {
	for _, missingPath := range []bool{true, false} {
		name, waiting := "read failure", "event: load-error"
		if missingPath {
			name, waiting = "missing source", `data: {"structured":false}`
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				e := &External{ID: "cc-recover", desktop: true, format: "claude"}
				if !missingPath {
					e.path = filepath.Join(dir, "missing.jsonl")
				}
				next := *e
				next.path = filepath.Join(dir, "recovered.jsonl")
				// Change paths just before the old one reaches its limit. Fail once
				// on the new path before the file becomes readable.
				limit := externalTranscriptMaxErrors - 1
				ready := false
				body := testExternalStream(t, e, (externalTranscriptMaxErrors+1)*externalTranscriptRetry, func(body string, cache func(...*External), cancel context.CancelFunc) {
					failures := strings.Count(body, "event: load-error")
					if strings.Contains(body, "event: patch") {
						cancel()
					}
					if ready {
						return
					}
					switch {
					case missingPath && strings.Contains(body, waiting), !missingPath && failures == limit+1:
						if err := os.WriteFile(next.path, []byte(`{"type":"user","message":{"role":"user","content":"recovered transcript"}}`+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
						ready = true
						cache(&next)
					case !missingPath && failures == limit:
						cache(&next)
					}
				})
				patch := strings.Index(body, "event: patch")
				if patch < 0 || patch <= strings.Index(body, waiting) || !strings.Contains(body[patch:], "recovered transcript") {
					t.Fatalf("external transcript events = %q, want waiting followed by recovered patch", body)
				}
				var gotSource time.Time
				for _, line := range strings.Split(body[patch:], "\n") {
					if !strings.HasPrefix(line, "data: ") {
						continue
					}
					var payload struct {
						SourceUpdated time.Time `json:"source_updated"`
					}
					if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
						t.Fatal(err)
					}
					gotSource = payload.SourceUpdated
					break
				}
				if want := transcriptSourceModTime(next.path, next.format); !gotSource.Equal(want) {
					t.Fatalf("external patch source_updated = %v, want list source %v", gotSource, want)
				}
				if missingPath {
					ready := strings.Index(body, `data: {"structured":true}`)
					if ready <= strings.Index(body, waiting) || ready > patch {
						t.Fatalf("external transcript events = %q, want structured meta before patch", body)
					}
				}
				if !missingPath && (strings.Count(body, `"retrying":true`) != limit+1 || strings.Contains(body, `"retrying":false`)) {
					t.Fatalf("external transcript events = %q, want the new path to get its own read attempts", body)
				}
			})
		})
	}
}

func TestExternalTranscriptStopsFollowingGoneSession(t *testing.T) {
	for _, test := range []struct {
		name  string
		next  []*External
		waits int
	}{
		{"missing desktop session", nil, externalTranscriptMaxMisses},
		{"different session identity", []*External{{ID: "cc-test", Session: "replacement", desktop: true}}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := &External{ID: "cc-test", Session: "original", desktop: true}
				start := time.Now()
				body := testExternalStream(t, e, 3*externalTranscriptRetry, func(body string, cache func(...*External), _ context.CancelFunc) {
					if strings.Contains(body, "event: meta") {
						cache(test.next...)
					}
				})
				if !strings.Contains(body, "event: gone") || time.Since(start) != time.Duration(test.waits)*externalTranscriptRetry {
					t.Fatalf("external transcript events = %q after %v, want gone after %d checks", body, time.Since(start), test.waits)
				}
			})
		})
	}
}

func TestExternalTranscriptStopsOnPermanentReadFailure(t *testing.T) {
	e := &External{ID: "cc-failed", desktop: true, format: "claude", path: filepath.Join(t.TempDir(), "missing.jsonl")}
	synctest.Test(t, func(t *testing.T) {
		body := testExternalStream(t, e, (externalTranscriptMaxErrors+1)*externalTranscriptRetry, func(string, func(...*External), context.CancelFunc) {})
		if got := strings.Count(body, `"retrying":true`); got != externalTranscriptMaxErrors-1 {
			t.Fatalf("retrying events = %d, want %d", got, externalTranscriptMaxErrors-1)
		}
		if !strings.HasSuffix(body, "event: load-error\ndata: "+`{"error":"读取会话失败","retrying":false}`+"\n\n") {
			t.Fatalf("external transcript events = %q, want terminal load-error", body)
		}
	})
}

// COLLIE_EXTERNAL=1 go test -run TestExternalLive -v prints what this machine finds.
func TestExternalLive(t *testing.T) {
	if os.Getenv("COLLIE_EXTERNAL") == "" {
		t.Skip("set COLLIE_EXTERNAL=1")
	}
	home, _ := os.UserHomeDir()
	s := &Server{home: home}
	s.localAliases(context.Background(), true)
	for _, e := range s.externalSessions() {
		t.Logf("%s app=%q cwd=%s start=%s session=%s alias=%q %v title=%q path=%s", e.ID, e.App, e.Cwd, e.startDir, e.Session, e.Alias, e.AliasChoices, e.Title, e.path)
	}
}

// COLLIE_TAKEOVER=<id> go test -run TestTakeOverLive -v takes that session
// over into this machine's herdr: it stops the process.
func TestTakeOverLive(t *testing.T) {
	id := os.Getenv("COLLIE_TAKEOVER")
	if id == "" {
		t.Skip("set COLLIE_TAKEOVER to an external session's id")
	}
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	s := &Server{home: home, herdr: newHerdr(filepath.Join(home, ".config/herdr/herdr.sock"), host, home)}
	r := httptest.NewRequest("POST", "/api/external/"+id+"/takeover", strings.NewReader("{}"))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	s.takeOverExternal(w, r)
	t.Logf("%d %s", w.Code, w.Body)
}

func TestLaunchShell(t *testing.T) {
	ps := map[int]*proc{
		10: {pid: 10, ppid: 1, tty: "ttys001", name: "zsh"},
		11: {pid: 11, ppid: 10, tty: "ttys001", name: "claude"},
		20: {pid: 20, ppid: 1, tty: "??", name: "tmux"},
		21: {pid: 21, ppid: 20, tty: "ttys002", name: "claude"},
		30: {pid: 30, ppid: 1, tty: "ttys003", name: "script"},
		31: {pid: 31, ppid: 30, tty: "ttys004", name: "claude"},
	}
	for pid, want := range map[int]int{
		11: 10, // typed into zsh: resume where zsh is
		21: 0,  // started by tmux, not a shell
		31: 0,  // script's own pty is another terminal
	} {
		got := 0
		if q := launchShell(ps, ps[pid]); q != nil {
			got = q.pid
		}
		if got != want {
			t.Errorf("pid %d: shell %d, want %d", pid, got, want)
		}
	}
}

// A held message can only be confirmed on a screen: say where to find one.
func TestHeldNoteSaysWhereToConfirm(t *testing.T) {
	for _, want := range []string{"在 herdr 里接管", "「屏幕」"} {
		if !strings.Contains(heldNote, want) {
			t.Errorf("heldNote lacks %q: %s", want, heldNote)
		}
	}
}
