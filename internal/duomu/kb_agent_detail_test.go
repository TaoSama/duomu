package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKBAgentShowDetailAndIsolation(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	store := &kbObjectStore{db: sp.db}
	public := &kbObject{ID: "archive", Kind: kbKindProject, Path: "projects/archive/summary.md", Title: "Public title", Status: kbObjectActive}
	private := &kbObject{ID: "source", Kind: kbKindTopic, Path: "topics/source/summary.md", Title: "Private relationship", Status: kbObjectActive, Private: true}
	unindexed := &kbObject{ID: "unindexed", Kind: kbKindProject, Path: "projects/unindexed/summary.md", Title: "Unindexed title", Status: kbObjectActive}
	for _, obj := range []*kbObject{public, private, unindexed} {
		if err := store.upsert(obj); err != nil {
			t.Fatal(err)
		}
	}
	raw := kbSeedObject(t, sp, "raw", kbKindChat)
	correct := &kbCorrect{db: sp.db}
	for _, err := range []error{
		correct.setPrivate(public.ID, false),
		correct.upsertLink(public.ID, private.ID, "related", kbLinkActive, kbWriterUser, "Private evidence"),
		correct.upsertLink(public.ID, raw.ID, kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, ""),
		correct.upsertLink(private.ID, raw.ID, kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, ""),
		store.addProvenance(raw.ID, "ext:larkx", "Private ref", "Private locator", 1),
		store.addProvenance(public.ID, "ext:larkx", "Unowned ref", "Unowned locator", 2),
		store.addProvenance(public.ID, "ext:larkx", "Private ref", "Private locator", 1),
		saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: public.ID, Goal: "Private goal"}),
		sp.kb.store.writeText(summaryPathFor(public), "# Full private summary\n\nSecond paragraph."),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Each request uses a real pane classification through the registered API.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: "router-pane", Triggers: []string{"router-event"}}
	sp.st.Triggers = []*Trigger{{ID: "router-event", Thread: "chat:main"}}
	sp.st.Workers["lark-worker"] = &Worker{Name: "lark-worker", PaneID: "lark-pane", Thread: "ext:larkx:fixture"}
	sp.st.Workers["wechat-worker"] = &Worker{Name: "wechat-worker", PaneID: "wechat-pane", Thread: "ext:wechat:fixture"}
	sp.mu.Unlock()
	mux := kbTokenMux(sp)
	request := func(method, path, pane, body string, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, kbTokenRequest(method, path, "test-tok", pane, body))
		if rec.Code != want {
			t.Fatalf("%s %s [%s]: got %d want %d: %s", method, path, pane, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	const show = "/api/super/kb/show/"
	const note = "/api/super/kb/note"
	request("POST", note, "router-pane", `{"object_id":"archive","text":"First private note"}`, http.StatusOK)
	request("POST", note, "router-pane", `{"object_id":"archive","text":"Second private note"}`, http.StatusOK)
	var detail struct {
		Summary    string
		Notes      string
		Meta       kbEntityMetaView
		Links      []kbLinkView
		Provenance []map[string]string
		External   bool
	}
	if err := json.Unmarshal(request("GET", show+public.ID, "router-pane", "", http.StatusOK), &detail); err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	for _, link := range detail.Links {
		targets[link.TargetID] = true
	}
	if detail.Summary != "# Full private summary\n\nSecond paragraph." ||
		detail.Notes != "- [extension] First private note\n- [extension] Second private note\n" ||
		detail.Meta.Goal != "Private goal" || len(detail.Links) != 2 || !targets[private.ID] || !targets[raw.ID] ||
		len(detail.Provenance) != 1 || detail.Provenance[0]["ref"] != "Private ref" || detail.External {
		t.Fatalf("incomplete archive detail: %+v", detail)
	}
	request("GET", show+private.ID, "router-pane", "", http.StatusOK)

	for _, pane := range []string{"lark-pane", "wechat-pane", "unknown-pane"} {
		for _, path := range []string{show + public.ID, "/api/super/kb/list", "/api/super/kb/search?q=public"} {
			body := string(request("GET", path, pane, "", http.StatusOK))
			if !strings.Contains(body, "Public title") || !strings.Contains(body, `"external":true`) ||
				strings.Contains(body, "Private") || strings.Contains(body, "private") || strings.Contains(body, "projects/") ||
				strings.Contains(body, "Unindexed title") {
				t.Fatalf("external projection [%s]: %s", pane, body)
			}
		}
		request("GET", show+private.ID, pane, "", http.StatusForbidden)
		request("GET", show+unindexed.ID, pane, "", http.StatusNotFound)
		request("POST", note, pane, `{"object_id":"archive","text":"must be rejected"}`, http.StatusForbidden)
	}
	sp.mu.Lock()
	sp.st.Triggers[0].Thread = "ext:larkx:fixture"
	sp.mu.Unlock()
	request("GET", show+private.ID, "router-pane", "", http.StatusForbidden)
	request("POST", note, "router-pane", `{"object_id":"archive","text":"must be rejected"}`, http.StatusForbidden)

	// Recheck object visibility even when a stale public index still exists.
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=1 WHERE object_id=?", public.ID); err != nil {
		t.Fatal(err)
	}
	request("GET", show+public.ID, "lark-pane", "", http.StatusNotFound)
	for _, path := range []string{"/api/super/kb/list", "/api/super/kb/search?q=public"} {
		if body := string(request("GET", path, "lark-pane", "", http.StatusOK)); strings.Contains(body, "Public title") {
			t.Fatalf("stale index exposed a private archive: %s", body)
		}
	}
}
