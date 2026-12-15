// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"errors"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/roaming/wire"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

func TestDecidePowerSaving(t *testing.T) {
	t3324 := &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Minute, Value: 2}
	t3512 := &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit10Hours, Value: 2}
	edrx := &nas.ExtendedDRXParameters{PagingTimeWindow: 2, Value: 5}
	def := time.Hour

	cases := []struct {
		name         string
		req          *fgs.RegistrationRequest
		emergency    bool
		eutra        bool
		wantMICO     bool
		wantActive   *time.Duration
		wantPeriodic time.Duration
		wantEDRX     bool
	}{
		{name: "nothing requested", req: &fgs.RegistrationRequest{}, wantPeriodic: def},
		{name: "MICO without active time", req: &fgs.RegistrationRequest{MICOIndication: &fgs.MICOIndication{RAAI: true}}, wantMICO: true, wantPeriodic: def},
		{
			name:         "MICO with active time and T3512",
			req:          &fgs.RegistrationRequest{MICOIndication: &fgs.MICOIndication{}, T3324: t3324, RequestedT3512: t3512},
			wantMICO:     true,
			wantActive:   new(2 * time.Minute),
			wantPeriodic: 20 * time.Hour,
		},
		{name: "T3512 without MICO", req: &fgs.RegistrationRequest{T3324: t3324, RequestedT3512: t3512}, wantPeriodic: def},
		{name: "eDRX on E-UTRA", req: &fgs.RegistrationRequest{RequestedExtendedDRX: edrx}, eutra: true, wantPeriodic: def, wantEDRX: true},
		{name: "eDRX on NR", req: &fgs.RegistrationRequest{RequestedExtendedDRX: edrx}, wantPeriodic: def},
		{
			name:         "emergency",
			req:          &fgs.RegistrationRequest{MICOIndication: &fgs.MICOIndication{}, T3324: t3324, RequestedExtendedDRX: edrx},
			emergency:    true,
			eutra:        true,
			wantPeriodic: def,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps, grant := DecidePowerSaving(c.req, nil, c.emergency, c.eutra, false, def)

			if ps.MICO != c.wantMICO || (grant.MICOIndication != nil) != c.wantMICO {
				t.Errorf("MICO %v granted %v, want %v", ps.MICO, grant.MICOIndication, c.wantMICO)
			}

			if grant.MICOIndication != nil && (grant.MICOIndication.RAAI || grant.MICOIndication.SPRTI) {
				t.Errorf("MICO indication %+v, want no all-PLMN area and no strict periodic timer", grant.MICOIndication)
			}

			if (ps.ActiveTime == nil) != (c.wantActive == nil) || (ps.ActiveTime != nil && *ps.ActiveTime != *c.wantActive) {
				t.Errorf("active time %v, want %v", ps.ActiveTime, c.wantActive)
			}

			if (grant.T3324 != nil) != (c.wantActive != nil) {
				t.Errorf("T3324 granted %v, want %v", grant.T3324, c.wantActive != nil)
			}

			if ps.PeriodicRegistration != c.wantPeriodic {
				t.Errorf("periodic registration %v, want %v", ps.PeriodicRegistration, c.wantPeriodic)
			}

			if (grant.ExtendedDRX != nil) != c.wantEDRX {
				t.Errorf("eDRX granted %v, want %v", grant.ExtendedDRX, c.wantEDRX)
			}
		})
	}
}

func registeredIdleUE(t *testing.T) (*AMF, *UeContext) {
	t.Helper()

	a := New(nil, nil, nil)
	ue := pagingTestUE(t)
	ue.TransitionTo(t.Context(), RegistrationInitiated)
	ue.TransitionTo(t.Context(), Registered)

	return a, ue
}

func waitAsleep(t *testing.T, ue *UeContext) {
	t.Helper()

	deadline := time.Now().Add(time.Second)
	for !ue.Asleep() {
		if time.Now().After(deadline) {
			t.Fatal("the UE never entered MICO mode")
		}

		time.Sleep(time.Millisecond)
	}
}

