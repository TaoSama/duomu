package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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

	count := func(version string) (n int) {
		t.Helper()
		if _, err := fmt.Sscanf(version, `"%d:`, &n); err != nil {
			t.Fatalf("version %s: %v", version, err)
		}
		return n
	}
	last := count(next())
	step := func(what string, change func()) {
		t.Helper()
		change()
		if got := count(next()); got != last+1 {
			t.Fatalf("%s: count went from %d to %d", what, last, got)
		}
		last++
	}
	step("a message", func() { message("a", "a1") })
	// Neither changes what the badge counts, so the next version is b's.
	message("a", "a2")
	message("muted", "m2")
	time.Sleep(2 * sharedSuperFrameTTL)
	step("a second chat", func() { message("b", "b1") })
	step("reading b", func() { h.readConvs([]string{convID("fakew", "b")}) })
	step("reading a", func() { h.readConvs([]string{convID("fakew", "a")}) })
}

// Read and unread again between two looks at the inbox: the page already shows
// the chat as read, so an unchanged version would leave its badge short.
func TestEventsNameAChatReadAndUnreadAgain(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := h.manifest("fakew")
	message := func(id string) {
		t.Helper()
		if err := h.incoming(m, incomingMsg{Chat: "a", ChatName: "a", ID: id, At: time.Now(), Live: true, Text: "hi", SenderName: "tester"}); err != nil {
			t.Fatal(err)
		}
	}
	message("a1")
	before := sp.s.inboxVersion()
	h.readConvs([]string{convID("fakew", "a")})
	message("a2")
	time.Sleep(sharedSuperFrameTTL)
	if after := sp.s.inboxVersion(); after == before {
		t.Fatalf("version stayed %s", after)
	}
}

func TestInboxVersionDoesNotWaitForABusyDatabase(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	before := sp.s.inboxVersion()
	tx, err := h.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	time.Sleep(sharedSuperFrameTTL)
	got := make(chan string, 1)
	go func() { got <- sp.s.inboxVersion() }()
	select {
	case v := <-got:
		if v != before {
			t.Fatalf("version = %s, want %s", v, before)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waited for the transaction")
	}
}
