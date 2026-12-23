// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

func newEncryptedDB(t *testing.T) (*db.Database, *keymanager.Manager) {
	t.Helper()

	dir := t.TempDir()
	keys := keymanager.New(fileKeyConfig(filepath.Join(dir, "encryption.key")), dir)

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

	return database, keys
}

func writeBackup(t *testing.T, database *db.Database) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "backup.tar.gz")

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = f.Close() }()

	if err := database.Backup(t.Context(), f); err != nil {
		t.Fatalf("back up: %v", err)
	}

	return path
}

func appliedIndex(t *testing.T, database *db.Database) int64 {
	t.Helper()

	var applied int64
	if err := database.PlainDB().QueryRowContext(t.Context(), "SELECT lastApplied FROM fsm_state WHERE id = 1").Scan(&applied); err != nil {
		t.Fatal(err)
	}

	return applied
}

func catchUpWith(t *testing.T, target, source *db.Database) {
	t.Helper()

	profile, err := target.GetProfile(t.Context(), db.InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; appliedIndex(t, target) < appliedIndex(t, source); i++ {
		if err := target.CreateSubscriber(t.Context(), &db.Subscriber{
			Imsi: fmt.Sprintf("00101900000%04d", i), SequenceNumber: "000000000020",
			PermanentKey: "5122250214c33e723a5dd523fc145fc0", Opc: "981d464c7c52eb6e5036234984ad0bcf", ProfileID: profile.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestoreEndpointRefusesABackupNoConfiguredKeyUnlocks(t *testing.T) {
	source, _ := newEncryptedDB(t)
	backupPath := writeBackup(t, source)

	target, _ := newEncryptedDB(t)

	env, err := buildTestEnv(target)
	if err != nil {
		t.Fatal(err)
	}

	defer env.Server.Close()

	client := newTestClient(env.Server)

	token, err := initializeAndRefresh(env.Server.URL, client)
	if err != nil {
		t.Fatal(err)
	}

	catchUpWith(t, target, source)

	statusCode, response, err := restore(env.Server.URL, client, token, backupPath)
	if err != nil {
		t.Fatal(err)
	}

	if statusCode != http.StatusConflict || !strings.Contains(response.Error, "encryption.previous-key") {
		t.Fatalf("restore = %d %q, want %d naming encryption.previous-key", statusCode, response.Error, http.StatusConflict)
	}
}

func TestRestoreEndpointOnALockedNode(t *testing.T) {
	database, keys := newEncryptedDB(t)

	env, err := buildTestEnv(database)
	if err != nil {
		t.Fatal(err)
	}

	defer env.Server.Close()

	client := newTestClient(env.Server)

	token, err := initializeAndRefresh(env.Server.URL, client)
	if err != nil {
		t.Fatal(err)
	}

	backupPath := writeBackup(t, database)

	keys.Keys().Lock()

	statusCode, response, err := restore(env.Server.URL, client, token, backupPath)
	if err != nil {
		t.Fatal(err)
	}

	if statusCode != http.StatusServiceUnavailable {
		t.Fatalf("restore on a locked node = %d %q, want %d", statusCode, response.Error, http.StatusServiceUnavailable)
	}
}
