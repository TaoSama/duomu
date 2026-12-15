package duomu

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func newCommandFamilyTestSuper(t *testing.T) *Super {
	t.Helper()
	return newRouterTestSuper(t, newFakeHerdr(t))
}

func TestCommandFamilyKeyValidation(t *testing.T) {
	valid := []string{
		"lark-cli:a",
		"lark-cli:0",
		"lark-cli:z9",
		"lark-cli:a-b_c",
		"lark-cli:" + strings.Repeat("a", 32),
		"lark-cli:abcdefghijklmnopqrstuvwxyz012345",
	}
	for _, key := range valid {
		if !validCommandFamilyKey(key) {
			t.Errorf("expected valid %q", key)
		}
	}
	invalid := []string{
		"",
		"lark-cli",
		"lark-cli:",
		"lark-cli:_a",
		"lark-cli:-a",
		"lark-cli:A",
		"lark-cli:aB",
		"lark-cli:foo.bar",
		"lark-cli:foo bar",
		"lark-cli:foo/bar",
		"lark-cli:foo\n",
		"lark-cli:é",
		"lark-cli:a@b",
		"LARK-CLI:a",
		"lark-cli :a",
		"other:a",
		"lark-cli:" + strings.Repeat("a", 33),
	}
	for _, key := range invalid {
		if validCommandFamilyKey(key) {
			t.Errorf("expected invalid %q", key)
		}
		if _, err := newCommandFamilyTestSuper(t).addCommandFamily(key); err == nil ||
			!errors.Is(err, ErrInvalidCommandFamilyKey) {
			t.Errorf("add %q: want ErrInvalidCommandFamilyKey, got %v", key, err)
		}
		if err := newCommandFamilyTestSuper(t).revokeCommandFamily(key); err == nil ||
			!errors.Is(err, ErrInvalidCommandFamilyKey) {
			t.Errorf("revoke %q: want ErrInvalidCommandFamilyKey, got %v", key, err)
		}
	}
}

func TestCommandFamilyAddSortsDedupsAndCopies(t *testing.T) {
	sp := newCommandFamilyTestSuper(t)

	created, err := sp.addCommandFamily("lark-cli:zebra")
	if err != nil || !created {
		t.Fatalf("first add: created=%v err=%v", created, err)
	}
	created, err = sp.addCommandFamily("lark-cli:alpha")
	if err != nil || !created {
		t.Fatalf("second add: created=%v err=%v", created, err)
	}
	created, err = sp.addCommandFamily("lark-cli:alpha")
	if err != nil || created {
		t.Fatalf("duplicate add: created=%v err=%v, want false nil", created, err)
	}

	got := sp.commandFamilies()
	if want := []string{"lark-cli:alpha", "lark-cli:zebra"}; !slices.Equal(got, want) {
		t.Fatalf("families = %v, want %v", got, want)
	}
	if !sp.commandFamilyAllowed("lark-cli:alpha") || !sp.commandFamilyAllowed("lark-cli:zebra") {
		t.Fatal("granted family not allowed")
	}
	if sp.commandFamilyAllowed("lark-cli:nope") {
		t.Fatal("ungranted family allowed")
	}
	if sp.commandFamilyAllowed("lark-cli:BAD") {
		t.Fatal("malformed family allowed")
	}

	// The returned slice is a copy: mutating it must not touch stored state.
	got[0] = "lark-cli:mutated"
	got = append(got, "lark-cli:extra")
	if again := sp.commandFamilies(); !slices.Equal(again, []string{"lark-cli:alpha", "lark-cli:zebra"}) {
		t.Fatalf("stored list aliased returned slice: %v", again)
	}

	// Locked twin for callers already holding sp.mu.
	sp.mu.Lock()
	defer sp.mu.Unlock()
	created, err = sp.addCommandFamilyLocked("lark-cli:middle")
	if err != nil || !created {
		t.Fatalf("locked add: created=%v err=%v", created, err)
	}
	if !sp.commandFamilyAllowedLocked("lark-cli:middle") {
		t.Fatal("locked allow check failed")
	}
	if got := sp.commandFamiliesLocked(); !slices.Equal(got, []string{"lark-cli:alpha", "lark-cli:middle", "lark-cli:zebra"}) {
		t.Fatalf("locked families = %v", got)
	}
}

