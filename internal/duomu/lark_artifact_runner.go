package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The reader reads Feishu as the user through lark-cli's user OAuth, on the
// computer the Feishu extension (larkx) runs on: that is where the user signs
// in to Feishu, and the read follows the extension when it moves.
const (
	larkArtifactReadTimeout = 30 * time.Second
	maxLarkArtifactStderr   = 64 << 10
	nodeLarkReadPath        = "/api/node/lark-read"
	// nodeLarkReadWait leaves the node's own read timeout room to answer; the
	// caller's request budget (one read can be several commands) still bounds it.
	nodeLarkReadWait = larkArtifactReadTimeout + 10*time.Second
)

// larkReadFlags are the lark-cli reads the reader issues, with the flags each
// may carry and the value a flag must have ("" takes any value that is not a
// flag). A node runs nothing else: no output files, other identities or profiles.
var larkReadFlags = map[[2]string]map[string]string{
	{"docs", "+fetch"}: {"--doc": "", "--doc-format": "xml", "--detail": "with-ids",
		"--scope": "section", "--start-block-id": ""},
	{"wiki", "+node-get"}:        {"--node-token": ""},
	{"sheets", "+workbook-info"}: {"--url": ""},
	{"sheets", "+csv-get"}:       {"--url": "", "--sheet-id": "", "--max-chars": "", "--range": ""},
	{"sheets", "+sheet-info"}:    {"--url": "", "--sheet-id": "", "--jq": larkSheetInfoJQ},
	{"sheets", "+cells-get"}: {"--url": "", "--sheet-id": "", "--range": "", "--include": larkCellsInclude,
		"--max-chars": larkCellsMaxChars, "--jq": larkCellsJQ},
	{"sheets", "+filter-list"}:  {"--url": "", "--sheet-id": ""},
	{"contact", "+search-user"}: {"--user-ids": "", "--lang": "", "--page-size": larkPeoplePage},
}

// larkReadValues narrows free-form values further for the reads whose
// values the hub builds from IDs rather than from a share link.
var larkReadValues = map[[2]string]map[string]func(string) bool{
	{"contact", "+search-user"}: {
		"--user-ids": func(v string) bool {
			ids := strings.Split(v, ",")
			return len(ids) <= maxLarkLookupUsers && !slices.ContainsFunc(ids, func(id string) bool { return !larkUserID.MatchString(id) })
		},
		"--lang": func(v string) bool { return v == "en_us" || v == "zh_cn" },
	},
}

// larkReadIdentity: every read is the user's own OAuth, answered as JSON.
var larkReadIdentity = map[string]string{"--as": "user", "--format": "json"}

var (
	errLarkCLIMissing  = errors.New("lark-cli not installed")
	errLarkReadTimeout = larkReadError(http.StatusServiceUnavailable, "飞书内容读取超时，请稍后重试")
)

// larkCLIExecError carries a failing lark-cli run's stderr so envelope
// classification can read structured errors that newer lark-cli writes there.
type larkCLIExecError struct {
	err    error
	stderr []byte
}

func (e *larkCLIExecError) Error() string { return e.err.Error() }
func (e *larkCLIExecError) Unwrap() error { return e.err }

// nodeLarkRead is one lark-cli run on the extension's computer.
type nodeLarkRead struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr,omitempty"`
	Failed bool   `json:"failed,omitempty"` // the command exited with an error
	nodeLarkOutcome
}

// nodeLarkOutcome is how a node's lark-cli run went short of output.
type nodeLarkOutcome struct {
	Missing  bool   `json:"missing,omitempty"` // that computer has no lark-cli
	Status   int    `json:"status,omitempty"`  // a read error instead of output
	ErrorMsg string `json:"error,omitempty"`
}

// nodeLarkOutcomeOf turns a local lark-cli error into what the node reports;
// ok is false for any other error.
func nodeLarkOutcomeOf(err error) (out nodeLarkOutcome, ok bool) {
	var readErr *larkArtifactReadError
	switch {
	case errors.Is(err, errLarkCLIMissing):
		return nodeLarkOutcome{Missing: true}, true
	case errors.As(err, &readErr):
		return nodeLarkOutcome{Status: readErr.status, ErrorMsg: readErr.text}, true
	}
	return nodeLarkOutcome{}, err == nil
}

