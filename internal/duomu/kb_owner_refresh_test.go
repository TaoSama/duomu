package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestKBRemoteHeartbeatRenewsDuringRecoveryAndCatalogWrites(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	o.pause()

	body, err := json.Marshal(kbOwnerActivation{Config: cfg, AsyncRefresh: true})
	if err != nil {
		t.Fatal(err)
	}
	h := kbNodeTunnelHandler(http.HandlerFunc(o.serveNode))
	request := func(ctx context.Context) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, kbOwnerPath+"activate", bytes.NewReader(body))
		h.ServeHTTP(rec, req)
		return rec
	}
	heartbeat := func(want string) error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- request(ctx) }()
		select {
		case rec := <-done:
			var got kbOwnerView
			err := json.Unmarshal(rec.Body.Bytes(), &got)
			if rec.Code != http.StatusOK || err != nil || got.Status != want {
				return fmt.Errorf("activate returned %d %s (wanted %q): %v", rec.Code, rec.Body, want, err)
			}
			return nil
		case <-ctx.Done():
			return fmt.Errorf("activate waited on recovery: %w", ctx.Err())
		}
	}

	// Hold lifecycle recovery before the first remote activation. Once it
	// has queued, also hold the catalog mutex as a writer would.
	func() {
		o.engine.lifeMu.Lock()
		defer o.engine.lifeMu.Unlock()
		if err := heartbeat(kbStatusStarting); err != nil {
			t.Fatal(err)
		}
		o.engine.mu.Lock()
		defer o.engine.mu.Unlock()
		before := o.expiry.Load()
		if err := heartbeat(kbStatusStarting); err != nil {
			t.Fatal(err)
		}
		if after := o.expiry.Load(); before == nil || after == nil || !after.After(*before) {
			t.Fatal("heartbeat did not extend the lease during recovery")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if rec := request(ctx); rec.Code == http.StatusServiceUnavailable || rec.Body.Len() != 0 {
			t.Fatalf("canceled heartbeat returned %d %s", rec.Code, rec.Body)
		}
	}()

	deadline := time.Now().Add(time.Second)
	for {
		if err := heartbeat(kbStatusOn); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestKBRemoteActivationStartsAfterSynchronousDisable(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	disabled := cfg
	disabled.Settings.Enabled = false
	view, err := o.activate(t.Context(), disabled, false)
	if err != nil || view.Status != kbStatusOff {
		t.Fatalf("synchronous disable: status = %q, err = %v", view.Status, err)
	}

	// Keep recovery in flight until the remote activation has returned its view.
	o.engine.lifeMu.Lock()
	defer o.engine.lifeMu.Unlock()
	view, err = o.activateWithRefresh(t.Context(), cfg, false, true)
	if err != nil || view.Status != kbStatusStarting {
		t.Fatalf("remote activation after disable: status = %q, want %q, err = %v", view.Status, kbStatusStarting, err)
	}
}
