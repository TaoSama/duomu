package duomu

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// queryCaptureConnector wraps a sqlite connection and records every Query
// statement, letting tests assert which SQL actually ran during a flush.
type queryCaptureConnector struct {
	dsn     string
	mu      sync.Mutex
	queries []string
}

func (c *queryCaptureConnector) Driver() driver.Driver { return &sqlite.Driver{} }

func (c *queryCaptureConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &queryCaptureConn{Conn: conn, parent: c}, nil
}

type queryCaptureConn struct {
	driver.Conn
	parent *queryCaptureConnector
}

func (c *queryCaptureConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.parent.mu.Lock()
	c.parent.queries = append(c.parent.queries, query)
	c.parent.mu.Unlock()
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *queryCaptureConnector) reset() {
	c.mu.Lock()
	c.queries = nil
	c.mu.Unlock()
}

func (c *queryCaptureConnector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.queries))
	copy(out, c.queries)
	return out
}

func (c *queryCaptureConnector) entryReconcileScans() int {
	n := 0
	for _, q := range c.snapshot() {
		if strings.HasPrefix(q, "SELECT data FROM entries") {
			n++
		}
	}
	return n
}

func (c *queryCaptureConnector) projectHistoryScans() int {
	n := 0
	for _, q := range c.snapshot() {
		if strings.Contains(q, "json_extract(data,'$.cwd')") || strings.Contains(q, "json_extract(data, '$.cwd')") {
			n++
		}
	}
	return n
}

func searchDocExists(t *testing.T, db *sql.DB, docID string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE doc_id=?`, docID).Scan(&n); err != nil {
		t.Fatalf("count search doc %q: %v", docID, err)
	}
	return n > 0
}

func TestDeleteSearchDocReportsExistence(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	doc := searchDoc{DocID: "entry:e1", Kind: searchKindEntry, Title: "t", Body: "b"}.withHash()
	if err := upsertSearchDoc(db, doc); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := deleteSearchDoc(tx, "entry:e1")
	if err != nil || !deleted {
		t.Fatalf("first delete = (%v, %v), want (true, nil)", deleted, err)
	}
	deleted, err = deleteSearchDoc(tx, "entry:e1")
	if err != nil || deleted {
		t.Fatalf("second delete = (%v, %v), want (false, nil)", deleted, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// A removed entry lingers in the in-memory working set until pruned, so every
// periodic flush used to re-run the topic/file aggregate reconciliation with
// full table scans. Reconciliation must run only on the flush that actually
// deletes the entry's search doc; surviving sources keep their aggregates.
func TestRemovedEntryFlushReconcilesAggregatesOnce(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().Truncate(time.Second)
	st := defaultState()
	st.Threads[mainThread] = &Thread{ID: mainThread, LastAt: now}
	e1 := &Entry{ID: "e1", Role: "user", Thread: mainThread, Text: "see /repo/a.png please", Topic: "Alpha", At: now}
	e2 := &Entry{ID: "e2", Role: "collie", Thread: mainThread, Text: "handled", Topic: "Alpha", At: now.Add(time.Second)}
	e3 := &Entry{ID: "e3", Role: "user", Thread: mainThread, Text: "solo message", Topic: "Beta", At: now.Add(2 * time.Second)}
	st.Entries = []*Entry{e1, e2, e3}

	hashes := map[string]string{}
	save := func() {
		t.Helper()
		if err := saveStateWithKVAndSearchCache(db, st, nil, nil, hashes); err != nil {
			t.Fatal(err)
		}
	}
	save()
	for _, id := range []string{"entry:e1", "entry:e2", "entry:e3", "topic:alpha", "topic:beta", "file:/repo/a.png"} {
		if !searchDocExists(t, db, id) {
			t.Fatalf("doc %q missing after initial flush", id)
		}
	}

	// Remove e1 (only source of the file doc) and e3 (only source of topic beta).
	e1.Removed = true
	e3.Removed = true
	save()
	if searchDocExists(t, db, "entry:e1") || searchDocExists(t, db, "entry:e3") {
		t.Fatal("removed entry docs must be deleted")
	}
	if searchDocExists(t, db, "file:/repo/a.png") {
		t.Fatal("file doc without a surviving source must be deleted")
	}
	if searchDocExists(t, db, "topic:beta") {
		t.Fatal("topic doc without a surviving source must be deleted")
	}
	if !searchDocExists(t, db, "topic:alpha") {
		t.Fatal("topic alpha still has surviving entry e2 and must be refreshed, not deleted")
	}
	if !searchDocExists(t, db, "entry:e2") {
		t.Fatal("surviving entry doc must stay indexed")
	}
	if _, ok := hashes["entry:e1"]; ok {
		t.Fatal("deleted doc hash must be dropped from the search cache")
	}

	// Repeated flushes while the removed entries still sit in memory must stay
	// stable: the gate skips reconciliation when no entry doc is deleted.
	hashSnapshot := map[string]string{}
	for k, v := range hashes {
		hashSnapshot[k] = v
	}
	save()
	save()
	if len(hashes) != len(hashSnapshot) {
		t.Fatalf("search hash cache changed on no-op flushes: %d -> %d", len(hashSnapshot), len(hashes))
	}
	for _, id := range []string{"topic:alpha", "entry:e2"} {
		if !searchDocExists(t, db, id) {
			t.Fatalf("doc %q vanished on a no-op flush", id)
		}
	}
	for _, id := range []string{"entry:e1", "entry:e3", "topic:beta", "file:/repo/a.png"} {
		if searchDocExists(t, db, id) {
			t.Fatalf("doc %q reappeared on a no-op flush", id)
		}
	}
}

// A no-op flush (removed entries still in memory, their docs already gone)
// must not run any history scan for aggregate reconciliation.
func TestRemovedEntryNoopFlushSkipsHistoryScans(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	setup, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	counter := &queryCaptureConnector{dsn: "file:" + path}
	db := sql.OpenDB(counter)
	defer db.Close()
	db.SetMaxOpenConns(1)

	now := time.Now().Truncate(time.Second)
	st := defaultState()
	st.Threads[mainThread] = &Thread{ID: mainThread, LastAt: now}
	e1 := &Entry{ID: "e1", Role: "user", Thread: mainThread, Text: "see /repo/a.png please", Topic: "Alpha", At: now}
	st.Entries = []*Entry{e1}
	if err := saveStateWithKVAndSearchCache(db, st, nil, nil, map[string]string{}); err != nil {
		t.Fatal(err)
	}

	e1.Removed = true
	counter.queries = nil
	if err := saveStateWithKVAndSearchCache(db, st, nil, nil, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if counter.entryReconcileScans() == 0 {
		t.Fatal("the flush that deletes the entry doc must run aggregate reconciliation scans")
	}

	counter.queries = nil
	if err := saveStateWithKVAndSearchCache(db, st, nil, nil, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if got := counter.entryReconcileScans(); got != 0 {
		t.Fatalf("no-op flush ran %d history reconcile scans, want 0", got)
	}
}
