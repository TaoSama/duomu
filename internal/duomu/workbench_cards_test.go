package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/TaoSama/duomu/web"
)

func cardFigures(c wbCard) string {
	var out []string
	for _, m := range c.Metrics {
		out = append(out, m.Label+"="+m.Value)
	}
	return strings.Join(out, "|")
}

func TestWorkbenchFeedCard(t *testing.T) {
	for _, c := range []struct {
		name, body  string
		json        bool
		state, want string
	}{
		{"breakdown and field names", "- 地点记录 records：9 条（去过 7，想去 2）\n- 导入轨迹 tracks：1 个\n- 手动规划 plans：0 个", false, wbCardReady, "去过=7|想去=2|导入轨迹=1|手动规划=0"},
		{"nothing recorded", "- 地点记录 records：0 条（去过 0，想去 0）\n- 导入轨迹 tracks：0 个", false, wbCardEmpty, "去过=0|想去=0|导入轨迹=0"},
		{"a remark is no breakdown", "- Trips: 3 items (since May)", false, wbCardReady, "Trips=3"},
		{"fenced lines ignored", "```\n- Trips: 3 items\n```", false, wbCardEmpty, ""},
		{"table counted", emptyFeedFixture + "| 第一条 | 2026-11-01 |", false, wbCardReady, "记录=1"},
		{"named figures", `{"metrics":[{"label":"Requests","value":1204},{"label":"Cost","value":3.5,"unit":"USD"},{"label":"Bad","value":null}]}`, true, wbCardReady, "Requests=1204|Cost=3.5 USD"},
		{"a day still to come", `{"metrics":[{"label":"Power","value":null,"unit":"kWh","date":"2026-12-29"},{"label":"Power","value":0,"unit":"kWh","date":"2026-12-28"}]}`, true, wbCardReady, "Power=|Power=0 kWh"},
		{"no value beside a unit", `{"metrics":[{"label":"Power","value":"unavailable","unit":"kWh","date":"2026-12-29"},{"label":"Now","value":"unavailable","unit":"W"},{"label":"T","value":21,"unit":"°C"}]}`, true, wbCardReady, "Power=|T=21 °C"},
		{"huge and tiny", `{"metrics":[{"label":"Huge","value":1e26,"unit":"B"},{"label":"Tiny","value":0.001,"unit":"kWh"},{"label":"Long","value":"3.14159265358979323846264 rad"}]}`, true, wbCardReady, "Huge=1e+26 B|Tiny=0.001 kWh|Long=3.14159 rad"},
		{"words are not kept", `{"metrics":[{"label":"Home","value":"12 Example Street, Springfield"},{"label":"Door","value":"open"},{"label":"T","value":21}]}`, true, wbCardReady, "T=21"},
		{"addresses are no readings", `{"metrics":[{"label":"Home","value":"12 Elm Street"},{"label":"Home","value":12,"unit":"Elm St"},{"label":"Gate","value":"221B"},{"label":"Flat","value":"502室"},{"label":"T","value":21}]}`, true, wbCardReady, "T=21"},
		{"records", `{"records":[],"total":9}`, true, wbCardReady, "记录=9"},
		{"malformed", `{"records":`, true, wbCardFailed, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := wbFeedCard([]byte(c.body), c.json); got.State != c.state || cardFigures(got) != c.want {
				t.Fatalf("got %s %q, want %s %q", got.State, cardFigures(got), c.state, c.want)
			}
		})
	}
}

