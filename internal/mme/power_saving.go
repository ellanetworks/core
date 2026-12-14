// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"errors"
	"time"

	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

var errUEUnreachable = errors.New("mme: the UE is in power saving mode")

const hyperframe = 10240 * time.Millisecond

type PowerSaving struct {
	ActiveTime  *time.Duration
	PeriodicTAU time.Duration
	ExtendedDRX *nas.ExtendedDRXParameters
}

type PowerSavingRequest struct {
	eps.PowerSavingRequest
	ExtendedPeriodicTimer bool
}

func DecidePowerSaving(req PowerSavingRequest, emergency bool) (PowerSaving, eps.PowerSavingGrant) {
	ps := PowerSaving{PeriodicTAU: T3412PeriodicTAU}

	var grant eps.PowerSavingGrant

	if emergency {
		return ps, grant
	}

	if t := req.T3324; t != nil {
		active := *t
		grant.T3324 = &active

		if d, ok := active.Duration(); ok {
			ps.ActiveTime = &d

			if ext := req.T3412Extended; ext != nil && req.ExtendedPeriodicTimer {
				if periodic, ok := ext.Duration(); ok && periodic > 0 {
					granted := *ext
					grant.T3412Extended = &granted
					ps.PeriodicTAU = periodic
				}
			}
		}
	}

	if e := req.ExtendedDRX; e != nil {
		edrx := *e
		edrx.Rest = append([]byte(nil), e.Rest...)
		grant.ExtendedDRX = &edrx
		ps.ExtendedDRX = &edrx
	}

	return ps, grant
}

func (ue *UeContext) SetPowerSaving(ps PowerSaving) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.powerSaving = ps
}

func (ue *UeContext) PowerSaving() PowerSaving {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.powerSaving.PeriodicTAU == 0 {
		return PowerSaving{PeriodicTAU: T3412PeriodicTAU}
	}

	return ue.powerSaving
}

func (ue *UeContext) Asleep() bool {
	return ue.asleep.Load()
}

func (ue *UeContext) hasEmergencyPDN() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	for _, p := range ue.Pdns {
		if p.Emergency {
			return true
		}
	}

	return false
}

func (m *MME) mobileReachableTimeFor(ue *UeContext) time.Duration {
	ps := ue.PowerSaving()
	if ps.PeriodicTAU == T3412PeriodicTAU {
		return m.mobileReachableTime
	}

	return ps.PeriodicTAU + mobileReachableMargin
}

func (m *MME) startActiveTimerLocked(ue *UeContext, gen uint64) {
	ps := ue.PowerSaving()
	if ps.ActiveTime == nil || ue.hasEmergencyPDN() {
		return
	}

	if *ps.ActiveTime == 0 {
		ue.asleep.Store(true)
		return
	}

	ue.activeTimer.ArmOnce(*ps.ActiveTime, func() {
		m.onActiveTimerExpiry(ue, gen)
	})
}

func (m *MME) onActiveTimerExpiry(ue *UeContext, gen uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ue.idleGen != gen || ue.Connected() {
		return
	}

	ue.asleep.Store(true)

	logger.MmeLog.Debug("active timer expired, UE entered power saving mode", logger.SUPI(ue.Supi().String()))
}

func (ue *UeContext) pagingExtendedDRX() *nas.ExtendedDRXParameters {
	if ue.hasEmergencyPDN() {
		return nil
	}

	return ue.PowerSaving().ExtendedDRX
}

func (m *MME) pagingCfgFor(ue *UeContext) guard.TimerValue {
	edrx := ue.pagingExtendedDRX()
	if edrx == nil || edrx.WBS1Cycle() < hyperframe {
		return m.pagingCfg
	}

	span := edrx.WBS1Cycle() + edrx.WBS1PagingTimeWindow()
	retries := int32((span + hyperframe - 1) / hyperframe)

	return guard.TimerValue{Enable: true, ExpireTime: hyperframe, MaxRetryTimes: retries}
}

func pagingEDRXInformation(edrx *nas.ExtendedDRXParameters) *s1ap.PagingeDRXInformation {
	if edrx == nil {
		return nil
	}

	cycle := s1ap.PagingeDRXCycle(min(edrx.Value&0x0F, uint8(s1ap.PagingeDRXCycleHf256)))
	window := s1ap.PagingTimeWindow(edrx.PagingTimeWindow & 0x0F)

	return &s1ap.PagingeDRXInformation{PagingeDRXCycle: cycle, PagingTimeWindow: &window}
}
