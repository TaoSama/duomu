package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestWBHomeAssistantNavigationUsesConfiguredInstance(t *testing.T) {
	const origin = "https://home.example.org"
	for _, tt := range []struct {
		name, baseURL, extension, webURL, secondURL, want string
	}{
		{"same instance", origin + ":443/", wbHomeAssistantView, origin + "/lovelace/room", "", "house"},
		{"other instance", origin, wbHomeAssistantView, "https://other.example.org/lovelace", "", ""},
		{"unrelated app on same origin", origin, wbHomeAssistantView, origin + "/diagnostics", "", ""},
		{"normalizes dashboard path", origin, wbHomeAssistantView, origin + "/lovelace/../diagnostics", "", ""},
		{"different port", origin, wbHomeAssistantView, origin + ":8123", "", ""},
		{"different view", origin, "other:overview", origin, "", ""},
		{"no configured instance", "", wbHomeAssistantView, origin, "", ""},
		{"ambiguous dashboards", origin, wbHomeAssistantView, origin, origin + "/lovelace/another", ""},
		{"loopback is device-local", "http://127.0.0.1:8123", wbHomeAssistantView, "http://127.0.0.1:8123", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			modules := []wbModuleView{
				{WBModule: WBModule{ID: "reads", Kind: wbKindExtension, Extension: tt.extension, Sensitive: true},
					ExtView: &wbExtensionView{wbDeclaration: wbDeclaration{ID: "overview", Title: "Home Assistant"}, State: "offline"}},
				{WBModule: WBModule{ID: "house", Kind: wbKindWeb, Title: "Home Assistant", URL: tt.webURL, Group: "life", Share: wbShareRead, HubLogin: true}, Cookies: 2, HasToken: true},
			}
			if tt.secondURL != "" {
				modules = append(modules, wbModuleView{WBModule: WBModule{ID: "other", Kind: wbKindWeb, Title: "Home Assistant", URL: tt.secondURL}})
			}
			original := append([]wbModuleView(nil), modules...)
			setWBHomeAssistantWeb(modules, map[string]any{"base_url": tt.baseURL})
			if modules[0].OpenWebFirst {
				t.Fatal("without a web address the name opens the figures")
			}
			if got := modules[0].OpenWebID; got != tt.want {
				t.Fatalf("open_web_id = %q, want %q", got, tt.want)
			}
			modules[0].OpenWebID = ""
			if !reflect.DeepEqual(modules, original) {
				t.Fatalf("navigation changed a stored property: %+v", modules)
			}
		})
	}
}

