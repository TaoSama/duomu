package duomu

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKBHAInspectionAndColdActivationHaveSeparateBudgets(t *testing.T) {
	p, _, _, req := kbAdoptFixture(t, false)
	p.record = kbPlacementRecord{Machine: req.Machine, Epoch: req.Epoch, Stage: kbPlacementReady}
	p.verifyHAOwner = true
	p.publish(kbStatusStarting, kbOwnerView{})
	client, err := p.client(req.Machine)
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport
	var inspection, activation, renewal time.Time
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("missing owner RPC deadline")
		}
		switch r.URL.Path {
		case kbOwnerPath + "inspect":
			if !inspection.IsZero() {
				t.Fatal("repeated inspection during renewal")
			}
			inspection = deadline
		case kbOwnerPath + "activate":
			if activation.IsZero() {
				activation = deadline
			} else {
				renewal = deadline
			}
		}
		return transport.RoundTrip(r)
	})
	start := time.Now()
	stepKBPlacement(t, p)
	if inspection.Sub(start) < 30*time.Second || inspection.Sub(start) > time.Minute || !activation.After(inspection) || activation.Sub(start) > time.Minute {
		t.Fatalf("expected separate bounded startup budgets, inspect=%v activate=%v", inspection.Sub(start), activation.Sub(start))
	}
	start = time.Now()
	stepKBPlacement(t, p)
	if renewal.IsZero() || renewal.Sub(start) >= kbOwnerLease {
		t.Fatalf("renewal must still time out before lease expiry: %v", renewal.Sub(start))
	}
}

func TestKBAdoptionStartConsumesPendingHAInspection(t *testing.T) {
	p, _, _, req := kbAdoptFixture(t, false)
	p.verifyHAOwner = true
	adopted, err := p.recoverOwnership(t.Context(), kbPreviewAdoption(t, p, req))
	if err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, p)
	if !p.verifyHAOwner || !p.view.Load().HAUnverified {
		t.Fatal("held adoption cleared the HA check before start")
	}
	start := kbRecoveryRequest{Action: "start", Revision: adopted.(map[string]any)["revision"].(string)}
	if _, err := p.recoverOwnership(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	if p.verifyHAOwner || p.view.Load().HAUnverified {
		t.Fatal("successful audited start left the HA check pending")
	}
	if _, err := p.host.sup.db.Exec("INSERT INTO kb_source_delivery(seq,source,ref,locator,event,payload_bytes,expires_at) VALUES(1,'s','r','1','{}',2,0)"); err != nil {
		t.Fatal(err)
	}
	if err := p.checkRecoveryExpiry(t.Context(), 1); err == nil || strings.Contains(err.Error(), "重新预检") {
		t.Fatalf("expired input after start: %v", err)
	}
}
