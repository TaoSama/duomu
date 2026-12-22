package duomu

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const providerTestSnapshot = `{"name":"Example Usage","plan":"Team","status":"Available",
	"primary":{"label":"Month","used":7.5,"total":1500,"unit":"$","resets_at":"2026-12-30T09:00:00Z"},
	"supplemental":[{"label":"Week","used_percent":26}],
	"models":[{"name":"Example model","load":"medium","multiplier":1.7,"updated_at":"2026-12-22T08:00:00Z"}],
	"models_expanded":true,"ttl_s":60}`

func usageProviderTestHost() (*extHost, *extRun) {
	m := fakeManifest("provider", "status")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, extproto.CapUsageProvider)
	h := &extHost{
		sets: map[string]ExtSetting{m.ID: {ID: m.ID, Enabled: true}},
		cat:  map[string]*ExtManifest{m.ID: m},
		runs: map[string]*extRun{},
	}
	r := &extRun{h: h, man: m}
	h.runs[m.ID] = r
	return h, r
}

func TestUsageProviderAggregateAndExpiry(t *testing.T) {
	h, r := usageProviderTestHost()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	builtin := extproto.HeaderStatus{Compact: "Claude 60%", Sections: []extproto.HeaderStatusSection{{
		Title: usageSectionTitle, Rows: []extproto.HeaderStatusRow{{Label: "Claude"}},
	}}}
	empty := builtin
	mergeUsageProviders(&empty, subUsageConfig{}, h.usageProviders(now), false, now)
	if !reflect.DeepEqual(empty, builtin) {
		t.Fatal("no-provider header changed")
	}
	if _, err := r.publishUsage(json.RawMessage(providerTestSnapshot), now); err != nil {
		t.Fatal(err)
	}
	mergeUsageProviders(&builtin, subUsageConfig{FocusOverride: "all"}, h.usageProviders(now), false, now)
	rows := builtin.Sections[0].Rows
	if len(rows) != 3 || rows[0].Label != "Claude" || rows[1].Label != "Example Usage" {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	if meters := rows[1].Meters; len(meters) != 2 || meters[0].Value != "$7.5 / $1,500" || *meters[0].Percent != 99.5 || meters[0].Sub == "" || *meters[1].Percent != 74 {
		t.Fatalf("unexpected quotas: %+v", meters)
	}
	if fold := rows[2]; !fold.Expanded || len(fold.FoldedRows) != 1 || fold.FoldedRows[0].Badges[0].Tone != "warn" || fold.FoldedRows[0].Value != "1.7x" {
		t.Fatalf("unexpected model load: %+v", fold)
	}
	if !strings.Contains(builtin.Compact, "Claude 60% · Example Usage") {
		t.Fatal(builtin.Compact)
	}
	pinned := extproto.HeaderStatus{Compact: "Claude 60%"}
	mergeUsageProviders(&pinned, subUsageConfig{FocusOverride: r.usageProvider.id}, h.usageProviders(now), false, now)
	if len(pinned.Items) != 1 || pinned.Items[0].Label != "Example Usage" || !pinned.Sections[0].Rows[0].Selected {
		t.Fatalf("unexpected provider focus: %+v", pinned)
	}
	if expired := h.usageProviders(now.Add(time.Minute)); len(expired) != 0 || r.usageProvider != nil {
		t.Fatalf("expired snapshot still visible: %+v", expired)
	}
}

func TestUsageProviderAuthorizationAndLifecycle(t *testing.T) {
	h, r := usageProviderTestHost()
	now := time.Now()
	params := json.RawMessage(providerTestSnapshot)
	undeclared := &extRun{h: h, man: fakeManifest("undeclared", "status")}
	if _, err := undeclared.publishUsage(params, now); !extproto.IsCode(err, extproto.ErrNoContribution) {
		t.Fatalf("undeclared provider: %v", err)
	}
	for _, bad := range []string{`null`, `{"name":"example","primary":{"label":"one","used_percent":110}}`,
		strings.Replace(providerTestSnapshot, "medium", "critical", 1),
		strings.Replace(providerTestSnapshot, `"ttl_s":60`, `"ttl_s":3601`, 1),
		strings.Repeat(" ", usagePayloadLimit+1) + providerTestSnapshot,
	} {
		if _, err := r.publishUsage(json.RawMessage(bad), now); !extproto.IsCode(err, extproto.ErrInvalidParams) {
			t.Fatalf("invalid input accepted: %v", err)
		}
	}
	if _, err := r.handle(t.Context(), extproto.MUsageProviderPublish, params); err != nil {
		t.Fatal(err)
	}
	if _, err := r.publishUsage(json.RawMessage(`{"clear":true}`), now); err != nil || len(h.usageProviders(now)) != 0 {
		t.Fatalf("clear did not remove snapshot: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			if _, err := r.publishUsage(params, now); err != nil {
				t.Error(err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			h.usageProviders(now)
		}
	}()
	wg.Wait()

	r.event("$proc.state", json.RawMessage(`{"state":"starting"}`))
	if len(h.usageProviders(now)) != 0 {
		t.Fatal("snapshot survived runtime restart")
	}
	if _, err := r.publishUsage(params, now); err != nil {
		t.Fatal(err)
	}
	h.sets[r.man.ID] = ExtSetting{ID: r.man.ID, Enabled: false}
	if len(h.usageProviders(now)) != 0 {
		t.Fatal("snapshot survived disable")
	}
	h.sets[r.man.ID] = ExtSetting{ID: r.man.ID, Enabled: true}
	h.runs[r.man.ID] = &extRun{h: h, man: r.man}
	if _, err := r.publishUsage(params, now); !extproto.IsCode(err, extproto.ErrNotRunning) {
		t.Fatalf("old runtime can still publish: %v", err)
	}
}
