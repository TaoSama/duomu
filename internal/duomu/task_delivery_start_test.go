package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveryTaskBoundBeforeWorkerSessionFindsPR(t *testing.T) {
	t.Run("tick after assignment", func(t *testing.T) { testDeliveryStartupPR(t, false) })
	t.Run("tick between capture and assignment", func(t *testing.T) { testDeliveryStartupPR(t, true) })
}

func testDeliveryStartupPR(t *testing.T, tickDuringCapture bool) {
	t.Helper()
	dir, head, pr := deliveryTestRepo(t)
	t.Setenv("DELIVERY_TEST_PR", pr)
	t.Setenv("DELIVERY_TEST_LIST", "")
	t.Setenv("DELIVERY_TEST_REPO", `{"fork":false}`)
	sp, db, call := newPendingTestEnv(t)
	const taskPath = "tasks/new-worker.md"
	const apiPath = "/api/super/task/delivery?path=" + taskPath
	file := filepath.Join(sp.memDir(), taskPath)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("# Review new worker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	worker := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Cwd: dir, CreatedAt: now, Status: "starting"}
	sp.st.Workers[worker.Name] = worker
	backfill := func(session string) {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		sp.tickWorkersLocked(now, false, nil, map[string]liveAgent{
			worker.Name: {Pane: "pane", Kind: "claude", Status: "working", Session: session},
		}, nil, nil, nil)
	}
	update := TaskUpdate{Action: "start", Path: taskPath, Worker: worker.Name}
	if tickDuringCapture {
		sp.s.captureTaskDelivery(context.Background(), &update)
		backfill("first")
		if _, err := sp.updateTask(update); err != nil {
			t.Fatalf("bind while the tick backfills first session: %v", err)
		}
	} else if r := call("POST", "/api/super/task", update); r.Code != 200 {
		t.Fatalf("bind before session: %d %s", r.Code, r.Body)
	}
	if cursor := restoreTasks(t, db).TaskFollowups[taskPath].DeliveryCursor; cursor == nil || !cursor.FromStart || cursor.Head != head {
		t.Fatalf("missing persisted first-session cursor: %+v", cursor)
	}
	assertPR := func(want string) {
		t.Helper()
		rec := call("GET", apiPath, nil)
		var got taskDelivery
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Status != want {
			t.Fatalf("delivery = %d %s, want %s", rec.Code, rec.Body, want)
		}
		if want == "linked" && (got.PR == nil || got.PR.Head != head || got.PR.Number != 12) {
			t.Fatalf("linked PR = %+v", got.PR)
		}
	}
	assertPR("unknown")
	if !tickDuringCapture {
		backfill("first")
	}
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	logDir := filepath.Join(config, "projects", "project")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_use","id":"push","name":"Bash","input":{"command":"git push origin work"}}]}}
{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"push","content":"To git@github.com:example/project.git\n   1234567..%s work -> work"}]}}
`, head[:8])
	for _, session := range []string{"first", "replacement"} {
		if err := os.WriteFile(filepath.Join(logDir, session+".jsonl"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	assertPR("linked")
	if r := call("POST", "/api/super/task", TaskUpdate{Action: "progress", Path: taskPath, Worker: worker.Name, Detail: "PR pushed"}); r.Code != 200 {
		t.Fatalf("progress after push: %d %s", r.Code, r.Body)
	}
	assertPR("linked")
	backfill("replacement")
	assertPR("unknown")
}

func TestDeliveryCursorDoesNotCertifySkippedTranscript(t *testing.T) {
	for _, tt := range []struct {
		name, before, after string
	}{
		{
			name: "truncated turn has no user boundary",
			before: `{"type":"user","message":{"content":"start"}}` + "\n" +
				`{"type":"assistant","message":{"content":"` + strings.Repeat("x", deliveryTranscriptLimit) + `"}}` + "\n",
			after: `{"type":"assistant","message":{"content":"end"}}` + "\n",
		},
		{
			name:   "first line still being written at assignment",
			before: `{"type":"assistant"`,
			after:  `,"message":{"content":"continued"}}` + "\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			log := filepath.Join(config, "projects", "project", "session.jsonl")
			if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(log, []byte(tt.before), 0o600); err != nil {
				t.Fatal(err)
			}
			s := &Server{}
			req := taskDeliveryRequest{Kind: "claude", Session: "session", Cwd: "/project"}
			req.Cursor = s.captureDeliveryCursor(context.Background(), req)
			if req.Cursor == nil || req.Cursor.Offset != int64(len(tt.before)) {
				t.Fatalf("capture cursor = %+v", req.Cursor)
			}
			f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := f.WriteString(tt.after)
			if err := f.Close(); writeErr != nil || err != nil {
				t.Fatalf("append transcript: %v, close: %v", writeErr, err)
			}
			if pushes, complete := s.deliveryPushes(context.Background(), req, req.Cwd, nil); len(pushes) != 0 || complete {
				t.Fatalf("skipped transcript: %+v, complete=%v", pushes, complete)
			}
		})
	}
}
