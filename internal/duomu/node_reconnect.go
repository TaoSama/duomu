package duomu

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"time"
)

var errHubFenced = errors.New("hub answered 503 ha_fenced")

const (
	nodeStableSessionDuration = time.Minute
	nodeMaxSameHubRetries     = 1

	// After a previously connected session drops, retry quickly with jitter
	// during nodeFastReconnectWindow so short (2-31s) outages recover within
	// ~2-3s of connectivity returning while keeping nodes desynchronized.
	// Beyond this window, fall back to exponential backoff up to 32s.
	nodeFastReconnectWindow   = 45 * time.Second
	nodeFastRampAfter         = 15 * time.Second
	nodeFastFirstDelayMin     = 400 * time.Millisecond
	nodeFastFirstDelayMax     = 1400 * time.Millisecond
	nodeFastRetryDelayMin     = 1200 * time.Millisecond
	nodeFastRetryDelayMax     = 2000 * time.Millisecond
	nodeFastMidDelayMin       = 1600 * time.Millisecond
	nodeFastMidDelayMax       = 2600 * time.Millisecond
	nodeFastFencedDelayMin    = 400 * time.Millisecond
	nodeFastFencedDelayMax    = 800 * time.Millisecond
	nodeStandbyFencedCooldown = 8 * time.Second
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
	fastSince      time.Time
	fencedUntil    map[string]time.Time
	jitter         func(span time.Duration) time.Duration
}

