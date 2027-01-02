package duomu

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"strings"
)

// cliKB is the agent-facing knowledge-base command surface. Dangerous
// operations (merge, permanent delete) stay browser-only and are intentionally
// not offered here.
func cliKB(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: duomu kb status | list | search | show | note | departments | shared | shared-doc | shared-code")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "status":
		return cliKBStatus(rest)
	case "list":
		return cliKBList(rest)
	case "search":
		return cliKBSearch(rest)
	case "show":
		return cliKBShow(rest)
	case "note":
		return cliKBNote(rest)
	case "departments":
		return cliKBDepartments(rest)
	case "shared":
		return cliKBShared(rest)
	case "shared-doc":
		return cliKBSharedDoc(rest)
	case "shared-code":
		return cliKBSharedCode(rest)
	default:
		return fmt.Errorf("unknown duomu kb subcommand %q", cmd)
	}
}

func cliKBStatus(_ []string) error {
	b, err := cliCall("GET", "/api/super/kb/settings", nil)
	if err != nil {
		return err
	}
	var data struct {
		Status string `json:"status"`
		Rev    uint64 `json:"rev"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	fmt.Printf("knowledge-base: %s (rev %d)\n", data.Status, data.Rev)
	return nil
}

// kbListParams is the parsed form of `duomu kb list` arguments.
type kbListParams struct {
	Kind  string
	Limit int
}

func parseKBListArgs(args []string) (kbListParams, error) {
	fs := flag.NewFlagSet("kb list", flag.ContinueOnError)
	kind := fs.String("kind", "", "filter by object kind")
	limit := fs.Int("limit", kbSearchDefaultLimit, "maximum entries")
	if err := parseArgs(fs, args); err != nil {
		return kbListParams{}, err
	}
	return kbListParams{Kind: strings.TrimSpace(*kind), Limit: *limit}, nil
}

func cliKBList(args []string) error {
	p, err := parseKBListArgs(args)
	if err != nil {
		return err
	}
	q := url.Values{}
	if p.Kind != "" {
		q.Set("kind", p.Kind)
	}
	if p.Limit > 0 {
		q.Set("limit", fmt.Sprint(p.Limit))
	}
	b, err := cliCall("GET", "/api/super/kb/list?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	var data struct {
		Entries []kbObject `json:"entries"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	for _, e := range data.Entries {
		mark := ""
		if e.forcedPrivate() {
			mark = " [private]"
		}
		fmt.Printf("%s\t%s%s\n", e.ID, e.Title, mark)
	}
	return nil
}

// kbSearchParams is the parsed form of `duomu kb search` arguments.
type kbSearchParams struct {
	Kind  string
	JSON  bool
	Query string
}

func parseKBSearchArgs(args []string) (kbSearchParams, error) {
	fs := flag.NewFlagSet("kb search", flag.ContinueOnError)
	kind := fs.String("kind", "", "optional kind filter")
	asJSON := fs.Bool("json", false, "print raw JSON")
	if err := parseArgs(fs, args); err != nil {
		return kbSearchParams{}, err
	}
	if fs.NArg() == 0 {
		return kbSearchParams{}, fmt.Errorf("duomu kb search needs a query")
	}
	return kbSearchParams{Kind: strings.TrimSpace(*kind), JSON: *asJSON, Query: strings.Join(fs.Args(), " ")}, nil
}

func cliKBSearch(args []string) error {
	p, err := parseKBSearchArgs(args)
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("q", p.Query)
	if p.Kind != "" {
		q.Set("kind", p.Kind)
	}
	b, err := cliCall("GET", "/api/super/kb/search?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if p.JSON {
		fmt.Println(string(b))
		return nil
	}
	var data struct {
		Results []kbSearchHit `json:"results"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	if len(data.Results) == 0 {
		fmt.Println("no matches")
		return nil
	}
	for _, h := range data.Results {
		fmt.Printf("%s\t%s\n\t%s\n", h.ID, h.Title, h.Snippet)
	}
	return nil
}

func cliKBShow(args []string) error {
	fs := flag.NewFlagSet("kb show", flag.ContinueOnError)
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: duomu kb show <id>")
	}
	b, err := cliCall("GET", "/api/super/kb/show/"+url.PathEscape(fs.Arg(0)), nil)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		return err
	}
	_, err = fmt.Println(strings.TrimSpace(pretty.String()))
	return err
}

// kbNoteParams is the parsed form of `duomu kb note` arguments.
type kbNoteParams struct {
	ObjectID string
	Text     string
}

func parseKBNoteArgs(args []string) (kbNoteParams, error) {
	fs := flag.NewFlagSet("kb note", flag.ContinueOnError)
	id := fs.String("id", "", "target object id")
	if err := parseArgs(fs, args); err != nil {
		return kbNoteParams{}, err
	}
	if strings.TrimSpace(*id) == "" || fs.NArg() == 0 {
		return kbNoteParams{}, fmt.Errorf("usage: duomu kb note -id <object-id> <text>")
	}
	return kbNoteParams{ObjectID: strings.TrimSpace(*id), Text: strings.Join(fs.Args(), " ")}, nil
}

func cliKBNote(args []string) error {
	p, err := parseKBNoteArgs(args)
	if err != nil {
		return err
	}
	_, err = cliCall("POST", "/api/super/kb/note", map[string]string{
		"object_id": p.ObjectID, "text": p.Text, "writer": kbWriterExtension,
	})
	return err
}
