package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func queryPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain %q: %v", query, err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan.String()
}

type sayAck struct {
	Entry, Trigger, Text, Topic string
	Replayed                    bool
}

func sayWithClientID(t *testing.T, sp *Super, text, clientID string) sayAck {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.superSay(rec, httptest.NewRequest(http.MethodPost, "/api/super/say",
		strings.NewReader(fmt.Sprintf(`{"text":%q,"client_id":%q,"report_replay":true}`, text, clientID))))
	if rec.Code != http.StatusOK {
		t.Errorf("say %s: %d %s", clientID, rec.Code, rec.Body)
	}
	var ack sayAck
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Error(err)
	}
	return ack
}

func assertStoredMessages(t *testing.T, sp *Super, want int) {
	t.Helper()
	sp.flush()
	var entries, triggers int
	if err := sp.db.QueryRow(`SELECT (SELECT count(*) FROM entries WHERE data->>'role'='user'),
		(SELECT count(*) FROM triggers WHERE source='chat')`).Scan(&entries, &triggers); err != nil {
		t.Fatal(err)
	}
	if entries != want || triggers != want {
		t.Fatalf("stored entries=%d triggers=%d, want %d each", entries, triggers, want)
	}
}

func TestClientMessageLookupUsesClientIDIndex(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	plan := queryPlan(t, sp.db, `SELECT id FROM entries WHERE `+clientMessageWhere, "client", mainThread)
	if !strings.Contains(plan, "entries_client_id") || strings.Contains(plan, "entries_thread") {
		t.Fatalf("a send reads the whole chat to look for its client ID:\n%s", plan)
	}
}

// The planner hint must only change how the row is found, never which one.
func TestClientMessageLookupMatchesThreadScan(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	rng := rand.New(rand.NewSource(1))
	pick := func(from ...string) string { return from[rng.Intn(len(from))] }
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := range 2000 {
		e := &Entry{ID: fmt.Sprintf("e%d", i+1), Role: pick("user", "collie", "event"), Thread: pick(mainThread, "", "webhook:demo"), Text: "text"}
		if rng.Intn(3) > 0 {
			e.ClientID = fmt.Sprintf("client-%d", rng.Intn(400))
		}
		if err := writeEntry(tx, e); err != nil {
			t.Fatal(err)
		}
	}
	find := func(where, clientID string) string {
		var id string
		if err := tx.QueryRow(`SELECT id FROM entries WHERE `+where, clientID, mainThread).Scan(&id); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		return id
	}
	const scan = `data->>'client_id' = ? AND thread = ? AND data->>'role' = 'user' ORDER BY n LIMIT 1`
	found := 0
	for i := range 420 {
		id := fmt.Sprintf("client-%d", i)
		got, want := find(clientMessageWhere, id), find(scan, id)
		if got != want {
			t.Fatalf("%s: got %q, want %q", id, got, want)
		}
		if got != "" {
			found++
		}
	}
	if found < 100 {
		t.Fatalf("only %d client IDs matched; the comparison proves little", found)
	}
}

func TestSuperSayConcurrentResendsStoreOneMessage(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	const messages, resends = 5, 8
	acks := make([][resends]sayAck, messages)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for m := range messages {
		for r := range resends {
			wg.Go(func() {
				<-start
				acks[m][r] = sayWithClientID(t, sp, fmt.Sprintf("message %d", m), fmt.Sprintf("client-%d", m))
			})
		}
	}
	close(start)
	wg.Wait()
	seen := map[string]bool{}
	for m := range messages {
		stored := 0
		for _, ack := range acks[m] {
			want := acks[m][0]
			want.Replayed = ack.Replayed
			if ack != want || ack.Entry == "" || ack.Trigger == "" || ack.Text != fmt.Sprintf("message %d", m) {
				t.Fatalf("message %d: acknowledgements differ: %+v and %+v", m, ack, acks[m][0])
			}
			if !ack.Replayed {
				stored++
			}
		}
		if stored != 1 {
			t.Fatalf("message %d: %d acknowledgements say it is new, want 1", m, stored)
		}
		seen[acks[m][0].Entry] = true
	}
	if len(seen) != messages {
		t.Fatalf("%d messages share %d acknowledgements", messages, len(seen))
	}
	assertStoredMessages(t, sp, messages)
}

func TestSuperSayResendAfterRestartStoresOneMessage(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	first := sayWithClientID(t, sp, "看下会话", "client-1")
	sp.flush()
	sp = reopenRouterHub(t, sp)
	want := first
	want.Replayed = true
	if again := sayWithClientID(t, sp, "看下会话", "client-1"); first.Replayed || again != want {
		t.Fatalf("resend after a restart: %+v, want %+v", again, want)
	}
	// What the page adds by then does not matter: the message is there already.
	if again := sayWithClientID(t, sp, "看下会话，还有新消息", "client-1"); again != want {
		t.Fatalf("resend made anew: %+v, want %+v", again, want)
	}
	assertStoredMessages(t, sp, 1)
	// Same text under a new client ID is a new message, not a resend.
	if next := sayWithClientID(t, sp, "看下会话", "client-2"); next.Entry == first.Entry || next.Replayed {
		t.Fatalf("a new message was taken for a resend: %+v", next)
	}
	assertStoredMessages(t, sp, 2)
}
