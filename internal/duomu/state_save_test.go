package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newSaveTestSuper(tb testing.TB, history int) *Super {
	tb.Helper()
	dir := tb.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	})
	sp := &Super{db: db, dir: dir, st: defaultState(), searchHashes: map[string]string{}, routerDebounceDisabled: true}
	sp.s = withTestSuper(&Server{}, sp)
	text := strings.Repeat("retained conversation text ", 300)
	for range history {
		sp.addEntryLocked("collie", mainThread, text, "", "")
		tr, th := sp.prepareTriggerLocked("test", mainThread, "test", text, "", "", "")
		sp.publishTriggerLocked(tr, th)
		tr.Status = "delivered"
	}
	if err := sp.flushLocked(); err != nil {
		tb.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TEMP TABLE save_writes (kind TEXT);
		CREATE TEMP TRIGGER count_entry_insert AFTER INSERT ON entries BEGIN INSERT INTO save_writes VALUES ('entry'); END;
		CREATE TEMP TRIGGER count_entry_update AFTER UPDATE ON entries BEGIN INSERT INTO save_writes VALUES ('entry'); END;
		CREATE TEMP TRIGGER count_trigger_update AFTER UPDATE ON triggers BEGIN INSERT INTO save_writes VALUES ('trigger'); END;
		CREATE TEMP TRIGGER count_thread_update AFTER UPDATE ON threads BEGIN INSERT INTO save_writes VALUES ('thread'); END;
		CREATE TEMP TRIGGER count_timer_update AFTER UPDATE ON timers BEGIN INSERT INTO save_writes VALUES ('timer'); END;
	`); err != nil {
		tb.Fatal(err)
	}
	return sp
}

func TestStateSaveConcurrentMessagesWriteOnlyChanges(t *testing.T) {
	sp := newSaveTestSuper(t, keepEntries)
	const senders = 12
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range senders {
		wg.Go(func() {
			<-start
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"text":"message %d","client_id":"client-%d"}`, i, i)))
			rec := httptest.NewRecorder()
			sp.s.superSay(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("send %d: %d %s", i, rec.Code, rec.Body.String())
			}
		})
	}
	wg.Go(func() {
		<-start
		for range 2 {
			sp.mu.Lock()
			err := sp.flushLocked()
			sp.mu.Unlock()
			if err != nil {
				t.Errorf("concurrent flush: %v", err)
			}
		}
	})
	close(start)
	wg.Wait()
	clearWrites := func() {
		t.Helper()
		if _, err := sp.db.Exec("DELETE FROM save_writes"); err != nil {
			t.Fatal(err)
		}
	}
	// A flush trims the thread only after saving. The last send may fall
	// before or after either concurrent flush. Apply the same trim in both
	// cases, and check its writes separately from the buffered reply.
	clearWrites()
	sp.mu.Lock()
	sp.st.trim()
	sp.dirty = true
	err := sp.flushLocked()
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var threads, others int
	if err := sp.db.QueryRow("SELECT count(*) FILTER (WHERE kind = 'thread'), count(*) FILTER (WHERE kind <> 'thread') FROM save_writes").Scan(&threads, &others); err != nil {
		t.Fatal(err)
	}
	if threads > 1 || others != 0 {
		t.Errorf("a save after the sends wrote %d thread rows and %d others, want at most the shortened thread", threads, others)
	}
	clearWrites()
	sp.mu.Lock()
	added := sp.addEntryLocked("collie", mainThread, "new buffered reply", "", "")
	err = sp.flushLocked()
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := sp.db.QueryRow("SELECT count(*) FROM save_writes").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	t.Logf("state rows written after concurrent sends and one buffered reply: %d", rows)
	if rows != 1 {
		t.Errorf("unexpected write amplification: %d state rows", rows)
	}
	if e := loadEntryByID(sp.db, added.ID); e == nil || e.Text != added.Text {
		t.Fatalf("buffered reply missing after flush: %+v", e)
	}
	if err := sp.db.QueryRow("SELECT count(*) FROM entries WHERE data->>'role' = 'user'").Scan(&rows); err != nil || rows != senders {
		t.Fatalf("durable concurrent messages: %d, %v", rows, err)
	}
}

func TestStateSaveClearPendingWritesOnlyMetadata(t *testing.T) {
	sp := newSaveTestSuper(t, 3)
	entry := sp.addEntryReplyLocked("collie", mainThread, "check result", "", "", nil, nil, true)
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec("DELETE FROM save_writes"); err != nil {
		t.Fatal(err)
	}
	if err := sp.commitClearPendingLocked([]string{entry.ID}, nil, sp.now()); err != nil {
		t.Fatal(err)
	}
	var writes int
	if err := sp.db.QueryRow("SELECT count(*) FROM save_writes").Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("clear rewrote %d state rows: %v", writes, err)
	}
	st, err := loadState(sp.db)
	if err != nil || !st.Dismissed[entry.ID] {
		t.Fatalf("dismissal missing after reload: %v", err)
	}
}

func TestStateSaveCoalescesTimerChangesAndTracksDirectCommit(t *testing.T) {
	sp := newSaveTestSuper(t, 3)
	tm := &Timer{ID: "timer-fixture", Text: "before", Enabled: true}
	sp.st.Timers = append(sp.st.Timers, tm)
	sp.changed()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		tm.Text = fmt.Sprintf("update %d", i)
		sp.changed()
	}
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	var writes int
	if err := sp.db.QueryRow("SELECT count(*) FROM save_writes WHERE kind = 'timer'").Scan(&writes); err != nil || writes != 1 {
		t.Fatalf("timer writes = %d, want 1: %v", writes, err)
	}
	// A committed out-of-band change can be followed by a return to exactly
	// the previous buffered value. The second mutation must still be saved.
	tm.Text = "direct write"
	if err := writeTimerRow(sp.db, tm); err != nil {
		t.Fatal(err)
	}
	tm.Text = "update 99"
	sp.changed()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := sp.db.QueryRow("SELECT data->>'text' FROM timers WHERE id = ?", tm.ID).Scan(&stored); err != nil || stored != tm.Text {
		t.Fatalf("durable reverted text = %q, want %q: %v", stored, tm.Text, err)
	}
}