func TestMICOWithoutActiveTimeSleepsAtIdle(t *testing.T) {
	a, ue := registeredIdleUE(t)
	ue.SetPowerSaving(PowerSaving{MICO: true, PeriodicRegistration: time.Hour}, PowerSavingGrant{})

	a.StartMobileReachable(ue, nil)

	if !ue.Asleep() {
		t.Fatal("a MICO UE without active time is still reachable")
	}

	if err := guardIdlePaging(ue); !errors.Is(err, errUEUnreachable) {
		t.Fatalf("paging guard returned %v, want the UE unreachable", err)
	}

	a.stopIdleTimers(ue)

	if ue.Asleep() {
		t.Fatal("the UE still counts as asleep after it reconnected")
	}
}

func TestActiveTimerExpiry(t *testing.T) {
	a, ue := registeredIdleUE(t)
	ue.SetPowerSaving(PowerSaving{MICO: true, ActiveTime: new(5 * time.Millisecond), PeriodicRegistration: time.Hour}, PowerSavingGrant{})

	a.StartMobileReachable(ue, nil)

	if err := guardIdlePaging(ue); err != nil {
		t.Fatalf("paging guard returned %v within the active time", err)
	}

	waitAsleep(t, ue)
}

func TestEmergencySessionKeepsUEReachable(t *testing.T) {
	a, ue := registeredIdleUE(t)

	if err := ue.CreateSmContext(1, "ref", nil, "sos"); err != nil {
		t.Fatal(err)
	}

	ue.MarkEmergencySmContext(1)
	ue.SetPowerSaving(PowerSaving{MICO: true, PeriodicRegistration: time.Hour}, PowerSavingGrant{})

	a.StartMobileReachable(ue, nil)

	if ue.Asleep() {
		t.Fatal("a UE with an emergency PDU session entered MICO mode")
	}
}

func TestUnreachableUEReportsTransferFailure(t *testing.T) {
	session := &deregisterTestSmf{}
	a := New(nil, nil, session)
	ue := pagingTestUE(t)
	ue.TransitionTo(t.Context(), RegistrationInitiated)
	ue.TransitionTo(t.Context(), Registered)
	ue.SetPowerSaving(PowerSaving{MICO: true, PeriodicRegistration: time.Hour}, PowerSavingGrant{})
	a.StartMobileReachable(ue, nil)

	_, err := a.storeN1N2AndPage(t.Context(), ue, models.N1N2MessageTransferRequest{N2Class: models.N2ClassSM, PduSessionID: 5})
	if !errors.Is(err, errUEUnreachable) {
		t.Fatalf("transfer returned %v, want the UE unreachable", err)
	}

	if len(session.failedSessions) != 1 || session.failedSessions[0] != 5 {
		t.Fatalf("suppressed sessions %v, want [5]", session.failedSessions)
	}

	if ue.PagingState() != PagingIdle {
		t.Fatalf("paging state %v, want idle", ue.PagingState())
	}
}

func TestMobileReachableFollowsPeriodicTimer(t *testing.T) {
	a := New(nil, nil, nil)
	ue := NewUeContext()

	if got, want := a.mobileReachableTimeFor(ue), a.T3512Value+4*time.Minute; got != want {
		t.Fatalf("default mobile reachable time %v, want %v", got, want)
	}

	ue.SetPowerSaving(PowerSaving{PeriodicRegistration: 20 * time.Hour}, PowerSavingGrant{})

	if got, want := a.mobileReachableTimeFor(ue), 20*time.Hour+4*time.Minute; got != want {
		t.Fatalf("mobile reachable time %v, want %v", got, want)
	}
}

