package duomu

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type sessionGit struct {
	Branch       string      `json:"branch,omitempty"`
	Detached     string      `json:"detached,omitempty"`
	Worktree     string      `json:"worktree"`
	MainWorktree bool        `json:"main_worktree,omitempty"`
	Pulls        []sessionPR `json:"prs,omitempty"`
}

type sessionPRCI struct {
	State   string `json:"state"`
	Passed  int    `json:"passed,omitempty"`
	Total   int    `json:"total,omitempty"`
	Failed  int    `json:"failed,omitempty"`
	Running int    `json:"running,omitempty"`
}

type sessionPR struct {
	Number    int          `json:"number"`
	URL       string       `json:"url"`
	State     string       `json:"state"`
	Title     string       `json:"title"`
	CI        *sessionPRCI `json:"ci,omitempty"`
	Additions int          `json:"additions,omitempty"`
	Deletions int          `json:"deletions,omitempty"`
}

type sessionGitDirs map[string]*sessionGit

// A branch is identified by its push repository and ref. A clone can have
// both a fork (origin) and the destination repository (upstream).
type sessionPRKey struct{ headRepo, baseRepo, branch string }

type sessionGitDirEntry struct {
	git   *sessionGit
	keys  []sessionPRKey
	until time.Time
}

type sessionPREntry struct {
	pulls []sessionPR
	until time.Time
}

type sessionGitCache struct {
	mu       sync.Mutex
	dirs     map[string]sessionGitDirEntry
	scans    map[string]bool
	queue    []string
	workers  int
	pulls    map[sessionPRKey]sessionPREntry
	fetching bool
	retryAt  time.Time
}

const (
	sessionGitWorkers    = 4
	sessionGitCacheSize  = 1024
	sessionGitTTL        = 15 * time.Second
	sessionPRTTL         = 60 * time.Second
	sessionPRRetry       = 30 * time.Second
	sessionPRInterval    = 2 * time.Second
	sessionPRLimit       = 10
	sessionPRDetailLimit = 4
	sessionGitTimeout    = 3 * time.Second
	sessionGitHubTimeout = 8 * time.Second
)

// The session list and watch paths only read snapshots. A local probe or a
// GitHub request can finish after the current response, even on a slow mount.
func (s *Server) sessionGitAt(dir string) *sessionGit {
	if !filepath.IsAbs(dir) {
		return nil
	}
	c := &s.sessionGit
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	local := c.dirs[dir]
	if !now.Before(local.until) && !c.scans[dir] && len(c.scans) < sessionGitCacheSize {
		if c.scans == nil {
			c.scans = make(map[string]bool)
		}
		c.scans[dir] = true
		c.queue = append(c.queue, dir)
		if c.workers < sessionGitWorkers {
			c.workers++
			go s.scanSessionGitQueue()
		}
	}
	if local.git == nil {
		return nil
	}
	var pulls []sessionPR
	for _, key := range local.keys {
		pr := c.pulls[key]
		pulls = append(pulls, pr.pulls...)
		if !c.fetching && !now.Before(pr.until) && !now.Before(c.retryAt) {
			c.fetching = true
			go s.refreshSessionPRs(key)
		}
	}
	if len(pulls) == 0 {
		return local.git
	}
	git := *local.git
	git.Pulls = pulls
	return &git
}

func (s *Server) scanSessionGitQueue() {
	c := &s.sessionGit
	for {
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.queue = nil
			c.workers--
			c.mu.Unlock()
			return
		}
		dir := c.queue[0]
		c.queue[0] = ""
		c.queue = c.queue[1:]
		c.mu.Unlock()
		s.scanSessionGit(dir)
	}
}

func (s *Server) scanSessionGit(dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionGitTimeout)
	defer cancel()
	git, keys := readSessionGit(ctx, dir)
	c := &s.sessionGit
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.scans, dir)
	if ctx.Err() != nil {
		// A timed-out mount still has the last observed checkout.
		git, keys = c.dirs[dir].git, c.dirs[dir].keys
	}
	cacheSessionGit(&c.dirs, dir, sessionGitDirEntry{git, keys, time.Now().Add(sessionGitTTL)})
}

func cacheSessionGit[K comparable, V any](dst *map[K]V, key K, entry V) {
	if *dst == nil {
		*dst = make(map[K]V)
	}
	entries := *dst
	if _, exists := entries[key]; !exists && len(entries) >= sessionGitCacheSize {
		for evicted := range entries {
			delete(entries, evicted)
			break
		}
	}
	entries[key] = entry
}

