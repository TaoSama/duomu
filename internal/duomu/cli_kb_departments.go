package duomu

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// cliKBDepartments hands in a new list of the departments whose members may be
// answered from the owner's material. The owner confirms it on the page.
func cliKBDepartments(args []string) error {
	fs := flag.NewFlagSet("kb departments", flag.ContinueOnError)
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf(`usage: duomu kb departments FILE   ("-" reads standard input; one "ID FULL-NAME" a line, the whole list)`)
	}
	in := io.Reader(os.Stdin)
	if name := fs.Arg(0); name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	text, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	list := parseAskerDepartments(string(text))
	if err := list.check(); err != nil {
		return err
	}
	b, err := cliCall("POST", askerDepartmentsPath+"/proposal", list)
	if err != nil {
		return err
	}
	var out struct{ Count, Added, Removed int }
	if err := json.Unmarshal(b, &out); err != nil {
		return err
	}
	fmt.Printf("handed in %d departments (%d new, %d gone); nothing changes until the owner confirms the list in the knowledge-base settings\n",
		out.Count, out.Added, out.Removed)
	return nil
}

// parseAskerDepartments keeps a line it can't read, for check to refuse.
func parseAskerDepartments(text string) askerDepartmentList {
	var list askerDepartmentList
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		id, name, _ := strings.Cut(line, " ")
		list.Departments = append(list.Departments, askerDepartment{ID: id, Name: strings.TrimSpace(name)})
	}
	return list
}