// Figures read on the extension's own computer, the page opened from elsewhere:
// only the web address says which web module is the same site.
func TestWBHomeAssistantWebAddressPairs(t *testing.T) {
	const local, site = "http://127.0.0.1:8123", "https://home.example.org"
	web := func(id, title, url string) WBModule {
		return WBModule{ID: id, Kind: wbKindWeb, Title: title, URL: url}
	}
	house := web("house", "Home Assistant", site)
	for _, tt := range []struct {
		name   string
		config map[string]any
		pages  []WBModule
		want   string
		first  bool
	}{
		{"unset", map[string]any{"base_url": local}, []WBModule{house}, "", false},
		{"empty", map[string]any{"base_url": local, "web_url": ""}, []WBModule{house}, "", false},
		{"empty keeps the old rule", map[string]any{"base_url": site, "web_url": ""}, []WBModule{house}, "house", false},
		{"set", map[string]any{"base_url": local, "web_url": site}, []WBModule{house}, "house", true},
		{"no reading address saved", map[string]any{"web_url": site + "/"}, []WBModule{house}, "house", true},
		{"loopback page said to be it", map[string]any{"base_url": local, "web_url": local}, []WBModule{web("house", "Home Assistant", local)}, "house", true},
		{"other site, no fallback", map[string]any{"base_url": site, "web_url": "https://other.example.org"}, []WBModule{house}, "", true},
		{"other name", map[string]any{"base_url": local, "web_url": site}, []WBModule{web("house", "客厅", site+"/lovelace/0")}, "house", true},
		{"same path", map[string]any{"base_url": local, "web_url": site + "/lovelace/0"}, []WBModule{web("house", "Home Assistant", site+"/lovelace/0/")}, "house", true},
		{"a path, beside another app of the site", map[string]any{"base_url": local, "web_url": site + "/lovelace/0"}, []WBModule{web("house", "Home Assistant", site+"/lovelace/0"), web("photos", "相册", site+"/photos")}, "house", true},
		{"a path, its page removed", map[string]any{"base_url": local, "web_url": site + "/lovelace/0"}, []WBModule{web("photos", "相册", site+"/photos")}, "", true},
		{"several, one at the path", map[string]any{"base_url": local, "web_url": site + ":443/lovelace/1"}, []WBModule{house, web("room", "客厅", site+"/lovelace/1?kiosk")}, "room", true},
		{"several, one at the root", map[string]any{"base_url": local, "web_url": site}, []WBModule{web("room", "客厅", site+"/lovelace/1"), web("house", "家", site+"/")}, "house", true},
		{"several, none at the path", map[string]any{"base_url": local, "web_url": site + "/lovelace/2"}, []WBModule{house, web("room", "客厅", site+"/lovelace/1")}, "", true},
		{"other port", map[string]any{"base_url": local, "web_url": site + ":8123"}, []WBModule{house}, "", true},
		{"other scheme", map[string]any{"base_url": local, "web_url": site}, []WBModule{web("house", "Home Assistant", "http://home.example.org")}, "", true},
		{"page removed", map[string]any{"base_url": local, "web_url": site}, nil, "", true},
		{"two pages of the site", map[string]any{"base_url": local, "web_url": site}, []WBModule{house, web("again", "Home Assistant", site)}, "", true},
		{"stored value is unusable", map[string]any{"base_url": site, "web_url": "ftp://x"}, []WBModule{house}, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			modules := []wbModuleView{{WBModule: WBModule{ID: "reads", Kind: wbKindExtension, Extension: wbHomeAssistantView},
				ExtView: &wbExtensionView{wbDeclaration: wbDeclaration{ID: "overview", Title: "Home Assistant"}, State: "ready"}}}
			for _, page := range tt.pages {
				modules = append(modules, wbModuleView{WBModule: page})
			}
			setWBHomeAssistantWeb(modules, tt.config)
			if modules[0].OpenWebID != tt.want || modules[0].OpenWebFirst != tt.first {
				t.Fatalf("got %q first=%v, want %q first=%v", modules[0].OpenWebID, modules[0].OpenWebFirst, tt.want, tt.first)
			}
		})
	}
}

