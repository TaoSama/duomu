package duomu

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestKBSourceHTTPClientUsesDedicatedTransport(t *testing.T) {
	if kbSourceHTTPClient.Transport == nil || kbSourceHTTPClient.Transport == http.DefaultTransport {
		t.Fatalf("kbSourceHTTPClient must use a dedicated Transport, got %T", kbSourceHTTPClient.Transport)
	}
	pool, ok := kbSourceHTTPClient.Transport.(*kbSourceTransport)
	if !ok {
		t.Fatalf("kbSourceHTTPClient.Transport = %T, want *kbSourceTransport", kbSourceHTTPClient.Transport)
	}
	tr := pool.transport()
	if tr == nil || tr == http.DefaultTransport {
		t.Fatalf("kbSourceTransport underlying transport must not be http.DefaultTransport")
	}
	if tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout <= 0 || tr.HTTP2.PingTimeout <= 0 {
		t.Fatalf("kbSourceHTTPClient must configure HTTP/2 ping timeouts, got %+v", tr.HTTP2)
	}
}

func TestKBRemoteSourcesDropsStaleConnOnTimeoutAnd5xx(t *testing.T) {
	t.Run("TimeoutEvictsBlackholedH2Conn", func(t *testing.T) {
		hub := newTestH2Hub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, kbWorkbenchPage{})
		}))
		bd := &blackholeDialer{}
		oldClient := kbSourceHTTPClient
		kbSourceHTTPClient = newKBSourceClient(func() *http.Transport {
			return &http.Transport{
				DialContext:       bd.dial,
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
				ForceAttemptHTTP2: true,
				IdleConnTimeout:   60 * time.Second,
			}
		})
		defer func() {
			kbSourceHTTPClient.CloseIdleConnections()
			kbSourceHTTPClient = oldClient
		}()

		sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL, Token: "tok"}}
		grant := "fixture"
		sources.grant.Store(&grant)

		var page kbWorkbenchPage
		if err := sources.post(t.Context(), "workbench", map[string]string{"after": ""}, &page); err != nil {
			t.Fatalf("initial post failed: %v", err)
		}
		if got := bd.count(); got != 1 {
			t.Fatalf("initial dials = %d, want 1", got)
		}

		// Blackhole the pooled HTTP/2 connection so the next post times out.
		bd.blackholeFirst()
		toCtx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		err := sources.post(toCtx, "workbench", map[string]string{"after": ""}, &page)
		cancel()
		if err == nil {
			t.Fatal("expected timeout on blackholed H2 connection")
		}

		// Next post must dial a fresh connection instead of sticking to the dead H2 conn.
		okCtx, okCancel := context.WithTimeout(t.Context(), 1*time.Second)
		defer okCancel()
		if err := sources.post(okCtx, "workbench", map[string]string{"after": ""}, &page); err != nil {
			t.Fatalf("post after timeout failed (reused dead H2 conn, dials=%d): %v", bd.count(), err)
		}
		if got := bd.count(); got < 2 {
			t.Fatalf("dials after timeout = %d, want >= 2", got)
		}
	})

	t.Run("Status5xxEvictsPooledConn", func(t *testing.T) {
		var reqNum atomic.Int32
		hub := newTestH2Hub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reqNum.Add(1) == 2 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("bad gateway"))
				return
			}
			writeJSON(w, http.StatusOK, kbWorkbenchPage{})
		}))
		bd := &blackholeDialer{}
		oldClient := kbSourceHTTPClient
		kbSourceHTTPClient = newKBSourceClient(func() *http.Transport {
			return &http.Transport{
				DialContext:       bd.dial,
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
				ForceAttemptHTTP2: true,
				IdleConnTimeout:   60 * time.Second,
			}
		})
		defer func() {
			kbSourceHTTPClient.CloseIdleConnections()
			kbSourceHTTPClient = oldClient
		}()

		sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL, Token: "tok"}}
		grant := "fixture"
		sources.grant.Store(&grant)

		var page kbWorkbenchPage
		if err := sources.post(t.Context(), "workbench", map[string]string{"after": ""}, &page); err != nil {
			t.Fatalf("req 1 failed: %v", err)
		}
		if err := sources.post(t.Context(), "workbench", map[string]string{"after": ""}, &page); err == nil {
			t.Fatal("req 2 expected 502 error")
		}
		if err := sources.post(t.Context(), "workbench", map[string]string{"after": ""}, &page); err != nil {
			t.Fatalf("req 3 failed: %v", err)
		}
		if got := bd.count(); got < 2 {
			t.Fatalf("dials after 502 = %d, want >= 2 (5xx must evict pooled connection)", got)
		}
	})
}

