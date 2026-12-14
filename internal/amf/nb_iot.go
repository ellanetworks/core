// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/ngap"
)

const nbIoTGMMTimerExtension = 240 * time.Second

func (ue *UeContext) NBIoT() bool {
	return ue.nbIoT.Load()
}

func (a *AMF) NBIoTTAI(tai models.Tai) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, radio := range a.reg.ByConn {
		for _, s := range radio.supportedTAIs {
			if s.NBIoT && s.Tai.Equal(tai) {
				return true
			}
		}
	}

	return false
}

func (a *AMF) RegistrationAreaFor(ue *UeContext, served []models.Tai) []models.Tai {
	nbIoT := ue.NBIoT()
	area := make([]models.Tai, 0, len(served))

	for _, t := range served {
		if a.NBIoTTAI(t) == nbIoT {
			area = append(area, t)
		}
	}

	if len(area) == 0 {
		return served
	}

	return area
}

func (ue *UeContext) pagingRadioCapability() *models.UERadioCapabilityForPaging {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	c := ue.RadioCapabilityForPaging
	if c == nil {
		return nil
	}

	if ue.nbIoT.Load() {
		return &models.UERadioCapabilityForPaging{NBIoT: c.NBIoT}
	}

	return &models.UERadioCapabilityForPaging{NR: c.NR, EUTRA: c.EUTRA}
}

func (a *AMF) NBIoTNGAPTAI(t ngap.TAI) bool {
	tai, err := taiToModels(t)

	return err == nil && a.NBIoTTAI(*tai)
}
