// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"time"

	"github.com/ellanetworks/core/diameter/tgpp"
	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

const (
	ceNASGuardTimeout = 24 * time.Second
	ceT3450Timeout    = 18 * time.Second
	ceESMGuardTimeout = 16 * time.Second
	ceT3489Timeout    = 12 * time.Second
	attachAcceptGuard = "Attach Accept"
	tauAcceptGuard    = "Tracking Area Update Accept"
	gutiReallocGuard  = "GUTI Reallocation Command"
)

type coverage struct {
	ceModeBSupported bool
	voiceCentric     bool
	ceLevel          *s1ap.CellIdentifierAndCELevelForCECapableUEs
	lteM             bool
}

func (ue *UeContext) SetUsageSetting(setting eps.UsageSetting) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.coverage.voiceCentric = setting == eps.UsageSettingVoiceCentric
	ue.refreshExtendedNASTimersLocked()
}

func (ue *UeContext) setCEModeBSupportedLocked(supported bool) {
	ue.coverage.ceModeBSupported = supported
	ue.refreshExtendedNASTimersLocked()
}

func (ue *UeContext) refreshExtendedNASTimersLocked() {
	ue.extendedNASTimers.Store(ue.coverage.ceModeBSupported)
}

func (ue *UeContext) CEModeBRestricted() *s1ap.CEModeBRestricted {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ceModeBRestrictedLocked()
}

func (ue *UeContext) ceModeBRestrictedLocked() *s1ap.CEModeBRestricted {
	if !ue.coverage.ceModeBSupported {
		return nil
	}

	v := s1ap.CEModeBRestrictedNotRestricted
	if ue.coverage.voiceCentric {
		v = s1ap.CEModeBRestrictedRestricted
	}

	return &v
}

func (ue *UeContext) StoreCELevel(level *s1ap.CellIdentifierAndCELevelForCECapableUEs) {
	if level == nil {
		return
	}

	stored := *level
	stored.CELevel = append(s1ap.CELevel(nil), level.CELevel...)

	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.coverage.ceLevel = &stored
}

func (ue *UeContext) pagingAssistance() *s1ap.AssistanceDataForPaging {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.coverage.ceLevel == nil {
		return nil
	}

	level := *ue.coverage.ceLevel

	return &s1ap.AssistanceDataForPaging{
		AssistanceDataForCECapableUEs: &s1ap.AssistanceDataForCECapableUEs{CellIdentifierAndCELevelForCECapableUEs: level},
	}
}

func (ue *UeContext) SetLTEM(lteM bool) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.coverage.lteM = lteM
}

func (ue *UeContext) LTEM() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.coverage.lteM
}

func (m *MME) nasGuardCfgFor(ue *UeContext, name string) guard.TimerValue {
	if ue.NBIoT() {
		cfg := m.nasGuardCfg
		cfg.ExpireTime += nbIoTEMMTimerExtension

		return cfg
	}

	if !ue.extendedNASTimers.Load() {
		return m.nasGuardCfg
	}

	cfg := m.nasGuardCfg
	cfg.ExpireTime = ceNASGuardTimeout

	switch name {
	case attachAcceptGuard, tauAcceptGuard, gutiReallocGuard:
		cfg.ExpireTime = ceT3450Timeout
	}

	return cfg
}

func (m *MME) esmGuardCfgFor(ue *UeContext) guard.TimerValue {
	if ue.NBIoT() {
		cfg := m.esmGuardCfg
		cfg.ExpireTime += nbIoTESMTimerExtension

		return cfg
	}

	if !ue.extendedNASTimers.Load() {
		return m.esmGuardCfg
	}

	cfg := m.esmGuardCfg
	cfg.ExpireTime = ceESMGuardTimeout

	return cfg
}

func (m *MME) t3489CfgFor(ue *UeContext) guard.TimerValue {
	if ue.NBIoT() {
		cfg := m.t3489Cfg
		cfg.ExpireTime += nbIoTESMTimerExtension

		return cfg
	}

	if !ue.extendedNASTimers.Load() {
		return m.t3489Cfg
	}

	cfg := m.t3489Cfg
	cfg.ExpireTime = ceT3489Timeout

	return cfg
}

func (ue *UeContext) RATType() tgpp.RATType {
	if ue.NBIoT() {
		return tgpp.RATEUTRANNBIoT
	}

	if ue.LTEM() {
		return tgpp.RATLTEM
	}

	return tgpp.RATEUTRAN
}
