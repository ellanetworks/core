// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

func newUpgradedDatabase(t *testing.T) (*Database, *fakeClusterKeys, secretFixture) {
	t.Helper()

	return newPlaintextDatabase(t, SchemaVersion())
}

func newPlaintextDatabase(t *testing.T, version int) (*Database, *fakeClusterKeys, secretFixture) {
	t.Helper()

	database := newDatabaseAtVersion(t, version)

	if err := database.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}

	f := writeEverySecret(t, database)

	if version < encryptionSchema {
		(&goldenRun{t: t, ctx: t.Context(), db: database}).migrate(encryptionSchema)
	}

	keys := newFakeClusterKeys(t)
	database.clusterKeys = keys
	keys.db = func() *Database { return database }

	return database, keys, f
}

func upgrade(t *testing.T, database *Database) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		started, err := database.UpgradeEncryption(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if started {
			return
		}

		if time.Now().After(deadline) {
			t.Fatal("the database did not start its upgrade to encryption")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func encryptEverything(t *testing.T, database *Database) {
	t.Helper()

	for {
		selected, _, err := database.EncryptPlaintext(t.Context(), 3)
		if err != nil {
			t.Fatal(err)
		}

		if selected == 0 {
			break
		}
	}

	if _, _, err := database.ReencryptLocalSecrets(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func assertState(t *testing.T, database *Database, want KeyringState) {
	t.Helper()

	got, err := database.EncryptionState(t.Context())
	if err != nil || got != want {
		t.Fatalf("encryption state = %v, %v, want %v", got, err, want)
	}
}

func TestASchema31DatabaseUpgradesToEncryption(t *testing.T) {
	database, keys, f := newPlaintextDatabase(t, encryptionSchema-1)
	ctx := t.Context()

	assertState(t, database, KeyringAbsent)

	if plaintext, err := database.PlaintextValues(ctx); err != nil || plaintext == 0 {
		t.Fatalf("plaintext values before the upgrade = %d, %v", plaintext, err)
	}

	started, err := database.UpgradeEncryption(ctx)
	if err != nil || !started {
		t.Fatalf("UpgradeEncryption = %v, %v", started, err)
	}

	assertState(t, database, KeyringMigrating)

	if created, installed := keys.counts(); created != 1 || installed != 1 {
		t.Fatalf("created %d, installed %d keyrings, want 1 and 1", created, installed)
	}

	if again, err := database.UpgradeEncryption(ctx); err != nil || again {
		t.Fatalf("a second UpgradeEncryption = %v, %v", again, err)
	}

	if s, err := database.GetSubscriberCredentials(ctx, f.imsi); err != nil || s.PermanentKey != testKi || s.Opc != testOPc {
		t.Fatalf("a plaintext subscriber during the migration = %+v, %v", s, err)
	}

	profile, err := database.GetProfile(ctx, InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	if err := database.CreateSubscriber(ctx, &Subscriber{Imsi: "001010000000003", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID}); err != nil {
		t.Fatal(err)
	}

	var kind string
	if err := database.reader().QueryRowContext(ctx, "SELECT typeof(permanentKey) FROM subscribers WHERE imsi = '001010000000003'").Scan(&kind); err != nil || kind != "blob" {
		t.Fatalf("a subscriber written during the migration holds a %s Ki: %v", kind, err)
	}

	if err := database.CompleteEncryptionMigration(ctx); !errors.Is(err, ErrEncryptionMigrating) {
		t.Fatalf("completing with plaintext left = %v, want %v", err, ErrEncryptionMigrating)
	}

	plaintext, err := database.PlaintextValues(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if remaining, err := database.StaleValues(ctx); err != nil || remaining != plaintext || remaining == 0 {
		t.Fatalf("values left to migrate = %d, %v, want the %d plaintext values", remaining, err, plaintext)
	}

	if term, ok, err := database.LocalSecretsTerm(ctx); err != nil || !ok || term != 0 {
		t.Fatalf("the local term with plaintext BGP passwords = %d, %v, %v, want 0", term, ok, err)
	}

	encryptEverything(t, database)

	if term, ok, err := database.LocalSecretsTerm(ctx); err != nil || !ok || term != 1 {
		t.Fatalf("the local term once encrypted = %d, %v, %v, want 1", term, ok, err)
	}

	if remaining, err := database.StaleValues(ctx); err != nil || remaining != 0 {
		t.Fatalf("values left to migrate once encrypted = %d, %v", remaining, err)
	}

	report, err := database.VerifySecrets(ctx)
	if err != nil || report.Plaintext != 0 || report.Failed != 0 || report.Verified == 0 {
		t.Fatalf("verification = %+v, %v", report, err)
	}

	if err := database.CompleteEncryptionMigration(ctx); err != nil {
		t.Fatal(err)
	}

	assertState(t, database, KeyringEnabled)

	for _, c := range secretColumns {
		for _, v := range storedValues(t, database, c) {
			if len(v.value) > 0 && (v.kind != "blob" || !isCiphertext(v.value)) {
				t.Errorf("%s holds a %s value that is not ciphertext after the upgrade", c, v.kind)
			}
		}
	}

	if s, err := database.GetSubscriberCredentials(ctx, f.imsi); err != nil || s.PermanentKey != testKi || s.Opc != testOPc {
		t.Fatalf("an upgraded subscriber = %+v, %v", s, err)
	}

	if code, err := database.GetOperatorCode(ctx); err != nil || code != f.operatorCode {
		t.Fatalf("the upgraded operator code = %q, %v", code, err)
	}

	if o, err := database.GetOIDC(ctx); err != nil || o.ClientSecret != f.oidcSecret {
		t.Fatalf("the upgraded OIDC client secret = %q, %v", o.ClientSecret, err)
	}

	if peer, err := database.GetBGPPeer(ctx, f.bgpPeerID); err != nil || peer.Password != f.bgpPassword {
		t.Fatalf("an upgraded BGP peer = %+v, %v", peer, err)
	}
}

func TestAnUpgradeWaitsForTheEncryptionSchemaAndExistingData(t *testing.T) {
	keys := newFakeClusterKeys(t)

	old := newDatabaseAtVersion(t, encryptionSchema-1)

	if err := old.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}

	old.clusterKeys = keys

	if started, err := old.UpgradeEncryption(t.Context()); err != nil || started {
		t.Fatalf("UpgradeEncryption before the encryption schema = %v, %v", started, err)
	}

	empty := newDatabaseAtVersion(t, SchemaVersion())
	empty.clusterKeys = keys

	if started, err := empty.UpgradeEncryption(t.Context()); err != nil || started {
		t.Fatalf("UpgradeEncryption of a database without data = %v, %v", started, err)
	}

	if created, _ := keys.counts(); created != 0 {
		t.Fatalf("created %d keyrings", created)
	}
}

func TestAPlaintextProposalAfterTheUpgradeIsRefusedAndRetried(t *testing.T) {
	database, _, _ := newUpgradedDatabase(t)
	ctx := t.Context()

	if _, err := database.UpgradeEncryption(ctx); err != nil {
		t.Fatal(err)
	}

	profile, err := database.GetProfile(ctx, InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	body, err := json.Marshal(&Subscriber{ID: "01890000-0000-7000-8000-0000000000d1", Imsi: "001010000000009", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID})
	if err != nil {
		t.Fatal(err)
	}

	_, err = database.proposeCommand(ctx, "CreateSubscriber", body)
	if !errors.Is(err, ErrStaleDataKey) || errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("a plaintext CreateSubscriber after the upgrade = %v, want a retryable %v", err, ErrStaleDataKey)
	}

	if _, err := database.GetSubscriber(ctx, "001010000000009"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the refused subscriber exists: %v", err)
	}

	generation, _ := database.encryption.load()
	database.encryption.store(generation, encryptionOff)

	if err := database.CreateSubscriber(ctx, &Subscriber{Imsi: "001010000000009", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID}); err != nil {
		t.Fatalf("a writer that missed the upgrade did not retry encrypted: %v", err)
	}

	var stored []byte
	if err := database.reader().QueryRowContext(ctx, "SELECT permanentKey FROM subscribers WHERE imsi = '001010000000009'").Scan(&stored); err != nil || !isCiphertext(stored) {
		t.Fatalf("the retried subscriber's Ki is not encrypted: %v", err)
	}
}

func TestLegacyBinarySecretsThatLookLikeCiphertext(t *testing.T) {
	header := []byte{0xE1, 0x01, 0x00, 0x00, 0x00, 0x01}

	for _, tc := range []struct {
		name       string
		value      []byte
		ciphertext bool
	}{
		{"a 32-byte JWT secret starting with the header", append(append([]byte{}, header...), bytes.Repeat([]byte{7}, 26)...), false},
		{"one byte short of a ciphertext", append(append([]byte{}, header...), bytes.Repeat([]byte{7}, encryption.Overhead-len(header)-1)...), false},
		{"another version", append([]byte{0xE1, 0x02, 0, 0, 0, 1}, bytes.Repeat([]byte{7}, encryption.Overhead)...), false},
		{"plaintext", []byte("465b5ce8b199b49faa5f0a2ee238a6bc"), false},
		{"a ciphertext", append(append([]byte{}, header...), bytes.Repeat([]byte{7}, encryption.Overhead)...), true},
	} {
		if got := isCiphertext(tc.value); got != tc.ciphertext {
			t.Errorf("%s: isCiphertext = %v, want %v", tc.name, got, tc.ciphertext)
		}
	}

	database, _, _ := newUpgradedDatabase(t)
	ctx := t.Context()

	jwt := append(append([]byte{}, header...), bytes.Repeat([]byte{0x42}, jwtSecretSize-len(header))...)
	if err := database.SetJWTSecret(ctx, jwt); err != nil {
		t.Fatal(err)
	}

	hmacKey := append(append([]byte{}, header...), bytes.Repeat([]byte{0x43}, 26)...)
	if err := database.InitClusterJoinHMACKey(ctx, hmacKey); err != nil {
		t.Fatal(err)
	}

	if _, err := database.UpgradeEncryption(ctx); err != nil {
		t.Fatal(err)
	}

	if got, err := database.GetJWTSecret(ctx); err != nil || !bytes.Equal(got, jwt) {
		t.Fatalf("the legacy JWT secret during the migration = %x, %v", got, err)
	}

	if got, err := database.GetClusterJoinHMACKey(ctx); err != nil || !bytes.Equal(got, hmacKey) {
		t.Fatalf("the legacy join HMAC key during the migration = %x, %v", got, err)
	}

	encryptEverything(t, database)

	for _, c := range []secretColumn{jwtSecretColumn, joinHMACColumn} {
		for _, v := range storedValues(t, database, c) {
			if !isCiphertext(v.value) {
				t.Errorf("the legacy %s was not encrypted", c)
			}
		}
	}

	if got, err := database.GetJWTSecret(ctx); err != nil || !bytes.Equal(got, jwt) {
		t.Fatalf("the encrypted legacy JWT secret = %x, %v", got, err)
	}

	if got, err := database.GetClusterJoinHMACKey(ctx); err != nil || !bytes.Equal(got, hmacKey) {
		t.Fatalf("the encrypted legacy join HMAC key = %x, %v", got, err)
	}

	if err := database.CompleteEncryptionMigration(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestVerificationReportsUndecryptableSecrets(t *testing.T) {
	database, _, f := newUpgradedDatabase(t)
	ctx := t.Context()

	if _, err := database.UpgradeEncryption(ctx); err != nil {
		t.Fatal(err)
	}

	subscriber, err := database.GetSubscriber(ctx, f.imsi)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := opEncryptPlaintext.Invoke(ctx, database, &reencryptPayload{Values: []ReencryptedValue{{
		Table: opcColumn.Table, Column: opcColumn.Column, Row: subscriber.ID, Old: []byte(testOPc), New: goldenSealed(1, 0x5a),
	}}}); err != nil {
		t.Fatal(err)
	}

	encryptEverything(t, database)

	report, err := database.VerifySecrets(ctx)
	if err != nil || report.Failed != 1 || report.Plaintext != 0 {
		t.Fatalf("verification of a corrupted secret = %+v, %v, want one failure", report, err)
	}
}

func TestTheMigrationWaitsForEveryMember(t *testing.T) {
	database, _, _ := newUpgradedDatabase(t)
	ctx := t.Context()

	if err := database.UpsertClusterMember(ctx, &ClusterMember{NodeID: "2", APIAddress: "https://10.0.0.2:5002"}); err != nil {
		t.Fatal(err)
	}

	if _, err := database.UpgradeEncryption(ctx); err != nil {
		t.Fatal(err)
	}

	encryptEverything(t, database)

	if err := database.CompleteEncryptionMigration(ctx); !errors.Is(err, ErrEncryptionMigrating) {
		t.Fatalf("completing before member 2 encrypted its own secrets = %v, want %v", err, ErrEncryptionMigrating)
	}

	if err := database.SetClusterMemberLocalTerm(ctx, "2", 1); err != nil {
		t.Fatal(err)
	}

	if err := database.CompleteEncryptionMigration(ctx); err != nil {
		t.Fatal(err)
	}
}

const (
	forensicKi       = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	forensicOPc      = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
	forensicPassword = "forensic-bgp-password-7d1c"
)

func forensicNeedles(t *testing.T) [][]byte {
	t.Helper()

	var needles [][]byte

	for _, s := range []string{forensicKi, forensicOPc} {
		needles = append(needles, []byte(s), []byte(strings.ToUpper(s)))
	}

	return append(needles, []byte(forensicPassword))
}

func plaintextFiles(t *testing.T, dir string) []string {
	t.Helper()

	var found []string

	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		for _, needle := range forensicNeedles(t) {
			if bytes.Contains(raw, needle) {
				rel, _ := filepath.Rel(dir, path)
				found = append(found, rel+": "+string(needle))
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return found
}

func TestThePurgeLeavesNoPlaintextSecretInTheNodeFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ella.db")
	ctx := t.Context()

	before, err := NewDatabase(ctx, path, ellaraft.FastTestConfig())
	if err != nil {
		t.Fatal(err)
	}

	if err := before.WaitForInitialization(ctx, 30*time.Second); err != nil {
		t.Fatal(err)
	}

	profile, err := before.GetProfile(ctx, InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	for _, imsi := range []string{"001010000000001", "001010000000002"} {
		if err := before.CreateSubscriber(ctx, &Subscriber{Imsi: imsi, SequenceNumber: "000000000020", PermanentKey: forensicKi, Opc: forensicOPc, ProfileID: profile.ID}); err != nil {
			t.Fatal(err)
		}
	}

	if err := before.CreateBGPPeer(ctx, &BGPPeer{Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: forensicPassword}); err != nil {
		t.Fatal(err)
	}

	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, restoreBundleFile), []byte(forensicKi), 0o600); err != nil {
		t.Fatal(err)
	}

	if found := plaintextFiles(t, dir); len(found) == 0 {
		t.Fatal("the plaintext secrets are not on disk before the upgrade: the check finds nothing")
	}

	keys := newFakeClusterKeys(t)

	database, err := NewDatabase(ctx, path, ellaraft.FastTestConfig(), WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.db = func() *Database { return database }

	if err := database.WaitForInitialization(ctx, 30*time.Second); err != nil {
		t.Fatal(err)
	}

	upgrade(t, database)

	if purged, err := database.PurgePlaintext(ctx); err != nil || purged {
		t.Fatalf("a purge during the migration = %v, %v", purged, err)
	}

	encryptEverything(t, database)

	if err := database.CompleteEncryptionMigration(ctx); err != nil {
		t.Fatal(err)
	}

	if found := plaintextFiles(t, dir); len(found) == 0 {
		t.Fatal("the encrypted database left no plaintext copy to purge: the check finds nothing")
	}

	if purged, err := database.PurgePlaintext(ctx); err != nil || !purged {
		t.Fatalf("PurgePlaintext = %v, %v", purged, err)
	}

	if found := plaintextFiles(t, dir); len(found) > 0 {
		t.Fatalf("plaintext secrets remain after the purge: %v", found)
	}

	if done, err := database.PlaintextPurged(ctx); err != nil || !done {
		t.Fatalf("PlaintextPurged = %v, %v", done, err)
	}

	if again, err := database.PurgePlaintext(ctx); err != nil || again {
		t.Fatalf("a second purge = %v, %v", again, err)
	}

	if s, err := database.GetSubscriberCredentials(ctx, "001010000000001"); err != nil || s.PermanentKey != forensicKi || s.Opc != forensicOPc {
		t.Fatalf("the subscriber after the purge = %+v, %v", s, err)
	}

	if err := database.CreateSubscriber(ctx, &Subscriber{Imsi: "001010000000003", SequenceNumber: "000000000020", PermanentKey: forensicKi, Opc: forensicOPc, ProfileID: profile.ID}); err != nil {
		t.Fatalf("a write after the purge: %v", err)
	}

	if found := plaintextFiles(t, dir); len(found) > 0 {
		t.Fatalf("a write after the purge stored plaintext: %v", found)
	}
}

func TestASnapshotInstallClearsThePurgeMarker(t *testing.T) {
	ctx := t.Context()
	keys := newFakeClusterKeys(t)

	database, err := NewDatabase(ctx, filepath.Join(t.TempDir(), "ella.db"), ellaraft.FastTestConfig())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	if err := database.WaitForInitialization(ctx, 30*time.Second); err != nil {
		t.Fatal(err)
	}

	database.clusterKeys = keys
	keys.db = func() *Database { return database }

	upgrade(t, database)

	encryptEverything(t, database)

	if err := database.CompleteEncryptionMigration(ctx); err != nil {
		t.Fatal(err)
	}

	if purged, err := database.PurgePlaintext(ctx); err != nil || !purged {
		t.Fatalf("PurgePlaintext = %v, %v", purged, err)
	}

	if err := database.Reopen(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(database.purgeMarkerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the purge marker survived a snapshot install: %v", err)
	}

	if done, err := database.PlaintextPurged(ctx); err != nil || done {
		t.Fatalf("PlaintextPurged after a snapshot install = %v, %v", done, err)
	}

	if purged, err := database.PurgePlaintext(ctx); err != nil || !purged {
		t.Fatalf("PurgePlaintext after a snapshot install = %v, %v", purged, err)
	}
}

func TestThePurgeMarkerBelongsToItsKeyring(t *testing.T) {
	database, _, _ := newUpgradedDatabase(t)
	ctx := t.Context()

	if _, err := database.UpgradeEncryption(ctx); err != nil {
		t.Fatal(err)
	}

	encryptEverything(t, database)

	if err := database.CompleteEncryptionMigration(ctx); err != nil {
		t.Fatal(err)
	}

	if err := writeFileDurably(database.purgeMarkerPath(), []byte(strings.Repeat("ab", 16)+"\n")); err != nil {
		t.Fatal(err)
	}

	if purged, err := database.PurgePlaintext(ctx); err != nil || !purged {
		t.Fatalf("PurgePlaintext with the marker of another keyring = %v, %v", purged, err)
	}
}
