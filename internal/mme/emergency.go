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

func (m *MME) EmergencySupported(ctx context.Context) bool {
	_, ok := m.EmergencyConfig(ctx)

	return ok
}
