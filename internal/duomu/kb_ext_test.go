package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestKBExtensionBackfillsLegacyState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{"enabled", true},
		{"disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			legacy := sp.kb.currentSettings()
			legacy.Enabled, legacy.ProviderID, legacy.Model = tc.enabled, "fixture", "fixture-model"
			legacy.Machine, legacy.Version = "fixture-node", 12
			if err := kbPutKV(sp.db, kbSettingsKey, legacy); err != nil {
				t.Fatal(err)
			}
			engine, err := newKBEngine(sp)
			if err != nil {
				t.Fatal(err)
			}
			sp.kb = engine
			rulesBefore, err := kbKVString(sp.db, kbRulesKey)
			if err != nil {
				t.Fatal(err)
			}
			placement := kbPlacementRecord{Machine: legacy.Machine, Stage: kbPlacementReady, Epoch: 3}
			if err := kbPutKV(sp.db, kbPlacementKey, placement); err != nil {
				t.Fatal(err)
			}
			p, err := newKBPlacement(sp.s, sp.dir)
			if err != nil {
				t.Fatal(err)
			}
			sp.s.kbPlacement = p
			status := kbStatusOff
			if tc.enabled {
				status = kbStatusOn
			}
			p.publish(status, kbOwnerView{})
			for range 2 {
				host := newExtHost(sp.s, sp, sp.dir)
				assertKBExtMirror(t, host, tc.enabled)
				view := host.view(featureKB)
				if view.Setting.Machine != legacy.Machine || view.Status.Detail["phase"] != status ||
					view.Manifest.Runtime.Feature != featureKB || view.Proc != nil {
					t.Fatalf("bad projection: %+v", view)
				}
			}
			got, err := loadKBSettings(sp.db)
			if err != nil || got != legacy {
				t.Fatalf("settings changed on backfill: %+v, %v", got, err)
			}
			rulesAfter, err := kbKVString(sp.db, kbRulesKey)
			if err != nil || rulesAfter != rulesBefore || p.record.Machine != legacy.Machine || p.record.Epoch != 3 {
				t.Fatalf("rules or placement changed on backfill: %v, %+v", err, p.record)
			}
			if engine.store.exists("manifest.json") {
				t.Fatal("extension backfill created the archive")
			}
		})
	}
}

func assertKBExtMirror(t *testing.T, h *extHost, enabled bool) {
	t.Helper()
	var sets []ExtSetting
	raw, err := kbKVString(h.sp.db, "ext_settings")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &sets); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, set := range sets {
		if set.ID == featureKB && set.Enabled == enabled {
			count++
		}
	}
	if count != 1 || h.setting(featureKB).Enabled != enabled {
		t.Fatalf("bad KB extension switch: %s", raw)
	}
}

func TestKBExtensionSwitchSharedWithLegacySettings(t *testing.T) {
	sp, call := newKBTestEnv(t)
	sp.s.setExt(newExtHost(sp.s, sp, sp.dir))
	const legacyPath = "/api/super/kb/settings"
	const extPath = "/api/ext/kb"
	check := func(method, path string, body any, status int) string {
		t.Helper()
		rec := call(method, path, body)
		if rec.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, rec.Code, status, rec.Body)
		}
		return rec.Body.String()
	}

	check("POST", legacyPath, kbSettings{Enabled: true, AutoFade: false, Version: 0}, http.StatusOK)
	assertKBExtMirror(t, sp.s.currentExt(), true)
	check("POST", extPath, map[string]any{"enabled": false}, http.StatusOK)
	assertKBExtMirror(t, sp.s.currentExt(), false)
	check("POST", legacyPath, kbSettings{Enabled: true, Version: 1}, http.StatusConflict)
	check("POST", extPath, map[string]any{"enabled": false}, http.StatusOK)
	if got := sp.kb.currentSettings(); got.Enabled || got.AutoFade || got.Version != 2 {
		t.Fatalf("toggle lost settings or changed version on retry: %+v", got)
	}

	// Roll back both persisted switches when the extension's write fails.
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_extensions BEFORE UPDATE ON kv
		WHEN NEW.k='ext_settings' BEGIN SELECT RAISE(ABORT, 'test write failed'); END;`); err != nil {
		t.Fatal(err)
	}
	check("POST", extPath, map[string]any{"enabled": true}, http.StatusServiceUnavailable)
	got, err := loadKBSettings(sp.db)
	if err != nil || got != sp.kb.currentSettings() || got.Enabled || got.Version != 2 {
		t.Fatalf("KB settings did not roll back: %+v, %v", got, err)
	}
	assertKBExtMirror(t, sp.s.currentExt(), false)
	if _, err := sp.db.Exec("DROP TRIGGER reject_extensions"); err != nil {
		t.Fatal(err)
	}

	p, err := newKBPlacement(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	sp.s.kbPlacement = p
	p.record.Stage = kbPlacementCopy
	p.publish("moving", kbOwnerView{})
	if body := check("POST", extPath, map[string]any{"enabled": true}, http.StatusConflict); !strings.Contains(body, errKBToggleMoving.Error()) {
		t.Fatalf("missing migration conflict: %s", body)
	}
	check("POST", legacyPath, kbSettings{Enabled: true, Version: 2}, http.StatusConflict)
	assertKBExtMirror(t, sp.s.currentExt(), false)
	if sp.kb.currentSettings().Version != 2 {
		t.Fatal("rejected toggle advanced the version")
	}
	check("POST", legacyPath, kbSettings{Enabled: false, AutoFade: true, Version: 2}, http.StatusOK)
	if !sp.kb.currentSettings().AutoFade {
		t.Fatal("non-switch settings should remain editable during migration")
	}
}
