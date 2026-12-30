package duomu

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// indexPassWaitsForSuper reports whether an index pass is blocked on Super.mu.
func indexPassWaitsForSuper() bool {
	buf := make([]byte, 4<<20)
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, ").blockedForSessionIndex(") {
			return true
		}
	}
	return false
}

// An index pass that waits for the Super it began with must unlock that one,
// not the Super a snapshot put in its place meanwhile: Go ends the whole hub on
// an unlock of a mutex that is not locked.
func TestIndexPassOutlivesItsSuper(t *testing.T) {
	for name, activate := range map[string]func(*Server){
		"active hub":      func(srv *Server) { srv.startActiveRuntime() },
		"passive standby": func(*Server) {},
		"active again": func(srv *Server) {
			srv.startActiveRuntime()
			srv.stopActiveRuntime()
			reloadOwnSnapshot(t, srv)
			srv.startActiveRuntime()
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newSearchPromoteHub(t)
			activate(srv)
			writeSearchPromoteSession(t, srv, "44444444-4444-4444-8444-444444444444", "outlives")
			path, sha := ownSnapshot(t, srv)

			old := srv.currentSuper()
			old.mu.Lock()
			passed := make(chan struct{})
			go func() {
				defer close(passed)
				srv.runSessionSearchIndexPass(0, false)
			}()
			waitFor(t, "the index pass to wait for Super.mu", indexPassWaitsForSuper)
			err := srv.reloadFromHASnapshotWithSHA(path, sha)
			old.mu.Unlock()
			<-passed
			if err != nil {
				t.Fatal(err)
			}
			now := srv.currentSuper()
			if now == old {
				t.Fatal("the snapshot did not replace the Super")
			}
			for which, sp := range map[string]*Super{"old": old, "new": now} {
				locked := make(chan struct{})
				go func() { sp.mu.Lock(); sp.mu.Unlock(); close(locked) }()
				select {
				case <-locked:
				case <-time.After(10 * time.Second):
					t.Fatalf("the pass left the %s Super locked", which)
				}
			}
		})
	}
}

func ownSnapshot(t *testing.T, srv *Server) (path, sha string) {
	t.Helper()
	path, _, sha, cleanup, err := srv.ha.buildConsistentDBSnapshotFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return path, sha
}

func reloadOwnSnapshot(t *testing.T, srv *Server) {
	t.Helper()
	path, sha := ownSnapshot(t, srv)
	if err := srv.reloadFromHASnapshotWithSHA(path, sha); err != nil {
		t.Fatal(err)
	}
}

// s.sup may be replaced while a goroutine waits for a lock in it, so the lock
// and the unlock must go through one variable taken from currentSuper.
func TestSuperLocksGoThroughOneVariable(t *testing.T) {
	reread := regexp.MustCompile(`\.sup\.(\w+\.)*\w*[mM]u\.(R?Lock|R?Unlock|TryR?Lock)\(`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if reread.MatchString(line) {
				t.Errorf("%s:%d reads the Super again to lock or unlock it: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
