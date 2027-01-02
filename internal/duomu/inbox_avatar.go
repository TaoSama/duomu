package duomu

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A chat's picture in 收件箱: the extension names an https URL on one of
// its permissions.network hosts, the hub fetches it and keeps it a day, and
// the page asks the hub. The browser never reaches the chat app's CDN.

const (
	avatarFresh       = 24 * time.Hour
	avatarMost        = 1 << 20
	avatarTimeout     = 10 * time.Second
	avatarShards      = 16
	avatarClientCache = "private, max-age=300"
)

var (
	avatarClient = &http.Client{Timeout: avatarTimeout}
	avatarMu     [avatarShards]sync.Mutex
)

func avatarDir() string { return filepath.Join(collieDir(), "cache", "avatars") }

// avatarKey names a picture by its URL, so a new picture is a new file (and a new address).
func avatarKey(u string) string {
	h := sha256.Sum256([]byte(u))
	return hex.EncodeToString(h[:])[:16]
}

// hostAllowed: the host is one the manifest says it reaches (*.example.com covers its subdomains).
func (m *ExtManifest) hostAllowed(host string) bool {
	for _, p := range m.Permissions.Network {
		if suffix, ok := strings.CutPrefix(p, "*"); ok && strings.HasSuffix(host, suffix) || host == p {
			return true
		}
	}
	return false
}

// avatarURL checks a picture's address against the extension's hosts.
func avatarURL(m *ExtManifest, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", errors.New("not an https address")
	}
	if !m.hostAllowed(u.Hostname()) {
		return "", fmt.Errorf("%s is not among the extension's hosts", u.Hostname())
	}
	return u.String(), nil
}

func avatarBucket(key string) byte {
	first := key[0]
	if first >= 'a' {
		return first - 'a' + 10
	}
	return first - '0'
}

// avatarFile is the picture on disk, fetched again once a day; an old copy
// stands in when the fetch fails.
func avatarFile(m *ExtManifest, raw string) (string, error) {
	key := avatarKey(raw)
	path := filepath.Join(avatarDir(), key)
	if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) < avatarFresh {
		return path, nil
	}
	// Deduplicate a URL and allow other pictures to load concurrently. Using
	// hash shards also bounds how many cold CDN requests can run at once.
	mu := &avatarMu[avatarBucket(key)]
	mu.Lock()
	defer mu.Unlock()
	if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) < avatarFresh {
		return path, nil // fetched while this one waited
	}
	err := fetchAvatar(m, raw, path)
	if err == nil {
		return path, nil
	}
	if _, serr := os.Stat(path); serr == nil {
		log.Printf("inbox avatar refresh failed (%T); the old copy stays", err)
		return path, nil
	}
	return "", err
}

