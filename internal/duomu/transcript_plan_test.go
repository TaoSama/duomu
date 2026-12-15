package duomu

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTranscriptPlanAcrossFormats(t *testing.T) {
	for _, tc := range []struct {
		format, user, call, args, filler string
	}{
		{"codex", `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"Start"}]}}`,
			`{"type":"response_item","payload":{"type":"function_call","name":"update_plan","arguments":%q}}`,
			`{"plan":[{"step":"Verify the result","status":"in_progress"}]}`,
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":%q}]}}`},
		{"claude", `{"type":"user","message":{"content":"Start"}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":%s}]}}`,
			`{"todos":[{"content":"Verify the result","status":"running"}]}`,
			`{"type":"assistant","message":{"id":"%d","content":[{"type":"text","text":%q}]}}`},
		{"agy", `{"type":"USER_INPUT","content":"Start"}`,
			`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"update_steps","args":%s}]}`,
			`{"Steps":"[{\"Title\":\"Verify the result\",\"Status\":\"active\"}]"}`,
			`{"type":"PLANNER_RESPONSE","content":%q}`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "turn.jsonl")
			var log strings.Builder
			fmt.Fprintln(&log, tc.user)
			fmt.Fprintf(&log, tc.call+"\n", tc.args)
			text := strings.Repeat("x", 36<<10)
			for i := range maxMessages * 2 {
				if tc.format == "claude" {
					fmt.Fprintf(&log, tc.filler+"\n", i, text)
				} else {
					fmt.Fprintf(&log, tc.filler+"\n", text)
				}
			}
			must(t, os.WriteFile(path, []byte(log.String()), 0600))
			tr := newTranscript(path, tc.format)
			tr.ordinary = true
			must(t, tr.load(t.Context(), nil, true))
			page, _ := tr.publicPage()
			want := []planStep{{Text: "Verify the result", Status: "in_progress"}}
			if tr.began == 0 || len(page.Messages) != maxMessages || page.Earlier == 0 || !slices.Equal(page.Plan, want) {
				t.Fatalf("tail at %d, window %d, cursor %d, plan %+v", tr.began, len(page.Messages), page.Earlier, page.Plan)
			}
			for _, msg := range page.Messages {
				if msg.Kind == "tool" {
					t.Fatal("the old plan call is still in the message window")
				}
			}
		})
	}
}

func TestTranscriptPlanUpdateAndClear(t *testing.T) {
	tr := newTranscript("", "codex")
	var sync msgSync
	if patch := sync.patch(tr); patch == nil || patch.Plan != nil {
		t.Fatalf("empty patch: %+v", patch)
	}
	const call = `{"type":"response_item","payload":{"type":"function_call","call_id":"plan","name":"update_plan","arguments":%q}}`
	update := func(args string) {
		t.Helper()
		if !tr.line([]byte(fmt.Sprintf(call, args))) {
			t.Fatal("lost the tool call")
		}
	}
	update(`{"plan":[{"step":"Start","status":"completed"}]}`)
	if patch := sync.patch(tr); !slices.Equal(patch.Plan, []planStep{{Text: "Start", Status: "completed"}}) {
		t.Fatalf("initial plan: %+v", patch.Plan)
	}
	update(`{"plan":[{"step":"Finish","status":"pending"}]}`)
	update(`{"plan":[{"status":"completed"}]}`)
	if patch := sync.patch(tr); !slices.Equal(patch.Plan, []planStep{{Text: "Finish", Status: "pending"}}) {
		t.Fatalf("malformed update replaced the latest valid plan: %+v", patch.Plan)
	}
	update(`{"plan":[]}`)
	patch := sync.patch(tr)
	if patch == nil || patch.Plan == nil || len(patch.Plan) != 0 || sync.patch(tr) != nil {
		t.Fatalf("plan did not clear and settle: %+v", patch)
	}
	body, err := json.Marshal(patch)
	must(t, err)
	if !strings.Contains(string(body), `"plan":[]`) {
		t.Fatalf("wire patch did not carry the cleared plan: %s", body)
	}
}

