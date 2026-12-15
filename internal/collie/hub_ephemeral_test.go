package collie

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestEphemeralHomeOnlyUnderTempDir(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{
		filepath.Join(t.TempDir(), "home"):      true,
		filepath.Join("/tmp", "collie-x"):       true,
		filepath.Join(home, ".collie"):          false,
		filepath.Join(home, "repo/.collie-dev"): false,
		os.TempDir():                            false, // the temp dir itself is no hub's home
	}
	for dir, want := range cases {
		if got := ephemeralHome(dir); got != want {
			t.Errorf("ephemeralHome(%q) = %v, want %v", dir, got, want)
		}
	}
}

// The home is checked before it exists, and the temp dir may be a symlink
// (macOS /tmp and /var point into /private).
func TestEphemeralHomeThroughSymlinkedTempDir(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "tmp-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", link)
	if got, want := resolvedPath(filepath.Join(link, "new-home", "nested")), filepath.Join(resolvedPath(real), "new-home", "nested"); got != want {
		t.Errorf("resolvedPath through a link to a missing dir = %q, want %q", got, want)
	}
	for _, dir := range []string{
		filepath.Join(link, "new-home", "nested"),
		filepath.Join(real, "new-home"),
	} {
		if !ephemeralHome(dir) {
			t.Errorf("ephemeralHome(%q) = false under symlinked TMPDIR", dir)
		}
	}
}

// An ephemeral hub closes exactly what its records prove it started: its
// workers' labeled workspaces and its own Router. A user's terminal, another
// hub's Router, and a workspace ID herdr reused under another label stay.
func TestCloseOwnAgentsClosesOnlyWhatThisHubStarted(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	running := f.add("wRun", "job-running", "job-running", "claude", "/tmp/repo")
	sp.st.Workers["job-running"] = &Worker{Name: "job-running", Kind: "claude", Status: "working", PaneID: running, WorkspaceID: "wRun"}
	failed := f.add("wFail", "job-failed", "", "", "/tmp/repo")
	f.panes[failed].status = "unknown"
	sp.st.Workers["job-failed"] = &Worker{Name: "job-failed", Kind: "claude", Status: "failed", Ended: true, PaneID: failed}
	router := f.add("wRouter", routerLabel, routerName, "claude", sp.routerCwd(""))

	user := f.add("wUser", "my-shell", "", "", "/tmp/repo")
	reused := f.add("wOld", "someone-else", "", "", "/tmp/repo") // ID a gone worker once had
	sp.st.Workers["job-gone"] = &Worker{Name: "job-gone", Kind: "claude", Status: "gone", Ended: true, PaneID: reused, WorkspaceID: "wOld"}
	otherRouter := f.add("wOther", routerLabel, routerName, "claude", "/elsewhere/.collie/router")

	if n := sp.closeOwnAgents(context.Background()); n != 3 {
		t.Fatalf("closed %d workspaces, want 3", n)
	}
	for _, p := range []string{running, failed, router} {
		if f.panes[p] != nil {
			t.Errorf("own pane %s left open", p)
		}
	}
	for _, p := range []string{user, reused, otherRouter} {
		if f.panes[p] == nil {
			t.Errorf("pane %s this hub did not start was closed", p)
		}
	}
}
