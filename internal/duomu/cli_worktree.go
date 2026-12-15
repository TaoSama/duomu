package duomu

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const worktreeCLIUsage = "usage: collie worktree <list|prune> [flags]"

func cliWorktree(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(worktreeCLIUsage)
		return nil
	}
	switch args[0] {
	case "ls", "list":
		return cliWorktreeList(args[1:])
	case "prune":
		return cliWorktreePrune(args[1:])
	default:
		return fmt.Errorf("unknown worktree subcommand %q (%s)", args[0], worktreeCLIUsage)
	}
}

func cliWorktreeList(args []string) error {
	fs := flag.NewFlagSet("worktree list", flag.ContinueOnError)
	machine := fs.String("machine", "", "filter by machine name or ID")
	repo := fs.String("repo", "", "filter by repository path")
	all := fs.Bool("all", false, "include already-reclaimed worktrees")
	if err := parseArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	q := url.Values{}
	if *machine != "" {
		q.Set("machine", *machine)
	}
	if *repo != "" {
		r := *repo
		if home, err := os.UserHomeDir(); err == nil && home != "/" {
			r = tildeIn(home, r)
		}
		q.Set("repo", r)
	}
	if *all {
		q.Set("all", "1")
	}
	path := "/api/super/worktrees"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	b, err := cliCall(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var resp struct {
		Worktrees []ManagedWorktree `json:"worktrees"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		os.Stdout.Write(b)
		return nil
	}
	if len(resp.Worktrees) == 0 {
		fmt.Println("No managed worktrees.")
		return nil
	}
	for _, wt := range resp.Worktrees {
		state := "active"
		switch {
		case !wt.ReclaimedAt.IsZero():
			state = "reclaimed " + wt.ReclaimedAt.Local().Format("01-02 15:04")
		case wt.LastSkipGate != "":
			state = fmt.Sprintf("kept[%s]: %s", wt.LastSkipGate, wt.LastSkipReason)
		case !wt.ReclaimAfter.IsZero():
			state = "reclaim_after " + wt.ReclaimAfter.Local().Format("01-02 15:04")
		}
		fmt.Printf("%-10s %-16s %-24s %s  (%s)\n", orStr(wt.Machine, "hub"), orStr(wt.Worker, "-"), wt.Branch, wt.Path, state)
	}
	return nil
}

func cliWorktreePrune(args []string) error {
	fs := flag.NewFlagSet("worktree prune", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview safety checks without removing any worktree")
	machine := fs.String("machine", "", "limit pruning to this machine")
	repo := fs.String("repo", "", "limit pruning to this repository path")
	worker := fs.String("worker", "", "limit pruning to a specific worker name")
	includeUnreg := fs.Bool("include-unregistered", false, "also scan <repo>/.claude/worktrees/* for historical unregistered worktrees (requires --repo)")
	jsonOut := fs.Bool("json", false, "output raw JSON result")
	if err := parseArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	repoPath := strings.TrimSpace(*repo)
	if repoPath != "" {
		if home, err := os.UserHomeDir(); err == nil && home != "/" {
			repoPath = tildeIn(home, repoPath)
		}
	}
	body := worktreePruneRequest{
		DryRun:              *dryRun,
		Machine:             strings.TrimSpace(*machine),
		Repo:                repoPath,
		Worker:              strings.TrimSpace(*worker),
		IncludeUnregistered: *includeUnreg,
	}
	b, err := cliCall(http.MethodPost, "/api/super/worktrees/prune", body)
	if err != nil {
		return err
	}
	if *jsonOut {
		printResult(b)
		return nil
	}
	var res worktreePruneResult
	if err := json.Unmarshal(b, &res); err != nil {
		printResult(b)
		return nil
	}
	if res.Checked == 0 {
		fmt.Println("No worktrees matched.")
		return nil
	}
	for _, item := range res.Results {
		switch {
		case item.Reclaimed:
			extra := ""
			if item.BranchDeleted {
				extra = " (deleted merged branch " + item.Branch + ")"
			} else if item.AlreadyGone {
				extra = " (directory already gone; pruned git metadata)"
			}
			fmt.Printf("RECLAIMED     %s  [%s]%s\n", item.Path, item.Branch, extra)
		case item.DryRun && item.Eligible:
			fmt.Printf("WOULD_RECLAIM %s  [%s]\n", item.Path, item.Branch)
		default:
			fmt.Printf("KEPT          %s  [%s] gate=%s: %s\n", item.Path, orStr(item.Branch, "-"), item.Gate, item.Reason)
		}
	}
	mode := "prune"
	if res.DryRun {
		mode = "dry-run"
	}
	fmt.Printf("summary (%s): checked=%d eligible=%d reclaimed=%d kept=%d\n",
		mode, res.Checked, res.Eligible, res.Reclaimed, res.Kept)
	return nil
}
