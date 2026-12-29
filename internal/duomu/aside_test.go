package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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
func fakeAsideBin(t *testing.T, script string) { fakeAgentBin(t, "claude", script) }

func fakeAgentBin(t *testing.T, name, script string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	restoreAgentBin(t, name)
	binCache.Store(name, bin)
}

// restoreAgentBin puts name's cached program back after the test. Call it
// before changing the entry: every test in the process shares the cache.
func restoreAgentBin(t *testing.T, name string) {
	t.Helper()
	prev, had := binCache.Load(name)
	t.Cleanup(func() {
		if had {
			binCache.Store(name, prev)
		} else {
			binCache.Delete(name)
		}
	})
}

func TestRunAsidePipesPreambleAndPrompt(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	fakeAsideBin(t, `input=$(cat); case "$input" in "You are a temporary side-chat assistant."*'"question":"为什么"'*) echo '{"result":"回答"}';; *) echo "bad: $input";; esac`)
	reply, err := s.runAside(context.Background(), asideRun{Kind: "claude", Prompt: `{"quote":"x","question":"为什么"}`})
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
	if _, err := s.runAside(ctx, asideRun{Kind: "claude", Prompt: "{}"}); err == nil {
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

// argsLogger is a claude stand-in that writes its arguments, one per line,
// and the gateway it was given to log, then answers.
func argsLogger(log string) string {
	return `for a in "$@"; do printf '%s\n' "$a"; done > ` + log + `; echo "BASE=$ANTHROPIC_BASE_URL" >> ` + log + `; cat >/dev/null; echo '{"result":"好"}'`
}

func TestRunAsideLaunchesThroughTheRoutersAlias(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	log := filepath.Join(t.TempDir(), "args")
	fakeAsideBin(t, argsLogger(log))
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "ccx", Kind: "claude", Model: "gw-model",
		raw: []string{"--model", "gw-model", "--dangerously-skip-permissions"}, rawEnv: map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example"}}}}, nil)
	reply, err := s.runAside(t.Context(), asideRun{Kind: "claude", Alias: "ccx", Model: "gw-model", Prompt: "{}"})
	if err != nil || reply != "好" {
		t.Fatalf("reply = %q err=%v", reply, err)
	}
	data, _ := os.ReadFile(log)
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	if got[0] != "--model" || got[1] != "gw-model" || slices.Index(got[2:], "--model") >= 0 {
		t.Fatalf("want the alias's model only: %q", got)
	}
	for _, flag := range []string{"--setting-sources", "--strict-mcp-config", "BASE=https://gw.example"} {
		if !slices.Contains(got, flag) {
			t.Fatalf("missing %s: %q", flag, got)
		}
	}
	if i := slices.Index(got, "--tools"); i < 0 || got[i+1] != "" {
		t.Fatalf("tools must stay off: %q", got)
	}
}

func TestRunAsideRunsAShellAliasInItsShell(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	fakeAsideBin(t, argsLogger(log))
	// The rc greets on stdout and defines the variable the alias reads.
	shell := filepath.Join(dir, "shell")
	line := filepath.Join(dir, "line")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\necho 'welcome back'\nprintf '%s\\nTOK=%s' \"$2\" \"$ANTHROPIC_AUTH_TOKEN\" > "+line+"\nGW=https://shell.example\neval \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "ccx", Kind: "claude", Via: shell,
		raw: []string{"--model", "$GW_MODEL", "--tools", "Bash"}, rawEnv: map[string]string{"ANTHROPIC_BASE_URL": "$GW", "ANTHROPIC_AUTH_TOKEN": "tok-plain"}}}}, nil)
	reply, err := s.runAside(t.Context(), asideRun{Kind: "claude", Alias: "ccx", Prompt: "{}"})
	if err != nil || reply != "好" {
		t.Fatalf("reply = %q err=%v", reply, err)
	}
	// A plain value reaches it through the environment, never the shell's line.
	if data, _ := os.ReadFile(line); strings.Count(string(data), "tok-plain") != 1 || !strings.HasSuffix(string(data), "TOK=tok-plain") {
		t.Fatalf("line = %s", data)
	}
	data, _ := os.ReadFile(log)
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	if !slices.Contains(got, "BASE=https://shell.example") || slices.Contains(got, "Bash") {
		t.Fatalf("args = %q", got)
	}
	if i := slices.Index(got, "--tools"); i < 0 || got[i+1] != "" {
		t.Fatalf("tools must stay off: %q", got)
	}
}

