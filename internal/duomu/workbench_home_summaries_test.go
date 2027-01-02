package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/TaoSama/duomu/web"
)

const emptyFeedFixture = "| 标题 | 日期 |\n| --- | --- |\n"

func TestParseHomeFeedSummary(t *testing.T) {
	for _, c := range []struct {
		name, body string
		json       bool
		want       wbHomeSummary
	}{
		{"empty markdown table", emptyFeedFixture, false, wbHomeSummary{Text: "暂无记录", Empty: true}},
		{"multiple tables", emptyFeedFixture + "| 第一条 | 2026-11-01 |\n\n" +
			"| Name | Updated At | Detail |\n| :--- | ---: | --- |\n| 最近记录 | 2026-11-03 | 内部备注 |\n| 无效记录 | - | 隐藏 |", false,
			wbHomeSummary{Text: "最近记录 · 2026-11-03"}},
		{"nonzero counts", "- A: 0 items\n- B: 6 rows", false, wbHomeSummary{Text: "共 6 条记录"}},
		{"zero counts", "- A: 0 条\n- B: 0 个", false, wbHomeSummary{Text: "暂无记录", Empty: true}},
		{"no structured records", "无结构化字段的文字\n- 内部备注", false, wbHomeSummary{}},
		{"fenced table ignored", "```md\n" + emptyFeedFixture + "```", false, wbHomeSummary{}},
		{"json latest", `{"tables":{"a":{"records":[]},"b":{"rows":[{"Name":"库存调整","updated_at":"2026-11-04T03:00:00+08:00"},{"name":"更早的记录","date":"2026-11-03"}]}}}`, true,
			wbHomeSummary{Text: "库存调整 · 2026-11-04"}},
		{"paged empty with a total", `{"records":[],"total":9,"updated_at":"2026-11-04"}`, true,
			wbHomeSummary{Text: "共 9 条 · 更新于 2026-11-04"}},
		{"empty page with update timestamp", `{"records":[],"total":0,"updated_at":"2026-11-04"}`, true, wbHomeSummary{Text: "暂无记录", Empty: true}},
		{"empty json", `{"records":[]}`, true, wbHomeSummary{Text: "暂无记录", Empty: true}},
		{"malformed json", `{"records":`, true, wbHomeSummary{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := parseHomeFeedSummary([]byte(c.body), c.json); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestWorkbenchHomeViewSummary(t *testing.T) {
	sections := []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{
		{Kind: "text", Label: "台灯", Value: "关闭"},
		{Kind: "text", Label: "阅读灯", Value: "开启"},
		{Kind: "text", Label: "场景", Action: &extproto.WorkbenchButton{Label: "应用"}},
		{Kind: "metric", Label: "湿度", Value: "暂无数据"},
		{Kind: "metric", Label: "温度", Value: "22 °C", Detail: "附加信息"},
	}}}
	for _, c := range []struct {
		view extproto.WorkbenchView
		want wbHomeSummary
	}{
		{extproto.WorkbenchView{Summary: "  设备运行正常 \n  "}, wbHomeSummary{Text: "设备运行正常"}},
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: sections}, wbHomeSummary{Text: "阅读灯 开启 · 温度 22 °C"}},
		{extproto.WorkbenchView{Status: "已授权 · 已连接", Sections: sections}, wbHomeSummary{Text: "阅读灯 开启 · 温度 22 °C"}},
		{extproto.WorkbenchView{Status: "需要授权", Sections: sections}, wbHomeSummary{Text: "需要授权", Empty: true}},
		{extproto.WorkbenchView{Status: "授权过期", Sections: sections}, wbHomeSummary{Text: "授权过期", Empty: true}},
		{extproto.WorkbenchView{Status: "连接中断", Sections: sections}, wbHomeSummary{Text: "连接中断", Empty: true}},
		{extproto.WorkbenchView{Sections: []extproto.WorkbenchSection{{Rows: sections[0].Rows[2:4]}}}, wbHomeSummary{Text: "原生视图已就绪", Empty: true}},
		// Non-electricity metrics stay verbatim as on main (no rounding, no dropping non-numeric text, no regex false positives).
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "温度", Value: "22.0 °C"}}}}}, wbHomeSummary{Text: "温度 22.0 °C"}},
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "电压", Value: "0.00367 V"}}}}}, wbHomeSummary{Text: "电压 0.00367 V"}},
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "库存", Value: "123456 件"}}}}}, wbHomeSummary{Text: "库存 123456 件"}},
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "天气", Value: "多云"}}}}}, wbHomeSummary{Text: "天气 多云"}},
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "电池电量", Value: "68%"}}}}}, wbHomeSummary{Text: "电池电量 68%"}},
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "角度", Value: "12.50 度"}}}}}, wbHomeSummary{Text: "角度 12.50 度"}},
		// Mixed view: when weather comes before daily electricity, main's first-metric rule wins and weather is never dropped.
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", TimeZone: "Asia/Singapore", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{
			{Kind: "metric", Label: "天气", Value: "多云"},
			{Kind: "metric", ID: "sensor.home_electricity_daily_1", Reading: extproto.WorkbenchReadingDailyElectricity, Label: "每日用电 1", Value: "9.42 kWh", Detail: "数据日期 · 2027-01-01"},
		}}}}, wbHomeSummary{Text: "天气 多云"}},
		// Non-daily sub-meter without daily_electricity identity stays verbatim on main's path.
		{extproto.WorkbenchView{Status: "已连接 · 实时更新", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{
			{Kind: "metric", ID: "sensor.submeter_total", Label: "分表总计", Value: "128.50 千瓦时"},
		}}}}, wbHomeSummary{Text: "分表总计 128.50 千瓦时"}},
	} {
		got := wbHomeViewSummary(c.view)
		if !reflect.DeepEqual(got, c.want) {
			t.Fatalf("got %+v (%+v), want %+v (%+v)", got, got.Metrics, c.want, c.want.Metrics)
		}
	}
}

