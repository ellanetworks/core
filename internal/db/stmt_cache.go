// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"container/list"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"

	"github.com/mattn/go-sqlite3"
)

const stmtCacheSize = 256

var errDeferForeignKeysGuard = errors.New("defer_foreign_keys guard is not in effect")

var (
	_ driver.ExecerContext      = (*generationConn)(nil)
	_ driver.QueryerContext     = (*generationConn)(nil)
	_ driver.ConnBeginTx        = (*generationConn)(nil)
	_ driver.ConnPrepareContext = (*generationConn)(nil)
	_ driver.Pinger             = (*generationConn)(nil)
	_ driver.SessionResetter    = (*generationConn)(nil)
	_ driver.Validator          = (*generationConn)(nil)
)

func (c *generationConn) startStmtCache(ctx context.Context, size int) error {
	c.RegisterAuthorizer(c.authorize)

	s, err := c.PrepareContext(ctx, "PRAGMA defer_foreign_keys")
	if err == nil {
		_ = s.Close()
		return errDeferForeignKeysGuard
	}

	var serr sqlite3.Error
	if !errors.As(err, &serr) || serr.Code != sqlite3.ErrAuth {
		return fmt.Errorf("check defer_foreign_keys guard: %w", err)
	}

	on, err := c.readForeignKeys(ctx)
	if err != nil {
		return err
	}

	c.foreignKeys = on
	c.fkTouched.Store(false)
	c.stmts = newStmtCache(size)

	return nil
}

func (c *generationConn) authorize(action int, name, _, _ string) int {
	if action != sqlite3.SQLITE_PRAGMA {
		return sqlite3.SQLITE_OK
	}

	if strings.EqualFold(name, "defer_foreign_keys") {
		return sqlite3.SQLITE_DENY
	}

	if strings.EqualFold(name, "foreign_keys") {
		c.fkTouched.Store(true)
	}

	return sqlite3.SQLITE_OK
}

func (c *generationConn) readForeignKeys(ctx context.Context) (bool, error) {
	rows, err := c.SQLiteConn.QueryContext(ctx, "PRAGMA foreign_keys", nil)
	if err != nil {
		return false, fmt.Errorf("read foreign_keys: %w", err)
	}

	defer func() { _ = rows.Close() }()

	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		return false, fmt.Errorf("read foreign_keys: %w", err)
	}

	v, ok := dest[0].(int64)
	if !ok {
		return false, fmt.Errorf("read foreign_keys: unexpected value %T", dest[0])
	}

	return v != 0, nil
}

func (c *generationConn) syncForeignKeys(ctx context.Context) error {
	if !c.fkTouched.Load() {
		return nil
	}

	on, err := c.readForeignKeys(ctx)
	if err != nil {
		return err
	}

	c.fkTouched.Store(false)

	if on != c.foreignKeys {
		c.foreignKeys = on
		c.stmts.clear()
	}

	return nil
}

func (c *generationConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.stmts == nil || !cacheable(query) {
		return c.SQLiteConn.ExecContext(ctx, query, args)
	}

	s, gen, err := c.take(ctx, query, len(args))
	if err != nil {
		return nil, err
	}

	res, err := s.ExecContext(ctx, args)
	c.release(query, s, gen, err)

	return res, err
}

func (c *generationConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.stmts == nil || !cacheable(query) {
		return c.SQLiteConn.QueryContext(ctx, query, args)
	}

	s, gen, err := c.take(ctx, query, len(args))
	if err != nil {
		return nil, err
	}

	rows, err := s.QueryContext(ctx, args)
	if err != nil {
		c.release(query, s, gen, err)
		return nil, err
	}

	r, ok := rows.(*sqlite3.SQLiteRows)
	if !ok {
		_ = rows.Close()

		c.release(query, s, gen, errors.New("unexpected rows"))

		return nil, fmt.Errorf("unexpected driver rows %T", rows)
	}

	return &cachedRows{SQLiteRows: r, done: func(err error) { c.release(query, s, gen, err) }}, nil
}

