package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// secondReadHub opens one Feishu chat against a fake connector and counts the
// reads made in the source locale, which are the second read of an opening.
type secondReadHub struct {
	t    *testing.T
	sp   *Super
	h    *extHost
	conv InboxConv
	now  time.Time

	mu     sync.Mutex
	answer func(lang string) ([]extproto.Message, error)
	source int
	other  []string
}

func newSecondReadHub(t *testing.T, on bool) *secondReadHub {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capInboxRecent, capLarkInbox)
	f := &secondReadHub{t: t, sp: sp, h: h, now: time.Now().Truncate(time.Second)}
	f.file("seed", "seed", f.now)
	f.conv, _ = h.store.update(f.conv.ID, func(c *InboxConv) { c.On = on })

	hubConn, extConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); extConn.Close() })
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.InboxRecentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if method != extproto.MInboxRecent {
			f.other = append(f.other, method)
			return nil, errors.New("unexpected " + method)
		}
		if req.Lang == "" {
			f.source++
		}
		msgs, err := f.answer(req.Lang)
		return extproto.InboxRecentResult{Messages: msgs, History: &extproto.InboxHistory{Next: "m:2"}}, err
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	return f
}

func (f *secondReadHub) file(id, text string, at time.Time) {
	f.t.Helper()
	c, _, err := f.h.fileIncoming(fakeManifest(larkxID, "receive"), incomingMsg{Chat: "123", ID: id, Text: text, At: at, Live: true})
	if err != nil {
		f.t.Fatal(err)
	}
	f.conv, _ = f.h.store.update(c.ID, func(c *InboxConv) { c.Unread = 3 })
}

// says makes the connector answer the same in every language.
func (f *secondReadHub) says(msgs ...extproto.Message) {
	f.answers(func(string) ([]extproto.Message, error) { return msgs, nil })
}

func (f *secondReadHub) answers(fn func(lang string) ([]extproto.Message, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = fn
}

func (f *secondReadHub) msg(id, text string) extproto.Message {
	return extproto.Message{ChatID: f.conv.Chat, ID: id, At: f.now.Format(time.RFC3339), Text: text, Preview: text}
}

func (f *secondReadHub) edited(id, text string) extproto.Message {
	m := f.msg(id, text)
	m.Updated, m.View = true, &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: text}}}
	return m
}

// open reads the chat as a page does, checks that the page shows want, and
// that the hub made exactly reads second reads. Nothing may mark it read.
func (f *secondReadHub) open(step, lang, query, want string, reads int) {
	f.t.Helper()
	f.mu.Lock()
	before := f.source
	f.mu.Unlock()
	rec := httptest.NewRecorder()
	path := "/api/inbox/conv?id=" + url.QueryEscape(f.conv.ID) + "&lang=" + lang + query
	f.sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		f.t.Errorf("%s: HTTP %d, want %q in %s", step, rec.Code, want, rec.Body.String())
	}
	sourceReadsEnd(f.t, f.h)
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.source - before; got != reads {
		f.t.Errorf("%s: %d second reads, want %d", step, got, reads)
	}
	if len(f.other) != 0 {
		f.t.Errorf("%s: asked the connector for %v", step, f.other)
	}
	if c, _ := f.h.store.conv(f.conv.ID); c.Unread != 3 {
		f.t.Errorf("%s: unread went from 3 to %d", step, c.Unread)
	}
}

// sourceReadsEnd waits for the reads that follow an answer.
func sourceReadsEnd(t *testing.T, h *extHost) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		busy := false
		h.sourceReads.Range(func(any, any) bool { busy = true; return false })
		if !busy {
			return
		}
		if time.Now().After(until) {
			t.Fatal("the second read did not end")
		}
	}
}

func (f *secondReadHub) stored(step, id, want string) {
	f.t.Helper()
	for _, m := range f.h.store.msgs(f.conv.ID, time.Time{}) {
		if m.ID == id {
			if m.Text != want {
				f.t.Errorf("%s: stored %q, want %q", step, m.Text, want)
			}
			return
		}
	}
	f.t.Errorf("%s: %s is not stored", step, id)
}

func (f *secondReadHub) listed(step, want string) {
	f.t.Helper()
	if c, _ := f.h.store.conv(f.conv.ID); c.Preview != want {
		f.t.Errorf("%s: the list shows %q, want %q", step, c.Preview, want)
	}
}

