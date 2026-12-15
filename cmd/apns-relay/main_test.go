package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

func newTestSender(t *testing.T, appleHandler http.HandlerFunc) *apns.DirectSender {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	signer, err := apns.NewTokenSigner(pemBytes, "KEY1234567", "TEAM123456")
	if err != nil {
		t.Fatal(err)
	}
	apple := httptest.NewTLSServer(appleHandler)
	t.Cleanup(apple.Close)

	sender, err := apns.NewDirectSender(signer, "site.taoai.duomu", []string{"site.taoai.duomu.dev"})
	if err != nil {
		t.Fatal(err)
	}
	sender.Client = apple.Client()
	sender.ProdEndpoint = apple.URL
	sender.SandboxEndpoint = apple.URL
	return sender
}

func TestRelayHealthzAndForwarding(t *testing.T) {
	var mu sync.Mutex
	var gotPaths []string
	var gotTypes []string
	appleStatus := http.StatusOK
	appleBody := ""

	sender := newTestSender(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPaths = append(gotPaths, r.URL.Path)
		gotTypes = append(gotTypes, r.Header.Get("apns-push-type"))
		st, body := appleStatus, appleBody
		mu.Unlock()
		w.Header().Set("apns-id", "apple-123")
		w.WriteHeader(st)
		if body != "" {
			_, _ = w.Write([]byte(body))
		}
	})

	rs := newRelayServer(sender, []string{"site.taoai.duomu", "site.taoai.duomu.dev"}, relayConfig{
		RatePerMin: 120,
		Burst:      20,
	})
	h := rs.routes()

	// Health check.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"service":"duomu-apns-relay"`) {
		t.Fatalf("healthz = %d %s", rec.Code, rec.Body.String())
	}

	// Alert push.
	tok := strings.Repeat("12", 32)
	payload, _ := json.Marshal(apns.RelayRequest{
		Token:    tok,
		PushType: apns.PushTypeAlert,
		Alert:    &apns.AlertData{Title: "Duomu", Body: "待确认"},
	})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(payload))
	req.RemoteAddr = "203.0.113.10:4444"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("alert = %d %s", rec.Code, rec.Body.String())
	}
	var out apns.RelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.APNSID != "apple-123" {
		t.Fatalf("alert resp = %+v err=%v", out, err)
	}

	// Live Activity update.
	livePayload, _ := json.Marshal(apns.RelayRequest{
		Token:       strings.Repeat("34", 64),
		Environment: apns.EnvSandbox,
		BundleID:    "site.taoai.duomu.dev",
		PushType:    apns.PushTypeLiveActivity,
		Live: &apns.LiveData{
			Event: apns.LiveEventUpdate,
			ContentState: apns.LiveState{
				Kind:      "running",
				Running:   2,
				UpdatedAt: time.Now().Unix(),
			},
		},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(livePayload))
	req.RemoteAddr = "203.0.113.10:4444"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("live = %d %s", rec.Code, rec.Body.String())
	}

	// 410 Unregistered propagates unregister=true.
	mu.Lock()
	appleStatus = http.StatusGone
	appleBody = `{"reason":"Unregistered"}`
	mu.Unlock()
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(payload))
	req.RemoteAddr = "203.0.113.10:4444"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("gone = %d %s", rec.Code, rec.Body.String())
	}
	out = apns.RelayResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.Unregister || out.Reason != "Unregistered" {
		t.Fatalf("gone resp = %+v", out)
	}

	// Disallowed bundle rejected with 403.
	badBundle, _ := json.Marshal(apns.RelayRequest{
		Token:    tok,
		BundleID: "com.evil.app",
		PushType: apns.PushTypeAlert,
		Alert:    &apns.AlertData{Title: "Duomu", Body: "x"},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(badBundle))
	req.RemoteAddr = "203.0.113.10:4444"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad bundle = %d %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotPaths) != 3 || gotTypes[0] != "alert" || gotTypes[1] != "liveactivity" {
		t.Fatalf("apple calls = %v %v", gotPaths, gotTypes)
	}
}

func TestRelayAuthHMACRateLimitAndRace(t *testing.T) {
	sender := newTestSender(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	now := time.Unix(1770000500, 0)
	rs := newRelayServer(sender, []string{"site.taoai.duomu"}, relayConfig{
		AuthToken:  "relay-bearer-secret",
		HMACSecret: "relay-hmac-secret",
		RatePerMin: 60,
		Burst:      3,
	})
	rs.nowFn = func() time.Time { return now }
	h := rs.routes()

	body, _ := json.Marshal(apns.RelayRequest{
		Token:    strings.Repeat("ab", 32),
		PushType: apns.PushTypeAlert,
		Alert:    &apns.AlertData{Title: "Duomu", Body: "hi"},
	})

	// Missing bearer -> 401.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(body)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer = %d", rec.Code)
	}

	// Valid bearer but missing HMAC -> 401.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer relay-bearer-secret")
	req.RemoteAddr = "198.51.100.1:1111"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing hmac = %d", rec.Code)
	}

	// Valid bearer + HMAC -> succeeds up to burst, then 429.
	makeSigned := func(ip string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(body))
		r.RemoteAddr = ip + ":1111"
		r.Header.Set("Authorization", "Bearer relay-bearer-secret")
		ts := strconv.FormatInt(now.Unix(), 10)
		r.Header.Set(apns.HeaderTimestamp, ts)
		r.Header.Set(apns.HeaderSignature, apns.SignRelayBody("relay-hmac-secret", now.Unix(), body))
		return r
	}

	for i := 0; i < 3; i++ {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, makeSigned("198.51.100.2"))
		if rec.Code != http.StatusOK {
			t.Fatalf("req %d = %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, makeSigned("198.51.100.2"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after burst, got %d", rec.Code)
	}

	// Oversized request rejected with 413.
	big := bytes.Repeat([]byte("a"), maxRelayRequestSize+128)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(big))
	req.RemoteAddr = "198.51.100.3:1111"
	req.Header.Set("Authorization", "Bearer relay-bearer-secret")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized = %d", rec.Code)
	}

	// Concurrent requests across different IPs pass cleanly under -race.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			ip := "198.51.100." + strconv.Itoa(20+idx)
			h.ServeHTTP(rec, makeSigned(ip))
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent req %d = %d", idx, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}

func TestRelayRedactsTokenOnAppleConnectionFailure(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	signer, err := apns.NewTokenSigner(pemBytes, "KEY1234567", "TEAM123456")
	if err != nil {
		t.Fatal(err)
	}
	closedApple := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedApple.URL
	closedClient := closedApple.Client()
	closedApple.Close()

	sender, err := apns.NewDirectSender(signer, "site.taoai.duomu", nil)
	if err != nil {
		t.Fatal(err)
	}
	sender.Client = closedClient
	sender.ProdEndpoint = closedURL

	rs := newRelayServer(sender, []string{"site.taoai.duomu"}, relayConfig{RatePerMin: 60, Burst: 10})
	h := rs.routes()

	secretTok := "cafebabe0123456789abcdef0123456789abcdef0123456789abcdef01234567"
	body, _ := json.Marshal(apns.RelayRequest{
		Token:    secretTok,
		PushType: apns.PushTypeAlert,
		Alert:    &apns.AlertData{Title: "Duomu", Body: "hi"},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/apns", bytes.NewReader(body))
	req.RemoteAddr = "203.0.113.55:1234"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretTok) || strings.Contains(rec.Body.String(), "/3/device/") {
		t.Fatalf("relay response leaked APNs token: %s", rec.Body.String())
	}
}
