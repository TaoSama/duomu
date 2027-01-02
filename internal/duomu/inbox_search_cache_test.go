package duomu

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

var inboxSearchTestVisits atomic.Int64

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("inbox_search_test_visit", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		inboxSearchTestVisits.Add(1)
		return args[0], nil
	})
}

const inboxSearchTestHistory = 20000

func newInboxSearchProbe(t testing.TB, history int, trace bool) (*Server, *sql.DB) {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	s := &Server{}
	s.setExt(&extHost{store: newExtStore(db)})
	execInboxSearchProbe(t, db, `INSERT INTO ext_convs VALUES ('demo:chat', 'demo', 0, '{"on":true}')`)
	execInboxSearchProbe(t, db, `INSERT INTO ext_msgs
		WITH RECURSIVE history(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM history WHERE n < ?)
		SELECT 'demo:chat', printf('m%d', n), n, json_object('text', ?, 'sender_name', 'A')
		FROM history`, history, strings.Repeat("old conversation history ", 12))
	// Shadow reads on this connection. Writes to main.ext_msgs and its
	// production triggers still use the real table.
	if trace {
		execInboxSearchProbe(t, db, `CREATE TEMP VIEW ext_msgs AS
			SELECT conv, id, at, inbox_search_test_visit(data) AS data FROM main.ext_msgs`)
	}
	return s, db
}