func fetchAvatar(m *ExtManifest, raw, path string) error {
	client := *avatarClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many avatar redirects")
		}
		_, err := avatarURL(m, req.URL.String())
		return err
	}
	resp, err := client.Get(raw)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if !strings.HasPrefix(ct, "image/") {
		return fmt.Errorf("not a picture: %s", resp.Header.Get("Content-Type"))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, avatarMost+1))
	if err != nil {
		return err
	}
	if len(b) > avatarMost {
		return errors.New("picture too large")
	}
	if err := os.MkdirAll(avatarDir(), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// inboxAvatar serves a conversation's picture (GET /api/inbox/avatar?id=…),
// an extension-scoped emoji asset (GET /api/inbox/avatar?ext=…&u=…&sig=…),
// or with u and its sig the picture of someone who wrote in a conversation.
func (s *Server) inboxAvatar(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	q := r.URL.Query()
	if ext := q.Get("ext"); ext != "" {
		u := q.Get("u")
		m := extHost.manifest(ext)
		if u == "" || m == nil || !hmac.Equal([]byte(q.Get("sig")), []byte(s.emojiAssetSig(ext, u))) {
			http.NotFound(w, r)
			return
		}
		serveEmojiAsset(w, r, m, u, q.Get("v"))
		return
	}
	c, ok := extHost.store.conv(q.Get("id"))
	m := extHost.manifest(c.Ext)
	if sealed := q.Get("icon"); sealed != "" {
		spec, valid := s.openProfileIcon(c.ID, sealed)
		if !ok || !valid || m == nil || c.Ext != larkxID {
			http.NotFound(w, r)
			return
		}
		serveProfileIcon(w, r, m, spec)
		return
	}
	pic := extHost.conversationPicture(c)
	if sealed := q.Get("doc"); sealed != "" {
		ok = ok && c.Ext == larkxID && c.Kind == "doc" && extHost.showLarkDoc(c)
		pic = s.openDocAvatar(c.ID, sealed)
	} else if u := q.Get("u"); u != "" {
		pic = u
		ok = ok && hmac.Equal([]byte(q.Get("sig")), []byte(s.senderAvatarSig(c.ID, u)))
	}
	if !ok || pic == "" || m == nil {
		http.NotFound(w, r)
		return
	}
	serveInboxPicture(w, r, m, pic)
}

type profileIconSpec struct {
	URL    string `json:"u"`
	Type   int    `json:"t,omitempty"`
	Secret string `json:"s,omitempty"`
	Nonce  string `json:"n,omitempty"`
	AAD    string `json:"a,omitempty"`
}

const (
	profileIconPlain  = 0
	profileIconAESGCM = 1
	profileIconAESCTR = 2
	profileIconMaxAAD = 1024
)

func validProfileIconCipher(c *extproto.LarkMediaCipher) bool {
	if c == nil || (c.Type != profileIconAESGCM && c.Type != profileIconAESCTR) {
		return false
	}
	secret, err := base64.StdEncoding.DecodeString(c.Secret)
	if err != nil || (len(secret) != 16 && len(secret) != 24 && len(secret) != 32) {
		return false
	}
	nonce, err := base64.StdEncoding.DecodeString(c.Nonce)
	if err != nil {
		return false
	}
	if c.Type == profileIconAESGCM && (len(nonce) < 12 || len(nonce) > 16) {
		return false
	}
	if c.Type == profileIconAESCTR && len(nonce) != aes.BlockSize {
		return false
	}
	if c.AAD != "" {
		aad, err := base64.StdEncoding.DecodeString(c.AAD)
		if err != nil || len(aad) > profileIconMaxAAD {
			return false
		}
	}
	return true
}

func (s *Server) profileIconCipher() (cipher.AEAD, error) {
	key := sha256.Sum256([]byte("collie-profile-icon-key\n" + s.token))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Server) profileIconPath(conv string, run *extRun, raw string, mc *extproto.LarkMediaCipher) string {
	if raw == "" || run == nil || run.man == nil {
		return ""
	}
	if mc != nil && !validProfileIconCipher(mc) {
		return ""
	}
	raw, err := avatarURL(run.man, raw)
	if err != nil {
		return ""
	}
	spec := profileIconSpec{URL: raw}
	if mc != nil {
		spec.Type, spec.Secret, spec.Nonce, spec.AAD = mc.Type, mc.Secret, mc.Nonce, mc.AAD
	}
	payload, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	aead, err := s.profileIconCipher()
	if err != nil {
		log.Printf("profile icon cipher: %v", err)
		return ""
	}
	nonceMAC := hmac.New(sha256.New, []byte("collie-profile-icon-nonce\n"+s.token))
	fmt.Fprintf(nonceMAC, "%q %s", conv, payload)
	nonce := nonceMAC.Sum(nil)[:aead.NonceSize()]
	sealed := aead.Seal(nonce, nonce, payload, []byte(conv))
	return "/api/inbox/avatar?" + url.Values{"id": {conv}, "icon": {base64.RawURLEncoding.EncodeToString(sealed)}}.Encode()
}

func (s *Server) openProfileIcon(conv, encoded string) (profileIconSpec, bool) {
	var spec profileIconSpec
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return spec, false
	}
	aead, err := s.profileIconCipher()
	if err != nil {
		log.Printf("profile icon cipher: %v", err)
		return spec, false
	}
	size := aead.NonceSize()
	if len(sealed) < size {
		return spec, false
	}
	plain, err := aead.Open(nil, sealed[:size], sealed[size:], []byte(conv))
	if err != nil || json.Unmarshal(plain, &spec) != nil || spec.URL == "" {
		return spec, false
	}
	if spec.Type == profileIconPlain {
		if spec.Secret != "" || spec.Nonce != "" || spec.AAD != "" {
			return spec, false
		}
		return spec, true
	}
	mc := &extproto.LarkMediaCipher{Type: spec.Type, Secret: spec.Secret, Nonce: spec.Nonce, AAD: spec.AAD}
	if !validProfileIconCipher(mc) {
		return spec, false
	}
	return spec, true
}

