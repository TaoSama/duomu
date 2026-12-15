package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCLISearchRegistrationAndHelp(t *testing.T) {
	t.Parallel()

	if cliCommands["search"] == nil {
		t.Fatalf("expected 'search' command registered in cliCommands")
	}
	if !strings.Contains(serveUsageHeader, "collie search ") || !strings.Contains(serveUsageHeader, "|search|") {
		t.Fatalf("top-level usage header missing search command:\n%s", serveUsageHeader)
	}

	if _, err := parseSearch([]string{"--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("parseSearch(--help) err = %v, want flag.ErrHelp", err)
	}
	called := false
	var out bytes.Buffer
	err := runSearchCLI([]string{"-h"}, func(method, path string, body any) ([]byte, error) {
		called = true
		return nil, nil
	}, &out)
	if err != nil {
		t.Fatalf("runSearchCLI(-h) err = %v, want nil", err)
	}
	if called {
		t.Fatalf("runSearchCLI(-h) must not call server")
	}

	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"README.md", "README.zh-CN.md"} {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !strings.Contains(string(body), "collie search ") {
			t.Fatalf("%s CLI reference missing collie search", rel)
		}
	}
}

func TestParseSearchCLI(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		args       []string
		wantPath   string
		wantScope  string
		wantThread string
		wantLimit  int
		wantJSON   bool
	}{
		{
			name:      "default scope all and limit 10",
			args:      []string{"v2026.1208"},
			wantPath:  "/api/super/search?limit=10&q=v2026.1208&scope=all",
			wantScope: searchScopeAll,
			wantLimit: defaultCLISearchLimit,
		},
		{
			name:      "multi-word CJK query with trailing flags",
			args:      []string{"分页", "回归", "--scope", "MEMORY", "--limit", "5", "--json"},
			wantPath:  "/api/super/search?limit=5&q=%E5%88%86%E9%A1%B5+%E5%9B%9E%E5%BD%92&scope=memory",
			wantScope: searchScopeMemory,
			wantLimit: 5,
			wantJSON:  true,
		},
		{
			name:       "thread without scope defaults to chat",
			args:       []string{"--thread", "github:org/repo#12", "timeout"},
			wantPath:   "/api/super/search?limit=10&q=timeout&scope=chat&thread=github%3Aorg%2Frepo%2312",
			wantScope:  searchScopeChat,
			wantThread: "github:org/repo#12",
			wantLimit:  defaultCLISearchLimit,
		},
		{
			name:       "explicit scope with thread preserves scope",
			args:       []string{"--scope", "all", "--thread", "chat:main", "release"},
			wantPath:   "/api/super/search?limit=10&q=release&scope=all&thread=chat%3Amain",
			wantScope:  searchScopeAll,
			wantThread: "chat:main",
			wantLimit:  defaultCLISearchLimit,
		},
		{
			name:      "worker scope with cursor",
			args:      []string{"--scope=worker", "--limit=20", "--cursor", "bzoxMA", "auth"},
			wantPath:  "/api/super/search?cursor=bzoxMA&limit=20&q=auth&scope=worker",
			wantScope: searchScopeWorker,
			wantLimit: 20,
		},
		{
			name:      "topic scope",
			args:      []string{"--scope", "topic", "风格迁移"},
			wantPath:  "/api/super/search?limit=10&q=%E9%A3%8E%E6%A0%BC%E8%BF%81%E7%A7%BB&scope=topic",
			wantScope: searchScopeTopic,
			wantLimit: defaultCLISearchLimit,
		},
		{
			name:      "file scope",
			args:      []string{"--scope", "file", "report.html"},
			wantPath:  "/api/super/search?limit=10&q=report.html&scope=file",
			wantScope: searchScopeFile,
			wantLimit: defaultCLISearchLimit,
		},
		{
			name:      "dash token inside positional query",
			args:      []string{"go", "test", "-race", "--limit", "3"},
			wantPath:  "/api/super/search?limit=3&q=go+test+-race&scope=all",
			wantScope: searchScopeAll,
			wantLimit: 3,
		},
		{
			name:      "double-dash allows leading hyphen query",
			args:      []string{"--limit", "4", "--", "-race"},
			wantPath:  "/api/super/search?limit=4&q=-race&scope=all",
			wantScope: searchScopeAll,
			wantLimit: 4,
		},
		{
			name:      "double-dash allows literal long flag token in query",
			args:      []string{"--", "demo", "--limti", "3"},
			wantPath:  "/api/super/search?limit=10&q=demo+--limti+3&scope=all",
			wantScope: searchScopeAll,
			wantLimit: defaultCLISearchLimit,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSearch(tc.args)
			if err != nil {
				t.Fatalf("parseSearch(%v) error: %v", tc.args, err)
			}
			if got.Path != tc.wantPath {
				t.Fatalf("parseSearch(%v).Path = %q, want %q", tc.args, got.Path, tc.wantPath)
			}
			if got.Scope != tc.wantScope || got.Thread != tc.wantThread || got.Limit != tc.wantLimit || got.JSON != tc.wantJSON {
				t.Fatalf("parseSearch(%v) = %+v, want scope=%q thread=%q limit=%d json=%v",
					tc.args, got, tc.wantScope, tc.wantThread, tc.wantLimit, tc.wantJSON)
			}
		})
	}

	badCases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{"empty args", nil, "usage: collie search"},
		{"flags only", []string{"--scope", "memory", "--limit", "5"}, "usage: collie search"},
		{"whitespace query", []string{"   \t  "}, "usage: collie search"},
		{"invalid scope", []string{"--scope", "bogus", "foo"}, "invalid --scope"},
		{"empty explicit scope", []string{"--scope=", "foo"}, "invalid --scope"},
		{"limit zero", []string{"--limit", "0", "foo"}, "--limit must be between 1 and"},
		{"limit negative", []string{"--limit", "-2", "foo"}, "--limit must be between 1 and"},
		{"limit over max", []string{"--limit", fmt.Sprintf("%d", maxSearchLimit+1), "foo"}, "--limit must be between 1 and"},
		{"unknown leading flag", []string{"--bogus", "foo"}, "flag provided but not defined"},
		{"unknown trailing long flag", []string{"demo", "--limti", "3"}, "flag provided but not defined"},
		{"thread with worker scope", []string{"--scope", "worker", "--thread", "chat:main", "foo"}, "--thread can only be used"},
	}
	for _, tc := range badCases {
		t.Run("bad/"+tc.name, func(t *testing.T) {
			got, err := parseSearch(tc.args)
			if err == nil {
				t.Fatalf("parseSearch(%v) = %+v, want error containing %q", tc.args, got, tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("parseSearch(%v) err = %q, want substring %q", tc.args, err.Error(), tc.wantSub)
			}
		})
	}
}

