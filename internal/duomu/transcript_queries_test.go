package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCompactQueryPreviewWhitespaceAndUnicodeLimit(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"hello\n\n  world\tthere", "hello world there"},
		{"  a   b\t\n c ", "a b c"},
		{"single", "single"},
	} {
		if got := compactQueryPreview(c.in); got != c.want {
			t.Errorf("compactQueryPreview(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	// Exactly 160 runes is kept whole, including multibyte characters.
	exact := strings.Repeat("字", 160)
	if got := compactQueryPreview(exact); got != exact {
		t.Fatalf("160 runes should not be truncated, got %d runes", utf8.RuneCountInString(got))
	}

	// 161 runes cuts to 159 complete runes plus the ellipsis, never mid-rune.
	long := strings.Repeat("字", 161)
	got := compactQueryPreview(long)
	if !utf8.ValidString(got) {
		t.Fatal("truncated preview is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(got); n != 160 {
		t.Fatalf("truncated rune count = %d, want 160", n)
	}
	if !strings.HasSuffix(got, "…") || strings.TrimSuffix(got, "…") != strings.Repeat("字", 159) {
		t.Fatalf("preview = %q, want 159 complete runes followed by ellipsis", got)
	}

	// Four-byte runes must survive the same boundary handling.
	emoji := compactQueryPreview(strings.Repeat("😀", 161))
	if !utf8.ValidString(emoji) || utf8.RuneCountInString(emoji) != 160 || !strings.HasSuffix(emoji, "…") {
		t.Fatalf("emoji truncation broken: valid=%v runes=%d", utf8.ValidString(emoji), utf8.RuneCountInString(emoji))
	}
}

func TestPublicPageKeepsLastFiveUserQuestionsInSparseLog(t *testing.T) {
	tr := newTranscript("", "claude")
	add := func(line string) {
		t.Helper()
		if !tr.line([]byte(line)) {
			t.Fatalf("line failed to parse: %s", line)
		}
	}
	userLine := func(text string) string {
		return fmt.Sprintf(`{"type":"user","message":{"content":%q}}`, text)
	}
	assistantLine := func(id int, text string) string {
		return fmt.Sprintf(`{"type":"assistant","message":{"id":"a%d","content":[{"type":"text","text":%q}]}}`, id, text)
	}

	// Two old questions, then the fifth-most-recent question at index 4,
	// followed by a long sparse stretch of assistant messages.
	add(userLine("old-q0"))
	add(assistantLine(0, "old-a0"))
	add(userLine("old-q1"))
	add(assistantLine(1, "old-a1"))
	add(userLine("recent-q2"))
	for i := range 70 {
		add(assistantLine(100+i, fmt.Sprintf("pad-%d", i)))
	}
	add(userLine("recent-q3"))
	add(assistantLine(200, "a3"))
	add(userLine("recent-q4"))
	add(assistantLine(201, "a4"))
	add(userLine("recent-q5"))
	add(assistantLine(202, "a5"))
	add(userLine("recent-q6"))
	for i := range 18 {
		add(assistantLine(300+i, fmt.Sprintf("tail-%d", i)))
	}

	if len(tr.msgs) != 100 {
		t.Fatalf("fixture parsed to %d messages, want 100", len(tr.msgs))
	}
	all := tr.publicMessages()
	q2 := -1
	for i, m := range all {
		if m.Kind == "user" && m.Text == "recent-q2" {
			q2 = i
		}
	}
	// Precondition: the plain maxMessages=60 tail cut would drop q2.
	if q2 < 0 || q2 >= len(all)-maxMessages {
		t.Fatalf("precondition failed: q2 index=%d, naive cut starts at %d", q2, len(all)-maxMessages)
	}

	page, _ := tr.publicPage()
	var users []string
	for _, m := range page.Messages {
		if m.Kind == "user" {
			users = append(users, m.Text)
		}
	}
	want := []string{"recent-q2", "recent-q3", "recent-q4", "recent-q5", "recent-q6"}
	if !reflect.DeepEqual(users, want) {
		t.Fatalf("page user questions = %v, want %v", users, want)
	}
	if page.Messages[0].Text != "recent-q2" {
		t.Fatalf("page starts at %q, want recent-q2 (the fifth recent question)", page.Messages[0].Text)
	}
	for _, m := range page.Messages {
		if m.Text == "old-q0" || m.Text == "old-q1" {
			t.Fatalf("old question outside the retained five leaked into page: %q", m.Text)
		}
	}
}

func TestReadEarlierQueriesFiltersAndKeepsAtZero(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	wbPrompt := sp.wbAskDeliveryPrompt(
		&Trigger{ID: "t77", Source: wbAskSource, At: time.Now()},
		"private workbench question", wbAskTestRef, false)

	path := filepath.Join(t.TempDir(), "queries.jsonl")
	var log strings.Builder
	writeUser := func(text string) {
		fmt.Fprintf(&log, `{"type":"user","message":{"content":%q}}`+"\n", text)
	}
	writeAssistant := func(id int, text string) {
		fmt.Fprintf(&log, `{"type":"assistant","message":{"id":"m%d","content":[{"type":"text","text":%q}]}}`+"\n", id, text)
	}
	writeUser("first real question") // line 0 starts at byte offset 0
	writeAssistant(1, "answer one")
	log.WriteString(`{"type":"user","isCompactSummary":true,"message":{"content":"compact summary"}}` + "\n")
	writeUser(wbPrompt) // workbench-private envelope: wbHidden
	writeAssistant(2, "private answer")
	writeUser("second real question")
	if err := os.WriteFile(path, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	size, err := fileSize(path)
	if err != nil {
		t.Fatal(err)
	}

	queries, err := readEarlierQueries(context.Background(), path, "claude", size, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 {
		t.Fatalf("queries = %+v, want two real questions", queries)
	}
	if queries[0] != (transcriptQuery{At: 0, Text: "first real question"}) {
		t.Fatalf("first query = %+v, want At=0 preserved", queries[0])
	}
	if queries[1].Text != "second real question" || queries[1].At <= 0 {
		t.Fatalf("second query = %+v, want the later real question", queries[1])
	}
	joined := ""
	for _, q := range queries {
		joined += q.Text + "\n"
	}
	if strings.Contains(joined, "compact summary") || strings.Contains(joined, "private workbench question") {
		t.Fatalf("compact or wbHidden prompt leaked into queries: %s", joined)
	}

	// A log with no real user question yields a non-nil empty slice (JSON []).
	emptyPath := filepath.Join(t.TempDir(), "assistant-only.jsonl")
	if err := os.WriteFile(emptyPath, []byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"only answers"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptySize, err := fileSize(emptyPath)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := readEarlierQueries(context.Background(), emptyPath, "claude", emptySize, true)
	if err != nil {
		t.Fatal(err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty queries = %#v, want non-nil empty slice", empty)
	}
}

func TestWriteEarlierQueriesResponseShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "earlier.jsonl")
	var log strings.Builder
	fmt.Fprintf(&log, `{"type":"user","message":{"content":%q}}`+"\n", "older question one")
	fmt.Fprintf(&log, `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"answer one"}]}}`+"\n")
	fmt.Fprintf(&log, `{"type":"user","message":{"content":%q}}`+"\n", "older question two")
	if err := os.WriteFile(path, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	size, err := fileSize(path)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := sourceGeneration(path, "claude")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("queries=1 returns only queries and generation", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/transcript/earlier?queries=1&before="+fmt.Sprint(size), nil)
		w := httptest.NewRecorder()
		writeEarlier(w, req, path, "claude", size, true)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 2 {
			t.Fatalf("query response keys = %v, want exactly queries and generation", mapsKeys(keys))
		}
		if _, ok := keys["queries"]; !ok {
			t.Fatal("response missing queries")
		}
		if _, ok := keys["generation"]; !ok {
			t.Fatal("response missing generation")
		}
		if _, ok := keys["messages"]; ok {
			t.Fatal("queries=1 response must not carry messages")
		}
		var page transcriptQueryPage
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Generation != generation || len(page.Queries) != 2 {
			t.Fatalf("query page = %+v, generation=%q", page, generation)
		}
		if page.Queries[0].At != 0 || page.Queries[0].Text != "older question one" {
			t.Fatalf("first query = %+v, want at=0 first question", page.Queries[0])
		}
	})

	t.Run("ordinary request still returns messages", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/transcript/earlier?before="+fmt.Sprint(size), nil)
		w := httptest.NewRecorder()
		writeEarlier(w, req, path, "claude", size, true)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["messages"]; !ok {
			t.Fatalf("ordinary earlier response missing messages: %s", w.Body.String())
		}
		var page transcriptPage
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) == 0 {
			t.Fatal("ordinary earlier page carried no messages")
		}
	})

	t.Run("stale generation returns conflict without an index", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/transcript/earlier?queries=1&generation=stale&before="+fmt.Sprint(size), nil)
		w := httptest.NewRecorder()
		writeEarlier(w, req, path, "claude", size, true)
		if w.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), `"queries"`) {
			t.Fatalf("stale response must not carry an index: %s", w.Body.String())
		}
	})

	t.Run("no questions encodes empty queries as array", func(t *testing.T) {
		emptyPath := filepath.Join(t.TempDir(), "assistant-only.jsonl")
		if err := os.WriteFile(emptyPath, []byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"x"}]}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		emptySize, err := fileSize(emptyPath)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/transcript/earlier?queries=1", nil)
		w := httptest.NewRecorder()
		writeEarlier(w, req, emptyPath, "claude", emptySize, true)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"queries":[]`) {
			t.Fatalf("empty queries must encode as [], got %s", w.Body.String())
		}
	})
}

func TestWriteEarlierMissingTranscriptKeepsGenerationConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.jsonl")
	req := httptest.NewRequest(http.MethodGet, "/api/transcript/earlier?generation=old&before=1", nil)
	w := httptest.NewRecorder()
	writeEarlier(w, req, path, "claude", 1, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("missing transcript with stale generation = %d %s, want 409", w.Code, w.Body.String())
	}
}

func fileSize(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func mapsKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func TestTranscriptPageCountsVisibleTextAcrossFoldedTools(t *testing.T) {
	tr := newTranscript("", "codex")
	for i := range maxMessages + 5 {
		tr.lineAt = int64(i + 1)
		tr.add(&Message{Kind: "assistant", Text: "Earlier answer"})
	}
	for i := range maxMessages + 20 {
		tr.lineAt = int64(maxMessages + 6 + i)
		tr.add(&Message{Kind: "tool", Name: "Read"})
	}
	tr.add(&Message{Kind: "assistant", Text: " \n "})
	tr.add(&Message{Kind: "assistant", Text: "Final answer"})
	page, base := tr.publicPage()
	if base != 6 || page.Earlier != 7 || len(page.Messages) != maxMessages*2+21 ||
		page.Messages[0].Text != "Earlier answer" || page.Messages[len(page.Messages)-1].Text != "Final answer" {
		t.Fatalf("folded tail displaced visible prose: base=%d earlier=%d rows=%d", base, page.Earlier, len(page.Messages))
	}

	for range maxTailTurnMessages {
		tr.add(&Message{Kind: "tool", Name: "Read"})
	}
	if latest, _ := tr.publicPage(); len(latest.Messages) != maxTailTurnMessages {
		t.Fatalf("tool-only tail exceeded its bound: %d", len(latest.Messages))
	}
}
