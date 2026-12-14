// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/ellanetworks/core/diameter/s6a"
	"github.com/ellanetworks/core/diameter/tgpp"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

type fixedIMSVoice bool

func (f fixedIMSVoice) AdvertiseIMSVoice(context.Context) (bool, error) { return bool(f), nil }

type fixedEmergency bool

func (f fixedEmergency) EmergencyConfig(context.Context) (models.EmergencyConfig, bool, error) {
	return models.EmergencyConfig{}, bool(f), nil
}

func trackNBIoTRadio(t *testing.T, m *MME, tacs map[uint16]bool) {
	t.Helper()

	var tas s1ap.SupportedTAs

	for tac, nbIoT := range tacs {
		ta := s1ap.SupportedTAItem{TAC: s1ap.TAC(tac), BroadcastPLMNs: s1ap.BPLMNs{s1ap.PLMNIdentity{0x00, 0xf1, 0x10}}}
		if nbIoT {
			ta.RATType = s1ap.Ptr(s1ap.RATTypeNBIoT)
		}

		tas = append(tas, ta)
	}

	tais, err := EnbSupportedTAIs(tas)
	if err != nil {
		t.Fatal(err)
	}

	radio := trackTestRadio(m, &captureConn{}, "")
	m.UpdateRadioSupportedTAs(radio, tais)
}

func s1apTAI(tac uint16) s1ap.TAI {
	return s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: s1ap.TAC(tac)}
}

func testTAI(tac uint16) models.Tai {
	return models.Tai{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: "00000" + strconv.Itoa(int(tac))}
}

func TestNBIoTTrackingAreasFromRadio(t *testing.T) {
	m := newTestMME(t)
	trackNBIoTRadio(t, m, map[uint16]bool{1: false, 2: true})

	if m.NBIoTTAI(s1apTAI(1)) {
		t.Fatal("a tracking area without RAT type counted as NB-IoT")
	}

	if !m.NBIoTTAI(s1apTAI(2)) {
		t.Fatal("a tracking area reported as NB-IoT did not count as NB-IoT")
	}

	if m.NBIoTTAI(s1apTAI(3)) {
		t.Fatal("an unknown tracking area counted as NB-IoT")
	}

	tais, err := EnbSupportedTAIs(s1ap.SupportedTAs{
		{TAC: 4, BroadcastPLMNs: s1ap.BPLMNs{s1ap.PLMNIdentity{0x00, 0xf1, 0x10}}, RATType: s1ap.Ptr(s1ap.RATTypeNBIoTLEO)},
		{TAC: 5, BroadcastPLMNs: s1ap.BPLMNs{s1ap.PLMNIdentity{0x00, 0xf1, 0x10}}, RATType: s1ap.Ptr(s1ap.RATTypeEUTRANLEO)},
	})
	if err != nil {
		t.Fatal(err)
	}

	if !tais[0].NBIoT || tais[1].NBIoT {
		t.Fatalf("satellite tracking areas %+v, want only the NB-IoT LEO one counted as NB-IoT", tais)
	}
}

func TestRegistrationAreaPerRAT(t *testing.T) {
	m := newTestMME(t)
	trackNBIoTRadio(t, m, map[uint16]bool{1: false, 2: true})

	served := []models.Tai{testTAI(1), testTAI(2), testTAI(3)}
	ue := NewUeContext()

	if got := m.RegistrationAreaFor(ue, served); len(got) != 2 || got[0].Tac != "000001" || got[1].Tac != "000003" {
		t.Fatalf("WB-E-UTRAN registration area %+v, want TACs 1 and 3", got)
	}

	ue.nbIoT.Store(true)

	if got := m.RegistrationAreaFor(ue, served); len(got) != 1 || got[0].Tac != "000002" {
		t.Fatalf("NB-IoT registration area %+v, want TAC 2", got)
	}

	serving, _ := securedUE(t, m)
	serving.nbIoT.Store(true)
	serving.Conn().ServingTAI = s1apTAI(2)

	if got := m.RegistrationAreaFor(serving, []models.Tai{testTAI(1), testTAI(3)}); len(got) != 1 || got[0].Tac != "000002" {
		t.Fatalf("NB-IoT registration area %+v with no other NB-IoT TA served, want only the current TAC 2", got)
	}
}

func TestNBIoTFromInitialUEMessageTAI(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)
	trackNBIoTRadio(t, m, map[uint16]bool{2: true})

	c := &UeConn{CEModeBReported: true, NBIoT: m.NBIoTTAI(s1apTAI(2))}
	m.AttachUeConn(t.Context(), ue, c)

	if !ue.NBIoT() || ue.RATType() != tgpp.RATEUTRANNBIoT {
		t.Fatalf("UE on an NB-IoT tracking area: NB-IoT %t, RAT type %v", ue.NBIoT(), ue.RATType())
	}
}

