package collie

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadSessionGit(t *testing.T) {
	repo, _ := initTempGitRepo(t, false)
	runTestGit(t, repo, "remote", "add", "origin", "git@github.com:example/fork.git")
	runTestGit(t, repo, "remote", "add", "upstream", "https://github.com/project/repo.git")
	dir := filepath.Join(t.TempDir(), "checkout")
	runTestGit(t, repo, "worktree", "add", "-b", "fix/list/order", dir)
	runTestGit(t, dir, "tag", "fix/list/order") // a ref with the same short name
	runTestGit(t, repo, "switch", "-c", "feature/root")
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		dir  string
		want *sessionGit
	}{
		{repo, &sessionGit{Branch: "feature/root", Worktree: "main", MainWorktree: true}},
		// Older Git prints the common directory relative to where it ran.
		{filepath.Join(repo, "sub"), &sessionGit{Branch: "feature/root", Worktree: "main", MainWorktree: true}},
		{link, &sessionGit{Branch: "feature/root", Worktree: "main", MainWorktree: true}},
		{filepath.Join(dir, "sub"), &sessionGit{Branch: "fix/list/order", Worktree: "checkout"}},
		{t.TempDir(), nil},
	}
	for _, tc := range cases {
		got, _ := readSessionGit(t.Context(), tc.dir)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.dir, got, tc.want)
		}
	}
	_, keys := readSessionGit(t.Context(), dir)
	wantKeys := []sessionPRKey{
		{"example/fork", "example/fork", "fix/list/order"},
		{"example/fork", "project/repo", "fix/list/order"},
	}
	if !slices.Equal(keys, wantKeys) {
		t.Fatalf("PR lookup keys = %+v, want %+v", keys, wantKeys)
	}

	runTestGit(t, dir, "switch", "--detach", "HEAD")
	got, keys := readSessionGit(t.Context(), dir)
	hash := runTestGit(t, dir, "rev-parse", "--short=7", "HEAD")
	if got == nil || got.Detached != hash || got.Branch != "" || got.MainWorktree || len(keys) != 0 {
		t.Fatalf("detached checkout = %+v, keys = %+v", got, keys)
	}
}

func TestSessionGitPRKeysUseCheckoutConfigOverrides(t *testing.T) {
	// Git before 2.32 ignores GIT_CONFIG_GLOBAL, so the global file is HOME's.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	global := filepath.Join(home, ".gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, _ := initTempGitRepo(t, false)
	runTestGit(t, repo, "remote", "add", "low", "https://github.com/example/low.git")
	runTestGit(t, repo, "remote", "add", "origin", "https://github.com/example/repo.git")
	runTestGit(t, repo, "remote", "add", "fork", "https://github.com/example/fork.git")
	runTestGit(t, repo, "config", "--global", "remote.pushDefault", "low")
	runTestGit(t, repo, "config", "--local", "remote.pushDefault", "origin")
	runTestGit(t, repo, "config", "--local", "extensions.worktreeConfig", "true")
	dir := filepath.Join(t.TempDir(), "review")
	const branch = "fix/review"
	runTestGit(t, repo, "worktree", "add", "-b", branch, dir)

	want := []sessionPRKey{{"example/repo", "example/repo", branch}}
	if got := sessionBranchPRKeys(t.Context(), dir, branch); !slices.Equal(got, want) {
		t.Errorf("repository push remote: got %+v, want %+v", got, want)
	}

	runTestGit(t, repo, "config", "--local", "branch."+branch+".pushRemote", "low")
	runTestGit(t, dir, "config", "--worktree", "branch."+branch+".pushRemote", "fork")
	want = []sessionPRKey{{"example/fork", "example/fork", branch}, {"example/fork", "example/repo", branch}}
	if got := sessionBranchPRKeys(t.Context(), dir, branch); !slices.Equal(got, want) {
		t.Errorf("worktree push remote: got %+v, want %+v", got, want)
	}
}

func TestSessionGitProbePublishesCheckoutChanges(t *testing.T) {
	repo, _ := initTempGitRepo(t, false)
	s := &Server{}
	dir := filepath.Join(repo, "sub")
	if got := s.sessionGitAt(dir); got != nil {
		t.Fatalf("unprobed directory returned %+v", got)
	}
	waitFor(t, "the initial branch", func() bool {
		got := s.sessionGitAt(dir)
		return got != nil && got.Branch == "main"
	})
	runTestGit(t, repo, "switch", "-c", "fix/updated")
	c := &s.sessionGit
	c.mu.Lock()
	entry := c.dirs[dir]
	entry.until = time.Time{}
	c.dirs[dir] = entry
	c.mu.Unlock()
	waitFor(t, "the new branch", func() bool {
		got := s.sessionGitAt(dir)
		return got != nil && got.Branch == "fix/updated"
	})
}

