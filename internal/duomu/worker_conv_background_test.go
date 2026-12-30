package duomu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const agyTaskFooter = "? for shortcuts      auto · Gemini 4 Neon · xhigh · 1 task(s) · /tasks"

// appendCodexAssistant appends an assistant turn to the worker's rollout so
// the next transcript read returns it as the current turn's finished reply.
func appendCodexAssistant(t *testing.T, path, text string) {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{"type": "message", "role": "assistant",
			"content": []map[string]string{{"type": "output_text", "text": text}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(string(line) + "\n" + codexTurnEnded); err != nil {
		t.Fatal(err)
	}
}

// appendCodexUserPrompt appends a delivered user prompt to the rollout. A text
// carrying the single-event marker binds the following assistant reply to that
// trigger id in the parsed transcript, mirroring what a real Herdr.Prompt writes.
func appendCodexUserPrompt(t *testing.T, path, text string) {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{"type": "message", "role": "user",
			"content": []map[string]string{{"type": "input_text", "text": text}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// newConvBackgroundWorker builds a larkx dedicated worker whose pane reports
// a live codex transcript, the same shape as the fast-turn reply fixture.
func newConvBackgroundWorker(t *testing.T) (*draftWorkerTest, string) {
	t.Helper()
	f := newDraftWorkerTest(t)
	rollout := filepath.Join(f.dir, draftWorkerLog)
	// An interim "waiting" line is the last assistant message while the
	// background task is still running; the real final answer arrives later.
	appendCodexAssistant(t, rollout, "Running the regression tests, waiting for completion.")
	f.pane.status, f.worker.Status = "working", "working"
	f.sp.mu.Lock()
	request := f.sp.ingestLocked(larkSource, f.worker.Thread, "owner", "request", "", f.worker.Name, "ask")
	request.Status, f.worker.ConvTrigger = "delivered", request.ID
	f.sp.mu.Unlock()
	return f, rollout
}

// A dedicated extension agent that ends its turn while a background task is
// running must not send its interim line. The answer goes out only after the
// task finishes and the footer clears.
func TestExtensionWorkerWaitsForBackgroundBeforeAnswering(t *testing.T) {
	f, rollout := newConvBackgroundWorker(t)
	ctx := t.Context()

	f.sp.tick(ctx) // observe the working turn
	f.pane.status = "done"
	f.pane.detection = "● Shell started\n❯\n" + agyTaskFooter
	f.sp.tick(ctx) // herdr reports done while the footer still shows a task
	f.sp.tick(ctx)

	if f.worker.Background == nil {
		t.Fatal("the dedicated worker's completion must arm a background wait")
	}
	if outs := f.h.store.outs("conv = ?", f.worker.Conv); len(outs) != 0 {
		t.Fatalf("interim line leaked to the chat while background work runs: %+v", outs)
	}
	if f.worker.ConvTrigger == "" {
		t.Fatal("the conversation trigger must stay attached while waiting")
	}

	// The task finishes: the agent writes the real final answer and the
	// background footer disappears.
	appendCodexAssistant(t, rollout, "全部测试已通过，改动已提交到功能分支。")
	f.pane.detection = "● All work done\n❯"
	f.sp.tick(ctx) // first empty-footer frame starts the grace window
	f.sp.mu.Lock()
	if f.worker.Background == nil {
		f.sp.mu.Unlock()
		t.Fatal("the wait must survive until the grace window confirms the clear footer")
	}
	f.worker.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	f.sp.mu.Unlock()
	f.sp.tick(ctx) // grace confirmed: settle and send the final answer

	outs := f.h.store.outs("conv = ?", f.worker.Conv)
	if len(outs) != 1 {
		t.Fatalf("want exactly one outgoing answer after completion, got %+v", outs)
	}
	if !strings.Contains(outs[0].Text, "全部测试已通过") {
		t.Fatalf("sent the interim line instead of the final answer: %q", outs[0].Text)
	}
	if strings.Contains(outs[0].Text, "waiting for completion") {
		t.Fatalf("the interim waiting line was sent: %q", outs[0].Text)
	}
	if f.worker.ConvTrigger != "" {
		t.Fatalf("the trigger must clear after the answer is sent, got %q", f.worker.ConvTrigger)
	}
	if f.worker.Background != nil {
		t.Fatalf("the background wait must clear after settlement, got %+v", f.worker.Background)
	}
}

// A stalled dedicated worker reports on the main thread instead of ingesting
// into its own extension thread, which would loop the event back to itself.
func TestExtensionWorkerBackgroundStallReportsOnMainThread(t *testing.T) {
	f, _ := newConvBackgroundWorker(t)
	ctx := t.Context()

	f.sp.tick(ctx) // working
	f.pane.status = "done"
	f.pane.detection = "● Shell started\n❯\n" + agyTaskFooter
	f.sp.tick(ctx) // arms the background wait
	f.sp.tick(ctx) // workerWaiting now records the footer hash at time.Now
	if f.worker.Background == nil || f.worker.Background.Hash == "" {
		t.Fatalf("expected an armed wait with a recorded footer hash, got %+v", f.worker.Background)
	}

	before := len(f.sp.st.Entries)
	f.sp.mu.Lock()
	f.worker.Background.Since = time.Now().Add(-backgroundStall - time.Minute)
	f.sp.mu.Unlock()
	f.sp.tick(ctx) // no progress past the stall threshold

	var stalled bool
	for _, e := range f.sp.st.Entries[before:] {
		if e.Thread == f.worker.Thread {
			t.Fatalf("stall event looped back into the worker's own thread %q: %+v", e.Thread, e)
		}
		if e.Thread == mainThread && e.Tone == "error" && strings.Contains(e.Text, "background work") {
			stalled = true
		}
	}
	if !stalled {
		t.Fatal("dedicated worker stall was not surfaced on the main thread")
	}
	if !f.worker.Background.Stalled {
		t.Fatal("the wait must record that it already stalled")
	}
}