func TestNBIoTNASTimers(t *testing.T) {
	m := newTestMME(t)
	ue := NewUeContext()

	ue.mu.Lock()
	ue.setCEModeBSupportedLocked(true)
	ue.mu.Unlock()
	ue.nbIoT.Store(true)

	cases := []struct {
		got  time.Duration
		want time.Duration
	}{
		{m.nasGuardCfgFor(ue, attachAcceptGuard).ExpireTime, 246 * time.Second},
		{m.nasGuardCfgFor(ue, "Authentication Request").ExpireTime, 246 * time.Second},
		{m.esmGuardCfgFor(ue).ExpireTime, 188 * time.Second},
		{m.t3489CfgFor(ue).ExpireTime, 184 * time.Second},
	}

	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: timer %v, want %v", i, c.got, c.want)
		}
	}
}

func TestNBIoTPagingSupervisionCoversTheDRXCycle(t *testing.T) {
	m := newTestMME(t)
	ue := NewUeContext()
	ue.nbIoT.Store(true)

	if cfg := m.pagingCfgFor(ue); cfg.ExpireTime != hyperframe || cfg.MaxRetryTimes != m.pagingCfg.MaxRetryTimes {
		t.Fatalf("paging supervision %+v, want %v between pages", cfg, hyperframe)
	}
}

func TestDecidePowerSavingNBIoT(t *testing.T) {
	req := func(drx *eps.NBS1DRXParameter, edrx uint8) PowerSavingRequest {
		return PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{
			NBS1DRX:     drx,
			ExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 1, Value: edrx},
		}}
	}

	ps, grant := DecidePowerSaving(req(new(eps.NBS1DRXParameter(4)), 4), nil, false, true)
	if grant.NBS1DRX == nil || *grant.NBS1DRX != 4 || ps.NBS1DRX == nil || *ps.NBS1DRX != 4 {
		t.Fatalf("NB-S1 DRX granted %v, stored %v, want 4", grant.NBS1DRX, ps.NBS1DRX)
	}

	if grant.ExtendedDRX == nil || grant.ExtendedDRX.Value != 2 {
		t.Fatalf("NB-S1 eDRX granted %+v, want the value read as 0010", grant.ExtendedDRX)
	}

	_, grant = DecidePowerSaving(req(new(eps.NBS1DRXParameter(9)), 1), nil, false, true)
	if grant.NBS1DRX == nil || *grant.NBS1DRX != 0 {
		t.Fatalf("NB-S1 DRX granted %v for an unused value, want 0", grant.NBS1DRX)
	}

	if grant.ExtendedDRX != nil {
		t.Fatalf("NB-S1 eDRX granted %+v for a value read as absent", grant.ExtendedDRX)
	}

	_, grant = DecidePowerSaving(req(new(eps.NBS1DRXParameter(4)), 4), nil, false, false)
	if grant.NBS1DRX == nil || *grant.NBS1DRX != 4 {
		t.Fatalf("NB-S1 DRX granted %v when the radio did not report NB-IoT, want 4", grant.NBS1DRX)
	}

	if grant.ExtendedDRX == nil || grant.ExtendedDRX.Value != 4 {
		t.Fatalf("WB-S1 eDRX granted %+v, want the requested value", grant.ExtendedDRX)
	}

	ps, grant = DecidePowerSaving(PowerSavingRequest{}, new(eps.NBS1DRXParameter(4)), false, true)
	if grant.NBS1DRX != nil || ps.NBS1DRX == nil || *ps.NBS1DRX != 4 {
		t.Fatalf("periodic TAU granted %v and stored %v, want the stored NB-S1 DRX kept and none granted", grant.NBS1DRX, ps.NBS1DRX)
	}
}

