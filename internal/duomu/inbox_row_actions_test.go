package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestInboxPinAndGuardedRead(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest("fake", "receive")
	at := time.Now().UTC()
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "chat", ID: "1", At: at, Live: true, Text: "first"})
	if err != nil {
		t.Fatal(err)
	}

	post := func(handler http.HandlerFunc, path string, body any, status int) string {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("POST", path, bytes.NewReader(data)))
		if w.Code != status {
			t.Fatalf("%s: want %d, got %d: %s", path, status, w.Code, w.Body)
		}
		return w.Body.String()
	}

	post(h.s.inboxPin, "/api/inbox/pin", map[string]any{"id": c.ID}, 400)
	post(h.s.inboxPin, "/api/inbox/pin", map[string]any{"id": c.ID, "pinned": true}, 200)
	if saved, _ := newExtStore(sp.db).conv(c.ID); !saved.Pinned || saved.Unread != 1 {
		t.Fatalf("persisted pin: %+v", saved)
	}

	start := inboxReadPosition{LastAt: c.LastAt, Unread: c.Unread, AppUnread: c.AppUnread}
	c, _, err = h.fileIncoming(m, incomingMsg{Chat: "chat", ID: "2", At: at.Add(time.Millisecond), Live: true, Text: "second"})
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"ids": []string{c.ID}, "if_current": start}
	post(h.s.inboxRead, "/api/inbox/read", body, 409)
	if latest, _ := h.store.conv(c.ID); !latest.Pinned || latest.Unread != 2 {
		t.Fatalf("stale read changed state: %+v", latest)
	}

	body["if_current"] = inboxReadPosition{LastAt: c.LastAt, Unread: c.Unread, AppUnread: c.AppUnread}
	post(h.s.inboxRead, "/api/inbox/read", body, 200)
	if saved, _ := newExtStore(sp.db).conv(c.ID); !saved.Pinned || saved.Unread != 0 || saved.ReadBase != 2 {
		t.Fatalf("guarded read changed pin or did not save: %+v", saved)
	}

	for _, tc := range []struct {
		name      string
		appUnread int
	}{
		{"opened in Collie", c.AppUnread},
		{"read in the original app", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := h.store.update(c.ID, func(c *InboxConv) { c.appRead(tc.appUnread, nil) }); !ok {
				t.Fatal("could not update read state")
			}
			if got := post(h.s.inboxRead, "/api/inbox/read", body, 200); got != "{\"read\":0}\n" {
				t.Fatalf("already read: %q", got)
			}
		})
	}

	post(h.s.inboxPin, "/api/inbox/pin", map[string]any{"id": c.ID, "pinned": false}, 200)
	if saved, _ := newExtStore(sp.db).conv(c.ID); saved.Pinned {
		t.Fatalf("unpin did not save: %+v", saved)
	}
}
