package duomu

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func seedFixedWatchDeliveryHit(t *testing.T, sp *Super, ruleID, msgKey string) {
	t.Helper()
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	fresh, err := claimWatchHit(tx, ruleID, msgKey, watchActionSemantic, time.Now())
	if err != nil || !fresh {
		t.Fatalf("claim hit: fresh=%t err=%v", fresh, err)
	}
	ev := IngressEvent{Channel: "fake", ChatKind: watchScopeDM, Chat: "chat", Text: "question"}
	if err := updateWatchHitMetadataTx(tx, ruleID, msgKey, 12, "matched", ev, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestExtWatchFixedReplyAsyncDeliveryFailureUpdatesHit(t *testing.T) {
	for _, state := range []string{extproto.DeliveryFailed, extproto.DeliveryExpired} {
		t.Run(state, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			ruleID, msgKey := "w_async_"+state, "fake:chat:"+state
			seedFixedWatchDeliveryHit(t, sp, ruleID, msgKey)
			o := &OutboxItem{
				Ref: "async-" + state, Conv: "fake:chat", Kind: extproto.KindAnswer,
				Text: "fixed", State: extproto.DeliveryDeferred, At: time.Now(),
				WatchRuleID: ruleID, WatchMsgKey: msgKey, WatchReplyKind: watchReplyKindAuto,
			}
			if err := h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			r := &extRun{h: h, man: &ExtManifest{ID: "fake"}}
			if err := h.delivered(r, extproto.Delivery{Ref: o.Ref, State: state, Reason: "async terminal failure"}); err != nil {
				t.Fatal(err)
			}
			if got := h.store.out(o.Ref); got == nil || got.State != state {
				t.Fatalf("outbox state = %+v, want %s", got, state)
			}
			hits, err := sp.listWatchHits(ruleID, watchVerdictError, "all", 10)
			if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Summary, "async terminal failure") {
				t.Fatalf("async failure must update the hit ledger: hits=%+v err=%v", hits, err)
			}
		})
	}
}

func TestExtWatchFixedReplyAsyncDeliverySentUpdatesHit(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	ruleID, msgKey := "w_async_sent", "fake:chat:sent"
	seedFixedWatchDeliveryHit(t, sp, ruleID, msgKey)
	o := &OutboxItem{
		Ref: "async-sent", Conv: "fake:chat", Kind: extproto.KindAnswer,
		Text: "fixed", State: extproto.DeliveryDeferred, At: time.Now(),
		WatchRuleID: ruleID, WatchMsgKey: msgKey, WatchReplyKind: watchReplyKindAuto,
	}
	if err := h.store.putOut(o); err != nil {
		t.Fatal(err)
	}
	r := &extRun{h: h, man: &ExtManifest{ID: "fake"}}
	if err := h.delivered(r, extproto.Delivery{Ref: o.Ref, State: extproto.DeliverySent, MessageID: "remote-id"}); err != nil {
		t.Fatal(err)
	}
	hits, err := sp.listWatchHits(ruleID, watchVerdictHit, "all", 10)
	if err != nil || len(hits) != 1 || hits[0].ReplyKind != watchReplyKindAuto {
		t.Fatalf("accepted async delivery must record auto reply: hits=%+v err=%v", hits, err)
	}
}

func TestExtWatchFixedReplyDuplicateEarlyOutcomeKeepsCommittedHit(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	ruleID, msgKey := "w_duplicate", "fake:chat:duplicate"
	seedFixedWatchDeliveryHit(t, sp, ruleID, msgKey)

	sp.recordWatchSemanticOutcome(ruleID, msgKey, watchVerdictSkip, "access revoked on replay", 30, IngressEvent{
		Channel: "fake", ChatKind: watchScopeDM, Chat: "chat", Text: "question",
	}, time.Now())
	changed, err := sp.recordWatchReplySent(ruleID, msgKey, watchReplyKindAuto)
	if err != nil || !changed {
		t.Fatalf("original in-flight reply must still record success: changed=%t err=%v", changed, err)
	}
	hits, err := sp.listWatchHits(ruleID, watchVerdictHit, "all", 10)
	if err != nil || len(hits) != 1 || hits[0].ReplyKind != watchReplyKindAuto || hits[0].Summary != "matched" {
		t.Fatalf("duplicate early outcome rewrote the committed hit: hits=%+v err=%v", hits, err)
	}
}

func TestExtWatchFixedReplyLateRPCSuccessDoesNotOverwriteDeliveryFailure(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	r := &extRun{h: h, man: h.manifest("fakew"), proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
	client, server := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	r.peer = extproto.NewPeer(client, client, "h", nil, nil)
	remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MChannelSend {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var send extproto.Send
		if err := json.Unmarshal(raw, &send); err != nil {
			return nil, err
		}
		if err := h.delivered(r, extproto.Delivery{Ref: send.Ref, State: extproto.DeliveryFailed, Reason: "delivery failed before RPC return"}); err != nil {
			return nil, err
		}
		return extproto.SendResult{MessageID: "contradictory-success"}, nil
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())

	const conv = "fakew:chat"
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: "fakew", Chat: "chat"}
	h.store.mu.Unlock()
	ruleID, msgKey := "w_concurrent", "fakew:chat:concurrent"
	seedFixedWatchDeliveryHit(t, sp, ruleID, msgKey)
	o := &OutboxItem{
		Ref: "concurrent-result", Conv: conv, Kind: extproto.KindAnswer, Text: "fixed", State: outPending, At: time.Now(),
		WatchRuleID: ruleID, WatchMsgKey: msgKey, WatchReplyKind: watchReplyKindAuto,
	}
	if err := h.store.putOut(o); err != nil {
		t.Fatal(err)
	}
	if !h.trySend(r, o) {
		t.Fatal("terminal delivery result must not remain retryable")
	}
	if got := h.store.out(o.Ref); got == nil || got.State != extproto.DeliveryFailed {
		t.Fatalf("late RPC success overwrote the delivery failure: %+v", got)
	}
	hits, err := sp.listWatchHits(ruleID, watchVerdictError, "all", 10)
	if err != nil || len(hits) != 1 || hits[0].ReplyKind != "" {
		t.Fatalf("contradictory RPC success recorded an auto reply: hits=%+v err=%v", hits, err)
	}
}
