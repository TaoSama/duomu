package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	inboxMediaStreamMost    = 100 << 20
	inboxMediaCacheTTL      = 24 * time.Hour
	inboxMediaCacheMaxBytes = 512 << 20
	inboxMediaPruneCooldown = 30 * time.Second
	inboxMediaShards        = 16
)

type inboxMediaPruner struct {
	mu      sync.Mutex
	running bool
	lastAt  time.Time
	wg      sync.WaitGroup
	pruneFn func(string)
}

func (s *Server) scheduleInboxMediaPrune(dir string) {
	if dir == "" {
		return
	}
	p := &s.inboxMediaPrune
	now := time.Now()
	p.mu.Lock()
	if p.running || (!p.lastAt.IsZero() && now.Sub(p.lastAt) < inboxMediaPruneCooldown) {
		p.mu.Unlock()
		return
	}
	p.running = true
	p.lastAt = now
	fn := p.pruneFn
	if fn == nil {
		fn = pruneInboxMediaCache
	}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			p.running = false
			p.mu.Unlock()
			p.wg.Done()
		}()
		fn(dir)
	}()
}

var inboxMediaCacheHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

var inboxMediaMu [inboxMediaShards]sync.Mutex

func (s *Server) inboxMediaCacheDir() string {
	extHost := s.currentExt()
	if extHost == nil || s.currentExt().home == "" {
		return ""
	}
	return filepath.Join(extHost.home, "cache", "inbox-media")
}

func inboxMediaCacheKey(conv, mid, key string) string {
	sum := sha256.Sum256([]byte(conv + "\n" + mid + "\n" + key))
	return hex.EncodeToString(sum[:])
}

func inboxMediaCacheResource(kind, key string) string {
	if kind == "image" {
		return "image:" + key
	}
	return key
}

func inboxMediaShard(hash string) *sync.Mutex {
	b := hash[0]
	var idx byte
	if b >= 'a' {
		idx = b - 'a' + 10
	} else {
		idx = b - '0'
	}
	return &inboxMediaMu[idx%inboxMediaShards]
}

var inboxMediaHTTPStatusRe = regexp.MustCompile(`\bHTTP (\d{3})\b`)

// inboxMediaErrLog returns a sanitized summary for Hub logs without echoing
// raw extension error text that could carry resource URLs, keys, or IDs.
func inboxMediaErrLog(err error) string {
	var pe *extproto.Error
	if errors.As(err, &pe) && pe.Code != "" {
		if m := inboxMediaHTTPStatusRe.FindStringSubmatch(pe.Message); len(m) == 2 {
			return fmt.Sprintf("code=%s status=%s", pe.Code, m[1])
		}
		return fmt.Sprintf("code=%s", pe.Code)
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	default:
		return fmt.Sprintf("err=%T", err)
	}
}

