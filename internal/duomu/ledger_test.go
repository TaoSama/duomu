package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHumanLedgerLifecycle(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 11, 0, 0, 0, time.Local)
	decision, err := addLedgerEntry(dir, "decision", "#e41", "", "use the absolute token threshold", at)
	if err != nil {
		t.Fatal(err)
	}
	todo, err := addLedgerEntry(dir, "todo", "e42", "context-slim", "finish the ledger CLI", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if decision.ID != "l1" || decision.Status != "recorded" || decision.Re != "e41" {
		t.Fatalf("unexpected decision: %+v", decision)
	}
	if todo.ID != "l2" || todo.Status != "open" || todo.Task != "tasks/context-slim.md" {
		t.Fatalf("unexpected todo: %+v", todo)
	}
	ledger, err := loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	open := selectLedgerEntries(ledger, "", "", true, 50)
	if len(open) != 1 || open[0].ID != "l2" {
		t.Fatalf("open entries = %+v", open)
	}
	resolved, err := resolveLedgerEntry(dir, "l2", at.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Status != "done" || resolved.ResolvedAt == nil || !resolved.ResolvedAt.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("resolved entry = %+v", resolved)
	}
	if _, err := resolveLedgerEntry(dir, "l2", at); err == nil {
		t.Fatal("resolving an already done todo succeeded")
	}
	ledger, err = loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ledger.Entries) != 2 || ledger.Entries[0].Status != "recorded" || ledger.Entries[1].Status != "done" {
		t.Fatalf("reloaded ledger = %+v", ledger.Entries)
	}
	temps, err := filepath.Glob(filepath.Join(dir, "memory", ".collie-archive-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("temporary ledger files left behind: %v", temps)
	}
}

func TestLedgerResolvesAtRouterSyncLimit(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 12, 45, 0, 0, time.Local)
	probe := humanLedger{Entries: []ledgerEntry{{
		ID: "l1", Kind: "todo", Status: "open", Re: "e1", CreatedAt: at,
	}}}
	raw, err := marshalLedger(probe, true)
	if err != nil {
		t.Fatal(err)
	}
	textLength := maxRouterFile - len(raw)
	if textLength <= 0 {
		t.Fatalf("invalid ledger overhead %d", len(raw))
	}
	if _, err := addLedgerEntry(dir, "todo", "e1", "", strings.Repeat("x", textLength), at); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(ledgerPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != maxRouterFile {
		t.Fatalf("ledger size = %d, want exactly %d", info.Size(), maxRouterFile)
	}

	resolved, err := resolveLedgerEntry(dir, "l1", at.Add(time.Minute))
	if err != nil {
		t.Fatalf("resolve exact-limit todo: %v", err)
	}
	if resolved.Status != "done" || resolved.ResolvedAt == nil {
		t.Fatalf("resolved entry = %+v", resolved)
	}
	files, err := readRouterFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	mirrored := files["memory/ledger.json"]
	if mirrored.Big {
		t.Fatal("resolved ledger exceeded the Router sync limit")
	}
	var after humanLedger
	if err := json.Unmarshal(mirrored.Data, &after); err != nil {
		t.Fatal(err)
	}
	if open := selectLedgerEntries(after, "", "", true, 50); len(open) != 0 {
		t.Fatalf("mirrored ledger still has open entries: %+v", open)
	}
}

