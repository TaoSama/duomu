package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkerTurnClaudeFiles(t *testing.T) {
	msgs := parse(t, "claude", `{"type":"user","message":{"content":"update files"},"cwd":"/workspace"}
{"type":"assistant","timestamp":"2026-12-02T10:00:00Z","message":{"id":"first","content":[{"type":"tool_use","id":"edit","name":"Edit","input":{"file_path":"/workspace/src/a.go","old_string":"old","new_string":"new","replace_all":true}}]}}
{"type":"user","toolUseResult":{"structuredPatch":[{"oldStart":3,"oldLines":2,"newStart":3,"newLines":2,"lines":["-old","-old","+new","+new"]}]},"message":{"content":[{"type":"tool_result","tool_use_id":"edit","content":"saved"}]}}
{"type":"assistant","message":{"id":"multi","content":[{"type":"tool_use","id":"multi","name":"MultiEdit","input":{"file_path":"src/a.go","edits":[{"old_string":"foo","new_string":"bar"},{"old_string":"","new_string":"extra\nline\n"}]}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"multi","content":"saved"}]}}
{"type":"assistant","message":{"id":"write","content":[{"type":"tool_use","id":"write","name":"Write","input":{"file_path":"empty.txt","content":""}},{"type":"tool_use","id":"denied","name":"Write","input":{"file_path":"denied.txt","content":"do not show"}}]}}
{"type":"user","toolUseResult":{"type":"create"},"message":{"content":[{"type":"tool_result","tool_use_id":"write","content":"created"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"denied","content":"Permission denied\ntrace","is_error":true}]}}
{"type":"assistant","message":{"id":"final","content":[{"type":"text","text":"Updated."}]}}
{"type":"system","subtype":"turn_duration","durationMs":96000}
{"type":"user","message":{"content":"read files"}}
{"type":"assistant","message":{"id":"read","content":[{"type":"tool_use","id":"read","name":"Read","input":{"file_path":"src/a.go"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"read","content":"new"}]}}
{"type":"assistant","message":{"id":"final2","content":[{"type":"text","text":"Read."}]}}
{"type":"system","subtype":"turn_duration","durationMs":1000}
`)
	edit := checkWorkerTurnFile(t, msgs[1], "src/a.go", 2, 2)
	if msgs[1].ToolAt == 0 || edit.Unknown || edit.Lines[0] != "@@ -3,2 +3,2 @@" {
		t.Fatalf("lost structured patch: %+v", edit)
	}
	checkWorkerTurnFile(t, msgs[2], "src/a.go", 3, 1)
	if empty := checkWorkerTurnFile(t, msgs[3], "empty.txt", 0, 0); empty.Unknown {
		t.Fatal("explicitly created file has known counts")
	}
	fail := msgs[4]
	if fail.ToolStep != 4 || !fail.Error || !fail.ToolDone || fail.ToolFailure != "Permission denied" || len(fail.ToolFiles) != 0 {
		t.Fatalf("failed write exposed an edit or lost the failure: %+v", fail)
	}
	if !msgs[5].TurnDone || msgs[5].TurnMS != 96000 || msgs[7].ToolStep != 1 || len(msgs[7].ToolFiles) != 0 || !msgs[8].TurnDone {
		t.Fatalf("wrong turn boundaries: %+v / %+v / %+v", msgs[5], msgs[7], msgs[8])
	}
}