// Saving the web address alone: checked, kept by the hub, and the program that
// holds the sign-in goes on running.
func TestHomeAssistantWebAddressSetting(t *testing.T) {
	const local, site = "http://127.0.0.1:8123", "https://home.example.org"
	wb, host := cardsHub(t)
	manifest := fakeView(wbHomeAssistantExtension, "Home Assistant")
	manifest.Configuration = &ExtConfig{Type: "object", Properties: map[string]ExtConfigProp{
		"base_url": {Type: "string", Default: local}, wbHomeAssistantWebURL: {Type: "string", Default: "", CollieOnly: true},
	}}
	stopped := false
	run := &extRun{h: host, man: manifest, set: ExtSetting{ID: manifest.ID, Enabled: true}, cancel: func() { stopped = true }}
	host.mu.Lock()
	host.cat[manifest.ID], host.runs[manifest.ID] = manifest, run
	host.sets[manifest.ID] = ExtSetting{ID: manifest.ID, Enabled: true, Config: map[string]any{"base_url": local}}
	host.mu.Unlock()
	view := extensionModule(manifest.ID)
	saveModules(t, wb, view, WBModule{ID: "house", Group: "fav", Kind: wbKindWeb, Title: "Home Assistant", URL: site, Share: wbShareOff})

	save := func(value any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"merge_config": true, "config": map[string]any{wbHomeAssistantWebURL: value}})
		req := httptest.NewRequest(http.MethodPost, "/api/ext/"+manifest.ID, bytes.NewReader(body))
		req.SetPathValue("id", manifest.ID)
		rec := httptest.NewRecorder()
		host.sp.s.extConfigure(rec, req)
		return rec
	}
	if got := wb.companionPages(wb.config().Modules); len(got) != 0 {
		t.Fatalf("paired without a web address: %v", got)
	}
	if rec := save("  " + site + "/ "); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := wb.companionPages(wb.config().Modules); got["house"] != view.ID {
		t.Fatalf("companions = %v", got)
	}
	for _, bad := range []any{"http://home.example.org", "http://192.168.1.4:8123", "home.example.org", "https://", "https://:443", "https://me:pw@home.example.org",
		site + ":99999", site + ":65536", site + ":0", site + "/lovelace/0?a=1", site + "/?a=1", site + "/#a", "ftp://home.example.org", "javascript:alert(1)", 5} {
		rec := save(bad)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), codeBadWebURL) {
			t.Fatalf("%v: %d %s", bad, rec.Code, rec.Body)
		}
	}
	config := host.setting(manifest.ID).Config
	if config[wbHomeAssistantWebURL] != site || config["base_url"] != local {
		t.Fatalf("config = %v", config)
	}
	if _, sent := manifest.programConfig(config)[wbHomeAssistantWebURL]; sent {
		t.Fatal("the program gets the web address")
	}
	for _, good := range []string{"http://127.0.0.1:8123", "http://[::1]:8123", "http://localhost:8123", "https://192.168.1.4:8123", site + ":65535", site + "/lovelace/0", ""} {
		if rec := save(good); rec.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", good, rec.Code, rec.Body)
		}
	}
	// Switched off or removed, the extension gives the web page its card back,
	// at its place in the layout.
	host.sp.wb = wb
	order := func() string {
		rec := httptest.NewRecorder()
		host.sp.s.wbGet(rec, httptest.NewRequest(http.MethodGet, "/api/wb", nil))
		var layout struct{ Modules []wbModuleView }
		if err := json.Unmarshal(rec.Body.Bytes(), &layout); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, m := range layout.Modules {
			ids = append(ids, m.ID)
		}
		return strings.Join(ids, ",")
	}
	saved := order()
	if !strings.Contains(saved, view.ID+",house") {
		t.Fatalf("order = %s", saved)
	}
	paired := func() bool {
		t.Helper()
		if got := order(); got != saved {
			t.Fatalf("order = %s, want %s", got, saved)
		}
		return wb.companionPages(wb.config().Modules)["house"] == view.ID
	}
	if save(site); !paired() {
		t.Fatal("not paired")
	}
	enable := func(on bool) {
		host.mu.Lock()
		set := host.sets[manifest.ID]
		set.Enabled = on
		host.sets[manifest.ID] = set
		host.mu.Unlock()
	}
	if enable(false); paired() {
		t.Fatal("paired while switched off")
	}
	if enable(true); !paired() {
		t.Fatal("not paired again")
	}
	host.mu.Lock()
	delete(host.cat, manifest.ID)
	host.mu.Unlock()
	if paired() {
		t.Fatal("paired without the extension")
	}
	host.mu.Lock()
	host.cat[manifest.ID] = manifest
	host.mu.Unlock()
	if stopped || host.run(manifest.ID) != run {
		t.Fatal("the program was restarted")
	}
	host.mu.Lock()
	delete(host.runs, manifest.ID) // it never ran
	host.mu.Unlock()
}
