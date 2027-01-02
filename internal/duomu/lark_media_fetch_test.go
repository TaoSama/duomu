package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func attachFakeLarkxMediaPeer(t *testing.T, h *extHost, machine string, handler extproto.Handler) *extRun {
	t.Helper()
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = extConn.Close()
	})
	hubPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	extPeer := extproto.NewPeer(extConn, extConn, "p", handler, nil)
	go hubPeer.Serve(t.Context())
	go extPeer.Serve(t.Context())
	run := &extRun{
		h:    h,
		man:  m,
		set:  ExtSetting{Enabled: true, Machine: machine},
		peer: hubPeer,
		proc: extProcState{State: extRunning},
	}
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = run
	h.mu.Unlock()
	return run
}

func countFilesUnder(t *testing.T, root string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return count
}

func TestLarkMediaRefsUnopenedUnwatchedGroupSkipsMediaFetch(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	var mediaCalls atomic.Int32
	run := attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxMedia {
			mediaCalls.Add(1)
		}
		return nil, extproto.Errorf(extproto.ErrInternal, "unexpected call %s", method)
	})

	other := false
	msg := extproto.Message{
		ID: "g-999", ChatID: "group-unwatched", Chat: "无关大群", ChatKind: chatGroup,
		Sender: "u_other", SenderName: "群友", Owner: &other, Text: "",
		Preview: "[文件] big.zip",
		MediaRefs: []extproto.MediaRef{
			{MessageID: "g-999", Kind: "file", Key: "file_v3_huge", Name: "big.zip"},
			{MessageID: "g-999", Kind: "image", Key: "img_v3_huge"},
		},
	}
	if err := host.received(t.Context(), run, msg); err != nil {
		t.Fatalf("received: %v", err)
	}
	if got := len(extTriggers(sp, larkSource)); got != 0 {
		t.Fatalf("expected 0 triggers for unwatched group, got %d", got)
	}
	if got := mediaCalls.Load(); got != 0 {
		t.Fatalf("connector.inbox.media called %d times for unselected group, want 0", got)
	}
	if got := countFilesUnder(t, filepath.Join(home, "uploads")); got != 0 {
		t.Fatalf("uploads dir got %d files for unselected group, want 0", got)
	}
}

func TestLarkMediaRefsAiTriggerFetchesAsyncViaNodeFileAndDeliversToWorker(t *testing.T) {
	sp, host, hubHome := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", hubHome)

	imgBytes := []byte("\x89PNG\r\n\x1a\nfake-png-payload")
	pdfBytes := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("A"), 256<<10)...)

	// Remote node hosting larkx serves cached media over /api/file (independent HTTP stream)
	// and accepts worker uploads on /api/uploads.
	nodeRoot := t.TempDir()
	cacheDir := filepath.Join(nodeRoot, "larkx", "data", "media-cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	imgDigest := sha256.Sum256([]byte("img"))
	pdfDigest := sha256.Sum256([]byte("pdf"))
	imgCachePath := filepath.Join(cacheDir, hex.EncodeToString(imgDigest[:]))
	pdfCachePath := filepath.Join(cacheDir, hex.EncodeToString(pdfDigest[:]))
	if err := os.WriteFile(imgCachePath, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pdfCachePath, pdfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	workerHome := t.TempDir()
	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/file":
			p := r.URL.Query().Get("path")
			b, err := os.ReadFile(p)
			if err != nil {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case "/api/uploads":
			(&Server{}).upload(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer workerServer.Close()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, workerServer.Listener.Addr().String())
		},
	}
	defer transport.CloseIdleConnections()
	nodeHerdr := newFakeHerdr(t)
	sp.s.herdr.attach(&Machine{
		ID:     "ext-node",
		Online: true,
		conn:   &herdrConn{dial: nodeHerdr.dial},
		client: &http.Client{Transport: transport},
	})

	// Gate connector.inbox.media to prove channel.receive returns immediately
	// without waiting for slow attachment downloads, and concurrent messages are unblocked.
	gate := make(chan struct{})
	firstFetchStarted := make(chan struct{})
	var startOnce sync.Once
	var reqMu sync.Mutex
	var mediaReqs []extproto.InboxMediaRequest

	run := attachFakeLarkxMediaPeer(t, host, "ext-node", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var req extproto.InboxMediaRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		reqMu.Lock()
		mediaReqs = append(mediaReqs, req)
		reqMu.Unlock()
		startOnce.Do(func() { close(firstFetchStarted) })
		<-gate
		switch req.Key {
		case "img_v3_shot":
			return extproto.Blob{Mime: "image/png", Path: imgCachePath, Size: int64(len(imgBytes))}, nil
		case "file_v3_doc":
			return extproto.Blob{Mime: "application/pdf", Path: pdfCachePath, Size: int64(len(pdfBytes))}, nil
		default:
			return nil, extproto.Errorf("media_unavailable", "missing")
		}
	})

	owner := true
	aiMsg := extproto.Message{
		ID: "ai-100", ChatID: "31", Chat: "项目群", ChatKind: chatGroup,
		Sender: "u_me", SenderName: "你", Owner: &owner,
		Text: "/ai 帮我看下这张截图和 PDF 文档",
		MediaRefs: []extproto.MediaRef{
			{MessageID: "ai-100", Kind: "image", Key: "img_v3_shot"},
			{MessageID: "ai-100", Kind: "file", Key: "file_v3_doc", Name: "spec.pdf"},
		},
	}
	recvDone := make(chan error, 1)
	go func() {
		recvDone <- host.received(t.Context(), run, aiMsg)
	}()
	select {
	case err := <-recvDone:
		if err != nil {
			t.Fatalf("channel.receive failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel.receive blocked waiting for attachment download")
	}

	// While media download is still blocked behind gate, another ordinary message passes immediately.
	other := false
	plainMsg := extproto.Message{
		ID: "plain-101", ChatID: "32", Chat: "闲聊群", ChatKind: chatGroup,
		Sender: "u_other", SenderName: "同事", Owner: &other, Text: "普通消息不被阻塞",
	}
	if err := host.received(t.Context(), run, plainMsg); err != nil {
		t.Fatalf("concurrent ordinary receive failed: %v", err)
	}

	// Wait until background prefetch actually enters connector.inbox.media, then release gate.
	select {
	case <-firstFetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("background prefetch did not start")
	}
	close(gate)

	triggers := extTriggers(sp, larkSource)
	if len(triggers) != 1 {
		t.Fatalf("got %d triggers, want 1", len(triggers))
	}
	trigID := triggers[0].ID

	// ensureTriggerMedia joins the in-flight prefetch and returns materialized hub uploads.
	imgs, fls, unavail, pending, _ := sp.ensureTriggerMedia(t.Context(), trigID)
	if unavail || pending || len(imgs) != 1 || len(fls) != 1 {
		t.Fatalf("ensureTriggerMedia = imgs:%v fls:%v unavail:%v pending:%v, want 1 image + 1 file", imgs, fls, unavail, pending)
	}
	if filepath.Ext(imgs[0]) != ".png" {
		t.Fatalf("unexpected image path %q", imgs[0])
	}
	if !strings.HasSuffix(fls[0], "-spec.pdf") {
		t.Fatalf("unexpected file path %q", fls[0])
	}
	if got, err := os.ReadFile(imgs[0]); err != nil || !bytes.Equal(got, imgBytes) {
		t.Fatalf("hub image bytes mismatch: err=%v len=%d", err, len(got))
	}
	if got, err := os.ReadFile(fls[0]); err != nil || !bytes.Equal(got, pdfBytes) {
		t.Fatalf("hub file bytes mismatch: err=%v len=%d", err, len(got))
	}

	reqMu.Lock()
	for _, r := range mediaReqs {
		if !r.PreferPath {
			t.Errorf("expected PreferPath=true for %+v", r)
		}
		if r.MaxBytes <= 0 || r.MaxBytes > larkInboundMediaBudget {
			t.Errorf("unexpected MaxBytes=%d for %+v", r.MaxBytes, r)
		}
	}
	reqMu.Unlock()

	// Stored trigger has cleared LarkMediaRefs and persisted LarkImages/LarkFiles.
	stored, err := triggerByID(sp.db, trigID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.LarkMediaRefs) != 0 || len(stored.LarkImages) != 1 || len(stored.LarkFiles) != 1 {
		t.Fatalf("stored trigger media state unexpected: refs=%v imgs=%v fls=%v",
			stored.LarkMediaRefs, stored.LarkImages, stored.LarkFiles)
	}

	// Copy to worker machine and verify delivery prompt carries both attachments.
	t.Setenv("DUOMU_HOME", workerHome)
	allHub := append(append([]string(nil), stored.LarkImages...), stored.LarkFiles...)
	nodePaths, copyUnavail := sp.larkRequestImages(t.Context(), "ext-node", allHub)
	if copyUnavail || len(nodePaths) != 2 {
		t.Fatalf("larkRequestImages = %v unavail=%v", nodePaths, copyUnavail)
	}
	if got, err := os.ReadFile(nodePaths[0]); err != nil || !bytes.Equal(got, imgBytes) {
		t.Fatalf("worker image mismatch: err=%v", err)
	}
	if got, err := os.ReadFile(nodePaths[1]); err != nil || !bytes.Equal(got, pdfBytes) {
		t.Fatalf("worker pdf mismatch: err=%v", err)
	}
	prompt := sp.deliveryPrompt("worker", "duomu", []*Trigger{stored}, larkDelivery{
		actor: larkOwner, mode: larkOwner, imagePaths: nodePaths,
	}, false, 700)
	for _, p := range nodePaths {
		if !strings.Contains(prompt, "附件："+p) {
			t.Fatalf("worker prompt missing attachment %q:\n%s", p, prompt)
		}
	}
}

