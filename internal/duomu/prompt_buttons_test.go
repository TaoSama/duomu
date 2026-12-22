package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPromptButtonsEnablementAndAsideIsolation(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)

	assertEnabled := func(want bool) {
		t.Helper()
		if v := s.ext.view(featurePromptButtons); v.Manifest == nil || v.Setting.Enabled != want {
			t.Fatalf("extension enabled = %v, want %v", v.Setting.Enabled, want)
		}
		if s.superStateSnapshot(false, false, nil).PromptButtons != want ||
			s.superCompactState(false).PromptButtons != want {
			t.Fatalf("extension snapshot should report enabled = %v", want)
		}
	}
	preview := func(body string, want int) {
		t.Helper()
		reply := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/super/aside", strings.NewReader(body))
		s.superAside(reply, req)
		if reply.Code != want {
			t.Fatalf("aside status = %d, want %d, body = %s", reply.Code, want, reply.Body)
		}
	}
	toggle := func(body string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/ext/prompt-buttons", strings.NewReader(body))
		req.SetPathValue("id", featurePromptButtons)
		reply := httptest.NewRecorder()
		s.extConfigure(reply, req)
		if reply.Code != http.StatusOK {
			t.Fatalf("toggle status = %d, body = %s", reply.Code, reply.Body)
		}
	}

	assertEnabled(true)
	toggle(`{"enabled":false}`)
	s.ext = newExtHost(s, s.sup, s.home)
	assertEnabled(false)
	preview(`{"preview":true,"quote":"方案甲和乙","question":"对比方案"}`, http.StatusForbidden)
	preview(`{"quote":"","question":"侧边聊天"}`, http.StatusBadRequest)
	toggle(`{"enabled":true}`)
	assertEnabled(true)

	fakeAsideBin(t, `cat >/dev/null; echo '{"result":"| 维度 | 方案甲 |"}'`)
	before := len(s.sup.st.Entries)
	preview(`{"preview":true,"quote":"方案甲和乙","question":"对比方案"}`, http.StatusOK)
	if len(s.sup.st.Entries) != before {
		t.Fatal("preview added to the main transcript")
	}
}

