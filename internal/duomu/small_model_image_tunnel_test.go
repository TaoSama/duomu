package duomu

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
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

func writeNoisyPNG(t *testing.T, path string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var seed uint32 = 0x13579bdf
	for y := range h {
		for x := range w {
			seed = seed*1664525 + 1013904223
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(seed >> 24),
				G: uint8(seed >> 16),
				B: uint8(seed >> 8),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode noisy png: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write noisy png: %v", err)
	}
	return buf.Bytes()
}

func TestSmallModelPlanAImageBudgetAndMaxDim(t *testing.T) {
	dir := t.TempDir()

	// 1) High-resolution noisy PNG (>1024px and >128KB) must shrink to <=128KB and <=1024px.
	noisyPath := filepath.Join(dir, "noisy-1600x1200.png")
	rawNoisy := writeNoisyPNG(t, noisyPath, 1600, 1200)
	if len(rawNoisy) <= smallModelMaxImageRawBytes {
		t.Fatalf("noisy fixture = %d bytes, want > %d", len(rawNoisy), smallModelMaxImageRawBytes)
	}
	loaded, omitted := loadSmallModelImages(context.Background(), []string{noisyPath})
	if len(loaded) != 1 || omitted != 0 {
		t.Fatalf("noisy load: loaded=%d omitted=%d, want 1/0", len(loaded), omitted)
	}
	decodedNoisy, err := base64.StdEncoding.DecodeString(loaded[0].base64Data)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	if len(decodedNoisy) > smallModelMaxImageRawBytes {
		t.Fatalf("shrunk noisy image = %d bytes, want <= %d", len(decodedNoisy), smallModelMaxImageRawBytes)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(decodedNoisy))
	if err != nil {
		t.Fatalf("decode shrunk jpeg config: %v", err)
	}
	if cfg.Width > smallModelMaxImageDim || cfg.Height > smallModelMaxImageDim {
		t.Fatalf("shrunk noisy dims = %dx%d, want max edge <= %d", cfg.Width, cfg.Height, smallModelMaxImageDim)
	}

	// 2) Solid-color high-res PNG (<128KB raw, but >1024px wide) must still be resized to <=1024px.
	flatPath := filepath.Join(dir, "flat-2048x1024.png")
	flat := image.NewRGBA(image.Rect(0, 0, 2048, 1024))
	for y := range 1024 {
		for x := range 2048 {
			flat.SetRGBA(x, y, color.RGBA{R: 30, G: 120, B: 200, A: 255})
		}
	}
	var flatBuf bytes.Buffer
	if err := png.Encode(&flatBuf, flat); err != nil {
		t.Fatalf("encode flat png: %v", err)
	}
	if flatBuf.Len() >= smallModelMaxImageRawBytes {
		t.Fatalf("flat fixture = %d bytes, expected < %d to verify dimension-triggered shrink", flatBuf.Len(), smallModelMaxImageRawBytes)
	}
	if err := os.WriteFile(flatPath, flatBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write flat png: %v", err)
	}
	loadedFlat, omittedFlat := loadSmallModelImages(context.Background(), []string{flatPath})
	if len(loadedFlat) != 1 || omittedFlat != 0 {
		t.Fatalf("flat load: loaded=%d omitted=%d, want 1/0", len(loadedFlat), omittedFlat)
	}
	decodedFlat, err := base64.StdEncoding.DecodeString(loadedFlat[0].base64Data)
	if err != nil {
		t.Fatalf("decode flat base64: %v", err)
	}
	flatCfg, err := jpeg.DecodeConfig(bytes.NewReader(decodedFlat))
	if err != nil {
		t.Fatalf("decode flat jpeg config: %v", err)
	}
	if flatCfg.Width > smallModelMaxImageDim || flatCfg.Height > smallModelMaxImageDim {
		t.Fatalf("shrunk flat dims = %dx%d, want max edge <= %d", flatCfg.Width, flatCfg.Height, smallModelMaxImageDim)
	}
}

func TestSmallModelPlanASingleDecodeAcrossMultipleRulesAndOutsideTimeout(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{
				"content": `{"match":false,"reason":"no match"}`,
			}}},
		})
	}))
	defer upstream.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "gw-plan-a", Protocol: smallModelProtoOpenAIChat,
		BaseURL: upstream.URL, Models: []string{"vision-mini"}, DefaultModel: "vision-mini",
	})
	if err != nil {
		t.Fatal(err)
	}

	imgPath := filepath.Join(t.TempDir(), "msg.png")
	writeNoisyPNG(t, imgPath, 1400, 900)

	// Image prep takes 180ms while per-call model timeout is 120ms: must still
	// succeed because image prep runs outside classifyTO.
	h.smallModel.classifyTO = 120 * time.Millisecond
	var decodeCount atomic.Int32
	h.smallModel.loadImagesHook = func(ctx context.Context, paths []string) ([]smallModelImage, int) {
		decodeCount.Add(1)
		time.Sleep(180 * time.Millisecond)
		return loadSmallModelImages(ctx, paths)
	}

	ev := IngressEvent{
		Channel: larkxID,
		ConvID:  larkxID + ":oc_multi",
		Chat:    "oc_multi",
		ChatKind: "group",
		MsgID:   "om_multi",
		MsgKey:  "oc_multi:om_multi",
		Sender:  "ou_1",
		Text:    "[图片]",
		Images:  []string{imgPath},
	}

	const numRules = 5
	dispatches := make([]watchSemanticDispatch, 0, numRules)
	var errCount atomic.Int32
	for i := range numRules {
		rule := ExtWatchRule{
			ID:      "rule_multi_" + string(rune('a'+i)),
			Kind:    "rule",
			Name:    "rule-" + string(rune('a'+i)),
			Enabled: true,
			Action:  watchActionSemantic,
			Filter:  WatchFilter{Channel: larkxID, Scope: watchScopeGroup},
			Semantic: map[string]any{
				"provider_id":   p.ID,
				"model":         "vision-mini",
				"filter_prompt": "check image",
			},
		}
		dispatches = append(dispatches, watchSemanticDispatch{
			rule:  rule,
			event: ev,
			hook: func(ctx context.Context, r ExtWatchRule, e IngressEvent) (IngressSemanticResult, error) {
				res, callErr := h.smallModel.classify(ctx, r, e)
				if callErr != nil {
					errCount.Add(1)
				}
				return res, callErr
			},
		})
	}

	sp.dispatchIngressPostUnlock(false, false, dispatches)
	sp.semanticWg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("classify errors = %d, want 0 (image prep must not consume classifyTO)", errCount.Load())
	}
	if got := decodeCount.Load(); got != 1 {
		t.Fatalf("image decode/resize count = %d, want 1 across %d rules", got, numRules)
	}
	if got := upstreamCalls.Load(); got != numRules {
		t.Fatalf("upstream calls = %d, want %d", got, numRules)
	}
}

func TestSmallModelPlanAImageConcurrencyCappedAndTextNotStarved(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	imgRelease := make(chan struct{})
	imgEntered := make(chan struct{}, 6)
	var imgInFlight, imgMaxInFlight atomic.Int32
	textDone := make(chan struct{}, 4)

	makeRule := func(id string) ExtWatchRule {
		return ExtWatchRule{
			ID:      id,
			Kind:    "rule",
			Name:    id,
			Enabled: true,
			Action:  watchActionSemantic,
			Filter:  WatchFilter{Channel: larkxID, Scope: watchScopeGroup},
			Semantic: map[string]any{
				"provider_id":   "prov_conc",
				"model":         "m1",
				"filter_prompt": "check",
			},
		}
	}

	for i := range 4 {
		ev := IngressEvent{
			Channel: larkxID, ChatKind: "group", Chat: "oc_1",
			MsgID:  "om_img_" + string(rune('a'+i)),
			MsgKey: "oc_1:om_img_" + string(rune('a'+i)),
			Images: []string{"/tmp/fake.png"},
		}
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{{
			rule:  makeRule("img_" + string(rune('a'+i))),
			event: ev,
			hook: func(ctx context.Context, r ExtWatchRule, e IngressEvent) (IngressSemanticResult, error) {
				cur := imgInFlight.Add(1)
				for {
					prev := imgMaxInFlight.Load()
					if cur <= prev || imgMaxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				imgEntered <- struct{}{}
				<-imgRelease
				imgInFlight.Add(-1)
				return IngressSemanticResult{Verdict: watchActionIgnore}, nil
			},
		}})
	}

	// Wait for 2 image evaluations to be in flight.
	for range 2 {
		select {
		case <-imgEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for 2 image evaluations to enter")
		}
	}
	// Brief wait to ensure no 3rd image evaluation enters while 2 are active.
	time.Sleep(50 * time.Millisecond)
	if got := imgMaxInFlight.Load(); got != watchSemanticImageMaxConc {
		close(imgRelease)
		t.Fatalf("image concurrency = %d, want <= %d", got, watchSemanticImageMaxConc)
	}

	// Now dispatch 2 text-only evaluations while the 2 image evaluations remain blocked.
	for i := range 2 {
		ev := IngressEvent{
			Channel: larkxID, ChatKind: "group", Chat: "oc_1",
			MsgID:  "om_txt_" + string(rune('a'+i)),
			MsgKey: "oc_1:om_txt_" + string(rune('a'+i)),
			Text:   "plain text",
		}
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{{
			rule:  makeRule("txt_" + string(rune('a'+i))),
			event: ev,
			hook: func(ctx context.Context, r ExtWatchRule, e IngressEvent) (IngressSemanticResult, error) {
				textDone <- struct{}{}
				return IngressSemanticResult{Verdict: watchActionIgnore}, nil
			},
		}})
	}

	for range 2 {
		select {
		case <-textDone:
		case <-time.After(2 * time.Second):
			close(imgRelease)
			t.Fatal("text-only semantic rules were starved by active image evaluations")
		}
	}

	close(imgRelease)
	sp.semanticWg.Wait()

	if got := imgMaxInFlight.Load(); got > watchSemanticImageMaxConc {
		t.Fatalf("peak image concurrency = %d, want <= %d", got, watchSemanticImageMaxConc)
	}
}

