// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
)

func migrateV35(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE cluster_upfs (
		name TEXT PRIMARY KEY NOT NULL,
		digest BLOB,
		expires INTEGER NOT NULL,
		fingerprint TEXT NOT NULL,
		draining INTEGER NOT NULL DEFAULT 0,
		flow_accounting INTEGER NOT NULL DEFAULT 1,
		revoked INTEGER NOT NULL DEFAULT 0,
		address TEXT NOT NULL DEFAULT '' CHECK(length(address) <= 255),
		CHECK ((revoked=1 AND digest IS NULL AND fingerprint='') OR
		       (revoked=0 AND digest IS NULL AND length(fingerprint)=64 AND fingerprint NOT GLOB '*[^0-9a-f]*') OR
		       (revoked=0 AND digest IS NOT NULL AND length(digest)=32 AND fingerprint=''))
	);
	CREATE TABLE upf_controllers (
		nodeID TEXT PRIMARY KEY NOT NULL REFERENCES cluster_members(nodeID) ON DELETE CASCADE,
		pin TEXT NOT NULL UNIQUE CHECK(length(pin)=64 AND pin NOT GLOB '*[^0-9a-f]*')
	);`)

	return err
}
