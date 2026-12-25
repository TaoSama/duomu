package duomu

import (
	"context"
	"log"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	observedRecallPersistTimeout = 10 * time.Second
	observedRecallLockPoll       = 20 * time.Millisecond
	observedRecallMaxBackoff     = time.Second
)

type observedRecallKey struct{ conv, id string }

type observedRecallBatch struct {
	entries map[observedRecallKey]time.Time
	done    chan struct{}
}

// recordObservedRecalls publishes recalls immediately. The caller's budget
// only limits its wait for persistence. The writer owns persistence and retries.
func (st *extStore) recordObservedRecalls(ctx context.Context, conv string, ids []string, now time.Time) error {
	if st == nil || conv == "" || len(ids) == 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	batch, writer, err := st.enqueueObservedRecalls(conv, ids, now)
	if err != nil || batch == nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, observedRecallPersistTimeout)
	defer cancel()
	select {
	case <-batch:
		return nil
	case <-writer:
		select {
		case <-batch:
			return nil
		default:
			return context.Canceled
		}
	case <-wait.Done():
		return nil
	}
}

func (st *extStore) enqueueObservedRecalls(conv string, ids []string, now time.Time) (batch, writer <-chan struct{}, err error) {
	st.recallMu.Lock()
	defer st.recallMu.Unlock()
	if st.observedRecalls == nil {
		st.observedRecalls = make(map[string]map[string]time.Time)
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		cached := st.observedRecalls[conv]
		if cached == nil {
			cached = make(map[string]time.Time)
			st.observedRecalls[conv] = cached
		}
		if now.After(cached[id]) {
			cached[id] = now
		}
		if st.db == nil || st.recallClosed {
			continue
		}
		if st.recallPending == nil {
			st.recallPending = &observedRecallBatch{entries: make(map[observedRecallKey]time.Time), done: make(chan struct{})}
		}
		key := observedRecallKey{conv, id}
		if now.After(st.recallPending.entries[key]) {
			st.recallPending.entries[key] = now
		}
		batch = st.recallPending.done
	}
	if st.recallClosed {
		return nil, nil, context.Canceled
	}
	if batch != nil && st.recallWriter == nil {
		ctx, cancel := context.WithCancel(context.Background())
		st.recallCancel = cancel
		st.recallWriter = make(chan struct{})
		go st.writeObservedRecalls(ctx)
	}
	return batch, st.recallWriter, nil
}

func (st *extStore) writeObservedRecalls(ctx context.Context) {
	for {
		st.recallMu.Lock()
		batch := st.recallPending
		if batch == nil || ctx.Err() != nil {
			st.recallCancel()
			close(st.recallWriter)
			st.recallWriter = nil
			st.recallMu.Unlock()
			return
		}
		st.recallPending = nil
		st.recallMu.Unlock()

		for backoff := observedRecallLockPoll; ctx.Err() == nil; backoff = min(2*backoff, observedRecallMaxBackoff) {
			if err := st.persistObservedRecalls(ctx, batch.entries); err == nil {
				close(batch.done)
				break
			} else if ctx.Err() == nil {
				log.Printf("ext: retry persisting observed recalls: %v", err)
			}
			timer := time.NewTimer(backoff)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
		}
	}
}

// closeRecallWriter stops admissions and waits for queued recalls before the
// owner closes the shared database or exits. On deadline it cancels and joins
// the writer so even a stuck store lock cannot strand a goroutine.
func (st *extStore) closeRecallWriter(ctx context.Context) error {
	st.recallMu.Lock()
	st.recallClosed = true
	done, cancel := st.recallWriter, st.recallCancel
	st.recallMu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		cancel()
		<-done
		return ctx.Err()
	}
}

func (st *extStore) persistObservedRecalls(ctx context.Context, entries map[observedRecallKey]time.Time) error {
	if !st.mu.TryLock() {
		ticker := time.NewTicker(observedRecallLockPoll)
		defer ticker.Stop()
		for !st.mu.TryLock() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
	defer st.mu.Unlock()
	// Give SQLite a full attempt budget once the store lock is available.
	ctx, cancel := context.WithTimeout(ctx, observedRecallPersistTimeout)
	defer cancel()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	recalledView := &extproto.MessageView{Kind: "recalled"}
	for key, at := range entries {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ext_msg_recalls(conv,id,at) VALUES(?,?,?)
			ON CONFLICT(conv,id) DO UPDATE SET at=MAX(at, excluded.at)`, key.conv, key.id, at.UnixMilli()); err != nil {
			return err
		}
		if _, err := updateInboxMsgView(tx, key.conv, key.id, inboxRecallText, recalledView); err != nil {
			return err
		}
	}
	return tx.Commit()
}
