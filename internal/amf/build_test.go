// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
)

func buildTestUE(t *testing.T) *amf.UeContext {
	t.Helper()

	ue := amf.NewUeContext()
	ue.SetSecuredForTest(true)

	key := [16]uint8{0x0D, 0x0E, 0x0A, 0x0D, 0x0B, 0x0E, 0x0E, 0x0F, 0x0F, 0x0E, 0x0E, 0x0D, 0x0C, 0x0A, 0x0F, 0x0E}
	ue.SetKnasEncForTest(key)
	ue.SetKnasIntForTest(key)
	ue.SetCipheringAlgForTest(nas.CipheringAES)
	ue.SetIntegrityAlgForTest(nas.IntegrityNull)

	return ue
}

func buildServedTestUE(t *testing.T, amfInstance *amf.AMF, imsi string) *amf.UeContext {
	t.Helper()

	ue := buildTestUE(t)

	supi, err := etsi.NewSUPIFromIMSI(imsi)
	if err != nil {
		t.Fatalf("invalid IMSI %q: %v", imsi, err)
	}

	ue.SetSupiForTest(supi)

	if err := amfInstance.CommitUEIdentity(t.Context(), ue, amf.MintAuthProofForRegistrationCommit()); err != nil {
		t.Fatalf("CommitUEIdentity: %v", err)
	}

	return ue
}

func TestBuildConfigurationUpdateCommand_WithoutGUTI(t *testing.T) {
	raw, err := amf.BuildConfigurationUpdateCommand(etsi.InvalidGUTI5G, "ELLACORE5G", "ELLACORE", nil, false)
	if err != nil {
		t.Fatalf("BuildConfigurationUpdateCommand failed: %v", err)
	}

	cuc, err := fgs.ParseConfigurationUpdateCommand(raw)
	if err != nil {
		t.Fatalf("parse ConfigurationUpdateCommand: %v", err)
	}

	if cuc.GUTI != nil {
		t.Fatal("expected GUTI to be absent when includeGUTI is false")
	}

	if cuc.FullNameForNetwork == nil {
		t.Fatal("expected FullNameForNetwork to be present")
	}

	if cuc.ShortNameForNetwork == nil {
		t.Fatal("expected ShortNameForNetwork to be present")
	}

	if cuc.ConfigurationUpdateIndication != nil {
		t.Fatalf("expected no ConfigurationUpdateIndication for a NITZ-only command, got %s", cuc.ConfigurationUpdateIndication)
	}
}

func TestBuildConfigurationUpdateCommand_WithGUTI(t *testing.T) {
	ue := buildTestUE(t)

	tmsi, err := etsi.NewTMSI(1)
	if err != nil {
		t.Fatalf("failed to create TMSI: %v", err)
	}

	guti, err := etsi.NewGUTI5G("001", "01", "000001", tmsi)
	if err != nil {
		t.Fatalf("failed to create GUTI: %v", err)
	}

	ue.SetGutiForTest(guti)

	raw, err := amf.BuildConfigurationUpdateCommand(guti, "ELLACORE5G", "ELLACORE", nil, true)
	if err != nil {
		t.Fatalf("BuildConfigurationUpdateCommand failed: %v", err)
	}

	cuc, err := fgs.ParseConfigurationUpdateCommand(raw)
	if err != nil {
		t.Fatalf("parse ConfigurationUpdateCommand: %v", err)
	}

	if cuc.GUTI == nil {
		t.Fatal("expected GUTI to be present when includeGUTI is true")
	}

	if cuc.FullNameForNetwork == nil {
		t.Fatal("expected FullNameForNetwork to be present")
	}

	if cuc.ShortNameForNetwork == nil {
		t.Fatal("expected ShortNameForNetwork to be present")
	}

	if cuc.ConfigurationUpdateIndication == nil {
		t.Fatal("expected ConfigurationUpdateIndication when a 5G-GUTI is included")
	}

	if !cuc.ConfigurationUpdateIndication.ACK {
		t.Error("expected acknowledgement requested when a 5G-GUTI is included")
	}
}

func TestBuildConfigurationUpdateCommand_WithGUTI_InvalidGUTI_Error(t *testing.T) {
	_, err := amf.BuildConfigurationUpdateCommand(etsi.InvalidGUTI5G, "ELLACORE5G", "ELLACORE", nil, true)
	if err == nil {
		t.Fatal("expected error when includeGUTI is true but GUTI is invalid")
	}
}

