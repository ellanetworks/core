// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
)

func startKeyChange(t *testing.T, node encryptedNode) string {
	t.Helper()

	next := filepath.Join(t.TempDir(), "next.key")

	to, err := encryption.GenerateFileKey(next)
	if err != nil {
		t.Fatal(err)
	}

	defer to.Zeroize()

	from, err := encryption.LoadFileKey(node.keyPath)
	if err != nil {
		t.Fatal(err)
	}

	defer from.Zeroize()

	st, err := node.db.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	w, err := encryption.Rewrap(to, st.Wraps, st.Keyring, st.KeyringID, from)
	if err != nil {
		t.Fatal(err)
	}

	if err := node.db.AddRootWrap(t.Context(), st, w); err != nil {
		t.Fatalf("add the next cluster key: %v", err)
	}

	return next
}

func wrapsOf(t *testing.T, database *db.Database) []string {
	t.Helper()

	st, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	out := make([]string, 0, len(st.Wraps))
	for _, w := range st.Wraps {
		out = append(out, w.Fingerprint)
	}

	return out
}

func TestRestoreDuringAKeyChangeKeepsBothKeys(t *testing.T) {
	node := newEncryptedNode(t, "")
	createRestoredSubscriber(t, node.db, restoredIMSI)
	backup := backupOf(t, node.db)

	startKeyChange(t, node)

	before := wrapsOf(t, node.db)
	if len(before) != 2 {
		t.Fatalf("wraps during the key change = %v, want two", before)
	}

	if err := node.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, node.db)

	if after := wrapsOf(t, node.db); !slices.Equal(after, before) {
		t.Fatalf("wraps after the restore = %v, want %v", after, before)
	}
}

func TestRestoreABackupTakenDuringAKeyChangeWithTheNewKey(t *testing.T) {
	source := newEncryptedNode(t, "")
	createRestoredSubscriber(t, source.db, restoredIMSI)
	next := startKeyChange(t, source)
	backup := backupOf(t, source.db)

	target := newEncryptedNode(t, next)
	catchUp(t, target.db, source.db)

	if err := target.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, target.db)
}
