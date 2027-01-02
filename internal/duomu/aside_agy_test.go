package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const agyAsideSuccess = `{"event":"result","result":{"status":"SUCCESS","response":"  把查过的结果存起来，下次直接用。\n"}}`

func TestSuperAsideAntigravity(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))
	s.currentSuper().st.Settings.RouterKind = "antigravity"
	input := filepath.Join(t.TempDir(), "input")
	fakeAgentBin(t, "agy", "cat > "+shellQuote(input)+
		"\nprintf '%s\\n' 'shell banner' '{\"event\":\"step_update\"}' '"+agyAsideSuccess+"'")
	body := asideRequest{
		Quote: "用缓存减少重复查询。", Question: "请用大白话重讲",
		History: []handoverTurn{{Role: "user", Text: "先前的问题"}},
	}
	for _, preview := range []bool{false, true} {
		body.Preview = preview
		code, reply := asideHTTP(t, s, body)
		if code != http.StatusOK || reply["reply"] != "把查过的结果存起来，下次直接用。" {
			t.Fatalf("preview=%v status=%d reply=%v", preview, code, reply)
		}
		data, err := os.ReadFile(input)
		if err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Event   string            `json:"event"`
			Message map[string]string `json:"message"`
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatal(err)
		}
		want := body
		if preview {
			want.History = nil
		}
		if frame.Event != "user" || frame.Message["role"] != "user" || frame.Message["content"] != asidePreamble+want.prompt() {
			t.Fatalf("preview=%v input=%s", preview, data)
		}
	}
	if len(s.currentSuper().st.Entries) != 0 {
		t.Fatal("aside wrote to the main transcript")
	}
}

func TestSuperAsideAntigravityWithAlias(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))
	s.currentSuper().st.Settings.RouterKind = "antigravity"
	s.currentSuper().st.Settings.RouterAlias = "agyn"
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{
		{Name: "agyn", Kind: "agy", raw: []string{"--model", "gemini-4-neon", "--effort", "high"}},
	}}, nil)
	fakeAgentBin(t, "agy", `test "$1 $2 $3 $4" = "--model gemini-4-neon --effort high" || exit 2
cat >/dev/null || exit 2
printf '%s\n' '`+agyAsideSuccess+`'`)

	code, reply := asideHTTP(t, s, asideRequest{Quote: "原文", Question: "重讲", Preview: true})
	if code != http.StatusOK || reply["reply"] != "把查过的结果存起来，下次直接用。" {
		t.Fatalf("status=%d reply=%v", code, reply)
	}
}

func TestSuperAsideRejectsUnknownEngine(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.currentSuper().st.Settings.RouterKind = "other"
	code, reply := asideHTTP(t, s, asideRequest{Quote: "原文", Question: "解释"})
	if code != http.StatusConflict || reply["code"] != "aside_unsupported_engine" || !strings.Contains(reply["error"], "Antigravity") {
		t.Fatalf("status=%d reply=%v", code, reply)
	}
}

