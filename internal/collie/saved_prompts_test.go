package collie

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const savedPromptsPath = "/api/super/saved-prompts"

func savedPromptList(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder) []savedPrompt {
	t.Helper()
	rec := call("GET", savedPromptsPath, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET saved prompts: status %d, body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Items []savedPrompt `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Items
}

func savedPromptSave(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder, expected []savedPrompt, id, title, text string) []savedPrompt {
	t.Helper()
	rec := call("POST", savedPromptsPath, map[string]any{
		"action": "save", "expected": expected, "id": id, "title": title, "text": text,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save saved prompt id=%q: status %d, body %s", id, rec.Code, rec.Body.String())
	}
	var got struct {
		Items []savedPrompt `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Items == nil {
		t.Fatalf("save response items is null: %s", rec.Body.String())
	}
	return got.Items
}

func TestSavedPromptsEmptyNonNullList(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	rec := call("GET", savedPromptsPath, nil)
	if rec.Code != 200 {
		t.Fatalf("GET saved prompts: status %d", rec.Code)
	}
	// An empty list is an explicit JSON array, not null.
	if got := rec.Body.String(); got != `{"items":[]}`+"\n" {
		t.Fatalf("empty list body = %q, want %q", got, `{"items":[]}`+"\n")
	}
	if items := savedPromptList(t, call); items == nil || len(items) != 0 {
		t.Fatalf("fresh list = %#v, want non-nil empty", items)
	}
}

func TestSavedPromptsCreatePrependUpdateStableIDDelete(t *testing.T) {
	_, _, call := newPendingTestEnv(t)

	items := savedPromptSave(t, call, []savedPrompt{}, "", "Alpha", "first body")
	if len(items) != 1 {
		t.Fatalf("create len = %d, want 1", len(items))
	}
	first := items[0]
	if first.ID == "" || first.Title != "Alpha" || first.Text != "first body" {
		t.Fatalf("unexpected first entry %+v", first)
	}

	items = savedPromptSave(t, call, items, "", "Beta", "second body")
	if len(items) != 2 || items[0].Title != "Beta" || items[1].ID != first.ID {
		t.Fatalf("new save did not prepend: %+v", items)
	}
	secondID := items[0].ID
	if secondID == first.ID {
		t.Fatal("two creates reused the same id")
	}

	// Updating by id keeps the id stable and keeps the entry in place.
	items = savedPromptSave(t, call, items, first.ID, "Alpha two", "updated body")
	if len(items) != 2 {
		t.Fatalf("update changed length to %d", len(items))
	}
	var updated *savedPrompt
	for i := range items {
		if items[i].ID == first.ID {
			updated = &items[i]
		}
	}
	if updated == nil {
		t.Fatalf("updated id %s vanished: %+v", first.ID, items)
	}
	if updated.Title != "Alpha two" || updated.Text != "updated body" {
		t.Fatalf("update did not apply: %+v", *updated)
	}
	if items[0].ID != secondID {
		t.Fatalf("update reordered entries: %+v", items)
	}

	// Deleting by id removes exactly that entry.
	rec := call("POST", savedPromptsPath, map[string]any{
		"action": "delete", "expected": items, "id": secondID,
	})
	if rec.Code != 200 {
		t.Fatalf("delete: status %d, body %s", rec.Code, rec.Body.String())
	}
	var deleted struct {
		Items []savedPrompt `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &deleted); err != nil {
		t.Fatal(err)
	}
	if len(deleted.Items) != 1 || deleted.Items[0].ID != first.ID {
		t.Fatalf("delete response = %+v", deleted.Items)
	}

	rec = call("POST", savedPromptsPath, map[string]any{
		"action": "delete", "expected": deleted.Items, "id": first.ID,
	})
	if rec.Code != 200 {
		t.Fatalf("delete last: status %d, body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != `{"items":[]}`+"\n" {
		t.Fatalf("delete-all body = %q, want explicit empty array", got)
	}
	if items := savedPromptList(t, call); len(items) != 0 {
		t.Fatalf("entries remained after deleting all: %+v", items)
	}
}

func TestSavedPromptsNormalizesFields(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	items := savedPromptSave(t, call, []savedPrompt{}, "", "  spaced title  ", "\n  body with edges  \t")
	if items[0].Title != "spaced title" || items[0].Text != "body with edges" {
		t.Fatalf("not normalized: %+v", items[0])
	}

	// A whitespace-only title is optional and stored empty.
	items = savedPromptSave(t, call, items, "", "   \n\t ", "titled")
	if items[0].Title != "" {
		t.Fatalf("whitespace title stored as %q", items[0].Title)
	}
}

func TestSavedPromptsValidation(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{
			name: "missing expected",
			body: map[string]any{"action": "save", "text": "x"},
			want: http.StatusBadRequest,
		},
		{
			name: "null expected",
			body: map[string]any{"action": "save", "expected": nil, "text": "x"},
			want: http.StatusBadRequest,
		},
		{
			name: "object expected",
			body: map[string]any{"action": "save", "expected": map[string]any{}, "text": "x"},
			want: http.StatusBadRequest,
		},
		{
			name: "unknown action",
			body: map[string]any{"action": "nope", "expected": []savedPrompt{}},
			want: http.StatusBadRequest,
		},
		{
			name: "empty text",
			body: map[string]any{"action": "save", "expected": []savedPrompt{}, "text": ""},
			want: http.StatusBadRequest,
		},
		{
			name: "whitespace text",
			body: map[string]any{"action": "save", "expected": []savedPrompt{}, "text": "  \n\t "},
			want: http.StatusBadRequest,
		},
		{
			name: "title too long",
			body: map[string]any{
				"action": "save", "expected": []savedPrompt{},
				"title": strings.Repeat("界", maxSavedPromptTitleRunes+1), "text": "x",
			},
			want: http.StatusBadRequest,
		},
		{
			name: "text too long",
			body: map[string]any{
				"action": "save", "expected": []savedPrompt{},
				"text": strings.Repeat("界", maxSavedPromptTextRunes+1),
			},
			want: http.StatusBadRequest,
		},
		{
			name: "update unknown id",
			body: map[string]any{
				"action": "save", "expected": []savedPrompt{}, "id": "missing", "text": "x",
			},
			want: http.StatusNotFound,
		},
		{
			name: "delete missing id",
			body: map[string]any{"action": "delete", "expected": []savedPrompt{}},
			want: http.StatusBadRequest,
		},
		{
			name: "delete unknown id",
			body: map[string]any{
				"action": "delete", "expected": []savedPrompt{}, "id": "missing",
			},
			want: http.StatusNotFound,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, call := newPendingTestEnv(t)
			rec := call("POST", savedPromptsPath, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.want, rec.Body.String())
			}
			if items := savedPromptList(t, call); len(items) != 0 {
				t.Fatalf("rejected request stored entries: %+v", items)
			}
		})
	}
}

func TestSavedPromptsRuneBoundaries(t *testing.T) {
	t.Run("title at limit", func(t *testing.T) {
		_, _, call := newPendingTestEnv(t)
		items := savedPromptSave(t, call, []savedPrompt{}, "", strings.Repeat("界", maxSavedPromptTitleRunes), "x")
		if got := len([]rune(items[0].Title)); got != maxSavedPromptTitleRunes {
			t.Fatalf("title runes = %d, want %d", got, maxSavedPromptTitleRunes)
		}
	})
	t.Run("text at limit", func(t *testing.T) {
		_, _, call := newPendingTestEnv(t)
		items := savedPromptSave(t, call, []savedPrompt{}, "", "t", strings.Repeat("界", maxSavedPromptTextRunes))
		if got := len([]rune(items[0].Text)); got != maxSavedPromptTextRunes {
			t.Fatalf("text runes = %d, want %d", got, maxSavedPromptTextRunes)
		}
	})
}

func TestSavedPromptsCapAtThirtyTwo(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	expected := []savedPrompt{}
	for i := range maxSavedPrompts {
		expected = savedPromptSave(t, call, expected, "", "T"+strconv.Itoa(i), "body")
	}
	if len(expected) != maxSavedPrompts {
		t.Fatalf("created %d, want %d", len(expected), maxSavedPrompts)
	}

	rec := call("POST", savedPromptsPath, map[string]any{
		"action": "save", "expected": expected, "text": "one too many",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("33rd save status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if items := savedPromptList(t, call); len(items) != maxSavedPrompts {
		t.Fatalf("after rejected create len = %d, want %d", len(items), maxSavedPrompts)
	}
	stored, err := sp.loadSavedPrompts()
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != maxSavedPrompts {
		t.Fatalf("stored len = %d, want %d", len(stored), maxSavedPrompts)
	}

	// Editing an existing entry at the cap is still allowed.
	updated := savedPromptSave(t, call, expected, expected[len(expected)-1].ID, "renamed", "body")
	if len(updated) != maxSavedPrompts {
		t.Fatalf("update at cap changed len to %d", len(updated))
	}
}

func TestSavedPromptsPersistsAcrossRestart(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	items := savedPromptSave(t, call, []savedPrompt{}, "", "First", "one")
	items = savedPromptSave(t, call, items, "", "Second", "two")

	// A settings save rewrites its own kv row without touching saved prompts.
	rec := call("POST", "/api/super/settings", map[string]any{
		"settings": Settings{WorkerTitle: workerTitleName},
	})
	if rec.Code != 200 {
		t.Fatalf("save settings: %s", rec.Body.String())
	}

	restarted, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp2 := &Super{s: sp.s, db: db, st: restarted, subs: map[chan struct{}]bool{}}
	reloaded, err := sp2.loadSavedPrompts()
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded) != 2 || reloaded[0].Title != "Second" || reloaded[1].ID != items[1].ID {
		t.Fatalf("reloaded saved prompts = %+v", reloaded)
	}

	// A second connection on the same database file sees the committed row.
	reopened, err := openDB(sp.dir + "/herd.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	sp3 := &Super{db: reopened}
	again, err := sp3.loadSavedPrompts()
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 2 || again[0].Text != "two" {
		t.Fatalf("saved prompts through second connection = %+v", again)
	}
}

func TestSavedPromptsIsolatedFromSettingsAndHistory(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	items := savedPromptSave(t, call, []savedPrompt{}, "", "Template", "keep me")

	if _, err := sp.appendPromptHistory("recent prompt"); err != nil {
		t.Fatal(err)
	}
	rec := call("POST", "/api/super/settings", map[string]any{
		"settings": Settings{WorkerTitle: workerTitleName},
	})
	if rec.Code != 200 {
		t.Fatalf("save settings: %s", rec.Body.String())
	}

	got := savedPromptList(t, call)
	if len(got) != 1 || got[0].ID != items[0].ID || got[0].Text != "keep me" {
		t.Fatalf("saved prompts changed by history/settings writes: %+v", got)
	}

	var savedRaw, historyRaw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, savedPromptsKVKey).Scan(&savedRaw); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, promptHistoryKVKey).Scan(&historyRaw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(savedRaw, "keep me") || strings.Contains(savedRaw, "recent prompt") {
		t.Fatalf("saved_prompts row cross-contaminated: %s", savedRaw)
	}
	if !strings.Contains(historyRaw, "recent prompt") || strings.Contains(historyRaw, "keep me") {
		t.Fatalf("prompt_history row cross-contaminated: %s", historyRaw)
	}
}

func TestSavedPromptsCorruptStoragePreserved(t *testing.T) {
	_, db, call := newPendingTestEnv(t)
	savedPromptSave(t, call, []savedPrompt{}, "", "Keep", "valid")

	for _, corrupt := range []string{"{not-json", `{"items":[]}`, "null"} {
		if _, err := db.Exec(`UPDATE kv SET v=? WHERE k=?`, corrupt, savedPromptsKVKey); err != nil {
			t.Fatal(err)
		}
		if rec := call("GET", savedPromptsPath, nil); rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET with %q returned %d, want 500: %s", corrupt, rec.Code, rec.Body.String())
		}
		rec := call("POST", savedPromptsPath, map[string]any{
			"action": "save", "expected": []savedPrompt{}, "text": "replacement",
		})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("POST with %q returned %d, want 500: %s", corrupt, rec.Code, rec.Body.String())
		}
		var raw string
		if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, savedPromptsKVKey).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if raw != corrupt {
			t.Fatalf("corrupt row %q was overwritten with %q", corrupt, raw)
		}
	}
}

func TestSavedPromptsStaleSnapshotReturns409WithoutMutation(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	current := savedPromptSave(t, call, []savedPrompt{}, "", "First", "one")
	id := current[0].ID

	staleSave := call("POST", savedPromptsPath, map[string]any{
		"action": "save", "expected": []savedPrompt{}, "title": "Hack", "text": "replacement",
	})
	if staleSave.Code != http.StatusConflict {
		t.Fatalf("stale save status = %d, want 409: %s", staleSave.Code, staleSave.Body.String())
	}
	var conflict struct {
		Items []savedPrompt `json:"items"`
	}
	if err := json.Unmarshal(staleSave.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if len(conflict.Items) != 1 || conflict.Items[0].ID != id || conflict.Items[0].Text != "one" {
		t.Fatalf("409 did not return current items: %+v", conflict.Items)
	}

	staleDelete := call("POST", savedPromptsPath, map[string]any{
		"action": "delete", "expected": []savedPrompt{}, "id": id,
	})
	if staleDelete.Code != http.StatusConflict {
		t.Fatalf("stale delete status = %d, want 409: %s", staleDelete.Code, staleDelete.Body.String())
	}
	if err := json.Unmarshal(staleDelete.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if len(conflict.Items) != 1 || conflict.Items[0].ID != id {
		t.Fatalf("stale delete 409 items = %+v", conflict.Items)
	}

	got := savedPromptList(t, call)
	if len(got) != 1 || got[0].ID != id || got[0].Text != "one" || got[0].Title != "First" {
		t.Fatalf("stale requests mutated storage: %+v", got)
	}
}

func TestSavedPromptsConcurrentSameSnapshotExactlyOneWins(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	const writers = 16
	var wg sync.WaitGroup
	var codesMu sync.Mutex
	codes := make([]int, writers)
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := call("POST", savedPromptsPath, map[string]any{
				"action": "save", "expected": []savedPrompt{},
				"title": "w" + strconv.Itoa(i), "text": "body-" + strconv.Itoa(i),
			})
			codesMu.Lock()
			codes[i] = rec.Code
			codesMu.Unlock()
		}(i)
	}
	wg.Wait()

	successes, conflicts := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusOK:
			successes++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("concurrent request returned unexpected status %d", code)
		}
	}
	if successes != 1 || conflicts != writers-1 {
		t.Fatalf("successes=%d conflicts=%d, want 1 and %d; codes=%v", successes, conflicts, writers-1, codes)
	}
	items := savedPromptList(t, call)
	if len(items) != 1 {
		t.Fatalf("stored len after race = %d, want exactly 1: %+v", len(items), items)
	}
}
