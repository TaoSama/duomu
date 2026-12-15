package collie

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestLarkRequestImagesReachTheDeliveryMachine(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	t.Setenv("COLLIE_HOME", t.TempDir())
	man := fakeManifest(larkxID, "receive")
	man.Defaults.Conversations = ""
	run := &extRun{h: host, man: man}
	owner := true
	image := []byte("\x89PNG\r\n\x1a\n")
	msg := extproto.Message{
		ID: "93", ChatID: "31", ChatKind: chatGroup, Owner: &owner,
		Text: "/ai 查看截图 " + strings.Repeat("长", deliveryTextLimit),
		Images: []extproto.Blob{
			{Mime: "application/octet-stream", Data: base64.StdEncoding.EncodeToString(image)},
		},
	}
	if err := host.received(t.Context(), run, msg); err != nil {
		t.Fatal(err)
	}
	triggers := extTriggers(sp, larkSource)
	if len(triggers) != 1 {
		t.Fatalf("got %d requests, want one", len(triggers))
	}
	stored, err := triggerByID(sp.db, triggers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || len(stored.LarkImages) != 1 {
		t.Fatal("image reference did not survive storage")
	}
	hubPath := stored.LarkImages[0]
	if filepath.Ext(hubPath) != ".png" {
		t.Fatalf("got image path %q without PNG extension", hubPath)
	}

	t.Setenv("COLLIE_HOME", t.TempDir())
	node := &Server{}
	up := httptest.NewServer(http.HandlerFunc(node.upload))
	defer up.Close()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, up.Listener.Addr().String())
		},
	}
	defer transport.CloseIdleConnections()
	sp.s.herdr.attach(&Machine{ID: "request-node", Online: true, client: &http.Client{Transport: transport}})
	paths, unavailable := sp.larkRequestImages(t.Context(), "request-node", []string{hubPath, hubPath + ".missing"})
	if len(paths) != 1 || paths[0] == hubPath || !unavailable {
		t.Fatalf("got paths %q and unavailable %v", paths, unavailable)
	}
	if got, err := os.ReadFile(paths[0]); err != nil || string(got) != string(image) {
		t.Fatalf("node did not receive the original image bytes: %q, %v", got, err)
	}

	prompt := sp.deliveryPrompt("worker", "collie", []*Trigger{stored}, larkDelivery{
		actor: larkOwner, mode: larkOwner, imagePaths: paths, imagesUnavailable: unavailable,
	}, false, 700)
	for _, want := range []string{"[spilled;", "附件：" + paths[0], "部分飞书附件未能复制", "lark-cli im +messages-mget --download-resources"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("owner prompt is missing %q", want)
		}
	}
	restricted := sp.deliveryPrompt("worker", "collie", []*Trigger{stored}, larkDelivery{
		actor: larkMember, mode: larkRestricted, imagePaths: paths,
	}, false, 700)
	if strings.Contains(restricted, "lark-cli") || !strings.Contains(restricted, "附件："+paths[0]) {
		t.Fatal("restricted prompt must only offer the provided image")
	}
}

