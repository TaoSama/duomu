package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The same binary doubles as the tool surface for router and worker sessions:
// `duomu reply|spawn|send|report|show|list|search|task|timer|…` talk to the local server.

var cliCommands = map[string]func([]string) error{
	"reply": cliReply, "spawn": cliSpawn, "send": cliSend, "report": cliReport,
	"subscribe": cliSubscribe, "stop": cliStop, "answer": cliAnswer, "show": cliShow, "list": cliList,
	"search": cliSearch, "ledger": cliLedger, "help": cliHelp,
	"topic": cliTopic, "outbox-gc": cliOutboxGC, "uploads-gc": cliUploadsGC,
	"task": cliTask, "timer": cliTimer, "watch": cliWatch, "thread": cliThread, "say": cliSay, "hook": cliHook, "pair": cliPair, "wb": cliWB,
	"kb":       cliKB,
	"memory":   cliMemory,
	"worktree": cliWorktree, "command-family": cliCommandFamily,
}

func collieDir() string {
	home, _ := os.UserHomeDir()
	return defaultDataDir(home)
}

func runCLI(cmd string, args []string) {
	if cmd != "help" {
		home, _ := os.UserHomeDir()
		if _, err := resolveDataDir(home); err != nil {
			fmt.Fprintln(os.Stderr, "duomu "+cmd+":", err)
			os.Exit(1)
		}
	}
	if err := cliCommands[cmd](args); err != nil {
		fmt.Fprintln(os.Stderr, "duomu "+cmd+":", err)
		os.Exit(1)
	}
}

func cliCall(method, path string, body any) ([]byte, error) {
	return cliCallTimeout(method, path, body, 30*time.Second)
}

// cliCallTimeout is cliCall with an explicit deadline. A graceful stop can
// spend its full drain window server-side, so its client timeout must exceed
// that window instead of cutting it off at the generic 30s CLI deadline.
func cliCallTimeout(method, path string, body any, wait time.Duration) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	return cliDo(method, path, rd, -1, "application/json", wait)
}

func cliPostResult(path string, body any) error {
	b, err := cliCall(http.MethodPost, path, body)
	if err == nil {
		printResult(b)
	}
	return err
}

// cliTransportError means the request may have reached the hub, but its
// response was not received. Callers with an idempotency key may retry it.
type cliTransportError struct{ err error }

func (e *cliTransportError) Error() string { return e.err.Error() }
func (e *cliTransportError) Unwrap() error { return e.err }

// errCLIPairingChanged means a dial guard found the live hub pairing no longer
// matches the fixed target before any request body left the machine.
var errCLIPairingChanged = errors.New("duomu pairing changed before the request could be sent")

type cliHTTPError struct {
	Status  int
	Code    string
	Message string
}

func (e *cliHTTPError) Error() string { return e.Message }