func TestNBIoTPaging(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)
	ue.nbIoT.Store(true)

	ue.mu.Lock()
	ue.RadioCapabilityForPaging = []byte{0x01}
	ue.mu.Unlock()
	ue.StoreRadioCapability([]byte{0x0a}, []byte{0x02})

	ue.SetPowerSaving(PowerSaving{
		PeriodicTAU: T3412PeriodicTAU,
		ExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 7, Value: 5},
		NBS1DRX:     new(eps.NBS1DRXParameter(4)),
	})

	paging, err := m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.PagingeDRXInformation != nil {
		t.Fatal("WB-E-UTRAN eDRX information paged for an NB-IoT UE")
	}

	info := paging.NBIoTPagingeDRXInformation
	if info == nil || info.NBIoTpagingeDRXCycle != s1ap.NBIoTPagingeDRXCycleHf8 || info.NBIoTpagingTimeWindow == nil || *info.NBIoTpagingTimeWindow != s1ap.NBIoTPagingTimeWindowS8 {
		t.Fatalf("NB-IoT eDRX information %+v, want hf8 and s8", info)
	}

	if paging.NBIoTPagingDRX == nil || *paging.NBIoTPagingDRX != s1ap.NBIoTPagingDRXV256 {
		t.Fatalf("NB-IoT paging DRX %v, want v256", paging.NBIoTPagingDRX)
	}

	imsi, _ := strconv.ParseUint(ue.imsiOrEmpty(), 10, 64)
	if paging.NBIoTUEIdentityIndexValue == nil || uint64(*paging.NBIoTUEIdentityIndexValue) != imsi%4096 {
		t.Fatalf("NB-IoT UE identity index %v, want IMSI mod 4096", paging.NBIoTUEIdentityIndexValue)
	}

	if paging.ExtendedUEIdentityIndexValue == nil || uint64(*paging.ExtendedUEIdentityIndexValue) != imsi%16384 {
		t.Fatalf("extended UE identity index %v, want IMSI mod 16384", paging.ExtendedUEIdentityIndexValue)
	}

	if string(paging.UERadioCapabilityForPaging) != "\x02" {
		t.Fatalf("paging capability % x, want the NB-IoT one", paging.UERadioCapabilityForPaging)
	}

	if string(ue.CurrentRadioCapability()) != "\x0a" {
		t.Fatalf("radio capability % x, want the NB-IoT one", ue.CurrentRadioCapability())
	}

	if _, err := paging.Marshal(); err != nil {
		t.Fatal(err)
	}

	cfg := m.pagingCfgFor(ue)
	if cfg.ExpireTime != hyperframe || cfg.MaxRetryTimes != 10 {
		t.Fatalf("paging supervision %+v, want one page per hyperframe across the NB-S1 cycle and window", cfg)
	}

	ue.nbIoT.Store(false)

	paging, err = m.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.NBIoTPagingeDRXInformation != nil || paging.NBIoTPagingDRX != nil || paging.NBIoTUEIdentityIndexValue != nil {
		t.Fatal("NB-IoT paging information paged for a WB-E-UTRAN UE")
	}

	if string(paging.UERadioCapabilityForPaging) != "\x01" {
		t.Fatalf("paging capability % x, want the WB-E-UTRAN one", paging.UERadioCapabilityForPaging)
	}
}

func TestNBIoTRefusesDedicatedBearers(t *testing.T) {
	m := newTestMME(t)
	ue := idleRegisteredUE(t, m)
	ue.nbIoT.Store(true)

	err := m.ActivateDedicatedBearer(t.Context(), ue.imsiOrEmpty(), models.DedicatedBearerRequest{LinkedEBI: DefaultERABID})
	if !errors.Is(err, ErrDedicatedOnNBIoT) {
		t.Fatalf("dedicated bearer activation on NB-IoT returned %v, want %v", err, ErrDedicatedOnNBIoT)
	}
}

func TestNBIoTWithholdsVoiceAndEmergency(t *testing.T) {
	m := newTestMME(t)
	m.IMSVoice = fixedIMSVoice(true)
	m.Emergency = fixedEmergency(true)

	ue := idleRegisteredUE(t, m)

	if !m.DecideIMSVoPS(t.Context(), ue) || !m.DecideEmergencySupport(t.Context(), ue) {
		t.Fatal("IMS voice or emergency support withheld from a WB-E-UTRAN UE")
	}

	ue.nbIoT.Store(true)

	if m.DecideIMSVoPS(t.Context(), ue) {
		t.Fatal("IMS voice over PS indicated to an NB-IoT UE")
	}

	if m.DecideEmergencySupport(t.Context(), ue) {
		t.Fatal("emergency bearer services indicated to an NB-IoT UE")
	}
}

func TestNBIoTAccessRestriction(t *testing.T) {
	ard := s6a.ARDNBIoTNotAllowed

	err := subscriptionRestriction(s6a.SubscriptionData{AccessRestrictionData: &ard}, true)

	var r *Rejection
	if !errors.As(err, &r) || r.Cause != eps.EMMCauseNoSuitableCellsInTrackingArea || r.Extended == nil || !r.Extended.NBIoTNotAllowed {
		t.Fatalf("NB-IoT restriction gave %v, want #15 with NB-IoT not allowed", err)
	}

	if err := subscriptionRestriction(s6a.SubscriptionData{AccessRestrictionData: &ard}, false); err != nil {
		t.Fatalf("NB-IoT restriction rejected a WB-E-UTRAN UE: %v", err)
	}

	wb := s6a.ARDWBEUTRANNotAllowed
	if err := subscriptionRestriction(s6a.SubscriptionData{AccessRestrictionData: &wb}, true); err != nil {
		t.Fatalf("WB-E-UTRAN restriction rejected an NB-IoT UE: %v", err)
	}
}
