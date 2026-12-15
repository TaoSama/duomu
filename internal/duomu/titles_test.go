package duomu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cleanTitle drops only the spinner an agent shows before its topic; a
// title's own emoji and brackets stay, and long titles are cut by character.
func TestCleanTitle(t *testing.T) {
	long := strings.Repeat("长", 70)
	for in, want := range map[string]string{
		"✳ Fix the login bug": "Fix the login bug",
		"⠐ Fix the login bug": "Fix the login bug",
		"⠂  ✶ Topic":          "Topic",
		"🟢 [下载] Pacific ROM · 直连下载完成 | GPT-6.2 Sol": "🟢 [下载] Pacific ROM · 直连下载完成 | GPT-6.2 Sol",
		"[Hakimi] 多机安装 · 五机完成 | Seed Code":          "[Hakimi] 多机安装 · 五机完成 | Seed Code",
		"「引号」开头":                        "「引号」开头",
		"#123 issue":                    "#123 issue",
		"✳ Claude Code":                 "",
		"  codex ":                      "",
		long + "x":                      strings.Repeat("长", titleRunes) + " …",
		strings.Repeat("长", titleRunes): strings.Repeat("长", titleRunes),
	} {
		if got := cleanTitle(in); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func writeCodexTitleFixture(t *testing.T, home, cwd, id, title string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "06")
	must(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, "rollout-test-"+id+".jsonl")
	meta, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"cwd": cwd}})
	must(t, err)
	must(t, os.WriteFile(path, append(meta, '\n'), 0o600))
	index, err := os.OpenFile(filepath.Join(home, "session_index.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(t, err)
	must(t, json.NewEncoder(index).Encode(map[string]string{"id": id, "thread_name": title}))
	must(t, index.Close())
	return path
}

func TestCodexIDByTruncatedTitle(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	s := &Server{home: home}
	const prefix = "[collie] 1 new event #t7 · chat:main · sy"
	const full = prefix + "stem · from co…"
	writeCodexTitleFixture(t, home, cwd, "first", full)
	writeCodexTitleFixture(t, home, t.TempDir(), "other-dir", full)
	for _, suffix := range []string{"...", "…"} {
		if got := s.codexIDByTitle("⠸ "+prefix+suffix+" | Workspaces", cwd); got != "first" {
			t.Errorf("truncated title with %q = %q, want first", suffix, got)
		}
	}
	writeCodexTitleFixture(t, home, cwd, "second", prefix+"stem · from another…")
	if got := s.codexIDByTitle(prefix+"...", cwd); got != "" {
		t.Errorf("ambiguous title matched %q", got)
	}
}

func TestCodexIDByTitleRejectsShortTruncation(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	s := &Server{home: home}
	const short = "继续查看故障详情"
	writeCodexTitleFixture(t, home, cwd, "old", short+"和修复记录")
	writeCodexTitleFixture(t, home, cwd, "exact", "Fix...")
	for _, title := range []string{short + "...", short + "…"} {
		if got := s.codexIDByTitle(title, cwd); got != "" {
			t.Errorf("short title %q matched %q", title, got)
		}
	}
	if got := s.codexIDByTitle("Fix...", cwd); got != "exact" {
		t.Errorf("exact short title matched %q, want exact", got)
	}
}
