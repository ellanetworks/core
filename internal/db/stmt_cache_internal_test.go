// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

const orphanInsert = "INSERT INTO fk_child (id, parent_id) VALUES (1, 99)"

func openCachingWriter(t *testing.T) *sql.DB {
	t.Helper()

	conn, err := openSQLiteConnection(t.Context(), filepath.Join(t.TempDir(), DBFilename))
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	for _, stmt := range []string{
		"CREATE TABLE fk_parent (id INTEGER PRIMARY KEY)",
		"CREATE TABLE fk_child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES fk_parent(id) ON DELETE RESTRICT)",
		"CREATE TABLE kv (k INTEGER PRIMARY KEY, v INTEGER NOT NULL)",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	return conn
}

func pinnedWriterConn(t *testing.T, writer *sql.DB) (*sql.Conn, *generationConn) {
	t.Helper()

	conn, err := writer.Conn(t.Context())
	if err != nil {
		t.Fatalf("conn: %v", err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	var gc *generationConn

	if err := conn.Raw(func(raw any) error {
		var ok bool
		if gc, ok = raw.(*generationConn); !ok {
			return errors.New("writer conn is not a generationConn")
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	return conn, gc
}

func prepareOnly(t *testing.T, conn *sql.Conn, query string) {
	t.Helper()

	s, err := conn.PrepareContext(t.Context(), query)
	if err != nil {
		t.Fatalf("prepare %s: %v", query, err)
	}

	_ = s.Close()
}

func refusedByAuthorizer(err error) bool {
	var serr sqlite3.Error
	return errors.As(err, &serr) && serr.Code == sqlite3.ErrAuth
}

func TestWriterRefusesDeferForeignKeys(t *testing.T) {
	writer := openCachingWriter(t)
	conn, _ := pinnedWriterConn(t, writer)

	for _, q := range []string{
		"PRAGMA defer_foreign_keys = ON",
		"PRAGMA defer_foreign_keys",
		"pragma DEFER_FOREIGN_KEYS=1",
		"PRAGMA main.defer_foreign_keys = ON",
	} {
		if _, err := conn.ExecContext(t.Context(), q); !refusedByAuthorizer(err) {
			t.Errorf("exec %q: got %v, want authorization error", q, err)
		}

		if s, err := conn.PrepareContext(t.Context(), q); !refusedByAuthorizer(err) {
			if s != nil {
				_ = s.Close()
			}

			t.Errorf("prepare %q: got %v, want authorization error", q, err)
		}
	}

	if _, err := conn.ExecContext(t.Context(), "SELECT 1; PRAGMA defer_foreign_keys = ON"); !refusedByAuthorizer(err) {
		t.Errorf("multi-statement exec: got %v, want authorization error", err)
	}
}

func TestReaderAllowsForeignKeyPragmaReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBFilename)

	writer, err := openSQLiteConnection(t.Context(), path)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}

	defer func() { _ = writer.Close() }()

	reader, _, err := openSQLiteReaderPool(t.Context(), path)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}

	defer func() { _ = reader.Close() }()

	var on int
	if err := reader.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
		t.Fatalf("reader foreign_keys = %d, %v; want 1", on, err)
	}
}

func TestCachedWriteEnforcesForeignKeysAfterPreparedPragma(t *testing.T) {
	writer := openCachingWriter(t)
	conn, gc := pinnedWriterConn(t, writer)
	ctx := t.Context()

	prepareOnly(t, conn, "PRAGMA foreign_keys = OFF")

	if _, err := conn.ExecContext(ctx, orphanInsert); err != nil {
		t.Fatalf("orphan insert with foreign keys off: %v", err)
	}

	if _, err := conn.ExecContext(ctx, "DELETE FROM fk_child"); err != nil {
		t.Fatalf("delete orphan: %v", err)
	}

	if gc.stmts.len() == 0 {
		t.Fatal("orphan insert was not cached")
	}

	prepareOnly(t, conn, "PRAGMA foreign_keys = ON")

	if _, err := conn.ExecContext(ctx, orphanInsert); !isForeignKeyError(err) {
		t.Fatalf("orphan insert with foreign keys on: got %v, want foreign key error", err)
	}
}

func TestCachedWriteEnforcesForeignKeysAfterMigration(t *testing.T) {
	writer := openCachingWriter(t)
	ctx := t.Context()

	if err := runMigrations(ctx, writer, 0); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	m := migration{
		version:     SchemaVersion() + 1,
		description: "orphan insert",
		fn: func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, orphanInsert); err != nil {
				return err
			}

			_, err := tx.ExecContext(ctx, "DELETE FROM fk_child")

			return err
		},
	}

	if err := applyLocalMigration(ctx, writer, m); err != nil {
		t.Fatalf("apply migration: %v", err)
	}

	var on int
	if err := writer.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
		t.Fatalf("foreign_keys after migration = %d, %v; want 1", on, err)
	}

	if _, err := writer.ExecContext(ctx, orphanInsert); !isForeignKeyError(err) {
		t.Fatalf("orphan insert after migration: got %v, want foreign key error", err)
	}
}

