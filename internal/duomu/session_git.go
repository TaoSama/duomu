package duomu

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	Stale   bool   `json:"stale,omitempty"`
}

type sessionPR struct {
	Number     int          `json:"number"`
	URL        string       `json:"url"`
	State      string       `json:"state"`
	Title      string       `json:"title"`
	CI         *sessionPRCI `json:"ci,omitempty"`
	Additions  int          `json:"additions,omitempty"`
	Deletions  int          `json:"deletions,omitempty"`
	headSHA    string
	diffKnown  bool
	diffSHA    string
	ciComplete bool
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
	mu           sync.Mutex
	dirs         map[string]sessionGitDirEntry
	scans        map[string]bool
	queue        []string
	workers      int
	pulls        map[sessionPRKey]sessionPREntry
	enrichCursor map[sessionPRKey]int
	fetching     bool
	retryAt      time.Time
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
	sessionPRConcurrency = 6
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
	c := &s.sessionGit
	c.mu.Lock()
	prev := slices.Clone(c.pulls[key].pulls)
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), sessionGitHubTimeout)
	defer cancel()
	pulls, partialErr, err := s.querySessionPRsWithPrev(ctx, key, prev)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.fetching = false
	c.retryAt = now.Add(sessionPRInterval)
	if err != nil {
		// Keep the previous pulls while GitHub is unreachable or throttled,
		// cloning and marking any visible CI snapshots as stale (and revoking
		// ciComplete) so failed refreshes never publish a fresh solid green dot.
		// A failure for one repository must not postpone all the other keys.
		entry := c.pulls[key]
		entry.pulls = markSessionPRsStale(entry.pulls)
		entry.until = now.Add(sessionPRRetry)
		cacheSessionGit(&c.pulls, key, entry)
		return
	}
	ttl := sessionPRTTL
	if partialErr || hasStalePR(pulls) {
		ttl = sessionPRRetry
	}
	cacheSessionGit(&c.pulls, key, sessionPREntry{pulls, now.Add(ttl)})
}

func hasStalePR(pulls []sessionPR) bool {
	for i := range pulls {
		if pulls[i].CI != nil && pulls[i].CI.Stale {
			return true
		}
	}
	return false
}

func (s *Server) nextSessionPREnrichCursor(key sessionPRKey) int {
	c := &s.sessionGit
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.enrichCursor[key]
	cacheSessionGit(&c.enrichCursor, key, cur+1)
	return cur
}

func (s *Server) querySessionPRs(ctx context.Context, key sessionPRKey) ([]sessionPR, error) {
	pulls, _, err := s.querySessionPRsWithPrev(ctx, key, nil)
	return pulls, err
}

func clonePRCI(ci *sessionPRCI) *sessionPRCI {
	if ci == nil {
		return nil
	}
	cp := *ci
	return &cp
}

func markSessionPRsStale(pulls []sessionPR) []sessionPR {
	if len(pulls) == 0 {
		return pulls
	}
	out := make([]sessionPR, len(pulls))
	for i, pr := range pulls {
		pr.ciComplete = false
		if pr.CI != nil {
			ci := clonePRCI(pr.CI)
			if ci.State != "unknown" {
				ci.Stale = true
			}
			pr.CI = ci
		}
		out[i] = pr
	}
	return out
}

func isTerminalPRState(state string) bool {
	return state == "merged" || state == "closed"
}

func canReuseTerminalPR(prev sessionPR, state, headSHA string) bool {
	if headSHA == "" || prev.headSHA != headSHA {
		return false
	}
	if !isTerminalPRState(state) || !isTerminalPRState(prev.State) {
		return false
	}
	if !prev.diffKnown || prev.diffSHA != headSHA {
		return false
	}
	if !prev.ciComplete {
		return false
	}
	if prev.CI != nil && (prev.CI.Stale || prev.CI.State == "unknown" || prev.CI.State == "running") {
		return false
	}
	return true
}

