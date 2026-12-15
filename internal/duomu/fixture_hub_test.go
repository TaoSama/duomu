package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

const fixtureHubToken = "fixture-hub-test-token"

type fixtureRecord struct {
	Path    string          `json:"path,omitempty"`
	Event   string          `json:"event,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

func TestRecordFixtureHub(t *testing.T) {
	file := os.Getenv("COLLIE_FIXTURE_RECORDING")
	playwright := os.Getenv("COLLIE_TEST_PLAYWRIGHT")
	if file == "" && playwright == "" {
		t.Skip("set COLLIE_FIXTURE_RECORDING or COLLIE_TEST_PLAYWRIGHT")
	}
	if file == "" {
		file = filepath.Join(t.TempDir(), "hub.jsonl")
	}
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.token = fixtureHubToken
	sp.s.web = web.FS
	sp.s.auths = newAuth(sp.db, fixtureHubToken)
	now := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	seed := func(text string) {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
			Text: text, Options: []string{"Proceed", "Hold"}, At: now.Add(time.Duration(len(sp.st.Entries)) * time.Second),
		})
	}
	seed("Fixture: snapshot is ready")
	server := httptest.NewServer(sp.s.Routes())
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	get := func(path string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+fixtureHubToken)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		return resp
	}
	var recording bytes.Buffer
	enc := json.NewEncoder(&recording)
	write := func(record fixtureRecord) {
		t.Helper()
		if err := enc.Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/api/session", "/api/super?workers=summary&startup=1"} {
		resp := get(path)
		var payload json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		write(fixtureRecord{Path: path, Payload: payload})
	}

	streamPath := "/api/events?workers=summary"
	if os.Getenv("COLLIE_FIXTURE_COMPACT") == "1" {
		streamPath += "&entries=0"
	}
	stream := get(streamPath)
	defer stream.Body.Close()
	sc := bufio.NewScanner(stream.Body)
	sc.Buffer(make([]byte, 4096), 1024*1024)
	var event string
	var stateSeen, secondSuper bool
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			event = name
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && (event == "state" || event == "super") {
			write(fixtureRecord{Event: event, Payload: json.RawMessage(data)})
			if event == "state" && !stateSeen {
				stateSeen = true
				seed("Fixture: update arrived over SSE")
			}
			if event == "super" && strings.Contains(data, "update arrived over SSE") {
				secondSuper = true
				break
			}
		}
	}
	if !stateSeen || !secondSuper {
		t.Fatalf("incomplete recording: state=%t, second super=%t, error=%v", stateSeen, secondSuper, sc.Err())
	}
	if err := stream.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, recording.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if playwright != "" {
		cmd := exec.CommandContext(ctx, "node", "../../scripts/test/fixture-hub/browser.mjs")
		cmd.Env = append(os.Environ(), "FIXTURE_HUB_ORIGIN="+server.URL,
			"FIXTURE_HUB_COOKIE="+cookieName+"="+fixtureHubToken, "FIXTURE_HUB_RECORDING="+file)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("browser replay: %v", err)
		}
	}
}
