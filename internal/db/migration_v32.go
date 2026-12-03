// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"fmt"
)

func migrateV32(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN emergency TEXT NOT NULL DEFAULT '%s' CHECK (emergency IN ('%s', '%s', '%s'))",
			DataNetworksTableName, EmergencyOff, EmergencyOff, EmergencySIMRequired, EmergencyAnyPhone),
		fmt.Sprintf("CREATE UNIQUE INDEX idx_data_networks_one_emergency ON %s((emergency != '%s')) WHERE emergency != '%s'",
			DataNetworksTableName, EmergencyOff, EmergencyOff),
		fmt.Sprintf("UPDATE %s SET arp = %d WHERE arp < %d", PoliciesTableName, LowestPolicyARP, LowestPolicyARP),
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to schema 32: %w", err)
		}
	}

	return nil
}