func TestWorkerTurnCodexPatchAndExit(t *testing.T) {
	msgs := parse(t, "codex", `{"type":"turn_context","payload":{"cwd":"/workspace"}}
{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"first","name":"apply_patch","input":"*** Begin Patch\n*** Update File: /workspace/a.go\n@@\n-before\n+after\n*** End Patch"}}
{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"first","output":"Success. Updated the following files:\nM a.go"}}
{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"second","name":"apply_patch","input":"*** Begin Patch\n*** Update File: old.go\n*** Move to: new.go\n@@\n-a\n+b\n*** Add File: extra.go\n+extra\n*** Delete File: gone.go\n*** End Patch"}}
{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"second","output":"Success. Updated the following files"}}
{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"precise","name":"apply_patch","input":"*** Begin Patch\n*** Update File: a.go\n@@\n-a\n+b\n*** End Patch"}}
{"type":"event_msg","payload":{"type":"patch_apply_end","call_id":"precise","success":true,"changes":{"/workspace/a.go":{"type":"update","unified_diff":"@@ -4 +4 @@\r\n-a\r\n+b\r\n"}}}}
{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"precise","output":"Success"}}
{"type":"response_item","payload":{"type":"function_call","call_id":"test","name":"exec_command","arguments":"{\"cmd\":\"go test\"}"}}
{"type":"event_msg","payload":{"type":"exec_command_end","call_id":"test","exit_code":12,"stderr":"test failed"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"test","output":"Session output"}}
{"type":"response_item","payload":{"type":"function_call","call_id":"retry","name":"exec_command","arguments":"{\"cmd\":\"go test\"}"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"retry","output":{"output":"retry failed","metadata":{"exit_code":3}}}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"Done."}]}}
{"type":"event_msg","payload":{"type":"task_complete"}}
`)
	checkWorkerTurnFile(t, msgs[0], "a.go", 1, 1)
	var paths []string
	for _, f := range msgs[1].ToolFiles {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"new.go", "extra.go", "gone.go"}) || !msgs[1].ToolFiles[2].Unknown {
		t.Fatalf("unexpected rename/add/delete labels: %v", paths)
	}
	precise := checkWorkerTurnFile(t, msgs[2], "a.go", 1, 1)
	if !slices.Equal(precise.Lines, []string{"@@ -4 +4 @@", "-a", "+b"}) {
		t.Fatalf("lost final applied patch: %+v", precise)
	}
	if fail := msgs[3]; !fail.Error || fail.Output != "test failed" || fail.ToolFailure != "退出码 12" {
		t.Fatalf("event failure = %+v", fail)
	}
	if fail := msgs[4]; !fail.Error || fail.Output != "retry failed" || fail.ToolFailure != "退出码 3" || !msgs[5].TurnDone {
		t.Fatalf("wrapped output or old completion lost: %+v / %+v", fail, msgs[5])
	}
}

func TestWorkerTurnAgyEditsAndFailure(t *testing.T) {
	msgs := parse(t, "agy", `{"type":"USER_INPUT","created_at":"2026-12-02T10:00:00Z","content":"Update."}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"multi_replace_file_content","args":{"TargetFile":"\"app.js\"","ReplacementChunks":"[{\"TargetContent\":\"old\",\"ReplacementContent\":\"new\"}]"}}]}
{"type":"GENERIC","content":"Created At: x\nCompleted At: y\nSaved"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"node --test\""}}]}
{"type":"GENERIC","content":"Created At: x\nCommand exited with code 10.\nCommand output:\nfailed"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"replace_file_content","args":{"TargetFile":"\"app.js\"","TargetContent":"\"new\"","ReplacementContent":"\"fixed\""}}]}
{"type":"ERROR_MESSAGE","content":"Replacement target did not match"}
{"type":"PLANNER_RESPONSE","created_at":"2026-12-02T10:00:03Z","content":"Done."}
`)
	checkWorkerTurnFile(t, msgs[1], "app.js", 1, 1)
	if !msgs[2].Error || msgs[2].ToolFailure != "退出码 10" || !msgs[3].Error || len(msgs[3].ToolFiles) != 0 || !msgs[4].TurnDone {
		t.Fatalf("agy failure or turn end missing: %+v / %+v / %+v", msgs[2], msgs[3], msgs[4])
	}
}

func TestWorkerTurnPatchBoundsAndPaths(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "home-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	scope := newTurnFileScope(alias)
	var b turnPatchBuilder
	patch := fmt.Sprintf("*** Begin Patch\n*** Add File: %s/a.go\n%s*** Add File: .env.local\n+secret\n*** Update File: ../escape\n*** Move to: safe.go\n+secret\n*** Add File: /elsewhere/a\n+secret\n*** End Patch", root, strings.Repeat("+long line\n", 500))
	b.patch(scope, patch)
	if len(b.order) != 1 || b.order[0].Path != "a.go" || !b.order[0].Partial || b.order[0].Added != 500 || len(b.order[0].Lines) != turnPatchLines {
		t.Fatalf("limits or path validation failed: %+v", b.order)
	}
	var large turnPatchBuilder
	large.patch(scope, "*** Add File: x\n+"+strings.Repeat("x", turnPatchBytes))
	if f := large.order[0]; !f.Partial || f.Added != 1 || len(f.Lines) != 0 {
		t.Fatalf("byte budget failed: %+v", f)
	}
}

