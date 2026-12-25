package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

func cliSpawn(args []string) error {
	fs := flag.NewFlagSet("spawn", flag.ExitOnError)
	kind := fs.String("kind", "", "claude | codex | antigravity (default from settings)")
	parent := fs.String("parent", "", "Leader instance that owns the new child session")
	request := fs.String("request-id", "", "request ID for a retried Leader operation")
	cwd := fs.String("cwd", "", "working directory (default from settings)")
	thread := fs.String("thread", mainThread, "thread this work belongs to")
	name := fs.String("name", "", "worker name (default kind-N)")
	machine := fs.String("machine", "", "which computer (see `duomu list`; default from settings)")
	model := fs.String("model", "", "model to launch with (default from settings for the default kind)")
	effort := fs.String("effort", "", "thinking effort: low | medium | high | xhigh | max ...")
	alias := fs.String("alias", "", "start it through this shell alias on that computer (default from settings for the default kind)")
	noAlias := fs.Bool("no-alias", false, "start the agent's own command, not the default alias")
	sub := fs.Bool("subscribe", false, "route later events of --thread straight to this worker")
	resume := fs.String("resume", "", "a stopped worker to carry on from: its computer, directory, alias and conversation")
	re := fs.String("re", "", "the original Feishu request event (#t123); defaults to the saved request on --resume")
	topic := fs.String("topic", "", "file the worker under this topic")
	worktree := fs.Bool("worktree", false, "create an isolated managed git worktree under <repo>/.claude/worktrees/<slug>")
	worktreeBranch := fs.String("worktree-branch", "", "branch name for the managed git worktree (implies --worktree)")
	force := cliTextFlags(fs, "spawn")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	t, err := textArg(fs.Args(), os.Stdin, isTerminal(os.Stdin), !*force)
	if err != nil {
		return err
	}
	// The shell here may have turned "~" into this computer's home; the
	// worker's computer reads "~" as its own.
	if home, err := os.UserHomeDir(); err == nil && home != "/" {
		*cwd = tildeIn(home, *cwd)
	}
	body := map[string]any{"parent": *parent, "request_id": *request, "kind": *kind, "cwd": *cwd, "name": *name, "task": t, "by": by(), "model": *model, "effort": *effort, "resume": *resume}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "re" {
			body["re"] = *re
		}
		if f.Name == "subscribe" {
			body["subscribe"] = *sub
		}
		if f.Name == "machine" {
			body["machine"] = *machine
		}
		if f.Name == "thread" {
			body["thread"] = *thread
		}
		if f.Name == "alias" {
			body["alias"] = *alias
		}
		if f.Name == "topic" {
			body["topic"] = *topic
		}
		if f.Name == "worktree" {
			body["worktree"] = *worktree
		}
		if f.Name == "worktree-branch" {
			body["worktree_branch"] = *worktreeBranch
			if *worktreeBranch != "" {
				body["worktree"] = true
			}
		}
	})
	if *noAlias {
		if _, ok := body["alias"]; ok {
			return fmt.Errorf("--alias and --no-alias don't go together")
		}
		body["alias"] = ""
	}
	return cliPostResult("/api/super/spawn", body)
}

func by() string {
	if os.Getenv("HERDR_PANE_ID") != "" {
		return routerName
	}
	return "cli"
}

func cliSend(args []string) error {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	thread := fs.String("thread", "", "thread (default: the worker's)")
	task := fs.String("task", "", "open task file (tasks/<slug>.md) this nudge belongs to; its panel row shows the delivery state")
	request := fs.String("request-id", "", "request ID for a retried Leader operation")
	force := cliTextFlags(fs, "send WORKER")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: duomu send [--task tasks/<slug>.md] <worker> [<text> | -]")
	}
	t, err := textArg(fs.Args()[1:], os.Stdin, isTerminal(os.Stdin), !*force)
	if err != nil {
		return err
	}
	return cliPostResult("/api/super/send", map[string]any{"to": fs.Arg(0), "text": t, "thread": *thread, "task": *task, "request_id": *request})
}

func cliReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	worker := fs.String("worker", "", "worker name (default: detected from the herdr pane)")
	request := fs.String("request-id", "", "request ID for a safe retry (default: generated)")
	re := fs.String("re", "", "the delivered event ID this report answers")
	force := cliTextFlags(fs, "report")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	t, err := textArg(fs.Args(), os.Stdin, isTerminal(os.Stdin), !*force)
	if err != nil {
		return err
	}
	requestID := strings.TrimSpace(*request)
	if requestID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate report request ID: %w", err)
		}
		requestID = id.String()
	}
	instance := strings.TrimSpace(duomuEnv("WORKER_INSTANCE_ID"))
	if instance == "" {
		if callerTok, ok := lookupDuomuEnv("CALLER_TOKEN"); ok {
			instance = workerInstanceIDFromCallerToken(callerTok)
		}
	}
	if instance != "" {
		return cliReportV2(reportRequest{InstanceID: instance, RequestID: requestID, Worker: *worker, Text: t, Re: *re})
	}
	body := map[string]any{"worker": *worker, "pane": os.Getenv("HERDR_PANE_ID"), "text": t, "request_id": requestID, "re": *re}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return cliPostReport(payload, requestID)
}

func cliPostReport(payload []byte, requestID string) error {
	send := func() ([]byte, error) {
		return cliDo(http.MethodPost, "/api/super/report", bytes.NewReader(payload), int64(len(payload)), "application/json", 30*time.Second)
	}
	out, err := send()
	var transport *cliTransportError
	if err != nil && errors.As(err, &transport) && cliReportDedupSupported() {
		out, err = send()
	}
	if err != nil {
		if errors.As(err, &transport) {
			return fmt.Errorf("%w; retry with --request-id %s", err, requestID)
		}
		return err
	}
	printResult(out)
	return nil
}

func cliReportDedupSupported() bool {
	if _, scoped := lookupDuomuEnv("LEADER_CAPABILITY"); scoped {
		// The Leader endpoint already deduplicates report IDs. A capability GET
		// would be rewritten into an empty Leader report and rejected.
		return true
	}
	out, err := cliCall(http.MethodGet, "/api/super/report", nil)
	if err != nil {
		return false
	}
	var capability struct {
		RequestID bool `json:"request_id"`
	}
	return json.Unmarshal(out, &capability) == nil && capability.RequestID
}

func cliSubscribe(args []string) error {
	fs := flag.NewFlagSet("subscribe", flag.ExitOnError)
	off := fs.Bool("off", false, "unsubscribe")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return fmt.Errorf("usage: duomu subscribe [--off] <worker> <thread>")
	}
	return cliPostResult("/api/super/subscribe", map[string]any{"worker": fs.Arg(0), "thread": fs.Arg(1), "off": *off})
}

// cliStopTimeout must outlast the server-side drain window (30s) plus the
// guarded stop path (draft/foreground/identity checks), otherwise the CLI
// disconnects and cancels the request before the worker is actually stopped.
const cliStopTimeout = 65 * time.Second

func cliStop(args []string) error {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	request := fs.String("request-id", "", "request ID for a retried Leader operation")
	force := fs.Bool("force", false, "skip the post-report drain wait and stop immediately")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: duomu stop [--force] <worker>")
	}
	b, err := cliCallTimeout(http.MethodPost, "/api/super/stop", map[string]any{"worker": fs.Arg(0), "request_id": *request, "force": *force}, cliStopTimeout)
	if err == nil {
		printResult(b)
	}
	return err
}
