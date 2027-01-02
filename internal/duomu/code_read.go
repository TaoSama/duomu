package duomu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The hub builds repository links. The computer running the Feishu extension
// chooses the executable locally and uses its existing login.
const (
	nodeCodeReadPath = "/api/node/code-read"
	codeReadTimeout  = 20 * time.Second
	codeCLIEnv       = "DUOMU_CODE_CLI"
	codeWebEnv       = "DUOMU_CODE_WEB_URL"
	codeSearchHits   = "16"
)

var (
	codeCLIName  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	codeRepoRe   = regexp.MustCompile(`^[A-Za-z0-9_][\w.-]*(?:/[\w.-]+)+$`)
	codeNumberRe = regexp.MustCompile(`^[1-9]\d{0,3}$`)
)

// Only a configured HTTPS origin can be used to recognize and return links.
func codeWebURL() string {
	raw := strings.TrimSpace(os.Getenv(codeWebEnv))
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?#") || (u.Path != "" && u.EscapedPath() != "/") {
		return ""
	}
	return "https://" + u.Host + "/"
}

func codeRepoOK(v string) bool { return codeRepoRe.MatchString(v) && !strings.Contains(v, "..") }

// codePathOK refuses an address: the CLI would take the repository from it.
func codePathOK(v string) bool {
	return v != "" && !strings.Contains(v, ":") && v == path.Clean(v) && !strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "..")
}

func codeNumberOK(v string) bool { return codeNumberRe.MatchString(v) }
func codeAnyOK(v string) bool    { return v != "" }

// codeReads are the only commands that run, with the flags each may carry.
var codeReads = map[string]map[string]func(string) bool{
	"repo list":   {"--query": codeAnyOK, "--page-size": codeNumberOK},
	"search code": {"--query": codeAnyOK, "--repo-filter": codeAnyOK, "--limit": codeNumberOK},
	"repo file":   {"--repo": codeRepoOK, "--path": codePathOK},
}

// codeReadRequest is a command and its flags, never a command line.
type codeReadRequest struct {
	Read  string            `json:"read"`
	Flags map[string]string `json:"flags"`
}

func (q codeReadRequest) args() ([]string, bool) {
	flags, ok := codeReads[q.Read]
	if !ok {
		return nil, false
	}
	args := append([]string{"--no-auto-upgrade", "--json", "codebase"}, strings.Fields(q.Read)...)
	for name, value := range q.Flags {
		if valid := flags[name]; valid == nil || !valid(value) || strings.ContainsAny(value, "\x00\r\n") {
			return nil, false
		}
		args = append(args, name+"="+value) // a value never reads as a flag
	}
	return args, true
}

func (s *Server) codeRead(ctx context.Context, read string, flags map[string]string, out any) error {
	if codeWebURL() == "" {
		return errors.New("code: repository URL not configured")
	}
	q := codeReadRequest{read, flags}
	args, ok := q.args()
	if !ok {
		return fmt.Errorf("code: %s: refused", read)
	}
	var raw []byte
	var err error
	if machine := s.larkReadMachine(); machine != "" {
		var res nodeLarkRead
		if err := s.callLarkNode(ctx, machine, nodeCodeReadPath, q, &res, &res.nodeLarkOutcome, "读代码"); err != nil {
			return fmt.Errorf("code: %w", err)
		}
		raw = []byte(res.Stdout)
	} else if raw, err = s.localCodeRead(ctx, args); err != nil {
		return err
	}
	var res struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
		Error  struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("code: %s: %w", read, err)
	}
	if res.Status != "success" {
		return fmt.Errorf("code: %s: %s", read, clip(orStr(res.Error.Code, res.Status), 80))
	}
	return json.Unmarshal(res.Data, out)
}

func (s *Server) localCodeRead(ctx context.Context, args []string) ([]byte, error) {
	name := strings.TrimSpace(os.Getenv(codeCLIEnv))
	if !filepath.IsAbs(name) && !codeCLIName.MatchString(name) {
		return nil, errors.New("code: reader not configured")
	}
	if s.codeReadRun != nil {
		return s.codeReadRun(ctx, args)
	}
	bin := name
	if !filepath.IsAbs(name) {
		bin = findBin(name, s.home)
	}
	if bin == "" {
		return nil, errors.New("code: reader is not installed")
	}
	// A version manager's directory for one shell is gone when that shell is;
	// what it points to stays, with the interpreter next to the command.
	dir, err := filepath.EvalSymlinks(filepath.Dir(bin))
	if err != nil {
		binCache.Delete(name)
		return nil, err
	}
	bin = filepath.Join(dir, filepath.Base(bin))
	if !filepath.IsAbs(name) {
		binCache.Store(name, bin)
	}
	ctx, cancel := context.WithTimeout(ctx, codeReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = os.TempDir() // inside a checkout it would guess a repository
	cmd.Env = append(os.Environ(), "PATH="+dir+string(filepath.ListSeparator)+os.Getenv("PATH"))
	out := &larkArtifactCappedWriter{max: maxLarkArtifactOutput}
	cmd.Stdout = out
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case out.exceeded:
		return nil, errors.New("code: the answer is too large")
	case err != nil:
		return nil, fmt.Errorf("code: %w", err)
	}
	return out.Bytes(), nil
}

func (s *Server) nodeCodeRead(w http.ResponseWriter, r *http.Request) {
	var q codeReadRequest
	if !decode(w, r, &q) {
		return
	}
	args, ok := q.args()
	if !ok {
		http.Error(w, "not a reader read", http.StatusBadRequest)
		return
	}
	out, err := s.localCodeRead(r.Context(), args)
	if err != nil {
		writeJSON(w, http.StatusOK, nodeLarkRead{nodeLarkOutcome: nodeLarkOutcome{Status: http.StatusBadGateway, ErrorMsg: err.Error()}})
		return
	}
	writeJSON(w, http.StatusOK, nodeLarkRead{Stdout: string(out)})
}

type codeRepo struct {
	Path        string `json:"Path"`
	Description string `json:"Description"`
}

type codeHit struct {
	Repo         string `json:"RepoName"`
	Path         string `json:"FilePath"`
	NotPermitted bool   `json:"NotPermitted"`
	Lines        []struct {
		Text string `json:"Line"`
	} `json:"Lines"`
}

// codeEntry is a file with its content, or a directory with what is in it.
type codeEntry struct {
	Type      string `json:"Type"`
	Encoding  string `json:"Encoding"`
	Content   string `json:"Content"`
	TooLarge  bool   `json:"TooLarge"`
	Truncated bool   `json:"Truncated"`
	Entries   []struct {
		Name string `json:"Name"`
		Type string `json:"Type"`
	} `json:"DirEntries"`
}

const (
	codeEntryFile = "normal_file"
	codeEntryDir  = "directory"
)

func (f codeEntry) text() (string, error) {
	if f.Type != codeEntryFile || f.TooLarge || f.Truncated {
		return "", fmt.Errorf("code: %s is not a readable file", clip(f.Type, 40))
	}
	raw := []byte(f.Content)
	switch f.Encoding {
	case "", "utf-8", "utf8":
	case "base64":
		var err error
		if raw, err = base64.StdEncoding.DecodeString(f.Content); err != nil {
			return "", err
		}
	default:
		return "", errors.New("code: unknown file encoding")
	}
	if !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0) {
		return "", errors.New("code: not a text file")
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n"), nil
}
