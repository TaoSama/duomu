package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// enableKBForAPI flips the experiment on through the production settings route
// so every resource gate, including kbOnly, is exercised end to end.
func enableKBForAPI(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder) {
	t.Helper()
	res := call("POST", "/api/super/kb/settings", kbSettings{Enabled: true, AutoFade: true, Version: 0})
	if res.Code != http.StatusOK {
		t.Fatalf("enable kb: %d %s", res.Code, res.Body)
	}
}

func TestKBBrowserTrashSoftDeletesAndRestores(t *testing.T) {
	sp, call := newKBTestEnv(t)
	enableKBForAPI(t, call)
	store := &kbObjectStore{db: sp.db}
	obj := kbObject{ID: "obj-trash-1", Kind: kbKindProject, Path: "projects/obj-trash-1", Title: "待删除项目", Status: kbObjectActive}
	if err := store.upsert(&obj); err != nil {
		t.Fatal(err)
	}

	missing := call("POST", "/api/kb/trash", map[string]string{"object_id": "does-not-exist"})
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing object = %d, want 404", missing.Code)
	}
	if res := call("POST", "/api/kb/trash", map[string]string{"object_id": ""}); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty object_id = %d, want 422", res.Code)
	}

	del := call("POST", "/api/kb/trash", map[string]string{"object_id": obj.ID})
	if del.Code != http.StatusOK {
		t.Fatalf("trash: %d %s", del.Code, del.Body)
	}
	got, err := store.get(obj.ID)
	if err != nil || got.Status != kbObjectTrashed || got.DeletedAt == 0 {
		t.Fatalf("object should be soft-deleted, got %+v err=%v", got, err)
	}
	// It disappears from the visible list but shows up in the trash drawer.
	if res := call("GET", "/api/kb/entries", nil); res.Code != http.StatusOK {
		t.Fatalf("entries: %d", res.Code)
	} else {
		var list struct {
			Entries []kbObject `json:"entries"`
		}
		json.Unmarshal(res.Body.Bytes(), &list)
		for _, e := range list.Entries {
			if e.ID == obj.ID {
				t.Fatal("trashed object must not appear in the visible archive list")
			}
		}
	}
	trashRes := call("GET", "/api/kb/trash", nil)
	if trashRes.Code != http.StatusOK || !containsID(trashRes.Body.Bytes(), obj.ID) {
		t.Fatalf("trash list must contain the object: %d %s", trashRes.Code, trashRes.Body)
	}

	restore := call("POST", "/api/kb/trash/restore", map[string]string{"object_id": obj.ID})
	if restore.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", restore.Code, restore.Body)
	}
	if got, err := store.get(obj.ID); err != nil || got.Status != kbObjectActive || got.DeletedAt != 0 {
		t.Fatalf("object should be active again, got %+v err=%v", got, err)
	}
}

func containsID(body []byte, id string) bool {
	var res struct {
		Entries []kbObject `json:"entries"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return false
	}
	for _, e := range res.Entries {
		if e.ID == id {
			return true
		}
	}
	return false
}

func TestKBBrowserRoutesRejectWhileOff(t *testing.T) {
	_, call := newKBTestEnv(t)
	for _, res := range []*httptest.ResponseRecorder{
		call("GET", "/api/kb/search?q=anything", nil),
		call("GET", "/api/kb/entries/obj/summary", nil),
		call("POST", "/api/kb/trash", map[string]string{"object_id": "obj"}),
	} {
		if res.Code != http.StatusConflict {
			t.Fatalf("off state = %d, want 409 (%s)", res.Code, res.Body)
		}
	}
}

func TestKBBrowserSearchHonorsScope(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-search-1", MsgID: "m1", Sender: "Lin",
		ChatKind: "dm", Text: "v4-unique-needle-7f3a scope behavior"}
	if err := sp.kb.ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if err := sp.kb.ingest.drainDue(context.Background(), 100); err != nil {
			t.Fatal(err)
		}
	}

	all := call("GET", "/api/kb/search?q=v4-unique-needle-7f3a", nil)
	if all.Code != http.StatusOK {
		t.Fatalf("search all: %d %s", all.Code, all.Body)
	}
	var allRes struct {
		Results []kbSearchHit `json:"results"`
		Scope   string        `json:"scope"`
	}
	json.Unmarshal(all.Body.Bytes(), &allRes)
	if allRes.Scope != "all" || len(allRes.Results) != 1 || allRes.Results[0].Snippet == "" {
		t.Fatalf("internal scope must return the private raw hit with a snippet: %s", all.Body)
	}

	pub := call("GET", "/api/kb/search?q=v4-unique-needle-7f3a&scope=public", nil)
	var pubRes struct {
		Results []kbSearchHit `json:"results"`
		Scope   string        `json:"scope"`
	}
	json.Unmarshal(pub.Body.Bytes(), &pubRes)
	if pub.Code != http.StatusOK || pubRes.Scope != "public" || len(pubRes.Results) != 0 {
		t.Fatalf("public index must not expose a private raw object: %s", pub.Body)
	}
}

func TestKBEntrySummaryReadsMaterializedFile(t *testing.T) {
	sp, call := newKBTestEnv(t)
	enableKBForAPI(t, call)
	store := &kbObjectStore{db: sp.db}
	obj := kbObject{ID: "obj-summary-1", Kind: kbKindProject, Path: "projects/obj-summary-1", Title: "带摘要的项目", Status: kbObjectActive}
	if err := store.upsert(&obj); err != nil {
		t.Fatal(err)
	}

	absent := call("GET", "/api/kb/entries/"+obj.ID+"/summary", nil)
	if absent.Code != http.StatusOK {
		t.Fatalf("absent summary: %d %s", absent.Code, absent.Body)
	}
	var absentRes struct {
		Summary string `json:"summary"`
	}
	json.Unmarshal(absent.Body.Bytes(), &absentRes)
	if absentRes.Summary != "" {
		t.Fatalf("missing summary file should return an empty string, got %q", absentRes.Summary)
	}

	want := "# 项目摘要\n\n这是物化管线写出的正文。\n"
	if err := sp.kb.store.writeText(summaryPathFor(&obj), want); err != nil {
		t.Fatal(err)
	}
	ok := call("GET", "/api/kb/entries/"+obj.ID+"/summary", nil)
	var okRes struct {
		ObjectID string `json:"object_id"`
		Summary  string `json:"summary"`
	}
	json.Unmarshal(ok.Body.Bytes(), &okRes)
	if ok.Code != http.StatusOK || okRes.ObjectID != obj.ID || okRes.Summary != want {
		t.Fatalf("summary endpoint must return the materialized content: %d %s", ok.Code, ok.Body)
	}

	if res := call("GET", "/api/kb/entries/missing/summary", nil); res.Code != http.StatusNotFound {
		t.Fatalf("unknown object = %d, want 404", res.Code)
	}
}