func TestWorkbenchViewCard(t *testing.T) {
	row := func(label, value string) extproto.WorkbenchRow {
		return extproto.WorkbenchRow{Kind: "metric", Label: label, Value: value, Detail: "数据时间 · 2026-12-29T23:43:00Z"}
	}
	view := func(status string, rows ...extproto.WorkbenchRow) extproto.WorkbenchView {
		return extproto.WorkbenchView{Version: 1, Status: status, Sections: []extproto.WorkbenchSection{{Rows: rows}}}
	}
	rows := []extproto.WorkbenchRow{row("电表 A", "0.00 kWh"), row("电表 B", "8.32 kWh"), row("电表 C", "11.50 kWh"), row("温度", "25.1 °C"), row("湿度", "25 %"), row("气压", "101 kPa")}
	full := wbViewCard(view("已连接", rows...))
	if got := cardFigures(full); got != "电表 A=0.00 kWh|电表 B=8.32 kWh|电表 C=11.50 kWh|温度=25.1 °C|湿度=25 %|气压=101 kPa" {
		t.Fatalf("picked %s", got)
	}
	if got := cardFigures(wbViewCard(view("", append(rows, row("光照", "80 lx"))...))); got != "电表 B=8.32 kWh|电表 C=11.50 kWh|温度=25.1 °C|湿度=25 %|气压=101 kPa|光照=80 lx" {
		t.Fatalf("picked %s of one too many", got)
	}
	if want := time.Date(2026, 12, 29, 23, 43, 0, 0, time.UTC); !full.Metrics[0].At.Equal(want) {
		t.Fatalf("source time %v", full.Metrics[0].At)
	}
	lights := wbViewCard(view("", extproto.WorkbenchRow{Kind: "text", Label: "台灯", Value: "开启"}, extproto.WorkbenchRow{Kind: "text", Label: "场景"}, row("温度", "暂无数据")))
	if got := cardFigures(lights); lights.State != wbCardReady || got != "" {
		t.Fatalf("the card kept words: %s %q", lights.State, got)
	}
	day := func(value, detail string) extproto.WorkbenchRow {
		return extproto.WorkbenchRow{Kind: "metric", Label: "用电", Value: value, Detail: detail}
	}
	daily := wbViewCard(view("", day("暂无数据", "数据日期 · 2026-12-29"), day("0 kWh", "数据日期 · 2026-12-28"), day("暂无数据", "")))
	if got := daily.Metrics; daily.State != wbCardReady || len(got) != 2 || got[0].Date != "2026-12-29" || got[0].Value != "" ||
		got[1].Date != "2026-12-28" || got[1].Value != "0 kWh" || !got[1].At.IsZero() {
		t.Fatalf("daily figures %+v", daily)
	}
	for status, want := range map[string]string{"授权过期": wbCardSignIn, "连接中断": wbCardFailed, "已连接": wbCardEmpty} {
		if got := wbViewCard(view(status)); got.State != want {
			t.Fatalf("%s: %s, want %s", status, got.State, want)
		}
	}
}

func TestWorkbenchCardTrend(t *testing.T) {
	e := &wbCardEntry{}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	read := func(value string) wbCard {
		e.keep(wbCard{State: wbCardReady, Metrics: []wbCardMetric{{Label: "温度", Value: value}}}, at)
		return e.view(at)
	}
	for i := range wbCardTrendMin {
		if got := read(fmt.Sprintf("%d °C", 20+i)); i < wbCardTrendMin-1 && got.Metrics[0].Trend != nil {
			t.Fatalf("a trend from %d points", i+1)
		}
		at = at.Add(time.Minute)
		read("99 °C") // too soon for another point
		at = at.Add(wbCardSampleEvery)
	}
	if got := e.view(at).Metrics[0].Trend; !slices.Equal(got, []float64{20, 21, 22, 23, 24, 25}) {
		t.Fatalf("trend %v", got)
	}
	for range 3 * wbCardSampleMax {
		at = at.Add(wbCardSampleEvery)
		read("30 °C")
	}
	if n := len(e.Samples["温度"]); n > wbCardSampleMax {
		t.Fatalf("%d points kept", n)
	}
	e.keep(wbCard{State: wbCardFailed}, at)
	if got := e.view(at); got.State != wbCardFailed || cardFigures(got) != "温度=30 °C" || got.At.IsZero() {
		t.Fatalf("a failed read left %+v", got)
	}
	for range 2 * wbCardTrendMin { // reading a day's total again draws no line
		at = at.Add(wbCardSampleEvery)
		e.keep(wbCard{State: wbCardReady, Metrics: []wbCardMetric{{Label: "用电", Value: "8 kWh", Date: "2026-12-01"}}}, at)
	}
	if got := e.view(at); len(e.Samples) != 0 || got.Metrics[0].Trend != nil {
		t.Fatalf("a daily total grew a trend: %+v", got)
	}
	e.keep(wbCard{State: "disabled"}, at)
	if got := e.view(at); len(got.Metrics) != 0 || len(e.Samples) != 0 {
		t.Fatalf("figures outlived the extension being turned off: %+v", got)
	}
}

