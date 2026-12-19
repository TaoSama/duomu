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
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	host.home = home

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
	sp, host, _ := newExtTestHub(t)
	hubHome := t.TempDir()
	t.Setenv("DUOMU_HOME", hubHome)
	host.home = hubHome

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
	sp.s.herdr.attach(&Machine{ID: "ext-node", Online: true, client: &http.Client{Transport: transport}})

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
	imgs, fls, unavail := sp.ensureTriggerMedia(t.Context(), trigID)
	if unavail || len(imgs) != 1 || len(fls) != 1 {
		t.Fatalf("ensureTriggerMedia = imgs:%v fls:%v unavail:%v, want 1 image + 1 file", imgs, fls, unavail)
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
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	host.home = home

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
	imgs, fls, unavail := sp.ensureTriggerMedia(t.Context(), trigs[0].ID)
	if unavail || len(imgs) != 1 || len(fls) != 0 {
		t.Fatalf("ensureTriggerMedia = imgs:%v fls:%v unavail:%v", imgs, fls, unavail)
	}
	if got, err := os.ReadFile(imgs[0]); err != nil || !bytes.Equal(got, jpeg) {
		t.Fatalf("fetched /aiq image mismatch: err=%v", err)
	}
}

func TestLarkMediaRefsSemanticWatchResolvesAsyncBeforeHook(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	host.home = home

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
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	host.home = home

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

	imgs1, _, unavail1 := sp.ensureTriggerMedia(t.Context(), "t-retry")
	if !unavail1 || len(imgs1) != 1 {
		t.Fatalf("first attempt = imgs:%v unavail:%v, want 1 img + unavail", imgs1, unavail1)
	}

	phase.Store(1)
	imgs2, _, unavail2 := sp.ensureTriggerMedia(t.Context(), "t-retry")
	if unavail2 || len(imgs2) != 2 {
		t.Fatalf("second attempt = imgs:%v unavail:%v, want 2 imgs + ok", imgs2, unavail2)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, ",") != "k1,k2,k2" {
		t.Fatalf("media calls = %v, want [k1 k2 k2] (k1 must not be re-downloaded)", calls)
	}
}

func TestInboxSaveBlobSkippedWhenNotKeptAndCleanedOnDuplicateOrIgnore(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	host.home = home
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
	sp, host, _ := newExtTestHub(t)
	home := t.TempDir()
	t.Setenv("DUOMU_HOME", home)
	host.home = home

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
