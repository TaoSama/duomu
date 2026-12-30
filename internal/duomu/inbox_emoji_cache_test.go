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

	// Serving the signed emoji asset must return long-term private immutable cache headers.
	if err := os.MkdirAll(avatarDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\nfake-emoji")
	if err := os.WriteFile(filepath.Join(avatarDir(), avatarKey(raw)), png, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	sp.s.inboxAvatar(rec, httptest.NewRequest("GET", uA, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (%s)", uA, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != privateImmutable {
		t.Fatalf("Cache-Control = %q, want %q", got, privateImmutable)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// Tampered signature or unknown extension must be rejected.
	for _, bad := range []string{
		uA + "x",
		strings.Replace(uA, "ext="+larkxID, "ext=unknown", 1),
	} {
		w := httptest.NewRecorder()
		sp.s.inboxAvatar(w, httptest.NewRequest("GET", bad, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", bad, w.Code)
		}
	}
}
