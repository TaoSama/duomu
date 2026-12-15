package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// kbTokenMux rebuilds the production KB routes with custom auth devices.
func kbTokenMux(sp *Super) *http.ServeMux {
	mux := http.NewServeMux()
	sp.s.kbRoutes(mux)
	sp.s.superRoutes(mux)
	return mux
}

func kbTokenRequest(method, path, token, pane, body string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if pane != "" {
		req.Header.Set("X-Collie-Pane", pane)
	}
	return req
}

// TestKBUnknownPaneFailsClosed proves a machine token carrying an
// unregistered/garbage pane is treated as external instead of being trusted
// as an internal caller (P1-02).
func TestKBUnknownPaneFailsClosed(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	srv := sp.s
	const machineToken = "machine-tok-fail-closed"
	srv.auths = &Auth{devices: map[string]*Device{
		hashToken(machineToken): {ID: "node-x", Kind: "machine", Name: "node-x"},
	}}
	mux := kbTokenMux(sp)
	if err := sp.kb.ingest.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "conv-sec", MsgID: "m1", ChatKind: "dm",
		Text: "clandestine-failclosed-token-99",
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	const junkPane = "pane-does-not-exist-42"

	// Search: the private word only exists in the internal index, so an
	// external classification must return zero hits.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, kbTokenRequest(http.MethodGet, "/api/super/kb/search?q=clandestine-failclosed-token-99", machineToken, junkPane, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d body=%s", rec.Code, rec.Body.String())
	}
	var searchRes struct {
		External bool          `json:"external"`
		Results  []kbSearchHit `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &searchRes); err != nil {
		t.Fatal(err)
	}
	if !searchRes.External || len(searchRes.Results) != 0 {
		t.Fatalf("unregistered pane must be external with zero hits, got %+v", searchRes)
	}
	// List: raw private objects must be filtered out for the same caller.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, kbTokenRequest(http.MethodGet, "/api/super/kb/list", machineToken, junkPane, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", rec.Code, rec.Body.String())
	}
	var listRes struct {
		External bool       `json:"external"`
		Entries  []kbObject `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listRes); err != nil {
		t.Fatal(err)
	}
	if !listRes.External || len(listRes.Entries) != 0 {
		t.Fatalf("unregistered pane must not see private objects, got %+v", listRes)
	}
	// Show: direct read of a private object is refused.
	var objID string
	sp.db.QueryRow(`SELECT object_id FROM kb_objects LIMIT 1`).Scan(&objID)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, kbTokenRequest(http.MethodGet, "/api/super/kb/show/"+objID, machineToken, junkPane, ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("private show = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	// Note: writes are refused outright for an external-classified caller.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, kbTokenRequest(http.MethodPost, "/api/super/kb/note", machineToken, junkPane,
		`{"object_id":"`+objID+`","text":"x"}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("external note = %d, want 403", rec.Code)
	}
}

// TestKBSnippetHandlesLongMultibyteText locks rune-space clipping (P1-15):
// a byte offset from strings.Index must never index a []rune slice.
func TestKBSnippetHandlesLongMultibyteText(t *testing.T) {
	body := strings.Repeat("汉", 141) + " target"
	got := kbSnippet(body, "target")
	if got == "" || !strings.Contains(got, "target") {
		t.Fatalf("snippet lost the match: %q", got)
	}
	// The prefix case must also stay inside the rune slice.
	got = kbSnippet(body, "汉")
	if len([]rune(got)) > 140 {
		t.Fatalf("snippet exceeds rune budget: %d", len([]rune(got)))
	}
	if short := kbSnippet("短文本", "x"); short != "短文本" {
		t.Fatalf("short body should pass through, got %q", short)
	}
}
