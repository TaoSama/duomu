package duomu

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

type fakeAPNSRelay struct {
	t      *testing.T
	srv    *httptest.Server
	secret string
	token  string

	mu       sync.Mutex
	reqs     []apns.RelayRequest
	headers  []http.Header
	nextCode int
	nextRes  *apns.RelayResponse
}

func newFakeAPNSRelay(t *testing.T, bearerToken, hmacSecret string) *fakeAPNSRelay {
	t.Helper()
	fr := &fakeAPNSRelay{t: t, token: bearerToken, secret: hmacSecret, nextCode: http.StatusOK}
	fr.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if fr.token != "" && r.Header.Get("Authorization") != "Bearer "+fr.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if fr.secret != "" {
			if err := apns.VerifyRelayBody(fr.secret, r.Header.Get(apns.HeaderTimestamp), r.Header.Get(apns.HeaderSignature), raw, time.Now()); err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		var req apns.RelayRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fr.mu.Lock()
		fr.reqs = append(fr.reqs, req)
		fr.headers = append(fr.headers, r.Header.Clone())
		code := fr.nextCode
		custom := fr.nextRes
		fr.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if custom != nil {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(custom)
			return
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(apns.RelayResponse{
			OK:     code == http.StatusOK,
			Status: code,
			APNSID: "relay-apns-1",
		})
	}))
	t.Cleanup(fr.srv.Close)
	return fr
}

func (fr *fakeAPNSRelay) take() []apns.RelayRequest {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	out := fr.reqs
	fr.reqs = nil
	return out
}

func (fr *fakeAPNSRelay) wait(n int) []apns.RelayRequest {
	fr.t.Helper()
	var out []apns.RelayRequest
	for until := time.Now().Add(5 * time.Second); len(out) < n && time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		out = append(out, fr.take()...)
	}
	if len(out) != n {
		fr.t.Fatalf("want %d apns requests, got %d: %+v", n, len(out), out)
	}
	return out
}

func withAPNSRelay(t *testing.T, sp *Super, bearer, secret string) *fakeAPNSRelay {
	t.Helper()
	fr := newFakeAPNSRelay(t, bearer, secret)
	t.Setenv("COLLIE_APNS_RELAY", fr.srv.URL)
	t.Setenv("COLLIE_APNS_RELAY_TOKEN", bearer)
	t.Setenv("COLLIE_APNS_RELAY_SECRET", secret)
	ap, err := newAPNSPush(sp.db, apnsHubID("test-hub-key"))
	if err != nil {
		t.Fatal(err)
	}
	if sp.s != nil {
		ap.authCheck = sp.s.deviceActive
	}
	sp.apns = ap
	return fr
}

func TestAPNSStoreAndDeviceCascade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLLIE_APNS_RELAY", "https://relay.example/v1/apns")
	ap, err := newAPNSPush(db, "hub1")
	if err != nil {
		t.Fatal(err)
	}
	devTok := strings.Repeat("aa", 32)
	startTok := strings.Repeat("bb", 64)
	updateTok := strings.Repeat("cc", 64)

	ap.mu.Lock()
	r := &apnsReg{
		ID:                       "iphone-1",
		Device:                   "iphone-1",
		DeviceToken:              devTok,
		ActivityPushToStartToken: startTok,
		ActivityUpdateToken:      updateTok,
		Environment:              apns.EnvProduction,
		LiveActivityEnabled:      true,
		AlertsEnabled:            true,
		CreatedAt:                time.Now(),
		UpdatedAt:                time.Now(),
		LastHeartbeatAt:          time.Now(),
	}
	if err := ap.saveLocked(r); err != nil {
		t.Fatal(err)
	}
	ap.regs[r.ID] = r
	ap.mu.Unlock()
	db.Close()

	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	again, err := newAPNSPush(db, "hub1")
	if err != nil {
		t.Fatal(err)
	}
	got := again.get("iphone-1")
	if got == nil || got.DeviceToken != devTok || got.ActivityPushToStartToken != startTok || got.ActivityUpdateToken != updateTok {
		t.Fatalf("restored reg = %+v", got)
	}
	again.dropDevice("iphone-1")
	if again.get("iphone-1") != nil || again.hasAlert() || again.hasLiveActivity() {
		t.Fatal("dropDevice did not clear apns registration")
	}
	var count int
	_ = db.QueryRow(`SELECT COUNT(*) FROM apns_tokens`).Scan(&count)
	if count != 0 {
		t.Fatalf("left %d rows in apns_tokens", count)
	}
}

func TestAPNSAPILifecycleAndConcurrency(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master-secret")
	fr := withAPNSRelay(t, sp, "relay-tok", "relay-hmac")
	routes := sp.s.Routes()

	// Pair two separate iOS devices.
	codeA, _ := sp.s.auths.newCode("browser")
	devA, tokA, err := sp.s.auths.redeem(codeA, "browser", "iPhone A", "ios")
	if err != nil {
		t.Fatal(err)
	}
	codeB, _ := sp.s.auths.newCode("browser")
	_, tokB, err := sp.s.auths.redeem(codeB, "browser", "iPhone B", "ios")
	if err != nil {
		t.Fatal(err)
	}

	call := func(tok, method, path string, body any) (int, map[string]any) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rd)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Unauthenticated rejected.
	if code, _ := call("", http.MethodGet, "/api/push/apns", nil); code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /api/push/apns = %d", code)
	}

	// Initial status unregistered.
	if code, out := call(tokA, http.MethodGet, "/api/push/apns", nil); code != 200 || out["registered"] != false || out["mode"] != apnsModeRelay {
		t.Fatalf("initial status = %d %+v", code, out)
	}

	// Heartbeat before registration returns 404.
	if code, _ := call(tokA, http.MethodPost, "/api/push/apns/heartbeat", map[string]any{}); code != 404 {
		t.Fatalf("heartbeat before register = %d", code)
	}

	// Invalid token rejected.
	if code, _ := call(tokA, http.MethodPost, "/api/push/apns/register", map[string]any{"device_token": "not-hex"}); code != 400 {
		t.Fatalf("bad token = %d", code)
	}

	// Register device token first, then partial update with Live Activity tokens.
	devTokA := strings.Repeat("1a", 32)
	startTokA := strings.Repeat("2b", 64)
	updateTokA := strings.Repeat("3c", 64)
	if code, out := call(tokA, http.MethodPost, "/api/push/apns/register", map[string]any{
		"device_token": devTokA,
		"environment":  "sandbox",
		"bundle_id":    "site.taoai.duomu.dev",
	}); code != 200 || out["registered"] != true {
		t.Fatalf("register alert = %d %+v", code, out)
	}
	if code, _ := call(tokA, http.MethodPost, "/api/push/apns/register", map[string]any{
		"activity_push_to_start_token": startTokA,
		"activity_update_token":        updateTokA,
		"activity_id":                  "act-1",
	}); code != 200 {
		t.Fatalf("register activity = %d", code)
	}

	// Status shows all 3 tokens preserved.
	if code, out := call(tokA, http.MethodGet, "/api/push/apns", nil); code != 200 ||
		out["has_device_token"] != true || out["has_push_to_start_token"] != true || out["has_activity_update_token"] != true ||
		out["environment"] != "sandbox" || out["activity_id"] != "act-1" {
		t.Fatalf("status after partial register = %d %+v", code, out)
	}

	// Heartbeat updates last_seen cleanly.
	if code, out := call(tokA, http.MethodPost, "/api/push/apns/heartbeat", map[string]any{}); code != 200 || out["ok"] != true {
		t.Fatalf("heartbeat = %d %+v", code, out)
	}

	// Test alert & Live Activity push verify HMAC + Bearer + Hub-ID headers on relay.
	if code, out := call(tokA, http.MethodPost, "/api/push/apns/test", map[string]any{"kind": "alert"}); code != 200 || out["ok"] != true {
		t.Fatalf("test alert = %d %+v", code, out)
	}
	if code, out := call(tokA, http.MethodPost, "/api/push/apns/test", map[string]any{"kind": "live_activity"}); code != 200 || out["ok"] != true {
		t.Fatalf("test live = %d %+v", code, out)
	}
	reqs := fr.take()
	if len(reqs) != 2 || reqs[0].PushType != apns.PushTypeAlert || reqs[1].PushType != apns.PushTypeLiveActivity {
		t.Fatalf("relay received = %+v", reqs)
	}
	fr.mu.Lock()
	hubHdr := fr.headers[0].Get(apns.HeaderHubID)
	fr.mu.Unlock()
	if hubHdr == "" {
		t.Fatal("missing X-Duomu-Hub-ID header on relay request")
	}

	// Device B unregistering does NOT affect Device A.
	if code, _ := call(tokB, http.MethodPost, "/api/push/apns/unregister", map[string]any{}); code != 200 {
		t.Fatalf("device B unregister = %d", code)
	}
	if sp.apns.get(devA.ID) == nil {
		t.Fatal("device B unregister removed device A")
	}

	// Activity-only unregister preserves device_token.
	if code, _ := call(tokA, http.MethodPost, "/api/push/apns/unregister", map[string]any{"activity_only": true}); code != 200 {
		t.Fatalf("activity_only unregister = %d", code)
	}
	regA := sp.apns.get(devA.ID)
	if regA == nil || regA.DeviceToken != devTokA || regA.ActivityUpdateToken != "" || regA.ActivityPushToStartToken != "" {
		t.Fatalf("after activity_only unregister = %+v", regA)
	}

	// Concurrent heartbeats, registrations, and broadcasts must be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			call(tokA, http.MethodPost, "/api/push/apns/heartbeat", map[string]any{})
			sp.apns.broadcastAlerts(t.Context(), []pushNote{{Title: pushTitle, Body: "concurrent", Tag: "c"}})
		}(i)
	}
	wg.Wait()

	// Deleting paired device cascades to APNs tokens.
	if code, _ := call("master-secret", http.MethodPost, "/api/devices/"+devA.ID+"/delete", nil); code != 200 {
		t.Fatalf("delete device = %d", code)
	}
	if sp.apns.get(devA.ID) != nil {
		t.Fatal("deleteDevice did not drop apns registration")
	}
}

