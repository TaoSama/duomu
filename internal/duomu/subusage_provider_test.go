package duomu

import (
	"context"
	"encoding/json"
	"io"
	"net"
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
	if len(rows) != 2 || rows[0].Label != "Claude" || rows[1].Label != "Example Usage" {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	extRow := rows[1]
	if extRow.Icon != "provider" {
		t.Fatalf("expected fallback provider icon, got %+v", extRow.Icon)
	}
	if len(extRow.Badges) != 2 || extRow.Badges[0].Text != "Team" || extRow.Badges[0].Tone != "" ||
		extRow.Badges[1].Text != "可用" || extRow.Badges[1].Tone != "ok" {
		t.Fatalf("unexpected badges: %+v", extRow.Badges)
	}
	if extRow.Sublabel != "" {
		t.Fatalf("expected no sublabel, got %q", extRow.Sublabel)
	}
	if meters := extRow.Meters; len(meters) != 2 || meters[0].Value != "剩 99% ($7.5 / $1,500)" || *meters[0].Percent != 99.5 || meters[0].Sub == "" || meters[1].Value != "剩 74%" || *meters[1].Percent != 74 {
		t.Fatalf("unexpected quotas: %+v", meters)
	}
	if fold := extRow.Fold; fold == nil || !fold.Expanded || fold.Key != "ext:provider:models" ||
		len(fold.FoldedRows) != 1 || fold.FoldedRows[0].Badges[0].Tone != "warn" || fold.FoldedRows[0].Value != "1.7x" {
		t.Fatalf("unexpected in-card model load fold: %+v", fold)
	}
	if !strings.Contains(builtin.Compact, "Claude 60% · Example Usage") {
		t.Fatal(builtin.Compact)
	}
	pinned := extproto.HeaderStatus{Compact: "Claude 60%"}
	mergeUsageProviders(&pinned, subUsageConfig{FocusOverride: r.usageProvider.id}, h.usageProviders(now), false, now)
	if len(pinned.Items) != 1 || pinned.Items[0].Label != "Example Usage" || !pinned.Sections[0].Rows[0].Selected || !pinned.Sections[0].Rows[0].Current {
		t.Fatalf("unexpected provider focus: %+v", pinned)
	}
	if expired := h.usageProviders(now.Add(time.Minute)); len(expired) != 0 || r.usageProvider != nil {
		t.Fatalf("expired snapshot still visible: %+v", expired)
	}
}

func TestUsageProviderStatusPlanUpdatedAtAndIcon(t *testing.T) {
	now := time.Date(2026, 12, 22, 11, 17, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 22, 11, 14, 0, 0, time.UTC)
	cases := []struct {
		raw      string
		wantText string
		wantTone string
	}{
		{"Available", "可用", "ok"},
		{"ok", "可用", "ok"},
		{"ACTIVE", "可用", "ok"},
		{"limited", "受限", "warn"},
		{"rate_limited", "受限", "warn"},
		{"degraded", "受限", "warn"},
		{"exhausted", "耗尽", "danger"},
		{"depleted", "耗尽", "danger"},
		{"Stale", "缓存", "muted"},
		{"cached", "缓存", "muted"},
		{"outdated", "缓存", "muted"},
		{"partial_stale", "部分缓存", "muted"},
		{"expired", "等待刷新", "danger"},
		{"error", "读取失败", "danger"},
		{"unavailable", "暂不可用", "danger"},
		{"suspended", "暂不可用", "danger"},
		{"未激活", "暂不可用", "danger"},
		{"待生效", "暂不可用", "danger"},
		{"已停用", "暂不可用", "danger"},
		{"CustomUnknownEnglish", "未知", "muted"},
	}
	for _, tc := range cases {
		got, ok := providerStatusBadge(tc.raw)
		if !ok || got.Text != tc.wantText || got.Tone != tc.wantTone {
			t.Fatalf("providerStatusBadge(%q) = %+v (%v), want {%q %q} (true)", tc.raw, got, ok, tc.wantText, tc.wantTone)
		}
	}
	if _, ok := providerStatusBadge("   "); ok {
		t.Fatal("blank status should not emit a badge")
	}

	// Verify amount quota formatting: remaining % = 1 - used/total + parenthesized (used / total),
	// matching native tone thresholds for remaining %.
	mOk := providerMeter(extproto.UsageQuota{Label: "当期额度", Used: subPtrFloat(2.43), Total: subPtrFloat(483.87), Unit: "$"}, false, now)
	if mOk.Value != "剩 99% ($2.43 / $483.87)" || mOk.Tone != "ok" {
		t.Fatalf("unexpected ok amount meter: %+v", mOk)
	}
	mUsedMode := providerMeter(extproto.UsageQuota{Label: "当期额度", Used: subPtrFloat(2.43), Total: subPtrFloat(483.87), Unit: "$"}, true, now)
	if mUsedMode.Value != "用 1% ($2.43 / $483.87)" || mUsedMode.Tone != "ok" {
		t.Fatalf("unexpected used-mode amount meter: %+v", mUsedMode)
	}
	mWarn := providerMeter(extproto.UsageQuota{Label: "Month", Used: subPtrFloat(600), Total: subPtrFloat(1000), Unit: "$"}, false, now)
	if mWarn.Value != "剩 40% ($600 / $1,000)" || mWarn.Tone != "warn" {
		t.Fatalf("unexpected warn amount meter: %+v", mWarn)
	}
	mHot := providerMeter(extproto.UsageQuota{Label: "Month", Used: subPtrFloat(800), Total: subPtrFloat(1000), Unit: "$"}, false, now)
	if mHot.Value != "剩 20% ($800 / $1,000)" || mHot.Tone != "hot" {
		t.Fatalf("unexpected hot amount meter: %+v", mHot)
	}
	mDanger := providerMeter(extproto.UsageQuota{Label: "Month", Used: subPtrFloat(950), Total: subPtrFloat(1000), Unit: "$"}, false, now)
	if mDanger.Value != "剩 5% ($950 / $1,000)" || mDanger.Tone != "danger" {
		t.Fatalf("unexpected danger amount meter: %+v", mDanger)
	}
	mZero := providerMeter(extproto.UsageQuota{Label: "Month", Used: subPtrFloat(0), Total: subPtrFloat(1000), Unit: "$"}, false, now)
	if mZero.Value != "剩 100% ($0 / $1,000)" || mZero.Tone != "ok" {
		t.Fatalf("unexpected full amount meter: %+v", mZero)
	}
	mFull := providerMeter(extproto.UsageQuota{Label: "Month", Used: subPtrFloat(1200), Total: subPtrFloat(1000), Unit: "$"}, false, now)
	if mFull.Value != "剩 0% ($1,200 / $1,000)" || mFull.Tone != "danger" {
		t.Fatalf("unexpected exhausted amount meter: %+v", mFull)
	}
	// When both used_percent and used/total are provided, used_percent governs percent and tone
	// while the parenthesized amount still displays the reported used/total figures.
	mBoth := providerMeter(extproto.UsageQuota{
		Label:       "Month",
		UsedPercent: subPtrFloat(90),
		Used:        subPtrFloat(25),
		Total:       subPtrFloat(100),
		Unit:        "$",
	}, false, now)
	if mBoth.Value != "剩 10% ($25 / $100)" || *mBoth.Percent != 10 || mBoth.Tone != "danger" {
		t.Fatalf("used_percent should take precedence over amount ratio: %+v", mBoth)
	}

	hs := extproto.HeaderStatus{}
	mergeUsageProviders(&hs, subUsageConfig{}, []usageProviderSnapshot{{
		id:      "ext:sample",
		iconURL: "/api/ext/sample/icon?v=deadbeef",
		data: extproto.UsageProvider{
			Name:      "Sample Plan",
			Plan:      "G1 Ultra",
			Status:    "Available",
			UpdatedAt: &updated,
			Primary:   &extproto.UsageQuota{Label: "5H", UsedPercent: subPtrFloat(10)},
		},
	}}, true, now)
	row := hs.Sections[0].Rows[0]
	if row.IconURL != "/api/ext/sample/icon?v=deadbeef" || row.Icon != "provider" {
		t.Fatalf("unexpected row icon fields: icon=%q icon_url=%q", row.Icon, row.IconURL)
	}
	if !row.Current || row.Selected {
		t.Fatalf("noBuiltin first provider should be current=true selected=false, got current=%v selected=%v", row.Current, row.Selected)
	}
	if row.Sublabel != "" || row.Value != subFormatClock(updated, now) || row.Tone != "muted" {
		t.Fatalf("updated_at should render as right-aligned muted row.Value, got sub=%q val=%q tone=%q", row.Sublabel, row.Value, row.Tone)
	}
	if len(row.Badges) != 2 || row.Badges[0].Tone != "info" || row.Badges[1].Text != "可用" || row.Badges[1].Tone != "ok" {
		t.Fatalf("unexpected badges: %+v", row.Badges)
	}
	if hs.Items[0].IconURL != "/api/ext/sample/icon?v=deadbeef" {
		t.Fatalf("header bar item missing icon_url: %+v", hs.Items[0])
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

func TestUsageProviderClearsOnDisconnect(t *testing.T) {
	h, r := usageProviderTestHost()
	h.home = t.TempDir()
	h.s = &Server{herdr: newHerdr("", "hub", h.home)}
	r.set.Machine = "node"
	r.wake = make(chan struct{}, 1)

	hostConn, remoteConn := net.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	dials := make(chan struct{}, 2)
	h.s.herdr.attach(&Machine{ID: r.set.Machine, Online: true, ext: func(context.Context) (net.Conn, error) {
		dials <- struct{}{}
		if hostConn != nil {
			conn := hostConn
			hostConn = nil
			return conn, nil
		}
		return nil, io.EOF
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.loop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		if err := remoteConn.Close(); err != nil {
			t.Error(err)
		}
		<-done
	})
	deadline, _ := ctx.Deadline()
	if err := remoteConn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(remoteConn)
	var header extStartHeader
	if err := decoder.Decode(&header); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(remoteConn).Encode(extproto.Frame{
		ID: "usage-1", Method: extproto.MUsageProviderPublish, Params: json.RawMessage(providerTestSnapshot),
	}); err != nil {
		t.Fatal(err)
	}
	var reply extproto.Frame
	if err := decoder.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.ID != "usage-1" || reply.Error != nil || len(h.usageProviders(time.Now())) != 1 {
		t.Fatalf("connected extension did not publish a snapshot: %+v", reply)
	}
	<-dials
	if err := remoteConn.Close(); err != nil {
		t.Fatal(err)
	}
	r.wake <- struct{}{}
	select {
	case <-dials:
	case <-ctx.Done():
		t.Fatal("extension loop did not observe the disconnect")
	}
	if providers := h.usageProviders(time.Now()); len(providers) != 0 {
		t.Fatalf("disconnected extension still has a visible snapshot: %+v", providers)
	}
}

func TestUsageProviderReadAuthorizationFilteringAndExpiry(t *testing.T) {
	h, providerA := usageProviderTestHost()
	providerA.man.IconURL = "/api/ext/provider/icon"

	manB := fakeManifest("provider-b", "status")
	manB.IconURL = "/api/ext/provider-b/icon"
	manB.Contributes.Connector.Capabilities = append(manB.Contributes.Connector.Capabilities, extproto.CapUsageProvider)
	providerB := &extRun{h: h, man: manB}
	h.sets[manB.ID] = ExtSetting{ID: manB.ID, Enabled: true}
	h.cat[manB.ID] = manB
	h.runs[manB.ID] = providerB

	readerMan := fakeManifest("reader", "status")
	readerMan.Contributes.Connector.Capabilities = append(readerMan.Contributes.Connector.Capabilities,
		extproto.CapUsageProvider, extproto.CapUsageProviderRead)
	reader := &extRun{h: h, man: readerMan}
	h.sets[readerMan.ID] = ExtSetting{ID: readerMan.ID, Enabled: true}
	h.cat[readerMan.ID] = readerMan
	h.runs[readerMan.ID] = reader

	// Host capabilities negotiation.
	if got := readerMan.hostCapabilities(); !reflect.DeepEqual(got, []string{extproto.CapUsageProvider, extproto.CapUsageProviderRead}) {
		t.Fatalf("reader hostCapabilities = %v", got)
	}
	if got := providerA.man.hostCapabilities(); !reflect.DeepEqual(got, []string{extproto.CapUsageProvider}) {
		t.Fatalf("provider hostCapabilities = %v", got)
	}

	// Undeclared extension cannot list usage providers.
	if _, err := providerA.handle(t.Context(), extproto.MUsageProviderList, nil); !extproto.IsCode(err, extproto.ErrNoContribution) {
		t.Fatalf("undeclared reader: %v", err)
	}

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if _, err := providerA.publishUsage(json.RawMessage(providerTestSnapshot), now); err != nil {
		t.Fatal(err)
	}
	snapB := strings.Replace(providerTestSnapshot, "Example Usage", "Second Provider", 1)
	snapB = strings.Replace(snapB, `"ttl_s":60`, `"ttl_s":120`, 1)
	if _, err := providerB.publishUsage(json.RawMessage(snapB), now); err != nil {
		t.Fatal(err)
	}
	snapSelf := strings.Replace(providerTestSnapshot, "Example Usage", "Self Provider", 1)
	if _, err := reader.publishUsage(json.RawMessage(snapSelf), now); err != nil {
		t.Fatal(err)
	}

	// Empty, null, and {} params return all other active providers sorted by ID, excluding self.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`)} {
		out, err := reader.listUsageProviders(raw, now)
		if err != nil {
			t.Fatalf("list(%q): %v", string(raw), err)
		}
		res, ok := out.(extproto.UsageProviderListResult)
		if !ok {
			t.Fatalf("unexpected result type %T", out)
		}
		if len(res.Providers) != 2 || res.Providers[0].ID != "provider" || res.Providers[1].ID != "provider-b" {
			t.Fatalf("unexpected providers: %+v", res.Providers)
		}
		if res.Providers[0].IconURL != "/api/ext/provider/icon" || res.Providers[0].Data.Name != "Example Usage" {
			t.Fatalf("unexpected provider[0]: %+v", res.Providers[0])
		}
		if res.Providers[1].Data.Name != "Second Provider" {
			t.Fatalf("unexpected provider[1]: %+v", res.Providers[1])
		}
	}

	// Optional IDs filter narrows results and still excludes self.
	out, err := reader.listUsageProviders(json.RawMessage(`{"ids":["provider-b","reader"]}`), now)
	if err != nil {
		t.Fatal(err)
	}
	res := out.(extproto.UsageProviderListResult)
	if len(res.Providers) != 1 || res.Providers[0].ID != "provider-b" {
		t.Fatalf("filtered providers: %+v", res.Providers)
	}

	// Invalid params (including unknown fields and trailing tokens) are rejected.
	tooManyIDs := make([]string, 65)
	for i := range tooManyIDs {
		tooManyIDs[i] = "p"
	}
	tooManyRaw, _ := json.Marshal(extproto.UsageProviderListParams{IDs: tooManyIDs})
	for _, bad := range []json.RawMessage{
		json.RawMessage(`[]`),
		json.RawMessage(`"bad"`),
		json.RawMessage(`{broken`),
		json.RawMessage(`{"id":["provider"]}`),
		json.RawMessage(`{"ids":["provider"],"extra":true}`),
		json.RawMessage(`{"ids":["provider"]} {}`),
		tooManyRaw,
		json.RawMessage(strings.Repeat(" ", usagePayloadLimit+1) + `{}`),
	} {
		if _, err := reader.listUsageProviders(bad, now); !extproto.IsCode(err, extproto.ErrInvalidParams) {
			t.Fatalf("invalid list params %q accepted: %v", string(bad[:min(len(bad), 40)]), err)
		}
	}

	// Expiry skips providerA (60s TTL) without mutating its stored snapshot (strictly read-only).
	out, err = reader.listUsageProviders(nil, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	res = out.(extproto.UsageProviderListResult)
	if len(res.Providers) != 1 || res.Providers[0].ID != "provider-b" {
		t.Fatalf("post-expiry providers: %+v", res.Providers)
	}
	if providerA.usageProvider == nil {
		t.Fatal("read-only listUsageProviders must not mutate expired snapshot")
	}

	// Disabling providerB hides it without mutating stored state and returns non-nil empty slice.
	h.sets[manB.ID] = ExtSetting{ID: manB.ID, Enabled: false}
	out, err = reader.listUsageProviders(nil, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	res = out.(extproto.UsageProviderListResult)
	if res.Providers == nil || len(res.Providers) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", res.Providers)
	}
	if providerB.usageProvider == nil {
		t.Fatal("read-only listUsageProviders must not mutate disabled snapshot")
	}

	// Cancelled context fails fast in handle().
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reader.handle(cctx, extproto.MUsageProviderList, nil); err == nil {
		t.Fatal("expected error for cancelled context")
	}

	// Disabled or superseded reader gets ErrNotRunning.
	h.sets[readerMan.ID] = ExtSetting{ID: readerMan.ID, Enabled: false}
	if _, err := reader.listUsageProviders(nil, now); !extproto.IsCode(err, extproto.ErrNotRunning) {
		t.Fatalf("disabled reader: %v", err)
	}
	h.sets[readerMan.ID] = ExtSetting{ID: readerMan.ID, Enabled: true}
	h.runs[readerMan.ID] = &extRun{h: h, man: readerMan}
	if _, err := reader.listUsageProviders(nil, now); !extproto.IsCode(err, extproto.ErrNotRunning) {
		t.Fatalf("superseded reader: %v", err)
	}
}

func TestUsageProviderReadConcurrentRace(t *testing.T) {
	h, provider := usageProviderTestHost()
	readerMan := fakeManifest("reader", "status")
	readerMan.Contributes.Connector.Capabilities = append(readerMan.Contributes.Connector.Capabilities, extproto.CapUsageProviderRead)
	reader := &extRun{h: h, man: readerMan}
	h.sets[readerMan.ID] = ExtSetting{ID: readerMan.ID, Enabled: true}
	h.cat[readerMan.ID] = readerMan
	h.runs[readerMan.ID] = reader

	now := time.Now()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			if _, err := provider.publishUsage(json.RawMessage(providerTestSnapshot), now); err != nil {
				t.Error(err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			if _, err := reader.listUsageProviders(nil, now); err != nil {
				t.Error(err)
			}
		}
	}()
	wg.Wait()
}

func TestUsageProviderReadOverWire(t *testing.T) {
	h, provider := usageProviderTestHost()
	h.home = t.TempDir()
	h.s = &Server{herdr: newHerdr("", "hub", h.home)}
	provider.man.IconURL = "/api/ext/provider/icon"
	if _, err := provider.publishUsage(json.RawMessage(providerTestSnapshot), time.Now()); err != nil {
		t.Fatal(err)
	}

	readerMan := fakeManifest("reader", "status")
	readerMan.Contributes.Connector.Capabilities = append(readerMan.Contributes.Connector.Capabilities, extproto.CapUsageProviderRead)
	reader := &extRun{h: h, man: readerMan, set: ExtSetting{ID: readerMan.ID, Enabled: true, Machine: "node"}, wake: make(chan struct{}, 1)}
	h.sets[readerMan.ID] = reader.set
	h.cat[readerMan.ID] = readerMan
	h.runs[readerMan.ID] = reader

	hostConn, remoteConn := net.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	h.s.herdr.attach(&Machine{ID: reader.set.Machine, Online: true, ext: func(context.Context) (net.Conn, error) {
		if hostConn != nil {
			conn := hostConn
			hostConn = nil
			return conn, nil
		}
		return nil, io.EOF
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader.loop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		_ = remoteConn.Close()
		<-done
	})
	deadline, _ := ctx.Deadline()
	if err := remoteConn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(remoteConn)
	var header extStartHeader
	if err := decoder.Decode(&header); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(header.HostCapabilities, []string{extproto.CapUsageProviderRead}) {
		t.Fatalf("header.HostCapabilities = %v", header.HostCapabilities)
	}
	if err := json.NewEncoder(remoteConn).Encode(extproto.Frame{
		ID: "list-1", Method: extproto.MUsageProviderList, Params: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	var reply extproto.Frame
	if err := decoder.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.ID != "list-1" || reply.Error != nil {
		t.Fatalf("unexpected reply: %+v", reply)
	}
	var res extproto.UsageProviderListResult
	if err := json.Unmarshal(reply.Result, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Providers) != 1 || res.Providers[0].ID != "provider" || res.Providers[0].IconURL != "/api/ext/provider/icon" || res.Providers[0].Data.Name != "Example Usage" {
		t.Fatalf("wire list result: %+v", res)
	}
}
