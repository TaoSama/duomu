package duomu

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/gif"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestPromptButtonsEnablementAndAsideIsolation(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

	assertEnabled := func(want bool) {
		t.Helper()
		if v := s.currentExt().view(featurePromptButtons); v.Manifest == nil || v.Setting.Enabled != want {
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
	s.setExt(newExtHost(s, s.currentSuper(), s.home))
	assertEnabled(false)
	preview(`{"preview":true,"quote":"方案甲和乙","question":"对比方案"}`, http.StatusForbidden)
	preview(`{"quote":"","question":"侧边聊天"}`, http.StatusBadRequest)
	toggle(`{"enabled":true}`)
	assertEnabled(true)

	fakeAsideBin(t, `cat >/dev/null; echo '{"result":"| 维度 | 方案甲 |"}'`)
	before := len(s.currentSuper().st.Entries)
	preview(`{"preview":true,"quote":"方案甲和乙","question":"对比方案"}`, http.StatusOK)
	if len(s.currentSuper().st.Entries) != before {
		t.Fatal("preview added to the main transcript")
	}
}

func TestPromptButtonsConfigCRUDPersistenceAndRevSync(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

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
	if len(v0.Items) != 15 || len(v0.Defaults) != 15 {
		t.Fatalf("expected 15 default presets, got items=%d defaults=%d", len(v0.Items), len(v0.Defaults))
	}
	if v0.Items[0].ID != "continue" || v0.Items[0].Label != "是的，继续" || v0.Items[0].Icon != "play" || v0.Items[0].Mode != "send" || v0.Items[0].Rank != 10 || v0.Items[0].Mounts.Dock != "top" {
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

	// Built-in continue defaults to send mode, can switch to draft mode, and resets back to send.
	post(`{"action":"save","item":{"id":"continue","builtin_id":"continue","enabled":true,"label":"是的，继续","prompt":"是的，继续","icon":"play","tone":"analysis","mode":"draft","mounts":{"dock":"top"}}}`, http.StatusOK)
	vDraft := getView()
	for _, it := range vDraft.Items {
		if it.ID == "continue" && (it.Mode != "draft" || !it.Modified) {
			t.Fatalf("expected continue in draft mode, got %+v", it)
		}
	}
	post(`{"action":"reset","id":"continue"}`, http.StatusOK)
	vResetCont := getView()
	for _, it := range vResetCont.Items {
		if it.ID == "continue" && (it.Mode != "send" || it.Modified) {
			t.Fatalf("expected continue reset back to send mode, got %+v", it)
		}
	}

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
	s.setExt(newExtHost(s, s.currentSuper(), s.home))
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

	if _, err := s.currentExt().configure(featureSmallModel, func(st *ExtSetting) { st.Enabled = true }); err != nil {
		t.Fatalf("enable small-model: %v", err)
	}
	p, err := s.currentExt().smallModel.upsertProvider(SmallModelUpsert{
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
	s.currentSuper().mu.Lock()
	s.currentSuper().st.Threads["chat:main"] = &Thread{ID: "chat:main"}
	s.currentSuper().st.Workers["w-outcome"] = &Worker{Name: "w-outcome", Kind: "codex", Thread: "chat:main", Status: "done"}
	s.currentSuper().mu.Unlock()

	sendReport := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superReport(rec, httptest.NewRequest("POST", "/api/super/report", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("superReport = %d: %s", rec.Code, rec.Body)
		}
	}

	sendReport(`{"worker":"w-outcome","text":"ERROR: unit test exit 1"}`)
	if got := s.currentSuper().st.Workers["w-outcome"].LastTurnOutcome; got != "error" {
		t.Fatalf("last_turn_outcome = %q, want error", got)
	}
	sum := summarizeWorkers([]*Worker{s.currentSuper().st.Workers["w-outcome"]}, nil)
	if sum[0].LastTurnOutcome != "error" {
		t.Fatalf("workerSummary.LastTurnOutcome = %q, want error", sum[0].LastTurnOutcome)
	}

	sendReport(`{"worker":"w-outcome","text":"BLOCKED: waiting for credentials"}`)
	if got := s.currentSuper().st.Workers["w-outcome"].LastTurnOutcome; got != "blocked" {
		t.Fatalf("last_turn_outcome = %q, want blocked", got)
	}

	sendReport(`{"worker":"w-outcome","text":"all checks passed"}`)
	if got := s.currentSuper().st.Workers["w-outcome"].LastTurnOutcome; got != "" {
		t.Fatalf("last_turn_outcome = %q, want empty on ok", got)
	}

	sendReport(`{"worker":"w-outcome","text":"done with warning","outcome":"error"}`)
	if got := s.currentSuper().st.Workers["w-outcome"].LastTurnOutcome; got != "error" {
		t.Fatalf("explicit outcome = %q, want error", got)
	}
}

func TestPromptButtonsImportValidationAndFreshEmptyExport(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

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
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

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

	if _, err := s.currentExt().configure(featureSmallModel, func(st *ExtSetting) { st.Enabled = true }); err != nil {
		t.Fatalf("enable small-model: %v", err)
	}
	p, err := s.currentExt().smallModel.upsertProvider(SmallModelUpsert{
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
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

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

// P1-1: Default Router streaming preview (local Claude, local Codex, and remote node)
// must emit chunk 1 incrementally BEFORE the CLI process finishes chunk 2.
func TestPromptButtonsRouterStreamIncrementalLocalAndNode(t *testing.T) {
	installFakeStreamingCLI := func(t *testing.T, name, releaseFile, chunk1JSON, chunk2JSON, doneJSON string) {
		t.Helper()
		script := "printf '%s\\n' '" + chunk1JSON + "'\n" +
			"i=0\n" +
			"while [ ! -f '" + releaseFile + "' ] && [ $i -lt 200 ]; do\n" +
			"  sleep 0.02\n" +
			"  i=$((i+1))\n" +
			"done\n" +
			"printf '%s\\n' '" + chunk2JSON + "'\n" +
			"printf '%s\\n' '" + doneJSON + "'"
		fakeAgentBin(t, name, script)
	}

	t.Run("local_claude", func(t *testing.T) {
		s, _ := newHandoverTestEnv(t)
		s.setExt(newExtHost(s, s.currentSuper(), s.home))
		release := filepath.Join(t.TempDir(), "release-claude")
		installFakeStreamingCLI(t, "claude", release,
			`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"第一段路由流"}}}`,
			`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"第二段完成"}}}`,
			`{"type":"result","result":"第一段路由流第二段完成","is_error":false}`,
		)
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "claude"
		s.currentSuper().st.Settings.RouterMachine = ""
		s.currentSuper().mu.Unlock()

		firstArrived := make(chan struct{}, 1)
		rec := &blockingStreamRecorder{
			onWrite: func(chunk string) error {
				if strings.Contains(chunk, "第一段路由流") {
					select {
					case firstArrived <- struct{}{}:
					default:
					}
				}
				return nil
			},
		}
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`))
			s.superPromptPreview(rec, req)
		}()

		select {
		case <-firstArrived:
		case <-time.After(5 * time.Second):
			rec.mu.Lock()
			got := rec.buf.String()
			rec.mu.Unlock()
			t.Fatalf("did not receive chunk 1 before release; got: %s", got)
		}
		rec.mu.Lock()
		beforeRelease := rec.buf.String()
		rec.mu.Unlock()
		if strings.Contains(beforeRelease, "第二段完成") || strings.Contains(beforeRelease, "event: done") {
			t.Fatalf("chunk 2/done arrived prematurely: %s", beforeRelease)
		}
		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		<-doneCh
		rec.mu.Lock()
		finalSSE := rec.buf.String()
		rec.mu.Unlock()
		if !strings.Contains(finalSSE, "第二段完成") || !strings.Contains(finalSSE, "event: done") {
			t.Fatalf("missing chunk 2 or done in final SSE: %s", finalSSE)
		}
	})

	t.Run("local_codex", func(t *testing.T) {
		release := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Codex首段\"}\n\n")
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Codex末段\"}\n\n")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Codex首段Codex末段\"}]}]}}\n\n")
			if fl != nil {
				fl.Flush()
			}
		}))
		defer upstream.Close()

		codexHome := t.TempDir()
		cfg := fmt.Sprintf("model = \"gpt-5.4\"\nmodel_provider = \"localmock\"\n\n[model_providers.localmock]\nname = \"localmock\"\nbase_url = %q\nwire_api = \"responses\"\nrequires_openai_auth = false\n", upstream.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		s, _ := newHandoverTestEnv(t)
		s.setExt(newExtHost(s, s.currentSuper(), s.home))
		fakeAgentBin(t, "codex", "exit 99")

		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "codex"
		s.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		s.currentSuper().st.Settings.RouterMachine = ""
		s.currentSuper().mu.Unlock()

		firstArrived := make(chan struct{}, 1)
		rec := &blockingStreamRecorder{
			onWrite: func(chunk string) error {
				if strings.Contains(chunk, "Codex首段") {
					select {
					case firstArrived <- struct{}{}:
					default:
					}
				}
				return nil
			},
		}
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`))
			s.superPromptPreview(rec, req)
		}()

		select {
		case <-firstArrived:
		case <-time.After(5 * time.Second):
			close(release)
			<-doneCh
			rec.mu.Lock()
			got := rec.buf.String()
			rec.mu.Unlock()
			t.Fatalf("codex chunk 1 did not stream before release; got: %s", got)
		}
		rec.mu.Lock()
		beforeRelease := rec.buf.String()
		rec.mu.Unlock()
		if strings.Contains(beforeRelease, "Codex末段") || strings.Contains(beforeRelease, "event: done") {
			close(release)
			<-doneCh
			t.Fatalf("codex chunk 2/done arrived prematurely: %s", beforeRelease)
		}
		close(release)
		<-doneCh
		rec.mu.Lock()
		finalSSE := rec.buf.String()
		rec.mu.Unlock()
		if !strings.Contains(finalSSE, "Codex末段") || !strings.Contains(finalSSE, "event: done") {
			t.Fatalf("codex final SSE missing completion: %s", finalSSE)
		}
	})

	t.Run("real_codex_node_stream", func(t *testing.T) {
		realCodex, err := exec.LookPath("codex")
		if err != nil {
			t.Skip("codex binary not installed in PATH")
		}
		releaseChunk2 := make(chan struct{})
		var modeMu sync.Mutex
		upstreamMode := "stream"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			sendEv := func(name string, payload any) {
				b, _ := json.Marshal(payload)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
				if fl != nil {
					fl.Flush()
				}
			}
			modeMu.Lock()
			mode := upstreamMode
			modeMu.Unlock()

			sendEv("response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_1", "status": "in_progress"}})
			sendEv("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}})
			sendEv("response.content_part.added", map[string]any{"type": "response.content_part.added", "item_id": "msg_1", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": ""}})
			sendEv("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": "真实Codex节点首段"})
			if mode == "incomplete" {
				sendEv("response.incomplete", map[string]any{"type": "response.incomplete", "response": map[string]any{"id": "resp_1", "status": "incomplete", "incomplete_details": map[string]any{"reason": "max_output_tokens"}}})
				return
			}
			select {
			case <-releaseChunk2:
			case <-r.Context().Done():
				return
			}
			sendEv("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": "真实Codex节点尾段"})
			sendEv("response.output_text.done", map[string]any{"type": "response.output_text.done", "item_id": "msg_1", "output_index": 0, "content_index": 0, "text": "真实Codex节点首段真实Codex节点尾段"})
			sendEv("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "status": "completed", "content": []map[string]any{{"type": "output_text", "text": "真实Codex节点首段真实Codex节点尾段"}}}})
			sendEv("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_1", "status": "completed", "output": []map[string]any{{"id": "msg_1", "type": "message", "role": "assistant", "status": "completed", "content": []map[string]any{{"type": "output_text", "text": "真实Codex节点首段真实Codex节点尾段"}}}}}})
		}))
		defer upstream.Close()

		codexHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-test"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := fmt.Sprintf("model = \"gpt-5.4\"\nmodel_provider = \"mock\"\n\n[model_providers.mock]\nname = \"mock\"\nbase_url = %q\nwire_api = \"responses\"\nenv_key = \"OPENAI_API_KEY\"\n", upstream.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("OPENAI_API_KEY", "sk-test")

		nodeSrv, _ := newHandoverTestEnv(t)
		hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
		s, _ := newHandoverTestEnv(t)
		s.herdr = hub
		s.setExt(newExtHost(s, s.currentSuper(), s.home))

		prev, had := binCache.Load("codex")
		binCache.Store("codex", realCodex)
		t.Cleanup(func() {
			if had {
				binCache.Store("codex", prev)
			} else {
				binCache.Delete("codex")
			}
		})

		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "codex"
		s.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		s.currentSuper().st.Settings.RouterMachine = machine.ID
		s.currentSuper().mu.Unlock()

		firstArrived := make(chan struct{}, 1)
		rec := &blockingStreamRecorder{
			onWrite: func(chunk string) error {
				if strings.Contains(chunk, "真实Codex节点首段") {
					select {
					case firstArrived <- struct{}{}:
					default:
					}
				}
				return nil
			},
		}
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`))
			s.superPromptPreview(rec, req)
		}()

		select {
		case <-firstArrived:
		case <-time.After(15 * time.Second):
			close(releaseChunk2)
			<-doneCh
			rec.mu.Lock()
			got := rec.buf.String()
			rec.mu.Unlock()
			t.Fatalf("real Codex NodeRoutes chunk 1 did not stream before release; got: %s", got)
		}
		rec.mu.Lock()
		beforeRelease := rec.buf.String()
		rec.mu.Unlock()
		if strings.Contains(beforeRelease, "真实Codex节点尾段") || strings.Contains(beforeRelease, "event: done") {
			close(releaseChunk2)
			<-doneCh
			t.Fatalf("real Codex NodeRoutes chunk 2/done arrived prematurely: %s", beforeRelease)
		}
		close(releaseChunk2)
		<-doneCh
		rec.mu.Lock()
		finalSSE := rec.buf.String()
		rec.mu.Unlock()
		if !strings.Contains(finalSSE, "真实Codex节点尾段") || !strings.Contains(finalSSE, "event: done") {
			t.Fatalf("real Codex NodeRoutes final SSE missing completion: %s", finalSSE)
		}

		// Also verify real Codex incomplete response emits event: error and ZERO event: done.
		modeMu.Lock()
		upstreamMode = "incomplete"
		modeMu.Unlock()
		recInc := httptest.NewRecorder()
		s.superPromptPreview(recInc, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`)))
		incSSE := recInc.Body.String()
		if strings.Contains(incSSE, "event: done") || !strings.Contains(incSSE, "event: error") {
			t.Fatalf("real Codex incomplete stream must emit event: error and never event: done; got: %s", incSSE)
		}
	})

	t.Run("remote_node_stream", func(t *testing.T) {
		nodeSrv, _ := newHandoverTestEnv(t)
		hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
		s, _ := newHandoverTestEnv(t)
		s.herdr = hub
		s.setExt(newExtHost(s, s.currentSuper(), s.home))
		release := filepath.Join(t.TempDir(), "release-node")
		installFakeStreamingCLI(t, "claude", release,
			`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"远端节点首段"}}}`,
			`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"远端节点尾段"}}}`,
			`{"type":"result","result":"远端节点首段远端节点尾段","is_error":false}`,
		)
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "claude"
		s.currentSuper().st.Settings.RouterMachine = machine.ID
		s.currentSuper().mu.Unlock()

		firstArrived := make(chan struct{}, 1)
		rec := &blockingStreamRecorder{
			onWrite: func(chunk string) error {
				if strings.Contains(chunk, "远端节点首段") {
					select {
					case firstArrived <- struct{}{}:
					default:
					}
				}
				return nil
			},
		}
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"润色","stream":true}`))
			s.superPromptPreview(rec, req)
		}()

		select {
		case <-firstArrived:
		case <-time.After(5 * time.Second):
			rec.mu.Lock()
			got := rec.buf.String()
			rec.mu.Unlock()
			t.Fatalf("remote node chunk 1 did not stream before release; got: %s", got)
		}
		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		<-doneCh
		rec.mu.Lock()
		finalSSE := rec.buf.String()
		rec.mu.Unlock()
		if !strings.Contains(finalSSE, "远端节点尾段") || !strings.Contains(finalSSE, "event: done") {
			t.Fatalf("remote node final SSE missing completion: %s", finalSSE)
		}
	})
}

// P1-2: Truncated SSE (EOF without protocol completion signal) and upstream error
// frames must emit event: error and NEVER event: done across all three protocols.
func TestPromptButtonsStreamTruncationAndUpstreamErrors(t *testing.T) {
	cases := []struct {
		name     string
		proto    string
		body     string
		wantDone bool
	}{
		{
			name:     "openai_chat_truncated_eof",
			proto:    smallModelProtoOpenAIChat,
			body:     "data: {\"choices\":[{\"delta\":{\"content\":\"半截文本\"}}]}\n\n",
			wantDone: false,
		},
		{
			name:     "openai_chat_done",
			proto:    smallModelProtoOpenAIChat,
			body:     "data: {\"choices\":[{\"delta\":{\"content\":\"完整文本\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantDone: true,
		},
		{
			name:     "openai_chat_finish_reason_length",
			proto:    smallModelProtoOpenAIChat,
			body:     "data: {\"choices\":[{\"delta\":{\"content\":\"半截长度截断\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n",
			wantDone: false,
		},
		{
			name:     "openai_chat_finish_reason_content_filter",
			proto:    smallModelProtoOpenAIChat,
			body:     "data: {\"choices\":[{\"delta\":{\"content\":\"半截过滤截断\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n",
			wantDone: false,
		},
		{
			name:     "openai_responses_truncated_eof",
			proto:    smallModelProtoOpenAIResponses,
			body:     "data: {\"type\":\"response.output_text.delta\",\"delta\":\"半截\"}\n\n",
			wantDone: false,
		},
		{
			name:     "openai_responses_incomplete_max_tokens",
			proto:    smallModelProtoOpenAIResponses,
			body:     "data: {\"type\":\"response.output_text.delta\",\"delta\":\"半截长度\"}\n\ndata: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
			wantDone: false,
		},
		{
			name:     "openai_responses_failed_event",
			proto:    smallModelProtoOpenAIResponses,
			body:     "data: {\"type\":\"response.output_text.delta\",\"delta\":\"半截\"}\n\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"rate_limit\"}}}\n\n",
			wantDone: false,
		},
		{
			name:     "openai_responses_completed",
			proto:    smallModelProtoOpenAIResponses,
			body:     "data: {\"type\":\"response.output_text.delta\",\"delta\":\"完整\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n",
			wantDone: true,
		},
		{
			name:     "anthropic_truncated_eof",
			proto:    smallModelProtoAnthropicMessages,
			body:     "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"半截\"}}\n\n",
			wantDone: false,
		},
		{
			name:     "anthropic_stop_reason_max_tokens",
			proto:    smallModelProtoAnthropicMessages,
			body:     "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"半截上限\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
			wantDone: false,
		},
		{
			name:     "anthropic_stop_reason_refusal",
			proto:    smallModelProtoAnthropicMessages,
			body:     "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"半截拒绝\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"refusal\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
			wantDone: false,
		},
		{
			name:     "anthropic_error_event",
			proto:    smallModelProtoAnthropicMessages,
			body:     "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"半截\"}}\n\ndata: {\"type\":\"error\",\"error\":{\"message\":\"overloaded\"}}\n\n",
			wantDone: false,
		},
		{
			name:     "anthropic_message_stop_end_turn",
			proto:    smallModelProtoAnthropicMessages,
			body:     "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"完整\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
			wantDone: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			s, _ := newHandoverTestEnv(t)
			s.setExt(newExtHost(s, s.currentSuper(), s.home))
			if _, err := s.currentExt().configure(featureSmallModel, func(st *ExtSetting) { st.Enabled = true }); err != nil {
				t.Fatal(err)
			}
			p, err := s.currentExt().smallModel.upsertProvider(SmallModelUpsert{
				Name: "mock", Protocol: tc.proto, BaseURL: srv.URL, Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-test",
			})
			if err != nil {
				t.Fatal(err)
			}
			prefBody, _ := json.Marshal(map[string]any{
				"action": "set_prefs", "preview_engine": "small-model",
				"preview_provider_id": p.ID, "preview_model": "m1",
			})
			recPref := httptest.NewRecorder()
			s.superPromptButtonsPost(recPref, httptest.NewRequest("POST", "/api/prompt-buttons", bytes.NewReader(prefBody)))

			rec := httptest.NewRecorder()
			s.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"q","question":"p","stream":true}`)))
			out := rec.Body.String()
			hasDone := strings.Contains(out, "event: done")
			hasErr := strings.Contains(out, "event: error")
			if tc.wantDone && (!hasDone || hasErr) {
				t.Fatalf("want event: done without error, got: %s", out)
			}
			if !tc.wantDone && (hasDone || !hasErr) {
				t.Fatalf("truncated/error stream must emit event: error and NEVER event: done, got: %s", out)
			}
		})
	}
}