func TestInboxSecondReadSkipsMessagesNotStored(t *testing.T) {
	f := newSecondReadHub(t, false)
	f.says(f.edited("77", "edited elsewhere"))
	f.open("first", "zh", "", "edited elsewhere", 0)
	f.open("again", "zh", "", "edited elsewhere", 0)
	f.open("older page", "zh", "&before=m%3A9", "edited elsewhere", 0)
}

func TestInboxSecondReadFollowsEdits(t *testing.T) {
	f := newSecondReadHub(t, true)
	f.file("10", "before", f.now)
	f.says(f.edited("10", "edit one"))
	f.open("edited", "zh", "", "edit one", 1)
	f.stored("edited", "10", "edit one")
	f.open("unchanged", "zh", "", "edit one", 0)
	f.open("unchanged older page", "zh", "&before=m%3A9", "edit one", 0)

	f.says(f.edited("10", "edit two"))
	f.open("edited again on an older page", "zh", "&before=m%3A9", "edit two", 1)
	f.stored("edited again", "10", "edit two")
	f.open("unchanged since", "zh", "", "edit two", 0)

	// Only what it looks like changed.
	styled := f.edited("10", "edit two")
	styled.View.Nodes[0].Tone = "danger"
	f.says(styled)
	f.open("restyled", "zh", "", "danger", 1)
	f.open("restyled, unchanged", "zh", "", "danger", 0)

	gone := f.msg("10", inboxRecallText)
	gone.Updated, gone.View = true, &extproto.MessageView{Kind: "recalled"}
	f.says(gone)
	f.open("recalled", "zh", "", inboxRecallText, 0)
	f.stored("recalled", "10", inboxRecallText)
	f.listed("recalled", inboxRecallText)
	// A late copy from before the recall changes nothing.
	f.says(f.edited("10", "edit two"))
	f.open("late copy", "zh", "", inboxRecallText, 0)
	f.stored("late copy", "10", inboxRecallText)
}

func TestInboxSecondReadAcrossLanguages(t *testing.T) {
	f := newSecondReadHub(t, true)
	f.file("10", "before", f.now)
	say := func(source, en string) {
		f.answers(func(lang string) ([]extproto.Message, error) {
			if lang == "en" {
				return []extproto.Message{f.edited("10", en)}, nil
			}
			return []extproto.Message{f.edited("10", source)}, nil
		})
	}
	say("甲", "A")
	f.open("zh", "zh", "", "甲", 1)
	f.open("zh again", "zh", "", "甲", 0)
	// The words differ by language, so whether the source changed is unknown.
	f.open("switched to en", "en", "", `"A"`, 1)
	f.stored("switched to en", "10", "甲")
	f.open("back to zh", "zh", "", "甲", 0)
	say("乙", "B")
	f.open("edited, opened in en", "en", "", `"B"`, 1)
	f.stored("edited, opened in en", "10", "乙")
	f.open("then in zh", "zh", "", "乙", 0)
	say("same", "same")
	f.open("one text for both", "en", "", "same", 1)
	f.open("one text for both, unchanged", "en", "", "same", 0)
}

func TestInboxSecondReadRepeatsUntilTheEditIsStored(t *testing.T) {
	f := newSecondReadHub(t, true)
	f.file("10", "before", f.now)
	source := func() ([]extproto.Message, error) { return nil, errors.New("timed out") }
	f.answers(func(lang string) ([]extproto.Message, error) {
		if lang == "" {
			return source()
		}
		return []extproto.Message{f.edited("10", "after")}, nil
	})
	f.open("source read failed", "zh", "", "after", 1)
	f.stored("source read failed", "10", "before")
	source = func() ([]extproto.Message, error) { return []extproto.Message{f.edited("10", "in between")}, nil }
	f.open("source read was old", "zh", "", "after", 1)
	source = func() ([]extproto.Message, error) { return []extproto.Message{f.edited("10", "after")}, nil }
	f.open("source caught up", "zh", "", "after", 1)
	f.stored("source caught up", "10", "after")
	f.open("settled", "zh", "", "after", 0)
}

