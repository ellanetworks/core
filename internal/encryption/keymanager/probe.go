// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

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
		case err != nil && available:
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

	k, err := load(m.cfg.Key)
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