func TestWorkerTurnFilesSurviveHistoryPagination(t *testing.T) {
	cwd := t.TempDir()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	edit := fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"edit","name":"Edit","input":{"file_path":%q,"old_string":"before","new_string":"after"}}]}}`, filepath.Join(cwd, "page.txt"))
	log := edit + "\n" + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"edit","content":"saved"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	msgs, _, err := readEarlier(context.Background(), path, "claude", int64(len(edit)+1), earlierPage, true, cwd)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("earlier page: %d messages, %v", len(msgs), err)
	}
	checkWorkerTurnFile(t, msgs[0], "page.txt", 1, 1)
	b, err := json.Marshal(msgs[0])
	if err != nil || strings.Contains(string(b), `"path":"`+cwd) {
		t.Fatalf("expected relative path in tool_files output: %s, %v", b, err)
	}
}

func checkWorkerTurnFile(t *testing.T, m *Message, path string, adds, deletes int) *TurnFile {
	t.Helper()
	if !m.ToolDone || m.Error || len(m.ToolFiles) != 1 {
		t.Fatalf("expected one successful file edit, got %+v", m)
	}
	f := m.ToolFiles[0]
	if f.Path != path || f.Added != adds || f.Removed != deletes {
		t.Fatalf("file patch = %+v, expected %s +%d -%d", f, path, adds, deletes)
	}
	return f
}

func TestWorkerTurnCompletedFilesInPaneStream(t *testing.T) {
	s, f, pane := chatServer(t, 0, "claude")
	s.home = t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(s.home, ".claude"))
	path := filepath.Join(claudeRoot(s.home), "projects", "sample", "turn.jsonl")
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	var log strings.Builder
	log.WriteString(`{"type":"user","message":{"content":"set a plan"}}` + "\n")
	log.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":{"todos":[{"content":"Edit the workspace","status":"in_progress"}]},"id":"plan"}]}}` + "\n")
	log.WriteString(`{"type":"user","message":{"content":"edit twice"}}` + "\n")
	const toolCalls = maxMessages + 3
	for i := 1; i <= toolCalls; i++ {
		name, input := "Read", `{"file_path":"workspace.txt"}`
		if i == 1 || i == toolCalls {
			name = "Edit"
			input = `{"file_path":"workspace.txt","old_string":"old","new_string":"new"}`
		}
		fmt.Fprintf(&log, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":%q,"input":%s,"id":"call-%d"}]}}`+"\n", name, input, i)
		fmt.Fprintf(&log, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call-%d","content":"ok"}]}}`+"\n", i)
		if i == 1 {
			for j := range maxTailTurnMessages {
				fmt.Fprintf(&log, `{"type":"assistant","message":{"id":"progress-%d","content":[{"type":"text","text":"Working."}]}}`+"\n", j)
			}
		}
	}
	log.WriteString(`{"type":"assistant","message":{"content":[{"type":"text","text":"Updated."}]}}` + "\n")
	log.WriteString(`{"type":"system","subtype":"turn_duration","durationMs":5000}` + "\n")
	must(t, os.WriteFile(path, []byte(log.String()), 0600))
	f.panes[pane].log = path
	f.panes[pane].status = "idle"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/panes/{id}/chat", s.streamChat)
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/panes/"+url.PathEscape(pane)+"/chat", nil)
	must(t, err)
	resp, err := server.Client().Do(req)
	must(t, err)
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	var patch msgPatch
	for scanner.Scan() {
		if scanner.Text() == "event: patch" && scanner.Scan() {
			must(t, json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &patch))
			break
		}
	}
	must(t, scanner.Err())
	if len(patch.Msgs) != maxMessages+toolCalls-1 || patch.Earlier == 0 || slices.ContainsFunc(patch.Msgs, func(m *Message) bool { return m.ToolStep == 1 }) {
		t.Fatalf("expected a paged turn, got %d messages at %d", len(patch.Msgs), patch.Earlier)
	}
	if want := []planStep{{Text: "Edit the workspace", Status: "in_progress"}}; !slices.Equal(patch.Plan, want) {
		t.Fatalf("live chat plan = %+v, want %+v", patch.Plan, want)
	}
	final := patch.Msgs[len(patch.Msgs)-1]
	if !final.TurnDone || final.TurnFiles == nil || len(final.TurnFiles.Files) != 1 {
		t.Fatalf("final turn receipt missing: %+v", final)
	}
	file := final.TurnFiles.Files[0]
	if file.Path != "workspace.txt" || file.Added != 2 || file.Removed != 2 || len(file.Parts) != 2 ||
		file.Parts[0].Step != 1 || file.Parts[1].Step != toolCalls {
		t.Fatalf("expected both recorded tools in the receipt: %+v", file)
	}
}

