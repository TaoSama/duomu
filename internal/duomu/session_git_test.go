package duomu

import (
	"context"
	"encoding/json"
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

func TestSummarizePRCI(t *testing.T) {
	errBoom := fmt.Errorf("boom")
	if got := summarizePRCI(githubCheckRuns{}, errBoom, githubCommitStatus{}, errBoom); got == nil || got.State != "unknown" {
		t.Fatalf("both failed = %+v, want unknown", got)
	}
	if got := summarizePRCI(githubCheckRuns{}, nil, githubCommitStatus{}, nil); got != nil {
		t.Fatalf("0 checks = %+v, want nil", got)
	}
	if got := summarizePRCI(githubCheckRuns{}, errBoom, githubCommitStatus{}, nil); got == nil || got.State != "unknown" {
		t.Fatalf("partial error with 0 checks = %+v, want unknown", got)
	}

	okChecks := githubCheckRuns{CheckRuns: []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}{
		{Status: "completed", Conclusion: "success"},
		{Status: "completed", Conclusion: "skipped"},
		{Status: "completed", Conclusion: "success"},
	}}
	okStatus := githubCommitStatus{Statuses: []struct {
		State string `json:"state"`
	}{{State: "success"}}}
	if got := summarizePRCI(okChecks, nil, okStatus, nil); !reflect.DeepEqual(got, &sessionPRCI{State: "ok", Passed: 3, Total: 3}) {
		t.Fatalf("all passed = %+v", got)
	}

	runningChecks := githubCheckRuns{CheckRuns: []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}{
		{Status: "completed", Conclusion: "success"},
		{Status: "in_progress", Conclusion: ""},
	}}
	if got := summarizePRCI(runningChecks, nil, githubCommitStatus{}, nil); !reflect.DeepEqual(got, &sessionPRCI{State: "running", Passed: 1, Total: 2, Running: 1}) {
		t.Fatalf("running = %+v", got)
	}

	failBeatsRunning := githubCheckRuns{CheckRuns: []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}{
		{Status: "completed", Conclusion: "success"},
		{Status: "in_progress", Conclusion: ""},
		{Status: "completed", Conclusion: "failure"},
	}}
	if got := summarizePRCI(failBeatsRunning, nil, githubCommitStatus{}, nil); !reflect.DeepEqual(got, &sessionPRCI{State: "fail", Passed: 1, Total: 3, Failed: 1, Running: 1}) {
		t.Fatalf("fail priority = %+v", got)
	}
}

