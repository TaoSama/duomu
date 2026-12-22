package duomu

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	resetZoneAtom    = `(?:[(（](?:[A-Za-z]+(?:/[A-Za-z_]+)+|UTC|GMT)[)）]|\b(?:UTC|GMT)\b)`
	resetDurListAtom = `(?:(?:and|,|\s)*\d+\s*(?:days?|hours?|hrs?|minutes?|mins?|seconds?|secs?|[dhms]))`
)

var (
	resetUnixRe          = regexp.MustCompile(`\|(\d{10})\b`)
	resetInRe            = regexp.MustCompile(`(?i)(?:try again in\s+(.+)|[(（]\s*in\s+(\d[^)）]*)[)）])`)
	resetRelativeInRe    = regexp.MustCompile(`(?i)\bresets?\s+in\s+(` + resetDurListAtom + `+)`)
	resetDurRe           = regexp.MustCompile(`(?i)(\d+)\s*(days?|hours?|hrs?|minutes?|mins?|seconds?|secs?|[dhms])`)
	resetAtRe            = regexp.MustCompile(`(?i)(?:(?:resets?(?:[ \t]+(?:at|on))?|try[ \t]+again[ \t]+at|continuing[ \t]+automatically[ \t]+at)[ \t]+|可于[ \t]*)(.+)`)
	resetClauseSplitRe   = regexp.MustCompile(`(?i)^(?:(resets?(?:\s+(?:at|on))?|try again (?:at|in)|continuing automatically at)\s*[:：]?\s+|(可于)\s*[:：]?\s*)(.+)$`)
	resetTailPrefixRe    = regexp.MustCompile(`(?i)(resets?(?:\s+(?:at|on))?|try again (?:at|in)|continuing automatically at|可于)\s*[:：]?$`)
	resetPrefixOnlyRe    = regexp.MustCompile(`(?i)^(?:resets?(?:\s+(?:at|on))?|try again (?:at|in)|continuing automatically at|可于)\s*[:：]?$`)
	resetAtValueFullRe   = regexp.MustCompile(`(?i)^(?:(?:today|tomorrow|(?:(?:sun|mon|tue|wed|thu|fri|sat)[a-z]*\.?,?\s+)?(?:(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+\d{1,2}(?:st|nd|rd|th)?(?:,?\s+\d{4})?|\d{1,2}(?:st|nd|rd|th)?\s+(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?(?:,?\s+\d{4})?)|(?:sun|mon|tue|wed|thu|fri|sat)[a-z]*\.?)(?:,|\s+at|\s+on)?\s+)?(?:\d{1,2}(?::\d{2})?\s*(?:am|pm)\b|\d{1,2}:\d{2}\b)(?:\s*` + resetZoneAtom + `)?(?:\s*[(（]\s*in\s+` + resetDurListAtom + `+\s*[)）])?(?:\s*后重试)?[.。!?]?$`)
	resetZoneSuffixRe    = regexp.MustCompile(`(?i)^` + resetZoneAtom + `(?:\s*(?:后重试|[(（]\s*in\s+` + resetDurListAtom + `+\s*[)）]))?[.。!?]?$`)
	resetDurSuffixRe     = regexp.MustCompile(`(?i)^` + resetDurListAtom + `+[.。!?]?$`)
	resetParenInRe       = regexp.MustCompile(`(?i)^[(（]\s*in\s+` + resetDurListAtom + `+\s*[)）][.。!?]?$`)
	resetOpenParenTailRe = regexp.MustCompile(`(?i)[(（]\s*in(?:\s+` + resetDurListAtom + `*)?\s*$`)
	resetCloseParenRe    = regexp.MustCompile(`(?i)^` + resetDurListAtom + `+\s*[)）][.。!?]?$`)
	resetZoneRe          = regexp.MustCompile(`[(（]([A-Za-z]+(?:/[A-Za-z_]+)+|(?i:UTC|GMT))[)）]|\b((?i:UTC|GMT))\b`)
	resetClockRe         = regexp.MustCompile(`(?i)\b(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b|\b(\d{1,2}):(\d{2})\b`)
	resetMDRe            = regexp.MustCompile(`(?i)\b(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?\b(?:,?\s+(\d{4})\b)?`)
	resetDMRe            = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?(?:,?\s+(\d{4})\b)?`)
	resetDayRe           = regexp.MustCompile(`(?i)\b(sun|mon|tue|wed|thu|fri|sat)[a-z]*\b`)
	resetRelDayRe        = regexp.MustCompile(`(?i)\b(today|tomorrow)\b`)
)

var resetMonths = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func parseResetDuration(s string) time.Duration {
	var d time.Duration
	prevEnd := -1
	for _, idx := range resetDurRe.FindAllStringSubmatchIndex(s, -1) {
		start, end := idx[0], idx[1]
		if start > 0 && start != prevEnd && isASCIIAlpha(s[start-1]) {
			continue
		}
		if end < len(s) && isASCIIAlpha(s[end]) {
			continue
		}
		v, _ := strconv.Atoi(s[idx[2]:idx[3]])
		unit := map[byte]time.Duration{'d': 24 * time.Hour, 'h': time.Hour, 'm': time.Minute, 's': time.Second}[strings.ToLower(s[idx[4]:idx[5]])[0]]
		d += time.Duration(v) * unit
		prevEnd = end
	}
	return d
}

func resetRelativeDuration(line string) time.Duration {
	for _, m := range resetInRe.FindAllStringSubmatch(line, -1) {
		dur := m[1]
		if dur == "" {
			dur = m[2]
		}
		if d := parseResetDuration(dur); d > 0 {
			return d
		}
	}
	if m := resetRelativeInRe.FindStringSubmatch(line); m != nil {
		if d := parseResetDuration(m[1]); d > 0 {
			return d
		}
	}
	return 0
}

// resetTime reads when a usage limit resets from the line an agent stopped
// on: "resets 3:45pm (Asia/Shanghai)", "resets Mon 12:00am", "try again at
// Apr 13th, 2026 12:46 AM", "try again at 20 Aug 2026, 16:29", "try again in
// 2 hours 15 minutes", "可于 11:02 UTC (in 3h15m)", "…limit reached|1749470400".
// A time without a zone is the hub's local time.
func resetTime(line string, now time.Time) (time.Time, bool) {
	return resetTimeWindow(line, time.Time{}, now, now)
}

// resetTimeWindow resolves dateless clocks using the turn's feasible emission
// interval [minAt, maxAt], while keeping pure relative waits anchored to now.
func resetTimeWindow(line string, minAt, maxAt, now time.Time) (time.Time, bool) {
	if m := resetUnixRe.FindStringSubmatch(line); m != nil {
		sec, _ := strconv.ParseInt(m[1], 10, 64)
		return time.Unix(sec, 0), true
	}
	rel := resetRelativeDuration(line)
	if maxAt.IsZero() || maxAt.After(now) {
		maxAt = now
	}
	if t, ok := parseResetAt(line, minAt, maxAt, rel); ok {
		return t, true
	}
	if rel > 0 {
		return now.Add(rel), true
	}
	return time.Time{}, false
}

func loadResetZone(zone string) (*time.Location, error) {
	switch strings.ToUpper(strings.TrimSpace(zone)) {
	case "UTC":
		return time.UTC, nil
	case "GMT":
		return time.LoadLocation("GMT")
	default:
		return time.LoadLocation(zone)
	}
}

func parseResetAt(line string, minAt, maxAt time.Time, relDur time.Duration) (time.Time, bool) {
	m := resetAtRe.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}, false
	}
	rest, loc := m[1], maxAt.Location()
	if z := resetZoneRe.FindStringSubmatch(rest); z != nil {
		zone := z[1]
		if zone == "" {
			zone = z[2]
		}
		l, err := loadResetZone(zone)
		if err != nil {
			return time.Time{}, false
		}
		loc = l
		rest = strings.Replace(rest, z[0], " ", 1)
	}
	c := resetClockRe.FindStringSubmatchIndex(rest)
	if c == nil {
		return time.Time{}, false
	}
	group := func(i int) string {
		if c[2*i] < 0 {
			return ""
		}
		return rest[c[2*i]:c[2*i+1]]
	}
	hh, mm, ampm := group(1), group(2), strings.ToLower(group(3))
	if hh == "" {
		hh, mm = group(4), group(5)
	}
	hour, _ := strconv.Atoi(hh)
	minute, _ := strconv.Atoi(mm)
	if ampm != "" {
		if hour < 1 || hour > 12 {
			return time.Time{}, false
		}
		hour %= 12
		if ampm == "pm" {
			hour += 12
		}
	}
	if hour > 23 || minute > 59 {
		return time.Time{}, false
	}
	date := rest[:c[0]] + " " + rest[c[1]:] // the clock taken out
	local := maxAt.In(loc)
	year, month, day := local.Date()
	explicit, hasYear := false, false
	if d := resetMDRe.FindStringSubmatch(date); d != nil {
		month, day, explicit = time.Month(slices.Index(resetMonths, strings.ToLower(d[1][:3]))+1), atoi(d[2]), true
		year, hasYear = cmpYear(d[3], year)
	} else if d := resetDMRe.FindStringSubmatch(date); d != nil {
		month, day, explicit = time.Month(slices.Index(resetMonths, strings.ToLower(d[2][:3]))+1), atoi(d[1]), true
		year, hasYear = cmpYear(d[3], year)
	}
	t := time.Date(year, month, day, hour, minute, 0, 0, loc)
	switch {
	case explicit:
		if !hasYear && t.Before(maxAt.Add(-24*time.Hour)) {
			t = t.AddDate(1, 0, 0) // "Jan 2" read on Dec 31
		}
		return t, true
	case resetRelDayRe.MatchString(date):
		if strings.EqualFold(resetRelDayRe.FindStringSubmatch(date)[1], "tomorrow") {
			t = t.AddDate(0, 0, 1)
		}
		return t, true
	case resetDayRe.MatchString(date): // "Mon 12:00am": straddling pair (prev <= maxAt < next)
		d := resetDayRe.FindStringSubmatch(date)
		t = t.AddDate(0, 0, int(weekdayNames[strings.ToLower(d[1][:3])]-t.Weekday()+7)%7)
		prev, next := t, t.AddDate(0, 0, 7)
		if t.After(maxAt) {
			prev, next = t.AddDate(0, 0, -7), t
		}
		return resolveBoundedReset(prev, next, minAt, maxAt, relDur, minAt.IsZero() && t.After(maxAt)), true
	}
	prev, next := t, t.AddDate(0, 0, 1)
	if t.After(maxAt) {
		prev, next = t.AddDate(0, 0, -1), t
	}
	return resolveBoundedReset(prev, next, minAt, maxAt, relDur, minAt.IsZero() && t.After(maxAt)), true
}

func resolveBoundedReset(prev, next, minAt, maxAt time.Time, relDur time.Duration, skipNextUpper bool) time.Time {
	const resetClockSlack = 2 * time.Minute
	if relDur > 0 {
		prevOK := minAt.IsZero() || !prev.Add(-relDur).Before(minAt.Add(-resetClockSlack))
		nextLowerOK := minAt.IsZero() || !next.Add(-relDur).Before(minAt.Add(-resetClockSlack))
		nextUpperOK := skipNextUpper || !next.Add(-relDur).After(maxAt.Add(resetPastGrace))
		nextOK := nextLowerOK && nextUpperOK
		switch {
		case prevOK && !nextOK:
			return prev
		case !prevOK && nextOK:
			return next
		case !prevOK && !nextOK:
			return prev // incompatible window/metadata: bounded 1m recheck
		case maxAt.Sub(prev) <= next.Sub(maxAt):
			return prev
		default:
			return next
		}
	}
	if !minAt.IsZero() && prev.Before(minAt.Add(-time.Minute)) {
		return next
	}
	if maxAt.Sub(prev) <= resetPastGrace {
		return prev
	}
	return next
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// cmpYear is the year written, or this year when none is.
func cmpYear(s string, this int) (int, bool) {
	if s == "" {
		return this, false
	}
	return atoi(s), true
}
