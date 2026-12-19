package ansqueue

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"testing"
)

// faultDriver is a minimal database/sql driver whose behaviour is selected by
// the DSN. It lets Store.initialize's Query and row-iteration error branches be
// exercised deterministically, without a real database fault.

type faultDriver struct{}

func (faultDriver) Open(mode string) (driver.Conn, error) { return &faultConn{mode: mode}, nil }

type faultConn struct{ mode string }

func (c *faultConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("faultConn: prepare not supported")
}
func (c *faultConn) Close() error { return nil }
func (c *faultConn) Begin() (driver.Tx, error) {
	return nil, errors.New("faultConn: begin not supported")
}

func (c *faultConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

func (c *faultConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.mode == "query-error" {
		return nil, errors.New("injected query failure")
	}
	return &faultRows{}, nil
}

// faultRows yields one scan-compatible row and then fails, so rows.Err() is
// non-nil after the loop.
type faultRows struct{ returned bool }

func (r *faultRows) Columns() []string { return []string{"task_json", "status", "error"} }
func (r *faultRows) Close() error      { return nil }
func (r *faultRows) Next(dest []driver.Value) error {
	if r.returned {
		return errors.New("injected row iteration failure")
	}
	r.returned = true
	dest[0] = `{"id":"row-error"}`
	dest[1] = "staged"
	dest[2] = nil
	return nil
}

var registerFaultDriver sync.Once

func openFaultDB(t *testing.T, mode string) *sql.DB {
	t.Helper()
	registerFaultDriver.Do(func() { sql.Register("ansqueue-fault", faultDriver{}) })
	db, err := sql.Open("ansqueue-fault", mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestInitializeReportsQueryError(t *testing.T) {
	err := (&Store{db: openFaultDB(t, "query-error")}).initialize()
	if err == nil || !strings.Contains(err.Error(), "load queue") {
		t.Fatalf("err = %v, want a load-queue error", err)
	}
}

func TestInitializeReportsRowsError(t *testing.T) {
	err := (&Store{db: openFaultDB(t, "rows-error")}).initialize()
	if err == nil || !strings.Contains(err.Error(), "iterate queue rows") {
		t.Fatalf("err = %v, want a row-iteration error", err)
	}
}