// inboxMediaOpen resolves a Feishu attachment either to an on-disk cached file
// (supporting up to 100 MiB and zero-copy Range streaming) or to in-memory
// bytes for legacy extensions that return inline base64 data.
func (s *Server) inboxMediaOpen(ctx context.Context, c InboxConv, run *extRun, mid, key, kind string) (file *os.File, mem []byte, hintMIME string, status int, errMsg string) {
	cacheDir := s.inboxMediaCacheDir()
	hash := inboxMediaCacheKey(c.ID, mid, inboxMediaCacheResource(kind, key))
	cachePath := ""
	if cacheDir != "" {
		cachePath = filepath.Join(cacheDir, hash)
	}

	// The hub can serve visited attachments even while the connector is offline.
	cacheLimit := int64(inboxMediaStreamMost)
	if kind == "image" {
		cacheLimit = inboxMediaMost
	}
	online := run != nil && run.man.has(capInboxRecent) && run.running()
	useCache := cachePath != "" && (kind != "image" || !online)
	if useCache {
		if f := openFreshCacheFile(cachePath, cacheLimit); f != nil {
			return f, nil, "", http.StatusOK, ""
		}
	}

	mu := inboxMediaShard(hash)
	mu.Lock()
	defer mu.Unlock()

	if useCache {
		if f := openFreshCacheFile(cachePath, cacheLimit); f != nil {
			return f, nil, "", http.StatusOK, ""
		}
	}

	if !online {
		return nil, nil, "", http.StatusServiceUnavailable, "飞书扩展暂不可用"
	}
	var blob extproto.Blob
	req := extproto.InboxMediaRequest{
		ChatID:     c.Chat,
		MessageID:  mid,
		Key:        key,
		PreferPath: kind != "image" && cacheDir != "",
	}
	if err := run.call(ctx, extproto.MInboxMedia, req, &blob); err != nil {
		if kind == "image" && cachePath != "" && (extproto.IsCode(err, "media_forbidden") || extproto.IsCode(err, "media_unavailable")) {
			if removeErr := os.Remove(cachePath); removeErr != nil && !os.IsNotExist(removeErr) {
				log.Printf("ext %s: remove unavailable cached inbox image: %v", c.Ext, removeErr)
			}
		}
		switch {
		case extproto.IsCode(err, "media_forbidden"):
			log.Printf("ext %s: inbox media (%s): forbidden", c.Ext, kind)
			return nil, nil, "", http.StatusForbidden, "当前飞书账号没有此资源的访问权限"
		case extproto.IsCode(err, "media_unavailable"):
			log.Printf("ext %s: inbox media (%s): unavailable", c.Ext, kind)
			return nil, nil, "", http.StatusGone, "飞书资源已失效或已被移除"
		case extproto.IsCode(err, "media_too_large"):
			log.Printf("ext %s: inbox media (%s): too large", c.Ext, kind)
			return nil, nil, "", http.StatusRequestEntityTooLarge, "飞书附件超过 100 MB 大小上限"
		default:
			log.Printf("ext %s: inbox media (%s): %s", c.Ext, kind, inboxMediaErrLog(err))
			return nil, nil, "", http.StatusBadGateway, "无法读取附件"
		}
	}

	if blob.Path != "" {
		if cachePath == "" {
			return nil, nil, "", http.StatusBadGateway, "附件缓存不可用"
		}
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			return nil, nil, "", http.StatusInternalServerError, "无法创建附件缓存目录"
		}
		run.mu.Lock()
		machine := run.set.Machine
		run.mu.Unlock()
		wrote := true
		if machine == "" {
			var err error
			wrote, err = s.stageLocalExtMedia(c.Ext, blob.Path, cachePath)
			if err != nil {
				return nil, nil, "", http.StatusBadGateway, err.Error()
			}
		} else {
			if err := s.stageRemoteExtMedia(ctx, c.Ext, machine, blob.Path, cachePath); err != nil {
				return nil, nil, "", http.StatusBadGateway, err.Error()
			}
		}
		if wrote {
			s.scheduleInboxMediaPrune(cacheDir)
		}
		f, err := os.Open(cachePath)
		if err != nil {
			return nil, nil, "", http.StatusBadGateway, "无法打开已缓存的附件"
		}
		return f, nil, blob.Mime, http.StatusOK, ""
	}

	if len(blob.Data) > base64.StdEncoding.EncodedLen(inboxMediaMost) {
		return nil, nil, "", http.StatusRequestEntityTooLarge, "附件超过当前大小上限"
	}
	data, err := base64.StdEncoding.DecodeString(blob.Data)
	if err != nil || len(data) == 0 || len(data) > inboxMediaMost {
		return nil, nil, "", http.StatusBadGateway, "附件内容无效"
	}
	if cachePath != "" && os.MkdirAll(cacheDir, 0o700) == nil {
		if wrote, err := syncInboxCacheBytes(cachePath, data); err == nil && wrote {
			s.scheduleInboxMediaPrune(cacheDir)
		}
	}
	return nil, data, blob.Mime, http.StatusOK, ""
}

func syncInboxCacheBytes(cachePath string, data []byte) (bool, error) {
	if fi, err := os.Stat(cachePath); err == nil && fi.Mode().IsRegular() && fi.Size() == int64(len(data)) {
		now := time.Now()
		_ = os.Chtimes(cachePath, now, now)
		return false, nil
	}
	if err := writeInboxCacheBytes(cachePath, data); err != nil {
		return false, err
	}
	return true, nil
}

func writeInboxCacheBytes(cachePath string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(cachePath), ".inbox-media-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func openFreshCacheFile(p string, limit int64) *os.File {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > limit || time.Since(fi.ModTime()) >= inboxMediaCacheTTL {
		f.Close()
		return nil
	}
	return f
}

