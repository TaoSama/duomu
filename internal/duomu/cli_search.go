package duomu

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	defaultCLISearchLimit    = 10
	cliSearchSnippetMaxRunes = 120
	cliSearchMetaMaxRunes    = 32
	searchUsageLine          = "usage: duomu search [--scope all|chat|worker|topic|memory|file] [--limit N] [--thread ID] [--cursor C] [--json] <query>"
)

type searchCLIOpts struct {
	Path   string
	Query  string
	Scope  string
	Thread string
	Limit  int
	Cursor string
	JSON   bool
}

func normalizeCLISearchScope(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case searchScopeAll, searchScopeChat, searchScopeWorker, searchScopeTopic, searchScopeMemory, searchScopeFile:
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func reorderKnownFlagsFirst(args []string, valueFlags, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			raw := strings.TrimLeft(a, "-")
			name, hasEq := raw, false
			if eq := strings.IndexByte(raw, '='); eq >= 0 {
				name, hasEq = raw[:eq], true
			}
			switch {
			case valueFlags[name]:
				flags = append(flags, a)
				if !hasEq && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			case boolFlags[name]:
				flags = append(flags, a)
			case len(pos) == 0 || strings.HasPrefix(a, "--"):
				flags = append(flags, a)
			default:
				pos = append(pos, a)
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func parseSearch(args []string) (searchCLIOpts, error) {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	scopeFlag := fs.String("scope", searchScopeAll, "search scope: all | chat | worker | topic | memory | file (defaults to chat when --thread is set)")
	limitFlag := fs.Int("limit", defaultCLISearchLimit, fmt.Sprintf("max results to return (1-%d)", maxSearchLimit))
	threadFlag := fs.String("thread", "", "filter chat results to a specific thread id (e.g. chat:main)")
	cursorFlag := fs.String("cursor", "", "pagination cursor from a previous search")
	jsonFlag := fs.Bool("json", false, "output raw JSON response")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), searchUsageLine)
		fs.PrintDefaults()
	}
	reordered := reorderKnownFlagsFirst(
		args,
		map[string]bool{"scope": true, "limit": true, "thread": true, "cursor": true},
		map[string]bool{"json": true, "h": true, "help": true},
	)
	if err := fs.Parse(reordered); err != nil {
		return searchCLIOpts{}, err
	}
	scopeSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "scope" {
			scopeSet = true
		}
	})
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return searchCLIOpts{}, fmt.Errorf("%s", searchUsageLine)
	}
	if *limitFlag < 1 || *limitFlag > maxSearchLimit {
		return searchCLIOpts{}, fmt.Errorf("--limit must be between 1 and %d", maxSearchLimit)
	}
	thread := strings.TrimSpace(*threadFlag)
	scope := searchScopeAll
	if scopeSet {
		norm, ok := normalizeCLISearchScope(*scopeFlag)
		if !ok {
			return searchCLIOpts{}, fmt.Errorf("invalid --scope %q (supported: all | chat | worker | topic | memory | file)", *scopeFlag)
		}
		scope = norm
	} else if thread != "" {
		scope = searchScopeChat
	}
	if thread != "" && scope != searchScopeChat && scope != searchScopeAll {
		return searchCLIOpts{}, fmt.Errorf("--thread can only be used with --scope chat or --scope all")
	}
	cursor := strings.TrimSpace(*cursorFlag)

	q := url.Values{}
	q.Set("q", query)
	q.Set("scope", scope)
	q.Set("limit", strconv.Itoa(*limitFlag))
	if thread != "" {
		q.Set("thread", thread)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return searchCLIOpts{
		Path:   "/api/super/search?" + q.Encode(),
		Query:  query,
		Scope:  scope,
		Thread: thread,
		Limit:  *limitFlag,
		Cursor: cursor,
		JSON:   *jsonFlag,
	}, nil
}

func clipSearchRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || s == "" {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return strings.TrimRight(string(rs[:maxRunes-1]), " ") + "…"
}

