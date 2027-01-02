package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKBGenerationFailureIsolation(t *testing.T) {
	for _, mode := range []string{"poison", "transient", "outage"} {
		t.Run(mode, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			e := sp.kb
			e.cancel()
			e.wg.Wait()
			now := time.Now()
			e.clock = func() time.Time { return now }
			fake := &kbFakeExecutor{err: context.DeadlineExceeded}
			e.executor = fake
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			p, err := newKBPlacement(sp.s, sp.dir)
			check(err)
			sp.s.kbPlacement = p
			sp.st.Settings.NotifyLark = true
			owner := &kbOwnerRuntime{engine: e, epoch: 1, expires: now.Add(time.Hour)}
			event := func(n int) kbEvent {
				return kbEvent{Source: "ext:larkx", Ref: fmt.Sprint(n), MsgID: "m", ChatKind: "dm", Text: "synthetic"}
			}
			jobs, rounds := 4, 1
			if mode == "poison" {
				jobs, rounds = 1, kbJobMaxAttempts
			}
			if mode == "outage" {
				rounds = 4
			}
			for n := range jobs {
				check(e.ingest.enqueue(event(n)))
			}
			check(e.ingest.drainDue(t.Context(), 10))
			enqueue := func(n int) {
				obj, err := (&kbObjectStore{db: e.db}).get(kbObjectIDFor(event(n)))
				check(err)
				check(e.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash))
			}
			for n := range jobs {
				enqueue(n)
			}
			publish := func() {
				v, err := owner.readViewLocked(t.Context())
				check(err)
				p.publish(v.Status, v)
			}
			for i := range rounds {
				if i > 0 {
					now = now.Add(time.Minute << (i - 1))
					_, err := e.db.Exec("UPDATE kb_jobs SET next_run_at=0 WHERE status='pending'")
					check(err)
				}
				check(e.ingest.runDueJobs(t.Context(), 10))
				publish()
				if i == 0 {
					var deferred int
					check(e.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE status='pending' AND next_run_at>=updated_at+60").Scan(&deferred))
					if deferred != jobs {
						t.Fatalf("deferred=%d, want %d", deferred, jobs)
					}
					check(e.ingest.runDueJobs(t.Context(), 10))
					if len(fake.calls) != jobs {
						t.Fatalf("initial attempts=%d, want %d", len(fake.calls), jobs)
					}
				}
				ack, err := owner.ingest(1, []kbIngressDelivery{{Seq: int64(i + 1), Event: event(100 + i)}})
				if err != nil || ack != int64(i+1) {
					t.Fatalf("ingress blocked at round %d: %d %v", i, ack, err)
				}
				check(e.ingest.drainDue(t.Context(), 10))
				var stored int
				check(e.db.QueryRow("SELECT count(*) FROM kb_receipts").Scan(&stored))
				if stored != jobs+i+1 {
					t.Fatalf("receipts=%d", stored)
				}
				if i < 3 && len(sp.resourceAlertViews(now)) != 0 {
					t.Fatal("early warning")
				}
			}
			publish()
			alerts := sp.resourceAlertViews(now)
			if mode == "outage" {
				if len(alerts) != 1 || !strings.Contains(alerts[0].Reason, "timeout") || len(sp.notifyBuf) != 1 {
					t.Fatalf("alerts=%+v notices=%d", alerts, len(sp.notifyBuf))
				}
				if on, _, status := sp.kbViewLocked(); !on || status != "degraded" || !sp.alertTagStillLive(alerts[0].ID, now) {
					t.Fatal("generation warning must stay visible without disabling the archive")
				}
				p.publish("offline", kbOwnerView{})
				publish()
				if len(sp.notifyBuf) != 1 {
					t.Fatal("duplicate alert after reconnect")
				}
				rec := httptest.NewRecorder()
				sp.s.kbOverview(rec, httptest.NewRequest("GET", "/api/kb/overview", nil))
				if !strings.Contains(rec.Body.String(), "timeout") {
					t.Fatal("missing overview reason")
				}
			} else if len(alerts) != 0 || len(sp.notifyBuf) != 0 {
				t.Fatal("unexpected alarm")
			}
			if mode == "poison" {
				var failed int
				check(e.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE status='failed'").Scan(&failed))
				if failed != 1 {
					t.Fatalf("poison failed=%d", failed)
				}
				enqueue(100)
			}
			fake.err = nil
			for range jobs {
				fake.replies = append(fake.replies, json.RawMessage(`{"summary":"test","one_line":"line","importance":"P2","relevance":40,"tags":["a"],"points":[]}`))
			}
			_, err = e.db.Exec("UPDATE kb_jobs SET next_run_at=0 WHERE status='pending'")
			check(err)
			check(e.ingest.runDueJobs(t.Context(), 10))
			publish()
			if mode == "outage" && sp.alertTagStillLive(alerts[0].ID, now) {
				t.Fatal("stale notification after recovery")
			}
			var done int
			check(e.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE status='done'").Scan(&done))
			if done != jobs || len(sp.resourceAlertViews(now)) != 0 || p.view.Load().Owner.Error != "" {
				t.Fatalf("recovery done=%d error=%q", done, p.view.Load().Owner.Error)
			}
		})
	}
}
