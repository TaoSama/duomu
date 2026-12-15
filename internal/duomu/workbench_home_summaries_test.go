package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
		{"empty markdown table", emptyFeedFixture, false, wbHomeSummary{"暂无记录", true}},
		{"multiple tables", emptyFeedFixture + "| 第一条 | 2026-11-01 |\n\n" +
			"| Name | Updated At | Detail |\n| :--- | ---: | --- |\n| 最近记录 | 2026-11-03 | 内部备注 |\n| 无效记录 | - | 隐藏 |", false,
			wbHomeSummary{Text: "最近记录 · 2026-11-03"}},
		{"nonzero counts", "- A: 0 items\n- B: 6 rows", false, wbHomeSummary{Text: "共 6 条记录"}},
		{"zero counts", "- A: 0 条\n- B: 0 个", false, wbHomeSummary{"暂无记录", true}},
		{"no structured records", "无结构化字段的文字\n- 内部备注", false, wbHomeSummary{}},
		{"fenced table ignored", "```md\n" + emptyFeedFixture + "```", false, wbHomeSummary{}},
		{"json latest", `{"tables":{"a":{"records":[]},"b":{"rows":[{"Name":"库存调整","updated_at":"2026-11-04T03:00:00+08:00"},{"name":"更早的记录","date":"2026-11-03"}]}}}`, true,
			wbHomeSummary{Text: "库存调整 · 2026-11-04"}},
		{"paged empty with a total", `{"records":[],"total":9,"updated_at":"2026-11-04"}`, true,
			wbHomeSummary{Text: "共 9 条 · 更新于 2026-11-04"}},
		{"empty page with update timestamp", `{"records":[],"total":0,"updated_at":"2026-11-04"}`, true, wbHomeSummary{"暂无记录", true}},
		{"empty json", `{"records":[]}`, true, wbHomeSummary{"暂无记录", true}},
		{"malformed json", `{"records":`, true, wbHomeSummary{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := parseHomeFeedSummary([]byte(c.body), c.json); got != c.want {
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
		{extproto.WorkbenchView{Status: "需要授权", Sections: sections}, wbHomeSummary{"需要授权", true}},
		{extproto.WorkbenchView{Status: "授权过期", Sections: sections}, wbHomeSummary{"授权过期", true}},
		{extproto.WorkbenchView{Status: "连接中断", Sections: sections}, wbHomeSummary{"连接中断", true}},
		{extproto.WorkbenchView{Sections: []extproto.WorkbenchSection{{Rows: sections[0].Rows[2:4]}}}, wbHomeSummary{"原生视图已就绪", true}},
	} {
		if got := wbHomeViewSummary(c.view); got != c.want {
			t.Fatalf("got %+v, want %+v", got, c.want)
		}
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
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Summaries == nil || !maps.Equal(got.Summaries, want) {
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
