package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TaoSama/duomu/web"
)

func promptHistoryItems(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder) []string {
	t.Helper()
	rec := call("GET", "/api/super/prompt-history", nil)
	if rec.Code != 200 {
		t.Fatalf("GET prompt history: status %d, body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Items
}

func postPrompt(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder, text string) []string {
	t.Helper()
	rec := call("POST", "/api/super/prompt-history", map[string]any{"text": text})
	if rec.Code != 200 {
		t.Fatalf("POST prompt history (%q): status %d, body %s", text, rec.Code, rec.Body.String())
	}
	var got struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Items
}

func TestPromptHistoryEmpty(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	rec := call("GET", "/api/super/prompt-history", nil)
	if rec.Code != 200 {
		t.Fatalf("GET prompt history: status %d", rec.Code)
	}
	// An empty history is an explicit JSON array, not null.
	if got := rec.Body.String(); got != `{"items":[]}`+"\n" {
		t.Fatalf("empty history body = %q, want {\"items\":[]}", got)
	}
	if items := promptHistoryItems(t, call); len(items) != 0 {
		t.Fatalf("fresh history = %v, want empty", items)
	}
}

// The service worker precaches every local script referenced by index.html.
func TestPromptHistoryInServiceWorkerShell(t *testing.T) {
	page, err := web.FS.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(shellFiles(page), "/app-prompt-history.js") {
		t.Fatalf("shellFiles missing /app-prompt-history.js: %v", shellFiles(page))
	}
}
func TestPromptHistoryAppendOrderAndDedup(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	postPrompt(t, call, "first")
	postPrompt(t, call, "second")
	if got := postPrompt(t, call, "second"); len(got) != 2 || got[0] != "second" || got[1] != "first" {
		t.Fatalf("consecutive duplicate kept: %v", got)
	}
	// The same prompt after a different one is not a consecutive duplicate.
	if got := postPrompt(t, call, "first"); len(got) != 3 || got[0] != "first" {
		t.Fatalf("non-consecutive repeat dropped: %v", got)
	}
	// Surrounding whitespace is normalized before the dedup check.
	if got := postPrompt(t, call, "  first\n"); len(got) != 3 || got[0] != "first" {
		t.Fatalf("trimmed repeat not deduped: %v", got)
	}
}

func TestPromptHistoryRejectsEmpty(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	for _, text := range []string{"", "   ", "\n\t"} {
		rec := call("POST", "/api/super/prompt-history", map[string]any{"text": text})
		if rec.Code != 400 {
			t.Fatalf("POST %q: status %d, want 400", text, rec.Code)
		}
	}
	if items := promptHistoryItems(t, call); len(items) != 0 {
		t.Fatalf("empty prompts were stored: %v", items)
	}
}

func TestPromptHistoryCapsAtHundred(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	for i := range maxPromptHistoryEntries + 5 {
		postPrompt(t, call, "prompt-"+itoaTest(i))
	}
	items := promptHistoryItems(t, call)
	if len(items) != maxPromptHistoryEntries {
		t.Fatalf("len = %d, want %d", len(items), maxPromptHistoryEntries)
	}
	if items[0] != "prompt-104" || items[99] != "prompt-5" {
		t.Fatalf("eviction order wrong: first=%q last=%q", items[0], items[99])
	}
	// The cap is enforced on disk too, not just on the HTTP response.
	raw, err := sp.loadPromptHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != maxPromptHistoryEntries {
		t.Fatalf("stored len = %d, want %d", len(raw), maxPromptHistoryEntries)
	}
}

func TestPromptHistoryRuneCap(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	long := strings.Repeat("界", maxPromptHistoryRunes+50)
	items := postPrompt(t, call, long)
	if len([]rune(items[0])) != maxPromptHistoryRunes {
		t.Fatalf("stored runes = %d, want %d", len([]rune(items[0])), maxPromptHistoryRunes)
	}
}

func TestPromptHistoryPersistsAcrossRestart(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	postPrompt(t, call, "survives")
	postPrompt(t, call, "restart")

	// A settings save rewrites its own kv row without touching prompt history.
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
	items, err := sp2.loadPromptHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0] != "restart" || items[1] != "survives" {
		t.Fatalf("reloaded history = %v", items)
	}

	// A second connection on the same database file sees the committed row.
	reopened, err := openDB(sp.dir + "/herd.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	sp3 := &Super{db: reopened}
	items, err = sp3.loadPromptHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0] != "restart" {
		t.Fatalf("history through second connection = %v", items)
	}
}

func TestPromptHistoryReadFailureDoesNotOverwrite(t *testing.T) {
	_, db, call := newPendingTestEnv(t)
	postPrompt(t, call, "keep-me")
	corrupt := "{not-json"
	if _, err := db.Exec(`UPDATE kv SET v=? WHERE k=?`, corrupt, promptHistoryKVKey); err != nil {
		t.Fatal(err)
	}
	if rec := call("GET", "/api/super/prompt-history", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET with an unreadable row returned %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if rec := call("POST", "/api/super/prompt-history", map[string]any{"text": "replacement"}); rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST with an unreadable row returned %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, promptHistoryKVKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != corrupt {
		t.Fatalf("a failed read was overwritten with %q, want the original %q", raw, corrupt)
	}
}

func TestPromptHistoryConcurrentAppends(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	const writers, perWriter = 8, 20
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter)
	for w := range writers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range perWriter {
				rec := call("POST", "/api/super/prompt-history", map[string]any{
					"text": "w" + itoaTest(w) + "-" + itoaTest(i),
				})
				if rec.Code != 200 {
					errs <- errHTTP{rec.Code, rec.Body.String()}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	items := promptHistoryItems(t, call)
	if len(items) != maxPromptHistoryEntries {
		t.Fatalf("len after concurrent writes = %d, want %d", len(items), maxPromptHistoryEntries)
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item] {
			t.Fatalf("duplicate stored entry: %q", item)
		}
		seen[item] = true
	}
}

type errHTTP struct {
	code int
	body string
}

func (e errHTTP) Error() string { return "HTTP " + itoaTest(e.code) + ": " + e.body }

// itoaTest avoids pulling in strconv just for fixture labels.
func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