func TestLedgerResolvesCompactLimitWithoutTimestamp(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 12, 47, 0, 0, time.Local)
	ledger := humanLedger{Entries: []ledgerEntry{{
		ID: "l1", Kind: "todo", Status: "open", Re: "e1", CreatedAt: at,
	}}}
	raw, err := marshalLedger(ledger, false)
	if err != nil {
		t.Fatal(err)
	}
	ledger.Entries[0].Text = strings.Repeat("x", maxRouterFile-len(raw))
	raw, err = marshalLedger(ledger, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != maxRouterFile {
		t.Fatalf("compact ledger size = %d, want %d", len(raw), maxRouterFile)
	}
	if err := os.MkdirAll(filepath.Dir(ledgerPath(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	resolved, err := resolveLedgerEntry(dir, "l1", at.Add(time.Minute))
	if err != nil {
		t.Fatalf("resolve compact exact-limit todo: %v", err)
	}
	if resolved.Status != "done" || resolved.ResolvedAt != nil {
		t.Fatalf("resolved entry = %+v, want done without optional timestamp", resolved)
	}
	files, err := readRouterFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	mirrored := files["memory/ledger.json"]
	if mirrored.Big || len(mirrored.Data) != maxRouterFile {
		t.Fatalf("mirrored ledger size = %d, big = %v", len(mirrored.Data), mirrored.Big)
	}
	var after humanLedger
	if err := json.Unmarshal(mirrored.Data, &after); err != nil {
		t.Fatal(err)
	}
	if open := selectLedgerEntries(after, "", "", true, 50); len(open) != 0 {
		t.Fatalf("mirrored compact ledger still has open entries: %+v", open)
	}
}

func TestLedgerRejectsGrowthBeyondRouterSyncLimit(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 12, 30, 0, 0, time.Local)
	initial := humanLedger{Entries: []ledgerEntry{{
		ID: "l1", Kind: "decision", Status: "recorded", Re: "e1",
		Text: strings.Repeat("x", maxRouterFile-2048), CreatedAt: at,
	}}}
	if err := saveLedger(dir, initial); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(ledgerPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	files, err := readRouterFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if files["memory/ledger.json"].Big {
		t.Fatal("test setup already exceeds the Router sync limit")
	}

	_, err = addLedgerEntry(dir, "todo", "e2", "", strings.Repeat("y", 2048), at)
	if err == nil || !strings.Contains(err.Error(), "Router sync") {
		t.Fatalf("oversized ledger write error = %v", err)
	}
	after, readErr := os.ReadFile(ledgerPath(dir))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(after, before) {
		t.Fatal("rejected ledger write changed the mirrored file")
	}
}

func TestLedgerConcurrentAdds(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 13, 0, 0, 0, time.Local)
	const count = 16
	start := make(chan struct{})
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := addLedgerEntry(dir, "todo", fmt.Sprintf("e%d", i), "", fmt.Sprintf("request %d", i), at)
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ledger.Entries) != count {
		t.Fatalf("concurrent adds left %d entries, want %d", len(ledger.Entries), count)
	}
	seen := map[string]bool{}
	for _, entry := range ledger.Entries {
		if seen[entry.ID] {
			t.Fatalf("duplicate ledger ID %q", entry.ID)
		}
		seen[entry.ID] = true
	}
}

func TestLedgerSelectsBoundedMessageHistory(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 12, 50, 0, 0, time.Local)
	for _, entry := range []struct{ kind, re, text string }{
		{"todo", "e1", "first request"},
		{"decision", "e1", "settled choice"},
		{"todo", "e2", "unrelated request"},
		{"todo", "e1", "second request"},
	} {
		if _, err := addLedgerEntry(dir, entry.kind, entry.re, "", entry.text, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveLedgerEntry(dir, "l1", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ledger, err := loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	related := selectLedgerEntries(ledger, "", "#e1", false, 50)
	if len(related) != 3 || related[0].ID != "l4" || related[1].ID != "l2" || related[2].ID != "l1" {
		t.Fatalf("related entries = %+v", related)
	}
	if related[1].Kind != "decision" || related[2].Status != "done" {
		t.Fatalf("related history omitted decisions or done entries: %+v", related)
	}
	bounded := selectLedgerEntries(ledger, "", "e1", false, 2)
	if len(bounded) != 2 || bounded[0].ID != "l4" || bounded[1].ID != "l2" {
		t.Fatalf("bounded entries = %+v", bounded)
	}
	open := selectLedgerEntries(ledger, "todo", "e1", true, 50)
	if len(open) != 1 || open[0].ID != "l4" {
		t.Fatalf("open related entries = %+v", open)
	}
}

func TestLedgerMessageDedupIncludesRecordsBeyondDefaultPage(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 12, 12, 55, 0, 0, time.Local)
	for i := 0; i < 51; i++ {
		if _, err := addLedgerEntry(dir, "todo", "e1", "", fmt.Sprintf("request %d", i), at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveLedgerEntry(dir, "l1", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := addLedgerEntry(dir, "decision", "e2", "", "unrelated", at); err != nil {
		t.Fatal(err)
	}
	ledger, err := loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	paged := selectLedgerEntries(ledger, "", "e1", false, 50)
	if len(paged) != 50 {
		t.Fatalf("default page contains %d entries, want 50", len(paged))
	}
	for _, entry := range paged {
		if entry.ID == "l1" {
			t.Fatal("default page unexpectedly contains the oldest record")
		}
	}
	all := selectLedgerEntries(ledger, "", "e1", false, 0)
	if len(all) != 51 {
		t.Fatalf("unbounded per-message history contains %d entries, want 51", len(all))
	}
	oldest := all[len(all)-1]
	if oldest.ID != "l1" || oldest.Status != "done" {
		t.Fatalf("oldest per-message entry = %+v, want done l1", oldest)
	}
	for _, entry := range all {
		if entry.Re != "e1" {
			t.Fatalf("per-message history included unrelated entry %+v", entry)
		}
	}
}

func TestLedgerSubcommandHelp(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"add", "list", "done"} {
		t.Run(name, func(t *testing.T) {
			if err := cliLedger([]string{name, "--help"}); err != nil {
				t.Fatalf("--help returned %v", err)
			}
		})
	}
}

func TestLedgerSelectionAndValidation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ROUTER.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	for _, tc := range []struct{ kind, re, task, text string }{
		{"", "e1", "", "missing kind"},
		{"todo", "", "", "missing source"},
		{"todo", "e1", "../escape", "bad task"},
	} {
		if _, err := addLedgerEntry(dir, tc.kind, tc.re, tc.task, tc.text, at); err == nil {
			t.Fatalf("addLedgerEntry(%+v) succeeded", tc)
		}
	}
	for _, args := range [][]string{{"--re", ""}, {"--re="}, {"--re", "#"}, {"--re", " "}} {
		if err := cliLedgerList(args); err == nil || err.Error() != "human message ID is required" {
			t.Fatalf("ledger list with empty normalized source and args %q returned %v", args, err)
		}
	}
	for _, kind := range []string{"todo", "decision", "todo"} {
		if _, err := addLedgerEntry(dir, kind, "e1", "", kind, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := cliLedgerList(nil); err != nil {
		t.Fatalf("ledger list without --re failed: %v", err)
	}
	ledger, err := loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	latest := selectLedgerEntries(ledger, "", "", false, 2)
	if len(latest) != 2 || latest[0].ID != "l3" || latest[1].ID != "l2" {
		t.Fatalf("latest entries = %+v", latest)
	}
	decisions := selectLedgerEntries(ledger, "decision", "", false, 0)
	if len(decisions) != 1 || decisions[0].ID != "l2" {
		t.Fatalf("decisions = %+v", decisions)
	}
	if err := os.WriteFile(ledgerPath(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadLedger(dir); err == nil {
		t.Fatal("malformed ledger loaded without an error")
	}
}