func TestStateSaveRollbackAndShutdownFlush(t *testing.T) {
	sp := newSaveTestSuper(t, 3)
	e := sp.addEntryLocked("collie", mainThread, "buffered until shutdown", "", "")
	seq := sp.st.Seq
	var priorSeq int
	if err := sp.db.QueryRow("SELECT v FROM kv WHERE k = 'seq'").Scan(&priorSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER reject_save BEFORE INSERT ON search_docs
		WHEN new.doc_id = 'entry:' || (SELECT id FROM entries ORDER BY n DESC LIMIT 1)
		BEGIN SELECT RAISE(ABORT, 'injected index failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := sp.advanceMainChatReadLocked(e.ID); err == nil {
		t.Fatal("read advance unexpectedly survived the index failure")
	}
	if e2 := loadEntryByID(sp.db, e.ID); e2 != nil {
		t.Fatalf("uncommitted entry visible after rollback: %+v", e2)
	}
	var savedSeq int
	if err := sp.db.QueryRow("SELECT v FROM kv WHERE k = 'seq'").Scan(&savedSeq); err != nil || savedSeq != priorSeq {
		t.Fatalf("sequence after rollback = %d, want %d: %v", savedSeq, priorSeq, err)
	}
	if sp.mainRead.ID == e.ID || !sp.dirty {
		t.Fatalf("read cursor published or dirty bit lost: %+v, dirty %v", sp.mainRead, sp.dirty)
	}
	if _, err := sp.db.Exec("DROP TRIGGER reject_save"); err != nil {
		t.Fatal(err)
	}
	sp.FlushForShutdown()
	reopened, err := openDB(filepath.Join(sp.dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	if stored := loadEntryByID(reopened, e.ID); stored == nil || stored.Text != e.Text {
		t.Fatalf("reply missing after restart: %+v", stored)
	}
	if err := reopened.QueryRow("SELECT v FROM kv WHERE k = 'seq'").Scan(&savedSeq); err != nil || savedSeq != seq {
		t.Fatalf("sequence after shutdown = %d, want %d: %v", savedSeq, seq, err)
	}
	var indexRows int
	if err := reopened.QueryRow("SELECT count(*) FROM search_docs WHERE doc_id = ?", "entry:"+e.ID).Scan(&indexRows); err != nil || indexRows != 1 {
		t.Fatalf("search doc after shutdown = %d: %v", indexRows, err)
	}
}

func TestStateSaveProcessExit(t *testing.T) {
	const exitPath = "DUOMU_TEST_SAVE_EXIT_DIR"
	if dir := os.Getenv(exitPath); dir != "" {
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatal(err)
		}
		sp := &Super{db: db, st: defaultState(), routerDebounceDisabled: true}
		entry, trigger, err := sp.sayWithOptionsLocked("acknowledged message", "", "", "", "exit-client", false, false, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if entry.ID != "e1" || trigger.ID != "t2" {
			t.Fatalf("unexpected persisted IDs: %s, %s", entry.ID, trigger.ID)
		}
		e := sp.addEntryLocked("collie", mainThread, "durable cursor target", "", "")
		if err := sp.advanceMainChatReadLocked(e.ID); err != nil {
			t.Fatal(err)
		}
		// Exit without Close or the scheduler's final flush. The parent
		// opens the SQLite WAL as a new process would.
		os.Exit(0)
	}
	dir := t.TempDir()
	codexHome := filepath.Join(dir, "codex")
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestStateSaveProcessExit$")
	cmd.Env = append(os.Environ(), exitPath+"="+dir, "CODEX_HOME="+codexHome)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child writer failed: %v: %s", err, output)
	}
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if st.Seq != 3 || len(st.Triggers) != 1 || len(st.Entries) != 2 || st.Triggers[0].ID != "t2" {
		t.Fatalf("restarted state lost message or sequence: seq=%d, triggers=%d, entries=%d", st.Seq, len(st.Triggers), len(st.Entries))
	}
	read, err := loadMainChatRead(db)
	if err != nil || read.ID != "e3" || read.Unread != 0 {
		t.Fatalf("restarted read cursor: %+v, %v", read, err)
	}
}

func BenchmarkStateSaveOneEntry(b *testing.B) {
	for _, history := range []int{0, keepEntries} {
		b.Run(fmt.Sprintf("history-%d", history), func(b *testing.B) {
			sp := newSaveTestSuper(b, history)
			b.ReportAllocs()
			b.ResetTimer()
			var wait time.Duration
			for range b.N {
				sp.mu.Lock()
				sp.addEntryLocked("collie", mainThread, "one buffered reply", "", "")
				waiting := make(chan time.Time, 1)
				done := make(chan time.Duration, 1)
				go func() {
					start := time.Now()
					waiting <- start
					sp.mu.Lock()
					sp.mu.Unlock()
					done <- time.Since(start)
				}()
				<-waiting
				err := sp.flushLocked()
				sp.mu.Unlock()
				wait += <-done
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(wait.Nanoseconds())/float64(b.N), "ns/lock-wait")
			b.StopTimer()
			var rows int
			if err := sp.db.QueryRow("SELECT count(*) FROM save_writes").Scan(&rows); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(rows)/float64(b.N), "state-rows/op")
		})
	}
}
