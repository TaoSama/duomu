package duomu

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPromptButtonsCodexProxyBasicRedaction(t *testing.T) {
	const username, password = "proxy@user", "🿿🿿"
	credentials := []byte(username + ":" + password)
	standard := base64.StdEncoding.EncodeToString(credentials)
	cases := []struct {
		name, token                     string
		incomplete, connect, schemeless bool
	}{
		{name: "sse_basic_header", token: "Basic " + standard},
		{name: "sse_raw_standard", token: base64.RawStdEncoding.EncodeToString(credentials)},
		{name: "sse_padded_url_base64", token: base64.URLEncoding.EncodeToString(credentials)},
		{name: "sse_raw_url_base64", token: base64.RawURLEncoding.EncodeToString(credentials)},
		{name: "sse_url_escaped", token: url.QueryEscape(standard), schemeless: true},
		{name: "sse_path_escaped", token: url.PathEscape(standard)},
		{name: "sse_truncated", token: standard, incomplete: true},
		{name: "connect_transport_error", token: url.QueryEscape(standard), connect: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const diagnostic = "proxy diagnostic"
			var hits atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proxy-Authorization") != "Basic "+standard {
					t.Error("proxy did not receive the expected Basic authorization")
				}
				hits.Add(1)
				message := diagnostic + " " + tc.token
				if tc.connect {
					if r.Method != http.MethodConnect {
						t.Error("expected an HTTPS CONNECT request")
					}
					conn, rw, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer func() {
						if err := conn.Close(); err != nil {
							t.Error(err)
						}
					}()
					if _, err := fmt.Fprintf(rw, "HTTP/1.1 502 %s\r\nContent-Length: 0\r\n\r\n", message); err != nil {
						t.Error(err)
						return
					}
					if err := rw.Flush(); err != nil {
						t.Error(err)
					}
					return
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				payload := `{"type":"error","error":{"message":%q}}`
				if tc.incomplete {
					payload = `{"type":"response.incomplete","response":{"incomplete_details":{"reason":%q}}}`
				}
				if _, err := fmt.Fprintf(w, "data: "+payload+"\n\n", message); err != nil {
					t.Error(err)
				}
			}))
			defer proxy.Close()

			proxyURL := url.URL{Scheme: "http", Host: strings.TrimPrefix(proxy.URL, "http://"), User: url.UserPassword(username, password)}
			proxyEnv := proxyURL.String()
			if tc.schemeless {
				proxyEnv = strings.TrimPrefix(proxyEnv, "http://")
			}
			t.Setenv("HTTP_PROXY", proxyEnv)
			t.Setenv("HTTPS_PROXY", proxyEnv)
			t.Setenv("NO_PROXY", "")
			t.Setenv("no_proxy", "")
			baseURL := "http://model.fixture.invalid/v1"
			if tc.connect {
				baseURL = "https://model.fixture.invalid/v1"
			}
			s := newCodexPromptPreviewFixture(t, baseURL, "")
			_, err := s.runAsideStream(t.Context(), asideRun{Kind: "codex", Model: "gpt-5.4", Prompt: "fixture", Preview: true}, nil)
			if err == nil || errors.Is(err, errSmallModelTruncated) != tc.incomplete {
				t.Fatal("direct error has the wrong classification")
			}

			var hubLog bytes.Buffer
			old := log.Writer()
			log.SetOutput(&hubLog)
			defer log.SetOutput(old)
			sse := codexPromptPreviewSSE(s)
			if !strings.Contains(sse, "event: error") || strings.Contains(sse, "event: done") || strings.Contains(sse, `"code":"truncated"`) != tc.incomplete {
				t.Error("preview did not emit the expected SSE error class")
			}
			if hits.Load() != 2 {
				t.Errorf("proxy hits = %d, want 2 (direct and preview)", hits.Load())
			}
			for outlet, message := range map[string]string{"direct error": err.Error(), "hub log": hubLog.String(), "browser SSE": sse} {
				if strings.Contains(message, strings.TrimPrefix(tc.token, "Basic ")) || strings.Contains(message, password) {
					t.Errorf("%s leaked a proxy credential", outlet)
				}
				if !tc.incomplete && (!strings.Contains(message, diagnostic) || !strings.Contains(message, "[REDACTED]")) {
					t.Errorf("%s lacks the sanitized proxy diagnostic", outlet)
				}
			}
		})
	}
}