func (s *Server) querySessionPRsWithPrev(ctx context.Context, key sessionPRKey, prev []sessionPR) ([]sessionPR, bool, error) {
	var found []struct {
		githubPull
		MergedAt *time.Time `json:"merged_at"`
	}
	repoOwner, _, _ := strings.Cut(key.headRepo, "/")
	err := s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/pulls", key.baseRepo), &found,
		"-f", "head="+repoOwner+":"+key.branch, "-f", "state=all", "-f", fmt.Sprintf("per_page=%d", sessionPRLimit))
	if err != nil {
		return nil, false, err
	}
	prevByNum := make(map[int]sessionPR, len(prev))
	for _, p := range prev {
		prevByNum[p.Number] = p
	}
	type candidate struct {
		pr      sessionPR
		repo    string
		headSHA string
		prev    sessionPR
		hasPrev bool
		reused  bool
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
		sha := strings.TrimSpace(pr.Head.SHA)
		hasInlineDiff := pr.Additions > 0 || pr.Deletions > 0
		diffSHA := ""
		if hasInlineDiff {
			diffSHA = sha
		}
		cand := candidate{
			pr: sessionPR{
				Number:    ref.number,
				URL:       ref.URL(),
				State:     state,
				Title:     pr.Title,
				Additions: pr.Additions,
				Deletions: pr.Deletions,
				headSHA:   sha,
				diffKnown: hasInlineDiff,
				diffSHA:   diffSHA,
			},
			repo:    ref.repo,
			headSHA: sha,
		}
		if prevPR, ok := prevByNum[ref.number]; ok {
			cand.prev = prevPR
			cand.hasPrev = true
			if canReuseTerminalPR(prevPR, state, sha) {
				cand.pr.Additions = prevPR.Additions
				cand.pr.Deletions = prevPR.Deletions
				cand.pr.diffKnown = true
				cand.pr.diffSHA = prevPR.diffSHA
				cand.pr.ciComplete = true
				cand.pr.CI = clonePRCI(prevPR.CI)
				cand.reused = true
			}
		}
		cands = append(cands, cand)
	}

	// Partition non-reused candidates with a headSHA so active PRs still get
	// priority while stale/incomplete terminal PRs receive a rotating recovery
	// slot within sessionPRDetailLimit and cannot be starved indefinitely.
	var inactiveStale, activeNeeds, activeFresh, inactiveOther []int
	for i := range cands {
		if cands[i].reused || cands[i].headSHA == "" {
			continue
		}
		active := cands[i].pr.State == "open" || cands[i].pr.State == "draft"
		freshPrev := cands[i].hasPrev &&
			cands[i].prev.headSHA == cands[i].headSHA &&
			cands[i].prev.diffKnown && cands[i].prev.diffSHA == cands[i].headSHA &&
			cands[i].prev.ciComplete &&
			(cands[i].prev.CI == nil || !cands[i].prev.CI.Stale)
		if active {
			if freshPrev {
				activeFresh = append(activeFresh, i)
			} else {
				activeNeeds = append(activeNeeds, i)
			}
		} else {
			if cands[i].hasPrev && !freshPrev {
				inactiveStale = append(inactiveStale, i)
			} else {
				inactiveOther = append(inactiveOther, i)
			}
		}
	}

	totalEligible := len(inactiveStale) + len(activeNeeds) + len(activeFresh) + len(inactiveOther)
	cursor := 0
	if totalEligible > sessionPRDetailLimit {
		cursor = s.nextSessionPREnrichCursor(key)
	}
	var toEnrich []int
	selected := make([]bool, len(cands))
	pick := func(idx int) {
		if selected[idx] || len(toEnrich) >= sessionPRDetailLimit {
			return
		}
		selected[idx] = true
		toEnrich = append(toEnrich, idx)
	}
	pickRotated := func(bucket []int, max int) {
		n := len(bucket)
		if n == 0 || max <= 0 {
			return
		}
		start := cursor % n
		for k := 0; k < n && k < max && len(toEnrich) < sessionPRDetailLimit; k++ {
			pick(bucket[(start+k)%n])
		}
	}
	// Give stale terminal PRs one rotating recovery slot. Prioritize both active
	// buckets for the other slots, then let stale terminal PRs fill spare capacity.
	if len(inactiveStale) > 0 && sessionPRDetailLimit > 1 {
		pickRotated(inactiveStale, 1)
	}
	pickRotated(activeNeeds, sessionPRDetailLimit)
	pickRotated(activeFresh, sessionPRDetailLimit)
	pickRotated(inactiveStale, sessionPRDetailLimit)
	pickRotated(inactiveOther, sessionPRDetailLimit)

	// Preserve cached diff/CI on any non-selected PR so it does not silently
	// reset to +0 -0 / empty CI when many PRs exist.
	for i := range cands {
		if cands[i].reused || selected[i] || !cands[i].hasPrev {
			continue
		}
		if !cands[i].pr.diffKnown && cands[i].prev.diffKnown {
			cands[i].pr.Additions = cands[i].prev.Additions
			cands[i].pr.Deletions = cands[i].prev.Deletions
			cands[i].pr.diffKnown = true
			cands[i].pr.diffSHA = cands[i].prev.diffSHA
		}
		if cands[i].headSHA != "" && cands[i].prev.headSHA == cands[i].headSHA {
			if cands[i].pr.CI == nil && cands[i].prev.CI != nil {
				cands[i].pr.CI = clonePRCI(cands[i].prev.CI)
				cands[i].pr.ciComplete = cands[i].prev.ciComplete
			}
		}
	}

	var hadEnrichErr atomic.Bool
	if len(toEnrich) > 0 {
		sem := make(chan struct{}, sessionPRConcurrency)
		var wg sync.WaitGroup
		for _, idx := range toEnrich {
			idx := idx
			wg.Add(1)
			go func() {
				defer wg.Done()
				var prevPtr *sessionPR
				if cands[idx].hasPrev {
					prevPtr = &cands[idx].prev
				}
				if s.enrichSessionPR(ctx, sem, cands[idx].repo, &cands[idx].pr, cands[idx].headSHA, prevPtr) {
					hadEnrichErr.Store(true)
				}
			}()
		}
		wg.Wait()
	}

	pulls := make([]sessionPR, len(cands))
	for i := range cands {
		pulls[i] = cands[i].pr
	}
	return pulls, hadEnrichErr.Load(), nil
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

