package duomu

import (
	"encoding/json"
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
	wbNumberHead   = regexp.MustCompile(`^[-+]?\d[\d,]*(?:\.\d+)?(?:[eE][-+]?\d+)?`)
	wbTimestamp    = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[-+]\d\d:\d\d)`)
	wbReadingDay   = regexp.MustCompile(`(?:^|·)\s*(\d{4}-\d\d-\d\d)\s*$`) // as in web/time.js readingDay
	wbCountDetail  = regexp.MustCompile(`[（(]([^（）()]+)[）)]\s*$`)
	wbDetailFigure = regexp.MustCompile(`^(\D{1,20}?)\s*(\d[\d,]*)$`)
)

// wbNumber is the number a figure starts with: "1,204 kWh" is 1204.
func wbNumber(value string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.ReplaceAll(wbNumberHead.FindString(value), ",", ""), 64)
	return v, err == nil
}

func wbUnit(value string) string {
	return strings.TrimSpace(wbNumberHead.ReplaceAllString(value, ""))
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
	card := wbCard{State: wbCardEmpty, Source: view.UpdatedAt}
	for _, section := range view.Sections {
		for _, row := range section.Rows {
			card.State = wbCardReady
			if row.Kind != "metric" {
				continue
			}
			m := wbCardMetric{Label: clip(oneLine(row.Label), wbCardLabelMax), Value: oneLine(row.Value), Tone: row.Tone, Trend: row.Trend}
			if day := wbReadingDay.FindStringSubmatch(row.Detail); day != nil {
				m.Date = day[1]
			}
			if at, err := time.Parse(time.RFC3339Nano, wbTimestamp.FindString(row.Detail)); err == nil {
				m.At = at
			}
			if m.settle() {
				card.Metrics = append(card.Metrics, m)
			}
		}
	}
	card.Metrics = wbPickMetrics(card.Metrics)
	return card
}

// settle reports whether m belongs on a card: a number, or a day whose
// number is still to come, which it leaves without a value. A number too long
// for a card is rounded.
func (m *wbCardMetric) settle() bool {
	if m.Date != "" && wbNoValue(m.Value) {
		m.Value = ""
		return m.Label != ""
	}
	v, number := wbNumber(m.Value)
	if number && len([]rune(m.Value)) > wbCardValueMax {
		m.Value = strings.TrimSpace(strconv.FormatFloat(v, 'g', 6, 64) + " " + wbUnit(m.Value))
	}
	return m.Label != "" && number && len([]rune(m.Value)) <= wbCardValueMax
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
			unit := wbUnit(m.Value)
			v, ok := wbNumber(m.Value)
			if n == wbCardMetricMax || picked[i] || pass < 2 && units[unit] || pass%2 == 0 && ok && v == 0 {
				continue
			}
			picked[i], units[unit] = true, true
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