func TestAPNSDecisionCompletionLiveActivityAnd410Prune(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	// Zero Web Push subscriptions: APNs alone must drive notifications!
	fr := withAPNSRelay(t, sp, "", "")
	now := time.Unix(1770001000, 0)
	sp.apns.nowFn = func() time.Time { return now }

	devTok := strings.Repeat("aa", 32)
	startTok := strings.Repeat("bb", 64)
	updateTok := strings.Repeat("cc", 64)

	sp.apns.mu.Lock()
	sp.apns.regs["ios-1"] = &apnsReg{
		ID:                       "ios-1",
		Device:                   "ios-1",
		DeviceToken:              devTok,
		ActivityPushToStartToken: startTok,
		Environment:              apns.EnvProduction,
		PrivacyLockscreen:        true,
		LiveActivityEnabled:      true,
		AlertsEnabled:            true,
	}
	sp.apns.mu.Unlock()

	// 1. New --check decision triggers APNs alert (redacted due to privacy_lockscreen) and Live Activity push-to-start.
	sp.mu.Lock()
	decEntry := sp.addEntryReplyLocked("collie", mainThread, "审批生产发布？", "", "", nil, nil, true)
	sp.mu.Unlock()
	sp.notifyAt = time.Time{}
	sp.sendNotifications()

	got := fr.wait(1)
	if got[0].PushType != apns.PushTypeAlert || got[0].Alert.Hash != "#/d/"+decEntry.ID {
		t.Fatalf("decision alert = %+v", got[0])
	}
	if strings.Contains(got[0].Alert.Body, "审批生产发布") {
		t.Fatalf("privacy_lockscreen leaked text in alert body: %q", got[0].Alert.Body)
	}

	// Sync Live Activity -> sends push-to-start because update token isn't registered yet.
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	if got[0].PushType != apns.PushTypeLiveActivity || got[0].Live.Event != apns.LiveEventStart ||
		got[0].Token != startTok || got[0].Live.AttributesType != "DuomuCore.DuomuActivityAttributes" ||
		got[0].Live.ContentState.Kind != "decision" ||
		got[0].Live.ContentState.Decisions != 1 || !got[0].Live.ContentState.Privacy ||
		got[0].Live.ContentState.Title != "" || got[0].Live.StaleDate != now.Add(apnsLiveFreshness).Unix() {
		t.Fatalf("live start = %+v", got[0])
	}

	// 2. Worker completion triggers APNs alert.
	sp.mu.Lock()
	sp.addEntryLocked("event", mainThread, "worker-a 完成了一轮", "worker-a", "done")
	sp.mu.Unlock()
	sp.notifyAt = time.Time{}
	sp.sendNotifications()
	got = fr.wait(1)
	if got[0].PushType != apns.PushTypeAlert || got[0].Alert.Tag != "done:worker-a" {
		t.Fatalf("completion alert = %+v", got[0])
	}

	// 3. App registers active Live Activity update token; dismissing decision transitions active -> idle and sends end!
	sp.apns.mu.Lock()
	sp.apns.regs["ios-1"].ActivityUpdateToken = updateTok
	sp.apns.regs["ios-1"].PrivacyLockscreen = false
	sp.apns.mu.Unlock()

	sp.mu.Lock()
	sp.st.Dismissed[decEntry.ID] = true
	sp.mu.Unlock()
	now = now.Add(10 * time.Second)
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	if got[0].PushType != apns.PushTypeLiveActivity || got[0].Live.Event != apns.LiveEventEnd ||
		got[0].Token != updateTok || got[0].Live.DismissalDate != now.Unix() {
		t.Fatalf("live end = %+v", got[0])
	}
	// After successful end, update token is cleared while device + start tokens stay intact.
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		if r := sp.apns.get("ios-1"); r != nil && r.ActivityUpdateToken == "" {
			break
		}
	}
	r := sp.apns.get("ios-1")
	if r == nil || r.ActivityUpdateToken != "" || r.DeviceToken != devTok || r.ActivityPushToStartToken != startTok {
		t.Fatalf("tokens after live end = %+v", r)
	}

	// 4. 410 Unregistered on alert token prunes ONLY device_token, preserving push_to_start_token.
	fr.mu.Lock()
	fr.nextCode = http.StatusGone
	fr.nextRes = &apns.RelayResponse{OK: false, Status: http.StatusGone, Reason: "Unregistered", Unregister: true}
	fr.mu.Unlock()
	_ = sp.apns.deliverAlert(t.Context(), *r, pushNote{Title: pushTitle, Body: "x", Tag: "t"})
	r = sp.apns.get("ios-1")
	if r == nil || r.DeviceToken != "" || r.ActivityPushToStartToken != startTok {
		t.Fatalf("tokens after 410 alert prune = %+v", r)
	}
}

