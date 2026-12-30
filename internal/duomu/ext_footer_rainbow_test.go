package duomu

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A line break inside a value must not split a colored footer; the template's
// own lines, and every value while the color is off, go out as they are.
func TestRainbowFooterKeepsValuesOnOneLineInChannelSend(t *testing.T) {
	for _, tc := range []struct{ name, color, model, want string }{
		{"rainbow LF", "rainbow", "A\nB", "AI 代答 · A B\n第二行 · Codex"},
		{"rainbow CRLF", "rainbow", "A\r\nB", "AI 代答 · A B\n第二行 · Codex"},
		{"rainbow blank lines", "rainbow", "A \n\n B", "AI 代答 · A B\n第二行 · Codex"},
		{"rainbow line separator", "rainbow", "A\u2028B", "AI 代答 · A B\n第二行 · Codex"},
		{"rainbow spaces kept", "rainbow", "A  B", "AI 代答 · A  B\n第二行 · Codex"},
		{"default LF", "default", "A\nB", "AI 代答 · A\nB\n第二行 · Codex"},
		{"default CRLF", "default", "A\r\nB", "AI 代答 · A\r\nB\n第二行 · Codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sends := make(chan extproto.Send, 1)
			sp, h, _, _, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != extproto.MChannelSend {
					return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
				}
				var send extproto.Send
				if err := json.Unmarshal(raw, &send); err != nil {
					return nil, err
				}
				sends <- send
				return extproto.SendResult{MessageID: "954"}, nil
			})
			h.mu.Lock()
			set := h.sets[larkxID]
			set.Config = map[string]any{"footer_color": tc.color}
			h.sets[larkxID] = set
			h.mu.Unlock()
			sp.mu.Lock()
			sp.st.Settings.ExtFooter = "AI 代答 · {model}\n第二行 · {agent}"
			sp.mu.Unlock()
			c := InboxConv{ID: convID(larkxID, "139"), Ext: larkxID, Chat: "139", Name: "示例群", Kind: chatGroup, On: true, Anyone: true}
			putLarkActionConv(t, sp, h, c)
			if _, err := h.sendInboxReply(c, "正文", true, runInfo{Agent: "Codex", Model: tc.model}, nil, "", ""); err != nil {
				t.Fatal(err)
			}
			select {
			case send := <-sends:
				if send.Footer != tc.want || send.Text != "正文\n\n"+tc.want {
					t.Fatalf("footer = %q, text = %q, want footer %q", send.Footer, send.Text, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no channel.send")
			}
		})
	}
}
