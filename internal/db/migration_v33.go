// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"fmt"
)

func migrateV33(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN emergency BOOLEAN NOT NULL DEFAULT FALSE CHECK (emergency IN (0, 1))", DataNetworksTableName),
		fmt.Sprintf("CREATE UNIQUE INDEX idx_data_networks_one_emergency ON %s(emergency) WHERE emergency", DataNetworksTableName),
		fmt.Sprintf("UPDATE %s SET arp = %d WHERE arp < %d", PoliciesTableName, LowestPolicyARP, LowestPolicyARP),
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to schema 33: %w", err)
		}
	}

	return nil
}