func TestSessionPRsEnrichCIAndDiffStats(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
endpoint=""
for a in "$@"; do
  case "$a" in
    repos/*) endpoint="$a" ;;
  esac
done
case "$endpoint" in
  repos/project/repo/pulls)
    echo '[{"number":418,"html_url":"https://github.com/project/repo/pull/418","state":"open","title":"Fix pool","head":{"sha":"abc111","ref":"fix/pool","repo":{"full_name":"example/fork"}}},{"number":419,"html_url":"https://github.com/project/repo/pull/419","state":"open","draft":true,"title":"Draft check","head":{"sha":"def222","ref":"fix/pool","repo":{"full_name":"example/fork"}}}]'
    ;;
  repos/project/repo/pulls/418)
    echo '{"number":418,"additions":142,"deletions":38,"changed_files":4,"head":{"sha":"abc111"}}'
    ;;
  repos/project/repo/pulls/419)
    echo '{"number":419,"additions":19,"deletions":4,"changed_files":1,"head":{"sha":"def222"}}'
    ;;
  repos/project/repo/commits/abc111/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"failure"},{"status":"in_progress","conclusion":""}]}'
    ;;
  repos/project/repo/commits/abc111/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  repos/project/repo/commits/def222/check-runs|repos/project/repo/commits/def222/status)
    echo "forbidden" >&2
    exit 1
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	key := sessionPRKey{"example/fork", "project/repo", "fix/pool"}
	s := &Server{}
	pulls, err := s.querySessionPRs(t.Context(), key)
	if err != nil {
		t.Fatalf("querySessionPRs: %v", err)
	}
	if len(pulls) != 2 {
		t.Fatalf("pulls len = %d, want 2: %+v", len(pulls), pulls)
	}
	if pulls[0].Additions != 142 || pulls[0].Deletions != 38 {
		t.Fatalf("pr #418 diff = +%d -%d", pulls[0].Additions, pulls[0].Deletions)
	}
	wantCI0 := &sessionPRCI{State: "fail", Passed: 2, Total: 4, Failed: 1, Running: 1}
	if !reflect.DeepEqual(pulls[0].CI, wantCI0) {
		t.Fatalf("pr #418 CI = %+v, want %+v", pulls[0].CI, wantCI0)
	}
	if pulls[1].State != "draft" || pulls[1].Additions != 19 || pulls[1].Deletions != 4 {
		t.Fatalf("pr #419 = %+v", pulls[1])
	}
	if pulls[1].CI == nil || pulls[1].CI.State != "unknown" {
		t.Fatalf("pr #419 CI = %+v, want unknown on fetch error", pulls[1].CI)
	}
}

func TestSummarizePRCIPartialErrorDoesNotReportFalseOK(t *testing.T) {
	errTimeout := fmt.Errorf("context deadline exceeded")
	okChecks := githubCheckRuns{CheckRuns: []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}{
		{Status: "completed", Conclusion: "success"},
		{Status: "completed", Conclusion: "success"},
	}}
	// check-runs passed, but commit status timed out -> MUST be unknown, never false ok.
	if got := summarizePRCI(okChecks, nil, githubCommitStatus{}, errTimeout); got == nil || got.State != "unknown" {
		t.Fatalf("checks ok + status err = %+v, want unknown", got)
	}
	// commit status passed, but check-runs timed out -> MUST be unknown, never false ok.
	okStatus := githubCommitStatus{Statuses: []struct {
		State string `json:"state"`
	}{{State: "success"}}}
	if got := summarizePRCI(githubCheckRuns{}, errTimeout, okStatus, nil); got == nil || got.State != "unknown" {
		t.Fatalf("checks err + status ok = %+v, want unknown", got)
	}
	// Definitive failure still reports fail even if the other endpoint errored.
	failChecks := githubCheckRuns{CheckRuns: []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}{{Status: "completed", Conclusion: "failure"}}}
	if got := summarizePRCI(failChecks, nil, githubCommitStatus{}, errTimeout); got == nil || got.State != "fail" {
		t.Fatalf("checks fail + status err = %+v, want fail", got)
	}
}

func TestSessionPRsConcurrentEnrichMergedCacheAndTimeoutPreservesSnapshot(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	logFile := filepath.Join(bin, "gh.log")
	failFlag := filepath.Join(bin, "fail_enrich")
	t.Setenv("SESSION_GIT_GH_LOG", logFile)
	t.Setenv("SESSION_GIT_FAIL_ENRICH", failFlag)

	script := `#!/bin/sh
endpoint=""
for a in "$@"; do
  case "$a" in
    repos/*) endpoint="$a" ;;
  esac
done
printf '%s\n' "$endpoint" >> "$SESSION_GIT_GH_LOG"
case "$endpoint" in
  repos/project/repo/pulls)
    echo '[{"number":10,"html_url":"https://github.com/project/repo/pull/10","state":"open","title":"Open 1","head":{"sha":"sha10","ref":"feat/multi","repo":{"full_name":"example/fork"}}},{"number":11,"html_url":"https://github.com/project/repo/pull/11","state":"open","title":"Open 2","head":{"sha":"sha11","ref":"feat/multi","repo":{"full_name":"example/fork"}}},{"number":12,"html_url":"https://github.com/project/repo/pull/12","state":"closed","merged_at":"2026-12-20T00:00:00Z","title":"Merged 3","head":{"sha":"sha12","ref":"feat/multi","repo":{"full_name":"example/fork"}}},{"number":13,"html_url":"https://github.com/project/repo/pull/13","state":"closed","title":"Closed 4","head":{"sha":"sha13","ref":"feat/multi","repo":{"full_name":"example/fork"}}}]'
    ;;
  repos/project/repo/pulls/*)
    if [ -f "$SESSION_GIT_FAIL_ENRICH" ]; then
      echo "timeout" >&2
      exit 1
    fi
    sleep 0.15
    num="${endpoint##*/}"
    echo "{\"number\":$num,\"additions\":${num}0,\"deletions\":$num,\"changed_files\":2,\"head\":{\"sha\":\"sha$num\"}}"
    ;;
  repos/project/repo/commits/*/check-runs)
    if [ -f "$SESSION_GIT_FAIL_ENRICH" ]; then
      echo "timeout" >&2
      exit 1
    fi
    sleep 0.15
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  repos/project/repo/commits/*/status)
    if [ -f "$SESSION_GIT_FAIL_ENRICH" ]; then
      echo "timeout" >&2
      exit 1
    fi
    sleep 0.15
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	key := sessionPRKey{"example/fork", "project/repo", "feat/multi"}
	dir := t.TempDir()
	s := &Server{}
	s.sessionGit.dirs = map[string]sessionGitDirEntry{
		dir: {&sessionGit{Branch: key.branch, Worktree: "checkout"}, []sessionPRKey{key}, time.Now().Add(time.Hour)},
	}

	// 1. First refresh enriches 4 PRs (12 sub-calls at 150ms each).
	// Serial would take >= 1.8s; bounded concurrency should finish well under 1.2s.
	start := time.Now()
	s.refreshSessionPRs(key)
	elapsed := time.Since(start)
	if elapsed >= 1200*time.Millisecond {
		t.Fatalf("enrich 4 PRs took %v, expected bounded concurrency (<1.2s, serial would be >=1.8s)", elapsed)
	}
	got1 := s.sessionGitAt(dir)
	if got1 == nil || len(got1.Pulls) != 4 {
		t.Fatalf("first refresh pulls = %+v", got1)
	}
	for i, wantNum := range []int{10, 11, 12, 13} {
		pr := got1.Pulls[i]
		if pr.Number != wantNum || pr.Additions != wantNum*10 || pr.Deletions != wantNum {
			t.Fatalf("pr #%d diff = +%d -%d", pr.Number, pr.Additions, pr.Deletions)
		}
		if pr.CI == nil || pr.CI.State != "ok" || pr.CI.Passed != 2 || pr.CI.Total != 2 {
			t.Fatalf("pr #%d CI = %+v, want ok 2/2", pr.Number, pr.CI)
		}
	}

	// 2. Second refresh (with deliveryGitHubCache cleared): terminal merged/closed PRs
	// (#12, #13) with unchanged headSHA must reuse cached diff & CI without re-calling gh api.
	if err := os.WriteFile(logFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.deliveryGitHubCache.entries = nil
	s.refreshSessionPRs(key)
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logBytes)
	for _, forbidden := range []string{"pulls/12", "sha12/", "pulls/13", "sha13/"} {
		if strings.Contains(logText, forbidden) {
			t.Fatalf("terminal PR was re-fetched on second refresh (%s):\n%s", forbidden, logText)
		}
	}
	got2 := s.sessionGitAt(dir)
	if !reflect.DeepEqual(got2, got1) {
		t.Fatalf("second refresh altered cached terminal PRs: got=%+v want=%+v", got2, got1)
	}

	// 3. Third refresh: list succeeds, but detail & CI fail/timeout -> must preserve
	// existing valid diff (+100 -10) and CI counts instead of zeroing to +0 -0 / unknown,
	// marking open PRs' unconfirmed CI as stale while cached terminal PRs stay fresh.
	wantOnFail := slices.Clone(got1.Pulls)
	for i := range wantOnFail {
		wantOnFail[i].CI = clonePRCI(wantOnFail[i].CI)
		if !isTerminalPRState(wantOnFail[i].State) {
			wantOnFail[i].ciComplete = false
			wantOnFail[i].CI.Stale = true
		}
	}
	if err := os.WriteFile(failFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.deliveryGitHubCache.entries = nil
	s.refreshSessionPRs(key)
	got3 := s.sessionGitAt(dir)
	if got3 == nil || !reflect.DeepEqual(got3.Pulls, wantOnFail) {
		t.Fatalf("enrich failure clobbered valid cached diff/CI:\ngot = %+v\nwant= %+v", got3, wantOnFail)
	}
	if until := s.sessionGit.pulls[key].until; time.Until(until) <= 0 || time.Until(until) > sessionPRRetry {
		t.Fatalf("partial enrich failure was not paced with shorter retry TTL: retry in %v", time.Until(until))
	}

	// 4. Real context deadline during enrich (list succeeds fast, slow enrich times out)
	// must also preserve the previous valid diff/CI snapshot (with stale=true on unconfirmed open PRs).
	if err := os.Remove(failFlag); err != nil {
		t.Fatal(err)
	}
	s.deliveryGitHubCache.entries = nil
	timeoutCtx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	pullsTimeout, partialErr, err := s.querySessionPRsWithPrev(timeoutCtx, key, got1.Pulls)
	if err != nil {
		// If list itself timed out on a slow host, skip only that sub-assertion.
		t.Logf("list timed out under 80ms budget: %v", err)
	} else {
		if !partialErr {
			t.Fatalf("expected partialErr=true when enrich hits deadline")
		}
		if !reflect.DeepEqual(pullsTimeout, wantOnFail) {
			t.Fatalf("deadline during enrich clobbered cached snapshot:\ngot = %+v\nwant= %+v", pullsTimeout, wantOnFail)
		}
	}
}

