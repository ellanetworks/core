// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"strings"
	"time"

	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/internal/roaming/wire"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

const (
	ceNASGuardTimeout = 24 * time.Second
	ceT3550Timeout    = 18 * time.Second
)

type coverage struct {
	ceModeBSupported bool
	voiceCentric     bool
	ceLevel          *ngap.PagingAssisDataforCEcapabUE
	lteM             bool
	redCap           bool
}

func (ue *UeContext) SetUsageSetting(setting fgs.UsageSetting) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.coverage.voiceCentric = setting == fgs.UsageSettingVoiceCentric
	ue.refreshExtendedNASTimersLocked()
}

func (ue *UeContext) setRadioAccessLocked(ceModeBSupported, lteM, redCap bool) {
	ue.coverage.ceModeBSupported = ceModeBSupported
	ue.coverage.lteM = lteM
	ue.coverage.redCap = redCap
	ue.refreshExtendedNASTimersLocked()
}

func (ue *UeContext) MarkRedCap() {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.coverage.redCap = true
}

func (ue *UeContext) refreshExtendedNASTimersLocked() {
	r := ue.ceModeBRestrictedLocked()
	ue.extendedNASTimers.Store(r != nil && *r == ngap.CEmodeBrestrictedNotRestricted)
}

func (ue *UeContext) CEModeBRestricted() *ngap.CEmodeBrestricted {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ceModeBRestrictedLocked()
}

func (ue *UeContext) ceModeBRestrictedLocked() *ngap.CEmodeBrestricted {
	if !ue.coverage.ceModeBSupported {
		return nil
	}

	v := ngap.CEmodeBrestrictedNotRestricted
	if ue.coverage.voiceCentric {
		v = ngap.CEmodeBrestrictedRestricted
	}

	return &v
}

func (ue *UeContext) StoreCELevel(level *ngap.PagingAssisDataforCEcapabUE) {
	if level == nil {
		return
	}

	stored := *level
	stored.CoverageEnhancementLevel = append(ngap.CoverageEnhancementLevel(nil), level.CoverageEnhancementLevel...)

	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.coverage.ceLevel = &stored
}

func (ue *UeContext) pagingAssistance() *ngap.AssistanceDataForPaging {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.coverage.ceLevel == nil {
		return nil
	}

	level := *ue.coverage.ceLevel

	return &ngap.AssistanceDataForPaging{PagingAssisDataforCEcapabUE: &level}
}

func (ue *UeContext) OnEUTRA() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.Location.EutraLocation != nil
}

func (ue *UeContext) RATType() wire.RatType {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	switch {
	case ue.nbIoT.Load():
		return wire.RatNBIoT
	case ue.coverage.lteM:
		return wire.RatLTEM
	case ue.Location.EutraLocation != nil:
		return wire.RatEUTRA
	case ue.coverage.redCap:
		return wire.RatNRRedCap
	default:
		return wire.RatNR
	}
}

func (ueConn *UeConn) nasGuardCfgFor(cfg guard.TimerValue, name string) guard.TimerValue {
	ue := ueConn.ue.Load()
	if ue != nil && ue.NBIoT() {
		cfg.ExpireTime += nbIoTGMMTimerExtension
		return cfg
	}

	if ue == nil || !ue.extendedNASTimers.Load() {
		return cfg
	}

	cfg.ExpireTime = ceNASGuardTimeout
	if strings.HasPrefix(name, "T3550") {
		cfg.ExpireTime = ceT3550Timeout
	}

	return cfg
}
