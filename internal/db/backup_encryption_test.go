// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

const (
	restoredIMSI = "001019756139935"
	restoredKi   = "5122250214c33e723a5dd523fc145fc0"
	restoredOPc  = "981d464c7c52eb6e5036234984ad0bcf"
)

type encryptedNode struct {
	db      *db.Database
	keys    *keymanager.Manager
	keyPath string
}

func newEncryptedNode(t *testing.T, previousKey string) encryptedNode {
	t.Helper()

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "encryption.key")

	cfg := config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: keyPath}}
	if previousKey != "" {
		cfg.PreviousKey = &config.EncryptionKey{Type: config.KeyTypeFile, FilePath: previousKey}
	}

	keys := keymanager.New(cfg, dir)

	database, err := db.NewDatabase(t.Context(), filepath.Join(dir, "ella.db"), ellaraft.FastTestConfig(), db.WithClusterKeys(keys))
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.Attach(database, nil)

	if err := database.WaitForInitialization(t.Context(), 30*time.Second); err != nil {
		t.Fatal(err)
	}

	if !keys.Keys().Unlocked() {
		t.Fatal("the database is not encrypted")
	}

	return encryptedNode{db: database, keys: keys, keyPath: keyPath}
}

func newPlaintextNode(t *testing.T) *db.Database {
	t.Helper()

	database, err := db.NewDatabase(t.Context(), filepath.Join(t.TempDir(), "ella.db"), ellaraft.FastTestConfig())
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() { _ = database.Close() })

	if err := database.WaitForInitialization(t.Context(), 30*time.Second); err != nil {
		t.Fatal(err)
	}

	return database
}