// cliDo makes one request to the hub; size is the body's length (-1 unknown).
func cliDo(method, path string, rd io.Reader, size int64, contentType string, wait time.Duration) ([]byte, error) {
	var base, tok string
	var err error
	leaderToken, scoped := lookupDuomuEnv("LEADER_CAPABILITY")
	paneHeader, paneValue := watchPaneHeader, os.Getenv("HERDR_PANE_ID")
	if scoped {
		base, path, err = leaderCLIAddress(path, leaderToken)
		tok, method = leaderToken, http.MethodPost
		paneHeader = "X-Duomu-Leader-Pane"
		if rd == nil {
			rd = strings.NewReader("{}")
			size = 2
		}
	} else {
		base, tok, err = cliTarget()
		// A Hub ledger edit belongs to the local tree, even if a caller
		// inherited another Hub URL with the same absolute Router path.
		if err == nil && path == ledgerWritePath {
			base = localHubBaseURL(collieDir())
			if base == "" {
				return nil, errors.New("local ledger hub unavailable")
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return cliDoRequest(base, tok, method, path, rd, size, contentType, wait, paneHeader, paneValue, nil)
}

// cliDoTo issues a request against a fixed hub target. Callers that selected
// their work for a specific pairing pass its base and token explicitly so the
// request cannot follow a pairing that changed after the work was claimed. The
// dial guard runs before every underlying dial attempt, including the
// pre-connection retry and the local UI proxy fallback.
func cliDoTo(base, tok, method, path string, rd io.Reader, size int64, contentType string, wait time.Duration, dialGuard func() bool) ([]byte, error) {
	return cliDoRequest(base, tok, method, path, rd, size, contentType, wait, watchPaneHeader, os.Getenv("HERDR_PANE_ID"), dialGuard)
}

func cliDoRequest(base, tok, method, path string, rd io.Reader, size int64, contentType string, wait time.Duration, paneHeader, paneValue string, dialGuard func() bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, path, rd)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if pane := strings.TrimSpace(paneValue); pane != "" {
		setDualHeader(req.Header, paneHeader, pane)
	}
	req.Header.Set("Content-Type", contentType)
	local := localNodeProxy(base)
	resp, err := cliConnect(req, base, local, dialGuard)
	if err != nil {
		// A blocked pairing guard is a generation decision, not a transport
		// failure: keep it unwrapped so the sender freezes the lease instead
		// of treating it as a retryable connection error.
		if errors.Is(err, errCLIPairingChanged) {
			return nil, err
		}
		return nil, &cliTransportError{fmt.Errorf("duomu server unreachable: %w", err)}
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &cliTransportError{err}
	}
	if resp.StatusCode == http.StatusBadGateway &&
		local != "" && resp.Request.URL.Host == strings.TrimPrefix(local, "http://") &&
		resp.Header.Get(localProxyErrorHeader) == "1" {
		return nil, &cliTransportError{errors.New(strings.TrimSpace(string(out)))}
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		httpErr := &cliHTTPError{Status: resp.StatusCode}
		if json.Unmarshal(out, &e) == nil && e.Error != "" {
			httpErr.Code, httpErr.Message = e.Code, e.Error
		} else {
			httpErr.Message = strings.TrimSpace(string(out))
			switch resp.StatusCode {
			case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				return nil, &cliTransportError{fmt.Errorf("duomu gateway returned %s: %s", resp.Status, httpErr.Message)}
			}
		}
		return nil, httpErr
	}
	return out, nil
}

// cliConnect retries only before the transport has acquired a connection. A
// non-nil dialGuard is checked before every physical dial (local proxy, first
// hub dial and the pre-connection retry); once it reports false the request
// stops without its body ever reaching the wire.
func cliConnect(req *http.Request, hub, local string, dialGuard func() bool) (*http.Response, error) {
	dialAllowed := func() bool { return dialGuard == nil || dialGuard() }
	client := &http.Client{}
	attempt := func(base string) (*http.Response, bool, error) {
		var connecting, connected atomic.Bool
		trace := &httptrace.ClientTrace{
			GetConn: func(string) { connecting.Store(true) },
			GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		}
		r := req.Clone(httptrace.WithClientTrace(req.Context(), trace))
		u, err := url.Parse(base + req.URL.RequestURI())
		if err != nil {
			return nil, false, err
		}
		r.URL, r.Host = u, u.Host
		if req.Body != nil && req.Body != http.NoBody {
			// The caller owns the reader. A failed dial can close the
			// request body, but cannot consume any of its bytes.
			r.Body = io.NopCloser(req.Body)
		}
		resp, err := client.Do(r)
		return resp, err != nil && connecting.Load() && !connected.Load() && req.Context().Err() == nil, err
	}
	if local != "" {
		if !dialAllowed() {
			return nil, errCLIPairingChanged
		}
		if resp, retry, err := attempt(local); !retry {
			return resp, err
		}
	}
	if !dialAllowed() {
		return nil, errCLIPairingChanged
	}
	resp, retry, err := attempt(hub)
	if !retry {
		return resp, err
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C:
	}
	if !dialAllowed() {
		return nil, errCLIPairingChanged
	}
	resp, _, err = attempt(hub)
	return resp, err
}

// cliTarget finds the paired hub, or the hub on this machine.
// When DUOMU_CALLER_TOKEN is present in the environment (injected into managed
// workers and the Router), it is used directly instead of reading the hub
// master token or node token from disk.
func cliTarget() (base, token string, err error) {
	if callerTok, ok := lookupDuomuEnv("CALLER_TOKEN"); ok {
		if hubURL, hasHub := lookupDuomuEnv("HUB_URL"); hasHub {
			a := strings.TrimSpace(hubURL)
			if !strings.Contains(a, "://") {
				a = "http://" + a
			}
			return strings.TrimRight(a, "/"), callerTok, nil
		}
		home, _ := os.UserHomeDir()
		dir, err := resolveDataDir(home)
		if err != nil {
			return "", "", err
		}
		if c, ok := loadNodeConfigFrom(dir); ok && strings.TrimSpace(c.Hub) != "" {
			return strings.TrimRight(strings.TrimSpace(c.Hub), "/"), callerTok, nil
		}
		addr, err := os.ReadFile(filepath.Join(dir, "addr"))
		if err != nil {
			return "", "", fmt.Errorf("duomu server is not running (no %s/addr)", dir)
		}
		a := strings.TrimSpace(string(addr))
		if !strings.Contains(a, "://") {
			a = "http://" + a
		}
		return strings.TrimRight(a, "/"), callerTok, nil
	}
	home, _ := os.UserHomeDir()
	dir, err := resolveDataDir(home)
	if err != nil {
		return "", "", err
	}
	if c, ok := loadNodeConfigFrom(dir); ok {
		hub := strings.TrimRight(c.Hub, "/")
		return hub, c.Token, nil
	}
	tok, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		return "", "", fmt.Errorf("no token in %s (is the duomu server set up?)", dir)
	}
	addr, err := os.ReadFile(filepath.Join(dir, "addr"))
	if err != nil {
		return "", "", fmt.Errorf("duomu server is not running (no %s/addr)", dir)
	}
	a := strings.TrimSpace(string(addr))
	if !strings.Contains(a, "://") {
		a = "http://" + a
	}
	return a, strings.TrimSpace(string(tok)), nil
}

// cliPair prints a one-time code: a QR code for a phone, or the command that
// joins another computer.
func cliPair(args []string) error {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	computer := fs.Bool("computer", false, "pair another computer instead of a phone")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	kind := "browser"
	if *computer {
		kind = "machine"
	}
	b, err := cliCall("POST", "/api/pair/new", map[string]any{"kind": kind})
	if err != nil {
		return err
	}
	var r struct {
		Code      string   `json:"code"`
		Addresses []string `json:"addresses"`
	}
	json.Unmarshal(b, &r)
	if len(r.Addresses) == 0 {
		return fmt.Errorf("hub has no address")
	}
	if *computer {
		fmt.Printf("\n  在要加入的电脑上运行（10 分钟内有效，只能用一次）：\n\n    duomu node --hub %s --code %s\n\n", r.Addresses[0], r.Code)
		if len(r.Addresses) > 1 {
			fmt.Printf("  连不上的话换一个地址：%s\n\n", strings.Join(r.Addresses[1:], "  "))
		}
		return nil
	}
	u := pairURL(r.Addresses[0], r.Code)
	fmt.Printf("\n  用手机扫码（10 分钟内有效，只能用一次）：\n\n")
	printQR(os.Stdout, u)
	fmt.Printf("\n  %s\n\n", u)
	return nil
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func printResult(b []byte) {
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		if w, ok := m["warning"].(string); ok {
			fmt.Println("warning:", w)
		}
		delete(m, "warning")
		out, _ := json.Marshal(m)
		fmt.Println(string(out))
		return
	}
	os.Stdout.Write(b)
}

type flagList []string

func (l *flagList) String() string     { return strings.Join(*l, ", ") }
func (l *flagList) Set(v string) error { *l = append(*l, v); return nil }

func parseReply(args []string, in io.Reader, tty bool) (map[string]any, error) {
	fs := flag.NewFlagSet("reply", flag.ContinueOnError)
	thread := fs.String("thread", mainThread, "thread to reply in")
	re := fs.String("re", "", "the event (#t123) this answers, shown to the human as a quote")
	inbox := fs.String("inbox", "", "attach an inbox link to a main chat reply")
	draft := fs.String("draft", "", "prefill the linked inbox composer with this draft (requires --inbox)")
	msgKey := fs.String("msg-key", "", "source message key within a merged watch batch (requires --inbox)")
	var opts flagList
	fs.Var(&opts, "opt", "quick-reply choice button for the human (repeatable)")
	var autoPickValues flagList
	fs.Var(&autoPickValues, "auto-pick", "1-based recommended option eligible for Hub auto-pick (requires --auto-pick-action and --auto-pick-rollback)")
	autoPickAction := fs.String("auto-pick-action", "", "whitelisted auto-pick action type (local_fix_round or readonly_diagnose)")
	autoPickRollback := fs.String("auto-pick-rollback", "", "scope and compensation instruction for an automatic choice")
	check := fs.Bool("check", false, "mark as needing the human's review or action (without --opt)")
	to := fs.String("to", "", "send to an extension's own chat with the human (e.g. wechat), only when they asked for it")
	progress := fs.Bool("progress", false, "a short note while still working, in an extension conversation (no footer)")
	var files flagList
	fs.Var(&files, "file", "attach a file (repeatable); in chat use /absolute/path, machine:/absolute/path, or a Feishu link (https://… or [Title](https://…))")
	var evidenceFiles flagList
	fs.Var(&evidenceFiles, "evidence-file", "attach a plain-text read-only evidence report/log for a whitelisted auto-pick card (repeatable, max 3)")
	topic := fs.String("topic", "", "file the reply under this topic")
	wakeTimeout := fs.String("wake-timeout", "", "register a one-shot early-wake timer on this extension thread (e.g. 2h, in 2h, at 2026-12-09 12:00)")
	var wakeFrom flagList
	fs.Var(&wakeFrom, "wake-from", "sender id or name for --wake-timeout (repeatable)")
	var wakeKeywords flagList
	fs.Var(&wakeKeywords, "wake-keyword", "keyword filter for --wake-timeout (repeatable)")
	wakeRegex := fs.String("wake-regex", "", "regex filter for --wake-timeout")
	wakeNote := fs.String("wake-note", "", "follow-up note when woken early or on timeout")
	wakeTo := fs.String("wake-to", "", "worker to wake for --wake-timeout (default: router)")
	force := cliTextFlags(fs, "reply")
	if err := parseArgs(fs, args); err != nil {
		return nil, err
	}
	t, err := textArg(fs.Args(), in, tty, !*force)
	if err != nil && !(err == errTextRequired && larkImageReply(*thread, *to, len(files))) {
		return nil, err
	}
	body := map[string]any{"text": t, "thread": *thread, "re": *re}
	if strings.TrimSpace(*msgKey) != "" && *inbox == "" {
		return nil, fmt.Errorf("--msg-key requires --inbox so the draft is attributed to that source message")
	}
	if *inbox != "" || *draft != "" {
		if err := validateInboxReminder(*inbox, *draft, *thread, *to, *progress, len(files)+len(evidenceFiles)); err != nil {
			return nil, err
		}
		body["inbox"], body["draft"] = *inbox, *draft
		if strings.TrimSpace(*msgKey) != "" {
			body["watch_msg_key"] = strings.TrimSpace(*msgKey)
		}
	}
	if len(opts) > 0 {
		body["options"] = []string(opts)
	}
	if len(autoPickValues) > 1 {
		return nil, fmt.Errorf("--auto-pick may be given only once")
	}
	if len(autoPickValues) == 1 {
		n, err := strconv.Atoi(autoPickValues[0])
		if err != nil {
			return nil, fmt.Errorf("--auto-pick must be a 1-based option index: %w", err)
		}
		body["auto_pick"] = n
	}
	actionSet := false
	rollbackSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "auto-pick-action":
			actionSet = true
		case "auto-pick-rollback":
			rollbackSet = true
		}
	})
	if actionSet {
		body["auto_pick_action"] = strings.TrimSpace(*autoPickAction)
	}
	if rollbackSet {
		body["auto_pick_rollback"] = strings.TrimSpace(*autoPickRollback)
	}
	if *check {
		body["check"] = true
	}
	if *to != "" {
		body["to"] = *to
	}
	if *progress {
		body["progress"] = true
	}
	if *topic != "" {
		body["topic"] = *topic
	}
	if strings.TrimSpace(*wakeTimeout) != "" {
		body["wake_timeout"] = strings.TrimSpace(*wakeTimeout)
	}
	if len(wakeFrom) > 0 {
		body["wake_from"] = []string(wakeFrom)
	}
	if len(wakeKeywords) > 0 {
		body["wake_keywords"] = []string(wakeKeywords)
	}
	if strings.TrimSpace(*wakeRegex) != "" {
		body["wake_regex"] = strings.TrimSpace(*wakeRegex)
	}
	if strings.TrimSpace(*wakeNote) != "" {
		body["wake_note"] = strings.TrimSpace(*wakeNote)
	}
	if strings.TrimSpace(*wakeTo) != "" {
		body["wake_target"] = strings.TrimSpace(*wakeTo)
	}
	if len(evidenceFiles) > 0 {
		if strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(*re), "#"), wbAskReplyPrefix) {
			return nil, fmt.Errorf("工作台私有问答不支持 --evidence-file")
		}
		if *to != "" || !isMainThread(*thread) {
			return nil, fmt.Errorf("--evidence-file is only supported in main chat")
		}
		body["evidence_files"] = []string(evidenceFiles)
	}
	if len(files) > 0 {
		if strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(*re), "#"), wbAskReplyPrefix) {
			return nil, fmt.Errorf("工作台私有问答不支持 --file")
		}
		if *to == "" && isReplyFileThread(*thread) {
			for _, file := range files {
				if err := checkReplyFileArg(file); err != nil {
					return nil, err
				}
			}
			body["file_paths"] = []string(files)
			return body, nil
		}
		for _, file := range files {
			if _, ok, _ := replyLinkFile(file); ok {
				return nil, fmt.Errorf("飞书链接附件只用于 Duomu 会话；发到扩展会话请把链接写进正文")
			}
		}
		blobs, err := readReplyFiles(files)
		if err != nil {
			return nil, err
		}
		body["files"] = blobs
	}
	return body, nil
}

