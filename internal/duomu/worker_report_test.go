package duomu

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestWorkerReportClassifiesBlockedVsRoutine(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	sp.mu.Lock()
	sp.st.Workers["w-one"] = &Worker{Name: "w-one", Kind: "codex", Thread: mainThread}
	sp.mu.Unlock()

	cases := []struct {
		text     string
		wantTone string
	}{
		{text: "step 1 done, running tests", wantTone: "done"},
		{text: "BLOCKED: need prod key · tried: local mock · I'd pick: issue key", wantTone: "blocked"},
		{text: "  blocked：需要人工确认是否继续", wantTone: "blocked"},
		{text: "BLOCKED : awaiting approval", wantTone: "blocked"},
		{text: "unblocked after retrying with fresh token", wantTone: "done"},
		{text: "resolved previous BLOCKED: item and passed checks", wantTone: "done"},
	}

	for _, tc := range cases {
		if err := sp.Report(t.Context(), "w-one", tc.text); err != nil {
			t.Fatalf("Report(%q): %v", tc.text, err)
		}
		sp.mu.Lock()
		last := sp.st.Entries[len(sp.st.Entries)-1]
		sp.mu.Unlock()
		if last.Role != "event" || last.Ref != "w-one" {
			t.Fatalf("Report(%q): unexpected entry role=%q ref=%q", tc.text, last.Role, last.Ref)
		}
		if last.Tone != tc.wantTone {
			t.Fatalf("Report(%q): tone=%q, want %q (text=%q)", tc.text, last.Tone, tc.wantTone, last.Text)
		}
		if !strings.HasPrefix(last.Text, "w-one 回报：") {
			t.Fatalf("Report(%q): text=%q missing report prefix", tc.text, last.Text)
		}
	}

	// Verify persisted tone classification survives reload from SQLite.
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	var gotTones []string
	for _, e := range reloaded.Entries {
		if e.Role == "event" && e.Ref == "w-one" {
			gotTones = append(gotTones, e.Tone)
		}
	}
	if len(gotTones) != len(cases) {
		t.Fatalf("reloaded %d entries, want %d", len(gotTones), len(cases))
	}
	for i, tc := range cases {
		if gotTones[i] != tc.wantTone {
			t.Fatalf("reloaded entry[%d] tone=%q, want %q", i, gotTones[i], tc.wantTone)
		}
	}
}

func TestWorkerReportConcurrentClassification(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	const workers = 6
	sp.mu.Lock()
	for i := range workers {
		name := fmt.Sprintf("w-%d", i)
		sp.st.Workers[name] = &Worker{Name: name, Kind: "codex", Thread: mainThread}
	}
	sp.mu.Unlock()

	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := range workers {
		name := fmt.Sprintf("w-%d", i)
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := sp.Report(t.Context(), name, "milestone done"); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := sp.Report(t.Context(), name, "BLOCKED: need human decision"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Report error: %v", err)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	doneCount, blockedCount := 0, 0
	for _, e := range sp.st.Entries {
		if e.Role != "event" || !strings.HasPrefix(e.Ref, "w-") {
			continue
		}
		if strings.Contains(e.Text, "BLOCKED:") {
			if e.Tone != "blocked" {
				t.Fatalf("blocked report saved with tone=%q: %q", e.Tone, e.Text)
			}
			blockedCount++
		} else {
			if e.Tone != "done" {
				t.Fatalf("routine report saved with tone=%q: %q", e.Tone, e.Text)
			}
			doneCount++
		}
	}
	if doneCount != workers || blockedCount != workers {
		t.Fatalf("counts done=%d blocked=%d, want %d each", doneCount, blockedCount, workers)
	}
}