func TestPromptButtonsCodexAliasProfileValidation(t *testing.T) {
	var defaultHits, profileHits atomic.Int32
	upstream := func(hits *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
				return
			}
			hits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if _, err := io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"ok"}

data: {"type":"response.completed"}

`); err != nil {
				t.Error(err)
			}
		}))
	}
	defaultServer, profileServer := upstream(&defaultHits), upstream(&profileHits)
	defer defaultServer.Close()
	defer profileServer.Close()
	s := newCodexPromptPreviewFixture(t, defaultServer.URL, profileServer.URL)
	s.currentSuper().mu.Lock()
	s.currentSuper().st.Settings.RouterAlias = "cx-test"
	s.currentSuper().mu.Unlock()
	run := func(t *testing.T, args string, wantProfileHits int32, wantError string) {
		t.Helper()
		defaultHits.Store(0)
		profileHits.Store(0)
		alias, ok := parseLauncher("cx-test", "codex "+args)
		if !ok {
			t.Fatal("could not parse the launcher alias")
		}
		s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
		sse := codexPromptPreviewSSE(s)
		if defaultHits.Load() != 0 || profileHits.Load() != wantProfileHits {
			t.Errorf("requests (default/profile) = %d/%d, want 0/%d", defaultHits.Load(), profileHits.Load(), wantProfileHits)
		}
		if wantError != "" {
			if !strings.Contains(sse, "event: error") || !strings.Contains(sse, wantError) || strings.Contains(sse, "event: done") {
				t.Errorf("expected profile error (%s) without done, got %s", wantError, sse)
			}
		} else if !strings.Contains(sse, "event: done") || strings.Contains(sse, "event: error") {
			t.Errorf("expected successful preview, got %s", sse)
		}
	}

	valid := []string{"-p good", "-pgood", "-p=good", "--profile good", "--profile=good"}
	for _, args := range valid {
		t.Run("valid/"+args, func(t *testing.T) { run(t, args, 1, "") })
	}
	for _, args := range []string{"-p=", "--profile=", "-p", "--profile", "-p bad.dot", "-pbad.dot", "--profile bad.dot", "--profile=bad.dot", "--profile missing"} {
		t.Run("invalid/"+args, func(t *testing.T) { run(t, args, 0, "Codex profile") })
	}
	for _, args := range []string{"-pgood=tail", "-pgood=", "-p -pgood", "--profile --profile=good", "--profile bad.dot --profile=good", "--profile=good -pgood=tail", "-m --profile=good", "-p good -c -pgood"} {
		t.Run("edge/"+args, func(t *testing.T) { run(t, args, 0, "profile") })
	}
	for _, first := range valid {
		for _, second := range valid {
			args := first + " " + second
			t.Run("duplicate/"+args, func(t *testing.T) { run(t, args, 0, "重复") })
		}
	}
}

func newCodexPromptPreviewFixture(t *testing.T, defaultURL, profileURL string) *Server {
	t.Helper()
	home := t.TempDir()
	config := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "default_fixture"
[model_providers.default_fixture]
base_url = %q
[model_providers.profile_fixture]
base_url = %q
[profiles.good]
model_provider = "profile_fixture"
`, defaultURL, profileURL)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	s, _ := newHandoverTestEnv(t)
	s.setExt(newExtHost(s, s.currentSuper(), s.home))
	fakeAgentBin(t, "codex", "exit 99")
	s.currentSuper().mu.Lock()
	s.currentSuper().st.Settings.RouterKind = "codex"
	s.currentSuper().st.Settings.RouterModel = "gpt-5.4"
	s.currentSuper().mu.Unlock()
	return s
}

func codexPromptPreviewSSE(s *Server) string {
	rec := httptest.NewRecorder()
	s.superPromptPreview(rec, httptest.NewRequest("POST", "/api/prompt-preview", strings.NewReader(`{"quote":"原文","question":"大白话","stream":true}`)))
	return rec.Body.String()
}
