package duomu

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

func init() { cliCommands["context"] = cliContext }

const contextCLIUsage = "usage: duomu context [--re <trigger_id>] [--conv <conv_id>] [--scope topic|chat] [--before <cursor>] [--topic <thread_id>] [--msg <message_id>] [--limit N] [--pages N] [--days N] [--json]"

type contextCLIOpts struct {
	Path string
	JSON bool
}

func parseContextCLI(args []string, out io.Writer) (contextCLIOpts, error) {
	fs := flag.NewFlagSet("context", flag.ContinueOnError)
	if out != nil {
		fs.SetOutput(out)
	}
	reFlag := fs.String("re", "", "anchor trigger id (e.g. t81999)")
	convFlag := fs.String("conv", "", "conversation id (e.g. larkx:chat_example_123)")
	scopeFlag := fs.String("scope", "", "context scope: topic | chat")
	beforeFlag := fs.String("before", "", "pagination cursor from a previous duomu context call")
	topicFlag := fs.String("topic", "", "read a specific topic (root_id or thread_id) within the conversation")
	msgFlag := fs.String("msg", "", "read a single referenced message within the conversation")
	limitFlag := fs.Int("limit", contextDefaultLimit, fmt.Sprintf("max messages to return (1-%d)", contextMaxLimit))
	pagesFlag := fs.Int("pages", 1, fmt.Sprintf("max history pages to pull (1-%d)", contextMaxPages))
	daysFlag := fs.Int("days", contextMaxDays, fmt.Sprintf("max lookback window in days (1-%d)", contextMaxDays))
	jsonFlag := fs.Bool("json", false, "output raw JSON response")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), contextCLIUsage)
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		return contextCLIOpts{}, err
	}
	if fs.NArg() > 0 {
		return contextCLIOpts{}, fmt.Errorf("%s", contextCLIUsage)
	}
	limitSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "limit" {
			limitSet = true
		}
	})

	re := strings.TrimPrefix(strings.TrimSpace(*reFlag), "#")
	conv := strings.TrimSpace(*convFlag)
	scope := strings.ToLower(strings.TrimSpace(*scopeFlag))
	before := strings.TrimSpace(*beforeFlag)
	topic := strings.TrimSpace(*topicFlag)
	msg := strings.TrimSpace(*msgFlag)

	if scope != "" && scope != string(ScopeTopic) && scope != string(ScopeChat) {
		return contextCLIOpts{}, fmt.Errorf("invalid --scope %q (supported: topic | chat)", *scopeFlag)
	}
	if limitSet && (*limitFlag < 1 || *limitFlag > contextMaxLimit) {
		return contextCLIOpts{}, fmt.Errorf("--limit must be between 1 and %d", contextMaxLimit)
	}
	if *pagesFlag < 1 || *pagesFlag > contextMaxPages {
		return contextCLIOpts{}, fmt.Errorf("--pages must be between 1 and %d", contextMaxPages)
	}
	if *daysFlag < 1 || *daysFlag > contextMaxDays {
		return contextCLIOpts{}, fmt.Errorf("--days must be between 1 and %d", contextMaxDays)
	}
	if msg != "" && (before != "" || topic != "" || *pagesFlag > 1) {
		return contextCLIOpts{}, fmt.Errorf("--msg cannot be combined with --before, --topic, or --pages > 1")
	}
	if topic != "" && scope == string(ScopeChat) {
		return contextCLIOpts{}, fmt.Errorf("--topic cannot be combined with --scope chat")
	}

	q := url.Values{}
	if re != "" {
		q.Set("re", re)
	}
	if conv != "" {
		q.Set("conv", conv)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	if before != "" {
		q.Set("before", before)
	}
	if topic != "" {
		q.Set("topic", topic)
	}
	if msg != "" {
		q.Set("msg", msg)
	}
	if limitSet {
		q.Set("limit", strconv.Itoa(*limitFlag))
	}
	q.Set("pages", strconv.Itoa(*pagesFlag))
	q.Set("days", strconv.Itoa(*daysFlag))
	if pane := strings.TrimSpace(os.Getenv("HERDR_PANE_ID")); pane != "" {
		q.Set("pane", pane)
	}
	return contextCLIOpts{
		Path: "/api/super/context?" + q.Encode(),
		JSON: *jsonFlag,
	}, nil
}

func cliContext(args []string) error {
	return runContextCLI(args, os.Stdout, func(path string) ([]byte, error) {
		return cliCall(http.MethodGet, path, nil)
	})
}

func runContextCLI(args []string, out io.Writer, call func(path string) ([]byte, error)) error {
	opts, err := parseContextCLI(args, out)
	if err != nil {
		return cliFlagHelpNil(err)
	}
	raw, err := call(opts.Path)
	if err != nil {
		return err
	}
	if opts.JSON {
		_, err = out.Write(append(raw, '\n'))
		return err
	}
	var resp contextAPIResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}
	_, err = io.WriteString(out, resp.Text)
	return err
}