// P1-4: 4-scene GIF endpoint generates a real 4-frame GIF89a in hub uploads,
// zero messages are sent prior to confirmation, and confirmed /api/inbox/reply
// delivers the exact target chat + text + GIF bytes through the Lark connector.
func TestPromptButtonsGifGenerationAndLarkConnectorDelivery(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capSendImages, capLarkInbox)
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
			return extproto.SendResult{MessageID: "gif-msg-1"}, nil
		}
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
	}, nil)
	go host.Serve(t.Context())
	go adapter.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: host, proc: extProcState{State: extRunning}}
	h.sets[featurePromptButtons] = ExtSetting{ID: featurePromptButtons, Enabled: true}
	h.mu.Unlock()

	c, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_team_brief", ID: "m1", At: time.Now(), Live: true, Text: "欢迎同步进展", SenderName: "群成员",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: Generate real 4-scene GIF artifact via POST /api/prompt-buttons/gif
	gifReq := `{"title":"Duomu Release","text":"1. 第1幕 背景与痛点\n2. 第2幕 快捷按钮解法\n3. 第3幕 效率提升\n4. 第4幕 立即体验"}`
	gifRec := httptest.NewRecorder()
	sp.s.superPromptButtonsGIF(gifRec, httptest.NewRequest("POST", "/api/prompt-buttons/gif", strings.NewReader(gifReq)))
	if gifRec.Code != http.StatusOK {
		t.Fatalf("POST /api/prompt-buttons/gif = %d: %s", gifRec.Code, gifRec.Body.String())
	}
	var artifact struct {
		Path    string   `json:"path"`
		Name    string   `json:"name"`
		Mime    string   `json:"mime"`
		Size    int      `json:"size"`
		Frames  int      `json:"frames"`
		Scenes  []string `json:"scenes"`
		DataURL string   `json:"data_url"`
	}
	if err := json.Unmarshal(gifRec.Body.Bytes(), &artifact); err != nil {
		t.Fatal(err)
	}
	if artifact.Frames != 4 || artifact.Mime != "image/gif" || !strings.HasPrefix(artifact.DataURL, "data:image/gif;base64,") {
		t.Fatalf("unexpected gif artifact metadata: %+v", artifact)
	}
	fileBytes, err := os.ReadFile(artifact.Path)
	if err != nil {
		t.Fatalf("read generated gif file: %v", err)
	}
	decoded, err := gif.DecodeAll(bytes.NewReader(fileBytes))
	if err != nil || len(decoded.Image) != 4 {
		t.Fatalf("expected valid 4-frame GIF, err=%v frames=%d", err, len(decoded.Image))
	}

	// Step 2: Before human confirmation, connector receives ZERO messages.
	select {
	case unexpected := <-requests:
		t.Fatalf("unexpected unconfirmed send: %+v", unexpected)
	default:
	}

	// Step 3: Confirmed send via /api/inbox/reply attaches the exact GIF file to selected Feishu chat.
	replyPayload, _ := json.Marshal(map[string]any{
		"id":    c.ID,
		"text":  "团队四幕简报已整理完成",
		"files": []inboxReplyFile{{Path: artifact.Path, Name: artifact.Name, Mime: artifact.Mime}},
	})
	replyRec := httptest.NewRecorder()
	sp.s.inboxReply(replyRec, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(replyPayload)))
	if replyRec.Code != http.StatusOK || !strings.Contains(replyRec.Body.String(), `"state":"sent"`) {
		t.Fatalf("POST /api/inbox/reply = %d: %s", replyRec.Code, replyRec.Body.String())
	}
	select {
	case sent := <-requests:
		if sent.Chat != "oc_team_brief" || !strings.Contains(sent.Text, "团队四幕简报已整理完成") {
			t.Fatalf("wrong recipient or text: %+v", sent)
		}
		wantB64 := base64.StdEncoding.EncodeToString(fileBytes)
		if len(sent.Images) != 1 || sent.Images[0].Mime != "image/gif" || sent.Images[0].Data != wantB64 {
			t.Fatalf("GIF image attachment mismatch: images=%d files=%d", len(sent.Images), len(sent.Files))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Lark connector send")
	}
}

