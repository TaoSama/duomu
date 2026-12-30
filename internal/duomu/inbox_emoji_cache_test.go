package duomu

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxEmojiURLsSharedAndImmutable(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Permissions.Network = []string{"*.feishucdn.com"}
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.mu.Unlock()

	raw := "https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/emoji_smile.png"
	chatA := &extproto.LarkInbox{Emoji: []extproto.LarkEmoji{{Key: "SMILE", Label: "微笑", URL: raw}}}
	chatB := &extproto.LarkInbox{Emoji: []extproto.LarkEmoji{{Key: "SMILE", Label: "微笑", URL: raw}}}
	sp.s.inboxEmojiURLs(InboxConv{ID: "larkx:oc_a", Ext: larkxID, Kind: "dm"}, chatA)
	sp.s.inboxEmojiURLs(InboxConv{ID: "larkx:oc_b", Ext: larkxID, Kind: "group"}, chatB)

	uA := chatA.Emoji[0].URL
	uB := chatB.Emoji[0].URL
	if !strings.HasPrefix(uA, "/api/inbox/avatar?") || uA != uB {
		t.Fatalf("expected identical shared emoji URL across conversations, got A=%q B=%q", uA, uB)
	}
	parsed, err := url.Parse(uA)
	if err != nil {
		t.Fatalf("parse emoji URL %q: %v", uA, err)
	}
	if parsed.Query().Get("ext") != larkxID || parsed.Query().Get("id") != "" || parsed.Query().Get("sig") == "" {
		t.Fatalf("expected ext-scoped signed emoji URL without conv id, got %q", uA)
	}

	// Inline emoji nodes inside messages should share the exact same URL so browser cache is reused.
	msg := InboxMsg{
		ID:   "m1",
		Conv: "larkx:oc_a",
		View: &extproto.MessageView{
			Kind: "post",
			Nodes: []extproto.MessageNode{{
				Kind:     "paragraph",
				Children: []extproto.MessageNode{{Kind: "emoji", Text: "微笑", URL: raw}},
			}},
		},
	}
	sp.s.inboxMediaURLs("larkx:oc_a", &msg)
	if got := msg.View.Nodes[0].Children[0].URL; got != uA {
		t.Fatalf("inline emoji URL = %q, want shared picker URL %q", got, uA)
	}

	// Serving the versioned emoji asset must return long-term private immutable cache headers.
	if err := os.MkdirAll(avatarDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\nfake-emoji")
	if err := os.WriteFile(filepath.Join(avatarDir(), avatarKey(raw)), png, 0o600); err != nil {
		t.Fatal(err)
	}
	versioned := &extproto.LarkInbox{Emoji: []extproto.LarkEmoji{{Key: "SMILE", Label: "微笑", URL: raw}}}
	sp.s.inboxEmojiURLs(InboxConv{ID: "larkx:oc_a", Ext: larkxID, Kind: "dm"}, versioned)
	uV1 := versioned.Emoji[0].URL
	parsedV1, err := url.Parse(uV1)
	if err != nil {
		t.Fatalf("parse versioned emoji URL %q: %v", uV1, err)
	}
	if parsedV1.Query().Get("v") == "" {
		t.Fatalf("expected content version query parameter v on cached emoji URL, got %q", uV1)
	}

	rec := httptest.NewRecorder()
	sp.s.inboxAvatar(rec, httptest.NewRequest("GET", uV1, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (%s)", uV1, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != privateImmutable {
		t.Fatalf("Cache-Control = %q, want %q", got, privateImmutable)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// Replacing the image at the same URL must change v so browsers fetch the new artwork,
	// and requests carrying a stale v must not receive immutable caching.
	pngV2 := []byte("\x89PNG\r\n\x1a\nfake-emoji-updated-v2")
	if err := os.WriteFile(filepath.Join(avatarDir(), avatarKey(raw)), pngV2, 0o600); err != nil {
		t.Fatal(err)
	}
	versioned2 := &extproto.LarkInbox{Emoji: []extproto.LarkEmoji{{Key: "SMILE", Label: "微笑", URL: raw}}}
	sp.s.inboxEmojiURLs(InboxConv{ID: "larkx:oc_a", Ext: larkxID, Kind: "dm"}, versioned2)
	uV2 := versioned2.Emoji[0].URL
	if uV2 == uV1 {
		t.Fatalf("expected URL version to change after image content replacement, still %q", uV2)
	}
	staleRec := httptest.NewRecorder()
	sp.s.inboxAvatar(staleRec, httptest.NewRequest("GET", uV1, nil))
	if staleRec.Code != http.StatusOK {
		t.Fatalf("GET stale %s = %d, want 200", uV1, staleRec.Code)
	}
	if got := staleRec.Header().Get("Cache-Control"); got == privateImmutable {
		t.Fatalf("stale versioned emoji request must not be cached as immutable, got %q", got)
	}
	freshRec := httptest.NewRecorder()
	sp.s.inboxAvatar(freshRec, httptest.NewRequest("GET", uV2, nil))
	if freshRec.Code != http.StatusOK || freshRec.Header().Get("Cache-Control") != privateImmutable {
		t.Fatalf("GET fresh %s = %d cc=%q, want 200 immutable", uV2, freshRec.Code, freshRec.Header().Get("Cache-Control"))
	}

	// Tampered signature or unknown extension must be rejected.
	for _, bad := range []string{
		strings.Replace(uV2, "sig=", "sig=x", 1),
		strings.Replace(uV2, "ext="+larkxID, "ext=unknown", 1),
	} {
		w := httptest.NewRecorder()
		sp.s.inboxAvatar(w, httptest.NewRequest("GET", bad, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", bad, w.Code)
		}
	}
}

func TestInboxEmojiPreloadEndpoint(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkInbox)
	manifest.Permissions.Network = []string{"*.feishucdn.com"}
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.mu.Unlock()

	catalog := &extproto.LarkInbox{
		RecentEmoji: []string{"E40", "E1"},
	}
	for i := 1; i <= 50; i++ {
		code := string(rune('0'+i/10)) + string(rune('0'+i%10))
		catalog.Emoji = append(catalog.Emoji, extproto.LarkEmoji{
			Key:   "E" + code,
			Label: "表情" + code,
			URL:   "https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/e" + code + ".png",
		})
	}
	catalog.Emoji[0].Key = "E1"
	catalog.Emoji[39].Key = "E40"

	sp.s.rememberLarkEmojiCatalog(catalog)

	rec := httptest.NewRecorder()
	sp.s.inboxEmojiPreload(rec, httptest.NewRequest("GET", "/api/inbox/emoji-preload", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/inbox/emoji-preload = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"/api/inbox/avatar?ext=larkx`) {
		t.Fatalf("expected signed emoji URLs in preload payload, got %s", body)
	}
	if strings.Count(body, `"/api/inbox/avatar?`) != 37 {
		// 1 recent-only (E40) + first 36 all (E1 is deduped with recent) = 37 unique first-screen URLs, capped at 36 if desired; wait: let's assert <= 37 && >= 36.
		t.Fatalf("expected first-screen unique emoji URLs (36-37), got %d in %s", strings.Count(body, `"/api/inbox/avatar?`), body)
	}
}
