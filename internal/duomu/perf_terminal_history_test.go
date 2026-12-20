package duomu

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPaneHistoryIdleDoesNotReparse(t *testing.T) {
	s, f, pane := chatServer(t, 0, "claude")
	path := filepath.Join(t.TempDir(), "session.jsonl")
	line := `{"type":"user","message":{"role":"user","content":"a sample request"}}` + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 4000)), 0600); err != nil {
		t.Fatal(err)
	}
	f.panes[pane].log, f.panes[pane].sessionPath = path, true
	before := s.estimatePaneHistoryLines(t.Context(), pane, 80)
	if before <= 0 {
		t.Fatal("initial estimate is empty")
	}
	allocs := testing.AllocsPerRun(5, func() {
		if got := s.estimatePaneHistoryLines(t.Context(), pane, 80); got != before {
			t.Fatalf("unchanged log got %d lines, want %d", got, before)
		}
	})
	t.Logf("unchanged 4000-record source: %.0f allocations per estimate", allocs)
	if allocs > 500 {
		t.Fatalf("idle estimate allocated %.0f times; log was parsed again", allocs)
	}
}

func TestPaneHistorySharesAppendCursorAndInvalidatesReplacedFile(t *testing.T) {
	s, f, pane := chatServer(t, 0, "claude")
	path := filepath.Join(t.TempDir(), "session.jsonl")
	p := f.panes[pane]
	p.log, p.sessionPath = path, true
	record := func(n int) string {
		return `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("a", n) + `"}}` + "\n"
	}
	initial := record(120)
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	first := s.estimatePaneHistoryLines(t.Context(), pane, 80)
	if first == 0 {
		t.Fatal("initial history unavailable")
	}
	var e *paneHistoryEstimate
	for _, estimate := range s.paneHistories.sources {
		e = estimate
	}
	tr := e.tr
	generation, offset := tr.generation, tr.offset
	appendRecord := func(chunk string) {
		t.Helper()
		logFile, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = logFile.WriteString(chunk)
		if err := errors.Join(err, logFile.Close()); err != nil {
			t.Fatal(err)
		}
	}
	entry := record(400)
	appendRecord(entry[:len(entry)-1])
	if got := s.estimatePaneHistoryLines(t.Context(), pane, 80); got != first || tr.offset != offset {
		t.Fatalf("partial record altered the estimate: rows=%d offset=%d", got, tr.offset)
	}
	appendRecord("\n")
	var readers sync.WaitGroup
	for range 12 {
		readers.Go(func() {
			narrow := s.estimatePaneHistoryLines(t.Context(), pane, 50)
			wide := s.estimatePaneHistoryLines(t.Context(), pane, 180)
			if narrow <= wide || wide <= first {
				t.Errorf("width or append was lost: narrow=%d wide=%d initial=%d", narrow, wide, first)
			}
		})
	}
	readers.Wait()
	if len(s.paneHistories.sources) != 1 || e.tr != tr || tr.generation != generation || tr.offset-offset != int64(len(entry)) {
		t.Fatalf("append did not reuse its parser: sources=%d offset delta=%d appended bytes=%d", len(s.paneHistories.sources), tr.offset-offset, len(entry))
	}
	t.Logf("12 viewers shared one parser; complete append advanced %d bytes", tr.offset-offset)

	// This rewrite keeps the inode and first record and grows past the old
	// size, so the committed tail fingerprint has to reject the offset.
	if err := os.WriteFile(path, []byte(initial+record(800)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.estimatePaneHistoryLines(t.Context(), pane, 80); got != 23 {
		t.Fatalf("same-inode rewrite used the old parser state: %d rows", got)
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte(record(1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if got := s.estimatePaneHistoryLines(t.Context(), pane, 80); got != 9 || tr.generation == generation {
		t.Fatalf("replacement retained old transcript: rows=%d generation=%q", got, tr.generation)
	}
}
