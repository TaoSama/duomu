package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// firstRead is a Feishu chat with an edited message and one newer than the list
// shows: what makes the hub read it again in the source locale.
type firstRead struct {
	t      *testing.T
	s      *Server
	h      *extHost
	conv   InboxConv
	at     time.Time
	source chan error   // each source read waits here for how it ends
	reads  atomic.Int32 // source reads begun
	other  atomic.Int32 // requests that are not reads of the recent window
}

func newFirstRead(t *testing.T, on bool) *firstRead {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	f := &firstRead{t: t, s: sp.s, h: h, at: time.Now().Add(-4*time.Minute).Truncate(time.Second), source: make(chan error)}
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); extConn.Close() })
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			f.other.Add(1)
			return nil, errors.New("unexpected " + method)
		}
		var req extproto.InboxRecentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		edited, newest := "页面看到的修改", "页面看到的新消息"
		if req.Lang == "" {
			f.reads.Add(1)
			select {
			case err := <-f.source:
				if err != nil {
					return nil, err
				}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			edited, newest = "存档的修改", "存档的新消息"
		}
		last := int64(9)
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "8", ChatID: "123", At: f.at.Format(time.RFC3339), Text: edited, Updated: true},
				{ID: "9", ChatID: "123", At: f.at.Add(time.Minute).Format(time.RFC3339), Text: newest}},
			History: &extproto.InboxHistory{Read: &extproto.InboxReadBoundary{Account: "me", Stream: "m", Position: 7, Badge: 7,
				LastBadge: 9, LastPosition: &last, SampleSource: "s", SampledMS: 1}},
		}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}, status: extproto.Status{State: "ok", AccountID: "feishu:me"}}
	h.mu.Unlock()
	seed, _, err := h.fileIncoming(m, incomingMsg{Chat: "123", ID: "seed", At: f.at.Add(-time.Minute), Live: true})
	if err != nil {
		t.Fatal(err)
	}
	h.store.update(seed.ID, func(c *InboxConv) { c.On = on })
	if _, _, err := h.fileIncoming(m, incomingMsg{Chat: "123", ID: "8", Text: "原来的", At: f.at, Live: true}); err != nil {
		t.Fatal(err)
	}
	f.conv, _ = h.store.update(seed.ID, func(c *InboxConv) { c.Unread, c.AppUnread, c.readPushes = 2, 2, nil })
	return f
}

// open reads the chat as the page does. It must be answered while the source read still waits.
func (f *firstRead) open(lang string) {
	f.t.Helper()
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		f.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?lang="+lang+"&id="+url.QueryEscape(f.conv.ID), nil))
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		f.t.Fatal("the page waits for the read in the source locale")
	}
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "页面看到的修改") || !strings.Contains(body, "页面看到的新消息") {
		f.t.Fatalf("open: %d %s", rec.Code, body)
	}
}

func (f *firstRead) begun(n int32) {
	f.t.Helper()
	waitFor(f.t, "the source read to begin", func() bool { return f.reads.Load() == n })
}

// waitSourceReads waits for the reads in the source locale behind the answers.
func waitSourceReads(t *testing.T, h *extHost) {
	t.Helper()
	waitFor(t, "the source reads to end", func() bool {
		idle := true
		h.sourceReads.Range(func(any, any) bool { idle = false; return false })
		return idle
	})
}

func (f *firstRead) now() InboxConv { c, _ := f.h.store.conv(f.conv.ID); return c }

func (f *firstRead) stored() (texts []string) {
	for _, m := range f.h.store.msgs(f.conv.ID, time.Time{}) {
		texts = append(texts, m.Text)
	}
	return texts
}

