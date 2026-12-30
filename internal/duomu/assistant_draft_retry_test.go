package duomu

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// newDraftRetryEnv has the owner ask for a draft in g1, whose assistant can move
// to a backup channel.
func newDraftRetryEnv(t *testing.T) (*draftEnv, *Trigger, *Worker) {
	t.Helper()
	x := newDraftEnv(t)
	x.h.store.mu.Lock()
	x.h.store.convs[x.conv].On, x.h.store.convs[x.conv].Handler = true, handlerAgent
	x.h.store.mu.Unlock()
	thread := extThreadPrefix + x.conv
	request := x.sp.Ingest(larkSource, thread, "you", "/ai 拟一条进度说明给我看", "", "assistant", "ask")
	x.sp.mu.Lock()
	defer x.sp.mu.Unlock()
	request.LarkRequest, request.Action, request.WaitForConvWorker, request.Status = &larkRequest{Actor: larkOwner}, "respond", true, "delivered"
	x.sp.st.Settings.WorkerKind, x.sp.st.Settings.RouterKind = "claude", "claude"
	x.sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
	x.sp.st.Settings.RouterFailover.Enabled = true
	x.sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup1", Enabled: true, Kind: "codex", Alias: "codex-b1"}}
	w := &Worker{Name: "assistant", Kind: "claude", Thread: thread, Conv: x.conv, OwnerSession: true, ConvTrigger: request.ID, Status: "idle", CreatedAt: time.Now()}
	x.sp.st.Workers[w.Name] = w
	return x, request, w
}

func (x *draftEnv) queueFor(request *Trigger) string {
	x.t.Helper()
	return queueDraftFor(x.t, x.h, x.conv, "assistant", request).ID
}

