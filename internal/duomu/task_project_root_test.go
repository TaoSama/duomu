package duomu

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveTaskProjectSymlinkHome(t *testing.T) {
	root := t.TempDir()
	realHome := filepath.Join(root, "data00", "home", "dev")
	aliasHome := filepath.Join(root, "dev")
	project := filepath.Join(realHome, "repos", "collie")
	createProjectDir(t, project)
	if err := os.Symlink(realHome, aliasHome); err != nil {
		t.Fatal(err)
	}
	initProjectGit(t, project)

	first := resolveTaskProject(t.Context(), "~/repos/collie", aliasHome, "", false)
	second := resolveTaskProject(t.Context(), project, aliasHome, "", false)
	if first == nil || second == nil || *first != *second || first.Name != "collie" || first.Context != "~/repos" {
		t.Fatalf("project aliases: %+v / %+v", first, second)
	}
	for _, dir := range []string{"~", realHome, aliasHome, string(filepath.Separator)} {
		if got := resolveTaskProject(t.Context(), dir, aliasHome, "", false); got != nil {
			t.Errorf("home or root %s produced %+v", dir, got)
		}
	}
}

func TestResolveTaskProjectWorktree(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "code", "collie")
	createProjectDir(t, project)
	initProjectGit(t, project)
	worktree := filepath.Join(project, ".claude", "worktrees", "topic")
	linked := filepath.Join(home, "outside-topic")
	for _, checkout := range []string{worktree, linked} {
		projectGit(t, project, "worktree", "add", "--detach", checkout)
		createProjectDir(t, filepath.Join(checkout, "nested"))
	}
	main := resolveTaskProject(t.Context(), project, home, "devbox", true)
	for _, checkout := range []string{worktree, linked} {
		got := resolveTaskProject(t.Context(), filepath.Join(checkout, "nested"), home, "devbox", true)
		if main == nil || got == nil || *main != *got || main.Name != "collie" {
			t.Fatalf("main and linked checkouts differ: %+v / %+v", main, got)
		}
	}

	// A real nested repository can also live below this path pattern.
	independent := filepath.Join(project, ".claude", "worktrees", "independent")
	createProjectDir(t, independent)
	initProjectGit(t, independent)
	if got := resolveTaskProject(t.Context(), independent, home, "devbox", true); got == nil || got.Name != "independent" || got.ID == main.ID {
		t.Fatalf("independent worktree-shaped repository: %+v", got)
	}
}

func TestResolveTaskProjectNonGitAndIdentity(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "first", "widget")
	other := filepath.Join(home, "second", "widget")
	for _, p := range []string{dir, other} {
		createProjectDir(t, p)
	}
	first := resolveTaskProject(t.Context(), dir, home, "machine-a", false)
	if first == nil || first.Name != "widget" || strings.Contains(first.Context, home) {
		t.Fatalf("non-Git project: %+v", first)
	}
	for _, second := range []*taskProject{
		resolveTaskProject(t.Context(), dir, home, "machine-b", false),
		resolveTaskProject(t.Context(), other, home, "machine-a", false),
	} {
		if second == nil || first.Name != second.Name || first.ID == second.ID || first.Context == second.Context {
			t.Errorf("same-name projects are not disambiguated: %+v / %+v", first, second)
		}
	}
	if got := resolveTaskProject(t.Context(), dir, home, "machine-a", true); got != nil {
		t.Errorf("non-Git directory used as changed-file evidence: %+v", got)
	}
}

func createProjectDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func initProjectGit(t *testing.T, path string) {
	t.Helper()
	projectGit(t, path, "init", "--quiet")
	projectGit(t, path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgSign=false", "commit", "--quiet", "--allow-empty", "-m", "Initialize fixture")
}

func projectGit(t *testing.T, path string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = path
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