func decryptProfileIcon(spec profileIconSpec, ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, errors.New("empty icon payload")
	}
	secret, err := base64.StdEncoding.DecodeString(spec.Secret)
	if err != nil {
		return nil, err
	}
	nonce, err := base64.StdEncoding.DecodeString(spec.Nonce)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, err
	}
	switch spec.Type {
	case profileIconAESGCM:
		var aad []byte
		if spec.AAD != "" {
			if aad, err = base64.StdEncoding.DecodeString(spec.AAD); err != nil {
				return nil, err
			}
		}
		var aead cipher.AEAD
		if len(nonce) == 12 {
			aead, err = cipher.NewGCM(block)
		} else {
			aead, err = cipher.NewGCMWithNonceSize(block, len(nonce))
		}
		if err != nil {
			return nil, err
		}
		return aead.Open(nil, nonce, ciphertext, aad)
	case profileIconAESCTR:
		plain := make([]byte, len(ciphertext))
		cipher.NewCTR(block, nonce).XORKeyStream(plain, ciphertext)
		return plain, nil
	default:
		return nil, fmt.Errorf("unsupported icon cipher %d", spec.Type)
	}
}

func fetchProfileIcon(m *ExtManifest, spec profileIconSpec, path string) error {
	client := *avatarClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many icon redirects")
		}
		_, err := avatarURL(m, req.URL.String())
		return err
	}
	resp, err := client.Get(spec.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, avatarMost+1))
	if err != nil {
		return err
	}
	if len(raw) > avatarMost {
		return errors.New("icon too large")
	}
	var plain []byte
	if spec.Type == profileIconPlain {
		plain = raw
	} else {
		plain, err = decryptProfileIcon(spec, raw)
		if err != nil {
			return err
		}
	}
	if _, ok := allowedWechatAvatarType(plain); !ok {
		return fmt.Errorf("not a picture: %s", http.DetectContentType(plain))
	}
	if err := os.MkdirAll(avatarDir(), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, plain, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func profileIconFile(m *ExtManifest, spec profileIconSpec) (string, error) {
	key := avatarKey(fmt.Sprintf("icon\n%s\n%d\n%s\n%s\n%s", spec.URL, spec.Type, spec.Secret, spec.Nonce, spec.AAD))
	path := filepath.Join(avatarDir(), key)
	if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) < avatarFresh {
		return path, nil
	}
	mu := &avatarMu[avatarBucket(key)]
	mu.Lock()
	defer mu.Unlock()
	if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) < avatarFresh {
		return path, nil
	}
	err := fetchProfileIcon(m, spec, path)
	if err == nil {
		return path, nil
	}
	if _, serr := os.Stat(path); serr == nil {
		log.Printf("inbox profile icon refresh failed (%T); the old copy stays", err)
		return path, nil
	}
	return "", err
}

func serveProfileIcon(w http.ResponseWriter, r *http.Request, m *ExtManifest, spec profileIconSpec) {
	raw, err := avatarURL(m, spec.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	spec.URL = raw
	path, err := profileIconFile(m, spec)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	cacheExtResponse(w.Header(), avatarClientCache)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	http.ServeFile(w, r, path)
}

func serveInboxPicture(w http.ResponseWriter, r *http.Request, m *ExtManifest, pic string) {
	serveInboxPictureCache(w, r, m, pic, avatarClientCache)
}

func serveInboxPictureCache(w http.ResponseWriter, r *http.Request, m *ExtManifest, pic, cacheControl string) {
	raw, err := avatarURL(m, pic)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	path, err := avatarFile(m, raw)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	cacheExtResponse(w.Header(), cacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, path)
}

func serveEmojiAsset(w http.ResponseWriter, r *http.Request, m *ExtManifest, pic, reqVer string) {
	raw, err := avatarURL(m, pic)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	path, err := avatarFile(m, raw)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	cc := avatarClientCache
	if reqVer != "" && reqVer == emojiFileVersion(path) {
		cc = privateImmutable
	}
	cacheExtResponse(w.Header(), cc)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, path)
}