func TestLarkMediaRefsDirectedAiqTriggerFetchesAttachments(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.st.Settings.ExtOtherTrigger = "/aiq"
	sp.mu.Unlock()

	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	run := attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		return extproto.Blob{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpeg)}, nil
	})

	other := false
	msg := extproto.Message{
		ID: "aiq-1", ChatID: "dm-77", Chat: "同事", ChatKind: "dm",
		Sender: "u_colleague", SenderName: "同事", Owner: &other,
		Text: "[图片] /aiq 帮看下报错",
		MediaRefs: []extproto.MediaRef{
			{MessageID: "aiq-1", Kind: "image", Key: "img_v3_err"},
		},
	}
	if err := host.received(t.Context(), run, msg); err != nil {
		t.Fatalf("received /aiq: %v", err)
	}
	trigs := extTriggers(sp, larkSource)
	if len(trigs) != 1 {
		t.Fatalf("got %d triggers, want 1", len(trigs))
	}
	imgs, fls, unavail, pending, _ := sp.ensureTriggerMedia(t.Context(), trigs[0].ID)
	if unavail || pending || len(imgs) != 1 || len(fls) != 0 {
		t.Fatalf("ensureTriggerMedia = imgs:%v fls:%v unavail:%v pending:%v", imgs, fls, unavail, pending)
	}
	if got, err := os.ReadFile(imgs[0]); err != nil || !bytes.Equal(got, jpeg) {
		t.Fatalf("fetched /aiq image mismatch: err=%v", err)
	}
}

func TestLarkMediaRefsSemanticWatchResolvesAsyncBeforeHook(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	png := []byte("\x89PNG\r\n\x1a\nsemantic-shot")
	gate := make(chan struct{})
	run := attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		<-gate
		return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(png)}, nil
	})

	providerID := addTestSmallModelProvider(t, host)
	hookCalled := make(chan IngressEvent, 1)
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		hookCalled <- ev
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "带截图报错"}, nil
	})
	_, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "私聊语义看图",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Target:  routerName,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id":   providerID,
			"model":         "m1",
			"filter_prompt": "包含报错截图时命中",
			"llm_prompt":    "分析截图",
			"reply_mode":    watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatalf("addWatch: %v", err)
	}

	other := false
	dm := extproto.Message{
		ID: "sem-1", ChatID: "dm-88", Chat: "同事", ChatKind: "dm",
		Sender: "u_b", SenderName: "同事", Owner: &other, Text: "[图片] 看看这个",
		MediaRefs: []extproto.MediaRef{{MessageID: "sem-1", Kind: "image", Key: "img_v3_sem"}},
	}
	done := make(chan error, 1)
	go func() { done <- host.received(t.Context(), run, dm) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("received: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel.receive blocked on semantic watch media fetch")
	}

	close(gate)
	var seenEv IngressEvent
	select {
	case seenEv = <-hookCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("semantic hook was not invoked")
	}
	sp.semanticWg.Wait()
	if len(seenEv.Images) != 1 || len(seenEv.MediaRefs) != 0 {
		t.Fatalf("semantic hook got images=%v refs=%v, want 1 materialized image", seenEv.Images, seenEv.MediaRefs)
	}
	if got, err := os.ReadFile(seenEv.Images[0]); err != nil || !bytes.Equal(got, png) {
		t.Fatalf("semantic hook image bytes mismatch: err=%v", err)
	}
}

