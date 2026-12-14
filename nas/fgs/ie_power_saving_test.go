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

func TestRegistrationNBN1DRXRoundTrip(t *testing.T) {
	drx := NBN1DRXParameter(7)

	req := &RegistrationRequest{
		RegistrationType: RegistrationTypeInitial,
		NgKSI:            nas.KeySetIdentifier{Value: 7},
		T3324:            &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Minute, Value: 3},
		RequestedNBN1DRX: &drx,
		RequestedT3512:   &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit10Hours, Value: 4},
	}

	raw, err := req.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasSuffix(raw, []byte{0x6A, 0x01, 0xA3, 0x30, 0x01, 0x07, 0x3B, 0x01, 0x44}) {
		t.Fatalf("encoding % x does not carry the requested NB-N1 mode DRX parameters between T3324 and T3512", raw)
	}

	parsedReq, err := ParseRegistrationRequest(raw)
	if err != nil {
		t.Fatal(err)
	}

	if parsedReq.RequestedNBN1DRX == nil || *parsedReq.RequestedNBN1DRX != drx || len(parsedReq.Unrecognized) != 0 {
		t.Fatalf("request parsed as %+v, unrecognized %+v", parsedReq.RequestedNBN1DRX, parsedReq.Unrecognized)
	}

	accept := &RegistrationAccept{
		RegistrationResult: RegistrationResult3GPP,
		T3324:              &nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Minute, Value: 3},
		NegotiatedNBN1DRX:  &drx,
	}

	raw, err = accept.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasSuffix(raw, []byte{0x6A, 0x01, 0xA3, 0x29, 0x01, 0x07}) {
		t.Fatalf("encoding % x does not end with T3324 then the negotiated NB-N1 mode DRX parameters", raw)
	}

	parsedAccept, err := ParseRegistrationAccept(raw)
	if err != nil {
		t.Fatal(err)
	}

	if parsedAccept.NegotiatedNBN1DRX == nil || *parsedAccept.NegotiatedNBN1DRX != drx || len(parsedAccept.Unrecognized) != 0 {
		t.Fatalf("accept parsed as %+v, unrecognized %+v", parsedAccept.NegotiatedNBN1DRX, parsedAccept.Unrecognized)
	}
}

func TestNBN1DRXParameterCycle(t *testing.T) {
	cases := map[NBN1DRXParameter]uint16{0: 0, 1: 32, 2: 64, 3: 128, 4: 256, 5: 512, 6: 0, 7: 1024, 15: 0}

	for p, want := range cases {
		if got := p.CycleT(); got != want {
			t.Errorf("CycleT(%d) = %d, want %d", p, got, want)
		}
	}
}

func TestGMMCapabilityMultipleUP(t *testing.T) {
	for _, tc := range []struct {
		value []byte
		want  bool
	}{
		{[]byte{0x00}, false},
		{[]byte{0x00, 0x00}, false},
		{[]byte{0x00, 0x00, 0x04}, true},
		{[]byte{0x00, 0x00, 0xfb}, false},
	} {
		c, err := ParseGMMCapability(tc.value)
		if err != nil {
			t.Fatal(err)
		}

		if got := c.MultipleUP(); got != tc.want {
			t.Errorf("MultipleUP() of % x = %t, want %t", tc.value, got, tc.want)
		}
	}
}