func TestLarkWatchAndLegacyDeliverImagesAndFilesAsAttachments(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", home)
	man := fakeManifest(larkxID, "receive")
	man.Defaults.Conversations = ""
	run := &extRun{h: host, man: man}

	// Add a DM watch rule so non-/ai messages from a colleague wake Router.
	rule, _, err := sp.addWatch(watchCreateSpec{
		Name:   "私聊提醒",
		Action: watchActionWake,
		Target: routerName,
		Filter: WatchFilter{Channel: larkxID, Scope: watchScopeDM},
	})
	if err != nil {
		t.Fatalf("addWatch: %v", err)
	}
	if rule == nil {
		t.Fatal("nil watch rule")
	}

	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	pdf := []byte("%PDF-1.4\nhello")
	other := false
	dmMsg := extproto.Message{
		ID: "dm-1", ChatID: "7545", Chat: "示例同事", ChatKind: "dm",
		Sender: "u_colleague", SenderName: "示例同事", Owner: &other,
		Text: "[图片] 提 issue 吗",
		Images: []extproto.Blob{
			{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpeg)},
		},
		Files: []extproto.Blob{
			{Name: "report.pdf", Mime: "application/pdf", Data: base64.StdEncoding.EncodeToString(pdf)},
		},
	}
	if err := host.received(t.Context(), run, dmMsg); err != nil {
		t.Fatalf("received dmMsg: %v", err)
	}

	watchTrigs := extTriggers(sp, watchSource)
	if len(watchTrigs) != 1 {
		t.Fatalf("got %d watch triggers, want 1", len(watchTrigs))
	}
	wt := watchTrigs[0]
	if len(wt.LarkImages) != 1 || len(wt.LarkFiles) != 1 {
		t.Fatalf("watch trigger attachments = images:%v files:%v, want 1 each", wt.LarkImages, wt.LarkFiles)
	}
	uploadsDir := filepath.Join(home, "uploads")
	if !strings.HasPrefix(wt.LarkImages[0], uploadsDir) || filepath.Ext(wt.LarkImages[0]) != ".jpg" {
		t.Fatalf("unexpected image path %q (uploads=%q)", wt.LarkImages[0], uploadsDir)
	}
	if !strings.HasPrefix(wt.LarkFiles[0], uploadsDir) || !strings.HasSuffix(wt.LarkFiles[0], "-report.pdf") {
		t.Fatalf("unexpected file path %q (uploads=%q)", wt.LarkFiles[0], uploadsDir)
	}
	if strings.Contains(wt.Text, wt.LarkFiles[0]) {
		t.Fatalf("larkx watch trigger text must not embed hub path before execution-machine resolution: %q", wt.Text)
	}

	// Verify delivery prompt includes both image and file with 附件： prefix.
	allPaths := append(append([]string(nil), wt.LarkImages...), wt.LarkFiles...)
	watchPrompt := sp.deliveryPrompt(routerName, "collie", []*Trigger{wt}, larkDelivery{
		actor: larkMember, mode: larkRestricted, imagePaths: allPaths,
	}, false, 700)
	for _, p := range allPaths {
		if !strings.Contains(watchPrompt, "附件："+p) {
			t.Errorf("watch delivery prompt missing 附件：%s\nprompt:\n%s", p, watchPrompt)
		}
	}

	// Also verify legacy /ai request with both image and file stores both and avoids duplicating hub file path in t.Text.
	owner := true
	legacyMsg := extproto.Message{
		ID: "ai-1", ChatID: "31", ChatKind: chatGroup, Owner: &owner,
		Text: "/ai 看下这个图和文档",
		Images: []extproto.Blob{
			{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpeg)},
		},
		Files: []extproto.Blob{
			{Name: "notes.txt", Mime: "text/plain", Data: base64.StdEncoding.EncodeToString([]byte("notes"))},
		},
	}
	if err := host.received(t.Context(), run, legacyMsg); err != nil {
		t.Fatalf("received legacyMsg: %v", err)
	}
	larkTrigs := extTriggers(sp, larkSource)
	if len(larkTrigs) != 1 {
		t.Fatalf("got %d lark triggers, want 1", len(larkTrigs))
	}
	lt := larkTrigs[0]
	if len(lt.LarkImages) != 1 || len(lt.LarkFiles) != 1 {
		t.Fatalf("legacy trigger attachments = images:%v files:%v, want 1 each", lt.LarkImages, lt.LarkFiles)
	}
	if strings.Contains(lt.Text, "附件：") {
		t.Fatalf("larkx legacy trigger text should not duplicate hub path: %q", lt.Text)
	}
	if got := cloneTrigger(lt); len(got.LarkFiles) != 1 || got.LarkFiles[0] != lt.LarkFiles[0] {
		t.Fatalf("cloneTrigger dropped LarkFiles: %+v", got.LarkFiles)
	}
}

