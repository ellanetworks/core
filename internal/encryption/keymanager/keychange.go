// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

const (
	RotateEncryptionKeysAction = "rotate_encryption_keys"
	RemoveDataKeysAction       = "remove_data_keys"
)

var (
	ErrNotInitialized     = errors.New("encryption at rest is not initialized yet")
	ErrNotLeader          = errors.New("this node is not the leader")
	ErrRotationInProgress = errors.New("a rotation of the encryption keys is in progress")
)

type KeyStore interface {
	PrepareKeyChange(ctx context.Context, st db.EncryptionKeys, retire bool, sealed encryption.Sealed,
		next *encryption.Keyring, upgrade encryption.Upgrade) (db.KeyChange, error)
	ChangeKeys(ctx context.Context, c db.KeyChange) error
	ForgetUpgrades(ctx context.Context, before time.Time) error
	ReencryptStale(ctx context.Context, after db.ReencryptCursor, limit int) (db.ReencryptCursor, int, int, error)
	StaleValues(ctx context.Context) (int, error)
	UnusedTerms(ctx context.Context, st db.EncryptionKeys) ([]uint32, error)
	PruneTerms(ctx context.Context, st db.EncryptionKeys, sealed encryption.Sealed, remove []uint32) error
	ReencryptLocalSecrets(ctx context.Context) (int, int, error)
	LocalSecretsTerm(ctx context.Context) (uint32, bool, error)
	ClusterMemberLocalTerms(ctx context.Context) (map[string]uint32, error)
	SetClusterMemberLocalTerm(ctx context.Context, nodeID string, term uint32) error
}

func (m *Manager) RotateKeys(ctx context.Context) (Status, error) {
	if m.store == nil {
		return Status{}, errNotAttached
	}

	if !m.store.IsLeader() {
		return Status{}, ErrNotLeader
	}

	if !m.changeMu.TryLock() {
		return Status{}, ErrRotationInProgress
	}

	defer m.changeMu.Unlock()

	change, err := m.prepareRotation(ctx)
	if err != nil {
		return Status{}, err
	}

	if err := m.store.ChangeKeys(ctx, change); err != nil {
		return Status{}, err
	}

	_ = m.Unlock(ctx)
	m.reencryptLocal(ctx)

	m.Tidy()

	s := m.Status()
	s.ActiveTerm = change.Term

	return s, nil
}

func (m *Manager) prepareRotation(ctx context.Context) (db.KeyChange, error) {
	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	if err := m.unlockLocked(ctx); err != nil && !m.keys.Unlocked() {
		return db.KeyChange{}, fmt.Errorf("%w: %w", encryption.ErrLocked, err)
	}

	st, err := m.store.EncryptionKeys(ctx)
	if err != nil {
		return db.KeyChange{}, err
	}

	switch {
	case !st.Initialized():
		return db.KeyChange{}, ErrNotInitialized
	case !m.keys.Unlocked():
		return db.KeyChange{}, encryption.ErrLocked
	case len(st.Wraps) != 1:
		return db.KeyChange{}, db.ErrKeyChange
	case digestOf(st) != m.installed:
		return db.KeyChange{}, db.ErrKeysChanged
	}

	ck, _, err := m.matchingKey(st)
	if err != nil {
		return db.KeyChange{}, err
	}

	defer ck.Zeroize()

	return m.prepareChange(ctx, st, ck, false)
}

func (m *Manager) prepareChange(ctx context.Context, st db.EncryptionKeys, ck encryption.ClusterKey, retire bool) (db.KeyChange, error) {
	sealed, next, upgrade, err := m.keys.Rotate(ck)
	if err != nil {
		return db.KeyChange{}, err
	}

	defer next.Zeroize()

	return m.store.PrepareKeyChange(ctx, st, retire, sealed, next, upgrade)
}

func (m *Manager) reencryptLocal(ctx context.Context) {
	if !m.keys.Unlocked() {
		return
	}

	moved, undecryptable, err := m.store.ReencryptLocalSecrets(ctx)

	switch {
	case errors.Is(err, db.ErrRestoreInProgress):
		return
	case err != nil:
		if ctx.Err() == nil {
			logger.EllaLog.Warn("Failed to move this node's secrets to the active data key", zap.Error(err))
		}

		return
	case undecryptable > 0:
		logger.EllaLog.Error("Secrets of this node cannot be decrypted, and stay under an older data key", zap.Int("values", undecryptable))
	case moved > 0:
		logger.EllaLog.Info("Secrets of this node moved to the active data key", zap.Int("values", moved))
	}

	if err := m.recordLocalTerm(ctx); err != nil && ctx.Err() == nil {
		logger.EllaLog.Warn("Failed to record the data key term this node's secrets use", zap.Error(err))
	}
}

func (m *Manager) recordLocalTerm(ctx context.Context) error {
	id := m.store.RaftID()
	if id == "" {
		return nil
	}

	term, ok, err := m.store.LocalSecretsTerm(ctx)
	if err != nil || !ok {
		return err
	}

	terms, err := m.store.ClusterMemberLocalTerms(ctx)
	if err != nil {
		return err
	}

	if have, member := terms[id]; !member || have == term {
		return nil
	}

	err = m.store.SetClusterMemberLocalTerm(ctx, id, term)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}

	return err
}

func (m *Manager) audit(ctx context.Context, action, details string) {
	logger.LogAuditEvent(ctx, action, auditActor, "", details)
}