func TestSmallModelPlanBSameMachineLocalMediaCacheAndSymlinkSecurity(t *testing.T) {
	// Set up symlinked node data dir (mimics /home/user -> /mnt/data/home/user).
	realBase := t.TempDir()
	linkBase := t.TempDir()
	symlinkDataDir := filepath.Join(linkBase, "duomu-data")
	if err := os.Symlink(realBase, symlinkDataDir); err != nil {
		t.Fatalf("symlink data dir: %v", err)
	}
	cacheDir := filepath.Join(extDir(realBase, larkxID), "data", "media-cache")
	hexName := strings.Repeat("a", 64)
	realImgPath := filepath.Join(cacheDir, hexName)
	writeNoisyPNG(t, realImgPath, 1500, 1000)
	symlinkImgPath := filepath.Join(extDir(symlinkDataDir, larkxID), "data", "media-cache", hexName)

	// Create an outside file and an escaping symlink inside media-cache.
	outsidePath := filepath.Join(t.TempDir(), "outside.png")
	writeNoisyPNG(t, outsidePath, 64, 64)
	escapeLink := filepath.Join(cacheDir, strings.Repeat("b", 64))
	if err := os.Symlink(outsidePath, escapeLink); err != nil {
		t.Fatalf("create escape symlink: %v", err)
	}
	danglingLink := filepath.Join(cacheDir, strings.Repeat("c", 64))
	if err := os.Symlink(filepath.Join(t.TempDir(), "does-not-exist.png"), danglingLink); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}

	// Capture upstream bodies per protocol and tunnel payloads received by node.
	var mu sync.Mutex
	var tunnelPayloads []smallModelNodeRequest
	var upstreamImageCounts []int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		imgCount := 0
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			msgs, _ := body["messages"].([]any)
			last, _ := msgs[len(msgs)-1].(map[string]any)
			parts, _ := last["content"].([]any)
			for _, part := range parts {
				if m, _ := part.(map[string]any); m["type"] == "image_url" {
					imgCount++
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{
				"content": `{"match":true,"reason":"chat vision ok"}`,
			}}}})
		case strings.HasSuffix(r.URL.Path, "/responses"):
			inp, _ := body["input"].([]any)
			first, _ := inp[0].(map[string]any)
			parts, _ := first["content"].([]any)
			for _, part := range parts {
				if m, _ := part.(map[string]any); m["type"] == "input_image" {
					imgCount++
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"output_text": `{"match":true,"reason":"responses vision ok"}`})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			msgs, _ := body["messages"].([]any)
			last, _ := msgs[len(msgs)-1].(map[string]any)
			parts, _ := last["content"].([]any)
			for _, part := range parts {
				if m, _ := part.(map[string]any); m["type"] == "image" {
					imgCount++
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"match":true,"reason":"anthropic vision ok"}`}}})
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		mu.Lock()
		upstreamImageCounts = append(upstreamImageCounts, imgCount)
		mu.Unlock()
	}))
	defer upstream.Close()

	nodeSrv := &Server{node: true, home: symlinkDataDir, dataDir: symlinkDataDir}
	nodeRoutes := nodeSrv.NodeRoutes()
	inspectedRoutes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == smallModelNodeHTTPPath {
			raw, _ := io.ReadAll(r.Body)
			var req smallModelNodeRequest
			if json.Unmarshal(raw, &req) == nil {
				mu.Lock()
				tunnelPayloads = append(tunnelPayloads, req)
				mu.Unlock()
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		nodeRoutes.ServeHTTP(w, r)
	})

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	hub, machine := remoteNode(t, nil, inspectedRoutes, false)
	machine.smallModelLocalImages = true
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	// 1) Verify all 3 protocols read symlinked media-cache locally with zero base64 over tunnel.
	for _, proto := range []string{smallModelProtoOpenAIChat, smallModelProtoOpenAIResponses, smallModelProtoAnthropicMessages} {
		p, err := h.smallModel.upsertProvider(SmallModelUpsert{
			Name: "node-" + proto, Protocol: proto,
			BaseURL: upstream.URL + "/v1", Models: []string{"m-vision"}, DefaultModel: "m-vision",
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := h.smallModel.classify(context.Background(), ExtWatchRule{
			ID: "r_" + proto, Name: proto, Semantic: map[string]any{
				"provider_id": p.ID, "model": "m-vision", "filter_prompt": "check image",
			},
		}, IngressEvent{
			Channel:          larkxID,
			Text:             "[图片]",
			nodeImageMachine: machine.ID,
			nodeImages:       []string{symlinkImgPath},
		})
		if err != nil || res.Verdict != watchActionWake {
			t.Fatalf("%s local image classify failed: res=%+v err=%v", proto, res, err)
		}
	}

	mu.Lock()
	if len(tunnelPayloads) != 3 || len(upstreamImageCounts) != 3 {
		mu.Unlock()
		t.Fatalf("tunnelPayloads=%d upstreamImageCounts=%d, want 3/3", len(tunnelPayloads), len(upstreamImageCounts))
	}
	for i, tp := range tunnelPayloads {
		if strings.Contains(string(tp.Body), "data:image/") || strings.Contains(string(tp.Body), `"base64"`) {
			mu.Unlock()
			t.Fatalf("tunnel payload %d carried base64 image data across Hub->Node tunnel!", i)
		}
		if len(tp.LocalImagePaths) != 1 || tp.LocalImagePaths[0] != symlinkImgPath {
			mu.Unlock()
			t.Fatalf("tunnel payload %d local_image_paths = %v, want [%s]", i, tp.LocalImagePaths, symlinkImgPath)
		}
		if upstreamImageCounts[i] != 1 {
			mu.Unlock()
			t.Fatalf("upstream call %d received %d images, want 1", i, upstreamImageCounts[i])
		}
	}
	mu.Unlock()

	// 2) Security checks: traversal, escaping symlink, and dangling symlink must all be rejected (HTTP 400).
	for _, bad := range []struct {
		name string
		path string
	}{
		{"dotdot_traversal", filepath.Join(cacheDir, "..", "..", "..", "outside.png")},
		{"outside_abs", outsidePath},
		{"symlink_escape", escapeLink},
		{"dangling_symlink", danglingLink},
		{"relative_path", "media-cache/" + hexName},
	} {
		t.Run(bad.name, func(t *testing.T) {
			reqBody, _ := json.Marshal(smallModelNodeRequest{
				Method:          http.MethodPost,
				URL:             upstream.URL + "/v1/chat/completions",
				Protocol:        smallModelProtoOpenAIChat,
				Body:            []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
				LocalImagePaths: []string{bad.path},
			})
			rec := httptest.NewRecorder()
			nodeRoutes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, smallModelNodeHTTPPath, bytes.NewReader(reqBody)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, body = %s, want 400", bad.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestSmallModelPlanBFallbackOnMissingCacheAndCrossMachine(t *testing.T) {
	realBase := t.TempDir()
	cacheDir := filepath.Join(extDir(realBase, larkxID), "data", "media-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	missingPath := filepath.Join(cacheDir, strings.Repeat("d", 64))

	// 1) Node returns LocalImageFallback=true for a missing (pruned) file inside media-cache.
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{
			"content": `{"match":false,"reason":"fallback ok"}`,
		}}}})
	}))
	defer upstream.Close()

	nodeSrv := &Server{node: true, home: realBase, dataDir: realBase}
	nodeRoutes := nodeSrv.NodeRoutes()
	reqBody, _ := json.Marshal(smallModelNodeRequest{
		Method:          http.MethodPost,
		URL:             upstream.URL + "/v1/chat/completions",
		Protocol:        smallModelProtoOpenAIChat,
		Body:            []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
		LocalImagePaths: []string{missingPath},
	})
	rec := httptest.NewRecorder()
	nodeRoutes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, smallModelNodeHTTPPath, bytes.NewReader(reqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("missing file status = %d, want 200 with local_image_fallback", rec.Code)
	}
	var nodeResp smallModelNodeResponse
	if err := json.NewDecoder(rec.Body).Decode(&nodeResp); err != nil {
		t.Fatal(err)
	}
	if !nodeResp.LocalImageFallback || upstreamCalls.Load() != 0 {
		t.Fatalf("missing file resp = %+v upstreamCalls = %d, want LocalImageFallback=true and 0 upstream calls", nodeResp, upstreamCalls.Load())
	}

	// 2) Full Hub fallback path: missing file on node -> Hub falls back smoothly and succeeds
	//    with zero alert failures recorded.
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	hub, machine := remoteNode(t, nil, nodeRoutes, false)
	machine.smallModelLocalImages = true
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "fallback-gw", Protocol: smallModelProtoOpenAIChat,
		BaseURL: upstream.URL + "/v1", Models: []string{"m-fb"}, DefaultModel: "m-fb",
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := h.smallModel.classify(context.Background(), ExtWatchRule{
		ID: "r_fb", Name: "fb rule", Semantic: map[string]any{
			"provider_id": p.ID, "model": "m-fb", "filter_prompt": "check",
		},
	}, IngressEvent{
		Channel:          larkxID,
		Text:             "[图片]",
		nodeImageMachine: machine.ID,
		nodeImages:       []string{missingPath},
		nodeImageRefs:    []extproto.MediaRef{{Kind: "image", ChatID: "oc_1", MessageID: "om_1", Key: "img_1"}},
		smallModelImages: &smallModelImageCache{},
	})
	if err != nil || res.Verdict != watchActionIgnore {
		t.Fatalf("missing local file fallback classify failed: res=%+v err=%v", res, err)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstreamCalls = %d, want 1 after fallback", upstreamCalls.Load())
	}
	if views := sp.resourceAlertViews(sp.now()); len(views) != 0 {
		t.Fatalf("fallback must not trigger alerts, got %+v", views)
	}

	// 3) Cross-machine fallback: nodeImages belong to "other-node", execution is on machine.ID ->
	//    must skip node-local path and run Plan A fallback cleanly.
	var sawLocalPaths atomic.Int32
	checkRoutes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == smallModelNodeHTTPPath {
			raw, _ := io.ReadAll(r.Body)
			var in smallModelNodeRequest
			if json.Unmarshal(raw, &in) == nil && len(in.LocalImagePaths) > 0 {
				sawLocalPaths.Add(1)
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		nodeRoutes.ServeHTTP(w, r)
	})
	hub2, machine2 := remoteNode(t, nil, checkRoutes, false)
	machine2.smallModelLocalImages = true
	sp.s.herdr = hub2
	setSmallModelTestRuntime(h, larkxID, machine2.ID, true, true)

	_, err = h.smallModel.classify(context.Background(), ExtWatchRule{
		ID: "r_cross", Name: "cross rule", Semantic: map[string]any{
			"provider_id": p.ID, "model": "m-fb", "filter_prompt": "check",
		},
	}, IngressEvent{
		Channel:          larkxID,
		Text:             "[图片]",
		nodeImageMachine: "different-node",
		nodeImages:       []string{missingPath},
		nodeImageRefs:    []extproto.MediaRef{{Kind: "image", ChatID: "oc_1", MessageID: "om_2", Key: "img_2"}},
		smallModelImages: &smallModelImageCache{},
	})
	if err != nil {
		t.Fatalf("cross-machine fallback failed: %v", err)
	}
	if sawLocalPaths.Load() != 0 {
		t.Fatalf("cross-machine call sent LocalImagePaths=%d times, want 0", sawLocalPaths.Load())
	}
}

func TestSmallModelPlanCTunnelErrorsDistinctFromModelFailureAndRecovery(t *testing.T) {
	base := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	sp, h, cur := setupSmallModelAlertHub(t, base)
	ps := withPush(t, sp)

	// 1) Simulate node tunnel disconnect (EOF / closed connection) via remoteNode whose handler
	//    hijacks and abruptly closes the connection.
	dropHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "closed", http.StatusBadGateway)
	})
	hub, machine := remoteNode(t, nil, dropHandler, false)
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "gw-tunnel", Protocol: smallModelProtoOpenAIChat,
		BaseURL: "http://small-model-upstream.invalid/v1", Models: []string{"mini-t"}, DefaultModel: "mini-t",
	})
	if err != nil {
		t.Fatal(err)
	}
	rule := addAlertTestSemanticRule(t, sp, "图片监听", p.ID, "mini-t")
	ev := IngressEvent{Channel: larkxID, ChatKind: "group", Chat: "c1", Sender: "u1", Text: "hi"}

	// 3 consecutive tunnel drops must raise small_model_tunnel (warn), NEVER small_model_fail!
	for i := range 3 {
		*cur = base.Add(time.Duration(i) * time.Minute)
		if _, err := h.smallModel.classify(context.Background(), rule, ev); err == nil {
			t.Fatalf("tunnel drop call %d unexpectedly succeeded", i+1)
		}
	}

	views := sp.resourceAlertViews(*cur)
	if len(views) != 1 {
		t.Fatalf("resourceAlertViews = %+v, want 1 tunnel alert", views)
	}
	v := views[0]
	if v.Kind != smallModelTunnelAlertKind || v.Severity != "warn" || v.MachineID != machine.ID {
		t.Fatalf("unexpected tunnel alert view: %+v", v)
	}
	if strings.Contains(v.Summary, "小模型调用失败") {
		t.Fatalf("tunnel alert mislabeled as model failure: %q", v.Summary)
	}
	if !strings.Contains(v.Reason, "节点隧道断连") || !strings.Contains(v.Reason, "无需更换模型") {
		t.Fatalf("tunnel alert reason missing expected guidance: %q", v.Reason)
	}

	// Push notification and Lark card must NOT include smallModelSwitchHash / "去换模型"
	// (defaulting instead to the alert log deep link).
	sp.sendNotificationsForce(true)
	notes := waitPushNotes(t, ps, 1)
	if notes[0].Hash == smallModelSwitchHash {
		t.Errorf("tunnel push hash = %q, must not link to switch-model", notes[0].Hash)
	}
	if notes[0].Hash != "#/auto/events/logs?cat=alert" {
		t.Errorf("tunnel push hash = %q, want alert logs deep link", notes[0].Hash)
	}
	card := larkCard([]notice{{
		tone:     "error",
		text:     notes[0].Body,
		alertTag: notes[0].Tag,
	}}, "http://hub.example:7788/#/collie")
	if strings.Contains(card, "去换模型") {
		t.Errorf("tunnel lark card must not show switch-model button: %s", card)
	}

	// Activity log must record small_model_tunnel, NOT small_model_fail.
	var tunnelLogs, modelFailLogs int
	for _, row := range activityRows(t, sp.db) {
		switch row.Kind {
		case smallModelTunnelAlertLogFail:
			tunnelLogs++
		case smallModelAlertLogFail:
			modelFailLogs++
		}
	}
	if tunnelLogs != 1 || modelFailLogs != 0 {
		t.Fatalf("activity logs: tunnel=%d modelFail=%d, want 1/0", tunnelLogs, modelFailLogs)
	}

	// Mute endpoint must support small_model_tunnel.
	muteRec := httptest.NewRecorder()
	muteReq := httptest.NewRequest(http.MethodPost, "/api/super/resource-alert/mute",
		strings.NewReader(`{"machine_id":"`+machine.ID+`","kind":"small_model_tunnel"}`))
	sp.s.superMuteResourceAlert(muteRec, muteReq)
	if muteRec.Code != http.StatusOK {
		t.Fatalf("mute small_model_tunnel status = %d, body = %s", muteRec.Code, muteRec.Body.String())
	}

	// 2) Upstream timeout inside a healthy node must still classify as smallModelCallTimeout
	//    (and raise small_model_fail, NOT small_model_tunnel).
	slowUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slowUpstream.Close()

	healthyNode := &Server{node: true, home: t.TempDir(), dataDir: t.TempDir()}
	healthyHub, healthyMachine := remoteNode(t, nil, healthyNode.NodeRoutes(), false)
	healthyMachine.smallModelLocalImages = true
	sp.s.herdr = healthyHub
	setSmallModelTestRuntime(h, larkxID, healthyMachine.ID, true, true)
	h.smallModel.classifyTO = 150 * time.Millisecond
	pSlow, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "gw-slow", Protocol: smallModelProtoOpenAIChat,
		BaseURL: slowUpstream.URL + "/v1", Models: []string{"slow-mini"}, DefaultModel: "slow-mini",
	})
	if err != nil {
		t.Fatal(err)
	}
	slowRule := addAlertTestSemanticRule(t, sp, "慢上游规则", pSlow.ID, "slow-mini")
	for i := range 3 {
		*cur = base.Add(time.Duration(10+i) * time.Minute)
		if _, err := h.smallModel.classify(context.Background(), slowRule, ev); err == nil {
			t.Fatalf("slow upstream call %d unexpectedly succeeded", i+1)
		}
	}

	// Now both alerts exist independently: tunnel alert for machine + model fail for gw-slow!
	// Wait: remoteNode reuses machine ID "mac", so the 3 node responses from healthyNode
	// also proved the tunnel to "mac" is healthy and recovered the tunnel alert!
	views = sp.resourceAlertViews(*cur)
	var sawModelFail, sawTunnel bool
	for _, item := range views {
		if item.Kind == smallModelAlertKind && strings.Contains(item.Summary, "gw-slow") {
			sawModelFail = true
		}
		if item.Kind == smallModelTunnelAlertKind {
			sawTunnel = true
		}
	}
	if !sawModelFail {
		t.Fatalf("expected small_model_fail alert for upstream timeout, got %+v", views)
	}
	if sawTunnel {
		t.Fatalf("tunnel alert should have cleared after 3 successful node round-trips, got %+v", views)
	}

	// Verify small_model_tunnel_ok recovery log was recorded.
	var tunnelOKLogs int
	for _, row := range activityRows(t, sp.db) {
		if row.Kind == smallModelTunnelAlertLogOK {
			tunnelOKLogs++
		}
	}
	if tunnelOKLogs != 1 {
		t.Fatalf("small_model_tunnel_ok logs = %d, want 1", tunnelOKLogs)
	}

	// 3) Verify tunnel timeout classification directly.
	tunnelTimeoutErr := smallModelNodeTunnelError(context.DeadlineExceeded, "node-x", "", "")
	if m, fail, ok := isSmallModelTunnelFailure(tunnelTimeoutErr); !ok || m != "node-x" || fail != smallModelCallTunnelTimeout {
		t.Fatalf("tunnel timeout classification = (%q, %d, %v), want (node-x, %d, true)", m, fail, ok, smallModelCallTunnelTimeout)
	}
	if got := summarizeSmallModelErrorForNotice(tunnelTimeoutErr, "", ""); got != "节点隧道超时" {
		t.Fatalf("tunnel timeout notice summary = %q, want 节点隧道超时", got)
	}
	// Context canceled alone must remain ignored, not a tunnel failure.
	if _, _, ok := isSmallModelTunnelFailure(smallModelNodeTunnelError(errors.Join(context.Canceled), "node-x", "", "")); ok {
		t.Fatal("context.Canceled must not be classified as a tunnel failure")
	}
}

func TestSmallModelPlanBSemanticMediaResolveSkipsNodeDownload(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)

	var fileDownloads atomic.Int32
	nodeAPI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/file" {
			fileDownloads.Add(1)
			http.Error(w, "should not download image bytes across tunnel", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	})
	hub, machine := remoteNode(t, nil, nodeAPI, false)
	machine.smallModelLocalImages = true
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	cachePath := filepath.Join("/data/duomu/ext", larkxID, "data", "media-cache", strings.Repeat("e", 64))
	attachFakeLarkxMediaPeer(t, h, machine.ID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrInternal, "unexpected %s", method)
		}
		return extproto.Blob{Path: cachePath, Mime: "image/png", Size: 600 << 10}, nil
	})

	ref := extproto.MediaRef{ChatID: "oc_1", MessageID: "om_1", Kind: "image", Key: "img_v3_1"}
	ev := IngressEvent{
		Channel:   larkxID,
		MediaRefs: []extproto.MediaRef{ref},
	}
	sp.resolveIngressEventMediaForSemantic(context.Background(), &ev)

	if fileDownloads.Load() != 0 {
		t.Fatalf("/api/file called %d times, want 0 (must skip Hop 1 image download)", fileDownloads.Load())
	}
	if len(ev.Images) != 0 {
		t.Fatalf("ev.Images = %v, want empty (image stays on node)", ev.Images)
	}
	if ev.nodeImageMachine != machine.ID || len(ev.nodeImages) != 1 || ev.nodeImages[0] != cachePath {
		t.Fatalf("node images = (%q, %v), want (%q, [%q])", ev.nodeImageMachine, ev.nodeImages, machine.ID, cachePath)
	}
	if len(ev.MediaRefs) != 1 || ev.MediaRefs[0] != ref {
		t.Fatalf("ev.MediaRefs = %+v, want deferred ref preserved for downstream wake trigger", ev.MediaRefs)
	}
}

// buildSolidVP8LWebP builds a minimal valid lossless WebP (VP8L) of dimensions
// w x h filled with a single solid RGBA color using 1-symbol prefix trees.
func buildSolidVP8LWebP(w, h int, c color.RGBA) []byte {
	var bits uint64
	var nbits uint
	var payload []byte
	writeBits := func(val uint64, n uint) {
		bits |= val << nbits
		nbits += n
		for nbits >= 8 {
			payload = append(payload, byte(bits&0xff))
			bits >>= 8
			nbits -= 8
		}
	}
	// VP8L signature + 28-bit header (width-1:14, height-1:14, alpha:1, version:3).
	payload = append(payload, 0x2f)
	hdr := uint32((w-1)&0x3fff) | (uint32((h-1)&0x3fff) << 14)
	payload = append(payload, byte(hdr), byte(hdr>>8), byte(hdr>>16), byte(hdr>>24))
	// No transform (0), no color cache (0), no meta prefix codes (0).
	writeBits(0, 1)
	writeBits(0, 1)
	writeBits(0, 1)
	// Five 1-symbol simple prefix trees: green, red, blue, alpha, distance.
	for _, sym := range []byte{c.G, c.R, c.B, c.A, 0} {
		writeBits(1, 1) // is_simple = 1
		writeBits(0, 1) // num_symbols - 1 = 0 (1 symbol)
		writeBits(1, 1) // is_first_8bits = 1
		writeBits(uint64(sym), 8)
	}
	if nbits > 0 {
		payload = append(payload, byte(bits&0xff))
	}
	chunkSize := uint32(len(payload))
	padded := payload
	if len(padded)%2 == 1 {
		padded = append(padded, 0)
	}
	riffSize := uint32(4 + 8 + len(padded))
	var out bytes.Buffer
	out.WriteString("RIFF")
	out.Write([]byte{byte(riffSize), byte(riffSize >> 8), byte(riffSize >> 16), byte(riffSize >> 24)})
	out.WriteString("WEBP")
	out.WriteString("VP8L")
	out.Write([]byte{byte(chunkSize), byte(chunkSize >> 8), byte(chunkSize >> 16), byte(chunkSize >> 24)})
	out.Write(padded)
	return out.Bytes()
}

func TestSmallModelR1P1WebPExceeding1024pxShrunkOnHubAndNode(t *testing.T) {
	webpBytes := buildSolidVP8LWebP(2048, 1024, color.RGBA{R: 40, G: 130, B: 210, A: 255})
	if len(webpBytes) >= smallModelMaxImageRawBytes {
		t.Fatalf("webp fixture size = %d, expected tiny file < %d", len(webpBytes), smallModelMaxImageRawBytes)
	}
	if got := detectSmallModelImageMIME(webpBytes); got != "image/webp" {
		t.Fatalf("detectSmallModelImageMIME = %q, want image/webp", got)
	}

	// 1) Hub path must decode and resize 2048x1024 WebP down to <=1024px JPEG.
	dataDir := t.TempDir()
	cacheDir := filepath.Join(extDir(dataDir, larkxID), "data", "media-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	webpPath := filepath.Join(cacheDir, strings.Repeat("f", 64))
	if err := os.WriteFile(webpPath, webpBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	assertShrunk := func(label string, img smallModelImage) {
		t.Helper()
		if img.mime != "image/jpeg" {
			t.Fatalf("%s: mime = %q, want image/jpeg", label, img.mime)
		}
		raw, err := base64.StdEncoding.DecodeString(img.base64Data)
		if err != nil {
			t.Fatalf("%s: decode base64: %v", label, err)
		}
		if len(raw) > smallModelMaxImageRawBytes {
			t.Fatalf("%s: size = %d, want <= %d", label, len(raw), smallModelMaxImageRawBytes)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: jpeg.DecodeConfig: %v", label, err)
		}
		if cfg.Width > smallModelMaxImageDim || cfg.Height > smallModelMaxImageDim {
			t.Fatalf("%s: dims = %dx%d, want max edge <= %d", label, cfg.Width, cfg.Height, smallModelMaxImageDim)
		}
	}

	hubLoaded, hubOmitted := loadSmallModelImages(context.Background(), []string{webpPath})
	if len(hubLoaded) != 1 || hubOmitted != 0 {
		t.Fatalf("hub webp load = (%d, %d), want (1, 0)", len(hubLoaded), hubOmitted)
	}
	assertShrunk("hub", hubLoaded[0])

	// 2) Node local media-cache path must also resize 2048x1024 WebP down to <=1024px JPEG.
	nodeHost := &smallModelHost{nodeDataDir: dataDir}
	nodeLoaded, fallback, err := nodeHost.loadNodeLocalImages(context.Background(), []string{webpPath}, 0)
	if err != nil || fallback || len(nodeLoaded) != 1 {
		t.Fatalf("node webp load = (len=%d, fallback=%v, err=%v), want (1, false, nil)", len(nodeLoaded), fallback, err)
	}
	assertShrunk("node", nodeLoaded[0])

	// 3) Malformed WebP header must be rejected rather than passed through unchecked.
	badWebP := []byte("RIFF\x10\x00\x00\x00WEBPVP8 \x04\x00\x00\x00\x00\x00\x00\x00")
	if _, _, ok := prepareSmallModelImageData(badWebP, smallModelMaxImageRawBytes, smallModelMaxImageRawBytes); ok {
		t.Fatal("malformed WebP must be rejected, not passed through")
	}
}

func TestSmallModelR1P2MixedHubAndNodeImagesPreservedAcrossPaths(t *testing.T) {
	realBase := t.TempDir()
	cacheDir := filepath.Join(extDir(realBase, larkxID), "data", "media-cache")
	hubImgPath := filepath.Join(t.TempDir(), "hub-img.png")
	writeNoisyPNG(t, hubImgPath, 400, 300)
	nodeHex := strings.Repeat("1", 64)
	nodeImgPath := filepath.Join(cacheDir, nodeHex)
	nodeImgBytes := writeNoisyPNG(t, nodeImgPath, 500, 400)

	var mu sync.Mutex
	var gotCounts []int
	var gotPrompts []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		imgCount := 0
		var promptText string
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			msgs, _ := body["messages"].([]any)
			last, _ := msgs[len(msgs)-1].(map[string]any)
			parts, _ := last["content"].([]any)
			for _, part := range parts {
				m, _ := part.(map[string]any)
				if m["type"] == "image_url" {
					imgCount++
				} else if m["type"] == "text" {
					promptText, _ = m["text"].(string)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{
				"content": `{"match":true,"reason":"mixed chat ok"}`,
			}}}})
		case strings.HasSuffix(r.URL.Path, "/responses"):
			inp, _ := body["input"].([]any)
			first, _ := inp[0].(map[string]any)
			parts, _ := first["content"].([]any)
			for _, part := range parts {
				m, _ := part.(map[string]any)
				if m["type"] == "input_image" {
					imgCount++
				} else if m["type"] == "input_text" {
					promptText, _ = m["text"].(string)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"output_text": `{"match":true,"reason":"mixed responses ok"}`})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			msgs, _ := body["messages"].([]any)
			last, _ := msgs[len(msgs)-1].(map[string]any)
			parts, _ := last["content"].([]any)
			for _, part := range parts {
				m, _ := part.(map[string]any)
				if m["type"] == "image" {
					imgCount++
				} else if m["type"] == "text" {
					promptText, _ = m["text"].(string)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"match":true,"reason":"mixed anthropic ok"}`}}})
		}
		mu.Lock()
		gotCounts = append(gotCounts, imgCount)
		gotPrompts = append(gotPrompts, promptText)
		mu.Unlock()
	}))
	defer upstream.Close()

	nodeSrv := &Server{node: true, home: realBase, dataDir: realBase}
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	hub, machine := remoteNode(t, nil, nodeSrv.NodeRoutes(), false)
	machine.smallModelLocalImages = true
	machine.smallModelMixedImages = true
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	// 1) Same-machine mixed Hub + Node images across all 3 protocols: model receives both 2 images
	//    and prompt reports "- images: 2".
	for _, proto := range []string{smallModelProtoOpenAIChat, smallModelProtoOpenAIResponses, smallModelProtoAnthropicMessages} {
		p, err := h.smallModel.upsertProvider(SmallModelUpsert{
			Name: "mixed-" + proto, Protocol: proto,
			BaseURL: upstream.URL + "/v1", Models: []string{"m-mix"}, DefaultModel: "m-mix",
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := h.smallModel.classify(context.Background(), ExtWatchRule{
			ID: "r_mix_" + proto, Name: proto, Semantic: map[string]any{
				"provider_id": p.ID, "model": "m-mix", "filter_prompt": "check both images",
			},
		}, IngressEvent{
			Channel:          larkxID,
			Text:             "[图片]",
			Images:           []string{hubImgPath},
			nodeImageMachine: machine.ID,
			nodeImages:       []string{nodeImgPath},
			smallModelImages: &smallModelImageCache{},
		})
		if err != nil || res.Verdict != watchActionWake {
			t.Fatalf("%s mixed classify failed: res=%+v err=%v", proto, res, err)
		}
	}

	// 2) Mixed Hub + missing Node cache -> real fallback fetch via larkx peer pulls the missing
	//    image onto Hub and delivers BOTH 2 images to upstream.
	missingNodePath := filepath.Join(cacheDir, strings.Repeat("2", 64))
	attachFakeLarkxMediaPeer(t, h, machine.ID, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrInternal, "unexpected %s", method)
		}
		return extproto.Blob{
			Data: base64.StdEncoding.EncodeToString(nodeImgBytes),
			Mime: "image/png",
			Size: int64(len(nodeImgBytes)),
		}, nil
	})
	pChat, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "mixed-fb", Protocol: smallModelProtoOpenAIChat,
		BaseURL: upstream.URL + "/v1", Models: []string{"m-mix"}, DefaultModel: "m-mix",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.smallModel.classify(context.Background(), ExtWatchRule{
		ID: "r_mix_fb", Name: "mix-fb", Semantic: map[string]any{
			"provider_id": pChat.ID, "model": "m-mix", "filter_prompt": "check fallback",
		},
	}, IngressEvent{
		Channel:          larkxID,
		Text:             "[图片]",
		Images:           []string{hubImgPath},
		nodeImageMachine: machine.ID,
		nodeImages:       []string{missingNodePath},
		nodeImageRefs:    []extproto.MediaRef{{Kind: "image", ChatID: "oc_1", MessageID: "om_fb", Key: "img_fb"}},
		smallModelImages: &smallModelImageCache{},
	})
	if err != nil || res.Verdict != watchActionWake {
		t.Fatalf("mixed fallback classify failed: res=%+v err=%v", res, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotCounts) != 4 {
		t.Fatalf("upstream calls = %d, want 4", len(gotCounts))
	}
	for i, n := range gotCounts {
		if n != 2 {
			t.Fatalf("call %d received %d images, want 2", i, n)
		}
		if !strings.Contains(gotPrompts[i], "- images: 2\n") {
			t.Fatalf("call %d prompt missing '- images: 2': %s", i, gotPrompts[i])
		}
	}
}

