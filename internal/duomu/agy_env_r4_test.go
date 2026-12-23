package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyR4P0CappedBuf16KiBNumericPasswordTruncationRedaction(t *testing.T) {
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "agy")
	oldBin, hadBin := binCache.Swap("agy", bin)
	t.Cleanup(func() {
		if hadBin {
			binCache.Store("agy", oldBin)
		} else {
			binCache.Delete("agy")
		}
		resetShellProxyCache()
	})
	for _, k := range append(append([]string{}, agyProxyEnvKeys...),
		"DISPLAY", "WAYLAND_DISPLAY", "SSH_CONNECTION", "SSH_CLIENT") {
		t.Setenv(k, "")
	}

	home := t.TempDir()

	// Exact 16KiB boundary truncation test: leading whitespace collapses in
	// strings.TrimSpace/oneLine so the 16KiB cut point lands inside the
	// returned 240-char error snippet, slicing right through numeric/alpha
	// proxy passwords, token=, and Bearer tokens, followed by exit 7.
	cases := []struct {
		name     string
		payload  string
		cutAfter int // bytes of payload kept before 16KiB cap
		leaks    []string
	}{
		{
			name:     "numeric password >65535 cut mid-digits at 16KiB",
			payload:  "http://user:9876543210@host.example:8080",
			cutAfter: len("http://user:98765"),
			leaks:    []string{"98765", "user:"},
		},
		{
			name:     "numeric password in valid port range cut mid-digits at 16KiB",
			payload:  "http://user:1234567890@host.example:8080",
			cutAfter: len("http://user:12345"),
			leaks:    []string{"12345", "user:"},
		},
		{
			name:     "numeric password with leading zeros cut mid-digits at 16KiB",
			payload:  "socks5://user:00123456@host.example:1080",
			cutAfter: len("socks5://user:00123"),
			leaks:    []string{"00123", "user:"},
		},
		{
			name:     "alpha password cut mid-password at 16KiB",
			payload:  "https://u:r4alphasecret@host.example:8080",
			cutAfter: len("https://u:r4alpha"),
			leaks:    []string{"r4alpha", "u:"},
		},
		{
			name:     "inline token= cut mid-value at 16KiB",
			payload:  "token=r4tok9876543210",
			cutAfter: len("token=r4tok987"),
			leaks:    []string{"r4tok987"},
		},
		{
			name:     "Bearer token cut mid-value at 16KiB",
			payload:  "Bearer r4bear9876543210",
			cutAfter: len("Bearer r4bear98"),
			leaks:    []string{"r4bear98"},
		},
	}

	s := &Server{home: home}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			padLen := (16 << 10) - tc.cutAfter
			errFile := filepath.Join(home, "stderr.bin")
			raw := bytes.Repeat([]byte(" "), padLen)
			raw = append(raw, []byte(tc.payload+"\n")...)
			if err := os.WriteFile(errFile, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\ncat >/dev/null\ncat " + shellQuote(errFile) + " >&2\nexit 7\n"
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}

			assertClean := func(t *testing.T, path, text string) {
				t.Helper()
				for _, bad := range tc.leaks {
					if strings.Contains(text, bad) {
						t.Fatalf("%s leaked %q in: %s", path, bad, text)
					}
				}
			}

			if _, err := s.runAside(t.Context(), asideRun{Kind: "agy", Prompt: "hi"}); err == nil {
				t.Fatal("runAside: expected exit 7 error")
			} else {
				assertClean(t, "runAside", err.Error())
			}

			body, _ := json.Marshal(asideRun{Kind: "agy", Prompt: "hi"})
			rec := httptest.NewRecorder()
			s.nodeAsideStream(rec, httptest.NewRequest(http.MethodPost, nodeAsideStreamPath, bytes.NewReader(body)))
			assertClean(t, "nodeAsideStream", rec.Body.String())

			if err := s.runHeadlessTurn(t.Context(), headlessReq{
				kind: "agy", bin: bin, cwd: home, session: "sess-r4", text: "hi",
			}); err == nil {
				t.Fatal("runHeadlessTurn: expected exit 7 error")
			} else {
				assertClean(t, "runHeadlessTurn", err.Error())
			}
		})
	}

	t.Run("redactAgyErrorText scrubs standalone truncated numeric URL creds while preserving normal host:port", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			env  []string
			leak string
		}{
			{in: "dial failed: http://user:98765", leak: "98765"},
			{in: "dial failed: https://u:99887", leak: "99887"},
			{in: "dial failed: socks5://user:00123", leak: "00123"},
			{in: "dial failed: http://user:12345", env: []string{"HTTPS_PROXY=http://user:123456789@127.0.0.1:8080"}, leak: "12345"},
		} {
			got := redactAgyErrorText(tc.in, tc.env)
			if strings.Contains(got, tc.leak) {
				t.Fatalf("redactAgyErrorText(%q) leaked %q -> %q", tc.in, tc.leak, got)
			}
		}

		// Normal host:port URLs must not be over-redacted.
		for _, safe := range []string{
			"dial tcp http://host:8080: connection refused",
			"connect failed: http://127.0.0.1:8080",
			"connect failed: https://proxy.example:3128",
		} {
			if got := redactAgyErrorText(safe); got != safe {
				t.Fatalf("redactAgyErrorText(%q) altered normal host:port -> %q", safe, got)
			}
		}
	})
}
