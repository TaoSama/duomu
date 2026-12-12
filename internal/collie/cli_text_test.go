package collie

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestCLIMessageBody(t *testing.T) {
	type request struct {
		path string
		body map[string]string
	}
	requests := make(chan request, 2)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- request{r.URL.Path, body}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hub.Close()
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv(workerInstanceEnv, "")
	for name, value := range map[string]string{"addr": hub.URL, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	const diagnostic = "请检查未找到命令：example 的原因"
	const stdinText = diagnostic + "\nKeep `go test` and $PATH literal.\n"
	const ordinary = "Discuss command not found and no such file or directory."
	commands := []struct {
		name, path, key string
		args            []string
		fields          map[string]string
	}{
		{"reply", "/api/super/reply", "text", []string{"--re", "t1"}, map[string]string{"re": "t1", "cwd": cwd}},
		{"send", "/api/super/send", "text", []string{"worker", "--thread", "chat:other"}, map[string]string{"to": "worker", "thread": "chat:other"}},
		{"spawn", "/api/super/spawn", "task", []string{"--name", "worker"}, map[string]string{"name": "worker"}},
		{"report", "/api/super/report", "text", []string{"--worker", "worker"}, map[string]string{"worker": "worker"}},
		{"say", "/api/super/say", "text", nil, nil},
		{"timer", "/api/super/timers", "text", []string{"add", "in 30m", "--to", "worker"}, map[string]string{"spec": "in 30m", "target": "worker"}},
		{"hook", "/hooks/sample", "text", []string{"sample", "--from", "tester"}, map[string]string{"from": "tester"}},
	}
	cases := []struct {
		name  string
		args  []string
		stdin string
		want  string
	}{
		{"implicit stdin", nil, stdinText, stdinText},
		{"explicit stdin", []string{"-"}, stdinText, stdinText},
		{"ordinary positional text", []string{ordinary}, "", ordinary},
		{"reject positional diagnostic", []string{diagnostic}, "", ""},
		{"force between body args", []string{"prefix", "--force", diagnostic}, "", "prefix " + diagnostic},
		{"force false still rejects", []string{"--force=false", diagnostic}, "", ""},
		{"force after -- is literal", []string{"--", "literal --force"}, "", "literal --force"},
		{"force after -- cannot bypass guard", []string{"--", diagnostic, "--force"}, "", ""},
	}
	for _, cmd := range commands {
		for _, tc := range cases {
			t.Run(cmd.name+"/"+tc.name, func(t *testing.T) {
				stdin, err := os.CreateTemp(dir, "stdin")
				if err != nil {
					t.Fatal(err)
				}
				previous := os.Stdin
				os.Stdin = stdin
				t.Cleanup(func() {
					os.Stdin = previous
					if err := stdin.Close(); err != nil {
						t.Error(err)
					}
				})
				if _, err := stdin.WriteString(tc.stdin); err != nil {
					t.Fatal(err)
				}
				if _, err := stdin.Seek(0, 0); err != nil {
					t.Fatal(err)
				}

				err = cliCommands[cmd.name](slices.Concat(cmd.args, tc.args))
				if tc.want == "" {
					if err == nil || !strings.Contains(err.Error(), "<<'EOF'") || !strings.Contains(err.Error(), "--force") {
						t.Errorf("want diagnostic error with recovery steps, got %v", err)
					}
					select {
					case got := <-requests:
						t.Fatalf("rejected body reached the hub: %+v", got)
					default:
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				select {
				case got := <-requests:
					if got.path != cmd.path || got.body[cmd.key] != tc.want {
						t.Errorf("got %+v, want %s with %q", got, cmd.path, tc.want)
					}
					for key, want := range cmd.fields {
						if got.body[key] != want {
							t.Errorf("%s = %q, want %q", key, got.body[key], want)
						}
					}
				default:
					t.Fatal("no request reached the hub")
				}
			})
		}
	}
}

func TestTextArg(t *testing.T) {
	unread := iotest.ErrReader(errors.New("unexpected stdin read"))
	cases := []struct {
		name    string
		args    []string
		in      io.Reader
		tty     bool
		want    string
		wantErr string
	}{
		{"tty needs a body", nil, unread, true, "", "text is required"},
		{"dash reads from tty", []string{"-"}, strings.NewReader("body\n"), true, "body\n", ""},
		{"empty pipe", nil, strings.NewReader(""), false, "", "text is required"},
		{"whitespace pipe", nil, strings.NewReader(" \t\n"), false, "", "text is required"},
		{"whitespace arg leaves stdin unread", []string{" \t"}, unread, false, "", "text is required"},
		{"empty arg preserves stdin fallback", []string{""}, strings.NewReader("body"), false, "body", ""},
		{"dash without stdin", []string{"-"}, nil, false, "", "stdin is unavailable"},
		{"stdin read error", []string{"-"}, iotest.ErrReader(errors.New("read failed")), false, "", "read failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := textArg(tc.args, tc.in, tc.tty, true)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("textArg = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestCLIMessageMissingOperand(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	for _, tc := range []struct {
		command string
		args    []string
		usage   string
	}{
		{"send", []string{"--thread", "chat:main"}, "usage: collie send [--task tasks/<slug>.md] <worker>"},
		{"timer", []string{"add", "--to", "worker"}, "usage: collie timer add"},
		{"hook", []string{"--from", "tester"}, "usage: collie hook <source>"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if err := cliCommands[tc.command](tc.args); err == nil || !strings.HasPrefix(err.Error(), tc.usage) {
				t.Fatalf("error = %v, want usage for missing operand", err)
			}
		})
	}
}

func TestShellDiagnostic(t *testing.T) {
	for _, text := range []string{
		"prefix bash: line 1: foo: command not found suffix",
		"bash: foo: command not found",
		"/bin/bash: line 1: ./nonexistent: No such file or directory",
		"bash: line 1: ~/foo: no such file or directory",
		"bash: line 1: ext:larkx:oc_123: command not found",
		"bash: line 1: @all: command not found",
		"zsh: command not found: foo",
		"zsh:1: command not found: foo",
		"zsh:1: no such file or directory: ./foo",
		"zsh: ./foo: no such file or directory",
		"zsh:1: command not found: ext:larkx:oc_123",
		"zsh:1: no such file or directory: ~/foo+bar",
		"prefix /bin/sh: 1: ext:larkx:oc_123: not found suffix",
		"sh: @all: not found",
		"dash: 1: ./foo+bar: not found",
		"请检查未找到命令：示例",
		"请检查未找到命令：@all。",
		"未找到命令：ext:larkx:oc_123",
		"未找到命令：~/foo+bar",
	} {
		if !shellDiagnostic.MatchString(text) {
			t.Errorf("missed shell diagnostic in %q", text)
		}
	}
	for _, text := range []string{
		"Did you see \"command not found\"?",
		"Please report no such file or directory errors.",
		"zsh: explain command not found",
		"未找到命令：",
		"未找到命令：...",
		"未找到命令：！？",
		"未找到命令： --",
		"zsh: command not found: .",
		"sh: 1: ...: not found",
		"sh: 1: foo: not foundry",
		"bash: line 1: …: No such file or directory",
		"阅读 `$PATH` 和 `go test`。",
	} {
		if shellDiagnostic.MatchString(text) {
			t.Errorf("matched ordinary text %q", text)
		}
	}
}

func TestCLIHeredocTemplates(t *testing.T) {
	for _, example := range []string{
		"{{BIN}} reply --re t123 <<'EOF'\nHere is the result.\nEOF",
		"{{BIN}} send WORKER <<'EOF'\nCheck the log before retrying.\nEOF",
		"{{BIN}} spawn --name WORKER <<'EOF'\nInvestigate the failed build and report the cause.\nEOF",
	} {
		if !strings.Contains(routerDoc, example) {
			t.Errorf("router template missing %q", example)
		}
	}
	if prompt := workerBrief("/path/to/collie", &Worker{Name: "test", Thread: mainThread, Task: "test brief"}); !strings.Contains(prompt, "/path/to/collie report --worker test <<'EOF'\nYour report\nEOF") {
		t.Errorf("worker prompt missing heredoc example:\n%s", prompt)
	}
}