func TestLarkMediaRefsPartialOfflineFailureRetriesOnlyRemaining(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	var phase atomic.Int32
	var calls []string
	var mu sync.Mutex
	run := attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		calls = append(calls, req.Key)
		mu.Unlock()
		if req.Key == "k2" && phase.Load() == 0 {
			return nil, extproto.Errorf(extproto.ErrNotRunning, "restarting")
		}
		return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n" + req.Key))}, nil
	})

	// Insert trigger directly with 2 media refs to test deterministic retry without background race.
	trig := &Trigger{
		ID: "t-retry", Source: larkSource, Thread: "ext:larkx:31", Status: "queued",
		LarkMediaRefs: []extproto.MediaRef{
			{ChatID: "31", MessageID: "m1", Kind: "image", Key: "k1"},
			{ChatID: "31", MessageID: "m1", Kind: "image", Key: "k2"},
		},
	}
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, trig)
	if err := sp.persistTriggerOnlyLocked(trig); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	_ = run

	imgs1, _, unavail1, pending1, _ := sp.ensureTriggerMedia(t.Context(), "t-retry")
	if !unavail1 || !pending1 || len(imgs1) != 1 {
		t.Fatalf("first attempt = imgs:%v unavail:%v pending:%v, want 1 img + unavail + pending", imgs1, unavail1, pending1)
	}

	phase.Store(1)
	imgs2, _, unavail2, pending2, _ := sp.ensureTriggerMedia(t.Context(), "t-retry")
	if unavail2 || pending2 || len(imgs2) != 2 {
		t.Fatalf("second attempt = imgs:%v unavail:%v pending:%v, want 2 imgs + ok", imgs2, unavail2, pending2)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, ",") != "k1,k2,k2" {
		t.Fatalf("media calls = %v, want [k1 k2 k2] (k1 must not be re-downloaded)", calls)
	}
}

func TestInboxSaveBlobSkippedWhenNotKeptAndCleanedOnDuplicateOrIgnore(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)
	man := fakeManifest(larkxID, "receive")
	man.Defaults.Conversations = ""
	run := &extRun{h: host, man: man}

	img := extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nblob"))}
	other := false
	// 1. Unopened, unwatched group with legacy inline blob must NOT write anything to uploads/.
	closedMsg := extproto.Message{
		ID: "closed-1", ChatID: "g-closed", Chat: "未开群", ChatKind: chatGroup,
		Sender: "u_other", Owner: &other, Text: "普通带图", Images: []extproto.Blob{img},
	}
	if err := host.received(t.Context(), run, closedMsg); err != nil {
		t.Fatalf("received closedMsg: %v", err)
	}
	uploadsDir := filepath.Join(home, "uploads")
	if got := countFilesUnder(t, uploadsDir); got != 0 {
		t.Fatalf("closed unwatched group wrote %d orphan upload(s), want 0", got)
	}

	// 2. Real /ai trigger saves 1 file; duplicate redelivery after timeout must leave 0 extra orphans.
	owner := true
	aiMsg := extproto.Message{
		ID: "ai-dup-1", ChatID: "g-ai", Chat: "群", ChatKind: chatGroup,
		Sender: "u_me", Owner: &owner, Text: "/ai 看图", Images: []extproto.Blob{img},
	}
	if err := host.received(t.Context(), run, aiMsg); err != nil {
		t.Fatalf("first received aiMsg: %v", err)
	}
	if got := countFilesUnder(t, uploadsDir); got != 1 {
		t.Fatalf("first /ai message wrote %d uploads, want 1", got)
	}
	if err := host.received(t.Context(), run, aiMsg); err != nil {
		t.Fatalf("duplicate received aiMsg: %v", err)
	}
	if got := countFilesUnder(t, uploadsDir); got != 1 {
		t.Fatalf("duplicate redelivery leaked orphan upload: got %d files, want 1", got)
	}

	// 3. Message suppressed by an explicit ignore watch rule must leave 0 orphan files.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Name:        "忽略测试群",
		Action:      watchActionIgnore,
		IncludeSelf: true,
		Filter:      WatchFilter{Channel: larkxID, Scope: watchScopeGroup, Chats: []string{"g-ignored"}},
	}); err != nil {
		t.Fatalf("addWatch ignore: %v", err)
	}
	ignoredMsg := extproto.Message{
		ID: "ai-ign-1", ChatID: "g-ignored", Chat: "忽略群", ChatKind: chatGroup,
		Sender: "u_me", Owner: &owner, Text: "/ai 被忽略", Images: []extproto.Blob{img},
	}
	if err := host.received(t.Context(), run, ignoredMsg); err != nil {
		t.Fatalf("received ignoredMsg: %v", err)
	}
	if got := countFilesUnder(t, uploadsDir); got != 1 {
		t.Fatalf("ignore-suppressed message leaked orphan upload: got %d files, want 1", got)
	}
}

func TestLarkMediaRefsDirectExactWatchNonMatchSkipsMediaFetch(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	var mediaCalls atomic.Int32
	run := attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxMedia {
			mediaCalls.Add(1)
		}
		return nil, extproto.Errorf(extproto.ErrInternal, "unexpected call %s", method)
	})

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "全群精确关键词",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Target:  routerName,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeAllGroups}},
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "/ping",
			"exec_mode":    watchExecModeFixed,
			"fixed_reply":  "pong",
			"reply_mode":   watchReplyModeAuto,
		},
	}); err != nil {
		t.Fatalf("addWatch: %v", err)
	}

	other := false
	msg := extproto.Message{
		ID: "exact-miss-1", ChatID: "g-any", Chat: "大群", ChatKind: chatGroup,
		Sender: "u_other", SenderName: "同事", Owner: &other, Text: "普通带图讨论",
		MediaRefs: []extproto.MediaRef{{MessageID: "exact-miss-1", Kind: "image", Key: "img_v3_unused"}},
	}
	if err := host.received(t.Context(), run, msg); err != nil {
		t.Fatalf("received: %v", err)
	}
	sp.semanticWg.Wait()
	if got := mediaCalls.Load(); got != 0 {
		t.Fatalf("direct exact watch miss fetched media %d times, want 0", got)
	}
}

func newLarkDeliveryTestHub(t *testing.T) (*fakeHerdr, *Super, *extHost, *fakePane) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	t.Setenv("DUOMU_HOME", sp.dir)
	host := newExtHost(sp.s, sp, sp.dir)
	sp.s.setExt(host)
	pane := f.panes[f.add("router", routerLabel, routerName, "claude", sp.routerDir())]
	pane.sim = true
	return f, sp, host, pane
}

