// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

const (
	purgeMarkerFile    = "encryption.purged"
	restoreBundleFile  = "restore.bundle"
	checkpointDeadline = 2 * time.Minute
	checkpointMinPause = 50 * time.Millisecond
	checkpointMaxPause = 2 * time.Second
)

var ErrPurgeIncomplete = errors.New("the plaintext copies of the secrets are not all removed")

func (db *Database) purgeMarkerPath() string {
	return filepath.Join(db.dataDir, "raft", purgeMarkerFile)
}

func (db *Database) PlaintextPurged(ctx context.Context) (bool, error) {
	state, id, err := db.keyringState(ctx, db.reader())
	if err != nil || state != KeyringEnabled {
		return false, err
	}

	return db.purgedFor(id), nil
}

func (db *Database) purgedFor(keyringID []byte) bool {
	raw, err := os.ReadFile(db.purgeMarkerPath())
	if err != nil {
		return false
	}

	return bytes.Equal(bytes.TrimSpace(raw), []byte(hex.EncodeToString(keyringID)))
}

func (db *Database) forgetPurge() {
	db.installs.Add(1)

	if err := os.Remove(db.purgeMarkerPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.DBLog.Warn("Failed to remove the marker of the removed plaintext secrets", zap.Error(err))
	}
}

func (db *Database) PurgePlaintext(ctx context.Context) (bool, error) {
	installs := db.installs.Load()

	state, id, err := db.keyringState(ctx, db.reader())
	if err != nil || state != KeyringEnabled || db.purgedFor(id) {
		return false, err
	}

	if !db.restoreMu.TryLock() {
		return false, ErrRestoreInProgress
	}

	defer db.restoreMu.Unlock()

	if err := db.encryptLocalSecretsForPurge(ctx); err != nil {
		return false, err
	}

	if err := db.vacuum(ctx); err != nil {
		return false, err
	}

	if db.raftManager != nil {
		if err := db.raftManager.PurgeHistory(ctx); err != nil {
			return false, fmt.Errorf("remove the plaintext copies from the raft store: %w", err)
		}
	}

	bundle := filepath.Join(db.dataDir, restoreBundleFile)
	if err := os.Remove(bundle); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove the stale %s: %w", restoreBundleFile, err)
	}

	if db.installs.Load() != installs {
		return false, fmt.Errorf("%w: a snapshot was installed meanwhile", ErrPurgeIncomplete)
	}

	if err := writeFileDurably(db.purgeMarkerPath(), []byte(hex.EncodeToString(id)+"\n")); err != nil {
		return false, fmt.Errorf("record the removal of the plaintext secrets: %w", err)
	}

	logger.DBLog.Info("Removed the plaintext copies of the secrets from this node's database, WAL, raft store and snapshots")

	return true, nil
}

func (db *Database) encryptLocalSecretsForPurge(ctx context.Context) error {
	plaintext, err := db.localPlaintextRemains(ctx)
	if err != nil || !plaintext {
		return err
	}

	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return fmt.Errorf("%w: this node's own secrets are not encrypted yet: %w", ErrPurgeIncomplete, encryption.ErrLocked)
	}

	if _, err := db.encryptLocalPlaintext(ctx, keys); err != nil {
		return err
	}

	if plaintext, err = db.localPlaintextRemains(ctx); err != nil || !plaintext {
		return err
	}

	return fmt.Errorf("%w: this node's own secrets changed meanwhile", ErrPurgeIncomplete)
}

func (db *Database) vacuum(ctx context.Context) error {
	if _, err := db.writer().ExecContext(ctx, "PRAGMA temp_store = MEMORY"); err != nil {
		return fmt.Errorf("keep the vacuum in memory: %w", err)
	}

	if _, err := db.writer().ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("vacuum the database: %w", err)
	}

	deadline := time.Now().Add(checkpointDeadline)
	pause := checkpointMinPause

	for {
		var busy, frames, checkpointed int

		if err := db.writer().QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &checkpointed); err != nil {
			return fmt.Errorf("checkpoint the WAL: %w", err)
		}

		if busy == 0 {
			return nil
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("%w: readers kept the WAL busy for %s", ErrPurgeIncomplete, checkpointDeadline)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}

		pause = min(2*pause, checkpointMaxPause)
	}
}

func writeFileDurably(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	tmp := path + ".tmp"

	f, err := os.OpenFile(filepath.Clean(tmp), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}

	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}

	if err := os.Rename(tmp, path); err != nil {
		return err
	}

	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}

	defer func() { _ = dir.Close() }()

	return dir.Sync()
}
