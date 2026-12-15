package duomu

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const cliTextUsage = "Use <<'EOF' for text with backticks or $. Avoid wrapping it in double quotes. Use - to explicitly read stdin."

func cliTextFlags(fs *flag.FlagSet, command string) *bool {
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: collie %s [flags] [text | -]\n\ncollie %s <<'EOF'\nYour message\nEOF\n\n%s\n\n", command, command, cliTextUsage)
		fs.PrintDefaults()
	}
	return fs.Bool("force", false, "send positional text even if it contains a shell diagnostic")
}

func cliFlagHelpNil(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

// Require a word character so punctuation alone is not a command name.
const shellCommand = `[-./~@+:]*[\pL\pN_][-./~@+:\pL\pN_]*`
const shellMissing = `(?:command not found|[Nn]o such file or directory)`

// Match shell diagnostics embedded in text, including the local handler's output.
var shellDiagnostic = regexp.MustCompile(`未找到命令：[ \t]*` + shellCommand +
	`|\bbash: (?:line [0-9]+: )?` + shellCommand + `: ` + shellMissing + `\b` +
	`|\bzsh:(?:[0-9]+:)? (?:` + shellMissing + `: ` + shellCommand +
	`|` + shellCommand + `: ` + shellMissing + `\b)` +
	`|\b(?:sh|dash): (?:[0-9]+: )?` + shellCommand + `: not found\b`)

var errTextRequired = errors.New("text is required")

// textArg joins body words or reads stdin when given "-" or no body on a pipe.
func textArg(args []string, in io.Reader, tty, checkArg bool) (string, error) {
	t := strings.Join(args, " ")
	fromStdin := t == "-" || (t == "" && !tty && in != nil)
	if fromStdin {
		if in == nil {
			return "", fmt.Errorf("stdin is unavailable")
		}
		b, err := io.ReadAll(in)
		if err != nil {
			return "", err
		}
		t = string(b)
	}
	if strings.TrimSpace(t) == "" {
		return "", errTextRequired
	}
	if checkArg && !fromStdin && shellDiagnostic.MatchString(t) {
		return "", fmt.Errorf("text contains a shell diagnostic, possibly from command substitution before Collie started. Resend the original via <<'EOF' or use --force if the text is intentional")
	}
	return t, nil
}
