// Package dbtest helps tests observe how code talks to the database.
package dbtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync"
	"testing"

	sqlite "modernc.org/sqlite"

	"github.com/vibarr/vibarr/internal/db"
)

const countingDriverName = "sqlite_statement_counter"

var (
	registerOnce sync.Once
	current      struct {
		sync.Mutex
		counter *StatementCounter
	}
)

// StatementCounter records every SQL statement run on the main database of one db.Manager.
type StatementCounter struct {
	mu         sync.Mutex
	statements []string
}

// Reset forgets everything recorded so far.
func (c *StatementCounter) Reset() {
	c.mu.Lock()
	c.statements = nil
	c.mu.Unlock()
}

// Count returns how many statements ran since the last Reset.
func (c *StatementCounter) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.statements)
}

// Statements returns the SQL text of each statement since the last Reset, in order.
func (c *StatementCounter) Statements() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.statements...)
}

func (c *StatementCounter) record(query string) {
	c.mu.Lock()
	c.statements = append(c.statements, query)
	c.mu.Unlock()
}

// CountMainStatements reopens the main database of dbm (the file at mainPath) through a driver that
// records every statement, and returns the recorder. Tests use it to pin how many statements a code
// path runs, so a query-per-row loop cannot come back unnoticed. Only one manager per test binary can
// be counted at a time.
func CountMainStatements(t testing.TB, dbm *db.Manager, mainPath string) *StatementCounter {
	t.Helper()
	registerOnce.Do(func() { sql.Register(countingDriverName, countingDriver{inner: &sqlite.Driver{}}) })
	counter := &StatementCounter{}
	current.Lock()
	current.counter = counter
	current.Unlock()

	conn, err := sql.Open(countingDriverName, db.SQLiteFileURI(mainPath, false)+
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatalf("open counting connection: %v", err)
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	if err := conn.Ping(); err != nil {
		t.Fatalf("ping counting connection: %v", err)
	}
	_ = dbm.Main.Close()
	dbm.Main = conn
	// Route reads through the counting connection too (ReadMain falls back to Main without a read pool).
	if dbm.MainRO != nil {
		_ = dbm.MainRO.Close()
		dbm.MainRO = nil
	}
	counter.Reset()
	return counter
}

func currentCounter() *StatementCounter {
	current.Lock()
	defer current.Unlock()
	return current.counter
}

type countingDriver struct{ inner *sqlite.Driver }

func (d countingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: c, counter: currentCounter()}, nil
}

type countingConn struct {
	driver.Conn
	counter *StatementCounter
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.counter.record(query)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.counter.record(query)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &countingStmt{Stmt: stmt, query: query, counter: c.counter}, nil
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *countingConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *countingConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *countingConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type countingStmt struct {
	driver.Stmt
	query   string
	counter *StatementCounter
}

func (s *countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.counter.record(s.query)
	return s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (s *countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.counter.record(s.query)
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}
