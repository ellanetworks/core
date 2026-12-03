// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db_test

import (
	"database/sql"
	"maps"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/internal/db"
)

type memberKey struct {
	key  string
	term uint32
}

func setMemberKey(t *testing.T, database *db.Database, id string, k memberKey) {
	t.Helper()

	if err := database.SetClusterMemberEncryptionKey(t.Context(), id, k.key); err != nil {
		t.Fatal(err)
	}

	if err := database.SetClusterMemberLocalTerm(t.Context(), id, k.term); err != nil {
		t.Fatal(err)
	}
}

func addMember(t *testing.T, database *db.Database, id string, k memberKey) {
	t.Helper()

	if err := database.UpsertClusterMember(t.Context(), &db.ClusterMember{NodeID: id, APIAddress: "https://10.0.0." + id + ":5002"}); err != nil {
		t.Fatal(err)
	}

	setMemberKey(t, database, id, k)
}

func memberKeysOf(t *testing.T, database *db.Database) map[string]memberKey {
	t.Helper()

	keys, err := database.ClusterMemberEncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	terms, err := database.ClusterMemberLocalTerms(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]memberKey{}
	for id, key := range keys {
		out[id] = memberKey{key: key, term: terms[id]}
	}

	return out
}

func requireMemberKeys(t *testing.T, database *db.Database, want map[string]memberKey) {
	t.Helper()

	if got := memberKeysOf(t, database); !maps.Equal(got, want) {
		t.Fatalf("member encryption keys after the restore = %v, want %v", got, want)
	}
}

func TestRestoreKeepsTheLiveMemberKeys(t *testing.T) {
	node := newEncryptedNode(t, "")
	self := node.db.RaftID()
	createRestoredSubscriber(t, node.db, restoredIMSI)

	addMember(t, node.db, self, memberKey{key: "backup-key", term: 5})
	addMember(t, node.db, "2", memberKey{key: "backup-key", term: 5})

	backup := backupOf(t, node.db)

	live := memberKey{key: "live-key", term: 1}
	setMemberKey(t, node.db, self, live)

	if err := node.db.DeleteClusterMember(t.Context(), "2"); err != nil {
		t.Fatal(err)
	}

	addMember(t, node.db, "3", memberKey{key: "live-key", term: 1})

	if err := node.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, node.db)
	requireMemberKeys(t, node.db, map[string]memberKey{self: live, "2": {}})
}

func TestRestoreOfAForeignBackupKeepsTheLiveMemberKeys(t *testing.T) {
	source := newEncryptedNode(t, "")
	createRestoredSubscriber(t, source.db, restoredIMSI)
	addMember(t, source.db, source.db.RaftID(), memberKey{key: "foreign-key", term: 9})
	addMember(t, source.db, "2", memberKey{key: "foreign-key", term: 9})

	backup := backupOf(t, source.db)

	target := newEncryptedNode(t, source.keyPath)
	catchUp(t, target.db, source.db)

	self := target.db.RaftID()
	live := memberKey{key: "live-key", term: 1}
	addMember(t, target.db, self, live)

	if err := target.db.Restore(t.Context(), backup); err != nil {
		t.Fatalf("restore: %v", err)
	}

	requireRestoredCredentials(t, target.db)

	want := map[string]memberKey{"2": {}, source.db.RaftID(): {}}
	if self == source.db.RaftID() {
		want[self] = live
	}

	requireMemberKeys(t, target.db, want)
}

func TestARestoreBundleForgetsTheMemberKeys(t *testing.T) {
	node := newEncryptedNode(t, "")
	addMember(t, node.db, node.db.RaftID(), memberKey{key: "backup-key", term: 5})
	addMember(t, node.db, "2", memberKey{key: "backup-key", term: 5})

	backup := backupOf(t, node.db)
	dbPath := filepath.Join(t.TempDir(), "ella.db")

	if err := db.ExtractForRestore(backup.Name(), dbPath); err != nil {
		t.Fatal(err)
	}

	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	var remembered int
	if err := conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM cluster_members WHERE encryptionKey != '' OR localTerm != 0").
		Scan(&remembered); err != nil {
		t.Fatal(err)
	}

	var members int
	if err := conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM cluster_members").Scan(&members); err != nil {
		t.Fatal(err)
	}

	if remembered != 0 || members < 2 {
		t.Fatalf("the restore bundle keeps %d member encryption keys of %d members, want none", remembered, members)
	}
}