func TestLarkMediaRefsDeliverDefersWhenFetchExceedsDeliverWaitAndCompletesNextTick(t *testing.T) {
	_, sp, host, pane := newLarkDeliveryTestHub(t)

	pngBytes := []byte("\x89PNG\r\n\x1a\nslow-attachment-payload")
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var calls atomic.Int32
	attachFakeLarkxMediaPeer(t, host, "", func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)}, nil
		case <-ctx.Done():
			return nil, extproto.Errorf(extproto.ErrTimeout, "aborted by caller ctx")
		}
	})

	trig := sp.Ingest(larkSource, larkSource+":g-slow", "you", "/ai 看慢图", "", routerName, "m-slow")
	sp.mu.Lock()
	trig.LarkRequest = &larkRequest{Actor: larkOwner}
	trig.LarkText = "看慢图"
	trig.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-slow", MessageID: "m-slow", Kind: "image", Key: "img_slow"}}
	if err := sp.persistTriggerOnlyLocked(trig); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Simulate deliverWait expiring while the detached 90s fetch is still downloading.
	shortCtx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	sp.deliver(shortCtx, routerName, []*Trigger{trig})

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("expected background media fetch to start")
	}

	// Must NOT have delivered a partial prompt or marked the trigger delivered.
	if len(pane.said) != 0 {
		t.Fatalf("partial prompt delivered before media arrived: %q", pane.said)
	}
	sp.mu.Lock()
	statusAfterFirst := trig.Status
	deliveriesAfterFirst := len(trig.Deliveries)
	refsAfterFirst := len(trig.LarkMediaRefs)
	sp.mu.Unlock()
	if statusAfterFirst != "queued" || deliveriesAfterFirst != 0 || refsAfterFirst != 1 {
		t.Fatalf("after timeout defer: status=%q deliveries=%d refs=%d, want queued/0/1",
			statusAfterFirst, deliveriesAfterFirst, refsAfterFirst)
	}

	// Release the in-flight detached fetch: it must still be running (not cancelled by shortCtx).
	close(release)
	sp.deliver(t.Context(), routerName, []*Trigger{trig})

	sp.mu.Lock()
	statusFinal := trig.Status
	imgsFinal := append([]string(nil), trig.LarkImages...)
	refsFinal := len(trig.LarkMediaRefs)
	sp.mu.Unlock()
	if statusFinal != "delivered" || len(imgsFinal) != 1 || refsFinal != 0 {
		t.Fatalf("after retry deliver: status=%q imgs=%v refs=%d, want delivered/1/0", statusFinal, imgsFinal, refsFinal)
	}
	if calls.Load() != 1 {
		t.Fatalf("detached fetch was unexpectedly restarted: calls=%d, want 1", calls.Load())
	}
	if len(pane.said) != 1 || !strings.Contains(pane.said[0], "附件："+imgsFinal[0]) {
		t.Fatalf("delivered prompt missing attachment path %q: %q", imgsFinal[0], pane.said)
	}
	if strings.Contains(pane.said[0], "部分飞书附件未能复制") {
		t.Fatalf("delivered prompt unexpectedly marked attachments unavailable: %q", pane.said[0])
	}
}

func TestLarkMediaRefsDeliverDefersOnTransientRemoteFileFailureAndRetriesCleanly(t *testing.T) {
	_, sp, host, pane := newLarkDeliveryTestHub(t)

	pdfBytes := []byte("%PDF-1.4\nremote-retry-body")
	sum := sha256.Sum256([]byte("g-rem\nm-rem\nfile_rem"))
	remotePath := "/home/node/.duomu/ext/larkx/data/media-cache/" + hex.EncodeToString(sum[:])

	var fileAttempts atomic.Int32
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/file" {
			http.NotFound(w, r)
			return
		}
		attempt := fileAttempts.Add(1)
		switch attempt {
		case 1:
			http.Error(w, "node tunnel hiccup", http.StatusServiceUnavailable)
			return
		case 2:
			// Simulate truncated stream mid-transfer (Content-Length mismatch -> unexpected EOF).
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pdfBytes[:5])
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		default:
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(pdfBytes)
		}
	}))
	defer nodeSrv.Close()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, nodeSrv.Listener.Addr().String())
		},
	}
	defer transport.CloseIdleConnections()
	nodeHerdr := newFakeHerdr(t)
	sp.s.herdr.attach(&Machine{
		ID:     "ext-node",
		Online: true,
		conn:   &herdrConn{dial: nodeHerdr.dial},
		client: &http.Client{Transport: transport},
	})

	attachFakeLarkxMediaPeer(t, host, "ext-node", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		return extproto.Blob{Mime: "application/pdf", Path: remotePath, Size: int64(len(pdfBytes))}, nil
	})

	trig := sp.Ingest(larkSource, larkSource+":g-rem", "you", "/ai 看远端文件", "", routerName, "m-rem")
	sp.mu.Lock()
	trig.LarkRequest = &larkRequest{Actor: larkOwner}
	trig.LarkText = "看远端文件"
	trig.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-rem", MessageID: "m-rem", Kind: "file", Key: "file_rem", Name: "doc.pdf"}}
	if err := sp.persistTriggerOnlyLocked(trig); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Attempt 1 (HTTP 503) and Attempt 2 (truncated EOF) must both defer without dropping the attachment.
	for attempt := 1; attempt <= 2; attempt++ {
		sp.deliver(t.Context(), routerName, []*Trigger{trig})
		if len(pane.said) != 0 {
			t.Fatalf("attempt %d delivered partial prompt: %q", attempt, pane.said)
		}
		sp.mu.Lock()
		st, rem := trig.Status, len(trig.LarkMediaRefs)
		sp.mu.Unlock()
		if st != "queued" || rem != 1 {
			t.Fatalf("attempt %d: status=%q remRefs=%d, want queued/1", attempt, st, rem)
		}
	}
	// No truncated orphan file should have been saved on attempt 2.
	if got := countFilesUnder(t, filepath.Join(sp.dir, "uploads")); got != 0 {
		t.Fatalf("transient remote failures left %d orphan upload(s), want 0", got)
	}

	// Attempt 3 succeeds and delivers the complete file attachment.
	sp.deliver(t.Context(), routerName, []*Trigger{trig})
	sp.mu.Lock()
	st := trig.Status
	fls := append([]string(nil), trig.LarkFiles...)
	sp.mu.Unlock()
	if st != "delivered" || len(fls) != 1 {
		t.Fatalf("attempt 3: status=%q files=%v, want delivered/1", st, fls)
	}
	if got, err := os.ReadFile(fls[0]); err != nil || !bytes.Equal(got, pdfBytes) {
		t.Fatalf("delivered remote file mismatch: err=%v got=%q", err, got)
	}
	if len(pane.said) != 1 || !strings.Contains(pane.said[0], "附件："+fls[0]) {
		t.Fatalf("delivered prompt missing remote attachment %q: %q", fls[0], pane.said)
	}
}

