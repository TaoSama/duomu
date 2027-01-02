package duomu

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"modernc.org/sqlite"
)

type threadQueryConnector struct {
	dsn   string
	count int
}

func (c *threadQueryConnector) Driver() driver.Driver { return &sqlite.Driver{} }

func (c *threadQueryConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &threadQueryConn{Conn: conn, count: &c.count}, nil
}

type threadQueryConn struct {
	driver.Conn
	count *int
}

func (c *threadQueryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	*c.count++
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func TestLarkThreadListQueryCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	setup, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	tx, err := setup.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	st := defaultState()
	at := time.Now().Truncate(time.Second)
	conv := InboxConv{ID: "larkx:shared", Name: "示例群", Kind: chatGroup}
	for i := 1; i <= 40; i++ {
		root := fmt.Sprintf("root%d", i)
		thread := conv.threadOf(root)
		st.Threads[thread] = &Thread{ID: thread, LastAt: at}
		req := Trigger{ID: fmt.Sprintf("t%d", i), Thread: thread, Source: larkSource, Ref: "request", From: "requester", At: at}
		if err := writeTrigger(tx, &req); err != nil {
			t.Fatal(err)
		}
		msg := InboxMsg{ID: root, Conv: conv.ID, SenderName: "root sender", Text: root, At: at}
		if _, err := putInboxMsg(tx, msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	counter := &threadQueryConnector{dsn: "file:" + path}
	db := sql.OpenDB(counter)
	defer db.Close()
	db.SetMaxOpenConns(1)
	srv := withTestSuper(&Server{token: "test-token"}, &Super{db: db, st: st})
	srv.setExt(&extHost{store: newExtStore(db)})
	srv.currentExt().store.convs[conv.ID] = &conv
	var durations []time.Duration
	var queryCount int
	for i := 0; i < 20; i++ {
		counter.count = 0
		r := httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil)
		r.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		start := time.Now()
		srv.superTriggers(w, r)
		durations = append(durations, time.Since(start))
		queryCount = counter.count
		var payload struct {
			Summaries map[string]larkThreadSummary `json:"lark_threads"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || len(payload.Summaries) != 40 {
			t.Fatalf("summaries: %d, %v", len(payload.Summaries), err)
		}
		for i := 1; i <= 40; i++ {
			root := fmt.Sprintf("root%d", i)
			if got := payload.Summaries[conv.threadOf(root)]; got.From != "root sender" || !got.At.Equal(at) {
				t.Fatalf("summary for %s = %+v", root, got)
			}
		}
	}
	slices.Sort(durations)
	t.Logf("40 topics: %d SQL queries; endpoint latency (P50/P95) %s/%s", queryCount, durations[9], durations[18])
	if queryCount != 3 {
		t.Fatalf("query count = %d, want 3 (counts, metadata, times)", queryCount)
	}
}