func (s *Server) stageLocalExtMedia(extID, extPath, cachePath string) (bool, error) {
	allowedRoot := filepath.Join(extDir(s.currentExt().home, extID), "data", "media-cache")
	realRoot, err := filepath.EvalSymlinks(allowedRoot)
	if err != nil {
		return false, fmt.Errorf("附件缓存目录不可用")
	}
	realSrc, err := filepath.EvalSymlinks(extPath)
	if err != nil {
		return false, fmt.Errorf("找不到已缓存的飞书附件")
	}
	rel, err := filepath.Rel(realRoot, realSrc)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false, fmt.Errorf("附件路径越界")
	}
	fi, err := os.Stat(realSrc)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > inboxMediaStreamMost {
		return false, fmt.Errorf("附件内容无效或超过 100 MB 上限")
	}
	if cacheFI, err := os.Stat(cachePath); err == nil && os.SameFile(cacheFI, fi) {
		now := time.Now()
		_ = os.Chtimes(cachePath, now, now)
		return false, nil
	}
	// Prefer a zero-copy hardlink into the hub cache; fall back to streaming copy.
	tmp, err := os.CreateTemp(filepath.Dir(cachePath), ".inbox-media-*")
	if err != nil {
		return false, fmt.Errorf("无法写入附件缓存")
	}
	tmpPath := tmp.Name()
	tmp.Close()
	_ = os.Remove(tmpPath)
	if err := os.Link(realSrc, tmpPath); err == nil {
		if err := os.Rename(tmpPath, cachePath); err == nil {
			return true, nil
		}
		_ = os.Remove(tmpPath)
	}
	src, err := os.Open(realSrc)
	if err != nil {
		return false, fmt.Errorf("无法读取附件")
	}
	defer src.Close()
	if err := writeCacheStream(src, cachePath); err != nil {
		return false, err
	}
	return true, nil
}

// validateRemoteExtMediaPath confines a remote node extension media path to
// .../<extID>/data/media-cache/<64-hex-sha256>, preventing an extension on a
// remote node from asking the hub to fetch arbitrary files via /api/file.
func validateRemoteExtMediaPath(extID, remotePath string) error {
	if extID == "" || remotePath == "" || strings.ContainsRune(remotePath, 0) {
		return fmt.Errorf("附件路径无效")
	}
	slashed := strings.ReplaceAll(remotePath, "\\", "/")
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return fmt.Errorf("附件路径越界")
		}
	}
	clean := path.Clean(slashed)
	if !strings.HasPrefix(clean, "/") && !(len(clean) >= 3 && clean[1] == ':' && clean[2] == '/') {
		return fmt.Errorf("附件路径越界")
	}
	fileName := path.Base(clean)
	cacheDir := path.Dir(clean)
	dataDir := path.Dir(cacheDir)
	extFolder := path.Dir(dataDir)
	if !inboxMediaCacheHex.MatchString(fileName) ||
		path.Base(cacheDir) != "media-cache" ||
		path.Base(dataDir) != "data" ||
		path.Base(extFolder) != extID {
		return fmt.Errorf("附件路径越界")
	}
	return nil
}

func (s *Server) stageRemoteExtMedia(ctx context.Context, extID, machine, remotePath, cachePath string) error {
	if err := validateRemoteExtMediaPath(extID, remotePath); err != nil {
		return err
	}
	if s.herdr == nil {
		return fmt.Errorf("无法连接扩展所在电脑")
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return fmt.Errorf("扩展所在电脑暂不在线")
	}
	u := "http://node/api/file?download=1&path=" + url.QueryEscape(remotePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("无法请求远端附件")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("拉取远端附件失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("拉取远端附件失败（HTTP %d）", resp.StatusCode)
	}
	return writeCacheStream(resp.Body, cachePath)
}

func writeCacheStream(r io.Reader, cachePath string) error {
	tmp, err := os.CreateTemp(filepath.Dir(cachePath), ".inbox-media-*")
	if err != nil {
		return fmt.Errorf("无法创建临时缓存文件")
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		cleanup()
		return fmt.Errorf("无法设置缓存权限")
	}
	n, err := io.Copy(tmp, io.LimitReader(r, inboxMediaStreamMost+1))
	if err != nil {
		cleanup()
		return fmt.Errorf("写入附件缓存失败")
	}
	if n <= 0 || n > inboxMediaStreamMost {
		cleanup()
		return fmt.Errorf("附件内容无效或超过 100 MB 上限")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("关闭附件缓存失败")
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("保存附件缓存失败")
	}
	return nil
}

func pruneInboxMediaCache(dir string) {
	pruneInboxMediaCacheLimit(dir, inboxMediaCacheMaxBytes)
}

func pruneInboxMediaCacheLimit(dir string, maxBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	type cachedFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	var kept []cachedFile
	var total int64
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if now.Sub(info.ModTime()) > inboxMediaCacheTTL {
			_ = os.Remove(p)
			continue
		}
		kept = append(kept, cachedFile{path: p, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
	}
	if total <= maxBytes {
		return
	}
	slices.SortFunc(kept, func(a, b cachedFile) int { return a.modTime.Compare(b.modTime) })
	for _, f := range kept {
		if total <= maxBytes {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}