func (c *generationConn) Close() error {
	if c.stmts != nil {
		c.stmts.close()
	}

	return c.SQLiteConn.Close()
}

func (c *generationConn) take(ctx context.Context, query string, args int) (*sqlite3.SQLiteStmt, uint64, error) {
	if err := c.syncForeignKeys(ctx); err != nil {
		return nil, 0, err
	}

	s, gen := c.stmts.take(query)
	if s == nil {
		ds, err := c.PrepareContext(ctx, query)
		if err != nil {
			return nil, 0, err
		}

		var ok bool
		if s, ok = ds.(*sqlite3.SQLiteStmt); !ok {
			_ = ds.Close()
			return nil, 0, fmt.Errorf("unexpected driver statement %T", ds)
		}
	}

	if want := s.NumInput(); want != args {
		c.stmts.put(query, s, gen)
		return nil, 0, fmt.Errorf("sql: expected %d arguments, got %d", want, args)
	}

	return s, gen, nil
}

func (c *generationConn) release(query string, s *sqlite3.SQLiteStmt, gen uint64, err error) {
	if err != nil {
		_ = s.Close()
		return
	}

	c.stmts.put(query, s, gen)
}

func cacheable(query string) bool {
	q := strings.TrimSuffix(strings.TrimSpace(query), ";")
	if strings.Contains(q, ";") {
		return false
	}

	end := strings.IndexFunc(q, func(r rune) bool { return !unicode.IsLetter(r) })
	if end < 0 {
		end = len(q)
	}

	switch strings.ToUpper(q[:end]) {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "REPLACE", "WITH", "VALUES":
		return true
	default:
		return false
	}
}

type cachedRows struct {
	*sqlite3.SQLiteRows
	done func(error)
	once sync.Once
}

func (r *cachedRows) Close() error {
	err := r.SQLiteRows.Close()
	r.once.Do(func() { r.done(err) })

	return err
}

type cachedStmt struct {
	query string
	stmt  *sqlite3.SQLiteStmt
}

type stmtCache struct {
	mu     sync.Mutex
	size   int
	gen    uint64
	closed bool
	order  *list.List
	byKey  map[string]*list.Element
}

func newStmtCache(size int) *stmtCache {
	return &stmtCache{size: size, order: list.New(), byKey: make(map[string]*list.Element)}
}

func (c *stmtCache) take(query string) (*sqlite3.SQLiteStmt, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.byKey[query]
	if !ok {
		return nil, c.gen
	}

	delete(c.byKey, query)
	c.order.Remove(e)

	return e.Value.(*cachedStmt).stmt, c.gen
}

func (c *stmtCache) put(query string, s *sqlite3.SQLiteStmt, gen uint64) {
	if evicted := c.insert(query, s, gen); evicted != nil {
		_ = evicted.Close()
	}
}

func (c *stmtCache) insert(query string, s *sqlite3.SQLiteStmt, gen uint64) *sqlite3.SQLiteStmt {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.byKey[query]; ok || c.closed || gen != c.gen {
		return s
	}

	c.byKey[query] = c.order.PushFront(&cachedStmt{query: query, stmt: s})

	if c.order.Len() <= c.size {
		return nil
	}

	oldest := c.order.Back()
	c.order.Remove(oldest)

	entry := oldest.Value.(*cachedStmt)
	delete(c.byKey, entry.query)

	return entry.stmt
}

func (c *stmtCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.order.Len()
}

func (c *stmtCache) clear() {
	c.drain(false)
}

func (c *stmtCache) close() {
	c.drain(true)
}

func (c *stmtCache) drain(closing bool) {
	c.mu.Lock()

	c.gen++
	c.closed = c.closed || closing

	stmts := make([]*sqlite3.SQLiteStmt, 0, c.order.Len())
	for e := c.order.Front(); e != nil; e = e.Next() {
		stmts = append(stmts, e.Value.(*cachedStmt).stmt)
	}

	c.order.Init()
	clear(c.byKey)

	c.mu.Unlock()

	for _, s := range stmts {
		_ = s.Close()
	}
}
