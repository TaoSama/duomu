package duomu

import (
	"strings"
	"testing"
)

// SwitchRetryHint is the exact Chinese hint every surfaced router failure
// notice carries. web/router-recovery.js (SWITCH_RETRY_MARKER) keys the
// inline recovery button off the same substring; if a notice branch ever drops
// it, the button silently disappears in the UI, so every formatRouterErrorNotice
// path is locked here instead of trusting prose review.
const SwitchRetryHint = "换 Agent 重试"

func TestRouterErrorNoticesCarrySwitchHint(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		display string
		kind    agentStop
		class   routerErrorClass
		private bool
	}{
		{"payload", "API Error: 413 Payload Too Large", "413 Payload Too Large", stopPayload, routerErrPermanent, false},
		{"redacted private", "upstream failed", "Agent API error", stopBlip, routerErrServerTransient, true},
		{"region", "user location is not supported for the api use", "region unsupported", stopBlip, routerErrRegion, false},
		{"permanent not installed", "executable file not found in $PATH", "executable file not found", stopBlip, routerErrPermanent, false},
		{"permanent model", "invalid model: opus-9", "invalid model", stopBlip, routerErrPermanent, false},
		{"permanent context", "context length exceeded: 210k > 200k", "context length exceeded", stopBlip, routerErrPermanent, false},
		{"permanent auth handoff", "authentication failed: token expired", "token expired", stopHandOff, routerErrPermanent, false},
		{"permanent generic", "API Error: 400 bad request", "bad request", stopBlip, routerErrPermanent, false},
		{"quick transient", "step_status_cancelled by user", "cancelled", stopBlip, routerErrQuickTransient, false},
		{"quota", "API Error: 429 rate limit reached", "rate limit reached", stopQuota, routerErrServerTransient, false},
		{"network", "dial tcp: i/o timeout; connection reset by peer", "connection reset", stopBlip, routerErrServerTransient, false},
		{"generic transient", "service unavailable mid-response", "service unavailable", stopBlip, routerErrServerTransient, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// retries=0 exercises the region zero-retry branch and the generic
			// path's forced minimum; a second pass covers retries>0.
			for _, retries := range []int{0, 3} {
				notice := formatRouterErrorNotice(tc.raw, tc.display, tc.kind, tc.class, retries, tc.private)
				if !strings.Contains(notice, SwitchRetryHint) {
					t.Fatalf("retries=%d notice %q missing switch hint %q", retries, notice, SwitchRetryHint)
				}
			}
		})
	}

	// The payload constant used by turn.problem() must carry the hint too.
	if !strings.Contains(routerPayloadStopNotice, SwitchRetryHint) {
		t.Fatalf("routerPayloadStopNotice %q missing switch hint", routerPayloadStopNotice)
	}
}