func TestBuildRegistrationAccept_MultipleAllowedNSSAI(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)

	ue := buildServedTestUE(t, amfInstance, "001019756139901")
	ue.SetAllowedNssai([]models.Snssai{
		{Sst: 1, Sd: "010203"},
		{Sst: 2, Sd: "aabbcc"},
	})

	raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil, models.PlmnID{Mcc: "001", Mnc: "01"})
	if err != nil {
		t.Fatalf("BuildRegistrationAccept failed: %v", err)
	}

	ra, err := fgs.ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatalf("parse RegistrationAccept: %v", err)
	}

	want := fgs.NSSAI{{SST: 1, SD: &[3]byte{1, 2, 3}}, {SST: 2, SD: &[3]byte{0xaa, 0xbb, 0xcc}}}
	if !reflect.DeepEqual(ra.AllowedNSSAI, want) {
		t.Fatalf("AllowedNSSAI = %+v, want %+v", ra.AllowedNSSAI, want)
	}
}

func TestBuildRegistrationAccept_SingleAllowedNSSAI(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)

	ue := buildServedTestUE(t, amfInstance, "001019756139902")
	ue.SetAllowedNssai([]models.Snssai{
		{Sst: 1, Sd: "010203"},
	})

	raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil, models.PlmnID{Mcc: "001", Mnc: "01"})
	if err != nil {
		t.Fatalf("BuildRegistrationAccept failed: %v", err)
	}

	ra, err := fgs.ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatalf("parse RegistrationAccept: %v", err)
	}

	want := fgs.NSSAI{{SST: 1, SD: &[3]byte{1, 2, 3}}}
	if !reflect.DeepEqual(ra.AllowedNSSAI, want) {
		t.Fatalf("AllowedNSSAI = %+v, want %+v", ra.AllowedNSSAI, want)
	}
}

func TestBuildRegistrationAccept_EmptyAllowedNSSAI(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)

	ue := buildServedTestUE(t, amfInstance, "001019756139903")
	ue.SetAllowedNssai([]models.Snssai{})

	raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil, models.PlmnID{Mcc: "001", Mnc: "01"})
	if err != nil {
		t.Fatalf("BuildRegistrationAccept failed: %v", err)
	}

	ra, err := fgs.ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatalf("parse RegistrationAccept: %v", err)
	}

	if ra.AllowedNSSAI != nil {
		t.Fatal("expected AllowedNSSAI to be absent when list is empty")
	}
}

// TS 24.501 §8.2.7.31
func TestRegistrationAcceptDropsTheEPSBearerStatusOnceTheRegistrationIsDone(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)
	amfInstance.EPS = &fakeEPSPeer{}

	ue := buildServedTestUE(t, amfInstance, "001019756139904")
	attachTestConn(t, ue)

	if err := ue.CreateSmContext(3, "ref-3", &models.Snssai{Sst: 1, Sd: "010203"}, "internet"); err != nil {
		t.Fatalf("CreateSmContext: %v", err)
	}

	ue.SetEPSBearerIdentity(3, 6)

	conn := ue.Conn()
	if conn == nil {
		t.Fatal("no NAS connection")
	}

	conn.EPSArrival = &amf.EPSArrival{}

	if status := epsBearerStatusOf(t, amfInstance, ue); status == nil || !status.Active[6] {
		t.Fatalf("EPS bearer context status = %+v, want EBI 6 active while the arrival is being registered", status)
	}

	ue.ClearRegistrationRequestData()

	if status := epsBearerStatusOf(t, amfInstance, ue); status != nil {
		t.Errorf("EPS bearer context status = %+v, want the IE omitted: the arrival flag outlived its registration", status)
	}
}

func epsBearerStatusOf(t *testing.T, amfInstance *amf.AMF, ue *amf.UeContext) *nas.EPSBearerContextStatus {
	t.Helper()

	raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil,
		models.PlmnID{Mcc: "001", Mnc: "01"})
	if err != nil {
		t.Fatalf("BuildRegistrationAccept: %v", err)
	}

	ra, err := fgs.ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatalf("parse RegistrationAccept: %v", err)
	}

	return ra.EPSBearerContextStatus
}

