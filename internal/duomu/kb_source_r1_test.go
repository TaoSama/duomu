package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestKBIngressACKDoesNotEraseExpiredPredecessor(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	rig := newKBSourceTestRig(t, sp)
	p := rig.placement
	event := kbEvent{Source: "ext:larkx", Ref: "conv", MsgID: "first", ChatKind: "dm", Text: "first"}
	later := event
	later.MsgID = "later"
	stageKBSourceTestEvents(t, p, event, later)
	if err := p.pruneIngress(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec("UPDATE kb_source_delivery SET expires_at=0 WHERE locator='first'"); err != nil {
		t.Fatal(err)
	}
	if err := p.deliverIngress(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery WHERE locator='first'", 1)
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_source_delivery WHERE locator='later'", 0)
	if err := p.pruneIngress(t.Context()); err != nil || p.sourceGaps() != 1 {
		t.Fatalf("expired predecessor was lost without reporting a gap: %d %v", p.sourceGaps(), err)
	}
}

func TestKBIngressDoesNotWaitForForget(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	p := newKBSourceTestRig(t, sp).placement
	p.ingressMu.Lock()
	finished := make(chan error, 1)
	go func() { finished <- p.deliverIngress(t.Context()) }()
	select {
	case err := <-finished:
		p.ingressMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		p.ingressMu.Unlock()
		<-finished
		t.Fatal("source deletion stalled the owner heartbeat")
	}
}

func TestKBIngressPressureKeepsInboxReferencesAndPausesPayloads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  int
		bytes int
	}{
		{name: "bytes", rows: 1, bytes: kbIngressMaxBytes - 1024},
		{name: "rows", rows: kbIngressMaxRows, bytes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			rig := newKBSourceTestRig(t, sp)
			p := rig.placement
			large := kbEvent{Source: "ext:larkx", Ref: "conv", MsgID: "large", ChatKind: "dm", Text: strings.Repeat("x", 2048)}
			tiny := large
			tiny.MsgID, tiny.Text = "tiny", "fits in spare bytes"
			retained := tiny
			retained.MsgID, retained.Text = "retained", "Retained inbox text"
			retained.View = &extproto.MessageView{Kind: "post"}
			if _, err := sp.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
				INSERT INTO kb_source_delivery(source,ref,locator,event,payload_bytes,expires_at)
				SELECT 'ext:pressure','fixture',CAST(i AS TEXT),'{}',?,? FROM n`, tc.rows, tc.bytes, time.Now().Add(time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
			if added, err := putInboxMsg(sp.db, InboxMsg{ID: retained.MsgID, Conv: retained.Ref, Text: retained.Text, View: retained.View, At: time.Now()}); err != nil || !added {
				t.Fatalf("put retained fixture: %t %v", added, err)
			}
			stageKBSourceTestEvents(t, p, large, tiny, retained)
			if got := p.sourceGaps(); got != 2 {
				t.Fatalf("full payload queue did not stay paused: %d gaps", got)
			}
			var digest, payload string
			if err := sp.db.QueryRow("SELECT inbox_digest,event FROM kb_source_delivery WHERE locator='retained'").Scan(&digest, &payload); err != nil || digest == "" || strings.Contains(payload, retained.Text) {
				t.Fatalf("retained message was discarded or copied: %s %t %v", payload, digest != "", err)
			}
			if _, err := sp.db.Exec("DELETE FROM kb_source_delivery WHERE source='ext:pressure'"); err != nil {
				t.Fatal(err)
			}
			if err := p.pruneIngress(t.Context()); err != nil {
				t.Fatal(err)
			}
			stageKBSourceTestEvents(t, p, tiny)
			page, err := p.ingressPage(t.Context())
			if err != nil || len(page) != 2 || page[0].Event.MsgID != "retained" || page[0].Event.Text != retained.Text ||
				page[0].Event.View == nil || page[1].Event.MsgID != "tiny" {
				t.Fatalf("references and resumed payload were not delivered in order: %+v %v", page, err)
			}
		})
	}
}

func TestKBForgetDiscardsHubBacklogAndOriginalPermits(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	rig := newKBSourceTestRig(t, sp)
	p := rig.placement
	event := kbEvent{Source: "ext:larkx", Ref: "conv", MsgID: "queued", ChatKind: "dm", Text: "delete"}
	unrelated := event
	unrelated.Source, unrelated.Ref = "ext:other", "another"
	stageKBSourceTestEvents(t, p, event, unrelated)
	r := httptest.NewRequest(http.MethodPost, "/api/kb/sources/forget", bytes.NewBufferString(`{"source":"ext:larkx"}`))
	r.Header.Set("Authorization", "Bearer "+kbPlacementTestMaster)
	w := httptest.NewRecorder()
	rig.hubRoutes.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("forget: %d %s", w.Code, w.Body)
	}
	if kbSourceTestPermitted(t, p, event) || !kbSourceTestPermitted(t, p, unrelated) {
		t.Fatal("forget did not revoke exactly the source's permits")
	}
	if err := p.deliverIngress(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertKBSourceTestCount(t, rig.owner.engine.db, "SELECT count(*) FROM kb_outbox WHERE source='ext:larkx'", 0)
	assertKBSourceTestCount(t, rig.owner.engine.db, "SELECT count(*) FROM kb_outbox WHERE source='ext:other'", 1)
}

func TestKBRecoverRejectsChangedObjectAndTrashedObject(t *testing.T) {
	for _, change := range []string{"revision=revision+1", "status='trashed'", "expire_at=1"} {
		t.Run(change, func(t *testing.T) {
			sp, extension, conv := kbSourcesEnv(t)
			event := kbEvent{Source: "ext:larkx", Ref: conv, MsgID: "stale", ChatKind: "dm", Text: "archive version"}
			obj := archiveKBEvents(t, sp, event)
			serveReadMessage(t, extension, func(id string) kbRecoveredMessage {
				if _, err := sp.db.Exec("UPDATE kb_objects SET "+change+" WHERE object_id=?", obj.ID); err != nil {
					t.Error(err)
				}
				return kbRecoveredMessage{ID: id, ChatID: "g1", Text: event.Text, View: &extproto.MessageView{Kind: "post"}}
			})
			req := httptest.NewRequest(http.MethodPost, "/api/kb/entries/"+obj.ID+"/sources/recover", bytes.NewBufferString(`{}`))
			req.SetPathValue("id", obj.ID)
			rec := httptest.NewRecorder()
			sp.s.kbRecoverSources(rec, req)
			if change == "revision=revision+1" {
				var result kbRecoverWire
				if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Recovered != 0 || rec.Code != http.StatusOK {
					t.Fatalf("object revision changed: %d %s %v", rec.Code, rec.Body, err)
				}
			} else if rec.Code != http.StatusNotFound {
				t.Fatalf("unreadable object returned provenance: %d %s", rec.Code, rec.Body)
			}
			assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_outbox WHERE json_extract(payload_json,'$.View') IS NOT NULL", 0)
		})
	}
}

func TestKBRemoteWorkbenchPagesOnlyKeepNonsensitiveSnapshots(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	rig := newKBSourceTestRig(t, sp)
	wb := newWorkbench(sp.db, t.TempDir(), t.TempDir())
	wb.cfg = wbConfig{}
	sp.wb = wb
	for i := 0; i < kbWorkbenchPageSize+4; i++ {
		module := WBModule{ID: fmt.Sprintf("module-%02d", i), Share: wbShareKeep}
		switch i {
		case 0:
			module.Share = wbShareRead
		case 2:
			module.Sensitive = true
		}
		wb.cfg.Modules = append(wb.cfg.Modules, module)
		dir := wb.modDir(module.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "2026-12-12.md"), []byte(module.ID), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	view := *rig.placement.view.Load()
	workbenchPage := func(after string, wantStatus int) kbWorkbenchPage {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"after": after})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, kbSourcesPath+"workbench", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+kbPlacementTestNode)
		r.Header.Set(kbEpochHeader, fmt.Sprint(view.Epoch))
		r.Header.Set(kbSourceGrantHeader, rig.placement.sourceGrant(view.Machine, view.Epoch))
		w := httptest.NewRecorder()
		rig.hubRoutes.ServeHTTP(w, r)
		if w.Code != wantStatus {
			t.Fatalf("workbench status=%d body=%s", w.Code, w.Body)
		}
		var response kbWorkbenchPage
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
		}
		return response
	}
	first := workbenchPage("", http.StatusOK)
	if len(first.Events) != kbWorkbenchPageSize || first.Next != "module-09" {
		t.Fatalf("first workbench page: %+v", first)
	}
	second := workbenchPage(first.Next, http.StatusOK)
	if len(second.Events) != 2 || second.Next != "" || second.Events[0].Ref != "module-10" {
		t.Fatalf("second workbench page: %+v", second)
	}
	for _, event := range append(first.Events, second.Events...) {
		if event.Ref == "module-00" || event.Ref == "module-02" || event.Text != event.Ref {
			t.Fatalf("unauthorized workbench content: %+v", event)
		}
	}
	view.LeaseUntil = time.Now().Add(-time.Second)
	rig.placement.view.Store(&view)
	workbenchPage("", http.StatusServiceUnavailable)
}

func TestKBIngressRetainedReferenceDoesNotArchiveEditedContent(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	rig := newKBSourceTestRig(t, sp)
	p := rig.placement
	event := kbEvent{Source: "ext:larkx", Ref: "conv", MsgID: "edited", ChatKind: "dm", Text: "original"}
	msg := InboxMsg{ID: event.MsgID, Conv: event.Ref, Text: event.Text, At: time.Now()}
	if added, err := putInboxMsg(sp.db, msg); err != nil || !added {
		t.Fatalf("put original: %t %v", added, err)
	}
	stageKBSourceTestEvents(t, p, event)
	msg.Text = "later edit"
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec("UPDATE ext_msgs SET data=? WHERE conv=? AND id=?", string(raw), msg.Conv, msg.ID); err != nil {
		t.Fatal(err)
	}
	if err := p.deliverIngress(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertKBSourceTestCount(t, rig.owner.engine.db, "SELECT count(*) FROM kb_outbox", 0)
	if p.sourceGaps() != 1 || kbSourceTestPermitted(t, p, event) {
		t.Fatal("changed source was not redacted and recorded as a gap")
	}
}

func kbSourceTestPermitted(t *testing.T, p *kbPlacement, event kbEvent) bool {
	t.Helper()
	allowed, err := p.sourcePermitted(event.Source, event.Ref, event.MsgID)
	if err != nil {
		t.Fatal(err)
	}
	return allowed
}
