// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

var probeLoad = load

func (m *Manager) Probe(ctx context.Context) {
	interval := probeInterval
	available := true

	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}

		if !m.Status().Initialized {
			continue
		}

		err := m.probeKey()

		m.available.Store(err == nil)

		switch {
		case err != nil && available && !errors.Is(err, encryption.ErrPINRejected):
			logger.EllaLog.Warn("The encryption key is unavailable: this node keeps its loaded keys", zap.Error(err))
		case err == nil && !available:
			logger.EllaLog.Info("The encryption key is available again")
			m.Poke()
		}

		available = err == nil
		interval = probeInterval

		if !available {
			interval = probeRetryInterval
		}
	}
}

func (m *Manager) probeKey() error {
	if err := m.rejectedErr(); err != nil {
		return err
	}

	k, err := probeLoad(m.cfg.Key)
	if errors.Is(err, encryption.ErrPINRejected) {
		return m.rejectPIN(err)
	}

	if err != nil {
		return err
	}

	fingerprint := k.Fingerprint()
	k.Zeroize()

	if unlocked := m.UnlockedWith(); m.isConfigured() && unlocked != "" && unlocked != fingerprint {
		return fmt.Errorf("the key at %s is %s, but this node runs on %s: it locks at its next restart unless "+
			"%s is the previous key", describe(m.cfg.Key), fingerprint, unlocked, unlocked)
	}

	return nil
}

func (m *Manager) rejectPIN(err error) error {
	m.mu.Lock()

	first := m.rejected == nil
	if first {
		m.rejected = fmt.Errorf("%w: fix the PIN and restart Ella Core", err)
		m.status.Detail = m.rejected.Error()
	}

	rejected := m.rejected

	m.mu.Unlock()

	m.available.Store(false)

	if first {
		logger.EllaLog.Error("The token rejected the PIN of the encryption key: Ella Core no longer logs in to it "+
			"until it restarts, so that it does not lock the token's user PIN", zap.Error(err))
	}

	return rejected
}
