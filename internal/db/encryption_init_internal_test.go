// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

type fakeClusterKeys struct {
	mu        sync.Mutex
	key       *encryption.FileKey
	previous  *encryption.FileKey
	db        func() *Database
	err       error
	created   int
	installed int
	unlocks   int
	sawJWT    bool
	keys      encryption.Keys
}

func newFakeClusterKeys(t *testing.T) *fakeClusterKeys {
	t.Helper()

	key, err := encryption.GenerateFileKey(filepath.Join(t.TempDir(), "encryption.key"))
	if err != nil {
		t.Fatal(err)
	}

	return &fakeClusterKeys{key: key}
}

func (f *fakeClusterKeys) CreateKeys(ctx context.Context) (encryption.Sealed, *encryption.Keyring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.err != nil {
		return encryption.Sealed{}, nil, f.err
	}

	f.created++

	if f.db != nil {
		if _, err := f.db().GetJWTSecret(ctx); err == nil {
			f.sawJWT = true
		}
	}

	return encryption.Initialize(f.key)
}

func (f *fakeClusterKeys) KeysCreated(_ context.Context, _ encryption.Sealed, keyring *encryption.Keyring) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.installed++

	f.keys.Install(keyring)
}

func (f *fakeClusterKeys) Keys() *encryption.Keys {
	return &f.keys
}

func (f *fakeClusterKeys) Unlock(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.unlocks++

	if f.db == nil {
		return errors.New("no database")
	}

	st, err := f.db().EncryptionKeys(ctx)
	if err != nil {
		return err
	}

	keyring, err := encryption.Unlock(f.key, st.Wraps, st.Keyring, st.KeyringID)
	if err != nil {
		return err
	}

	f.keys.Install(keyring)

	return nil
}

func (f *fakeClusterKeys) BackupKeyring(_ context.Context, backup EncryptionKeys) (*encryption.Keyring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, key := range []*encryption.FileKey{f.key, f.previous} {
		if key == nil {
			continue
		}

		if keyring, err := encryption.Unlock(key, backup.Wraps, backup.Keyring, backup.KeyringID); err == nil {
			return keyring, nil
		}
	}

	return nil, ErrUnrestorableBackup
}

func (f *fakeClusterKeys) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.created, f.installed
}

func assertUnlocks(t *testing.T, database *Database, key *encryption.FileKey) {
	t.Helper()

	keys, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if !keys.Initialized() || keys.ActiveTerm != 1 || len(keys.Wraps) != 1 || len(keys.Terms) != 1 {
		t.Fatalf("encryption keys = %+v, want one wrap and term 1", keys)
	}

	keyring, err := encryption.Unlock(key, keys.Wraps, keys.Keyring, keys.KeyringID)
	if err != nil {
		t.Fatalf("the stored keys do not unlock with the cluster key: %v", err)
	}

	keyring.Zeroize()

	var state string
	if err := database.reader().QueryRowContext(t.Context(), "SELECT state FROM "+EncryptionKeyringTableName).Scan(&state); err != nil || state != keyringStateEnabled {
		t.Fatalf("keyring state = %q, %v, want %q", state, err, keyringStateEnabled)
	}
}

func TestANewDatabaseIsEncryptedBeforeAnyOtherData(t *testing.T) {
	keys := newFakeClusterKeys(t)
	database := newDatabaseAtVersion(t, SchemaVersion())
	database.clusterKeys = keys
	keys.db = func() *Database { return database }

	if err := database.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}

	assertUnlocks(t, database, keys.key)

	if created, installed := keys.counts(); created != 1 || installed != 1 {
		t.Fatalf("created %d, installed %d keyrings, want 1 and 1", created, installed)
	}

	if keys.sawJWT {
		t.Fatal("the JWT secret was written before the encryption keys")
	}

	if _, err := database.GetJWTSecret(t.Context()); err != nil {
		t.Fatalf("the rest of the initialization did not run: %v", err)
	}

	if err := database.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}

	if created, _ := keys.counts(); created != 1 {
		t.Fatalf("initialized encryption %d times", created)
	}
}

func TestAnUpgradedDatabaseStaysUninitialized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ella.db")

	before, err := NewDatabaseWithoutRaft(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}

	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	keys := newFakeClusterKeys(t)

	after, err := NewDatabaseWithoutRaft(t.Context(), path, WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = after.Close() })

	if created, _ := keys.counts(); created != 0 {
		t.Fatalf("created %d keyrings for a database that holds data", created)
	}

	stored, err := after.EncryptionKeys(t.Context())
	if err != nil || stored.Initialized() {
		t.Fatalf("encryption keys = %+v, %v, want none", stored, err)
	}
}