// queueDraftFor has worker ask for a draft in the turn that answers request.
func queueDraftFor(t *testing.T, h *extHost, conv, worker string, request *Trigger) *inboxDraft {
	t.Helper()
	c := &draftContinuation{Target: worker, Thread: request.Thread, Request: &draftRequestAnchor{request.ID, request.Source}}
	d, err := h.queueActionDraft(conv, "Duomu", routerName, "起草", c, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// writes has the assistant write a draft for request and returns its card.
func (x *draftEnv) writes(request *Trigger, text string) string {
	x.t.Helper()
	d := x.queueFor(request)
	x.h.completeDraft(d, text, "")
	return x.cardOf(d)
}

// cardOf is the main chat message that carries draft d.
func (x *draftEnv) cardOf(d string) string {
	x.t.Helper()
	x.sp.mu.Lock()
	defer x.sp.mu.Unlock()
	for _, e := range x.sp.st.Entries {
		if e.InboxReminder != nil && e.InboxReminder.DraftID == d {
			return e.ID
		}
	}
	x.t.Fatalf("no card for draft %s", d)
	return ""
}

func (x *draftEnv) retryByHand(request *Trigger) {
	x.t.Helper()
	x.sp.mu.Lock()
	request.Status = "failed"
	delete(x.sp.st.Workers, "assistant")
	x.sp.mu.Unlock()
	rec := httptest.NewRecorder()
	x.sp.s.superConvRetryChannel(rec, httptest.NewRequest("POST", "/api/super/conv/retry-channel",
		strings.NewReader(fmt.Sprintf(`{"trigger_id":%q,"channel_id":"backup1"}`, request.ID))))
	if rec.Code != 202 {
		x.t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
}

func (x *draftEnv) staysSilent(request *Trigger) {
	x.t.Helper()
	if _, err := x.h.sendOutMessage(request.Thread, "重试后的回答", extproto.KindAnswer, runInfo{}, request.ID, nil, nil); err == nil {
		x.t.Error("the retry's words went to the group")
	}
	if err := x.h.sendLarkNoAnswer(request.Thread, request.ID); err == nil {
		x.t.Error("the group was told that nothing was answered")
	}
	if n := len(x.sentTexts()); n != 0 {
		x.t.Errorf("sent %d times", n)
	}
}

// A request whose draft is on its way or written is done: running out of quota
// afterwards does not run it again on another channel.
func TestDraftedRequestIsNotReplayedByItself(t *testing.T) {
	for _, tc := range []struct {
		name     string
		draft    func(*draftEnv, *Trigger)
		switched bool
	}{
		{"being written", func(x *draftEnv, r *Trigger) { x.queueFor(r) }, false},
		{"written", func(x *draftEnv, r *Trigger) { x.writes(r, "进度说明") }, false},
		{"written long ago", func(x *draftEnv, r *Trigger) {
			x.writes(r, "进度说明")
			if _, err := x.sp.db.Exec(`DELETE FROM inbox_drafts`); err != nil { // as pruned
				t.Fatal(err)
			}
		}, false},
		{"failed", func(x *draftEnv, r *Trigger) { x.h.completeDraft(x.queueFor(r), "", "起草失败") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, request, w := newDraftRetryEnv(t)
			tc.draft(x, request)
			proveConvTurn(x.sp, w, request)
			if got := x.sp.tryAutoFallbackConv(w, request, "API Error: 429 quota exceeded"); got != tc.switched {
				t.Errorf("switched %v, want %v", got, tc.switched)
			}
			x.staysSilent(request)
		})
	}
	t.Run("no draft", func(t *testing.T) {
		x, request, w := newDraftRetryEnv(t)
		proveConvTurn(x.sp, w, request)
		if !x.sp.tryAutoFallbackConv(w, request, "API Error: 429 quota exceeded") {
			t.Fatal("a request without a draft is no longer tried on another channel")
		}
	})
}

// Asked again by hand, it writes a new draft that takes the older one's place.
func TestDraftRetriedByHandReplacesTheOlderOne(t *testing.T) {
	x, request, _ := newDraftRetryEnv(t)
	older := x.writes(request, "进度说明")
	x.retryByHand(request)
	x.staysSilent(request)
	newer := x.writes(request, "进度说明")
	x.sp.flush()
	x.sp.mu.Lock()
	x.sp.st.Entries = nil // as after a restart
	x.sp.mu.Unlock()
	if state, _ := x.state(older); state != "replaced" || x.pending(older) {
		t.Errorf("the older card: state %q, waits %v", state, x.pending(older))
	}
	if !x.view(newer).Sendable {
		t.Error("the new draft has no button")
	}
	// Neither the button nor the inbox sends the older one, and editing does not bring it back.
	if rec := x.press(older, "进度说明"); rec.Code != 409 {
		t.Errorf("older, from the chat: %d %s", rec.Code, rec.Body)
	}
	if rec := x.reply(map[string]any{"id": x.conv, "text": "进度说明", "reminder_entry_id": older}); rec.Code != 409 {
		t.Errorf("older, from the inbox: %d %s", rec.Code, rec.Body)
	}
	if rec := x.edit(fmt.Sprintf(`{"id":%q,"draft":"改一下"}`, older)); rec.Code != 409 {
		t.Errorf("edit of the older one: %d %s", rec.Code, rec.Body)
	}
	if rec := x.press(newer, "进度说明"); rec.Code != 200 || len(x.sentTexts()) != 1 {
		t.Errorf("newer: %d %s, sent %q", rec.Code, rec.Body, x.sentTexts())
	}
}

// The older draft went out, or may have, before the new one was written.
func TestDraftRetriedAfterTheOlderOneWentOut(t *testing.T) {
	for state, fail := range map[string]string{"sent": "", "uncertain": extproto.ErrTimeout} {
		t.Run(state, func(t *testing.T) {
			x, request, _ := newDraftRetryEnv(t)
			older := x.writes(request, "进度说明")
			x.retryByHand(request)
			x.fail = fail
			x.press(older, "进度说明")
			x.fail = ""
			newer := x.writes(request, "进度说明")
			if got, _ := x.state(older); got != state {
				t.Fatalf("the older one is %q, want %q", got, state)
			}
			if v := x.view(newer); v.Sendable || v.Prior != state {
				t.Errorf("the new draft's view: %+v", v)
			}
			if rec := x.press(newer, "进度说明"); rec.Code != 409 || len(x.sentTexts()) != 1 {
				t.Errorf("newer: %d %s, sent %q", rec.Code, rec.Body, x.sentTexts())
			}
			// You may still send it yourself from the inbox.
			if rec := x.reply(map[string]any{"id": x.conv, "text": "进度说明", "reminder_entry_id": newer}); rec.Code != 200 {
				t.Errorf("newer, by hand: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// The older draft was still being written when the request was tried again, and
// is done after the new one: it stays behind it.
func TestDraftThatComesLateDoesNotReplaceTheNewerOne(t *testing.T) {
	x, request, _ := newDraftRetryEnv(t)
	late := x.queueFor(request)
	x.retryByHand(request)
	newer := x.writes(request, "新的说明")
	x.h.completeDraft(late, "旧的说明", "")
	older := x.cardOf(late)
	if state, _ := x.state(older); state != "replaced" || x.pending(older) {
		t.Errorf("the late card: state %q, waits %v", state, x.pending(older))
	}
	if state, _ := x.state(newer); state != "" || !x.pending(newer) || !x.view(newer).Sendable {
		t.Errorf("the newer card: state %q, waits %v", state, x.pending(newer))
	}
	if rec := x.press(older, "旧的说明"); rec.Code != 409 {
		t.Errorf("late: %d %s", rec.Code, rec.Body)
	}
	if rec := x.press(newer, "新的说明"); rec.Code != 200 || len(x.sentTexts()) != 1 || x.sentCount("新的说明") != 1 {
		t.Errorf("newer: %d %s, sent %q", rec.Code, rec.Body, x.sentTexts())
	}
}

// Both cards are pressed at once, over and over.
func TestDraftsOfOneRequestSendOnce(t *testing.T) {
	x, request, _ := newDraftRetryEnv(t)
	cards := []string{x.writes(request, "进度说明")}
	x.retryByHand(request)
	cards = append(cards, x.writes(request, "进度说明"))
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() { x.press(cards[i%2], "进度说明") })
	}
	wg.Wait()
	if n := len(x.sentTexts()); n != 1 {
		t.Fatalf("sent %d times", n)
	}
	// Another conversation's draft for the same request is its own.
	if _, _, err := x.h.fileIncoming(x.h.cat[larkxID], incomingMsg{Chat: "g2", ChatName: "另一个群", ChatKind: chatGroup, ID: "m2", Sender: "u1",
		SenderName: "同事甲", Text: "进度？", At: time.Now().Add(-time.Minute), Live: true}); err != nil {
		t.Fatal(err)
	}
	x.conv = convID(larkxID, "g2")
	if rec := x.press(x.writes(request, "给另一个群"), "给另一个群"); rec.Code != 200 {
		t.Fatalf("another conversation: %d %s", rec.Code, rec.Body)
	}
}