func TestSessionPRsR1Regressions_TerminalPartialCIStaleSameSHAAndConsecutiveDiff(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	modeFile := filepath.Join(bin, "mode")
	t.Setenv("SESSION_GIT_R1_MODE", modeFile)

	script := `#!/bin/sh
mode=$(cat "$SESSION_GIT_R1_MODE" 2>/dev/null || echo "")
endpoint=""
for a in "$@"; do
  case "$a" in
    repos/*) endpoint="$a" ;;
  esac
done
case "$mode:$endpoint" in
  p12_partial:repos/project/repo/pulls)
    echo '[{"number":21,"html_url":"https://github.com/project/repo/pull/21","state":"closed","title":"Closed partial","head":{"sha":"sha21","ref":"feat/r1","repo":{"full_name":"example/fork"}}}]'
    ;;
  p12_partial:repos/project/repo/pulls/21)
    echo '{"number":21,"additions":42,"deletions":7,"head":{"sha":"sha21"}}'
    ;;
  p12_partial:repos/project/repo/commits/sha21/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"failure"}]}'
    ;;
  p12_partial:repos/project/repo/commits/sha21/status)
    echo "status timeout" >&2; exit 1
    ;;
  p12_recovered:repos/project/repo/pulls)
    echo '[{"number":21,"html_url":"https://github.com/project/repo/pull/21","state":"closed","title":"Closed partial","head":{"sha":"sha21","ref":"feat/r1","repo":{"full_name":"example/fork"}}}]'
    ;;
  p12_recovered:repos/project/repo/pulls/21)
    echo '{"number":21,"additions":42,"deletions":7,"head":{"sha":"sha21"}}'
    ;;
  p12_recovered:repos/project/repo/commits/sha21/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  p12_recovered:repos/project/repo/commits/sha21/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;

  p13_ok:repos/project/repo/pulls)
    echo '[{"number":31,"html_url":"https://github.com/project/repo/pull/31","state":"open","title":"Open stale","head":{"sha":"shaA","ref":"feat/r1","repo":{"full_name":"example/fork"}}}]'
    ;;
  p13_ok:repos/project/repo/pulls/31)
    echo '{"number":31,"additions":100,"deletions":10,"head":{"sha":"shaA"}}'
    ;;
  p13_ok:repos/project/repo/commits/shaA/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  p13_ok:repos/project/repo/commits/shaA/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  p13_ci_fail:repos/project/repo/pulls)
    echo '[{"number":31,"html_url":"https://github.com/project/repo/pull/31","state":"open","title":"Open stale","head":{"sha":"shaA","ref":"feat/r1","repo":{"full_name":"example/fork"}}}]'
    ;;
  p13_ci_fail:repos/project/repo/pulls/31)
    echo '{"number":31,"additions":100,"deletions":10,"head":{"sha":"shaA"}}'
    ;;
  p13_ci_fail:repos/project/repo/commits/shaA/check-runs)
    echo "checks cancelled" >&2; exit 1
    ;;
  p13_ci_fail:repos/project/repo/commits/shaA/status)
    echo "status cancelled" >&2; exit 1
    ;;

  p14_shaB_fail:repos/project/repo/pulls)
    echo '[{"number":31,"html_url":"https://github.com/project/repo/pull/31","state":"open","title":"Open stale","head":{"sha":"shaB","ref":"feat/r1","repo":{"full_name":"example/fork"}}}]'
    ;;
  p14_shaB_fail:repos/project/repo/pulls/31)
    echo "detail timeout" >&2; exit 1
    ;;
  p14_shaB_fail:repos/project/repo/commits/shaB/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  p14_shaB_fail:repos/project/repo/commits/shaB/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  p14_shaB_ok:repos/project/repo/pulls)
    echo '[{"number":31,"html_url":"https://github.com/project/repo/pull/31","state":"open","title":"Open stale","head":{"sha":"shaB","ref":"feat/r1","repo":{"full_name":"example/fork"}}}]'
    ;;
  p14_shaB_ok:repos/project/repo/pulls/31)
    echo '{"number":31,"additions":140,"deletions":22,"head":{"sha":"shaB"}}'
    ;;
  p14_shaB_ok:repos/project/repo/commits/shaB/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  p14_shaB_ok:repos/project/repo/commits/shaB/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	setMode := func(m string) {
		if err := os.WriteFile(modeFile, []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	key := sessionPRKey{"example/fork", "project/repo", "feat/r1"}
	s := &Server{}

	// P1-2: Closed PR with partial CI failure (check-runs fail + status err) must NOT
	// be permanently reused on the next refresh; once GitHub recovers it must refresh to ok 2/2.
	t.Run("P1-2_terminal_partial_ci_not_cached", func(t *testing.T) {
		setMode("p12_partial")
		s.deliveryGitHubCache.entries = nil
		p1, partial1, err := s.querySessionPRsWithPrev(t.Context(), key, nil)
		if err != nil || !partial1 || len(p1) != 1 || p1[0].CI == nil || p1[0].CI.State != "fail" {
			t.Fatalf("p12 partial = (%+v, partial=%v, err=%v)", p1, partial1, err)
		}
		s.deliveryGitHubCache.entries = nil
		setMode("p12_recovered")
		p2, partial2, err := s.querySessionPRsWithPrev(t.Context(), key, p1)
		if err != nil || partial2 || len(p2) != 1 {
			t.Fatalf("p12 recovered = (%+v, partial=%v, err=%v)", p2, partial2, err)
		}
		if p2[0].CI == nil || p2[0].CI.State != "ok" || p2[0].CI.Passed != 2 || p2[0].CI.Total != 2 {
			t.Fatalf("P1-2: closed PR permanently reused partial CI failure instead of refreshing: %+v", p2[0].CI)
		}
	})

	// P1-3: Same SHA CI failure must preserve last confirmed counts AND mark stale=true
	// so UI does not render an unconfirmed refresh as freshly confirmed green.
	var q1 []sessionPR
	t.Run("P1-3_same_sha_stale_ci", func(t *testing.T) {
		s.deliveryGitHubCache.entries = nil
		setMode("p13_ok")
		var partialQ1 bool
		var err error
		q1, partialQ1, err = s.querySessionPRsWithPrev(t.Context(), key, nil)
		if err != nil || partialQ1 || len(q1) != 1 || q1[0].CI == nil || q1[0].CI.State != "ok" {
			t.Fatalf("p13 ok = (%+v, partial=%v, err=%v)", q1, partialQ1, err)
		}
		s.deliveryGitHubCache.entries = nil
		setMode("p13_ci_fail")
		q2, partialQ2, err := s.querySessionPRsWithPrev(t.Context(), key, q1)
		if err != nil || !partialQ2 || len(q2) != 1 || q2[0].CI == nil {
			t.Fatalf("p13 ci fail = (%+v, partial=%v, err=%v)", q2, partialQ2, err)
		}
		ciJSON, err := json.Marshal(q2[0].CI)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(ciJSON), `"stale":true`) || q2[0].CI.Passed != 2 || q2[0].CI.Total != 2 {
			t.Fatalf("P1-3: same-SHA failed CI must preserve 2/2 and carry stale=true, got %s", string(ciJSON))
		}
	})

	// P1-4: PR advances SHA A -> SHA B; consecutive detail failures must keep +100 -10
	// across BOTH fail #1 and fail #2, and update once SHA B detail succeeds.
	t.Run("P1-4_consecutive_diff_failures_keep_snapshot", func(t *testing.T) {
		s.deliveryGitHubCache.entries = nil
		setMode("p14_shaB_fail")
		r1, partialR1, err := s.querySessionPRsWithPrev(t.Context(), key, q1)
		if err != nil || !partialR1 || len(r1) != 1 || r1[0].Additions != 100 || r1[0].Deletions != 10 {
			t.Fatalf("P1-4 fail #1 = (%+v, partial=%v, err=%v), want +100 -10", r1, partialR1, err)
		}
		s.deliveryGitHubCache.entries = nil
		r2, partialR2, err := s.querySessionPRsWithPrev(t.Context(), key, r1)
		if err != nil || !partialR2 || len(r2) != 1 || r2[0].Additions != 100 || r2[0].Deletions != 10 {
			t.Fatalf("P1-4 fail #2 dropped cached diff snapshot: got +%d -%d (partial=%v err=%v), want +100 -10",
				r2[0].Additions, r2[0].Deletions, partialR2, err)
		}
		s.deliveryGitHubCache.entries = nil
		setMode("p14_shaB_ok")
		r3, partialR3, err := s.querySessionPRsWithPrev(t.Context(), key, r2)
		if err != nil || partialR3 || len(r3) != 1 || r3[0].Additions != 140 || r3[0].Deletions != 22 {
			t.Fatalf("P1-4 recovered = (%+v, partial=%v, err=%v), want +140 -22", r3, partialR3, err)
		}
	})
}

func TestSessionPRsR2Regressions_ListFailureMarksStaleAndDetailSHAMismatchNotMisattributed(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	modeFile := filepath.Join(bin, "mode")
	t.Setenv("SESSION_GIT_R2_MODE", modeFile)

	script := `#!/bin/sh
mode=$(cat "$SESSION_GIT_R2_MODE" 2>/dev/null || echo "")
endpoint=""
for a in "$@"; do
  case "$a" in
    repos/*) endpoint="$a" ;;
  esac
done
case "$mode:$endpoint" in
  ok:repos/project/repo/pulls)
    echo '[{"number":51,"html_url":"https://github.com/project/repo/pull/51","state":"open","title":"Open PR","head":{"sha":"shaA","ref":"feat/r2","repo":{"full_name":"example/fork"}}}]'
    ;;
  ok:repos/project/repo/pulls/51)
    echo '{"number":51,"additions":100,"deletions":10,"head":{"sha":"shaA"}}'
    ;;
  ok:repos/project/repo/commits/shaA/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  ok:repos/project/repo/commits/shaA/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;

  list_fail:repos/project/repo/pulls)
    echo "github 502" >&2; exit 1
    ;;

  sha_mismatch:repos/project/repo/pulls)
    echo '[{"number":51,"html_url":"https://github.com/project/repo/pull/51","state":"closed","merged_at":"2026-12-21T00:00:00Z","title":"Merged PR","head":{"sha":"shaB","ref":"feat/r2","repo":{"full_name":"example/fork"}}}]'
    ;;
  sha_mismatch:repos/project/repo/pulls/51)
    echo '{"number":51,"additions":140,"deletions":22,"head":{"sha":"shaC"}}'
    ;;
  sha_mismatch:repos/project/repo/commits/shaB/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  sha_mismatch:repos/project/repo/commits/shaB/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;

  shaB_match:repos/project/repo/pulls)
    echo '[{"number":51,"html_url":"https://github.com/project/repo/pull/51","state":"closed","merged_at":"2026-12-21T00:00:00Z","title":"Merged PR","head":{"sha":"shaB","ref":"feat/r2","repo":{"full_name":"example/fork"}}}]'
    ;;
  shaB_match:repos/project/repo/pulls/51)
    echo '{"number":51,"additions":120,"deletions":15,"head":{"sha":"shaB"}}'
    ;;
  shaB_match:repos/project/repo/commits/shaB/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  shaB_match:repos/project/repo/commits/shaB/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	setMode := func(m string) {
		if err := os.WriteFile(modeFile, []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	key := sessionPRKey{"example/fork", "project/repo", "feat/r2"}
	dir := t.TempDir()
	s := &Server{}
	s.sessionGit.dirs = map[string]sessionGitDirEntry{
		dir: {&sessionGit{Branch: key.branch, Worktree: "checkout"}, []sessionPRKey{key}, time.Now().Add(time.Hour)},
	}

	// R2 P1-1: Outer PR list failure must clone cached pulls, mark visible CI stale=true,
	// revoke ciComplete, and recover cleanly to fresh green when GitHub comes back.
	t.Run("R2-P1-1_list_failure_marks_cached_ci_stale_and_recovers", func(t *testing.T) {
		setMode("ok")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)
		fresh := s.sessionGitAt(dir)
		if fresh == nil || len(fresh.Pulls) != 1 || fresh.Pulls[0].CI == nil || fresh.Pulls[0].CI.State != "ok" || fresh.Pulls[0].CI.Stale {
			t.Fatalf("initial fresh snapshot = %+v", fresh)
		}

		setMode("list_fail")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)
		offline := s.sessionGitAt(dir)
		if offline == nil || len(offline.Pulls) != 1 || offline.Pulls[0].CI == nil {
			t.Fatalf("offline snapshot missing PR/CI: %+v", offline)
		}
		if !offline.Pulls[0].CI.Stale || offline.Pulls[0].ciComplete {
			t.Fatalf("R2 P1-1: outer list failure kept fresh green CI: ci=%+v ciComplete=%v", offline.Pulls[0].CI, offline.Pulls[0].ciComplete)
		}
		if offline.Pulls[0].CI.Passed != 2 || offline.Pulls[0].CI.Total != 2 || offline.Pulls[0].Additions != 100 || offline.Pulls[0].Deletions != 10 {
			t.Fatalf("R2 P1-1: outer list failure lost counts/diff: %+v", offline.Pulls[0])
		}
		// Previously returned snapshot must not have been mutated in place.
		if fresh.Pulls[0].CI.Stale {
			t.Fatalf("R2 P1-1: outer list failure mutated previously published snapshot in place")
		}

		// Recovery restores fresh green CI.
		setMode("ok")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)
		recovered := s.sessionGitAt(dir)
		if recovered == nil || len(recovered.Pulls) != 1 || recovered.Pulls[0].CI == nil || recovered.Pulls[0].CI.Stale || !recovered.Pulls[0].ciComplete {
			t.Fatalf("R2 P1-1: recovery did not restore fresh CI: %+v", recovered)
		}
	})

	// R2 P1-2: List/CI report shaB while detail returns shaC (+140 -22).
	// Must NOT attribute shaC's diff to shaB or mark terminal PR reusable for shaB;
	// keep shaA's confirmed diff and retry until detail agrees on shaB.
	t.Run("R2-P1-2_detail_sha_mismatch_not_attributed_to_list_sha", func(t *testing.T) {
		setMode("ok")
		s.deliveryGitHubCache.entries = nil
		prev, partial0, err := s.querySessionPRsWithPrev(t.Context(), key, nil)
		if err != nil || partial0 || len(prev) != 1 {
			t.Fatalf("seed shaA = (%+v, partial=%v, err=%v)", prev, partial0, err)
		}

		setMode("sha_mismatch")
		s.deliveryGitHubCache.entries = nil
		mismatched, partial1, err := s.querySessionPRsWithPrev(t.Context(), key, prev)
		if err != nil || len(mismatched) != 1 {
			t.Fatalf("sha_mismatch query = (%+v, partial=%v, err=%v)", mismatched, partial1, err)
		}
		if !partial1 {
			t.Fatalf("R2 P1-2: expected partialErr=true on detail SHA mismatch (shaB vs shaC)")
		}
		if mismatched[0].diffSHA == "shaB" || canReuseTerminalPR(mismatched[0], "merged", "shaB") {
			t.Fatalf("R2 P1-2: misattributed shaC diff to shaB: pr=%+v reusable=%v", mismatched[0], canReuseTerminalPR(mismatched[0], "merged", "shaB"))
		}
		if mismatched[0].Additions != 100 || mismatched[0].Deletions != 10 || mismatched[0].diffSHA != "shaA" {
			t.Fatalf("R2 P1-2: expected preserved shaA diff (+100 -10), got +%d -%d diffSHA=%q", mismatched[0].Additions, mismatched[0].Deletions, mismatched[0].diffSHA)
		}

		// Once detail matches shaB, update diff cleanly and allow terminal reuse.
		setMode("shaB_match")
		s.deliveryGitHubCache.entries = nil
		matched, partial2, err := s.querySessionPRsWithPrev(t.Context(), key, mismatched)
		if err != nil || partial2 || len(matched) != 1 {
			t.Fatalf("shaB_match query = (%+v, partial=%v, err=%v)", matched, partial2, err)
		}
		if matched[0].Additions != 120 || matched[0].Deletions != 15 || matched[0].diffSHA != "shaB" || !canReuseTerminalPR(matched[0], "merged", "shaB") {
			t.Fatalf("R2 P1-2: expected confirmed shaB diff (+120 -15) & reusable, got %+v", matched[0])
		}
	})
}

func TestSessionPRsR3Regressions_StaleTerminalRecoveryNotStarvedAndMissingDetailSHANotReusable(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	modeFile := filepath.Join(bin, "mode")
	logFile := filepath.Join(bin, "gh.log")
	t.Setenv("SESSION_GIT_R3_MODE", modeFile)
	t.Setenv("SESSION_GIT_R3_LOG", logFile)

	script := `#!/bin/sh
mode=$(cat "$SESSION_GIT_R3_MODE" 2>/dev/null || echo "")
endpoint=""
for a in "$@"; do
  case "$a" in
    repos/*) endpoint="$a" ;;
  esac
done
printf '%s:%s\n' "$mode" "$endpoint" >> "$SESSION_GIT_R3_LOG"
case "$mode:$endpoint" in
  seed_closed:repos/project/repo/pulls)
    echo '[{"number":50,"html_url":"https://github.com/project/repo/pull/50","state":"closed","title":"Closed 50","head":{"sha":"sha50","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  seed_two_closed:repos/project/repo/pulls)
    echo '[{"number":49,"html_url":"https://github.com/project/repo/pull/49","state":"closed","title":"Closed 49","head":{"sha":"sha49","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":50,"html_url":"https://github.com/project/repo/pull/50","state":"closed","title":"Closed 50","head":{"sha":"sha50","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  list_fail:repos/project/repo/pulls)
    echo "github 502" >&2; exit 1
    ;;
  four_open_plus_closed:repos/project/repo/pulls)
    echo '[{"number":51,"html_url":"https://github.com/project/repo/pull/51","state":"open","title":"Open 51","head":{"sha":"sha51","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":52,"html_url":"https://github.com/project/repo/pull/52","state":"open","title":"Open 52","head":{"sha":"sha52","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":53,"html_url":"https://github.com/project/repo/pull/53","state":"open","title":"Open 53","head":{"sha":"sha53","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":54,"html_url":"https://github.com/project/repo/pull/54","state":"open","title":"Open 54","head":{"sha":"sha54","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":50,"html_url":"https://github.com/project/repo/pull/50","state":"closed","title":"Closed 50","head":{"sha":"sha50","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  churn1:repos/project/repo/pulls)
    echo '[{"number":51,"html_url":"https://github.com/project/repo/pull/51","state":"open","title":"Open 51","head":{"sha":"sha51a","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":52,"html_url":"https://github.com/project/repo/pull/52","state":"open","title":"Open 52","head":{"sha":"sha52a","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":53,"html_url":"https://github.com/project/repo/pull/53","state":"open","title":"Open 53","head":{"sha":"sha53a","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":54,"html_url":"https://github.com/project/repo/pull/54","state":"open","title":"Open 54","head":{"sha":"sha54a","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":49,"html_url":"https://github.com/project/repo/pull/49","state":"closed","title":"Closed 49","head":{"sha":"sha49","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":50,"html_url":"https://github.com/project/repo/pull/50","state":"closed","title":"Closed 50","head":{"sha":"sha50","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  churn2:repos/project/repo/pulls)
    echo '[{"number":51,"html_url":"https://github.com/project/repo/pull/51","state":"open","title":"Open 51","head":{"sha":"sha51b","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":52,"html_url":"https://github.com/project/repo/pull/52","state":"open","title":"Open 52","head":{"sha":"sha52b","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":53,"html_url":"https://github.com/project/repo/pull/53","state":"open","title":"Open 53","head":{"sha":"sha53b","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":54,"html_url":"https://github.com/project/repo/pull/54","state":"open","title":"Open 54","head":{"sha":"sha54b","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":49,"html_url":"https://github.com/project/repo/pull/49","state":"closed","title":"Closed 49","head":{"sha":"sha49","ref":"feat/r3","repo":{"full_name":"example/fork"}}},{"number":50,"html_url":"https://github.com/project/repo/pull/50","state":"closed","title":"Closed 50","head":{"sha":"sha50","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;

  shaA_seed:repos/project/repo/pulls)
    echo '[{"number":61,"html_url":"https://github.com/project/repo/pull/61","state":"open","title":"PR 61","head":{"sha":"shaA","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  shaA_seed:repos/project/repo/pulls/61)
    echo '{"number":61,"additions":100,"deletions":10,"head":{"sha":"shaA"}}'
    ;;
  shaB_missing_detail_sha:repos/project/repo/pulls)
    echo '[{"number":61,"html_url":"https://github.com/project/repo/pull/61","state":"closed","merged_at":"2026-12-21T00:00:00Z","title":"PR 61","head":{"sha":"shaB","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  shaB_missing_detail_sha:repos/project/repo/pulls/61)
    echo '{"number":61,"additions":140,"deletions":22}'
    ;;
  shaB_exact_detail_sha:repos/project/repo/pulls)
    echo '[{"number":61,"html_url":"https://github.com/project/repo/pull/61","state":"closed","merged_at":"2026-12-21T00:00:00Z","title":"PR 61","head":{"sha":"shaB","ref":"feat/r3","repo":{"full_name":"example/fork"}}}]'
    ;;
  shaB_exact_detail_sha:repos/project/repo/pulls/61)
    echo '{"number":61,"additions":120,"deletions":15,"head":{"sha":"shaB"}}'
    ;;

  *:repos/project/repo/pulls/*)
    num="${endpoint##*/}"
    sha="sha${num}"
    case "$mode:$num" in
      churn1:51|churn1:52|churn1:53|churn1:54) sha="sha${num}a" ;;
      churn2:51|churn2:52|churn2:53|churn2:54) sha="sha${num}b" ;;
    esac
    echo "{\"number\":$num,\"additions\":${num},\"deletions\":5,\"head\":{\"sha\":\"$sha\"}}"
    ;;
  *:repos/project/repo/commits/*/check-runs)
    echo '{"check_runs":[{"status":"completed","conclusion":"success"}]}'
    ;;
  *:repos/project/repo/commits/*/status)
    echo '{"statuses":[{"state":"success"}]}'
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	setMode := func(m string) {
		if err := os.WriteFile(modeFile, []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	key := sessionPRKey{"example/fork", "project/repo", "feat/r3"}

	// R3 P1-1: Stale closed PR must recover even when 4 open PRs compete for
	// sessionPRDetailLimit slots, and once recovered must be reused without refetching.
	t.Run("R3-P1-1_stale_closed_pr_recovers_despite_four_active_prs", func(t *testing.T) {
		dir := t.TempDir()
		s := &Server{}
		s.sessionGit.dirs = map[string]sessionGitDirEntry{
			dir: {&sessionGit{Branch: key.branch, Worktree: "checkout"}, []sessionPRKey{key}, time.Now().Add(time.Hour)},
		}

		// 1. Cache closed PR #50 with fresh ok 2/2.
		setMode("seed_closed")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)
		seeded := s.sessionGitAt(dir)
		if seeded == nil || len(seeded.Pulls) != 1 || seeded.Pulls[0].CI == nil || seeded.Pulls[0].CI.Stale || !seeded.Pulls[0].ciComplete {
			t.Fatalf("seed closed PR failed: %+v", seeded)
		}

		// 2. Outer list failure marks closed PR #50 stale and revokes ciComplete.
		setMode("list_fail")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)
		staleSnap := s.sessionGitAt(dir)
		if staleSnap == nil || len(staleSnap.Pulls) != 1 || !staleSnap.Pulls[0].CI.Stale || staleSnap.Pulls[0].ciComplete {
			t.Fatalf("expected stale closed PR after list_fail: %+v", staleSnap)
		}

		// 3. List recovers with 4 open PRs (#51-#54) + closed PR #50.
		// Within 3 successful refreshes, ALL 4 open PRs AND closed PR #50 must be fresh,
		// and on round 3 closed PR #50 should be reused with zero detail/CI refetches.
		setMode("four_open_plus_closed")
		for round := 1; round <= 3; round++ {
			if round == 3 {
				if err := os.WriteFile(logFile, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s.deliveryGitHubCache.entries = nil
			s.refreshSessionPRs(key)
		}
		got := s.sessionGitAt(dir)
		if got == nil || len(got.Pulls) != 5 {
			t.Fatalf("expected 5 PRs after recovery, got %+v", got)
		}
		byNum := map[int]sessionPR{}
		for _, pr := range got.Pulls {
			byNum[pr.Number] = pr
		}
		closedPR := byNum[50]
		if closedPR.CI == nil || closedPR.CI.State != "ok" || closedPR.CI.Stale || !closedPR.ciComplete {
			t.Fatalf("R3 P1-1: closed PR #50 stayed starved/stale after 3 refreshes: %+v ci=%+v", closedPR, closedPR.CI)
		}
		for _, num := range []int{51, 52, 53, 54} {
			pr := byNum[num]
			if pr.CI == nil || pr.CI.State != "ok" || pr.CI.Stale || !pr.ciComplete {
				t.Fatalf("R3 P1-1: active PR #%d not fresh after recovery: %+v ci=%+v", num, pr, pr.CI)
			}
		}
		logBytes, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(logBytes), "pulls/50") || strings.Contains(string(logBytes), "sha50/") {
			t.Fatalf("R3 P1-1: recovered closed PR #50 was not reused on round 3:\n%s", string(logBytes))
		}
	})

	// R3 P1-1 (harder rotation case): 4 active PRs changing SHA every round +
	// 2 stale closed PRs (#49, #50) must still rotate and recover both closed PRs.
	t.Run("R3-P1-1_rotating_recovery_with_churning_active_prs", func(t *testing.T) {
		dir := t.TempDir()
		s := &Server{}
		s.sessionGit.dirs = map[string]sessionGitDirEntry{
			dir: {&sessionGit{Branch: key.branch, Worktree: "checkout"}, []sessionPRKey{key}, time.Now().Add(time.Hour)},
		}

		setMode("seed_two_closed")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)

		setMode("list_fail")
		s.deliveryGitHubCache.entries = nil
		s.refreshSessionPRs(key)

		for _, mode := range []string{"churn1", "churn2"} {
			setMode(mode)
			s.deliveryGitHubCache.entries = nil
			s.refreshSessionPRs(key)
		}
		got := s.sessionGitAt(dir)
		byNum := map[int]sessionPR{}
		for _, pr := range got.Pulls {
			byNum[pr.Number] = pr
		}
		for _, num := range []int{49, 50} {
			pr := byNum[num]
			if pr.CI == nil || pr.CI.Stale || !pr.ciComplete {
				t.Fatalf("R3 P1-1: stale closed PR #%d starved under churning active PRs: %+v ci=%+v", num, pr, pr.CI)
			}
		}
	})

	// R3 P1-2: Detail response missing head.sha (empty string) when list has shaB
	// must NOT attribute +140 -22 to shaB or allow terminal reuse for shaB.
	t.Run("R3-P1-2_detail_missing_sha_not_cached_or_reusable", func(t *testing.T) {
		s := &Server{}
		setMode("shaA_seed")
		s.deliveryGitHubCache.entries = nil
		prev, partial0, err := s.querySessionPRsWithPrev(t.Context(), key, nil)
		if err != nil || partial0 || len(prev) != 1 || prev[0].diffSHA != "shaA" {
			t.Fatalf("seed shaA = (%+v, partial=%v, err=%v)", prev, partial0, err)
		}

		setMode("shaB_missing_detail_sha")
		s.deliveryGitHubCache.entries = nil
		missing, partial1, err := s.querySessionPRsWithPrev(t.Context(), key, prev)
		if err != nil || len(missing) != 1 {
			t.Fatalf("missing detail sha query = (%+v, partial=%v, err=%v)", missing, partial1, err)
		}
		if !partial1 {
			t.Fatalf("R3 P1-2: expected partialErr=true when detail omits head.sha for list shaB")
		}
		if missing[0].diffSHA == "shaB" || canReuseTerminalPR(missing[0], "merged", "shaB") {
			t.Fatalf("R3 P1-2: empty detail head.sha was attributed to shaB / marked reusable: pr=%+v reusable=%v",
				missing[0], canReuseTerminalPR(missing[0], "merged", "shaB"))
		}
		if missing[0].Additions != 100 || missing[0].Deletions != 10 || missing[0].diffSHA != "shaA" {
			t.Fatalf("R3 P1-2: expected preserved shaA diff (+100 -10), got +%d -%d diffSHA=%q",
				missing[0].Additions, missing[0].Deletions, missing[0].diffSHA)
		}

		setMode("shaB_exact_detail_sha")
		s.deliveryGitHubCache.entries = nil
		exact, partial2, err := s.querySessionPRsWithPrev(t.Context(), key, missing)
		if err != nil || partial2 || len(exact) != 1 {
			t.Fatalf("exact detail sha query = (%+v, partial=%v, err=%v)", exact, partial2, err)
		}
		if exact[0].Additions != 120 || exact[0].Deletions != 15 || exact[0].diffSHA != "shaB" || !canReuseTerminalPR(exact[0], "merged", "shaB") {
			t.Fatalf("R3 P1-2: expected confirmed shaB diff (+120 -15) & reusable, got %+v", exact[0])
		}
	})
}