func TestFormatSearchResultAllKindsAndEdgeCases(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("CST", 8*3600)
	ts := func(day, hour, min int) time.Time {
		return time.Date(2026, 12, day, hour, min, 0, 0, loc)
	}
	longSnippet := "第一行摘要\n第二行详情 " + strings.Repeat("甲乙丙丁", 40)

	res := SearchResult{
		Query:      "release",
		Scope:      searchScopeAll,
		Total:      12,
		HasMore:    true,
		NextCursor: "bzoxMA",
		Results: []SearchHit{
			{
				ID:      "e412",
				Kind:    searchKindEntry,
				Role:    "user",
				At:      ts(7, 22, 45),
				Topic:   "发版检查",
				Thread:  mainThread,
				Snippet: longSnippet,
			},
			{
				ID:      "e380",
				Kind:    "",
				Role:    "collie",
				At:      ts(6, 14, 10),
				Thread:  "github:org/repo#12",
				Snippet: "PR #12 review summary posted.",
			},
			{
				ID:      "fix-auth",
				Kind:    searchKindWorker,
				Title:   "fix-auth",
				At:      ts(5, 18, 30),
				Route:   json.RawMessage(`{"scope":"worker","worker":"fix-auth","status":"done","thread":"chat:main"}`),
				Snippet: "Fixed token refresh race and passed tests.",
			},
			{
				ID:      "notes/release.md",
				Kind:    searchKindMemory,
				Title:   "Release Checklist",
				At:      ts(4, 9, 0),
				Snippet: "Run go test -race before tagging release.",
			},
			{
				ID:      "dreams/2026-12-01-0400.md",
				Kind:    searchKindDream,
				Title:   "2026-12-01 Dream",
				At:      ts(1, 4, 0),
				Snippet: "Archived 3 finished tasks and trimmed old logs.",
			},
			{
				ID:      "风格迁移专题",
				Kind:    searchKindTopic,
				Title:   "风格迁移专题",
				Thread:  mainThread,
				At:      ts(3, 11, 20),
				Snippet: "风格迁移专题",
			},
			{
				ID:      "~/code/app/report.html",
				Kind:    searchKindFile,
				Title:   "report.html",
				At:      ts(2, 16, 5),
				Snippet: "~/code/app/report.html",
			},
		},
	}

	got := formatSearchResult(res, "")
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 9 {
		t.Fatalf("expected 9 lines (header + 7 hits + footer), got %d:\n%s", len(lines), got)
	}
	if lines[0] != "Found 12 matches (showing 7, scope=all):" {
		t.Fatalf("header = %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "1. [entry] 2026-12-07 22:45 e412 (user · 发版检查) — 第一行摘要 第二行详情 ") {
		t.Fatalf("hit 1 unexpected: %q", lines[1])
	}
	if strings.Contains(lines[1], "chat:main") || !strings.HasSuffix(lines[1], "…") || !utf8.ValidString(lines[1]) {
		t.Fatalf("hit 1 should omit chat:main and clip cleanly: %q", lines[1])
	}
	if lines[2] != "2. [entry] 2026-12-06 14:10 e380 (collie · github:org/repo#12) — PR #12 review summary posted." {
		t.Fatalf("hit 2 unexpected: %q", lines[2])
	}
	if lines[3] != "3. [worker] 2026-12-05 18:30 fix-auth (done) — Fixed token refresh race and passed tests." {
		t.Fatalf("hit 3 unexpected: %q", lines[3])
	}
	if lines[4] != "4. [memory] 2026-12-04 09:00 notes/release.md — Run go test -race before tagging release." {
		t.Fatalf("hit 4 unexpected: %q", lines[4])
	}
	if lines[5] != "5. [dream] 2026-12-01 04:00 dreams/2026-12-01-0400.md — Archived 3 finished tasks and trimmed old logs." {
		t.Fatalf("hit 5 unexpected: %q", lines[5])
	}
	if lines[6] != "6. [topic] 2026-12-03 11:20 风格迁移专题 (chat:main)" {
		t.Fatalf("hit 6 unexpected: %q", lines[6])
	}
	if lines[7] != "7. [file] 2026-12-02 16:05 ~/code/app/report.html" {
		t.Fatalf("hit 7 unexpected: %q", lines[7])
	}
	if lines[8] != "... more results available (use --cursor bzoxMA)" {
		t.Fatalf("footer = %q", lines[8])
	}

	if empty := formatSearchResult(SearchResult{Query: "nope", Scope: searchScopeAll}, ""); empty != "No matches for \"nope\" (scope=all).\n" {
		t.Fatalf("empty default = %q", empty)
	}
	if empty := formatSearchResult(SearchResult{Query: "nope", Scope: searchScopeChat}, "github:org/repo#9"); empty != "No matches for \"nope\" (scope=chat, thread=github:org/repo#9).\n" {
		t.Fatalf("empty thread = %q", empty)
	}
}

func TestRunSearchCLIJSONPaneAndErrors(t *testing.T) {
	t.Parallel()

	rawJSON := `{"query":"alpha","results":[],"total":0,"has_more":false,"scope":"all"}`
	var gotPath string
	var out bytes.Buffer
	err := runSearchCLIWithPane([]string{"--json", "alpha"}, "pane-42", func(method, path string, body any) ([]byte, error) {
		if method != http.MethodGet || body != nil {
			t.Fatalf("unexpected call(%q, %q, %v)", method, path, body)
		}
		gotPath = path
		return []byte(rawJSON), nil
	}, &out)
	if err != nil {
		t.Fatalf("runSearchCLI --json error: %v", err)
	}
	if gotPath != "/api/super/search?limit=10&q=alpha&scope=all&pane=pane-42" {
		t.Fatalf("called path = %q", gotPath)
	}
	if out.String() != rawJSON+"\n" {
		t.Fatalf("--json output = %q, want %q", out.String(), rawJSON+"\n")
	}

	errBoom := errors.New("collie server unreachable: dial refused")
	if err := runSearchCLI([]string{"alpha"}, func(method, path string, body any) ([]byte, error) {
		return nil, errBoom
	}, &bytes.Buffer{}); !errors.Is(err, errBoom) {
		t.Fatalf("transport error = %v, want %v", err, errBoom)
	}

	if err := runSearchCLI([]string{"alpha"}, func(method, path string, body any) ([]byte, error) {
		return []byte("not-json"), nil
	}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "decode search response") {
		t.Fatalf("bad json err = %v, want decode search response error", err)
	}
}

func TestCLISearchEndToEndAgainstServer(t *testing.T) {
	t.Parallel()

	sp, _, call := newPendingTestEnv(t)
	sp.ensureMemory()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)

	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Topic:  "搜索接入",
			Text:   "Confirmed needle9921 summary in main chat.",
			Files:  []replyFile{{Name: "needle9921-summary.md", Path: "/tmp/reports/needle9921-summary.md"}},
			At:     now.Add(-2 * time.Hour),
		},
		&Entry{
			ID:     sp.st.nextID("e"),
			Role:   "user",
			Thread: "github:org/repo#42",
			Text:   "PR #42 discussion about needle9921 regression.",
			At:     now.Add(-1 * time.Hour),
		},
	)
	sp.st.Workers["wk-archived-9921"] = &Worker{
		Name:       "wk-archived-9921",
		Kind:       "claude",
		Thread:     mainThread,
		Status:     "done",
		Ended:      true,
		Task:       "Audit needle9921 archival flow",
		LastReport: "needle9921 archival verified.",
		CreatedAt:  now.Add(-48 * time.Hour),
		ReportAt:   now.Add(-36 * time.Hour),
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	notesDir := filepath.Join(sp.memDir(), "notes")
	dreamsDir := filepath.Join(sp.routerDir(), "dreams")
	if err := os.MkdirAll(notesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dreamsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notesDir, "search-check.md"), []byte("# Search Check\n\nRemember needle9921 note.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dreamsDir, "2026-12-01-0400.md"), []byte("# Dream\n\nConsolidated needle9921 dream entry.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cliCallStub := func(method, path string, body any) ([]byte, error) {
		rec := call(method, path, body)
		if rec.Code >= 300 {
			return nil, fmt.Errorf("HTTP %d: %s", rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		return rec.Body.Bytes(), nil
	}

	// 1. Default scope=all finds entry, worker, memory, dream, file.
	var allOut bytes.Buffer
	if err := runSearchCLI([]string{"needle9921"}, cliCallStub, &allOut); err != nil {
		t.Fatalf("runSearchCLI all: %v", err)
	}
	allTxt := allOut.String()
	for _, want := range []string{"[entry]", "[worker]", "wk-archived-9921", "[memory]", "notes/search-check.md", "[dream]", "dreams/2026-12-01-0400.md", "[file]"} {
		if !strings.Contains(allTxt, want) {
			t.Fatalf("default scope=all output missing %q:\n%s", want, allTxt)
		}
	}

	// 2. --thread filters strictly to that chat thread (auto scope=chat).
	var threadOut bytes.Buffer
	if err := runSearchCLI([]string{"--thread", "github:org/repo#42", "needle9921"}, cliCallStub, &threadOut); err != nil {
		t.Fatalf("runSearchCLI --thread: %v", err)
	}
	threadTxt := threadOut.String()
	if !strings.Contains(threadTxt, "Found 1 match (scope=chat, thread=github:org/repo#42):") ||
		!strings.Contains(threadTxt, "PR #42 discussion about needle9921") {
		t.Fatalf("--thread output unexpected:\n%s", threadTxt)
	}
	if strings.Contains(threadTxt, "main chat") || strings.Contains(threadTxt, "[worker]") || strings.Contains(threadTxt, "[memory]") {
		t.Fatalf("--thread leaked other threads or non-chat scopes:\n%s", threadTxt)
	}

	// 3. --limit + --cursor pagination works end-to-end.
	var p1JSON bytes.Buffer
	if err := runSearchCLI([]string{"--limit", "2", "--json", "needle9921"}, cliCallStub, &p1JSON); err != nil {
		t.Fatalf("runSearchCLI page1 --json: %v", err)
	}
	var p1 SearchResult
	if err := json.Unmarshal(p1JSON.Bytes(), &p1); err != nil {
		t.Fatalf("decode page1 json: %v", err)
	}
	if len(p1.Results) != 2 || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("page1 unexpected: %+v", p1)
	}
	var p2JSON bytes.Buffer
	if err := runSearchCLI([]string{"--limit", "2", "--cursor", p1.NextCursor, "--json", "needle9921"}, cliCallStub, &p2JSON); err != nil {
		t.Fatalf("runSearchCLI page2 --json: %v", err)
	}
	var p2 SearchResult
	if err := json.Unmarshal(p2JSON.Bytes(), &p2); err != nil {
		t.Fatalf("decode page2 json: %v", err)
	}
	if len(p2.Results) == 0 {
		t.Fatalf("page2 returned no results: %+v", p2)
	}
	p1IDs := map[string]bool{p1.Results[0].Kind + ":" + p1.Results[0].ID: true, p1.Results[1].Kind + ":" + p1.Results[1].ID: true}
	for _, h := range p2.Results {
		if p1IDs[h.Kind+":"+h.ID] {
			t.Fatalf("page2 repeated hit %s:%s from page1", h.Kind, h.ID)
		}
	}

	// 4. Empty result prints concise message.
	var emptyOut bytes.Buffer
	if err := runSearchCLI([]string{"no-such-needle-zzz"}, cliCallStub, &emptyOut); err != nil {
		t.Fatalf("runSearchCLI empty: %v", err)
	}
	if emptyOut.String() != "No matches for \"no-such-needle-zzz\" (scope=all).\n" {
		t.Fatalf("empty output = %q", emptyOut.String())
	}
}
