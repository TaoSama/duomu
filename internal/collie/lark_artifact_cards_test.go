package collie

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestChatLarkCardsUseTheExtensionsLinkPreview(t *testing.T) {
	_, h, call := newLarkArtifactReadAPI(t)
	const doc, sheet = "https://team.feishu.cn/docx/Doc1?from=chat", "https://team.feishu.cn/sheets/Sht1"
	asked := make(chan []string, 4)
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); connectorConn.Close() })
	local := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	remote := extproto.NewPeer(connectorConn, connectorConn, "larkx", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.LarkLinkCardsRequest
		if method != extproto.MLarkLinkCards || json.Unmarshal(raw, &req) != nil || req.Contribution.Contribution != larkxID {
			t.Errorf("unexpected connector call %s %s", method, raw)
		}
		asked <- req.URLs
		return map[string]any{"cards": []map[string]any{
			{"kind": "link-card", "url": doc, "text": "升级指南", "tone": "docx", "name": "飞书文档",
				"meta": "示例用户", "updated_at": "2026-12-14T08:00:00Z", "resolved": true},
			{"kind": "link-card", "url": "https://team.feishu.cn/docx/NotAsked", "text": "多出来的"},
		}}, nil
	}, nil)
	go local.Serve(t.Context())
	go remote.Serve(t.Context())
	manifest := fakeManifest(larkxID, "receive")
	run := &extRun{h: h, man: manifest, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat[larkxID], h.runs = manifest, map[string]*extRun{larkxID: run}
	h.mu.Unlock()

	body := map[string]any{"urls": []string{doc, doc, "https://example.com/docx/x", "http://team.feishu.cn/docx/a", sheet}}
	if rec := call("POST", "/api/super/lark-artifact/cards", body); rec.Code != 503 {
		t.Fatalf("an extension without link cards = %d %s", rec.Code, rec.Body)
	}
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkLinkCards)
	rec := call("POST", "/api/super/lark-artifact/cards", body)
	var got struct {
		Cards []larkLinkCard `json:"cards"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Cards) != 1 {
		t.Fatalf("cards = %d %s", rec.Code, rec.Body)
	}
	if c := got.Cards[0]; c.URL != doc || c.Text != "升级指南" || c.Name != "飞书文档" || c.Meta != "示例用户" || !c.Resolved {
		t.Fatalf("card = %+v", c)
	}
	if urls := <-asked; strings.Join(urls, " ") != doc+" "+sheet {
		t.Fatalf("asked the extension for %q", urls)
	}

	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID}
	h.mu.Unlock()
	if rec := call("POST", "/api/super/lark-artifact/cards", body); rec.Code != 404 {
		t.Fatalf("cards with Feishu off = %d %s", rec.Code, rec.Body)
	}
}