func cliReply(args []string) error {
	body, err := parseReply(args, os.Stdin, isTerminal(os.Stdin))
	if err == flag.ErrHelp {
		return nil
	}
	if err != nil {
		return err
	}
	if body["to"] == nil && isReplyFileThread(body["thread"].(string)) {
		// A reply remains deliverable if its original working directory was removed.
		if cwd, err := os.Getwd(); err == nil {
			body["cwd"] = cwd
		}
	}
	if files, ok := body["files"].([]map[string]string); ok {
		if err := uploadReplyFiles(files); err != nil {
			return err
		}
	}
	return cliPostResult("/api/super/reply", body)
}

func cliSay(args []string) error {
	fs := flag.NewFlagSet("say", flag.ExitOnError)
	clientID := fs.String("client-id", "", "deduplicate retries with this message ID")
	force := cliTextFlags(fs, "say")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	t, err := textArg(fs.Args(), os.Stdin, isTerminal(os.Stdin), !*force)
	if err != nil {
		return err
	}
	return cliPostResult("/api/super/say", map[string]any{"text": t, "client_id": *clientID})
}

func cliAnswer(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: duomu answer <worker> <choice number | label words | esc>")
	}
	return cliPostResult("/api/super/answer", map[string]any{"worker": args[0], "choice": strings.Join(args[1:], " ")})
}

