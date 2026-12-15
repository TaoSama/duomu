package duomu

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

const commandFamilyUsage = "usage: collie command-family ls | collie command-family rm <lark-cli:<family>>"

const commandFamilyHelp = "collie command-family — manage pre-approved lark-cli command families\n\n" +
	"  ls                 list granted families\n" +
	"  rm <key>           revoke a family grant (idempotent)\n\n" +
	"Keys look like lark-cli:base; grants are created from the\n" +
	"human approval flow, never from this command."

// commandFamilyCLIRequest is the parsed, side-effect-free result of the CLI
// arguments so parsing can be tested offline.
type commandFamilyCLIRequest struct {
	action string // "ls" | "rm"
	key    string
	help   bool
}

// parseCommandFamilyArgs parses `command-family` arguments with a standard
// flag.FlagSet. It never performs I/O or network access.
func parseCommandFamilyArgs(args []string) (commandFamilyCLIRequest, error) {
	if len(args) == 0 {
		return commandFamilyCLIRequest{}, errors.New(commandFamilyUsage)
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		return commandFamilyCLIRequest{help: true}, nil
	}
	req := commandFamilyCLIRequest{}
	switch args[0] {
	case "ls", "list":
		req.action = "ls"
		help, rest, err := parseCommandFamilyFlags("command-family ls", args[1:])
		if err != nil {
			return req, err
		}
		if help {
			req.help = true
			return req, nil
		}
		if len(rest) != 0 {
			return req, errors.New("usage: collie command-family ls")
		}
	case "rm", "delete":
		req.action = "rm"
		help, rest, err := parseCommandFamilyFlags("command-family rm", args[1:])
		if err != nil {
			return req, err
		}
		if help {
			req.help = true
			return req, nil
		}
		if len(rest) != 1 {
			return req, errors.New("usage: collie command-family rm <lark-cli:<family>>")
		}
		req.key = rest[0]
	default:
		return req, fmt.Errorf("unknown command-family subcommand %q: %s", args[0], commandFamilyUsage)
	}
	return req, nil
}

func parseCommandFamilyFlags(name string, args []string) (bool, []string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	help, shortHelp := commandFamilyHelpFlags(fs)
	if err := fs.Parse(args); err != nil {
		return false, nil, err
	}
	return *help || *shortHelp, fs.Args(), nil
}

func commandFamilyHelpFlags(fs *flag.FlagSet) (*bool, *bool) {
	help := fs.Bool("help", false, "show help")
	short := fs.Bool("h", false, "show help")
	return help, short
}

// cliCommandFamily is `collie command-family`: list or revoke lark-cli family
// grants. Granting stays with the human approval flow on the hub.
func cliCommandFamily(args []string) error {
	req, err := parseCommandFamilyArgs(args)
	if err != nil {
		return err
	}
	if req.help {
		fmt.Fprintln(os.Stdout, commandFamilyHelp)
		return nil
	}
	switch req.action {
	case "ls":
		b, err := cliCall("GET", "/api/super/command-families", nil)
		if err != nil {
			return err
		}
		var r struct {
			Families []string `json:"families"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		if len(r.Families) == 0 {
			fmt.Println("（没有已授权的 lark-cli 命令族）")
			return nil
		}
		for _, key := range r.Families {
			fmt.Println(key)
		}
		return nil
	case "rm":
		if !validCommandFamilyKey(req.key) {
			return fmt.Errorf("%w: %q", ErrInvalidCommandFamilyKey, req.key)
		}
		return cliPostResult("/api/super/command-families/delete", map[string]any{"key": req.key})
	default:
		return errors.New(commandFamilyUsage)
	}
}
