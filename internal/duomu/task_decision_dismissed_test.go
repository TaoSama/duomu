package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Only a dismissed decision is marked. One that is still open, answered or
// expired without an answer is not.
func TestTaskListMarksDismissedDecision(t *testing.T) {
	for _, tc := range []struct {
		name      string
		settle    func(t *testing.T, sp *Super, call func(method, path string, body any) *httptest.ResponseRecorder, id string)
		open      bool
		dismissed bool
	}{
		{name: "open", settle: func(*testing.T, *Super, func(method, path string, body any) *httptest.ResponseRecorder, string) {}, open: true},
		{name: "dismissed", dismissed: true, settle: func(t *testing.T, _ *Super, call func(method, path string, body any) *httptest.ResponseRecorder, id string) {
			if rec := call(http.MethodPost, "/api/super/dismiss", map[string]string{"id": id}); rec.Code != http.StatusOK {
				t.Fatalf("dismiss = %d %s", rec.Code, rec.Body)
			}
		}},
		{name: "answered", settle: func(t *testing.T, _ *Super, call func(method, path string, body any) *httptest.ResponseRecorder, id string) {
			if rec := call(http.MethodPost, "/api/super/say", map[string]string{"text": "Proceed", "re": id}); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
				t.Fatalf("answer = %d %s", rec.Code, rec.Body)
			}
		}},
		{name: "expired", settle: func(t *testing.T, sp *Super, _ func(method, path string, body any) *httptest.ResponseRecorder, id string) {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			entry, _ := sp.entryLocked(id)
			entry.At = time.Now().AddDate(-1, 0, 0)
			if !askExpired(entry, time.Now()) {
				t.Fatal("entry did not expire")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			sp.ensureMemory()
			card, _ := sp.Reply(mainThread, "Confirm the rollout plan", "", []string{"Proceed", "Hold"})
			changeTask(t, sp, time.Now(), TaskUpdate{Action: "start"})
			changeTask(t, sp, time.Now(), TaskUpdate{Action: "wait", Decision: card.ID})
			tc.settle(t, sp, call, card.ID)
			rec := call(http.MethodGet, "/api/super/task", nil)
			var list struct {
				Tasks map[string]TaskFollowup `json:"tasks"`
			}
			must(t, json.Unmarshal(rec.Body.Bytes(), &list))
			got := list.Tasks[followupTestPath]
			if !got.Waiting || (got.Decision == card.ID) != tc.open || (got.LastDecision == card.ID) == tc.open || got.DecisionDismissed != tc.dismissed {
				t.Fatalf("task list = %+v", got)
			}
			sp.mu.Lock()
			index := sp.taskIndexLocked(time.Now())
			sp.mu.Unlock()
			if strings.Contains(index, `"`+followupTestPath+`" · waiting · decision dismissed`) != tc.dismissed {
				t.Fatalf("index = %q", index)
			}
		})
	}
}
