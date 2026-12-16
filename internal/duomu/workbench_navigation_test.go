package duomu

import (
	"reflect"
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
			setWBHomeAssistantWeb(modules, tt.baseURL)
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
