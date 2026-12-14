// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"go.uber.org/zap"
)

const emcSupportedInNR = 1

type Emergency interface {
	EmergencyConfig(ctx context.Context) (models.EmergencyConfig, bool, error)
}

func (amf *AMF) EmergencyConfig(ctx context.Context) (models.EmergencyConfig, bool) {
	if amf.Emergency == nil {
		return models.EmergencyConfig{}, false
	}

	c, ok, err := amf.Emergency.EmergencyConfig(ctx)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Warn("could not read the emergency configuration", zap.Error(err))

		return models.EmergencyConfig{}, false
	}

	return c, ok
}

func (ue *UeContext) EmergencySupported() bool {
	return ue.emergencySupported.Load()
}

func (amf *AMF) DecideEmergencySupport(ctx context.Context, ue *UeContext) {
	if amf.Emergency == nil || ue.NBIoT() {
		ue.emergencySupported.Store(false)
		return
	}

	_, ok, err := amf.Emergency.EmergencyConfig(ctx)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Warn("could not read the emergency configuration; keeping the last emergency support indication", zap.Error(err))
		return
	}

	ue.emergencySupported.Store(ok)
}
