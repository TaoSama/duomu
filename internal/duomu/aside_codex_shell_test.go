package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexAsideShellRouting(t *testing.T) {
	const config = `model_provider="x"
[model_providers.x]
name="fixture"
base_url="https://base.invalid"
env_key="FIXTURE_API"
`
	const checkURL = `case "$*" in *https://override.invalid*) ;; *) exit 8;; esac`
	const checkKey = `test "$FIXTURE_API" = private-fixture-value`
	for _, tc := range []struct {
		name, launch, extra, check string
		wantError                  bool
	}{
		{"home", `CODEX_HOME="$HOME/my dir" codex`, "", `test "$CODEX_HOME" = "$HOME/my dir"; case "$*" in *https://base.invalid*) ;; *) exit 8;; esac`, false},
		{"bare", `codex -c model_providers.x.base_url="https://override.invalid"`, "", checkURL, false},
		{"shell URL", `codex -c model_providers.x.base_url="$FIXTURE_URL"`, "", checkURL, false},
		{"inline", `codex -c 'model_providers.x={name="inline",base_url="https://override.invalid",env_key="FIXTURE_API"}'`, "", checkURL, false},
		{"alias secret", `FIXTURE_API="$FIXTURE_OTHER" codex`, "", checkKey + `; echo "ERROR: 401 $FIXTURE_API" >&2; exit 1`, true},
		{"braced secret", `FIXTURE_API="${FIXTURE_OTHER:-}" codex`, "", checkKey + `; echo "ERROR: 401 $FIXTURE_API" >&2; exit 1`, true},
		{"header echo", "", `http_headers = { "X-Team" = "private-fixture-value" }`, `echo "ERROR: 401 $DUOMU_CODEX_HEADER_0" >&2; exit 1`, true},
		{"fixed header", "", `http_headers = { "X-Team" = "private-fixture-value" }`, `case "$*" in *env_http_headers*X-Team*) ;; *) exit 8;; esac
test "$DUOMU_CODEX_HEADER_0" = private-fixture-value`, false},
		{"alias home wins over rc", `CODEX_HOME="$FIXTURE_ALT" codex --model "$M"`, "", `test "$CODEX_HOME" = "$HOME/my dir"`, false},
		{"alias wins over rc", `FIXTURE_API="$FIXTURE_OTHER" codex --model "$M"`, "", checkKey, false},
		{"node shell", "codex --model gpt-test", "", checkKey, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newHandoverTestEnv(t)
			dir := t.TempDir()
			s.home = dir
			home := filepath.Join(dir, "my dir")
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", dir)
			t.Setenv("CODEX_HOME", home)
			if tc.name == "alias wins over rc" {
				t.Setenv("FIXTURE_OVERRIDE", "yes")
			}
			if tc.name == "home" || tc.name == "alias home wins over rc" {
				t.Setenv("CODEX_HOME", dir)
			}
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config+tc.extra), 0600); err != nil {
				t.Fatal(err)
			}
			via := filepath.Join(dir, "shell")
			if err := os.WriteFile(via, []byte(`#!/bin/sh
echo welcome
FIXTURE_OTHER=private-fixture-value
FIXTURE_URL=https://override.invalid
export FIXTURE_API=private-fixture-value
M=gpt-test
FIXTURE_ALT="$HOME/my dir"
export CODEX_HOME="$HOME/wrong-account"
if [ -n "$FIXTURE_OVERRIDE" ]; then export FIXTURE_API=wrong-account; fi
eval "$2"
`), 0700); err != nil {
				t.Fatal(err)
			}
			var name string
			if tc.launch != "" {
				a, ok := parseLauncher("cx-fixture", tc.launch)
				if !ok {
					t.Fatal("parse alias")
				}
				a.Via = via
				name = a.Name
				s.aliases.put("", aliasReport{Aliases: []LauncherAlias{a}}, nil)
			}
			fakeAgentBin(t, "codex", `[ "$1" = exec ] || exit 1
set -eu
cat >/dev/null
case "$*" in *private-fixture-value*) exit 9;; esac
`+tc.check+"\nprintf ok >reply.txt")
			reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Alias: name, Prompt: "example"})
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "private-fixture-value") {
					t.Fatal("expected redacted 401")
				}
			} else if err != nil || reply != "ok" {
				t.Fatalf("reply %q err %v", reply, err)
			}
		})
	}
}

