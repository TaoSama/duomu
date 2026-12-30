package duomu

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A draft with markup and no footer reads back as if you had typed it, maybe
// before its receipt: it must not run the /ai it may hold. What you type does.
func TestDraftEchoDoesNotTriggerAI(t *testing.T) {
	const draft, shown = "/ai **请核对预算**", "/ai 请核对预算"
	no, yes := false, true
	for _, tc := range []struct {
		name              string
		announced, answer bool
	}{
		{"receipt after the echo", false, true},
		{"announced, receipt after the echo", true, true},
		{"announced, receipt lost", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			submitted, answer := make(chan extproto.Send, 2), make(chan struct{})
			sp, h, _, _, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != extproto.MChannelSend {
					return struct{}{}, nil
				}
				var send extproto.Send
				if err := json.Unmarshal(raw, &send); err != nil {
					return nil, err
				}
				submitted <- send
				<-answer
				if !tc.answer {
					return nil, extproto.Errorf(extproto.ErrTimeout, "no answer")
				}
				return extproto.SendResult{MessageID: "900"}, nil
			})
			h.mu.Lock()
			h.cat[larkxID].Contributes.Channel.NoFooter = true
			h.mu.Unlock()
			conv := convID(larkxID, "group")
			seedContextConv(t, h, InboxConv{ID: conv, Ext: larkxID, Chat: "group", Kind: chatGroup, On: true})
			x := &draftEnv{t: t, sp: sp, h: h, conv: conv}
			id := x.draft("#/inbox/larkx/group", draft)
			press := func() *httptest.ResponseRecorder {
				return x.reply(map[string]any{"id": conv, "text": draft, "reminder_entry_id": id, "draft_direct": true})
			}
			receive := func(msg string) {
				receiveOutboxEcho(t, h, extproto.Message{ChatID: "group", ChatKind: chatGroup, ID: msg, Owner: &yes, Thread: "root_1",
					Text: shown, At: time.Now().Format(time.RFC3339), OtherMention: &no, HumanSender: &yes})
			}
			done := make(chan struct{})
			go func() { defer close(done); press() }()
			var send extproto.Send
			select {
			case send = <-submitted:
			case <-time.After(5 * time.Second):
				t.Fatal("never sent")
			}
			if send.Text != draft || send.Footer != "" {
				t.Fatalf("sent %+v", send)
			}
			if tc.announced {
				h.recordActionSendingRendered(larkxID, send.Ref, "group", shown)
			}
			receive("900")
			close(answer)
			<-done
			if again := press(); again.Code != 409 || len(submitted) != 0 {
				t.Fatalf("pressed again: %d %s, sent %d more", again.Code, again.Body, len(submitted))
			}
			state, want := draftUncertain, []string{}
			if tc.answer { // with its receipt known, the same words from you are yours
				receive("901")
				state, want = draftSent, []string{"901"}
			}
			time.Sleep(100 * time.Millisecond)
			if got, _ := x.state(id); got != state {
				t.Fatalf("state %q, want %q", got, state)
			}
			sp.mu.Lock()
			defer sp.mu.Unlock()
			refs := []string{}
			for _, tr := range sp.st.Triggers {
				refs = append(refs, tr.Ref)
			}
			if !slices.Equal(refs, want) {
				t.Fatalf("triggered %v, want %v", refs, want)
			}
		})
	}
}