func TestCommandFamilyRevokeIdempotent(t *testing.T) {
	sp := newCommandFamilyTestSuper(t)
	for _, k := range []string{"lark-cli:a", "lark-cli:b"} {
		if _, err := sp.addCommandFamily(k); err != nil {
			t.Fatal(err)
		}
	}
	if err := sp.revokeCommandFamily("lark-cli:a"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := sp.revokeCommandFamily("lark-cli:a"); err != nil {
		t.Fatalf("repeat revoke must be idempotent: %v", err)
	}
	if got := sp.commandFamilies(); !slices.Equal(got, []string{"lark-cli:b"}) {
		t.Fatalf("after revoke = %v", got)
	}
	if err := sp.revokeCommandFamily("lark-cli:b"); err != nil {
		t.Fatal(err)
	}
	if err := sp.revokeCommandFamily("lark-cli:b"); err != nil {
		t.Fatalf("revoke absent valid key must succeed: %v", err)
	}
	if got := sp.commandFamilies(); len(got) != 0 {
		t.Fatalf("want empty list, got %v", got)
	}

	// Locked twin.
	sp.mu.Lock()
	if err := sp.revokeCommandFamilyLocked("lark-cli:a"); err != nil {
		sp.mu.Unlock()
		t.Fatalf("locked revoke absent: %v", err)
	}
	sp.mu.Unlock()
}

func TestCommandFamiliesPersistAndReload(t *testing.T) {
	sp := newCommandFamilyTestSuper(t)
	keys := []string{"lark-cli:zeta", "lark-cli:alpha", "lark-cli:mid"}
	for _, k := range keys {
		if _, err := sp.addCommandFamily(k); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"lark-cli:alpha", "lark-cli:mid", "lark-cli:zeta"}

	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.Settings.CommandFamilies, want) {
		t.Fatalf("reloaded = %v, want %v", reloaded.Settings.CommandFamilies, want)
	}

	if err := sp.revokeCommandFamily("lark-cli:mid"); err != nil {
		t.Fatal(err)
	}
	reloaded, err = loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.Settings.CommandFamilies, []string{"lark-cli:alpha", "lark-cli:zeta"}) {
		t.Fatalf("after revoke reloaded = %v", reloaded.Settings.CommandFamilies)
	}
}

func TestCommandFamilyPersistenceFailureRollsBack(t *testing.T) {
	sp := newCommandFamilyTestSuper(t)
	if _, err := sp.addCommandFamily("lark-cli:keep"); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := sp.addCommandFamily("lark-cli:new"); err == nil {
		t.Fatal("add after db close must return persistence error")
	}
	if err := sp.revokeCommandFamily("lark-cli:keep"); err == nil {
		t.Fatal("revoke after db close must return persistence error")
	}
	if got := sp.commandFamilies(); !slices.Equal(got, []string{"lark-cli:keep"}) {
		t.Fatalf("failed mutations must roll back in-memory list, got %v", got)
	}
}

func TestCloneSettingsCopiesCommandFamilies(t *testing.T) {
	original := Settings{CommandFamilies: []string{"lark-cli:a", "lark-cli:b"}}
	cloned := cloneSettings(original)
	cloned.CommandFamilies[0] = "lark-cli:changed"
	cloned.CommandFamilies = append(cloned.CommandFamilies, "lark-cli:c")
	if !slices.Equal(original.CommandFamilies, []string{"lark-cli:a", "lark-cli:b"}) {
		t.Fatalf("clone shares backing array: original=%v", original.CommandFamilies)
	}
	if cloneSettings(Settings{}).CommandFamilies != nil {
		t.Fatal("nil families must stay nil through clone")
	}
}

func postSettings(t *testing.T, sp *Super, raw string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(raw)))
	if rec.Code != http.StatusOK {
		t.Fatalf("settings POST status %d: %s", rec.Code, rec.Body.String())
	}
	return rec
}