func cliShow(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	before := fs.String("before", "", "for a thread: list the triggers older than this id (e.g. t3985)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: duomu show <trigger-id | thread | worker> [--before ID]")
	}
	path := "/api/super/show/" + url.PathEscape(fs.Arg(0))
	if *before != "" {
		path += "?before=" + url.QueryEscape(*before)
	}
	b, err := cliCall("GET", path, nil)
	if err == nil {
		os.Stdout.Write(b)
	}
	return err
}

func cliList(args []string) error {
	b, err := cliCall("GET", "/api/super/list", nil)
	if err == nil {
		os.Stdout.Write(b)
	}
	return err
}

func cliTimer(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: duomu timer add|ls|pause|resume|rm|title …")
	}
	switch args[0] {
	case "ls", "list":
		b, err := cliCall("GET", "/api/super/timers", nil)
		if err != nil {
			return err
		}
		var r struct{ Timers []*Timer }
		json.Unmarshal(b, &r)
		for _, t := range r.Timers {
			state := "off"
			if t.Enabled && t.Paused {
				state = "paused"
			} else if t.Enabled {
				state = "next " + t.NextRun.Format("01-02 15:04")
			}
			extra := ""
			if t.WakeOn != nil {
				extra = " [wake-on " + t.WakeOn.summary() + "]"
			} else if t.LinkedWatchID != "" {
				extra = " [watch:" + t.LinkedWatchID + "]"
			}
			fmt.Printf("%-5s %-18s %-18s → %s%s  「%s」 %s\n", t.ID, t.Spec, state, orStr(t.Target, "router"), extra, t.displayTitle(), clip(t.Text, 70))
		}
		return nil
	case "pause":
		if len(args) != 2 {
			return fmt.Errorf("usage: duomu timer pause <id>")
		}
		return cliPostResult("/api/super/timers/"+url.PathEscape(args[1])+"/pause", nil)
	case "resume":
		if len(args) != 2 {
			return fmt.Errorf("usage: duomu timer resume <id>")
		}
		return cliPostResult("/api/super/timers/"+url.PathEscape(args[1])+"/resume", nil)
	case "rm", "delete":
		if len(args) != 2 {
			return fmt.Errorf("usage: duomu timer rm <id>")
		}
		return cliPostResult("/api/super/timers/"+args[1]+"/delete", nil)
	case "title":
		// Only the title changes; an empty one is derived from the text again.
		if len(args) < 2 || len(args) > 3 {
			return fmt.Errorf("usage: duomu timer title <id> [<title>]")
		}
		title := ""
		if len(args) == 3 {
			title = args[2]
		}
		b, err := cliCall(http.MethodPost, "/api/super/timers/"+url.PathEscape(args[1]), map[string]any{"title": title})
		if err != nil {
			return err
		}
		// A hub from before titles ignores the field and still answers 200.
		var saved Timer
		if err := json.Unmarshal(b, &saved); err != nil {
			return fmt.Errorf("timer title: unexpected hub response: %w", err)
		}
		if saved.Title == "" {
			return fmt.Errorf("timer title: the hub did not save the title (upgrade the hub to a version with timer titles)")
		}
		printResult(b)
		return nil
	case "add":
		fs := flag.NewFlagSet("timer add", flag.ExitOnError)
		thread := fs.String("thread", mainThread, "thread the timer fires into")
		to := fs.String("to", "", "worker to wake (default: router)")
		topic := fs.String("topic", "", "topic kept active until a one-shot timer fires")
		title := fs.String("title", "", "short title naming the timer's purpose (default: derived from the text)")
		wakeOn := fs.String("wake-on", "", "wake early on matching external reply (ext:<ext>:<chat>[#<topic>], <ext>:<chat>, or channel)")
		var wakeChats flagList
		fs.Var(&wakeChats, "wake-chat", "chat id/conv id for --wake-on (repeatable)")
		wakeTopic := fs.String("wake-topic", "", "group topic for --wake-on")
		wakeScope := fs.String("wake-scope", "", "scope for --wake-on (all | dm | group | doc)")
		var wakeFrom flagList
		fs.Var(&wakeFrom, "wake-from", "sender id or name for --wake-on (repeatable)")
		var wakeKeywords flagList
		fs.Var(&wakeKeywords, "wake-keyword", "keyword for --wake-on (repeatable)")
		wakeRegex := fs.String("wake-regex", "", "regex pattern for --wake-on")
		wakeAtMe := fs.Bool("wake-at-me", false, "require @-mention for --wake-on")
		force := cliTextFlags(fs, "timer add SCHEDULE")
		if err := parseArgs(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			return fmt.Errorf(`usage: duomu timer add [--title TITLE] [--thread T] [--to worker] [--topic TITLE] [--wake-on TARGET] "<every 2h | daily 09:00[,18:00] | weekdays 09:00[,18:00] | weekly mon,thu 09:00[,18:00] | in 30m | at 2026-11-18 09:00>" [<text> | -] (separate multiple HH:MM times with commas, no spaces)`)
		}
		t, err := textArg(fs.Args()[1:], os.Stdin, isTerminal(os.Stdin), !*force)
		if err != nil {
			return err
		}
		body := map[string]any{"spec": fs.Arg(0), "text": t, "thread": *thread, "target": *to, "owner": displayRouterActor(by())}
		if tp := cleanTopic(*topic); tp != "" {
			body["topic"] = tp
		}
		if tt := cleanTimerTitle(*title); tt != "" {
			body["title"] = tt
		}
		hasWake := strings.TrimSpace(*wakeOn) != "" || len(wakeChats) > 0 || strings.TrimSpace(*wakeTopic) != "" ||
			strings.TrimSpace(*wakeScope) != "" || len(wakeFrom) > 0 || len(wakeKeywords) > 0 ||
			strings.TrimSpace(*wakeRegex) != "" || *wakeAtMe
		if hasWake {
			wf := WatchFilter{
				Scope:    strings.TrimSpace(*wakeScope),
				Chats:    []string(wakeChats),
				Topic:    strings.TrimSpace(*wakeTopic),
				Senders:  []string(wakeFrom),
				AtMe:     *wakeAtMe,
				Keywords: []string(wakeKeywords),
				Regex:    strings.TrimSpace(*wakeRegex),
			}
			if err := applyWatchTarget(&wf, *wakeOn); err != nil {
				return err
			}
			norm, _, err := normalizeWatchFilter(wf)
			if err != nil {
				return err
			}
			body["wake_on"] = norm
		}
		return cliPostResult("/api/super/timers", body)
	}
	return fmt.Errorf("unknown timer command %q", args[0])
}

func cliHook(args []string) error {
	fs := flag.NewFlagSet("hook", flag.ExitOnError)
	thread := fs.String("thread", "", "thread id")
	from := fs.String("from", "", "sender")
	force := cliTextFlags(fs, "hook SOURCE")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: duomu hook <source> [<text> | -]")
	}
	t, err := textArg(fs.Args()[1:], os.Stdin, isTerminal(os.Stdin), !*force)
	if err != nil {
		return err
	}
	return cliPostResult("/hooks/"+fs.Arg(0), map[string]any{"thread": *thread, "from": *from, "text": t})
}

func orStr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}
