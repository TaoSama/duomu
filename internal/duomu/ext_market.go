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
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Marketplaces are GitHub repositories or Git URLs, with a root index
// (extensions/README.md §9). The index pins a package directory or archive
// to a commit. The hub caches verified files, and an extension's runtime
// computer downloads them from the hub using its device token.
const (
	marketIndexFile       = "duomu-marketplace.json"
	legacyMarketIndexFile = "collie-marketplace.json"

	marketWait      = 2 * time.Minute
	marketTarMost   = 256 << 20
	marketSourceHub = "collie-hub:" // a package's source.base: from the hub's cache
)

// ExtMarketRef is where an installed extension came from.
type ExtMarketRef struct {
	Repo    string            `json:"repo"`
	Commit  string            `json:"commit"`
	Path    string            `json:"path,omitempty"`
	Package string            `json:"package,omitempty"` // release:<tag>/<file> or git:<path>
	Files   map[string]string `json:"files"`             // relative path → sha256
}

// marketPackageMeta keeps transaction state out of the published manifest.
type marketPackageMeta struct {
	ExtMarketRef
	Pending bool `json:"pending,omitempty"` // downloaded but not yet healthy; never select it at hub startup
}

// ExtMarket is one configured marketplace (kv "ext_markets"; its token is
// in DUOMU_HOME/market/secrets.json).
type ExtMarket struct {
	Repo           string        `json:"repo"` // GitHub owner/name or a Git URL
	FetchMachine   string        `json:"fetch_machine,omitempty"`
	Ref            string        `json:"ref"` // branch or tag, "" for the default branch
	Name           string        `json:"name,omitempty"`
	Disabled       bool          `json:"disabled,omitempty"`
	Commit         string        `json:"commit,omitempty"`
	Checked        time.Time     `json:"checked,omitempty"`
	ETag           string        `json:"etag,omitempty"`
	RateLimitReset time.Time     `json:"rate_limit_reset,omitzero"`
	FailCount      int           `json:"fail_count,omitempty"`
	NextCheckAt    time.Time     `json:"next_check_at,omitzero"`
	Error          string        `json:"error,omitempty"`
	Index          []MarketEntry `json:"index,omitempty"`
}