func TestWorkerTurnAgyCLIEditFile(t *testing.T) {
	msgs := parse(t, "agy", `{"type":"USER_INPUT","content":"Update."}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"\"src/app.js\"","Target":"\"old\"","Replacement":"\"new\""}}]}
{"type":"GENERIC","content":"Edited:\nexit code: 1"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"\"src/app.js\"","Edits":"[{\"Target\":\"one\",\"Replacement\":\"two\"},{\"Target\":\"new\",\"Replacement\":\"\"}]"}}]}
{"type":"GENERIC","content":"Saved"}
{"type":"PLANNER_RESPONSE","content":"Done."}
`)
	single := checkWorkerTurnFile(t, msgs[1], "src/app.js", 1, 1)
	if !slices.Equal(single.Lines, []string{"@@", "-old", "+new"}) {
		t.Fatalf("single edit = %q", single.Lines)
	}
	batch := checkWorkerTurnFile(t, msgs[2], "src/app.js", 1, 2)
	if !slices.Equal(batch.Lines, []string{"@@", "-one", "+two", "@@", "-new"}) {
		t.Fatalf("batch edit = %q", batch.Lines)
	}
}

func TestWorkerTurnAgyCommandExitEnvelope(t *testing.T) {
	msgs := parse(t, "agy", `{"type":"USER_INPUT","content":"Inspect output."}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{}},{"name":"grep_search","args":{}},{"name":"run_command","args":{}},{"name":"command_status","args":{}},{"name":"command_status","args":{}}]}
{"type":"GENERIC","content":"exit code: 1"}
{"type":"GENERIC","content":"Command exited with code 2."}
{"type":"GENERIC","content":"Command output:\nexit code: 3"}
{"type":"GENERIC","content":"Output: content follows\nCommand exited with code 4."}
{"type":"GENERIC","content":"Completed At: now\nCommand exited with code 5.\nOutput:\nfailed"}
`)
	for _, m := range msgs[1:5] {
		if !m.ToolDone || m.Error || m.ToolFailure != "" || m.Output == "" {
			t.Fatalf("tool result mistaken for a failure: %+v", m)
		}
	}
	if fail := msgs[5]; !fail.ToolDone || !fail.Error || fail.ToolFailure != "退出码 5" {
		t.Fatalf("command failure = %+v", fail)
	}
}

func TestWorkerTurnHomeAliasBothDirections(t *testing.T) {
	home := t.TempDir()
	actualHome, err := filepath.EvalSymlinks(home)
	must(t, err)
	alias := filepath.Join(t.TempDir(), "home-alias")
	must(t, os.Symlink(actualHome, alias))
	t.Setenv("HOME", alias)
	must(t, os.Mkdir(filepath.Join(actualHome, "current"), 0700))
	for _, checkout := range []string{"current", "removed"} {
		for _, homePair := range [][2]string{{alias, actualHome}, {actualHome, alias}} {
			cwd := filepath.Join(homePair[0], checkout)
			scope := newTurnFileScope(cwd)
			if got := scope.path(filepath.Join(homePair[1], checkout, "src", "file.go")); got != "src/file.go" {
				t.Errorf("scope %q from home %q = %q, want src/file.go", cwd, homePair[1], got)
			}
			if got := scope.path(filepath.Join(homePair[1], checkout+"-other", "src", "file.go")); got != "" {
				t.Errorf("scope %q allowed sibling checkout: %q", cwd, got)
			}
		}
	}
}

func TestWorkerTurnFileSummaryMarksMissingStart(t *testing.T) {
	tr := newTranscript("", "agy")
	tr.ordinary, tr.partial, tr.offset = true, true, 10
	log := "skip this partial line\n" + `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"page.txt","Target":"a","Replacement":"b"}}]}
{"type":"GENERIC","content":"saved"}
{"type":"PLANNER_RESPONSE","content":"Done."}
{"type":"USER_INPUT","content":"another turn"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"page.txt","Target":"b","Replacement":"c"}}]}
{"type":"GENERIC","content":"saved"}
{"type":"PLANNER_RESPONSE","content":"Done again."}
`
	log = strings.Repeat(" ", int(tr.offset)) + log
	_, err := tr.updateFile(strings.NewReader(log), int64(len(log)))
	if err != nil {
		t.Fatal(err)
	}
	for i, wantPartial := range map[int]bool{1: true, 4: false} {
		summary := tr.msgs[i].TurnFiles
		if summary == nil || len(summary.Files) != 1 || summary.Partial != wantPartial {
			t.Fatalf("message %d: expected one file with partial=%v, got %+v", i, wantPartial, summary)
		}
	}
}