func TestKBServeSourceReturns503WhenNotReadyAnd404WhenUnauthorized(t *testing.T) {
	sp, _, _ := kbSourcesEnv(t)
	rig := newKBSourceTestRig(t, sp)

	postWorkbench := func(token string, epoch uint64, grant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, kbSourcesPath+"workbench", bytes.NewBufferString(`{"after":""}`))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(kbEpochHeader, strconv.FormatUint(epoch, 10))
		if grant != "" {
			req.Header.Set(kbSourceGrantHeader, grant)
		}
		rec := httptest.NewRecorder()
		rig.hubRoutes.ServeHTTP(rec, req)
		return rec
	}

	validGrant := rig.placement.sourceGrant(rig.placement.record.Machine, kbPlacementTestEpoch)

	// Lease expired / node not yet ready while auth, epoch, and HMAC grant are valid -> 503.
	view := *rig.placement.view.Load()
	view.LeaseUntil = time.Now().Add(-time.Second)
	rig.placement.view.Store(&view)
	if rec := postWorkbench(kbPlacementTestNode, kbPlacementTestEpoch, validGrant); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expired lease status = %d body=%s, want 503", rec.Code, rec.Body.String())
	}

	// Stage not ready yet -> 503.
	viewNotReady := *rig.placement.view.Load()
	viewNotReady.Stage = kbPlacementInit
	viewNotReady.LeaseUntil = time.Now().Add(time.Hour)
	rig.placement.view.Store(&viewNotReady)
	if rec := postWorkbench(kbPlacementTestNode, kbPlacementTestEpoch, validGrant); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("pending stage status = %d body=%s, want 503", rec.Code, rec.Body.String())
	}

	// Invalid grant / wrong epoch / other node still return 404 even while lease is not ready.
	if rec := postWorkbench(kbPlacementTestNode, kbPlacementTestEpoch, "bad-grant"); rec.Code != http.StatusNotFound {
		t.Fatalf("bad grant status = %d, want 404", rec.Code)
	}
	if rec := postWorkbench(kbPlacementTestNode, kbPlacementTestEpoch-1, validGrant); rec.Code != http.StatusNotFound {
		t.Fatalf("stale epoch status = %d, want 404", rec.Code)
	}
	if rec := postWorkbench(kbPlacementTestOtherNode, kbPlacementTestEpoch, validGrant); rec.Code != http.StatusNotFound {
		t.Fatalf("other node status = %d, want 404", rec.Code)
	}
}

func TestKBRemoteWorkbenchRetriesTransient503(t *testing.T) {
	var attempts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, kbWorkbenchPage{Events: []kbEvent{{MsgID: "ok-after-503"}}})
	}))
	defer hub.Close()

	sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL, Token: "tok"}}
	grant := "fixture"
	sources.grant.Store(&grant)
	var seen []string
	err := sources.workbenchDocs(t.Context(), func(ev kbEvent) error {
		seen = append(seen, ev.MsgID)
		return nil
	})
	if err != nil || !slices.Equal(seen, []string{"ok-after-503"}) || attempts.Load() != 2 {
		t.Fatalf("transient 503 retry: err=%v attempts=%d seen=%v", err, attempts.Load(), seen)
	}
}
