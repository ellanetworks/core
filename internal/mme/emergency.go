// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"go.uber.org/zap"
)

type Emergency interface {
	EmergencyConfig(ctx context.Context) (models.EmergencyConfig, bool, error)
}

func (m *MME) EmergencyConfig(ctx context.Context) (models.EmergencyConfig, bool) {
	if m.Emergency == nil {
		return models.EmergencyConfig{}, false
	}

	c, ok, err := m.Emergency.EmergencyConfig(ctx)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("could not read the emergency configuration", zap.Error(err))

		return models.EmergencyConfig{}, false
	}

	return c, ok
}

func (m *MME) DecideEmergencySupport(ctx context.Context, ue *UeContext) bool {
	if m.Emergency == nil || ue.NBIoT() {
		ue.emergencySupported.Store(false)
		return false
	}

	_, ok, err := m.Emergency.EmergencyConfig(ctx)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("could not read the emergency configuration; keeping the last emergency support indication", zap.Error(err))
		return ue.emergencySupported.Load()
	}

	ue.emergencySupported.Store(ok)

	return ok
}
