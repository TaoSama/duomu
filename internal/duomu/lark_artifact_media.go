package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Images and whiteboards inside a Feishu document the reader shows. The hub
// only serves media whose token appeared in a document it read for the
// reader recently, so the route cannot be used to fetch arbitrary files with
// the person's Feishu login.
const (
	nodeLarkMediaPath         = "/api/node/lark-media"
	maxLarkMediaBytes         = 20 << 20
	larkMediaGrantTTL         = 6 * time.Hour
	maxLarkMediaGrants        = 4096
	larkMediaCacheSeconds     = 3600
	larkMediaPreviewCacheTTL  = 5 * time.Minute // matches repo short-term TTL (downloadTicketTTL / personalProofTTL)
	maxLarkMediaCacheBytes    = 32 << 20
	maxLarkMediaCacheEntries  = 64
	larkMediaDownloadParallel = 4
	larkMediaPreviewHeader    = "X-Duomu-Lark-Preview-Only"
)

type larkReaderPrincipalKey struct{}

func withLarkReaderPrincipal(ctx context.Context, principal string) context.Context {
	if principal == "" {
		return ctx
	}
	return context.WithValue(ctx, larkReaderPrincipalKey{}, principal)
}

func larkReaderPrincipal(ctx context.Context) string {
	v, _ := ctx.Value(larkReaderPrincipalKey{}).(string)
	return v
}

// larkMediaKinds: each kind the reader shows, the lark-cli --type it
// downloads with, and where a document's XML names its token.
var larkMediaKinds = map[string]struct {
	cliType string
	token   *regexp.Regexp
}{
	"image":      {"media", regexp.MustCompile(`<img\b[^>]*?\b(?:src|token)="([A-Za-z0-9_-]{1,128})"`)},
	"whiteboard": {"whiteboard", regexp.MustCompile(`<whiteboard\b[^>]*?\btoken="([A-Za-z0-9_-]{1,128})"`)},
}

// Feishu's IDs for a person and a group.
const (
	larkUserIDPattern = `ou_[A-Za-z0-9]{1,64}`
	larkChatIDPattern = `oc_[A-Za-z0-9]{1,64}`
)

var larkUserID = regexp.MustCompile(`^` + larkUserIDPattern + `$`)

// larkRefKinds are the other things a document names that the reader looks
// up (see lark_artifact_people.go): people it mentions and group cards.
var larkRefKinds = map[string]*regexp.Regexp{
	"user": regexp.MustCompile(`<cite\b[^>]*?\buser-id="(` + larkUserIDPattern + `)"`),
	"chat": regexp.MustCompile(`<chat_card\b[^>]*?\bchat-id="(` + larkChatIDPattern + `)"`),
}

type larkMediaCacheKey struct {
	principal string
	machine   string
	kind      string
	token     string
}

type larkMediaCacheEntry struct {
	data        []byte
	contentType string
	at          time.Time
	lastUsed    time.Time
}

type larkMediaGrants struct {
	mu              sync.Mutex
	tokens          map[string]time.Time                  // "kind:token" → when it was last seen (non-media refs & direct test grants)
	principalTokens map[string]map[string]time.Time       // principal → "kind:token" → when it was last seen
	previewCache    map[larkMediaCacheKey]larkMediaCacheEntry // short-lived per-principal in-memory preview cache (never written to disk)
	previewBytes    int
	epoch           uint64
	slots           chan struct{}
}

// grant records the media, people and groups a document just read refers to.
func (g *larkMediaGrants) grant(content string) {
	g.grantFor("", content)
}

