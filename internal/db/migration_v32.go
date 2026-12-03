// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"fmt"
)

func migrateV32(ctx context.Context, tx *sql.Tx) error {
	stmt := fmt.Sprintf(`CREATE TABLE %s (
		nodeID      TEXT PRIMARY KEY,
		fingerprint TEXT NOT NULL,
		removedAt   INTEGER NOT NULL
	)`, ClusterRemovedNodesTableName)

	if _, err := tx.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("add cluster removed nodes: %w", err)
	}

	return nil
}
