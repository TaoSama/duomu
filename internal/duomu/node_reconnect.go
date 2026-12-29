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
	nodeStandbyFencedCooldown = 2 * time.Second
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
// hub URL before logging. Any unparseable or ambiguous URL (for example a
// malformed URL whose password contains '/', '?', '#', or percent-encoded '@')
// is replaced with a fixed placeholder and never printed verbatim.
func sanitizeHubLogURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "(unknown)"
	}
	schemeEnd := strings.Index(s, "://")
	if schemeEnd <= 0 {
		return "(invalid hub url)"
	}
	rest := s[schemeEnd+3:]
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "(invalid hub url)"
	}
	// Reject any URL where '@' or percent-encoded userinfo (e.g. '%40' or '%3A')
	// spilled into host/path/query/fragment instead of being stripped as u.User.
	if strings.Contains(u.Host, "@") ||
		(!strings.HasPrefix(u.Host, "[") && strings.Contains(u.Hostname(), ":")) ||
		(u.User == nil && (strings.Contains(rest, "@") || strings.Contains(rest, "%40"))) ||
		(u.User != nil && (strings.Contains(u.Path, "@") || strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@"))) {
		return "(invalid hub url)"
	}
	clean := url.URL{
		Scheme: strings.ToLower(u.Scheme),
		Host:   u.Host,
		Path:   strings.TrimRight(u.Path, "/"),
	}
	return clean.String()
}

func isKnownLogURLScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "https", "ws", "wss", "socks5", "socks5h":
		return true
	default:
		return false
	}
}

func isLogURLDelimiter(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', ')', ']', '}', '>', ',', ';':
		return true
	default:
		return false
	}
}

// nextURLBoundary returns the index where the next distinct URL begins at or
// after from (or len(s) if none), ignoring "://" embedded inside a password.
func nextURLBoundary(s string, from int) int {
	pos := from
	for pos < len(s) {
		rel := strings.Index(s[pos:], "://")
		if rel < 0 {
			return len(s)
		}
		sep := pos + rel
		schemeStart := sep
		for schemeStart > from {
			c := s[schemeStart-1]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.' {
				schemeStart--
				continue
			}
			break
		}
		if schemeStart < sep && schemeStart > from && isKnownLogURLScheme(s[schemeStart:sep]) {
			prev := s[schemeStart-1]
			if isLogURLDelimiter(prev) || prev == '(' || prev == '[' || prev == '{' || prev == '<' || prev == '=' {
				return schemeStart
			}
		}
		pos = sep + 3
	}
	return len(s)
}

// lastAuthoritySep returns the byte offset just past the last '@' or "%40"
// inside s, or -1 if neither appears.
func lastAuthoritySep(s string) int {
	best := -1
	if idx := strings.LastIndexByte(s, '@'); idx >= 0 {
		best = idx + 1
	}
	for i := len(s) - 3; i >= 0; i-- {
		if s[i] == '%' && s[i+1] == '4' && s[i+2] == '0' {
			if i+3 > best {
				best = i + 3
			}
			break
		}
	}
	return best
}

