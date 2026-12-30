package duomu

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests lock the fix for silent-error candidate #3 (2026-12-10):
// cross-hub-restart recovery must treat a node's logical HOME and its
// symlink-resolved RealHome as the same directory, keep real conflicts
// distinct, stay compatible with old nodes that omit RealHome, and classify
// restart lost/conflict failures as retry with actionable wording.

func silent1210Target(home, realHome, cwd string) recoveryWorkerTarget {
	return recoveryWorkerTarget{
		name: "job", machine: "node-a",
		home: home, realHome: realHome, cwd: cwd,
	}
}

func silent1210PaneCandidate(t *testing.T, machine, cwd string) recoveryCandidate {
	t.Helper()
	c := cwd
	return recoveryCandidate{paneID: "p1@" + machine, pane: &Pane{Cwd: &c}}
}

func TestSilent1210RecoveryHomeRealHomeEquivalent(t *testing.T) {
	const (
		home     = "/home/alice"
		realHome = "/data00/home/alice"
		logical  = "/home/alice/Workspaces/collie"
		physical = "/data00/home/alice/Workspaces/collie"
	)
	cases := []struct {
		name string
		wcwd string
		ocwd string
	}{
		{"persisted logical cwd vs kernel physical cwd", logical, physical},
		{"persisted physical cwd vs reported logical cwd", physical, logical},
		{"both logical", logical, logical},
		{"both physical", physical, physical},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := silent1210Target(home, realHome, tc.wcwd)
			c := silent1210PaneCandidate(t, "node-a", tc.ocwd)
			ok, conflict := checkRecoveryCandidate(c, w, nil, nil)
			if !ok || conflict {
				t.Fatalf("same directory through home alias rejected: ok=%v conflict=%v", ok, conflict)
			}
			ca, cb, comparable := recoveryCwdComparable(home, realHome, tc.wcwd, tc.ocwd)
			if !comparable || ca != cb {
				t.Fatalf("comparable cwds not folded equal: %q vs %q comparable=%v", ca, cb, comparable)
			}
		})
	}
}

func TestSilent1210RecoverySubdirectoryBoundary(t *testing.T) {
	const home, realHome = "/home/alice", "/data00/home/alice"

	// A genuine subdirectory folds to the same logical path.
	if got := foldRealHome(home, realHome, "/data00/home/alice/Workspaces/collie"); got != "/home/alice/Workspaces/collie" {
		t.Fatalf("real subdir not folded: %q", got)
	}
	if got := foldRealHome(home, realHome, realHome); got != home {
		t.Fatalf("real home itself not folded: %q", got)
	}

	// Sibling accounts / prefix lookalikes must not fold across the boundary.
	for _, foreign := range []string{
		"/data00/home/alice2/Workspaces/collie",
		"/data00/home/alice-backup/x",
	} {
		if got := foldRealHome(home, realHome, foreign); got != foreign {
			t.Fatalf("foreign path %q incorrectly folded to %q", foreign, got)
		}
	}

	// The boundary must also hold end-to-end in candidate checks: a worker
	// rooted at another account's logical home must not match the physical
	// sibling path.
	w := recoveryWorkerTarget{
		name: "job", machine: "node-a", home: home, realHome: realHome,
		cwd: "/home/alice2/Workspaces/collie",
	}
	c := silent1210PaneCandidate(t, "node-a", "/data00/home/alice2/Workspaces/collie")
	if ok, conflict := checkRecoveryCandidate(c, w, nil, nil); ok || !conflict {
		t.Fatalf("sibling-account directory must remain a conflict: ok=%v conflict=%v", ok, conflict)
	}
}

func TestSilent1210RecoveryDifferentDirectoryStillConflicts(t *testing.T) {
	w := silent1210Target("/home/alice", "/data00/home/alice", "/home/alice/Workspaces/collie")
	c := silent1210PaneCandidate(t, "node-a", "/data00/home/alice/Workspaces/other-project")
	if ok, conflict := checkRecoveryCandidate(c, w, nil, nil); ok || !conflict {
		t.Fatalf("genuinely different directory weakened to match: ok=%v conflict=%v", ok, conflict)
	}

	// Same home alias but an unrelated directory must not gain ownership
	// evidence either.
	if hasPositiveOwnership(c, w) {
		t.Fatal("different-directory candidate reported positive ownership")
	}
}

func TestSilent1210RecoveryLegacyNodeWithoutRealHome(t *testing.T) {
	// Old node: registration carries Home but no RealHome. The matcher must
	// keep its previous exact-path behavior and must not panic.
	w := silent1210Target("/home/alice", "", "/home/alice/Workspaces/collie")
	c := silent1210PaneCandidate(t, "node-a", "/data00/home/alice/Workspaces/collie")
	if ok, conflict := checkRecoveryCandidate(c, w, nil, nil); ok || !conflict {
		t.Fatalf("legacy node without RealHome must keep old comparison: ok=%v conflict=%v", ok, conflict)
	}

	// A node whose HOME is already the physical path (no symlink) still
	// matches identical cwds without any RealHome.
	physical := "/data00/home/alice"
	w2 := recoveryWorkerTarget{name: "job", machine: "node-a", home: physical, cwd: physical + "/Workspaces/collie"}
	c2 := silent1210PaneCandidate(t, "node-a", physical+"/Workspaces/collie")
	if ok, conflict := checkRecoveryCandidate(c2, w2, nil, nil); !ok || conflict {
		t.Fatalf("physical-home legacy node should match identical cwd: ok=%v conflict=%v", ok, conflict)
	}
}