func (s *nodeReconnectState) reset() {
	s.backoff = nodeReconnectBackoff{}
	s.sameHubRetries = 0
	s.fastSince = time.Time{}
	s.fencedUntil = nil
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

func (s *nodeReconnectState) randDuration(span time.Duration) time.Duration {
	if span <= 0 {
		return 0
	}
	if s.jitter != nil {
		d := s.jitter(span)
		if d < 0 {
			return 0
		}
		if d > span {
			return span
		}
		return d
	}
	return time.Duration(rand.Int64N(int64(span) + 1))
}

func (s *nodeReconnectState) jitterBetween(lo, hi time.Duration) time.Duration {
	if hi <= lo {
		return lo
	}
	return lo + s.randDuration(hi-lo)
}

func (s *nodeReconnectState) jitteredBackoff(err error, hubCount int) time.Duration {
	base := s.backoff.next(err, hubCount)
	if base <= time.Second {
		return base
	}
	// Apply [-20%, 0%] jitter so nodes remain desynchronized even at the 32s cap.
	span := base / 5
	return base - span + s.randDuration(span)
}

func (s *nodeReconnectState) isFencedAt(hub string, now time.Time) bool {
	if len(s.fencedUntil) == 0 {
		return false
	}
	until, ok := s.fencedUntil[hub]
	return ok && now.Before(until)
}

func (s *nodeReconnectState) allHubsFenced(hubs []string, now time.Time) bool {
	if len(hubs) == 0 {
		return true
	}
	for _, h := range hubs {
		if !s.isFencedAt(h, now) {
			return false
		}
	}
	return true
}

// onDisconnect updates hub selection and backoff after a session attempt ends
// and returns the delay before the next attempt.
//
// After a previously connected session drops, it enters a bounded fast-recovery
// window (nodeFastReconnectWindow) with short, jittered retry intervals so brief
// (2-31s) network outages reconnect within ~2-3s of connectivity returning while
// avoiding synchronized multi-node bursts. Within the fast window, a standby
// that answers 503 ha_fenced is placed on a short cooldown so retries focus on
// the active hub while still probing standby periodically for real failover.
// Once the fast window expires (or if all candidates are fenced, or on cold boot
// before any connection succeeded), it falls back to exponential backoff (up to
// 32s) with jitter while preserving 503 ha_fenced and failover semantics.
func (s *nodeReconnectState) onDisconnect(now time.Time, hubs []string, attemptedHub string, err error, connected bool, duration time.Duration) time.Duration {
	hubCount := len(hubs)
	idx := -1
	for i, h := range hubs {
		if h == attemptedHub {
			idx = i
			break
		}
	}

	isFenced := errors.Is(err, errHubFenced)

	if connected && duration > nodeStableSessionDuration {
		s.backoff = nodeReconnectBackoff{}
		s.sameHubRetries = 0
		s.fencedUntil = nil
		s.fastSince = now
		if idx >= 0 {
			s.hubIdx = idx
		} else {
			s.hubIdx = 0
		}
		return s.jitterBetween(nodeFastFirstDelayMin, nodeFastFirstDelayMax)
	}

	if idx >= 0 && connected && !isFenced && s.sameHubRetries < nodeMaxSameHubRetries {
		s.sameHubRetries++
		s.hubIdx = idx
		if s.fastSince.IsZero() {
			s.fastSince = now
		}
		if now.Sub(s.fastSince) < nodeFastReconnectWindow {
			return s.jitterBetween(nodeFastFirstDelayMin, nodeFastFirstDelayMax)
		}
		return s.jitteredBackoff(err, hubCount)
	}

	if isFenced && attemptedHub != "" {
		if s.fencedUntil == nil {
			s.fencedUntil = make(map[string]time.Time)
		}
		s.fencedUntil[attemptedHub] = now.Add(nodeStandbyFencedCooldown)
	} else if !isFenced && attemptedHub != "" && s.fencedUntil != nil {
		delete(s.fencedUntil, attemptedHub)
	}

	inFastWindow := !s.fastSince.IsZero() && now.Sub(s.fastSince) < nodeFastReconnectWindow
	allFenced := isFenced && s.allHubsFenced(hubs, now)
	if allFenced {
		// Entire cluster is fenced: exit fast window and back off exponentially.
		s.fastSince = time.Time{}
		s.fencedUntil = nil
		inFastWindow = false
	}

	if hubCount <= 1 {
		s.hubIdx = 0
	} else if inFastWindow {
		start := idx
		if start < 0 {
			start = s.hubIdx % hubCount
			if start < 0 {
				start = 0
			}
		}
		chosen := (start + 1) % hubCount
		for step := 1; step <= hubCount; step++ {
			cand := (start + step) % hubCount
			if !s.isFencedAt(hubs[cand], now) {
				chosen = cand
				break
			}
		}
		s.hubIdx = chosen
	} else {
		if idx >= 0 {
			s.hubIdx = (idx + 1) % hubCount
		} else {
			s.hubIdx = (s.hubIdx + 1) % hubCount
		}
	}

	if inFastWindow {
		if isFenced {
			return s.jitterBetween(nodeFastFencedDelayMin, nodeFastFencedDelayMax)
		}
		if now.Sub(s.fastSince) >= nodeFastRampAfter {
			return s.jitterBetween(nodeFastMidDelayMin, nodeFastMidDelayMax)
		}
		return s.jitterBetween(nodeFastRetryDelayMin, nodeFastRetryDelayMax)
	}

	if !s.fastSince.IsZero() {
		s.fastSince = time.Time{}
		s.fencedUntil = nil
		if s.backoff.delay < 4*time.Second && !isFenced {
			s.backoff.delay = 4 * time.Second
		}
	}
	return s.jitteredBackoff(err, hubCount)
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

// redactURLCredentials scrubs userinfo (user:pass@) from any URL-like substring
// in s, including malformed URLs rejected by url.Parse.
func redactURLCredentials(s string) string {
	var b strings.Builder
	i := 0
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			if b.Len() == 0 {
				return s
			}
			b.WriteString(s[i:])
			return b.String()
		}
		authStart := i + rel + 3
		quote := byte(0)
		schemeStart := i + rel
		for schemeStart > i {
			c := s[schemeStart-1]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.' {
				schemeStart--
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
			}
			break
		}
		end := authStart
		for end < len(s) {
			c := s[end]
			if c == '/' || c == '?' || c == '#' || c == '\n' || c == '\r' {
				break
			}
			if quote != 0 {
				if c == quote {
					break
				}
			} else if c == ' ' || c == '\t' || c == '"' || c == '\'' || c == ')' || c == ']' || c == ',' || c == ';' {
				break
			}
			end++
		}
		auth := s[authStart:end]
		if at := strings.LastIndexByte(auth, '@'); at >= 0 {
			b.WriteString(s[i:authStart])
			b.WriteString("<redacted>@")
			b.WriteString(auth[at+1:])
			i = end
		} else {
			b.WriteString(s[i:end])
			i = end
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func sanitizeNodeErrForLog(err error, token string) string {
	if err == nil {
		return ""
	}
	msg := redactURLCredentials(err.Error())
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
