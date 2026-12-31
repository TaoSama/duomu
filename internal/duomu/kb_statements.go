package duomu

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
)

// The standalone catalog has no hub lease. Both catalogs attach statements
// to the physical connection selected by database/sql (including inside Tx).
type kbConnector struct {
	base driver.Driver
	dsn  string
}

func (c kbConnector) Driver() driver.Driver { return c.base }

func (c kbConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &kbConnection{sqliteConnection: conn.(sqliteConnection)}, nil
}

const kbStatementLimit = 128

type kbConnection struct {
	sqliteConnection
	statements map[string]*kbStatement
}

type kbStatement struct {
	driver.Stmt
	owner *kbConnection
	query string
	busy  bool
	stale bool
}

// A reprepare after CREATE INDEX can keep the old parameter sensitivity
// and use a partial index even after its predicate no longer matches.
// Treat leading comments conservatively and check every statement in scripts.
var kbPlanChange = regexp.MustCompile(`(?i)^(CREATE\b|DROP\b|ALTER\b|ANALYZE\b|--|/\*)`)

func (c *kbConnection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if len(c.statements) > 0 {
		for part := range strings.SplitSeq(query, ";") {
			if !kbPlanChange.MatchString(strings.TrimSpace(part)) {
				continue
			}
			for _, s := range c.statements {
				if s.busy {
					s.stale = true
				} else if err := s.discard(nil); err != nil {
					return nil, err
				}
			}
			break
		}
	}
	return c.sqliteConnection.ExecContext(ctx, query, args)
}

// database/sql serializes driver calls on one connection, including Rows.Close.
// An open cursor can still overlap a second query in the same transaction.
func (c *kbConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	sqlText := strings.TrimSpace(query)
	if !strings.Contains(query, "kb_") || !(strings.HasPrefix(sqlText, "SELECT ") || strings.HasPrefix(sqlText, "WITH ")) || strings.Contains(query, ";") {
		return c.sqliteConnection.QueryContext(ctx, query, args)
	}
	s := c.statements[query]
	if s != nil && s.busy {
		return c.sqliteConnection.QueryContext(ctx, query, args)
	}
	if s == nil {
		if len(c.statements) == kbStatementLimit {
			if err := c.evictIdle(); err != nil {
				return nil, err
			}
			if len(c.statements) == kbStatementLimit {
				return c.sqliteConnection.QueryContext(ctx, query, args)
			}
		}
		stmt, err := c.PrepareContext(ctx, query)
		if err != nil {
			return nil, err
		}
		s = &kbStatement{Stmt: stmt, owner: c, query: query}
		if c.statements == nil {
			c.statements = make(map[string]*kbStatement)
		}
		c.statements[query] = s
	}
	rows, err := s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
	if err != nil {
		return nil, s.discard(err)
	}
	s.busy = true
	return &kbRows{rows.(sqliteRows), s}, nil
}

func (c *kbConnection) evictIdle() error {
	for _, s := range c.statements {
		if !s.busy {
			return s.discard(nil)
		}
	}
	return nil
}

func (s *kbStatement) discard(cause error) error {
	delete(s.owner.statements, s.query)
	if err := s.Close(); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// Preserve the SQLite driver's optional metadata interfaces for ColumnTypes.
type sqliteRows interface {
	driver.Rows
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

type kbRows struct {
	sqliteRows
	stmt *kbStatement
}

func (r *kbRows) Close() error {
	if err := r.sqliteRows.Close(); err != nil || r.stmt.stale {
		return r.stmt.discard(err)
	}
	r.stmt.busy = false
	return nil
}

func (c *kbConnection) Close() error {
	var err error
	for _, s := range c.statements {
		err = errors.Join(err, s.Close())
	}
	c.statements = nil
	return errors.Join(err, c.sqliteConnection.Close())
}