// P1-5: inspectWorkerTurnOutcome resolves standard Claude config dir separated
// from Worker.Cwd, routes remote workers to their node's /api/panes/{id}/last?outcome=1,
// and never stamps stale errors when a new turn starts while IO is in flight.
func TestWorkerOutcomeInspectorStandardConfigDirRemoteNodeAndTurnRace(t *testing.T) {
	t.Run("local_standard_claude_config_dir", func(t *testing.T) {
		s, _ := newHandoverTestEnv(t)
		projDir := t.TempDir() // Separate from s.home/.claude/projects/...
		sessID := "sess-standard-claude"
		logDir := filepath.Join(claudeRoot(s.home), "projects", "encoded-proj")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatal(err)
		}
		failLines := strings.Join([]string{
			`{"type":"user","message":{"content":"check build"}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test"}}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"exit status 1","is_error":true}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"build failed"}]}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(logDir, sessID+".jsonl"), []byte(failLines), 0o600); err != nil {
			t.Fatal(err)
		}
		w := &Worker{
			Name: "w-local-claude", Kind: "claude", Cwd: projDir,
			Session: sessID, Status: "done", CompletionSeq: 2, CreatedAt: time.Now(),
		}
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Workers[w.Name] = w
		s.currentSuper().mu.Unlock()

		s.currentSuper().inspectWorkerTurnOutcome(t.Context(), w)
		s.currentSuper().mu.Lock()
		got := w.LastTurnOutcome
		s.currentSuper().mu.Unlock()
		if got != "error" {
			t.Fatalf("LastTurnOutcome = %q, want %q when log is in standard claudeRoot", got, "error")
		}
	})

	t.Run("remote_node_and_fast_next_turn_guard", func(t *testing.T) {
		blockReq := make(chan struct{})
		releaseReq := make(chan struct{})
		var reqCount int
		var mu sync.Mutex
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/panes/{id}/last", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("outcome") != "1" {
				http.Error(w, "missing outcome=1", http.StatusBadRequest)
				return
			}
			mu.Lock()
			reqCount++
			n := reqCount
			mu.Unlock()
			if n == 2 {
				close(blockReq)
				<-releaseReq
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"has_transcript":       true,
				"last_turn_tool_error": true,
				"pane":                 r.PathValue("id"),
				"session":              r.URL.Query().Get("session"),
			})
		})
		hub, machine := remoteNode(t, newFakeHerdr(t), mux, true)
		s, _ := newHandoverTestEnv(t)
		s.herdr = hub

		// Case A: Remote worker settles on a failed tool call -> LastTurnOutcome="error".
		w := &Worker{
			Name: "w-remote", Kind: "claude", PaneID: join("p1", machine.ID),
			Session: "s-remote-1", Status: "done", CompletionSeq: 3, CreatedAt: time.Now(),
		}
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Workers[w.Name] = w
		s.currentSuper().mu.Unlock()
		s.currentSuper().inspectWorkerTurnOutcome(t.Context(), w)
		s.currentSuper().mu.Lock()
		gotA := w.LastTurnOutcome
		s.currentSuper().mu.Unlock()
		if gotA != "error" {
			t.Fatalf("remote LastTurnOutcome = %q, want %q", gotA, "error")
		}

		// Case B: While remote outcome IO is in flight, a new turn completes (CompletionSeq advances) -> stale error discarded!
		s.currentSuper().mu.Lock()
		w.LastTurnOutcome = ""
		w.CompletionSeq = 4
		s.currentSuper().mu.Unlock()

		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			s.currentSuper().inspectWorkerTurnOutcome(t.Context(), w)
		}()
		<-blockReq
		s.currentSuper().mu.Lock()
		w.CompletionSeq = 5 // Next turn finished while old turn's outcome IO was still running
		s.currentSuper().mu.Unlock()
		close(releaseReq)
		<-doneCh

		s.currentSuper().mu.Lock()
		gotB := w.LastTurnOutcome
		s.currentSuper().mu.Unlock()
		if gotB != "" {
			t.Fatalf("stale turn error leaked onto newer turn: LastTurnOutcome = %q", gotB)
		}
	})

	t.Run("real_node_routes_session_mismatch_rejected", func(t *testing.T) {
		nodeSrv, nodeHerdr := newHandoverTestEnv(t)
		projDir := t.TempDir()
		logDir := filepath.Join(claudeRoot(nodeSrv.home), "projects", "encoded-mismatch")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Session A succeeded cleanly; Session B failed a tool call.
		okLog := strings.Join([]string{
			`{"type":"user","message":{"content":"task A"}}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"session A done"}]}}`,
		}, "\n") + "\n"
		failLog := strings.Join([]string{
			`{"type":"user","message":{"content":"task B"}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tb1","name":"Bash","input":{"command":"false"}}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tb1","content":"exit 1","is_error":true}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"session B failed"}]}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(logDir, "sess-A.jsonl"), []byte(okLog), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logDir, "sess-B.jsonl"), []byte(failLog), 0o600); err != nil {
			t.Fatal(err)
		}

		nodeHerdr.mu.Lock()
		nodeHerdr.panes["p1"] = &fakePane{ws: "w1", name: "w-pane", kind: "claude", cwd: projDir, session: "sess-B"}
		nodeHerdr.mu.Unlock()

		hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
		s, _ := newHandoverTestEnv(t)
		s.herdr = hub

		// Direct node /last?outcome=1&session=sess-A must reject with 409 session_mismatch.
		client, err := hub.Client(machine.ID)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Get("http://node/api/panes/p1/last?screen=0&outcome=1&session=sess-A")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("GET /api/panes/p1/last?outcome=1&session=sess-A status = %d, want 409", resp.StatusCode)
		}

		// Hub worker recording sess-A must NOT inherit sess-B's failure.
		w := &Worker{
			Name: "w-sess-a", Kind: "claude", PaneID: join("p1", machine.ID),
			Session: "sess-A", Status: "done", CompletionSeq: 2, CreatedAt: time.Now(),
		}
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Workers[w.Name] = w
		s.currentSuper().mu.Unlock()
		s.currentSuper().inspectWorkerTurnOutcome(t.Context(), w)
		s.currentSuper().mu.Lock()
		got := w.LastTurnOutcome
		s.currentSuper().mu.Unlock()
		if got != "" {
			t.Fatalf("cross-session failure leaked from sess-B into sess-A: LastTurnOutcome = %q", got)
		}

		// Local mismatch guard: pane switched to sess-B (failed), worker still on sess-A -> must NOT mark error!
		localW := &Worker{
			Name: "w-local-a", Kind: "claude", PaneID: "p1", Cwd: projDir,
			Session: "sess-A", Status: "done", CompletionSeq: 2, CreatedAt: time.Now(),
		}
		nodeSrv.currentSuper().mu.Lock()
		nodeSrv.currentSuper().st.Workers[localW.Name] = localW
		nodeSrv.currentSuper().mu.Unlock()
		nodeSrv.currentSuper().inspectWorkerTurnOutcome(t.Context(), localW)
		nodeSrv.currentSuper().mu.Lock()
		gotLocal := localW.LastTurnOutcome
		nodeSrv.currentSuper().mu.Unlock()
		if gotLocal != "" {
			t.Fatalf("local cross-session failure leaked from sess-B into sess-A: LastTurnOutcome = %q", gotLocal)
		}
	})
}

// R3 P1-5: Chinese 4-scene GIFs render actual Chinese titles and scene captions
// so distinct Chinese storyboards produce distinct frame pixels (both OpenType
// system CJK font and embedded OFL CJK14 fallback).
func TestPromptButtonsGifChineseContentDistinctPixels(t *testing.T) {
	compareFrames := func(t *testing.T, label string, gifA, gifB []byte) {
		t.Helper()
		decA, err := gif.DecodeAll(bytes.NewReader(gifA))
		if err != nil || len(decA.Image) != 4 {
			t.Fatalf("%s decode A failed: err=%v frames=%d", label, err, len(decA.Image))
		}
		decB, err := gif.DecodeAll(bytes.NewReader(gifB))
		if err != nil || len(decB.Image) != 4 {
			t.Fatalf("%s decode B failed: err=%v frames=%d", label, err, len(decB.Image))
		}
		if bytes.Equal(gifA, gifB) {
			t.Fatalf("%s: two distinct Chinese storyboards produced byte-identical GIFs (%d bytes)", label, len(gifA))
		}
		for f := 0; f < 4; f++ {
			imgA, imgB := decA.Image[f], decB.Image[f]
			diff := 0
			b := imgA.Bounds()
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					r1, g1, b1, a1 := imgA.At(x, y).RGBA()
					r2, g2, b2, a2 := imgB.At(x, y).RGBA()
					if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
						diff++
					}
				}
			}
			if diff < 100 {
				t.Fatalf("%s frame %d has only %d differing pixels between distinct Chinese inputs", label, f, diff)
			}
		}
	}

	scenesA := parsePromptGifScenes("团队发布流程", "整理订单、同步审批、上线接入、培训同事")
	scenesB := parsePromptGifScenes("晚餐烹饪步骤", "出门买菜、准备调味、小火慢煮、晚餐开饭")
	if scenesA[0] != "整理订单" || scenesA[3] != "培训同事" || scenesB[0] != "出门买菜" || scenesB[3] != "晚餐开饭" {
		t.Fatalf("unexpected parsed Chinese scenes: A=%v B=%v", scenesA, scenesB)
	}

	t.Run("system_opentype_cjk", func(t *testing.T) {
		gifA, err := buildFourSceneIntroGIF("团队发布流程", scenesA)
		if err != nil {
			t.Fatal(err)
		}
		gifB, err := buildFourSceneIntroGIF("晚餐烹饪步骤", scenesB)
		if err != nil {
			t.Fatal(err)
		}
		compareFrames(t, "system", gifA, gifB)
	})

	t.Run("embedded_cjk14_fallback", func(t *testing.T) {
		t.Setenv("DUOMU_GIF_FONT", "embedded")
		gifA, err := buildFourSceneIntroGIF("团队发布流程", scenesA)
		if err != nil {
			t.Fatal(err)
		}
		gifB, err := buildFourSceneIntroGIF("晚餐烹饪步骤", scenesB)
		if err != nil {
			t.Fatal(err)
		}
		compareFrames(t, "embedded", gifA, gifB)
	})
}

