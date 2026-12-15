package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewPairingDisabledByDefault(t *testing.T) {
	t.Setenv("COLLIE_REVIEW_PAIR_CODE", "")
	t.Setenv("COLLIE_REVIEW_PAIR_EXPIRES", "")
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	a := newAuth(db, "master")
	now := time.Unix(1770000000, 0)
	a.nowFn = func() time.Time { return now }

	if a.reviewPair != nil {
		t.Fatal("review pairing must be disabled by default")
	}

	// Normal 10-minute one-time code works once and is consumed immediately.
	code, _ := a.newCode("browser")
	if _, _, err := a.redeem(code, "browser", "Phone", "ios"); err != nil {
		t.Fatalf("first redeem failed: %v", err)
	}
	if _, _, err := a.redeem(code, "browser", "Phone 2", "ios"); err == nil {
		t.Fatal("normal one-time code succeeded twice")
	}

	// Expired normal code fails after 10 minutes.
	code2, _ := a.newCode("browser")
	now = now.Add(11 * time.Minute)
	if _, _, err := a.redeem(code2, "browser", "Late Phone", "ios"); err == nil {
		t.Fatal("expired normal code succeeded")
	}
}

func TestReviewPairingFailsClosedOnBadConfig(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	t.Setenv("COLLIE_REVIEW_PAIR_CODE", "SHORT")
	t.Setenv("COLLIE_REVIEW_PAIR_EXPIRES", "")
	if a := newAuth(db, "master"); a.reviewPair != nil {
		t.Fatal("short review code must fail closed")
	}

	t.Setenv("COLLIE_REVIEW_PAIR_CODE", "REVIEW2026OK")
	t.Setenv("COLLIE_REVIEW_PAIR_EXPIRES", "not-a-timestamp")
	if a := newAuth(db, "master"); a.reviewPair != nil {
		t.Fatal("invalid expires timestamp must fail closed")
	}
}

func TestReviewPairingReusableBrowserOnlyExpiryAndCap(t *testing.T) {
	now := time.Unix(1770000000, 0).UTC()
	exp := now.Add(48 * time.Hour)
	t.Setenv("COLLIE_REVIEW_PAIR_CODE", "REVIEW2026ABCD")
	t.Setenv("COLLIE_REVIEW_PAIR_EXPIRES", exp.Format(time.RFC3339))
	t.Setenv("COLLIE_REVIEW_PAIR_MAX_DEVICES", "2")

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master")
	sp.s.auths.nowFn = func() time.Time { return now }
	routes := sp.s.Routes()

	// Add a normal (non-review) paired device first; eviction must never remove it.
	normalCode, _ := sp.s.auths.newCode("browser")
	normalDev, normalTok, err := sp.s.auths.redeem(normalCode, "browser", "Owner Phone", "ios")
	if err != nil {
		t.Fatal(err)
	}

	pairCall := func(payload map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/pair", bytes.NewReader(b)))
		return rec
	}

	// 1. Machine pairing with review code MUST be rejected.
	rec := pairCall(map[string]any{"code": "REVIEW2026ABCD", "kind": "machine", "name": "Rogue Node"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("machine review pair = %d, want 401", rec.Code)
	}

	// 2. Native iOS app pairing (want_token: true) succeeds after a long delay (12h later).
	now = now.Add(12 * time.Hour)
	rec = pairCall(map[string]any{"code": "review2026abcd", "kind": "browser", "name": "Reviewer iPhone", "os": "ios", "want_token": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("native review pair = %d %s", rec.Code, rec.Body.String())
	}
	var nativeResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &nativeResp)
	nativeTok, _ := nativeResp["token"].(string)
	if nativeTok == "" {
		t.Fatalf("expected bearer token, got %+v", nativeResp)
	}

	// 3. Safari web pairing (want_token: false) with the SAME code succeeds and sets cookie.
	now = now.Add(1 * time.Hour)
	rec = pairCall(map[string]any{"code": "REVIEW2026ABCD", "kind": "browser", "name": "Reviewer Safari", "os": "ios"})
	if rec.Code != http.StatusOK {
		t.Fatalf("safari review pair = %d %s", rec.Code, rec.Body.String())
	}
	var hasCookie bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName && c.Value != "" {
			hasCookie = true
		}
	}
	if !hasCookie {
		t.Fatal("safari review pairing did not set auth cookie")
	}

	// 4. Third review pairing evicts oldest review device (nativeTok), keeps normalDev!
	now = now.Add(1 * time.Hour)
	rec = pairCall(map[string]any{"code": "REVIEW2026ABCD", "kind": "browser", "name": "Reviewer Reinstall", "os": "ios", "want_token": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("third review pair = %d %s", rec.Code, rec.Body.String())
	}
	if _, d := sp.s.auths.who(nativeTok); d != nil {
		t.Fatal("oldest review device should have been evicted at cap=2")
	}
	if _, d := sp.s.auths.who(normalTok); d == nil || d.ID != normalDev.ID {
		t.Fatal("non-review paired device must not be evicted by review cap")
	}

	// 5. After expiration, review code fails cleanly.
	now = exp.Add(time.Second)
	rec = pairCall(map[string]any{"code": "REVIEW2026ABCD", "kind": "browser", "name": "Late Reviewer", "os": "ios", "want_token": true})
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "已过期") {
		t.Fatalf("expired review pair = %d %s", rec.Code, rec.Body.String())
	}
}