func TestInboxSecondReadForLinkTitleInList(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := newSecondReadHub(t, on)
		f.file("10", "https://x.test/doc", f.now)
		f.h.store.update(f.conv.ID, func(c *InboxConv) { c.Preview = "[Doc]" })
		link := f.msg("10", "https://x.test/doc")
		link.Preview, link.PreviewFallback = "[Plan]", "[Doc]"
		f.says(link)
		f.open("title arrived", "zh", "", "x.test", 1)
		f.listed("title arrived", "[Plan]")
		f.open("title listed", "zh", "", "x.test", 0)

		// A newer message moves the list on, once.
		next := f.msg("11", "newer")
		next.At = f.now.Add(time.Second).Format(time.RFC3339)
		f.says(link, next)
		f.open("newer message", "zh", "", "newer", 1)
		f.listed("newer message", "newer")
		f.open("list caught up", "zh", "", "newer", 0)
	}
}

func TestInboxSecondReadForMessageSentFromDuomu(t *testing.T) {
	f := newSecondReadHub(t, false)
	if err := f.h.store.putOut(&OutboxItem{Ref: "r1", Conv: f.conv.ID, At: f.now, State: "sent", MessageID: "90"}); err != nil {
		t.Fatal(err)
	}
	f.h.store.addMsg(InboxMsg{ID: "out:r1", Ref: "r1", Conv: f.conv.ID, At: f.now, Mine: true, Text: "sent"})
	f.says(f.edited("90", "sent, then edited"))
	f.open("edited in the app", "zh", "", "sent, then edited", 1)
	f.stored("edited in the app", "out:r1", "sent, then edited")
	f.open("unchanged", "zh", "", "sent, then edited", 0)
}

// The hub notes when it sent a message, the chat app when it got it.
func TestInboxSecondReadSkipsTheLaterTimeOfASentMessage(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := newSecondReadHub(t, on)
		sentAt := f.now.Add(time.Second)
		if err := f.h.store.putOut(&OutboxItem{Ref: "r1", Conv: f.conv.ID, At: sentAt, State: "sent", MessageID: "90"}); err != nil {
			t.Fatal(err)
		}
		f.h.store.addMsg(InboxMsg{ID: "out:r1", Ref: "r1", Conv: f.conv.ID, At: sentAt, Mine: true, Text: "sent"})
		f.h.store.update(f.conv.ID, func(c *InboxConv) { c.LastAt, c.Preview = sentAt, "sent" })
		sent := f.msg("90", "sent")
		sent.At = sentAt.Add(661 * time.Millisecond).Format(time.RFC3339Nano)
		f.says(sent)
		f.open("sent last", "zh", "", "sent", 0)

		next := f.msg("91", "typed in the app")
		next.At = sentAt.Add(2 * time.Second).Format(time.RFC3339Nano)
		f.says(sent, next)
		f.open("newer message", "zh", "", "typed in the app", 1)
		f.listed("newer message", "typed in the app")
		f.open("list caught up", "zh", "", "typed in the app", 0)
	}
}

func TestInboxPageDoesNotWaitForTheSecondRead(t *testing.T) {
	f := newSecondReadHub(t, true)
	f.file("10", "before", f.now)
	started, release := make(chan struct{}, 2), make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	f.answers(func(lang string) ([]extproto.Message, error) {
		if lang == "" {
			f.mu.Unlock() // the page's own reads go on meanwhile
			started <- struct{}{}
			<-release
			f.mu.Lock()
		}
		return []extproto.Message{f.edited("10", "after")}, nil
	})
	page := func(step string) {
		t.Helper()
		ctx, leave := context.WithCancel(t.Context())
		rec, done := httptest.NewRecorder(), make(chan struct{})
		go func() {
			defer close(done)
			f.sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?lang=zh&id="+url.QueryEscape(f.conv.ID), nil).WithContext(ctx))
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the page waits for the second read", step)
		}
		leave() // its request is over, the second read is not
		if !strings.Contains(rec.Body.String(), "after") || strings.Contains(rec.Body.String(), "before") {
			t.Errorf("%s: the page shows %s", step, rec.Body.String())
		}
	}
	page("first")
	<-started
	f.stored("under way", "10", "before")
	page("again")
	free()
	sourceReadsEnd(t, f.h)
	f.stored("released", "10", "after")
	if f.source != 1 {
		t.Errorf("%d second reads at once, want 1", f.source)
	}
	f.open("settled", "zh", "", "after", 0)
}