func TestLarkMediaRefsDeliverTimeoutErrorRetriesAndBoundedWindowFailsVisibly(t *testing.T) {
	_, sp, host, pane := newLarkDeliveryTestHub(t)

	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		return nil, extproto.Errorf(extproto.ErrTimeout, "upstream feishu timeout")
	})

	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	trig := sp.Ingest(larkSource, larkSource+":g-to", "you", "/ai 看图", "", routerName, "m-to")
	sp.mu.Lock()
	trig.At = now.Add(-2 * larkMediaRetryWindow)
	trig.LarkRequest = &larkRequest{Actor: larkOwner}
	trig.LarkText = "看图"
	trig.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-to", MessageID: "m-to", Kind: "image", Key: "img_to"}}
	if err := sp.persistTriggerOnlyLocked(trig); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// The queue is already older than the retry window. Its first failure must still defer.
	sp.deliver(t.Context(), routerName, []*Trigger{trig})
	sp.mu.Lock()
	st1, refs1 := trig.Status, len(trig.LarkMediaRefs)
	sp.mu.Unlock()
	if st1 != "queued" || refs1 != 1 || len(pane.said) != 0 {
		t.Fatalf("within retry window: status=%q refs=%d said=%d, want queued/1/0", st1, refs1, len(pane.said))
	}

	// Once the bounded retry window expires, delivery fails visibly instead of silently dropping the attachment.
	now = now.Add(larkMediaRetryWindow + time.Second)
	sp.deliver(t.Context(), routerName, []*Trigger{trig})
	sp.mu.Lock()
	st2 := trig.Status
	refs2 := len(trig.LarkMediaRefs)
	unavail2 := trig.LarkMediaUnavailable
	var errNotice *Entry
	for _, e := range sp.st.Entries {
		if e.Thread == trig.Thread && e.Tone == "error" {
			errNotice = e
		}
	}
	sp.mu.Unlock()
	if len(pane.said) != 0 {
		t.Fatalf("exhausted retry window must not send partial prompt: %q", pane.said)
	}
	if st2 != "failed" || refs2 != 0 || !unavail2 {
		t.Fatalf("exhausted retry window: status=%q refs=%d unavail=%v, want failed/0/true", st2, refs2, unavail2)
	}
	if errNotice == nil || !strings.Contains(errNotice.Text, "飞书附件拉取超时") {
		t.Fatalf("expected visible error entry on thread, got %+v", errNotice)
	}
}

func TestLarkMediaRefsDeliverConcurrentWithPrefetchNoRace(t *testing.T) {
	_, sp, host, pane := newLarkDeliveryTestHub(t)

	pngBytes := []byte("\x89PNG\r\n\x1a\nconcurrent-race-check")
	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		time.Sleep(15 * time.Millisecond)
		return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)}, nil
	})

	trig := sp.Ingest(larkSource, larkSource+":g-race", "you", "/ai 并发", "", routerName, "m-race")
	sp.mu.Lock()
	trig.LarkRequest = &larkRequest{Actor: larkOwner}
	trig.LarkText = "并发"
	trig.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-race", MessageID: "m-race", Kind: "image", Key: "img_race"}}
	if err := sp.persistTriggerOnlyLocked(trig); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		sp.prefetchTriggerMedia(trig.ID)
	}()
	go func() {
		defer wg.Done()
		sp.deliver(t.Context(), routerName, []*Trigger{trig})
	}()
	wg.Wait()

	sp.mu.Lock()
	st := trig.Status
	imgs := append([]string(nil), trig.LarkImages...)
	sp.mu.Unlock()
	if st != "delivered" || len(imgs) != 1 {
		t.Fatalf("concurrent prefetch+deliver: status=%q imgs=%v, want delivered/1", st, imgs)
	}
	if len(pane.said) != 1 || !strings.Contains(pane.said[0], "附件："+imgs[0]) {
		t.Fatalf("delivered prompt missing attachment %q: %q", imgs[0], pane.said)
	}
}

func TestInboxIgnoredTriggerSkipsPrefetchAndCleansUpOrphans(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	sp.mu.Lock()
	sp.st.Policies = []Policy{{Source: larkSource, Action: "ignore"}}
	sp.mu.Unlock()

	var mediaCalls atomic.Int32
	run := attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxMedia {
			mediaCalls.Add(1)
		}
		return nil, extproto.Errorf(extproto.ErrInternal, "unexpected call %s", method)
	})

	owner := true
	// 1. Policy-ignored trigger with MediaRefs must not prefetch or retain LarkMediaRefs.
	refMsg := extproto.Message{
		ID: "pol-ign-ref", ChatID: "g-pol", Chat: "策略忽略群", ChatKind: chatGroup,
		Sender: "u_me", Owner: &owner, Text: "/ai 忽略的引用图",
		MediaRefs: []extproto.MediaRef{{MessageID: "pol-ign-ref", Kind: "image", Key: "img_ign"}},
	}
	if err := host.received(t.Context(), run, refMsg); err != nil {
		t.Fatalf("received refMsg: %v", err)
	}
	// 2. Policy-ignored trigger with legacy inline Images must clean up materialized uploads.
	img := extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nign"))}
	inlineMsg := extproto.Message{
		ID: "pol-ign-blob", ChatID: "g-pol", Chat: "策略忽略群", ChatKind: chatGroup,
		Sender: "u_me", Owner: &owner, Text: "/ai 忽略的内联图",
		Images: []extproto.Blob{img},
	}
	if err := host.received(t.Context(), run, inlineMsg); err != nil {
		t.Fatalf("received inlineMsg: %v", err)
	}

	// Allow any stray background goroutine a brief window if a bug existed.
	time.Sleep(50 * time.Millisecond)

	if got := mediaCalls.Load(); got != 0 {
		t.Fatalf("policy-ignored trigger called connector.inbox.media %d times, want 0", got)
	}
	if got := countFilesUnder(t, filepath.Join(home, "uploads")); got != 0 {
		t.Fatalf("policy-ignored triggers left %d orphan upload(s), want 0", got)
	}
	trigs := extTriggers(sp, larkSource)
	if len(trigs) != 2 {
		t.Fatalf("got %d triggers, want 2 ignored triggers", len(trigs))
	}
	for _, tr := range trigs {
		if tr.Status != "ignored" {
			t.Fatalf("trigger %s status=%q, want ignored", tr.ID, tr.Status)
		}
		if len(tr.LarkMediaRefs) != 0 || len(tr.LarkImages) != 0 || len(tr.LarkFiles) != 0 {
			t.Fatalf("ignored trigger %s retained attachments: refs=%v imgs=%v fls=%v",
				tr.ID, tr.LarkMediaRefs, tr.LarkImages, tr.LarkFiles)
		}
	}
}

