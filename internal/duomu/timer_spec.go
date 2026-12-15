package duomu

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// resolveTimerLocation resolves an explicit IANA timezone name or UTC offset
// into a time.Location and canonical persisted zone identifier. When neither
// is provided, it returns time.Local with an empty identifier.
func resolveTimerLocation(tz string, offsetMin *int) (*time.Location, string, error) {
	tz = strings.TrimSpace(tz)
	if tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc, tz, nil
		}
		if tz == "Z" || strings.EqualFold(tz, "UTC") {
			return time.UTC, "UTC", nil
		}
		if loc, canonical, ok := parseUTCOffset(tz); ok {
			return loc, canonical, nil
		}
		if offsetMin == nil {
			return nil, "", fmt.Errorf("invalid timezone %q", tz)
		}
	}
	if offsetMin != nil {
		if *offsetMin < -14*60 || *offsetMin > 14*60 {
			return nil, "", fmt.Errorf("invalid tz_offset %d", *offsetMin)
		}
		return fixedOffsetLocation(*offsetMin), formatUTCOffset(*offsetMin), nil
	}
	return time.Local, "", nil
}

func parseUTCOffset(s string) (*time.Location, string, bool) {
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return nil, "", false
	}
	h, err1 := strconv.Atoi(s[1:3])
	m, err2 := strconv.Atoi(s[4:6])
	if err1 != nil || err2 != nil || h < 0 || h > 14 || m < 0 || m > 59 || h*60+m > 14*60 {
		return nil, "", false
	}
	min := h*60 + m
	if s[0] == '-' {
		min = -min
	}
	return fixedOffsetLocation(min), formatUTCOffset(min), true
}

func formatUTCOffset(offsetMin int) string {
	sign := "+"
	abs := offsetMin
	if abs < 0 {
		sign = "-"
		abs = -abs
	}
	return fmt.Sprintf("%s%02d:%02d", sign, abs/60, abs%60)
}

func fixedOffsetLocation(offsetMin int) *time.Location {
	return time.FixedZone("UTC"+formatUTCOffset(offsetMin), offsetMin*60)
}

// location returns the timer's scheduling timezone, preferring its persisted
// Timezone (which survives SQLite JSON reload with full DST rules) and falling
// back to NextRun's location or fallback.
func (t *Timer) location(fallback *time.Location) *time.Location {
	if t.Timezone != "" {
		if loc, _, err := resolveTimerLocation(t.Timezone, nil); err == nil {
			return loc
		}
	}
	if !t.NextRun.IsZero() {
		return t.NextRun.Location()
	}
	if fallback != nil {
		return fallback
	}
	return time.Local
}

