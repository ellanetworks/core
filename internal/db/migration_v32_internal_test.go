// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"testing"
)

func TestMigrationV32KeepsSubscribersAndLetsThemHoldCiphertext(t *testing.T) {
	database := newDatabaseAtVersion(t, 31)
	ctx := t.Context()
	conn := database.writer()

	createTestSubscriber(t, database, "001010000000001")

	if _, err := conn.ExecContext(ctx, "UPDATE subscribers SET msisdn = '15550000001' WHERE imsi = '001010000000001'"); err != nil {
		t.Fatalf("set msisdn: %v", err)
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO sms_message_waiting (imsi, updatedAt) VALUES ('001010000000001', 1)"); err != nil {
		t.Fatalf("insert message waiting: %v", err)
	}

	var before [4]string
	if err := conn.QueryRowContext(ctx, "SELECT id, sequenceNumber, permanentKey, opc FROM subscribers WHERE imsi = '001010000000001'").
		Scan(&before[0], &before[1], &before[2], &before[3]); err != nil {
		t.Fatalf("read subscriber: %v", err)
	}

	if err := runMigrations(ctx, conn, 32); err != nil {
		t.Fatalf("runMigrations(32): %v", err)
	}

	var after [4]string
	if err := conn.QueryRowContext(ctx, "SELECT id, sequenceNumber, permanentKey, opc FROM subscribers WHERE imsi = '001010000000001'").
		Scan(&after[0], &after[1], &after[2], &after[3]); err != nil {
		t.Fatalf("read subscriber after migration: %v", err)
	}

	if after != before {
		t.Fatalf("subscriber = %v, want %v", after, before)
	}

	var waiting int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sms_message_waiting WHERE imsi = '001010000000001'").Scan(&waiting); err != nil || waiting != 1 {
		t.Fatalf("message waiting rows = %d, %v, want 1", waiting, err)
	}

	violations, err := foreignKeyViolations(ctx, conn, SMSWaitingTableName)
	if err != nil || len(violations) != 0 {
		t.Fatalf("foreign key violations = %v, %v", violations, err)
	}

	var typ string
	if err := conn.QueryRowContext(ctx, "SELECT typeof(permanentKey) FROM subscribers WHERE imsi = '001010000000001'").Scan(&typ); err != nil || typ != "text" {
		t.Fatalf("permanentKey type = %q, %v, want text", typ, err)
	}

	ciphertext := make([]byte, 98)
	if _, err := conn.ExecContext(ctx, "UPDATE subscribers SET permanentKey = ?, opc = ? WHERE imsi = '001010000000001'", ciphertext, ciphertext); err != nil {
		t.Fatalf("store ciphertext: %v", err)
	}

	if _, err := conn.ExecContext(ctx, "UPDATE subscribers SET permanentKey = 'abcd' WHERE imsi = '001010000000001'"); err == nil {
		t.Fatal("a plaintext key of the wrong length was accepted")
	}

	if _, err := conn.ExecContext(ctx, "UPDATE subscribers SET msisdn = '15550000001' WHERE imsi = '001010000000001'"); err != nil {
		t.Fatalf("update msisdn: %v", err)
	}

	createTestSubscriber(t, database, "001010000000002")

	if _, err := conn.ExecContext(ctx, "UPDATE subscribers SET msisdn = '15550000001' WHERE imsi = '001010000000002'"); err == nil {
		t.Fatal("the msisdn index was not recreated")
	}
}

func TestMigrationV32AddsEncryptionColumns(t *testing.T) {
	database := newDatabaseAtVersion(t, 32)
	ctx := t.Context()
	conn := database.writer()

	if _, err := conn.ExecContext(ctx, "INSERT INTO bgp_peers (address, remoteAS, cipherID) VALUES ('10.0.0.1', 65000, ?)", make([]byte, 15)); err == nil {
		t.Fatal("a cipherID of 15 bytes was accepted")
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO bgp_peers (address, remoteAS, cipherID) VALUES ('10.0.0.1', 65000, ?)", make([]byte, 16)); err != nil {
		t.Fatalf("insert bgp peer: %v", err)
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO encryption_keyring (id, keyringID, activeTerm, sealed, state) VALUES (1, ?, 1, x'01', 'off')", make([]byte, 16)); err == nil {
		t.Fatal("an unknown encryption state was accepted")
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO encryption_keyring (id, keyringID, activeTerm, sealed, state) VALUES (1, ?, 1, x'01', 'migrating')", make([]byte, 16)); err != nil {
		t.Fatalf("insert keyring: %v", err)
	}

	if _, err := conn.ExecContext(ctx, "INSERT INTO encryption_keyring (id, keyringID, activeTerm, sealed, state) VALUES (2, ?, 1, x'01', 'enabled')", make([]byte, 16)); err == nil {
		t.Fatal("a second keyring was accepted")
	}

	var key string
	if err := conn.QueryRowContext(ctx, "SELECT dflt_value FROM pragma_table_info('cluster_members') WHERE name = 'encryptionKey'").Scan(&key); err != nil || key != "''" {
		t.Fatalf("cluster_members.encryptionKey default = %q, %v", key, err)
	}
}
