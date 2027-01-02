package duomu

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	wbCardMetricMax = 6
	wbCardLabelMax  = 120 // bytes
	wbCardValueMax  = 24
)

var (
	wbTimestamp      = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[-+]\d\d:\d\d)`)
	wbReadingDay     = regexp.MustCompile(`(?:^|·)\s*(\d{4}-\d\d-\d\d)\s*$`) // as in web/time.js readingDay
	wbSeriesSuffix   = regexp.MustCompile(`\s*\d+$`)                         // as in web/workbench-reading.js seriesName
	wbElectricLabel  = regexp.MustCompile(`(?i)用电|耗电|电量|电表|\belectricity\b|\bdaily\s+power\b`)
	wbElectricDated  = regexp.MustCompile(`(?i)用电|耗电|电量|电表|\belectricity\b|\bdaily\s+power\b|\bpower\b`)
	wbElectricUnit   = regexp.MustCompile(`(?i)(?:^|\s|\d)(?:[kmg]?wh|度)(?:\s|$)`)
	wbCountDetail    = regexp.MustCompile(`[（(]([^（）()]+)[）)]\s*$`)
	wbDetailFigure   = regexp.MustCompile(`^(\D{1,20}?)\s*(\d[\d,]*)$`)
)

func wbFormatOffset(seconds int) string {
	sign := "+"
	if seconds < 0 {
		sign = "-"
		seconds = -seconds
	}
	return fmt.Sprintf("%s%02d:%02d", sign, seconds/3600, (seconds%3600)/60)
}

func wbTimeZoneOf(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	if loc := t.Location(); loc != nil {
		if name := loc.String(); name != "" && name != "Local" && name != "UTC" {
			return name
		}
	}
	_, off := t.Zone()
	return wbFormatOffset(off)
}

// wbViewTimeZone extracts the data source's time zone or UTC offset from an
// extension view so relative electricity days follow the source's calendar
// rather than the browser's.
func wbViewTimeZone(view extproto.WorkbenchView) string {
	if tz := strings.TrimSpace(view.TimeZone); tz != "" {
		return tz
	}
	if !view.UpdatedAt.IsZero() {
		return wbTimeZoneOf(view.UpdatedAt)
	}
	for _, section := range view.Sections {
		for _, row := range section.Rows {
			if raw := wbTimestamp.FindString(row.Detail); raw != "" {
				if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
					return wbTimeZoneOf(at)
				}
			}
		}
	}
	return ""
}

func wbIsElectricityMetric(m wbCardMetric) bool {
	if wbElectricUnit.MatchString(m.Value) {
		return true
	}
	if m.Date != "" {
		return wbElectricDated.MatchString(m.Label)
	}
	return wbElectricLabel.MatchString(m.Label)
}

func wbElectricitySeries(metrics []wbCardMetric) map[string]bool {
	out := map[string]bool{}
	for _, m := range metrics {
		if m.Date != "" && wbIsElectricityMetric(m) {
			out[wbSeriesName(m.Label)] = true
		}
	}
	return out
}

func wbIsElectricityIn(m wbCardMetric, series map[string]bool) bool {
	if wbIsElectricityMetric(m) {
		return true
	}
	return m.Date != "" && series[wbSeriesName(m.Label)]
}

func wbHasElectricityMetrics(metrics []wbCardMetric) bool {
	return len(wbElectricitySeries(metrics)) > 0 || func() bool {
		for _, m := range metrics {
			if wbIsElectricityMetric(m) {
				return true
			}
		}
		return false
	}()
}

func wbViewHasElectricity(view extproto.WorkbenchView) bool {
	for _, section := range view.Sections {
		for _, row := range section.Rows {
			if m, ok := wbViewRowMetric(row); ok && wbIsElectricityMetric(m) {
				return true
			}
		}
	}
	return false
}

// wbViewRowMetric parses one metric row of an extension view into the same
// structured figure used by overview cards and Today summaries.
func wbViewRowMetric(row extproto.WorkbenchRow) (wbCardMetric, bool) {
	if row.Kind != "metric" {
		return wbCardMetric{}, false
	}
	m := wbCardMetric{Label: clip(oneLine(row.Label), wbCardLabelMax), Value: oneLine(row.Value), Tone: row.Tone, Trend: row.Trend}
	if day := wbReadingDay.FindStringSubmatch(row.Detail); day != nil {
		if parsed, err := time.Parse(time.DateOnly, day[1]); err == nil {
			m.Date = parsed.Format(time.DateOnly)
		}
	}
	if at, err := time.Parse(time.RFC3339Nano, wbTimestamp.FindString(row.Detail)); err == nil {
		m.At = at
	}
	if !m.settle() {
		return wbCardMetric{}, false
	}
	return m, true
}

// wbSeriesName strips the trailing index from a dated series label ("每日用电 1" -> "每日用电").
func wbSeriesName(label string) string {
	if trimmed := strings.TrimSpace(wbSeriesSuffix.ReplaceAllString(label, "")); trimmed != "" {
		return trimmed
	}
	return label
}

// wbHomeSummaryMetrics picks the summary figures for Today from a view's settled
// metrics: for an undated metric, the first one; for a dated series, the newest
// arrived day and, if a newer day is still pending, that pending day first so
// Today never silently hides a missing yesterday.
func wbHomeSummaryMetrics(metrics []wbCardMetric) []wbCardMetric {
	if len(metrics) == 0 {
		return nil
	}
	first := metrics[0]
	first.Trend = nil
	if first.Date == "" {
		return []wbCardMetric{first}
	}
	series := wbSeriesName(first.Label)
	var newestArrived, newestPending *wbCardMetric
	for _, m := range metrics {
		if m.Date == "" || wbSeriesName(m.Label) != series {
			continue
		}
		m.Trend = nil
		if m.Value == "" {
			if newestPending == nil || m.Date > newestPending.Date {
				c := m
				newestPending = &c
			}
		} else if newestArrived == nil || m.Date > newestArrived.Date {
			c := m
			newestArrived = &c
		}
	}
	switch {
	case newestPending != nil && (newestArrived == nil || newestPending.Date > newestArrived.Date):
		if newestArrived != nil {
			return []wbCardMetric{*newestPending, *newestArrived}
		}
		return []wbCardMetric{*newestPending}
	case newestArrived != nil:
		return []wbCardMetric{*newestArrived}
	default:
		return []wbCardMetric{first}
	}
}

// wbMetricsSummaryText formats a fallback one-line summary for summary metrics.
// The browser formats dated metrics into relative days (昨天 / 前天 / 三天前)
// in the reader's time zone and language from the structured Metrics field.
func wbMetricsSummaryText(metrics []wbCardMetric) string {
	if len(metrics) == 0 {
		return ""
	}
	if len(metrics) == 1 {
		return wbMetricSummaryText(metrics[0])
	}
	var parts []string
	for _, m := range metrics {
		val := m.Value
		if val == "" {
			val = "暂无数据"
		}
		if m.Date != "" {
			parts = append(parts, m.Date+" "+val)
		} else {
			parts = append(parts, val)
		}
	}
	return wbHomeLine(wbSeriesName(metrics[0].Label) + "（" + strings.Join(parts, " · ") + "）")
}

// wbMetricSummaryText formats a fallback one-line summary for a single metric.
func wbMetricSummaryText(m wbCardMetric) string {
	val := m.Value
	if val == "" {
		val = "暂无数据"
	}
	if m.Date != "" {
		return wbHomeLine(wbSeriesName(m.Label) + "（" + m.Date + "）" + val)
	}
	sep := " "
	if len(m.Label) > 0 && len(val) > 0 {
		last := m.Label[len(m.Label)-1]
		first := val[0]
		if last >= '0' && last <= '9' && (first >= '0' && first <= '9' || first == '+' || first == '-') {
			sep = " · "
		}
	}
	return wbHomeLine(m.Label + sep + val)
}

// wbViewCard takes the figures of an extension's view. Its words (the state
// of a switch, a summary) stay on its own page: the card shows none of them,
// so none are kept.
func wbViewCard(view extproto.WorkbenchView) wbCard {
	if wbViewDisconnected(view.Status) {
		if strings.Contains(view.Status, "授权") {
			return wbCard{State: wbCardSignIn}
		}
		return wbCard{State: wbCardFailed}
	}
	card := wbCard{State: wbCardEmpty, Source: view.UpdatedAt, TimeZone: wbViewTimeZone(view)}
	for _, section := range view.Sections {
		for _, row := range section.Rows {
			card.State = wbCardReady
			if m, ok := wbViewRowMetric(row); ok {
				card.Metrics = append(card.Metrics, m)
			}
		}
	}
	card.Metrics = wbPickMetrics(card.Metrics)
	return card
}

// settle reports whether m belongs on a card: a number and a unit the card
// knows, nothing else beside them, or a day whose number is still to come,
// which it leaves without a value. A number too long for a card is rounded.
func (m *wbCardMetric) settle() bool {
	if m.Date != "" && wbNoValue(m.Value) {
		m.Value = ""
		return m.Label != ""
	}
	figure, ok := parseWBFigure(m.Value)
	if ok && figure.of == "" && len([]rune(m.Value)) > wbCardValueMax {
		m.Value = strings.TrimSpace(strconv.FormatFloat(figure.number, 'g', 6, 64) + " " + figure.unit)
	}
	return m.Label != "" && ok && len([]rune(m.Value)) <= wbCardValueMax
}

// wbPickMetrics chooses what fits on a card, in the source's order: one
// figure of each unit first, so three meters do not crowd out the
// thermometer, and of the same unit one that is not zero.
func wbPickMetrics(all []wbCardMetric) []wbCardMetric {
	if len(all) <= wbCardMetricMax {
		return all
	}
	picked, units, n := make([]bool, len(all)), map[string]bool{}, 0
	for pass := range 4 { // new unit and not zero, new unit, not zero, the rest
		for i, m := range all {
			figure, ok := parseWBFigure(m.Value)
			if n == wbCardMetricMax || picked[i] || pass < 2 && units[figure.unit] || pass%2 == 0 && ok && figure.number == 0 {
				continue
			}
			picked[i], units[figure.unit] = true, true
			n++
		}
	}
	out := make([]wbCardMetric, 0, n)
	for i, m := range all {
		if picked[i] {
			out = append(out, m)
		}
	}
	return out
}

// wbFeedCard finds the figures in a feed. JSON can name them itself:
//
//	{"metrics": [{"label": "Requests", "value": 1204, "unit": "/min", "trend": [1, 2]}]}
//
// Otherwise it counts what a feed lists, as the home page does.
func wbFeedCard(body []byte, isJSON bool) wbCard {
	var summary wbRecordSummary
	var metrics []wbCardMetric
	if isJSON {
		var root any
		if err := json.Unmarshal(body, &root); err != nil {
			return wbCard{State: wbCardFailed}
		}
		if metrics = wbJSONMetrics(root); len(metrics) > 0 {
			return wbCard{State: wbCardReady, Metrics: wbPickMetrics(metrics)}
		}
		summary.readJSON(root)
	} else {
		metrics = wbCountMetrics(string(body))
		summary.readMarkdown(string(body))
	}
	if len(metrics) == 0 && summary.counted {
		metrics = []wbCardMetric{{Key: "records", Label: "记录", Value: strconv.FormatUint(summary.total, 10)}}
	}
	card := wbCard{State: wbCardReady, Metrics: wbPickMetrics(metrics)}
	for i := range card.Metrics {
		card.Metrics[i].At = summary.latest
	}
	if summary.total == 0 && summary.latest.IsZero() {
		card.State = wbCardEmpty
	}
	return card
}

func wbJSONMetrics(root any) []wbCardMetric {
	object, _ := root.(map[string]any)
	list, _ := object["metrics"].([]any)
	var out []wbCardMetric
	for _, item := range list {
		fields, _ := item.(map[string]any)
		text := func(key string) string { s, _ := fields[key].(string); return oneLine(s) }
		m := wbCardMetric{Label: clip(text("label"), wbCardLabelMax), Value: text("value")}
		if n, ok := fields["value"].(float64); ok {
			m.Value = strconv.FormatFloat(n, 'f', -1, 64)
		}
		if unit := text("unit"); unit != "" && !wbNoValue(m.Value) {
			m.Value += " " + unit
		}
		switch tone := text("tone"); tone {
		case "ok", "warn", "bad":
			m.Tone = tone
		}
		if at, err := time.Parse(time.RFC3339Nano, text("at")); err == nil {
			m.At = at
		}
		if day, err := time.Parse(time.DateOnly, text("date")); err == nil {
			m.Date = day.Format(time.DateOnly)
		}
		if !m.settle() {
			continue
		}
		points, _ := fields["trend"].([]any)
		for _, p := range points[max(0, len(points)-extproto.WorkbenchMaxTrend):] {
			if v, ok := p.(float64); ok {
				m.Trend = append(m.Trend, v)
			}
		}
		out = append(out, m)
	}
	return out
}

// wbCountMetrics reads count lines: "- Trips: 3 items" is one figure, and
// "- Places: 9 items (visited 7, wished 2)" is the two in the brackets.
func wbCountMetrics(body string) []wbCardMetric {
	var out []wbCardMetric
	fence := ""
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			if fence == "" {
				fence = line[:3]
			} else if fence == line[:3] {
				fence = ""
			}
			continue
		}
		match := wbRecordCountLine.FindStringSubmatch(line)
		if fence != "" || match == nil {
			continue
		}
		if detail := wbDetailMetrics(line); len(detail) > 0 {
			out = append(out, detail...)
			continue
		}
		if label := wbCountLabel(match[1]); label != "" {
			out = append(out, wbCardMetric{Label: label, Value: match[2]})
		}
	}
	return out
}

func wbDetailMetrics(line string) []wbCardMetric {
	match := wbCountDetail.FindStringSubmatch(line)
	if match == nil {
		return nil
	}
	var out []wbCardMetric
	for _, part := range strings.FieldsFunc(match[1], func(r rune) bool { return strings.ContainsRune("，、；;", r) || r == ',' }) {
		figure := wbDetailFigure.FindStringSubmatch(strings.TrimSpace(part))
		if figure == nil {
			return nil // a remark, not a breakdown
		}
		out = append(out, wbCardMetric{Label: strings.TrimSpace(figure[1]), Value: figure[2]})
	}
	return out
}

// wbCountLabel drops the field name written after a Chinese label.
func wbCountLabel(label string) string {
	label = strings.Trim(oneLine(label), "`* ")
	if head, tail, ok := strings.Cut(label, " "); ok && strings.ContainsFunc(head, func(r rune) bool { return unicode.Is(unicode.Han, r) }) &&
		!strings.ContainsFunc(tail, func(r rune) bool { return r > unicode.MaxASCII }) {
		return head
	}
	return label
}