func TestSessionPRsKeepLastGoodResponseOnFailure(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	data := filepath.Join(bin, "pulls.json")
	t.Setenv("SESSION_GIT_TEST_PULLS", data)
	script := "#!/bin/sh\ncat \"$SESSION_GIT_TEST_PULLS\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pull := func(number int, state, extra, repo string) string {
		return fmt.Sprintf(`{"number":%d,"html_url":"https://github.com/project/repo/pull/%d","state":%q,"head":{"ref":"fix/list/order","repo":{"full_name":%q}}%s}`, number, number, state, repo, extra)
	}
	raw := "[" + strings.Join([]string{
		pull(1, "open", "", "Example/Fork"),
		pull(2, "open", `,"draft":true`, "example/fork"),
		pull(3, "closed", `,"merged_at":"2026-12-01T12:00:00Z"`, "example/fork"),
		pull(4, "closed", "", "example/fork"),
		pull(5, "open", "", "someone/other-repo"),
	}, ",") + "]"
	if err := os.WriteFile(data, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	key := sessionPRKey{"example/fork", "project/repo", "fix/list/order"}
	dir := t.TempDir()
	s := &Server{}
	s.sessionGit.dirs = map[string]sessionGitDirEntry{
		dir: {&sessionGit{Branch: key.branch, Worktree: "checkout"}, []sessionPRKey{key}, time.Now().Add(time.Hour)},
	}
	s.refreshSessionPRs(key)
	got := s.sessionGitAt(dir)
	var states []string
	for _, p := range got.Pulls {
		states = append(states, p.State)
	}
	if !slices.Equal(states, []string{"open", "draft", "merged", "closed"}) {
		t.Fatalf("PR states = %v", states)
	}
	if err := os.Remove(data); err != nil {
		t.Fatal(err)
	}
	s.deliveryGitHubCache.entries = nil
	s.refreshSessionPRs(key)
	if stale := s.sessionGitAt(dir); !reflect.DeepEqual(stale, got) {
		t.Fatalf("offline snapshot = %+v, want %+v", stale, got)
	}
	if until := s.sessionGit.pulls[key].until; time.Until(until) <= 0 || time.Until(until) > sessionPRRetry {
		t.Fatalf("failure was not paced: retry at %v", until)
	}
}

func TestSessionGitNodeTitlesTransport(t *testing.T) {
	repo, _ := initTempGitRepo(t, false)
	h := newWatchCacheHarness(t)
	h.node.scanSessionGit(repo)
	installTitleCacheForTest(t, "", &titleCache{
		at: time.Now(), m: map[string]paneSession{"w2:p1": {WorkDir: repo, WorkRepo: repo}}, projectPaths: projectPaths{repo: ""},
	})
	installTitleCacheForTest(t, h.mc.ID, &titleCache{})
	h.hub.titlesForVersion(h.mc.ID, t.Context())
	got := cachedSessionGit(h.mc.ID)[repo]
	if got == nil || got.Branch != "main" || !got.MainWorktree {
		t.Fatalf("hub Git metadata for the node's directory = %+v", got)
	}
	if got := cachedSessionGit("")[repo]; got != nil {
		t.Fatalf("node metadata was associated with the hub: %+v", got)
	}
	state := h.hub.state(t.Context())
	if len(state.Agents) != 1 {
		t.Fatalf("agents = %+v", state.Agents)
	}
	if a := state.Agents[0]; a.Git != got || a.WorkDir != repo || a.ProjectPath != repo || a.Cwd != "" {
		t.Fatalf("remote agent did not use the checkout its node reported: %+v", a)
	}
}

func TestSessionWorkDirStateDoesNotKeepLaunchGit(t *testing.T) {
	h := newWatchCacheHarness(t)
	installTitleCacheForTest(t, "", &titleCache{at: time.Now()})
	// The pane's own directory has metadata; the checkout it moved into is
	// not read yet.
	installTitleCacheForTest(t, h.mc.ID, &titleCache{
		at: time.Now(), m: map[string]paneSession{"w2:p1": {WorkDir: "/work/other", WorkRepo: "/work/other"}},
		gitDirs: sessionGitDirs{"": {Branch: "main", Worktree: "main", MainWorktree: true}},
	})
	state := h.hub.state(t.Context())
	if len(state.Agents) != 1 {
		t.Fatalf("agents = %+v", state.Agents)
	}
	if a := state.Agents[0]; a.Git != nil || a.WorkDir != "/work/other" || a.ProjectPath != "/work/other" {
		t.Fatalf("agent kept its launch directory's Git: %+v", a)
	}
}
