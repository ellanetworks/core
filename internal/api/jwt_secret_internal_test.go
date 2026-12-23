// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package api

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
)

func TestTheJWTSecretCacheClearsOnLockAndReloadsOnUnlock(t *testing.T) {
	dir := t.TempDir()
	keys := keymanager.New(config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(dir, "encryption.key")}}, dir)

	database, err := db.NewDatabaseWithoutRaft(t.Context(), filepath.Join(dir, "ella.db"), db.WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.Attach(database, nil)

	secret, err := database.GetJWTSecret(t.Context())
	if err != nil || len(secret) == 0 {
		t.Fatalf("JWT secret = %x, %v", secret, err)
	}

	cache := server.NewJWTSecret(secret)
	wakeup := make(chan struct{}, 1)

	go watchJWTSecret(t.Context(), database, cache, wakeup)

	waitFor := func(what string, want []byte) {
		t.Helper()

		wakeup <- struct{}{}

		deadline := time.Now().Add(5 * time.Second)
		for !bytes.Equal(cache.Get(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the cached JWT secret is %x, want %x", what, cache.Get(), want)
			}

			time.Sleep(5 * time.Millisecond)
		}
	}

	keys.Keys().Lock()
	waitFor("locked", []byte{})

	if err := keys.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	waitFor("unlocked", secret)
}

func TestTheJWTSecretCacheSurvivesADataKeyTheNodeHasNotInstalledYet(t *testing.T) {
	dir := t.TempDir()
	keys := keymanager.New(config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(dir, "encryption.key")}}, dir)

	database, err := db.NewDatabaseWithoutRaft(t.Context(), filepath.Join(dir, "ella.db"), db.WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.Attach(database, nil)

	secret, err := database.GetJWTSecret(t.Context())
	if err != nil || len(secret) == 0 {
		t.Fatalf("JWT secret = %x, %v", secret, err)
	}

	var stored []byte
	if err := database.PlainDB().QueryRowContext(t.Context(), "SELECT secret FROM jwt_secret").Scan(&stored); err != nil {
		t.Fatal(err)
	}

	active, err := keys.Keys().ActiveTerm()
	if err != nil {
		t.Fatal(err)
	}

	newer := bytes.Clone(stored)
	binary.BigEndian.PutUint32(newer[2:6], active+1)

	if _, err := database.PlainDB().ExecContext(t.Context(), "UPDATE jwt_secret SET secret = ?", newer); err != nil {
		t.Fatal(err)
	}

	cache := server.NewJWTSecret(secret)
	wakeup := make(chan struct{}, 1)

	go watchJWTSecret(t.Context(), database, cache, wakeup)

	wakeup <- struct{}{}

	wakeup <- struct{}{}

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !bytes.Equal(cache.Get(), secret) {
			t.Fatalf("the cached JWT secret is %x while the node waits for a newer data key, want %x", cache.Get(), secret)
		}

		time.Sleep(5 * time.Millisecond)
	}
}
