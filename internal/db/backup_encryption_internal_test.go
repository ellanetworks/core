// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

func TestRestoreEncryptsABackupFromBeforeSchema32(t *testing.T) {
	ctx := t.Context()
	jwt := bytes.Repeat([]byte{0x5C}, jwtSecretSize)
	operatorCode := "0123456789abcdef0123456789abcdef"
	subscriberKi := "5122250214c33e723a5dd523fc145fc0"
	subscriberOPc := "981d464c7c52eb6e5036234984ad0bcf"

	old := newDatabaseAtVersion(t, encryptionSchema-1)

	if _, err := old.PlainDB().ExecContext(ctx, "INSERT INTO "+JWTSecretTableName+" (singleton, secret) VALUES (TRUE, ?)", jwt); err != nil {
		t.Fatal(err)
	}

	if _, err := old.PlainDB().ExecContext(ctx, "INSERT INTO "+OperatorTableName+" (id, mcc, mnc, operatorCode) VALUES (1, '001', '01', ?)", operatorCode); err != nil {
		t.Fatal(err)
	}

	for _, stmt := range []string{
		"INSERT INTO " + ProfilesTableName + " (id, name, ueAmbrUplink, ueAmbrDownlink) VALUES ('p1', 'restored', '1 Gbps', '1 Gbps')",
		"INSERT INTO " + SubscribersTableName + " (id, imsi, sequenceNumber, permanentKey, opc, profileID) VALUES ('s1', '001019756139935', '000000000020', '" + subscriberKi + "', '" + subscriberOPc + "', 'p1')",
	} {
		if _, err := old.PlainDB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	backup, err := os.CreateTemp(t.TempDir(), "backup-*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = backup.Close() }()

	if err := old.Backup(ctx, backup); err != nil {
		t.Fatalf("back up: %v", err)
	}

	keys := newFakeClusterKeys(t)

	database, err := NewDatabase(ctx, filepath.Join(t.TempDir(), "ella.db"), ellaraft.FastTestConfig(), WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.db = func() *Database { return database }

	if err := database.WaitForInitialization(ctx, 30*time.Second); err != nil {
		t.Fatal(err)
	}

	if err := database.Restore(ctx, backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	var stored []byte
	if err := database.reader().QueryRowContext(ctx, "SELECT secret FROM "+JWTSecretTableName).Scan(&stored); err != nil {
		t.Fatal(err)
	}

	if _, err := encryption.Term(stored); err != nil {
		t.Fatalf("the restored JWT secret is not encrypted: %v", err)
	}

	if got, err := database.GetJWTSecret(ctx); err != nil || !bytes.Equal(got, jwt) {
		t.Fatalf("restored JWT secret = %x, %v; want %x", got, err, jwt)
	}

	if got, err := database.GetOperatorCode(ctx); err != nil || got != operatorCode {
		t.Fatalf("restored operator code = %q, %v; want %q", got, err, operatorCode)
	}

	creds, err := database.GetSubscriberCredentials(ctx, "001019756139935")
	if err != nil || creds.PermanentKey != subscriberKi || creds.Opc != subscriberOPc {
		t.Fatalf("restored credentials = %+v, %v; want %s, %s", creds, err, subscriberKi, subscriberOPc)
	}

	if err := requireSealed(ctx, database.reader(), stored, jwtSecretColumn); err != nil {
		t.Fatalf("the restored JWT secret is not under the live keys: %v", err)
	}
}
