package apns

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testP8Key(t *testing.T) (*ecdsa.PrivateKey, []byte) {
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
	return priv, pemBytes
}

func TestTokenSignerES256AndCaching(t *testing.T) {
	priv, pemBytes := testP8Key(t)
	signer, err := NewTokenSigner(pemBytes, "KEY1234567", "TEAM123456")
	if err != nil {
		t.Fatalf("NewTokenSigner: %v", err)
	}
	now := time.Unix(1770000000, 0)
	signer.nowFn = func() time.Time { return now }

	tok1, err := signer.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	// Verify JWT structure and ES256 signature.
	parts := strings.Split(tok1, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt parts = %d", len(parts))
	}
	headBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var head map[string]string
	if err := json.Unmarshal(headBytes, &head); err != nil {
		t.Fatal(err)
	}
	if head["alg"] != "ES256" || head["kid"] != "KEY1234567" {
		t.Fatalf("unexpected header: %+v", head)
	}
	claimBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(claimBytes, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != "TEAM123456" || int64(claims["iat"].(float64)) != now.Unix() {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		t.Fatalf("sig len = %d err = %v", len(sigBytes), err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	if !ecdsa.Verify(&priv.PublicKey, digest[:], r, s) {
		t.Fatal("ES256 signature verification failed")
	}

	// Same token returned within cache window.
	now = now.Add(30 * time.Minute)
	tok2, err := signer.Token()
	if err != nil || tok2 != tok1 {
		t.Fatalf("expected cached token, got err=%v same=%v", err, tok2 == tok1)
	}

	// Rotates after 45 minutes.
	now = now.Add(20 * time.Minute)
	tok3, err := signer.Token()
	if err != nil || tok3 == tok1 {
		t.Fatalf("expected refreshed token, got err=%v same=%v", err, tok3 == tok1)
	}
}

func TestDirectSenderAlertAndLiveActivity(t *testing.T) {
	_, pemBytes := testP8Key(t)
	signer, err := NewTokenSigner(pemBytes, "KEY1234567", "TEAM123456")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	type capture struct {
		path    string
		headers http.Header
		body    map[string]any
	}
	var got []capture
	nextStatus := http.StatusOK
	nextBody := ""

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		got = append(got, capture{path: r.URL.Path, headers: r.Header.Clone(), body: m})
		st, rb := nextStatus, nextBody
		mu.Unlock()
		w.Header().Set("apns-id", "apns-uuid-1")
		w.WriteHeader(st)
		if rb != "" {
			_, _ = w.Write([]byte(rb))
		}
	}))
	defer srv.Close()

	sender, err := NewDirectSender(signer, "site.taoai.duomu", []string{"site.taoai.duomu.dev"})
	if err != nil {
		t.Fatal(err)
	}
	sender.Client = srv.Client()
	sender.ProdEndpoint = srv.URL
	sender.SandboxEndpoint = srv.URL

	tok := strings.Repeat("ab", 32)
	// 1. Standard alert push.
	res, err := sender.Send(t.Context(), RelayRequest{
		Token:       tok,
		Environment: EnvProduction,
		PushType:    PushTypeAlert,
		CollapseID:  "d:e1",
		Alert: &AlertData{
			Title:      "Duomu",
			Body:       "待确认：发布审批",
			Hash:       "#/d/e1",
			DecisionID: "e1",
		},
	})
	if err != nil || !res.OK || res.APNSID != "apns-uuid-1" {
		t.Fatalf("alert send = %+v, err=%v", res, err)
	}

	// 2. Live Activity push-to-start.
	liveTok := strings.Repeat("cd", 64)
	res, err = sender.Send(t.Context(), RelayRequest{
		Token:       liveTok,
		Environment: EnvSandbox,
		BundleID:    "site.taoai.duomu.dev",
		PushType:    PushTypeLiveActivity,
		Alert:       &AlertData{Title: "Duomu", Body: "待确认 1"},
		Live: &LiveData{
			Event:     LiveEventStart,
			Timestamp: 1770000000,
			StaleDate: 1770000420,
			ContentState: LiveState{
				Kind:      "decision",
				Title:     "发布审批",
				Decisions: 1,
				UpdatedAt: 1770000000,
			},
		},
	})
	if err != nil || !res.OK {
		t.Fatalf("live start send = %+v, err=%v", res, err)
	}

	// 3. 410 Unregistered sets Unregister=true.
	mu.Lock()
	nextStatus = http.StatusGone
	nextBody = `{"reason":"Unregistered"}`
	mu.Unlock()
	res, err = sender.Send(t.Context(), RelayRequest{
		Token:    tok,
		PushType: PushTypeAlert,
		Alert:    &AlertData{Title: "Duomu", Body: "gone"},
	})
	if err == nil || res.OK || !res.Unregister || res.Status != http.StatusGone || res.Reason != "Unregistered" {
		t.Fatalf("gone send = %+v, err=%v", res, err)
	}

	// 4. Disallowed bundle_id rejected with 403 before hitting Apple.
	res, err = sender.Send(t.Context(), RelayRequest{
		Token:    tok,
		BundleID: "com.other.app",
		PushType: PushTypeAlert,
		Alert:    &AlertData{Title: "Duomu", Body: "blocked"},
	})
	if err == nil || res.Status != http.StatusForbidden {
		t.Fatalf("disallowed bundle = %+v, err=%v", res, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("captured %d requests, want 3", len(got))
	}
	if got[0].headers.Get("apns-topic") != "site.taoai.duomu" || got[0].headers.Get("apns-push-type") != "alert" || got[0].headers.Get("apns-collapse-id") != "d:e1" {
		t.Fatalf("alert headers = %v", got[0].headers)
	}
	if got[1].headers.Get("apns-topic") != "site.taoai.duomu.dev.push-type.liveactivity" || got[1].headers.Get("apns-push-type") != "liveactivity" {
		t.Fatalf("live headers = %v", got[1].headers)
	}
	aps := got[1].body["aps"].(map[string]any)
	if aps["event"] != "start" || aps["attributes-type"] != "DuomuCore.DuomuActivityAttributes" {
		t.Fatalf("live aps = %+v", aps)
	}
}

func TestHMACSigningVerification(t *testing.T) {
	now := time.Unix(1770000100, 0)
	body := []byte(`{"push_type":"alert"}`)
	sig := SignRelayBody("topsecret", now.Unix(), body)
	if err := VerifyRelayBody("topsecret", "1770000100", sig, body, now); err != nil {
		t.Fatalf("valid sig rejected: %v", err)
	}
	if err := VerifyRelayBody("topsecret", "1770000100", "sha256=deadbeef", body, now); err == nil {
		t.Fatal("bad sig accepted")
	}
	if err := VerifyRelayBody("topsecret", "1769990000", sig, body, now); err == nil {
		t.Fatal("expired timestamp accepted")
	}
}

func TestDirectSenderRedactsTokenOnUpstreamFailure(t *testing.T) {
	_, pemBytes := testP8Key(t)
	signer, err := NewTokenSigner(pemBytes, "KEY1234567", "TEAM123456")
	if err != nil {
		t.Fatal(err)
	}
	// Start and immediately close a server to force a real connection-refused *url.Error.
	closedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedClient := closedSrv.Client()
	closedSrv.Close()

	sender, err := NewDirectSender(signer, "site.taoai.duomu", nil)
	if err != nil {
		t.Fatal(err)
	}
	sender.Client = closedClient
	sender.ProdEndpoint = closedURL

	secretTok := "deadbeef0123456789abcdef0123456789abcdef0123456789abcdef01234567"
	res, sendErr := sender.Send(t.Context(), RelayRequest{
		Token:    secretTok,
		PushType: PushTypeAlert,
		Alert:    &AlertData{Title: "Duomu", Body: "test"},
	})
	if sendErr == nil || res.OK || res.Status != http.StatusBadGateway {
		t.Fatalf("expected 502 error, got res=%+v err=%v", res, sendErr)
	}
	if strings.Contains(res.Error, secretTok) || strings.Contains(sendErr.Error(), secretTok) || strings.Contains(res.Error, "/3/device/") {
		t.Fatalf("APNs token leaked in error: res.Error=%q err=%q", res.Error, sendErr.Error())
	}
}

func TestBuildApplePayloadLiveStateZeroProgressPreservedAndUnknownOmitted(t *testing.T) {
	now := time.Unix(1770000100, 0)
	tok := strings.Repeat("ab", 32)

	// 1. Measured 0/5 progress MUST keep "progress_completed":0 and "progress_total":5.
	stZero := LiveState{
		Kind:      "running",
		Title:     "流水线",
		Running:   1,
		UpdatedAt: now.Unix(),
	}
	stZero.SetProgress(0, 5)
	_, payload, err := BuildApplePayload(RelayRequest{
		Token:    tok,
		PushType: PushTypeLiveActivity,
		Live: &LiveData{
			Event:        LiveEventUpdate,
			ContentState: stZero,
		},
	}, now)
	if err != nil {
		t.Fatalf("BuildApplePayload(0/5): %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(payload, &root); err != nil {
		t.Fatal(err)
	}
	cs := root["aps"].(map[string]any)["content-state"].(map[string]any)
	pc, okPC := cs["progress_completed"]
	pt, okPT := cs["progress_total"]
	if !okPC || !okPT || pc.(float64) != 0 || pt.(float64) != 5 {
		t.Fatalf("0/5 progress must preserve progress_completed=0 and progress_total=5, got %s", string(payload))
	}

	// 2. Unknown progress omits both fields.
	stUnknown := LiveState{
		Kind:      "running",
		Title:     "无进度",
		Running:   1,
		UpdatedAt: now.Unix(),
	}
	_, payload2, err := BuildApplePayload(RelayRequest{
		Token:    tok,
		PushType: PushTypeLiveActivity,
		Live: &LiveData{
			Event:        LiveEventUpdate,
			ContentState: stUnknown,
		},
	}, now)
	if err != nil {
		t.Fatalf("BuildApplePayload(unknown): %v", err)
	}
	var root2 map[string]any
	if err := json.Unmarshal(payload2, &root2); err != nil {
		t.Fatal(err)
	}
	cs2 := root2["aps"].(map[string]any)["content-state"].(map[string]any)
	if _, ok := cs2["progress_completed"]; ok {
		t.Fatalf("unknown progress must omit progress_completed, got %s", string(payload2))
	}
	if _, ok := cs2["progress_total"]; ok {
		t.Fatalf("unknown progress must omit progress_total, got %s", string(payload2))
	}
}
