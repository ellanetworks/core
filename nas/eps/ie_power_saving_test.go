// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/ellanetworks/core/nas"
)

func TestVoiceDomainPreferenceUsageSetting(t *testing.T) {
	cases := map[byte]UsageSetting{0x00: UsageSettingVoiceCentric, 0x04: UsageSettingDataCentric, 0x07: UsageSettingDataCentric, 0x03: UsageSettingVoiceCentric}

	for raw, want := range cases {
		v, err := ParseVoiceDomainPreference([]byte{raw})
		if err != nil {
			t.Fatal(err)
		}

		if v.UsageSetting != want {
			t.Errorf("% x: usage setting %d, want %d", raw, v.UsageSetting, want)
		}

		out, err := v.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(out, []byte{raw}) {
			t.Errorf("% x re-encoded as % x", raw, out)
		}
	}
}

func TestTrackingAreaUpdateRequestPowerSavingRoundTrip(t *testing.T) {
	in := &TrackingAreaUpdateRequest{
		EPSUpdateType:           EPSUpdateTypePeriodic,
		NASKeySetIdentifier:     nas.KeySetIdentifier{Value: 1},
		OldGUTI:                 GUTIIdentity(GUTI{PLMN: nas.PLMN{MCC: "001", MNC: "01"}, MMEGroupID: 1, MMECode: 1, TMSI: [4]byte{0, 0, 0, 1}}),
		AdditionalUpdateType:    ptr(AdditionalUpdateType{}),
		VoiceDomainPreference:   &VoiceDomainPreference{UsageSetting: UsageSettingVoiceCentric, VoiceDomainPreference: 1},
		OldGUTIType:             ptr(GUTITypeNative),
		MSNetworkFeatureSupport: ptr(true),
		PowerSavingRequest: PowerSavingRequest{
			T3324:         &nas.GPRSTimer2{Unit: nas.GPRSTimer2Unit2Seconds, Value: 10},
			T3412Extended: &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit10Hours, Value: 3},
			ExtendedDRX:   &nas.ExtendedDRXParameters{PagingTimeWindow: 2, Value: 9},
		},
	}

	b, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	out, err := ParseTrackingAreaUpdateRequest(b)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(out.PowerSavingRequest, in.PowerSavingRequest) {
		t.Errorf("PowerSavingRequest = %+v, want %+v", out.PowerSavingRequest, in.PowerSavingRequest)
	}

	if !reflect.DeepEqual(out.VoiceDomainPreference, in.VoiceDomainPreference) {
		t.Errorf("VoiceDomainPreference = %+v, want %+v", out.VoiceDomainPreference, in.VoiceDomainPreference)
	}

	if out.MSNetworkFeatureSupport == nil || !*out.MSNetworkFeatureSupport {
		t.Errorf("MSNetworkFeatureSupport = %v, want true", out.MSNetworkFeatureSupport)
	}

	if len(out.Unrecognized) != 0 {
		t.Errorf("unrecognized elements %+v", out.Unrecognized)
	}

	again, err := out.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(again, b) {
		t.Fatalf("re-encode differs\n got % x\nwant % x", again, b)
	}
}

func TestAcceptPowerSavingGrantOrder(t *testing.T) {
	grant := PowerSavingGrant{
		T3412Extended: &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Hour, Value: 2},
		T3324:         &nas.GPRSTimer2{Unit: nas.GPRSTimer2Unit1Minute, Value: 1},
		ExtendedDRX:   &nas.ExtendedDRXParameters{PagingTimeWindow: 1, Value: 2},
	}
	result := AdditionalUpdateResultSMSOnly
	sms := SMSServicesStatus(1)

	tau := &TrackingAreaUpdateAccept{
		EPSUpdateResult:  EPSUpdateResultTA,
		T3412:            &nas.GPRSTimer2{Unit: nas.GPRSTimer2UnitDecihours, Value: 9},
		NonEPSServices:   NonEPSServices{AdditionalUpdateResult: &result, SMSServicesStatus: &sms},
		PowerSavingGrant: grant,
	}

	b, err := tau.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	want := []byte{0x07, 0x49, 0x00, 0x5A, 0x49, 0xF2, 0x5E, 0x01, 0x22, 0x6A, 0x01, 0x21, 0x6E, 0x01, 0x12, 0xE1}
	if !bytes.Equal(b, want) {
		t.Fatalf("TAU accept\n got % x\nwant % x", b, want)
	}

	parsedTAU, err := ParseTrackingAreaUpdateAccept(b)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(parsedTAU.PowerSavingGrant, grant) || !reflect.DeepEqual(parsedTAU.T3412, tau.T3412) {
		t.Errorf("TAU accept parsed as %+v / %v", parsedTAU.PowerSavingGrant, parsedTAU.T3412)
	}

	attach := &AttachAccept{
		EPSAttachResult:  AttachResultEPS,
		T3412:            nas.GPRSTimer2{Unit: nas.GPRSTimer2UnitDecihours, Value: 9},
		TAIList:          mustTAIList(t),
		PowerSavingGrant: grant,
	}

	b, err = attach.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	parsedAttach, err := ParseAttachAccept(b)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(parsedAttach.PowerSavingGrant, grant) {
		t.Errorf("attach accept parsed as %+v", parsedAttach.PowerSavingGrant)
	}

	if len(parsedAttach.Unrecognized) != 0 {
		t.Errorf("unrecognized elements %+v", parsedAttach.Unrecognized)
	}
}