func execInboxSearchProbe(t testing.TB, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func requestInboxSearchProbe(t testing.TB, s *Server, query string) string {
	t.Helper()
	w := inboxSearchProbe(s, query)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
	return strings.TrimSpace(w.Body.String())
}

func inboxSearchProbe(s *Server, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.inboxSearch(w, httptest.NewRequest(http.MethodGet, "/api/inbox/search?q="+query, nil))
	return w
}

func TestInboxSearchReusesSameQuery(t *testing.T) {
	s, _ := newInboxSearchProbe(t, 100, true)
	before := inboxSearchTestVisits.Load()
	for i, query := range []string{"no-match", "NO-MATCH", "%20no-match%20"} {
		if got := requestInboxSearchProbe(t, s, query); got != `{"matches":[]}` {
			t.Fatalf("body = %s", got)
		}
		if i == 0 {
			cold := inboxSearchTestVisits.Load() - before
			if cold < 100 {
				t.Fatalf("cold search evaluated message JSON %d times, want at least 100", cold)
			}
			before += cold
			t.Logf("cold search evaluated message JSON %d times", cold)
		}
	}
	if got := inboxSearchTestVisits.Load() - before; got != 0 {
		t.Fatalf("two repeat searches evaluated historical message JSON %d times, want 0", got)
	}
}

func BenchmarkInboxSearchSameQuery(b *testing.B) {
	for _, polls := range []int{1, 10} {
		b.Run(fmt.Sprintf("%d-polls", polls), func(b *testing.B) {
			s, _ := newInboxSearchProbe(b, inboxSearchTestHistory, false)
			b.ReportAllocs()
			// Each sample starts with a new keyword and then repeats it.
			b.ResetTimer()
			for i := range b.N {
				query := fmt.Sprintf("no-match-%d", i)
				for range polls {
					requestInboxSearchProbe(b, s, query)
				}
			}
		})
	}
}

func TestInboxSearchRefreshesOnlyChangedConversations(t *testing.T) {
	s, db := newInboxSearchProbe(t, 100, true)
	execInboxSearchProbe(t, db, `INSERT INTO ext_convs VALUES ('demo:live', 'demo', 0, '{"on":true,"unread":2}')`)
	const insert = `INSERT INTO main.ext_msgs VALUES ('demo:live', ?, 0, ?)`
	const query = "needle"
	const none = `{"matches":[]}`
	const live = `{"matches":["demo:live"]}`
	check := func(want string) int64 {
		t.Helper()
		before := inboxSearchTestVisits.Load()
		if got := requestInboxSearchProbe(t, s, query); got != want {
			t.Fatalf("body = %s, want %s", got, want)
		}
		return inboxSearchTestVisits.Load() - before
	}
	check(none)
	execInboxSearchProbe(t, db, insert, "m1", `{"text":"has needle"}`)
	if got := check(live); got == 0 || got >= 100 {
		t.Fatalf("message insert read message JSON %d times, want only the changed conversation", got)
	}

	// Read and preview metadata affect the list, but not historical membership.
	execInboxSearchProbe(t, db, `UPDATE ext_convs SET data=json_set(data, '$.unread', 0, '$.preview', 'latest') WHERE id='demo:live'`)
	execInboxSearchProbe(t, db, `UPDATE main.ext_msgs SET data=json_set(data, '$.doc_notice.seen', json('true')) WHERE conv='demo:live'`)
	if got := check(live); got != 0 {
		t.Fatalf("read metadata changes read message JSON %d times, want 0", got)
	}

	// Archive/import writes can modify the same row without going through putInboxMsg.
	execInboxSearchProbe(t, db, insert+` ON CONFLICT(conv,id) DO UPDATE SET data=excluded.data`, "m1", `{"text":"recent", "sender_name":"other"}`)
	check(none)
	execInboxSearchProbe(t, db, `UPDATE main.ext_msgs SET data=json_set(data, '$.sender_name', 'NEEDLE') WHERE conv='demo:live'`)
	check(live)

	execInboxSearchProbe(t, db, `UPDATE ext_convs SET data=json_set(data, '$.on', json('false')) WHERE id='demo:live'`)
	check(none)
	execInboxSearchProbe(t, db, `UPDATE main.ext_msgs SET data=json_set(data, '$.ref', 'reply') WHERE conv='demo:live'`)
	check(live) // Closed conversations keep matching outgoing replies.
	execInboxSearchProbe(t, db, `DELETE FROM main.ext_msgs WHERE conv='demo:live'`)
	check(none)

	execInboxSearchProbe(t, db, insert, "m2", `{"text":"needle", "ref":"reply"}`)
	check(live)
	execInboxSearchProbe(t, db, `DELETE FROM ext_convs WHERE id='demo:live'`)
	check(none)
	execInboxSearchProbe(t, db, `INSERT INTO ext_convs VALUES ('demo:live', 'demo', 0, '{"on":true}')`)
	check(live)

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM main.ext_msgs WHERE conv='demo:live'`); err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			t.Error(rollbackErr)
		}
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := check(live); got != 0 {
		t.Fatalf("rolled-back deletion read message JSON %d times, want 0", got)
	}
}

func TestInboxSearchCacheSeparatesAccountAndQuery(t *testing.T) {
	s, db := newInboxSearchProbe(t, 10, true)
	execInboxSearchProbe(t, db, `INSERT INTO ext_convs VALUES
		('demo:doc-a', 'demo', 0, '{"kind":"doc","doc_source":{"account":"account-a"}}'),
		('demo:doc-b', 'demo', 0, '{"kind":"doc","doc_source":{"account":"account-b"}}')`)
	execInboxSearchProbe(t, db, `INSERT INTO main.ext_msgs VALUES
		('demo:doc-a', 'm', 0, '{"text":"needle 中华"}'),
		('demo:doc-b', 'm', 0, '{"text":"needle 日本"}')`)
	run := &extRun{}
	s.currentExt().runs = map[string]*extRun{larkxID: run}
	check := func(account, query, want string) {
		t.Helper()
		run.mu.Lock()
		run.status.AccountID = account
		run.mu.Unlock()
		if got := requestInboxSearchProbe(t, s, query); got != want {
			t.Fatalf("account %q, query %q: body = %s, want %s", account, query, got, want)
		}
	}
	const a = `{"matches":["demo:doc-a"]}`
	const b = `{"matches":["demo:doc-b"]}`
	const none = `{"matches":[]}`
	check("account-a", "needle", a)
	check("account-b", "needle", b)
	check("", "needle", none)
	check("account-a", "%E4%B8%AD", a)
	check("account-b", "%E4%B8%AD", none)
	before := inboxSearchTestVisits.Load()
	check("account-a", "needle", a)
	if got := inboxSearchTestVisits.Load() - before; got != 0 {
		t.Fatalf("return to a cached account and query read message JSON %d times, want 0", got)
	}

	execInboxSearchProbe(t, db, `UPDATE ext_convs SET data=json_set(data, '$.doc_alias', 'canonical') WHERE id='demo:doc-a'`)
	check("account-a", "needle", none)
	check("account-b", "needle", b)
	execInboxSearchProbe(t, db, `UPDATE ext_convs
		SET data=json_set(json_remove(data, '$.doc_alias'), '$.doc_source.account', 'account-b')
		WHERE id='demo:doc-a'`)
	check("account-a", "needle", none)
	check("account-b", "%E4%B8%AD", a)
}

func TestInboxSearchConcurrentPollsAndIngest(t *testing.T) {
	s, db := newInboxSearchProbe(t, 100, true)
	const polls = 8
	before := inboxSearchTestVisits.Load()
	requestInboxSearchProbe(t, s, "different-needle")
	cold := inboxSearchTestVisits.Load() - before
	start := make(chan struct{})
	var done sync.WaitGroup
	for range polls {
		done.Go(func() {
			<-start
			w := inboxSearchProbe(s, "needle")
			if body := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || body != `{"matches":[]}` {
				t.Errorf("status = %d, body = %s, want no matches", w.Code, body)
			}
		})
	}
	before = inboxSearchTestVisits.Load()
	close(start)
	done.Wait()
	if got := inboxSearchTestVisits.Load() - before; got != cold {
		t.Fatalf("%d simultaneous polls read message JSON %d times, want %d from one scan", polls, got, cold)
	}

	execInboxSearchProbe(t, db, `INSERT INTO ext_convs VALUES ('demo:live', 'demo', 0, '{"on":true}')`)
	start = make(chan struct{})
	for range polls {
		done.Go(func() {
			<-start
			w := inboxSearchProbe(s, "needle")
			body := strings.TrimSpace(w.Body.String())
			if w.Code != http.StatusOK || (body != `{"matches":[]}` && body != `{"matches":["demo:live"]}`) {
				t.Errorf("invalid concurrent search response: %d %s", w.Code, body)
			}
		})
	}
	before = inboxSearchTestVisits.Load()
	close(start)
	execInboxSearchProbe(t, db, `INSERT INTO main.ext_msgs VALUES ('demo:live', 'm', 0, '{"text":"needle"}')`)
	done.Wait()
	if got := requestInboxSearchProbe(t, s, "needle"); got != `{"matches":["demo:live"]}` {
		t.Fatalf("after ingest, body = %s", got)
	}
	if got := inboxSearchTestVisits.Load() - before; got == 0 || got >= 100 {
		t.Fatalf("concurrent ingest read message JSON %d times, want only the changed conversation", got)
	}
}
