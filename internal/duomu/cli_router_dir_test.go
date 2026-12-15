package duomu

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouterCLIFromRouterTree(t *testing.T) {
	for _, tc := range []struct{ name, subdir string }{
		{"root", "."}, {"memory", "memory"}, {"deep", "memory/tasks"}, {"symlink", "memory/tasks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "ROUTER.md"), []byte("## CLI\nRouter help\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, tc.subdir)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.name == "symlink" {
				alias := filepath.Join(t.TempDir(), "tasks-link")
				if err := os.Symlink(dir, alias); err != nil {
					t.Fatal(err)
				}
				dir = alias
			}
			t.Chdir(dir)
			if err := cliLedger([]string{"add", "--kind", "todo", "--re", "e1", "shared entry"}); err != nil {
				t.Fatal(err)
			}
			ledger, err := loadLedger(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(ledger.Entries) != 1 || ledger.Entries[0].Text != "shared entry" {
				t.Fatalf("Router ledger entries = %+v", ledger.Entries)
			}
			if dir != root {
				if _, err := os.Stat(ledgerPath(dir)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("unexpected child ledger: %v", err)
				}
			}
			if err := cliLedger([]string{"list"}); err != nil {
				t.Fatal(err)
			}
			if err := cliLedger([]string{"done", ledger.Entries[0].ID}); err != nil {
				t.Fatal(err)
			}
			if err := cliHelp([]string{"cli"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRouterCLIOutsideRouterTree(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, err := range []error{
		cliLedger([]string{"add", "--kind", "todo", "--re", "e1", "no Router"}),
		cliLedger([]string{"list"}),
		cliLedger([]string{"done", "l1"}),
		cliHelp(nil),
		cliHelp([]string{"cli"}),
	} {
		if err == nil || !strings.Contains(err.Error(), "ROUTER.md not found") {
			t.Errorf("expected missing Router error, got %v", err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unexpected entries outside Router: %v", entries)
	}
}