func TestCodexAsideConfigDefaults(t *testing.T) {
	const base = `model="cfg-model"
model_provider="x"
model_catalog_json="/example/catalog"
service_tier="priority"
model_reasoning_effort="medium"
[profiles.work]
model="work-model"
model_catalog_json="/example/work"
[model_providers.x]
name="fixture"
base_url="https://base.invalid"
`
	for _, tc := range []struct {
		name, cmd, config string
		want              []string
	}{
		{"no alias", "", base, []string{`model_catalog_json="/example/catalog"`}},
		{"profile selects built-in", "", `profile="work"
model_provider="x"
model_catalog_json="/example/catalog"
[profiles.work]
model_provider="openai"`, []string{`model_catalog_json="/example/catalog"`}},
		{"profile selects custom", "", `profile="work"
model_catalog_json="/example/catalog"
[profiles.work]
model_provider="x"
[model_providers.x]
name="fixture"`, []string{`model_provider="x"`}},
		{"relative alias", "codex", strings.ReplaceAll(base, "/example/catalog", "catalog.json"), []string{"-m", "cfg-model"}},
		{"config model", "codex", base, []string{"-m", "cfg-model"}},
		{"profile model", "codex -p work", base, []string{"-m", "work-model"}},
		{"tier and effort", "codex", base, []string{`service_tier="priority"`, `model_reasoning_effort="medium"`}},
		{"query", "codex", base + `query_params={"api-version"="2026-01-01"}`, []string{"api-version", "2026-01-01"}},
		{"transport", "", base + "request_max_retries=0\nstream_max_retries=3\nstream_idle_timeout_ms=9000\n", []string{`model_catalog_json="/example/catalog"`, "request_max_retries=0", "stream_max_retries=3", "stream_idle_timeout_ms=9000"}},
		{"openai base", "codex", `openai_base_url="https://base.invalid"`, []string{`openai_base_url="https://base.invalid"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newHandoverTestEnv(t)
			dir := t.TempDir()
			t.Setenv("CODEX_HOME", dir)
			writeFiles(t, dir, map[string]string{"config.toml": tc.config})
			var alias string
			if tc.cmd != "" {
				a, ok := parseLauncher("cx-fixture", tc.cmd)
				if !ok {
					t.Fatal("parse alias")
				}
				alias = a.Name
				s.aliases.put("", aliasReport{Aliases: []LauncherAlias{a}}, nil)
			}
			capture := filepath.Join(dir, "args")
			fakeAgentBin(t, "codex", `[ "$1" = exec ] || exit 1
cat >/dev/null
printf '%s\n' "$@" >`+shellQuote(capture)+`
printf ok >reply.txt`)
			if _, err := s.runAside(t.Context(), asideRun{Kind: "codex", Alias: alias, Prompt: "example"}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "model_catalog_json") && !strings.Contains(strings.Join(tc.want, " "), "model_catalog_json") {
				t.Fatal("unexpected model catalog")
			}
			for _, w := range tc.want {
				if !strings.Contains(string(data), w) {
					t.Errorf("missing %q", w)
				}
			}
		})
	}
}

func TestCodexAsideCatalogInstructionsAndBearer(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	writeFiles(t, root, map[string]string{"config.toml": `model_provider="fixture"
model_catalog_json="catalog.json"
model_instructions_file="private-instructions.md"
[model_providers.fixture]
name="Fixture"
experimental_bearer_token="private-fixture-value"
`})
	fakeAgentBin(t, "codex", `[ "$1" = exec ] || exit 1
set -eu
cat >/dev/null
test "$DUOMU_CODEX_BEARER" = private-fixture-value
case "$*" in *private-fixture-value*|*private-instructions*|*fixture-prompt*) exit 9;; esac
case "$*" in *model_catalog_json=\"catalog.json\"*) ;; *) exit 8;; esac
for arg in "$@"; do
 case "$arg" in
 model_instructions_file=*)
   path=${arg#*=}
   path=${path#\"}
   path=${path%\"}
   test "$(cat "$path")" = fixture-prompt
   printf ok >reply.txt
   exit 0;;
 esac
done
exit 1`)
	if reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Prompt: "example", SystemPrompt: "fixture-prompt"}); err != nil || reply != "ok" {
		t.Fatalf("reply %q, err %v", reply, err)
	}
}
