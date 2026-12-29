package duomu

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var errHubFenced = errors.New("hub answered 503 ha_fenced")

const (
	nodeStableSessionDuration = time.Minute
	nodeMaxSameHubRetries     = 1
)

type nodeReconnectBackoff struct {
	delay             time.Duration
	consecutiveFenced int
}

func (b *nodeReconnectBackoff) next(err error, candidates int) time.Duration {
	const maxDelay = 32 * time.Second
	// Skip a standby at a safe pace. Count a full round of fenced
	// candidates as one failure so an unavailable cluster backs off too.
	if errors.Is(err, errHubFenced) {
		b.consecutiveFenced++
		if b.consecutiveFenced < candidates {
			return time.Second
		}
	}
	b.consecutiveFenced = 0
	delay := max(time.Second, b.delay)
	b.delay = min(2*delay, maxDelay)
	return delay
}

type nodeReconnectState struct {
	hubIdx         int
	backoff        nodeReconnectBackoff
	sameHubRetries int
}

func (s *nodeReconnectState) reset() {
	s.backoff = nodeReconnectBackoff{}
	s.sameHubRetries = 0
}

func (s *nodeReconnectState) target(hubs []string, fallback string) string {
	if len(hubs) == 0 {
		return fallback
	}
	idx := s.hubIdx % len(hubs)
	if idx < 0 {
		idx = 0
	}
	return hubs[idx]
}

// onDisconnect updates hub selection and backoff after a session attempt ends
// and returns the delay before the next attempt.
//
// When a session that actually connected drops within nodeStableSessionDuration,
// it retries the same hub once before rotating to standby candidates so a brief
// network/keepalive blip does not unnecessarily hit a fenced standby. Same-hub
// retries are capped at nodeMaxSameHubRetries until a stable (>1m) session is
// achieved, and exponential backoff is preserved across short-lived attempts so
// hub restarts or flapping hubs are never hammered.
func (s *nodeReconnectState) onDisconnect(hubs []string, attemptedHub string, err error, connected bool, duration time.Duration) time.Duration {
	hubCount := len(hubs)
	idx := -1
	for i, h := range hubs {
		if h == attemptedHub {
			idx = i
			break
		}
	}
	if connected && duration > nodeStableSessionDuration {
		s.backoff = nodeReconnectBackoff{}
		s.sameHubRetries = 0
		if idx >= 0 {
			s.hubIdx = idx
		} else {
			s.hubIdx = 0
		}
		return s.backoff.next(err, hubCount)
	}
	if idx >= 0 && connected && !errors.Is(err, errHubFenced) && s.sameHubRetries < nodeMaxSameHubRetries {
		s.sameHubRetries++
		s.hubIdx = idx
		return s.backoff.next(err, hubCount)
	}
	if hubCount > 1 {
		if idx >= 0 {
			s.hubIdx = (idx + 1) % hubCount
		} else {
			s.hubIdx = (s.hubIdx + 1) % hubCount
		}
	} else {
		s.hubIdx = 0
	}
	return s.backoff.next(err, hubCount)
}

// sanitizeHubLogURL strips credentials, query parameters, and fragments from a
// hub URL before logging so tokens are never written to logs.
func sanitizeHubLogURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "(unknown)"
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "(invalid hub url)"
	}
	clean := url.URL{
		Scheme: strings.ToLower(u.Scheme),
		Host:   u.Host,
		Path:   strings.TrimRight(u.Path, "/"),
	}
	return clean.String()
}

func sanitizeNodeErrForLog(err error, token string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "<redacted>")
	}
	return msg
}

func formatNodePausedDisconnectLog(hubURL string, connected bool, err error, token string) string {
	verb := "连接失败"
	if connected {
		verb = "连接断开"
	}
	return fmt.Sprintf("hub %s %s：%s", sanitizeHubLogURL(hubURL), verb, sanitizeNodeErrForLog(err, token))
}

func formatNodeReconnectLog(hubURL, nextHubURL string, connected bool, err error, token string, delay time.Duration) string {
	verb := "连接失败"
	if connected {
		verb = "连接断开"
	}
	from := sanitizeHubLogURL(hubURL)
	next := sanitizeHubLogURL(nextHubURL)
	errText := sanitizeNodeErrForLog(err, token)
	if nextHubURL != "" && next != from {
		return fmt.Sprintf("hub %s %s：%s；%s 后尝试 %s", from, verb, errText, delay, next)
	}
	return fmt.Sprintf("hub %s %s：%s；%s 后重连", from, verb, errText, delay)
}
