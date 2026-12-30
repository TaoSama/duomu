package duomu

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// cliMemory reads the human's standing instructions and notes from the hub,
// on any computer. Only the Router writes them.
func cliMemory(args []string) error {
	return runMemoryCLI(args, os.Stdout, func(path string) ([]byte, error) { return cliCall(http.MethodGet, path, nil) })
}

func runMemoryCLI(args []string, out io.Writer, get func(path string) ([]byte, error)) error {
	fs := flag.NewFlagSet("memory", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() {
		fmt.Fprintln(out, "usage: duomu memory [FILE]\nPrint one memory file, such as instructions.md or notes/index.md; without FILE, list them.\nRead-only: to have something remembered, tell the main chat with duomu report.\nSearch them with duomu search --scope memory.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("usage: duomu memory [FILE]")
	}
	if name := fs.Arg(0); name != "" {
		b, err := get("/api/super/memory?file=" + url.QueryEscape(name))
		if err != nil {
			return err
		}
		var one struct {
			File memFile `json:"file"`
		}
		if err := json.Unmarshal(b, &one); err != nil {
			return err
		}
		fmt.Fprintln(out, strings.TrimRight(one.File.Text, "\n"))
		return nil
	}
	b, err := get("/api/super/memory?meta=1")
	if err != nil {
		return err
	}
	var all struct {
		Files []memFile `json:"files"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for _, f := range all.Files {
		fmt.Fprintf(out, "%s\t%s\n", f.Name, f.Title)
	}
	return nil
}