// avatarPath is where the page asks for a conversation's picture; "" when it has none.
func avatarPath(c InboxConv) string {
	if c.Avatar == "" {
		return ""
	}
	return "/api/inbox/avatar?id=" + url.QueryEscape(c.ID) + "&v=" + avatarKey(c.Avatar)[:8]
}

// senderAvatarPath is where the page asks for a sender's picture: the hub
// signs the address, so the page can't have it fetch any other.
func (s *Server) senderAvatarPath(conv, raw string) string {
	if raw == "" {
		return ""
	}
	return "/api/inbox/avatar?" + url.Values{"id": {conv}, "u": {raw}, "sig": {s.senderAvatarSig(conv, raw)}}.Encode()
}

// Document CDN addresses may carry access parameters. Seal them with the
// conversation ID so the browser receives only an opaque hub URL.
func (s *Server) docAvatarCipher() (cipher.AEAD, error) {
	key := sha256.Sum256([]byte("collie-doc-avatar-key\n" + s.token))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Server) docAvatarPath(conv, raw string) string {
	m := s.currentExt().manifest(larkxID)
	if raw == "" || m == nil {
		return ""
	}
	raw, err := avatarURL(m, raw)
	if err != nil {
		return ""
	}
	aead, err := s.docAvatarCipher()
	if err != nil {
		log.Printf("document avatar cipher: %v", err)
		return ""
	}
	// Keep the same URL for the same picture. The nonce is keyed separately
	// and includes both the associated data and the plaintext.
	nonceMAC := hmac.New(sha256.New, []byte("collie-doc-avatar-nonce\n"+s.token))
	fmt.Fprintf(nonceMAC, "%q %q", conv, raw)
	nonce := nonceMAC.Sum(nil)[:aead.NonceSize()]
	sealed := aead.Seal(nonce, nonce, []byte(raw), []byte(conv))
	return "/api/inbox/avatar?" + url.Values{"id": {conv}, "doc": {base64.RawURLEncoding.EncodeToString(sealed)}}.Encode()
}

func (s *Server) openDocAvatar(conv, encoded string) string {
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	aead, err := s.docAvatarCipher()
	if err != nil {
		log.Printf("document avatar cipher: %v", err)
		return ""
	}
	size := aead.NonceSize()
	if len(sealed) < size {
		return ""
	}
	raw, err := aead.Open(nil, sealed[:size], sealed[size:], []byte(conv))
	if err != nil {
		return ""
	}
	return string(raw)
}

func (s *Server) senderAvatarSig(conv, raw string) string {
	mac := hmac.New(sha256.New, []byte("collie-inbox-avatar\n"+s.token))
	fmt.Fprintf(mac, "%q %q", conv, raw)
	return hex.EncodeToString(mac.Sum(nil))
}

// emojiAssetPath returns an extension-scoped hub proxy URL for static emoji
// artwork so every conversation shares the same long-lived browser cache entry.
// When the image is already cached on disk, its content version is appended as v
// so replacing artwork at the same CDN URL busts the immutable browser cache.
func (s *Server) emojiAssetPath(ext, raw string) string {
	if ext == "" || raw == "" {
		return ""
	}
	vals := url.Values{"ext": {ext}, "u": {raw}, "sig": {s.emojiAssetSig(ext, raw)}}
	if v := emojiAssetVersion(raw); v != "" {
		vals.Set("v", v)
	}
	return "/api/inbox/avatar?" + vals.Encode()
}

func (s *Server) emojiAssetSig(ext, raw string) string {
	mac := hmac.New(sha256.New, []byte("collie-inbox-emoji\n"+s.token))
	fmt.Fprintf(mac, "%q %q", ext, raw)
	return hex.EncodeToString(mac.Sum(nil))
}

const (
	wechatBuiltin   = "wechat"
	wechatAvatarMax = 2 << 20
)

func allowedWechatAvatarType(b []byte) (string, bool) {
	if len(b) == 0 {
		return "", false
	}
	typ := http.DetectContentType(b)
	switch typ {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return typ, true
	default:
		return "", false
	}
}