func readSessionGit(ctx context.Context, dir string) (*sessionGit, []sessionPRKey) {
	// --path-format needs Git 2.31; older Git prints --git-common-dir
	// relative to dir.
	raw, _, err := worktreeGit(ctx, dir, "rev-parse", "--absolute-git-dir", "--git-common-dir", "--show-toplevel")
	if err != nil {
		return nil, nil
	}
	parts := strings.SplitN(raw, "\n", 3)
	if len(parts) != 3 {
		return nil, nil
	}
	common := checkoutGitPath(dir, parts[1])
	main := parts[0] == common
	if !main {
		// dir may name the checkout through a symlink that --absolute-git-dir resolved.
		a, errA := filepath.EvalSymlinks(parts[0])
		b, errB := filepath.EvalSymlinks(common)
		main = errA == nil && errB == nil && a == b
	}
	git := &sessionGit{MainWorktree: main, Worktree: filepath.Base(parts[2])}
	if git.MainWorktree {
		git.Worktree = "main"
	}
	ref, _, err := worktreeGit(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		git.Detached, _, err = worktreeGit(ctx, dir, "rev-parse", "--short=7", "HEAD")
		if err != nil {
			return nil, nil
		}
		return git, nil
	}
	git.Branch = strings.TrimPrefix(ref, "refs/heads/")
	return git, sessionBranchPRKeys(ctx, dir, git.Branch)
}

func sessionBranchPRKeys(ctx context.Context, dir, branch string) []sessionPRKey {
	raw, _, err := worktreeGit(ctx, dir, "config", "--null", "--get-regexp", "^(branch\\..*\\.(pushremote|remote)|remote\\..*\\.(url|pushurl)|remote\\.pushdefault)$")
	if err != nil {
		return nil
	}
	config := map[string]string{}
	for _, field := range strings.Split(raw, "\x00") {
		if name, value, ok := strings.Cut(field, "\n"); ok {
			config[name] = value
		}
	}
	remote := func(name string) string { return config["remote."+name+".url"] }
	branchRemote := "branch." + branch
	tracking := config[branchRemote+".remote"]
	if tracking == "." {
		tracking = "" // a branch tracking a local ref has no remote
	}
	push := firstNonEmpty(config[branchRemote+".pushremote"], config["remote.pushdefault"], tracking, "origin")
	head := deliveryGitHubRepo(firstNonEmpty(config["remote."+push+".pushurl"], remote(push)))
	if head == "" {
		return nil
	}
	keys := []sessionPRKey{{head, head, branch}}
	base := firstNonEmpty(deliveryGitHubRepo(remote("upstream")), deliveryGitHubRepo(remote(tracking)), deliveryGitHubRepo(remote("origin")))
	if base != "" && base != head {
		keys = append(keys, sessionPRKey{head, base, branch})
	}
	return keys
}

func (s *Server) refreshSessionPRs(key sessionPRKey) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionGitHubTimeout)
	defer cancel()
	pulls, err := s.querySessionPRs(ctx, key)
	c := &s.sessionGit
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.fetching = false
	c.retryAt = now.Add(sessionPRInterval)
	if err != nil {
		// Keep the previous success while GitHub is unreachable or throttled.
		// A failure for one repository must not postpone all the other keys.
		entry := c.pulls[key]
		entry.until = now.Add(sessionPRRetry)
		cacheSessionGit(&c.pulls, key, entry)
		return
	}
	cacheSessionGit(&c.pulls, key, sessionPREntry{pulls, now.Add(sessionPRTTL)})
}