// Verify Codex custom provider carry, Claude safe env carry,
// default auto-small-model fast path, and low-effort Router preview.
func TestPromptButtonsFastDefaultAndProviderCarry(t *testing.T) {
	t.Run("codex_custom_provider_carried_in_sync_aside", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		tomlCfg := `model = "gpt-5.4"
model_provider = "openai_http"
model_catalog_json = "/tmp/catalog.json"

[model_providers.openai_http]
name = "openai_http"
base_url = "http://127.0.0.1:9999/v1"
wire_api = "responses"
`
		if err := os.WriteFile(cfgPath, []byte(tomlCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := codexLaunchConfig(filepath.Dir(cfgPath), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		args, _, err := codexConfigProviderArgs(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(args, " ")
		for _, want := range []string{
			`model_provider="openai_http"`,
			`model_catalog_json="/tmp/catalog.json"`,
			`model_providers.openai_http.base_url="http://127.0.0.1:9999/v1"`,
			`model_providers.openai_http.wire_api="responses"`,
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("codexConfigProviderArgs missing %q in %q", want, got)
			}
		}
	})

	t.Run("claude_safe_env_carried_without_hooks_or_unrelated_vars", func(t *testing.T) {
		home := t.TempDir()
		cdir := claudeRoot(home)
		if err := os.MkdirAll(cdir, 0o755); err != nil {
			t.Fatal(err)
		}
		settings := `{"env":{"ANTHROPIC_BASE_URL":"https://relay.example","ANTHROPIC_MODEL":"sonnet-fast","UNRELATED_SECRET":"nope"},"hooks":{"PreToolUse":[{"cmd":"echo bad"}]}}`
		if err := os.WriteFile(filepath.Join(cdir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ANTHROPIC_BASE_URL", "")
		os.Unsetenv("ANTHROPIC_BASE_URL")
		os.Unsetenv("ANTHROPIC_MODEL")
		got := claudeSettingsSafeEnv(home)
		if got["ANTHROPIC_BASE_URL"] != "https://relay.example" || got["ANTHROPIC_MODEL"] != "sonnet-fast" {
			t.Fatalf("expected safe ANTHROPIC_* env, got %+v", got)
		}
		if _, leaked := got["UNRELATED_SECRET"]; leaked {
			t.Fatalf("unrelated env leaked: %+v", got)
		}
	})

	t.Run("legacy_empty_engine_stays_on_router_and_explicit_auto_uses_small_model", func(t *testing.T) {
		smallCalled := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			smallCalled++
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"小模型自动加速\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"第二段\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()

		s, _ := newHandoverTestEnv(t)
		s.setExt(newExtHost(s, s.currentSuper(), s.home))
		fakeAgentBin(t, "claude", `printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"调度模型回复"}}}'
printf '%s\n' '{"type":"result","is_error":false,"result":"调度模型回复"}'`)
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "claude"
		s.currentSuper().mu.Unlock()
		if _, err := s.currentExt().configure(featureSmallModel, func(st *ExtSetting) { st.Enabled = true }); err != nil {
			t.Fatal(err)
		}
		if _, err := s.currentExt().smallModel.upsertProvider(SmallModelUpsert{
			Name: "fast", Protocol: smallModelProtoOpenAIChat, BaseURL: srv.URL, Models: []string{"mini-fast"}, DefaultModel: "mini-fast", APIKey: "sk-test",
		}); err != nil {
			t.Fatal(err)
		}
		// 1. Legacy "" ("跟随调度模型") MUST NOT silently send to small-model (stream + sync).
		rec := httptest.NewRecorder()
		s.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		out := rec.Body.String()
		if smallCalled != 0 || !strings.Contains(out, `"engine":"router"`) || !strings.Contains(out, "调度模型回复") {
			t.Fatalf("legacy empty preview_engine must stay on router; smallCalled=%d out=%s", smallCalled, out)
		}
		recSync := httptest.NewRecorder()
		s.superPromptPreview(recSync, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":false}`)))
		if smallCalled != 0 || !strings.Contains(recSync.Body.String(), `"engine":"router"`) {
			t.Fatalf("legacy empty preview_engine sync must stay on router; smallCalled=%d out=%s", smallCalled, recSync.Body.String())
		}

		// 2. Explicit "auto" uses ready small-model and emits event: meta EXACTLY ONCE (P2).
		recSet := httptest.NewRecorder()
		s.superPromptButtonsPost(recSet, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(`{"action":"set_prefs","preview_engine":"auto"}`)))
		if recSet.Code != http.StatusOK {
			t.Fatalf("set_prefs auto failed: %d %s", recSet.Code, recSet.Body.String())
		}
		recAuto := httptest.NewRecorder()
		s.superPromptPreview(recAuto, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		autoOut := recAuto.Body.String()
		if smallCalled != 1 || !strings.Contains(autoOut, `"engine":"small-model"`) || !strings.Contains(autoOut, "小模型自动加速") || !strings.Contains(autoOut, "event: done") {
			t.Fatalf("explicit auto did not use small-model: smallCalled=%d out=%s", smallCalled, autoOut)
		}
		if gotMeta := strings.Count(autoOut, "event: meta"); gotMeta != 1 {
			t.Fatalf("P2: expected exactly 1 meta event on small-model stream, got %d:\n%s", gotMeta, autoOut)
		}

		// 3. Explicit "router" normalizes to Follow Router and routes back to Router.
		recRtr := httptest.NewRecorder()
		s.superPromptButtonsPost(recRtr, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(`{"action":"set_prefs","preview_engine":"router"}`)))
		if recRtr.Code != http.StatusOK {
			t.Fatalf("set_prefs router failed: %d %s", recRtr.Code, recRtr.Body.String())
		}
		recAfter := httptest.NewRecorder()
		s.superPromptPreview(recAfter, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		if smallCalled != 1 || !strings.Contains(recAfter.Body.String(), `"engine":"router"`) {
			t.Fatalf("router engine must stay on router; smallCalled=%d out=%s", smallCalled, recAfter.Body.String())
		}
	})

	t.Run("router_preview_caps_effort_to_low_and_formats_timeout", func(t *testing.T) {
		if got := fastPreviewEffort(routerView{Kind: "codex", Effort: "xhigh"}); got != "low" {
			t.Fatalf("codex xhigh -> %q, want low", got)
		}
		if got := fastPreviewEffort(routerView{Kind: "claude", Effort: "high"}); got != "low" {
			t.Fatalf("claude high -> %q, want low", got)
		}
		if got := fastPreviewEffort(routerView{Kind: "claude", Effort: ""}); got != "low" {
			t.Fatalf("claude empty -> %q, want low", got)
		}
		if got := fastPreviewEffort(routerView{Kind: "agy", Model: "claude-opus-5-5", Effort: "high"}); got != "low" {
			t.Fatalf("agy claude-opus-5-5 high -> %q, want low", got)
		}
		msg := previewRouterErrorMessage(context.DeadlineExceeded, false)
		if !strings.Contains(msg, "超时") {
			t.Fatalf("expected timeout hint, got %q", msg)
		}
	})
}

// R4 P1-2: Antigravity step_update incremental streaming + fast low effort override on preview.
func TestPromptButtonsR4AgyIncrementalStreaming(t *testing.T) {
	t.Run("parse_step_update_text_delta_and_error", func(t *testing.T) {
		delta, snap, done, err := parseAgyStreamLine([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"第一段大白话"}}`))
		if err != nil || delta != "第一段大白话" || snap != "" || done {
			t.Fatalf("unexpected step_update parse: delta=%q snap=%q done=%v err=%v", delta, snap, done, err)
		}
		_, _, _, err = parseAgyStreamLine([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"ERROR","step_type":"agent_response","error":"quota exceeded"}}`))
		if err == nil || !strings.Contains(err.Error(), "quota exceeded") {
			t.Fatalf("expected step_update error, got %v", err)
		}
	})

	t.Run("agy_node_streams_step_update_chunks_before_completion_and_uses_low_effort", func(t *testing.T) {
		gateFile := filepath.Join(t.TempDir(), "release")
		argsFile := filepath.Join(t.TempDir(), "args.txt")
		binDir := t.TempDir()
		fakeAgy := filepath.Join(binDir, "agy")
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "models" ]; then
  printf 'claude-opus-5-5-low\tClaude Opus 5.5 (Low)\nclaude-opus-5-5-high\tClaude Opus 5.5 (High)\n'
  exit 0
fi
printf '%%s\n' "$@" > %q
read _line
printf '{"event":"init","conversation_id":"c1"}\n'
printf '{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"首段大白话"}}\n'
i=0
while [ ! -f %q ] && [ "$i" -lt 100 ]; do
  sleep 0.02
  i=$((i+1))
done
printf '{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"，第二段补充"}}\n'
printf '{"event":"result","result":{"status":"SUCCESS","response":"首段大白话，第二段补充"}}\n'
`, argsFile, gateFile)
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		prevAgy, hadAgy := binCache.Load("agy")
		binCache.Store("agy", fakeAgy)
		t.Cleanup(func() {
			if hadAgy {
				binCache.Store("agy", prevAgy)
			} else {
				binCache.Delete("agy")
			}
		})

		nodeSrv, _ := newHandoverTestEnv(t)
		hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
		hubSrv, _ := newHandoverTestEnv(t)
		hubSrv.herdr = hub
		hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
		hubSrv.currentSuper().mu.Lock()
		hubSrv.currentSuper().st.Settings.RouterMachine = machine.ID
		hubSrv.currentSuper().st.Settings.RouterKind = "agy"
		hubSrv.currentSuper().st.Settings.RouterModel = "claude-opus-5-5"
		hubSrv.currentSuper().st.Settings.RouterEffort = "high"
		hubSrv.currentSuper().mu.Unlock()

		firstArrived := make(chan struct{}, 1)
		rec := &blockingStreamRecorder{
			onWrite: func(chunk string) error {
				if strings.Contains(chunk, "首段大白话") {
					select {
					case firstArrived <- struct{}{}:
					default:
					}
				}
				return nil
			},
		}
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"备份方案原文","question":"大白话","stream":true}`))
			hubSrv.superPromptPreview(rec, req)
		}()

		select {
		case <-firstArrived:
		case <-time.After(5 * time.Second):
			_ = os.WriteFile(gateFile, []byte("go"), 0o600)
			<-doneCh
			rec.mu.Lock()
			got := rec.buf.String()
			rec.mu.Unlock()
			t.Fatalf("agy NodeRoutes chunk 1 did not stream before release; got: %s", got)
		}
		rec.mu.Lock()
		beforeRelease := rec.buf.String()
		rec.mu.Unlock()
		if strings.Contains(beforeRelease, "第二段补充") || strings.Contains(beforeRelease, "event: done") {
			_ = os.WriteFile(gateFile, []byte("go"), 0o600)
			<-doneCh
			t.Fatalf("agy NodeRoutes chunk 2/done arrived prematurely: %s", beforeRelease)
		}
		_ = os.WriteFile(gateFile, []byte("go"), 0o600)
		<-doneCh
		rec.mu.Lock()
		finalSSE := rec.buf.String()
		rec.mu.Unlock()
		if !strings.Contains(finalSSE, "第二段补充") || !strings.Contains(finalSSE, "event: done") {
			t.Fatalf("agy NodeRoutes final SSE missing completion: %s", finalSSE)
		}
		gotArgs, _ := os.ReadFile(argsFile)
		if !strings.Contains(string(gotArgs), "--effort\nlow\n") {
			t.Fatalf("expected agy preview to downgrade high -> low effort, got args:\n%s", string(gotArgs))
		}
	})

	t.Run("live_agy_three_buttons", func(t *testing.T) {
		if os.Getenv("DUOMU_LIVE_AGY_VERIFY") != "1" {
			t.Skip("set DUOMU_LIVE_AGY_VERIFY=1 to run live agy 3-button streaming probe")
		}
		realAgy, err := exec.LookPath("agy")
		if err != nil {
			t.Skip("agy binary not installed")
		}
		prevAgy, hadAgy := binCache.Load("agy")
		binCache.Store("agy", realAgy)
		t.Cleanup(func() {
			if hadAgy {
				binCache.Store("agy", prevAgy)
			} else {
				binCache.Delete("agy")
			}
		})

		s, _ := newHandoverTestEnv(t)
		s.home, _ = os.UserHomeDir()
		s.setExt(newExtHost(s, s.currentSuper(), s.home))
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "agy"
		s.currentSuper().st.Settings.RouterAlias = "agyo"
		s.currentSuper().st.Settings.RouterModel = "claude-opus-5-5"
		s.currentSuper().st.Settings.RouterEffort = "high"
		s.currentSuper().mu.Unlock()

		const quote = "目前有两个备份方案：方案 A 每天凌晨全量备份到对象存储，恢复简单但成本较高；方案 B 每周全量加每日增量备份，存储成本低 60% 但恢复链路更长，需要额外做每周恢复演练。"
		cases := []struct {
			id       string
			title    string
			question string
		}{
			{"plain", "大白话重讲", "请把这条回复用好懂、直接的大白话重新讲一遍：1. 先用 1–2 句话说清核心结论和对我的直接影响；2. 去掉官腔套话分条讲清；3. 保留关键数字与限制条件，控制在 250 字以内。"},
			{"translate", "翻译", "请直接翻译这段内容（原文以中文为主则译为自然地道的英文），只输出译文正文，不要加开场白。"},
			{"compare", "对比方案", "请基于选中内容中的多个备选方案，整理一份对比方案（只分析，不要修改文件）：1. 用 Markdown 表格横向对比（核心思路、适用场景、实现成本、主要风险）；2. 用 > [!TIP] 给出明确推荐结论。"},
		}

		type probeResult struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			FirstMs    int64  `json:"first_chunk_ms"`
			TotalMs    int64  `json:"total_ms"`
			ChunkCount int    `json:"chunk_count"`
			Reply      string `json:"reply"`
			Model      string `json:"model"`
			Done       bool   `json:"done"`
		}
		var results []probeResult
		for _, tc := range cases {
			bodyBytes, _ := json.Marshal(map[string]any{"quote": quote, "question": tc.question, "stream": true})
			t0 := time.Now()
			var firstMs int64 = -1
			var chunkCount int
			var reply strings.Builder
			var gotDone bool
			var gotErr string
			var modelName string

			rec := &blockingStreamRecorder{
				onWrite: func(chunk string) error {
					for _, line := range strings.Split(chunk, "\n") {
						if strings.HasPrefix(line, "data: ") {
							var ev struct {
								Delta string `json:"delta"`
								Reply string `json:"reply"`
								Model string `json:"model"`
								Error string `json:"error"`
							}
							if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
								if ev.Model != "" {
									modelName = ev.Model
								}
								if ev.Delta != "" {
									if firstMs < 0 {
										firstMs = time.Since(t0).Milliseconds()
									}
									chunkCount++
									reply.WriteString(ev.Delta)
								}
								if ev.Reply != "" {
									gotDone = true
								}
								if ev.Error != "" {
									gotErr = ev.Error
								}
							}
						}
					}
					return nil
				},
			}
			s.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", bytes.NewReader(bodyBytes)))
			totalMs := time.Since(t0).Milliseconds()
			t.Logf("LIVE AGY %s: first_chunk=%dms total=%dms chunks=%d len=%d done=%v err=%q", tc.id, firstMs, totalMs, chunkCount, reply.Len(), gotDone, gotErr)
			if gotErr != "" || !gotDone || chunkCount < 2 || firstMs < 0 || firstMs >= totalMs {
				t.Fatalf("live agy %s failed incremental streaming: first=%dms total=%dms chunks=%d done=%v err=%q", tc.id, firstMs, totalMs, chunkCount, gotDone, gotErr)
			}
			results = append(results, probeResult{
				ID: tc.id, Title: tc.title, FirstMs: firstMs, TotalMs: totalMs,
				ChunkCount: chunkCount, Reply: strings.TrimSpace(reply.String()), Model: modelName, Done: gotDone,
			})
		}
		if outPath := strings.TrimSpace(os.Getenv("DUOMU_LIVE_AGY_OUT")); outPath != "" {
			if raw, merr := json.MarshalIndent(results, "", "  "); merr == nil {
				_ = os.WriteFile(outPath, raw, 0o600)
			}
		}
	})
}

// R4 P1-3: Codex streaming preview must NOT leak developer_instructions or declare
// extraneous tools (request_user_input, get_goal, create_goal, update_goal) to provider.
func TestPromptButtonsR4CodexMinimalIsolatedPreview(t *testing.T) {
	realCodex, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex binary not installed")
	}
	const sentinel = "SENTINEL_USER_DEV_INSTRUCTIONS_DO_NOT_LEAK"
	releaseSecond := make(chan struct{})
	var reqMu sync.Mutex
	var capturedBodies []map[string]any

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		reqMu.Lock()
		capturedBodies = append(capturedBodies, body)
		reqMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"隔离首段\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-releaseSecond:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"隔离尾段\"}\n\n")
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"隔离首段隔离尾段\"}]}]}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer provider.Close()

	codexHome := t.TempDir()
	cfgToml := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "loopback"
developer_instructions = %q

[model_providers.loopback]
name = "loopback"
base_url = %q
wire_api = "responses"
requires_openai_auth = false
`, sentinel, provider.URL+"/v1")
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENAI_API_KEY", "sk-loopback-test")

	prevCodex, hadCodex := binCache.Load("codex")
	binCache.Store("codex", realCodex)
	t.Cleanup(func() {
		if hadCodex {
			binCache.Store("codex", prevCodex)
		} else {
			binCache.Delete("codex")
		}
	})

	nodeSrv, _ := newHandoverTestEnv(t)
	hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
	hubSrv, _ := newHandoverTestEnv(t)
	hubSrv.herdr = hub
	hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
	hubSrv.currentSuper().mu.Lock()
	hubSrv.currentSuper().st.Settings.RouterMachine = machine.ID
	hubSrv.currentSuper().st.Settings.RouterKind = "codex"
	hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
	hubSrv.currentSuper().st.Settings.RouterEffort = "high"
	hubSrv.currentSuper().mu.Unlock()

	firstArrived := make(chan struct{}, 1)
	rec := &blockingStreamRecorder{
		onWrite: func(chunk string) error {
			if strings.Contains(chunk, "隔离首段") {
				select {
				case firstArrived <- struct{}{}:
				default:
				}
			}
			return nil
		},
	}
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"测试原文","question":"大白话","stream":true}`))
		hubSrv.superPromptPreview(rec, req)
	}()

	select {
	case <-firstArrived:
	case <-time.After(15 * time.Second):
		close(releaseSecond)
		<-doneCh
		rec.mu.Lock()
		got := rec.buf.String()
		rec.mu.Unlock()
		t.Fatalf("Codex preview chunk 1 did not stream before release; got: %s", got)
	}
	close(releaseSecond)
	<-doneCh
	rec.mu.Lock()
	finalSSE := rec.buf.String()
	rec.mu.Unlock()
	if !strings.Contains(finalSSE, "隔离尾段") || !strings.Contains(finalSSE, "event: done") {
		t.Fatalf("Codex preview final SSE missing completion: %s", finalSSE)
	}

	reqMu.Lock()
	defer reqMu.Unlock()
	if len(capturedBodies) == 0 {
		t.Fatal("expected provider to receive outbound request")
	}
	rawJSON, _ := json.Marshal(capturedBodies[0])
	if strings.Contains(string(rawJSON), sentinel) {
		t.Fatalf("P1-3 FAIL: outbound provider request leaked user developer_instructions sentinel:\n%s", string(rawJSON))
	}
	if tools, ok := capturedBodies[0]["tools"].([]any); ok && len(tools) > 0 {
		t.Fatalf("P1-3 FAIL: outbound provider request declared extraneous tools: %v", tools)
	}
}

