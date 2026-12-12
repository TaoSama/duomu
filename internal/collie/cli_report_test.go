package collie

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func useCLITestHub(t *testing.T, url string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv(workerInstanceEnv, "")
	for name, value := range map[string]string{"addr": url, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCLIReportRetriesLostResponseWithSameUUID(t *testing.T) {
	var mu sync.Mutex
	var payloads []string
	var capabilities int
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			mu.Lock()
			capabilities++
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]bool{"request_id": true})
			return
		}
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		payloads = append(payloads, string(payload))
		attempt := len(payloads)
		mu.Unlock()
		if attempt == 1 {
			panic(http.ErrAbortHandler)
		}
		var body map[string]any
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Error(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": body["request_id"], "trigger_id": "t1", "entry_id": "e2"})
	}))
	defer hub.Close()
	useCLITestHub(t, hub.URL)

	if err := cliReport([]string{"--worker", "worker-1", "progress"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 2 || payloads[0] != payloads[1] || capabilities != 1 {
		t.Fatalf("attempts=%d capabilities=%d payloads=%q", len(payloads), capabilities, payloads)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(payloads[0]), &body); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.Parse(body["request_id"].(string))
	if err != nil || id.Version() != 7 {
		t.Fatalf("generated request ID %q: %v, version %d", body["request_id"], err, id.Version())
	}
	if body["text"] != "progress" || body["worker"] != "worker-1" {
		t.Fatalf("frozen body %+v", body)
	}
}

func TestCLIReportDedupSupportedForLeaderCapability(t *testing.T) {
	t.Setenv(leaderCapabilityEnv, "leader-1.capability")
	if !cliReportDedupSupported() {
		t.Fatal("Leader report ID deduplication was not recognized")
	}
}

func TestCLIReportDoesNotRetryExplicitRejection(t *testing.T) {
	var posts, gets int
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets++
			writeJSON(w, http.StatusOK, map[string]bool{"request_id": true})
			return
		}
		posts++
		writeJSON(w, http.StatusConflict, map[string]string{"error": "request ID conflict"})
	}))
	defer hub.Close()
	useCLITestHub(t, hub.URL)

	err := cliReport([]string{"--worker", "worker-1", "--request-id", "fixed-1", "progress"})
	if err == nil || err.Error() != "request ID conflict" || posts != 1 || gets != 0 {
		t.Fatalf("error=%v posts=%d capability checks=%d", err, posts, gets)
	}
}

func TestCLIReportDoesNotRetryOldHubAfterLostResponse(t *testing.T) {
	var posts, gets int
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets++
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		posts++
		panic(http.ErrAbortHandler)
	}))
	defer hub.Close()
	useCLITestHub(t, hub.URL)

	err := cliReport([]string{"--worker", "worker-1", "--request-id", "fixed-old-hub", "progress"})
	if err == nil || !strings.Contains(err.Error(), "--request-id fixed-old-hub") || posts != 1 || gets != 1 {
		t.Fatalf("error=%v posts=%d capability checks=%d", err, posts, gets)
	}
}
