package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// The CLI may advertise namespaces in input.additional_tools outside tools.
func TestCodexAsideGatewayIsolation(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI unavailable")
	}
	const catalog = `{"models":[{
		"slug":"fixture-draft",
		"display_name":"Fixture","description":"Fixture","default_reasoning_level":"medium",
		"supported_reasoning_levels":[{"effort":"medium","description":"Medium"}],
		"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":1,"base_instructions":"fixture",
		"supports_reasoning_summaries":true,"support_verbosity":true,
		"truncation_policy":{"mode":"tokens","limit":10000},"supports_parallel_tool_calls":true,
		"service_tiers":[{"id":"priority","name":"Fast","description":"Fast"}],"additional_speed_tiers":["fast"],
		"experimental_supported_tools":["request_user_input_async"],
		"tool_mode":"code_mode_only","multi_agent_version":"v2","use_responses_lite":true
	}]}`
	for _, alias := range []string{"fixture", ""} {
		t.Run("alias="+alias, func(t *testing.T) {
			var calls atomic.Int32
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" {
					http.NotFound(w, r)
					return
				}
				calls.Add(1)
				type tool struct {
					Name  string
					Tools []tool
				}
				var req struct {
					ServiceTier string `json:"service_tier"`
					Tools       []tool
					Input       []struct{ Tools []tool }
					Reasoning   struct{ Effort string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					http.Error(w, "invalid", 400)
					return
				}
				if req.Reasoning.Effort != "medium" {
					t.Errorf("effort=%s", req.Reasoning.Effort)
				}
				if alias == "" {
					if req.ServiceTier != "priority" {
						t.Errorf("non-alias service tier = %q, want priority", req.ServiceTier)
					}
				} else {
					tools := req.Tools
					for _, i := range req.Input {
						tools = append(tools, i.Tools...)
					}
					// Codex declares request_user_input even in Default mode, where
					// calling it is rejected. No other tools or namespaces are allowed.
					for _, item := range tools {
						if item.Name != "request_user_input" || len(item.Tools) != 0 {
							t.Errorf("unexpected tool or namespace %q", item.Name)
						}
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if _, err := fmt.Fprint(w, `event: response.created
data: {"type":"response.created","response":{"id":"r"}}

event: response.output_item.done
data: {"type":"response.output_item.done","item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}

event: response.completed
data: {"type":"response.completed","response":{"id":"r","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}

`); err != nil {
					t.Error(err)
				}
			}))
			defer gateway.Close()
			s, _ := newHandoverTestEnv(t)
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			t.Setenv("HOME", home)
			t.Setenv("NO_PROXY", "127.0.0.1")
			t.Setenv("no_proxy", "127.0.0.1")
			writeFiles(t, home, map[string]string{"catalog.json": catalog, "config.toml": fmt.Sprintf(`model_catalog_json=%q
model_provider="fixture"
service_tier="priority"
[model_providers.fixture]
name="Fixture"
base_url=%q
wire_api="responses"
supports_websockets=false
`, filepath.Join(home, "catalog.json"), gateway.URL)})
			fakeAgentBin(t, "codex", `[ "$1" = exec ] || exit 1
unset OPENAI_API_KEY CODEX_API_KEY
exec `+shellQuote(bin)+` "$@"`)
			a, ok := parseLauncher("fixture", "codex --model fixture-draft")
			if !ok {
				t.Fatal("alias")
			}
			s.aliases.put("", aliasReport{Aliases: []LauncherAlias{a}}, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			reply, err := s.runAside(ctx, asideRun{Kind: "codex", Alias: alias, Model: "fixture-draft", Effort: "medium", Prompt: "hi", SystemPrompt: docDraftSystemPrompt})
			if err != nil || reply != "ok" || calls.Load() != 1 {
				t.Fatalf("reply %q err %v requests %d", reply, err, calls.Load())
			}
		})
	}
}
