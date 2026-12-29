package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionAccountTellsSignInsApart(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	auths := newAuth(db, "master-secret")
	s := &Server{token: "master-secret", auths: auths}
	h := s.Routes()
	account := func(token string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var body struct {
			OK      bool   `json:"ok"`
			Account string `json:"account"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || !body.OK || body.Account == "" {
			t.Fatalf("session = %d %s (%v)", w.Code, w.Body, err)
		}
		if strings.Contains(w.Body.String(), token) {
			t.Fatal("the answer holds the token")
		}
		return body.Account
	}
	pair := func() string {
		t.Helper()
		code, _ := auths.newCode("browser")
		_, token, _, err := auths.redeemWithEvicted(code, "browser", "phone", "")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	master, first, second := account("master-secret"), pair(), pair()
	if master != account("master-secret") || account(first) != account(first) {
		t.Fatal("the same sign-in changed its account")
	}
	if a, b := account(first), account(second); a == b || a == master || b == master {
		t.Fatalf("accounts are not distinct: %s %s %s", master, a, b)
	}
	// A name's id is free again once the device is gone; its account is not.
	before := account(first)
	for hash, d := range auths.devices {
		if hash == hashToken(first) {
			d.ID = "gone"
			delete(auths.devices, hash)
		}
	}
	again := pair()
	if auths.devices[hashToken(again)].ID != "phone" {
		t.Fatal("the device id was not used again: the test proves nothing")
	}
	if account(again) == before {
		t.Fatal("pairing again under the same name keeps the account")
	}
	// A restart keeps the accounts, a changed master token does not.
	kept := &Server{token: "master-secret", auths: newAuth(db, "master-secret")}
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: "master-secret"})
	if got := kept.sessionAccount(req); got != master {
		t.Fatalf("a restart changed the account %q to %q", master, got)
	}
	kept.auths.accountKey = nil
	if err := kept.auths.reloadFromDB(db); err != nil {
		t.Fatal(err)
	}
	if got := kept.sessionAccount(req); got != master {
		t.Fatalf("taking over the database changed the account %q to %q", master, got)
	}
	kept.auths.accountKey = nil
	if got := kept.sessionAccount(req); got != "" {
		t.Fatalf("without a key the hub still names an account: %q", got)
	}
	other := &Server{token: "another-secret", auths: newAuth(db, "another-secret")}
	req = httptest.NewRequest(http.MethodGet, "/api/session", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: "another-secret"})
	if got := other.sessionAccount(req); got == "" || got == master {
		t.Fatalf("a changed master token keeps the account %q", got)
	}
}
