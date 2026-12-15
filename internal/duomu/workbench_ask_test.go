package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

const wbAskTestMaster = "workbench-master-fixture"

func newWBAskTestHub(t *testing.T) (*Super, *http.ServeMux) {
	t.Helper()
	sp, host, dir := newExtTestHub(t)
	turnOnWorkbench(t, host)
	sp.wb = newWorkbench(sp.db, dir, filepath.Join(dir, "router"))
	sp.wb.ext = host
	sp.s.token, sp.s.web = wbAskTestMaster, web.FS
	sp.s.auths = newAuth(sp.db, wbAskTestMaster)
	mux := http.NewServeMux()
	sp.s.wbRoutes(mux)
	sp.s.superRoutes(mux)
	mux.HandleFunc("POST /api/login", sp.s.login)
	mux.HandleFunc("POST /api/logout", sp.s.logout)
	return sp, mux
}

func wbAskTestPair(t *testing.T, sp *Super, kind, name string) string {
	t.Helper()
	code, _ := sp.s.auths.newCode(kind)
	_, token, err := sp.s.auths.redeem(code, kind, name, "")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func wbAskTestRequest(t *testing.T, method, path, cookie, nonce, bearer string, body any) *http.Request {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "http://hub.test"+path, bytes.NewReader(payload))
	if method == http.MethodPost {
		req.Header.Set("Origin", "http://hub.test")
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	if nonce != "" {
		req.AddCookie(&http.Cookie{Name: wbActionCookie, Value: nonce})
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return req
}

func wbAskTestServe(t *testing.T, mux *http.ServeMux, req *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", req.Method, req.URL, rec.Code, want, rec.Body)
	}
	if strings.HasPrefix(req.URL.Path, "/api/wb/asks") && req.URL.Path != "/api/wb/asks/render" &&
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s cached private ask response: %v", req.URL, rec.Header())
	}
	return rec
}