func TestWorkbenchElectricityFullDayReplay(t *testing.T) {
	// Replay a fake Home Assistant electricity extension across a full day.
	// UpdatedAt is deliberately in UTC (simulating an extension process in UTC)
	// while view.TimeZone carries Home Assistant's own config time_zone ("Asia/Singapore").
	viewOf := func(rows ...extproto.WorkbenchRow) extproto.WorkbenchView {
		return extproto.WorkbenchView{
			Version:   1,
			Status:    "已连接 · 实时更新",
			UpdatedAt: time.Date(2027, 1, 2, 18, 12, 0, 0, time.UTC),
			TimeZone:  "Asia/Singapore",
			Sections:  []extproto.WorkbenchSection{{Title: "能耗与传感器", Rows: rows}},
		}
	}
	dayRow := func(idx int, label, value, day string) extproto.WorkbenchRow {
		detail := ""
		if day != "" {
			detail = "数据日期 · " + day
		}
		return extproto.WorkbenchRow{
			Kind:    "metric",
			ID:      fmt.Sprintf("sensor.home_electricity_daily_%d", idx),
			Reading: extproto.WorkbenchReadingDailyElectricity,
			Label:   label,
			Value:   value,
			Detail:  detail,
		}
	}

	steps := []struct {
		name        string
		view        extproto.WorkbenchView
		wantText    string
		wantEmpty   bool
		wantTZ      string
		wantMetrics []wbCardMetric
	}{
		{
			name: "07:30 morning placeholder keeps daily_1 pending visible alongside newest arrived day",
			view: viewOf(
				dayRow(1, "每日用电 1", "暂无数据", "2027-01-01"),
				dayRow(2, "每日用电 2", "8.32 kWh", "2026-12-31"),
				dayRow(3, "每日用电 3", "11.50 kWh", "2026-12-30"),
			),
			wantText: "每日用电 1 暂无数据 · 每日用电 2 · 8.32 kWh",
			wantTZ:   "Asia/Singapore",
			wantMetrics: []wbCardMetric{
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "", Date: "2027-01-01"},
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 2", Value: "8.32 kWh", Date: "2026-12-31"},
			},
		},
		{
			name: "all pending days stay empty on newest pending day",
			view: viewOf(
				dayRow(1, "每日用电 1", "暂无数据", "2027-01-01"),
				dayRow(2, "每日用电 2", "暂无数据", "2026-12-31"),
			),
			wantText: "每日用电 1 暂无数据", wantEmpty: true, wantTZ: "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "", Date: "2027-01-01"}},
		},
		{
			name: "reversed sensor order still picks newest pending and newest arrived day",
			view: viewOf(
				dayRow(3, "每日用电 3", "11.50 kWh", "2026-12-30"),
				dayRow(2, "每日用电 2", "8.32 kWh", "2026-12-31"),
				dayRow(1, "每日用电 1", "暂无数据", "2027-01-01"),
			),
			wantText: "每日用电 1 暂无数据 · 每日用电 2 · 8.32 kWh",
			wantTZ:   "Asia/Singapore",
			wantMetrics: []wbCardMetric{
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "", Date: "2027-01-01"},
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 2", Value: "8.32 kWh", Date: "2026-12-31"},
			},
		},
		{
			name: "19:45 evening real reading arrives for 2027-01-01",
			view: viewOf(
				dayRow(1, "每日用电 1", "9.42 kWh", "2027-01-01"),
				dayRow(2, "每日用电 2", "8.32 kWh", "2026-12-31"),
				dayRow(3, "每日用电 3", "11.50 kWh", "2026-12-30"),
			),
			wantText:    "每日用电 1 · 9.42 kWh",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "9.42 kWh", Date: "2027-01-01"}},
		},
		{
			name: "daily electricity identified by entity ID alone without Reading field",
			view: viewOf(
				extproto.WorkbenchRow{Kind: "metric", ID: "sensor.home_electricity_daily_1", Label: "每日用电 1", Value: "9.42 kWh", Detail: "数据日期 · 2027-01-01"},
			),
			wantText:    "每日用电 1 · 9.42 kWh",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "9.42 kWh", Date: "2027-01-01"}},
		},
		{
			name: "daily sub-meter in 千瓦时 with daily_electricity identity uses electricity path",
			view: viewOf(
				extproto.WorkbenchRow{Kind: "metric", ID: "sensor.submeter_daily_1", Reading: extproto.WorkbenchReadingDailyElectricity, Label: "分表 1", Value: "3.14 千瓦时", Detail: "数据日期 · 2027-01-01"},
				extproto.WorkbenchRow{Kind: "metric", ID: "sensor.submeter_daily_2", Reading: extproto.WorkbenchReadingDailyElectricity, Label: "分表 2", Value: "2.50 千瓦时", Detail: "数据日期 · 2026-12-31"},
			),
			wantText:    "分表 1 · 3.14 千瓦时",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "分表 1", Value: "3.14 千瓦时", Date: "2027-01-01"}},
		},
		{
			name: "missing source time_zone never falls back to UpdatedAt offset or process zone",
			view: extproto.WorkbenchView{
				Version:   1,
				Status:    "已连接 · 实时更新",
				UpdatedAt: time.Date(2027, 1, 2, 23, 30, 0, 0, time.UTC),
				Sections: []extproto.WorkbenchSection{{Title: "能耗与传感器", Rows: []extproto.WorkbenchRow{
					dayRow(1, "每日用电 1", "暂无数据", "2027-01-02"),
					dayRow(2, "每日用电 2", "9.42 kWh", "2027-01-01"),
				}}},
			},
			wantText: "每日用电 1 暂无数据 · 每日用电 2 · 9.42 kWh",
			wantTZ:   "",
			wantMetrics: []wbCardMetric{
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "", Label: "每日用电 1", Value: "", Date: "2027-01-02"},
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "", Label: "每日用电 2", Value: "9.42 kWh", Date: "2027-01-01"},
			},
		},
		{
			name: "confirmed real zero stays 0 kWh with its day",
			view: viewOf(
				dayRow(1, "每日用电 1", "0 kWh", "2027-01-01"),
				dayRow(2, "每日用电 2", "8.32 kWh", "2026-12-31"),
			),
			wantText:    "每日用电 1 · 0 kWh",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "0 kWh", Date: "2027-01-01"}},
		},
		{
			name: "unavailable with known date keeps pending day visible alongside arrived day",
			view: viewOf(
				dayRow(1, "每日用电 1", "unavailable", "2027-01-02"),
				dayRow(2, "每日用电 2", "9.42 kWh", "2027-01-01"),
			),
			wantText: "每日用电 1 暂无数据 · 每日用电 2 · 9.42 kWh",
			wantTZ:   "Asia/Singapore",
			wantMetrics: []wbCardMetric{
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "", Date: "2027-01-02"},
				{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 2", Value: "9.42 kWh", Date: "2027-01-01"},
			},
		},
		{
			name: "unavailable without date skips to next dated sensor",
			view: viewOf(
				dayRow(1, "每日用电 1", "unavailable", ""),
				dayRow(2, "每日用电 2", "9.42 kWh", "2027-01-01"),
			),
			wantText:    "每日用电 2 · 9.42 kWh",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 2", Value: "9.42 kWh", Date: "2027-01-01"}},
		},
		{
			name: "undated sensor ending in digit separates number and never guesses day",
			view: viewOf(extproto.WorkbenchRow{
				Kind: "metric", ID: "sensor.home_electricity_daily_1", Reading: extproto.WorkbenchReadingDailyElectricity,
				Label: "每日用电 1", Value: "9.42 kWh", Detail: "数据时间 · 2027-01-02T19:45:00+08:00",
			}),
			wantText:    "每日用电 1 · 9.42 kWh",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "9.42 kWh"}},
		},
		{
			name:        "invalid calendar date is rejected instead of accepted as date",
			view:        viewOf(dayRow(1, "每日用电 1", "9.42 kWh", "2026-02-31")),
			wantText:    "每日用电 1 · 9.42 kWh",
			wantTZ:      "Asia/Singapore",
			wantMetrics: []wbCardMetric{{Reading: extproto.WorkbenchReadingDailyElectricity, TimeZone: "Asia/Singapore", Label: "每日用电 1", Value: "9.42 kWh"}},
		},
	}

	for _, tc := range steps {
		t.Run(tc.name, func(t *testing.T) {
			card := wbViewCard(tc.view)
			got := wbHomeViewSummary(tc.view)
			if got.Text != tc.wantText || got.Empty != tc.wantEmpty {
				t.Fatalf("summary = %+v, want text=%q empty=%v", got, tc.wantText, tc.wantEmpty)
			}
			if got.TimeZone != tc.wantTZ {
				t.Fatalf("summary.TimeZone = %q, want %q", got.TimeZone, tc.wantTZ)
			}
			if card.TimeZone != tc.wantTZ {
				t.Fatalf("card.TimeZone = %q, want %q", card.TimeZone, tc.wantTZ)
			}
			if len(got.Metrics) != len(tc.wantMetrics) {
				t.Fatalf("summary.Metrics = %+v, want %+v", got.Metrics, tc.wantMetrics)
			}
			for i, want := range tc.wantMetrics {
				m := got.Metrics[i]
				if m.Reading != want.Reading || m.TimeZone != want.TimeZone || m.Label != want.Label || m.Value != want.Value || m.Date != want.Date {
					t.Fatalf("summary.Metrics[%d] = %+v, want %+v", i, m, want)
				}
				found := false
				for _, cm := range card.Metrics {
					if cm.Reading == m.Reading && cm.TimeZone == m.TimeZone && cm.Label == m.Label && cm.Value == m.Value && cm.Date == m.Date {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("Today metric %+v not present in Overview card metrics %+v", m, card.Metrics)
				}
			}
		})
	}
}