func TestPromptButtonsConfigCRUDPersistenceAndRevSync(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)

	getView := func() PromptButtonsView {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superPromptButtonsGet(rec, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/prompt-buttons = %d: %s", rec.Code, rec.Body)
		}
		var v PromptButtonsView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decode view: %v", err)
		}
		return v
	}
	post := func(payload string, wantCode int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superPromptButtonsPost(rec, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(payload)))
		if rec.Code != wantCode {
			t.Fatalf("POST /api/prompt-buttons = %d, want %d: %s", rec.Code, wantCode, rec.Body)
		}
		return rec
	}

	v0 := getView()
	if len(v0.Items) != 16 || len(v0.Defaults) != 16 {
		t.Fatalf("expected 16 default presets, got items=%d defaults=%d", len(v0.Items), len(v0.Defaults))
	}
	if v0.Items[0].ID != "continue" || v0.Items[0].Label != "是的，继续" || v0.Items[0].Icon != "play" || v0.Items[0].Mode != "draft" || v0.Items[0].Mounts.Dock != "top" {
		t.Fatalf("unexpected continue default preset: %+v", v0.Items[0])
	}
	if len(v0.Starters) < 10 {
		t.Fatalf("expected >= 10 Pro starters, got %d", len(v0.Starters))
	}
	if v0.CustomLimit != maxCustomPromptButtons || v0.CustomCount != 0 {
		t.Fatalf("unexpected custom count/limit: %d/%d", v0.CustomCount, v0.CustomLimit)
	}

	// Toggle built-in "plan" off and verify snapshot rev increments.
	post(`{"action":"toggle","id":"plan","enabled":false,"expected_revision":0}`, http.StatusOK)
	v1 := getView()
	if v1.Revision != 1 {
		t.Fatalf("revision = %d, want 1", v1.Revision)
	}
	if s.superStateSnapshot(false, false, nil).PromptButtonsRev != 1 || s.superCompactState(false).PromptButtonsRev != 1 {
		t.Fatal("snapshot did not publish prompt_buttons_rev = 1")
	}
	var planItem PromptButtonConfig
	for _, it := range v1.Items {
		if it.ID == "plan" {
			planItem = it
		}
	}
	if planItem.Enabled || !planItem.Modified {
		t.Fatalf("expected plan disabled & modified, got %+v", planItem)
	}

	// Stale revision must return 409 Conflict.
	post(`{"action":"toggle","id":"plan","enabled":true,"expected_revision":0}`, http.StatusConflict)

	// Edit built-in label and verify atomic disk persistence across cache clear.
	post(`{"action":"save","item":{"id":"plain","builtin_id":"plain","enabled":true,"label":"超直白重讲","prompt":"请用极简大白话重讲。","icon":"lightbulb","tone":"language","mode":"preview","mounts":{"dock":"none","message":true}}}`, http.StatusOK)
	if _, err := os.Stat(filepath.Join(s.home, promptButtonsConfigFilename)); err != nil {
		t.Fatalf("expected atomic config file on disk: %v", err)
	}
	s.promptButtonsCache = nil
	vReload := getView()
	foundPlain := false
	for _, it := range vReload.Items {
		if it.ID == "plain" && it.Label == "超直白重讲" && it.Modified {
			foundPlain = true
		}
	}
	if !foundPlain {
		t.Fatal("modified built-in did not reload from disk")
	}

	// Reset single built-in restores default.
	post(`{"action":"reset","id":"plain"}`, http.StatusOK)
	vResetOne := getView()
	for _, it := range vResetOne.Items {
		if it.ID == "plain" && (it.Label != "大白话重讲" || it.Modified) {
			t.Fatalf("plain was not reset: %+v", it)
		}
	}

	// Add custom button and verify built-in cannot be deleted.
	post(`{"action":"delete","id":"plain"}`, http.StatusBadRequest)
	addRec := post(`{"action":"save","item":{"enabled":true,"label":"自定义按钮","prompt":"核对 {{?对象}}","icon":"zap","tone":"analysis","mode":"fill","mounts":{"dock":"top"},"fields":[{"name":"对象","type":"text"}]}}`, http.StatusOK)
	var vAdd PromptButtonsView
	_ = json.Unmarshal(addRec.Body.Bytes(), &vAdd)
	if vAdd.CustomCount != 1 {
		t.Fatalf("custom_count = %d, want 1", vAdd.CustomCount)
	}
	var customID string
	for _, it := range vAdd.Items {
		if !it.Builtin {
			customID = it.ID
		}
	}
	if customID == "" {
		t.Fatal("missing custom button ID")
	}

	// Add a Pro starter template.
	post(`{"action":"add_starter","starter_id":"pro-pr-summary"}`, http.StatusOK)
	vStarter := getView()
	if vStarter.CustomCount != 2 {
		t.Fatalf("custom_count after starter = %d, want 2", vStarter.CustomCount)
	}
	addedMark := false
	for _, st := range vStarter.Starters {
		if st.ID == "pro-pr-summary" && st.Added {
			addedMark = true
		}
	}
	if !addedMark {
		t.Fatal("starter should be marked added")
	}

	// Reorder and verify rank updates.
	post(`{"action":"reorder","ids":["summary","plan"]}`, http.StatusOK)
	vReordered := getView()
	if vReordered.Items[0].ID != "summary" || vReordered.Items[1].ID != "plan" {
		t.Fatalf("unexpected reorder: %s, %s", vReordered.Items[0].ID, vReordered.Items[1].ID)
	}

	// Built-in continue can switch to direct send mode and reset back to draft.
	post(`{"action":"save","item":{"id":"continue","builtin_id":"continue","enabled":true,"label":"是的，继续","prompt":"是的，继续","icon":"play","tone":"analysis","mode":"send","mounts":{"dock":"top"}}}`, http.StatusOK)
	vSend := getView()
	for _, it := range vSend.Items {
		if it.ID == "continue" && (it.Mode != "send" || !it.Modified) {
			t.Fatalf("expected continue in send mode, got %+v", it)
		}
	}
	post(`{"action":"reset","id":"continue"}`, http.StatusOK)

	// Export and import roundtrip.
	expRec := httptest.NewRecorder()
	s.superPromptButtonsGet(expRec, httptest.NewRequest("GET", "/api/prompt-buttons?export=1", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("export status = %d", expRec.Code)
	}
	var exported map[string]any
	if err := json.Unmarshal(expRec.Body.Bytes(), &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if exported["format"] != promptButtonsExportFormat || exported["version"] != float64(promptButtonsConfigVersion) {
		t.Fatalf("unexpected export header: %+v", exported)
	}
	// Reset all defaults then re-import.
	post(`{"action":"reset"}`, http.StatusOK)
	importReq, _ := json.Marshal(map[string]any{"action": "import", "config": exported})
	post(string(importReq), http.StatusOK)
	vImported := getView()
	if vImported.CustomCount != 2 {
		t.Fatalf("custom_count after import = %d, want 2", vImported.CustomCount)
	}

	// Delete custom button.
	post(`{"action":"delete","id":"`+customID+`"}`, http.StatusOK)
	if getView().CustomCount != 1 {
		t.Fatal("custom button was not deleted")
	}
}

func TestPromptButtonsPreviewSmallModelAndSafeFallback(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)
	fakeAsideBin(t, `cat >/dev/null; echo '{"result":"router-fallback-reply"}'`)

	// Switch preview engine to small-model while small-model is disabled -> safe fallback to Router.
	rec := httptest.NewRecorder()
	s.superPromptButtonsPost(rec, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(`{"action":"set_prefs","preview_engine":"small-model"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("set_prefs failed: %d %s", rec.Code, rec.Body)
	}
	prevRec := httptest.NewRecorder()
	s.superAside(prevRec, httptest.NewRequest("POST", "/api/super/aside", strings.NewReader(`{"preview":true,"quote":"alpha","question":"explain"}`)))
	if prevRec.Code != http.StatusOK {
		t.Fatalf("fallback preview failed: %d %s", prevRec.Code, prevRec.Body)
	}
	var fallbackResp struct {
		Reply    string `json:"reply"`
		Engine   string `json:"engine"`
		Fallback bool   `json:"fallback"`
	}
	_ = json.Unmarshal(prevRec.Body.Bytes(), &fallbackResp)
	if fallbackResp.Reply != "router-fallback-reply" || fallbackResp.Engine != "router" || !fallbackResp.Fallback {
		t.Fatalf("unexpected fallback response: %+v", fallbackResp)
	}

	// Enable small-model with a mock OpenAI Chat server -> preview routes to small-model directly.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"small-model-preview-reply"}}]}`))
	}))
	defer srv.Close()

	if _, err := s.ext.configure(featureSmallModel, func(st *ExtSetting) { st.Enabled = true }); err != nil {
		t.Fatalf("enable small-model: %v", err)
	}
	p, err := s.ext.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "MockFast",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      srv.URL + "/v1",
		Models:       []string{"mini-fast"},
		DefaultModel: "mini-fast",
		APIKey:       "test-small-model-key",
	})
	if err != nil {
		t.Fatalf("upsert provider: %v", err)
	}
	prefBody, _ := json.Marshal(map[string]any{
		"action":              "set_prefs",
		"preview_engine":      "small-model",
		"preview_provider_id": p.ID,
		"preview_model":       "mini-fast",
	})
	rec2 := httptest.NewRecorder()
	s.superPromptButtonsPost(rec2, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(string(prefBody))))
	if rec2.Code != http.StatusOK {
		t.Fatalf("set_prefs provider failed: %d %s", rec2.Code, rec2.Body)
	}

	smRec := httptest.NewRecorder()
	s.superPromptPreview(smRec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"beta","question":"translate"}`)))
	if smRec.Code != http.StatusOK {
		t.Fatalf("small-model preview failed: %d %s", smRec.Code, smRec.Body)
	}
	var smResp struct {
		Reply  string `json:"reply"`
		Model  string `json:"model"`
		Engine string `json:"engine"`
	}
	_ = json.Unmarshal(smRec.Body.Bytes(), &smResp)
	if smResp.Reply != "small-model-preview-reply" || smResp.Engine != "small-model" || smResp.Model != "mini-fast" {
		t.Fatalf("unexpected small-model response: %+v", smResp)
	}

	// SSE stream mode works cleanly too.
	sseRec := httptest.NewRecorder()
	s.superPromptPreview(sseRec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"gamma","question":"translate","stream":true}`)))
	if sseRec.Code != http.StatusOK || !strings.Contains(sseRec.Body.String(), "event: done") || !strings.Contains(sseRec.Body.String(), "small-model-preview-reply") {
		t.Fatalf("unexpected SSE preview: code=%d body=%s", sseRec.Code, sseRec.Body.String())
	}
}