func TestANodeThatCannotCreateKeysWritesNothing(t *testing.T) {
	keys := newFakeClusterKeys(t)
	keys.err = errors.New("the HSM key is absent")

	_, err := NewDatabaseWithoutRaft(t.Context(), filepath.Join(t.TempDir(), "ella.db"), WithClusterKeys(keys))
	if !errors.Is(err, keys.err) {
		t.Fatalf("NewDatabaseWithoutRaft = %v, want %v", err, keys.err)
	}
}

func TestInitializeEncryptionKeepsTheFirstKeyring(t *testing.T) {
	keys := newFakeClusterKeys(t)

	database, err := NewDatabaseWithoutRaft(t.Context(), filepath.Join(t.TempDir(), "ella.db"), WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	first, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	sealed, keyring, err := encryption.Initialize(keys.key)
	if err != nil {
		t.Fatal(err)
	}

	keyring.Zeroize()

	_, err = opInitializeEncryption.Invoke(t.Context(), database, &initializeEncryptionPayload{
		Fingerprint: sealed.Wrap.Fingerprint, KeyType: sealed.Wrap.Type, Mechanism: sealed.Wrap.Mechanism,
		WrappedRoot: sealed.Wrap.Wrapped, KeyringID: sealed.KeyringID, Keyring: sealed.Keyring,
	})
	if !errors.Is(err, ErrEncryptionInitialized) {
		t.Fatalf("a second initialization = %v, want ErrEncryptionInitialized", err)
	}

	_, err = opInitializeEncryption.Invoke(t.Context(), database, &initializeEncryptionPayload{Fingerprint: "x"})
	if !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("an invalid initialization = %v, want ErrInvalidCommand", err)
	}

	after, err := database.EncryptionKeys(t.Context())
	if err != nil || string(after.KeyringID) != string(first.KeyringID) {
		t.Fatalf("the keyring changed: %v", err)
	}
}

func TestStandaloneFirstBootInitializesEncryption(t *testing.T) {
	keys := newFakeClusterKeys(t)

	database, err := NewDatabase(t.Context(), filepath.Join(t.TempDir(), "ella.db"), ellaraft.FastTestConfig(), WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	if err := database.WaitForInitialization(t.Context(), 30*time.Second); err != nil {
		t.Fatal(err)
	}

	assertUnlocks(t, database, keys.key)

	if created, installed := keys.counts(); created != 1 || installed != 1 {
		t.Fatalf("created %d, installed %d keyrings, want 1 and 1", created, installed)
	}
}

func TestAStandaloneUpgradeStaysUninitialized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ella.db")

	before, err := NewDatabase(t.Context(), path, ellaraft.FastTestConfig())
	if err != nil {
		t.Fatal(err)
	}

	if err := before.WaitForInitialization(t.Context(), 30*time.Second); err != nil {
		t.Fatal(err)
	}

	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	keys := newFakeClusterKeys(t)

	after, err := NewDatabase(t.Context(), path, ellaraft.FastTestConfig(), WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = after.Close() })

	if err := after.WaitForInitialization(t.Context(), 30*time.Second); err != nil {
		t.Fatal(err)
	}

	if err := after.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}

	if created, _ := keys.counts(); created != 0 {
		t.Fatalf("created %d keyrings for an upgraded install", created)
	}

	stored, err := after.EncryptionKeys(t.Context())
	if err != nil || stored.Initialized() {
		t.Fatalf("encryption keys = %+v, %v, want none", stored, err)
	}
}

func TestOnlyTheNodeFormingAClusterInitializesEncryption(t *testing.T) {
	keys := newFakeClusterKeys(t)
	database := newDatabaseAtVersion(t, SchemaVersion())
	database.clusterKeys = keys
	database.raftMemberIDs = func() []string { return []string{"node-1", "node-2"} }

	if err := database.Initialize(t.Context()); err == nil {
		t.Fatal("a cluster with two members and no data initialized its encryption")
	}

	if created, _ := keys.counts(); created != 0 {
		t.Fatalf("created %d keyrings", created)
	}

	if _, err := database.GetJWTSecret(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the initialization went on without encryption: %v", err)
	}
}

func TestEncryptionWaitsForItsSchema(t *testing.T) {
	keys := newFakeClusterKeys(t)
	database := newDatabaseAtVersion(t, encryptionSchema-1)
	database.clusterKeys = keys

	if err := database.Initialize(t.Context()); !errors.Is(err, ErrMigrationPending) {
		t.Fatalf("Initialize = %v, want ErrMigrationPending", err)
	}

	if created, _ := keys.counts(); created != 0 {
		t.Fatalf("created %d keyrings", created)
	}

	if _, err := database.GetJWTSecret(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the initialization went on without encryption: %v", err)
	}
}
