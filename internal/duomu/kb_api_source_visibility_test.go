package duomu

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Exercise the actual mux, including caller classification and the recovery
// handles that only the browser should receive.
func TestKBAPIExcludedLinkRecovery(t *testing.T) {
	sp, _, conv := kbSourcesEnv(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	sp.s.token = "fixture-token"
	raw := archiveKBEvents(t, sp, kbEvent{Source: "ext:" + larkxID, Ref: conv, MsgID: "original", ChatKind: "dm", At: time.Now(), Text: "private-note"})
	seedKBNode(t, sp, "work", kbKindProject, "Work")
	seedKBLink(t, sp, "work", raw.ID, kbDerivedLinkRelation)
	mux := http.NewServeMux()
	sp.s.kbRoutes(mux)
	hub := httptest.NewServer(mux)
	defer hub.Close()
	get := func(path string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, hub.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+sp.s.token)
		res, err := hub.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %v %s", path, res.StatusCode, err, body)
		}
		return string(body)
	}
	check := func(excluded bool) {
		t.Helper()
		var detail struct {
			Links     []kbLinkView
			Portraits map[string]kbPortrait
		}
		if err := json.Unmarshal([]byte(get("/api/kb/entries/work")), &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.Links) != 1 || detail.Links[0].TargetID != raw.ID {
			t.Fatalf("lost recovery handle: %+v", detail)
		}
		link := detail.Links[0]
		_, portrait := detail.Portraits[raw.ID]
		if excluded {
			if link.State != kbLinkExcluded || link.ChatKind != "" || portrait || link.Title != "" || link.Source != "" {
				t.Errorf("excluded link populated: %+v", detail)
			}
		} else if link.ChatKind != "dm" || !portrait || link.State != kbLinkActive {
			t.Errorf("visible link missing: %+v", detail)
		}
		if got := get("/api/super/kb/show/work"); strings.Contains(got, raw.ID) == excluded {
			t.Errorf("agent excluded=%v: %s", excluded, got)
		}
	}
	check(false)
	if err := sp.kb.correct().excludeLink(raw.ID, "work", kbDerivedLinkRelation, kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := sp.kb.correct().reallowLink(raw.ID, "work", kbDerivedLinkRelation); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestKBAPIProjectTimelineAndTreeVisibility(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "owner", kbKindProject, "Work")
	seedKBNode(t, sp, "secret-parent", kbKindChat, "secret-chat")
	seedKBNode(t, sp, "other", kbKindChat, "Visible chat")
	for _, id := range []string{"secret-parent", "other"} {
		seedKBLink(t, sp, "owner", id, kbDerivedLinkRelation)
		if _, err := sp.db.Exec("INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at) VALUES('owner',?,?,?,?,1)", id, id, "hash", id+"-entry"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sp.db.Exec("UPDATE kb_objects SET parent_id='secret-parent' WHERE object_id='owner'"); err != nil {
		t.Fatal(err)
	}
	for _, condition := range []string{"sensitive=1", "sensitive=0,expire_at=1", "expire_at=0"} {
		if _, err := sp.db.Exec("UPDATE kb_objects SET " + condition + " WHERE object_id='secret-parent'"); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/api/kb/tree", "/api/kb/entries/owner/timeline", "/api/kb/entries/owner/sources"} {
			res := call("GET", path, nil)
			body := res.Body.String()
			if res.Code != http.StatusOK || !strings.Contains(body, "other") || strings.Contains(body, "secret") != (condition == "expire_at=0") {
				t.Errorf("condition=%s path=%s: %d %s", condition, path, res.Code, body)
			}
		}
	}
}

func TestKBAPIPublishRejectsUnavailableObject(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "private", kbKindTopic, "private-title")
	seedKBNode(t, sp, "input", kbKindChat, "source-name")
	seedKBLink(t, sp, "private", "input", kbDerivedLinkRelation)
	publish := func(private bool, want int) {
		t.Helper()
		res := call(http.MethodPost, "/api/kb/entries/private", map[string]any{"object_id": "private", "private": private})
		if res.Code != want {
			t.Fatalf("set private=%v expected %d got %d: %s", private, want, res.Code, res.Body)
		}
	}
	publish(true, http.StatusOK)
	if err := sp.kb.correct().moveToTrash("input"); err != nil {
		t.Fatal(err)
	}
	publish(false, http.StatusConflict)
	if err := sp.kb.correct().restore("input"); err != nil {
		t.Fatal(err)
	}
	publish(false, http.StatusOK)
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='private'"); err != nil {
		t.Fatal(err)
	}
	publish(true, http.StatusOK)
	publish(false, http.StatusConflict)
}
