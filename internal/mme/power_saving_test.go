// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"testing"
	"time"

	"github.com/ellanetworks/core/diameter/tgpp"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

func TestDecidePowerSaving(t *testing.T) {
	t3324 := &nas.GPRSTimer2{Unit: nas.GPRSTimer2Unit1Minute, Value: 2}
	ext := &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit10Hours, Value: 2}
	edrx := &nas.ExtendedDRXParameters{PagingTimeWindow: 2, Value: 5}

	cases := []struct {
		name         string
		req          PowerSavingRequest
		emergency    bool
		wantActive   *time.Duration
		wantPeriodic time.Duration
		wantT3324    bool
		wantExt      bool
		wantEDRX     bool
	}{
		{name: "nothing requested", wantPeriodic: T3412PeriodicTAU},
		{
			name:         "active time only",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3324: t3324}},
			wantActive:   new(2 * time.Minute),
			wantPeriodic: T3412PeriodicTAU,
			wantT3324:    true,
		},
		{
			name:         "active time and extended periodic timer",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3324: t3324, T3412Extended: ext}, ExtendedPeriodicTimer: true},
			wantActive:   new(2 * time.Minute),
			wantPeriodic: 20 * time.Hour,
			wantT3324:    true,
			wantExt:      true,
		},
		{
			name:         "extended periodic timer the UE does not support",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3324: t3324, T3412Extended: ext}},
			wantActive:   new(2 * time.Minute),
			wantPeriodic: T3412PeriodicTAU,
			wantT3324:    true,
		},
		{
			name:         "extended periodic timer without power saving mode",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3412Extended: ext}, ExtendedPeriodicTimer: true},
			wantPeriodic: T3412PeriodicTAU,
		},
		{
			name:         "deactivated active time",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3324: &nas.GPRSTimer2{Unit: nas.GPRSTimerUnitDeactivated}}},
			wantPeriodic: T3412PeriodicTAU,
			wantT3324:    true,
		},
		{
			name:         "extended DRX",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{ExtendedDRX: edrx}},
			wantPeriodic: T3412PeriodicTAU,
			wantEDRX:     true,
		},
		{
			name:         "emergency",
			req:          PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3324: t3324, T3412Extended: ext, ExtendedDRX: edrx}, ExtendedPeriodicTimer: true},
			emergency:    true,
			wantPeriodic: T3412PeriodicTAU,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps, grant := DecidePowerSaving(c.req, nil, c.emergency, false)

			if (ps.ActiveTime == nil) != (c.wantActive == nil) || (ps.ActiveTime != nil && *ps.ActiveTime != *c.wantActive) {
				t.Errorf("active time %v, want %v", ps.ActiveTime, c.wantActive)
			}

			if ps.PeriodicTAU != c.wantPeriodic {
				t.Errorf("periodic TAU %v, want %v", ps.PeriodicTAU, c.wantPeriodic)
			}

			if (grant.T3324 != nil) != c.wantT3324 {
				t.Errorf("T3324 granted %v, want %v", grant.T3324, c.wantT3324)
			}

			if (grant.T3412Extended != nil) != c.wantExt {
				t.Errorf("T3412 extended granted %v, want %v", grant.T3412Extended, c.wantExt)
			}

			if (grant.ExtendedDRX != nil) != c.wantEDRX || (ps.ExtendedDRX != nil) != c.wantEDRX {
				t.Errorf("eDRX granted %v / stored %v, want %v", grant.ExtendedDRX, ps.ExtendedDRX, c.wantEDRX)
			}
		})
	}
}

func waitAsleep(t *testing.T, ue *UeContext) {
	t.Helper()

	deadline := time.Now().Add(time.Second)
	for !ue.Asleep() {
		if time.Now().After(deadline) {
			t.Fatal("the UE never entered power saving mode")
		}

		time.Sleep(time.Millisecond)
	}
}

func TestActiveTimerStopsPaging(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)
	served := servingRadio(t, m)

	ue.SetPowerSaving(PowerSaving{ActiveTime: new(5 * time.Millisecond), PeriodicTAU: T3412PeriodicTAU})
	m.StartMobileReachable(ue)
	waitAsleep(t, ue)

	before := m.Session.(*fakeSessionManager).suppressCalls

	if err := m.NotifyDownlinkData(context.Background(), ue.imsiOrEmpty(), 5, models.DownlinkDataArrived); err != nil {
		t.Fatalf("NotifyDownlinkData: %v", err)
	}

	if got := served.count(); got != 0 {
		t.Fatalf("a UE in power saving mode was paged %d times", got)
	}

	if m.pagingActive(ue) {
		t.Fatal("paging supervised for a UE in power saving mode")
	}

	if got := m.Session.(*fakeSessionManager).suppressCalls; got != before+1 {
		t.Fatalf("downlink data notifications suppressed %d times, want 1", got-before)
	}
}

