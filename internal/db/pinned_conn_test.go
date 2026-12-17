// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	"github.com/mattn/go-sqlite3"
)

type recordingConn struct {
	prepares int
	execs    int
	queries  int
	invalid  bool
}

func (c *recordingConn) IsValid() bool { return !c.invalid }

func (c *recordingConn) ResetSession(context.Context) error {
	if c.invalid {
		return driver.ErrBadConn
	}

	return nil
}

func (c *recordingConn) Prepare(string) (driver.Stmt, error) {
	c.prepares++
	return nil, errors.New("prepare not expected")
}

func (c *recordingConn) Close() error { return nil }

func (c *recordingConn) Begin() (driver.Tx, error) {
	return nil, errors.New("begin not expected")
}

func (c *recordingConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.execs++
	return driver.RowsAffected(1), nil
}

func (c *recordingConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	c.queries++
	return emptyRows{}, nil
}

type emptyRows struct{}

func (emptyRows) Columns() []string         { return []string{"x"} }
func (emptyRows) Close() error              { return nil }
func (emptyRows) Next([]driver.Value) error { return io.EOF }

func TestPinnedConnUsesDirectExecAndQuery(t *testing.T) {
	inner := &recordingConn{}

	pinned := sql.OpenDB(&pinnedConnector{conn: inner})
	pinned.SetMaxOpenConns(1)

	t.Cleanup(func() { _ = pinned.Close() })

	ctx := context.Background()

	if _, err := pinned.ExecContext(ctx, "UPDATE t SET x=?", 1); err != nil {
		t.Fatalf("exec: %v", err)
	}

	var x int
	if err := pinned.QueryRowContext(ctx, "SELECT x FROM t WHERE x=?", 1).Scan(&x); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("query: expected ErrNoRows, got %v", err)
	}

	if inner.execs != 1 || inner.queries != 1 {
		t.Fatalf("expected 1 exec and 1 query on the inner conn, got %d and %d", inner.execs, inner.queries)
	}

	if inner.prepares != 0 {
		t.Fatalf("expected no Prepare fallback, got %d", inner.prepares)
	}
}

func TestPinnedConnRejectsInvalidConn(t *testing.T) {
	inner := &recordingConn{}
	connector := &pinnedConnector{conn: inner}
	ctx := context.Background()

	conn, err := connector.Connect(ctx)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	wrapped := conn.(*noCloseConn)

	if !wrapped.IsValid() {
		t.Fatal("expected valid conn")
	}

	if err := wrapped.ResetSession(ctx); err != nil {
		t.Fatalf("reset session: %v", err)
	}

	inner.invalid = true

	if wrapped.IsValid() {
		t.Fatal("expected IsValid to forward the inner conn's invalid state")
	}

	if err := wrapped.ResetSession(ctx); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("expected ResetSession to forward ErrBadConn, got %v", err)
	}

	if _, err := connector.Connect(ctx); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("expected Connect to refuse an invalid conn with ErrBadConn, got %v", err)
	}
}

func TestPinnedConnForwardsEveryOptionalDriverInterface(t *testing.T) {
	var conn any = &sqlite3.SQLiteConn{}

	var wrapped any = &noCloseConn{}

	for name, ok := range map[string]bool{
		"NamedValueChecker": implements[driver.NamedValueChecker](conn),
	} {
		if ok {
			t.Errorf("go-sqlite3 now implements driver.%s; noCloseConn must forward it", name)
		}
	}

	for name, ok := range map[string][2]bool{
		"ExecerContext":      {implements[driver.ExecerContext](conn), implements[driver.ExecerContext](wrapped)},
		"QueryerContext":     {implements[driver.QueryerContext](conn), implements[driver.QueryerContext](wrapped)},
		"ConnPrepareContext": {implements[driver.ConnPrepareContext](conn), implements[driver.ConnPrepareContext](wrapped)},
		"SessionResetter":    {implements[driver.SessionResetter](conn), implements[driver.SessionResetter](wrapped)},
		"Validator":          {implements[driver.Validator](conn), implements[driver.Validator](wrapped)},
	} {
		if !ok[0] {
			t.Errorf("go-sqlite3 no longer implements driver.%s", name)
		}

		if !ok[1] {
			t.Errorf("noCloseConn does not forward driver.%s", name)
		}
	}
}

func implements[T any](v any) bool {
	_, ok := v.(T)
	return ok
}