// parseSpec returns the first run time for a timer spec.
func parseSpec(spec string, now time.Time) (time.Time, error) {
	f := strings.Fields(strings.TrimSpace(spec))
	if len(f) < 2 {
		return time.Time{}, fmt.Errorf("spec must be 'in 30m', 'every 2h', 'daily 09:00', 'weekdays 09:00', 'weekly mon,thu 09:00' or 'at 2026-11-18 09:00'")
	}
	switch f[0] {
	case "in", "every":
		d, err := time.ParseDuration(f[1])
		if err != nil || d < time.Minute {
			return time.Time{}, fmt.Errorf("duration must be ≥1m, like 30m or 2h")
		}
		return now.Add(d), nil
	case "daily", "weekdays", "weekly":
		days, clocks, err := clockSpec(f)
		if err != nil {
			return time.Time{}, err
		}
		return nextCalendarRun(days, clocks, now), nil
	case "at":
		raw := strings.Join(f[1:], " ")
		for _, layout := range []string{time.RFC3339, "2006-01-02 15:04Z07:00", "2006-01-02 15:04 Z07:00"} {
			if t, err := time.Parse(layout, raw); err == nil {
				return t, nil
			}
		}
		wall, err := time.Parse("2006-01-02 15:04", raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("at needs 'YYYY-MM-DD HH:MM'")
		}
		loc := now.Location()
		t, err := time.ParseInLocation("2006-01-02 15:04", raw, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("at needs 'YYYY-MM-DD HH:MM'")
		}
		if !sameWallClockMinute(t, wall) {
			return time.Time{}, fmt.Errorf("at time %q does not exist in %s", raw, loc)
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("unknown spec %q", f[0])
}

func sameWallClockMinute(a, b time.Time) bool {
	return a.Year() == b.Year() && a.Month() == b.Month() && a.Day() == b.Day() &&
		a.Hour() == b.Hour() && a.Minute() == b.Minute()
}

var weekdayNames = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}

// clockSpec reads the days and sorted, deduplicated times of day of a
// daily / weekdays / weekly spec (single HH:MM or comma-separated HH:MM list).
func clockSpec(f []string) (map[time.Weekday]bool, []time.Time, error) {
	return clockSpecFields(f, true)
}

func clockSpecFields(f []string, strict bool) (map[time.Weekday]bool, []time.Time, error) {
	days := map[time.Weekday]bool{}
	clockAt := 1
	switch f[0] {
	case "daily":
		for d := time.Sunday; d <= time.Saturday; d++ {
			days[d] = true
		}
	case "weekdays":
		for d := time.Monday; d <= time.Friday; d++ {
			days[d] = true
		}
	case "weekly":
		if len(f) < 3 {
			return nil, nil, fmt.Errorf("weekly needs days and HH:MM, like 'weekly mon,thu 09:00'")
		}
		for _, n := range strings.Split(strings.ToLower(f[1]), ",") {
			d, ok := weekdayNames[strings.TrimSpace(n)]
			if !ok {
				return nil, nil, fmt.Errorf("unknown day %q (mon tue wed thu fri sat sun)", n)
			}
			days[d] = true
		}
		clockAt = 2
	}
	if len(f) < clockAt+1 || (strict && len(f) != clockAt+1) {
		return nil, nil, fmt.Errorf("%s needs HH:MM", f[0])
	}
	seen := map[int]bool{}
	var clocks []time.Time
	for _, raw := range strings.Split(f[clockAt], ",") {
		t, err := time.Parse("15:04", strings.TrimSpace(raw))
		if err != nil {
			return nil, nil, fmt.Errorf("%s needs HH:MM", f[0])
		}
		key := t.Hour()*60 + t.Minute()
		if !seen[key] {
			seen[key] = true
			clocks = append(clocks, t)
		}
	}
	if len(clocks) == 0 {
		return nil, nil, fmt.Errorf("%s needs HH:MM", f[0])
	}
	slices.SortFunc(clocks, func(a, b time.Time) int {
		return (a.Hour()*60 + a.Minute()) - (b.Hour()*60 + b.Minute())
	})
	return days, clocks, nil
}

// nextCalendarRun returns the earliest occurrence strictly after `after`
// matching one of `days` and one of the sorted `clocks`, in `after`'s location.
func nextCalendarRun(days map[time.Weekday]bool, clocks []time.Time, after time.Time) time.Time {
	loc := after.Location()
	for dayOff := 0; dayOff < 8; dayOff++ {
		day := time.Date(after.Year(), after.Month(), after.Day()+dayOff, 0, 0, 0, 0, loc)
		if !days[day.Weekday()] {
			continue
		}
		for _, c := range clocks {
			cand := time.Date(day.Year(), day.Month(), day.Day(), c.Hour(), c.Minute(), 0, 0, loc)
			if cand.After(after) {
				return cand
			}
		}
	}
	return time.Time{}
}

// advance moves a fired timer to its next run; one-shot timers are disabled.
func (t *Timer) advance(now time.Time) {
	f := strings.Fields(t.Spec)
	if len(f) == 0 {
		t.Enabled = false
		return
	}
	switch f[0] {
	case "every":
		d, _ := time.ParseDuration(f[1])
		next := t.NextRun
		for !next.After(now) {
			next = next.Add(d)
		}
		t.NextRun = next
	case "daily", "weekdays", "weekly":
		days, clocks, err := clockSpecFields(f, false)
		if err != nil {
			t.Enabled = false
			return
		}
		loc := t.location(now.Location())
		ref := now.In(loc)
		if nextInLoc := t.NextRun.In(loc); nextInLoc.After(ref) {
			ref = nextInLoc
		}
		t.NextRun = nextCalendarRun(days, clocks, ref)
	default:
		t.Enabled = false
	}
}
