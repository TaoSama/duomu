package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	marketGitScheme     = "git:"
	marketGitIndexLimit = 1 << 20
)

var (
	marketGitSCP     = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*@[a-zA-Z0-9][a-zA-Z0-9.-]*:[a-zA-Z0-9_./~-]+$`)
	marketGitHost    = regexp.MustCompile(`^[a-zA-Z0-9:][a-zA-Z0-9.:-]*$`)
	marketGitUser    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
	marketGitURLPath = regexp.MustCompile(`^/[a-zA-Z0-9_./~-]+$`)
	marketGitRef     = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]{0,254}$`)
	marketGitCommit  = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	marketGitSlots   = make(chan struct{}, 2)
)

func validMarketGitURL(raw string) bool {
	if len(raw) > 1024 {
		return false
	}
	if marketGitSCP.MatchString(raw) {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "ssh") || !marketGitHost.MatchString(u.Hostname()) ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || !marketGitURLPath.MatchString(u.Path) {
		return false
	}
	if u.User != nil {
		_, hasPassword := u.User.Password()
		return u.Scheme == "ssh" && !hasPassword && marketGitUser.MatchString(u.User.Username())
	}
	return true
}

func validMarketGitRef(ref string) bool {
	if ref == "" {
		return true
	}
	if !marketGitRef.MatchString(ref) || strings.Contains(ref, "..") || strings.HasSuffix(ref, ".") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func cleanMarketGitPath(p string) bool {
	return len(p) < 1024 && cleanRel(p) && !strings.ContainsAny(p, "\\:\x00\n\r")
}

type marketGitRequest struct {
	Repo   string `json:"repo"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	Tree   string `json:"tree,omitempty"`
	Blob   string `json:"blob,omitempty"`
}

func (r marketGitRequest) validate() error {
	if !validMarketGitURL(r.Repo) || !validMarketGitRef(r.Ref) {
		return errors.New("Git 仓库地址或分支无效")
	}
	if r.Commit == "" && r.Tree == "" && r.Blob == "" {
		return nil
	}
	if !marketGitCommit.MatchString(r.Commit) || (r.Tree != "" && r.Blob != "") ||
		(r.Tree != "" && !cleanMarketGitPath(r.Tree)) || (r.Blob != "" && !cleanMarketGitPath(r.Blob)) ||
		(r.Tree == "" && r.Blob == "") {
		return errors.New("Git 安装包路径或提交无效")
	}
	return nil
}

func (r marketGitRequest) limit() int {
	if r.Commit == "" {
		return marketGitIndexLimit + 64 + 1
	}
	return marketTarMost
}

func (h *extHost) readGitIndex(ctx context.Context, m *ExtMarket) error {
	var body bytes.Buffer
	if err := h.marketGitFetch(ctx, m.FetchMachine, marketGitRequest{Repo: m.Repo, Ref: m.Ref}, &body); err != nil {
		return err
	}
	commit, data, ok := bytes.Cut(body.Bytes(), []byte{'\n'})
	if !ok || !marketGitCommit.Match(commit) || len(data) > marketGitIndexLimit {
		return errors.New("Git 市场索引响应无效")
	}
	var idx marketIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return errors.New("Git 市场索引不是合法的 JSON")
	}
	setMarketIndex(m, idx, string(commit), "")
	return nil
}

func (h *extHost) fetchGitEntry(ctx context.Context, mk ExtMarket, e *MarketEntry, dst string) error {
	req := marketGitRequest{Repo: mk.Repo, Ref: mk.Ref, Commit: mk.Commit, Tree: e.Path}
	if e.Package != nil {
		req.Blob, _ = strings.CutPrefix(e.Package.URL, marketGitScheme)
	}
	sum := sha256.New()
	return spoolPackage(h.home, func(w io.Writer) error {
		return h.marketGitFetch(ctx, mk.FetchMachine, req, io.MultiWriter(w, sum))
	}, func(f *os.File) error {
		if e.Package != nil {
			fi, err := f.Stat()
			if err != nil {
				return err
			}
			if fi.Size() != e.Package.Size || !strings.EqualFold(hex.EncodeToString(sum.Sum(nil)), e.Package.SHA256) {
				return errors.New("Git 安装包大小或校验和不匹配")
			}
		}
		return extractMarketArchive(f, dst)
	})
}

func executeMarketGit(ctx context.Context, req marketGitRequest, dst io.Writer) error {
	if err := req.validate(); err != nil {
		return err
	}
	select {
	case marketGitSlots <- struct{}{}:
		defer func() { <-marketGitSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	dir, err := os.MkdirTemp("", "duomu-market-git-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("ext: remove temporary Git repository: %v", err)
		}
	}()
	if _, err := marketGitCommand(ctx, dir, 4096, "init", "--bare", "--quiet", "--template="); err != nil {
		return err
	}
	ref := refOrHead(req.Ref)
	if req.Commit != "" {
		ref = req.Commit
	}
	fetch := func(ref string) error {
		_, err := marketGitCommand(ctx, dir, 4096, "fetch", "--quiet", "--depth=1", "--no-tags",
			"--no-recurse-submodules", "--no-auto-gc", "--", req.Repo, ref)
		return err
	}
	if err := fetch(ref); err != nil {
		// Some Git servers disallow fetching by object ID. Fetch the advertised
		// ref there and still require the exact indexed commit.
		if req.Commit == "" || ctx.Err() != nil {
			return err
		}
		if err := fetch(refOrHead(req.Ref)); err != nil {
			return err
		}
	}
	rawCommit, err := marketGitCommand(ctx, dir, 65, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(string(rawCommit))
	if !marketGitCommit.MatchString(commit) || (req.Commit != "" && req.Commit != commit) {
		return errors.New("Git 提交与市场索引不一致，请重新检查市场")
	}
	switch {
	case req.Tree != "":
		return marketGitOutput(ctx, dir, req.limit(), dst, "archive", "--format=tar.gz", commit+":"+req.Tree)
	case req.Blob != "":
		return marketGitOutput(ctx, dir, req.limit(), dst, "cat-file", "blob", commit+":"+req.Blob)
	default:
		for _, name := range []string{marketIndexFile, legacyMarketIndexFile} {
			object := commit + ":" + name
			if _, err := marketGitCommand(ctx, dir, 1, "cat-file", "-e", object); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			b, err := marketGitCommand(ctx, dir, marketGitIndexLimit, "cat-file", "blob", object)
			if err != nil {
				return err
			}
			_, err = dst.Write(append(rawCommit, b...))
			return err
		}
		return fmt.Errorf("Git 仓库没有 %s 或 %s", marketIndexFile, legacyMarketIndexFile)
	}
}

func marketGitCommand(ctx context.Context, dir string, limit int, args ...string) ([]byte, error) {
	var output bytes.Buffer
	if err := marketGitOutput(ctx, dir, limit, &output, args...); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func marketGitOutput(ctx context.Context, dir string, limit int, dst io.Writer, args ...string) error {
	config := []string{
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "protocol.allow=never", "-c", "protocol.ssh.allow=always", "-c", "protocol.https.allow=always",
		"-c", "http.followRedirects=false", "-c", "http.sslVerify=true",
		"-c", "credential.interactive=never", "-c", "fetch.fsckObjects=true",
		"-c", "tar.tar.gz.command=gzip -cn",
	}
	cmd := exec.CommandContext(ctx, "git", append(config, args...)...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "SSH_ASKPASS") })
	cmd.Env = append(cmd.Env, "GIT_ALLOW_PROTOCOL=ssh:https", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="+filepath.Join("/bin", "false"),
		"GIT_SSH_COMMAND=ssh -oBatchMode=yes -oStrictHostKeyChecking=yes -oClearAllForwardings=yes -oForwardAgent=no")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	writer := &limitedSectionWriter{dst: dst, remaining: limit}
	cmd.Stdout = writer
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if writer.truncated {
			return fmt.Errorf("Git %s 输出超过 %d 字节", args[0], limit)
		}
		// Git stderr may contain credential-helper output or URLs.
		return fmt.Errorf("Git %s 失败：%w", args[0], err)
	}
	return nil
}

func extractMarketArchive(tgz io.Reader, dst string) error {
	return extractTar(tgz, dst, marketTarMost, func(name string) (string, bool) {
		rel := strings.TrimPrefix(name, "./")
		return rel, rel != "" && rel != "."
	})
}
