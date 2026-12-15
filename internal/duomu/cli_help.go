package duomu

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

const helpCLIUsage = "usage: collie help <topic>"

func cliHelp(args []string) error {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), helpCLIUsage) }
	if err := fs.Parse(args); err != nil {
		return cliFlagHelpNil(err)
	}
	if fs.NArg() > 1 {
		return errors.New(helpCLIUsage)
	}
	dir, err := currentRouterDir()
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		topics, err := helpTopics(dir)
		if err != nil {
			return err
		}
		fmt.Printf("%s\navailable: %s\n", helpCLIUsage, strings.Join(topics, ", "))
		return nil
	}
	body, err := readRouterHelp(dir, fs.Arg(0))
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(os.Stdout, body)
	return err
}
