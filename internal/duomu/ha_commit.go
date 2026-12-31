package duomu

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

// Resolve the registered driver once without opening a physical connection.
// Separate sqlite.Driver instances do not inherit package-level SQL functions.
var registeredSQLiteDriver = sync.OnceValues(func() (driver.Driver, error) {
	pool, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	return pool.Driver(), pool.Close()
})

// Each herd.db pool owns its fence. SQLite calls the hooks with its writer
// lock held, so they must never take haManager.mu (config saves hold it).
type leaseDriver struct {
	driver.Driver
	dsn      string
	lease    atomic.Pointer[commitLease]
	writeGen atomic.Uint64
}

type commitLease struct {
	epoch    uint64
	deadline time.Time
	now      func() time.Time
	ctx      context.Context
	cancel   context.CancelFunc
}

// Preserve database/sql's context and pool interfaces, and remove callbacks
// from the driver's global hook tables before closing a physical connection.
type sqliteConnection interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	sqlite.HookRegisterer
}
type leaseConnection struct{ sqliteConnection }

func (c leaseConnection) Close() error {
	c.RegisterPreUpdateHook(nil)
	c.RegisterRollbackHook(nil)
	c.RegisterCommitHook(nil)
	return c.sqliteConnection.Close()
}

type leaseConnector struct{ d *leaseDriver }

func (c leaseConnector) Driver() driver.Driver { return c.d }
func (c leaseConnector) Connect(context.Context) (driver.Conn, error) {
	d := c.d
	conn, err := d.Open(d.dsn)
	if err != nil {
		return nil, err
	}
	hooks := conn.(sqliteConnection)
	// A transaction may outlive the lease under which its first row changed.
	// Renewals in the same epoch extend the deadline without invalidating it.
	var first *commitLease
	hooks.RegisterPreUpdateHook(func(change sqlite.SQLitePreUpdateData) {
		// VACUUM INTO reports the rows of the copy it makes too, and ends without
		// a commit or a rollback.
		if first == nil && change.DatabaseName == "main" {
			first = d.lease.Load()
		}
	})
	hooks.RegisterRollbackHook(func() { first = nil })
	hooks.RegisterCommitHook(func() int32 {
		start, current := first, d.lease.Load()
		first = nil
		if start != nil && (current == nil || start.epoch != current.epoch || start.ctx.Err() != nil) {
			return 1
		}
		if current != nil && (current.ctx.Err() != nil || leaseOver(current.now(), current.deadline)) {
			return 1
		}
		d.writeGen.Add(1)
		return 0
	})
	return leaseConnection{&kbConnection{sqliteConnection: hooks}}, nil
}

// Called under m.mu. Planned handoffs drain handlers before changing pools.
// Expiry cancels the generation immediately, even with a blocked request.
func (m *haManager) setCommitLeaseLocked(deadline time.Time) {
	if m.db == nil {
		return
	}
	d, ok := m.db.Driver().(*leaseDriver)
	if !ok {
		return
	}
	prev := d.lease.Load()
	if deadline.IsZero() {
		if prev != nil {
			prev.cancel()
		}
		return
	}
	l := &commitLease{epoch: m.cfg.Lease.Epoch, deadline: deadline, now: m.now}
	if prev != nil && prev.epoch == l.epoch && prev.ctx.Err() == nil {
		l.ctx, l.cancel = prev.ctx, prev.cancel
	} else {
		if prev != nil {
			prev.cancel()
		}
		l.ctx, l.cancel = context.WithCancel(context.Background())
	}
	d.lease.Store(l)
}

// endCommitLeaseLocked lets a hub commit that writes without a lease from now
// on. What is under way goes on, so the lease stays, but does not end.
func (m *haManager) endCommitLeaseLocked() {
	if m.db == nil {
		return
	}
	if d, ok := m.db.Driver().(*leaseDriver); ok && d.lease.Load() != nil {
		m.setCommitLeaseLocked(m.now().AddDate(100, 0, 0))
	}
}

func (m *haManager) businessLease() *commitLease {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.db != nil {
		if d, ok := m.db.Driver().(*leaseDriver); ok {
			return d.lease.Load()
		}
	}
	return nil
}