// sanitizeURLsInText replaces every URL-like token in s using sanitizeHubLogURL
// so neither valid URLs with credentials/queries nor unparseable URLs (including
// passwords containing '/', '?', '#', spaces, commas, quotes, URL-encoding, or
// newlines) are ever printed verbatim.
func sanitizeURLsInText(s string) string {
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
		sep := i + rel
		schemeStart := sep
		for schemeStart > i {
			c := s[schemeStart-1]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.' {
				schemeStart--
				continue
			}
			break
		}
		quote := byte(0)
		if schemeStart > i && (s[schemeStart-1] == '"' || s[schemeStart-1] == '\'' || s[schemeStart-1] == '`') {
			quote = s[schemeStart-1]
		}
		fullLimit := nextURLBoundary(s, sep+3)
		lineLimit := fullLimit
		if nl := strings.IndexAny(s[sep+3:fullLimit], "\r\n"); nl >= 0 {
			lineLimit = sep + 3 + nl
		}
		scanUnquoted := func(pos, lim int) int {
			for pos < lim && !isLogURLDelimiter(s[pos]) {
				pos++
			}
			return pos
		}
		scanQuoted := func(pos, lim int) (int, bool) {
			for pos < lim {
				c := s[pos]
				if c == '\\' && pos+1 < lim && (s[pos+1] == quote || s[pos+1] == '\\') {
					pos += 2
					continue
				}
				if c == quote {
					return pos, true
				}
				pos++
			}
			return pos, false
		}

		var end int
		var closedQuote bool
		if quote != 0 {
			end, closedQuote = scanQuoted(sep+3, fullLimit)
			if !closedQuote {
				end = scanUnquoted(sep+3, lineLimit)
			}
		} else {
			end = scanUnquoted(sep+3, lineLimit)
		}

		// Check if a password containing delimiters (spaces, commas, quotes,
		// newlines, or "%40") split the token before the real authority separator.
		searchLimit := lineLimit
		if end > searchLimit {
			searchLimit = fullLimit
		} else if end < fullLimit {
			prefix := s[schemeStart:end]
			brokenPrefix := sanitizeHubLogURL(prefix) == "(invalid hub url)" || !strings.Contains(s[sep+3:end], "/")
			nextLineStartsWithAuthority := false
			if s[end] == '\r' || s[end] == '\n' {
				p := end
				for p < fullLimit && (s[p] == '\r' || s[p] == '\n') {
					p++
				}
				tokEnd := scanUnquoted(p, fullLimit)
				if lastAuthoritySep(s[p:tokEnd]) >= 0 {
					nextLineStartsWithAuthority = true
				}
			}
			if brokenPrefix || nextLineStartsWithAuthority {
				searchLimit = fullLimit
			}
		}

		if sepRel := lastAuthoritySep(s[end:searchLimit]); sepRel >= 0 {
			afterSep := end + sepRel
			if quote != 0 {
				nextEnd, hasClose := scanQuoted(afterSep, fullLimit)
				extend := hasClose || !closedQuote ||
					sanitizeHubLogURL(s[schemeStart:end]) == "(invalid hub url)" ||
					(end+1 < searchLimit && !isLogURLDelimiter(s[end+1]) && s[end+1] != ':') ||
					(strings.Contains(s[sep+3:end], ":") && !strings.Contains(s[sep+3:end], "/"))
				if extend {
					if hasClose {
						end = nextEnd
					} else {
						end = scanUnquoted(afterSep, fullLimit)
					}
				}
			} else {
				end = scanUnquoted(afterSep, fullLimit)
			}
		}

		rawURL := s[schemeStart:end]
		clean := sanitizeHubLogURL(rawURL)
		b.WriteString(s[i:schemeStart])
		b.WriteString(clean)
		i = end
		// When a stringified *url.Error had an unparseable URL (e.g. password
		// containing '/', '?', or '#'), Go's parse error suffix can still quote
		// password fragments such as `invalid port ":SeKr" after host`.
		if clean == "(invalid hub url)" {
			afterURL := end
			hasClosingQuote := quote != 0 && afterURL < len(s) && s[afterURL] == quote
			if hasClosingQuote {
				afterURL++
			}
			if strings.HasPrefix(s[afterURL:], ": ") {
				detail := s[afterURL+2:]
				prefixBeforeURL := s[:schemeStart]
				isParsePrefix := strings.HasSuffix(prefixBeforeURL, "parse ") ||
					strings.HasSuffix(prefixBeforeURL, "parse \"") ||
					strings.HasSuffix(prefixBeforeURL, "parse '") ||
					strings.HasSuffix(prefixBeforeURL, "parse `")
				isURLParseDetail := strings.HasPrefix(detail, "invalid port ") ||
					strings.HasPrefix(detail, "invalid URL escape ") ||
					strings.HasPrefix(detail, "invalid character ") ||
					strings.HasPrefix(detail, "parse ")
				if isParsePrefix || isURLParseDetail {
					if hasClosingQuote {
						b.WriteByte(quote)
					}
					tailEnd := afterURL + 2
					for tailEnd < fullLimit && s[tailEnd] != '\r' && s[tailEnd] != '\n' {
						tailEnd++
					}
					b.WriteString(": invalid url")
					i = tailEnd
				}
			}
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
	var ue *url.Error
	if errors.As(err, &ue) {
		cleanURL := sanitizeHubLogURL(ue.URL)
		if cleanURL == "(invalid hub url)" || cleanURL == "(unknown)" {
			// Unparseable URLs can embed password fragments in ue.Err
			// (e.g. `invalid port ":pass" after host` when password contains '/' or '?').
			return fmt.Sprintf("%s %s: invalid url", ue.Op, cleanURL)
		}
		inner := ""
		if ue.Err != nil {
			inner = sanitizeURLsInText(ue.Err.Error())
		}
		if token != "" {
			inner = strings.ReplaceAll(inner, token, "<redacted>")
		}
		return fmt.Sprintf("%s %q: %s", ue.Op, cleanURL, inner)
	}
	msg := sanitizeURLsInText(err.Error())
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