// TS 24.501 §5.5.1.3.4
func TestBuildRegistrationAcceptRefusesAContextTheAMFDoesNotServe(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)

	served := buildServedTestUE(t, amfInstance, "001019756139905")

	for _, tc := range []struct {
		name string
		ue   *amf.UeContext
	}{
		{"never committed", buildTestUE(t)},
		{"superseded by a newer context for the same subscriber", served},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ue == served {
				buildServedTestUE(t, amfInstance, "001019756139905")
			}

			_, err := amf.BuildRegistrationAccept(amfInstance, tc.ue, etsi.InvalidGUTI5G, nil, nil, nil, nil,
				models.PlmnID{Mcc: "001", Mnc: "01"})
			if err == nil {
				t.Fatal("built a registration accept for a UE the AMF cannot resolve by SUPI")
			}
		})
	}
}

// TS 24.501 §5.4.4.2
func TestBuildConfigurationUpdateCommand_NITZTime(t *testing.T) {
	when := time.Date(2026, time.July, 28, 14, 30, 5, 0, time.FixedZone("", 2*3600))

	networkTime, err := nas.NewNetworkTime(when)
	if err != nil {
		t.Fatalf("NewNetworkTime: %v", err)
	}

	raw, err := amf.BuildConfigurationUpdateCommand(etsi.InvalidGUTI5G, "ELLACORE5G", "ELLACORE", &networkTime, false)
	if err != nil {
		t.Fatalf("BuildConfigurationUpdateCommand failed: %v", err)
	}

	cuc, err := fgs.ParseConfigurationUpdateCommand(raw)
	if err != nil {
		t.Fatalf("parse ConfigurationUpdateCommand: %v", err)
	}

	if cuc.LocalTimeZone == nil || cuc.UniversalTime == nil || cuc.DaylightSavingTime == nil {
		t.Fatalf("expected all three time elements, got zone %v time %v dst %v",
			cuc.LocalTimeZone, cuc.UniversalTime, cuc.DaylightSavingTime)
	}

	got, ok := cuc.UniversalTime.Time()
	if !ok || !got.Equal(when) {
		t.Errorf("universal time = %s (ok %v), want %s", got, ok, when)
	}

	offset, ok := cuc.LocalTimeZone.Offset()
	if !ok || offset != 2*time.Hour {
		t.Errorf("local time zone = %s (ok %v), want %s", offset, ok, 2*time.Hour)
	}

	if cuc.ConfigurationUpdateIndication != nil {
		t.Errorf("a NITZ-only command must request no acknowledgement, got %s", cuc.ConfigurationUpdateIndication)
	}
}

type fakeIMSVoice struct {
	supported bool
	err       error
}

func (f fakeIMSVoice) AdvertiseIMSVoice(context.Context) (bool, error) {
	return f.supported, f.err
}

func TestDecideIMSVoPSKeepsThePreviousValueWhenTheSettingIsUnreadable(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)
	amfInstance.IMSVoice = fakeIMSVoice{supported: true}

	ue := buildServedTestUE(t, amfInstance, "001019756139903")

	if !amfInstance.DecideIMSVoPS(context.Background(), ue) {
		t.Fatal("DecideIMSVoPS = false, want true")
	}

	amfInstance.IMSVoice = fakeIMSVoice{err: errors.New("store unavailable")}

	if !amfInstance.DecideIMSVoPS(context.Background(), ue) || !ue.IMSVoPS() {
		t.Fatal("an unreadable setting withdrew IMS voice over PS")
	}
}

func TestBuildRegistrationAcceptIMSVoPS(t *testing.T) {
	for _, tc := range []struct {
		name  string
		voice amf.IMSVoice
		want  bool
	}{
		{"no IMS", nil, false},
		{"IMS voice not advertised", fakeIMSVoice{}, false},
		{"IMS voice advertised", fakeIMSVoice{supported: true}, true},
		{"IMS voice setting unreadable", fakeIMSVoice{supported: true, err: errors.New("store unavailable")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			amfInstance := amf.New(nil, nil, nil)
			amfInstance.IMSVoice = tc.voice

			ue := buildServedTestUE(t, amfInstance, "001019756139903")

			if got := amfInstance.DecideIMSVoPS(context.Background(), ue); got != tc.want {
				t.Fatalf("DecideIMSVoPS = %t, want %t", got, tc.want)
			}

			raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil, models.PlmnID{Mcc: "001", Mnc: "01"})
			if err != nil {
				t.Fatalf("BuildRegistrationAccept failed: %v", err)
			}

			ra, err := fgs.ParseRegistrationAccept(raw)
			if err != nil {
				t.Fatalf("parse RegistrationAccept: %v", err)
			}

			if ra.NetworkFeatureSupport == nil || ra.NetworkFeatureSupport.IMSVoPS3GPP != tc.want {
				t.Fatalf("IMS VoPS over 3GPP access = %+v, want %t", ra.NetworkFeatureSupport, tc.want)
			}
		})
	}
}