func TestSmallModelR1P3OldNodeSlowUpstreamAndNewNodePrepTimeoutAttribution(t *testing.T) {
	base := time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)

	// 1) Old-protocol node (smallModelLocalImages == false, ignores timeout_ms) forwarding to
	//    slow upstream must classify timeout as small_model_fail, NEVER small_model_tunnel.
	t.Run("old_node_slow_upstream_not_blamed_on_tunnel", func(t *testing.T) {
		sp, h, cur := setupSmallModelAlertHub(t, base)
		oldNodeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Legacy node ignores timeout_ms and blocks until client cancels.
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		})
		hub, machine := remoteNode(t, nil, oldNodeHandler, false)
		machine.smallModelLocalImages = false // old node
		sp.s.herdr = hub
		setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)
		h.smallModel.classifyTO = 80 * time.Millisecond

		p, err := h.smallModel.upsertProvider(SmallModelUpsert{
			Name: "old-node-gw", Protocol: smallModelProtoOpenAIChat,
			BaseURL: "http://slow-upstream.invalid/v1", Models: []string{"m-old"}, DefaultModel: "m-old",
		})
		if err != nil {
			t.Fatal(err)
		}
		rule := addAlertTestSemanticRule(t, sp, "旧节点规则", p.ID, "m-old")
		ev := IngressEvent{Channel: larkxID, ChatKind: "group", Chat: "c1", Sender: "u1", Text: "hi"}
		for i := range 3 {
			*cur = base.Add(time.Duration(i) * time.Minute)
			if _, err := h.smallModel.classify(context.Background(), rule, ev); err == nil {
				t.Fatalf("call %d unexpectedly succeeded", i+1)
			}
		}
		views := sp.resourceAlertViews(*cur)
		if len(views) != 1 || views[0].Kind != smallModelAlertKind {
			t.Fatalf("old-node slow upstream views = %+v, want 1 %s (NOT %s)", views, smallModelAlertKind, smallModelTunnelAlertKind)
		}
	})

	// 2) New-protocol node whose local image prep takes 220ms (> classifyTO=120ms):
	//    (a) fast upstream succeeds; (b) slow upstream returns smallModelCallTimeout -> small_model_fail, NOT tunnel.
	t.Run("new_node_slow_prep_isolated_from_model_timeout", func(t *testing.T) {
		var slowUpstream atomic.Bool
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slowUpstream.Load() {
				select {
				case <-time.After(2 * time.Second):
				case <-r.Context().Done():
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{
				"content": `{"match":true,"reason":"ok after prep"}`,
			}}}})
		}))
		defer upstream.Close()

		dataDir := t.TempDir()
		cacheDir := filepath.Join(extDir(dataDir, larkxID), "data", "media-cache")
		imgPath := filepath.Join(cacheDir, strings.Repeat("9", 64))
		writeNoisyPNG(t, imgPath, 100, 100)

		nodeHost := &smallModelHost{
			httpClient:  &http.Client{},
			nodeDataDir: dataDir,
			nodeLoadImagesHook: func(ctx context.Context, paths []string, budget int) ([]smallModelImage, bool, error) {
				time.Sleep(220 * time.Millisecond)
				return []smallModelImage{{mime: "image/png", base64Data: "iVBORw0KGgo="}}, false, nil
			},
		}
		nodeMux := http.NewServeMux()
		nodeMux.HandleFunc("POST "+smallModelNodeHTTPPath, nodeHost.serveNodeHTTP)

		sp, h, cur := setupSmallModelAlertHub(t, base)
		hub, machine := remoteNode(t, nil, nodeMux, false)
		machine.smallModelLocalImages = true
		sp.s.herdr = hub
		setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)
		h.smallModel.classifyTO = 120 * time.Millisecond
		h.smallModel.nodePrepTO = 2 * time.Second

		p, err := h.smallModel.upsertProvider(SmallModelUpsert{
			Name: "new-node-gw", Protocol: smallModelProtoOpenAIChat,
			BaseURL: upstream.URL + "/v1", Models: []string{"m-new"}, DefaultModel: "m-new",
		})
		if err != nil {
			t.Fatal(err)
		}
		rule := addAlertTestSemanticRule(t, sp, "新节点读图规则", p.ID, "m-new")
		ev := IngressEvent{
			Channel:          larkxID,
			ChatKind:         "group",
			Chat:             "c1",
			Sender:           "u1",
			Text:             "[图片]",
			nodeImageMachine: machine.ID,
			nodeImages:       []string{imgPath},
		}

		// (a) Fast upstream succeeds even though node prep (220ms) > classifyTO (120ms).
		res, err := h.smallModel.classify(context.Background(), rule, ev)
		if err != nil || res.Verdict != watchActionWake {
			t.Fatalf("fast upstream after slow node prep failed: res=%+v err=%v", res, err)
		}

		// (b) Slow upstream triggers small_model_fail, NOT small_model_tunnel.
		slowUpstream.Store(true)
		for i := range 3 {
			*cur = base.Add(time.Duration(10+i) * time.Minute)
			if _, err := h.smallModel.classify(context.Background(), rule, ev); err == nil {
				t.Fatalf("slow upstream call %d unexpectedly succeeded", i+1)
			}
		}
		views := sp.resourceAlertViews(*cur)
		if len(views) != 1 || views[0].Kind != smallModelAlertKind {
			t.Fatalf("slow upstream after slow node prep views = %+v, want 1 %s (NOT %s)", views, smallModelAlertKind, smallModelTunnelAlertKind)
		}
	})
}

