// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"fmt"
)

func migrateV35(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN imsi TEXT", RadioEventsTableName),
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN ran_ue_id INTEGER", RadioEventsTableName),
		fmt.Sprintf("CREATE INDEX idx_network_logs_imsi ON %s (imsi, id)", RadioEventsTableName),
		fmt.Sprintf("CREATE INDEX idx_network_logs_untagged ON %s (radio_ref, ran_ue_id, timestamp) WHERE imsi IS NULL AND ran_ue_id IS NOT NULL", RadioEventsTableName),
	}

	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add subscriber to network_logs: %w", err)
		}
	}

	return nil
}
