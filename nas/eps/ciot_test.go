// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/ellanetworks/core/nas"
)

func TestESMDataTransportWire(t *testing.T) {
	b := mustHex("5200eb0002aabbf1")

	msg, err := ParseMessage(b, nas.DirectionUplink)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}

	got, ok := msg.(*ESMDataTransport)
	if !ok {
		t.Fatalf("ParseMessage returned %T, want *ESMDataTransport", msg)
	}

	want := &ESMDataTransport{
		EPSBearerIdentity:           5,
		UserDataContainer:           []byte{0xaa, 0xbb},
		ReleaseAssistanceIndication: ptr(DDXNoFurtherData),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	out, err := got.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary: %v", err)
	}

	if !bytes.Equal(out, b) {
		t.Fatalf("re-encode = % x, want % x", out, b)
	}
}

func TestESMDataTransportWithoutReleaseAssistance(t *testing.T) {
	in := &ESMDataTransport{EPSBearerIdentity: 6, PTI: 0, UserDataContainer: []byte{0x01}}

	b, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if want := mustHex("6200eb000101"); !bytes.Equal(b, want) {
		t.Fatalf("MarshalBinary = % x, want % x", b, want)
	}

	out, err := ParseESMDataTransport(b)
	if err != nil {
		t.Fatal(err)
	}

	if out.ReleaseAssistanceIndication != nil {
		t.Fatalf("Release assistance indication = %v, want absent", *out.ReleaseAssistanceIndication)
	}
}

func TestControlPlaneServiceRequestWire(t *testing.T) {
	b := mustHex("074d19" + "780005" + "5200eb0000" + "57022000" + "d1" + "290101" + "280101")

	msg, err := ParseMessage(b, nas.DirectionUplink)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}

	got, ok := msg.(*ControlPlaneServiceRequest)
	if !ok {
		t.Fatalf("ParseMessage returned %T, want *ControlPlaneServiceRequest", msg)
	}

	if got.ControlPlaneServiceType != ControlPlaneServiceTypeMobileTerminating || !got.Active {
		t.Errorf("service type = %v, active = %t, want mobile terminating, active", got.ControlPlaneServiceType, got.Active)
	}

	if got.NASKeySetIdentifier != (nas.KeySetIdentifier{Value: 1}) {
		t.Errorf("NAS KSI = %v, want native 1", got.NASKeySetIdentifier)
	}

	if !bytes.Equal(got.ESMMessageContainer, mustHex("5200eb0000")) {
		t.Errorf("ESM message container = % x", got.ESMMessageContainer)
	}

	if got.EPSBearerContextStatus == nil || !got.EPSBearerContextStatus.Active[5] {
		t.Errorf("EPS bearer context status = %+v, want EBI 5 active", got.EPSBearerContextStatus)
	}

	if got.DeviceProperties == nil || !*got.DeviceProperties {
		t.Errorf("Device properties = %v, want true", got.DeviceProperties)
	}

	if !bytes.Equal(got.UERequestType, []byte{0x01}) || !bytes.Equal(got.PagingRestriction, []byte{0x01}) {
		t.Errorf("UE request type = % x, paging restriction = % x", got.UERequestType, got.PagingRestriction)
	}

	out, err := got.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary: %v", err)
	}

	if !bytes.Equal(out, b) {
		t.Fatalf("re-encode = % x, want % x", out, b)
	}
}

