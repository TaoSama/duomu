package duomu

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	wbHomeFeedTimeout = 2500 * time.Millisecond
	wbHomeFeedWorkers = 3
)

type wbHomeSummary struct {
	Text     string         `json:"text"`
	Empty    bool           `json:"empty,omitempty"`
	State    string         `json:"state,omitempty"`
	Metrics  []wbCardMetric `json:"metrics,omitempty"`
	TimeZone string         `json:"time_zone,omitempty"`
}

func (s *Server) wbHomeSummaries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	modules := s.sup.wb.config().Modules
	var summaries map[string]wbHomeSummary
	if r.URL.Query().Get("source") == "extension" {
		summaries = s.wbHomeExtensionSummaries(r.Context(), modules)
	} else {
		summaries = s.sup.wb.homeFeedSummaries(r.Context(), modules)
	}
	writeJSON(w, http.StatusOK, map[string]any{"summaries": summaries})
}

func (s *Server) wbHomeExtensionSummaries(ctx context.Context, modules []WBModule) map[string]wbHomeSummary {
	if s.ext == nil {
		return map[string]wbHomeSummary{}
	}
	// The authenticated home route serves live summaries with Cache-Control: no-store,
	// including those for sensitive views.
	targets, webKeys := wbWebViews(s.ext.wbAvailable(), modules)
	for _, m := range modules {
		if m.Kind == wbKindExtension && !webKeys[m.Extension] {
			targets[m.ID] = m.Extension
		}
	}
	return collectWBHomeSummaries(ctx, modules, func(ctx context.Context, m WBModule) wbHomeSummary {
		key := targets[m.ID]
		if key == "" {
			return wbHomeSummary{}
		}
		target := s.ext.wbTarget(key)
		if target.State != "ready" || !target.supports(wbCapRender) {
			return wbHomeSummary{}
		}
		var view extproto.WorkbenchView
		err := target.call(ctx, extproto.MWorkbenchRender, target.request(), &view, extproto.WorkbenchMaxView)
		if err != nil || view.Version != extproto.WorkbenchVersion ||
			validateWBView(&view, target.supports(wbCapAction) && !target.NoWrites) != nil {
			return wbHomeSummary{Text: "暂时无法读取视图状态", Empty: true}
		}
		summary := wbHomeViewSummary(view)
		if len(summary.Metrics) > 0 && summary.TimeZone == "" {
			summary.TimeZone = wbTimeZoneOf(time.Now())
		}
		return summary
	})
}

// wbWebViews pairs web modules with extension views: a web module can stand
// in for the single render view of an extension with the same display name.
// Use a pinned native module for other views. It returns module ID → view
// key, and the keys taken.
func wbWebViews(views []wbExtensionView, modules []WBModule) (map[string]string, map[string]bool) {
	byName := make(map[string][]wbExtensionView)
	for _, view := range views {
		if slices.Contains(view.Capabilities, wbCapRender) {
			name := strings.ToLower(view.Extension)
			byName[name] = append(byName[name], view)
		}
	}
	targets := make(map[string]string)
	taken := make(map[string]bool)
	for _, m := range modules {
		matches := byName[strings.ToLower(m.Title)]
		if m.Kind == wbKindWeb && len(matches) == 1 && !taken[matches[0].Key] {
			targets[m.ID] = matches[0].Key
			taken[matches[0].Key] = true
		}
	}
	return targets, taken
}

