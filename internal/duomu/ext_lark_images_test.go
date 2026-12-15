package duomu

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkxImageSendFromInboxAndReply(t *testing.T) {
	sp, h, dir := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capSendImages, capLarkInbox)
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	requests := make(chan extproto.Send, 4)
	host := extproto.NewPeer(left, left, "h", nil, nil)
	adapter := extproto.NewPeer(right, right, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MChannelSend:
			var send extproto.Send
			if err := json.Unmarshal(raw, &send); err != nil {
				return nil, err
			}
			requests <- send
			return extproto.SendResult{MessageID: "954"}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	}, nil)
	go host.Serve(t.Context())
	go adapter.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: host, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	const chat = "139"
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "92", At: time.Now(), Live: true,
		Text: "测试消息", SenderName: "示例"})
	if err != nil {
		t.Fatal(err)
	}
	if _, media, _ := h.convSendCaps(c); media != "images" {
		t.Fatalf("media = %q", media)
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 12, 8))); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "uploads"), 0o700); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(dir, "uploads", "test.png")
	otherPath := filepath.Join(dir, "uploads", "test.pdf")
	for path, content := range map[string][]byte{imagePath: picture.Bytes(), otherPath: []byte("%PDF-1.4\n")} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	postInbox := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"id": c.ID, "files": []inboxReplyFile{{Path: path, Name: filepath.Base(path), Mime: "application/octet-stream"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		sp.s.inboxReply(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(payload)))
		return rec
	}
	if rec := postInbox(otherPath); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errLarkOtherFiles.Error()) {
		t.Fatalf("non-image: %d %s", rec.Code, rec.Body)
	}
	if rec := postInbox(imagePath); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"sent"`) {
		t.Fatalf("inbox reply: %d %s", rec.Code, rec.Body)
	}
	received := func() extproto.Send {
		t.Helper()
		select {
		case send := <-requests:
			want := base64.StdEncoding.EncodeToString(picture.Bytes())
			if len(send.Files) != 0 || len(send.Images) != 1 || send.Images[0].Mime != "image/png" || send.Images[0].Data != want {
				t.Fatalf("unexpected attachment routing: %+v", send)
			}
			return send
		case <-time.After(5 * time.Second):
			t.Fatal("no channel.send")
			return extproto.Send{}
		}
	}
	if send := received(); send.Text != "" || send.Footer != "" {
		t.Fatalf("expected image only: %+v", send)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/reply", sp.s.superReply)
	mux.HandleFunc("POST /api/super/reply-files", sp.s.stageReplyFile)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	for name, content := range map[string]string{"addr": server.URL, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"附图供参考", ""} {
		if err := cliReply([]string{"--thread", c.thread(), "--file", imagePath, text}); err != nil {
			t.Fatal(err)
		}
		send := received()
		if send.Footer == "" || (text != "" && send.Text != text+"\n\n"+send.Footer) || (text == "" && send.Text != send.Footer) {
			t.Fatalf("cli reply with caption %q: %+v", text, send)
		}
	}
	if err := cliReply([]string{"--progress", "--thread", c.thread(), "--file", imagePath, ""}); err != nil {
		t.Fatal(err)
	}
	if send := received(); send.Text != "" || send.Footer != "" {
		t.Fatalf("image progress got a footer: %+v", send)
	}
	if err := cliReply([]string{"--thread", c.thread(), "--file", otherPath, "附件"}); err == nil || !strings.Contains(err.Error(), errLarkOtherFiles.Error()) {
		t.Fatalf("non-image cli error = %v", err)
	}
}

func TestLarkxImageSendWait(t *testing.T) {
	image := extproto.Send{Images: []extproto.Blob{{Mime: "image/png"}}}
	if wait := extSendWait(larkxID, image); wait != 11*time.Minute {
		t.Fatalf("larkx image wait = %s", wait)
	}
	if extSendWait(larkxID, extproto.Send{}) != extCallWait || extSendWait("wechat", image) != extCallWait {
		t.Fatal("image wait changed another send path")
	}
}

func TestLarkxFileSendWithSendFilesCapability(t *testing.T) {
	sp, h, dir := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities,
		capSend, capSendImages, capSendFiles, capLarkInbox)
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	requests := make(chan extproto.Send, 4)
	host := extproto.NewPeer(left, left, "h", nil, nil)
	adapter := extproto.NewPeer(right, right, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MChannelSend:
			var send extproto.Send
			if err := json.Unmarshal(raw, &send); err != nil {
				return nil, err
			}
			requests <- send
			return extproto.SendResult{MessageID: "817"}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	}, nil)
	go host.Serve(t.Context())
	go adapter.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: host, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	const chat = "246"
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "93", At: time.Now(), Live: true,
		Text: "测试消息", SenderName: "示例"})
	if err != nil {
		t.Fatal(err)
	}
	if _, media, _ := h.convSendCaps(c); media != "all" {
		t.Fatalf("media = %q, want all", media)
	}
	if err := os.Mkdir(filepath.Join(dir, "uploads"), 0o700); err != nil {
		t.Fatal(err)
	}
	pdf := []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n")
	pdfPath := filepath.Join(dir, "uploads", "brief.pdf")
	if err := os.WriteFile(pdfPath, pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	emptyPath := filepath.Join(dir, "uploads", "empty.zip")
	if err := os.WriteFile(emptyPath, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"id": c.ID, "files": []inboxReplyFile{{Path: pdfPath, Name: "brief.pdf", Mime: "application/octet-stream"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	sp.s.inboxReply(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"sent"`) {
		t.Fatalf("pdf inbox reply: %d %s", rec.Code, rec.Body)
	}
	select {
	case send := <-requests:
		want := base64.StdEncoding.EncodeToString(pdf)
		if len(send.Images) != 0 || len(send.Files) != 1 || send.Files[0].Name != "brief.pdf" ||
			send.Files[0].Mime != "application/pdf" || send.Files[0].Data != want {
			t.Fatalf("unexpected file routing: %+v", send)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no channel.send for the pdf")
	}
	bad, err := json.Marshal(map[string]any{
		"id": c.ID, "files": []inboxReplyFile{{Path: emptyPath, Name: "empty.zip", Mime: "application/zip"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	sp.s.inboxReply(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(bad)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "不能发送空文件") {
		t.Fatalf("empty file reply: %d %s", rec.Code, rec.Body)
	}
}

func TestLarkxFileSendWait(t *testing.T) {
	fileSend := extproto.Send{Files: []extproto.Blob{{Mime: "application/zip"}}}
	if wait := extSendWait(larkxID, fileSend); wait != 11*time.Minute {
		t.Fatalf("larkx file wait = %s, want 11m to cover the adapter upload budget", wait)
	}
	imageSend := extproto.Send{Images: []extproto.Blob{{Mime: "image/png"}}}
	if wait := extSendWait(larkxID, imageSend); wait != 11*time.Minute {
		t.Fatalf("larkx image wait = %s", wait)
	}
	mixed := extproto.Send{Images: []extproto.Blob{{Mime: "image/png"}}, Files: []extproto.Blob{{Mime: "application/zip"}}}
	if wait := extSendWait(larkxID, mixed); wait != 11*time.Minute {
		t.Fatalf("larkx mixed wait = %s", wait)
	}
	if extSendWait("wechat", fileSend) != extCallWait {
		t.Fatal("file wait changed another extension's path")
	}
}

// A whole batch stays inside one protocol frame: when the running base64
// total crosses extInlineBatchMost, the overflowing attachment becomes a hub
// download link rather than a frame the extension's scanner cannot read.
func TestLarkxBatchInlineBudgetConvertsOverflowToLinks(t *testing.T) {
	_, h, dir := newExtTestHub(t)
	h.s.token, h.s.publicURLs = "tok", []string{"https://hub.example"}
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities,
		capSend, capSendImages, capSendFiles, capLarkInbox)
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	requests := make(chan extproto.Send, 4)
	host := extproto.NewPeer(left, left, "h", nil, nil)
	adapter := extproto.NewPeer(right, right, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSend {
			var send extproto.Send
			if err := json.Unmarshal(raw, &send); err != nil {
				return nil, err
			}
			requests <- send
			return extproto.SendResult{MessageID: "909"}, nil
		}
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
	}, nil)
	go host.Serve(t.Context())
	go adapter.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: host, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	// Two attachments whose base64 together would exceed the 60 MiB batch budget.
	one := extInlineBatchMost/2 + (1 << 20)
	stage := func(n int) string {
		id := strings.Repeat("a", 31) + fmt.Sprint(n)
		p, ok := h.stagedPath(id)
		if !ok {
			t.Fatal("bad id")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, one), 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "247", ID: "94", At: time.Now(), Live: true,
		Text: "测试", SenderName: "示例"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.sendOutFiles(c.thread(), "结果", extproto.KindResult, runInfo{}, "", []sendFile{
		{Name: "first.bin", Mime: "application/octet-stream", ID: stage(1)},
		{Name: "second.bin", Mime: "application/octet-stream", ID: stage(2)},
	}); err != nil {
		t.Fatal(err)
	}
	var send extproto.Send
	select {
	case send = <-requests:
	case <-time.After(30 * time.Second): // large base64 blobs over net.Pipe under the race build
		t.Fatal("no channel.send")
	}
	// Only one attachment rides the frame; the other is delivered via send.Link.
	inline := len(send.Files) + len(send.Images)
	if inline != 1 || send.Link == "" {
		t.Fatalf("one inline blob and one link: inline=%d link=%q", inline, send.Link)
	}
	var total int
	for _, b := range send.Files {
		total += len(b.Data)
	}
	for _, b := range send.Images {
		total += len(b.Data)
	}
	if total > extInlineBatchMost {
		t.Fatalf("inline base64 %d exceeds batch budget %d", total, extInlineBatchMost)
	}
	_ = dir
}

// R2 P1-1: an attachment that overflows the per-frame budget on a plain
// answer (not a result) must still reach the chat. The hub download link is
// inlined into Send.Text; Send.Link stays reserved for result delivery.
func TestR2AnswerOverflowLinkMustBeDelivered(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	h.s.token, h.s.publicURLs = "tok", []string{"https://hub.example"}
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities,
		capSend, capSendImages, capSendFiles, capLarkInbox)
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	requests := make(chan extproto.Send, 4)
	host := extproto.NewPeer(left, left, "h", nil, nil)
	adapter := extproto.NewPeer(right, right, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSend {
			var send extproto.Send
			if err := json.Unmarshal(raw, &send); err != nil {
				return nil, err
			}
			requests <- send
			return extproto.SendResult{MessageID: "909"}, nil
		}
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
	}, nil)
	go host.Serve(t.Context())
	go adapter.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: host, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	one := extInlineBatchMost/2 + (1 << 20)
	stage := func(n int) string {
		id := strings.Repeat("b", 31) + fmt.Sprint(n)
		p, ok := h.stagedPath(id)
		if !ok {
			t.Fatal("bad id")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, one), 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "248", ID: "97", At: time.Now(), Live: true,
		Text: "测试", SenderName: "示例"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := h.sendOutFiles(c.thread(), "正文", extproto.KindAnswer,
		runInfo{Agent: "Claude Code", Model: "Opus 5.5"}, "", []sendFile{
			{Name: "first.bin", Mime: "application/octet-stream", ID: stage(1)},
			{Name: "second.bin", Mime: "application/octet-stream", ID: stage(2)},
		})
	if err != nil {
		t.Fatal(err)
	}
	var send extproto.Send
	select {
	case send = <-requests:
	case <-time.After(30 * time.Second): // large base64 blobs over net.Pipe under the race build
		t.Fatal("no channel.send")
	}
	if send.Kind != extproto.KindAnswer {
		t.Fatalf("kind = %q", send.Kind)
	}
	if send.Link != "" {
		t.Fatalf("answer kind delivers links in text, got Link=%q", send.Link)
	}
	if inline := len(send.Files) + len(send.Images); inline != 1 {
		t.Fatalf("one inline blob, got %d", inline)
	}
	footer := h.store.out(o.Ref).Footer
	if footer == "" || !strings.HasSuffix(send.Text, footer) {
		t.Fatalf("text must still end with the footer so the adapter can strip it: %q", send.Text)
	}
	if strings.Count(send.Text, footer) != 1 {
		t.Fatalf("footer rendered %d times in text: %q", strings.Count(send.Text, footer), send.Text)
	}
	linkAt, footerAt := strings.Index(send.Text, "文件太大，发下载链接"), strings.Index(send.Text, footer)
	if linkAt < 0 || linkAt >= footerAt ||
		!strings.Contains(send.Text, "second.bin") || !strings.Contains(send.Text, "https://hub.example/dl/") {
		t.Fatalf("overflow link missing or placed after the footer: %q", send.Text)
	}
	// The suffix lives on the wire copy only: the stored ref stays clean, so
	// a retried ref renders the download block once instead of stacking it.
	if stored := h.store.out(o.Ref); strings.Contains(stored.Text, "文件太大") {
		t.Fatalf("o.Text mutated by delivery: %q", stored.Text)
	}
}

// Feishu-specific media validation never binds another extension: the same
// non-image attachment gets a Feishu 400 on larkx but passes validation on a
// non-larkx manifest (failing later for the unrelated "extension not running").
func TestNonLarkxExtensionSkipsFeishuMediaValidation(t *testing.T) {
	sp, h, dir := newExtTestHub(t)
	if err := os.Mkdir(filepath.Join(dir, "uploads"), 0o700); err != nil {
		t.Fatal(err)
	}
	emptyPath := filepath.Join(dir, "uploads", "empty.zip")
	if err := os.WriteFile(emptyPath, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	reply := func(c InboxConv) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{
			"id":    c.ID,
			"text":  "看看",
			"files": []inboxReplyFile{{Path: emptyPath, Name: "empty.zip", Mime: "application/zip"}},
		})
		rec := httptest.NewRecorder()
		sp.s.inboxReply(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(payload)))
		return rec
	}

	// larkx keeps the Feishu validator: an empty file is rejected at validation.
	larkM := fakeManifest(larkxID, "receive")
	larkM.Contributes.Connector.Capabilities = append(larkM.Contributes.Connector.Capabilities,
		capSend, capSendImages, capSendFiles)
	// A non-larkx extension with the same "all" capability skips that validator.
	wxM := fakeManifest("wechat", "receive")
	wxM.Contributes.Connector.Capabilities = append(wxM.Contributes.Connector.Capabilities, capSend)
	h.mu.Lock()
	h.cat[larkxID] = larkM
	h.cat["wechat"] = wxM
	h.mu.Unlock()
	larkConv, _, err := h.fileIncoming(larkM, incomingMsg{Chat: "u9", ID: "95", At: time.Now(), Live: true,
		Text: "测试", SenderName: "示例"})
	if err != nil {
		t.Fatal(err)
	}
	larkRec := reply(larkConv)
	if larkRec.Code != http.StatusBadRequest || !strings.Contains(larkRec.Body.String(), "不能发送空文件") {
		t.Fatalf("larkx still applies Feishu validation: %d %s", larkRec.Code, larkRec.Body)
	}

	wxConv, _, err := h.fileIncoming(wxM, incomingMsg{Chat: "u10", ID: "96", At: time.Now(), Live: true,
		Text: "测试", SenderName: "示例"})
	if err != nil {
		t.Fatal(err)
	}
	if _, media, _ := h.convSendCaps(wxConv); media != "all" {
		t.Fatal("non-larkx media should be all")
	}
	wxRec := reply(wxConv)
	if strings.Contains(wxRec.Body.String(), "不能发送空文件") ||
		strings.Contains(wxRec.Body.String(), errLarkOtherFiles.Error()) {
		t.Fatalf("Feishu validation leaked onto a non-larkx extension: %s", wxRec.Body)
	}
}
