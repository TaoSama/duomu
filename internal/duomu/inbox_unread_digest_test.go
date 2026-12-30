package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEventsNameTheUnreadInboxChats(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := h.manifest("fakew")
	message := func(chat, id string) {
		t.Helper()
		if err := h.incoming(m, incomingMsg{Chat: chat, ChatName: chat, ID: id, At: time.Now(), Live: true, Text: "hi", SenderName: "tester"}); err != nil {
			t.Fatal(err)
		}
	}
	message("muted", "m1")
	h.store.update(convID("fakew", "muted"), func(c *InboxConv) { c.Muted = true })

	server := httptest.NewServer(http.HandlerFunc(sp.s.streamState))
	defer server.Close()
	frames, stop := openTestEvents(t, server.URL)
	defer stop()
	next := func() string {
		t.Helper()
		return waitTestFrame(t, frames, func(f testFrame) bool { return f.event == "inbox-version" }).data
	}

	none := next()
	message("a", "a1")
	one := next()
	if one == none {
		t.Fatalf("version %s did not change", one)
	}
	// Neither changes what the badge counts, so the next version is b's.
	message("a", "a2")
	message("muted", "m2")
	time.Sleep(2 * sharedSuperFrameTTL)
	message("b", "b1")
	two := next()
	if !strings.HasPrefix(two, `"2:`) {
		t.Fatalf("version after a second chat = %s", two)
	}
	h.readConvs([]string{convID("fakew", "b")})
	if got := next(); got != one {
		t.Fatalf("version after reading b = %s, want %s", got, one)
	}
	h.readConvs([]string{convID("fakew", "a")})
	if got := next(); got != none {
		t.Fatalf("version after reading everything = %s, want %s", got, none)
	}
}