func wbHomeViewSummary(view extproto.WorkbenchView) wbHomeSummary {
	if summary := wbHomeLine(view.Summary); summary != "" {
		return wbHomeSummary{Text: summary}
	}
	status := wbHomeLine(view.Status)
	if wbViewDisconnected(status) {
		return wbHomeSummary{Text: status, Empty: true}
	}
	var settled []wbCardMetric
	var state, plainMetric string
	firstMetricElectric := false
	seenMetric := false
	for _, section := range view.Sections {
		for _, row := range section.Rows {
			if row.Kind == "metric" {
				m, settledOK := wbViewRowMetric(row)
				if settledOK {
					settled = append(settled, m)
				}
				label, value := wbHomeLine(row.Label), wbHomeLine(row.Value)
				if !seenMetric && (settledOK || (label != "" && !wbNoValue(value))) {
					seenMetric = true
					firstMetricElectric = settledOK && wbIsElectricityMetric(m)
				}
				if label != "" && !wbNoValue(value) && plainMetric == "" {
					plainMetric = label + " " + value
				}
				continue
			}
			label, value := wbHomeLine(row.Label), wbHomeLine(row.Value)
			if label == "" || wbNoValue(value) {
				continue
			}
			if row.Kind == "text" && (state == "" || value == "开启" && !strings.HasSuffix(state, " 开启")) {
				state = label + " " + value
			}
		}
	}
	elecSeries := wbElectricitySeries(settled)
	var electric []wbCardMetric
	for _, m := range settled {
		if wbIsElectricityIn(m, elecSeries) {
			electric = append(electric, m)
		}
	}
	if len(electric) > 0 && (firstMetricElectric || (len(settled) > 0 && wbIsElectricityIn(settled[0], elecSeries))) {
		if picked := wbHomeSummaryMetrics(electric); len(picked) > 0 {
			metricText := wbMetricsSummaryText(picked)
			text := metricText
			if state != "" {
				text = wbHomeLine(state + " · " + metricText)
			}
			allMissing := true
			for _, m := range picked {
				if m.Value != "" {
					allMissing = false
					break
				}
			}
			return wbHomeSummary{Text: text, Empty: state == "" && allMissing, State: state, Metrics: picked, TimeZone: wbViewTimeZone(view)}
		}
	}
	if state != "" && plainMetric != "" {
		return wbHomeSummary{Text: wbHomeLine(state + " · " + plainMetric)}
	}
	if text := state + plainMetric; text != "" {
		return wbHomeSummary{Text: wbHomeLine(text)}
	}
	if status == "" {
		status = "原生视图已就绪"
	}
	return wbHomeSummary{Text: status, Empty: true}
}

// wbViewDisconnected: does a view's status line say its source is out of reach?
func wbViewDisconnected(status string) bool {
	status = strings.ToLower(status)
	return slices.ContainsFunc([]string{"连接中断", "未连接", "正在连接", "未授权", "需要授权", "授权过期", "授权失败", "需要在「接入」授权", "offline", "disconnected"},
		func(mark string) bool { return strings.Contains(status, mark) })
}

func wbNoValue(value string) bool {
	switch strings.ToLower(value) {
	case "", "暂无数据", "不可用", "unknown", "unavailable", "—", "-":
		return true
	}
	return false
}

func wbHomeLine(text string) string {
	return clip(oneLine(text), 120)
}

func (wb *workbench) homeFeedSummaries(ctx context.Context, modules []WBModule) map[string]wbHomeSummary {
	var feeds []WBModule
	for _, m := range modules {
		if m.Kind == wbKindWeb && m.Feed != "" && (m.Share == wbShareRead || m.Share == wbShareKeep) {
			feeds = append(feeds, m)
		}
	}
	return collectWBHomeSummaries(ctx, feeds, func(ctx context.Context, m WBModule) wbHomeSummary {
		token, err := wb.token(m)
		if err != nil {
			return wbHomeSummary{}
		}
		body, isJSON, err := fetchFeedBody(ctx, wb.client, m.Feed, token)
		if err != nil {
			return wbHomeSummary{}
		}
		return parseHomeFeedSummary(body, isJSON)
	})
}

func collectWBHomeSummaries(ctx context.Context, modules []WBModule, read func(context.Context, WBModule) wbHomeSummary) map[string]wbHomeSummary {
	ctx, cancel := context.WithTimeout(ctx, wbHomeFeedTimeout)
	defer cancel()
	summaries := map[string]wbHomeSummary{}
	var mu sync.Mutex
	var workers sync.WaitGroup
	pending := make(chan WBModule, len(modules))
	for _, module := range modules {
		pending <- module
	}
	close(pending)
	for range min(wbHomeFeedWorkers, len(modules)) {
		workers.Go(func() {
			for module := range pending {
				if ctx.Err() != nil {
					return
				}
				if summary := read(ctx, module); summary.Text != "" {
					mu.Lock()
					summaries[module.ID] = summary
					mu.Unlock()
				}
			}
		})
	}
	workers.Wait()
	return summaries
}
