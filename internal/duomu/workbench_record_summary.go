package duomu

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type wbRecordSummary struct {
	total   uint64
	counted bool
	latest  time.Time
	label   string
}

var (
	wbRecordTitleFields = []string{"title", "name", "label", "标题", "名称", "记录名"}
	wbRecordTimeFields  = []string{"updated_at", "updatedat", "last_modified", "modified_at", "modifiedat", "created_at", "createdat", "recorded_at", "timestamp", "time", "date", "更新时间", "修改时间", "最后修改时间", "创建时间", "记录时间", "时间", "日期"}
	wbRecordCountLine   = regexp.MustCompile(`^\s*[-*]\s+([^:：|]{1,64})[:：]\s*([0-9]+)\s*(?:条|个|行|records?|items?|rows?)\s*(?:[（(].*[）)])?\s*$`)
	wbRecordTableRule   = regexp.MustCompile(`^:?-{3,}:?$`)
)

func parseHomeFeedSummary(body []byte, isJSON bool) wbHomeSummary {
	var summary wbRecordSummary
	if isJSON {
		var root any
		if err := json.Unmarshal(body, &root); err != nil {
			return wbHomeSummary{}
		}
		summary.readJSON(root)
	} else {
		summary.readMarkdown(string(body))
	}
	if !summary.latest.IsZero() {
		date := summary.latest.Format("2006-01-02")
		if summary.label != "" {
			return wbHomeSummary{Text: wbHomeLine(summary.label + " · " + date)}
		}
		if summary.counted && summary.total > 0 {
			return wbHomeSummary{Text: fmt.Sprintf("共 %d 条 · 更新于 %s", summary.total, date)}
		}
		return wbHomeSummary{Text: "更新于 " + date}
	}
	switch {
	case summary.total > 0:
		return wbHomeSummary{Text: fmt.Sprintf("共 %d 条记录", summary.total)}
	case summary.counted:
		return wbHomeSummary{Text: "暂无记录", Empty: true}
	default:
		return wbHomeSummary{}
	}
}

func (s *wbRecordSummary) count(n uint64) {
	if n > ^uint64(0)-s.total {
		return
	}
	s.total += n
	s.counted = true
}

func (s *wbRecordSummary) record(fields map[string]string) {
	var label string
	for _, key := range wbRecordTitleFields {
		if label = wbHomeLine(fields[key]); label != "" {
			break
		}
	}
	for _, key := range wbRecordTimeFields {
		raw := strings.TrimSpace(fields[key])
		if raw == "" {
			continue
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02 15:04", time.DateOnly} {
			at, err := time.Parse(layout, raw)
			if err == nil {
				if at.After(s.latest) || at.Equal(s.latest) && label != "" && (s.label == "" || label < s.label) {
					s.latest, s.label = at, label
				}
				return
			}
		}
	}
}

func (s *wbRecordSummary) readJSON(root any) {
	totalBefore, countedBefore := s.total, s.counted
	var records []any
	switch v := root.(type) {
	case []any:
		records = v
	case map[string]any:
		for _, key := range []string{"records", "rows", "items"} {
			if list, ok := v[key].([]any); ok {
				records = list
				break
			}
		}
		if records == nil {
			if data, ok := v["data"]; ok {
				s.readJSON(data)
			}
			switch tables := v["tables"].(type) {
			case []any:
				for _, table := range tables {
					s.readJSON(table)
				}
			case map[string]any:
				for _, table := range tables {
					s.readJSON(table)
				}
			}
		}
		for _, key := range []string{"total", "total_count", "count"} {
			if n, ok := v[key].(float64); ok && n >= 0 && n < 1<<53 && n == float64(uint64(n)) {
				s.readRecords(records)
				s.total, s.counted = totalBefore, countedBefore
				s.count(uint64(n))
				if n > 0 && s.label == "" {
					s.record(wbRecordFields(v))
				}
				return
			}
		}
	}
	valid := s.readRecords(records)
	if valid > 0 || records != nil && len(records) == 0 {
		s.count(uint64(valid))
	}
}

func (s *wbRecordSummary) readRecords(records []any) int {
	count := 0
	for _, record := range records {
		if fields, ok := record.(map[string]any); ok && len(fields) != 0 {
			s.record(wbRecordFields(fields))
			count++
		}
	}
	return count
}

func wbRecordFields(fields map[string]any) map[string]string {
	text := make(map[string]string, len(fields))
	for key, value := range fields {
		if v, ok := value.(string); ok {
			text[wbRecordKey(key)] = v
		}
	}
	return text
}

func wbRecordKey(key string) string {
	return strings.ReplaceAll(strings.ToLower(strings.Trim(key, " `*")), " ", "_")
}

func (s *wbRecordSummary) readMarkdown(body string) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var reported wbRecordSummary
	inFence := ""
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			marker := line[:3]
			switch inFence {
			case "":
				inFence = marker
			case marker:
				inFence = ""
			}
			continue
		}
		if inFence != "" {
			continue
		}
		if match := wbRecordCountLine.FindStringSubmatch(line); match != nil {
			if n, err := strconv.ParseUint(match[2], 10, 64); err == nil {
				reported.count(n)
			}
		}
		if i+1 >= len(lines) {
			continue
		}
		headers, rules := wbRecordCells(line), wbRecordCells(lines[i+1])
		if len(headers) < 2 || len(headers) != len(rules) || slices.ContainsFunc(rules, func(rule string) bool {
			return !wbRecordTableRule.MatchString(rule)
		}) {
			continue
		}
		for j := range headers {
			headers[j] = wbRecordKey(headers[j])
		}
		if !slices.ContainsFunc(headers, func(key string) bool {
			return slices.Contains(wbRecordTimeFields, key) || slices.Contains(wbRecordTitleFields, key)
		}) {
			continue
		}
		i++
		s.count(0)
		for i+1 < len(lines) {
			values := wbRecordCells(lines[i+1])
			if len(values) != len(headers) {
				break
			}
			fields := make(map[string]string, len(headers))
			hasValue := false
			for j, key := range headers {
				fields[key] = values[j]
				hasValue = hasValue || strings.Trim(values[j], "-— ") != ""
			}
			if hasValue {
				s.record(fields)
				s.count(1)
			}
			i++
		}
	}
	if reported.counted && reported.total >= s.total {
		s.total, s.counted = reported.total, true
	}
}

func wbRecordCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.Contains(line, "|") {
		return nil
	}
	line = strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
	// Only unescaped pipes separate cells.
	var cells []string
	var cell strings.Builder
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			cell.WriteByte('|')
			i++
		case line[i] == '|':
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(line[i])
		}
	}
	return append(cells, strings.TrimSpace(cell.String()))
}
