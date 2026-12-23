package duomu

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestResourceAlertDismissesOnlySelectedIncident(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	populateC1005AlertState(sp, "build-node", now)
	updates, unsubscribe := sp.subscribe()
	defer unsubscribe()

	snapshot := func() []resourceAlertView {
		t.Helper()
		rec := call(http.MethodGet, "/api/super?entries=0", nil)
		var view superCompactView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		if rec.Code != http.StatusOK || len(view.ResourceAlerts) != 2 {
			t.Fatalf("unexpected snapshot: %d %+v", rec.Code, view.ResourceAlerts)
		}
		return view.ResourceAlerts
	}
	before := snapshot()
	id := before[0].DismissID
	if id == "" || id == before[1].DismissID {
		t.Fatalf("expected distinct dismissal IDs: %+v", before)
	}

	const path = "/api/super/resource-alert/dismiss"
	for _, tc := range []struct {
		id   string
		want int
	}{
		{"", http.StatusBadRequest},
		{"unknown", http.StatusConflict},
		{id, http.StatusOK},
		{id, http.StatusOK},
	} {
		if rec := call(http.MethodPost, path, map[string]string{"id": tc.id}); rec.Code != tc.want {
			t.Fatalf("dismiss %q got %d, want %d: %s", tc.id, rec.Code, tc.want, rec.Body.String())
		}
	}
	select {
	case <-updates:
	default:
		t.Fatal("dismissal did not notify snapshot subscribers")
	}
	assertDismissed := func(alerts []resourceAlertView) {
		t.Helper()
		if len(alerts) != 2 || alerts[0].DismissID != id || !alerts[0].Dismissed ||
			alerts[1].DismissID != before[1].DismissID || alerts[1].Dismissed ||
			!alerts[0].MutedUntil.IsZero() || !alerts[1].MutedUntil.IsZero() {
			t.Fatalf("dismissal must hide only the selected incident without muting it: %+v", alerts)
		}
	}
	assertDismissed(snapshot())

	db, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	reopened := &Super{db: db}
	populateC1005AlertState(reopened, "build-node", now)
	assertDismissed(reopened.resourceAlertViews(now))

	// A new incident can reuse its source ID, as cache and model alerts do.
	reopened.nodes.machines["build-node"].offlineAt = now
	after := reopened.resourceAlertViews(now)
	if after[0].ID != before[0].ID || after[0].DismissID == id || after[0].Dismissed {
		t.Fatalf("a new incident was dismissed by the previous close: %+v", after[0])
	}
}

func TestSuperSnapshotAlwaysEmitsExplicitAlertAndFallbackFields(t *testing.T) {
	_, _, call := newPendingTestEnv(t)

	rec := call(http.MethodGet, "/api/super", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super: %d %s", rec.Code, rec.Body.String())
	}
	var full map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &full); err != nil {
		t.Fatalf("decode /api/super: %v", err)
	}
	if got := string(full["resource_alerts"]); got != "[]" {
		t.Fatalf("full snapshot resource_alerts = %q, want explicit []", got)
	}
	var router map[string]json.RawMessage
	if err := json.Unmarshal(full["router"], &router); err != nil {
		t.Fatalf("decode router: %v", err)
	}
	if _, ok := router["fallback"]; !ok {
		t.Fatalf("full snapshot router must include explicit fallback field: %s", string(full["router"]))
	}

	compactRec := call(http.MethodGet, "/api/super?entries=0", nil)
	if compactRec.Code != http.StatusOK {
		t.Fatalf("GET /api/super?entries=0: %d %s", compactRec.Code, compactRec.Body.String())
	}
	var compact map[string]json.RawMessage
	if err := json.Unmarshal(compactRec.Body.Bytes(), &compact); err != nil {
		t.Fatalf("decode compact /api/super: %v", err)
	}
	if got := string(compact["resource_alerts"]); got != "[]" {
		t.Fatalf("compact snapshot resource_alerts = %q, want explicit []", got)
	}
}
