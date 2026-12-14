// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/ellanetworks/core/nas"
)

func TestRegistrationRequestPowerSavingRoundTrip(t *testing.T) {
	usage := UsageSettingDataCentric
	in := &RegistrationRequest{
		RegistrationType:     RegistrationTypeInitial,
		NgKSI:                nas.KeySetIdentifier{Value: 7},
		MICOIndication:       &MICOIndication{SPRTI: true},
		UEUsageSetting:       &usage,
		RequestedExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 2, Value: 9},
		T3324:                &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Minute, Value: 3},
		RequestedT3512:       &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit10Hours, Value: 4},
	}

	raw, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	out, err := ParseRegistrationRequest(raw)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(out.MICOIndication, in.MICOIndication) || !reflect.DeepEqual(out.UEUsageSetting, in.UEUsageSetting) ||
		!reflect.DeepEqual(out.RequestedExtendedDRX, in.RequestedExtendedDRX) || !reflect.DeepEqual(out.T3324, in.T3324) ||
		!reflect.DeepEqual(out.RequestedT3512, in.RequestedT3512) {
		t.Fatalf("round trip gave %+v, want %+v", out, in)
	}

	if len(out.Unrecognized) != 0 {
		t.Fatalf("unrecognized IEs %+v", out.Unrecognized)
	}

	tail := []byte{0x18, 0x01, 0x01}
	if !bytes.Contains(raw, tail) {
		t.Fatalf("encoding % x lacks the UE's usage setting", raw)
	}

	if !bytes.HasSuffix(raw, []byte{0x6E, 0x01, 0x29, 0x6A, 0x01, 0xA3, 0x3B, 0x01, 0x44}) {
		t.Fatalf("encoding % x does not end with eDRX, T3324 and requested T3512", raw)
	}
}

func TestRegistrationAcceptPowerSavingRoundTrip(t *testing.T) {
	in := &RegistrationAccept{
		RegistrationResult:    RegistrationResult3GPP,
		MICOIndication:        &MICOIndication{},
		T3512:                 &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit10Hours, Value: 4},
		NegotiatedExtendedDRX: &nas.ExtendedDRXParameters{PagingTimeWindow: 2, Value: 9},
		T3324:                 &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Minute, Value: 3},
	}

	raw, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasSuffix(raw, []byte{0x6E, 0x01, 0x29, 0x6A, 0x01, 0xA3}) {
		t.Fatalf("encoding % x does not end with eDRX then T3324", raw)
	}

	out, err := ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(out.NegotiatedExtendedDRX, in.NegotiatedExtendedDRX) || !reflect.DeepEqual(out.T3324, in.T3324) ||
		!reflect.DeepEqual(out.MICOIndication, in.MICOIndication) || !reflect.DeepEqual(out.T3512, in.T3512) {
		t.Fatalf("round trip gave %+v, want %+v", out, in)
	}
}