func TestGenericSettingsPostPreservesCommandFamilies(t *testing.T) {
	sp := newCommandFamilyTestSuper(t)
	if _, err := sp.addCommandFamily("lark-cli:keep"); err != nil {
		t.Fatal(err)
	}

	// A body that tries to add or overwrite grants must be ignored entirely.
	rec := postSettings(t, sp, `{"settings":{"reply_chars":240,"command_families":["lark-cli:intruder"]}}`)
	if got := sp.commandFamilies(); !slices.Equal(got, []string{"lark-cli:keep"}) {
		t.Fatalf("generic POST added grants: %v", got)
	}
	if got := sp.settings(); got.ReplyChars != 240 {
		t.Fatalf("other settings not applied: %+v", got)
	}
	var resp struct {
		Settings struct {
			CommandFamilies []string `json:"command_families"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resp.Settings.CommandFamilies, []string{"lark-cli:keep"}) {
		t.Fatalf("response settings families = %v", resp.Settings.CommandFamilies)
	}

	// Partial patch without the field keeps the grant.
	postSettings(t, sp, `{"settings":{"quiet_chat":true}}`)
	if got := sp.commandFamilies(); !slices.Equal(got, []string{"lark-cli:keep"}) {
		t.Fatalf("partial patch dropped grants: %v", got)
	}

	// Explicit null in the generic body also must not clear.
	postSettings(t, sp, `{"settings":{"command_families":null}}`)
	if got := sp.commandFamilies(); !slices.Equal(got, []string{"lark-cli:keep"}) {
		t.Fatalf("null command_families cleared grants: %v", got)
	}

	// GET /api/super/settings naturally carries the granted list.
	getRec := httptest.NewRecorder()
	sp.s.superSettings(getRec, httptest.NewRequest(http.MethodGet, "/api/super/settings", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET settings status %d", getRec.Code)
	}
	var getResp struct {
		Settings struct {
			CommandFamilies []string `json:"command_families"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(getResp.Settings.CommandFamilies, []string{"lark-cli:keep"}) {
		t.Fatalf("GET settings families = %v", getResp.Settings.CommandFamilies)
	}

	// Without any prior grant, the generic POST still cannot create one.
	sp2 := newCommandFamilyTestSuper(t)
	postSettings(t, sp2, `{"settings":{"command_families":["lark-cli:from-settings"]}}`)
	if got := sp2.commandFamilies(); len(got) != 0 {
		t.Fatalf("generic POST created grants: %v", got)
	}

	// The preserved value is what gets persisted on flush.
	sp.flush()
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.Settings.CommandFamilies, []string{"lark-cli:keep"}) {
		t.Fatalf("persisted families = %v", reloaded.Settings.CommandFamilies)
	}
}

func TestCommandFamiliesAPIAuthListAndDelete(t *testing.T) {
	sp := newCommandFamilyTestSuper(t)
	sp.s.token = "test-token"
	if _, err := sp.addCommandFamily("lark-cli:alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.addCommandFamily("lark-cli:beta"); err != nil {
		t.Fatal(err)
	}

	// Full mux exercises route registration and the auth wrapper together.
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	call := func(method, path, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rd)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := call(http.MethodGet, "/api/super/command-families", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("list without auth: status %d", rec.Code)
	}
	if rec := call(http.MethodPost, "/api/super/command-families/delete", "", `{"key":"lark-cli:alpha"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("delete without auth: status %d", rec.Code)
	}

	rec := call(http.MethodGet, "/api/super/command-families", "test-token", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Families []string `json:"families"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if want := []string{"lark-cli:alpha", "lark-cli:beta"}; !slices.Equal(listed.Families, want) {
		t.Fatalf("list = %v, want %v", listed.Families, want)
	}

	// Empty list renders [] not null.
	sp3 := newCommandFamilyTestSuper(t)
	sp3.s.token = "test-token"
	mux3 := http.NewServeMux()
	sp3.s.superRoutes(mux3)
	req := httptest.NewRequest(http.MethodGet, "/api/super/command-families", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec3 := httptest.NewRecorder()
	mux3.ServeHTTP(rec3, req)
	if strings.TrimSpace(rec3.Body.String()) != `{"families":[]}` {
		t.Fatalf("empty list body = %q", rec3.Body.String())
	}

	rec = call(http.MethodPost, "/api/super/command-families/delete", "test-token", `{"key":"lark-cli:alpha"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status %d: %s", rec.Code, rec.Body.String())
	}
	if got := sp.commandFamilies(); !slices.Equal(got, []string{"lark-cli:beta"}) {
		t.Fatalf("after API delete = %v", got)
	}
	// Idempotent second delete.
	rec = call(http.MethodPost, "/api/super/command-families/delete", "test-token", `{"key":"lark-cli:alpha"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("idempotent delete status %d: %s", rec.Code, rec.Body.String())
	}
	// Malformed key -> 400, not a 500.
	rec = call(http.MethodPost, "/api/super/command-families/delete", "test-token", `{"key":"nope"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid delete status %d: %s", rec.Code, rec.Body.String())
	}
	// Malformed JSON -> 400.
	rec = call(http.MethodPost, "/api/super/command-families/delete", "test-token", `{not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status %d", rec.Code)
	}
}
