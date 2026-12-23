// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

const (
	RotateEncryptionKeysAction = "rotate_encryption_keys"
	RemoveDataKeysAction       = "remove_data_keys"
	AddClusterKeyAction        = "add_cluster_key"
	RetireClusterKeyAction     = "retire_cluster_key"
)

var (
	ErrNotInitialized     = errors.New("encryption at rest is not initialized yet")
	ErrNotLeader          = errors.New("this node is not the leader")
	ErrRotationInProgress = errors.New("a rotation of the encryption keys is in progress")
)

type KeyStore interface {
	UpgradeStore
	PrepareKeyChange(ctx context.Context, st db.EncryptionKeys, retire bool, sealed encryption.Sealed,
		next *encryption.Keyring, upgrade encryption.Upgrade) (db.KeyChange, error)
	ChangeKeys(ctx context.Context, c db.KeyChange) error
	AddRootWrap(ctx context.Context, st db.EncryptionKeys, w encryption.RootWrap) error
	ForgetUpgrades(ctx context.Context, before time.Time) error
	ReencryptStale(ctx context.Context, after db.ReencryptCursor, limit int) (db.ReencryptCursor, int, int, error)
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

type keyChange struct {
	add     *encryption.RootWrap
	retire  *db.KeyChange
	pending bool
	st      db.EncryptionKeys
	target  string
}

func (m *Manager) changeKey(ctx context.Context, lead bool) (bool, error) {
	if !m.keys.Unlocked() {
		return false, nil
	}

	m.changeMu.Lock()
	defer m.changeMu.Unlock()

	c, err := m.planKeyChange(ctx, lead)
	if err != nil || c == nil {
		return false, err
	}

	switch {
	case c.add != nil:
		if id := m.store.RaftID(); id != "" {
			err := m.store.SetClusterMemberEncryptionKey(ctx, id, c.target)
			if err != nil && !errors.Is(err, db.ErrNotFound) {
				return false, fmt.Errorf("record the cluster key %s of this member: %w", c.target, err)
			}
		}

		if err := m.store.AddRootWrap(ctx, c.st, *c.add); err != nil {
			return false, fmt.Errorf("add the cluster key %s: %w", c.target, err)
		}

		m.audit(ctx, AddClusterKeyAction, "Cluster key "+c.target+" added")

		_ = m.Unlock(ctx)

		return true, nil
	case c.retire != nil:
		if err := m.store.ChangeKeys(ctx, *c.retire); err != nil {
			return false, fmt.Errorf("retire the previous cluster key: %w", err)
		}

		m.audit(ctx, RetireClusterKeyAction, "Every member uses the cluster key "+c.target+
			": the previous key is no longer used, and new data keys replace the old ones")

		_ = m.Unlock(ctx)
		m.reencryptLocal(ctx)
	}

	return c.pending, nil
}

func (m *Manager) planKeyChange(ctx context.Context, lead bool) (*keyChange, error) {
	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	if !m.keys.Unlocked() {
		return nil, nil
	}

	st, err := m.store.EncryptionKeys(ctx)
	if err != nil || !st.Initialized() {
		return nil, err
	}

	if m.isConfigured() && len(st.Wraps) == 1 {
		return nil, nil
	}

	target, err := load(m.cfg.Key)
	if err != nil {
		logger.EllaLog.Warn("Cannot load encryption.key to change the cluster key", zap.Error(err))
		return nil, nil
	}

	defer target.Zeroize()

	c := &keyChange{st: st, target: target.Fingerprint()}

	if !hasWrap(st, target) {
		if len(st.Wraps) != 1 {
			logger.EllaLog.Warn("A change to another cluster key is in progress: finish it before changing to "+c.target,
				zap.Strings("keys", fingerprints(st)))

			return nil, nil
		}

		from, _, err := m.matchingKey(st)
		if err != nil {
			return nil, err
		}

		defer from.Zeroize()

		w, err := encryption.Rewrap(target, st.Wraps, st.Keyring, st.KeyringID, from)
		if err != nil {
			return nil, err
		}

		c.add = &w

		return c, nil
	}

	if len(st.Wraps) == 1 {
		return nil, nil
	}

	c.pending = true

	if !lead || !m.store.IsLeader() {
		return c, nil
	}

	waiting, err := m.waitingMembers(ctx, c.target)
	if err != nil {
		return nil, err
	}

	if len(waiting) > 0 {
		logger.EllaLog.Info("The cluster key change waits for members to use "+c.target, zap.Strings("members", waiting))
		return c, nil
	}

	if digestOf(st) != m.installed {
		return c, nil
	}

	change, err := m.prepareChange(ctx, st, target, true)
	if err != nil {
		return nil, err
	}

	c.retire = &change

	return c, nil
}

func (m *Manager) waitingMembers(ctx context.Context, target string) ([]string, error) {
	members, err := m.store.ClusterMemberEncryptionKeys(ctx)
	if err != nil {
		return nil, err
	}

	if members == nil {
		members = map[string]string{}
	}

	members[m.store.RaftID()] = m.UnlockedWith()

	var waiting []string

	for id, key := range members {
		if key != target {
			waiting = append(waiting, id)
		}
	}

	slices.Sort(waiting)

	return waiting, nil
}

func (m *Manager) advanceKeyChange(ctx context.Context) error {
	pending, err := m.changeKey(ctx, false)
	if pending {
		m.Tidy()
	}

	if err != nil && ctx.Err() == nil {
		logger.EllaLog.Warn("Failed to change the cluster key", zap.Error(err))
	}

	return err
}

func (m *Manager) retireKey(ctx context.Context) {
	if _, err := m.changeKey(ctx, true); err != nil && ctx.Err() == nil {
		logger.EllaLog.Warn("Failed to change the cluster key", zap.Error(err))
	}
}
