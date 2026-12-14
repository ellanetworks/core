// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"fmt"
	"strconv"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/s1ap"
)

const (
	nbIoTEMMTimerExtension = 240 * time.Second
	nbIoTESMTimerExtension = 180 * time.Second
)

func (ue *UeContext) NBIoT() bool {
	return ue.nbIoT.Load()
}

func (m *MME) NBIoTTAI(tai s1ap.TAI) bool {
	t, ok := modelsTAI(tai)

	return ok && m.nbIoTTAI(t)
}

func modelsTAI(tai s1ap.TAI) (models.Tai, bool) {
	plmn, err := decodePLMN(tai.PLMNIdentity)
	if err != nil {
		return models.Tai{}, false
	}

	return models.Tai{PlmnID: &plmn, Tac: fmt.Sprintf("%06x", uint16(tai.TAC))}, true
}

func (m *MME) nbIoTTAI(tai models.Tai) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	for _, radio := range m.reg.ByConn {
		for _, s := range radio.supportedTAIs {
			if s.NBIoT && s.Tai.Equal(tai) {
				return true
			}
		}
	}

	return false
}

func (m *MME) RegistrationAreaFor(ue *UeContext, served []models.Tai) []models.Tai {
	nbIoT := ue.NBIoT()
	area := make([]models.Tai, 0, len(served))

	for _, t := range served {
		if m.nbIoTTAI(t) == nbIoT {
			area = append(area, t)
		}
	}

	if len(area) > 0 {
		return area
	}

	if c := ue.Conn(); c != nil {
		if t, ok := modelsTAI(c.ServingTAI); ok {
			return []models.Tai{t}
		}
	}

	return nil
}

func (ue *UeContext) StoreRadioCapability(capability, forPaging []byte) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	radio, paging := &ue.RadioCapability, &ue.RadioCapabilityForPaging
	if ue.nbIoT.Load() {
		radio, paging = &ue.nbIoTRadioCapability, &ue.nbIoTRadioCapForPaging
	}

	if capability != nil {
		*radio = capability
	}

	if forPaging != nil {
		*paging = forPaging
	}
}

func (ue *UeContext) CurrentRadioCapability() []byte {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.nbIoT.Load() {
		return ue.nbIoTRadioCapability
	}

	return ue.RadioCapability
}

func (ue *UeContext) currentRadioCapabilityForPaging() []byte {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.nbIoT.Load() {
		return ue.nbIoTRadioCapForPaging
	}

	return ue.RadioCapabilityForPaging
}

func (ue *UeContext) DeleteRadioCapability() {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.RadioCapability = nil
	ue.nbIoTRadioCapability = nil
}

func nbIoTUEIdentityIndex(imsi string) s1ap.NBIoTUEIdentityIndexValue {
	n, _ := strconv.ParseUint(imsi, 10, 64)

	return s1ap.NBIoTUEIdentityIndexValue(n % 4096)
}

func nbIoTRATType(t s1ap.RATType) bool {
	switch t {
	case s1ap.RATTypeNBIoT, s1ap.RATTypeNBIoTLEO, s1ap.RATTypeNBIoTMEO, s1ap.RATTypeNBIoTGEO, s1ap.RATTypeNBIoTOtherSat:
		return true
	default:
		return false
	}
}
