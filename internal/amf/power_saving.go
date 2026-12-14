// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"errors"
	"time"

	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

var errUEUnreachable = errors.New("amf: the UE is in MICO mode")

const hyperframe = 10240 * time.Millisecond

type PowerSaving struct {
	MICO                 bool
	ActiveTime           *time.Duration
	PeriodicRegistration time.Duration
	ExtendedDRX          *nas.ExtendedDRXParameters
}

type PowerSavingGrant struct {
	MICOIndication *fgs.MICOIndication
	T3324          *nas.GPRSTimer3
	ExtendedDRX    *nas.ExtendedDRXParameters
}

func DecidePowerSaving(req *fgs.RegistrationRequest, emergency, eutra bool, periodic time.Duration) (PowerSaving, PowerSavingGrant) {
	ps := PowerSaving{PeriodicRegistration: periodic}

	var grant PowerSavingGrant

	if req == nil || emergency {
		return ps, grant
	}

	if req.MICOIndication != nil {
		ps.MICO = true
		grant.MICOIndication = &fgs.MICOIndication{}

		if t := req.T3324; t != nil {
			if d, ok := t.Duration(); ok {
				active := *t
				grant.T3324 = &active
				ps.ActiveTime = &d

				if r := req.RequestedT3512; r != nil {
					if requested, ok := r.Duration(); ok && requested > 0 {
						ps.PeriodicRegistration = requested
					}
				}
			}
		}
	}

	if e := req.RequestedExtendedDRX; e != nil && eutra {
		edrx := *e
		edrx.Rest = append([]byte(nil), e.Rest...)
		grant.ExtendedDRX = &edrx
		ps.ExtendedDRX = &edrx
	}

	return ps, grant
}

func (ue *UeContext) SetPowerSaving(ps PowerSaving, grant PowerSavingGrant) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.powerSaving = ps
	ue.powerSavingGrant = grant
}

func (ue *UeContext) PowerSaving() PowerSaving {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.powerSaving
}

func (ue *UeContext) powerSavingGrantSnapshot() PowerSavingGrant {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.powerSavingGrant
}

func (ue *UeContext) Asleep() bool {
	return ue.asleep.Load()
}

func (ue *UeContext) HasEmergencySession() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	for _, sc := range ue.SmContextList {
		if sc.Emergency {
			return true
		}
	}

	return false
}

func (ue *UeContext) MarkEmergencySmContext(pduSessionID uint8) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if sc, ok := ue.SmContextList[pduSessionID]; ok {
		sc.Emergency = true
	}
}

func (a *AMF) mobileReachableTimeFor(ue *UeContext) time.Duration {
	if p := ue.PowerSaving().PeriodicRegistration; p > 0 {
		return p + mobileReachableMargin
	}

	return a.T3512Value + mobileReachableMargin
}

func (a *AMF) periodicRegistrationTimer(ue *UeContext) time.Duration {
	if p := ue.PowerSaving().PeriodicRegistration; p > 0 {
		return p
	}

	return a.T3512Value
}

func (a *AMF) startActiveTimerLocked(ue *UeContext, gen uint64) {
	ps := ue.PowerSaving()
	if !ps.MICO || ue.HasEmergencySession() {
		return
	}

	if ps.ActiveTime == nil || *ps.ActiveTime == 0 {
		ue.asleep.Store(true)
		return
	}

	ue.activeTimer.ArmOnce(*ps.ActiveTime, func() {
		a.onActiveTimerExpiry(ue, gen)
	})
}

func (a *AMF) onActiveTimerExpiry(ue *UeContext, gen uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if ue.idleGen != gen || ue.active.Load() != nil {
		return
	}

	ue.asleep.Store(true)

	logger.AmfLog.Debug("active timer expired, UE entered MICO mode", logger.SUPI(ue.supi.String()))
}

func (ue *UeContext) pagingExtendedDRX() *nas.ExtendedDRXParameters {
	if ue.HasEmergencySession() {
		return nil
	}

	return ue.PowerSaving().ExtendedDRX
}

func (a *AMF) pagingCfgFor(ue *UeContext) guard.TimerValue {
	edrx := ue.pagingExtendedDRX()
	if edrx == nil || edrx.WBS1Cycle() < hyperframe {
		return a.T3513Cfg
	}

	span := edrx.WBS1Cycle() + edrx.WBS1PagingTimeWindow()
	retries := int32((span + hyperframe - 1) / hyperframe)

	return guard.TimerValue{Enable: true, ExpireTime: hyperframe, MaxRetryTimes: retries}
}

func eutraPagingEDRXInformation(edrx *nas.ExtendedDRXParameters) *ngap.EUTRAPagingeDRXInformation {
	if edrx == nil {
		return nil
	}

	cycle := ngap.EUTRAPagingeDRXCycle(min(edrx.Value&0x0F, uint8(ngap.EUTRAPagingeDRXCycleHf256)))
	window := ngap.EUTRAPagingTimeWindow(edrx.PagingTimeWindow & 0x0F)

	return &ngap.EUTRAPagingeDRXInformation{EUTRApagingeDRXCycle: cycle, EUTRApagingTimeWindow: &window}
}

func ApplyPowerSavingRequest(a *AMF, ue *UeContext, req *fgs.RegistrationRequest) {
	if req != nil && req.UEUsageSetting != nil {
		ue.SetUsageSetting(*req.UEUsageSetting)
	}

	ps, grant := DecidePowerSaving(req, ue.HasEmergencySession(), ue.OnEUTRA(), a.T3512Value)
	ue.SetPowerSaving(ps, grant)
}