func (s *Server) querySessionPRs(ctx context.Context, key sessionPRKey) ([]sessionPR, error) {
	var found []struct {
		githubPull
		MergedAt *time.Time `json:"merged_at"`
	}
	repoOwner, _, _ := strings.Cut(key.headRepo, "/")
	err := s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/pulls", key.baseRepo), &found,
		"-f", "head="+repoOwner+":"+key.branch, "-f", "state=all", "-f", fmt.Sprintf("per_page=%d", sessionPRLimit))
	if err != nil {
		return nil, err
	}
	type candidate struct {
		pr      sessionPR
		repo    string
		headSHA string
	}
	var cands []candidate
	for _, pr := range found {
		if pr.Head.Ref != key.branch || !strings.EqualFold(pr.Head.Repo.Name, key.headRepo) {
			continue
		}
		ref := parseDeliveryPR(pr.URL)
		if ref.number != pr.Number || ref.number == 0 || !strings.EqualFold(ref.repo, key.baseRepo) {
			continue
		}
		state := pr.State
		switch {
		case pr.MergedAt != nil:
			state = "merged"
		case state == "open" && pr.Draft:
			state = "draft"
		case state != "open" && state != "closed":
			continue
		}
		cands = append(cands, candidate{
			pr:      sessionPR{Number: ref.number, URL: ref.URL(), State: state, Title: pr.Title, Additions: pr.Additions, Deletions: pr.Deletions},
			repo:    ref.repo,
			headSHA: strings.TrimSpace(pr.Head.SHA),
		})
	}
	// Enrich active (open/draft) PRs first, then remaining PRs up to sessionPRDetailLimit.
	enriched := 0
	for pass := 0; pass < 2 && enriched < sessionPRDetailLimit; pass++ {
		for i := range cands {
			if enriched >= sessionPRDetailLimit {
				break
			}
			active := cands[i].pr.State == "open" || cands[i].pr.State == "draft"
			if (pass == 0) != active {
				continue
			}
			if cands[i].headSHA != "" {
				s.enrichSessionPR(ctx, cands[i].repo, &cands[i].pr, cands[i].headSHA)
				enriched++
			}
		}
	}
	pulls := make([]sessionPR, len(cands))
	for i := range cands {
		pulls[i] = cands[i].pr
	}
	return pulls, nil
}

type githubCheckRuns struct {
	CheckRuns []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"check_runs"`
}

type githubCommitStatus struct {
	Statuses []struct {
		State string `json:"state"`
	} `json:"statuses"`
}

func (s *Server) enrichSessionPR(ctx context.Context, repo string, pr *sessionPR, headSHA string) {
	if pr.Additions == 0 && pr.Deletions == 0 {
		var detail githubPull
		if err := s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/pulls/%d", repo, pr.Number), &detail); err == nil {
			pr.Additions = detail.Additions
			pr.Deletions = detail.Deletions
			if headSHA == "" {
				headSHA = strings.TrimSpace(detail.Head.SHA)
			}
		}
	}
	if headSHA != "" {
		pr.CI = s.queryPRCI(ctx, repo, headSHA)
	}
}

func (s *Server) queryPRCI(ctx context.Context, repo, sha string) *sessionPRCI {
	var checks githubCheckRuns
	checksErr := s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/commits/%s/check-runs", repo, sha), &checks, "-f", "per_page=100")
	var status githubCommitStatus
	statusErr := s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/commits/%s/status", repo, sha), &status)
	return summarizePRCI(checks, checksErr, status, statusErr)
}

func summarizePRCI(checks githubCheckRuns, checksErr error, status githubCommitStatus, statusErr error) *sessionPRCI {
	if checksErr != nil && statusErr != nil {
		return &sessionPRCI{State: "unknown"}
	}
	var passed, failed, running int
	if checksErr == nil {
		for _, run := range checks.CheckRuns {
			if run.Status != "completed" {
				running++
				continue
			}
			switch run.Conclusion {
			case "success":
				passed++
			case "failure", "timed_out", "cancelled", "action_required", "stale", "startup_failure":
				failed++
			case "neutral", "skipped", "":
				// Do not count neutral/skipped checks as failed or inflate active checks.
			default:
				failed++
			}
		}
	}
	if statusErr == nil {
		for _, st := range status.Statuses {
			switch st.State {
			case "success":
				passed++
			case "failure", "error":
				failed++
			case "pending":
				running++
			}
		}
	}
	total := passed + failed + running
	if total == 0 {
		if checksErr != nil || statusErr != nil {
			return &sessionPRCI{State: "unknown"}
		}
		return nil
	}
	state := "ok"
	if failed > 0 {
		state = "fail"
	} else if running > 0 {
		state = "running"
	}
	return &sessionPRCI{
		State:   state,
		Passed:  passed,
		Total:   total,
		Failed:  failed,
		Running: running,
	}
}

func (s *Server) gitForProjectPaths(paths projectPaths) sessionGitDirs {
	out := make(sessionGitDirs)
	for dir := range paths {
		if git := s.sessionGitAt(dir); git != nil {
			out[dir] = git
		}
	}
	return out
}

func cachedSessionGit(machine string) sessionGitDirs {
	titles.Lock()
	defer titles.Unlock()
	if c := titles.by[machine]; c != nil {
		return c.gitDirs
	}
	return nil
}