func TestRunAsideAgyAliasAndModel(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	argsFile := filepath.Join(t.TempDir(), "args")
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "0")
	fakeAgentBin(t, "agy", `printf '%s\n' "$@" "HOME=$HOME" "UPDATE=$AGY_CLI_DISABLE_AUTO_UPDATE" "GATEWAY=$AGY_LLM_GATEWAY_URL" > `+
		shellQuote(argsFile)+"\ncat >/dev/null\nprintf '%s\\n' '"+agyAsideSuccess+"'")
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{
		{Name: "agyn", Kind: "agy", raw: []string{"--model=gemini-4-neon", "--effort", "high",
			"--conversation", "existing", "--dangerously-skip-permissions", "--fallback-model", "other",
			"--output-format", "text", "--remote-agent"},
			rawEnv: map[string]string{"AGY_LLM_GATEWAY_URL": "https://gateway.example"}},
		{Name: "agyl", Kind: "agy", raw: []string{"--model", "gemini-4-neon-high"}},
	}}, nil)
	for _, tc := range []struct {
		alias, model, effort, gateway string
	}{
		{alias: "agyn", model: "gemini-4-neon", effort: "high", gateway: "https://gateway.example"},
		{alias: "agyl", model: "gemini-4-neon-high"},
		{model: "gemini-4-carbon", effort: "low"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			_, err := s.runAside(t.Context(), asideRun{Kind: "agy", Alias: tc.alias, Model: "gemini-4-carbon", Effort: "low", Prompt: "{}"})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			var gotHome string
			var filtered []string
			for _, line := range got {
				if v, ok := strings.CutPrefix(line, "HOME="); ok {
					gotHome = v
					continue
				}
				filtered = append(filtered, line)
			}
			if gotHome == "" || gotHome == os.Getenv("HOME") || !strings.HasSuffix(gotHome, filepath.Join("", "agy-home")) {
				t.Fatalf("expected isolated per-call agy HOME, got %q (real HOME=%q)", gotHome, os.Getenv("HOME"))
			}
			want := []string{"--no-server", "--sandbox", "--disable-slash-commands", "--input-format", "stream-json",
				"--output-format", "stream-json", "--print-timeout", asideTimeout.String(), "-p=",
				"UPDATE=1", "GATEWAY=" + tc.gateway, "--model", tc.model}
			if tc.effort != "" {
				want = append(want, "--effort", tc.effort)
			}
			// Check model and effort pairs as well as the absence of extra flags.
			if m, e := launchFlags("agy", filtered); m != tc.model || e != tc.effort {
				t.Fatalf("model/effort = %q/%q, args = %q", m, e, filtered)
			}
			slices.Sort(filtered)
			slices.Sort(want)
			if !slices.Equal(filtered, want) {
				t.Fatalf("args=%q want=%q", filtered, want)
			}
		})
	}
}

func TestRunAsideAgyOutput(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	for _, tc := range []struct {
		name, script, reply, err string
	}{
		{name: "JSON", script: `echo '{"status":"SUCCESS","response":" 干净的正文 "}'`, reply: "干净的正文"},
		{name: "JSON error in successful exit", script: `echo '{"status":"ERROR","error":"quota exceeded"}'`, err: "quota exceeded"},
		{name: "stream error", script: `echo '{"event":"result","result":{"status":"ERROR","error":"quota exceeded"}}'; exit 1`, err: "quota exceeded"},
		{name: "stderr", script: `echo 'authentication required' >&2; exit 1`, err: "authentication required"},
		{name: "plain stdout failure", script: `echo 'invalid model'; exit 2`, err: "invalid model"},
		{name: "banner is not a result", script: `echo 'shell banner'; echo '{"event":"step_update"}'`, err: "agy gave no result"},
		{name: "empty result", script: `echo '{"status":"SUCCESS","response":"  "}'`, err: "agy gave no result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeAgentBin(t, "agy", "cat >/dev/null\n"+tc.script)
			got, err := s.runAside(t.Context(), asideRun{Kind: "agy", Prompt: "{}"})
			if got != tc.reply || tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("reply=%q err=%v", got, err)
			}
		})
	}
}

func TestRunAsideAgyStopsAndCleansUp(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	for _, explicit := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		place := filepath.Join(t.TempDir(), "state")
		fakeAgentBin(t, "agy", `printf '%s\n' "$$" "$PWD" > `+shellQuote(place)+"\nexec sleep 30")
		done := make(chan error, 1)
		go func() {
			_, err := s.runAside(ctx, asideRun{Kind: "agy", Prompt: "{}"})
			done <- err
		}()
		var pid int
		var dir string
		for ctx.Err() == nil {
			if data, err := os.ReadFile(place); err == nil {
				fields := strings.Split(strings.TrimSpace(string(data)), "\n")
				if len(fields) == 2 {
					pid = atoi(fields[0])
					dir = fields[1]
					break
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		want := context.DeadlineExceeded
		if explicit {
			cancel()
			want = context.Canceled
		}
		select {
		case err := <-done:
			if !errors.Is(err, want) {
				t.Errorf("wanted %v, got %v", want, err)
			}
		case <-time.After(5 * time.Second):
			t.Error("agy did not exit after cancellation")
		}
		cancel()
		if pid <= 0 || !errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			t.Errorf("agy was not started and reaped, pid=%d", pid)
		}
		if _, err := os.Stat(dir); dir == "" || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("working directory %q was not removed: %v", dir, err)
		}
	}
}
