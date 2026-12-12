package collie

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/TaoSama/collie/web"
)

// TestPromptLibraryBrowser exercises the real embedded UI and Hub API without a
// long-lived development service. It is opt-in because it needs Playwright and
// a browser; the ordinary package suite does not depend on either.
func TestPromptLibraryBrowser(t *testing.T) {
	if os.Getenv("COLLIE_TEST_PROMPT_BROWSER") != "1" {
		t.Skip("set COLLIE_TEST_PROMPT_BROWSER=1 to run browser acceptance")
	}
	playwright := os.Getenv("COLLIE_TEST_PLAYWRIGHT")
	if playwright == "" {
		t.Fatal("COLLIE_TEST_PLAYWRIGHT is required")
	}
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	const token = "prompt-library-browser-token"
	sp.s.token = token
	sp.s.web = web.FS
	sp.s.auths = newAuth(sp.db, token)
	sp.s.ext = newExtHost(sp.s, sp, sp.dir)

	listenAddr := os.Getenv("COLLIE_TEST_LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(sp.s.Routes())
	if err := server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	defer func() {
		server.CloseClientConnections()
		server.Close()
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/test/prompt-library-browser.mjs")
	evidence := os.Getenv("PROMPT_LIBRARY_EVIDENCE")
	if evidence == "" {
		evidence = t.TempDir()
	}
	cmd.Env = append(os.Environ(),
		"FIXTURE_HUB_ORIGIN="+server.URL,
		"FIXTURE_HUB_COOKIE="+cookieName+"="+token,
		"PROMPT_LIBRARY_EVIDENCE="+evidence,
	)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("prompt library browser acceptance: %v", err)
	}
}
