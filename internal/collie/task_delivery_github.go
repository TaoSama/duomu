package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var deliveryPRPath = regexp.MustCompile(`^/([A-Za-z0-9-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)(?:/(?:files|commits|checks|changes))?/?$`)
var deliveryRepoPath = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)

type deliveryPRRef struct {
	repo   string
	number int
}

func (p deliveryPRRef) URL() string {
	if p.number == 0 {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number)
}

func parseDeliveryPR(raw string) deliveryPRRef {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return deliveryPRRef{}
	}
	parts := deliveryPRPath.FindStringSubmatch(u.Path)
	if parts == nil || !validDeliveryRepo(parts[1]) {
		return deliveryPRRef{}
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil {
		return deliveryPRRef{}
	}
	return deliveryPRRef{parts[1], n}
}

func validDeliveryRepo(repo string) bool {
	name := filepath.Base(repo)
	return name != "." && name != ".." && deliveryRepoPath.MatchString(repo)
}

func deliveryGitHubRepo(remote string) string {
	remote = strings.TrimSpace(remote)
	if path, ok := strings.CutPrefix(remote, "git@github.com:"); ok {
		remote = "ssh://git@github.com/" + path
	} else if path, ok := strings.CutPrefix(remote, "github.com:"); ok {
		remote = "ssh://github.com/" + path
	}
	u, err := url.Parse(remote)
	if err != nil || !strings.EqualFold(u.Host, "github.com") || (u.Scheme != "https" && u.Scheme != "ssh") {
		return ""
	}
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if !validDeliveryRepo(repo) {
		return ""
	}
	return strings.ToLower(repo)
}

