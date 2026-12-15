package duomu

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/web"
)

func TestWebI18nScriptsEmbeddedAndSynced(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "..", "web"))
	if err != nil {
		t.Fatalf("read web dir: %v", err)
	}
	var i18nFiles []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && (name == "i18n.js" || (strings.HasPrefix(name, "i18n-") && strings.HasSuffix(name, ".js"))) {
			i18nFiles = append(i18nFiles, name)
		}
	}
	if len(i18nFiles) < 2 {
		t.Fatalf("expected i18n.js and dictionary modules, got %v", i18nFiles)
	}

	page, err := web.FS.ReadFile("index.html")
	if err != nil {
		t.Fatalf("read embedded index.html: %v", err)
	}
	pageStr := string(page)
	katexIdx := strings.Index(pageStr, `src="/vendor/katex/katex.min.js"`)
	if katexIdx < 0 {
		t.Fatalf("expected katex script marker in web/index.html")
	}

	shell := shellFiles(page)
	// Share-card dictionaries load on demand with the share-card assets instead
	// of blocking first paint; they still ship in the offline shell.
	lazyI18n := map[string]bool{"i18n-share-card.js": true}
	for _, name := range i18nFiles {
		tag := `src="/` + name + `"`
		idx := strings.Index(pageStr, tag)
		if lazyI18n[name] {
			if !slices.Contains(shell, "/"+name) {
				t.Errorf("lazy dictionary /%s missing from offline shell", name)
			}
			goto syncCheck
		}
		if idx < 0 {
			t.Errorf("web/index.html missing script tag for %s", name)
			continue
		}
		if idx > katexIdx {
			t.Errorf("web/index.html loads %s after katex/demo injection point", name)
		}
		if !slices.Contains(shell, "/"+name) {
			t.Errorf("shellFiles(index.html) missing /%s", name)
		}

	syncCheck:
		// Verify embedded web/i18n*.js matches docs/demo/i18n*.js byte-for-byte.
		want, err := web.FS.ReadFile(name)
		if err != nil {
			t.Errorf("embedded web.FS missing %s: %v", name, err)
			continue
		}
		got, err := os.ReadFile(filepath.Join("..", "..", "docs", "demo", name))
		if err != nil {
			t.Errorf("docs/demo/%s missing (run sh scripts/demo.sh): %v", name, err)
			continue
		}
		if !bytes.Equal(want, got) {
			t.Errorf("docs/demo/%s out of sync with web/%s (run sh scripts/demo.sh)", name, name)
		}
	}
}