func TestPagingCarriesEDRXAndCoverage(t *testing.T) {
	a := New(nil, nil, nil)
	ue := pagingTestUE(t)

	paging, err := a.buildPaging(pagingTestGuami(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.EUTRAPagingeDRXInformation != nil || paging.CEmodeBrestricted != nil || paging.AssistanceDataForPaging != nil {
		t.Fatal("eDRX or coverage information paged for a UE without any")
	}

	ue.SetPowerSaving(PowerSaving{ExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 3, Value: 5}}, PowerSavingGrant{})
	ue.mu.Lock()
	ue.setRadioAccessLocked(true, true, false)
	ue.mu.Unlock()
	ue.StoreCELevel(&ngap.PagingAssisDataforCEcapabUE{
		EUTRACGI:                 ngap.EUTRACGI{PLMNIdentity: ngap.PLMNIdentity{0x00, 0xf1, 0x10}, EUTRACellIdentity: 0x110},
		CoverageEnhancementLevel: ngap.CoverageEnhancementLevel{0x02},
	})

	paging, err = a.buildPaging(pagingTestGuami(), ue)
	if err != nil {
		t.Fatal(err)
	}

	info := paging.EUTRAPagingeDRXInformation
	if info == nil || info.EUTRApagingeDRXCycle != ngap.EUTRAPagingeDRXCycleHf8 || info.EUTRApagingTimeWindow == nil || *info.EUTRApagingTimeWindow != ngap.EUTRAPagingTimeWindowS4 {
		t.Fatalf("eDRX information %+v, want hf8 and s4", info)
	}

	if paging.CEmodeBrestricted == nil || *paging.CEmodeBrestricted != ngap.CEmodeBrestrictedNotRestricted {
		t.Fatalf("CE mode B restriction %v, want not restricted", paging.CEmodeBrestricted)
	}

	if paging.AssistanceDataForPaging == nil || paging.AssistanceDataForPaging.PagingAssisDataforCEcapabUE == nil {
		t.Fatal("paging lacks the stored CE level")
	}

	if _, err := paging.Marshal(); err != nil {
		t.Fatal(err)
	}

	cfg := a.pagingCfgFor(ue)
	if cfg.ExpireTime != hyperframe || cfg.MaxRetryTimes != 9 {
		t.Fatalf("paging supervision %+v, want one page per hyperframe across the cycle and window", cfg)
	}

	ue.SmContextList[1] = &SmContext{Ref: "ref-1", Emergency: true}

	paging, err = a.buildPaging(pagingTestGuami(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.EUTRAPagingeDRXInformation != nil {
		t.Fatal("eDRX information paged for a UE with an emergency PDU session")
	}

	if got := a.pagingCfgFor(ue); got != a.T3513Cfg {
		t.Fatalf("paging supervision %+v for a UE with an emergency PDU session, want T3513", got)
	}
}

func TestCEModeBAndRATType(t *testing.T) {
	ue := NewUeContext()

	if ue.CEModeBRestricted() != nil || ue.RATType() != wire.RatNR {
		t.Fatal("a UE without CE mode B on NR reports otherwise")
	}

	ue.SetLocation(models.UserLocation{EutraLocation: &models.EutraLocation{}}, models.Tai{})

	if got := ue.RATType(); got != wire.RatEUTRA {
		t.Fatalf("RAT type %v, want E-UTRA", got)
	}

	ue.mu.Lock()
	ue.setRadioAccessLocked(true, true, false)
	ue.mu.Unlock()

	if got := ue.RATType(); got != wire.RatLTEM {
		t.Fatalf("RAT type %v, want LTE-M", got)
	}

	if !ue.extendedNASTimers.Load() {
		t.Fatal("extended NAS timers off for an unrestricted CE mode B UE")
	}

	ue.SetUsageSetting(fgs.UsageSettingVoiceCentric)

	if r := ue.CEModeBRestricted(); r == nil || *r != ngap.CEmodeBrestrictedRestricted {
		t.Fatalf("CE mode B restriction %v for a voice centric UE, want restricted", r)
	}

	if ue.extendedNASTimers.Load() {
		t.Fatal("extended NAS timers on for a restricted UE")
	}
}

func TestExtendedNASTimers(t *testing.T) {
	ue := NewUeContext()
	conn := &UeConn{}
	conn.ue.Store(ue)

	cfg := New(nil, nil, nil).NASGuardCfg

	if got := conn.nasGuardCfgFor(cfg, "T3550 (Registration Accept)"); got != cfg {
		t.Fatalf("NAS guard %+v for a UE without CE mode B, want the default", got)
	}

	ue.mu.Lock()
	ue.setRadioAccessLocked(true, false, false)
	ue.mu.Unlock()

	if got := conn.nasGuardCfgFor(cfg, "T3550 (Registration Accept)").ExpireTime; got != 18*time.Second {
		t.Fatalf("T3550 %v, want 18s", got)
	}

	if got := conn.nasGuardCfgFor(cfg, "T3560 (Authentication Request)").ExpireTime; got != 24*time.Second {
		t.Fatalf("T3560 %v, want 24s", got)
	}
}