func formatSearchHit(idx int, h SearchHit) string {
	kind := strings.ToLower(strings.TrimSpace(h.Kind))
	if kind == "" {
		kind = searchKindEntry
	}
	ts := "-"
	if !h.At.IsZero() {
		ts = h.At.Format("2006-01-02 15:04")
	}
	id := oneLine(h.ID)
	title := oneLine(h.Title)
	if id == "" {
		id = title
	}
	if id == "" {
		id = "-"
	}

	var meta []string
	switch kind {
	case searchKindEntry:
		if r := displayRouterActor(h.Role); r != "" {
			meta = append(meta, r)
		}
		if tp := clipSearchRunes(oneLine(h.Topic), cliSearchMetaMaxRunes); tp != "" {
			meta = append(meta, tp)
		}
		if th := strings.TrimSpace(h.Thread); th != "" && th != mainThread {
			meta = append(meta, th)
		}
	case searchKindWorker:
		if title != "" && !strings.EqualFold(title, id) {
			meta = append(meta, clipSearchRunes(title, cliSearchMetaMaxRunes))
		}
		if st := searchRouteStatus(string(h.Route)); st != "" {
			meta = append(meta, st)
		}
		if th := strings.TrimSpace(h.Thread); th != "" && th != mainThread {
			meta = append(meta, th)
		}
	case searchKindTopic:
		if title != "" && title != id {
			meta = append(meta, clipSearchRunes(title, cliSearchMetaMaxRunes))
		}
		if th := strings.TrimSpace(h.Thread); th != "" && th != id {
			meta = append(meta, th)
		}
	case searchKindFile:
		if th := strings.TrimSpace(h.Thread); th != "" && th != mainThread {
			meta = append(meta, th)
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "%d. [%s] %s %s", idx, kind, ts, id)
	if len(meta) > 0 {
		sb.WriteString(" (")
		sb.WriteString(strings.Join(meta, " · "))
		sb.WriteString(")")
	}
	snip := oneLine(h.Snippet)
	if snip == "" && (kind == searchKindMemory || kind == searchKindDream) && title != "" && title != id {
		snip = title
	}
	if snip != "" && snip != id {
		sb.WriteString(" — ")
		sb.WriteString(clipSearchRunes(snip, cliSearchSnippetMaxRunes))
	}
	return sb.String()
}

func formatSearchResult(res SearchResult, thread string) string {
	scope := strings.TrimSpace(res.Scope)
	if scope == "" {
		scope = searchScopeAll
	}
	ctx := "scope=" + scope
	if th := strings.TrimSpace(thread); th != "" {
		ctx += ", thread=" + th
	}
	if len(res.Results) == 0 {
		return fmt.Sprintf("No matches for %q (%s).\n", res.Query, ctx)
	}
	total := res.Total
	if total < len(res.Results) {
		total = len(res.Results)
	}
	noun := "matches"
	if total == 1 {
		noun = "match"
	}
	var sb strings.Builder
	if len(res.Results) < total {
		fmt.Fprintf(&sb, "Found %d %s (showing %d, %s):\n", total, noun, len(res.Results), ctx)
	} else {
		fmt.Fprintf(&sb, "Found %d %s (%s):\n", total, noun, ctx)
	}
	for i, h := range res.Results {
		sb.WriteString(formatSearchHit(i+1, h))
		sb.WriteByte('\n')
	}
	if res.HasMore {
		if cur := strings.TrimSpace(res.NextCursor); cur != "" {
			fmt.Fprintf(&sb, "... more results available (use --cursor %s)\n", cur)
		} else {
			sb.WriteString("... more results available\n")
		}
	}
	return sb.String()
}

func runSearchCLI(args []string, call func(method, path string, body any) ([]byte, error), out io.Writer) error {
	return runSearchCLIWithPane(args, "", call, out)
}

func runSearchCLIWithPane(args []string, pane string, call func(method, path string, body any) ([]byte, error), out io.Writer) error {
	opts, err := parseSearch(args)
	if err == flag.ErrHelp {
		return nil
	}
	if err != nil {
		return err
	}
	path := opts.Path
	if pane = strings.TrimSpace(pane); pane != "" {
		path += "&pane=" + url.QueryEscape(pane)
	}
	b, err := call("GET", path, nil)
	if err != nil {
		return err
	}
	if opts.JSON {
		if _, err := out.Write(b); err != nil {
			return err
		}
		if len(b) == 0 || b[len(b)-1] != '\n' {
			_, err = out.Write([]byte{'\n'})
			return err
		}
		return nil
	}
	var res SearchResult
	if err := json.Unmarshal(b, &res); err != nil {
		return fmt.Errorf("decode search response: %w", err)
	}
	if strings.TrimSpace(res.Query) == "" {
		res.Query = opts.Query
	}
	if strings.TrimSpace(res.Scope) == "" {
		res.Scope = opts.Scope
	}
	_, err = io.WriteString(out, formatSearchResult(res, opts.Thread))
	return err
}

func cliSearch(args []string) error {
	return runSearchCLIWithPane(args, os.Getenv("HERDR_PANE_ID"), cliCall, os.Stdout)
}
