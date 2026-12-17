package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// newKBTestEnv builds a Super with a real KB engine against a temp home, plus
// an authenticated master call helper wired through the production routes.
func newKBTestEnv(t *testing.T) (*Super, func(method, path string, body any) *httptest.ResponseRecorder) {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{token: "test-tok", home: dir, web: fstest.MapFS{}}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}}
	srv.sup = sp
	engine, err := newKBEngine(sp)
	if err != nil {
		t.Fatal(err)
	}
	sp.kb = engine
	t.Cleanup(engine.stop)
	mux := http.NewServeMux()
	srv.extRoutes(mux)
	srv.kbRoutes(mux)
	srv.superRoutes(mux)

	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("Authorization", "Bearer test-tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	return sp, call
}

func TestKBDefaultsAreOffAndInert(t *testing.T) {
	sp, call := newKBTestEnv(t)

	got := call("GET", "/api/super", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("super snapshot: %d %s", got.Code, got.Body)
	}
	var view superView
	if err := json.Unmarshal(got.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.KB {
		t.Fatal("knowledge-base must default to off in the snapshot")
	}
	if created, err := kbTablesCreated(sp.db); err != nil || created {
		t.Fatalf("closed install must not create KB tables, got created=%v err=%v", created, err)
	}
	if sp.kb.store.exists("manifest.json") {
		t.Fatal("closed install must not create the kb/ file tree")
	}
	// Resource endpoints are refused while off.
	if res := call("GET", "/api/kb/overview", nil); res.Code != http.StatusConflict {
		t.Fatalf("overview while off = %d, want 409", res.Code)
	}
}

func TestKBSettingsVersionConflict(t *testing.T) {
	_, call := newKBTestEnv(t)
	const path = "/api/super/kb/settings"
	first := call("POST", path, kbSettings{Enabled: true, AutoFade: true, Version: 0})
	if first.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", first.Code, first.Body)
	}
	stale := call("POST", path, kbSettings{Enabled: true, Version: 0})
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale version = %d, want 409", stale.Code)
	}
	var conflict struct {
		Settings kbSettings `json:"kb_settings"`
	}
	if err := json.Unmarshal(stale.Body.Bytes(), &conflict); err != nil || conflict.Settings.Version != 1 {
		t.Fatalf("conflict must carry the current document: %s", stale.Body)
	}
}

func TestKBHotStartStopLifecycleAndRetention(t *testing.T) {
	sp, call := newKBTestEnv(t)
	const path = "/api/super/kb/settings"
	sp.bin = "collie"
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	sp.routerReadsFresh()

	enable := call("POST", path, kbSettings{Enabled: true, AutoFade: true, Version: 0})
	if enable.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", enable.Code, enable.Body)
	}
	if !sp.kbOn() {
		t.Fatal("engine should report on after enable")
	}
	if created, err := kbTablesCreated(sp.db); err != nil || !created {
		t.Fatalf("schema must be created on enable, got %v err=%v", created, err)
	}
	if !sp.kb.store.exists("README.md") || !sp.kb.store.exists("manifest.json") {
		t.Fatal("enable must create the file tree, README and manifest")
	}
	// The router seam now renders the knowledge-base manual section.
	if !sp.kbRouterEnabled() {
		t.Fatal("router manual section should be enabled while on")
	}
	if manual := string(readTestFile(t, sp.routerDir(), "ROUTER.md")); !strings.Contains(manual, "Knowledge base: enabled (`collie help kb`)") || !rereadQueued(sp) {
		t.Fatal("enabling KB did not refresh the local Router manual and request a reread")
	}
	sp.routerReadsFresh()

	// Switching off stops the worker but keeps every file and table.
	disable := call("POST", path, kbSettings{Enabled: false, AutoFade: true, Version: 1})
	if disable.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", disable.Code, disable.Body)
	}
	if sp.kbOn() {
		t.Fatal("engine should be off after disable")
	}
	if sp.kbRouterEnabled() {
		t.Fatal("router manual section must close when the experiment is off")
	}
	if manual := string(readTestFile(t, sp.routerDir(), "ROUTER.md")); !strings.Contains(manual, "Knowledge base: not enabled") || !rereadQueued(sp) {
		t.Fatal("disabling KB did not refresh the local Router manual and request a reread")
	}
	if !sp.kb.store.exists("manifest.json") {
		t.Fatal("disabling must retain the archived data")
	}
	if res := call("GET", "/api/kb/overview", nil); res.Code != http.StatusConflict {
		t.Fatalf("overview after disable = %d, want 409", res.Code)
	}

	// Re-enabling resumes from the retained tree without a fresh migration error.
	again := call("POST", path, kbSettings{Enabled: true, AutoFade: true, Version: 2})
	if again.Code != http.StatusOK || !sp.kbOn() {
		t.Fatalf("re-enable failed: %d %s on=%v", again.Code, again.Body, sp.kbOn())
	}
}

func TestKBRulesValidationAndVersion(t *testing.T) {
	_, call := newKBTestEnv(t)

	got := call("GET", "/api/super/kb/rules", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("get rules: %d %s", got.Code, got.Body)
	}
	var loaded struct {
		Rules kbRules `json:"kb_rules"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &loaded); err != nil || loaded.Rules.Version != 0 {
		t.Fatalf("default rules not loaded: %s", got.Body)
	}

	bad := defaultKBRules()
	bad.Retention.AttachmentDays = bad.Retention.TextDays + 1
	res := call("POST", "/api/super/kb/rules", map[string]any{"version": 0, "kb_rules": bad})
	if res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("attachment cap violation = %d, want 422", res.Code)
	}

	good := defaultKBRules()
	good.ChatRules[kbRuleGroup] = kbChatRule{Enabled: true}
	ok := call("POST", "/api/super/kb/rules", map[string]any{"version": 0, "kb_rules": good})
	if ok.Code != http.StatusOK {
		t.Fatalf("save rules: %d %s", ok.Code, ok.Body)
	}
	stale := call("POST", "/api/super/kb/rules", map[string]any{"version": 0, "kb_rules": good})
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale rules version = %d, want 409", stale.Code)
	}
}

func TestKBRulesRejectUnknownAndDuplicateRules(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	cases := []kbRules{
		func() kbRules {
			r := defaultKBRules()
			r.ChatLayers[0] = []string{"mentions", "mentions"}
			return r
		}(),
		func() kbRules {
			r := defaultKBRules()
			r.DocLayers[0] = []string{"mentions"}
			return r
		}(),
		func() kbRules {
			r := defaultKBRules()
			r.ChatRules["ghost"] = kbChatRule{Enabled: true}
			return r
		}(),
	}
	for i, rules := range cases {
		if err := validateKBRules(rules); err == nil {
			t.Fatalf("case %d should have failed validation", i)
		}
	}
	if err := validateKBRules(defaultKBRules()); err != nil {
		t.Fatalf("default rules must be valid: %v", err)
	}
	_ = sp
}