func larkReadAllowed(args []string) bool {
	if len(args) > 0 && args[0] == "api" {
		return larkAPIReadAllowed(args)
	}
	if len(args) < 2 || len(args)%2 != 0 {
		return false
	}
	read := [2]string{args[0], args[1]}
	flags, ok := larkReadFlags[read]
	if !ok {
		return false
	}
	values := larkReadValues[read]
	seen := map[string]bool{}
	for i := 2; i < len(args); i += 2 {
		name, value := args[i], args[i+1]
		want, ok := flags[name]
		if !ok {
			want, ok = larkReadIdentity[name]
		}
		if !ok || seen[name] || value == "" || strings.HasPrefix(value, "-") || want != "" && value != want ||
			values[name] != nil && !values[name](value) {
			return false
		}
		seen[name] = true
	}
	return seen["--as"] && seen["--format"]
}

func (s *Server) runLarkArtifactCommand(ctx context.Context, args []string) ([]byte, error) {
	if machine := s.larkReadMachine(); machine != "" {
		return s.runNodeLarkCLI(ctx, machine, args)
	}
	out, err := s.localLarkCLI(ctx, args)
	if errors.Is(err, errLarkCLIMissing) {
		return nil, larkReadError(http.StatusServiceUnavailable, "飞书扩展所在的 hub 尚未安装飞书读取工具 lark-cli")
	}
	return out, err
}

// localLarkCLI runs lark-cli on this computer (larkArtifactRun stands in for it in tests).
func (s *Server) localLarkCLI(ctx context.Context, args []string) ([]byte, error) {
	if s.larkArtifactRun != nil {
		return s.larkArtifactRun(ctx, args)
	}
	return runLarkCLI(ctx, s.home, args)
}

// larkReadMachine is the computer the Feishu extension runs on ("" is the hub).
func (s *Server) larkReadMachine() string {
	extHost := s.currentExt()
	if extHost == nil {
		return ""
	}
	if run := extHost.run(larkxID); run != nil {
		return run.set.Machine
	}
	return extHost.setting(larkxID).Machine
}

func (s *Server) runNodeLarkCLI(ctx context.Context, machine string, args []string) ([]byte, error) {
	var out nodeLarkRead
	if err := s.callLarkNode(ctx, machine, nodeLarkReadPath, map[string][]string{"args": args}, &out, &out.nodeLarkOutcome, "读取"); err != nil {
		return nil, err
	}
	if out.Failed {
		err := errors.New("lark-cli failed")
		if out.Stderr != "" {
			err = &larkCLIExecError{err: err, stderr: []byte(out.Stderr)}
		}
		return []byte(out.Stdout), err
	}
	return []byte(out.Stdout), nil
}

// callLarkNode asks the Feishu extension's computer to run a reader lark-cli
// call and maps tunnel and lark-cli failures to reader errors. doing names
// what an older node without the route cannot do yet.
func (s *Server) callLarkNode(ctx context.Context, machine, path string, in, out any, outcome *nodeLarkOutcome, doing string) error {
	offline := larkReadError(http.StatusServiceUnavailable, fmt.Sprintf("飞书扩展所在的电脑 %s 暂时连不上，请稍后重试", machine))
	if s.herdr == nil {
		return offline
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return offline
	}
	ctx, cancel := context.WithTimeout(ctx, nodeLarkReadWait)
	defer cancel()
	err = nodeJSONWithStatusError(ctx, client, http.MethodPost, path, in, out,
		func(resp *http.Response) error {
			body := nodeErrorBody(resp, 256)
			// An older node refuses reads it does not know: 404/405 for a
			// new route, 400 for a new subcommand on an existing one.
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed ||
				resp.StatusCode == http.StatusBadRequest && strings.Contains(body, "not a reader read") {
				return larkReadError(http.StatusServiceUnavailable, fmt.Sprintf("飞书扩展所在的电脑 %s 上的 Duomu 版本较旧，升级后即可%s", machine, doing))
			}
			log.Printf("lark reader: %s on %s: HTTP %d %s", path, machine, resp.StatusCode, strings.TrimSpace(body))
			return larkReadError(http.StatusBadGateway, "飞书内容读取暂时不可用")
		})
	var readErr *larkArtifactReadError
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &readErr):
		return err
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errLarkReadTimeout
	case err != nil && ctx.Err() != nil:
		return ctx.Err() // the reader closed the request
	case errors.As(err, &syntaxErr) || errors.As(err, &typeErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF):
		log.Printf("lark reader: %s on %s: bad answer: %v", path, machine, err)
		return larkReadError(http.StatusBadGateway, "飞书内容读取暂时不可用")
	case err != nil:
		log.Printf("lark reader: %s on %s: %v", path, machine, err)
		return offline
	case outcome.Missing:
		return larkReadError(http.StatusServiceUnavailable, fmt.Sprintf("飞书扩展所在的电脑 %s 尚未安装飞书读取工具 lark-cli", machine))
	case outcome.Status != 0:
		return larkReadError(outcome.Status, outcome.ErrorMsg)
	}
	return nil
}