func wbAskTestDecode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestWorkbenchAskBrowserOwnership(t *testing.T) {
	sp, mux := newWBAskTestHub(t)
	alice := wbAskTestPair(t, sp, "browser", "alice")
	bob := wbAskTestPair(t, sp, "browser", "bob")
	node := wbAskTestPair(t, sp, "machine", "node")
	newRequest := wbAskRequest{ClientID: "submission-one", Question: "private browser question"}
	post := func(cookie, nonce, bearer string) *http.Request {
		return wbAskTestRequest(t, http.MethodPost, "/api/wb/asks", cookie, nonce, bearer, newRequest)
	}
	ack := wbAskTestDecode[wbAskAck](t, wbAskTestServe(t, mux, post(alice, "", ""), http.StatusOK))
	if !strings.HasPrefix(ack.ID, wbAskIDPrefix) || ack.Trigger == "" || ack.State != "queued" {
		t.Fatalf("invalid receipt: %+v", ack)
	}
	if same := wbAskTestDecode[wbAskAck](t, wbAskTestServe(t, mux, post(alice, "", ""), http.StatusOK)); same != ack {
		t.Fatalf("retry returned %+v, want %+v", same, ack)
	}
	if other := wbAskTestDecode[wbAskAck](t, wbAskTestServe(t, mux, post(bob, "", ""), http.StatusOK)); other.ID == ack.ID || other.Trigger == ack.Trigger {
		t.Fatalf("other browser collided on same client ID: %+v", other)
	}
	get := func(id, cookie, nonce, bearer string) *http.Request {
		return wbAskTestRequest(t, http.MethodGet, "/api/wb/asks/"+id, cookie, nonce, bearer, nil)
	}
	for _, c := range []struct {
		cookie, bearer string
		want           int
	}{
		{alice, "", http.StatusOK},
		{alice, wbAskTestMaster, http.StatusOK},
		{bob, "", http.StatusNotFound},
		{bob, alice, http.StatusNotFound},
		{"invalid-cookie", wbAskTestMaster, http.StatusUnauthorized},
		{"", wbAskTestMaster, http.StatusForbidden},
		{"", alice, http.StatusForbidden},
		{node, "", http.StatusUnauthorized},
		{"", node, http.StatusUnauthorized},
	} {
		wbAskTestServe(t, mux, get(ack.ID, c.cookie, "", c.bearer), c.want)
	}
	crossSiteRead := get(ack.ID, alice, "", "")
	crossSiteRead.Header.Set("Origin", "http://module.hub.test")
	wbAskTestServe(t, mux, crossSiteRead, http.StatusForbidden)
	crossSiteWrite := post(alice, "", "")
	crossSiteWrite.Header.Set("Sec-Fetch-Site", "same-site")
	wbAskTestServe(t, mux, crossSiteWrite, http.StatusForbidden)
	wbAskTestServe(t, mux, post("invalid-cookie", "", wbAskTestMaster), http.StatusUnauthorized)
	if same := wbAskTestDecode[wbAskAck](t, wbAskTestServe(t, mux, post(alice, "", wbAskTestMaster), http.StatusOK)); same != ack {
		t.Fatalf("bearer header changed browser ownership: %+v", same)
	}
	wbAskTestServe(t, mux, post(wbAskTestMaster, "", ""), http.StatusForbidden)

	masterNonce := func() string {
		t.Helper()
		bootstrap := wbAskTestRequest(t, http.MethodGet, "/api/wb", wbAskTestMaster, "", "", nil)
		cookies := wbAskTestServe(t, mux, bootstrap, http.StatusOK).Result().Cookies()
		for _, cookie := range cookies {
			if cookie.Name == wbActionCookie && cookie.HttpOnly && cookie.SameSite == http.SameSiteStrictMode {
				return cookie.Value
			}
		}
		t.Fatal("missing browser nonce")
		return ""
	}
	masterA, masterB := masterNonce(), masterNonce()
	if masterA == "" || masterA == masterB {
		t.Fatal("master logins must get distinct browser nonces")
	}
	masterAsk := wbAskTestDecode[wbAskAck](t, wbAskTestServe(t, mux, post(wbAskTestMaster, masterA, ""), http.StatusOK))
	wbAskTestServe(t, mux, get(masterAsk.ID, wbAskTestMaster, masterA, ""), http.StatusOK)
	wbAskTestServe(t, mux, get(masterAsk.ID, wbAskTestMaster, masterB, ""), http.StatusNotFound)
	wbAskTestServe(t, mux, get(masterAsk.ID, wbAskTestMaster, "", ""), http.StatusForbidden)
	wbAskTestServe(t, mux, get(ack.ID+"?after=-1", alice, "", ""), http.StatusBadRequest)

	render := wbAskTestRequest(t, http.MethodGet, "/api/wb/asks/render", alice, "", "", nil)
	if rec := wbAskTestServe(t, mux, render, http.StatusNotFound); !strings.Contains(rec.Body.String(), "没有这个扩展模块") {
		t.Fatalf("module render lost its route: %s", rec.Body)
	}
}

func TestWorkbenchAskPasswordLoginNonce(t *testing.T) {
	_, mux := newWBAskTestHub(t)
	login := func(nonce string) []*http.Cookie {
		t.Helper()
		req := wbAskTestRequest(t, http.MethodPost, "/api/login", "", nonce, "", map[string]string{"token": wbAskTestMaster})
		return wbAskTestServe(t, mux, req, http.StatusOK).Result().Cookies()
	}
	nonce := ""
	for _, c := range login("") {
		if c.Name == wbActionCookie {
			nonce = c.Value
		}
	}
	if nonce == "" {
		t.Fatal("login left the browser without a nonce")
	}
	for _, c := range login(nonce) {
		if c.Name == wbActionCookie && c.Value != nonce {
			t.Fatal("recovery login rotated the existing browser nonce")
		}
	}
	req := wbAskTestRequest(t, http.MethodPost, "/api/wb/asks", wbAskTestMaster, nonce, "", wbAskRequest{ClientID: "new-login", Question: "Hello"})
	wbAskTestServe(t, mux, req, http.StatusOK)
	logout := wbAskTestRequest(t, http.MethodPost, "/api/logout", wbAskTestMaster, nonce, "", nil)
	for _, c := range wbAskTestServe(t, mux, logout, http.StatusOK).Result().Cookies() {
		if c.Name == wbActionCookie && c.MaxAge < 0 {
			return
		}
	}
	t.Fatal("logout kept the browser nonce")
}