func TestWorkerReportSetsAndClearsLastTurnOutcome(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.sup.mu.Lock()
	s.sup.st.Threads["chat:main"] = &Thread{ID: "chat:main"}
	s.sup.st.Workers["w-outcome"] = &Worker{Name: "w-outcome", Kind: "codex", Thread: "chat:main", Status: "done"}
	s.sup.mu.Unlock()

	sendReport := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superReport(rec, httptest.NewRequest("POST", "/api/super/report", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("superReport = %d: %s", rec.Code, rec.Body)
		}
	}

	sendReport(`{"worker":"w-outcome","text":"ERROR: unit test exit 1"}`)
	if got := s.sup.st.Workers["w-outcome"].LastTurnOutcome; got != "error" {
		t.Fatalf("last_turn_outcome = %q, want error", got)
	}
	sum := summarizeWorkers([]*Worker{s.sup.st.Workers["w-outcome"]}, nil)
	if sum[0].LastTurnOutcome != "error" {
		t.Fatalf("workerSummary.LastTurnOutcome = %q, want error", sum[0].LastTurnOutcome)
	}

	sendReport(`{"worker":"w-outcome","text":"BLOCKED: waiting for credentials"}`)
	if got := s.sup.st.Workers["w-outcome"].LastTurnOutcome; got != "blocked" {
		t.Fatalf("last_turn_outcome = %q, want blocked", got)
	}

	sendReport(`{"worker":"w-outcome","text":"all checks passed"}`)
	if got := s.sup.st.Workers["w-outcome"].LastTurnOutcome; got != "" {
		t.Fatalf("last_turn_outcome = %q, want empty on ok", got)
	}

	sendReport(`{"worker":"w-outcome","text":"done with warning","outcome":"error"}`)
	if got := s.sup.st.Workers["w-outcome"].LastTurnOutcome; got != "error" {
		t.Fatalf("explicit outcome = %q, want error", got)
	}
}

