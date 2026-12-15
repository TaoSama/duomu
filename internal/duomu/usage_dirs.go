package duomu

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// usageDirInfo maps a session's starting working directory on one machine to a
// normalized project identity (development git repo vs non-development folder).
type usageDirInfo struct {
	Dir       string `json:"dir"`
	Project   string `json:"project"`
	Name      string `json:"name"`
	Host      string `json:"host,omitempty"`
	Place     string `json:"place"` // "dev" | "other" | "unknown"
	Worktree  bool   `json:"worktree,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

var (
	reModelRegionPrefix = regexp.MustCompile(`^(?:us|eu|ap|global)\.`)
	reModelVendorDot    = regexp.MustCompile(`^(?:anthropic|openai|google|meta|mistral|deepseek|cohere|amazon)\.`)
	reModelBedrockVer   = regexp.MustCompile(`-v\d+:\d+$`)
	reModelVertexDate   = regexp.MustCompile(`@\d{8}$`)
	reModelSnapDate     = regexp.MustCompile(`-20\d{6}(\[[^\]]+\])?$`)
)

// normalizeUsageModel strips gateway/provider prefixes and date snapshot
// suffixes while preserving context-window specifiers such as "[1m]".
func normalizeUsageModel(model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return "unknown"
	}
	if i := strings.LastIndexByte(m, '/'); i >= 0 && i < len(m)-1 {
		m = m[i+1:]
	}
	m = reModelRegionPrefix.ReplaceAllString(m, "")
	m = reModelVendorDot.ReplaceAllString(m, "")
	m = reModelBedrockVer.ReplaceAllString(m, "")
	m = reModelVertexDate.ReplaceAllString(m, "")
	m = reModelSnapDate.ReplaceAllString(m, "$1")
	m = strings.TrimSpace(m)
	if m == "" {
		return "unknown"
	}
	return m
}

type usageDirResolver struct {
	home  string
	mu    sync.Mutex
	cache map[string]usageDirInfo
}

func newUsageDirResolver(home string) *usageDirResolver {
	return &usageDirResolver{
		home:  home,
		cache: map[string]usageDirInfo{},
	}
}

func (r *usageDirResolver) resolve(dir string) usageDirInfo {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" || dir == "." {
		return usageDirInfo{Project: "unknown", Name: "未知", Place: "unknown"}
	}
	r.mu.Lock()
	if info, ok := r.cache[dir]; ok {
		r.mu.Unlock()
		return info
	}
	r.mu.Unlock()

	info := resolveUsageDir(dir, r.home)
	info.Dir = dir
	info.UpdatedAt = time.Now().Unix()

	r.mu.Lock()
	if prev, ok := r.cache[dir]; ok && prev.Project != "temp" && info.Project == "temp" {
		info = prev
	} else {
		r.cache[dir] = info
	}
	r.mu.Unlock()
	return info
}

func (r *usageDirResolver) snapshot(dirs []string) []usageDirInfo {
	if len(dirs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(dirs))
	out := make([]usageDirInfo, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, r.resolve(d))
	}
	return out
}

func resolveUsageDir(dir, home string) usageDirInfo {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return usageDirInfo{Project: "unknown", Name: "未知", Place: "unknown"}
	}
	cleanHome := ""
	realHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
		if rh, err := filepath.EvalSymlinks(cleanHome); err == nil {
			realHome = filepath.Clean(rh)
		}
	}
	isHome := clean == cleanHome || (realHome != "" && clean == realHome)
	if !isHome && realHome != "" {
		if rd, err := filepath.EvalSymlinks(clean); err == nil && filepath.Clean(rd) == realHome {
			isHome = true
		}
	}

	// Home directory itself: only check home/.git directly, never let a dotfiles
	// repo in ~ swallow non-git subdirectories underneath ~.
	if isHome {
		if gitDir, wt, ok := probeGitDot(clean); ok {
			return gitRepoInfo(clean, gitDir, wt)
		}
		return usageDirInfo{Dir: clean, Project: "home", Name: "主目录", Place: "other"}
	}

	// Walk upwards looking for a .git file/directory, stopping before ~ and /.
	cur := clean
	for {
		if cur == "/" || cur == "." || cur == cleanHome || (realHome != "" && cur == realHome) {
			break
		}
		if gitDir, wt, ok := probeGitDot(cur); ok {
			return gitRepoInfo(cur, gitDir, wt)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	underHome := false
	if cleanHome != "" && strings.HasPrefix(clean, cleanHome+string(filepath.Separator)) {
		underHome = true
	} else if realHome != "" && strings.HasPrefix(clean, realHome+string(filepath.Separator)) {
		underHome = true
	}
	if !underHome && isUsageTempDir(clean) {
		return usageDirInfo{Dir: clean, Project: "temp", Name: "临时目录", Place: "other"}
	}
	base := filepath.Base(clean)
	if base == "" || base == "/" || base == "." {
		return usageDirInfo{Dir: clean, Project: "unknown", Name: "未知", Place: "unknown"}
	}
	return usageDirInfo{
		Dir:     clean,
		Project: "folder:" + strings.ToLower(base),
		Name:    base,
		Place:   "other",
	}
}

func isUsageTempDir(clean string) bool {
	prefixes := []string{"/tmp", "/var/tmp", "/private/tmp", "/private/var/folders", "/var/folders"}
	if td := filepath.Clean(os.TempDir()); td != "" && td != "/" {
		prefixes = append(prefixes, td)
	}
	for _, p := range prefixes {
		if clean == p || strings.HasPrefix(clean, p+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// probeGitDot inspects dir/.git. For worktrees/submodules where .git is a file
// containing "gitdir: ...", it follows commondir to locate the shared repo dir.
func probeGitDot(dir string) (commonGitDir string, worktree bool, ok bool) {
	dot := filepath.Join(dir, ".git")
	fi, err := os.Stat(dot)
	if err != nil {
		return "", false, false
	}
	if fi.IsDir() {
		return dot, false, true
	}
	b, err := os.ReadFile(dot)
	if err != nil {
		return "", false, false
	}
	line := strings.TrimSpace(string(b))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", false, false
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	if cb, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		cd := strings.TrimSpace(string(cb))
		if cd != "" {
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(gitDir, cd)
			}
			return filepath.Clean(cd), true, true
		}
	}
	return gitDir, true, true
}

func gitRepoInfo(root, commonGitDir string, worktree bool) usageDirInfo {
	if raw := readGitRemoteURL(filepath.Join(commonGitDir, "config")); raw != "" {
		if host, keyPath, dispName, ok := normalizeGitRemote(raw); ok {
			return usageDirInfo{
				Dir:      root,
				Project:  "git:" + host + "/" + keyPath,
				Name:     dispName,
				Host:     host,
				Place:    "dev",
				Worktree: worktree,
			}
		}
	}
	if sha := gitRootCommit(root); sha != "" {
		return usageDirInfo{
			Dir:      root,
			Project:  "local:" + sha,
			Name:     filepath.Base(root),
			Place:    "dev",
			Worktree: worktree,
		}
	}
	base := filepath.Base(root)
	return usageDirInfo{
		Dir:      root,
		Project:  "local:dir:" + strings.ToLower(base),
		Name:     base,
		Place:    "dev",
		Worktree: worktree,
	}
}

// readGitRemoteURL parses .git/config preferring origin > upstream > first remote.
func readGitRemoteURL(configPath string) string {
	f, err := os.Open(configPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	remotes := map[string]string{}
	var order []string
	curRemote := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			curRemote = ""
			inner := strings.TrimSpace(line[1 : len(line)-1])
			if strings.HasPrefix(inner, "remote ") {
				rest := strings.TrimSpace(strings.TrimPrefix(inner, "remote "))
				if len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"' {
					curRemote = rest[1 : len(rest)-1]
				}
			}
			continue
		}
		if curRemote == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "url") {
			val := strings.TrimSpace(v)
			if val != "" {
				if _, seen := remotes[curRemote]; !seen {
					order = append(order, curRemote)
				}
				remotes[curRemote] = val
			}
		}
	}
	if u := remotes["origin"]; u != "" {
		return u
	}
	if u := remotes["upstream"]; u != "" {
		return u
	}
	if len(order) > 0 {
		return remotes[order[0]]
	}
	return ""
}

var lowercaseGitHosts = map[string]bool{
	"github.com":    true,
	"gitlab.com":    true,
	"bitbucket.org": true,
	"codeberg.org":  true,
	"gitee.com":     true,
	"dev.azure.com": true,
}

func normalizeGitRemote(raw string) (host, keyPath, displayName string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", false
	}
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")

	var rest string
	switch {
	case strings.Contains(s, "://"):
		_, rest, _ = strings.Cut(s, "://")
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			if slash := strings.IndexByte(rest, '/'); slash < 0 || at < slash {
				rest = rest[at+1:]
			}
		}
		h, p, hasSlash := strings.Cut(rest, "/")
		if !hasSlash || h == "" || p == "" {
			return "", "", "", false
		}
		host, rest = h, p
	default:
		// SCP-like: git@github.com:owner/repo
		if at := strings.IndexByte(s, '@'); at >= 0 {
			s = s[at+1:]
		}
		h, p, hasColon := strings.Cut(s, ":")
		if !hasColon || h == "" || p == "" || strings.Contains(h, "/") {
			return "", "", "", false
		}
		host, rest = h, p
	}

	// Strip port if present.
	if col := strings.LastIndexByte(host, ':'); col >= 0 {
		host = host[:col]
	}
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "ssh.")
	if host == "" {
		return "", "", "", false
	}

	cleanPath := strings.Trim(rest, "/")
	if cleanPath == "" {
		return "", "", "", false
	}
	parts := strings.Split(cleanPath, "/")
	if len(parts) >= 2 {
		displayName = parts[len(parts)-2] + "/" + parts[len(parts)-1]
	} else {
		displayName = parts[0]
	}
	keyPath = cleanPath
	if lowercaseGitHosts[host] {
		keyPath = strings.ToLower(cleanPath)
	}
	return host, keyPath, displayName, true
}

func gitRootCommit(root string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-list", "--max-parents=0", "HEAD").Output()
	if err != nil {
		return ""
	}
	lines := strings.Fields(string(out))
	if len(lines) == 0 {
		return ""
	}
	sort.Strings(lines)
	sha := lines[0]
	if len(sha) > 12 {
		sha = sha[:12]
	}
	return sha
}
