package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveryPRURL(t *testing.T) {
	const valid = "https://github.com/example/project/pull/12"
	for _, input := range []string{valid, valid + "/?tab=files#diff", valid + "/files#diff", valid + "/commits", valid + "/checks/", valid + "/changes"} {
		if got := parseDeliveryPR(input).URL(); got != valid {
			t.Fatalf("parse %q = %q", input, got)
		}
	}
	for _, input := range []string{
		"https://github.com.example.com/example/project/pull/12",
		"https://example@github.com/example/project/pull/12",
		"https://github.com/example/../pull/12",
		"https://github.com/example/project/issues/12",
		"https://github.com/example/project/pull/999999999999999999999999999999",
	} {
		if got := parseDeliveryPR(input).URL(); got != "" {
			t.Fatalf("accepted %q as %q", input, got)
		}
	}
}

func TestDeliveryPushFromToolResult(t *testing.T) {
	cwd := t.TempDir()
	at := time.Date(2026, 1, 1, 12, 30, 2, 0, time.UTC)
	output := "Process exited with code 0\nOutput:\nTo github.com:Example/Project.git\n   1234567..89abcde  work -> work\n"
	transcriptRow := func(stamp time.Time, payload map[string]string) []byte {
		t.Helper()
		line, err := json.Marshal(map[string]any{"type": "response_item", "timestamp": stamp, "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	for _, test := range []struct {
		name, command, output string
		want                  bool
	}{
		{"push", "git -C ../worktree push origin HEAD", output, true},
		{"force with lease", "cd ../worktree && git status && git push --force-with-lease", strings.Replace(output, "   1234567..89abcde  work -> work", " + 1234567...89abcde  work -> work (forced update)", 1), true},
		{"dry long", "git push --dry-run origin HEAD", output, false},
		{"dry short", "git push -n origin HEAD", output, false},
		{"dry combined", "git push -fn origin HEAD", output, false},
		{"dry quoted", "git push '--dry-run' origin HEAD", output, false},
		{"failed command", "git push origin HEAD", strings.Replace(output, "code 0", "code 1", 1), false},
		{"already up to date", "git push origin HEAD", "Process exited with code 0\nOutput:\nEverything up-to-date", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			call := transcriptRow(at, map[string]string{
				"type": "function_call", "name": "exec_command", "call_id": "push",
				"arguments": `{"cmd":` + quoteForDeliveryTest(t, test.command) + `,"workdir":` + quoteForDeliveryTest(t, cwd) + `}`,
			})
			result := transcriptRow(at.Add(time.Second), map[string]string{"type": "function_call_output", "call_id": "push", "output": test.output})
			calls := map[string]deliveryPushCall{}
			deliveryPushLine(call, "codex", cwd, calls)
			got := deliveryPushLine(result, "codex", cwd, calls)
			if !test.want {
				if len(got) != 0 {
					t.Fatalf("unexpected push: %+v", got)
				}
			} else if len(got) != 1 || got[0].Repo != "example/project" || got[0].Branch != "work" ||
				got[0].Head != "89abcde" || got[0].Dir != filepath.Join(cwd, "..", "worktree") {
				t.Fatalf("push = %+v", got)
			}
		})
	}
}

func quoteForDeliveryTest(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func deliveryTestRepo(t *testing.T) (dir, head, pr string) {
	t.Helper()
	ctx := context.Background()
	dir = t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "work"}, {"remote", "add", "origin", "https://github.com/example/project.git"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "first"},
	} {
		if _, err := deliveryGit(ctx, dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	head, err := deliveryGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	gh := `#!/bin/sh
case "$6" in
  repos/example/project) printf '%s' "$DELIVERY_TEST_REPO" ;;
  repos/example/project/pulls)
    case "$DELIVERY_TEST_LIST" in
      missing) printf '[]' ;;
      failure) exit 1 ;;
      by-branch)
        case "$8" in *:linked) exit 1 ;; *) printf '[]' ;; esac ;;
      *) printf '[%s]' "$DELIVERY_TEST_PR" ;;
    esac ;;
  repos/example/failure/pulls) exit 1 ;;
  repos/example/project/pulls/12) printf '%s' "$DELIVERY_TEST_PR" ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	pr = strings.ReplaceAll(`{"number":12,"title":"Deliver project","html_url":"https://github.com/example/project/pull/12","state":"open","head":{"sha":"@HEAD@","ref":"work","repo":{"full_name":"example/project"}},"base":{"ref":"main","repo":{"full_name":"example/project"}}}`, "@HEAD@", head)
	return dir, head, pr
}

func TestDeliveryPullDiscoveryRequiresSameHeadAndPush(t *testing.T) {
	ctx := context.Background()
	dir, head, pr := deliveryTestRepo(t)
	push := deliveryPush{Dir: dir, Repo: "example/project", Branch: "work", Head: head[:8]}
	for _, test := range []struct {
		name, list, pr, status string
		pushes                 []deliveryPush
		fails                  bool
	}{
		{"linked", "", pr, "linked", []deliveryPush{push}, false},
		{"stale push", "", pr, "unknown", []deliveryPush{{Dir: dir, Repo: push.Repo, Branch: push.Branch, Head: "ffffffff"}}, false},
		{"unproven", "", pr, "unknown", nil, false},
		{"no PR", "missing", pr, "none", nil, false},
		{"query error", "failure", pr, "unknown", []deliveryPush{push}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DELIVERY_TEST_LIST", test.list)
			t.Setenv("DELIVERY_TEST_PR", test.pr)
			t.Setenv("DELIVERY_TEST_REPO", `{"fork":false}`)
			got, err := (&Server{}).discoverDeliveryPull(ctx, dir, test.pushes, true)
			if (err != nil) != test.fails || got.Status != test.status {
				t.Fatalf("discovery = %+v, %v; want %s", got, err, test.status)
			}
			if test.name == "unproven" && got.Candidate != "https://github.com/example/project/pull/12" {
				t.Fatalf("unproven PR candidate = %q", got.Candidate)
			}
			if got.Status == "linked" && (got.PR == nil || got.PR.Repository != "project" || got.PR.Head != head) {
				t.Fatalf("linked PR = %+v", got.PR)
			}
		})
	}
	t.Setenv("DELIVERY_TEST_LIST", "missing")
	t.Setenv("DELIVERY_TEST_REPO", `{"fork":false}`)
	for _, test := range []struct {
		name     string
		pushes   []deliveryPush
		complete bool
	}{
		{"different branch", []deliveryPush{{Dir: dir, Repo: push.Repo, Branch: "other", Head: push.Head}}, true},
		{"different remote", []deliveryPush{{Dir: dir, Repo: "other/project", Branch: "work", Head: push.Head}}, true},
		{"other repo or removed worktree", []deliveryPush{{Dir: filepath.Join(dir, "missing"), Repo: push.Repo, Branch: "work", Head: push.Head}}, true},
		{"incomplete transcript", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := (&Server{}).discoverDeliveryCheckouts(ctx, dir, test.pushes, test.complete)
			if err != nil || got.Status != "unknown" {
				t.Fatalf("unexpected certainty: %+v, %v", got, err)
			}
		})
	}
	t.Run("linked worktree query failure", func(t *testing.T) {
		t.Setenv("DELIVERY_TEST_LIST", "by-branch")
		linked := filepath.Join(t.TempDir(), "linked")
		if _, err := deliveryGit(ctx, dir, "worktree", "add", "-b", "linked", linked); err != nil {
			t.Fatal(err)
		}
		got, err := (&Server{}).discoverDeliveryCheckouts(ctx, dir, []deliveryPush{{Dir: linked, Repo: push.Repo, Branch: "linked", Head: push.Head}}, true)
		if err == nil || got.Status != "unknown" {
			t.Fatalf("worktree failure: %+v, %v", got, err)
		}
	})
	t.Run("unconfigured fork upstream", func(t *testing.T) {
		t.Setenv("DELIVERY_TEST_REPO", `{"fork":true,"parent":{"full_name":"upstream/project"},"source":{"full_name":"upstream/project"}}`)
		got, err := (&Server{}).discoverDeliveryPull(ctx, dir, nil, true)
		if err != nil || got.Status != "unknown" {
			t.Fatalf("fork: %+v, %v", got, err)
		}
	})
	t.Run("mixed remotes", func(t *testing.T) {
		if _, err := deliveryGit(ctx, dir, "remote", "add", "other", "https://forge.example.com/example/project.git"); err != nil {
			t.Fatal(err)
		}
		got, err := (&Server{}).discoverDeliveryPull(ctx, dir, nil, true)
		if err != nil || got.Status != "unknown" {
			t.Fatalf("mixed remotes: %+v, %v", got, err)
		}
	})
	t.Run("proven match with unrelated failing remote", func(t *testing.T) {
		t.Setenv("DELIVERY_TEST_LIST", "")
		t.Setenv("DELIVERY_TEST_PR", pr)
		if _, err := deliveryGit(ctx, dir, "remote", "add", "broken", "https://github.com/example/failure.git"); err != nil {
			t.Fatal(err)
		}
		got, err := (&Server{}).discoverDeliveryPull(ctx, dir, []deliveryPush{push}, true)
		if err != nil || got.Status != "linked" {
			t.Fatalf("proven match: %+v, %v", got, err)
		}
	})
}

func TestDeliveryBindingSurvivesReloadAndRejectsStaleWrite(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	task := "tasks/project.md"
	file := filepath.Join(sp.memDir(), task)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("# Project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := "/api/super/task/delivery?path=" + task
	if rec := call("GET", path, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"unknown"`) {
		t.Fatalf("unbound task: %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", path, map[string]string{"url": "https://example.com/project/pull/1"}); rec.Code != 400 {
		t.Fatalf("invalid URL response: %d %s", rec.Code, rec.Body)
	}

	before := deliveryBinding{}
	first := deliveryBinding{URL: "https://github.com/example/project/pull/1", Machine: "node"}
	next := deliveryBinding{URL: "https://github.com/example/project/pull/2"}
	if err := sp.saveDeliveryBinding(task, before, first); err != nil {
		t.Fatal(err)
	}
	if rec := call("POST", path, map[string]any{"url": next.URL, "version": 0}); rec.Code != 409 {
		t.Fatalf("stale browser binding: %d %s", rec.Code, rec.Body)
	}
	if err := sp.saveDeliveryBinding(task, before, next); err != errTaskConflict {
		t.Fatalf("stale update: %v", err)
	}
	_, _, got, err := sp.taskDeliverySnapshot(task)
	if err != nil || got != first {
		t.Fatalf("read from DB: %+v %v", got, err)
	}
	if err := sp.saveDeliveryBinding(task, got, next); err != nil {
		t.Fatal(err)
	}
	_, _, got, err = sp.taskDeliverySnapshot(task)
	if err != nil || got != next {
		t.Fatalf("updated binding in DB: %+v %v", got, err)
	}
}

func TestDeliveryArchivedTaskReadsAndUpdatesExistingPRBinding(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	_, _, pr := deliveryTestRepo(t)
	t.Setenv("DELIVERY_TEST_PR", pr)
	const taskPath = "tasks/project.md"
	const prURL = "https://github.com/example/project/pull/12"
	writeTaskProjectFixture(t, sp, taskPath, "# Project")
	if r := call("POST", "/api/super/task", TaskUpdate{Action: "start", Path: taskPath}); r.Code != 200 {
		t.Fatalf("start: %d %s", r.Code, r.Body)
	}
	if r := call("POST", "/api/super/task/delivery?path="+taskPath, map[string]any{"url": prURL, "version": 0}); r.Code != 200 {
		t.Fatalf("bind active task: %d %s", r.Code, r.Body)
	}
	if r := call("POST", "/api/super/task", TaskUpdate{Action: "close", Path: taskPath, Outcome: "done", Detail: "Reviewed"}); r.Code != 200 {
		t.Fatalf("close: %d %s", r.Code, r.Body)
	}
	archivePath := taskArchivePath(taskPath)
	writeTaskProjectFixture(t, sp, archivePath, "# Project")
	endpoint := "/api/super/task/delivery?path=" + archivePath
	if r := call("GET", endpoint, nil); r.Code != 404 {
		t.Fatalf("archive with source still present: %d %s", r.Code, r.Body)
	}
	if err := os.Remove(filepath.Join(sp.memDir(), taskPath)); err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		method  string
		body    any
		version uint64
	}{
		{"GET", nil, 1},
		{"POST", map[string]any{"url": prURL, "version": 1}, 2},
		{"GET", nil, 2},
	} {
		r := call(request.method, endpoint, request.body)
		var got taskDelivery
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &got) != nil ||
			got.PR == nil || got.PR.URL != prURL || got.Version != request.version {
			t.Fatalf("%s version %d: %d %s", request.method, request.version, r.Code, r.Body)
		}
	}
}