type fakeEmergency struct{ ok bool }

func (f fakeEmergency) EmergencyConfig(context.Context) (models.EmergencyConfig, bool, error) {
	return models.EmergencyConfig{DataNetwork: "sos"}, f.ok, nil
}

func TestBuildRegistrationAcceptEMC(t *testing.T) {
	for _, tc := range []struct {
		name      string
		emergency amf.Emergency
		want      uint8
	}{
		{"no emergency data network", nil, 0},
		{"emergency data network without a slice", fakeEmergency{}, 0},
		{"emergency data network", fakeEmergency{ok: true}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			amfInstance := amf.New(nil, nil, nil)
			amfInstance.Emergency = tc.emergency

			ue := buildServedTestUE(t, amfInstance, "001019756139903")
			amfInstance.DecideEmergencySupport(context.Background(), ue)

			raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil, models.PlmnID{Mcc: "001", Mnc: "01"})
			if err != nil {
				t.Fatalf("BuildRegistrationAccept failed: %v", err)
			}

			ra, err := fgs.ParseRegistrationAccept(raw)
			if err != nil {
				t.Fatalf("parse RegistrationAccept: %v", err)
			}

			if ra.NetworkFeatureSupport == nil || ra.NetworkFeatureSupport.EMC != tc.want {
				t.Fatalf("network feature support %+v, want EMC %d", ra.NetworkFeatureSupport, tc.want)
			}
		})
	}
}

type failingEmergency struct{}

func (failingEmergency) EmergencyConfig(context.Context) (models.EmergencyConfig, bool, error) {
	return models.EmergencyConfig{}, false, errors.New("database unavailable")
}

func TestEmergencySupportKeptOnADatabaseError(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)
	amfInstance.Emergency = fakeEmergency{ok: true}

	ue := buildServedTestUE(t, amfInstance, "001019756139903")
	amfInstance.DecideEmergencySupport(context.Background(), ue)

	amfInstance.Emergency = failingEmergency{}
	amfInstance.DecideEmergencySupport(context.Background(), ue)

	if !ue.EmergencySupported() {
		t.Fatal("emergency support withdrawn on a database error")
	}
}

func TestBuildRegistrationAcceptGrantsMICO(t *testing.T) {
	amfInstance := amf.New(nil, nil, nil)

	ue := buildServedTestUE(t, amfInstance, "001019756139904")

	t3324 := nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Minute, Value: 1}
	t3512 := nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Hour, Value: 6}
	ps, grant := amf.DecidePowerSaving(&fgs.RegistrationRequest{
		MICOIndication: &fgs.MICOIndication{},
		T3324:          &t3324,
		RequestedT3512: &t3512,
	}, nil, false, false, false, amfInstance.T3512Value)
	ue.SetPowerSaving(ps, grant)

	raw, err := amf.BuildRegistrationAccept(amfInstance, ue, etsi.InvalidGUTI5G, nil, nil, nil, nil, models.PlmnID{Mcc: "001", Mnc: "01"})
	if err != nil {
		t.Fatalf("BuildRegistrationAccept failed: %v", err)
	}

	ra, err := fgs.ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatalf("parse RegistrationAccept: %v", err)
	}

	if ra.MICOIndication == nil {
		t.Fatal("Registration Accept without the MICO indication")
	}

	if ra.T3324 == nil || *ra.T3324 != t3324 {
		t.Fatalf("T3324 %v, want %v", ra.T3324, t3324)
	}

	if d, ok := ra.T3512.Duration(); !ok || d != 6*time.Hour {
		t.Fatalf("T3512 %v, want 6h", d)
	}
}
