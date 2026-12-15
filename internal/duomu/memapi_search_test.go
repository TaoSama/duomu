package duomu

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeMemNote creates a memory file under the test Super's memory root.
func writeMemNote(t *testing.T, sp *Super, rel, body string) {
	t.Helper()
	path := filepath.Join(sp.memDir(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeDreamNote(t *testing.T, sp *Super, name, body string) {
	t.Helper()
	path := filepath.Join(sp.routerDir(), "dreams", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMemorySearchFTSSnippetOnlyAndFullText(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	writeMemNote(t, sp, "notes/zeta.md", "# Zeta 笔记\n\n记录 zeta7781 调优参数与结论。\n")
	writeDreamNote(t, sp, "2026-11-01-0400.md", "# Dream\n\n归档 zeta7781 的旧方案。\n")

	files, dreams, totalFiles, totalHits, truncated := sp.memorySearchFTS("zeta7781", 60, false)
	if truncated || totalFiles != 2 || totalHits != 2 {
		t.Fatalf("totals = files %d, hits %d, truncated %v (want 2 files, 2 hits; dream hits count toward total_hits)", totalFiles, totalHits, truncated)
	}
	if len(files) != 1 || len(dreams) != 1 {
		t.Fatalf("buckets = files %+v dreams %+v", files, dreams)
	}
	note := files[0]
	if note.Name != "notes/zeta.md" || !note.SummaryOnly || note.Text != "" || note.Snippet == "" || note.Hits < 1 {
		t.Fatalf("summary-only note = %+v", note)
	}
	dream := dreams[0]
	if dream.Name != "2026-11-01-0400.md" || !dream.SummaryOnly || dream.Text != "" || dream.Snippet == "" {
		t.Fatalf("summary-only dream = %+v", dream)
	}

	// Full-text opt-in returns bodies and flips SummaryOnly off.
	fullFiles, fullDreams, _, _, _ := sp.memorySearchFTS("zeta7781", 60, true)
	if len(fullFiles) != 1 || fullFiles[0].SummaryOnly || fullFiles[0].Text == "" {
		t.Fatalf("include_text files = %+v", fullFiles)
	}
	if len(fullDreams) != 1 || fullDreams[0].SummaryOnly || fullDreams[0].Text == "" {
		t.Fatalf("include_text dreams = %+v", fullDreams)
	}

	// Empty and unmatched queries stay empty.
	if f, d, n, _, _ := sp.memorySearchFTS("  ", 60, false); len(f) != 0 || len(d) != 0 || n != 0 {
		t.Fatalf("blank query = %+v %+v %d", f, d, n)
	}
	if f, d, n, _, _ := sp.memorySearchFTS("no-such-token-998877", 60, false); len(f) != 0 || len(d) != 0 || n != 0 {
		t.Fatalf("unmatched query = %+v %+v %d", f, d, n)
	}
}

func TestMemorySearchFTSLimitAndDoneOrder(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	writeMemNote(t, sp, "tasks/active.md", "# 进行中\n\nomega4125 正在推进。\n")
	writeMemNote(t, sp, "tasks/done/old.md", "# 已归档\n\nomega4125 历史结论。\n")
	writeMemNote(t, sp, "notes/extra.md", "# 笔记\n\nomega4125 旁证材料。\n")
	// Equal BM25 ties break on index mtime (newest first): make the active
	// task unambiguously newest so ranking is deterministic.
	now := time.Now()
	if err := os.Chtimes(filepath.Join(sp.memDir(), "tasks", "active.md"), now, now); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(sp.memDir(), "notes", "extra.md"), now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(sp.memDir(), "tasks", "done", "old.md"), now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// limit=1 keeps the newest active note and reports truncation.
	files, _, totalFiles, _, truncated := sp.memorySearchFTS("omega4125", 1, false)
	if totalFiles != 3 || len(files) != 1 || !truncated {
		t.Fatalf("limit bucket = %+v total %d truncated %v", files, totalFiles, truncated)
	}
	if files[0].Name != "tasks/active.md" {
		t.Fatalf("newest active task should rank first, got %q", files[0].Name)
	}
}

func TestSuperMemorySearchRoute(t *testing.T) {
	t.Parallel()

	sp, _, call := newPendingTestEnv(t)
	writeMemNote(t, sp, "instructions.md", "# 指令\n\nkappa3399 是固定检索词。\n")

	rec := call("GET", "/api/super/memory/search?q=kappa3399&limit=60", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body)
	}
	var out struct {
		Query      string    `json:"query"`
		Files      []memFile `json:"files"`
		Dreams     []memFile `json:"dreams"`
		TotalFiles int       `json:"total_files"`
		TotalHits  int       `json:"total_hits"`
		Truncated  bool      `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Query != "kappa3399" || out.TotalFiles != 1 || len(out.Files) != 1 || out.TotalHits < 1 {
		t.Fatalf("payload = %s", rec.Body)
	}
	if !out.Files[0].SummaryOnly || out.Files[0].Text != "" || out.Files[0].Snippet == "" {
		t.Fatalf("default response must be snippet-only: %+v", out.Files[0])
	}

	// include_text=1 opts into full bodies through the HTTP layer.
	full := call("GET", "/api/super/memory/search?q=kappa3399&include_text=1", nil)
	var fullOut struct {
		Files []memFile `json:"files"`
	}
	if err := json.Unmarshal(full.Body.Bytes(), &fullOut); err != nil || len(fullOut.Files) != 1 {
		t.Fatalf("full payload = %s", full.Body)
	}
	if fullOut.Files[0].SummaryOnly || fullOut.Files[0].Text == "" {
		t.Fatalf("include_text response = %+v", fullOut.Files[0])
	}

	empty := call("GET", "/api/super/memory/search?q=", nil)
	var emptyOut struct {
		Files []memFile `json:"files"`
	}
	if err := json.Unmarshal(empty.Body.Bytes(), &emptyOut); err != nil || len(emptyOut.Files) != 0 {
		t.Fatalf("empty query payload = %s", empty.Body)
	}
}

func TestMemorySearchFTSPrefixFallbackAndNilGuard(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	writeMemNote(t, sp, "notes/zeta.md", "# Zeta\n\nthe zeta7781 tuning parameters.\n")

	// A partial Latin prefix that strict tokenization cannot match still
	// resolves through the FTS5 prefix expansion.
	files, _, totalFiles, totalHits, _ := sp.memorySearchFTS("zet", 60, false)
	if totalFiles != 1 || len(files) != 1 || totalHits < 1 {
		t.Fatalf("prefix fallback should recall zeta7781, got files=%+v total=%d hits=%d", files, totalFiles, totalHits)
	}

	// A nil/closed Super must return empty results without panicking.
	var nilSp *Super
	if f, d, n, _, _ := nilSp.memorySearchFTS("anything", 60, false); len(f) != 0 || len(d) != 0 || n != 0 {
		t.Fatalf("nil Super must yield empty results, got %+v %+v %d", f, d, n)
	}
	noDB := &Super{dir: t.TempDir()}
	if f, d, n, _, _ := noDB.memorySearchFTS("anything", 60, false); len(f) != 0 || len(d) != 0 || n != 0 {
		t.Fatalf("db-less Super must yield empty results, got %+v %+v %d", f, d, n)
	}
}
