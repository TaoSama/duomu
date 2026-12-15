package duomu

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCommandFamilyArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		action  string
		key     string
		help    bool
		wantErr string
	}{
		{"no args", nil, "", "", false, "usage"},
		{"top help long", []string{"--help"}, "", "", true, ""},
		{"top help short", []string{"-h"}, "", "", true, ""},
		{"top help word", []string{"help"}, "", "", true, ""},
		{"ls", []string{"ls"}, "ls", "", false, ""},
		{"list alias", []string{"list"}, "ls", "", false, ""},
		{"ls help", []string{"ls", "--help"}, "ls", "", true, ""},
		{"ls short help", []string{"ls", "-h"}, "ls", "", true, ""},
		{"ls extra", []string{"ls", "extra"}, "", "", false, "usage"},
		{"rm", []string{"rm", "lark-cli:a"}, "rm", "lark-cli:a", false, ""},
		{"rm alias delete", []string{"delete", "lark-cli:a"}, "rm", "lark-cli:a", false, ""},
		{"rm help", []string{"rm", "--help"}, "rm", "", true, ""},
		{"rm missing key", []string{"rm"}, "", "", false, "usage"},
		{"rm two keys", []string{"rm", "lark-cli:a", "lark-cli:b"}, "", "", false, "usage"},
		{"unknown sub", []string{"add", "x"}, "", "", false, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := parseCommandFamilyArgs(tc.args)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if req.help != tc.help || req.action != tc.action || req.key != tc.key {
				t.Fatalf("req = %+v, want action=%q key=%q help=%v", req, tc.action, tc.key, tc.help)
			}
		})
	}
}

func captureCommandStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

func TestCLICommandFamilyViaFakeHub(t *testing.T) {
	var gotPath, gotBody string
	var gotMethod string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		switch r.URL.Path {
		case "/api/super/command-families":
			writeJSON(w, http.StatusOK, map[string]any{"families": []string{"lark-cli:alpha", "lark-cli:beta"}})
		case "/api/super/command-families/delete":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()

	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "addr"), []byte(hub.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := captureCommandStdout(t, func() error { return cliCommandFamily([]string{"ls"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "lark-cli:alpha") || !strings.Contains(out, "lark-cli:beta") {
		t.Fatalf("ls output = %q", out)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/super/command-families" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}

	out, err = captureCommandStdout(t, func() error { return cliCommandFamily([]string{"rm", "lark-cli:alpha"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"ok":true`) {
		t.Fatalf("rm output = %q", out)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/super/command-families/delete" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	var body map[string]string
	if json.Unmarshal([]byte(gotBody), &body) != nil || body["key"] != "lark-cli:alpha" {
		t.Fatalf("delete body = %q", gotBody)
	}

	// Invalid key is rejected offline before any request.
	before := gotPath
	_, err = captureCommandStdout(t, func() error { return cliCommandFamily([]string{"rm", "bad-key"}) })
	if err == nil || !errors.Is(err, ErrInvalidCommandFamilyKey) {
		t.Fatalf("invalid rm key err = %v", err)
	}
	if gotPath != before {
		t.Fatal("invalid key reached the hub")
	}

	// Help is local and mentions the command.
	out, err = captureCommandStdout(t, func() error { return cliCommandFamily([]string{"--help"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "command-family") || !strings.Contains(out, "rm <key>") {
		t.Fatalf("help output = %q", out)
	}

	// No args is a usage error.
	if err := cliCommandFamily(nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("no-args err = %v", err)
	}
}

func TestCLICommandFamilyEmptyListMessage(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"families": []string{}})
	}))
	defer hub.Close()
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "addr"), []byte(hub.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureCommandStdout(t, func() error { return cliCommandFamily([]string{"ls"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "没有已授权") {
		t.Fatalf("empty ls output = %q", out)
	}
}