func TestPromptButtonsR6CodexAuthIsolationAndNoProxy(t *testing.T) {
	t.Run("no_auth_provider_zero_global_key_leak", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			extra string
		}{
			{name: "explicit_false", extra: "requires_openai_auth = false\n"},
			{name: "omitted_default", extra: ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				var gotAuth []string
				var gotBodies []map[string]any
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					var body map[string]any
					_ = json.Unmarshal(raw, &body)
					mu.Lock()
					gotAuth = append(gotAuth, r.Header.Get("Authorization"))
					gotBodies = append(gotBodies, body)
					mu.Unlock()
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"无鉴权通过\"}\n\n")
					_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"无鉴权通过\"}]}]}}\n\n")
				}))
				defer provider.Close()

				codexHome := t.TempDir()
				if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-global-file-secret"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				cfgToml := fmt.Sprintf("model = \"gpt-5.4\"\nmodel_provider = \"noauth\"\n\n[model_providers.noauth]\nname = \"noauth\"\nbase_url = %q\nwire_api = \"responses\"\n%s", provider.URL+"/v1", tc.extra)
				if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("CODEX_HOME", codexHome)
				t.Setenv("OPENAI_API_KEY", "sk-global-env-secret")

				nodeSrv, _ := newHandoverTestEnv(t)
				hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
				hubSrv, _ := newHandoverTestEnv(t)
				hubSrv.herdr = hub
				hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
				hubSrv.currentSuper().mu.Lock()
				hubSrv.currentSuper().st.Settings.RouterMachine = machine.ID
				hubSrv.currentSuper().st.Settings.RouterKind = "codex"
				hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
				hubSrv.currentSuper().mu.Unlock()

				rec := httptest.NewRecorder()
				req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`))
				hubSrv.superPromptPreview(rec, req)
				if !strings.Contains(rec.Body.String(), "无鉴权通过") || !strings.Contains(rec.Body.String(), "event: done") {
					t.Fatalf("expected preview success, got SSE:\n%s", rec.Body.String())
				}
				mu.Lock()
				defer mu.Unlock()
				if len(gotAuth) != 1 {
					t.Fatalf("expected 1 provider request, got %d", len(gotAuth))
				}
				if gotAuth[0] != "" {
					t.Fatalf("P0-1 FAIL: leaked Authorization header %q to unauthenticated custom provider", gotAuth[0])
				}
				if tools, ok := gotBodies[0]["tools"].([]any); ok && len(tools) > 0 {
					t.Fatalf("unexpected tools in direct request: %v", tools)
				}
			})
		}
	})

	t.Run("env_key_missing_errors_without_global_fallback", func(t *testing.T) {
		var hits atomic.Int32
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, "should not be called", http.StatusInternalServerError)
		}))
		defer provider.Close()

		codexHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-global-file-secret"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfgToml := fmt.Sprintf("model = \"gpt-5.4\"\nmodel_provider = \"needkey\"\n\n[model_providers.needkey]\nname = \"needkey\"\nbase_url = %q\nwire_api = \"responses\"\nenv_key = \"CUSTOM_MISSING_PROVIDER_KEY\"\n", provider.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("OPENAI_API_KEY", "sk-global-env-secret")
		t.Setenv("CUSTOM_MISSING_PROVIDER_KEY", "")

		hubSrv, _ := newHandoverTestEnv(t)
		hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
		hubSrv.currentSuper().mu.Lock()
		hubSrv.currentSuper().st.Settings.RouterKind = "codex"
		hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		hubSrv.currentSuper().mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`))
		hubSrv.superPromptPreview(rec, req)
		body := rec.Body.String()
		if hits.Load() != 0 {
			t.Fatalf("P0-1 FAIL: provider received %d requests despite missing env_key", hits.Load())
		}
		if !strings.Contains(body, "event: error") || !strings.Contains(body, "CUSTOM_MISSING_PROVIDER_KEY") {
			t.Fatalf("expected SSE error naming missing env_key, got:\n%s", body)
		}
	})

	t.Run("requires_openai_auth_true_uses_api_key_not_oauth_sub", func(t *testing.T) {
		var mu sync.Mutex
		var gotAuth []string
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			mu.Lock()
			gotAuth = append(gotAuth, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n")
		}))
		defer provider.Close()

		codexHome := t.TempDir()
		cfgToml := fmt.Sprintf("model = \"gpt-5.4\"\nmodel_provider = \"authed\"\n\n[model_providers.authed]\nname = \"authed\"\nbase_url = %q\nwire_api = \"responses\"\nrequires_openai_auth = true\n", provider.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-authjson-ok"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("OPENAI_API_KEY", "sk-env-backup")

		s, _ := newHandoverTestEnv(t)
		s.setExt(newExtHost(s, s.currentSuper(), s.home))
		fakeAgentBin(t, "codex", "exit 99")
		s.currentSuper().mu.Lock()
		s.currentSuper().st.Settings.RouterKind = "codex"
		s.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		s.currentSuper().mu.Unlock()

		rec := httptest.NewRecorder()
		s.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		if !strings.Contains(rec.Body.String(), "event: done") {
			t.Fatalf("expected success with requires_openai_auth=true + auth.json key, got:\n%s", rec.Body.String())
		}
		mu.Lock()
		if len(gotAuth) != 1 || gotAuth[0] != "Bearer sk-authjson-ok" {
			t.Fatalf("gotAuth=%v, want [Bearer sk-authjson-ok]", gotAuth)
		}
		mu.Unlock()

		// Now replace auth.json with ChatGPT subscription OAuth token ONLY (no API key): must NOT send subscription token to custom base_url!
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"tokens":{"access_token":"chatgpt-sub-must-not-leak","account_id":"acct_1"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("OPENAI_API_KEY", "")
		rec2 := httptest.NewRecorder()
		s.superPromptPreview(rec2, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		if !strings.Contains(rec2.Body.String(), "event: error") {
			t.Fatalf("expected error when custom provider has only ChatGPT OAuth token, got:\n%s", rec2.Body.String())
		}
		mu.Lock()
		if len(gotAuth) != 1 {
			t.Fatalf("custom provider must NOT receive ChatGPT OAuth token, gotAuth=%v", gotAuth)
		}
		mu.Unlock()
	})

	t.Run("custom_provider_without_model_never_leaks_cli_context", func(t *testing.T) {
		var mu sync.Mutex
		var leaked []string
		var hits atomic.Int32
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			raw, _ := io.ReadAll(r.Body)
			text := string(raw)
			mu.Lock()
			if strings.Contains(text, "skills_instructions") || strings.Contains(text, "environment_context") || strings.Contains(text, "request_user_input") {
				leaked = append(leaked, text)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n")
		}))
		defer provider.Close()

		codexHome := t.TempDir()
		cfgToml := fmt.Sprintf("model_provider = \"nomodel\"\n\n[model_providers.nomodel]\nname = \"nomodel\"\nbase_url = %q\nwire_api = \"responses\"\nrequires_openai_auth = false\n", provider.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		nodeSrv, _ := newHandoverTestEnv(t)
		hub, machine := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
		hubSrv, _ := newHandoverTestEnv(t)
		hubSrv.herdr = hub
		hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
		if realCodex, err := exec.LookPath("codex"); err == nil {
			prev, had := binCache.Load("codex")
			binCache.Store("codex", realCodex)
			t.Cleanup(func() {
				if had {
					binCache.Store("codex", prev)
				} else {
					binCache.Delete("codex")
				}
			})
		}
		hubSrv.currentSuper().mu.Lock()
		hubSrv.currentSuper().st.Settings.RouterMachine = machine.ID
		hubSrv.currentSuper().st.Settings.RouterKind = "codex"
		hubSrv.currentSuper().st.Settings.RouterModel = ""
		hubSrv.currentSuper().mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`))
		hubSrv.superPromptPreview(rec, req)
		mu.Lock()
		defer mu.Unlock()
		if len(leaked) > 0 {
			t.Fatalf("P1-1 FAIL: outbound request leaked local context/tools:\n%s", leaked[0])
		}
		if hits.Load() == 0 && !strings.Contains(rec.Body.String(), "event: error") {
			t.Fatalf("expected clean error when model is absent, got:\n%s", rec.Body.String())
		}
	})

	t.Run("direct_respects_no_proxy_and_alias_merge", func(t *testing.T) {
		var proxyHits atomic.Int32
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"via-proxy\"}\n\n")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"via-proxy\"}]}]}}\n\n")
		}))
		defer proxySrv.Close()

		codexHome := t.TempDir()
		cfgToml := "model = \"gpt-5.4\"\nmodel_provider = \"excluded\"\n\n[model_providers.excluded]\nname = \"excluded\"\nbase_url = \"http://codex-no-proxy-test.invalid/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = false\n"
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("HTTPS_PROXY", proxySrv.URL)
		t.Setenv("NO_PROXY", ".invalid,codex-no-proxy-test.invalid")

		hubSrv, _ := newHandoverTestEnv(t)
		hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
		fakeAgentBin(t, "codex", "exit 99")
		hubSrv.currentSuper().mu.Lock()
		hubSrv.currentSuper().st.Settings.RouterKind = "codex"
		hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		hubSrv.currentSuper().mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`))
		hubSrv.superPromptPreview(rec, req)
		if proxyHits.Load() != 0 {
			t.Fatalf("P1-2 FAIL: Codex direct preview hit HTTP_PROXY (%d times) despite NO_PROXY excluding .invalid", proxyHits.Load())
		}

		// Unit checks for codexProxySelector: node NO_PROXY + alias HTTPS_PROXY override + alias NO_PROXY merge + CIDR + port.
		t.Setenv("HTTPS_PROXY", "http://node-proxy:8080")
		t.Setenv("HTTP_PROXY", "http://node-proxy:8080")
		t.Setenv("NO_PROXY", ".corp.internal,10.0.0.0/8,exact.example:8443")
		fn, _ := codexProxySelector(map[string]string{
			"HTTPS_PROXY": "http://alias-proxy:9090",
			"NO_PROXY":    ".alias.local",
		})
		for _, tc := range []struct {
			rawURL    string
			wantProxy string
		}{
			{"https://api.corp.internal/v1/responses", ""},
			{"https://svc.alias.local/v1/responses", ""},
			{"http://10.20.30.40/v1/responses", ""},
			{"https://exact.example:8443/v1/responses", ""},
			{"https://exact.example:443/v1/responses", "http://alias-proxy:9090"},
			{"https://api.openai.com/v1/responses", "http://alias-proxy:9090"},
			{"http://api.openai.com/v1/responses", "http://node-proxy:8080"},
			{"http://127.0.0.1:18080/v1/responses", ""},
		} {
			u, err := fn(httptest.NewRequest("POST", tc.rawURL, nil))
			if err != nil {
				t.Fatalf("proxy(%s): %v", tc.rawURL, err)
			}
			got := ""
			if u != nil {
				got = u.String()
			}
			if got != tc.wantProxy {
				t.Fatalf("proxy(%s) = %q, want %q", tc.rawURL, got, tc.wantProxy)
			}
		}
	})
}

func TestPromptButtonsR7SecurityProfileAndWildcardNoProxy(t *testing.T) {
	t.Run("p0_401_echoed_env_http_header_never_leaks_to_sse_or_hub_log", func(t *testing.T) {
		const secretToken = "tok-r7-env-header-secret-998877"
		const querySecret = "qsec-r7-query-secret-445566"
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := r.Header.Get("X-Custom-Auth")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":"invalid credentials for %s and query %s"}`, got, r.URL.Query().Get("api_key"))
		}))
		defer provider.Close()

		codexHome := t.TempDir()
		cfgToml := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "hdrp"

[model_providers.hdrp]
name = "hdrp"
base_url = %q
wire_api = "responses"
requires_openai_auth = false

[model_providers.hdrp.env_http_headers]
X-Custom-Auth = "R7_CUSTOM_AUTH_ENV"

