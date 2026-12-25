package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestContextTopicRecallVisibleWhileOtherRPCWaits(t *testing.T) {
	for _, fastRPC := range []string{extproto.MInboxRecent, extproto.MInboxLarkAction} {
		t.Run(fastRPC, func(t *testing.T) {
			_, h, _ := newExtTestHub(t)
			now := time.Now().Truncate(time.Second)
			conv := InboxConv{ID: convID(larkxID, "test-chat"), Ext: larkxID, Chat: "test-chat", Kind: chatGroup, TopicGroup: true}
			seedContextConv(t, h, conv)
			at := now.Add(-time.Minute)
			h.store.addMsg(InboxMsg{ID: "keep", Conv: conv.ID, At: at, Text: "keep this"})
			h.store.addMsg(InboxMsg{ID: "recalled", Conv: conv.ID, At: at, Text: "withdrawn body"})

			slowStarted := make(chan struct{})
			slowCtx, releaseSlow := context.WithCancel(t.Context())
			defer releaseSlow()
			stale := extproto.Message{ID: "recalled", ChatID: conv.Chat, At: at.Format(time.RFC3339), Text: "withdrawn body",
				LarkMessage: extproto.LarkMessage{ThreadID: "test-thread", RootID: "root"}}
			marked := stale
			marked.View = &extproto.MessageView{Kind: "recalled"}
			attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				msg := marked
				if method != fastRPC {
					close(slowStarted)
					<-slowCtx.Done()
					msg = stale
				}
				switch method {
				case extproto.MInboxRecent:
					return extproto.InboxRecentResult{Messages: []extproto.Message{msg}}, nil
				case extproto.MInboxLarkAction:
					return extproto.InboxLarkActionResult{Messages: []extproto.Message{msg}}, nil
				default:
					return nil, fmt.Errorf("unexpected RPC %s", method)
				}
			})

			resolver := h.contextResolver()
			type result struct {
				win ContextWindow
				err error
			}
			finished := make(chan result, 1)
			go func() {
				win, err := resolver.Resolve(t.Context(), ContextQuery{
					Conv: &conv, Now: now, Scope: ScopeTopic, IncludeTimeline: true,
					ThreadID: "test-thread", TopicID: "root", AllowLive: true, Timeout: 5 * time.Second,
				})
				finished <- result{win, err}
			}()
			select {
			case <-slowStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("slow RPC did not start")
			}

			// The local queries run while the sibling response is held. Require
			// a healthy local item so an empty or unavailable window cannot pass.
			deadline := time.Now().Add(2 * time.Second)
			for {
				win, err := resolver.Resolve(t.Context(), ContextQuery{Conv: &conv, Now: now, Timeout: time.Second})
				if err != nil {
					t.Fatal(err)
				}
				if len(win.Items) == 1 && win.Items[0].ID == "keep" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("concurrent local window did not filter the recall: %+v", win)
				}
				time.Sleep(10 * time.Millisecond)
			}
			select {
			case <-finished:
				t.Fatal("topic resolve completed while the sibling response was held")
			default:
			}
			releaseSlow()
			select {
			case got := <-finished:
				if got.err != nil || strings.Contains(formatContextWindowBlock(got.win, contextFormatOpts{}), "withdrawn body") {
					t.Fatalf("completed topic context = %+v, error %v", got.win, got.err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("topic resolve did not finish after releasing the sibling")
			}
		})
	}
}
