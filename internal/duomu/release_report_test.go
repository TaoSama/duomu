package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestReleaseNotesReportRequiresAuthorizedCaller(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.token = "fixture-master"
	sp.s.auths = newAuth(sp.db, sp.s.token)
	code, _ := sp.s.auths.newCode("machine")
	device, token, err := sp.s.auths.redeem(code, "machine", "release fixture", "linux")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("COLLIE_HOME", t.TempDir())
	t.Setenv("HERDR_PANE_ID", "")
	config, err := json.Marshal(nodeConfig{Hub: server.URL, ID: device.ID, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodeConfigPath(), config, 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := cliCall(http.MethodPost, "/hooks/deploy", map[string]string{"text": "fixture"}); err == nil || err.Error() != "bad hook key" {
		t.Fatalf("old webhook: expected token rejection, got %v", err)
	}
	const message = "BLOCKED: fixture release notes"
	args := []string{"--client-id", "release-notes:fixture:7", message}
	var httpErr *cliHTTPError
	if err := cliSay(args); !errors.As(err, &httpErr) || httpErr.Status != http.StatusForbidden {
		t.Fatalf("paired machine must be denied: %v", err)
	}
	t.Setenv("DUOMU_HUB_URL", server.URL)
	t.Setenv("DUOMU_CALLER_TOKEN", sp.s.token)
	for range 2 {
		if err := cliSay(args); err != nil {
			t.Fatal(err)
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Entries) != 1 || sp.st.Entries[0].Text != message || sp.st.Entries[0].Thread != mainThread {
		t.Fatalf("wanted one main-chat report, got %+v", sp.st.Entries)
	}
	if len(sp.st.Triggers) != 1 || sp.st.Triggers[0].Action != "respond" {
		t.Fatalf("wanted one Router notification, got %+v", sp.st.Triggers)
	}
}