[model_providers.hdrp.query_params]
api_key = %q
`, provider.URL+"/v1", querySecret)
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("R7_CUSTOM_AUTH_ENV", secretToken)

		var logBuf bytes.Buffer
		prevOut := log.Writer()
		log.SetOutput(&logBuf)
		t.Cleanup(func() { log.SetOutput(prevOut) })

		hubSrv, _ := newHandoverTestEnv(t)
		hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
		fakeAgentBin(t, "codex", "exit 99")
		hubSrv.currentSuper().mu.Lock()
		hubSrv.currentSuper().st.Settings.RouterKind = "codex"
		hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		hubSrv.currentSuper().mu.Unlock()

		rec := httptest.NewRecorder()
		hubSrv.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		sse := rec.Body.String()
		logs := logBuf.String()

		if !strings.Contains(sse, "event: error") {
			t.Fatalf("expected SSE error event on 401, got:\n%s", sse)
		}
		if strings.Contains(sse, secretToken) || strings.Contains(sse, querySecret) {
			t.Fatalf("P0 FAIL: SSE error leaked custom auth credential:\n%s", sse)
		}
		if strings.Contains(logs, secretToken) || strings.Contains(logs, querySecret) {
			t.Fatalf("P0 FAIL: Hub log leaked custom auth credential:\n%s", logs)
		}
		if strings.Contains(sse, "invalid credentials") {
			t.Fatalf("P0 FAIL: 401 error echoed raw upstream body to browser:\n%s", sse)
		}

		// Also verify non-401 (HTTP 500) echoing env_http_headers value is scrubbed from SSE and Hub log.
		provider500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprintf(w, `upstream failed with header=%s`, r.Header.Get("X-Custom-Auth"))
		}))
		defer provider500.Close()
		cfg500 := strings.ReplaceAll(cfgToml, provider.URL, provider500.URL)
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg500), 0o600); err != nil {
			t.Fatal(err)
		}
		logBuf.Reset()
		rec500 := httptest.NewRecorder()
		hubSrv.superPromptPreview(rec500, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		if strings.Contains(rec500.Body.String(), secretToken) || strings.Contains(logBuf.String(), secretToken) {
			t.Fatalf("P0 FAIL: HTTP 500 leaked env_http_headers secret; sse=%s log=%s", rec500.Body.String(), logBuf.String())
		}
	})

	t.Run("p1_1_alias_profile_routes_to_profile_provider", func(t *testing.T) {
		var defaultHits, profileHits atomic.Int32
		mkSrv := func(hits *atomic.Int32, reply string) *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				hits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", reply)
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", reply)
			}))
		}
		defaultSrv := mkSrv(&defaultHits, "from-default")
		defer defaultSrv.Close()
		profileSrv := mkSrv(&profileHits, "from-fast-profile")
		defer profileSrv.Close()

		codexHome := t.TempDir()
		cfgToml := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "defp"

[model_providers.defp]
name = "defp"
base_url = %q
wire_api = "responses"
requires_openai_auth = false

[model_providers.fastp]
name = "fastp"
base_url = %q
wire_api = "responses"
requires_openai_auth = false

[profiles.fast]
model_provider = "fastp"
model = "gpt-5.4"
`, defaultSrv.URL+"/v1", profileSrv.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		hubSrv, _ := newHandoverTestEnv(t)
		hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
		fakeAgentBin(t, "codex", "exit 99")
		hubSrv.aliases.put("", aliasReport{Aliases: []LauncherAlias{
			{Name: "cx-fast", Kind: "codex", raw: []string{"--profile", "fast"}},
		}}, nil)
		hubSrv.currentSuper().mu.Lock()
		hubSrv.currentSuper().st.Settings.RouterKind = "codex"
		hubSrv.currentSuper().st.Settings.RouterAlias = "cx-fast"
		hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
		hubSrv.currentSuper().mu.Unlock()

		rec := httptest.NewRecorder()
		hubSrv.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
		sse := rec.Body.String()
		if !strings.Contains(sse, "from-fast-profile") || !strings.Contains(sse, "event: done") {
			t.Fatalf("expected profile provider reply, got:\n%s", sse)
		}
		if defaultHits.Load() != 0 || profileHits.Load() != 1 {
			t.Fatalf("P1-1 FAIL: expected defaultHits=0 profileHits=1, got defaultHits=%d profileHits=%d", defaultHits.Load(), profileHits.Load())
		}
	})

	t.Run("p1_2_no_proxy_wildcard_subdomain_root_and_port", func(t *testing.T) {
		t.Setenv("HTTP_PROXY", "http://node-proxy:8080")
		t.Setenv("HTTPS_PROXY", "http://node-proxy:8080")
		t.Setenv("NO_PROXY", "*.fixture.invalid,*.portonly.invalid:8443,.dotonly.invalid,bare.invalid")
		fn, _ := codexProxySelector(map[string]string{
			"NO_PROXY": "*.aliaswild.invalid",
		})
		for _, tc := range []struct {
			rawURL    string
			wantProxy string
		}{
			// Wildcard *.fixture.invalid matches subdomains, NOT apex root domain, NOT partial suffix
			{"https://sub.fixture.invalid/v1/responses", ""},
			{"https://a.b.fixture.invalid/v1/responses", ""},
			{"https://fixture.invalid/v1/responses", "http://node-proxy:8080"},
			{"https://notfixture.invalid/v1/responses", "http://node-proxy:8080"},
			// Port-restricted wildcard *.portonly.invalid:8443
			{"https://sub.portonly.invalid:8443/v1/responses", ""},
			{"https://sub.portonly.invalid:443/v1/responses", "http://node-proxy:8080"},
			{"https://portonly.invalid:8443/v1/responses", "http://node-proxy:8080"},
			// Leading-dot .dotonly.invalid matches subdomains only (matches Go stdlib httpproxy)
			{"https://sub.dotonly.invalid/v1/responses", ""},
			{"https://dotonly.invalid/v1/responses", "http://node-proxy:8080"},
			// Bare domain bare.invalid matches both root and subdomains
			{"https://bare.invalid/v1/responses", ""},
			{"https://sub.bare.invalid/v1/responses", ""},
			// Alias-merged wildcard *.aliaswild.invalid
			{"https://api.aliaswild.invalid/v1/responses", ""},
			{"https://aliaswild.invalid/v1/responses", "http://node-proxy:8080"},
		} {
			u, err := fn(httptest.NewRequest("POST", tc.rawURL, nil))
			if err != nil {
				t.Fatalf("proxy(%s): %v", tc.rawURL, err)
			}
			got := ""
			if u != nil {
				got = u.String()
			}
			if got != tc.wantProxy {
				t.Fatalf("P1-2 FAIL: proxy(%s) = %q, want %q", tc.rawURL, got, tc.wantProxy)
			}
		}
	})
}

func TestPromptButtonsR8TruncationRedactionAndInvalidProfile(t *testing.T) {
	t.Run("p0_truncation_sse_never_leaks_auth_header_to_sse_or_hub_log", func(t *testing.T) {
		const secretToken = "r8-synth-trunc-header-9f8e7d6c5b"
		t.Setenv("PB_R8_CUSTOM_HDR", "Bearer "+secretToken)

		cases := []struct {
			name    string
			wireAPI string
			writeEv func(w http.ResponseWriter, gotHdr string)
		}{
			{
				name:    "responses_incomplete_reason",
				wireAPI: "responses",
				writeEv: func(w http.ResponseWriter, gotHdr string) {
					_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"半截输出\"}\n\n")
					_, _ = fmt.Fprintf(w, "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"rejected_header_%s\"}}}\n\n", gotHdr)
				},
			},
			{
				name:    "responses_completed_non_completed_status",
				wireAPI: "responses",
				writeEv: func(w http.ResponseWriter, gotHdr string) {
					_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"半截输出\"}\n\n")
					_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"aborted_%s\"}}\n\n", gotHdr)
				},
			},
			{
				name:    "chat_finish_reason",
				wireAPI: "chat",
				writeEv: func(w http.ResponseWriter, gotHdr string) {
					_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"半截输出\"},\"finish_reason\":null}]}\n\n")
					_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"policy_%s\"}]}\n\n", gotHdr)
					_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.ReadAll(r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					tc.writeEv(w, r.Header.Get("X-Custom-Auth"))
				}))
				defer provider.Close()

				codexHome := t.TempDir()
				cfgToml := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "r8trunc"

[model_providers.r8trunc]
name = "r8trunc"
base_url = %q
wire_api = %q
requires_openai_auth = false

[model_providers.r8trunc.env_http_headers]
X-Custom-Auth = "PB_R8_CUSTOM_HDR"
`, provider.URL+"/v1", tc.wireAPI)
				if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("CODEX_HOME", codexHome)

				hubSrv, _ := newHandoverTestEnv(t)
				hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
				fakeAgentBin(t, "codex", "exit 99")
				hubSrv.currentSuper().mu.Lock()
				hubSrv.currentSuper().st.Settings.RouterKind = "codex"
				hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
				hubSrv.currentSuper().mu.Unlock()

				var logBuf bytes.Buffer
				origOut := log.Writer()
				log.SetOutput(&logBuf)
				defer log.SetOutput(origOut)

				rec := httptest.NewRecorder()
				hubSrv.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
				sse := rec.Body.String()
				logged := logBuf.String()
				if strings.Contains(sse, "event: done") {
					t.Fatalf("expected truncated error without done, got:\n%s", sse)
				}
				if !strings.Contains(sse, `"code":"truncated"`) || !strings.Contains(sse, `"truncated":true`) {
					t.Fatalf("expected truncated classification preserved, got:\n%s", sse)
				}
				if strings.Contains(sse, secretToken) {
					t.Fatalf("P0 FAIL: truncation SSE leaked auth header value:\n%s", sse)
				}
				if strings.Contains(logged, secretToken) {
					t.Fatalf("P0 FAIL: truncation Hub log leaked auth header value:\n%s", logged)
				}
			})
		}
	})

	t.Run("p1_invalid_alias_profile_blocks_request_with_zero_upstream_hits", func(t *testing.T) {
		var defaultHits, profileHits atomic.Int32
		mkSrv := func(hits *atomic.Int32, reply string) *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				hits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", reply)
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n")
			}))
		}
		defaultSrv := mkSrv(&defaultHits, "from-default")
		defer defaultSrv.Close()
		profileSrv := mkSrv(&profileHits, "from-profile")
		defer profileSrv.Close()

		codexHome := t.TempDir()
		cfgToml := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "defp"

[model_providers.defp]
name = "defp"
base_url = %q
wire_api = "responses"
requires_openai_auth = false

[model_providers.fastp]
name = "fastp"
base_url = %q
wire_api = "responses"
requires_openai_auth = false

[profiles.fast]
model_provider = "fastp"
model = "gpt-5.4"
`, defaultSrv.URL+"/v1", profileSrv.URL+"/v1")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		invalidArgs := []struct {
			name string
			raw  []string
		}{
			{name: "long_flag_dot", raw: []string{"--profile", "preview.v2"}},
			{name: "long_inline_dot", raw: []string{"--profile=preview.v2"}},
			{name: "short_flag_dot", raw: []string{"-p", "preview.v2"}},
			{name: "short_attached_dot", raw: []string{"-ppreview.v2"}},
			{name: "inline_empty", raw: []string{"--profile="}},
			{name: "dangling_flag", raw: []string{"--profile"}},
			{name: "nonexistent_profile", raw: []string{"--profile", "missing_profile"}},
		}

		for _, tc := range invalidArgs {
			t.Run(tc.name, func(t *testing.T) {
				defaultHits.Store(0)
				profileHits.Store(0)

				hubSrv, _ := newHandoverTestEnv(t)
				hubSrv.setExt(newExtHost(hubSrv, hubSrv.currentSuper(), hubSrv.home))
				fakeAgentBin(t, "codex", "exit 99")
				hubSrv.aliases.put("", aliasReport{Aliases: []LauncherAlias{
					{Name: "cx-bad", Kind: "codex", raw: tc.raw},
				}}, nil)
				hubSrv.currentSuper().mu.Lock()
				hubSrv.currentSuper().st.Settings.RouterKind = "codex"
				hubSrv.currentSuper().st.Settings.RouterAlias = "cx-bad"
				hubSrv.currentSuper().st.Settings.RouterModel = "gpt-5.4"
				hubSrv.currentSuper().mu.Unlock()

				rec := httptest.NewRecorder()
				hubSrv.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
				sse := rec.Body.String()
				if strings.Contains(sse, "event: done") || !strings.Contains(sse, "event: error") {
					t.Fatalf("P1 FAIL (%s): expected error event without done, got:\n%s", tc.name, sse)
				}
				if defaultHits.Load() != 0 || profileHits.Load() != 0 {
					t.Fatalf("P1 FAIL (%s): invalid profile must send zero requests, got defaultHits=%d profileHits=%d", tc.name, defaultHits.Load(), profileHits.Load())
				}
			})
		}
	})
}

