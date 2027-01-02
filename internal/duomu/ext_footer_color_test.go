package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func saveFooterColor(t *testing.T, sp *Super, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.extSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/ext/settings", strings.NewReader(body)))
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return rec.Code, got
}

func waitFooterColor(t *testing.T, h *extHost, want string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); h.setting(larkxID).Config[footerColorKey] != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("extension color = %v, want %q", h.setting(larkxID).Config[footerColorKey], want)
		}
	}
}

func TestFooterColorIsAdoptedOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"rainbow", map[string]any{footerColorKey: "rainbow", "region": "lark"}, "rainbow"},
		{"default", map[string]any{footerColorKey: "default"}, "default"},
		{"never chosen", map[string]any{"region": "feishu"}, "default"},
		{"never set up", nil, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, home := newExtTestHub(t)
			sp.st.Settings.ExtFooterColor = "" // as saved by the version before
			if tc.cfg != nil {
				h.mu.Lock()
				h.sets[larkxID] = ExtSetting{ID: larkxID, Config: tc.cfg}
				h.saveSetsLocked()
				h.mu.Unlock()
			}
			newExtHost(sp.s, sp, home)
			if got := sp.st.Settings.ExtFooterColor; got != tc.want {
				t.Fatalf("adopted %q, want %q", got, tc.want)
			}
			sp.flush()
			st, err := loadState(sp.db)
			if err != nil || st.Settings.ExtFooterColor != tc.want {
				t.Fatalf("saved %q, %v", st.Settings.ExtFooterColor, err)
			}

			// From here on the extension's old value counts for nothing.
			other := "rainbow"
			if tc.want == other {
				other = "default"
			}
			sp.st.Settings.ExtFooterColor = other
			newExtHost(sp.s, sp, home).reloadFromDB(sp)
			if got := sp.st.Settings.ExtFooterColor; got != other {
				t.Fatalf("adopted again: %q, want %q", got, other)
			}
		})
	}
}

func TestFooterColorSettingReachesTheExtension(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.s.setExt(h)
	m := loadBuiltinLarkxManifest(t, h)
	stopped := make(chan struct{})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: m.configWithDefaults(nil)}
	h.runs[larkxID] = &extRun{h: h, man: m, cancel: func() { close(stopped) }}
	h.mu.Unlock()

	if code, got := saveFooterColor(t, sp, `{"footer_color":"rainbow"}`); code != http.StatusOK || got["footer_color"] != "rainbow" {
		t.Fatalf("save = %d %v", code, got)
	}
	waitFooterColor(t, h, "rainbow")
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the program kept running with the color it started with")
	}
	rec := httptest.NewRecorder()
	sp.s.extList(rec, httptest.NewRequest(http.MethodGet, "/api/ext", nil))
	if !strings.Contains(rec.Body.String(), `"footer_color":"rainbow"`) {
		t.Fatal("the settings page does not get the color")
	}

	// Other settings leave it, and a page from before cannot set it on the extension.
	saveFooterColor(t, sp, `{"footer":"x"}`)
	saved, err := h.configure(larkxID, func(x *ExtSetting) { x.Config = map[string]any{footerColorKey: "default"} })
	if err != nil || saved.Config[footerColorKey] != "rainbow" {
		t.Fatalf("extension config = %v, %v", saved.Config, err)
	}
	if code, _ := saveFooterColor(t, sp, `{"footer_color":"blue"}`); code != http.StatusBadRequest || h.footerColor() != "rainbow" {
		t.Fatalf("unknown color: %d, now %q", code, h.footerColor())
	}
}

// Whichever of Duomu and the extension is upgraded first, the program is still
// started with the color, and only one page offers it.
func TestFooterColorAcrossVersions(t *testing.T) {
	raw, err := os.ReadFile("../../extensions/larkx/duomu-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	prop := doc["configuration"].(map[string]any)["properties"].(map[string]any)[footerColorKey].(map[string]any)
	if prop["x-ui-hidden"] != true {
		t.Fatal("a Duomu from before would offer the color on the extension's page")
	}
	delete(prop, "x-ui-hidden") // 0.4.114 and before
	doc["version"] = "0.4.114"
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	before, err := decodeExtManifest(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := before.Configuration.propertyOK(footerColorKey); !p.UIHidden {
		t.Fatal("the extension's page still offers the color")
	}

	sp, h, _ := newExtTestHub(t)
	now := loadBuiltinLarkxManifest(t, h)
	start := captureStart(t, sp, h)
	h.mu.Lock()
	h.cat[larkxID] = before
	h.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"region": "feishu"}}
	h.mu.Unlock()
	sp.st.Settings.ExtFooterColor = "rainbow"
	for _, m := range []*ExtManifest{before, now} {
		saved, err := h.configureForUpgrade(larkxID, m)
		if err != nil {
			t.Fatal(err)
		}
		if hdr, _ := start(m, saved.Config); hdr.Config[footerColorKey] != "rainbow" {
			t.Fatalf("%s starts with %v", m.Version, hdr.Config)
		}
	}
}
