package duomu

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A reply or draft leaves through the outbox (channel.send), not an action. Its
// echo may still come before the receipt, and reads back rendered.
func TestOutboxEchoBeforeReceipt(t *testing.T) {
	no, yes := false, true
	for _, tc := range []struct{ name, text, footer, echo string }{
		{"plain, no footer", "/ai 请核对预算", "", "/ai 请核对预算"},
		{"plain, built-in footer", "/ai 请核对预算", "🤖 AI 代答 · Codex", "/ai 请核对预算\n> 🤖 AI 代答 · Codex"},
		{"plain, custom footer", "/ai 请核对预算", "Codex 为你代答", "/ai 请核对预算\n> Codex 为你代答"},
		{"markup, no footer", "/ai **请核对预算**", "", "/ai 请核对预算"},
		{"markup, built-in footer", "/ai **请核对预算**", "🤖 AI 代答 · Codex", "/ai 请核对预算\n> 🤖 AI 代答 · Codex"},
		{"markup, custom footer", "/ai **请核对预算**", "Codex 为你代答", "/ai 请核对预算\n> Codex 为你代答"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			submitted, answer := make(chan struct{}), make(chan struct{})
			sp, h, _, _, _ := newContextAPITestEnv(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method != extproto.MChannelSend {
					return struct{}{}, nil
				}
				close(submitted)
				<-answer
				return extproto.SendResult{MessageID: "900"}, nil
			})
			if tc.footer == "Codex 为你代答" {
				sp.mu.Lock()
				sp.st.Settings.ExtFooter = "{agent} 为你代答"
				sp.mu.Unlock()
			}
			receive := func(id string) {
				receiveOutboxEcho(t, h, extproto.Message{
					ChatID: "group", ChatKind: chatGroup, ID: id, Owner: &yes, Thread: "root_1", Text: tc.echo,
					At: time.Now().Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
				})
			}
			full := tc.text
			if tc.footer != "" {
				full += "\n\n" + tc.footer
			}
			conv := convID(larkxID, "group")
			h.store.mu.Lock()
			c := &InboxConv{ID: conv, Ext: larkxID, Chat: "group", Kind: chatGroup, On: true}
			h.store.convs[conv] = c
			h.store.putConvLocked(c)
			h.store.mu.Unlock()
			o := &OutboxItem{Ref: "o1", Conv: conv, Kind: extproto.KindPush, Text: full, Footer: tc.footer, State: outPending, At: time.Now(), ManualHuman: true}
			if err := h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); h.trySend(h.run(larkxID), o) }()
			select {
			case <-submitted:
			case <-time.After(5 * time.Second):
				t.Fatalf("never sent: %+v", h.store.out("o1"))
			}
			receive("900")
			close(answer)
			<-done
			receive("901") // the person types the same words
			time.Sleep(100 * time.Millisecond)
			sp.mu.Lock()
			defer sp.mu.Unlock()
			refs := []string{}
			for _, tr := range sp.st.Triggers {
				refs = append(refs, tr.Ref)
			}
			if !slices.Equal(refs, []string{"901"}) {
				t.Fatalf("triggered %v, want [901]", refs)
			}
		})
	}
}

func receiveOutboxEcho(t *testing.T, h *extHost, m extproto.Message) {
	t.Helper()
	if err := h.received(context.Background(), h.run(larkxID), m); err != nil {
		t.Fatal(err)
	}
}

// The connection breaks after the message went out: the ref stays pending, and
// the echo is known by the text announced for it.
func TestOutboxEchoAfterLostReceipt(t *testing.T) {
	no, yes := false, true
	submitted, answer := make(chan struct{}), make(chan struct{})
	sp, h, _, _, _ := newContextAPITestEnv(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MChannelSend {
			return struct{}{}, nil
		}
		close(submitted)
		<-answer
		return nil, extproto.Errorf(extproto.ErrTimeout, "no answer")
	})
	conv := convID(larkxID, "group")
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "group", Kind: chatGroup, On: true}
	h.store.putConvLocked(h.store.convs[conv])
	h.store.mu.Unlock()
	o := &OutboxItem{Ref: "o1", Conv: conv, Kind: extproto.KindPush, Text: "/ai **请核对预算**", State: outPending, At: time.Now(), ManualHuman: true}
	if err := h.store.putOut(o); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); h.trySend(h.run(larkxID), o) }()
	<-submitted
	h.recordActionSendingRendered(larkxID, "o1", "group", "/ai 请核对预算")
	receiveOutboxEcho(t, h, extproto.Message{
		ChatID: "group", ChatKind: chatGroup, ID: "900", Owner: &yes, Thread: "root_1", Text: "/ai 请核对预算",
		At: time.Now().Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
	})
	close(answer)
	<-done
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Triggers) != 0 {
		t.Fatalf("the echo triggered %q", sp.st.Triggers[0].Ref)
	}
}
