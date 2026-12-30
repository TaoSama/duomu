package duomu

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Getting a marketplace package's files onto the hub: either a directory of
// the repository at the pinned commit (path), or a built archive (package)
// checked against the index's SHA-256 and size. Extraction rejects links,
// paths outside the package directory, and files above the size limits.

const marketReleaseScheme = "release:" // package.url: release:<tag>/<file>

// MarketPackage is a built archive (.tar.gz with files at its root) from
// a GitHub release or a Git blob at the indexed commit.
type MarketPackage struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// release splits url into the release's tag and the asset's file name.
func (p *MarketPackage) release() (tag, file string, ok bool) {
	rest, ok := strings.CutPrefix(p.URL, marketReleaseScheme)
	if !ok {
		return "", "", false
	}
	tag, file, ok = strings.Cut(rest, "/")
	if !ok || tag == "" || file == "" || strings.ContainsAny(tag+file, "/?#% ") || strings.Contains(tag, "..") || file == "." || file == ".." {
		return "", "", false
	}
	return tag, file, true
}

func (p *MarketPackage) isGit() bool {
	return p != nil && strings.HasPrefix(p.URL, marketGitScheme)
}

func (p *MarketPackage) valid() bool {
	_, _, ok := p.release()
	if p.isGit() {
		ok = cleanMarketGitPath(strings.TrimPrefix(p.URL, marketGitScheme))
	}
	_, err := hex.DecodeString(p.SHA256)
	return ok && err == nil && len(p.SHA256) == 64 && p.Size > 0 && p.Size <= marketTarMost
}

// validEntry: an id, a version, and exactly one of path and package.
func validEntry(e MarketEntry) bool {
	if !extIDRe.MatchString(e.ID) || !validExtVersion(e.Version) {
		return false
	}
	if e.Package != nil {
		return e.Path == "" && e.Package.valid()
	}
	return cleanRel(e.Path)
}

// fetchEntry writes the files of e into dst.
func (h *extHost) fetchEntry(ctx context.Context, mk ExtMarket, e *MarketEntry, dst string) error {
	if validMarketGitURL(mk.Repo) {
		return h.fetchGitEntry(ctx, mk, e, dst)
	}
	repo, commit := mk.Repo, mk.Commit
	toks, err := h.marketTokens()
	if err != nil {
		return err
	}
	token := toks[repo]
	repoPath := marketRepoPath(repo)
	if e.Package == nil {
		return spoolPackage(h.home, func(w io.Writer) error {
			if _, err := marketGETTo(ctx, marketAPI+"/repos/"+repoPath+"/tarball/"+url.PathEscape(commit), "application/vnd.github+json", token, marketTarMost, "", w); err != nil {
				return fmt.Errorf("下载：%v", err)
			}
			return nil
		}, func(f *os.File) error { return extractSubdir(f, e.Path, dst) })
	}
	part, release, err := downloadMarketRelease(ctx, h.home, repoPath, token, e.Package)
	if err != nil {
		return fmt.Errorf("下载 %s：%w", e.Package.URL, err)
	}
	defer release()
	defer dropXferPull(part)
	f, err := os.Open(part)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractMarketArchive(f, dst)
}

// downloadMarketRelease checks the size and sha256 of the public or private asset.
// The caller has the file until release.
func downloadMarketRelease(ctx context.Context, home, repoPath, token string, p *MarketPackage) (part string, release func(), err error) {
	tag, file, ok := p.release()
	if !ok || !p.valid() {
		return "", nil, fmt.Errorf("索引里的 package 不对")
	}
	src := xferPullSource{sha: p.SHA256}
	if token == "" {
		src.url = marketWeb + "/" + repoPath + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(file)
	} else {
		if src.url, err = privateMarketReleaseURL(ctx, marketAPI+"/repos/"+repoPath, tag, file, token, p.Size); err != nil {
			return "", nil, err
		}
		src.header = http.Header{"Accept": {"application/octet-stream"}, "Authorization": {"Bearer " + token}}
	}
	part, size, release, err := pullPackage(ctx, home, src, p.Size)
	var status *nodeStatusError
	switch {
	case errors.Is(err, errXferPullVerifyRetry):
		return "", nil, fmt.Errorf("sha256 和索引不一致")
	case errors.As(err, &status) && (status.Code == http.StatusNotFound || status.Code == http.StatusUnauthorized):
		return "", nil, fmt.Errorf("%d %s（私有仓库要填 token）", status.Code, http.StatusText(status.Code))
	case err != nil:
		return "", nil, err
	}
	if size != p.Size {
		dropXferPull(part)
		release()
		return "", nil, fmt.Errorf("下载到 %d 字节，索引写的是 %d", size, p.Size)
	}
	return part, release, nil
}