func TestControlPlaneOnlyIndication(t *testing.T) {
	in := &ActivateDefaultEPSBearerContextRequest{
		EPSBearerIdentity: 5,
		AccessPointName:   APN("iot"),
		ControlPlaneOnly:  true,
	}

	b, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if b[len(b)-1] != 0x91 {
		t.Fatalf("last octet = %#02x, want the control plane only indication 0x91", b[len(b)-1])
	}

	out, err := ParseActivateDefaultEPSBearerContextRequest(b)
	if err != nil {
		t.Fatal(err)
	}

	if !out.ControlPlaneOnly {
		t.Fatal("ControlPlaneOnly not decoded")
	}

	reserved := append(b[:len(b)-1:len(b)-1], 0x90)

	out, err = ParseActivateDefaultEPSBearerContextRequest(reserved)
	if err != nil {
		t.Fatal(err)
	}

	if out.ControlPlaneOnly {
		t.Fatal("the reserved value 0 must read as absent")
	}

	again, err := out.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(again, reserved) {
		t.Fatalf("re-encode = % x, want % x", again, reserved)
	}
}

func TestNetworkFeatureSupportOctet4(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   NetworkFeatureSupport
		bit  uint8
	}{
		{"UPCIoT", NetworkFeatureSupport{UPCIoT: true}, 0x01},
		{"S1UData", NetworkFeatureSupport{S1UData: true}, 0x02},
		{"HCCPCIoT", NetworkFeatureSupport{HCCPCIoT: true}, 0x04},
		{"EPCO", NetworkFeatureSupport{EPCO: true}, 0x08},
		{"RestrictEC", NetworkFeatureSupport{RestrictEC: true}, 0x10},
		{"RestrictDCNR", NetworkFeatureSupport{RestrictDCNR: true}, 0x20},
		{"IWKN26", NetworkFeatureSupport{IWKN26: true}, 0x40},
		{"Bearers15", NetworkFeatureSupport{Bearers15: true}, 0x80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := tc.in.MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}

			if want := []byte{0x00, tc.bit}; !bytes.Equal(b, want) {
				t.Fatalf("MarshalBinary = % x, want % x", b, want)
			}

			out, err := ParseNetworkFeatureSupport(b)
			if err != nil {
				t.Fatal(err)
			}

			tc.in.HasOctet4 = true
			if !reflect.DeepEqual(out, tc.in) {
				t.Fatalf("Parse = %+v, want %+v", out, tc.in)
			}
		})
	}
}

func TestNetworkFeatureSupportRoundTripsEveryOctet4Value(t *testing.T) {
	for v := range 256 {
		in := []byte{0x80, uint8(v), 0x3f}

		parsed, err := ParseNetworkFeatureSupport(in)
		if err != nil {
			t.Fatal(err)
		}

		out, err := parsed.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(out, in) {
			t.Fatalf("round trip of % x = % x", in, out)
		}
	}
}

func TestUENetworkCapabilityCIoTAccessors(t *testing.T) {
	for _, tc := range []struct {
		name string
		rest []byte
		got  func(UENetworkCapability) bool
	}{
		{"CPCIoT", []byte{0x00, 0x04}, UENetworkCapability.SupportsCPCIoT},
		{"UPCIoT", []byte{0x00, 0x08}, UENetworkCapability.SupportsUPCIoT},
		{"S1UData", []byte{0x00, 0x10}, UENetworkCapability.SupportsS1UData},
		{"ERwoPDN", []byte{0x00, 0x20}, UENetworkCapability.SupportsERwoPDN},
		{"HCCPCIoT", []byte{0x00, 0x40}, UENetworkCapability.SupportsHCCPCIoT},
		{"MultipleDRB", []byte{0x00, 0x00, 0x01}, UENetworkCapability.SupportsMultipleDRB},
		{"CPBackoff", []byte{0x00, 0x00, 0x08}, UENetworkCapability.SupportsCPBackoff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.got(UENetworkCapability{Rest: tc.rest}) {
				t.Error("bit set, accessor false")
			}

			if tc.got(UENetworkCapability{}) {
				t.Error("octet absent, accessor true")
			}

			inverse := bytes.Repeat([]byte{0xff}, len(tc.rest))
			inverse[len(tc.rest)-1] ^= tc.rest[len(tc.rest)-1]

			if tc.got(UENetworkCapability{Rest: inverse}) {
				t.Error("every other bit set, accessor true")
			}
		})
	}
}
