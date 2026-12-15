package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// homePrefixRe matches the home directory a path starts with on the usual
// macOS and Linux layouts, including Linux homes on a separate data volume.
var homePrefixRe = regexp.MustCompile(`^(/Users/[^/]+|/data00/home/[^/]+|/home/[^/]+|/root)(/|$)`)

// rehome moves an absolute path under another computer's home to the same
// place under home: a shell on one computer expands "~" before the path
// reaches another. "" when p is not under a home other than this one.
func rehome(p, home string) string {
	if tildeIn(home, p) != p {
		return ""
	}
	m := homePrefixRe.FindStringSubmatch(p)
	if m == nil {
		return ""
	}
	return path.Join(home, p[len(m[1]):])
}

var errDirectoryNotFound = errors.New("directory not found")

// pathWithin reports whether target equals root or lies inside it.
func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveDir expands p against home and checks it is a directory here. A
// missing one under another computer's home is looked for under this home.
func resolveDir(home, p string) (string, error) {
	dir := expandIn(home, p)
	if isDir(dir) {
		return dir, nil
	}
	if alt := rehome(dir, home); alt != "" {
		if isDir(alt) {
			return alt, nil
		}
		return "", fmt.Errorf("%w: %s (nor %s)", errDirectoryNotFound, dir, alt)
	}
	return "", fmt.Errorf("%w: %s", errDirectoryNotFound, dir)
}

// launchDir checks the working directory on the computer opening the workspace.
func launchDir(home, p string) (string, error) {
	candidates := launchDirCandidates(home, p)
	dir, err := findLaunchDir(candidates)
	if dir == "" && err == nil {
		return "", fmt.Errorf("目录不存在：%s", strings.Join(candidates, "，也未找到 "))
	}
	return dir, err
}

func launchDirCandidates(home, p string) []string {
	dir := expandIn(home, p)
	candidates := []string{dir}
	if alt := rehome(dir, home); alt != "" {
		candidates = append(candidates, alt)
	}
	return candidates
}

func findLaunchDir(candidates []string) (string, error) {
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil {
			if !info.IsDir() {
				return "", fmt.Errorf("这不是目录：%s", candidate)
			}
			err = unix.Access(candidate, unix.X_OK)
		}
		switch {
		case err == nil:
			return candidate, nil
		case os.IsNotExist(err):
			continue
		case os.IsPermission(err):
			return "", fmt.Errorf("没有权限进入目录：%s", candidate)
		default:
			return "", fmt.Errorf("无法检查目录：%w", err)
		}
	}
	return "", nil
}

// checkedLaunchDir keeps blank and home launches compatible with older nodes.
func checkedLaunchDir(require bool, dir string) bool {
	dir = strings.TrimSpace(dir)
	return require && dir != "" && dir != "~" && dir != "~/"
}

// orHome keeps a directory resolveDir couldn't find from stopping anything:
// it falls back to home, and fallback says so for whoever asked.
func orHome(home, dir string, err error) (string, string) {
	if err != nil {
		return home, fmt.Sprintf("%v; using the home directory %s instead", err, home)
	}
	return dir, ""
}

// withCwd puts the directory a pane was opened in, and why if it fell back,
// into a launch's answer (the page toasts "warning").
func withCwd(v map[string]any, cwd, fallback string) map[string]any {
	v["cwd"] = cwd
	if fallback != "" {
		if w, ok := v["warning"].(string); ok {
			fallback += "; " + w
		}
		v["warning"] = fallback
	}
	return v
}

// resolveDirOn is resolveDir on computer m: another computer's node checks it.
// A path under a home the hub knows for another computer gets a second try
// as the same path under m's home, for homes resolveDir can't tell.
func (s *Server) resolveDirOn(m *Machine, p string) (string, error) {
	if m.Local {
		return resolveDir(s.home, p)
	}
	dir, err := s.remoteDir(m, p)
	if errors.Is(err, errDirectoryNotFound) {
		if t := s.rehomeFromFleet(m, p); t != p {
			if d, e := s.remoteDir(m, t); !errors.Is(e, errDirectoryNotFound) {
				dir, err = d, e
			}
		}
	}
	if err != nil {
		return "", err
	}
	if want := expandIn(m.Home, p); dir != want {
		log.Printf("%s: %s is not there, using %s", m.Name, want, dir)
	}
	return dir, nil
}

func (s *Server) rehomeFromFleet(m *Machine, p string) string {
	for _, o := range s.herdr.Machines() {
		if o.Home != "" && o.Home != m.Home {
			if t := tildeIn(o.Home, p); t != p {
				return t
			}
		}
	}
	return p
}

// remoteDir asks m's node, through its directory listing, where p is.
func (s *Server) remoteDir(m *Machine, p string) (string, error) {
	client, err := s.herdr.Client(m.ID)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://node/api/dirs?path="+url.QueryEscape(p), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("checking the directory on %s: %w", m.Name, err)
	}
	defer resp.Body.Close()
	var r struct {
		Path  string `json:"path"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", fmt.Errorf("checking the directory on %s: %s: %w", m.Name, resp.Status, err)
	}
	// Older nodes return only the error text, and also use 400 for read errors.
	if reason, ok := strings.CutPrefix(r.Error, errDirectoryNotFound.Error()+": "); resp.StatusCode == http.StatusBadRequest && ok {
		return "", fmt.Errorf("%w: %s on %s", errDirectoryNotFound, reason, m.Name)
	}
	if resp.StatusCode != http.StatusOK || r.Path == "" {
		return "", fmt.Errorf("%s on %s", r.Error, m.Name)
	}
	return r.Path, nil
}

// matchesTrustDir compares the path in the live menu on the pane's machine.
func (s *Server) matchesTrustDir(ctx context.Context, machine, dir, shown string) bool {
	_, ok := s.matchTrustDialogDir(ctx, machine, dir, []string{shown})
	return ok
}

// matchTrustDialogDir resolves which candidate path parsed from a trust dialog
// matches dir directly or after resolving symlinks on the pane's machine.
func (s *Server) matchTrustDialogDir(ctx context.Context, machine, dir string, candidates []string) (string, bool) {
	if len(candidates) == 0 || !filepath.IsAbs(dir) {
		return "", false
	}
	m, err := s.herdr.machine(machine)
	if err != nil {
		return "", false
	}
	cleanDir := filepath.Clean(dir)
	cleaned := make([]string, 0, len(candidates))
	for _, shown := range candidates {
		if m.Home != "" && (shown == "~" || strings.HasPrefix(shown, "~/")) {
			shown = expandIn(m.Home, shown)
		}
		if !filepath.IsAbs(shown) {
			continue
		}
		shown = filepath.Clean(shown)
		if shown == cleanDir {
			return shown, true
		}
		cleaned = append(cleaned, shown)
	}
	if len(cleaned) == 0 {
		return "", false
	}
	resolve := filepath.EvalSymlinks
	if !m.Local {
		client, err := s.herdr.Client(machine)
		if err != nil {
			return "", false
		}
		resolve = func(p string) (string, error) {
			var out struct{ Canonical string }
			err := nodeJSON(ctx, client, http.MethodGet, "/api/dirs?canonical="+url.QueryEscape(p), nil, &out)
			return out.Canonical, err
		}
	}
	want, err := resolve(dir)
	if err != nil || want == "" {
		return "", false
	}
	for _, shown := range cleaned {
		if actual, err := resolve(shown); err == nil && actual == want {
			return shown, true
		}
	}
	return "", false
}
