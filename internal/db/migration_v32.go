// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"fmt"
)

func migrateV32(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		fmt.Sprintf(`CREATE TABLE %s (
			fingerprint TEXT PRIMARY KEY CHECK (fingerprint != ''),
			keyType     TEXT NOT NULL CHECK (keyType != ''),
			mechanism   TEXT NOT NULL CHECK (mechanism != ''),
			wrappedRoot BLOB NOT NULL CHECK (length(wrappedRoot) > 0)
		) WITHOUT ROWID`, EncryptionRootWrapsTableName),
		fmt.Sprintf(`CREATE TABLE %s (
			id         INTEGER PRIMARY KEY CHECK (id = 1),
			keyringID  BLOB    NOT NULL CHECK (length(keyringID) = 16),
			activeTerm INTEGER NOT NULL CHECK (activeTerm BETWEEN 1 AND 4294967295),
			sealed     BLOB    NOT NULL CHECK (length(sealed) > 0),
			state      TEXT    NOT NULL CHECK (state IN ('migrating', 'enabled'))
		)`, EncryptionKeyringTableName),
		fmt.Sprintf(`CREATE TABLE %s (
			term      INTEGER PRIMARY KEY CHECK (term BETWEEN 1 AND 4294967295),
			upgrade   BLOB CHECK (upgrade IS NULL OR length(upgrade) > 0),
			createdAt INTEGER NOT NULL
		)`, EncryptionTermsTableName),
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN encryptionKey TEXT NOT NULL DEFAULT ''", ClusterMembersTableName),
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN localTerm INTEGER NOT NULL DEFAULT 0 CHECK (localTerm BETWEEN 0 AND 4294967295)", ClusterMembersTableName),
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN cipherID BLOB CHECK (cipherID IS NULL OR length(cipherID) = 16)", BGPPeersTableName),
		fmt.Sprintf(`CREATE TABLE %s_new (
			id             TEXT PRIMARY KEY,
			imsi           TEXT NOT NULL UNIQUE CHECK (length(imsi) BETWEEN 6 AND 15 AND imsi GLOB '[0-9]*'),
			sequenceNumber TEXT NOT NULL CHECK (length(sequenceNumber) = 12),
			permanentKey   NOT NULL CHECK (typeof(permanentKey) = 'blob' OR length(permanentKey) = 32),
			opc            NOT NULL CHECK (typeof(opc) = 'blob' OR length(opc) = 32),
			profileID      TEXT NOT NULL,
			description    TEXT NOT NULL DEFAULT '',
			msisdn         TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (profileID) REFERENCES profiles(id) ON DELETE RESTRICT
		)`, SubscribersTableName),
		fmt.Sprintf(`INSERT INTO %s_new (id, imsi, sequenceNumber, permanentKey, opc, profileID, description, msisdn)
			SELECT id, imsi, sequenceNumber, permanentKey, opc, profileID, description, msisdn FROM %s`,
			SubscribersTableName, SubscribersTableName),
		fmt.Sprintf("DROP TABLE %s", SubscribersTableName),
		fmt.Sprintf("ALTER TABLE %s_new RENAME TO %s", SubscribersTableName, SubscribersTableName),
		fmt.Sprintf("CREATE UNIQUE INDEX idx_subscribers_msisdn ON %s (msisdn) WHERE msisdn != ''", SubscribersTableName),
	}

	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to schema 32: %w", err)
		}
	}

	return nil
}