// grantFor scopes image and whiteboard grants to the authenticated reader
// principal when known, while keeping user/chat lookup grants compatible with
// the lookup route.
func (g *larkMediaGrants) grantFor(principal, content string) {
	var mediaKeys, refKeys []string
	for kind, k := range larkMediaKinds {
		for _, m := range k.token.FindAllStringSubmatch(content, -1) {
			mediaKeys = append(mediaKeys, kind+":"+m[1])
		}
	}
	for kind, re := range larkRefKinds {
		for _, m := range re.FindAllStringSubmatch(content, -1) {
			refKeys = append(refKeys, kind+":"+m[1])
		}
	}
	g.grantKeys(refKeys...)
	if principal == "" {
		g.grantKeys(mediaKeys...)
		return
	}
	g.grantMediaKeysFor(principal, mediaKeys...)
}

func (g *larkMediaGrants) grantMediaKeysFor(principal string, keys ...string) {
	if principal == "" || len(keys) == 0 {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	ensureMap(&g.principalTokens)
	bucket := g.principalTokens[principal]
	if bucket == nil {
		bucket = map[string]time.Time{}
		g.principalTokens[principal] = bucket
	}
	for _, key := range keys {
		bucket[key] = now
	}
	forgetOldest(bucket, func(t time.Time) time.Time { return t }, maxLarkMediaGrants, larkMediaGrantTTL)
}

func (g *larkMediaGrants) grantKeys(keys ...string) {
	if len(keys) == 0 {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	ensureMap(&g.tokens)
	for _, key := range keys {
		g.tokens[key] = now
	}
	forgetOldest(g.tokens, func(t time.Time) time.Time { return t }, maxLarkMediaGrants, larkMediaGrantTTL)
}

func (g *larkMediaGrants) allowed(kind, token string) bool {
	return g.allowedFor("", kind, token)
}

func (g *larkMediaGrants) allowedFor(principal, kind, token string) bool {
	key := kind + ":" + token
	g.mu.Lock()
	defer g.mu.Unlock()
	if principal != "" {
		if seen, ok := g.principalTokens[principal][key]; ok && time.Since(seen) <= larkMediaGrantTTL {
			return true
		}
	}
	seen, ok := g.tokens[key]
	return ok && time.Since(seen) <= larkMediaGrantTTL
}

func (g *larkMediaGrants) cacheEpoch() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.epoch
}

func (g *larkMediaGrants) getPreview(key larkMediaCacheKey, now time.Time) (larkMediaCacheEntry, bool) {
	if key.principal == "" {
		return larkMediaCacheEntry{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.previewCache[key]
	if !ok {
		return larkMediaCacheEntry{}, false
	}
	if !now.Before(entry.at.Add(larkMediaPreviewCacheTTL)) {
		g.removePreviewLocked(key)
		return larkMediaCacheEntry{}, false
	}
	entry.lastUsed = now
	g.previewCache[key] = entry
	return entry, true
}

func (g *larkMediaGrants) putPreview(epoch uint64, key larkMediaCacheKey, data []byte, contentType string, now time.Time) {
	if key.principal == "" || len(data) == 0 || len(data) > maxLarkMediaCacheBytes {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if epoch != g.epoch {
		return
	}
	ensureMap(&g.previewCache)
	g.removePreviewLocked(key)
	for k, cached := range g.previewCache {
		if !now.Before(cached.at.Add(larkMediaPreviewCacheTTL)) {
			g.removePreviewLocked(k)
		}
	}
	for g.previewBytes+len(data) > maxLarkMediaCacheBytes || len(g.previewCache) >= maxLarkMediaCacheEntries {
		var oldest larkMediaCacheKey
		var oldestAt time.Time
		for k, cached := range g.previewCache {
			used := cached.lastUsed
			if used.IsZero() {
				used = cached.at
			}
			if oldestAt.IsZero() || used.Before(oldestAt) {
				oldest, oldestAt = k, used
			}
		}
		if oldestAt.IsZero() {
			break
		}
		g.removePreviewLocked(oldest)
	}
	copied := make([]byte, len(data))
	copy(copied, data)
	g.previewCache[key] = larkMediaCacheEntry{data: copied, contentType: contentType, at: now, lastUsed: now}
	g.previewBytes += len(copied)
}

func (g *larkMediaGrants) removePreviewLocked(key larkMediaCacheKey) {
	if prev, ok := g.previewCache[key]; ok {
		g.previewBytes -= len(prev.data)
		delete(g.previewCache, key)
	}
}

func (g *larkMediaGrants) discardPrincipal(principal string) {
	if principal == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.epoch++
	delete(g.principalTokens, principal)
	for k := range g.previewCache {
		if k.principal == principal {
			g.removePreviewLocked(k)
		}
	}
}

func (g *larkMediaGrants) acquireSlot(ctx context.Context) (func(), error) {
	g.mu.Lock()
	if g.slots == nil {
		g.slots = make(chan struct{}, larkMediaDownloadParallel)
	}
	slots := g.slots
	g.mu.Unlock()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, larkReadError(http.StatusServiceUnavailable, "图片加载已取消或超时，请重试")
	}
}

func larkMediaErrorDetail(kind string, err error) (int, string) {
	label := "图片"
	if kind == "whiteboard" {
		label = "画板"
	}
	status := http.StatusBadGateway
	text := fmt.Sprintf("飞书%s加载失败，可在飞书中查看", label)
	var readErr *larkArtifactReadError
	if errors.As(err, &readErr) {
		status = readErr.status
		text = readErr.text
		if status == http.StatusForbidden && text == "当前飞书用户无权读取此内容" {
			text = fmt.Sprintf("当前飞书用户无权查看此%s", label)
		}
	}
	return status, text
}

// allowLarkPreviewFetch rejects direct browser page navigation (address bar,
// new tab, iframe/object embed) to preview-only media URLs while allowing
// reader fetch() (Sec-Fetch-Dest: empty) and <img> loads (Sec-Fetch-Dest: image).
func allowLarkPreviewFetch(r *http.Request) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")), "navigate") {
		return false
	}
	dest := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
	if dest != "" {
		return dest == "empty" || dest == "image"
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return !strings.Contains(accept, "text/html") && !strings.Contains(accept, "application/xhtml+xml")
}

func (s *Server) superLarkArtifactMedia(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	if !s.larkArtifactsEnabled() {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "飞书链接产物不可用"))
		return
	}
	principal := s.readerDevice(r)
	if principal == "" {
		writeLarkArtifactReadError(w, larkReadError(http.StatusUnauthorized, "请先登录 Duomu"))
		return
	}
	kind, token := r.URL.Query().Get("type"), r.URL.Query().Get("token")
	if _, ok := larkMediaKinds[kind]; !ok || !larkObjectToken.MatchString(token) {
		writeLarkArtifactReadError(w, larkReadError(http.StatusBadRequest, "图片参数无效"))
		return
	}
	if !s.larkMedia.allowedFor(principal, kind, token) {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "请重新打开文档后再查看图片"))
		return
	}
	machine := s.larkReadMachine()
	cacheKey := larkMediaCacheKey{principal: principal, machine: machine, kind: kind, token: token}
	var (
		data        []byte
		contentType string
		previewOnly bool
	)
	if cached, ok := s.larkMedia.getPreview(cacheKey, time.Now()); ok {
		if !allowLarkPreviewFetch(r) {
			writeLarkArtifactReadError(w, larkReadError(http.StatusForbidden, "此图片仅支持在阅读器中预览，不支持直接打开"))
			return
		}
		data, contentType, previewOnly = cached.data, cached.contentType, true
	} else {
		epoch := s.larkMedia.cacheEpoch()
		ctx, cancel := context.WithTimeout(r.Context(), larkArtifactReadTimeout)
		defer cancel()
		var err error
		data, contentType, previewOnly, err = s.downloadLarkMedia(ctx, kind, token)
		if err != nil {
			status, text := larkMediaErrorDetail(kind, err)
			writeLarkArtifactReadError(w, larkReadError(status, text))
			return
		}
		if kind == "whiteboard" {
			data, contentType = cropLarkWhiteboard(data, contentType)
		}
		if previewOnly {
			s.larkMedia.putPreview(epoch, cacheKey, data, contentType, time.Now())
			if !allowLarkPreviewFetch(r) {
				writeLarkArtifactReadError(w, larkReadError(http.StatusForbidden, "此图片仅支持在阅读器中预览，不支持直接打开"))
				return
			}
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Add("Vary", "Sec-Fetch-Dest")
	w.Header().Add("Vary", "Sec-Fetch-Mode")
	if previewOnly {
		w.Header().Set(larkMediaPreviewHeader, "1")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Pragma", "no-cache")
	} else {
		w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", larkMediaCacheSeconds))
	}
	if _, err := w.Write(data); err != nil {
		log.Printf("lark media: write %s: %v", kind, err)
	}
}

type nodeLarkMedia struct {
	Data        []byte `json:"data,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	PreviewOnly bool   `json:"preview_only,omitempty"`
	nodeLarkOutcome
}

// downloadLarkMedia fetches on the computer that reads Feishu for the reader,
// bounded by a concurrency cap so pages with dozens of images do not flood lark-cli.
func (s *Server) downloadLarkMedia(ctx context.Context, kind, token string) ([]byte, string, bool, error) {
	release, err := s.larkMedia.acquireSlot(ctx)
	if err != nil {
		return nil, "", false, err
	}
	defer release()
	machine := s.larkReadMachine()
	if machine == "" {
		data, contentType, previewOnly, err := s.localLarkMedia(ctx, kind, token)
		if errors.Is(err, errLarkCLIMissing) {
			return nil, "", false, larkReadError(http.StatusServiceUnavailable, "飞书扩展所在的 hub 尚未安装飞书读取工具 lark-cli")
		}
		return data, contentType, previewOnly, err
	}
	var out nodeLarkMedia
	if err := s.callLarkNode(ctx, machine, nodeLarkMediaPath, map[string]string{"type": kind, "token": token}, &out, &out.nodeLarkOutcome, "显示图片"); err != nil {
		return nil, "", false, err
	}
	if !strings.HasPrefix(out.ContentType, "image/") || len(out.Data) == 0 || len(out.Data) > maxLarkMediaBytes {
		return nil, "", false, larkReadError(http.StatusBadGateway, "飞书返回的不是图片")
	}
	return out.Data, out.ContentType, out.PreviewOnly, nil
}

// runLocalLarkMediaCLI runs one media subcommand into its own private directory
// and reads the validated image bytes back into memory before the caller cleans
// up the directory.
func (s *Server) runLocalLarkMediaCLI(ctx context.Context, subDir string, args []string) ([]byte, string, error) {
	if err := os.Mkdir(subDir, 0o700); err != nil {
		return nil, "", larkReadError(http.StatusInternalServerError, "无法准备图片下载目录")
	}
	raw, runErr := s.localLarkCLI(ctx, args)
	var readErr *larkArtifactReadError
	if errors.Is(runErr, errLarkCLIMissing) || errors.As(runErr, &readErr) {
		return nil, "", runErr
	}
	data, err := decodeLarkEnvelope(raw, runErr)
	if err != nil {
		return nil, "", err
	}
	var saved struct {
		ContentType string `json:"content_type"`
		SavedPath   string `json:"saved_path"`
	}
	if json.Unmarshal(data, &saved) != nil || !strings.HasPrefix(saved.ContentType, "image/") {
		return nil, "", larkReadError(http.StatusBadGateway, "飞书返回的不是图片")
	}
	body, err := readLarkMediaFile(subDir, saved.SavedPath)
	if err != nil {
		return nil, "", err
	}
	return body, saved.ContentType, nil
}

// localLarkMedia downloads into a private temporary directory and reads the
// file back; lark-cli names the file with the extension it detects.
// It always tries docs +media-download first. Only when an image download
// returns 403 (e.g. export/download disabled on a view-only document) does it
// fall back to docs +media-preview, marking previewOnly=true so the reader
// keeps the image view-only without download/save entry points. If preview
// also fails, it stops without trying any other API. Whiteboards always use
// +media-download --type whiteboard only.
func (s *Server) localLarkMedia(ctx context.Context, kind, token string) ([]byte, string, bool, error) {
	dir, err := os.MkdirTemp("", "duomu-lark-media-")
	if err != nil {
		return nil, "", false, larkReadError(http.StatusInternalServerError, "无法准备图片下载目录")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("lark media: remove %s: %v", dir, err)
		}
	}()
	dlDir := filepath.Join(dir, "dl")
	dlArgs := []string{"docs", "+media-download", "--token", token, "--type", larkMediaKinds[kind].cliType,
		"--output", filepath.Join(dlDir, "media"), "--as", "user", "--format", "json"}
	body, contentType, err := s.runLocalLarkMediaCLI(ctx, dlDir, dlArgs)
	if err == nil {
		return body, contentType, false, nil
	}
	var readErr *larkArtifactReadError
	if kind == "image" && errors.As(err, &readErr) && readErr.status == http.StatusForbidden {
		pvDir := filepath.Join(dir, "pv")
		pvArgs := []string{"docs", "+media-preview", "--token", token,
			"--output", filepath.Join(pvDir, "media"), "--as", "user", "--format", "json"}
		body, contentType, pvErr := s.runLocalLarkMediaCLI(ctx, pvDir, pvArgs)
		if pvErr == nil {
			return body, contentType, true, nil
		}
		return nil, "", false, pvErr
	}
	return nil, "", false, err
}

// readLarkMediaFile reads the downloaded file only if it sits directly in dir.
// Both sides resolve symlinks (macOS temp dirs live under /var -> /private/var)
// and the read goes through an os.Root, so a link inside dir cannot lead out.
func readLarkMediaFile(dir, saved string) ([]byte, error) {
	misplaced := larkReadError(http.StatusBadGateway, "飞书图片保存位置异常")
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, misplaced
	}
	if !filepath.IsAbs(saved) {
		saved = filepath.Join(realDir, saved)
	}
	path := filepath.Clean(saved)
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil || parent != realDir {
		return nil, misplaced
	}
	root, err := os.OpenRoot(realDir)
	if err != nil {
		return nil, misplaced
	}
	defer root.Close()
	incomplete := larkReadError(http.StatusBadGateway, "飞书图片读取不完整")
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, incomplete
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxLarkMediaBytes {
		return nil, incomplete
	}
	body, err := io.ReadAll(io.LimitReader(f, maxLarkMediaBytes+1))
	if err != nil || len(body) == 0 || len(body) > maxLarkMediaBytes {
		return nil, incomplete
	}
	return body, nil
}

func (s *Server) nodeLarkMediaHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Type  string `json:"type"`
		Token string `json:"token"`
	}
	if !decode(w, r, &body) {
		return
	}
	if _, ok := larkMediaKinds[body.Type]; !ok || !larkObjectToken.MatchString(body.Token) {
		http.Error(w, "not a reader media download", http.StatusBadRequest)
		return
	}
	release, slotErr := s.larkMedia.acquireSlot(r.Context())
	if slotErr != nil {
		outcome, _ := nodeLarkOutcomeOf(slotErr)
		writeJSON(w, http.StatusOK, nodeLarkMedia{nodeLarkOutcome: outcome})
		return
	}
	defer release()
	data, contentType, previewOnly, err := s.localLarkMedia(r.Context(), body.Type, body.Token)
	res := nodeLarkMedia{Data: data, ContentType: contentType, PreviewOnly: previewOnly}
	if outcome, ok := nodeLarkOutcomeOf(err); !ok {
		res = nodeLarkMedia{nodeLarkOutcome: nodeLarkOutcome{Status: http.StatusBadGateway, ErrorMsg: "飞书图片读取暂时不可用"}}
	} else if outcome != (nodeLarkOutcome{}) {
		res = nodeLarkMedia{nodeLarkOutcome: outcome}
	}
	writeJSON(w, http.StatusOK, res)
}