// runFakeView has manifest's extension running, with render as its answer.
func runFakeView(t *testing.T, host *extHost, manifest *ExtManifest, render func() (any, error)) {
	t.Helper()
	client, program := net.Pipe()
	peer := extproto.NewPeer(client, client, "h", nil, nil)
	fixture := extproto.NewPeer(program, program, "p", func(context.Context, string, json.RawMessage) (any, error) { return render() }, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); client.Close(); program.Close() })
	go fixture.Serve(ctx)
	go peer.Serve(ctx)
	host.mu.Lock()
	host.cat[manifest.ID], host.sets[manifest.ID] = manifest, ExtSetting{ID: manifest.ID, Enabled: true}
	host.runs[manifest.ID] = &extRun{man: manifest, peer: peer, proc: extProcState{State: extRunning}}
	host.mu.Unlock()
	t.Cleanup(func() { host.mu.Lock(); delete(host.runs, manifest.ID); host.mu.Unlock() })
}

func TestWorkbenchCards(t *testing.T) {
	sp, host, dir := newExtTestHub(t)
	turnOnWorkbench(t, host)
	wb := newWorkbench(sp.db, dir, filepath.Join(dir, "router"))
	sp.wb, wb.ext = wb, host
	sp.s.token, sp.s.web = "fixture", web.FS
	sp.s.auths = newAuth(sp.db, "fixture")
	pair := func(kind string) string {
		code, _ := sp.s.auths.newCode(kind)
		_, token, err := sp.s.auths.redeem(code, kind, kind+" fixture", "")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	browser, machine := pair("browser"), pair("machine")

	var denied, down atomic.Bool
	release := make(chan struct{})
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/slow":
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case denied.Load():
			w.WriteHeader(http.StatusUnauthorized)
			return
		case down.Load():
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/markdown")
		fmt.Fprint(w, "- Trips: 3 items")
	}))
	t.Cleanup(feed.Close)
	t.Cleanup(func() { close(release) })

	// A sensitive view: its figures are for the human's own pages only.
	manifest := fakeManifest("sensors", "actions")
	manifest.Name = "Sensors"
	manifest.Contributes.Workbench = []json.RawMessage{json.RawMessage(`{"id":"overview","title":"Sensors","capabilities":["render","read"],"sensitive":true}`)}
	runFakeView(t, host, manifest, func() (any, error) {
		return extproto.WorkbenchView{Version: 1, Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "温度", Value: "22 °C"}}}}}, nil
	})

	viewKey := manifest.ID + ":overview"
	view := WBModule{ID: wbExtensionID(viewKey), Group: "fav", Kind: wbKindExtension, Extension: viewKey, Share: wbShareRead}
	good := webModule("trips", feed.URL+"/ok", wbShareRead)
	slow := webModule("slow", feed.URL+"/slow", wbShareRead)
	private := webModule("private", feed.URL+"/ok", wbShareOff) // Duomu may not read it; its owner still sees the figures
	bare := webModule("bare", "", wbShareOff)
	save := func(modules ...WBModule) {
		t.Helper()
		if err := wb.save(wbConfig{Groups: []WBGroup{{ID: "fav", Title: "收藏"}}, Modules: modules}, nil); err != nil {
			t.Fatal(err)
		}
	}
	save(view, good, slow, private, bare)

	mux := http.NewServeMux()
	sp.s.wbRoutes(mux)
	get := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	type reply struct {
		Cards   map[string]wbCard `json:"cards"`
		Reading []string          `json:"reading"`
	}
	ask := func(query string) reply {
		t.Helper()
		began := time.Now()
		w := get("/api/wb/cards"+query, browser)
		var got reply
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %s %v", w.Code, w.Body.String(), err)
		}
		if time.Since(began) > time.Second {
			t.Fatal("the page waited for a source")
		}
		return got
	}
	until := func(what string, ok func(reply) bool) reply {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			got := ask("")
			if ok(got) {
				return got
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %+v", what, got)
			}
		}
	}

	if w := get("/api/wb/cards", machine); w.Code != http.StatusUnauthorized {
		t.Fatalf("a computer's token read the cards: %d", w.Code)
	}
	if first := ask(""); first.Cards["trips"].State != wbCardLoading || len(first.Reading) != 4 {
		t.Fatalf("first answer %+v", first)
	}
	// A source that hangs holds up nothing else.
	got := until("figures", func(r reply) bool {
		return r.Cards["trips"].State == wbCardReady && r.Cards["private"].State == wbCardReady && r.Cards[view.ID].State == wbCardReady
	})
	if cardFigures(got.Cards["trips"]) != "Trips=3" || cardFigures(got.Cards[view.ID]) != "温度=22 °C" ||
		got.Cards["slow"].State != wbCardLoading || got.Cards["bare"].State != wbCardUnset || !slices.Contains(got.Reading, "slow") {
		t.Fatalf("cards %+v", got)
	}

	// Sensitive still means no conversation with someone outside may read it.
	shared := host.wbTarget(viewKey).display(view)
	if !shared.Sensitive || wbAllowed(shared, false, false) != nil || wbAllowed(shared, false, true) == nil {
		t.Fatal("a sensitive view became readable from an outside conversation")
	}

	denied.Store(true)
	ask("?refresh=all")
	got = until("signed out", func(r reply) bool { return r.Cards["trips"].State == wbCardSignIn })
	if cardFigures(got.Cards["trips"]) != "Trips=3" || got.Cards[view.ID].State != wbCardReady {
		t.Fatalf("a refused read lost figures: %+v", got)
	}
	denied.Store(false)
	down.Store(true)
	if err := wb.setToken("trips", "renewed"); err != nil {
		t.Fatal(err)
	}
	until("a new token is tried at once", func(r reply) bool { return r.Cards["trips"].State == wbCardFailed })
	down.Store(false)

	save(view, good)
	var stored map[string]*wbCardEntry
	b, err := os.ReadFile(wb.cardsPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &stored); err != nil || stored["trips"] == nil || stored["slow"] != nil {
		t.Fatalf("stored %s %v", b, err)
	}
	if fi, err := os.Stat(wb.cardsPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", fi.Mode(), err)
	}
	// A restart shows the last figures before anything is read.
	restarted := t.TempDir() // its own copy: this hub still writes the first
	again := newWorkbench(sp.db, restarted, filepath.Join(restarted, "router"))
	if err := os.MkdirAll(filepath.Dir(again.cardsPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(again.cardsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	again.ext = host
	cards, _ := again.cardViews(time.Now(), "")
	if cardFigures(cards["trips"]) != "Trips=3" {
		t.Fatalf("after a restart: %+v", cards["trips"])
	}
	// Without a source its figures go too.
	good.Feed, good.Share = "", wbShareOff
	save(view, good)
	if b, err := os.ReadFile(wb.cardsPath()); err != nil || strings.Contains(string(b), "Trips") {
		t.Fatalf("figures outlived their source: %s %v", b, err)
	}
}