func createRestoredSubscriber(t *testing.T, database *db.Database, imsi string) {
	t.Helper()

	profile, err := database.GetProfile(t.Context(), db.InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	if err := database.CreateSubscriber(t.Context(), &db.Subscriber{
		Imsi: imsi, SequenceNumber: "000000000020", PermanentKey: restoredKi, Opc: restoredOPc, ProfileID: profile.ID,
	}); err != nil {
		t.Fatalf("create the subscriber: %v", err)
	}
}

func backupOf(t *testing.T, database *db.Database) *os.File {
	t.Helper()

	f, err := os.CreateTemp(t.TempDir(), "backup-*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = f.Close() })

	if err := database.Backup(t.Context(), f); err != nil {
		t.Fatalf("back up: %v", err)
	}

	return f
}

func lastApplied(t *testing.T, database *db.Database) int64 {
	t.Helper()

	var applied int64
	if err := database.PlainDB().QueryRowContext(t.Context(), "SELECT lastApplied FROM fsm_state WHERE id = 1").Scan(&applied); err != nil {
		t.Fatal(err)
	}

	return applied
}

func catchUp(t *testing.T, target, source *db.Database) {
	t.Helper()

	for i := 0; lastApplied(t, target) < lastApplied(t, source); i++ {
		createRestoredSubscriber(t, target, fmt.Sprintf("00101900000%04d", i))
	}
}

func storedSecret(t *testing.T, database *db.Database, query string) []byte {
	t.Helper()

	var value []byte
	if err := database.PlainDB().QueryRowContext(t.Context(), query).Scan(&value); err != nil {
		t.Fatal(err)
	}

	return value
}

func storedKi(t *testing.T, database *db.Database) []byte {
	t.Helper()

	return storedSecret(t, database, "SELECT permanentKey FROM subscribers WHERE imsi = '"+restoredIMSI+"'")
}

func requireRestoredCredentials(t *testing.T, database *db.Database) {
	t.Helper()

	creds, err := database.GetSubscriberCredentials(t.Context(), restoredIMSI)
	if err != nil {
		t.Fatalf("read the restored credentials: %v", err)
	}

	if creds.PermanentKey != restoredKi || creds.Opc != restoredOPc {
		t.Fatalf("restored credentials = %s, %s; want %s, %s", creds.PermanentKey, creds.Opc, restoredKi, restoredOPc)
	}

	if _, err := encryption.Term(storedKi(t, database)); err != nil {
		t.Fatalf("the restored Ki is not encrypted: %v", err)
	}

	if _, err := encryption.Term(storedSecret(t, database, "SELECT secret FROM jwt_secret")); err != nil {
		t.Fatalf("the restored JWT secret is not encrypted: %v", err)
	}
}

func requireSameKeys(t *testing.T, before db.EncryptionKeys, database *db.Database) {
	t.Helper()

	after, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(after.KeyringID, before.KeyringID) || !bytes.Equal(after.Keyring, before.Keyring) ||
		after.ActiveTerm != before.ActiveTerm || len(after.Wraps) != len(before.Wraps) ||
		after.Wraps[0].Fingerprint != before.Wraps[0].Fingerprint {
		t.Fatalf("the restore replaced the cluster's encryption keys: before %+v, after %+v", before, after)
	}
}

func TestRestoreReencryptsABackupOfTheSameCluster(t *testing.T) {
	node := newEncryptedNode(t, "")
	createRestoredSubscriber(t, node.db, restoredIMSI)

	before, err := node.db.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	stored := storedKi(t, node.db)
	backup := backupOf(t, node.db)

	if err := node.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, node.db)
	requireSameKeys(t, before, node.db)

	if bytes.Equal(storedKi(t, node.db), stored) {
		t.Fatal("the restored Ki was not re-encrypted")
	}

	if !node.keys.Keys().Unlocked() {
		t.Fatal("the restore locked the node")
	}
}

func TestRestoreReencryptsAnotherClustersBackupWithThePreviousKey(t *testing.T) {
	source := newEncryptedNode(t, "")
	createRestoredSubscriber(t, source.db, restoredIMSI)

	sourceJWT, err := source.db.GetJWTSecret(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	backup := backupOf(t, source.db)

	target := newEncryptedNode(t, source.keyPath)
	catchUp(t, target.db, source.db)

	before, err := target.db.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if err := target.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, target.db)
	requireSameKeys(t, before, target.db)

	jwt, err := target.db.GetJWTSecret(t.Context())
	if err != nil || !bytes.Equal(jwt, sourceJWT) {
		t.Fatalf("the restored JWT secret = %x, %v; want the backup's", jwt, err)
	}
}

func TestRestoreRefusesABackupNoConfiguredKeyUnlocks(t *testing.T) {
	source := newEncryptedNode(t, "")
	createRestoredSubscriber(t, source.db, restoredIMSI)
	backup := backupOf(t, source.db)

	target := newEncryptedNode(t, "")
	catchUp(t, target.db, source.db)

	err := target.db.Restore(t.Context(), backup)
	if !errors.Is(err, db.ErrUnrestorableBackup) || !strings.Contains(err.Error(), "encryption.previous-key") {
		t.Fatalf("restore = %v, want %v naming encryption.previous-key", err, db.ErrUnrestorableBackup)
	}

	if _, err := target.db.GetSubscriberCredentials(t.Context(), restoredIMSI); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("a refused restore changed the database: %v", err)
	}
}

func TestRestoreEncryptsAPreEncryptionBackup(t *testing.T) {
	source := newPlaintextNode(t)
	createRestoredSubscriber(t, source, restoredIMSI)

	if got := string(storedKi(t, source)); got != restoredKi {
		t.Fatalf("the source stores the Ki as %q, want it in the clear", got)
	}

	backup := backupOf(t, source)

	target := newEncryptedNode(t, "")
	catchUp(t, target.db, source)

	before, err := target.db.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if err := target.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, target.db)
	requireSameKeys(t, before, target.db)
}

func TestRestoreRefusesPlaintextSecretsInAnEncryptedBackup(t *testing.T) {
	source := newEncryptedNode(t, "")
	createRestoredSubscriber(t, source.db, restoredIMSI)

	if _, err := source.db.PlainDB().ExecContext(t.Context(), "UPDATE subscribers SET permanentKey = ? WHERE imsi = ?", restoredKi, restoredIMSI); err != nil {
		t.Fatal(err)
	}

	backup := backupOf(t, source.db)

	target := newEncryptedNode(t, source.keyPath)
	catchUp(t, target.db, source.db)

	err := target.db.Restore(t.Context(), backup)
	if !errors.Is(err, db.ErrUnrestorableBackup) || !strings.Contains(err.Error(), "not encrypted") {
		t.Fatalf("restore = %v, want %v naming the plaintext secret", err, db.ErrUnrestorableBackup)
	}

	if _, err := target.db.GetSubscriberCredentials(t.Context(), restoredIMSI); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("a refused restore changed the database: %v", err)
	}
}

