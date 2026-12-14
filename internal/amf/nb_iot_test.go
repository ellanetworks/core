// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/roaming/wire"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

type fixedIMSVoice bool

func (f fixedIMSVoice) AdvertiseIMSVoice(context.Context) (bool, error) { return bool(f), nil }

type fixedEmergency bool

func (f fixedEmergency) EmergencyConfig(context.Context) (models.EmergencyConfig, bool, error) {
	return models.EmergencyConfig{}, bool(f), nil
}

func nbIoTTestTAI(tac string) models.Tai {
	return models.Tai{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: tac}
}

func trackNBIoTTestRadio(a *AMF) {
	r := trackPreSetupDrainTestRadio(a, &drainCaptureConn{})
	a.UpdateRadioSupportedTAIs(r, []SupportedTAI{
		{Tai: nbIoTTestTAI("000001")},
		{Tai: nbIoTTestTAI("000002"), NBIoT: true},
	})
}

func TestNBIoTTrackingAreas(t *testing.T) {
	a := New(nil, nil, nil)
	trackNBIoTTestRadio(a)

	if a.NBIoTTAI(nbIoTTestTAI("000001")) || a.NBIoTTAI(nbIoTTestTAI("000003")) {
		t.Fatal("a tracking area not reported as NB-IoT counted as NB-IoT")
	}

	if !a.NBIoTNGAPTAI(ngap.TAI{PLMNIdentity: ngap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 2}) {
		t.Fatal("a tracking area reported as NB-IoT did not count as NB-IoT")
	}

	served := []models.Tai{nbIoTTestTAI("000001"), nbIoTTestTAI("000002"), nbIoTTestTAI("000003")}
	ue := NewUeContext()

	if got := a.RegistrationAreaFor(ue, served); len(got) != 2 || got[0].Tac != "000001" || got[1].Tac != "000003" {
		t.Fatalf("registration area %+v, want TACs 1 and 3", got)
	}

	ue.nbIoT.Store(true)

	if got := a.RegistrationAreaFor(ue, served); len(got) != 1 || got[0].Tac != "000002" {
		t.Fatalf("NB-N1 registration area %+v, want TAC 2", got)
	}

	conn := &UeConn{Tai: nbIoTTestTAI("000002")}
	ue.active.Store(conn)

	if got := a.RegistrationAreaFor(ue, []models.Tai{nbIoTTestTAI("000001"), nbIoTTestTAI("000003")}); len(got) != 1 || got[0].Tac != "000002" {
		t.Fatalf("NB-N1 registration area %+v with no other NB-IoT TA served, want only the current TAC 2", got)
	}

	ue.active.Store(nil)

	if ue.RATType() != wire.RatNBIoT {
		t.Fatalf("RAT type %v, want NB-IoT", ue.RATType())
	}
}

func TestNBIoTNASTimers(t *testing.T) {
	ue := NewUeContext()
	ue.nbIoT.Store(true)

	conn := &UeConn{}
	conn.ue.Store(ue)

	cfg := New(nil, nil, nil).NASGuardCfg

	if got := conn.nasGuardCfgFor(cfg, "T3550 (Registration Accept)"); got.ExpireTime != cfg.ExpireTime+240*time.Second || got.MaxRetryTimes != cfg.MaxRetryTimes {
		t.Fatalf("NAS guard %+v, want the default extended by 240s", got)
	}
}

func TestNBIoTPagingSupervisionCoversTheDRXCycle(t *testing.T) {
	a := New(nil, nil, nil)
	ue := NewUeContext()
	ue.nbIoT.Store(true)

	if cfg := a.pagingCfgFor(ue); cfg.ExpireTime != hyperframe || cfg.MaxRetryTimes != a.T3513Cfg.MaxRetryTimes {
		t.Fatalf("paging supervision %+v, want %v between pages", cfg, hyperframe)
	}
}

func TestDecidePowerSavingNBN1(t *testing.T) {
	req := func(drx fgs.NBN1DRXParameter, edrx uint8) *fgs.RegistrationRequest {
		return &fgs.RegistrationRequest{
			RequestedNBN1DRX:     &drx,
			RequestedExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 1, Value: edrx},
		}
	}

	ps, grant := DecidePowerSaving(req(7, 4), nil, false, true, true, time.Hour)
	if grant.NBN1DRX == nil || *grant.NBN1DRX != 7 || ps.NBN1DRX == nil || *ps.NBN1DRX != 7 {
		t.Fatalf("NB-N1 DRX granted %v, stored %v, want 7", grant.NBN1DRX, ps.NBN1DRX)
	}

	if grant.ExtendedDRX == nil || grant.ExtendedDRX.Value != 2 {
		t.Fatalf("NB-N1 eDRX granted %+v, want the value read as 0010", grant.ExtendedDRX)
	}

	_, grant = DecidePowerSaving(req(6, 0), nil, true, true, true, time.Hour)
	if grant.NBN1DRX == nil || *grant.NBN1DRX != 0 {
		t.Fatalf("NB-N1 DRX granted %v for an invalid value, want 0", grant.NBN1DRX)
	}

	if grant.ExtendedDRX != nil {
		t.Fatalf("eDRX granted %+v in an emergency", grant.ExtendedDRX)
	}

	_, grant = DecidePowerSaving(req(3, 4), nil, false, true, false, time.Hour)
	if grant.NBN1DRX == nil || *grant.NBN1DRX != 3 || grant.ExtendedDRX == nil || grant.ExtendedDRX.Value != 4 {
		t.Fatalf("grant %+v when the radio did not report NB-IoT, want NB-N1 DRX 3 and the requested eDRX", grant)
	}

	stored := fgs.NBN1DRXParameter(5)

	ps, grant = DecidePowerSaving(&fgs.RegistrationRequest{}, &stored, false, true, true, time.Hour)
	if grant.NBN1DRX != nil || ps.NBN1DRX == nil || *ps.NBN1DRX != 5 {
		t.Fatalf("periodic registration granted %v and stored %v, want the stored NB-N1 DRX kept and none granted", grant.NBN1DRX, ps.NBN1DRX)
	}
}

