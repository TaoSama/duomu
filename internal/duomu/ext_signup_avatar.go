package duomu

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	capSignupAvatar     = "signup_avatar"
	signupAvatarPath    = "/registration-avatar/"
	signupAvatarTTL     = 10 * time.Minute
	maxSignupAvatars    = 8
	signupAvatarSize    = 512
	minSignupAvatarSize = 241
)

type signupAvatar struct {
	image     []byte
	ext, step string
	until     time.Time
	timer     *time.Timer
}

type signupAvatarStore struct {
	mu      sync.Mutex
	byToken map[string]*signupAvatar
}

func (s *signupAvatarStore) put(token string, picture []byte, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.byToken) >= maxSignupAvatars {
		return false
	}
	if s.byToken == nil {
		s.byToken = make(map[string]*signupAvatar)
	}
	entry := &signupAvatar{image: picture, until: time.Now().Add(ttl)}
	entry.timer = time.AfterFunc(ttl, func() { s.removeToken(token) })
	s.byToken[token] = entry
	return true
}

func (s *signupAvatarStore) bind(token, ext, step string, ttl int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byToken[token]
	if e == nil || !time.Now().Before(e.until) {
		return false
	}
	s.removeBoundLocked(ext, "", token)
	e.ext, e.step = ext, step
	if ttl > 0 && ttl < int(signupAvatarTTL/time.Second) {
		delay := time.Duration(ttl) * time.Second
		if until := time.Now().Add(delay); until.Before(e.until) {
			e.until = until
			e.timer.Stop()
			e.timer = time.AfterFunc(delay, func() { s.removeToken(token) })
		}
	}
	return true
}

func (s *signupAvatarStore) get(token string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.byToken[token]; e != nil && time.Now().Before(e.until) {
		return e.image
	}
	return nil
}

func (s *signupAvatarStore) removeToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.byToken[token]; e != nil {
		e.timer.Stop()
		delete(s.byToken, token)
	}
}

func (s *signupAvatarStore) removeStep(ext, step string) {
	if step == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeBoundLocked(ext, step, "")
}

func (s *signupAvatarStore) removeExtension(ext string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, e := range s.byToken {
		if e.ext == ext || strings.HasPrefix(e.ext, ext+"/") {
			e.timer.Stop()
			delete(s.byToken, token)
		}
	}
}

func signupAvatarScope(ext, bot string) string {
	if bot == "" {
		return ext
	}
	return ext + "/" + bot
}

func (s *signupAvatarStore) removeBoundLocked(ext, step, keep string) {
	for token, e := range s.byToken {
		if token != keep && e.ext == ext && (step == "" || e.step == step) {
			e.timer.Stop()
			delete(s.byToken, token)
		}
	}
}

func (s *Server) signupAvatarURL(token string) string {
	for _, raw := range s.publicURLs {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			continue
		}
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if addr, err := netip.ParseAddr(host); err == nil {
			addr = addr.Unmap()
			if !addr.IsGlobalUnicast() || addr.IsPrivate() || sharedIPv4.Contains(addr) || addr.Zone() != "" {
				continue
			}
		} else {
			dot := strings.LastIndexByte(host, '.')
			// Reject browser shorthand for IPv4 along with local DNS names.
			if dot <= 0 || dot == len(host)-1 || host[dot+1] < 'a' || host[dot+1] > 'z' ||
				strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
				strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".home.arpa") {
				continue
			}
		}
		avatarURL := u.JoinPath(signupAvatarPath, token, "avatar.jpg").String()
		if len(avatarURL) <= 512 {
			return avatarURL
		}
	}
	return ""
}

var sharedIPv4 = netip.MustParsePrefix("100.64.0.0/10")

func (s *Server) extLoginWithAvatar(w http.ResponseWriter, r *http.Request) {
	m := s.ext.manifest(r.PathValue("id"))
	if m == nil || !m.has(capSignupAvatar) {
		writeJSON(w, 409, map[string]string{"error": "当前扩展版本不支持扫码前上传头像"})
		return
	}
	token := randomToken()
	if s.signupAvatarURL(token) == "" {
		writeJSON(w, 400, map[string]string{"error": "Collie hub 未配置公网 HTTPS 地址（--url），飞书无法读取上传的头像。可以在高级选项填写 HTTPS 图片链接。"})
		return
	}
	var in extLoginInput
	var reader io.Reader = http.MaxBytesReader(w, r.Body, maxBotAvatarBytes)
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind == "multipart/form-data" {
		const maxForm = maxBotAvatarBytes + (16 << 10)
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		if err := r.ParseMultipartForm(maxForm); err != nil {
			writeJSON(w, 400, map[string]string{"error": "无法读取头像或机器人设置"})
			return
		}
		in.BotID = r.PostFormValue("bot_id")
		in.Config = &botLoginConfig{AppID: r.PostFormValue("app_id"), LoginMethod: r.PostFormValue("login_method"),
			SignupName: r.PostFormValue("signup_name"), SignupAvatar: r.PostFormValue("signup_avatar")}
		if !in.validFor(m) {
			writeJSON(w, 400, map[string]string{"error": "无效的机器人设置"})
			return
		}
		file, _, err := r.FormFile("avatar")
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "请先选择头像"})
			return
		}
		defer func() {
			if err := file.Close(); err != nil {
				log.Printf("ext: close uploaded signup avatar: %v", err)
			}
		}()
		reader = io.LimitReader(file, maxBotAvatarBytes+1)
	}
	b, err := io.ReadAll(reader)
	var limit *http.MaxBytesError
	if len(b) > maxBotAvatarBytes || errors.As(err, &limit) {
		writeJSON(w, 413, map[string]string{"error": "头像不能超过 2 MiB"})
		return
	}
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "读取头像失败"})
		return
	}
	img, err := croppedSignupAvatar(b)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if !s.signupAvatars.put(token, img, signupAvatarTTL) {
		writeJSON(w, 429, map[string]string{"error": "正在处理的扫码头像过多，请取消旧二维码或稍后重试"})
		return
	}
	s.extLoginStep(w, r, in, token)
}

func croppedSignupAvatar(b []byte) ([]byte, error) {
	conf, kind, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || (kind != "jpeg" && kind != "png") || conf.Width != conf.Height ||
		conf.Width < minSignupAvatarSize || conf.Width > signupAvatarSize {
		return nil, errors.New("请选择并裁剪正方形 PNG 或 JPEG 头像")
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("头像图片已损坏，请重新选择")
	}
	var out bytes.Buffer
	// Re-encode so metadata and bytes appended to the picture are never served.
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, errors.New("无法处理头像，请重新选择")
	}
	return out.Bytes(), nil
}

func (s *Server) extCancelLoginAvatar(w http.ResponseWriter, r *http.Request) {
	id, bot := r.PathValue("id"), r.URL.Query().Get("bot_id")
	if target := (extBotTarget{BotID: bot}); !target.validFor(s.ext.manifest(id)) {
		writeJSON(w, 400, map[string]string{"error": "无效的机器人"})
		return
	}
	s.signupAvatars.removeStep(signupAvatarScope(id, bot), r.PathValue("step"))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) serveSignupAvatar(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	img := s.signupAvatars.get(r.PathValue("token"))
	if len(img) == 0 {
		http.NotFound(w, r)
		return
	}
	// The Feishu confirmation page fetches the file before uploading it.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	if _, err := w.Write(img); err != nil {
		log.Printf("ext: writing signup avatar: %v", err)
	}
}
