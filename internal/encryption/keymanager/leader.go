// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"errors"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

func (m *Manager) Lead(ctx context.Context) {
	m.leadable(ctx)

	var reported error

	for {
		var retry <-chan time.Time

		if m.Status().Locked && m.store.IsLeader() {
			err := m.store.LeadershipTransfer()
			if err != nil {
				retry = time.After(transferRetry)

				if reported == nil || reported.Error() != err.Error() {
					m.reportTransfer(err)
				}
			}

			reported = err
		}

		select {
		case <-ctx.Done():
			return
		case <-m.changed:
		case <-retry:
		}
	}
}

func (m *Manager) leadable(ctx context.Context) {
	st, err := m.store.EncryptionKeys(ctx)
	if err != nil || !st.Initialized() || m.keys.Unlocked() {
		return
	}

	_ = m.Unlock(ctx)
}

func (m *Manager) reportTransfer(err error) {
	if errors.Is(err, db.ErrNoTransferTarget) {
		logger.EllaLog.Warn("This node leads with its encryption keys locked: no other voter can take the leadership")
		return
	}

	logger.EllaLog.Warn("Failed to hand over the leadership of a node with locked encryption keys", zap.Error(err))
}