func acquireGitHubSlot(ctx context.Context, sem chan struct{}) bool {
	if sem == nil {
		return ctx.Err() == nil
	}
	select {
	case sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *Server) enrichSessionPR(ctx context.Context, sem chan struct{}, repo string, pr *sessionPR, headSHA string, prev *sessionPR) bool {
	needDetail := !pr.diffKnown || (headSHA != "" && pr.diffSHA != headSHA)
	needCI := headSHA != ""
	var (
		detail    githubPull
		detailErr error
		checks    githubCheckRuns
		checksErr error
		status    githubCommitStatus
		statusErr error
		wg        sync.WaitGroup
	)
	if needDetail {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !acquireGitHubSlot(ctx, sem) {
				detailErr = ctx.Err()
				return
			}
			defer func() { <-sem }()
			detailErr = s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/pulls/%d", repo, pr.Number), &detail)
		}()
	}
	if needCI {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if !acquireGitHubSlot(ctx, sem) {
				checksErr = ctx.Err()
				return
			}
			defer func() { <-sem }()
			checksErr = s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/commits/%s/check-runs", repo, headSHA), &checks, "-f", "per_page=100")
		}()
		go func() {
			defer wg.Done()
			if !acquireGitHubSlot(ctx, sem) {
				statusErr = ctx.Err()
				return
			}
			defer func() { <-sem }()
			statusErr = s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/commits/%s/status", repo, headSHA), &status)
		}()
	}
	wg.Wait()

	sameSHA := prev != nil && headSHA != "" && prev.headSHA == headSHA
	hadErr := false

	if needDetail {
		if detailErr == nil {
			detailSHA := strings.TrimSpace(detail.Head.SHA)
			if headSHA != "" && detailSHA != headSHA {
				// When the list already gave a head SHA, require the detail
				// response to echo the exact same non-empty SHA before trusting
				// its diff counts (guards against concurrent pushes, stale
				// caches, or partial responses missing head.sha).
				hadErr = true
				if prev != nil && prev.diffKnown {
					pr.Additions = prev.Additions
					pr.Deletions = prev.Deletions
					pr.diffKnown = true
					pr.diffSHA = prev.diffSHA
				}
			} else {
				pr.Additions = detail.Additions
				pr.Deletions = detail.Deletions
				pr.diffKnown = true
				if headSHA == "" {
					headSHA = detailSHA
					pr.headSHA = headSHA
				}
				pr.diffSHA = detailSHA
			}
		} else {
			hadErr = true
			if prev != nil && prev.diffKnown {
				pr.Additions = prev.Additions
				pr.Deletions = prev.Deletions
				// Keep the last confirmed diff snapshot across consecutive
				// failures while preserving its source diffSHA so refreshes
				// continue fetching the new headSHA until it succeeds.
				pr.diffKnown = true
				pr.diffSHA = prev.diffSHA
			}
		}
	}
	if needCI {
		ci := summarizePRCI(checks, checksErr, status, statusErr)
		if checksErr != nil || statusErr != nil {
			hadErr = true
			pr.ciComplete = false
			if sameSHA && prev.CI != nil && prev.CI.State != "unknown" && (ci == nil || ci.State == "unknown") {
				ci = clonePRCI(prev.CI)
			}
			if ci != nil && ci.State != "unknown" {
				ci.Stale = true
			}
		} else {
			pr.ciComplete = true
		}
		pr.CI = ci
	}
	return hadErr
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
	} else if checksErr != nil || statusErr != nil {
		state = "unknown"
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
