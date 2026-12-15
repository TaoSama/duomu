package duomu

import (
	"regexp"
	"strings"
)

// Keep these tied to the CLI diagnostic. A task may discuss the same error.
var sendErrorHeading = regexp.MustCompile(`(?i)^⚠\s+Send Message Error$`)
var startConversationError = regexp.MustCompile(`(?i)^(?:Failed to start a conversation(?::.*)?|backend returned an empty conversation id)$`)

// sendError counts warning blocks and returns the one at the end of the
// current turn. A newer prompt or assistant message supersedes old output.
func sendError(screen string) (count int, message string, rejected bool, frame string) {
	const tailLines = 12
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		// A warning may be painted before the input box returns.
		if sendErrorHeading.MatchString(strings.TrimRight(lines[i], " \t")) {
			break
		}
		if isPromptLine(lines[i]) {
			lines = lines[:i]
			break
		}
	}
	left, detailEnd := 0, 0
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || emptyBoxRe.MatchString(line) {
			continue
		}
		left--
		switch {
		case sendErrorHeading.MatchString(strings.TrimRight(raw, " \t")):
			count++
			message, rejected, left = strings.TrimSpace(strings.TrimPrefix(line, "⚠")), false, tailLines
		case strings.HasPrefix(line, "⎿") && message != "" && left == tailLines-1:
			detail := strings.TrimSpace(strings.TrimPrefix(line, "⎿"))
			message += ": " + detail
			rejected = startConversationError.MatchString(detail)
			detailEnd = i + 1
		case isPromptLine(raw), strings.HasPrefix(line, workerResumeMark), strings.HasPrefix(line, routerRetryMark),
			strings.HasPrefix(line, "⏺"), strings.HasPrefix(line, "●"), strings.HasPrefix(line, "•"):
			message, rejected = "", false
		}
	}
	if left <= 0 {
		return count, "", false, ""
	}
	if rejected {
		frame = strings.Join(lines[:detailEnd], "\n")
	}
	return count, message, rejected, frame
}