func TestSmallModelR1P4CapabilityErrorClearsTunnelAlert(t *testing.T) {
	base := time.Date(2026, 12, 25, 19, 30, 0, 0, time.UTC)
	sp, _, cur := setupSmallModelAlertHub(t, base)

	offlineErr := &smallModelCallError{message: "machine offline", failure: smallModelCallMachineOffline, machine: "node-cap"}
	for i := range 3 {
		*cur = base.Add(time.Duration(i) * time.Minute)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_cap", providerName: "gw-cap", model: "m-cap", machine: "node-cap",
			caller: "飞书规则「能力测试」", err: offlineErr,
		})
	}
	views := sp.resourceAlertViews(*cur)
	if len(views) != 1 || views[0].Kind != smallModelTunnelAlertKind {
		t.Fatalf("expected active tunnel alert, got %+v", views)
	}

	// 3 HTTP 400 capability rejections prove the node tunnel round-trip works and must clear
	// the tunnel alert without triggering small_model_fail.
	capErr := &smallModelCallError{message: "上游返回 HTTP 400: system role is not supported", httpStatus: http.StatusBadRequest}
	for i := range 3 {
		*cur = base.Add(time.Duration(5+i) * time.Minute)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_cap", providerName: "gw-cap", model: "m-cap", machine: "node-cap",
			caller: "飞书规则「能力测试」", err: capErr,
		})
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("expected tunnel alert cleared and no model alert after 3 capability rejections, got %+v", views)
	}
	var tunnelOK int
	for _, row := range activityRows(t, sp.db) {
		if row.Kind == smallModelTunnelAlertLogOK {
			tunnelOK++
		}
	}
	if tunnelOK != 1 {
		t.Fatalf("small_model_tunnel_ok logs = %d, want 1", tunnelOK)
	}
}

