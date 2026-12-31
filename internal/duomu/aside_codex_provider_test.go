package duomu

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexAliasProviderConsumers(t *testing.T) {
	f := newDocDraftTestFixture(t, true, true)
	s := f.sp.s
	s.herdr.local.conn.dial = newFakeHerdr(t).dial
	f.setRouter("codex", "", "", "")
	f.sp.mu.Lock()
	f.sp.st.Settings.RouterAlias = "cx-test"
	f.sp.mu.Unlock()
	alias, ok := parseLauncher("cx-test", "codex --model gpt-test")
	if !ok {
		t.Fatal("parse model alias")
	}
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("FIXTURE_KEY", "opaque-test-value")
	config := `model_provider="fixture"
instructions="fixture-private"
[model_providers.fixture]
name="Fixture"
base_url="https://example.invalid/v1"
env_key="FIXTURE_KEY"
wire_api="responses"
[model_providers.unused]
experimental_bearer_token="fixture-private"
[mcp_servers.private]
command="fixture-private"
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	fakeAgentBin(t, "codex", `[ "$1" = exec ] || exit 1
set -eu
cat >/dev/null
args=$(printf '%s\n' "$@")
for flag in '--ignore-user-config' '--ignore-rules' '--ephemeral' 'read-only' 'features.hooks=false' 'features.shell_tool=false' 'gpt-test' 'model_provider="fixture"' 'model_providers.fixture.base_url="https://example.invalid/v1"' 'model_providers.fixture.env_key="FIXTURE_KEY"'; do
 printf '%s\n' "$args" | grep -Fxq -- "$flag" || { echo "missing $flag" >&2; exit 1; }
done
case "$args" in *fixture-private*|*opaque-test-value*|*mcp_servers*) exit 2;; esac
test "$FIXTURE_KEY" = opaque-test-value
printf 'ok' >reply.txt`)
	t.Run("document", func(t *testing.T) {
		reply, code, msg := s.runDocDraft(t.Context(), "简洁", "示例评论")
		if reply != "ok" {
			t.Fatalf("draft: %q %s %s", reply, code, msg)
		}
	})
	t.Run("extension", func(t *testing.T) {
		out, err := f.h.doAs(t.Context(), larkxID, "draft_doc_reply", map[string]any{"account": f.src.Account, "token": f.src.Token, "feed_id": f.src.FeedID, "context": "示例评论"}, true)
		if err != nil || !strings.Contains(out.Text, "ok") {
			t.Fatalf("extension: %v %v", out, err)
		}
	})
	t.Run("side chat", func(t *testing.T) {
		status, r := asideHTTP(t, s, asideRequest{Question: "why", Quote: "example"})
		if status != http.StatusOK || r["reply"] != "ok" {
			t.Fatalf("aside: %d %v", status, r)
		}
	})
	t.Run("sync preview", func(t *testing.T) {
		reply, _, status, _, msg := s.runRouterPreview(t.Context(), "example")
		if status != http.StatusOK || reply != "ok" {
			t.Fatalf("preview: %d %q %s", status, reply, msg)
		}
	})
	t.Run("stream fallback", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("POST "+nodeAsidePath, s.nodeAside)
		node := httptest.NewServer(mux)
		defer node.Close()
		addr, err := url.Parse(node.URL)
		if err != nil {
			t.Fatal(err)
		}
		s.herdr.attach(&Machine{ID: "old", Online: true, client: &http.Client{Transport: rewriteHost{addr.Host}}})
		reply, err := s.asideStreamOn(t.Context(), "old", asideRun{Kind: "codex", Alias: alias.Name, Prompt: "example", Preview: true}, nil)
		if err != nil || reply != "ok" {
			t.Fatalf("fallback: %q %v", reply, err)
		}
	})
}

func TestCodexAsideAliasRouting(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("FIXTURE_HOME", home)
	t.Setenv("FIXTURE_KEY", "opaque-fixture-value")
	config := `model_provider = "wrong"
model_catalog_json = "/private/catalog"
[profiles.work]
model_provider = "team"
[model_providers.team]
name = "Team"
base_url = "https://example.invalid/v1"
env_key = "FIXTURE_KEY"
supports_websockets = false
[model_providers.other]
name = "Other"
base_url = "https://other.invalid/v1"
env_key = "FIXTURE_KEY"
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, flags, want string }{
		{"profile", "-p work", "team"},
		{"explicit", "-p work -c model_provider=other", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ok := parseLauncher("cx-test", "CODEX_HOME=$FIXTURE_HOME codex --model gpt-test "+tc.flags)
			if !ok {
				t.Fatal("parse launcher")
			}
			s.aliases.put("", aliasReport{Aliases: []LauncherAlias{a}}, nil)
			capture := filepath.Join(t.TempDir(), "args")
			fakeAgentBin(t, "codex", `[ "$1" = exec ] || exit 1
set -eu
cat >/dev/null
test "$CODEX_HOME" = "$FIXTURE_HOME"
printf '%s\n' "$@" >`+shellQuote(capture)+`
printf 'ok' >reply.txt`)
			reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Alias: a.Name, Prompt: "example"})
			if err != nil || reply != "ok" {
				t.Fatalf("reply=%q err=%v", reply, err)
			}
			data, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			args := string(data)
			if !strings.Contains(args, "model_providers."+tc.want+".base_url=") || strings.Count(args, ".base_url=") != 1 || strings.Contains(args, "wrong") || !strings.Contains(args, `model_catalog_json="/private/catalog"`) || strings.Contains(args, "\n-p\n") {
				t.Fatalf("unexpected CLI arguments: %s", args)
			}
		})
	}
}

func TestCodexAsideProviderSecrets(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const secret = "opaque-fixture-value"
	t.Setenv("FIXTURE_KEY", secret)
	const config = `model_provider="fixture"
[model_providers.fixture]
env_key="FIXTURE_KEY"
`
	write := func(extra string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config+extra), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("")
	for _, script := range []string{
		`echo "ERROR: 401 $FIXTURE_KEY" >&2`,
		`printf '{"type":"turn.failed","error":{"message":"401 %s"}}\n' "$FIXTURE_KEY"`,
	} {
		fakeAgentBin(t, "codex", "cat >/dev/null\n"+script+"\nexit 1")
		_, err := s.runAside(t.Context(), asideRun{Kind: "codex", Prompt: "example", SystemPrompt: docDraftSystemPrompt})
		if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), secret) {
			t.Fatalf("expected redacted auth error, got %v", err)
		}
	}
	for _, field := range []string{`experimental_bearer_token="opaque-fixture-value"`, `base_url="https://example.invalid/?key=opaque-fixture-value"`, `query_params.api_key="opaque-fixture-value"`} {
		write(field)
		cfg, err := codexLaunchConfig(home, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		args, _, err := codexConfigProviderArgs(cfg, nil)
		if err == nil || len(args) > 0 || strings.Contains(err.Error(), secret) {
			t.Fatal("unsafe provider must be rejected before launch")
		}
	}
}