func TestLarkMediaRefsDedicatedConvWorkerExpiresAndAcceptsNextMessage(t *testing.T) {
	f, sp, host, _ := newLarkDeliveryTestHub(t)

	workerName := "conv-w1"
	workerCwd := t.TempDir()
	workerPaneID := f.add("worker", "conv", workerName, "claude", workerCwd)
	workerPane := f.panes[workerPaneID]
	workerPane.sim = true

	convID := larkxID + ":g-conv"
	threadID := extThreadPrefix + convID
	w := &Worker{
		Name:   workerName,
		Kind:   "claude",
		Cwd:    workerCwd,
		PaneID: workerPaneID,
		Thread: threadID,
		Conv:   convID,
		Status: "idle",
	}
	sp.mu.Lock()
	sp.st.Workers[workerName] = w
	tx, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeWorker(tx, w); err != nil {
		_ = tx.Rollback()
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	pngBytes := []byte("\x89PNG\r\n\x1a\nconv-worker-next-img")
	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(raw, &req)
		if req.Key == "img_t1_timeout" {
			return nil, extproto.Errorf(extproto.ErrTimeout, "feishu media timeout")
		}
		return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)}, nil
	})

	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// T1 targets the dedicated Feishu conversation worker and keeps timing out on media fetch.
	t1 := sp.Ingest(larkSource, threadID, "you", "/ai 看第一张图", "", workerName, "m-conv-1")
	sp.mu.Lock()
	t1.At = now
	t1.LarkRequest = &larkRequest{Actor: larkOwner}
	t1.LarkText = "看第一张图"
	t1.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-conv", MessageID: "m-conv-1", Kind: "image", Key: "img_t1_timeout"}}
	if err := sp.persistTriggerOnlyLocked(t1); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Within the retry window: T1 defers and releases ConvTrigger.
	sp.deliver(t.Context(), workerName, []*Trigger{t1})
	sp.mu.Lock()
	if t1.Status != "queued" || sp.st.Workers[workerName].ConvTrigger != "" {
		st, ct := t1.Status, sp.st.Workers[workerName].ConvTrigger
		sp.mu.Unlock()
		t.Fatalf("within window: status=%q ConvTrigger=%q, want queued/empty", st, ct)
	}
	sp.mu.Unlock()

	// Past the bounded retry window: T1 fails visibly AND releases w.ConvTrigger in memory and SQLite.
	now = now.Add(larkMediaRetryWindow + time.Second)
	sp.deliver(t.Context(), workerName, []*Trigger{t1})
	sp.mu.Lock()
	t1Status := t1.Status
	t1Refs := len(t1.LarkMediaRefs)
	t1Unavail := t1.LarkMediaUnavailable
	convTrigMem := sp.st.Workers[workerName].ConvTrigger
	sp.mu.Unlock()
	if len(workerPane.said) != 0 {
		t.Fatalf("expired T1 must not deliver partial prompt: %q", workerPane.said)
	}
	if t1Status != "failed" || t1Refs != 0 || !t1Unavail {
		t.Fatalf("expired T1: status=%q refs=%d unavail=%v, want failed/0/true", t1Status, t1Refs, t1Unavail)
	}
	if convTrigMem != "" {
		t.Fatalf("dedicated conv worker leaked ConvTrigger=%q after expired pre-submit failure", convTrigMem)
	}
	persistedState, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if pw := persistedState.Workers[workerName]; pw == nil || pw.ConvTrigger != "" {
		t.Fatalf("persisted worker leaked ConvTrigger=%+v", pw)
	}

	// Subsequent message T2 to the same dedicated worker must NOT be deadlocked by anchorBusy.
	t2 := sp.Ingest(larkSource, threadID, "you", "/ai 看第二张图", "", workerName, "m-conv-2")
	sp.mu.Lock()
	t2.At = now
	t2.LarkRequest = &larkRequest{Actor: larkOwner}
	t2.LarkText = "看第二张图"
	t2.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-conv", MessageID: "m-conv-2", Kind: "image", Key: "img_t2_ok"}}
	if err := sp.persistTriggerOnlyLocked(t2); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	sp.deliver(t.Context(), workerName, []*Trigger{t2})
	sp.mu.Lock()
	t2Status := t2.Status
	t2Imgs := append([]string(nil), t2.LarkImages...)
	convTrigAfterT2 := sp.st.Workers[workerName].ConvTrigger
	sp.mu.Unlock()
	if t2Status != "delivered" || len(t2Imgs) != 1 || convTrigAfterT2 != t2.ID {
		t.Fatalf("T2 delivery after T1 expiry failed: status=%q imgs=%v ConvTrigger=%q (want delivered/1/%q)",
			t2Status, t2Imgs, convTrigAfterT2, t2.ID)
	}
	if len(workerPane.said) != 1 || !strings.Contains(workerPane.said[0], "附件："+t2Imgs[0]) {
		t.Fatalf("worker prompt for T2 missing attachment %q: %q", t2Imgs[0], workerPane.said)
	}
}

func TestLarkMediaRefsNotReadyAndTimeoutRetryableWhilePermanentErrorsClearPending(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	var errCode atomic.Value
	errCode.Store(extproto.ErrNotReady)
	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		return nil, extproto.Errorf(errCode.Load().(string), "simulated error")
	})

	refs := []extproto.MediaRef{{ChatID: "31", MessageID: "m1", Kind: "image", Key: "img_v3_r"}}
	for _, retryable := range []string{extproto.ErrNotReady, extproto.ErrTimeout} {
		errCode.Store(retryable)
		_, _, failed, retryRefs := host.fetchLarkMediaRefs(t.Context(), refs)
		if !failed.image || len(retryRefs) != 1 {
			t.Fatalf("code=%q: failed=%v retryRefs=%d, want true/1", retryable, failed, len(retryRefs))
		}
	}
	for _, permanent := range []string{"media_forbidden", "media_unavailable", "media_too_large", "not_signed_in"} {
		errCode.Store(permanent)
		_, _, failed, retryRefs := host.fetchLarkMediaRefs(t.Context(), refs)
		if !failed.image || len(retryRefs) != 0 {
			t.Fatalf("code=%q: failed=%v retryRefs=%d, want true/0", permanent, failed, len(retryRefs))
		}
	}
	_ = sp
}

func TestLarkMediaRefsTickSkipsPendingNonBlockingAndWakesOnComplete(t *testing.T) {
	f, sp, host, pane := newLarkDeliveryTestHub(t)

	pngBytes := []byte("\x89PNG\r\n\x1a\ntick-nonblocking-img")
	fetchStarted := make(chan struct{}, 1)
	releaseFetch := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseFetch:
		default:
			close(releaseFetch)
		}
	})
	attachFakeLarkxMediaPeer(t, host, "", func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		select {
		case fetchStarted <- struct{}{}:
		default:
		}
		select {
		case <-releaseFetch:
			return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)}, nil
		case <-ctx.Done():
			return nil, extproto.Errorf(extproto.ErrTimeout, "cancelled")
		}
	})

	tSlow := sp.Ingest(larkSource, larkSource+":g-slow-tick", "you", "/ai 慢图", "", routerName, "m-slow-tick")
	sp.mu.Lock()
	tSlow.LarkRequest = &larkRequest{Actor: larkOwner}
	tSlow.LarkText = "慢图"
	tSlow.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-slow-tick", MessageID: "m-slow-tick", Kind: "image", Key: "img_slow_tick"}}
	if err := sp.persistTriggerOnlyLocked(tSlow); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	tFast := sp.Ingest("chat", mainThread, "you", "普通消息不该被飞书附件阻塞", "", routerName, "")

	// Drain any earlier wake signal.
	for {
		select {
		case <-sp.routerWakeCh:
		default:
			goto drained
		}
	}