// nodeLarkReadHandler runs one reader lark-cli read on this computer.
func (s *Server) nodeLarkReadHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Args []string `json:"args"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !larkReadAllowed(body.Args) {
		http.Error(w, "not a reader read", http.StatusBadRequest)
		return
	}
	out, err := s.localLarkCLI(r.Context(), body.Args)
	res := nodeLarkRead{Stdout: string(out)}
	if outcome, ok := nodeLarkOutcomeOf(err); !ok {
		res.Failed = true
		var execErr *larkCLIExecError
		if errors.As(err, &execErr) && len(execErr.stderr) > 0 {
			res.Stderr = string(execErr.stderr)
		}
	} else if outcome != (nodeLarkOutcome{}) {
		res = nodeLarkRead{nodeLarkOutcome: outcome}
	}
	writeJSON(w, http.StatusOK, res)
}

// runLarkCLI runs lark-cli here, with this computer's own LARK_PROFILE.
func runLarkCLI(ctx context.Context, home string, args []string) ([]byte, error) {
	bin := findBin("lark-cli", home)
	if bin == "" {
		return nil, errLarkCLIMissing
	}
	if profile := strings.TrimSpace(os.Getenv("LARK_PROFILE")); profile != "" {
		args = append([]string{"--profile", profile}, args...)
	}
	return runLarkCLIBin(ctx, bin, args)
}

func runLarkCLIBin(ctx context.Context, bin string, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, larkArtifactReadTimeout)
	defer cancel()
	runArgs := slices.Clone(args)
	mediaDir := ""
	if slices.Contains(runArgs, "+media-preview") || slices.Contains(runArgs, "+media-download") {
		// Newer lark-cli restricts --output to paths under cwd; run inside the
		// private temp dir with a relative ./media path.
		for i := 0; i+1 < len(runArgs); i++ {
			if runArgs[i] == "--output" && filepath.IsAbs(runArgs[i+1]) {
				mediaDir = filepath.Dir(runArgs[i+1])
				runArgs[i+1] = "./" + filepath.Base(runArgs[i+1])
				break
			}
		}
	}
	cmd := exec.CommandContext(ctx, bin, runArgs...)
	if mediaDir != "" {
		cmd.Dir = mediaDir
	}
	// docs +fetch may write sidecars to its working directory even without
	// output flags. Give each invocation its own directory.
	fetchDir := ""
	if slices.Contains(runArgs, "+fetch") {
		dir, err := os.MkdirTemp("", "duomu-lark-doc-")
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("lark reader: clean up document resources: %v", err)
			}
		}()
		fetchDir = dir
		cmd.Dir = dir
	}
	stdout := &larkArtifactCappedWriter{max: maxLarkArtifactOutput}
	stderr := &larkArtifactCappedWriter{max: maxLarkArtifactStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if stdout.exceeded {
		return nil, larkReadError(http.StatusRequestEntityTooLarge, "飞书返回内容过大，请缩小分享范围后重试")
	}
	if ctx.Err() != nil {
		return nil, errLarkReadTimeout
	}
	if err != nil && len(stderr.Bytes()) > 0 {
		return stdout.Bytes(), &larkCLIExecError{err: err, stderr: stderr.Bytes()}
	}
	if err == nil && fetchDir != "" {
		resolved, resolveErr := resolveLarkHTMLSidecars(stdout.Bytes(), fetchDir)
		if resolveErr != nil || len(resolved) > maxLarkArtifactOutput {
			log.Printf("lark reader: HTML sidecars unavailable (size %d): %v", len(resolved), resolveErr)
			return stdout.Bytes(), nil
		}
		return resolved, nil
	}
	return stdout.Bytes(), err
}

type larkArtifactCappedWriter struct {
	buf      bytes.Buffer
	max      int
	exceeded bool
}

func (w *larkArtifactCappedWriter) Write(p []byte) (int, error) {
	if len(p) > w.max-w.buf.Len() {
		w.exceeded = true
		_, _ = w.buf.Write(p[:max(0, w.max-w.buf.Len())])
		return len(p), nil
	}
	_, _ = w.buf.Write(p)
	return len(p), nil
}

func (w *larkArtifactCappedWriter) Bytes() []byte { return w.buf.Bytes() }