func TestPromptButtonsImportValidationAndFreshEmptyExport(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)

	post := func(payload string, wantCode int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superPromptButtonsPost(rec, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(payload)))
		if rec.Code != wantCode {
			t.Fatalf("POST /api/prompt-buttons = %d, want %d: %s", rec.Code, wantCode, rec.Body)
		}
		return rec
	}

	// Fresh export must serialize items as [] (never null) and roundtrip cleanly.
	freshExp := httptest.NewRecorder()
	s.superPromptButtonsGet(freshExp, httptest.NewRequest("GET", "/api/prompt-buttons?export=1", nil))
	if freshExp.Code != http.StatusOK {
		t.Fatalf("fresh export status = %d", freshExp.Code)
	}
	if strings.Contains(freshExp.Body.String(), `"items":null`) {
		t.Fatalf("fresh export must not emit items:null: %s", freshExp.Body.String())
	}
	var freshObj map[string]any
	if err := json.Unmarshal(freshExp.Body.Bytes(), &freshObj); err != nil {
		t.Fatalf("decode fresh export: %v", err)
	}
	if arr, ok := freshObj["items"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("fresh export items = %#v, want empty array", freshObj["items"])
	}
	freshImportBody, _ := json.Marshal(map[string]any{"action": "import", "config": freshObj})
	post(string(freshImportBody), http.StatusOK)

	// Save one custom button so we can prove failed imports NEVER mutate existing config.
	post(`{"action":"save","item":{"enabled":true,"label":"保留按钮","prompt":"不要被误清空","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"top"}}}`, http.StatusOK)
	revBefore := s.promptButtonsRevision()

	badImports := []struct {
		name string
		body string
	}{
		{"wrong_format", `{"action":"import","config":{"format":"other-app","version":1,"items":[]}}`},
		{"missing_format", `{"action":"import","config":{"version":1,"items":[]}}`},
		{"wrong_version", `{"action":"import","config":{"format":"duomu-prompt-buttons","version":999,"items":[]}}`},
		{"missing_items", `{"action":"import","config":{"format":"duomu-prompt-buttons","version":1}}`},
		{"unknown_builtin", `{"action":"import","config":{"format":"duomu-prompt-buttons","version":1,"items":[{"builtin_id":"nonexistent","enabled":true,"label":"X","prompt":"Y","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"top"}}]}}`},
		{"reserved_custom_id", `{"action":"import","config":{"format":"duomu-prompt-buttons","version":1,"items":[{"id":"plan","enabled":true,"label":"X","prompt":"Y","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"top"}}]}}`},
		{"duplicate_custom_id", `{"action":"import","config":{"format":"duomu-prompt-buttons","version":1,"items":[{"id":"dup1","enabled":true,"label":"A","prompt":"PA","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"top"}},{"id":"dup1","enabled":true,"label":"B","prompt":"PB","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"top"}}]}}`},
	}
	for _, tc := range badImports {
		t.Run(tc.name, func(t *testing.T) {
			post(tc.body, http.StatusBadRequest)
			if got := s.promptButtonsRevision(); got != revBefore {
				t.Fatalf("revision mutated on failed import: got %d, want %d", got, revBefore)
			}
			rec := httptest.NewRecorder()
			s.superPromptButtonsGet(rec, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
			var v PromptButtonsView
			_ = json.Unmarshal(rec.Body.Bytes(), &v)
			if v.CustomCount != 1 {
				t.Fatalf("existing custom button lost after failed import %s: custom_count=%d", tc.name, v.CustomCount)
			}
		})
	}

	// Corrupt disk file surfaces load_error and blocks silent overwrite until reset/import.
	if err := os.WriteFile(filepath.Join(s.home, promptButtonsConfigFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.promptButtonsCache = nil
	rec := httptest.NewRecorder()
	s.superPromptButtonsGet(rec, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
	var vCorrupt PromptButtonsView
	_ = json.Unmarshal(rec.Body.Bytes(), &vCorrupt)
	if vCorrupt.LoadError == "" {
		t.Fatal("expected load_error for corrupt config file")
	}
	post(`{"action":"toggle","id":"plan","enabled":false}`, http.StatusConflict)
	post(`{"action":"reset"}`, http.StatusOK)
}

type blockingStreamRecorder struct {
	mu      sync.Mutex
	headers http.Header
	code    int
	buf     bytes.Buffer
	onWrite func(chunk string) error
}

func (r *blockingStreamRecorder) Header() http.Header {
	if r.headers == nil {
		r.headers = make(http.Header)
	}
	return r.headers
}
func (r *blockingStreamRecorder) WriteHeader(code int) {
	r.mu.Lock()
	r.code = code
	r.mu.Unlock()
}
func (r *blockingStreamRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	s := string(p)
	r.buf.Write(p)
	cb := r.onWrite
	r.mu.Unlock()
	if cb != nil {
		if err := cb(s); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
func (r *blockingStreamRecorder) Flush() {}

func TestPromptButtonsStreamingPreviewIncrementalAndWriteAbort(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)

	releaseSecond := make(chan struct{})
	firstObserved := make(chan struct{})
	var closeOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"第一段增量 \"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-releaseSecond:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"第二段收尾\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	if _, err := s.ext.configure(featureSmallModel, func(st *ExtSetting) { st.Enabled = true }); err != nil {
		t.Fatalf("enable small-model: %v", err)
	}
	p, err := s.ext.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "StreamFast",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      srv.URL + "/v1",
		Models:       []string{"stream-mini"},
		DefaultModel: "stream-mini",
		APIKey:       "test-stream-key",
	})
	if err != nil {
		t.Fatalf("upsert provider: %v", err)
	}
	prefBody, _ := json.Marshal(map[string]any{
		"action":              "set_prefs",
		"preview_engine":      "small-model",
		"preview_provider_id": p.ID,
		"preview_model":       "stream-mini",
	})
	recPref := httptest.NewRecorder()
	s.superPromptButtonsPost(recPref, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(string(prefBody))))
	if recPref.Code != http.StatusOK {
		t.Fatalf("set_prefs failed: %d %s", recPref.Code, recPref.Body)
	}

	// Prove first chunk is written & flushed BEFORE upstream releases second chunk.
	rec := &blockingStreamRecorder{
		onWrite: func(chunk string) error {
			if strings.Contains(chunk, "第一段增量") {
				closeOnce.Do(func() { close(firstObserved) })
			}
			return nil
		},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`))
		s.superPromptPreview(rec, req)
	}()

	select {
	case <-firstObserved:
		// First chunk arrived while second chunk is still blocked!
	case <-time.After(3 * time.Second):
		close(releaseSecond)
		t.Fatal("first chunk did not stream before upstream finished")
	}
	close(releaseSecond)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream handler did not finish")
	}
	body := rec.buf.String()
	if !strings.Contains(body, "event: meta") || !strings.Contains(body, "第一段增量") || !strings.Contains(body, "第二段收尾") || !strings.Contains(body, "event: done") {
		t.Fatalf("incomplete SSE stream body: %s", body)
	}

	// Write failure aborts stream immediately without emitting done.
	failRec := &blockingStreamRecorder{
		onWrite: func(chunk string) error {
			if strings.Contains(chunk, "event: chunk") {
				return errors.New("client disconnected")
			}
			return nil
		},
	}
	s.superPromptPreview(failRec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`)))
	if strings.Contains(failRec.buf.String(), "event: done") {
		t.Fatalf("stream should abort on write error, got: %s", failRec.buf.String())
	}
}

