// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ellanetworks/core/internal/encryption"
)

func TestEncryptionKeysWithoutAKeyringAreNotInitialized(t *testing.T) {
	database := newInitializedCommandTestDB(t)

	keys, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if keys.Initialized() {
		t.Fatalf("keys = %+v, want not initialized", keys)
	}
}

func TestEncryptionKeysBeforeSchema32AreNotInitialized(t *testing.T) {
	database := newDatabaseAtVersion(t, 31)

	keys, err := database.EncryptionKeys(t.Context())
	if err != nil || keys.Initialized() {
		t.Fatalf("keys = %+v, %v; want not initialized", keys, err)
	}

	members, err := database.ClusterMemberEncryptionKeys(t.Context())
	if err != nil || len(members) != 0 {
		t.Fatalf("member keys = %v, %v; want none", members, err)
	}
}

func TestEncryptionKeysReadTheKeyring(t *testing.T) {
	database := newInitializedCommandTestDB(t)
	ctx := t.Context()

	ck, err := encryption.GenerateFileKey(filepath.Join(t.TempDir(), "encryption.key"))
	if err != nil {
		t.Fatal(err)
	}

	defer ck.Zeroize()

	sealed, keyring, err := encryption.Initialize(ck)
	if err != nil {
		t.Fatal(err)
	}

	keyring.Zeroize()

	for _, q := range []struct {
		sql  string
		args []any
	}{
		{
			"INSERT INTO " + EncryptionRootWrapsTableName + " (fingerprint, keyType, mechanism, wrappedRoot) VALUES (?, ?, ?, ?)",
			[]any{sealed.Wrap.Fingerprint, sealed.Wrap.Type, sealed.Wrap.Mechanism, sealed.Wrap.Wrapped},
		},
		{
			"INSERT INTO " + EncryptionKeyringTableName + " (id, keyringID, activeTerm, sealed, state) VALUES (1, ?, 2, ?, 'enabled')",
			[]any{sealed.KeyringID, sealed.Keyring},
		},
		{
			"INSERT INTO " + EncryptionTermsTableName + " (term, upgrade, createdAt) VALUES (1, NULL, 1), (2, ?, 2)",
			[]any{[]byte{9}},
		},
	} {
		if _, err := database.writer().ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}

	keys, err := database.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	switch {
	case !keys.Initialized() || keys.ActiveTerm != 2:
		t.Fatalf("active term = %d", keys.ActiveTerm)
	case !bytes.Equal(keys.KeyringID, sealed.KeyringID) || !bytes.Equal(keys.Keyring, sealed.Keyring):
		t.Fatal("the keyring differs")
	case len(keys.Wraps) != 1 || keys.Wraps[0].Fingerprint != ck.Fingerprint() || !bytes.Equal(keys.Wraps[0].Wrapped, sealed.Wrap.Wrapped):
		t.Fatalf("wraps = %+v", keys.Wraps)
	case !slices.Equal(keys.Terms, []uint32{1, 2}):
		t.Fatalf("terms = %v", keys.Terms)
	case len(keys.Upgrades) != 1 || !bytes.Equal(keys.Upgrades[2], []byte{9}):
		t.Fatalf("upgrades = %v", keys.Upgrades)
	}
}

func TestSetClusterMemberEncryptionKey(t *testing.T) {
	database := newInitializedCommandTestDB(t)
	ctx := t.Context()

	if err := database.UpsertClusterMember(ctx, &ClusterMember{NodeID: "2", APIAddress: "https://10.0.0.2:5002", BinaryVersion: "v1"}); err != nil {
		t.Fatal(err)
	}

	keys, err := database.ClusterMemberEncryptionKeys(ctx)
	if err != nil || keys["2"] != "" {
		t.Fatalf("member keys = %v, %v", keys, err)
	}

	if err := database.SetClusterMemberEncryptionKey(ctx, "2", "fingerprint"); err != nil {
		t.Fatal(err)
	}

	if err := database.UpsertClusterMember(ctx, &ClusterMember{NodeID: "2", APIAddress: "https://10.0.0.2:5003", BinaryVersion: "v2"}); err != nil {
		t.Fatal(err)
	}

	keys, err = database.ClusterMemberEncryptionKeys(ctx)
	if err != nil || keys["2"] != "fingerprint" {
		t.Fatalf("member keys = %v, %v; want the recorded fingerprint kept", keys, err)
	}

	if err := database.SetClusterMemberEncryptionKey(ctx, "2", ""); err != nil {
		t.Fatal(err)
	}

	if keys, err := database.ClusterMemberEncryptionKeys(ctx); err != nil || keys["2"] != "" {
		t.Fatalf("member keys = %v, %v; want none", keys, err)
	}

	if err := database.SetClusterMemberEncryptionKey(ctx, "9", "fingerprint"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown member = %v, want ErrNotFound", err)
	}
}