func TestReviewPairingEvictionRevokesPushAndNeverReusesID(t *testing.T) {
	now := time.Unix(1770000000, 0).UTC()
	t.Setenv("COLLIE_REVIEW_PAIR_CODE", "REVIEW2026EVICT")
	t.Setenv("COLLIE_REVIEW_PAIR_EXPIRES", now.Add(24*time.Hour).Format(time.RFC3339))
	t.Setenv("COLLIE_REVIEW_PAIR_MAX_DEVICES", "2")

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	fr := withAPNSRelay(t, sp, "", "")
	sp.s.auths = newAuth(sp.db, "master")
	sp.s.auths.nowFn = func() time.Time { return now }
	sp.s.auths.onRevoke = sp.s.revokeDevice
	routes := sp.s.Routes()

	pair := func(name string) (string, string) {
		b, _ := json.Marshal(map[string]any{
			"code": "REVIEW2026EVICT", "kind": "browser", "name": name, "os": "ios", "want_token": true,
		})
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/pair", bytes.NewReader(b)))
		if rec.Code != http.StatusOK {
			t.Fatalf("pair %s = %d %s", name, rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out["id"].(string), out["token"].(string)
	}

	// Pair device 1 and register APNs alert + Live Activity tokens.
	id1, tok1 := pair("Reviewer iPhone")
	if !strings.HasPrefix(id1, "review-") {
		t.Fatalf("review device ID should be non-reusable review-*, got %q", id1)
	}
	regBody, _ := json.Marshal(map[string]any{
		"device_token":                 strings.Repeat("11", 32),
		"activity_push_to_start_token": strings.Repeat("22", 64),
	})
	req := httptest.NewRequest(http.MethodPost, "/api/push/apns/register", bytes.NewReader(regBody))
	req.Header.Set("Authorization", "Bearer "+tok1)
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || sp.apns.get(id1) == nil {
		t.Fatalf("register device 1 APNs failed: %d", rec.Code)
	}

	// Pair device 2 and device 3 (same name as device 1) -> evicts device 1.
	now = now.Add(time.Minute)
	id2, _ := pair("Reviewer iPhone")
	now = now.Add(time.Minute)
	id3, _ := pair("Reviewer iPhone")
	if id1 == id2 || id1 == id3 || id2 == id3 {
		t.Fatalf("review device IDs were reused: %q %q %q", id1, id2, id3)
	}

	// Evicted device 1 MUST be removed from APNs memory and SQLite immediately.
	if sp.apns.get(id1) != nil || sp.apns.hasAlert() || sp.apns.hasLiveActivity() {
		t.Fatalf("evicted review device %q still has APNs registration", id1)
	}
	var dbCount int
	_ = sp.db.QueryRow(`SELECT COUNT(*) FROM apns_tokens WHERE device=?`, id1).Scan(&dbCount)
	if dbCount != 0 {
		t.Fatalf("evicted review device %q left %d rows in apns_tokens", id1, dbCount)
	}

	// Broadcasting a decision sends 0 APNs pushes to the evicted device.
	sp.mu.Lock()
	sp.addEntryReplyLocked("collie", mainThread, "审批项", "", "", nil, nil, true)
	sp.mu.Unlock()
	sp.notifyAt = time.Time{}
	sp.sendNotifications()
	sp.syncAPNSLiveActivity()
	time.Sleep(50 * time.Millisecond)
	if got := fr.take(); len(got) != 0 {
		t.Fatalf("evicted review device still received %d APNs pushes: %+v", len(got), got)
	}
}