func TestInboxOpenAnswersBeforeSourceRead(t *testing.T) {
	f := newFirstRead(t, true)
	f.open("zh")
	f.begun(1)
	opened, storedBefore := f.now(), f.stored()
	if opened.Preview != f.conv.Preview || !opened.LastAt.Equal(f.conv.LastAt) {
		t.Fatalf("the list took the page's language: %+v", opened)
	}
	// Opened again and in another language meanwhile: the one under way does for all.
	for _, lang := range []string{"zh", "en", "zh"} {
		f.open(lang)
	}
	f.source <- nil
	waitSourceReads(f.t, f.h)
	if n := f.reads.Load(); n != 1 {
		t.Fatalf("%d source reads for one chat at a time", n)
	}
	got := f.now()
	if !strings.Contains(got.Preview, "存档的新消息") || !got.LastAt.Equal(f.at.Add(time.Minute)) {
		t.Fatalf("the list did not catch up: %+v", got)
	}
	if after := f.stored(); reflect.DeepEqual(after, storedBefore) || !strings.Contains(strings.Join(after, "\n"), "存档的修改") {
		t.Fatalf("the edit was not saved: %q → %q", storedBefore, after)
	}
	// The list line is all that read may change about the chat, and it asks for nothing else.
	got.LastAt, got.Preview, got.LatestTopic = opened.LastAt, opened.Preview, opened.LatestTopic
	if !reflect.DeepEqual(got, opened) || got.Unread != 2 || f.other.Load() != 0 {
		t.Fatalf("read state changed behind the answer (%d other requests):\n%+v\n%+v", f.other.Load(), opened, got)
	}
}

func TestInboxSourceReadFailureIsLoggedAndTriedAgain(t *testing.T) {
	var logs syncBuffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	f := newFirstRead(t, true)
	f.open("zh")
	f.begun(1)
	opened, before := f.now(), f.stored()
	f.source <- &extproto.Error{Code: "timeout", Message: "引用了会话正文"}
	waitSourceReads(f.t, f.h)
	if out := logs.String(); !strings.Contains(out, "ext larkx: sync source inbox history failed: timeout") || strings.Contains(out, "引用了会话正文") {
		t.Fatalf("log: %s", out)
	}
	if after := f.now(); !reflect.DeepEqual(after, opened) || !reflect.DeepEqual(f.stored(), before) {
		t.Fatalf("a failed read changed the chat:\n%+v\n%+v", opened, after)
	}
	f.open("zh")
	f.begun(2)
	f.source <- nil
	waitSourceReads(f.t, f.h)
	if got := f.now(); !strings.Contains(got.Preview, "存档的新消息") {
		t.Fatalf("the next opening did not bring the list up to date: %+v", got)
	}
}

func TestInboxSourceReadKeepsWhatCameMeanwhile(t *testing.T) {
	f := newFirstRead(t, true)
	f.open("zh")
	f.begun(1)
	if _, _, err := f.h.fileIncoming(f.h.manifest(larkxID), incomingMsg{Chat: "123", ID: "10", Text: "刚到的", At: f.at.Add(2 * time.Minute), Live: true}); err != nil {
		t.Fatal(err)
	}
	pushed := f.now()
	f.source <- nil
	waitSourceReads(f.t, f.h)
	if got := f.now(); !strings.Contains(got.Preview, "刚到的") || !reflect.DeepEqual(got, pushed) {
		t.Fatalf("an older window replaced a newer message:\n%+v\n%+v", pushed, got)
	}
}

// Nothing of a chat Duomu does not handle may be stored, also when it is switched off during the read.
func (f *firstRead) push(id string, position int64, atMe bool) InboxConv {
	c, _ := f.pushed(id, position, atMe)
	return c
}

func (f *firstRead) pushed(id string, position int64, atMe bool) (InboxConv, *Trigger) {
	f.t.Helper()
	in := incomingMsg{Chat: "123", ID: id, Text: "/ai 刚推来的", AtMe: atMe, Sender: "21", SenderName: "甲", At: f.at.Add(time.Duration(position-8) * time.Minute), Live: true}
	in.LarkMessage.InboxPosition = &extproto.InboxPosition{Stream: "m", Position: position, Badge: position, Badged: true}
	_, trigger, err := f.h.fileIncoming(f.h.manifest(larkxID), in)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.now(), trigger
}