func TestAPNSModesDisabledAndDirect(t *testing.T) {
	// Disabled mode.
	t.Setenv("COLLIE_APNS_RELAY", "off")
	apOff, err := newAPNSPush(nil, "hub")
	if err != nil || apOff.enabled() || apOff.mode != apnsModeDisabled {
		t.Fatalf("disabled mode = %+v err=%v", apOff, err)
	}

	// Direct mode with ephemeral P-256 .p8 key.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	const customBundle = "org.example.duomu"
	topics := make(chan string, 3)
	apple := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		topics <- r.Header.Get("apns-topic")
		w.WriteHeader(http.StatusOK)
	}))
	defer apple.Close()

	t.Setenv("COLLIE_APNS_RELAY", "")
	t.Setenv("COLLIE_APNS_KEY_PEM", pemStr)
	t.Setenv("COLLIE_APNS_KEY_ID", "KEY1234567")
	t.Setenv("COLLIE_APNS_TEAM_ID", "TEAM123456")
	t.Setenv("DUOMU_APNS_BUNDLE_ID", customBundle)
	t.Setenv("DUOMU_APNS_ALLOWED_BUNDLE_IDS", "org.example.duomu.dev")

	apDirect, err := newAPNSPush(nil, "hub")
	if err != nil || apDirect.mode != apnsModeDirect || apDirect.direct == nil {
		t.Fatalf("direct mode = %+v err=%v", apDirect, err)
	}
	apDirect.direct.Client = apple.Client()
	apDirect.direct.ProdEndpoint = apple.URL

	reg := apnsReg{
		ID:            "dev1",
		DeviceToken:   strings.Repeat("ef", 32),
		Environment:   apns.EnvProduction,
		AlertsEnabled: true,
	}
	apDirect.mu.Lock()
	apDirect.regs[reg.ID] = &reg
	apDirect.mu.Unlock()
	if err := apDirect.deliverAlert(t.Context(), reg, pushNote{Title: pushTitle, Body: "direct ok", Tag: "d1"}); err != nil {
		t.Fatalf("direct deliver = %v", err)
	}
	if got := <-topics; got != customBundle {
		t.Fatalf("default topic = %q, want %q", got, customBundle)
	}
	for _, bundle := range []string{customBundle, "org.example.duomu.dev"} {
		_, err := apDirect.sendEnvelope(t.Context(), apns.RelayRequest{
			Token: reg.DeviceToken, Environment: apns.EnvProduction, BundleID: bundle,
			PushType: apns.PushTypeAlert, Alert: &apns.AlertData{Title: "Test"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := <-topics; got != bundle {
			t.Fatalf("explicit topic = %q, want %q", got, bundle)
		}
	}
}

// P0-1 regression: APNs never sends raw Entry.Text (completion, error, decision, remind, or live summary) to third-party relays.
func TestAPNSNeverLeaksRawEntryText(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	fr := withAPNSRelay(t, sp, "", "")
	devTok := strings.Repeat("a1", 32)
	startTok := strings.Repeat("b2", 64)
	sp.apns.mu.Lock()
	sp.apns.regs["ios-raw"] = &apnsReg{
		ID:                       "ios-raw",
		Device:                   "ios-raw",
		DeviceToken:              devTok,
		ActivityPushToStartToken: startTok,
		Environment:              apns.EnvProduction,
		PrivacyLockscreen:        false, // default false must still NOT leak raw task body text!
		LiveActivityEnabled:      true,
		AlertsEnabled:            true,
	}
	sp.apns.mu.Unlock()

	secrets := []string{
		"SECRET_COMPLETION_BODY_901",
		"SECRET_ERROR_STACK_902",
		"SECRET_CHECK_PROMPT_903",
		"SECRET_REMIND_DETAIL_904",
	}

	sp.mu.Lock()
	sp.addEntryLocked("event", mainThread, "worker-pay 完成："+secrets[0], "worker-pay", "done")
	sp.addEntryLocked("event", mainThread, "worker-pay 失败："+secrets[1], "worker-pay", "error")
	sp.addEntryReplyLocked("collie", mainThread, "审批正文："+secrets[2], "", "", nil, nil, true)
	sp.addEntryLocked("collie", mainThread, "汇总提醒："+secrets[3], "e3", toneRemind)
	sp.mu.Unlock()

	sp.notifyAt = time.Time{}
	sp.sendNotifications()
	alerts := fr.wait(4)
	sp.syncAPNSLiveActivity()
	live := fr.wait(1)

	all := append(alerts, live...)
	rawJSON, _ := json.Marshal(all)
	payloadStr := string(rawJSON)
	for _, secret := range secrets {
		if strings.Contains(payloadStr, secret) {
			t.Fatalf("APNs payload leaked raw Entry.Text marker %q:\n%s", secret, payloadStr)
		}
	}
}

// P0-2 regression: upstream connection failure never leaks APNs token in Hub diagnostics or logs.
func TestAPNSTokenRedactedInErrorsAndLogs(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	closedApple := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedApple.URL
	closedClient := closedApple.Client()
	closedApple.Close()

	t.Setenv("COLLIE_APNS_RELAY", "")
	t.Setenv("COLLIE_APNS_KEY_PEM", pemStr)
	t.Setenv("COLLIE_APNS_KEY_ID", "KEY1234567")
	t.Setenv("COLLIE_APNS_TEAM_ID", "TEAM123456")
	t.Setenv("COLLIE_APNS_BUNDLE_ID", "site.taoai.duomu")

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	ap, err := newAPNSPush(sp.db, "hub-redaction")
	if err != nil {
		t.Fatal(err)
	}
	ap.direct.Client = closedClient
	ap.direct.ProdEndpoint = closedURL
	sp.apns = ap

	secretTok := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	sp.apns.mu.Lock()
	sp.apns.regs["ios-log"] = &apnsReg{
		ID:            "ios-log",
		Device:        "ios-log",
		DeviceToken:   secretTok,
		Environment:   apns.EnvProduction,
		AlertsEnabled: true,
	}
	sp.apns.mu.Unlock()

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	sp.apns.broadcastAlerts(t.Context(), []pushNote{{Title: pushTitle, Body: "ping", Tag: "t1"}})
	last := sp.apns.lastResult("ios-log")
	if last == nil || last.Error == "" {
		t.Fatalf("expected recorded failure result, got %+v", last)
	}
	if strings.Contains(last.Error, secretTok) || strings.Contains(last.Error, "/3/device/") {
		t.Fatalf("Hub lastResult leaked APNs token: %q", last.Error)
	}
	if strings.Contains(logBuf.String(), secretTok) || strings.Contains(logBuf.String(), "/3/device/") {
		t.Fatalf("Hub logs leaked APNs token: %q", logBuf.String())
	}
}

// P1-1 regression: transient 503 recovery, late-registering 2nd device, idle Hub restart end, 5m refresh, and 8h cap renewal.
func TestAPNSLiveActivityRecoveryLateDeviceIdleEndAndRenewal(t *testing.T) {
	defer func(b time.Duration) { apnsLiveRetryBase = b }(apnsLiveRetryBase)
	apnsLiveRetryBase = 5 * time.Second

	waitIdle := func(ap *apnsPush) {
		for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
			ap.mu.Lock()
			busy := ap.liveSyncing
			ap.mu.Unlock()
			if !busy {
				return
			}
		}
		t.Fatal("liveSyncing did not settle")
	}

	// Subtest A: 503 failure recovery + late-joining 2nd device on unchanged decision.
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	fr := withAPNSRelay(t, sp, "", "")
	now := time.Unix(1770010000, 0)
	sp.apns.nowFn = func() time.Time { return now }

	upd1 := strings.Repeat("11", 64)
	start1 := strings.Repeat("12", 64)
	upd2 := strings.Repeat("22", 64)

	sp.apns.mu.Lock()
	sp.apns.regs["dev1"] = &apnsReg{
		ID:                       "dev1",
		Device:                   "dev1",
		ActivityPushToStartToken: start1,
		ActivityUpdateToken:      upd1,
		ActivityStartedAt:        now,
		Environment:              apns.EnvProduction,
		LiveActivityEnabled:      true,
	}
	sp.apns.mu.Unlock()

	sp.mu.Lock()
	sp.addEntryReplyLocked("collie", mainThread, "持续审批", "", "", nil, nil, true)
	sp.mu.Unlock()

	// 1. Relay returns 503 on first attempt.
	fr.mu.Lock()
	fr.nextCode = http.StatusServiceUnavailable
	fr.nextRes = &apns.RelayResponse{OK: false, Status: http.StatusServiceUnavailable, Error: "unavailable"}
	fr.mu.Unlock()
	sp.syncAPNSLiveActivity()
	fr.wait(1)
	waitIdle(sp.apns)

	// 2. Relay recovers AND dev2 registers while decision stays unchanged.
	fr.mu.Lock()
	fr.nextCode = http.StatusOK
	fr.nextRes = nil
	fr.mu.Unlock()
	sp.apns.mu.Lock()
	sp.apns.regs["dev2"] = &apnsReg{
		ID:                  "dev2",
		Device:              "dev2",
		ActivityUpdateToken: upd2,
		ActivityStartedAt:   now,
		Environment:         apns.EnvProduction,
		LiveActivityEnabled: true,
	}
	sp.apns.mu.Unlock()

	now = now.Add(6 * time.Second) // past 5s retry backoff
	sp.syncAPNSLiveActivity()
	got := fr.wait(2)
	waitIdle(sp.apns)
	seenToks := map[string]bool{got[0].Token: true, got[1].Token: true}
	if !seenToks[upd1] || !seenToks[upd2] {
		t.Fatalf("expected delivery to recovered dev1 and new dev2, got %+v", got)
	}

	// 3. After 5m10s with unchanged state, freshness refresh sends update extending stale_date.
	now = now.Add(apnsLiveRefreshInterval + 10*time.Second)
	sp.syncAPNSLiveActivity()
	got = fr.wait(2)
	waitIdle(sp.apns)
	if got[0].Live.Event != apns.LiveEventUpdate || got[0].Live.StaleDate != now.Add(apnsLiveFreshness).Unix() {
		t.Fatalf("expected freshness refresh update, got %+v", got[0])
	}

	// 4. Past 7h30m cap on dev1 (which also has push-to-start), Hub ends aging activity then starts a fresh one.
	now = now.Add(apnsLiveMaxAge)
	sp.syncAPNSLiveActivity()
	got = fr.wait(2) // dev1 gets end (aging), dev2 gets refresh update (no start token)
	waitIdle(sp.apns)
	var dev1Ended bool
	for _, r := range got {
		if r.Token == upd1 && r.Live.Event == apns.LiveEventEnd {
			dev1Ended = true
		}
	}
	if !dev1Ended {
		t.Fatalf("expected aging dev1 activity to end before 8h cap, got %+v", got)
	}
	now = now.Add(5 * time.Second)
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	waitIdle(sp.apns)
	if got[0].Token != start1 || got[0].Live.Event != apns.LiveEventStart {
		t.Fatalf("expected push-to-start renewal on dev1 after end, got %+v", got[0])
	}

	// Subtest B: Idle Hub restart with pre-existing ActivityUpdateToken in SQLite still sends end.
	spIdle := newRouterTestSuper(t, newFakeHerdr(t))
	frIdle := withAPNSRelay(t, spIdle, "", "")
	staleUpd := strings.Repeat("99", 64)
	spIdle.apns.mu.Lock()
	spIdle.apns.regs["restarted"] = &apnsReg{
		ID:                  "restarted",
		Device:              "restarted",
		ActivityUpdateToken: staleUpd,
		Environment:         apns.EnvProduction,
		LiveActivityEnabled: true,
	}
	spIdle.apns.mu.Unlock()
	spIdle.syncAPNSLiveActivity()
	gotEnd := frIdle.wait(1)
	waitIdle(spIdle.apns)
	if gotEnd[0].Token != staleUpd || gotEnd[0].Live.Event != apns.LiveEventEnd {
		t.Fatalf("idle Hub after restart failed to end pre-existing activity: %+v", gotEnd[0])
	}
}

// P1-2 regression: concurrent Worker mutations (like stop) while building & syncing Live Activity must be race-free.
func TestAPNSLiveStateConcurrentWorkerMutationsRace(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	_ = withAPNSRelay(t, sp, "", "")
	sp.mu.Lock()
	w := &Worker{Name: "w-race", Kind: "claude", Thread: mainThread, PaneID: "p-race", Status: "working", CreatedAt: time.Now()}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	sp.apns.mu.Lock()
	sp.apns.regs["ios-race"] = &apnsReg{
		ID:                  "ios-race",
		Device:              "ios-race",
		ActivityUpdateToken: strings.Repeat("77", 64),
		Environment:         apns.EnvProduction,
		LiveActivityEnabled: true,
	}
	sp.apns.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			sp.mu.Lock()
			if i%2 == 0 {
				w.Status = "stalled"
			} else {
				w.Status = "working"
			}
			w.ReportAt = time.Now()
			sp.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_ = sp.buildAPNSLiveState(time.Now())
		}
	}()
	wg.Wait()
}

