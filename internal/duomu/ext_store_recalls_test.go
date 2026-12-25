package duomu

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtStoreRecallSurvivesLongLockAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := newExtStore(db)
	now := time.Now().Truncate(time.Second)
	conv := InboxConv{ID: "fake:chat", Ext: "fake", Chat: "chat"}
	st.addMsg(InboxMsg{ID: "keep", Conv: conv.ID, Text: "keep this", At: now.Add(-time.Minute)})
	st.addMsg(InboxMsg{ID: "recalled", Conv: conv.ID, Text: "withdrawn body", At: now.Add(-time.Minute)})

	st.mu.Lock()
	locked := true
	defer func() {
		if locked {
			st.mu.Unlock()
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := st.closeRecallWriter(ctx); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if err := st.recordObservedRecalls(ctx, conv.ID, []string{"recalled"}, now); err != nil {
		t.Fatal(err)
	}
	st.recallMu.Lock()
	writer := st.recallWriter
	st.recallMu.Unlock()
	if writer == nil || !st.hasObservedRecall(conv.ID, "recalled", now) {
		t.Fatal("recall was not visible in memory while the store lock was held")
	}

	// Keep the lock past the former persistence budget. Repeated observations
	// join the same writer and collapse into a single pending key.
	time.Sleep(10*time.Second + 100*time.Millisecond)
	for range 10 {
		if err := st.recordObservedRecalls(ctx, conv.ID, []string{"other-recall", "other-recall"}, now); err != nil {
			t.Fatal(err)
		}
	}
	st.recallMu.Lock()
	sameWriter := st.recallWriter == writer
	var pending int
	if st.recallPending != nil {
		pending = len(st.recallPending.entries)
	}
	st.recallMu.Unlock()
	if !sameWriter || pending != 1 {
		t.Fatalf("repeated observations did not coalesce, same writer %t, pending %d", sameWriter, pending)
	}

	st.mu.Unlock()
	locked = false
	flush, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	if err := st.closeRecallWriter(flush); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer:
	default:
		t.Fatal("close returned before the writer exited")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var tombstones int
	if err := reopened.QueryRow("SELECT COUNT(*) FROM ext_msg_recalls WHERE conv = ? AND id = ?", conv.ID, "recalled").Scan(&tombstones); err != nil || tombstones != 1 {
		t.Fatalf("reopened SQLite has %d tombstones, error %v", tombstones, err)
	}
	resolver := (&extHost{store: newExtStore(reopened)}).contextResolver()
	win, err := resolver.Resolve(t.Context(), ContextQuery{Conv: &conv, Now: now})
	if err != nil || len(win.Items) != 1 || win.Items[0].ID != "keep" || strings.Contains(formatContextWindowBlock(win, contextFormatOpts{}), "withdrawn body") {
		t.Fatalf("reopened context = %+v, error %v", win, err)
	}
}

func TestExtStoreRecallWriterRetriesFailedTransaction(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	if _, err := sp.db.Exec("CREATE TRIGGER reject_recall BEFORE INSERT ON ext_msg_recalls BEGIN SELECT RAISE(ABORT, 'retry recall'); END"); err != nil {
		t.Fatal(err)
	}
	st := h.store
	now := time.Now()
	batch, _, err := st.enqueueObservedRecalls("test:chat", []string{"recalled"}, now)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-batch:
		t.Fatal("recall unexpectedly persisted while inserts were rejected")
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := sp.db.Exec("DROP TRIGGER reject_recall"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-batch:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not retry after SQLite recovered")
	}
}

func TestExtStoreRecallCloseCancelsBlockedWriter(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	st := h.store
	st.mu.Lock()
	defer st.mu.Unlock()
	_, writer, err := st.enqueueObservedRecalls("test:chat", []string{"recalled"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := st.closeRecallWriter(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("close while locked = %v, want deadline exceeded", err)
	}
	select {
	case <-writer:
	default:
		t.Fatal("close returned while writer still waited for the store lock")
	}
}

func TestExtStoreRecallTrimPrunesInactiveBuckets(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	st := h.store
	now := time.Now()
	old := now.Add(-inboxRecallKeep)
	st.recallMu.Lock()
	st.observedRecalls = map[string]map[string]time.Time{
		"inactive": {"expired": old},
		"mixed":    {"expired": old, "current": now},
	}
	st.recallMu.Unlock()
	st.trimRecallTombstones(now)
	st.recallMu.Lock()
	defer st.recallMu.Unlock()
	if _, ok := st.observedRecalls["inactive"]; ok || len(st.observedRecalls["mixed"]) != 1 || !st.observedRecalls["mixed"]["current"].Equal(now) {
		t.Fatalf("unexpected cache after trim: %v", st.observedRecalls)
	}
}