func TestUnchangedForeignKeysPragmaKeepsCache(t *testing.T) {
	writer := openCachingWriter(t)
	conn, gc := pinnedWriterConn(t, writer)
	ctx := t.Context()

	if _, err := conn.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (?, ?)", 1, 1); err != nil {
		t.Fatal(err)
	}

	before := gc.stmts.len()

	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (?, ?)", 2, 2); err != nil {
		t.Fatal(err)
	}

	if got := gc.stmts.len(); got != before {
		t.Fatalf("cache size after unchanged pragma = %d, want %d", got, before)
	}
}

func TestStatementCheckedOutAcrossForeignKeyChangeIsDropped(t *testing.T) {
	writer := openCachingWriter(t)
	conn, gc := pinnedWriterConn(t, writer)
	ctx := t.Context()

	const query = "SELECT id FROM fk_parent"

	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}

	prepareOnly(t, conn, "PRAGMA foreign_keys = OFF")

	if _, err := conn.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (1, 1)"); err != nil {
		t.Fatal(err)
	}

	_ = rows.Close()

	if s, _ := gc.stmts.take(query); s != nil {
		t.Fatal("statement checked out before the foreign key change was returned to the cache")
	}

	prepareOnly(t, conn, "PRAGMA foreign_keys = ON")
}

func TestWriterCachesStatements(t *testing.T) {
	writer := openCachingWriter(t)
	conn, gc := pinnedWriterConn(t, writer)
	ctx := t.Context()

	for i := range 3 {
		if _, err := conn.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (?, ?)", i, i); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (101, 1); INSERT INTO kv (k, v) VALUES (102, 2)"); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM kv").Scan(&n); err != nil || n != 5 {
		t.Fatalf("count = %d, %v; want 5", n, err)
	}

	if got := gc.stmts.len(); got != 2 {
		t.Fatalf("cache size = %d, want 2", got)
	}
}

func TestWriterReusesQueryWhileRowsOpen(t *testing.T) {
	writer := openCachingWriter(t)
	conn, _ := pinnedWriterConn(t, writer)
	ctx := t.Context()

	for i := range 3 {
		if _, err := conn.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (?, ?)", i, i); err != nil {
			t.Fatal(err)
		}
	}

	const query = "SELECT k FROM kv ORDER BY k"

	outer, err := conn.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = outer.Close() }()

	for outer.Next() {
		var n int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM ("+query+")").Scan(&n); err != nil || n != 3 {
			t.Fatalf("inner count = %d, %v; want 3", n, err)
		}
	}

	if err := outer.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestWriterRejectsWrongArgumentCount(t *testing.T) {
	writer := openCachingWriter(t)

	_, err := writer.ExecContext(t.Context(), "INSERT INTO kv (k, v) VALUES (?, ?)", 1)
	if err == nil || !strings.Contains(err.Error(), "expected 2 arguments, got 1") {
		t.Fatalf("got %v, want argument count error", err)
	}

	if _, err := writer.ExecContext(t.Context(), "INSERT INTO kv (k, v) VALUES (?, ?)", 1, 1); err != nil {
		t.Fatal(err)
	}
}

func TestWriterCacheEvictsOldest(t *testing.T) {
	writer := openCachingWriter(t)
	_, gc := pinnedWriterConn(t, writer)
	ctx := t.Context()

	cache := newStmtCache(2)

	for _, q := range []string{"SELECT 1", "SELECT 2", "SELECT 3"} {
		ds, err := gc.PrepareContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}

		s, ok := ds.(*sqlite3.SQLiteStmt)
		if !ok {
			t.Fatalf("unexpected statement %T", ds)
		}

		_, gen := cache.take(q)
		cache.put(q, s, gen)
	}

	if got := cache.len(); got != 2 {
		t.Fatalf("cache size = %d, want 2", got)
	}

	if s, _ := cache.take("SELECT 1"); s != nil {
		t.Fatal("oldest statement was not evicted")
	}

	cache.close()
}