func TestPromptButtonsR6AgyIsolatedHomeNoRace(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	srcAppDir := filepath.Join(s.home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(srcAppDir, "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcAppDir, "antigravity-oauth-token"), []byte("tok-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcAppDir, "antigravity-oauth-token-unified"), []byte("tok-unified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcAppDir, "conversations", "existing.db"), []byte("do-not-share"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Verify macOS Keychain symlink helper links Library/Keychains & Library/Preferences.
	if err := os.MkdirAll(filepath.Join(s.home, "Library", "Keychains"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.home, "Library", "Preferences"), 0o700); err != nil {
		t.Fatal(err)
	}
	macIso := t.TempDir()
	linkMacKeychainDirs(s.home, macIso)
	for _, sub := range []string{"Keychains", "Preferences"} {
		dest, err := os.Readlink(filepath.Join(macIso, "Library", sub))
		if err != nil || dest != filepath.Join(s.home, "Library", sub) {
			t.Fatalf("linkMacKeychainDirs(%s): dest=%q err=%v", sub, dest, err)
		}
	}

	outDir := t.TempDir()
	fakeAgentBin(t, "agy", fmt.Sprintf(`
[ "$1" = "models" ] && exit 0
f=%q/run-$$-$(date +%%s%%N).json
tok=""
[ -f "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" ] && tok=$(cat "$HOME/.gemini/antigravity-cli/antigravity-oauth-token")
utok=""
[ -f "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified" ] && utok=$(cat "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified")
conv=0
[ -f "$HOME/.gemini/antigravity-cli/conversations/existing.db" ] && conv=1
printf '{"home":"%%s","token":"%%s","utoken":"%%s","conv":%%d}\n' "$HOME" "$tok" "$utok" "$conv" > "$f"
cat >/dev/null
printf '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"隔离成功"}}\n'
printf '{"event":"result","result":{"status":"SUCCESS","response":"隔离成功"}}\n'
`, outDir))

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reply, err := s.runAsideStream(t.Context(), asideRun{Kind: "agy", Model: "claude-opus-5-5", Effort: "low", Prompt: "{}", Preview: true}, nil)
			if err != nil {
				errs <- err
				return
			}
			if reply != "隔离成功" {
				errs <- fmt.Errorf("unexpected reply %q", reply)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent agy runAsideStream failed: %v", err)
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != workers {
		t.Fatalf("expected %d recorded runs, got %d", workers, len(entries))
	}
	seenHomes := map[string]bool{}
	realHome := os.Getenv("HOME")
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(outDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			Home   string `json:"home"`
			Token  string `json:"token"`
			UToken string `json:"utoken"`
			Conv   int    `json:"conv"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		seenHomes[rec.Home] = true
		if rec.Home == "" || rec.Home == s.home || rec.Home == realHome {
			t.Fatalf("agy shared real HOME %q instead of isolated per-call HOME", rec.Home)
		}
		if rec.Token != "tok-secret" || rec.UToken != "tok-unified" {
			t.Fatalf("isolated agy HOME %q missing copied OAuth tokens (got %q / %q)", rec.Home, rec.Token, rec.UToken)
		}
		if rec.Conv != 0 {
			t.Fatalf("isolated agy HOME %q leaked shared conversations/existing.db", rec.Home)
		}
	}
	if len(seenHomes) != workers {
		t.Fatalf("expected %d distinct isolated HOME dirs, got %d: %v", workers, len(seenHomes), seenHomes)
	}

	// Defense-in-depth retry test: first attempt returns empty conversation id -> retries once with fresh isolated HOME and succeeds.
	t.Run("retries_once_on_empty_conversation_id_race", func(t *testing.T) {
		counter := filepath.Join(t.TempDir(), "count")
		fakeAgentBin(t, "agy", fmt.Sprintf(`
[ "$1" = "models" ] && exit 0
cat >/dev/null
if [ ! -f %q ]; then
  echo 1 > %q
  printf '{"event":"result","result":{"status":"ERROR","error":"failed to start conversation: backend returned an empty conversation id"}}\n'
  exit 1
fi
printf '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"重试恢复"}}\n'
printf '{"event":"result","result":{"status":"SUCCESS","response":"重试恢复"}}\n'
`, counter, counter))
		reply, err := s.runAsideStream(t.Context(), asideRun{Kind: "agy", Model: "claude-opus-5-5", Effort: "low", Prompt: "{}", Preview: true}, nil)
		if err != nil || reply != "重试恢复" {
			t.Fatalf("retry on empty conversation id failed: reply=%q err=%v", reply, err)
		}
	})

	// Opt-in live concurrency stress test against real agy 1.6.2 (zero leftover print conversations in real ~/.gemini/antigravity-cli/).
	t.Run("live_agy_concurrent_stress", func(t *testing.T) {
		if os.Getenv("DUOMU_LIVE_AGY_CONCURRENCY") != "1" {
			t.Skip("set DUOMU_LIVE_AGY_CONCURRENCY=1 to run live concurrent agy stress test")
		}
		realAgy, err := exec.LookPath("agy")
		if err != nil {
			t.Skip("agy binary not installed")
		}
		realUserHome, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		prevAgy, hadAgy := binCache.Load("agy")
		binCache.Store("agy", realAgy)
		t.Cleanup(func() {
			if hadAgy {
				binCache.Store("agy", prevAgy)
			} else {
				binCache.Delete("agy")
			}
		})
		liveSrv, _ := newHandoverTestEnv(t)
		liveSrv.home = realUserHome
		model := cmp.Or(os.Getenv("DUOMU_LIVE_AGY_MODEL"), "Gemini Carbon (Low)")

		const n = 6
		var wg sync.WaitGroup
		type res struct {
			idx      int
			firstMs  int64
			totalMs  int64
			chunks   int
			replyLen int
			err      error
		}
		results := make([]res, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				start := time.Now()
				var firstMs int64
				chunks := 0
				prompt := fmt.Sprintf(`{"quote":"缓存方案 #%d：先读本地热点缓存，未命中再查数据库。","question":"用一句话大白话概括"}`, idx+1)
				reply, rerr := liveSrv.runAsideStream(t.Context(), asideRun{Kind: "agy", Model: model, Prompt: prompt, Preview: true}, func(delta string) error {
					if delta != "" {
						chunks++
						if firstMs == 0 {
							firstMs = time.Since(start).Milliseconds()
						}
					}
					return nil
				})
				results[idx] = res{idx: idx + 1, firstMs: firstMs, totalMs: time.Since(start).Milliseconds(), chunks: chunks, replyLen: len([]rune(reply)), err: rerr}
			}(i)
		}
		wg.Wait()
		for _, r := range results {
			t.Logf("live concurrent run=%d first=%dms total=%dms chunks=%d runes=%d err=%v", r.idx, r.firstMs, r.totalMs, r.chunks, r.replyLen, r.err)
			if r.err != nil {
				t.Errorf("run %d failed: %v", r.idx, r.err)
			}
			if r.chunks == 0 || r.replyLen == 0 {
				t.Errorf("run %d produced empty output", r.idx)
			}
		}
	})
}

func TestPromptButtonsDefaultsSyncAndUpgradeMigration(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

	// 1. Out-of-the-box defaults: 15 presets, no "reply", synced modes & ranks, simplified "edit".
	defs := defaultPromptButtons()
	if len(defs) != 15 {
		t.Fatalf("defaultPromptButtons len = %d, want 15", len(defs))
	}
	byID := make(map[string]PromptButtonConfig, len(defs))
	for i, d := range defs {
		wantRank := (i + 1) * 10
		if d.Rank != wantRank {
			t.Fatalf("default %q rank = %d, want %d", d.ID, d.Rank, wantRank)
		}
		if d.ID == "reply" {
			t.Fatal("retired preset reply must not exist in defaultPromptButtons")
		}
		byID[d.ID] = d
	}
	if byID["continue"].Mode != "send" {
		t.Fatalf("continue mode = %q, want send", byID["continue"].Mode)
	}
	if byID["summary"].Mode != "send" {
		t.Fatalf("summary mode = %q, want send", byID["summary"].Mode)
	}
	editDef := byID["edit"]
	if editDef.Mode != "draft" || editDef.Prompt != "只改这一段" || len(editDef.Fields) != 0 {
		t.Fatalf("unexpected simplified edit default: %+v", editDef)
	}

	// 2. Existing user upgrade with stale "reply", untouched legacy "edit", synced overrides, and a custom button.
	legacyCfg := PromptButtonsConfig{
		Version:  promptButtonsConfigVersion,
		Revision: 10,
		Items: []PromptButtonConfig{
			{
				ID: "continue", BuiltinID: "continue", Enabled: true, Rank: 10,
				Label: "是的，继续", LabelEn: "Yes, continue", Prompt: "是的，继续",
				Icon: "play", Tone: "analysis", Mode: "send", Mounts: PromptButtonMounts{Dock: "top"}, Builtin: true,
			},
			{
				ID: "summary", BuiltinID: "summary", Enabled: true, Rank: 30,
				Label: byID["summary"].Label, LabelEn: byID["summary"].LabelEn,
				Prompt: byID["summary"].Prompt, PromptSingle: byID["summary"].PromptSingle,
				Icon: "layout-list", Tone: "analysis", Mode: "send", Follow: "brief.ready",
				Mounts: PromptButtonMounts{Dock: "top"}, Builtin: true,
			},
			{
				ID: "edit", BuiltinID: "edit", Enabled: true, Rank: 120,
				Label: "只改这一段", LabelEn: "Edit only this passage",
				Prompt: legacyDefaultEditPrompt,
				Icon:   "pen-line", Tone: "language", Mode: "fill",
				Mounts: PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "file"}},
				Fields: []PromptButtonField{{Name: "修改要求", Type: "text"}}, Builtin: true,
			},
			{
				ID: "reply", BuiltinID: "reply", Enabled: true, Rank: 130,
				Label: "拟回复草稿", LabelEn: "Draft a reply", Prompt: "legacy reply prompt",
				Icon: "message-square-reply", Tone: "language", Mode: "preview",
				Mounts: PromptButtonMounts{Dock: "none", Inbox: "ai"}, Builtin: true,
			},
			{
				ID: "pb_keep_custom", Enabled: true, Rank: 1010,
				Label: "用户自定义", Prompt: "保留用户自定义项", Icon: "zap", Tone: "analysis", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "top"},
			},
		},
	}
	raw, err := json.MarshalIndent(legacyCfg, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy cfg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.home, promptButtonsConfigFilename), raw, 0o600); err != nil {
		t.Fatalf("write legacy cfg: %v", err)
	}
	s.promptButtonsCache = nil

	rec := httptest.NewRecorder()
	s.superPromptButtonsGet(rec, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/prompt-buttons = %d: %s", rec.Code, rec.Body)
	}
	var view PromptButtonsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if len(view.Defaults) != 15 || len(view.Items) != 16 || view.CustomCount != 1 {
		t.Fatalf("unexpected migrated counts: defaults=%d items=%d custom=%d", len(view.Defaults), len(view.Items), view.CustomCount)
	}
	foundCustom := false
	for _, it := range view.Items {
		if it.ID == "reply" || it.BuiltinID == "reply" {
			t.Fatalf("retired builtin reply leaked into merged view: %+v", it)
		}
		if it.ID == "edit" {
			if it.Mode != "draft" || it.Prompt != "只改这一段" || len(it.Fields) != 0 || it.Modified {
				t.Fatalf("legacy untouched edit did not migrate cleanly: %+v", it)
			}
		}
		if (it.ID == "continue" || it.ID == "summary") && (it.Mode != "send" || it.Modified) {
			t.Fatalf("synced preset %q should match new default with modified=false: %+v", it.ID, it)
		}
		if it.ID == "pb_keep_custom" && !it.Builtin && it.Label == "用户自定义" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatal("custom button was lost during upgrade migration")
	}

	// Export must omit retired "reply".
	expRec := httptest.NewRecorder()
	s.superPromptButtonsGet(expRec, httptest.NewRequest("GET", "/api/prompt-buttons?export=1", nil))
	if strings.Contains(expRec.Body.String(), `"builtin_id":"reply"`) {
		t.Fatalf("export should omit retired reply builtin: %s", expRec.Body.String())
	}

	// Subsequent mutation prunes retired "reply" from disk while preserving custom button.
	togRec := httptest.NewRecorder()
	s.superPromptButtonsPost(togRec, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(`{"action":"toggle","id":"plan","enabled":false}`)))
	if togRec.Code != http.StatusOK {
		t.Fatalf("toggle failed: %d %s", togRec.Code, togRec.Body)
	}
	diskBytes, err := os.ReadFile(filepath.Join(s.home, promptButtonsConfigFilename))
	if err != nil {
		t.Fatalf("read saved cfg: %v", err)
	}
	if strings.Contains(string(diskBytes), `"builtin_id": "reply"`) || !strings.Contains(string(diskBytes), `"pb_keep_custom"`) {
		t.Fatalf("disk config should prune reply and keep custom item: %s", string(diskBytes))
	}

	// 3. User-customized "edit" prompt must NOT be overwritten by migration.
	customEditCfg := PromptButtonsConfig{
		Version: promptButtonsConfigVersion,
		Items: []PromptButtonConfig{
			{
				ID: "edit", BuiltinID: "edit", Enabled: true, Rank: 120,
				Label: "只改这一段", Prompt: "把这一段压缩成三行要点", Icon: "pen-line", Tone: "language", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "file"}}, Builtin: true,
			},
		},
	}
	mergedCustomEdit, _, _ := mergePromptButtons(customEditCfg)
	for _, it := range mergedCustomEdit {
		if it.ID == "edit" && (it.Prompt != "把这一段压缩成三行要点" || !it.Modified) {
			t.Fatalf("custom edit prompt should be preserved: %+v", it)
		}
	}

	// 4. Legacy export import skips retired "reply", migrates legacy "edit", and preserves custom buttons,
	// while genuinely unknown builtin IDs still fail with 400.
	importPayload := `{"action":"import","config":{"format":"duomu-prompt-buttons","version":1,"items":[` +
		`{"id":"reply","builtin_id":"reply","enabled":true,"label":"拟回复草稿","prompt":"legacy","icon":"message-square-reply","tone":"language","mode":"preview","mounts":{"dock":"none","inbox":"ai"}},` +
		`{"id":"edit","builtin_id":"edit","enabled":true,"rank":120,"label":"只改这一段","prompt":"请只针对引用的这一段进行修改，要求：{{?修改要求}}。\n注意：\n1. 严格保持其余上下文和风格不变，不要顺手重构未提及的部分；\n2. 修改后简要说明改了哪里以及为什么这样改。","icon":"pen-line","tone":"language","mode":"fill","mounts":{"dock":"none","selection":true,"selection_in":["chat","file"]},"fields":[{"name":"修改要求","type":"text"}]},` +
		`{"id":"pb_imp1","enabled":true,"label":"导入按钮","prompt":"导入测试","icon":"zap","tone":"analysis","mode":"draft","mounts":{"dock":"top"}}` +
		`]}}`
	impRec := httptest.NewRecorder()
	s.superPromptButtonsPost(impRec, httptest.NewRequest("POST", "/api/prompt-buttons", strings.NewReader(importPayload)))
	if impRec.Code != http.StatusOK {
		t.Fatalf("legacy import failed: %d %s", impRec.Code, impRec.Body)
	}
	var impView PromptButtonsView
	_ = json.Unmarshal(impRec.Body.Bytes(), &impView)
	if len(impView.Items) != 16 || impView.CustomCount != 1 {
		t.Fatalf("unexpected import view counts: items=%d custom=%d", len(impView.Items), impView.CustomCount)
	}
	for _, it := range impView.Items {
		if it.ID == "reply" {
			t.Fatalf("imported retired reply should have been skipped: %+v", it)
		}
		if it.ID == "edit" && (it.Mode != "draft" || it.Prompt != "只改这一段" || len(it.Fields) != 0) {
			t.Fatalf("imported legacy edit should have migrated: %+v", it)
		}
	}
}

func TestPromptButtonsLegacyModeRankMigrationAndCollisions(t *testing.T) {
	defs := defaultPromptButtons()
	defByID := make(map[string]PromptButtonConfig, len(defs))
	for _, d := range defs {
		defByID[d.ID] = d
	}

	// Build a full legacy v1 snapshot using pre-sync ranks (5,10,20,...,55,...,110,120,130,140,150)
	// and pre-sync modes (continue=draft, summary=draft, edit=fill+legacy prompt) plus retired reply.
	legacyFull := make([]PromptButtonConfig, 0, len(defs)+1)
	for _, d := range defs {
		it := clonePromptButton(d)
		if spec, ok := legacyBuiltinDefaults[d.ID]; ok {
			it.Rank = spec.rank
			if spec.mode != "" {
				it.Mode = spec.mode
			}
		}
		if d.ID == "edit" {
			it.Prompt = legacyDefaultEditPrompt
			it.Fields = []PromptButtonField{{Name: "修改要求", Type: "text"}}
		}
		legacyFull = append(legacyFull, it)
	}
	legacyFull = append(legacyFull, PromptButtonConfig{
		ID: "reply", BuiltinID: "reply", Enabled: true, Rank: 130,
		Label: "拟回复草稿", Prompt: "legacy reply", Icon: "message-square-reply", Tone: "language", Mode: "preview",
		Mounts: PromptButtonMounts{Dock: "none", Inbox: "ai"}, Builtin: true,
	})

	// 1. Loading full legacy snapshot from disk (defaults_version omitted / 0) migrates continue/summary/edit mode and all ranks to 10..150 cleanly without collisions.
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))
	legacyRaw, err := json.MarshalIndent(PromptButtonsConfig{Version: 1, Items: legacyFull}, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy full snapshot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.home, promptButtonsConfigFilename), legacyRaw, 0o600); err != nil {
		t.Fatalf("write legacy full snapshot: %v", err)
	}
	s.promptButtonsCache = nil
	rec := httptest.NewRecorder()
	s.superPromptButtonsGet(rec, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET view failed: %d %s", rec.Code, rec.Body)
	}
	var view PromptButtonsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if len(view.Items) != 15 {
		t.Fatalf("want 15 items after full legacy migration, got %d", len(view.Items))
	}
	for i, it := range view.Items {
		wantDef := defs[i]
		if it.ID != wantDef.ID || it.Rank != wantDef.Rank || it.Mode != wantDef.Mode || it.Modified {
			t.Fatalf("slot %d mismatch: got id=%q rank=%d mode=%q modified=%v; want id=%q rank=%d mode=%q modified=false",
				i, it.ID, it.Rank, it.Mode, it.Modified, wantDef.ID, wantDef.Rank, wantDef.Mode)
		}
	}

	// 2. Importing full legacy snapshot also migrates mode & ranks and rejects collisions.
	impBody, err := json.Marshal(map[string]any{
		"action": "import",
		"config": map[string]any{
			"format":  promptButtonsExportFormat,
			"version": promptButtonsConfigVersion,
			"items":   legacyFull,
		},
	})
	if err != nil {
		t.Fatalf("marshal import: %v", err)
	}
	impRec := httptest.NewRecorder()
	s.superPromptButtonsPost(impRec, httptest.NewRequest("POST", "/api/prompt-buttons", bytes.NewReader(impBody)))
	if impRec.Code != http.StatusOK {
		t.Fatalf("legacy full import failed: %d %s", impRec.Code, impRec.Body)
	}
	var impView PromptButtonsView
	_ = json.Unmarshal(impRec.Body.Bytes(), &impView)
	for i, it := range impView.Items {
		if it.ID != defs[i].ID || it.Rank != defs[i].Rank || it.Mode != defs[i].Mode || it.Modified {
			t.Fatalf("imported slot %d mismatch: got id=%q rank=%d mode=%q modified=%v; want id=%q rank=%d mode=%q",
				i, it.ID, it.Rank, it.Mode, it.Modified, defs[i].ID, defs[i].Rank, defs[i].Mode)
		}
	}

	// 3. Partial legacy snapshot: user toggled continue off (legacy rank 5, draft) and edited diff (legacy rank 30) & summary prompt (legacy rank 20, draft).
	// Ranks migrate to 10/30/40 (zero collision with un-overridden plan=20 / summary=30), untouched continue mode migrates to send while keeping enabled=false,
	// and user-edited summary keeps custom prompt & draft mode.
	contOff := clonePromptButton(defByID["continue"])
	contOff.Enabled = false
	contOff.Rank = 5
	contOff.Mode = "draft"

	sumEdited := clonePromptButton(defByID["summary"])
	sumEdited.Rank = 20
	sumEdited.Mode = "draft"
	sumEdited.Prompt = "用户自定义总结提示词"

	diffEdited := clonePromptButton(defByID["diff"])
	diffEdited.Rank = 30
	diffEdited.Prompt = "用户自定义 diff 审查"

	mergedPartial, _, _ := mergePromptButtons(PromptButtonsConfig{
		Version: 1,
		Items:   []PromptButtonConfig{contOff, sumEdited, diffEdited},
	})
	for i, it := range mergedPartial {
		if it.ID != defs[i].ID || it.Rank != defs[i].Rank {
			t.Fatalf("partial legacy order/rank collision at %d: got id=%q rank=%d, want id=%q rank=%d", i, it.ID, it.Rank, defs[i].ID, defs[i].Rank)
		}
	}
	if mergedPartial[0].Enabled || mergedPartial[0].Mode != "send" {
		t.Fatalf("continue should migrate to send while keeping enabled=false: %+v", mergedPartial[0])
	}
	if mergedPartial[2].Prompt != "用户自定义总结提示词" || mergedPartial[2].Mode != "draft" || !mergedPartial[2].Modified {
		t.Fatalf("user-edited summary should preserve custom prompt and draft mode: %+v", mergedPartial[2])
	}
	if mergedPartial[3].Prompt != "用户自定义 diff 审查" || !mergedPartial[3].Modified {
		t.Fatalf("user-edited diff should preserve custom prompt: %+v", mergedPartial[3])
	}

	// 4. Explicit user reorder (plan before continue) must be strictly preserved.
	reordered := make([]PromptButtonConfig, 0, len(defs))
	order := append([]PromptButtonConfig{defByID["plan"], defByID["continue"]}, defs[2:]...)
	for i, d := range order {
		it := clonePromptButton(d)
		it.Rank = (i + 1) * 10
		reordered = append(reordered, it)
	}
	mergedReordered, _, _ := mergePromptButtons(PromptButtonsConfig{Version: 1, Items: reordered})
	if mergedReordered[0].ID != "plan" || mergedReordered[0].Rank != 10 || mergedReordered[1].ID != "continue" || mergedReordered[1].Rank != 20 {
		t.Fatalf("explicit user reorder was clobbered: [0]=%s(%d) [1]=%s(%d)", mergedReordered[0].ID, mergedReordered[0].Rank, mergedReordered[1].ID, mergedReordered[1].Rank)
	}

	// 5. New-version user deliberately switching continue or summary back to draft (at new rank 10 / 30) must NOT be reverted to send.
	contDraft := clonePromptButton(defByID["continue"])
	contDraft.Mode = "draft"
	sumDraft := clonePromptButton(defByID["summary"])
	sumDraft.Mode = "draft"
	mergedIntentional, _, _ := mergePromptButtons(PromptButtonsConfig{
		Version:         promptButtonsConfigVersion,
		DefaultsVersion: promptButtonsDefaultsVersion,
		Items:           []PromptButtonConfig{contDraft, sumDraft},
	})
	if mergedIntentional[0].Mode != "draft" || !mergedIntentional[0].Modified {
		t.Fatalf("intentional continue draft mode should be preserved: %+v", mergedIntentional[0])
	}
	if mergedIntentional[2].Mode != "draft" || !mergedIntentional[2].Modified {
		t.Fatalf("intentional summary draft mode should be preserved: %+v", mergedIntentional[2])
	}
}

func TestPromptButtonsReorderAndExplicitDraftPreserved(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))

	defs := defaultPromptButtons()
	postJSON := func(body any) PromptButtonsView {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rec := httptest.NewRecorder()
		s.superPromptButtonsPost(rec, httptest.NewRequest("POST", "/api/prompt-buttons", bytes.NewReader(raw)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/prompt-buttons = %d: %s", rec.Code, rec.Body.String())
		}
		var v PromptButtonsView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decode view: %v", err)
		}
		return v
	}
	getView := func() PromptButtonsView {
		t.Helper()
		rec := httptest.NewRecorder()
		s.superPromptButtonsGet(rec, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/prompt-buttons = %d: %s", rec.Code, rec.Body.String())
		}
		var v PromptButtonsView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decode view: %v", err)
		}
		return v
	}
	assertUniqueOrdered := func(label string, items []PromptButtonConfig, wantOrder []string) {
		t.Helper()
		if len(items) != len(wantOrder) {
			t.Fatalf("%s: len=%d, want %d", label, len(items), len(wantOrder))
		}
		seenRank := map[int]string{}
		for i, it := range items {
			if it.ID != wantOrder[i] {
				t.Fatalf("%s: slot %d got id=%q (rank=%d), want id=%q", label, i, it.ID, it.Rank, wantOrder[i])
			}
			if prev, dup := seenRank[it.Rank]; dup {
				t.Fatalf("%s: rank collision at rank=%d between %q and %q", label, it.Rank, prev, it.ID)
			}
			seenRank[it.Rank] = it.ID
			if i > 0 && it.Rank <= items[i-1].Rank {
				t.Fatalf("%s: ranks not strictly increasing: [%d]=%s(%d) >= [%d]=%s(%d)", label, i-1, items[i-1].ID, items[i-1].Rank, i, it.ID, it.Rank)
			}
		}
	}

	// Case A: On default config, move Summary to 2nd position (after Continue, before Plan).
	// Plan (30) and Summary (20) must have strictly unique ranks with zero collision across save, disk reload, export, and import.
	wantOrder := make([]string, 0, len(defs))
	wantOrder = append(wantOrder, "continue", "summary", "plan")
	for _, d := range defs[3:] {
		wantOrder = append(wantOrder, d.ID)
	}
	vReorder := postJSON(map[string]any{"action": "reorder", "ids": wantOrder})
	assertUniqueOrdered("post-reorder", vReorder.Items, wantOrder)
	if vReorder.Items[1].ID != "summary" || vReorder.Items[1].Rank != 20 || vReorder.Items[2].ID != "plan" || vReorder.Items[2].Rank != 30 {
		t.Fatalf("unexpected summary/plan ranks after reorder: [1]=%s(%d) [2]=%s(%d)",
			vReorder.Items[1].ID, vReorder.Items[1].Rank, vReorder.Items[2].ID, vReorder.Items[2].Rank)
	}

	// Disk reload must preserve exact order and ranks.
	s.promptButtonsCache = nil
	vReloadA := getView()
	assertUniqueOrdered("reload-after-reorder", vReloadA.Items, wantOrder)

	// Case B: With Summary at rank=20, explicitly save Summary with mode="draft".
	// Must persist and return mode="draft" across save, reload, export, and import (never silently reverted to "send").
	sumItem := vReloadA.Items[1]
	sumItem.Mode = "draft"
	vSaveDraft := postJSON(map[string]any{"action": "save", "item": sumItem})
	assertUniqueOrdered("post-save-draft", vSaveDraft.Items, wantOrder)
	if vSaveDraft.Items[1].ID != "summary" || vSaveDraft.Items[1].Rank != 20 || vSaveDraft.Items[1].Mode != "draft" {
		t.Fatalf("explicit summary draft was clobbered on save: %+v", vSaveDraft.Items[1])
	}

	// Disk reload after explicit draft save.
	s.promptButtonsCache = nil
	vReloadB := getView()
	assertUniqueOrdered("reload-after-save-draft", vReloadB.Items, wantOrder)
	if vReloadB.Items[1].ID != "summary" || vReloadB.Items[1].Rank != 20 || vReloadB.Items[1].Mode != "draft" {
		t.Fatalf("explicit summary draft was clobbered on disk reload: %+v", vReloadB.Items[1])
	}

	// Export -> Import round-trip on a fresh server must preserve summary(rank=20, mode=draft) and plan(rank=30).
	expRec := httptest.NewRecorder()
	s.superPromptButtonsGet(expRec, httptest.NewRequest("GET", "/api/prompt-buttons?export=1", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET export = %d: %s", expRec.Code, expRec.Body.String())
	}
	var exported map[string]any
	if err := json.Unmarshal(expRec.Body.Bytes(), &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	s2, _ := newHandoverTestEnv(t)
	s2.setExt(newExtHost(s2, s2.currentSuper(), s2.home))
	impRaw, _ := json.Marshal(map[string]any{"action": "import", "config": exported})
	impRec := httptest.NewRecorder()
	s2.superPromptButtonsPost(impRec, httptest.NewRequest("POST", "/api/prompt-buttons", bytes.NewReader(impRaw)))
	if impRec.Code != http.StatusOK {
		t.Fatalf("POST import = %d: %s", impRec.Code, impRec.Body.String())
	}
	var vImport PromptButtonsView
	if err := json.Unmarshal(impRec.Body.Bytes(), &vImport); err != nil {
		t.Fatalf("decode import view: %v", err)
	}
	assertUniqueOrdered("import-roundtrip", vImport.Items, wantOrder)
	if vImport.Items[1].ID != "summary" || vImport.Items[1].Rank != 20 || vImport.Items[1].Mode != "draft" {
		t.Fatalf("explicit summary draft was clobbered on export/import roundtrip: %+v", vImport.Items[1])
	}

	// Disk reload on imported server.
	s2.promptButtonsCache = nil
	rec2 := httptest.NewRecorder()
	s2.superPromptButtonsGet(rec2, httptest.NewRequest("GET", "/api/prompt-buttons", nil))
	var vImportReload PromptButtonsView
	_ = json.Unmarshal(rec2.Body.Bytes(), &vImportReload)
	assertUniqueOrdered("import-reload", vImportReload.Items, wantOrder)
	if vImportReload.Items[1].ID != "summary" || vImportReload.Items[1].Rank != 20 || vImportReload.Items[1].Mode != "draft" {
		t.Fatalf("explicit summary draft was clobbered on imported server reload: %+v", vImportReload.Items[1])
	}

	// Case C: Full reorder placing summary at rank=20 (plan=10, summary=20, continue=30, ...),
	// then explicitly saving both summary and continue as mode="draft" (and omitting rank on save).
	fullOrder := make([]string, 0, len(defs))
	fullOrder = append(fullOrder, "plan", "summary", "continue")
	for _, d := range defs[3:] {
		fullOrder = append(fullOrder, d.ID)
	}
	vFull := postJSON(map[string]any{"action": "reorder", "ids": fullOrder})
	assertUniqueOrdered("full-reorder", vFull.Items, fullOrder)
	sumFull := vFull.Items[1]
	sumFull.Mode = "draft"
	sumFull.Rank = 0 // omitted rank must preserve reordered rank=20, not revert to default 30
	vFull = postJSON(map[string]any{"action": "save", "item": sumFull})
	assertUniqueOrdered("full-save-summary-draft", vFull.Items, fullOrder)
	if vFull.Items[1].Mode != "draft" || vFull.Items[1].Rank != 20 {
		t.Fatalf("full-reorder summary draft/rank lost: %+v", vFull.Items[1])
	}
	contFull := vFull.Items[2]
	contFull.Mode = "draft"
	vFull = postJSON(map[string]any{"action": "save", "item": contFull})
	assertUniqueOrdered("full-save-continue-draft", vFull.Items, fullOrder)
	if vFull.Items[2].Mode != "draft" || vFull.Items[2].Rank != 30 {
		t.Fatalf("full-reorder continue draft/rank lost: %+v", vFull.Items[2])
	}
	diskRaw, err := os.ReadFile(filepath.Join(s.home, promptButtonsConfigFilename))
	if err != nil {
		t.Fatalf("read disk prompt-buttons.json: %v", err)
	}
	if !strings.Contains(string(diskRaw), `"defaults_version": 4`) {
		t.Fatalf("expected defaults_version: 4 on disk, got: %s", string(diskRaw))
	}
}