func TestWorkbenchElectricityReplayHTTP(t *testing.T) {
	sp, host, dir := newExtTestHub(t)
	turnOnWorkbench(t, host)
	wb := newWorkbench(sp.db, dir, filepath.Join(dir, "router"))
	sp.wb, wb.ext = wb, host
	sp.s.token, sp.s.web = "fixture", web.FS
	sp.s.auths = newAuth(sp.db, "fixture")
	code, _ := sp.s.auths.newCode("browser")
	_, browser, err := sp.s.auths.redeem(code, "browser", "browser fixture", "")
	if err != nil {
		t.Fatal(err)
	}

	manifest := fakeManifest("homeassistant-sim", "actions")
	manifest.Name = "Home Assistant Sim"
	manifest.Contributes.Workbench = []json.RawMessage{
		json.RawMessage(`{"id":"overview","title":"Home Assistant Sim","capabilities":["render"],"sensitive":true}`),
	}
	if err := manifest.validate(); err != nil {
		t.Fatal(err)
	}
	var currentView atomic.Value
	client, program := net.Pipe()
	t.Cleanup(func() {
		_ = client.Close()
		_ = program.Close()
	})
	peer := extproto.NewPeer(client, client, "h", nil, nil)
	fixture := extproto.NewPeer(program, program, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MWorkbenchRender {
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
		return currentView.Load().(extproto.WorkbenchView), nil
	}, nil)
	for _, p := range []*extproto.Peer{fixture, peer} {
		go func() {
			if err := p.Serve(t.Context()); err != nil && !extproto.IsCode(err, extproto.ErrClosed) && t.Context().Err() == nil {
				t.Error(err)
			}
		}()
	}
	run := &extRun{man: manifest, peer: peer, proc: extProcState{State: extRunning}}
	host.mu.Lock()
	host.cat[manifest.ID], host.sets[manifest.ID], host.runs[manifest.ID] = manifest, ExtSetting{ID: manifest.ID, Enabled: true}, run
	host.mu.Unlock()
	t.Cleanup(func() {
		host.mu.Lock()
		delete(host.runs, manifest.ID)
		host.mu.Unlock()
	})

	viewKey := manifest.ID + ":overview"
	mod := WBModule{ID: wbExtensionID(viewKey), Group: "life", Kind: wbKindExtension, Title: "Home Assistant Sim", Extension: viewKey, Share: wbShareOff, Sensitive: true}
	if err := wb.save(wbConfig{Groups: []WBGroup{{ID: "life", Title: "生活"}}, Modules: []WBModule{mod}}, nil); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	sp.s.wbRoutes(mux)
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: browser})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	fetchCards := func(wantFirstVal string) wbCard {
		t.Helper()
		_ = get("/api/wb/cards?refresh=all")
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			w := get("/api/wb/cards")
			var got struct {
				Cards map[string]wbCard `json:"cards"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
				t.Fatalf("cards %d %s %v", w.Code, w.Body.String(), err)
			}
			if c := got.Cards[mod.ID]; c.State == wbCardReady && len(c.Metrics) >= 2 && c.Metrics[0].Value == wantFirstVal {
				return c
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for card value %q: %s", wantFirstVal, w.Body.String())
			}
		}
	}
	fetchSummary := func() wbHomeSummary {
		t.Helper()
		w := get("/api/wb/home-summaries?source=extension")
		var got struct {
			Summaries map[string]wbHomeSummary `json:"summaries"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("summaries %d %s %v", w.Code, w.Body.String(), err)
		}
		return got.Summaries[mod.ID]
	}

	makeView := func(v1, haTZ string, updatedAt time.Time) extproto.WorkbenchView {
		return extproto.WorkbenchView{
			Version:   1,
			Status:    "已连接 · 实时更新",
			UpdatedAt: updatedAt,
			TimeZone:  haTZ,
			Sections: []extproto.WorkbenchSection{{Title: "能耗与传感器", Rows: []extproto.WorkbenchRow{
				{Kind: "metric", ID: "sensor.home_electricity_daily_1", Reading: extproto.WorkbenchReadingDailyElectricity, Label: "每日用电 1", Value: v1, Detail: "数据日期 · 2027-01-01"},
				{Kind: "metric", ID: "sensor.home_electricity_daily_2", Reading: extproto.WorkbenchReadingDailyElectricity, Label: "每日用电 2", Value: "8.32 kWh", Detail: "数据日期 · 2026-12-31"},
				{Kind: "metric", ID: "sensor.home_electricity_daily_3", Reading: extproto.WorkbenchReadingDailyElectricity, Label: "每日用电 3", Value: "11.50 kWh", Detail: "数据日期 · 2026-12-30"},
			}}},
		}
	}

	// 1. Extension process in UTC, HA reports Asia/Singapore: source time_zone is preserved everywhere, never overwritten by UTC.
	currentView.Store(makeView("暂无数据", "Asia/Singapore", time.Date(2027, 1, 2, 23, 30, 0, 0, time.UTC)))
	morningCard := fetchCards("")
	morningSum := fetchSummary()
	if morningCard.TimeZone != "Asia/Singapore" || morningSum.TimeZone != "Asia/Singapore" {
		t.Fatalf("expected Asia/Singapore source zone: card=%q summary=%q", morningCard.TimeZone, morningSum.TimeZone)
	}
	renderW := get("/api/wb/" + mod.ID + "/render")
	var rendered struct {
		State string                 `json:"state"`
		View  extproto.WorkbenchView `json:"view"`
	}
	if err := json.Unmarshal(renderW.Body.Bytes(), &rendered); err != nil || rendered.View.TimeZone != "Asia/Singapore" {
		t.Fatalf("render time_zone = %q (%v)", rendered.View.TimeZone, err)
	}
	if rendered.View.Sections[0].Rows[0].Reading != extproto.WorkbenchReadingDailyElectricity || rendered.View.Sections[0].Rows[0].TimeZone != "Asia/Singapore" {
		t.Fatalf("rendered row missing identity/tz: %+v", rendered.View.Sections[0].Rows[0])
	}
	if len(morningSum.Metrics) != 2 || !reflect.DeepEqual(morningSum.Metrics[0], morningCard.Metrics[0]) || !reflect.DeepEqual(morningSum.Metrics[1], morningCard.Metrics[1]) {
		t.Fatalf("07:30 mismatch: summary=%+v card=%+v", morningSum.Metrics, morningCard.Metrics)
	}

	// 2. 19:45 evening & 02:12 post-midnight: daily_1 arrived with 9.42 kWh for 2027-01-01.
	currentView.Store(makeView("9.42 kWh", "Asia/Singapore", time.Date(2027, 1, 2, 11, 45, 0, 0, time.UTC)))
	eveningCard := fetchCards("9.42 kWh")
	eveningSum := fetchSummary()
	if len(eveningSum.Metrics) != 1 || !reflect.DeepEqual(eveningSum.Metrics[0], eveningCard.Metrics[0]) {
		t.Fatalf("19:45/02:12 mismatch: summary=%+v card=%+v", eveningSum.Metrics, eveningCard.Metrics)
	}
	if eveningSum.Metrics[0].Date != "2027-01-01" || eveningSum.Metrics[0].Value != "9.42 kWh" {
		t.Fatalf("unexpected evening metric: %+v", eveningSum.Metrics[0])
	}

	// 3. Missing HA time_zone stays empty across summary, card, and render (never inferred from UTC UpdatedAt or hub local time).
	currentView.Store(makeView("0 kWh", "", time.Date(2027, 1, 2, 23, 30, 0, 0, time.UTC)))
	noTZCard := fetchCards("0 kWh")
	noTZSum := fetchSummary()
	renderNoTZ := get("/api/wb/" + mod.ID + "/render")
	var renderedNoTZ struct {
		State string                 `json:"state"`
		View  extproto.WorkbenchView `json:"view"`
	}
	if err := json.Unmarshal(renderNoTZ.Body.Bytes(), &renderedNoTZ); err != nil {
		t.Fatal(err)
	}
	if noTZCard.TimeZone != "" || noTZSum.TimeZone != "" || renderedNoTZ.View.TimeZone != "" || noTZSum.Metrics[0].TimeZone != "" {
		t.Fatalf("missing source time_zone must stay empty: card=%q sum=%q render=%q metric=%q",
			noTZCard.TimeZone, noTZSum.TimeZone, renderedNoTZ.View.TimeZone, noTZSum.Metrics[0].TimeZone)
	}
}