func TestSmallModelR1P5SemanticMediaShared20MiBBudgetAcrossImagesAndFiles(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)

	hub, machine := remoteNode(t, nil, http.NotFoundHandler(), false)
	machine.smallModelLocalImages = true
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	var mu sync.Mutex
	var seenReqs []extproto.InboxMediaRequest
	imgCachePath := filepath.Join("/data/duomu/ext", larkxID, "data", "media-cache", strings.Repeat("a", 64))
	const nineteenMiB = 19 << 20
	const twoMiB = 2 << 20
	const halfMiB = 512 << 10
	smallFileData := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), halfMiB))

	attachFakeLarkxMediaPeer(t, h, machine.ID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrInternal, "unexpected %s", method)
		}
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		seenReqs = append(seenReqs, req)
		mu.Unlock()
		switch req.Key {
		case "img_19m":
			return extproto.Blob{Path: imgCachePath, Mime: "image/png", Size: nineteenMiB}, nil
		case "file_2m":
			return extproto.Blob{Path: filepath.Join("/data/duomu/ext", larkxID, "data", "media-cache", strings.Repeat("b", 64)), Mime: "application/pdf", Size: twoMiB}, nil
		case "file_512k":
			return extproto.Blob{Data: smallFileData, Mime: "application/pdf", Size: halfMiB}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrInternal, "unknown key %s", req.Key)
		}
	})

	// 1) 19 MiB node image + 2 MiB regular file: file must see MaxBytes == 1 MiB and fail budget check.
	evOver := IngressEvent{
		Channel: larkxID,
		MediaRefs: []extproto.MediaRef{
			{ChatID: "oc_1", MessageID: "om_1", Kind: "image", Key: "img_19m"},
			{ChatID: "oc_1", MessageID: "om_1", Kind: "image", Key: "img_19m"}, // duplicate must be deduped
			{ChatID: "oc_1", MessageID: "om_1", Kind: "file", Key: "file_2m", Name: "big.pdf"},
		},
	}
	sp.resolveIngressEventMediaForSemantic(context.Background(), &evOver)
	if len(evOver.nodeImages) != 1 || len(evOver.Files) != 0 {
		t.Fatalf("over-budget resolve: nodeImages=%d files=%d, want 1/0", len(evOver.nodeImages), len(evOver.Files))
	}
	if !strings.Contains(strings.Join(evOver.Unsupported, ","), "部分飞书文件未能读取") {
		t.Fatalf("expected file failure notice in Unsupported, got %v", evOver.Unsupported)
	}
	mu.Lock()
	if len(seenReqs) != 2 {
		mu.Unlock()
		t.Fatalf("inbox.media calls = %d, want 2 (duplicate ref must be deduped)", len(seenReqs))
	}
	if seenReqs[0].MaxBytes != larkInboundMediaBudget || seenReqs[1].MaxBytes != larkInboundMediaBudget-nineteenMiB {
		mu.Unlock()
		t.Fatalf("MaxBytes = [%d, %d], want [%d, %d]", seenReqs[0].MaxBytes, seenReqs[1].MaxBytes, larkInboundMediaBudget, larkInboundMediaBudget-nineteenMiB)
	}
	seenReqs = nil
	mu.Unlock()

	// 2) 19 MiB node image + 512 KiB regular file: fits inside remaining 1 MiB budget.
	evFit := IngressEvent{
		Channel: larkxID,
		MediaRefs: []extproto.MediaRef{
			{ChatID: "oc_1", MessageID: "om_2", Kind: "image", Key: "img_19m"},
			{ChatID: "oc_1", MessageID: "om_2", Kind: "file", Key: "file_512k", Name: "small.pdf"},
		},
	}
	sp.resolveIngressEventMediaForSemantic(context.Background(), &evFit)
	if len(evFit.nodeImages) != 1 || len(evFit.Files) != 1 {
		t.Fatalf("within-budget resolve: nodeImages=%d files=%d, want 1/1 (unsupported=%v)", len(evFit.nodeImages), len(evFit.Files), evFit.Unsupported)
	}
}