// The answer has counted message 9 when the live push brings it, behind the answer or later.
func TestInboxPushAlreadyCountedByTheAnswer(t *testing.T) {
	for _, during := range []bool{true, false} {
		f := newFirstRead(t, true)
		f.open("zh")
		f.begun(1)
		if got := f.now(); got.Unread != 2 || got.AppUnread != 2 {
			t.Fatalf("opened: %d unread", got.Unread)
		}
		if !during {
			f.source <- nil
			waitSourceReads(t, f.h)
		}
		if got := f.push("9", 9, true); got.Unread != 2 || got.AppUnread != 2 || !got.AtMe {
			t.Fatalf("during %v: %d unread (%d), at me %v; want 2, at me", during, got.Unread, got.AppUnread, got.AtMe)
		}
		if texts := strings.Join(f.stored(), "\n"); !strings.Contains(texts, "刚推来的") {
			t.Fatalf("the message was not stored: %q", texts)
		}
		if got := f.push("10", 10, false); got.Unread != 3 || got.AppUnread != 3 {
			t.Fatalf("a newer one: %d unread, want 3", got.Unread)
		}
		if during {
			f.source <- nil
			waitSourceReads(t, f.h)
		}
		if got := f.now(); got.Unread != 3 {
			t.Fatalf("after the source read: %d unread, want 3", got.Unread)
		}
	}
	// One already read stays read, and does not wait for an answer again.
	f := newFirstRead(t, true)
	f.open("zh")
	f.begun(1)
	f.h.store.update(f.conv.ID, func(c *InboxConv) { c.markRead() })
	if got := f.push("9", 9, true); got.Unread != 0 || got.AppUnread != 2 || got.AtMe {
		t.Fatalf("read: %d unread (%d), at me %v; want none", got.Unread, got.AppUnread, got.AtMe)
	}
	// Of another account, or one not known, nothing has been counted.
	run := f.h.run(larkxID)
	for i, account := range []string{"feishu:other", ""} {
		run.mu.Lock()
		run.status.AccountID = account
		run.mu.Unlock()
		if got := f.push([]string{"7", "6"}[i], 7, false); got.Unread != i+1 {
			t.Fatalf("account %q: %d unread, want %d", account, got.Unread, i+1)
		}
	}
	f.source <- nil
	waitSourceReads(t, f.h)

	// Only the count is left out: a request in the message is handled as ever.
	f = newFirstRead(t, true)
	f.h.store.update(f.conv.ID, func(c *InboxConv) { c.Anyone = true })
	f.open("zh")
	f.begun(1)
	if _, trigger := f.pushed("9", 9, false); trigger == nil || !strings.Contains(trigger.Text, "刚推来的") {
		t.Fatalf("the request was not handled: %+v", trigger)
	}
	f.source <- nil
	waitSourceReads(t, f.h)
}

// Opened twice: the later opening saw the recall, the earlier read brings the text from before it.
func TestInboxLateSourceReadDoesNotUndoARecall(t *testing.T) {
	f := newFirstRead(t, true)
	f.open("zh")
	f.begun(1)
	if err := f.h.store.recordObservedRecalls(t.Context(), f.conv.ID, []string{"9"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.source <- nil
	waitSourceReads(t, f.h)
	if got := f.now(); strings.Contains(got.Preview, "存档的新消息") || strings.Contains(strings.Join(f.stored(), "\n"), "存档的新消息") {
		t.Fatalf("the recalled text is back: %+v", got)
	}
}

func TestInboxSourceReadStoresNothingOfClosedChat(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := newFirstRead(t, on)
		f.open("zh")
		f.begun(1)
		if on {
			rec := httptest.NewRecorder()
			f.s.inboxSetConv(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/conv", strings.NewReader(`{"id":"`+f.conv.ID+`","on":false}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("switch off: %d %s", rec.Code, rec.Body)
			}
		}
		f.source <- nil
		waitSourceReads(f.t, f.h)
		if got := f.stored(); len(got) != 0 {
			t.Fatalf("handled when opened: %v; stored %q", on, got)
		}
	}
}