func TestTranscriptPlanRecoveryPreservesTailBoundary(t *testing.T) {
	const user = `{"type":"user","message":{"content":"Start the turn"}}` + "\n"
	const edit = `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","id":"%s","input":{"file_path":"%s","old_string":"old","new_string":"new"}}]}}` +
		"\n" + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"%s","content":"ok"}]}}` + "\n"
	var log strings.Builder
	log.WriteString(user)
	log.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","id":"plan","input":{"todos":[{"content":"Verify","status":"in_progress"}]}}]}}` + "\n")
	fmt.Fprintf(&log, edit, "first", "early.txt", "first")
	filler := strings.Repeat("x", 36<<10)
	for i := range maxMessages * 2 {
		fmt.Fprintf(&log, `{"type":"assistant","message":{"id":"m%d","content":[{"type":"text","text":%q}]}}`+"\n", i, filler)
	}
	fmt.Fprintf(&log, edit, "last", "late.txt", "last")
	const final = `{"type":"assistant","message":{"id":"final","content":[{"type":"text","text":"Finished the turn."}]}}` + "\n" +
		`{"type":"system","subtype":"turn_duration","durationMs":5000}` + "\n"
	for _, tc := range []struct {
		name     string
		ordinary bool
	}{{"worker receipt", true}, {"router visibility", false}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "turn.jsonl")
			must(t, os.WriteFile(path, []byte(log.String()), 0600))
			tr := newTranscript(path, "claude")
			tr.ordinary = tc.ordinary
			must(t, tr.load(t.Context(), nil, true))
			if tr.began == 0 || !slices.Equal(tr.plan, []planStep{{Text: "Verify", Status: "in_progress"}}) {
				t.Fatalf("expected a truncated tail and recovered plan, got start %d and plan %+v", tr.began, tr.plan)
			}
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			must(t, err)
			_, err = f.WriteString(final)
			closeErr := f.Close()
			must(t, err)
			must(t, closeErr)
			if !tr.update() {
				t.Fatal("appended turn did not update the transcript")
			}
			if tc.ordinary {
				visible := tr.publicMessages()
				got := visible[len(visible)-1].TurnFiles
				if got == nil || !got.Partial || len(got.Files) != 1 || got.Files[0].Path != "late.txt" {
					t.Fatalf("expected a partial receipt for the tail edit, got %+v", got)
				}
			} else if tr.wbBoundary || !tr.wbTurn || len(tr.publicMessages()) != 0 {
				t.Fatal("the Router's partial turn became visible before a user boundary")
			}
		})
	}
}

const (
	planScanTestUser = "{\"type\":\"user\",\"message\":{\"content\":%q}}\n"
	planScanTestTool = "{\"type\":\"assistant\",\"message\":{\"content\":[{\"type\":\"tool_use\",\"name\":\"TodoWrite\",\"input\":{\"todos\":[{\"content\":%q}]}}]}}\n"
)

type planScanReadCounter struct {
	io.ReaderAt
	bytes int64
}

func (r *planScanReadCounter) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, off)
	r.bytes += int64(n)
	return n, err
}

func TestTranscriptPlanScanReusesCompleteLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "turn.jsonl")
	private := "[collie] 1 new event\n\n#t24 · " + wbAskSource + " · question\n" +
		wbAskPromptIntro + wbAskTestRef + "\x60 and its text on stdin."
	filler := longPlanTestTail(55)
	log := fmt.Sprintf(planScanTestUser, private) + filler
	must(t, os.WriteFile(path, []byte(log), 0600))

	read := func(complete int64) (*transcript, int64) {
		t.Helper()
		f, err := os.Open(path)
		must(t, err)
		defer closeCodexFile(f)
		fi, err := f.Stat()
		must(t, err)
		tr := newTranscript(path, "claude")
		tr.offset = complete
		r := &planScanReadCounter{ReaderAt: f}
		generation, err := transcriptGeneration(path, f, fi)
		must(t, err)
		must(t, tr.recoverPlan(t.Context(), r, fi, generation))
		return tr, r.bytes
	}

	cold := newTranscript(path, "claude")
	must(t, cold.load(t.Context(), nil, true))
	if cold.began == 0 || cold.plan != nil {
		t.Fatalf("cold tail at %d, plan %+v", cold.began, cold.plan)
	}
	tr, warmBytes := read(cold.offset)
	if warmBytes != 0 || tr.plan != nil {
		t.Fatalf("warm scan read %d bytes, plan %+v", warmBytes, tr.plan)
	}

	appendLog := func(text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		must(t, err)
		_, err = f.WriteString(text)
		closeErr := f.Close()
		must(t, err)
		must(t, closeErr)
	}
	privatePlan := fmt.Sprintf(planScanTestTool, "Private plan")
	appendLog(privatePlan)
	complete := cold.offset + int64(len(privatePlan))
	tr, appendedBytes := read(complete)
	if appendedBytes > int64(len(privatePlan)+4*planScanAnchorSize) || tr.plan != nil {
		t.Fatalf("private append read %d bytes, plan %+v", appendedBytes, tr.plan)
	}
	t.Logf("log: %d bytes, warm recovery: %d bytes, recovery after %d-byte append: %d bytes", cold.offset, warmBytes, len(privatePlan), appendedBytes)

	publicTurn := fmt.Sprintf(planScanTestUser, "Public prompt") + fmt.Sprintf(planScanTestTool, "Public plan")
	appendLog(publicTurn[:len(publicTurn)-1])
	// The next plan remains fragmentary until its final newline arrives.
	boundary := complete + int64(len(fmt.Sprintf(planScanTestUser, "Public prompt")))
	if tr, bytes := read(boundary); bytes > boundary-complete+4*planScanAnchorSize || tr.plan != nil {
		t.Fatalf("partial append read %d bytes, plan %+v", bytes, tr.plan)
	}
	appendLog("\n")
	if tr, bytes := read(complete + int64(len(publicTurn))); bytes > int64(len(publicTurn)+4*planScanAnchorSize) ||
		!slices.Equal(tr.plan, []planStep{{Text: "Public plan", Status: "pending"}}) {
		t.Fatalf("complete append read %d bytes, plan %+v", bytes, tr.plan)
	}
}

