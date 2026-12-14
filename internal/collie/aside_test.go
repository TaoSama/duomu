package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAsideRequestPromptBounds(t *testing.T) {
	ok := asideRequest{Quote: "选文", Question: "为什么？", History: []handoverTurn{{Role: "user", Text: "q"}, {Role: "assistant", Text: "a"}}}
	var got map[string]any
	if err := json.Unmarshal([]byte(ok.prompt()), &got); err != nil || got["quote"] != "选文" || got["question"] != "为什么？" {
		t.Fatalf("prompt = %q (%v)", ok.prompt(), err)
	}
	for name, a := range map[string]asideRequest{
		"no question":  {Quote: "q"},
		"no quote":     {Question: "q"},
		"long history": {Quote: "q", Question: "q", History: make([]handoverTurn, asideMaxHistory+1)},
		"too large":    {Quote: strings.Repeat("x", asideMaxBytes), Question: "q"},
	} {
		if a.prompt() != "" {
			t.Fatalf("%s: want rejected", name)
		}
	}
}

func TestAsideArgsAreReadOnlyAndToolless(t *testing.T) {
	claude := asideArgs(routerView{Kind: "claude"}, "/tmp/out")
	for _, flag := range []string{"-p", "--no-session-persistence", "--strict-mcp-config", "--disable-slash-commands"} {
		if !slices.Contains(claude, flag) {
			t.Fatalf("claude args missing %s: %v", flag, claude)
		}
	}
	for flag, want := range map[string]string{"--tools": "", "--setting-sources": "", "--settings": `{"disableAllHooks":true}`} {
		if i := slices.Index(claude, flag); i < 0 || claude[i+1] != want {
			t.Fatalf("claude %s must be %q: %v", flag, want, claude)
		}
	}
	codex := asideArgs(routerView{Kind: "codex", Model: "gpt-x"}, "/tmp/out")
	joined := strings.Join(codex, " ")
	for _, part := range []string{"exec --ephemeral", "--ignore-user-config", "-s read-only", "features.shell_tool=false", "features.multi_agent_v2=false", "features.view_image=false",
		"features.unified_exec=false", "features.browser_use=false", "features.computer_use=false", "features.hooks=false", `web_search="disabled"`, "-o /tmp/out", "gpt-x"} {
		if !strings.Contains(joined, part) {
			t.Fatalf("codex args missing %q: %s", part, joined)
		}
	}
	if codex[len(codex)-1] != "-" {
		t.Fatalf("codex must read the prompt from stdin: %v", codex)
	}
}

func TestAsideEnvDropsCollieAndAgentVariables(t *testing.T) {
	got := asideEnv([]string{"PATH=/bin", "COLLIE_TOKEN=x", "COLLIE_WORKER=w", "HERDR_PANE_ID=p", "CLAUDECODE=1", "HOME=/h"})
	if want := []string{"PATH=/bin", "HOME=/h"}; !slices.Equal(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
}

// fakeAsideBin installs a claude stand-in that runs script with stdin piped in.
func fakeAsideBin(t *testing.T, script string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev, had := binCache.Load("claude")
	binCache.Store("claude", bin)
	t.Cleanup(func() {
		if had {
			binCache.Store("claude", prev)
		} else {
			binCache.Delete("claude")
		}
	})
}

func TestRunAsidePipesPreambleAndPrompt(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	fakeAsideBin(t, `input=$(cat); case "$input" in "You are a temporary side-chat assistant."*'"question":"为什么"'*) echo "回答";; *) echo "bad: $input";; esac`)
	reply, err := s.runAside(context.Background(), routerView{Kind: "claude"}, `{"quote":"x","question":"为什么"}`)
	if err != nil || strings.TrimSpace(reply) != "回答" {
		t.Fatalf("reply = %q err=%v", reply, err)
	}
}

func TestRunAsideCancelKillsTheProcess(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	fakeAsideBin(t, "sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.runAside(ctx, routerView{Kind: "claude"}, "{}"); err == nil {
		t.Fatal("want an error after the deadline")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancel took %v", time.Since(start))
	}
}

func asideHTTP(t *testing.T, s *Server, body any) (int, map[string]string) {
	t.Helper()
	data, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	s.superAside(w, httptest.NewRequest(http.MethodPost, "/api/super/aside", bytes.NewReader(data)))
	var resp map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json %q", w.Body.String())
	}
	return w.Code, resp
}

func TestSuperAsideRejectsBadInputAndBusy(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	if code, resp := asideHTTP(t, s, asideRequest{Quote: "q"}); code != http.StatusBadRequest || resp["error"] == "" {
		t.Fatalf("empty question = %d %v", code, resp)
	}
	for range cap(asideSlots) {
		asideSlots <- struct{}{}
	}
	defer func() {
		for range cap(asideSlots) {
			<-asideSlots
		}
	}()
	if code, _ := asideHTTP(t, s, asideRequest{Quote: "q", Question: "q"}); code != http.StatusTooManyRequests {
		t.Fatalf("busy = %d, want 429", code)
	}
}
