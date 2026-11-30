// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

const (
	reencryptBatch = 200
	reencryptPause = 50 * time.Millisecond
	tidyInterval   = 10 * time.Minute
	upgradeGrace   = 2 * time.Minute
	forgetInterval = time.Minute
)

func (m *Manager) Tidy() {
	select {
	case m.tidying <- struct{}{}:
	default:
	}
}

func (m *Manager) Maintain(ctx context.Context) {
	defer m.remaining.Store(0)

	ticker := time.NewTicker(tidyInterval)
	defer ticker.Stop()

	forget := time.NewTicker(forgetInterval)
	defer forget.Stop()

	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-forget.C:
				m.forgetUpgrades(ctx)
				continue
			case <-ticker.C:
			case <-m.tidying:
			}
		}

		if !m.store.IsLeader() || !m.keys.Unlocked() {
			continue
		}

		m.retireKey(ctx)

		if err := m.migrate(ctx); err != nil && ctx.Err() == nil {
			logger.EllaLog.Warn("Failed to encrypt the secrets stored before the upgrade", zap.Error(err))
		}

		if err := m.tidyKeys(ctx); err != nil && ctx.Err() == nil {
			logger.EllaLog.Warn("Failed to move stored secrets to the active data key", zap.Error(err))
		}
	}
}

func (m *Manager) forgetUpgrades(ctx context.Context) {
	if !m.store.IsLeader() {
		return
	}

	if err := m.store.ForgetUpgrades(ctx, time.Now().Add(-upgradeGrace)); err != nil && ctx.Err() == nil {
		logger.EllaLog.Warn("Failed to forget the data key upgrade entries", zap.Error(err))
	}
}

func (m *Manager) tidyKeys(ctx context.Context) error {
	remaining, err := m.store.StaleValues(ctx)
	if err != nil {
		return err
	}

	m.remaining.Store(int64(remaining))

	var (
		cursor db.ReencryptCursor
		bad    int
	)

	for {
		next, n, undecryptable, err := m.store.ReencryptStale(ctx, cursor, reencryptBatch)
		if err != nil {
			return err
		}

		bad += undecryptable

		if undecryptable > 0 {
			logger.EllaLog.Error("Stored secrets cannot be decrypted, and stay under an older data key",
				zap.Int("values", undecryptable))
		}

		if n == 0 {
			break
		}

		m.remaining.Store(max(0, m.remaining.Load()-int64(n-undecryptable)))

		cursor = next

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(reencryptPause):
		}
	}

	if remaining, err = m.store.StaleValues(ctx); err != nil {
		return err
	}

	m.remaining.Store(int64(max(0, remaining-bad)))

	return m.pruneTerms(ctx)
}

func (m *Manager) pruneTerms(ctx context.Context) error {
	m.changeMu.Lock()
	defer m.changeMu.Unlock()

	st, sealed, unused, err := m.sealPruned(ctx)
	if err != nil || len(unused) == 0 {
		return err
	}

	if err := m.store.PruneTerms(ctx, st, sealed, unused); err != nil {
		return err
	}

	_ = m.Unlock(ctx)

	m.audit(ctx, RemoveDataKeysAction, fmt.Sprintf("Data keys of terms %v removed: no stored secret uses them", unused))

	return nil
}

func (m *Manager) sealPruned(ctx context.Context) (db.EncryptionKeys, encryption.Sealed, []uint32, error) {
	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	st, err := m.store.EncryptionKeys(ctx)
	if err != nil || len(st.Wraps) != 1 || digestOf(st) != m.installed {
		return st, encryption.Sealed{}, nil, err
	}

	unused, err := m.store.UnusedTerms(ctx, st)
	if err != nil || len(unused) == 0 {
		return st, encryption.Sealed{}, nil, err
	}

	ck, _, err := m.matchingKey(st)
	if err != nil {
		return st, encryption.Sealed{}, nil, err
	}

	sealed, err := m.keys.Prune(ck, unused)
	ck.Zeroize()

	if err != nil {
		return st, encryption.Sealed{}, nil, err
	}

	return st, sealed, unused, nil
}
