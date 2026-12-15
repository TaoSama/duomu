package duomu

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

const threadUsage = "usage: collie thread rm ID [ID...]"

func cliThread(args []string) error {
	fs := flag.NewFlagSet("thread", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), threadUsage)
		fmt.Fprintln(fs.Output(), "Permanently delete event threads and their history. chat:main is protected.")
	}
	if err := parseArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() < 2 || fs.Arg(0) != "rm" {
		return errors.New(threadUsage)
	}
	return cliPostResult(threadDeletePath, threadDeleteRequest{IDs: fs.Args()[1:], Pane: os.Getenv("HERDR_PANE_ID")})
}