func TestNBIoTPaging(t *testing.T) {
	a := New(nil, nil, nil)
	ue := pagingTestUE(t)
	ue.RadioCapabilityForPaging = &models.UERadioCapabilityForPaging{EUTRA: []byte{0x01}, NBIoT: []byte{0x02}}
	ue.nbIoT.Store(true)

	drx := fgs.NBN1DRXParameter(7)
	ue.SetPowerSaving(PowerSaving{
		ExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 3, Value: 0x0b},
		NBN1DRX:     &drx,
	}, PowerSavingGrant{})

	paging, err := a.buildPaging(pagingTestGuami(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.EUTRAPagingeDRXInformation != nil {
		t.Fatal("E-UTRA eDRX information paged for an NB-IoT UE")
	}

	info := paging.NBIoTPagingeDRXInfo
	if info == nil || info.NBIoTPagingeDRXCycle != ngap.NBIoTPagingeDRXCycleHf64 || info.NBIoTPagingTimeWindow == nil || *info.NBIoTPagingTimeWindow != ngap.NBIoTPagingTimeWindowS4 {
		t.Fatalf("NB-IoT eDRX information %+v, want hf64 and s4", info)
	}

	if paging.NBIoTPagingDRX == nil || *paging.NBIoTPagingDRX != ngap.NBIoTPagingDRXRf1024 {
		t.Fatalf("NB-IoT paging DRX %v, want rf1024", paging.NBIoTPagingDRX)
	}

	capability := paging.UERadioCapabilityForPaging
	if capability == nil || capability.EUTRA != nil || capability.NBIoT == nil || string(*capability.NBIoT) != "\x02" {
		t.Fatalf("paging capability %+v, want the NB-IoT one only", capability)
	}

	if _, err := paging.Marshal(); err != nil {
		t.Fatal(err)
	}

	cfg := a.pagingCfgFor(ue)
	if cfg.ExpireTime != hyperframe || cfg.MaxRetryTimes != 65 {
		t.Fatalf("paging supervision %+v, want one page per hyperframe across the NB-S1 cycle and window", cfg)
	}

	ue.nbIoT.Store(false)

	paging, err = a.buildPaging(pagingTestGuami(), ue)
	if err != nil {
		t.Fatal(err)
	}

	if paging.NBIoTPagingeDRXInfo != nil || paging.NBIoTPagingDRX != nil || paging.EUTRAPagingeDRXInformation == nil {
		t.Fatal("NB-IoT paging information paged for a WB-N1 UE")
	}

	if c := paging.UERadioCapabilityForPaging; c == nil || c.NBIoT != nil || c.EUTRA == nil {
		t.Fatalf("paging capability %+v, want the E-UTRA one only", c)
	}
}

func TestNBIoTRadioCapabilityPerRAT(t *testing.T) {
	ue := NewUeContext()
	ue.SetRadioCapability([]byte{0x01})
	ue.nbIoT.Store(true)

	if ue.RadioCapability() != nil {
		t.Fatal("the WB capability served to an NB-IoT UE")
	}

	ue.SetRadioCapability([]byte{0x02})
	ue.nbIoT.Store(false)

	if string(ue.RadioCapability()) != "\x01" {
		t.Fatalf("WB capability % x, want 01", ue.RadioCapability())
	}

	ue.SetRadioCapability(nil)
	ue.nbIoT.Store(true)

	if ue.RadioCapability() != nil {
		t.Fatal("deleting the capability kept the NB-IoT one")
	}
}

func TestNBIoTWithholdsVoiceAndEmergency(t *testing.T) {
	a := New(nil, nil, nil)
	a.IMSVoice = fixedIMSVoice(true)
	a.Emergency = fixedEmergency(true)

	ue := NewUeContext()
	ue.nbIoT.Store(true)

	if a.DecideIMSVoPS(t.Context(), ue) {
		t.Fatal("IMS voice over PS indicated to an NB-N1 UE")
	}

	a.DecideEmergencySupport(t.Context(), ue)

	if ue.emergencySupported.Load() {
		t.Fatal("emergency services indicated to an NB-N1 UE")
	}
}

func TestEnteringNBIoTNotifiesTheSMF(t *testing.T) {
	sm := &deregisterTestSmf{}
	a := New(nil, nil, sm)
	ue := NewUeContext()

	if err := ue.CreateSmContext(1, "ref-1", &models.Snssai{Sst: 1}, "internet"); err != nil {
		t.Fatal(err)
	}

	enter := func(nbIoT bool) {
		ue.setNBIoT(nbIoT)
		a.NotifyRATChange(ue)
	}

	enter(false)
	enter(true)
	enter(true)
	enter(false)

	if len(sm.ratChanges) != 1 || sm.ratChanges[0] != "ref-1" {
		t.Fatalf("RAT change notifications %v, want one for ref-1 on entering NB-IoT (TS 23.501 §5.31.11)", sm.ratChanges)
	}
}
