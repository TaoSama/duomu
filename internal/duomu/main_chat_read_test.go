package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func requireMainChatRead(t *testing.T, rec *httptest.ResponseRecorder, want mainChatRead) {
	t.Helper()
	var got mainChatRead
	if rec.Code != http.StatusOK {
		t.Fatalf("read cursor response %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("read cursor = %+v, want %+v", got, want)
	}
}

func TestMainChatReadPersistsAcrossHistoryAndRestart(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	legacy, _ := sp.Reply(mainThread, "before upgrade", "", nil)
	sp.mu.Lock()
	sp.addEntryLocked("event", mainThread, "status", "", "info")
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	var err error
	sp.mainRead, err = loadMainChatRead(db)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/super/read"
	requireMainChatRead(t, call("GET", path, nil), mainChatRead{ID: legacy.ID, Latest: legacy.ID})

	first, _ := sp.Reply(mainThread, "first unread", "", nil)
	other, _ := sp.Reply("another:thread", "other thread", "", nil)
	sp.mu.Lock()
	event := sp.addEntryLocked("event", mainThread, "status", "", "info")
	sp.mu.Unlock()
	rec := call("POST", "/api/super/say", map[string]string{"text": "from another device", "re": first.ID})
	if rec.Code != http.StatusOK {
		t.Fatalf("say response %d: %s", rec.Code, rec.Body)
	}
	var said struct {
		Entry string `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &said); err != nil {
		t.Fatal(err)
	}
	var latest *Entry
	for range keepEntries {
		latest, _ = sp.Reply(mainThread, "unread", "", nil)
	}
	sp.flush()
	want := mainChatRead{ID: legacy.ID, Latest: latest.ID, FirstUnread: first.ID, Unread: keepEntries + 2}
	requireMainChatRead(t, call("GET", path, nil), want)
	for _, bad := range []string{other.ID, event.ID, "e999999", "", "t1"} {
		if rec := call("POST", path, map[string]string{"id": bad}); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid cursor %q returned %d: %s", bad, rec.Code, rec.Body)
		}
	}
	want.ID, want.FirstUnread, want.Unread = first.ID, said.Entry, keepEntries+1
	requireMainChatRead(t, call("POST", path, map[string]string{"id": first.ID}), want)
	requireMainChatRead(t, call("POST", path, map[string]string{"id": legacy.ID}), want)
	// Open a fresh hub against the persisted SQLite database.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := restarted.db.Close(); err != nil {
			t.Error(err)
		}
	})
	if restarted.mainRead != want {
		t.Fatalf("read cursor on restart = %+v, want %+v", restarted.mainRead, want)
	}
}

func openMainChatReadStream(t *testing.T, url, token string) func() mainChatRead {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("SSE returned %s", res.Status)
	}
	reader := bufio.NewReader(res.Body)
	return func() mainChatRead {
		t.Helper()
		for {
			event, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if event != "event: super\n" {
				continue
			}
			frame, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var v superView
			if err := json.Unmarshal(frame[len("data: "):], &v); err != nil {
				t.Fatal(err)
			}
			return v.Read
		}
	}
}

func TestMainChatReadBroadcast(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	srv := httptest.NewServer(sp.s.Routes())
	t.Cleanup(srv.Close)
	first, _ := sp.Reply(mainThread, "shown on both devices", "", nil)
	latest, _ := sp.Reply(mainThread, "newer message", "", nil)
	a := openMainChatReadStream(t, srv.URL, sp.s.token)
	b := openMainChatReadStream(t, srv.URL, sp.s.token)
	want := mainChatRead{Latest: latest.ID, FirstUnread: first.ID, Unread: 2}
	for i, next := range []func() mainChatRead{a, b} {
		if got := next(); got != want {
			t.Fatalf("client %d initial state = %+v, want %+v", i+1, got, want)
		}
	}
	// Verify that the POST wakes the SSE subscribers independently of the periodic tick.
	update, unsubscribe := sp.subscribe()
	defer unsubscribe()
	want.ID, want.FirstUnread, want.Unread = first.ID, latest.ID, 1
	requireMainChatRead(t, call("POST", "/api/super/read", map[string]string{"id": first.ID}), want)
	select {
	case <-update:
	default:
		t.Fatal("the read advance did not wake subscribers")
	}
	for i, next := range []func() mainChatRead{a, b} {
		if got := next(); got != want {
			t.Fatalf("client %d update = %+v, want %+v", i+1, got, want)
		}
	}
}

func TestMainChatReadConcurrentAdvance(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	const count = 8
	type result struct {
		id     string
		status int
		body   string
	}
	ids := make([]string, count)
	for i := range ids {
		e, _ := sp.Reply(mainThread, fmt.Sprint(i), "", nil)
		ids[i] = e.ID
	}
	done := make(chan result, count)
	start := make(chan struct{})
	for _, id := range ids {
		go func() {
			<-start
			rec := call("POST", "/api/super/read", map[string]string{"id": id})
			done <- result{id, rec.Code, strings.TrimSpace(rec.Body.String())}
		}()
	}
	close(start)
	for range ids {
		r := <-done
		if r.status != http.StatusOK {
			t.Errorf("advance %s = %d: %s", r.id, r.status, r.body)
		}
	}
	latest := ids[len(ids)-1]
	requireMainChatRead(t, call("GET", "/api/super/read", nil), mainChatRead{ID: latest, Latest: latest})
}