func TestActiveTimerPagesWhileRunning(t *testing.T) {
	m := newTestMME(t)
	m.pagingCfg.ExpireTime = time.Hour

	ue := idleRegisteredUE(t, m)
	served := servingRadio(t, m)

	ue.SetPowerSaving(PowerSaving{ActiveTime: new(time.Hour), PeriodicTAU: T3412PeriodicTAU})
	m.StartMobileReachable(ue)

	if err := m.NotifyDownlinkData(context.Background(), ue.imsiOrEmpty(), 5, models.DownlinkDataArrived); err != nil {
		t.Fatalf("NotifyDownlinkData: %v", err)
	}

	if got := served.count(); got != 1 {
		t.Fatalf("a UE within its active time was paged %d times, want 1", got)
	}
}

func TestZeroActiveTimeSleepsAtOnce(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)

	ue.SetPowerSaving(PowerSaving{ActiveTime: new(time.Duration(0)), PeriodicTAU: T3412PeriodicTAU})
	m.StartMobileReachable(ue)

	if !ue.Asleep() {
		t.Fatal("a zero active time did not put the UE in power saving mode")
	}
}

func TestReconnectEndsPowerSavingMode(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)

	ue.SetPowerSaving(PowerSaving{ActiveTime: new(time.Duration(0)), PeriodicTAU: T3412PeriodicTAU})
	m.StartMobileReachable(ue)
	establishResumeForTest(m, ue, &captureConn{}, 9)

	if ue.Asleep() {
		t.Fatal("the UE still counts as asleep after it reconnected")
	}
}

func TestEmergencyPDNKeepsUEReachable(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)
	testPDN(ue).Emergency = true

	ue.SetPowerSaving(PowerSaving{ActiveTime: new(time.Duration(0)), PeriodicTAU: T3412PeriodicTAU})
	m.StartMobileReachable(ue)

	if ue.Asleep() {
		t.Fatal("a UE with an emergency PDN connection entered power saving mode")
	}
}

func TestMobileReachableFollowsPeriodicTimer(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)

	if got := m.mobileReachableTimeFor(ue); got != m.mobileReachableTime {
		t.Fatalf("default mobile reachable time %v, want %v", got, m.mobileReachableTime)
	}

	ue.SetPowerSaving(PowerSaving{PeriodicTAU: 20 * time.Hour})

	if got, want := m.mobileReachableTimeFor(ue), 20*time.Hour+4*time.Minute; got != want {
		t.Fatalf("mobile reachable time %v, want %v", got, want)
	}
}

func TestPagingCarriesExtendedDRX(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)

	paging, err := m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.PagingeDRXInformation != nil {
		t.Fatal("eDRX information paged for a UE without eDRX")
	}

	if got := m.pagingCfgFor(ue); got != m.pagingCfg {
		t.Fatalf("paging supervision %+v, want the default %+v", got, m.pagingCfg)
	}

	ue.SetPowerSaving(PowerSaving{PeriodicTAU: T3412PeriodicTAU, ExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 3, Value: 5}})

	paging, err = m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	info := paging.PagingeDRXInformation
	if info == nil || info.PagingeDRXCycle != s1ap.PagingeDRXCycleHf8 || info.PagingTimeWindow == nil || *info.PagingTimeWindow != s1ap.PagingTimeWindowS4 {
		t.Fatalf("eDRX information %+v, want hf8 and s4", info)
	}

	if _, err := paging.Marshal(); err != nil {
		t.Fatal(err)
	}

	cfg := m.pagingCfgFor(ue)
	if cfg.ExpireTime != hyperframe || cfg.MaxRetryTimes != 9 {
		t.Fatalf("paging supervision %+v, want one page per hyperframe across the cycle and window", cfg)
	}

	testPDN(ue).Emergency = true

	paging, err = m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.PagingeDRXInformation != nil {
		t.Fatal("eDRX information paged for a UE with an emergency PDN connection")
	}

	if got := m.pagingCfgFor(ue); got != m.pagingCfg {
		t.Fatalf("paging supervision %+v for a UE with an emergency PDN connection, want the default", got)
	}

	ue.SetPowerSaving(PowerSaving{PeriodicTAU: T3412PeriodicTAU, ExtendedDRX: &nas.ExtendedDRXParameters{Value: 0}})

	if got := m.pagingCfgFor(ue); got != m.pagingCfg {
		t.Fatalf("a 5.12 s eDRX cycle used paging supervision %+v, want the default", got)
	}
}

func TestPagingEDRXCycleMapping(t *testing.T) {
	for value := range uint8(16) {
		info := pagingEDRXInformation(&nas.ExtendedDRXParameters{Value: value, PagingTimeWindow: 15}, false)

		want := s1ap.PagingeDRXCycle(min(value, 13))
		if info.PagingeDRXCycle != want {
			t.Errorf("eDRX value %d paged as cycle %d, want %d", value, info.PagingeDRXCycle, want)
		}

		if *info.PagingTimeWindow != s1ap.PagingTimeWindowS16 {
			t.Errorf("paging time window %d, want s16", *info.PagingTimeWindow)
		}
	}
}

