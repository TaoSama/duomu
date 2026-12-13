package collie

import (
	"net/http"
	"testing"
)

func TestMobileQuickviewSettingDefaultsOffAndPersists(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	if sp.st.Settings.MobileQuickview {
		t.Fatal("mobile_quickview must default off")
	}
	for _, enabled := range []bool{true, false} {
		rec := call("POST", "/api/super/settings", map[string]any{"settings": map[string]any{
			"router_kind": "claude", "worker_kind": "claude", "worker_cwd": "~", "mobile_quickview": enabled,
		}})
		if rec.Code != http.StatusOK {
			t.Fatalf("save mobile_quickview=%v: %d %s", enabled, rec.Code, rec.Body.String())
		}
		if sp.st.Settings.MobileQuickview != enabled {
			t.Fatalf("in-memory mobile_quickview = %v, want %v", sp.st.Settings.MobileQuickview, enabled)
		}
		sp.mu.Lock()
		err := sp.flushLocked()
		sp.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		reloaded, err := loadState(db)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.Settings.MobileQuickview != enabled {
			t.Fatalf("persisted mobile_quickview = %v, want %v", reloaded.Settings.MobileQuickview, enabled)
		}
	}
}
