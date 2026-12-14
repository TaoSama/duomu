package collie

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
	nodeLarkMediaPath     = "/api/node/lark-media"
	maxLarkMediaBytes     = 20 << 20
	larkMediaGrantTTL     = 6 * time.Hour
	maxLarkMediaGrants    = 4096
	larkMediaCacheSeconds = 3600
)

// larkMediaKinds: each kind the reader shows, the lark-cli --type it
// downloads with, and where a document's XML names its token.
var larkMediaKinds = map[string]struct {
	cliType string
	token   *regexp.Regexp
}{
	"image":      {"media", regexp.MustCompile(`<img\b[^>]*?\bsrc="([A-Za-z0-9_-]{1,128})"`)},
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

type larkMediaGrants struct {
	mu     sync.Mutex
	tokens map[string]time.Time // "kind:token" → when it was last seen
}

// grant records the media, people and groups a document just read refers to.
func (g *larkMediaGrants) grant(content string) {
	var keys []string
	for kind, k := range larkMediaKinds {
		for _, m := range k.token.FindAllStringSubmatch(content, -1) {
			keys = append(keys, kind+":"+m[1])
		}
	}
	for kind, re := range larkRefKinds {
		for _, m := range re.FindAllStringSubmatch(content, -1) {
			keys = append(keys, kind+":"+m[1])
		}
	}
	g.grantKeys(keys...)
}

func (g *larkMediaGrants) grantKeys(keys ...string) {
	if len(keys) == 0 {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tokens == nil {
		g.tokens = make(map[string]time.Time)
	}
	for _, key := range keys {
		g.tokens[key] = now
	}
	forgetOldest(g.tokens, func(t time.Time) time.Time { return t }, maxLarkMediaGrants, larkMediaGrantTTL)
}

func (g *larkMediaGrants) allowed(kind, token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	seen, ok := g.tokens[kind+":"+token]
	return ok && time.Since(seen) <= larkMediaGrantTTL
}

func (s *Server) superLarkArtifactMedia(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	if !s.larkArtifactsEnabled() {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "飞书链接产物不可用"))
		return
	}
	kind, token := r.URL.Query().Get("type"), r.URL.Query().Get("token")
	if _, ok := larkMediaKinds[kind]; !ok || !larkObjectToken.MatchString(token) {
		writeLarkArtifactReadError(w, larkReadError(http.StatusBadRequest, "图片参数无效"))
		return
	}
	if !s.larkMedia.allowed(kind, token) {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "请重新打开文档后再查看图片"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkArtifactReadTimeout)
	defer cancel()
	data, contentType, err := s.downloadLarkMedia(ctx, kind, token)
	if err != nil {
		writeLarkArtifactReadError(w, err)
		return
	}
	if kind == "whiteboard" {
		data, contentType = cropLarkWhiteboard(data, contentType)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", larkMediaCacheSeconds))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if _, err := w.Write(data); err != nil {
		log.Printf("lark media: write %s: %v", kind, err)
	}
}

type nodeLarkMedia struct {
	Data        []byte `json:"data,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	nodeLarkOutcome
}

// downloadLarkMedia fetches on the computer that reads Feishu for the reader.
func (s *Server) downloadLarkMedia(ctx context.Context, kind, token string) ([]byte, string, error) {
	machine := s.larkReadMachine()
	if machine == "" {
		data, contentType, err := s.localLarkMedia(ctx, kind, token)
		if errors.Is(err, errLarkCLIMissing) {
			return nil, "", larkReadError(http.StatusServiceUnavailable, "飞书扩展所在的 hub 尚未安装飞书读取工具 lark-cli")
		}
		return data, contentType, err
	}
	var out nodeLarkMedia
	if err := s.callLarkNode(ctx, machine, nodeLarkMediaPath, map[string]string{"type": kind, "token": token}, &out, &out.nodeLarkOutcome, "显示图片"); err != nil {
		return nil, "", err
	}
	if !strings.HasPrefix(out.ContentType, "image/") || len(out.Data) == 0 || len(out.Data) > maxLarkMediaBytes {
		return nil, "", larkReadError(http.StatusBadGateway, "飞书返回的不是图片")
	}
	return out.Data, out.ContentType, nil
}

// localLarkMedia downloads into a private temporary directory and reads the
// file back; lark-cli names the file with the extension it detects.
func (s *Server) localLarkMedia(ctx context.Context, kind, token string) ([]byte, string, error) {
	dir, err := os.MkdirTemp("", "collie-lark-media-")
	if err != nil {
		return nil, "", larkReadError(http.StatusInternalServerError, "无法准备图片下载目录")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("lark media: remove %s: %v", dir, err)
		}
	}()
	args := []string{"docs", "+media-download", "--token", token, "--type", larkMediaKinds[kind].cliType,
		"--output", filepath.Join(dir, "media"), "--as", "user", "--format", "json"}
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
	body, err := readLarkMediaFile(dir, saved.SavedPath)
	if err != nil {
		return nil, "", err
	}
	return body, saved.ContentType, nil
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
	data, contentType, err := s.localLarkMedia(r.Context(), body.Type, body.Token)
	res := nodeLarkMedia{Data: data, ContentType: contentType}
	if outcome, ok := nodeLarkOutcomeOf(err); !ok {
		res = nodeLarkMedia{nodeLarkOutcome: nodeLarkOutcome{Status: http.StatusBadGateway, ErrorMsg: "飞书图片读取暂时不可用"}}
	} else if outcome != (nodeLarkOutcome{}) {
		res = nodeLarkMedia{nodeLarkOutcome: outcome}
	}
	writeJSON(w, http.StatusOK, res)
}