func TestRestoreKeepsPlaintextSecretsOfABackupTakenDuringTheMigration(t *testing.T) {
	source := newEncryptedNode(t, "")
	createRestoredSubscriber(t, source.db, restoredIMSI)

	for _, stmt := range []string{
		"UPDATE subscribers SET permanentKey = '" + restoredKi + "' WHERE imsi = '" + restoredIMSI + "'",
		"UPDATE encryption_keyring SET state = 'migrating'",
	} {
		if _, err := source.db.PlainDB().ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}

	backup := backupOf(t, source.db)

	target := newEncryptedNode(t, source.keyPath)
	catchUp(t, target.db, source.db)

	if err := target.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, target.db)
}

func TestRestoreABackupTakenDuringTheMigrationWithALegacySecretThatLooksEncrypted(t *testing.T) {
	for name, prefix := range map[string][]byte{
		"unsupported version": {0xE1, 0x84},
		"malformed":           {0xE1, 0x01, 0, 0, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			source := newEncryptedNode(t, "")

			jwt := append(bytes.Clone(prefix), bytes.Repeat([]byte{0x42}, 32-len(prefix))...)

			if _, err := source.db.PlainDB().ExecContext(t.Context(), "UPDATE jwt_secret SET secret = ?", jwt); err != nil {
				t.Fatal(err)
			}

			if _, err := source.db.PlainDB().ExecContext(t.Context(), "UPDATE encryption_keyring SET state = 'migrating'"); err != nil {
				t.Fatal(err)
			}

			backup := backupOf(t, source.db)

			target := newEncryptedNode(t, source.keyPath)
			catchUp(t, target.db, source.db)

			if err := target.db.Restore(t.Context(), backup); err != nil {
				t.Fatalf("restore: %v", err)
			}

			got, err := target.db.GetJWTSecret(t.Context())
			if err != nil || !bytes.Equal(got, jwt) {
				t.Fatalf("restored JWT secret = %x, %v, want %x", got, err, jwt)
			}
		})
	}
}

func TestRestoreOnALockedNode(t *testing.T) {
	node := newEncryptedNode(t, "")
	createRestoredSubscriber(t, node.db, restoredIMSI)
	backup := backupOf(t, node.db)

	node.keys.Keys().Lock()

	if err := node.db.Restore(t.Context(), backup); !errors.Is(err, encryption.ErrLocked) {
		t.Fatalf("restore on a locked node = %v, want %v", err, encryption.ErrLocked)
	}
}

func TestBackupLeavesTheUpgradeEntriesOut(t *testing.T) {
	node := newEncryptedNode(t, "")
	upgrade := bytes.Repeat([]byte{0xA5}, 64)

	if _, err := node.db.PlainDB().ExecContext(t.Context(), "UPDATE encryption_terms SET upgrade = ?", upgrade); err != nil {
		t.Fatal(err)
	}

	raw := backedUpDatabase(t, backupOf(t, node.db))

	if bytes.Contains(raw, upgrade) {
		t.Fatal("the backup holds an upgrade entry")
	}

	path := filepath.Join(t.TempDir(), "backup.db")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	var terms, upgrades int
	if err := conn.QueryRowContext(t.Context(), "SELECT COUNT(*), COUNT(upgrade) FROM encryption_terms").Scan(&terms, &upgrades); err != nil || terms == 0 || upgrades != 0 {
		t.Fatalf("the backup holds %d terms and %d upgrade entries, %v; want terms without upgrade entries", terms, upgrades, err)
	}
}

func backedUpDatabase(t *testing.T, f *os.File) []byte {
	t.Helper()

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}

	tr := tar.NewReader(gz)

	for {
		h, err := tr.Next()
		if err != nil {
			t.Fatalf("no %s in the backup: %v", db.DBFilename, err)
		}

		if h.Name != db.DBFilename {
			continue
		}

		raw, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}

		return raw
	}
}