// MarketEntry is one line of collie-marketplace.json.
type MarketEntry struct {
	ID          string         `json:"id"`
	Path        string         `json:"path,omitempty"`    // a directory of the repository
	Package     *MarketPackage `json:"package,omitempty"` // or a built archive in a release
	Version     string         `json:"version"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
}

type marketIndex struct {
	Name       string        `json:"name"`
	Extensions []MarketEntry `json:"extensions"`
}

func marketDir(home string) string { return filepath.Join(home, "market") }

func marketPackagesDir(home string) string {
	return filepath.Join(marketDir(home), "pkgs")
}

func validRepo(r string) bool {
	o, n, ok := strings.Cut(r, "/")
	return ok && o != "" && n != "" && !strings.ContainsAny(r, " ?#@:") && strings.Count(r, "/") == 1 && !strings.Contains(r, "..")
}

// addMarket adds or changes a marketplace; token "" keeps the one saved.
func (h *extHost) addMarket(ctx context.Context, repo, ref, token, fetchMachine string) (ExtMarket, error) {
	if validMarketGitURL(repo) {
		if !validMarketGitRef(ref) {
			return ExtMarket{}, errors.New("Git 分支或标签无效")
		}
		if token != "" {
			return ExtMarket{}, errors.New("请在拉取 Git 的电脑上配置仓库认证")
		}
		if fetchMachine != "" {
			if _, err := h.marketGitNode(fetchMachine); err != nil {
				return ExtMarket{}, err
			}
		}
	} else {
		repo = marketRepoName(repo)
		if !validRepo(repo) {
			return ExtMarket{}, errors.New("请输入 GitHub owner/name、HTTPS 或 SSH Git 地址")
		}
		if fetchMachine != "" {
			return ExtMarket{}, errors.New("指定拉取电脑时请输入完整 Git 地址")
		}
	}
	h.marketMu.Lock()
	defer h.marketMu.Unlock()
	ms, err := h.readMarkets()
	if err != nil {
		return ExtMarket{}, err
	}
	i := indexOfMarket(ms, repo)
	if i < 0 {
		ms = append(ms, ExtMarket{Repo: repo})
		i = len(ms) - 1
	}
	m := &ms[i]
	if token != "" {
		toks, err := h.marketTokens()
		if err != nil {
			return ExtMarket{}, err
		}
		toks[m.Repo] = token
		if err := h.saveMarketTokens(toks); err != nil {
			return ExtMarket{}, err
		}
	}
	if m.Ref != ref || m.FetchMachine != fetchMachine {
		m.Commit, m.Index, m.ETag, m.Checked = "", nil, "", time.Time{}
	}
	m.Ref, m.FetchMachine = ref, fetchMachine
	if !m.Disabled {
		h.readIndex(ctx, m)
	}
	if err := h.saveMarkets(ms); err != nil {
		return *m, err
	}
	if !m.Disabled && m.Error != "" {
		return *m, fmt.Errorf("%s", m.Error)
	}
	return *m, nil
}

func (h *extHost) removeMarket(repo string) error {
	h.marketMu.Lock()
	defer h.marketMu.Unlock()
	ms, err := h.readMarkets()
	if err != nil {
		return err
	}
	i := indexOfMarket(ms, repo)
	if i < 0 {
		return nil
	}
	repo = ms[i].Repo
	if sameMarketRepo(repo, defaultMarketRepo) {
		if err := h.initDefaultMarket(); err != nil {
			return err
		}
	}
	toks, err := h.marketTokens()
	if err != nil {
		return fmt.Errorf("删除市场 Token：%w", err)
	}
	token, hasToken := toks[repo]
	if hasToken {
		delete(toks, repo)
		if err := h.saveMarketTokens(toks); err != nil {
			return fmt.Errorf("删除市场 Token：%w", err)
		}
	}
	if err := h.saveMarkets(append(ms[:i], ms[i+1:]...)); err != nil {
		if hasToken {
			toks[repo] = token
			if restoreErr := h.saveMarketTokens(toks); restoreErr != nil {
				return errors.Join(err, fmt.Errorf("恢复市场 Token：%w", restoreErr))
			}
		}
		return err
	}
	return nil
}

func marketRepoName(repo string) string {
	if strings.HasSuffix(strings.ToLower(repo), ".git") {
		return repo[:len(repo)-len(".git")]
	}
	return repo
}

func sameMarketRepo(a, b string) bool {
	if validMarketGitURL(a) || validMarketGitURL(b) {
		return a == b
	}
	return strings.EqualFold(canonicalMarketRepo(a), canonicalMarketRepo(b))
}

func indexOfMarket(ms []ExtMarket, repo string) int {
	alias := -1
	for i, m := range ms {
		if m.Repo == repo || (!validMarketGitURL(m.Repo) && !validMarketGitURL(repo) && strings.EqualFold(m.Repo, repo)) {
			return i
		}
		if alias < 0 && sameMarketRepo(m.Repo, repo) {
			alias = i
		}
	}
	return alias
}

// refreshMarkets reads active markets, or just the default on its first visit.
func (h *extHost) refreshMarkets(ctx context.Context, initialOnly bool) ([]ExtMarket, error) {
	h.marketMu.Lock()
	defer h.marketMu.Unlock()
	return h.refreshMarketsLocked(ctx, initialOnly)
}

// checkMarkets coalesces repeated clicks with an in-flight refresh: callers
// that waited for the lock read the fresh snapshot instead of fetching again.
func (h *extHost) checkMarkets(ctx context.Context) ([]ExtMarket, error) {
	if h.marketMu.TryLock() {
		defer h.marketMu.Unlock()
		return h.refreshMarketsLocked(ctx, false)
	}
	h.marketMu.Lock()
	defer h.marketMu.Unlock()
	return h.readMarkets()
}

func (h *extHost) refreshMarketsLocked(ctx context.Context, initialOnly bool) ([]ExtMarket, error) {
	ms, err := h.readMarkets()
	if err != nil {
		return nil, err
	}
	if initialOnly && !defaultMarketNeedsIndex(ms) {
		return ms, nil
	}
	for i := range ms {
		if ms[i].Disabled || (initialOnly && !sameMarketRepo(ms[i].Repo, defaultMarketRepo)) {
			continue
		}
		h.readIndex(ctx, &ms[i])
	}
	if initialOnly && ctx.Err() != nil {
		return ms, ctx.Err()
	}
	if err := h.saveMarkets(ms); err != nil {
		h.recordMarketCheck(ms, err)
		return ms, err
	}
	h.recordMarketCheck(ms, nil)
	return ms, nil
}

// readIndex pins the ref to a commit and reads the index there. The commit
// request is conditional, so an unchanged ref costs no index download.
func (h *extHost) readIndex(ctx context.Context, m *ExtMarket) {
	m.Checked, m.Error = time.Now(), ""
	if validMarketGitURL(m.Repo) {
		if err := h.readGitIndex(ctx, m); err != nil {
			m.Error = err.Error()
			if !errors.Is(err, context.Canceled) {
				h.marketIndexFailed(m, marketFetchResult{})
			}
		}
		return
	}
	toks, err := h.marketTokens()
	if err != nil {
		m.Error = err.Error()
		h.marketIndexFailed(m, marketFetchResult{})
		return
	}
	token := toks[m.Repo]
	repo := marketRepoPath(m.Repo)
	api := marketAPI + "/repos/" + repo
	commitResult, err := marketGETConditional(ctx, api+"/commits/"+url.PathEscape(refOrHead(m.Ref)), "application/vnd.github.sha", token, marketTarMost, m.ETag)
	if err != nil {
		m.Error = "读不到仓库：" + err.Error()
		if !errors.Is(err, context.Canceled) {
			h.marketIndexFailed(m, commitResult)
		}
		return
	}
	if commitResult.notModified {
		marketIndexSucceeded(m)
		return
	}
	commit := strings.TrimSpace(string(commitResult.body))
	if commitResult.etag != "" && commit == m.Commit && len(m.Index) > 0 {
		m.ETag = commitResult.etag
		marketIndexSucceeded(m)
		return
	}
	indexFile := marketIndexFile
	fetchIndex := func(name string) (marketFetchResult, error) {
		indexURL := marketRaw + "/" + repo + "/" + url.PathEscape(commit) + "/" + name
		accept := ""
		if token != "" {
			indexURL = api + "/contents/" + name + "?ref=" + url.QueryEscape(commit)
			accept = "application/vnd.github.raw"
		}
		return marketGETConditional(ctx, indexURL, accept, token, marketTarMost, "")
	}
	indexResult, err := fetchIndex(indexFile)
	if err != nil && indexResult.statusCode == http.StatusNotFound {
		legacyResult, legacyErr := fetchIndex(legacyMarketIndexFile)
		if legacyErr == nil {
			indexFile = legacyMarketIndexFile
			indexResult, err = legacyResult, nil
		}
	}
	if err != nil {
		m.Error = "读不到 " + indexFile + "：" + err.Error()
		if !errors.Is(err, context.Canceled) {
			h.marketIndexFailed(m, indexResult)
		}
		return
	}
	var idx marketIndex
	if err := json.Unmarshal(indexResult.body, &idx); err != nil {
		m.Error = indexFile + " 不是合法的 JSON"
		h.marketIndexFailed(m, marketFetchResult{})
		return
	}
	setMarketIndex(m, idx, commit, commitResult.etag)
}

func setMarketIndex(m *ExtMarket, idx marketIndex, commit, etag string) {
	git := validMarketGitURL(m.Repo)
	var ok []MarketEntry
	for _, e := range idx.Extensions {
		if !validEntry(e) {
			continue
		}
		if e.Package != nil {
			if e.Package.isGit() != git {
				continue
			}
		} else if git && !cleanMarketGitPath(e.Path) {
			continue
		}
		ok = append(ok, e)
	}
	sort.Slice(ok, func(i, j int) bool { return ok[i].ID < ok[j].ID })
	m.Name, m.Commit, m.Index, m.ETag = idx.Name, commit, ok, etag
	marketIndexSucceeded(m)
}

func refOrHead(ref string) string {
	if ref == "" {
		return "HEAD"
	}
	return ref
}

// validExtVersion reports whether v is a single safe path segment used as a
// package directory name. Versions arrive from a remote index/manifest and
// are joined into paths that are later removed recursively.
func validExtVersion(v string) bool {
	if v == "" || v == "." || v == ".." {
		return false
	}
	return !strings.ContainsAny(v, `/\`)
}

func cleanRel(p string) bool {
	c := path.Clean(p)
	return p != "" && c == p && !path.IsAbs(p) && c != "." && c != ".." && !strings.HasPrefix(c, "../")
}

// uninstall stops it, forgets its settings and the hub's copy; with purge
// its data and sign-in on the computer it ran on go too. It takes the same
// per-id lock as an update so the package directory is never removed while an
// update is staging or rolling back.
func (h *extHost) uninstall(ctx context.Context, id string, purge bool) error {
	lock := h.updateLock(id)
	if !lock.TryLock() {
		return fmt.Errorf("%s 已有更新正在进行，请完成后再卸载", id)
	}
	defer lock.Unlock()
	m := h.manifest(id)
	if m == nil || m.Market == nil {
		return fmt.Errorf("%s 不是从市场装的", id)
	}
	set := h.setting(id)
	if _, err := h.configure(id, func(x *ExtSetting) { x.Enabled = false }); err != nil {
		return err
	}
	if purge {
		if err := h.purge(ctx, m, set.Machine); err != nil {
			return fmt.Errorf("删那台电脑上的数据：%v", err)
		}
	}
	h.mu.Lock()
	delete(h.cat, id)
	delete(h.sets, id)
	if id == larkBotID {
		h.larkBotViews = nil
		h.saveLarkBotViewsLocked()
	}
	h.saveSetsLocked()
	h.mu.Unlock()
	return os.RemoveAll(filepath.Join(marketPackagesDir(h.home), id))
}

// purge asks the computer to delete the extension's folder there.
func (h *extHost) purge(ctx context.Context, m *ExtManifest, machine string) error {
	conn, err := h.dial(ctx, machine)
	if err != nil {
		return err
	}
	defer conn.Close()
	hdr, _ := json.Marshal(extStartHeader{ID: m.ID, Manifest: m, Purge: true})
	if _, err := conn.Write(append(hdr, '\n')); err != nil {
		return err
	}
	line, err := readLineConn(conn)
	if err != nil {
		return err
	}
	if line != "purged" {
		return fmt.Errorf("%s", line)
	}
	return nil
}

func readLineConn(r io.Reader) (string, error) {
	var b []byte
	one := make([]byte, 1)
	for len(b) < 4096 {
		if _, err := r.Read(one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return string(b), nil
		}
		b = append(b, one[0])
	}
	return "", fmt.Errorf("answer too long")
}

func marketPackageDirRank(dir string) int {
	base := filepath.Base(dir)
	if strings.HasPrefix(base, ".rollback-") {
		return 1 // a healthy same-version fallback, only used if no committed copy wins
	}
	if strings.HasPrefix(base, ".") {
		return 2
	}
	return 0
}

// loadMarketInstalled reads what was installed from marketplaces.
func (h *extHost) loadMarketInstalled() {
	metas, _ := filepath.Glob(filepath.Join(marketPackagesDir(h.home), "*", "*", ".market.json"))
	sort.SliceStable(metas, func(i, j int) bool {
		return marketPackageDirRank(filepath.Dir(metas[i])) < marketPackageDirRank(filepath.Dir(metas[j]))
	})
	for _, f := range metas {
		dir := filepath.Dir(f)
		if marketPackageDirRank(dir) == 2 {
			continue // interrupted staging directories are never catalog candidates
		}
		m, err := readStrictManifest(resolveManifestPath(dir))
		if err != nil {
			log.Printf("ext: market %s: %v", dir, err)
			continue
		}
		var meta marketPackageMeta
		b, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(b, &meta) != nil || meta.Pending {
			continue
		}
		ref := meta.ExtMarketRef
		m.Market = &ref
		if m.validate() != nil {
			continue
		}
		h.mu.Lock()
		if old := h.cat[m.ID]; old == nil || (old.Market != nil && versionLess(old.Version, m.Version)) {
			if marketPackageDirRank(dir) == 1 {
				canonical := filepath.Join(filepath.Dir(dir), m.Version)
				if err := h.restoreFailedPackage(canonical, dir); err != nil {
					h.mu.Unlock()
					continue
				}
			}
			h.cat[m.ID] = m
		}
		h.mu.Unlock()
	}
}

func readStrictManifest(f string) (*ExtManifest, error) {
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, fmt.Errorf("包里没有 duomu-extension.json")
	}
	m, err := decodeExtManifest(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if m.Local || m.Market != nil || m.Source != nil || m.Runtime.Builtin != "" {
		return nil, fmt.Errorf("市场里的扩展不能写 local、market、source 或 runtime.builtin")
	}
	if err := m.loadIcon(os.DirFS(filepath.Dir(f))); err != nil {
		return nil, err
	}
	return m, nil
}

// hashFiles: every regular file under dir, relative path → sha256.
func hashFiles(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s 不是普通文件", p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = sha256Hex(b)
		return nil
	})
	return out, err
}
