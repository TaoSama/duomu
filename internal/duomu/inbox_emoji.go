package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	emojiPreloadTTL       = 10 * time.Minute
	emojiPreloadFetchWait = 3 * time.Second
	emojiFirstScreenAll   = 36
	emojiFirstScreenRec   = 6
)

type emojiFileVerEntry struct {
	modUnixNano int64
	size        int64
	ver         string
}

var emojiFileVerCache sync.Map // filepath -> emojiFileVerEntry

func emojiFileVersion(path string) string {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return ""
	}
	mod := st.ModTime().UnixNano()
	size := st.Size()
	if cached, ok := emojiFileVerCache.Load(path); ok {
		entry := cached.(emojiFileVerEntry)
		if entry.modUnixNano == mod && entry.size == size {
			return entry.ver
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	ver := hex.EncodeToString(sum[:6])
	emojiFileVerCache.Store(path, emojiFileVerEntry{modUnixNano: mod, size: size, ver: ver})
	return ver
}

func emojiAssetVersion(raw string) string {
	if raw == "" {
		return ""
	}
	return emojiFileVersion(filepath.Join(avatarDir(), avatarKey(raw)))
}

func cloneEmojiCatalog(src *extproto.LarkInbox) *extproto.LarkInbox {
	if src == nil || len(src.Emoji) == 0 {
		return nil
	}
	return &extproto.LarkInbox{
		RecentEmoji: slices.Clone(src.RecentEmoji),
		Emoji:       slices.Clone(src.Emoji),
	}
}

func (s *Server) rememberLarkEmojiCatalog(lark *extproto.LarkInbox) {
	if s == nil || s.ext == nil {
		return
	}
	cloned := cloneEmojiCatalog(lark)
	if cloned == nil {
		return
	}
	acct := s.ext.larkAccountID()
	s.ext.emojiPreloadMu.Lock()
	s.ext.emojiPreload = cloned
	s.ext.emojiPreloadAt = time.Now()
	s.ext.emojiPreloadAcct = acct
	s.ext.emojiPreloadMu.Unlock()
}

func (s *Server) larkEmojiCatalog(ctx context.Context) *extproto.LarkInbox {
	if s == nil || s.ext == nil {
		return nil
	}
	m := s.ext.manifest(larkxID)
	if m == nil || !m.has(capLarkInbox) {
		return nil
	}
	acct := s.ext.larkAccountID()
	s.ext.emojiPreloadMu.Lock()
	cached := s.ext.emojiPreload
	fresh := cached != nil && s.ext.emojiPreloadAcct == acct && time.Since(s.ext.emojiPreloadAt) < emojiPreloadTTL
	s.ext.emojiPreloadMu.Unlock()
	if fresh {
		return cloneEmojiCatalog(cached)
	}
	run := s.ext.run(larkxID)
	if run == nil || !run.running() {
		return nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, emojiPreloadFetchWait)
	defer cancel()
	out, err := s.ext.doAs(fetchCtx, larkxID, "list_emojis", nil, true)
	if err != nil || out == nil || len(out.Items) == 0 {
		return nil
	}
	raw, err := json.Marshal(out.Items[0])
	if err != nil {
		return nil
	}
	var cat extproto.LarkInbox
	if err := json.Unmarshal(raw, &cat); err != nil || len(cat.Emoji) == 0 {
		return nil
	}
	s.rememberLarkEmojiCatalog(&cat)
	return &cat
}

func (s *Server) firstScreenEmojiURLs(ext string, cat *extproto.LarkInbox) []string {
	if cat == nil || len(cat.Emoji) == 0 {
		return []string{}
	}
	byKey := make(map[string]extproto.LarkEmoji, len(cat.Emoji))
	ordered := make([]extproto.LarkEmoji, 0, len(cat.Emoji))
	seenLabel := make(map[string]bool, len(cat.Emoji))
	for _, item := range cat.Emoji {
		if item.Label == "" || seenLabel[item.Label] {
			continue
		}
		seenLabel[item.Label] = true
		ordered = append(ordered, item)
		if item.Key != "" {
			byKey[item.Key] = item
		}
	}
	urls := make([]string, 0, emojiFirstScreenAll+emojiFirstScreenRec)
	seenURL := make(map[string]bool, emojiFirstScreenAll+emojiFirstScreenRec)
	add := func(raw string) {
		if !strings.HasPrefix(raw, "https://") {
			return
		}
		signed := s.emojiAssetPath(ext, raw)
		if signed == "" || seenURL[signed] {
			return
		}
		seenURL[signed] = true
		urls = append(urls, signed)
	}
	recCount := 0
	for _, key := range cat.RecentEmoji {
		if recCount >= emojiFirstScreenRec {
			break
		}
		if item, ok := byKey[key]; ok {
			add(item.URL)
			recCount++
		}
	}
	for i := 0; i < len(ordered) && i < emojiFirstScreenAll; i++ {
		add(ordered[i].URL)
	}
	return urls
}

// inboxEmojiPreload returns signed URLs for the first screen of Feishu picker
// emojis so the inbox list can warm the browser image cache while idle.
func (s *Server) inboxEmojiPreload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cat := s.larkEmojiCatalog(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"urls": s.firstScreenEmojiURLs(larkxID, cat),
	})
}