func longPlanTestTail(n int) string {
	text := strings.Repeat("x", 120<<10)
	var log strings.Builder
	for i := range n {
		fmt.Fprintf(&log, "{\"type\":\"assistant\",\"message\":{\"id\":\"m%d\",\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", i, text)
	}
	return log.String()
}

func TestTranscriptPlanScanInvalidatesOnReplacement(t *testing.T) {
	const header = "{\"type\":\"user\",\"message\":{\"content\":\"Start\"}}\n"
	path := filepath.Join(t.TempDir(), "turn.jsonl")
	read := func(want string) *transcript {
		t.Helper()
		tr := newTranscript(path, "claude")
		must(t, tr.load(t.Context(), nil, true))
		if tr.began == 0 || !slices.Equal(tr.plan, []planStep{{Text: want, Status: "pending"}}) {
			t.Fatalf("tail at %d, plan %+v, want %q", tr.began, tr.plan, want)
		}
		return tr
	}

	must(t, os.WriteFile(path, []byte(header+fmt.Sprintf(planScanTestTool, "Before")+longPlanTestTail(55)), 0600))
	before := read("Before")
	// Preserve the first record and inode so only the smaller file invalidates the scan.
	must(t, os.WriteFile(path, []byte(header+fmt.Sprintf(planScanTestTool, "Shrink")+longPlanTestTail(40)), 0600))
	shrink := read("Shrink")
	if shrink.generation != before.generation || shrink.offset >= before.offset {
		t.Fatalf("expected an in-place truncation: %s / %s, %d / %d", before.generation, shrink.generation, before.offset, shrink.offset)
	}

	// Truncate and regrow between views, leaving the old scan boundary intact.
	must(t, os.WriteFile(path, []byte(header+fmt.Sprintf(planScanTestTool, "Regrow")+longPlanTestTail(55)), 0600))
	regrow := read("Regrow")
	if regrow.generation != shrink.generation || regrow.offset <= shrink.offset {
		t.Fatalf("expected in-place growth after truncation: %s / %s, %d / %d", shrink.generation, regrow.generation, shrink.offset, regrow.offset)
	}

	// A same-size rewrite must invalidate even when its trailing bytes match.
	info, err := os.Stat(path)
	must(t, err)
	must(t, os.WriteFile(path, []byte(header+fmt.Sprintf(planScanTestTool, "Revise")+longPlanTestTail(55)), 0600))
	mtime := info.ModTime().Add(time.Second)
	must(t, os.Chtimes(path, mtime, mtime))
	rewrite := read("Revise")
	if rewrite.generation != regrow.generation || rewrite.offset != regrow.offset {
		t.Fatalf("expected a same-size rewrite: %s / %s, %d / %d", regrow.generation, rewrite.generation, regrow.offset, rewrite.offset)
	}

	must(t, os.Rename(path, path+".old"))
	must(t, os.WriteFile(path, []byte(header+fmt.Sprintf(planScanTestTool, "Rotate")+longPlanTestTail(55)), 0600))
	if rotated := read("Rotate"); rotated.generation == rewrite.generation {
		t.Fatal("rotated inode kept the prior generation")
	}
}