func TestSmallModelR2P1TruncatedWebPWithValidHeaderRejectedOnHubAndNode(t *testing.T) {
	fullWebP := buildSolidVP8LWebP(160, 120, color.RGBA{R: 40, G: 130, B: 210, A: 255})
	if len(fullWebP) >= smallModelMaxImageRawBytes || len(fullWebP) <= 27 {
		t.Fatalf("unexpected full WebP fixture size: %d", len(fullWebP))
	}
	// Sanity check: the intact 160x120 WebP is accepted as pass-through.
	if img, rawLen, ok := prepareSmallModelImageData(fullWebP, smallModelMaxImageRawBytes, smallModelMaxImageRawBytes); !ok || img.mime != "image/webp" || rawLen != len(fullWebP) {
		t.Fatalf("valid 160x120 WebP = (mime=%q, len=%d, ok=%v), want pass-through image/webp", img.mime, rawLen, ok)
	}

	// Keep the 12-byte RIFF/WEBP header + 8-byte VP8L chunk header + 5-byte VP8L
	// dimensions header intact, then truncate mid-bitstream so DecodeConfig
	// succeeds (160x120) while full image.Decode fails with unexpected EOF.
	truncWebP := append([]byte(nil), fullWebP[:27]...)
	if got := detectSmallModelImageMIME(truncWebP); got != "image/webp" {
		t.Fatalf("detectSmallModelImageMIME(trunc) = %q, want image/webp", got)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(truncWebP))
	if err != nil || cfg.Width != 160 || cfg.Height != 120 {
		t.Fatalf("DecodeConfig(trunc) = (%dx%d, %v), want valid 160x120 header", cfg.Width, cfg.Height, err)
	}
	if _, _, decErr := image.Decode(bytes.NewReader(truncWebP)); decErr == nil {
		t.Fatal("expected image.Decode(trunc) to fail on truncated WebP bitstream")
	}

	dataDir := t.TempDir()
	cacheDir := filepath.Join(extDir(dataDir, larkxID), "data", "media-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	truncPath := filepath.Join(cacheDir, strings.Repeat("d", 64))
	if err := os.WriteFile(truncPath, truncWebP, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1) Shared helper must reject truncated WebP.
	if _, _, ok := prepareSmallModelImageData(truncWebP, smallModelMaxImageRawBytes, smallModelMaxImageRawBytes); ok {
		t.Fatal("prepareSmallModelImageData must reject truncated WebP")
	}

	// 2) Hub path must omit the truncated WebP instead of passing it through.
	hubLoaded, hubOmitted := loadSmallModelImages(context.Background(), []string{truncPath})
	if len(hubLoaded) != 0 || hubOmitted != 1 {
		t.Fatalf("hub truncated WebP load = (loaded=%d, omitted=%d), want (0, 1)", len(hubLoaded), hubOmitted)
	}

	// 3) Node local media-cache path must reject it and request fallback.
	nodeHost := &smallModelHost{nodeDataDir: dataDir}
	nodeLoaded, fallback, err := nodeHost.loadNodeLocalImages(context.Background(), []string{truncPath}, 0)
	if err != nil || !fallback || len(nodeLoaded) != 0 {
		t.Fatalf("node truncated WebP load = (len=%d, fallback=%v, err=%v), want (0, true, nil)", len(nodeLoaded), fallback, err)
	}
}

func TestSmallModelR2P2MixedImagesFallbackToPlanAOnSingleSourceNode(t *testing.T) {
	realBase := t.TempDir()
	cacheDir := filepath.Join(extDir(realBase, larkxID), "data", "media-cache")
	hubImgPath := filepath.Join(t.TempDir(), "hub-img.png")
	writeNoisyPNG(t, hubImgPath, 320, 240)
	nodeImgPath := filepath.Join(cacheDir, strings.Repeat("5", 64))
	nodeImgBytes := writeNoisyPNG(t, nodeImgPath, 400, 300)

	var mu sync.Mutex
	var gotImageCounts []int
	var gotPrompts []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		parts, _ := last["content"].([]any)
		imgCount := 0
		var prompt string
		for _, part := range parts {
			m, _ := part.(map[string]any)
			switch m["type"] {
			case "image_url":
				imgCount++
			case "text":
				prompt, _ = m["text"].(string)
			}
		}
		mu.Lock()
		gotImageCounts = append(gotImageCounts, imgCount)
		gotPrompts = append(gotPrompts, prompt)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{
				"content": `{"match":true,"reason":"ok"}`,
			}}},
		})
	}))
	defer upstream.Close()

	// Simulate an older single-source node that supports LocalImagePaths ONLY
	// when user content is a string (returns HTTP 400 if content is an array).
	nodeSrv := &Server{node: true, home: realBase, dataDir: realBase}
	nodeRoutes := nodeSrv.NodeRoutes()
	var localPathReqs atomic.Int32
	singleSourceHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == smallModelNodeHTTPPath {
			raw, _ := io.ReadAll(r.Body)
			var in smallModelNodeRequest
			if json.Unmarshal(raw, &in) == nil && len(in.LocalImagePaths) > 0 {
				localPathReqs.Add(1)
				var payload map[string]any
				if json.Unmarshal(in.Body, &payload) == nil {
					if msgs, ok := payload["messages"].([]any); ok && len(msgs) > 0 {
						if last, ok := msgs[len(msgs)-1].(map[string]any); ok {
							if _, isStr := last["content"].(string); !isStr {
								writeJSON(w, http.StatusBadRequest, map[string]any{
									"error": "openai_chat user content must be a string for local image injection",
								})
								return
							}
						}
					}
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		nodeRoutes.ServeHTTP(w, r)
	})

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	hub, machine := remoteNode(t, nil, singleSourceHandler, false)
	machine.smallModelLocalImages = true
	machine.smallModelMixedImages = false // single-source node only
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)

	// Verify capability gating helpers.
	if !hub.SupportsSmallModelLocalImages(machine.ID) || hub.SupportsSmallModelMixedImages(machine.ID) {
		t.Fatalf("unexpected caps: local=%v mixed=%v, want true/false",
			hub.SupportsSmallModelLocalImages(machine.ID), hub.SupportsSmallModelMixedImages(machine.ID))
	}

	attachFakeLarkxMediaPeer(t, h, machine.ID, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrInternal, "unexpected %s", method)
		}
		return extproto.Blob{
			Data: base64.StdEncoding.EncodeToString(nodeImgBytes),
			Mime: "image/png",
			Size: int64(len(nodeImgBytes)),
		}, nil
	})

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "single-src-gw", Protocol: smallModelProtoOpenAIChat,
		BaseURL: upstream.URL + "/v1", Models: []string{"m-v1"}, DefaultModel: "m-v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	rule := ExtWatchRule{
		ID: "r_v1", Name: "v1-mixed", Semantic: map[string]any{
			"provider_id": p.ID, "model": "m-v1", "filter_prompt": "check images",
		},
	}

	// 1) Mixed Hub + Node images to single-source node must fall back to Plan A
	//    on Hub (0 LocalImagePaths sent) and deliver both 2 images without 400.
	res, err := h.smallModel.classify(context.Background(), rule, IngressEvent{
		Channel:          larkxID,
		Text:             "[图片]",
		Images:           []string{hubImgPath},
		nodeImageMachine: machine.ID,
		nodeImages:       []string{nodeImgPath},
		nodeImageRefs:    []extproto.MediaRef{{Kind: "image", ChatID: "oc_1", MessageID: "om_v1", Key: "img_v1"}},
		smallModelImages: &smallModelImageCache{},
	})
	if err != nil || res.Verdict != watchActionWake {
		t.Fatalf("mixed fallback on single-source node failed: res=%+v err=%v", res, err)
	}
	if localPathReqs.Load() != 0 {
		t.Fatalf("mixed request sent LocalImagePaths=%d times to single-source node, want 0", localPathReqs.Load())
	}

	// 2) Pure Node-only image to the same single-source node still uses Plan B.
	res2, err := h.smallModel.classify(context.Background(), rule, IngressEvent{
		Channel:          larkxID,
		Text:             "[图片]",
		nodeImageMachine: machine.ID,
		nodeImages:       []string{nodeImgPath},
		nodeImageRefs:    []extproto.MediaRef{{Kind: "image", ChatID: "oc_1", MessageID: "om_v2", Key: "img_v2"}},
		smallModelImages: &smallModelImageCache{},
	})
	if err != nil || res2.Verdict != watchActionWake {
		t.Fatalf("pure node-only classify on single-source node failed: res=%+v err=%v", res2, err)
	}
	if localPathReqs.Load() != 1 {
		t.Fatalf("pure node-only request sent LocalImagePaths=%d times, want 1", localPathReqs.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotImageCounts) != 2 || gotImageCounts[0] != 2 || gotImageCounts[1] != 1 {
		t.Fatalf("upstream image counts = %v, want [2 1]", gotImageCounts)
	}
	if !strings.Contains(gotPrompts[0], "- images: 2\n") {
		t.Fatalf("mixed fallback prompt missing '- images: 2': %s", gotPrompts[0])
	}
}

