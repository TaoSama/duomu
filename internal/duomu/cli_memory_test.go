package duomu

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryCLIReadsFromHub(t *testing.T) {
	sp, _, _, _, call := newContextAPITestEnv(t, nil)
	notes := filepath.Join(sp.memDir(), "notes")
	if err := os.MkdirAll(notes, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"instructions.md": "改文档默认在原文档上改\n", "notes/docs.md": "# 文档习惯\n"} {
		if err := os.WriteFile(filepath.Join(sp.memDir(), name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		err := runMemoryCLI(args, &out, func(path string) ([]byte, error) {
			rec := call(http.MethodGet, path, "", "")
			if rec.Code != http.StatusOK {
				return nil, fmt.Errorf("HTTP %d", rec.Code)
			}
			return rec.Body.Bytes(), nil
		})
		return out.String(), err
	}
	if out, err := run("instructions.md"); err != nil || out != "改文档默认在原文档上改\n" {
		t.Errorf("read = %q, %v", out, err)
	}
	if out, err := run(); err != nil || !strings.Contains(out, "instructions.md\t") || !strings.Contains(out, "notes/docs.md\t") {
		t.Errorf("list = %q, %v", out, err)
	}
	if out, err := run("--help"); err != nil || !strings.Contains(out, "usage: duomu memory") {
		t.Errorf("help = %q, %v", out, err)
	}
	for _, args := range [][]string{{"../../token"}, {"a", "b"}, {"--nope"}} {
		if out, err := run(args...); err == nil {
			t.Errorf("%v = %q, want an error", args, out)
		}
	}
}
