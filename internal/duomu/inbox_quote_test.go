package duomu

import (
	"net/http"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkMissingQuoteInRequest(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	for _, quoted := range []string{"parent", ""} {
		next := f.receives(true, "/ai 简述", func(in *incomingMsg) { in.LarkMessage.QuotedID = quoted })
		if next == nil || strings.Contains(next.Text, "这条带引用，但内容没读到") != (quoted != "") {
			t.Fatalf("quote %q: %+v", quoted, next)
		}
	}
}

func TestLarkQuoteSelectsOneAnswerOnce(t *testing.T) {
	for _, tc := range []struct{ name, id, preview, want string }{
		{"id only", "sent_2", "", "B"},
		{"preview id", "", "sent_1", "A"},
		{"unknown", "", "other", ""},
		{"unmatched id", "other", "sent_1", ""},
		{"ambiguous", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			requests := []*Trigger{f.says(true, "/ai A"), f.says(true, "/ai B")}
			for i, r := range requests {
				f.asksFirst(assistantFor(r), "send_message", map[string]any{"chat": "elsewhere", "text": []string{"A", "B"}[i]})
			}
			for _, r := range requests {
				f.answer(r)
			}
			next := f.receives(true, "/ai 确认", func(in *incomingMsg) {
				in.LarkMessage.QuotedID = tc.id
				if tc.preview != "" {
					in.LarkMessage.ReplyQuote = &extproto.LarkReplyQuote{MessageID: tc.preview}
				}
			})
			if tc.want == "" {
				if len(next.OwnerApproved) != 0 {
					t.Fatal("approved without a match")
				}
				return
			}
			if len(next.OwnerApproved) != 1 || next.OwnerApproved[0].Args["text"] != tc.want {
				t.Fatal("wrong approval")
			}
			for i := range 2 {
				rec := f.do(assistantFor(next), "send_message", map[string]any{confirmArg: next.OwnerApproved[0].ID})
				if (rec.Code == http.StatusOK) != (i == 0) || len(f.sent) != 1 {
					t.Fatalf("attempt %d: %d, sent %d", i, rec.Code, len(f.sent))
				}
			}
		})
	}
}
