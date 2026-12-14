// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"slices"
)

var idChunkRows int64 = 20000

func newestIDChunks(ctx context.Context, q querier, table string, fn func(low, high int64) error) error {
	var lowest, highest sql.NullInt64

	if err := q.QueryRowContext(ctx, "SELECT (SELECT MIN(id) FROM "+table+"), (SELECT MAX(id) FROM "+table+")").Scan(&lowest, &highest); err != nil {
		return err
	}

	if !lowest.Valid || !highest.Valid {
		return nil
	}

	for high := highest.Int64; high >= lowest.Int64; high -= idChunkRows {
		if err := fn(high-idChunkRows, high); err != nil {
			return err
		}
	}

	return nil
}

func queryNewestPage[T any](ctx context.Context, q querier, table, countQuery, pageQuery string, scan func(scanner) (T, error), limit, offset int, args ...any) ([]T, int, error) {
	var (
		out   []T
		total int
	)

	err := newestIDChunks(ctx, q, table, func(low, high int64) error {
		bounded := append(slices.Clip(args), low, high)

		n, err := queryCount(ctx, q, countQuery, bounded...)
		if err != nil {
			return err
		}

		if skip := offset + len(out) - total; len(out) < limit && skip < n {
			rows, err := queryAll(ctx, q, pageQuery, scan, append(bounded, limit-len(out), max(skip, 0))...)
			if err != nil {
				return err
			}

			out = append(out, rows...)
		}

		total += n

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}
