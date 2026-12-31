package duomu

import (
	"net/http"
	"strings"
	"testing"
)

func TestOwnerConfirmNormalizesLarkChatArgs(t *testing.T) {
	const (
		chat   = "7000000000000000001"
		target = "7000000000000000002"
	)
	f := newOwnerConfirmFixture(t)
	w := assistantFor(f.says(true, "/ai 转发到另一个会话"))
	for _, prefix := range []string{"larkx:", ""} {
		rec := f.asksFirst(w, "forward_message", map[string]any{
			"chat": prefix + chat, "target": prefix + target, "message_id": "123",
		})
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "等本人确认") {
			t.Fatalf("register action = %d %s", rec.Code, rec.Body)
		}
		kept := f.pending()
		if len(kept) != 1 || kept[0].Args["chat"] != chat || kept[0].Args["target"] != target {
			t.Fatalf("want one confirmation with native chat IDs %s and %s, got %+v", chat, target, kept)
		}
	}
	if len(f.sent) != 0 {
		t.Fatalf("ran %d actions before approval", len(f.sent))
	}
}

func TestOwnerConfirmRejectsInvalidLarkChatArgs(t *testing.T) {
	const chat = "7000000000000000001"
	cases := []struct {
		field, value string
	}{
		{"chat", "unknown-chat"},
		{"chat", "other:" + chat},
		{"chat", "larkx:larkx:" + chat},
		{"chat", "larkx:" + chat + "#123"},
		{"chat", "larkx:"},
		{"chat", "0"},
		{"target", "larkx:" + chat + "/123"},
	}
	for _, tc := range cases {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			w := assistantFor(f.says(true, "/ai 转发到另一个会话"))
			args := map[string]any{"chat": chat, "target": "7000000000000000002", "message_id": "123"}
			args[tc.field] = tc.value
			rec := f.do(w, "forward_message", args)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.field+" 会话 ID 无效") {
				t.Errorf("register action = %d %s, want invalid %s error", rec.Code, rec.Body, tc.field)
			}
			if len(f.sent) != 0 {
				t.Errorf("ran %d actions for an invalid ID", len(f.sent))
			}
			if kept := f.pending(); len(kept) != 0 {
				t.Errorf("registered %d actions with invalid chat arguments", len(kept))
			}
		})
	}
}

func TestOwnerConfirmPrefixedOrigin(t *testing.T) {
	const chat = "7000000000000000001"
	f := newOwnerConfirmFixture(t)
	scope := &extCallerScope{Tier: callerTierOwner, OwnerRequest: "request", OwnerThread: extThreadPrefix + convID(larkxID, chat), OwnerTurn: true}
	_, err := f.h.doAction(t.Context(), larkxID, "send_message", map[string]any{"chat": "larkx:" + chat, "text": "sample"}, false, scope, nil)
	if err != nil || len(f.sent) != 1 || f.sent[0].Args["chat"] != chat {
		t.Fatalf("send to origin: %v, sent %d", err, len(f.sent))
	}
}