func TestSilent1210RecoveryResolveRealHomeSymlink(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real-home")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link-home")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got := resolveRealHome(link); got != real {
		t.Fatalf("resolveRealHome(%q) = %q, want %q", link, got, real)
	}
	if got := resolveRealHome(""); got != "" {
		t.Fatalf("empty home resolved to %q, want empty", got)
	}
	if got := resolveRealHome(filepath.Join(root, "does-not-exist")); got != "" {
		t.Fatalf("missing home resolved to %q, want empty", got)
	}
}

func TestSilent1210RecoveryRestartErrorsClassifyRetry(t *testing.T) {
	conflictReason := "worker pane was taken over by another session across hub restart"
	lostReason := "worker pane was lost across hub restart during startup"

	conflict := classifyLaunch(restartConflictError(conflictReason), "", "")
	if conflict.Category != "retry" {
		t.Fatalf("conflict category = %q, want retry", conflict.Category)
	}
	if !errors.Is(conflict, errWorkerRestartConflict) {
		t.Fatal("conflict classification must unwrap to errWorkerRestartConflict")
	}
	if conflict.Title == "" || conflict.Next == "" || !strings.Contains(conflict.Error(), conflictReason) {
		t.Fatalf("conflict advice/reason lost: %+v", conflict.launchFailure)
	}

	lost := classifyLaunch(restartLostError(lostReason), "", "")
	if lost.Category != "retry" {
		t.Fatalf("lost category = %q, want retry", lost.Category)
	}
	if !errors.Is(lost, errWorkerRestartLost) {
		t.Fatal("lost classification must unwrap to errWorkerRestartLost")
	}
	if lost.Title == "" || lost.Next == "" || !strings.Contains(lost.Error(), lostReason) {
		t.Fatalf("lost advice/reason lost: %+v", lost.launchFailure)
	}

	// The precise sentinels must not cross-match.
	if errors.Is(conflict, errWorkerRestartLost) || errors.Is(lost, errWorkerRestartConflict) {
		t.Fatal("lost and conflict sentinels must stay distinct")
	}

	// Unrelated launch errors must NOT be swept into retry by this change.
	other := classifyLaunch(errors.New("something completely different failed"), "pane-1", "")
	if other.Category != "unknown" {
		t.Fatalf("unrelated launch error category = %q, want unknown", other.Category)
	}
}

// TestSilent1210RecoveryRemoteRealHomeWiring verifies the registered node
// metadata reaches the recovery target and the symlink alias no longer
// causes a false takeover failure end to end.
func TestSilent1210RecoveryRemoteRealHomeWiring(t *testing.T) {
	remote := newFakeHerdr(t)
	remote.ws["w1"] = "job"
	remote.panes["w1:p1"] = &fakePane{
		ws: "w1", kind: "claude", status: "idle",
		cwd:    "/data00/home/alice/Workspaces/collie",
		screen: workerIdleScreen("claude"),
	}
	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	m.Home = "/home/alice"
	m.RealHome = "/data00/home/alice"

	srv := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, srv, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv.sup = sp

	w := &Worker{
		Name: "job", Kind: "claude", Machine: m.ID,
		Thread: mainThread, Cwd: "/home/alice/Workspaces/collie",
		Status: "starting", PaneID: join("w1:p1", m.ID), WorkspaceID: join("w1", m.ID),
		CreatedAt: time.Now().Add(-time.Minute),
	}
	sp.st.Workers[w.Name] = w
	sp.startingRecoveryPending = true

	sp.recoverStartingWorkers(t.Context())

	sp.mu.Lock()
	status, ended := w.Status, w.Ended
	sp.mu.Unlock()
	if ended || status == "failed" {
		t.Fatalf("symlink-alias pane should be adopted, got status=%q ended=%v note=%s", status, ended, w.Note)
	}
}

// TestSilent1210RecoveryRemoteConflictClassifiedRetry verifies a real cwd
// mismatch still fails, and the failure recorded for the Router is retry
// rather than unknown.
func TestSilent1210RecoveryRemoteConflictClassifiedRetry(t *testing.T) {
	remote := newFakeHerdr(t)
	remote.ws["w1"] = "job"
	remote.panes["w1:p1"] = &fakePane{
		ws: "w1", kind: "claude", status: "idle",
		cwd:    "/data00/home/alice/Workspaces/other",
		screen: workerIdleScreen("claude"),
	}
	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	m.Home = "/home/alice"
	m.RealHome = "/data00/home/alice"

	srv := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, srv, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv.sup = sp

	w := &Worker{
		Name: "job", Kind: "claude", Machine: m.ID,
		Thread: mainThread, Cwd: "/home/alice/Workspaces/collie",
		Status: "starting", PaneID: join("w1:p1", m.ID), WorkspaceID: join("w1", m.ID),
		CreatedAt: time.Now().Add(-time.Minute),
	}
	sp.st.Workers[w.Name] = w
	sp.startingRecoveryPending = true

	sp.recoverStartingWorkers(t.Context())

	if !w.Ended || w.Status != "failed" {
		t.Fatalf("foreign-directory pane must fail the worker: ended=%v status=%q", w.Ended, w.Status)
	}
	var failure *launchFailure
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if sp.st.Entries[i].Ref == w.Name && sp.st.Entries[i].Failure != nil {
			failure = sp.st.Entries[i].Failure
			break
		}
	}
	if failure == nil {
		t.Fatal("failed worker did not record a launch failure entry")
	}
	if failure.Category != "retry" {
		t.Fatalf("recovery conflict category = %q, want retry", failure.Category)
	}
}