func TestSmallModelR2P3NoResponseTimeoutDoesNotClearTunnelAlertAndRealRoundTripDoes(t *testing.T) {
	base := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	sp, h, cur := setupSmallModelAlertHub(t, base)

	// Direct classification check for enforcedNodeTimeout=false vs true.
	unattrErr := smallModelNodeTunnelErrorWithMode(context.DeadlineExceeded, "node-legacy", "", "", false)
	if !isSmallModelUnattributedTimeout(unattrErr) {
		t.Fatalf("expected unattributed timeout for enforcedNodeTimeout=false, got %#v", unattrErr)
	}
	if _, _, isTun := isSmallModelTunnelFailure(unattrErr); isTun {
		t.Fatal("unattributed timeout must not be classified as a confirmed tunnel failure")
	}
	enforcedErr := smallModelNodeTunnelErrorWithMode(context.DeadlineExceeded, "node-new", "", "", true)
	if isSmallModelUnattributedTimeout(enforcedErr) {
		t.Fatal("enforced node timeout must not be classified as unattributed")
	}
	if _, fail, isTun := isSmallModelTunnelFailure(enforcedErr); !isTun || fail != smallModelCallTunnelTimeout {
		t.Fatalf("enforced node timeout = (isTun=%v, fail=%d), want (true, %d)", isTun, fail, smallModelCallTunnelTimeout)
	}

	var hangNode atomic.Bool
	hangNode.Store(true)
	nodeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hangNode.Load() {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
			return
		}
		writeJSON(w, http.StatusOK, smallModelNodeResponse{
			StatusCode:  http.StatusOK,
			ContentType: "application/json",
			Body:        []byte(`{"choices":[{"message":{"content":"{\"match\":false,\"reason\":\"ok\"}"}}]}`),
		})
	})

	hub, machine := remoteNode(t, nil, nodeHandler, false)
	machine.smallModelLocalImages = false // legacy node without timeout_ms enforcement
	sp.s.herdr = hub
	setSmallModelTestRuntime(h, larkxID, machine.ID, true, true)
	h.smallModel.classifyTO = 40 * time.Millisecond

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "gw-noresp", Protocol: smallModelProtoOpenAIChat,
		BaseURL: "http://small-model-upstream.invalid/v1", Models: []string{"m-nr"}, DefaultModel: "m-nr",
	})
	if err != nil {
		t.Fatal(err)
	}
	rule := addAlertTestSemanticRule(t, sp, "无响应超时规则", p.ID, "m-nr")
	ev := IngressEvent{Channel: larkxID, ChatKind: "group", Chat: "c1", Sender: "u1", Text: "hi"}

	// Step 1: Light up small_model_tunnel with 3 machine_offline failures.
	offlineErr := &smallModelCallError{message: "machine offline", failure: smallModelCallMachineOffline, machine: machine.ID}
	for i := range 3 {
		*cur = base.Add(time.Duration(i) * time.Minute)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: p.ID, providerName: p.Name, model: "m-nr", machine: machine.ID,
			caller: watchRuleUsageLabel(rule), err: offlineErr,
		})
	}
	views := sp.resourceAlertViews(*cur)
	if len(views) != 1 || views[0].Kind != smallModelTunnelAlertKind {
		t.Fatalf("expected active tunnel alert before no-response timeouts, got %+v", views)
	}

	// Step 2: 3 zero-response timeouts against the legacy node must NEVER clear
	// the active tunnel alert and must NOT falsely raise small_model_fail.
	for i := range 3 {
		*cur = base.Add(time.Duration(5+i) * time.Minute)
		if _, err := h.smallModel.classify(context.Background(), rule, ev); err == nil {
			t.Fatalf("no-response timeout call %d unexpectedly succeeded", i+1)
		}
	}
	views = sp.resourceAlertViews(*cur)
	if len(views) != 1 || views[0].Kind != smallModelTunnelAlertKind {
		t.Fatalf("after 3 zero-response timeouts, views = %+v, want only active %s (must neither clear tunnel nor raise model alert)",
			views, smallModelTunnelAlertKind)
	}
	var tunnelOK, modelFail int
	for _, row := range activityRows(t, sp.db) {
		switch row.Kind {
		case smallModelTunnelAlertLogOK:
			tunnelOK++
		case smallModelAlertLogFail:
			modelFail++
		}
	}
	if tunnelOK != 0 || modelFail != 0 {
		t.Fatalf("activity logs after zero-response timeouts: tunnelOK=%d modelFail=%d, want 0/0", tunnelOK, modelFail)
	}

	// Step 3: Real round-trip responses from the node clear the tunnel alert
	// after 3 consecutive confirmed round-trips (still active after 2).
	hangNode.Store(false)
	for i := range 2 {
		*cur = base.Add(time.Duration(10+i) * time.Minute)
		if _, err := h.smallModel.classify(context.Background(), rule, ev); err != nil {
			t.Fatalf("real round-trip call %d failed: %v", i+1, err)
		}
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 1 || views[0].Kind != smallModelTunnelAlertKind {
		t.Fatalf("after 2 real round-trips, tunnel alert should still be active, got %+v", views)
	}
	*cur = base.Add(12 * time.Minute)
	if _, err := h.smallModel.classify(context.Background(), rule, ev); err != nil {
		t.Fatalf("3rd real round-trip call failed: %v", err)
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("after 3 real round-trips, expected tunnel alert cleared, got %+v", views)
	}
	tunnelOK = 0
	for _, row := range activityRows(t, sp.db) {
		if row.Kind == smallModelTunnelAlertLogOK {
			tunnelOK++
		}
	}
	if tunnelOK != 1 {
		t.Fatalf("small_model_tunnel_ok logs after 3 real round-trips = %d, want 1", tunnelOK)
	}
}