func TestCEModeBRestriction(t *testing.T) {
	ue := NewUeContext()

	if ue.CEModeBRestricted() != nil {
		t.Fatal("CE mode B restriction set for a UE without CE mode B")
	}

	ue.mu.Lock()
	ue.setCEModeBSupportedLocked(true)
	ue.mu.Unlock()

	if r := ue.CEModeBRestricted(); r == nil || *r != s1ap.CEModeBRestrictedNotRestricted {
		t.Fatalf("CE mode B restriction %v for a UE with no usage setting, want not restricted", r)
	}

	if !ue.extendedNASTimers.Load() {
		t.Fatal("extended NAS timers off for an unrestricted CE mode B UE")
	}

	ue.SetUsageSetting(eps.UsageSettingVoiceCentric)

	if r := ue.CEModeBRestricted(); r == nil || *r != s1ap.CEModeBRestrictedRestricted {
		t.Fatalf("CE mode B restriction %v for a voice centric UE, want restricted", r)
	}

	if !ue.extendedNASTimers.Load() {
		t.Fatal("extended NAS timers off for a voice centric UE whose enhanced coverage is not restricted")
	}

	ue.SetUsageSetting(eps.UsageSettingDataCentric)

	if r := ue.CEModeBRestricted(); r == nil || *r != s1ap.CEModeBRestrictedNotRestricted {
		t.Fatalf("CE mode B restriction %v for a data centric UE, want not restricted", r)
	}
}

func TestExtendedNASTimers(t *testing.T) {
	m := newTestMME(t)
	ue := NewUeContext()

	if got := m.nasGuardCfgFor(ue, attachAcceptGuard); got != m.nasGuardCfg {
		t.Fatalf("NAS guard %+v for a UE without CE mode B, want the default", got)
	}

	ue.mu.Lock()
	ue.setCEModeBSupportedLocked(true)
	ue.mu.Unlock()

	cases := []struct {
		got  time.Duration
		want time.Duration
	}{
		{m.nasGuardCfgFor(ue, attachAcceptGuard).ExpireTime, 18 * time.Second},
		{m.nasGuardCfgFor(ue, tauAcceptGuard).ExpireTime, 18 * time.Second},
		{m.nasGuardCfgFor(ue, gutiReallocGuard).ExpireTime, 18 * time.Second},
		{m.nasGuardCfgFor(ue, "Authentication Request").ExpireTime, 24 * time.Second},
		{m.nasGuardCfgFor(ue, "Detach Request").ExpireTime, 24 * time.Second},
		{m.esmGuardCfgFor(ue).ExpireTime, 16 * time.Second},
		{m.t3489CfgFor(ue).ExpireTime, 12 * time.Second},
	}

	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: timer %v, want %v", i, c.got, c.want)
		}
	}

	if m.nasGuardCfgFor(ue, attachAcceptGuard).MaxRetryTimes != m.nasGuardCfg.MaxRetryTimes {
		t.Fatal("the extended timers changed the retransmission count")
	}
}

func TestPagingCarriesCoverageInformation(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)

	paging, err := m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.AssistanceDataForPaging != nil || paging.CEModeBRestricted != nil {
		t.Fatal("coverage information paged for a UE without any")
	}

	ue.mu.Lock()
	ue.setCEModeBSupportedLocked(true)
	ue.mu.Unlock()

	level := &s1ap.CellIdentifierAndCELevelForCECapableUEs{
		GlobalCellID: s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 0x110},
		CELevel:      s1ap.CELevel{0x02},
	}
	ue.StoreCELevel(level)
	level.CELevel[0] = 0x07

	paging, err = m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	got := paging.AssistanceDataForPaging
	if got == nil || got.AssistanceDataForCECapableUEs == nil || got.AssistanceDataForCECapableUEs.CellIdentifierAndCELevelForCECapableUEs.CELevel[0] != 0x02 {
		t.Fatalf("paging assistance %+v, want the stored CE level", got)
	}

	if paging.CEModeBRestricted == nil || *paging.CEModeBRestricted != s1ap.CEModeBRestrictedNotRestricted {
		t.Fatalf("paging CE mode B restriction %v, want not restricted", paging.CEModeBRestricted)
	}

	if _, err := paging.Marshal(); err != nil {
		t.Fatal(err)
	}
}

func TestRATTypeFollowsLTEMIndication(t *testing.T) {
	ue := NewUeContext()

	if got := ue.RATType(); got != tgpp.RATEUTRAN {
		t.Fatalf("RAT type %v, want E-UTRAN", got)
	}

	ue.SetLTEM(true)

	if got := ue.RATType(); got != tgpp.RATLTEM {
		t.Fatalf("RAT type %v, want LTE-M", got)
	}
}

func servingRadio(t *testing.T, m *MME) *captureConn {
	t.Helper()

	plmn, err := m.OperatorPLMN(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	served := &captureConn{}
	m.IndexRadioForTest(served, []SupportedTAI{{Tai: models.Tai{PlmnID: &plmn, Tac: "000001"}}})

	return served
}