drained:

	start := time.Now()
	sp.tick(t.Context())
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Super.tick blocked for %v while pending Feishu media was downloading", elapsed)
	}

	select {
	case <-fetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected tick to kick off background media fetch")
	}

	// Fast message delivered immediately; slow media trigger stays queued without delivery journal.
	sp.mu.Lock()
	fastStatus := tFast.Status
	slowStatus := tSlow.Status
	slowDeliveries := len(tSlow.Deliveries)
	sp.mu.Unlock()
	if fastStatus != "delivered" {
		t.Fatalf("ordinary trigger status=%q, want delivered without head-of-line blocking", fastStatus)
	}
	if slowStatus != "queued" || slowDeliveries != 0 {
		t.Fatalf("pending media trigger: status=%q deliveries=%d, want queued/0", slowStatus, slowDeliveries)
	}

	// Release slow attachment: background fetch completes, persists, and wakes router loop.
	close(releaseFetch)
	select {
	case <-sp.routerWakeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("completed background media fetch did not wake router loop")
	}

	// Settle the router turn started by tFast so the next tick accepts the Feishu event.
	f.mu.Lock()
	pane.status = "idle"
	f.mu.Unlock()
	sp.mu.Lock()
	sp.routerTurn = nil
	sp.mu.Unlock()
	sp.tick(t.Context())
	sp.mu.Lock()
	slowStatusAfter := tSlow.Status
	slowImgs := slices.Clone(tSlow.LarkImages)
	slowRefs := len(tSlow.LarkMediaRefs)
	sp.mu.Unlock()
	if slowStatusAfter != "delivered" || len(slowImgs) != 1 || slowRefs != 0 {
		t.Fatalf("after wake tick: status=%q imgs=%v refs=%d, want delivered/1/0", slowStatusAfter, slowImgs, slowRefs)
	}
	if len(pane.said) < 2 || !strings.Contains(pane.said[len(pane.said)-1], "附件："+slowImgs[0]) {
		t.Fatalf("router prompt missing woken attachment %q: %q", slowImgs[0], pane.said)
	}
}

func TestLarkMediaRefsTickRestartDoesNotDeadlockConvWorker(t *testing.T) {
	f, sp, host, _ := newLarkDeliveryTestHub(t)

	workerName := "conv-w-restart"
	workerCwd := t.TempDir()
	workerPaneID := f.add("worker", "conv", workerName, "claude", workerCwd)
	workerPane := f.panes[workerPaneID]
	workerPane.sim = true

	cid := larkxID + ":g-restart"
	threadID := extThreadPrefix + cid
	w := &Worker{
		Name:   workerName,
		Kind:   "claude",
		Cwd:    workerCwd,
		PaneID: workerPaneID,
		Thread: threadID,
		Conv:   cid,
		Status: "idle",
	}
	sp.mu.Lock()
	sp.st.Workers[workerName] = w
	tx, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeWorker(tx, w); err != nil {
		_ = tx.Rollback()
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	pngBytes := []byte("\x89PNG\r\n\x1a\nrestart-safe-img")
	attachFakeLarkxMediaPeer(t, host, "", func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-gate:
			return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)}, nil
		case <-ctx.Done():
			return nil, extproto.Errorf(extproto.ErrTimeout, "aborted")
		}
	})

	t1 := sp.Ingest(larkSource, threadID, "you", "/ai 重启不死锁", "", workerName, "m-rst-1")
	sp.mu.Lock()
	t1.LarkRequest = &larkRequest{Actor: larkOwner}
	t1.LarkText = "重启不死锁"
	t1.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-restart", MessageID: "m-rst-1", Kind: "image", Key: "img_rst"}}
	if err := sp.persistTriggerOnlyLocked(t1); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	sp.tick(t.Context())
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background fetch did not start")
	}

	// While media is downloading, neither delivery journal nor worker.ConvTrigger may be persisted.
	persisted, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if pw := persisted.Workers[workerName]; pw == nil || pw.ConvTrigger != "" {
		t.Fatalf("persisted worker claimed ConvTrigger before media ready: %+v", pw)
	}
	pt1, err := triggerByID(sp.db, t1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pt1.Status != "queued" || len(pt1.Deliveries) != 0 {
		t.Fatalf("persisted trigger prematurely journaled delivery: status=%q deliveries=%+v", pt1.Status, pt1.Deliveries)
	}

	// Simulate hub restart recovery while t1 is still queued with pending media.
	sp.recoverDeliveries(t.Context(), nil, map[string]liveAgent{
		workerName: {Pane: workerPaneID, Status: "idle", Ready: true, Kind: "claude"},
	})
	sp.mu.Lock()
	if t1.Status != "queued" || sp.st.Workers[workerName].ConvTrigger != "" {
		st, ct := t1.Status, sp.st.Workers[workerName].ConvTrigger
		sp.mu.Unlock()
		t.Fatalf("after restart recovery: status=%q ConvTrigger=%q, want queued/empty", st, ct)
	}
	sp.mu.Unlock()

	// Finish media download and tick: t1 delivers cleanly to conv-w-restart without anchorBusy deadlock.
	close(gate)
	waitFor(t, "t1 media cleared", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return len(t1.LarkMediaRefs) == 0
	})
	sp.tick(t.Context())
	sp.mu.Lock()
	stFinal := t1.Status
	ctFinal := sp.st.Workers[workerName].ConvTrigger
	sp.mu.Unlock()
	if stFinal != "delivered" || ctFinal != t1.ID {
		t.Fatalf("after restart + media ready: status=%q ConvTrigger=%q, want delivered/%q", stFinal, ctFinal, t1.ID)
	}
	if len(workerPane.said) != 1 {
		t.Fatalf("worker pane said %d prompts, want 1", len(workerPane.said))
	}
}

