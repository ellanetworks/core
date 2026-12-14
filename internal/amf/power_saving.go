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
	NBN1DRX              *fgs.NBN1DRXParameter
}

type PowerSavingGrant struct {
	MICOIndication *fgs.MICOIndication
	T3324          *nas.GPRSTimer3
	ExtendedDRX    *nas.ExtendedDRXParameters
	NBN1DRX        *fgs.NBN1DRXParameter
}

func DecidePowerSaving(req *fgs.RegistrationRequest, storedNBN1DRX *fgs.NBN1DRXParameter, emergency, eutra, nbIoT bool, periodic time.Duration) (PowerSaving, PowerSavingGrant) {
	ps := PowerSaving{PeriodicRegistration: periodic, NBN1DRX: storedNBN1DRX}

	var grant PowerSavingGrant

	if req == nil {
		return ps, grant
	}

	if d := req.RequestedNBN1DRX; d != nil {
		drx := *d
		if drx.CycleT() == 0 {
			drx = 0
		}

		grant.NBN1DRX = &drx
		ps.NBN1DRX = &drx
	}

	if emergency {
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

		ok := true
		if nbIoT {
			edrx, ok = e.NBS1()
		}

		if ok {
			grant.ExtendedDRX = &edrx
			ps.ExtendedDRX = &edrx
		}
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
	base := a.T3513Cfg
	if ue.NBIoT() {
		base.ExpireTime = max(base.ExpireTime, hyperframe)
	}

	edrx := ue.pagingExtendedDRX()
	if edrx == nil {
		return base
	}

	cycle, window := edrx.WBS1Cycle(), edrx.WBS1PagingTimeWindow()
	if ue.NBIoT() {
		cycle, window = edrx.NBS1Cycle(), edrx.NBS1PagingTimeWindow()
	}

	if cycle < hyperframe {
		return base
	}

	span := cycle + window
	retries := int32((span + hyperframe - 1) / hyperframe)

	return guard.TimerValue{Enable: true, ExpireTime: hyperframe, MaxRetryTimes: retries}
}

func eutraPagingEDRXInformation(edrx *nas.ExtendedDRXParameters, nbIoT bool) *ngap.EUTRAPagingeDRXInformation {
	if edrx == nil || nbIoT {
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

	ps, grant := DecidePowerSaving(req, ue.PowerSaving().NBN1DRX, ue.HasEmergencySession(), ue.OnEUTRA(), ue.NBIoT(), a.T3512Value)
	ue.SetPowerSaving(ps, grant)
}

var nbIoTPagingeDRXCycles = map[uint16]ngap.NBIoTPagingeDRXCycle{
	2:    ngap.NBIoTPagingeDRXCycleHf2,
	4:    ngap.NBIoTPagingeDRXCycleHf4,
	8:    ngap.NBIoTPagingeDRXCycleHf8,
	16:   ngap.NBIoTPagingeDRXCycleHf16,
	32:   ngap.NBIoTPagingeDRXCycleHf32,
	64:   ngap.NBIoTPagingeDRXCycleHf64,
	128:  ngap.NBIoTPagingeDRXCycleHf128,
	256:  ngap.NBIoTPagingeDRXCycleHf256,
	512:  ngap.NBIoTPagingeDRXCycleHf512,
	1024: ngap.NBIoTPagingeDRXCycleHf1024,
}

func nbIoTPagingEDRXInfo(edrx *nas.ExtendedDRXParameters, nbIoT bool) *ngap.NBIoTPagingeDRXInfo {
	if edrx == nil || !nbIoT {
		return nil
	}

	cycle, ok := nbIoTPagingeDRXCycles[edrx.NBS1Hyperframes()]
	if !ok {
		return nil
	}

	window := ngap.NBIoTPagingTimeWindow(edrx.PagingTimeWindow & 0x0F)

	return &ngap.NBIoTPagingeDRXInfo{NBIoTPagingeDRXCycle: cycle, NBIoTPagingTimeWindow: &window}
}

func nbIoTPagingDRX(drx *fgs.NBN1DRXParameter, nbIoT bool) *ngap.NBIoTPagingDRX {
	if drx == nil || !nbIoT {
		return nil
	}

	switch drx.CycleT() {
	case 32:
		return ngap.Ptr(ngap.NBIoTPagingDRXRf32)
	case 64:
		return ngap.Ptr(ngap.NBIoTPagingDRXRf64)
	case 128:
		return ngap.Ptr(ngap.NBIoTPagingDRXRf128)
	case 256:
		return ngap.Ptr(ngap.NBIoTPagingDRXRf256)
	case 512:
		return ngap.Ptr(ngap.NBIoTPagingDRXRf512)
	case 1024:
		return ngap.Ptr(ngap.NBIoTPagingDRXRf1024)
	default:
		return nil
	}
}
