package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTimerHistoryReleasesSQLiteBeforeInboxLabel(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const id = "fake:room"
	h.store.ensureConv(InboxConv{ID: id, Ext: "fake", Name: "Room"})
	tm := &Timer{ID: "m1", Thread: extThreadPrefix + id}
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, tm)
	sp.recordTimerRunStartLocked(tm, &Trigger{ID: "t1"}, time.Now())
	sp.mu.Unlock()

	// Queue the history reader behind a reserved connection, then hand it
	// SQLite while a conversation writer owns the inbox mutex.
	req := httptest.NewRequest(http.MethodGet, "/api/super/timers/m1/history", nil).WithContext(t.Context())
	req.SetPathValue("id", tm.ID)
	rec := httptest.NewRecorder()
	conn, err := sp.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.store.mu.Lock()
	before := sp.db.Stats().WaitCount
	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.s.superTimerHistory(rec, req)
	}()
	waitForSQLiteWaiter(t, sp.db, before)
	if err := conn.Close(); err != nil {
		h.store.mu.Unlock()
		t.Fatal(err)
	}
	// The capped wait lets a reader that correctly returned the connection
	// before requesting the label proceed to the write as well.
	for until := time.Now().Add(100 * time.Millisecond); sp.db.Stats().InUse == 0 && time.Now().Before(until); {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, writeErr := sp.db.ExecContext(ctx, "UPDATE ext_convs SET last_at = last_at + 1 WHERE id = ?", id)
	h.store.mu.Unlock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("history handler failed to finish")
	}
	if writeErr != nil {
		t.Fatalf("conversation write could not acquire SQLite with label lookup waiting: %v", writeErr)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ref_label":"Room"`) {
		t.Fatalf("history = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := sp.db.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Fatalf("subsequent ordinary SQLite operation: %v", err)
	}
}

func TestTimerHistoryConcurrentWithInboxRead(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const id = "fake:room"
	h.store.ensureConv(InboxConv{ID: id, Ext: "fake", Name: "Room"})
	tm := &Timer{ID: "m1", Thread: extThreadPrefix + id}
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, tm)
	for range timerHistoryMaxRuns {
		sp.recordTimerRunStartLocked(tm, &Trigger{}, time.Now())
	}
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const pairs, rounds = 4, 12
	start := make(chan struct{})
	out := make(chan error, 2*pairs)
	for range pairs {
		go func() {
			<-start
			for range rounds {
				resp, err := sp.listTimerHistory(ctx, tm.ID, "", time.Now())
				if err != nil {
					out <- err
					return
				}
				if len(resp.Runs) != timerHistoryMaxRuns || resp.Runs[0].RefLabel != "Room" {
					out <- fmt.Errorf("incomplete timer history: %+v", resp)
					return
				}
			}
			out <- nil
		}()
		go func() {
			<-start
			for range rounds {
				marked, failed := h.readConvs([]string{id})
				if len(marked) != 1 || len(failed) != 0 {
					out <- fmt.Errorf("inbox marked=%v failed=%v", marked, failed)
					return
				}
			}
			out <- nil
		}()
	}
	close(start)
	for range 2 * pairs {
		select {
		case err := <-out:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Fatal("concurrent inbox writes and history reads stalled")
		}
	}
	if _, err := sp.db.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Fatalf("shared SQLite unavailable after concurrent reads and writes: %v", err)
	}
}