func privateMarketReleaseURL(ctx context.Context, repoAPI, tag, file, token string, size int64) (string, error) {
	raw, err := marketGET(ctx, repoAPI+"/releases/tags/"+url.PathEscape(tag), "application/vnd.github+json", token, marketTarMost)
	if err != nil {
		return "", fmt.Errorf("读不到 Release %s：%v", tag, err)
	}
	var rel struct {
		Assets []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(raw, &rel); err != nil {
		return "", fmt.Errorf("Release %s 的应答不是合法的 JSON", tag)
	}
	var id int64
	for _, a := range rel.Assets {
		if a.Name == file {
			if a.Size != size {
				return "", fmt.Errorf("%s 有 %d 字节，索引写的是 %d", file, a.Size, size)
			}
			id = a.ID
		}
	}
	if id == 0 {
		return "", fmt.Errorf("Release %s 里没有 %s", tag, file)
	}
	return fmt.Sprintf("%s/releases/assets/%d", repoAPI, id), nil
}

// extractSubdir writes the files under subdir of a GitHub tarball into dst,
// dropping its top directory.
func extractSubdir(tarball io.Reader, subdir, dst string) error {
	prefix := strings.Trim(subdir, "/") + "/"
	err := extractTar(tarball, dst, marketTarMost, func(name string) (string, bool) {
		_, name, ok := strings.Cut(name, "/")
		if !ok || !strings.HasPrefix(name, prefix) {
			return "", false
		}
		rel := strings.TrimPrefix(name, prefix)
		return rel, rel != ""
	})
	if err == errEmptyPackage {
		return fmt.Errorf("仓库里没有 %s", subdir)
	}
	return err
}

var errEmptyPackage = fmt.Errorf("包里没有文件")

// extractTar writes the entries of a .tar.gz that pick keeps (and renames)
// into dst. Links, devices, paths leaving dst, a file over extFileMost and
// more than most bytes in all are refused.
func extractTar(tgz io.Reader, dst string, most int64, pick func(name string) (string, bool)) error {
	gz, err := gzip.NewReader(tgz)
	if err != nil {
		return fmt.Errorf("不是 gzip：%v", err)
	}
	tr := tar.NewReader(gz)
	var total int64
	found := false
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hd.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		rel, ok := pick(hd.Name)
		if !ok {
			continue
		}
		if !cleanRel(strings.TrimSuffix(rel, "/")) {
			return fmt.Errorf("包里有越界的路径 %q", rel)
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		switch hd.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			found = true
			if hd.Size > extFileMost {
				return fmt.Errorf("%s 超过 %d MB", rel, extFileMost>>20)
			}
			if total += hd.Size; total > most {
				return fmt.Errorf("包解开超过 %d MB", most>>20)
			}
			if err := writeTarFile(tr, target, hd); err != nil {
				return err
			}
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("包里有链接 %q：不接受", rel)
		default:
			return fmt.Errorf("包里的 %q 不是普通文件或目录", rel)
		}
	}
	if !found {
		return errEmptyPackage
	}
	return nil
}

func writeTarFile(tr io.Reader, target string, hd *tar.Header) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if hd.Mode&0o111 != 0 {
		mode = 0o755
	}
	// O_EXCL: a name twice in one archive is refused, not overwritten.
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if os.IsExist(err) {
		return fmt.Errorf("包里 %q 出现了两次", hd.Name)
	}
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(tr, hd.Size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != hd.Size {
		err = fmt.Errorf("%s 不完整", target)
	}
	return err
}
