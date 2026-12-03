// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"bytes"
	"context"
	"fmt"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
)

const RestoreForeignBackupAction = "restore_foreign_backup"

func (m *Manager) BackupKeyring(ctx context.Context, backup db.EncryptionKeys) (*encryption.Keyring, error) {
	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	var tried []string

	for _, source := range m.sources() {
		k, err := load(source)
		if err != nil {
			continue
		}

		tried = append(tried, k.Fingerprint())

		if !hasWrap(backup, k) {
			k.Zeroize()
			continue
		}

		keyring, err := encryption.Unlock(k, backup.Wraps, backup.Keyring, backup.KeyringID)
		k.Zeroize()

		if err != nil {
			return nil, fmt.Errorf("%w: %w", db.ErrUnrestorableBackup, err)
		}

		if keyring.ActiveTerm() != backup.ActiveTerm {
			keyring.Zeroize()

			return nil, fmt.Errorf("%w: its keyring's active term %d is not its state's %d", db.ErrUnrestorableBackup,
				keyring.ActiveTerm(), backup.ActiveTerm)
		}

		if live, err := m.keys.KeyringID(); err != nil || !bytes.Equal(live, backup.KeyringID) {
			logger.LogAuditEvent(ctx, RestoreForeignBackupAction, auditActor, "",
				"Restoring a backup of another cluster: its content is re-encrypted under this cluster's keys")
		}

		return keyring, nil
	}

	return nil, fmt.Errorf("%w: it is encrypted under the cluster key %v, and this node has %v: configure that "+
		"key as encryption.previous-key", db.ErrUnrestorableBackup, fingerprints(backup), tried)
}
