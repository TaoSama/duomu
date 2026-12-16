package duomu

import (
	"regexp"
	"strings"
)

var (
	systemRetryWorkerRe   = regexp.MustCompile(`(?i)^\[collie\] 继续 \([^()\s]+\)：你上一轮被模型 API 的错误打断了（不是任务本身的问题），接着做没做完的事。$`)
	systemRetryRouterRe   = regexp.MustCompile(`(?i)^\[collie\] your last turn stopped on an API error\. carry on with what you were doing; the events you had are still yours to handle\.?$`)
	systemRetryWatchdogRe = regexp.MustCompile(`(?i)^\[collie\] your last turn stopped: nothing on your screen changed for \d+ min, so (?:duomu|collie) interrupted it\. carry on with what you were doing; the events you had are still yours to handle\.(?: a command that hangs is a job for a worker: hand it over\.?)?$`)
)

// isSystemRetryPrompt recognizes only complete Hub-generated resume messages.
// A human quoting or adding instructions to one remains an ordinary user turn.
func isSystemRetryPrompt(s string) bool {
	norm := oneLine(s)
	if len(norm) < len("[collie]") || !strings.EqualFold(norm[:len("[collie]")], "[collie]") {
		return false
	}
	return systemRetryWorkerRe.MatchString(norm) ||
		systemRetryRouterRe.MatchString(norm) || systemRetryWatchdogRe.MatchString(norm)
}