func TestRunAsideKeepsItsIsolationOverTheAlias(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	log := filepath.Join(t.TempDir(), "args")
	fakeAsideBin(t, argsLogger(log))
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "ccx", Kind: "claude", raw: []string{
		"--model", "gw", "--settings", "/x.json", "--tools", "Bash", "--setting-sources", "user,project",
		"--output-format", "stream-json", "--dangerously-skip-permissions", "--mcp-config", "m.json",
		"--plugin-dir", "/p", "--add-dir", "/a", "/b", "--effort=high", "--strict-mcp-config"}}}}, nil)
	if _, err := s.runAside(t.Context(), asideRun{Kind: "claude", Alias: "ccx", Model: "router", Effort: "low", Prompt: "{}"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, gone := range []string{"/x.json", "Bash", "user,project", "stream-json", "--dangerously-skip-permissions", "m.json", "--plugin-dir", "/p", "--add-dir", "/a", "/b", "router", "low"} {
		if slices.Contains(got, gone) {
			t.Fatalf("kept %q: %q", gone, got)
		}
	}
	for flag, want := range map[string]string{"--model": "gw", "--effort": "high", "--tools": "", "--setting-sources": "",
		"--settings": `{"disableAllHooks":true}`, "--output-format": "json", "--mcp-config": `{"mcpServers":{}}`} {
		if i := slices.Index(got, flag); i < 0 || got[i+1] != want || slices.Index(got[i+1:], flag) >= 0 {
			t.Fatalf("%s must be %q once: %q", flag, want, got)
		}
	}
}

func TestRunAsideKeepsCodexReadOnlyOverTheAlias(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	log := filepath.Join(t.TempDir(), "args")
	fakeAgentBin(t, "codex", `for a in "$@"; do printf '%s\n' "$a"; done > `+log+`; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done; cat >/dev/null; echo 答 > "$out"`)
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cx", Kind: "codex", raw: []string{
		"-s", "danger-full-access", "--dangerously-bypass-approvals-and-sandbox", "--yolo", "--search",
		"-c", "model_provider=gw", "-c", "features.shell_tool=true", "-m", "gpt-x", "-c", "mcp_servers.x.command=y"}}}}, nil)
	reply, err := s.runAside(t.Context(), asideRun{Kind: "codex", Alias: "cx", Prompt: "{}"})
	if err != nil || strings.TrimSpace(reply) != "答" {
		t.Fatalf("reply = %q err=%v", reply, err)
	}
	data, _ := os.ReadFile(log)
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	joined := strings.Join(got, " ")
	if got[0] != "exec" || !strings.Contains(joined, "-s read-only") || !strings.Contains(joined, "-c model_provider=gw") || !strings.Contains(joined, "-m gpt-x") {
		t.Fatalf("args = %s", joined)
	}
	for _, gone := range []string{"danger-full-access", "--dangerously-bypass-approvals-and-sandbox", "--yolo", "--search", "features.shell_tool=true", "mcp_servers.x.command=y"} {
		if slices.Contains(got, gone) {
			t.Fatalf("kept %q: %s", gone, joined)
		}
	}
}

func TestRunAsideRunsInItsOwnSession(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	fakeAsideBin(t, `echo $$ > `+pidFile+`; cat >/dev/null; sleep 1; echo '{"result":"好"}'`)
	done := make(chan error, 1)
	go func() {
		_, err := s.runAside(t.Context(), asideRun{Kind: "claude", Prompt: "{}"})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(pidFile)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			// A session leader holds no terminal, so an interactive shell
			// can't be stopped by job control while it reads its rc.
			if sid, err := unix.Getsid(pid); err != nil || sid != pid {
				t.Fatalf("sid = %d (%v), want its own %d", sid, err, pid)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no pid")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAsideRunsOnTheRoutersNode(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	fakeAsideBin(t, `cat >/dev/null; echo '{"result":"节点回答"}'`)
	var got asideRun
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.NodeRoutes().ServeHTTP(w, r)
	}))
	defer node.Close()
	address, err := url.Parse(node.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.herdr.attach(&Machine{ID: "mac", Name: "mac", Online: true, client: &http.Client{Transport: rewriteHost{address.Host}}})
	run := asideRun{Kind: "claude", Model: "m", Prompt: "{}"}
	reply, err := s.asideOn(t.Context(), "mac", run)
	if err != nil || reply != "节点回答" || got != run {
		t.Fatalf("reply = %q err=%v sent=%+v", reply, err, got)
	}
}

func TestClaudeAsideReplyReadsTheResultLine(t *testing.T) {
	if got, err := claudeAsideReply([]byte("greeting\n{\"result\":\"答\"}\n")); err != nil || got != "答" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := claudeAsideReply([]byte(`{"result":"Invalid API key","is_error":true}`)); err == nil || !strings.Contains(err.Error(), "Invalid API key") {
		t.Fatalf("error result: %v", err)
	}
	if _, err := claudeAsideReply([]byte("no json")); err == nil {
		t.Fatal("want an error without a result")
	}
}