// P1-3 regression: LiveState JSON aligns 1:1 with Swift DuomuLiveContentState + LiveNoticePolicy (progress, completed, can_acknowledge, 15m anomaly window).
func TestAPNSLiveStateSwiftContractAlignment(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	_ = withAPNSRelay(t, sp, "", "")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	writeTaskProjectFixture(t, sp, "tasks/active.md", "# Active")
	total := 5
	sp.mu.Lock()
	// Completed worker today + active leader with measured progress (3/5) + pure --check decision.
	sp.st.Workers["done-today"] = &Worker{Name: "done-today", Ended: true, EndedAt: now.Add(-10 * time.Minute), Status: "done"}
	sp.st.Workers["done-yesterday"] = &Worker{Name: "done-yesterday", Ended: true, EndedAt: now.Add(-30 * time.Hour), Status: "done"}
	sp.st.Workers["run-1"] = &Worker{Name: "run-1", Status: "working", CreatedAt: now.Add(-2 * time.Minute), ReportAt: now}
	sp.leaders.runs = map[string]leaderRun{
		"lead-1": {
			ID:      "lead-1",
			Title:   "发布流水线",
			State:   "running",
			Created: now.Add(-5 * time.Minute),
			Progress: leaderProgress{
				State:    "observed",
				Observed: now,
				Runs: []leaderWorkflowProgress{
					{Run: "wf_1", State: "running", Started: 4, Completed: 3, Failed: 0, Total: &total},
				},
			},
		},
	}
	checkEntry := sp.addEntryReplyLocked("collie", mainThread, "发布审批", "", "", nil, nil, true)
	sp.mu.Unlock()

	st := sp.buildAPNSLiveState(now)
	if st.Kind != "decision" || st.DecisionID != checkEntry.ID || !st.CanAcknowledge ||
		st.Completed != 0 || st.ProgressCompleted == nil || *st.ProgressCompleted != 3 || st.ProgressTotal == nil || *st.ProgressTotal != 5 || st.Running != 1 {
		t.Fatalf("unexpected LiveState for check+progress: %+v", st)
	}
	// Verify JSON wire keys match Swift DuomuLiveContentState.CodingKeys.
	b, _ := json.Marshal(st)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, key := range []string{"kind", "decisions", "sessions", "anomalies", "running", "completed", "progress_completed", "progress_total", "updated_at", "decision_id", "can_acknowledge"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing expected Swift JSON key %q in %s", key, string(b))
		}
	}

	// Dismiss decision and add an anomaly worker: observed at now, exclusive for 15 minutes, then yields to newer running work!
	sp.mu.Lock()
	sp.st.Dismissed[checkEntry.ID] = true
	sp.st.Workers["bad-1"] = &Worker{Name: "bad-1", Status: "stalled", CreatedAt: now, ReportAt: now}
	sp.mu.Unlock()

	if stFirst := sp.buildAPNSLiveState(now); stFirst.Kind != "anomaly" || stFirst.Anomalies != 1 {
		t.Fatalf("on anomaly entry want anomaly, got %+v", stFirst)
	}
	stWithin := sp.buildAPNSLiveState(now.Add(10 * time.Minute))
	if stWithin.Kind != "anomaly" || stWithin.Anomalies != 1 {
		t.Fatalf("within 15m exclusive window want anomaly, got %+v", stWithin)
	}

	// Past 15m window with newer running worker update -> yields primary to "running", keeps Anomalies=1!
	later := now.Add(16 * time.Minute)
	sp.mu.Lock()
	sp.st.Workers["run-1"].ReportAt = later
	sp.mu.Unlock()

	stAfter := sp.buildAPNSLiveState(later)
	if stAfter.Kind != "running" || stAfter.Anomalies != 1 || stAfter.ProgressCompleted == nil || *stAfter.ProgressCompleted != 3 || stAfter.ProgressTotal == nil || *stAfter.ProgressTotal != 5 {
		t.Fatalf("past 15m window with newer running work want running + anomalies=1 + progress 3/5, got %+v", stAfter)
	}
}

