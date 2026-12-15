package duomu

import (
	"regexp"
	"strings"
)

// Startup diagnostics deliberately return only a category. Terminal text can
// contain launch flags, credentials and local paths; none of it is included in
// the diagnostic event.
var (
	startupPromptCommand     = regexp.MustCompile(`^(?:[❯›>$%#](?:\s|$)|[\w.-]+@[\w.-]+:[^$%#\n]*[$%#]\s+\S)`)
	startupBareEcho          = regexp.MustCompile(`(?i)^(?:echo|printf)\s`)
	startupConversationLogin = regexp.MustCompile(`(?i)(?:please run /login|not logged in|log ?in again|invalid api key|unauthori[sz]ed|authentication|\b40[13]\b|token (?:has )?expired)`)
	startupWordApostrophe    = regexp.MustCompile(`(\p{L})'(\p{L})`)
)

// startupEchoMask marks shell command lines, including quoted arguments that
// continue onto later lines. Quoted text such as a fake login error in an
// append-prompt flag is input, not a diagnostic printed by the CLI.
func startupEchoMask(raw string) []bool {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	skip := make([]bool, len(lines))
	var command strings.Builder
	collecting := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !collecting && !startupPromptCommand.MatchString(trimmed) && !startupBareEcho.MatchString(trimmed) {
			continue
		}
		if command.Len() > 0 {
			command.WriteByte('\n')
		}
		command.WriteString(trimmed)
		skip[i] = true
		// Prose apostrophes in TUI input do not open a multiline shell quote.
		// Parse a neutralized copy only to decide whether collection continues.
		parseInput := startupWordApostrophe.ReplaceAllString(command.String(), "${1}${2}")
		_, err := shellSplit(parseInput)
		if err == nil && !startupCommandContinues(trimmed) {
			command.Reset()
			collecting = false
		} else {
			collecting = true
		}
	}
	return skip
}

func startupCommandContinues(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasSuffix(line, `\`) || strings.HasSuffix(line, "&&") ||
		strings.HasSuffix(line, "||") || strings.HasSuffix(line, "|")
}

// startupIssue recognizes only actionable startup barriers. Normal banners,
// non-blocking hook warnings and command echoes intentionally produce nothing.
func startupIssue(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	echo := startupEchoMask(raw)
	issue := ""
	for i := len(lines) - 1; i >= 0; i-- {
		if echo[i] {
			continue
		}
		line := strings.Trim(strings.TrimSpace(lines[i]), "│┃⎿ ")
		lower := strings.ToLower(line)
		switch {
		case loginLaunchLine.MatchString(line), isLoginHeading(lower),
			startConversationError.MatchString(line) && startupConversationLogin.MatchString(line):
			return "login"
		case isTrustHeading(lower):
			if issue == "" {
				issue = "trust"
			}
		case configLaunchLine.MatchString(line), missingLaunchLine.MatchString(line), startConversationError.MatchString(line):
			if issue == "" {
				issue = "error"
			}
		}
	}
	return issue
}
