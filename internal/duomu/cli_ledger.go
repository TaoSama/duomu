package duomu

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

const ledgerCLIUsage = "usage: duomu ledger add --kind todo|decision --re ENTRY [--task TASK] [text|-] | list [--kind KIND] [--re ENTRY] [--open] [--limit N] | done ID"

func cliLedger(args []string) error {
	root := flag.NewFlagSet("ledger", flag.ContinueOnError)
	root.Usage = func() { fmt.Fprintln(root.Output(), ledgerCLIUsage) }
	if err := root.Parse(args); err != nil {
		return cliFlagHelpNil(err)
	}
	switch root.Arg(0) {
	case "add":
		return cliLedgerAdd(root.Args()[1:])
	case "list":
		return cliLedgerList(root.Args()[1:])
	case "done":
		return cliLedgerDone(root.Args()[1:])
	default:
		return errors.New(ledgerCLIUsage)
	}
}

func cliLedgerAdd(args []string) error {
	fs := flag.NewFlagSet("ledger add", flag.ContinueOnError)
	kind := fs.String("kind", "", "todo or decision")
	re := fs.String("re", "", "human message ID this records (required)")
	task := fs.String("task", "", "related task file or slug")
	force := cliTextFlags(fs, "ledger add")
	if err := parseArgs(fs, args); err != nil {
		return cliFlagHelpNil(err)
	}
	dir, err := currentRouterDir()
	if err != nil {
		return err
	}
	text, err := textArg(fs.Args(), os.Stdin, isTerminal(os.Stdin), !*force)
	if err != nil {
		return err
	}
	source := normalizeLedgerMessageID(*re)
	aliases, err := fetchLedgerAliases(source, nil)
	if err != nil {
		return err
	}
	return cliLedgerWrite(ledgerWrite{Dir: dir, Kind: *kind, Re: aliases.canonical(source), Task: *task, Text: text})
}

func cliLedgerList(args []string) error {
	fs := flag.NewFlagSet("ledger list", flag.ContinueOnError)
	kind := fs.String("kind", "", "filter by todo or decision")
	re := fs.String("re", "", "filter by human message ID")
	open := fs.Bool("open", false, "only open todos")
	limit := fs.Int("limit", 50, "maximum entries, newest first; 0 means all")
	if err := parseArgs(fs, args); err != nil {
		return cliFlagHelpNil(err)
	}
	if fs.NArg() != 0 || *limit < 0 || *kind != "" && *kind != "todo" && *kind != "decision" {
		return errors.New("usage: duomu ledger list [--kind todo|decision] [--re ENTRY] [--open] [--limit N]")
	}
	source := normalizeLedgerMessageID(*re)
	reProvided := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "re" {
			reProvided = true
		}
	})
	if reProvided && source == "" {
		return errors.New("human message ID is required")
	}
	dir, err := currentRouterDir()
	if err != nil {
		return err
	}
	ledger, err := loadLedger(dir)
	if err != nil {
		return err
	}
	if reProvided {
		aliases, err := fetchLedgerAliases(source, ledger.Entries)
		if err != nil {
			return err
		}
		source = aliases.canonical(source)
		for i := range ledger.Entries {
			ledger.Entries[i].Re = aliases.canonical(ledger.Entries[i].Re)
		}
	}
	entries := selectLedgerEntries(ledger, *kind, source, *open, *limit)
	return json.NewEncoder(os.Stdout).Encode(humanLedger{Entries: entries})
}

func fetchLedgerAliases(source string, entries []ledgerEntry) (ledgerAliases, error) {
	ids := map[string]bool{}
	for _, entry := range entries {
		if ledgerTriggerID.MatchString(entry.Re) {
			ids[entry.Re] = true
		}
	}
	if ledgerTriggerID.MatchString(source) {
		ids[source] = true
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var aliases ledgerAliases
	resolved, err := cliCall("POST", ledgerAliasesPath, ids)
	if err != nil {
		return nil, fmt.Errorf("resolve ledger message IDs: %w", err)
	}
	if err := json.Unmarshal(resolved, &aliases); err != nil {
		return nil, fmt.Errorf("decode ledger aliases: %w", err)
	}
	return aliases, nil
}

func cliLedgerDone(args []string) error {
	fs := flag.NewFlagSet("ledger done", flag.ContinueOnError)
	if err := parseArgs(fs, args); err != nil {
		return cliFlagHelpNil(err)
	}
	if fs.NArg() != 1 {
		return errors.New("usage: duomu ledger done ID")
	}
	dir, err := currentRouterDir()
	if err != nil {
		return err
	}
	return cliLedgerWrite(ledgerWrite{Dir: dir, ID: fs.Arg(0)})
}

// A Hub owns its Router tree, including while fenced or installing a snapshot.
// A node has no Hub database and must still be able to edit while disconnected.
func cliLedgerWrite(op ledgerWrite) error {
	for _, name := range []string{"herd.db", haLocalStateFileName} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(op.Dir), name)); err == nil {
			return cliPostResult(ledgerWritePath, op)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	entry, err := op.apply(op.Dir)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(entry)
}