func TestLarkMediaRefsOfflineTickBackoffNoDiskWriteStorm(t *testing.T) {
	_, sp, host, pane := newLarkDeliveryTestHub(t)

	var calls atomic.Int32
	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		calls.Add(1)
		return nil, extproto.Errorf(extproto.ErrNotRunning, "larkx offline")
	})

	var nowMu sync.Mutex
	now := time.Now()
	sp.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	trig := sp.Ingest(larkSource, larkSource+":g-off", "you", "/ai 离线看图", "", routerName, "m-off")
	sp.mu.Lock()
	trig.At = now
	trig.LarkRequest = &larkRequest{Actor: larkOwner}
	trig.LarkText = "离线看图"
	trig.LarkMediaRefs = []extproto.MediaRef{{ChatID: "g-off", MessageID: "m-off", Kind: "image", Key: "img_off"}}
	if err := sp.persistTriggerOnlyLocked(trig); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	seqBefore := sp.st.Seq
	sp.mu.Unlock()

	subCh, unsub := sp.subscribe()
	defer unsub()
	// Drain any buffered notification from setup.
	for {
		select {
		case <-subCh:
		default:
			goto subDrained
		}
	}
subDrained:

	// Simulate 10 ticks at 1.5s intervals (15s total) while larkx stays offline.
	for i := 0; i < 10; i++ {
		sp.tick(t.Context())
		// Wait for any started fetch attempt to finish so backoff records deterministically.
		waitFor(t, "fetch attempt idle", func() bool {
			sp.mediaFetchMu.Lock()
			_, busy := sp.mediaFetching[trig.ID]
			sp.mediaFetchMu.Unlock()
			return !busy
		})
		advance(1500 * time.Millisecond)
	}

	sp.mu.Lock()
	seqAfter := sp.st.Seq
	stMid := trig.Status
	delMid := len(trig.Deliveries)
	sp.mu.Unlock()
	if seqAfter != seqBefore {
		t.Fatalf("offline media ticks unexpectedly wrote state: seq %d -> %d", seqBefore, seqAfter)
	}
	if stMid != "queued" || delMid != 0 {
		t.Fatalf("offline media trigger mutated unexpectedly: status=%q deliveries=%d", stMid, delMid)
	}
	select {
	case <-subCh:
		t.Fatal("offline media ticks emitted spurious SSE broadcast with no state change")
	default:
	}
	// Backoff schedule is 2s, 5s, 10s -> across 15s (0..13.5s) only 3 attempts should fire, not 10.
	if got := calls.Load(); got < 2 || got > 4 {
		t.Fatalf("offline media fetch calls = %d over 15s, want backoff-throttled 2..4", got)
	}

	// Past the 3-minute retry window, tick fails the trigger visibly without partial delivery.
	advance(larkMediaRetryWindow)
	sp.tick(t.Context())
	sp.mu.Lock()
	stEnd := trig.Status
	refsEnd := len(trig.LarkMediaRefs)
	unavailEnd := trig.LarkMediaUnavailable
	sp.mu.Unlock()
	if stEnd != "failed" || refsEnd != 0 || !unavailEnd || len(pane.said) != 0 {
		t.Fatalf("after offline expiry: status=%q refs=%d unavail=%v said=%d", stEnd, refsEnd, unavailEnd, len(pane.said))
	}
}

func TestLarkMediaRefsWatchBatchAndDirectRulePrefetch(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)

	pngBytes := []byte("\x89PNG\r\n\x1a\nwatch-prefetch-img")
	fetchedKeys := make(chan string, 4)
	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(raw, &req)
		fetchedKeys <- req.Key
		return extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)}, nil
	})

	// 1. Direct pass-through rule (finishSemanticDecision) prefetches trigger LarkMediaRefs.
	directRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "直通规则预拉",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Target:  routerName,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "报错",
			"exec_mode":    watchExecModeLLM,
			"llm_prompt":   "处理报错",
			"reply_mode":   watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatalf("add direct watch: %v", err)
	}
	now := time.Now()
	directEv := IngressEvent{
		Channel: larkxID, ConvID: "dm-direct", Chat: "dm-direct", ChatName: "同事", ChatKind: "dm",
		Thread: larkSource + ":dm-direct", MsgID: "m-dir-1", MsgKey: "dm-direct:m-dir-1",
		Sender: "u_b", SenderName: "同事", Text: "报错截图", Live: true, At: now,
		InboxHref: "#/inbox/larkx/dm-direct",
		LarkReq:   &larkRequest{Actor: larkOwner},
		MediaRefs: []extproto.MediaRef{{ChatID: "dm-direct", MessageID: "m-dir-1", Kind: "image", Key: "img_direct_prefetch"}},
	}
	sp.finishSemanticDecision(*directRule, directEv, IngressSemanticResult{Verdict: watchActionWake, Summary: "直通命中"}, nil)
	select {
	case gotKey := <-fetchedKeys:
		if gotKey != "img_direct_prefetch" {
			t.Fatalf("direct watch prefetched key %q, want img_direct_prefetch", gotKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("direct pass-through watch trigger did not prefetch LarkMediaRefs")
	}

	// 2. Batch watch flush (flushDueWatchBatches) prefetches trigger LarkMediaRefs.
	batchRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "合批规则预拉",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Target:  routerName,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "合批",
			"exec_mode":    watchExecModeLLM,
			"llm_prompt":   "处理合批",
			"reply_mode":   watchReplyModeApproval,
		},
		WakePolicy: &WatchWakePolicy{
			Batch: WatchBatchPolicy{
				Mode:    watchBatchModeQuiet,
				Quiet:   "5s",
				MaxWait: "10s",
			},
		},
	})
	if err != nil {
		t.Fatalf("add batch watch: %v", err)
	}
	batchEv := IngressEvent{
		Channel: larkxID, ConvID: "dm-batch", Chat: "dm-batch", ChatName: "同事", ChatKind: "dm",
		Thread: larkSource + ":dm-batch", MsgID: "m-bat-1", MsgKey: "dm-batch:m-bat-1",
		Sender: "u_b", SenderName: "同事", Text: "合批带图", Live: true, At: now,
		InboxHref: "#/inbox/larkx/dm-batch",
		LarkReq:   &larkRequest{Actor: larkOwner},
		MediaRefs: []extproto.MediaRef{{ChatID: "dm-batch", MessageID: "m-bat-1", Kind: "image", Key: "img_batch_prefetch"}},
	}
	sp.finishSemanticDecision(*batchRule, batchEv, IngressSemanticResult{Verdict: watchActionWake, Summary: "入批"}, nil)
	if n, err := sp.flushDueWatchBatches(now.Add(15 * time.Second)); err != nil || n != 1 {
		t.Fatalf("flushDueWatchBatches = (%d, %v), want (1, nil)", n, err)
	}
	select {
	case gotKey := <-fetchedKeys:
		if gotKey != "img_batch_prefetch" {
			t.Fatalf("batch watch prefetched key %q, want img_batch_prefetch", gotKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("batch watch flush trigger did not prefetch LarkMediaRefs")
	}
	waitFor(t, "watch prefetch goroutines finished", func() bool {
		sp.mediaFetchMu.Lock()
		defer sp.mediaFetchMu.Unlock()
		return len(sp.mediaFetching) == 0
	})
}
