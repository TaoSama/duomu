package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

// Existing requests and ledgers retain the original ceiling unless a master
// explicitly approves a larger cumulative allowance.
const kbRecoveryDefaultCeiling = 30
const kbRecoveryBudgetKey = "kb_recovery_budget"

var errKBRecoveryConflict = errors.New("知识库恢复调用额度与运行电脑记录冲突，请核对恢复编号及已用次数")

// Limit is cumulative across batches. Only the owner can advance Used.
type kbRecoveryBudget struct {
	ID       string `json:"id"`
	Limit    int    `json:"limit"`
	Used     int    `json:"used"`
	Release  bool   `json:"release,omitempty"`
	Extended bool   `json:"extended,omitempty"`
}

func (b kbRecoveryBudget) valid() bool {
	return strings.TrimSpace(b.ID) != "" && b.Used >= 0 && b.Used <= b.Limit && (b.Limit <= kbRecoveryDefaultCeiling || b.Extended)
}

// The ledger travels with the KB, independently of Hub snapshots and leases.
// Published values are immutable, so heartbeats can report usage while a model
// request is in flight without waiting for SQLite.
type kbRecoveryMeter struct {
	db      *sql.DB
	mu      sync.Mutex
	current atomic.Pointer[kbRecoveryBudget]
}

func openKBRecoveryMeter(db *sql.DB) (*kbRecoveryMeter, error) {
	m := &kbRecoveryMeter{db: db}
	var raw string
	err := db.QueryRow("SELECT v FROM kv WHERE k=?", kbRecoveryBudgetKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	var saved kbRecoveryBudget
	if err := json.Unmarshal([]byte(raw), &saved); err != nil || !saved.valid() {
		return nil, errKBRecoveryConflict
	}
	m.current.Store(&saved)
	return m, nil
}

func (m *kbRecoveryMeter) active() *kbRecoveryBudget {
	if m != nil {
		if b := m.current.Load(); b != nil && !b.Release {
			return b
		}
	}
	return nil
}

func (m *kbRecoveryMeter) configure(ctx context.Context, cfg *kbRecoveryBudget) error {
	if cfg == nil && m.active() == nil {
		return nil
	}
	if m == nil || cfg == nil || !cfg.valid() {
		return errKBRecoveryConflict
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.current.Load()
	next := kbRecoveryBudget{ID: cfg.ID, Limit: cfg.Limit, Extended: cfg.Extended}
	switch {
	case prev != nil && prev.ID == cfg.ID:
		if cfg.Release {
			next = *prev
			next.Release = true
		} else {
			if prev.Release || cfg.Limit < prev.Limit {
				return errKBRecoveryConflict
			}
			next.Used = prev.Used
		}
		if next == *prev {
			return nil
		}
	case cfg.Release || prev != nil && !prev.Release:
		return errKBRecoveryConflict
	}
	return m.store(ctx, prev, next)
}

// Commit before sending. A crash or an uncertain transport failure may spend
// a slot, but no retry can use that slot again. An optional check spends
// nothing when the call stopped being wanted while it waited.
func (m *kbRecoveryMeter) reserve(ctx context.Context, id string, check func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	prev := m.active()
	if prev == nil || prev.ID != id || prev.Used >= prev.Limit {
		return errKBModelUnbound
	}
	next := *prev
	next.Used++
	if err := m.store(ctx, prev, next); err != nil {
		return fmt.Errorf("%w: cannot reserve recovery call: %w", errKBModelUnbound, err)
	}
	return nil
}

// A second process holding stale state must never overwrite a newer counter.
func (m *kbRecoveryMeter) store(ctx context.Context, prev *kbRecoveryBudget, next kbRecoveryBudget) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	var res sql.Result
	if prev == nil {
		res, err = m.db.ExecContext(ctx, "INSERT OR IGNORE INTO kv(k,v) VALUES(?,?)", kbRecoveryBudgetKey, string(raw))
	} else {
		old, marshalErr := json.Marshal(prev)
		if marshalErr != nil {
			return marshalErr
		}
		res, err = m.db.ExecContext(ctx, "UPDATE kv SET v=? WHERE k=? AND v=?", string(raw), kbRecoveryBudgetKey, string(old))
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errKBRecoveryConflict
	}
	m.current.Store(&next)
	return nil
}

func (e *kbEngine) recoveryBudgetSpent() bool {
	b := e.recovery.active()
	return b != nil && b.Used >= b.Limit
}
