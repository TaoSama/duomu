package collie

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"
)

func TestLedgerCLIResolvesMixedMessageIDs(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.st.Triggers = []*Trigger{
		{ID: "t14", Source: "chat", Ref: "e25"},
		{ID: "t15", Source: "chat", Ref: "e25"},
		{ID: "t16", Source: "worker", Ref: "e25"},
	}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		t.Fatal(err)
	}
	sp.st.Triggers = sp.st.Triggers[1:]
	sp.s.token = "test-token"
	sp.s.web = fstest.MapFS{}
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("COLLIE_HOME", dir)
	for file, value := range map[string]string{"addr": hub.URL, "token": sp.s.token, "ROUTER.md": "# Router\n"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"t14", "e25", "t16", "t99", "e14"} {
		if _, err := addLedgerEntry(dir, "todo", id, "", "historical "+id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"#t15", "e25"} {
		out, err := captureCommandStdout(t, func() error {
			return cliLedger([]string{"add", "--kind", "decision", "--re", id, "new record"})
		})
		var entry ledgerEntry
		if err != nil || json.Unmarshal([]byte(out), &entry) != nil || entry.Re != "e25" {
			t.Fatalf("add %s = %s, %v", id, out, err)
		}
	}
	before := readTestFile(t, dir, filepath.Join("memory", "ledger.json"))
	for _, id := range []string{"#t14", "t15", "e25"} {
		out, err := captureCommandStdout(t, func() error {
			return cliLedger([]string{"list", "--re", id, "--limit", "0"})
		})
		var ledger humanLedger
		if err != nil || json.Unmarshal([]byte(out), &ledger) != nil || len(ledger.Entries) != 4 {
			t.Fatalf("list %s = %s, %v", id, out, err)
		}
		for index, want := range []string{"l7", "l6", "l2", "l1"} {
			if entry := ledger.Entries[index]; entry.ID != want || entry.Re != "e25" {
				t.Fatalf("list %s entry %d = %+v", id, index, entry)
			}
		}
	}
	if after := readTestFile(t, dir, filepath.Join("memory", "ledger.json")); !bytes.Equal(before, after) {
		t.Fatal("list rewrote historical data")
	}
	persisted, err := loadLedger(dir)
	if err != nil || persisted.Entries[0].Re != "t14" {
		t.Fatalf("add rewrote historical ID: %+v, %v", persisted, err)
	}
}