func wechatAvatarURLFor(b []byte) string {
	sum := sha256.Sum256(b)
	return "/api/ext/" + wechatBuiltin + "/avatar?v=" + hex.EncodeToString(sum[:6])
}

func (h *extHost) wechatAvatarFile() string {
	return filepath.Join(extDir(h.home, wechatBuiltin), "avatar")
}

func (h *extHost) loadWechatAvatarLocked() {
	h.avatarBytes, h.avatarType, h.avatarURL = nil, "", ""
	b, err := os.ReadFile(h.wechatAvatarFile())
	if err != nil || len(b) > wechatAvatarMax {
		return
	}
	typ, ok := allowedWechatAvatarType(b)
	if !ok {
		return
	}
	h.avatarBytes, h.avatarType, h.avatarURL = b, typ, wechatAvatarURLFor(b)
}

func (h *extHost) setWechatAvatar(b []byte) (string, error) {
	if len(b) > wechatAvatarMax {
		return "", errors.New("头像图片不能超过 2 MB")
	}
	typ, ok := allowedWechatAvatarType(b)
	if !ok {
		return "", errors.New("请上传 PNG、JPEG、GIF 或 WebP 图片")
	}
	path := h.wechatAvatarFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	u := wechatAvatarURLFor(b)
	h.mu.Lock()
	h.avatarBytes, h.avatarType, h.avatarURL = append([]byte(nil), b...), typ, u
	h.mu.Unlock()
	return u, nil
}

func (h *extHost) clearWechatAvatar() error {
	if err := os.Remove(h.wechatAvatarFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	h.mu.Lock()
	h.avatarBytes, h.avatarType, h.avatarURL = nil, "", ""
	h.mu.Unlock()
	return nil
}

func (h *extHost) wechatAvatar() ([]byte, string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.avatarBytes, h.avatarType, h.avatarURL
}

// convAvatarPath returns the picture URL for a conversation; for WeChat, a
// custom avatar set in 接入 › 微信 takes precedence.
func (h *extHost) convAvatarPath(c InboxConv) string {
	if c.Ext == wechatBuiltin {
		if m := h.manifest(c.Ext); m != nil && m.Runtime.Builtin == wechatBuiltin {
			if _, _, u := h.wechatAvatar(); u != "" {
				return u
			}
		}
	}
	c.Avatar = h.conversationPicture(c)
	return avatarPath(c)
}

func (h *extHost) conversationPicture(c InboxConv) string {
	if c.Ext == larkBotID && c.Kind == "dm" {
		if bot := botStatusForChat(h.larkBotStatus(), c.Chat); bot != nil && bot.AvatarURL != "" {
			return bot.AvatarURL
		}
	}
	return c.Avatar
}

func (s *Server) isWechatExt(id string) bool {
	m := s.currentExt().manifest(id)
	return m != nil && m.Runtime.Builtin == wechatBuiltin
}

func (s *Server) extAvatar(w http.ResponseWriter, r *http.Request) {
	if !s.isWechatExt(r.PathValue("id")) {
		http.NotFound(w, r)
		return
	}
	b, typ, avatarURL := s.currentExt().wechatAvatar()
	if len(b) == 0 {
		http.NotFound(w, r)
		return
	}
	hdr := w.Header()
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'")
	_, version, _ := strings.Cut(avatarURL, "?v=")
	serveExtAsset(w, r, typ, version, b)
}

func (s *Server) extSetAvatar(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	id := r.PathValue("id")
	if !s.isWechatExt(id) {
		writeJSON(w, 404, map[string]any{"error": "no avatar setting for " + id})
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, wechatAvatarMax+1))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "读取图片失败"})
		return
	}
	if len(b) > wechatAvatarMax {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "头像图片不能超过 2 MB"})
		return
	}
	u, err := extHost.setWechatAvatar(b)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"avatar_url": u, "view": extHost.view(id)})
}

func (s *Server) extClearAvatar(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	id := r.PathValue("id")
	if !s.isWechatExt(id) {
		writeJSON(w, 404, map[string]any{"error": "no avatar setting for " + id})
		return
	}
	if err := extHost.clearWechatAvatar(); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"avatar_url": "", "view": extHost.view(id)})
}