type deliveryPull struct {
	URL        string `json:"url"`
	Title      string `json:"title"`
	Number     int    `json:"number"`
	Repository string `json:"repository"`
	Body       string `json:"body,omitempty"`
	Status     string `json:"status"`
	Head       string `json:"head"`
	HeadRef    string `json:"head_ref"`
	Base       string `json:"base"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	Files      int    `json:"files"`
}

type githubPull struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	Merged bool   `json:"merged"`
	Head   struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo struct {
			Name string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			Name string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
	Files     int `json:"changed_files"`
}

func deliveryGit(ctx context.Context, cwd string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

const (
	deliveryGitHubTTL       = 15 * time.Second
	deliveryGitHubBackoff   = 30 * time.Second
	deliveryGitHubMaxCached = 64
	deliveryGitHubPage      = 30
)

type deliveryGitHubEntry struct {
	raw   []byte
	until time.Time
}

type deliveryGitHubCache struct {
	mu      sync.Mutex
	entries map[string]deliveryGitHubEntry
	retryAt time.Time
}

func (s *Server) deliveryGitHub(ctx context.Context, endpoint string, out any, params ...string) error {
	key := strings.Join(append([]string{endpoint}, params...), "\x00")
	cache := &s.deliveryGitHubCache
	cache.mu.Lock()
	cached := cache.entries[key]
	now := time.Now()
	backoff := now.Before(cache.retryAt)
	cache.mu.Unlock()
	if now.Before(cached.until) {
		return json.Unmarshal(cached.raw, out)
	}
	if backoff {
		return errors.New("GitHub API retry delayed")
	}

	args := append([]string{"api", "--hostname", "github.com", "--method", "GET", endpoint}, params...)
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	raw, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (bytes.Contains(exit.Stderr, []byte("(HTTP 429)")) ||
			bytes.Contains(exit.Stderr, []byte("(HTTP 403)")) && bytes.Contains(bytes.ToLower(exit.Stderr), []byte("rate limit"))) {
			cache.mu.Lock()
			cache.retryAt = time.Now().Add(deliveryGitHubBackoff)
			cache.mu.Unlock()
		}
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return err
	}
	if len(raw) <= 256<<10 {
		cache.mu.Lock()
		if len(cache.entries) >= deliveryGitHubMaxCached {
			for stale := range cache.entries {
				delete(cache.entries, stale)
				break
			}
		}
		if cache.entries == nil {
			cache.entries = make(map[string]deliveryGitHubEntry)
		}
		cache.entries[key] = deliveryGitHubEntry{raw, time.Now().Add(deliveryGitHubTTL)}
		cache.mu.Unlock()
	}
	return nil
}

func (s *Server) readDeliveryPull(ctx context.Context, ref deliveryPRRef) (taskDelivery, error) {
	var pr githubPull
	err := s.deliveryGitHub(ctx, fmt.Sprintf("repos/%s/pulls/%d", ref.repo, ref.number), &pr, "-H", "Accept: application/vnd.github.raw+json")
	if err != nil {
		return taskDelivery{}, err
	}
	got := parseDeliveryPR(pr.URL)
	if got.number != ref.number || pr.Number != ref.number || !strings.EqualFold(got.repo, ref.repo) {
		return taskDelivery{}, errors.New("GitHub returned a different PR")
	}
	status := pr.State
	if pr.Merged {
		status = "merged"
	} else if pr.Draft && status == "open" {
		status = "draft"
	}
	return taskDelivery{Status: "linked", PR: &deliveryPull{
		URL: got.URL(), Title: pr.Title, Repository: filepath.Base(got.repo), Number: got.number,
		Body: pr.Body, Status: status, Head: pr.Head.SHA, HeadRef: pr.Head.Ref, Base: pr.Base.Ref,
		Additions: pr.Additions, Deletions: pr.Deletions, Files: pr.Files,
	}}, nil
}

func (s *Server) readTaskDelivery(ctx context.Context, req taskDeliveryRequest) (taskDelivery, error) {
	if req.Capture {
		return taskDelivery{Cursor: s.captureDeliveryCursor(ctx, req)}, nil
	}
	if req.PR != "" {
		ref := parseDeliveryPR(req.PR)
		if ref.number == 0 {
			return taskDelivery{}, errors.New("invalid GitHub PR")
		}
		return s.readDeliveryPull(ctx, ref)
	}
	unknown := taskDelivery{Status: "unknown"}
	cwd := s.expand(req.Cwd)
	if req.Cwd == "" || s.isWorkbenchRouterDir(cwd) {
		return unknown, nil
	}
	if dir, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = dir
	}
	files := newDeliveryArtifacts(s)
	pushes, complete := s.deliveryPushes(ctx, req, cwd, files)
	unknown.Artifacts = files.items
	unknown.ExternalArtifacts = files.external
	if req.WorkOnly && !req.Versions {
		return unknown, nil
	}
	// Collect the branch before querying GitHub so a slow or unavailable
	// forge does not erase evidence verified on the worker node.
	branch := discoverDeliveryBranch(ctx, cwd, pushes)
	pr := unknown
	if !req.WorkOnly {
		forge, done := context.WithTimeout(ctx, deliveryRemotePRTimeout)
		result, err := s.discoverDeliveryCheckouts(forge, cwd, pushes, complete)
		done()
		if err == nil {
			pr = result
		}
		if pr.PR == nil {
			pr.Branch = branch
		}
	}
	if req.Versions && req.Cursor != nil {
		desired, dir := req.EvidenceHead, cwd
		if branch != nil {
			dir = branch.push.Dir
			if desired == "" {
				desired = branch.SHA
			}
		}
		if pr.PR != nil {
			desired = pr.PR.Head
		}
		pr.Head = desired
		if len(files.items) > 0 {
			if captured := files.captureEvidence(ctx, dir, desired); captured != "" {
				pr.Head = captured
			}
		}
		if complete || branch != nil {
			if change := findDeliveryChange(ctx, cwd, req.Cursor, branch); change != nil && !files.privatePath(change.dir) {
				pr.Change = change
			}
		}
		if pr.Head == "" && pr.Change != nil {
			pr.Head = pr.Change.Head
		}
	}
	pr.Artifacts = files.items
	pr.ExternalArtifacts = files.external
	return pr, nil
}

func (s *Server) discoverDeliveryCheckouts(ctx context.Context, cwd string, pushes []deliveryPush, complete bool) (taskDelivery, error) {
	unknown := taskDelivery{Status: "unknown"}
	common, err := deliveryGit(ctx, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return unknown, nil
	}
	// A worker can push from a linked worktree while its pane keeps the
	// original cwd. Every observed checkout contributes to the result.
	checkouts := map[string][]deliveryPush{cwd: nil}
	for _, push := range pushes {
		checkouts[push.Dir] = append(checkouts[push.Dir], push)
	}
	var linked *deliveryPull
	candidates := map[string]bool{}
	var queryErr error
	coverage := complete && len(checkouts) == 1
	for dir, observations := range checkouts {
		if dir != cwd {
			complete = false
			other, err := deliveryGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil || other != common {
				continue
			}
		}
		result, err := s.discoverDeliveryPull(ctx, dir, observations, coverage)
		if err != nil {
			queryErr = err
		}
		if result.Candidate != "" {
			candidates[result.Candidate] = true
		}
		if result.PR != nil {
			if linked != nil && !strings.EqualFold(linked.URL, result.PR.URL) {
				return unknown, nil
			}
			linked = result.PR
		}
		if result.Status != "none" {
			complete = false
		}
	}
	if linked != nil {
		return taskDelivery{Status: "linked", PR: linked}, nil
	}
	if complete {
		return taskDelivery{Status: "none"}, nil
	}
	if len(candidates) == 1 && len(checkouts) == 1 && queryErr == nil {
		for url := range candidates {
			unknown.Candidate = url
		}
	}
	return unknown, queryErr
}

func (s *Server) discoverDeliveryPull(ctx context.Context, cwd string, pushes []deliveryPush, complete bool) (taskDelivery, error) {
	unknown := taskDelivery{Status: "unknown"}
	branch, err := deliveryGit(ctx, cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return unknown, nil
	}
	head, err := deliveryGit(ctx, cwd, "rev-parse", "HEAD")
	if err != nil {
		return unknown, nil
	}
	remotes, err := deliveryGit(ctx, cwd, "remote", "-v")
	if err != nil {
		return unknown, nil
	}
	bases := map[string]bool{}
	pushRemotes := map[string]string{} // head repository → remote for its tracking reflog
	for line := range strings.SplitSeq(remotes, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			complete = false
			continue
		}
		repo := deliveryGitHubRepo(fields[1])
		if repo == "" {
			complete = false
			continue
		}
		bases[repo] = true
		if fields[2] == "(push)" {
			pushRemotes[repo] = fields[0]
		}
	}
	if len(pushRemotes) == 0 || !complete && len(pushes) == 0 {
		return unknown, nil
	}
	pushed := map[string]bool{}
	for _, p := range pushes {
		remote := pushRemotes[p.Repo]
		if remote == "" || p.Branch != branch {
			complete = false
			continue
		}
		if _, checked := pushed[p.Repo]; !checked {
			pushed[p.Repo] = pushedDeliveryHead(ctx, cwd, branch, head, p.Repo, remote, pushes)
		}
	}

	owners := map[string]bool{}
	for repo := range pushRemotes {
		// When coverage is incomplete, only query heads that can be linked.
		if complete || pushed[repo] {
			owner, _, _ := strings.Cut(repo, "/")
			owners[owner] = true
		}
	}
	var match deliveryPRRef
	candidates := map[deliveryPRRef]bool{}
	var truncated bool
	var queryErr error
	for base := range bases {
		for owner := range owners {
			var prs []githubPull
			endpoint := "repos/" + base + "/pulls"
			err := s.deliveryGitHub(ctx, endpoint, &prs, "-f", "head="+owner+":"+branch, "-f", "state=all", "-f", "per_page="+strconv.Itoa(deliveryGitHubPage))
			if err != nil {
				queryErr = err
				complete = false
				continue
			}
			// Even a stray result means the query cannot certify absence.
			truncated = truncated || len(prs) >= deliveryGitHubPage
			if prs == nil || len(prs) != 0 {
				complete = false
			}
			for _, pr := range prs {
				headRepo := strings.ToLower(pr.Head.Repo.Name)
				if pr.Head.Ref != branch || pr.Head.SHA != head || pushRemotes[headRepo] == "" ||
					!strings.EqualFold(pr.Base.Repo.Name, base) || pr.Number <= 0 {
					continue
				}
				ref := deliveryPRRef{base, pr.Number}
				candidates[ref] = true
				if !pushed[headRepo] {
					continue
				}
				if match.number != 0 && match != ref {
					return unknown, nil
				}
				match = ref
			}
		}
	}
	if match.number != 0 && !truncated {
		result, err := s.readDeliveryPull(ctx, match)
		// A push can race the separate details request.
		if err == nil && result.PR.Head != head {
			return unknown, nil
		}
		return result, err
	}
	if complete {
		for repo := range pushRemotes {
			var repoInfo struct {
				Fork   *bool `json:"fork"`
				Parent struct {
					Name string `json:"full_name"`
				} `json:"parent"`
				Source struct {
					Name string `json:"full_name"`
				} `json:"source"`
			}
			if err := s.deliveryGitHub(ctx, "repos/"+repo, &repoInfo); err != nil {
				return unknown, err
			}
			if repoInfo.Fork == nil || *repoInfo.Fork &&
				(!bases[strings.ToLower(repoInfo.Parent.Name)] || !bases[strings.ToLower(repoInfo.Source.Name)]) {
				return unknown, nil
			}
		}
		return taskDelivery{Status: "none"}, nil
	}
	if len(candidates) == 1 && queryErr == nil && !truncated {
		for candidate := range candidates {
			unknown.Candidate = candidate.URL()
		}
	}
	return unknown, queryErr
}

func pushedDeliveryHead(ctx context.Context, cwd, branch, head, repo, remote string, pushes []deliveryPush) bool {
	for _, p := range slices.Backward(pushes) {
		if p.Dir != cwd || p.Repo != repo || p.Branch != branch {
			continue
		}
		// An ordinary push prints its new object name. For a new branch Git
		// prints no SHA, so use the tracking ref's timestamped push entry.
		if p.Head != "" {
			if strings.HasPrefix(head, p.Head) {
				resolved, err := deliveryGit(ctx, cwd, "rev-parse", "--verify", p.Head+"^{commit}")
				if err == nil && resolved == head {
					return true
				}
			}
			continue
		}
		ref := "refs/remotes/" + remote + "/" + branch
		log, err := deliveryGit(ctx, cwd, "reflog", "show", "-20", "--date=unix", "--format=%H%x09%gD%x09%gs", ref)
		if err == nil && deliveryPushReflog(log, head, p.Started, p.Finished) {
			return true
		}
	}
	return false
}

func deliveryPushReflog(log, sha string, start, finish time.Time) bool {
	for line := range strings.SplitSeq(log, "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) != 3 || parts[0] != sha || parts[2] != "update by push" {
			continue
		}
		_, stamp, ok := strings.Cut(parts[1], "@{")
		sec, err := strconv.ParseInt(strings.TrimSuffix(stamp, "}"), 10, 64)
		if ok && err == nil && sec >= start.Unix() && sec <= finish.Unix() {
			return true
		}
	}
	return false
}