func waitAPNSLiveIdle(t *testing.T, ap *apnsPush) {
	t.Helper()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		ap.mu.Lock()
		busy := ap.liveSyncing
		ap.mu.Unlock()
		if !busy {
			return
		}
	}
	t.Fatal("liveSyncing did not settle")
}

// r2 P0-1 regression: master-token mode uses opaque hashed reg IDs and never leaks raw tokens in logs or DB IDs.
func TestAPNSMasterModeNeverLogsRawToken(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master-secret")
	fr := withAPNSRelay(t, sp, "", "")
	routes := sp.s.Routes()

	devTok := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	startTok := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	updateTok := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	// Register in master-token mode via HTTP.
	body, _ := json.Marshal(map[string]any{
		"device_token":                 devTok,
		"activity_push_to_start_token": startTok,
		"activity_update_token":        updateTok,
		"activity_id":                  "act-master",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer master-secret")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("master register = %d %s", rec.Code, rec.Body.String())
	}

	// Verify stored registration ID (memory & SQLite) does not contain raw token.
	wantID := apnsMasterRegID(devTok)
	if strings.Contains(wantID, devTok) || strings.HasPrefix(wantID, "master:") {
		t.Fatalf("unsafe master reg ID %q", wantID)
	}
	if sp.apns.get(wantID) == nil {
		t.Fatalf("master reg not stored under hashed ID %q", wantID)
	}
	var dbID string
	if err := sp.db.QueryRow(`SELECT id FROM apns_tokens LIMIT 1`).Scan(&dbID); err != nil {
		t.Fatalf("query apns_tokens: %v", err)
	}
	if dbID != wantID || strings.Contains(dbID, devTok) {
		t.Fatalf("db id = %q, want %q without raw token", dbID, wantID)
	}

	// Capture logs across upstream 502 failure, 410 pruning, and live failure.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	fr.mu.Lock()
	fr.nextCode = http.StatusBadGateway
	fr.nextRes = &apns.RelayResponse{OK: false, Status: 502, Error: "upstream failed for " + devTok}
	fr.mu.Unlock()
	sp.apns.broadcastAlerts(t.Context(), []pushNote{{Title: pushTitle, Body: "ping", Tag: "m1"}})

	// Trigger live failure + 410 Gone pruning on master reg.
	fr.mu.Lock()
	fr.nextCode = http.StatusGone
	fr.nextRes = &apns.RelayResponse{OK: false, Status: 410, Reason: "Unregistered", Unregister: true}
	fr.mu.Unlock()
	sp.mu.Lock()
	sp.addEntryReplyLocked("collie", mainThread, "审批", "", "", nil, nil, true)
	sp.mu.Unlock()
	sp.syncAPNSLiveActivity()
	fr.wait(2) // 1 alert + 1 live
	waitAPNSLiveIdle(t, sp.apns)

	logs := logBuf.String()
	for _, secret := range []string{devTok, startTok, updateTok} {
		if strings.Contains(logs, secret) {
			t.Fatalf("master-mode logs leaked raw APNs token %q in:\n%s", secret, logs)
		}
	}

	// Verify legacy DB row with "master:<rawtoken>" is migrated on load.
	legacyID := "master:" + devTok
	legacyJSON, _ := json.Marshal(&apnsReg{
		ID:          legacyID,
		DeviceToken: devTok,
		Environment: apns.EnvProduction,
	})
	if _, err := sp.db.Exec(`DELETE FROM apns_tokens`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO apns_tokens(id, device, data) VALUES(?, '', ?)`, legacyID, string(legacyJSON)); err != nil {
		t.Fatal(err)
	}
	reloaded, err := newAPNSPush(sp.db, "hub-migrate")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.get(legacyID) != nil || reloaded.get(wantID) == nil {
		t.Fatalf("legacy master: row not migrated to hashed ID %q", wantID)
	}
}

// r2 P0-2 regression: device revocation/eviction synchronously blocks in-flight register commits,
// cancels in-flight APNs deliveries & delayed test pushes, and never falls back to master mode.
func TestAPNSRevocationBlocksConcurrentRegisterAndInflightDeliveries(t *testing.T) {
	now := time.Unix(1770020000, 0).UTC()
	t.Setenv("COLLIE_REVIEW_PAIR_CODE", "REVOKERACE2026")
	t.Setenv("COLLIE_REVIEW_PAIR_EXPIRES", now.Add(24*time.Hour).Format(time.RFC3339))
	t.Setenv("COLLIE_REVIEW_PAIR_MAX_DEVICES", "1")

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master-secret")
	sp.s.auths.nowFn = func() time.Time { return now }
	sp.s.auths.onRevoke = sp.s.revokeDevice
	routes := sp.s.Routes()

	// Custom blocking relay to observe in-flight cancellation and post-revocation zero deliveries.
	var (
		relayMu      sync.Mutex
		relayHits    []apns.RelayRequest
		blockFirst   = make(chan struct{})
		firstEntered = make(chan struct{})
		firstDone    = make(chan bool, 1) // true if request context canceled
	)
	blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req apns.RelayRequest
		_ = json.Unmarshal(raw, &req)
		relayMu.Lock()
		idx := len(relayHits)
		relayHits = append(relayHits, req)
		relayMu.Unlock()
		if idx == 0 {
			close(firstEntered)
			select {
			case <-r.Context().Done():
				firstDone <- true
				return
			case <-blockFirst:
				firstDone <- false
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(apns.RelayResponse{OK: true, Status: 200, APNSID: "ok"})
	}))
	defer blockSrv.Close()

	t.Setenv("COLLIE_APNS_RELAY", blockSrv.URL)
	ap, err := newAPNSPush(sp.db, "hub-revoke-race")
	if err != nil {
		t.Fatal(err)
	}
	ap.authCheck = sp.s.deviceActive
	sp.apns = ap

	pair := func(name string) (string, string) {
		b, _ := json.Marshal(map[string]any{
			"code": "REVOKERACE2026", "kind": "browser", "name": name, "os": "ios", "want_token": true,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/pair", bytes.NewReader(b))
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("pair %s = %d %s", name, rec.Code, rec.Body.String())
		}
		var out struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID, out.Token
	}

	// 1. Pair device 1 and register APNs token.
	dev1ID, dev1Tok := pair("Review Phone 1")
	tok1 := strings.Repeat("1e", 32)
	regBody, _ := json.Marshal(map[string]any{"device_token": tok1})
	regReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(regBody))
	regReq.Header.Set("Authorization", "Bearer "+dev1Tok)
	regRec := httptest.NewRecorder()
	routes.ServeHTTP(regRec, regReq)
	if regRec.Code != 200 {
		t.Fatalf("register dev1 = %d %s", regRec.Code, regRec.Body.String())
	}

	// 2. Start multi-note broadcast; once note 1 is in flight, evict dev1 by pairing dev2.
	bcastDone := make(chan struct{})
	go func() {
		defer close(bcastDone)
		sp.apns.broadcastAlerts(t.Context(), []pushNote{
			{Title: pushTitle, Body: "note 1", Tag: "n1"},
			{Title: pushTitle, Body: "note 2", Tag: "n2"},
			{Title: pushTitle, Body: "note 3", Tag: "n3"},
		})
	}()
	<-firstEntered

	now = now.Add(time.Minute)
	dev2ID, dev2Tok := pair("Review Phone 2") // evicts dev1!
	if dev2ID == dev1ID {
		t.Fatal("eviction reused device ID")
	}

	select {
	case canceled := <-firstDone:
		if !canceled {
			t.Fatal("expected in-flight APNs request to be canceled on device eviction")
		}
	case <-time.After(2 * time.Second):
		close(blockFirst)
		t.Fatal("in-flight APNs request was not canceled on eviction")
	}
	<-bcastDone

	relayMu.Lock()
	gotHits := len(relayHits)
	relayMu.Unlock()
	if gotHits != 1 {
		t.Fatalf("expected remaining batch alerts to be aborted after eviction (1 in-flight hit only), got %d hits", gotHits)
	}
	if sp.apns.lastResult(dev1ID) != nil {
		t.Fatalf("revoked device left stale lastResult: %+v", sp.apns.lastResult(dev1ID))
	}

	// 3. Direct call to apnsRegister with already-revoked dev1 token (simulating revocation after s.auth)
	// MUST return 401 and MUST NOT fall back to master-token mode or commit to DB!
	staleRegReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(regBody))
	staleRegReq.Header.Set("Authorization", "Bearer "+dev1Tok)
	staleRegRec := httptest.NewRecorder()
	sp.s.apnsRegister(staleRegRec, staleRegReq)
	if staleRegRec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked device in-flight register = %d %s, want 401", staleRegRec.Code, staleRegRec.Body.String())
	}
	if sp.apns.get(dev1ID) != nil || sp.apns.get(apnsMasterRegID(tok1)) != nil {
		t.Fatal("revoked device register committed a registration or fell back to master mode")
	}

	// 4. Delayed POST /api/push/apns/test canceled immediately when dev2 is deleted mid-delay (zero upstream hits).
	tok2 := strings.Repeat("2f", 32)
	reg2Body, _ := json.Marshal(map[string]any{"device_token": tok2})
	reg2Req := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(reg2Body))
	reg2Req.Header.Set("Authorization", "Bearer "+dev2Tok)
	reg2Rec := httptest.NewRecorder()
	routes.ServeHTTP(reg2Rec, reg2Req)
	if reg2Rec.Code != 200 {
		t.Fatalf("register dev2 = %d", reg2Rec.Code)
	}

	testDone := make(chan int, 1)
	startWait := time.Now()
	go func() {
		tb, _ := json.Marshal(map[string]any{"kind": "alert", "delay_sec": 3})
		treq := httptest.NewRequest(http.MethodPost, "/api/push/apns/test", bytes.NewReader(tb))
		treq.Header.Set("Authorization", "Bearer "+dev2Tok)
		trec := httptest.NewRecorder()
		routes.ServeHTTP(trec, treq)
		testDone <- trec.Code
	}()
	time.Sleep(50 * time.Millisecond)
	delReq := httptest.NewRequest(http.MethodPost, "/api/devices/"+dev2ID+"/delete", nil)
	delReq.Header.Set("Authorization", "Bearer master-secret")
	delRec := httptest.NewRecorder()
	routes.ServeHTTP(delRec, delReq)
	if delRec.Code != 200 {
		t.Fatalf("delete dev2 = %d", delRec.Code)
	}
	select {
	case code := <-testDone:
		if code != http.StatusUnauthorized && code != http.StatusNotFound {
			t.Fatalf("delayed apnsTest after revocation = %d, want 401/404", code)
		}
		if time.Since(startWait) > 1500*time.Millisecond {
			t.Fatalf("delayed apnsTest did not abort promptly on revocation (%v)", time.Since(startWait))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("delayed apnsTest hung after device deletion")
	}
	relayMu.Lock()
	finalHits := len(relayHits)
	relayMu.Unlock()
	if finalHits != 1 {
		t.Fatalf("revoked delayed apnsTest still sent upstream request (hits=%d, want 1)", finalHits)
	}

	// 5. Concurrent -race stress: hammer register + heartbeat + broadcast + live sync while evicting dev3.
	dev3ID, dev3Tok := pair("Review Phone 3")
	tok3 := strings.Repeat("3a", 32)
	start3 := strings.Repeat("3b", 64)
	reg3Body, _ := json.Marshal(map[string]any{
		"device_token":                 tok3,
		"activity_push_to_start_token": start3,
	})
	var wg sync.WaitGroup
	stopHammer := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for {
				select {
				case <-stopHammer:
					return
				default:
				}
				switch idx % 3 {
				case 0:
					r := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(reg3Body))
					r.Header.Set("Authorization", "Bearer "+dev3Tok)
					routes.ServeHTTP(httptest.NewRecorder(), r)
				case 1:
					r := httptest.NewRequest(http.MethodPost, "/api/push/apns/heartbeat", bytes.NewReader([]byte(`{}`)))
					r.Header.Set("Authorization", "Bearer "+dev3Tok)
					routes.ServeHTTP(httptest.NewRecorder(), r)
				case 2:
					sp.syncAPNSLiveActivity()
				}
			}
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	now = now.Add(time.Minute)
	_, _ = pair("Review Phone 4") // evicts dev3 concurrently with hammer goroutines!
	time.Sleep(30 * time.Millisecond)
	close(stopHammer)
	wg.Wait()
	waitAPNSLiveIdle(t, sp.apns)

	// After eviction + all concurrent requests settle, dev3 must have ZERO memory or SQLite rows.
	if sp.apns.get(dev3ID) != nil {
		t.Fatalf("evicted dev3 resurrected in memory: %+v", sp.apns.get(dev3ID))
	}
	var left int
	_ = sp.db.QueryRow(`SELECT COUNT(*) FROM apns_tokens WHERE device=? OR id=?`, dev3ID, dev3ID).Scan(&left)
	if left != 0 {
		t.Fatalf("evicted dev3 resurrected %d rows in SQLite", left)
	}
}

// r2 P1-1 regression: when activity_update_token arrives late after push-to-start,
// the 5-minute refresh must NOT send a second push-to-start for the same activity.
func TestAPNSLiveActivityLateUpdateTokenDoesNotRestartAt5Min(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master")
	fr := withAPNSRelay(t, sp, "", "")
	routes := sp.s.Routes()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.apns.nowFn = func() time.Time { return now }

	code, _ := sp.s.auths.newCode("browser")
	_, devTok, err := sp.s.auths.redeem(code, "browser", "iPhone Late", "ios")
	if err != nil {
		t.Fatal(err)
	}
	startTok := strings.Repeat("aa", 64)
	updTok := strings.Repeat("bb", 64)

	post := func(path string, payload map[string]any) {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+devTok)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body.String())
		}
	}

	post("/api/push/apns/register", map[string]any{"activity_push_to_start_token": startTok})

	sp.mu.Lock()
	sp.addEntryReplyLocked("collie", mainThread, "决策审批", "", "", nil, nil, true)
	sp.mu.Unlock()

	// 12:00 -> initial push-to-start sent once.
	sp.syncAPNSLiveActivity()
	got := fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != startTok || got[0].Live.Event != apns.LiveEventStart {
		t.Fatalf("want initial start, got %+v", got[0])
	}

	// 12:05 and 12:20 with no update token yet -> ZERO duplicate starts!
	for _, delta := range []time.Duration{5*time.Minute + 10*time.Second, 15 * time.Minute, 30 * time.Minute} {
		now = now.Add(delta)
		sp.syncAPNSLiveActivity()
		waitAPNSLiveIdle(t, sp.apns)
	}
	if extra := fr.take(); len(extra) != 0 {
		t.Fatalf("late update token must not trigger duplicate start at 5m+, got %d extra pushes: %+v", len(extra), extra)
	}

	// Explicit clear_activity_update ("no active activity") allows a fresh start.
	now = now.Add(time.Minute)
	post("/api/push/apns/heartbeat", map[string]any{"clear_activity_update": true})
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != startTok || got[0].Live.Event != apns.LiveEventStart {
		t.Fatalf("after explicit clear_activity_update want fresh start, got %+v", got[0])
	}

	// Once update token arrives, Hub transitions cleanly to update (and 5m refresh uses update).
	now = now.Add(30 * time.Second)
	post("/api/push/apns/heartbeat", map[string]any{"activity_update_token": updTok, "activity_id": "act-late-1"})
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != updTok || got[0].Live.Event != apns.LiveEventUpdate {
		t.Fatalf("after update token arrival want update, got %+v", got[0])
	}

	// Recreated activity swapping directly to a new update token + activity_id (without
	// clear_activity_update) must update in place and never fire a duplicate push-to-start.
	newUpdTok := strings.Repeat("cc", 64)
	now = now.Add(7 * time.Hour)
	post("/api/push/apns/heartbeat", map[string]any{"activity_update_token": newUpdTok, "activity_id": "act-recreated-2"})
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != newUpdTok || got[0].Live.Event != apns.LiveEventUpdate {
		t.Fatalf("direct recreated token swap want LiveEventUpdate on new token, got %+v", got[0])
	}
}

// r2 P1-2 regression: rotating activity_update_token for the same activity_id
// preserves ActivityStartedAt so 7.5h renewal fires on time.
func TestAPNSLiveActivityTokenRotationPreserves7h30mClock(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master")
	fr := withAPNSRelay(t, sp, "", "")
	routes := sp.s.Routes()

	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	now := t0
	sp.apns.nowFn = func() time.Time { return now }

	code, _ := sp.s.auths.newCode("browser")
	dev, devTok, err := sp.s.auths.redeem(code, "browser", "iPhone Rotate", "ios")
	if err != nil {
		t.Fatal(err)
	}
	startTok := strings.Repeat("11", 64)
	upd1 := strings.Repeat("22", 64)
	upd2 := strings.Repeat("33", 64)
	updNewAct := strings.Repeat("44", 64)

	post := func(path string, payload map[string]any) {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+devTok)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// t=0: register activity "act-1" with upd1.
	post("/api/push/apns/register", map[string]any{
		"activity_push_to_start_token": startTok,
		"activity_update_token":        upd1,
		"activity_id":                  "act-1",
	})
	if reg := sp.apns.get(dev.ID); reg == nil || !reg.ActivityStartedAt.Equal(t0) {
		t.Fatalf("initial ActivityStartedAt = %v, want %v", reg, t0)
	}

	// t=7h00m: same activity_id rotates to upd2 via register -> ActivityStartedAt MUST remain t0!
	now = t0.Add(7 * time.Hour)
	post("/api/push/apns/register", map[string]any{
		"activity_update_token": upd2,
		"activity_id":           "act-1",
	})
	if reg := sp.apns.get(dev.ID); reg == nil || !reg.ActivityStartedAt.Equal(t0) || reg.ActivityUpdateToken != upd2 {
		t.Fatalf("token rotation reset ActivityStartedAt: %+v (want %v)", reg, t0)
	}

	// t=7h30m: renewal fires on schedule using upd2!
	sp.mu.Lock()
	sp.addEntryReplyLocked("collie", mainThread, "长任务审批", "", "", nil, nil, true)
	sp.mu.Unlock()
	now = t0.Add(apnsLiveMaxAge)
	sp.syncAPNSLiveActivity()
	got := fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != upd2 || got[0].Live.Event != apns.LiveEventEnd {
		t.Fatalf("expected 7h30m renewal end on rotated token upd2, got %+v", got[0])
	}

	// Starting a genuinely different activity_id DOES reset ActivityStartedAt.
	t1 := now.Add(time.Minute)
	now = t1
	post("/api/push/apns/register", map[string]any{
		"activity_update_token": updNewAct,
		"activity_id":           "act-2",
	})
	if reg := sp.apns.get(dev.ID); reg == nil || !reg.ActivityStartedAt.Equal(t1) {
		t.Fatalf("new activity_id did not set fresh ActivityStartedAt: %+v", reg)
	}
	t2 := t1.Add(10 * time.Minute)
	now = t2
	post("/api/push/apns/heartbeat", map[string]any{
		"activity_update_token": upd1,
		"activity_id":           "act-3",
	})
	if reg := sp.apns.get(dev.ID); reg == nil || !reg.ActivityStartedAt.Equal(t2) {
		t.Fatalf("heartbeat new activity_id did not reset ActivityStartedAt: %+v", reg)
	}
}

// r2 P1-3, P1-4, P1-5 regression: 0/5 progress JSON, remote push-to-start quick-ack scope attributes,
// and per-device live_running_enabled filtering.
func TestAPNSZeroProgressQuickAckScopeAndRunningToggle(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master")
	sp.s.publicURLs = []string{"https://hub.fallback.example"}
	fr := withAPNSRelay(t, sp, "", "")
	routes := sp.s.Routes()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.apns.nowFn = func() time.Time { return now }

	// Pair two devices: A disables live_running_enabled; B leaves it default (true).
	codeA, _ := sp.s.auths.newCode("browser")
	devA, tokA, err := sp.s.auths.redeem(codeA, "browser", "iPhone NoRun", "ios")
	if err != nil {
		t.Fatal(err)
	}
	codeB, _ := sp.s.auths.newCode("browser")
	devB, tokB, err := sp.s.auths.redeem(codeB, "browser", "iPhone Run", "ios")
	if err != nil {
		t.Fatal(err)
	}

	startA := strings.Repeat("a1", 64)
	updA := strings.Repeat("a2", 64)
	startB := strings.Repeat("b1", 64)

	// Invalid hub_origin rejected with 400.
	badBody, _ := json.Marshal(map[string]any{
		"activity_push_to_start_token": startA,
		"hub_origin":                   "http://insecure.example",
	})
	badReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(badBody))
	badReq.Header.Set("Authorization", "Bearer "+tokA)
	badRec := httptest.NewRecorder()
	routes.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid hub_origin = %d, want 400", badRec.Code)
	}

	// Register A via reverse-proxied HTTPS headers (derived canonical hub_origin) with live_running_enabled=false.
	regABody, _ := json.Marshal(map[string]any{
		"activity_push_to_start_token": startA,
		"live_running_enabled":         false,
	})
	regAReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(regABody))
	regAReq.Header.Set("Authorization", "Bearer "+tokA)
	regAReq.Header.Set("X-Forwarded-Proto", "https")
	regAReq.Host = "MyHub.Example.COM:443"
	regARec := httptest.NewRecorder()
	routes.ServeHTTP(regARec, regAReq)
	if regARec.Code != 200 {
		t.Fatalf("register A = %d %s", regARec.Code, regARec.Body.String())
	}

	// Register B using fallback s.publicURLs and default live_running_enabled (true).
	regBBody, _ := json.Marshal(map[string]any{
		"activity_push_to_start_token": startB,
	})
	regBReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(regBBody))
	regBReq.Header.Set("Authorization", "Bearer "+tokB)
	regBRec := httptest.NewRecorder()
	routes.ServeHTTP(regBRec, regBReq)
	if regBRec.Code != 200 {
		t.Fatalf("register B = %d %s", regBRec.Code, regBRec.Body.String())
	}

	// Verify GET /api/push/apns reports hub_origin and live_running_enabled accurately.
	stReq := httptest.NewRequest(http.MethodGet, "/api/push/apns", nil)
	stReq.Header.Set("Authorization", "Bearer "+tokA)
	stRec := httptest.NewRecorder()
	routes.ServeHTTP(stRec, stReq)
	var stOut map[string]any
	_ = json.Unmarshal(stRec.Body.Bytes(), &stOut)
	if stOut["hub_origin"] != "https://myhub.example.com" || stOut["live_running_enabled"] != false {
		t.Fatalf("status A = %+v", stOut)
	}

	// P1-3 + P1-5: Active leader with 0/5 measured progress and ONLY running state.
	total := 5
	sp.mu.Lock()
	sp.leaders.runs = map[string]leaderRun{
		"lead-zero": {
			ID:      "lead-zero",
			Title:   "初始化流水线",
			State:   "running",
			Created: now.Add(-time.Minute),
			Progress: leaderProgress{
				State:    "observed",
				Observed: now,
				Runs: []leaderWorkflowProgress{
					{Run: "wf_0", State: "running", Started: 1, Completed: 0, Failed: 0, Total: &total},
				},
			},
		},
	}
	sp.mu.Unlock()

	sp.syncAPNSLiveActivity()
	got := fr.wait(1) // ONLY B gets running start; A is suppressed by live_running_enabled=false!
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != startB || got[0].Live.Event != apns.LiveEventStart {
		t.Fatalf("want only B running start, got %+v", got)
	}
	// Check 0/5 progress survives Apple payload JSON marshaling!
	_, applePayload, err := apns.BuildApplePayload(got[0], now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(applePayload), `"progress_completed":0`) || !strings.Contains(string(applePayload), `"progress_total":5`) {
		t.Fatalf("0/5 progress lost in Apple payload: %s", string(applePayload))
	}
	if got[0].Live.Attributes["hub_origin"] != "https://hub.fallback.example" || got[0].Live.Attributes["device_id"] != devB.ID {
		t.Fatalf("B start attributes missing quick-ack scope: %+v", got[0].Live.Attributes)
	}

	// P1-4 + P1-5: Pure --check decision arrives -> A DOES receive push-to-start with hub_origin + device_id + can_acknowledge!
	sp.mu.Lock()
	checkEntry := sp.addEntryReplyLocked("collie", mainThread, "请确认发布", "", "", nil, nil, true)
	sp.mu.Unlock()
	now = now.Add(time.Minute)
	sp.syncAPNSLiveActivity()
	got = fr.wait(1) // A starts; B is startPending (P1-1!)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != startA || got[0].Live.Event != apns.LiveEventStart {
		t.Fatalf("want A decision start, got %+v", got[0])
	}
	if got[0].Live.Attributes["source"] != "duomu" ||
		got[0].Live.Attributes["hub_origin"] != "https://myhub.example.com" ||
		got[0].Live.Attributes["device_id"] != devA.ID {
		t.Fatalf("A remote start attributes missing quick-ack scope: %+v", got[0].Live.Attributes)
	}
	if !got[0].Live.ContentState.CanAcknowledge || got[0].Live.ContentState.DecisionID != checkEntry.ID {
		t.Fatalf("A remote start missing can_acknowledge/decision_id: %+v", got[0].Live.ContentState)
	}

	// A uploads its activity_update_token, then decision is dismissed leaving ONLY running work -> A gets LiveEventEnd!
	hbBody, _ := json.Marshal(map[string]any{"activity_update_token": updA, "activity_id": "act-a1"})
	hbReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/heartbeat", bytes.NewReader(hbBody))
	hbReq.Header.Set("Authorization", "Bearer "+tokA)
	hbRec := httptest.NewRecorder()
	routes.ServeHTTP(hbRec, hbReq)
	if hbRec.Code != 200 {
		t.Fatalf("heartbeat A = %d", hbRec.Code)
	}

	sp.mu.Lock()
	sp.st.Dismissed[checkEntry.ID] = true
	sp.mu.Unlock()
	now = now.Add(time.Minute)
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if got[0].Token != updA || got[0].Live.Event != apns.LiveEventEnd {
		t.Fatalf("expected A active decision activity to end when falling back to suppressed running state, got %+v", got[0])
	}

	// Privacy mode omits hub_origin/device_id from start attributes.
	privBody, _ := json.Marshal(map[string]any{
		"activity_push_to_start_token": startA,
		"privacy_lockscreen":           true,
	})
	privReq := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(privBody))
	privReq.Header.Set("Authorization", "Bearer "+tokA)
	privRec := httptest.NewRecorder()
	routes.ServeHTTP(privRec, privReq)
	if privRec.Code != 200 {
		t.Fatalf("privacy register A = %d", privRec.Code)
	}
	sp.mu.Lock()
	sp.addEntryReplyLocked("collie", mainThread, "隐私确认", "", "", nil, nil, true)
	sp.mu.Unlock()
	now = now.Add(2 * time.Minute)
	sp.syncAPNSLiveActivity()
	got = fr.wait(1)
	waitAPNSLiveIdle(t, sp.apns)
	if _, hasOrigin := got[0].Live.Attributes["hub_origin"]; hasOrigin {
		t.Fatalf("privacy mode should omit hub_origin from start attributes: %+v", got[0].Live.Attributes)
	}
	if _, hasDev := got[0].Live.Attributes["device_id"]; hasDev {
		t.Fatalf("privacy mode should omit device_id from start attributes: %+v", got[0].Live.Attributes)
	}
	if !got[0].Live.ContentState.Privacy || got[0].Live.ContentState.CanAcknowledge {
		t.Fatalf("privacy mode should redact content-state: %+v", got[0].Live.ContentState)
	}
}