func TestWatchBatchCollectsLarkAttachmentsAcrossAllItems(t *testing.T) {
	items := []watchBatchItem{
		{Event: IngressEvent{Channel: larkxID, Images: []string{"/u/1.jpg"}, Files: []string{"/u/a.pdf"}}},
		{Event: IngressEvent{Channel: larkxID, Images: []string{"/u/1.jpg", "/u/2.png"}, Text: "帮我看上面的图"}},
	}
	imgs, files := collectWatchBatchAttachments(items)
	if len(imgs) != 2 || imgs[0] != "/u/1.jpg" || imgs[1] != "/u/2.png" {
		t.Fatalf("batch images = %v, want [/u/1.jpg /u/2.png]", imgs)
	}
	if len(files) != 1 || files[0] != "/u/a.pdf" {
		t.Fatalf("batch files = %v, want [/u/a.pdf]", files)
	}

	// Cap favors newest attachments while preserving chronological order.
	var burst []watchBatchItem
	for i := range 10 {
		burst = append(burst, watchBatchItem{
			Event: IngressEvent{Channel: larkxID, Images: []string{filepath.Join("/u", "img"+string(rune('0'+i))+".jpg")}},
		})
	}
	cappedImgs, _ := collectWatchBatchAttachments(burst)
	if len(cappedImgs) != watchBatchMaxAttachments || cappedImgs[0] != "/u/img2.jpg" || cappedImgs[len(cappedImgs)-1] != "/u/img9.jpg" {
		t.Fatalf("capped batch images = %v, want newest %d in order", cappedImgs, watchBatchMaxAttachments)
	}
}

func TestNonLarkIngressEventLeavesAttachmentsUntouched(t *testing.T) {
	ev := buildIngressEvent(
		InboxConv{ID: "wechat:c1", Ext: "wechat", Chat: "c1", Name: "Friend", Kind: "dm"},
		incomingMsg{ID: "m1", Sender: "u1", SenderName: "Friend", Text: "hello", Files: []string{"/hub/uploads/x.png"}, Unsupported: []string{"语音"}, Live: true},
		"", false, false, false, nil,
	)
	if len(ev.Files) != 0 || len(ev.Images) != 0 || len(ev.Unsupported) != 0 {
		t.Fatalf("non-larkx IngressEvent leaked attachments: files=%v images=%v unsupported=%v", ev.Files, ev.Images, ev.Unsupported)
	}
}

func TestSemanticReplyRuleDraftDeliversLarkAttachments(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	ev := IngressEvent{
		Channel:    larkxID,
		ChatKind:   "dm",
		Chat:       "dm_u2",
		ChatName:   "Bob",
		Sender:     "u2",
		SenderName: "Bob",
		Thread:     "ext:larkx:dm_u2",
		InboxHref:  "#/inbox/ext:larkx:dm_u2",
		Text:       "[图片] 帮我看下这张截图",
		Images:     []string{"/hub/uploads/20261215/img1.jpg"},
		Files:      []string{"/hub/uploads/20261215/log.txt"},
	}
	rule := ExtWatchRule{
		ID:   "w_draft",
		Name: "私聊截图回复",
		Semantic: map[string]any{
			"llm_prompt": "看图回答问题",
			"reply_mode": watchReplyModeApproval,
		},
	}
	trig := &Trigger{
		ID:     "t99",
		Thread: mainThread,
		Source: "watch:w_draft",
		Text:   formatSemanticWakePrompt(rule, ev, watchReplyModeApproval, "包含截图"),
	}
	attachWatchOrigin(trig, ev)
	if len(trig.LarkImages) != 1 || len(trig.LarkFiles) != 1 {
		t.Fatalf("attachWatchOrigin dropped attachments: images=%v files=%v", trig.LarkImages, trig.LarkFiles)
	}
	if strings.Contains(trig.Text, "/hub/uploads/") {
		t.Fatalf("larkx semantic wake prompt must not embed uncopied hub paths: %q", trig.Text)
	}
	prompt := sp.deliveryPrompt("worker", "collie", []*Trigger{trig}, larkDelivery{
		actor:      larkMember,
		mode:       larkRestricted,
		imagePaths: []string{"/node/uploads/20261215/img1.jpg", "/node/uploads/20261215/log.txt"},
	}, false, 700)
	if !strings.Contains(prompt, "  附件：/node/uploads/20261215/img1.jpg\n") || !strings.Contains(prompt, "  附件：/node/uploads/20261215/log.txt\n") {
		t.Fatalf("semantic drafting prompt missing copied attachments:\n%s", prompt)
	}
}

func TestLarkRequestImageUploadRejectsMissingPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{"path": "relative.png"}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "screenshot.png")
	if err := os.WriteFile(path, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	tunnel := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer tunnel.CloseIdleConnections()
	if _, err := copyLarkRequestImage(t.Context(), &http.Client{Transport: tunnel}, path); err == nil {
		t.Fatal("accepted a relative node upload path")
	}
}
