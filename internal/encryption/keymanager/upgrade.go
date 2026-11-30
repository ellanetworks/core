// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

const (
	upgradeInterval = 5 * time.Second
	purgeMinBackoff = 30 * time.Second
	purgeMaxBackoff = 10 * time.Minute
)

type UpgradeStore interface {
	EncryptionState(ctx context.Context) (db.KeyringState, error)
	UpgradeEncryption(ctx context.Context) (bool, error)
	EncryptPlaintext(ctx context.Context, limit int) (int, int, error)
	VerifySecrets(ctx context.Context) (db.SecretsVerification, error)
	CompleteEncryptionMigration(ctx context.Context) error
	PurgePlaintext(ctx context.Context) (bool, error)
}

type migration struct {
	failures atomic.Int64
	awaiting atomic.Bool
}

func (m *Manager) Upgrade(ctx context.Context) {
	ticker := time.NewTicker(upgradeInterval)
	defer ticker.Stop()

	reported := ""

	for {
		err := m.upgradeStep(ctx)

		switch {
		case ctx.Err() != nil:
		case err == nil:
			reported = ""
		case err.Error() != reported:
			reported = err.Error()

			logger.EllaLog.Warn("Failed to start the encryption of the stored secrets", zap.Error(err))
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Manager) upgradeStep(ctx context.Context) error {
	if !m.store.IsLeader() {
		return nil
	}

	state, err := m.store.EncryptionState(ctx)

	switch {
	case err != nil:
		return err
	case state == db.KeyringAbsent:
		return m.startUpgrade(ctx)
	case state == db.KeyringMigrating && m.migration.awaiting.Load() && m.membersEncrypted(ctx):
		m.migration.awaiting.Store(false)
		m.Tidy()
	}

	return nil
}

func (m *Manager) startUpgrade(ctx context.Context) error {
	generating := false

	if m.cfg.Key.Type == config.KeyTypeFile {
		_, err := os.Stat(m.cfg.Key.FilePath)
		generating = errors.Is(err, fs.ErrNotExist)
	}

	started, err := m.store.UpgradeEncryption(ctx)
	if err != nil {
		if generating {
			m.discardUnusedKeyFile(ctx)
		}

		return err
	}

	if started {
		logger.EllaLog.Info("Encrypting the secrets stored before this upgrade")
		m.Tidy()
	}

	return nil
}

func (m *Manager) discardUnusedKeyFile(ctx context.Context) {
	st, err := m.store.EncryptionKeys(ctx)
	if err != nil || !st.Initialized() {
		return
	}

	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	k, err := load(m.cfg.Key)
	if err != nil {
		return
	}

	key := &JoinKey{Fingerprint: k.Fingerprint(), Type: k.Type(), Mechanism: k.Mechanism()}
	unused := !hasWrap(st, k)
	k.Zeroize()

	if !unused {
		return
	}

	if err := m.moveKeyFileAside(ctx, key); err != nil {
		logger.EllaLog.Warn("Failed to move aside the encryption key file that another node's upgrade made unused", zap.Error(err))
		return
	}

	m.Poke()
}

func (m *Manager) membersEncrypted(ctx context.Context) bool {
	terms, err := m.store.ClusterMemberLocalTerms(ctx)
	if err != nil {
		return false
	}

	for _, term := range terms {
		if term == 0 {
			return false
		}
	}

	return true
}

func (m *Manager) migrate(ctx context.Context) error {
	state, err := m.store.EncryptionState(ctx)
	if err != nil || state != db.KeyringMigrating {
		return err
	}

	if err := m.encryptPlaintext(ctx); err != nil {
		return err
	}

	report, err := m.store.VerifySecrets(ctx)
	if err != nil {
		return err
	}

	m.migration.failures.Store(int64(report.Failed + report.Plaintext))

	logger.EllaLog.Info("Verified the stored secrets", zap.Int("decrypted", report.Verified),
		zap.Int("not_encrypted", report.Plaintext), zap.Int("undecryptable", report.Failed))

	if report.Failed > 0 || report.Plaintext > 0 {
		logger.EllaLog.Error("The encryption of the stored secrets is not complete: until every secret decrypts, the cluster "+
			"keeps their plaintext copies and refuses to rotate its keys. Fix or delete the secrets reported above; "+
			"the check runs again every 10 minutes", zap.Int("not_encrypted", report.Plaintext),
			zap.Int("undecryptable", report.Failed))

		return nil
	}

	if !m.membersEncrypted(ctx) {
		m.migration.awaiting.Store(true)

		logger.EllaLog.Info("Waiting for every cluster member to unlock its encryption keys and encrypt its own secrets")

		return nil
	}

	if err := m.store.CompleteEncryptionMigration(ctx); err != nil {
		if errors.Is(err, db.ErrEncryptionMigrating) {
			m.migration.awaiting.Store(true)
		}

		return err
	}

	logger.EllaLog.Info("Every stored secret is encrypted: each node now removes the plaintext copies from its files")

	return nil
}

func (m *Manager) encryptPlaintext(ctx context.Context) error {
	remaining, err := m.store.StaleValues(ctx)
	if err != nil {
		return err
	}

	m.remaining.Store(int64(remaining))

	for {
		selected, encrypted, err := m.store.EncryptPlaintext(ctx, reencryptBatch)
		if err != nil {
			return err
		}

		if selected == 0 {
			break
		}

		m.remaining.Store(max(0, m.remaining.Load()-int64(encrypted)))

		if encrypted == 0 {
			break
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(reencryptPause):
		}
	}

	return nil
}

func (m *Manager) Purge(ctx context.Context, wakeup <-chan struct{}) {
	var backoff time.Duration

	for {
		var retry <-chan time.Time

		_, err := m.store.PurgePlaintext(ctx)

		switch {
		case ctx.Err() != nil:
		case err != nil:
			backoff = min(max(2*backoff, purgeMinBackoff), purgeMaxBackoff)
			retry = time.After(backoff)

			logger.EllaLog.Warn("Failed to remove the plaintext copies of the secrets from this node's files",
				zap.Error(err), zap.Duration("retry_in", backoff))
		default:
			backoff = 0
		}

		select {
		case <-ctx.Done():
			return
		case <-wakeup:
		case <-retry:
		}
	}
}
