// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"fmt"
)

func migrateV35(ctx context.Context, tx *sql.Tx) error {
	stmt := fmt.Sprintf(`CREATE TABLE %s (
		id                 TEXT PRIMARY KEY,
		messageIdentifier  INTEGER NOT NULL CHECK (messageIdentifier BETWEEN 4352 AND 6399),
		serialNumber       INTEGER NOT NULL CHECK (serialNumber BETWEEN 0 AND 65535),
		text               TEXT NOT NULL,
		emergencyUserAlert BOOLEAN NOT NULL,
		popup              BOOLEAN NOT NULL,
		repetitionPeriod   INTEGER NOT NULL CHECK (repetitionPeriod BETWEEN 0 AND 131071),
		numberOfBroadcasts INTEGER NOT NULL CHECK (numberOfBroadcasts BETWEEN 0 AND 65535),
		trackingAreas      TEXT NOT NULL,
		createdAt          INTEGER NOT NULL,
		cancelledAt        INTEGER
	)`, WarningMessagesTableName)

	if _, err := tx.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("add warning messages: %w", err)
	}

	return nil
}