func TestWorkbenchHomeSummaries(t *testing.T) {
	sp, host, dir := newExtTestHub(t)
	turnOnWorkbench(t, host)
	wb := newWorkbench(sp.db, dir, filepath.Join(dir, "router"))
	sp.wb, wb.ext = wb, host
	sp.s.token, sp.s.web = "fixture", web.FS
	sp.s.auths = newAuth(sp.db, "fixture")
	pair := func(kind string) string {
		t.Helper()
		code, _ := sp.s.auths.newCode(kind)
		_, token, err := sp.s.auths.redeem(code, kind, kind+" fixture", "")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	browser, machine := pair("browser"), pair("machine")

	var reads atomic.Int32
	var unavailable atomic.Bool
	slowStarted := make(chan struct{})
	slowCanceled := make(chan struct{})
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		w.Header().Set("Content-Type", "text/markdown")
		if unavailable.Load() {
			http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
			return
		}
		body := emptyFeedFixture + "\n## 明细\n内部备注占位"
		switch r.URL.Path {
		case "/slow":
			close(slowStarted)
			<-r.Context().Done()
			close(slowCanceled)
			return
		case "/unrelated":
			body = "没有可识别的计数"
		case "/read":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer feed-fixture" {
				t.Error("expected an authenticated feed read")
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		if _, err := fmt.Fprint(w, body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(feed.Close)
	groups := []WBGroup{{ID: "fav", Title: "收藏"}}
	records := webModule("records-v2", feed.URL+"/read", wbShareRead)
	records.Sensitive = true
	kept := webModule("archive", feed.URL+"/keep", wbShareKeep)
	other := webModule("other", feed.URL+"/unrelated", wbShareKeep)
	home := webModule("home-dashboard", "", wbShareOff)
	home.Title = "Device Dashboard"
	save := func(modules ...WBModule) {
		t.Helper()
		if err := wb.save(wbConfig{Groups: groups, Modules: modules}, nil); err != nil {
			t.Fatal(err)
		}
	}
	save(records, kept, other, home)
	if err := wb.setToken(records.ID, "feed-fixture"); err != nil {
		t.Fatal(err)
	}

	manifest := fakeManifest("device-dashboard", "actions")
	manifest.Name = "Device Dashboard"
	manifest.Contributes.Workbench = []json.RawMessage{
		json.RawMessage(`{"id":"overview","title":"Device Dashboard","capabilities":["render"]}`),
	}
	if err := manifest.validate(); err != nil {
		t.Fatal(err)
	}
	client, program := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := program.Close(); err != nil {
			t.Error(err)
		}
	})
	var renderCalls atomic.Int32
	var renderUnavailable atomic.Bool
	peer := extproto.NewPeer(client, client, "h", nil, nil)
	fixture := extproto.NewPeer(program, program, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MWorkbenchRender {
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
		renderCalls.Add(1)
		if renderUnavailable.Load() {
			return nil, fmt.Errorf("fixture render unavailable")
		}
		return extproto.WorkbenchView{Version: 1, Status: "已授权 · 已连接", Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{
			{Kind: "metric", Label: "温度", Value: "22 °C"},
		}}}}, nil
	}, nil)
	for _, p := range []*extproto.Peer{fixture, peer} {
		go func() {
			if err := p.Serve(t.Context()); err != nil && !extproto.IsCode(err, extproto.ErrClosed) && t.Context().Err() == nil {
				t.Error(err)
			}
		}()
	}
	run := &extRun{man: manifest, peer: peer, proc: extProcState{State: extRunning}}
	host.mu.Lock()
	host.cat[manifest.ID], host.sets[manifest.ID], host.runs[manifest.ID] = manifest, ExtSetting{ID: manifest.ID, Enabled: true}, run
	host.mu.Unlock()
	t.Cleanup(func() {
		host.mu.Lock()
		delete(host.runs, manifest.ID)
		host.mu.Unlock()
	})

	mux := http.NewServeMux()
	sp.s.wbRoutes(mux)
	request := func(token, source string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/wb/home-summaries?source="+source, nil)
		if token != "" {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	check := func(w *httptest.ResponseRecorder, want map[string]wbHomeSummary) {
		t.Helper()
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected response: %d %v", w.Code, w.Header())
		}
		var got struct {
			Summaries map[string]wbHomeSummary `json:"summaries"`
		}
		if want == nil {
			want = map[string]wbHomeSummary{}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Summaries == nil || !reflect.DeepEqual(got.Summaries, want) {
			t.Fatalf("got %s (%v), want %+v", w.Body.String(), err, want)
		}
		if strings.Contains(w.Body.String(), "内部备注") || strings.Contains(w.Body.String(), "fixture unavailable") {
			t.Fatal("response included feed content")
		}
	}

	for _, token := range []string{"", machine} {
		for _, source := range []string{"feed", "extension"} {
			if w := request(token, source); w.Code != http.StatusUnauthorized {
				t.Fatalf("request without browser authorization: %d", w.Code)
			}
		}
	}
	if reads.Load() != 0 || renderCalls.Load() != 0 {
		t.Fatal("unauthorized request fetched a summary source")
	}
	zero := wbHomeSummary{Text: "暂无记录", Empty: true}
	ready := wbHomeSummary{Text: "温度 22 °C"}
	check(request(browser, "extension"), map[string]wbHomeSummary{home.ID: ready})
	if n := reads.Load(); n != 0 {
		t.Fatalf("extension summary triggered %d feed reads", n)
	}
	check(request(browser, "feed"), map[string]wbHomeSummary{records.ID: zero, kept.ID: zero})
	if reads.Load() != 3 {
		t.Fatal("expected one attempt per shared web feed")
	}

	unavailable.Store(true)
	check(request(browser, "feed"), nil)
	if reads.Load() != 6 {
		t.Fatal("expected a second read of each shared feed")
	}
	unavailable.Store(false)
	records.Share = wbShareOff
	save(records, home, kept)
	check(request(browser, "feed"), map[string]wbHomeSummary{kept.ID: zero})
	if reads.Load() != 7 {
		t.Fatal("only the retained shared feed should have been read")
	}

	slow := webModule("slow", feed.URL+"/slow", wbShareRead)
	save(slow, kept, home)
	slowResponse := make(chan *httptest.ResponseRecorder, 1)
	go func() { slowResponse <- request(browser, "feed") }()
	select {
	case <-slowStarted:
	case <-time.After(time.Second):
		t.Fatal("slow feed did not start")
	}
	check(request(browser, "extension"), map[string]wbHomeSummary{home.ID: ready})
	select {
	case <-slowResponse:
		t.Fatal("extension summary waited for the feed response")
	default:
	}
	select {
	case response := <-slowResponse:
		check(response, map[string]wbHomeSummary{kept.ID: zero})
	case <-time.After(4 * time.Second):
		t.Fatal("slow feed exceeded the home summary deadline")
	}
	select {
	case <-slowCanceled:
	case <-time.After(time.Second):
		t.Fatal("deadline did not cancel the slow feed")
	}

	viewKey := manifest.ID + ":overview"
	viewID := wbExtensionID(viewKey)
	view := WBModule{ID: viewID, Group: "fav", Kind: wbKindExtension, Extension: viewKey, Share: wbShareOff}
	save(view, home)
	check(request(browser, "extension"), map[string]wbHomeSummary{home.ID: ready})
	save(view)
	check(request(browser, "extension"), map[string]wbHomeSummary{viewID: ready})
	calls := renderCalls.Load()
	view.Sensitive = true
	save(view)
	check(request(browser, "extension"), map[string]wbHomeSummary{viewID: ready})
	sensitiveHome := home
	sensitiveHome.Sensitive = true
	save(sensitiveHome)
	check(request(browser, "extension"), map[string]wbHomeSummary{home.ID: ready})

	privateView := *manifest
	privateView.Contributes.Workbench = []json.RawMessage{
		json.RawMessage(`{"id":"overview","title":"Device Dashboard","capabilities":["render"],"sensitive":true}`),
	}
	host.mu.Lock()
	host.cat[manifest.ID] = &privateView
	host.mu.Unlock()
	view.Sensitive = false
	save(view)
	check(request(browser, "extension"), map[string]wbHomeSummary{viewID: ready})
	save(home)
	check(request(browser, "extension"), map[string]wbHomeSummary{home.ID: ready})
	for _, token := range []string{"", machine} {
		if w := request(token, "extension"); w.Code != http.StatusUnauthorized {
			t.Fatalf("request for a sensitive view without browser authorization: %d", w.Code)
		}
	}
	if renderCalls.Load() != calls+4 {
		t.Fatalf("expected one render per authorized sensitive view request, got %d", renderCalls.Load()-calls)
	}
	renderUnavailable.Store(true)
	check(request(browser, "extension"), map[string]wbHomeSummary{home.ID: {Text: "暂时无法读取视图状态", Empty: true}})
	renderUnavailable.Store(false)
	if summaries := (&Server{}).wbHomeExtensionSummaries(t.Context(), []WBModule{home}); len(summaries) != 0 {
		t.Fatalf("server without an extension host returned %+v", summaries)
	}
	host.mu.Lock()
	host.cat[manifest.ID] = manifest
	host.mu.Unlock()
	save(view)
	run.mu.Lock()
	run.proc.State = "stopped"
	run.mu.Unlock()
	check(request(browser, "extension"), nil)
}