func TestPromptButtonsMountModeFieldValidationAndStarters(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)

	post := func(payload string, wantCode int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superPromptButtonsPost(rec, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(payload)))
		if rec.Code != wantCode {
			t.Fatalf("POST = %d, want %d: %s", rec.Code, wantCode, rec.Body)
		}
		return rec
	}

	// Invalid mount/mode combinations rejected with 400.
	post(`{"action":"save","item":{"enabled":true,"label":"空挂载","prompt":"x","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"none"}}}`, http.StatusBadRequest)
	post(`{"action":"save","item":{"enabled":true,"label":"选词直发","prompt":"x","icon":"zap","tone":"analysis","mode":"send","mounts":{"dock":"none","selection":true,"selection_in":["chat"]}}}`, http.StatusBadRequest)
	post(`{"action":"save","item":{"enabled":true,"label":"收件箱直发","prompt":"x","icon":"zap","tone":"analysis","mode":"send","mounts":{"dock":"none","inbox":"duomu"}}}`, http.StatusBadRequest)
	post(`{"action":"save","item":{"enabled":true,"label":"输入框预览无源","prompt":"x","icon":"zap","tone":"analysis","mode":"preview","mounts":{"dock":"top"}}}`, http.StatusBadRequest)
	post(`{"action":"save","item":{"enabled":true,"label":"非法默认值","prompt":"{{?语气}}","icon":"zap","tone":"analysis","mode":"fill","mounts":{"dock":"top"},"fields":[{"name":"语气","type":"select","options":["简明","正式"],"default":"不存在"}]}}`, http.StatusBadRequest)

	// Valid dock preview with input_source=draft AND non-first select default succeed and persist.
	okRec := post(`{"action":"save","item":{"enabled":true,"label":"润色草稿","prompt":"以{{?语气}}润色","icon":"pencil","tone":"language","mode":"preview","input_source":"draft","mounts":{"dock":"tools"},"fields":[{"name":"语气","type":"select","options":["简明","正式","委婉"],"default":"正式"}]}}`, http.StatusOK)
	var vOK PromptButtonsView
	_ = json.Unmarshal(okRec.Body.Bytes(), &vOK)
	foundDefault := false
	for _, it := range vOK.Items {
		if it.Label == "润色草稿" && it.Mounts.Dock == "tools" && it.InputSource == "draft" && len(it.Fields) == 1 && it.Fields[0].Default == "正式" {
			foundDefault = true
		}
	}
	if !foundDefault {
		t.Fatal("non-first select default or dock=tools/input_source=draft did not persist")
	}

	// Starter add paused, duplicate add rejected with 409, and starter_id preserved across edits.
	if len(vOK.Starters) != 13 {
		t.Fatalf("expected 13 Pro starters, got %d", len(vOK.Starters))
	}
	post(`{"action":"add_starter","starter_id":"pro-gif-intro","enabled":false}`, http.StatusOK)
	post(`{"action":"add_starter","starter_id":"pro-gif-intro","enabled":true}`, http.StatusConflict)
	recView := httptest.NewRecorder()
	s.superPromptButtonsGet(recView, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
	var vSt PromptButtonsView
	_ = json.Unmarshal(recView.Body.Bytes(), &vSt)
	var gifBtn PromptButtonConfig
	for _, it := range vSt.Items {
		if it.StarterID == "pro-gif-intro" {
			gifBtn = it
		}
	}
	if gifBtn.ID == "" || gifBtn.Enabled {
		t.Fatalf("expected paused pro-gif-intro item, got %+v", gifBtn)
	}
	// Edit without passing starter_id should still preserve starter_id.
	gifBtn.Label = "四幕动图定制"
	gifBtn.StarterID = ""
	saveBody, _ := json.Marshal(map[string]any{"action": "save", "item": gifBtn})
	post(string(saveBody), http.StatusOK)
	recView2 := httptest.NewRecorder()
	s.superPromptButtonsGet(recView2, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
	var vSt2 PromptButtonsView
	_ = json.Unmarshal(recView2.Body.Bytes(), &vSt2)
	stillAdded := false
	for _, st := range vSt2.Starters {
		if st.ID == "pro-gif-intro" && st.Added {
			stillAdded = true
		}
	}
	if !stillAdded {
		t.Fatal("editing starter-derived custom button lost starter_id")
	}

	// Describe-to-configure local suggestion works without mutating revision.
	revNow := s.promptButtonsRevision()
	sugRec := post(`{"action":"suggest","description":"在代码块顶栏加一个预览按钮检查 SQL 性能","use_ai":false}`, http.StatusOK)
	if s.promptButtonsRevision() != revNow {
		t.Fatal("suggest should not mutate revision")
	}
	if !strings.Contains(sugRec.Body.String(), `"code":true`) {
		t.Fatalf("unexpected suggestion: %s", sugRec.Body.String())
	}

	// Batch toggle custom buttons.
	post(`{"action":"batch_toggle","scope":"custom","enabled":false}`, http.StatusOK)
}

func TestWorkerTranscriptToolErrorSetsLastTurnOutcome(t *testing.T) {
	dir := t.TempDir()
	failLog := filepath.Join(dir, "claude-fail.jsonl")
	failLines := strings.Join([]string{
		`{"type":"user","message":{"content":"run tests"}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"FAIL","is_error":true}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"tests failed"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(failLog, []byte(failLines), 0o600); err != nil {
		t.Fatal(err)
	}
	if !detectTranscriptLastTurnError(failLog, "claude") {
		t.Fatal("expected failed Claude tool_result to be detected")
	}

	passLog := filepath.Join(dir, "claude-pass.jsonl")
	passLines := failLines + strings.Join([]string{
		`{"type":"user","message":{"content":"fix and re-run"}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"PASS","is_error":false}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(passLog, []byte(passLines), 0o600); err != nil {
		t.Fatal(err)
	}
	if detectTranscriptLastTurnError(passLog, "claude") {
		t.Fatal("passing follow-up turn must not be marked failed")
	}
}