func mustTAIList(t *testing.T) TAIList {
	t.Helper()

	l, err := NewTAIList(TAI{PLMN: nas.PLMN{MCC: "001", MNC: "01"}, TAC: 1})
	if err != nil {
		t.Fatal(err)
	}

	return l
}

func TestNBS1DRXParameterRoundTrip(t *testing.T) {
	drx := NBS1DRXParameter(4)

	req := &AttachRequest{
		EPSAttachType:       AttachTypeEPS,
		NASKeySetIdentifier: nas.KeySetIdentifier{Value: 7},
		EPSMobileIdentity:   GUTIIdentity(GUTI{PLMN: nas.PLMN{MCC: "001", MNC: "01"}, MMEGroupID: 1, MMECode: 1, TMSI: [4]byte{0, 0, 0, 1}}),
		ESMMessageContainer: []byte{0x02, 0x01, 0xD0, 0x11},
		UEStatus:            &UEStatus{},
		PowerSavingRequest:  PowerSavingRequest{NBS1DRX: &drx},
	}

	b, err := req.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasSuffix(b, []byte{0x36, 0x01, 0x04}) {
		t.Fatalf("attach request % x does not end with the DRX parameter in NB-S1 mode", b)
	}

	parsedReq, err := ParseAttachRequest(b)
	if err != nil {
		t.Fatal(err)
	}

	if parsedReq.NBS1DRX == nil || *parsedReq.NBS1DRX != drx || len(parsedReq.Unrecognized) != 0 {
		t.Fatalf("attach request parsed as %+v, unrecognized %+v", parsedReq.NBS1DRX, parsedReq.Unrecognized)
	}

	tauReq := &TrackingAreaUpdateRequest{
		EPSUpdateType:       EPSUpdateTypeTA,
		NASKeySetIdentifier: nas.KeySetIdentifier{Value: 1},
		OldGUTI:             GUTIIdentity(GUTI{PLMN: nas.PLMN{MCC: "001", MNC: "01"}, MMEGroupID: 1, MMECode: 1, TMSI: [4]byte{0, 0, 0, 1}}),
		PowerSavingRequest:  PowerSavingRequest{NBS1DRX: &drx},
	}

	b, err = tauReq.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	parsedTAUReq, err := ParseTrackingAreaUpdateRequest(b)
	if err != nil {
		t.Fatal(err)
	}

	if parsedTAUReq.NBS1DRX == nil || *parsedTAUReq.NBS1DRX != drx || len(parsedTAUReq.Unrecognized) != 0 {
		t.Fatalf("TAU request parsed as %+v, unrecognized %+v", parsedTAUReq.NBS1DRX, parsedTAUReq.Unrecognized)
	}

	sms := SMSServicesStatus(1)
	tau := &TrackingAreaUpdateAccept{
		EPSUpdateResult:  EPSUpdateResultTA,
		NonEPSServices:   NonEPSServices{SMSServicesStatus: &sms},
		PowerSavingGrant: PowerSavingGrant{NBS1DRX: &drx},
	}

	b, err = tau.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasSuffix(b, []byte{0xE1, 0x36, 0x01, 0x04}) {
		t.Fatalf("TAU accept % x does not end with SMS services status then the negotiated DRX parameter in NB-S1 mode", b)
	}

	parsedTAU, err := ParseTrackingAreaUpdateAccept(b)
	if err != nil {
		t.Fatal(err)
	}

	if parsedTAU.NBS1DRX == nil || *parsedTAU.NBS1DRX != drx {
		t.Fatalf("TAU accept parsed as %+v", parsedTAU.NBS1DRX)
	}

	attach := &AttachAccept{
		EPSAttachResult:  AttachResultEPS,
		T3412:            nas.GPRSTimer2{Unit: nas.GPRSTimer2UnitDecihours, Value: 9},
		TAIList:          mustTAIList(t),
		PowerSavingGrant: PowerSavingGrant{NBS1DRX: &drx},
	}

	b, err = attach.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	parsedAttach, err := ParseAttachAccept(b)
	if err != nil {
		t.Fatal(err)
	}

	if parsedAttach.NBS1DRX == nil || *parsedAttach.NBS1DRX != drx || len(parsedAttach.Unrecognized) != 0 {
		t.Fatalf("attach accept parsed as %+v, unrecognized %+v", parsedAttach.NBS1DRX, parsedAttach.Unrecognized)
	}
}

func TestNBS1DRXParameterCycle(t *testing.T) {
	cases := map[NBS1DRXParameter]uint16{0: 0, 1: 32, 2: 64, 3: 128, 4: 256, 5: 512, 6: 1024, 7: 0, 15: 0}

	for p, want := range cases {
		if got := p.CycleT(); got != want {
			t.Errorf("CycleT(%d) = %d, want %d", p, got, want)
		}
	}
}