func TestDeliveryHubFallbackHasItsOwnBudget(t *testing.T) {
	req := taskDeliveryRequest{PR: "https://github.com/example/project/pull/1"}
	var nodeCtx context.Context
	result, machine, err := lookupTaskDelivery(context.Background(), "node", req,
		func(ctx context.Context, machine string, req taskDeliveryRequest) (taskDelivery, error) {
			if machine != "" {
				nodeCtx = ctx
				return taskDelivery{}, context.DeadlineExceeded
			}
			if !errors.Is(nodeCtx.Err(), context.Canceled) || ctx.Err() != nil {
				t.Fatalf("node context = %v, hub context = %v", nodeCtx.Err(), ctx.Err())
			}
			return taskDelivery{Status: "linked", PR: &deliveryPull{URL: req.PR}}, nil
		})
	if err != nil || machine != "" || result.Status != "linked" {
		t.Fatalf("fallback = %+v, %q, %v", result, machine, err)
	}
}

func TestDeliveryCursorUsesClaudeTranscriptOrder(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	path := filepath.Join(config, "projects", "project", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const older = `{"type":"assistant","cwd":"/project","timestamp":"2030-01-01T00:00:00Z","message":{"content":[{"type":"tool_use","id":"old","name":"Bash","input":{"command":"git push origin work"}}]}}`
	const call = `{"type":"assistant","cwd":"/project","timestamp":"2000-01-01T00:00:00Z","message":{"content":[{"type":"tool_use","id":"new","name":"Bash","input":{"command":"git commit -m fix && git push --force-with-lease"}}]}}`
	output := func(id, stamp string) string {
		return `{"type":"user","timestamp":"` + stamp + `","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"To git@github.com:example/project.git\n + 1234567...89abcde work -> work (forced update)"}]}}`
	}
	if err := os.WriteFile(path, []byte(older+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{home: t.TempDir()}
	req := taskDeliveryRequest{Session: "session", Kind: "claude", Cwd: "/project"}
	req.Cursor = s.captureDeliveryCursor(context.Background(), req)
	if req.Cursor == nil {
		t.Fatal("missing cursor")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Join([]string{output("old", "2030-01-01T00:00:01Z"), call, output("new", "2000-01-01T00:00:01Z"), ""}, "\n")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, complete := s.deliveryPushes(context.Background(), req, "/project", nil)
	if !complete || len(got) != 1 || got[0].Head != "89abcde" || got[0].Started.Year() != 2000 {
		t.Fatalf("pushes = %+v, complete = %v", got, complete)
	}
}
