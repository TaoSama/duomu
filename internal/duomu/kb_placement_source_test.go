package duomu

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	kbPlacementTestEpoch     = 7
	kbPlacementTestMaster    = "kb-test-browser-master"
	kbPlacementTestNode      = "kb-test-selected-node"
	kbPlacementTestOtherNode = "kb-test-other-node"
	kbPlacementTestBrowser   = "kb-test-bearer-browser"
)

type kbSourceTestRig struct {
	placement *kbPlacement
	owner     *kbOwnerRuntime
	hubRoutes *http.ServeMux
}

func newKBSourceTestRig(t *testing.T, sp *Super) kbSourceTestRig {
	t.Helper()
	p, err := newKBPlacement(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	db := openTestKBRuntimeDB(t, dir)
	engine, err := openKBEngine(db, newKBStore(dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Drive the ingestion worker synchronously to test exact ACK and write
	// ordering without a background tick making progress between assertions.
	engine.status, engine.settings.Enabled = kbStatusOn, true
	sources := &kbRemoteSources{}
	nodeMux := http.NewServeMux()
	(&Server{kbOwnerEngine: engine, kbRemoteSources: sources}).kbResourceRoutes(nodeMux)
	owner := &kbOwnerRuntime{
		epoch: kbPlacementTestEpoch, engine: engine,
		expires: time.Now().Add(time.Hour), resource: nodeMux,
	}
	node := &Server{node: true, kbRuntimeNode: owner}
	herdr, machine := remoteNode(t, nil, kbNodeTunnelHandler(node.NodeRoutes()), false)
	sp.s.herdr = herdr

	p.record = kbPlacementRecord{Epoch: kbPlacementTestEpoch, Machine: machine.ID, Stage: kbPlacementReady}
	p.view.Store(&kbPlacementView{kbPlacementRecord: p.record, Status: kbStatusOn, LeaseUntil: time.Now().Add(time.Hour)})
	auth := newAuth(sp.db, kbPlacementTestMaster)
	auth.devices[hashToken(kbPlacementTestNode)] = &Device{ID: machine.ID, Kind: "machine"}
	auth.devices[hashToken(kbPlacementTestOtherNode)] = &Device{ID: "elsewhere", Kind: "machine"}
	// A browser's credential remains barred even if its ID matches the owner.
	auth.devices[hashToken(kbPlacementTestBrowser)] = &Device{ID: machine.ID, Kind: "browser"}
	sp.s.auths = auth
	sp.s.kbPlacement = p
	sp.s.kbResourceHop = p.serveResource

	hubRoutes := http.NewServeMux()
	sp.s.kbRoutes(hubRoutes)
	p.registerSources(hubRoutes)
	hub := httptest.NewServer(hubRoutes)
	t.Cleanup(hub.Close)
	sources.node = nodeConfig{Hub: hub.URL, Token: kbPlacementTestNode}
	sources.epoch.Store(kbPlacementTestEpoch)
	grant := p.sourceGrant(machine.ID, kbPlacementTestEpoch)
	sources.grant.Store(&grant)
	return kbSourceTestRig{p, owner, hubRoutes}
}

func TestKBPlacementRemoteFeishuSourceScopeAndRecovery(t *testing.T) {
	sp, extension, conversation := kbSourcesEnv(t)
	rig := newKBSourceTestRig(t, sp)
	engine := rig.owner.engine
	events := []kbEvent{
		{Source: "ext:" + larkxID, Ref: conversation, MsgID: "allowed", ChatKind: "dm", Text: "发布 说明"},
		{Source: "ext:" + larkxID, Ref: conversation, MsgID: "edited", ChatKind: "dm", Text: "旧标题"},
		{Source: "ext:" + larkxID, Ref: conversation, MsgID: "expired", ChatKind: "dm", Text: "旧档案"},
		{Source: "ext:" + larkxID, Ref: conversation, MsgID: "ungranted", ChatKind: "dm", Text: "原档案"},
	}
	for _, event := range events {
		if err := engine.ingest.enqueue(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.ingest.drainDue(t.Context(), len(events)); err != nil {
		t.Fatal(err)
	}

	for i, event := range events[:3] {
		expiry := time.Now().Add(time.Hour)
		if i == 2 {
			expiry = time.Now().Add(-time.Hour)
		}
		if _, err := sp.db.Exec("INSERT INTO kb_source_permit(source,ref,locator,expires_at) VALUES(?,?,?,?)",
			event.Source, conversation, event.MsgID, expiry.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	serveReadMessage(t, extension, func(id string) kbRecoveredMessage {
		calls.Add(1)
		reply := kbRecoveredMessage{ID: id, ChatID: "g1", Sender: "sender",
			At: "2026-12-11T09:00:00Z", View: &extproto.MessageView{Kind: "post"}}
		switch id {
		case "allowed":
			reply.Text = "发布\n说明"
		case "edited":
			reply.Text = "改过的标题"
		default:
			t.Errorf("unapproved source reached the connector: %q", id)
		}
		return reply
	})

	for _, tc := range []struct {
		name, token, locator string
		epoch                uint64
	}{
		{"no token", "", "allowed", kbPlacementTestEpoch},
		{"other machine", kbPlacementTestOtherNode, "allowed", kbPlacementTestEpoch},
		{"browser", kbPlacementTestBrowser, "allowed", kbPlacementTestEpoch},
		{"previous epoch", kbPlacementTestNode, "allowed", kbPlacementTestEpoch - 1},
		{"no runtime grant", kbPlacementTestNode, "allowed", kbPlacementTestEpoch},
		{"expired", kbPlacementTestNode, "expired", kbPlacementTestEpoch},
		{"ungranted", kbPlacementTestNode, "ungranted", kbPlacementTestEpoch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(kbOriginalRequest{Ref: conversation, Locator: tc.locator})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, kbSourcesPath+"original", bytes.NewReader(body))
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(kbEpochHeader, strconv.FormatUint(tc.epoch, 10))
			if tc.name != "no runtime grant" {
				req.Header.Set(kbSourceGrantHeader, rig.placement.sourceGrant(rig.placement.record.Machine, kbPlacementTestEpoch))
			}
			rec := httptest.NewRecorder()
			rig.hubRoutes.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || calls.Load() != 0 {
				t.Fatalf("forbidden original: status=%d connector calls=%d body=%s", rec.Code, calls.Load(), rec.Body)
			}
		})
	}

	rawID := kbObjectIDFor(events[0])
	req := httptest.NewRequest(http.MethodPost, "/api/kb/entries/"+rawID+"/sources/recover", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer "+kbPlacementTestMaster)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	rig.hubRoutes.ServeHTTP(rec, req)
	var result kbRecoverWire
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || result.Recovered != 1 || calls.Load() != 2 {
		t.Fatalf("remote recovery: status=%d connector calls=%d body=%s error=%v", rec.Code, calls.Load(), rec.Body, err)
	}

	for _, original := range events {
		eventID := original.Source + ":" + original.Ref + ":" + original.MsgID
		var raw string
		if err := engine.db.QueryRow("SELECT payload_json FROM kb_outbox WHERE event_id=?", eventID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var saved kbEvent
		if err := json.Unmarshal([]byte(raw), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Text != original.Text || (saved.View != nil) != (original.MsgID == "allowed") {
			t.Errorf("%s stored unexpected text/view: %q, %+v", original.MsgID, saved.Text, saved.View)
		}
		if original.MsgID == "allowed" && (saved.SenderID != "sender" || saved.At.Format(time.RFC3339) != "2026-12-11T09:00:00Z") {
			t.Errorf("remote original metadata was not persisted: %+v", saved)
		}
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_outbox", 0)
}

func TestKBPlacementIngressRetriesPersistedCursorWithoutDuplicates(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	rig := newKBSourceTestRig(t, sp)
	p, owner := rig.placement, rig.owner
	ctx := t.Context()
	event := kbEvent{Source: "ext:" + larkxID, Ref: "conversation", MsgID: "first", ChatKind: "dm", Text: "one"}
	second := event
	second.MsgID, second.Text = "second", "two"
	expired := event
	expired.MsgID = "expired"
	stageKBSourceTestEvents(t, p, event, event, expired)
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery", 2)
	if _, err := sp.db.Exec("UPDATE kb_source_delivery SET expires_at=0 WHERE locator='expired'"); err != nil {
		t.Fatal(err)
	}
	if err := p.pruneIngress(ctx); err != nil || p.sourceGaps() != 1 {
		t.Fatalf("expired source gap: count %d, error %v", p.sourceGaps(), err)
	}

	owner.mu.Lock()
	owner.expires = time.Now().Add(-time.Second)
	owner.mu.Unlock()
	if err := p.deliverIngress(ctx); err == nil {
		t.Fatal("offline owner incorrectly acknowledged a source batch")
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery", 1)
	assertKBSourceTestCount(t, owner.engine.db, "SELECT count(*) FROM kb_outbox", 0)

	owner.mu.Lock()
	owner.expires = time.Now().Add(time.Hour)
	owner.mu.Unlock()
	first, err := p.ingressPage(ctx)
	if err != nil || len(first) != 1 {
		t.Fatalf("unacknowledged page: %+v, %v", first, err)
	}
	broken := []kbIngressDelivery{first[0], first[0]}
	if err := p.nodeControl(ctx, p.record.Machine, "ingress", p.record.Epoch, broken, nil); err == nil {
		t.Fatal("node accepted a non-increasing sequence")
	}
	assertKBSourceTestCount(t, owner.engine.db, "SELECT count(*) FROM kb_outbox", 0)

	// Deliver through the node endpoint, then drop the ACK before it reaches
	// the hub's deletion path. Reopen the node database before resending.
	var ack int64
	if err := p.nodeControl(ctx, p.record.Machine, "ingress", p.record.Epoch, first, &ack); err != nil || ack != first[0].Seq {
		t.Fatalf("node did not durably accept page: ack=%d, %v", ack, err)
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery", 1)
	assertKBSourceTestCount(t, owner.engine.db, "SELECT count(*) FROM kb_outbox", 1)

	engine := owner.engine
	dir := filepath.Dir(engine.store.root)
	if err := engine.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestKBRuntimeDB(t, dir)
	owner.mu.Lock()
	engine.db = reopened
	owner.mu.Unlock()
	assertKBSourceTestCount(t, reopened, "SELECT CAST(v AS INTEGER) FROM kv WHERE k='kb_source_cursor'", int(ack))

	stageKBSourceTestEvents(t, p, second)
	page, err := p.ingressPage(ctx)
	if err != nil || len(page) != 2 || page[1].Seq <= first[0].Seq {
		t.Fatalf("retry plus new delivery: %+v, %v", page, err)
	}
	if err := p.deliverIngress(ctx); err != nil {
		t.Fatal(err)
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery", 0)
	assertKBSourceTestCount(t, reopened, "SELECT count(*) FROM kb_outbox WHERE status='pending'", 2)
	assertKBSourceTestCount(t, reopened, "SELECT CAST(v AS INTEGER) FROM kv WHERE k='kb_source_cursor'", int(page[1].Seq))

	stageKBSourceTestEvents(t, p, event, second)
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery", 0)
}

func stageKBSourceTestEvents(t *testing.T, p *kbPlacement, events ...kbEvent) {
	t.Helper()
	tx, err := p.host.currentSuper().db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, event := range events {
		if err := p.stageIngress(tx, event, defaultKBRules()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func assertKBSourceTestCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s=%d want=%d: %v", query, got, want, err)
	}
}

func TestKBPlacementSourcePermitReadErrorIsRetryable(t *testing.T) {
	sp, _, conversation := kbSourcesEnv(t)
	rig := newKBSourceTestRig(t, sp)
	if _, err := sp.db.Exec("ALTER TABLE kb_source_permit RENAME TO kb_source_permit_unreadable"); err != nil {
		t.Fatal(err)
	}
	for action, payload := range map[string]any{
		"describe": []kbSourceLookup{{Source: "ext:" + larkxID, Ref: conversation, Locator: "m1"}},
		"original": kbOriginalRequest{Ref: conversation, Locator: "m1"},
	} {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, kbSourcesPath+action, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+kbPlacementTestNode)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(kbEpochHeader, strconv.FormatUint(kbPlacementTestEpoch, 10))
		req.Header.Set(kbSourceGrantHeader, rig.placement.sourceGrant(rig.placement.record.Machine, kbPlacementTestEpoch))
		rec := httptest.NewRecorder()
		rig.hubRoutes.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status=%d body=%s, want 503", action, rec.Code, rec.Body)
		}
	}
}