func TestWorkbenchAskPrivateRepliesAndLateDelivery(t *testing.T) {
	sp, mux := newWBAskTestHub(t)
	browser := wbAskTestPair(t, sp, "browser", "owner")
	m := webModule("books", "https://books.example.com/feed", wbShareOff)
	m.Sensitive = true
	if err := sp.wb.save(wbConfig{Groups: []WBGroup{{ID: "fav", Title: "收藏"}}, Modules: []WBModule{m}}, nil); err != nil {
		t.Fatal(err)
	}
	const question, summary = "private question marker", "private sensitive summary marker"
	send := func(req wbAskRequest, status int) *httptest.ResponseRecorder {
		t.Helper()
		post := wbAskTestRequest(t, http.MethodPost, "/api/wb/asks", browser, "", "", req)
		return wbAskTestServe(t, mux, post, status)
	}
	send(wbAskRequest{ClientID: "invalid", Question: question, Summary: summary}, http.StatusBadRequest)
	send(wbAskRequest{ClientID: "invalid", Question: question, Module: "missing", Summary: summary}, http.StatusBadRequest)
	ack := wbAskTestDecode[wbAskAck](t, send(wbAskRequest{ClientID: "book-question", Question: question, Module: m.ID, Summary: summary}, http.StatusOK))
	other := wbAskTestDecode[wbAskAck](t, send(wbAskRequest{ClientID: "another-question", Question: "another plain question"}, http.StatusOK))
	read := func(id string, after int64) wbAskView {
		t.Helper()
		get := wbAskTestRequest(t, http.MethodGet, fmt.Sprintf("/api/wb/asks/%s?after=%d", id, after), browser, "", "", nil)
		return wbAskTestDecode[wbAskView](t, wbAskTestServe(t, mux, get, http.StatusOK))
	}
	replies := func(ref, body string, status int) {
		t.Helper()
		req := wbAskTestRequest(t, http.MethodPost, "/api/super/reply", "", "", wbAskTestMaster, map[string]string{"re": ref, "text": body})
		wbAskTestServe(t, mux, req, status)
	}

	sp.mu.Lock()
	tr := sp.st.trigger(ack.Trigger)
	if tr == nil || !slices.Equal(tr.Targets, []string{routerName}) {
		sp.mu.Unlock()
		t.Fatalf("question was sent outside the Router queue: %+v", tr)
	}
	prompt, ref, err := sp.wbAskPromptLocked(tr)
	sp.mu.Unlock()
	if err != nil || !strings.Contains(prompt, question) || !strings.Contains(prompt, summary) ||
		!strings.HasPrefix(ref, wbAskReplyPrefix) || ref == ack.ID {
		t.Fatalf("private delivery not bound to the owner: %v", err)
	}
	replies(ref, "too soon", http.StatusNotFound)
	replies(ack.Trigger, "wrong reference", http.StatusBadRequest)
	replies(ack.ID, "public reference", http.StatusBadRequest)
	if got := read(ack.ID, 0); got.Question != question || got.State != "queued" || got.DeliveredAt != nil || got.WaitedMS != 0 || got.Replies == nil || len(got.Replies) != 0 {
		t.Fatalf("not a queued ask: %+v", got)
	}

	sp.mu.Lock()
	begun := sp.beginDeliveryLocked(routerName, "pane-router", []*Trigger{tr}, false)
	sp.mu.Unlock()
	if !begun || read(ack.ID, 0).State != "sending" {
		t.Fatal("missing actual delivery attempt")
	}
	past := time.Now().Add(-3 * time.Minute).UTC()
	sp.mu.Lock()
	sp.finishDeliveryLocked(routerName, []*Trigger{tr}, false, "", deliveryReceipt{Confirmed: &past})
	// The ask uses the durable trigger once the recent in-memory window moves on.
	sp.st.Triggers = slices.DeleteFunc(sp.st.Triggers, func(t *Trigger) bool { return t.ID == ack.Trigger })
	sp.mu.Unlock()
	if got := read(ack.ID, 0); got.State != "delivered" || got.DeliveredAt == nil || !got.DeliveredAt.Equal(past) || got.WaitedMS < (3*time.Minute).Milliseconds() {
		t.Fatalf("missing durable delivery timestamp: %+v", got)
	}

	const first, second = "private first reply marker", "private late reply marker"
	replies(ref, first, http.StatusOK)
	got := read(ack.ID, 0)
	if len(got.Replies) != 1 || got.Replies[0].Text != first || got.Replies[0].Seq != got.Next || got.Replies[0].ID == "" {
		t.Fatalf("first reply: %+v", got)
	}
	cursor := got.Next
	replies(ref, second, http.StatusOK)
	if got := read(ack.ID, cursor); len(got.Replies) != 1 || got.Replies[0].Text != second || got.Next <= cursor {
		t.Fatalf("late reply cursor: %+v", got)
	}
	if got := read(ack.ID, 0); len(got.Replies) != 2 || got.Replies[0].Text != first || got.Replies[1].Text != second {
		t.Fatalf("reply order after reloading: %+v", got)
	}
	if got := read(other.ID, 0); len(got.Replies) != 0 || got.Question != "another plain question" {
		t.Fatalf("reply reached the wrong question: %+v", got)
	}

	for _, path := range []string{
		"/api/super/triggers",
		"/api/super/show/" + ack.Trigger,
		"/api/super/show/" + wbAskThread,
	} {
		req := wbAskTestRequest(t, http.MethodGet, path, "", "", wbAskTestMaster, nil)
		body := wbAskTestServe(t, mux, req, http.StatusOK).Body.String()
		for _, private := range []string{question, summary, first, second, ref} {
			if strings.Contains(body, private) {
				t.Fatalf("private content reached %s", path)
			}
		}
	}
	sp.mu.Lock()
	entries, notices := len(sp.st.Entries), len(sp.notifyBuf)
	sp.mu.Unlock()
	if entries != 0 || notices != 0 {
		t.Fatalf("private ask produced %d general entries and %d notices", entries, notices)
	}
}

func TestWorkbenchAskSubmissionIsAtomic(t *testing.T) {
	sp, mux := newWBAskTestHub(t)
	browser := wbAskTestPair(t, sp, "browser", "owner")
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_test_ask BEFORE INSERT ON wb_asks BEGIN SELECT RAISE(ABORT, 'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	post := func() *http.Request {
		return wbAskTestRequest(t, http.MethodPost, "/api/wb/asks", browser, "", "", wbAskRequest{ClientID: "retry", Question: "Retry this"})
	}
	wbAskTestServe(t, mux, post(), http.StatusServiceUnavailable)
	var triggers, threads int
	if err := sp.db.QueryRow(`SELECT (SELECT count(*) FROM triggers), (SELECT count(*) FROM threads)`).Scan(&triggers, &threads); err != nil {
		t.Fatal(err)
	}
	if triggers != 0 || threads != 0 || len(sp.st.Triggers) != 0 {
		t.Fatalf("failed ask left published state: %d triggers, %d threads, %d in memory", triggers, threads, len(sp.st.Triggers))
	}
	if _, err := sp.db.Exec(`DROP TRIGGER reject_test_ask`); err != nil {
		t.Fatal(err)
	}
	wbAskTestServe(t, mux, post(), http.StatusOK)
}
