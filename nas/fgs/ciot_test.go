// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/ellanetworks/core/nas"
)

func hexBytes(t *testing.T, s string) []byte {
	t.Helper()

	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func TestCIoTSmallDataContainerWire(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire string
		want CIoTSmallDataContainer
	}{
		{
			"control plane user data",
			"0daabb",
			CIoTSmallDataContainer{
				DataType:     CIoTSmallDataTypeControlPlaneUserData,
				DDX:          DDXNoFurtherData,
				PDUSessionID: 5,
				Data:         []byte{0xaa, 0xbb},
			},
		},
		{
			"SMS",
			"2001",
			CIoTSmallDataContainer{DataType: CIoTSmallDataTypeSMS, Data: []byte{0x01}},
		},
		{
			"location services",
			"50011122",
			CIoTSmallDataContainer{
				DataType:              CIoTSmallDataTypeLocationServices,
				DDX:                   DDXSingleDownlinkTransmission,
				AdditionalInformation: []byte{0x11},
				Data:                  []byte{0x22},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := hexBytes(t, tc.wire)

			got, err := ParseCIoTSmallDataContainer(b)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Parse = %+v, want %+v", got, tc.want)
			}

			out, err := tc.want.MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(out, b) {
				t.Fatalf("MarshalBinary = % x, want % x", out, b)
			}
		})
	}
}

func TestCIoTSmallDataContainerRejectsMalformed(t *testing.T) {
	for name, wire := range map[string]string{
		"empty":                        "",
		"header only":                  "0d",
		"additional information short": "4005aa",
		"overlong":                     "0d" + hex.EncodeToString(make([]byte, 255)),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseCIoTSmallDataContainer(hexBytes(t, wire)); err == nil {
				t.Fatal("want an error, got none")
			}
		})
	}
}

func TestControlPlaneServiceRequestWire(t *testing.T) {
	b := hexBytes(t, "7e004f10"+"6f030daabb"+"50022000"+"f1")

	msg, err := ParseMessage(b)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}

	got, ok := msg.(*ControlPlaneServiceRequest)
	if !ok {
		t.Fatalf("ParseMessage returned %T, want *ControlPlaneServiceRequest", msg)
	}

	want := &ControlPlaneServiceRequest{
		ControlPlaneServiceType: ControlPlaneServiceTypeMobileOriginating,
		NgKSI:                   nas.KeySetIdentifier{Value: 1},
		CIoTSmallDataContainer: &CIoTSmallDataContainer{
			DDX:          DDXNoFurtherData,
			PDUSessionID: 5,
			Data:         []byte{0xaa, 0xbb},
		},
		ReleaseAssistanceIndication: ptr(DDXNoFurtherData),
		PDUSessionStatus:            &PSIBitmap{PSI: [16]bool{5: true}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	out, err := got.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(out, b) {
		t.Fatalf("MarshalBinary = % x, want % x", out, b)
	}
}

func TestControlPlaneServiceRequestPayloadContainer(t *testing.T) {
	in := &ControlPlaneServiceRequest{
		ControlPlaneServiceType: ControlPlaneServiceTypeMobileTerminating,
		NgKSI:                   nas.KeySetIdentifier{Value: 2},
		PayloadContainerType:    ptr(PayloadContainerTypeCIoTUserData),
		PayloadContainer:        []byte{0xde, 0xad},
		PDUSessionID:            ptr(PDUSessionID(1)),
	}

	b, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if want := hexBytes(t, "7e004f21"+"88"+"7b0002dead"+"1201"); !bytes.Equal(b, want) {
		t.Fatalf("MarshalBinary = % x, want % x", b, want)
	}

	out, err := ParseControlPlaneServiceRequest(b)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(out, in) {
		t.Fatalf("Parse = %+v, want %+v", out, in)
	}
}

func TestULNASTransportReleaseAssistanceIndication(t *testing.T) {
	in := &ULNASTransport{
		PayloadContainerType:        PayloadContainerTypeCIoTUserData,
		PayloadContainer:            []byte{0x01},
		PDUSessionID:                ptr(PDUSessionID(5)),
		ReleaseAssistanceIndication: ptr(DDXSingleDownlinkTransmission),
	}

	b, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if want := hexBytes(t, "7e00670800010112"+"05f2"); !bytes.Equal(b, want) {
		t.Fatalf("MarshalBinary = % x, want % x", b, want)
	}

	out, err := ParseULNASTransport(b)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(out, in) {
		t.Fatalf("Parse = %+v, want %+v", out, in)
	}
}

func TestPDUSessionEstablishmentAcceptControlPlaneOnly(t *testing.T) {
	in := &PDUSessionEstablishmentAccept{
		PDUSessionID:     5,
		PDUSessionType:   PDUSessionTypeIPv4,
		SSCMode:          SSCMode1,
		ControlPlaneOnly: true,
	}

	b, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if b[len(b)-1] != 0xc1 {
		t.Fatalf("last octet = %#02x, want the control plane only indication 0xc1", b[len(b)-1])
	}

	out, err := ParsePDUSessionEstablishmentAccept(b)
	if err != nil {
		t.Fatal(err)
	}

	if !out.ControlPlaneOnly {
		t.Fatal("ControlPlaneOnly not decoded")
	}

	reserved := append(b[:len(b)-1:len(b)-1], 0xc0)

	out, err = ParsePDUSessionEstablishmentAccept(reserved)
	if err != nil {
		t.Fatal(err)
	}

	if out.ControlPlaneOnly {
		t.Fatal("the reserved value 0 must read as absent")
	}
}

func TestNetworkFeatureSupportCIoTBits(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   NetworkFeatureSupport
		want []byte
	}{
		{"RestrictEC", NetworkFeatureSupport{HasOctet4: true, RestrictEC: 2}, []byte{0x00, 0x08}},
		{"CPCIoT5G", NetworkFeatureSupport{HasOctet4: true, CPCIoT5G: true}, []byte{0x00, 0x10}},
		{"N3DataNotSupported", NetworkFeatureSupport{HasOctet4: true, N3DataNotSupported: true}, []byte{0x00, 0x20}},
		{"IPHCCPCIoT5G", NetworkFeatureSupport{HasOctet4: true, IPHCCPCIoT5G: true}, []byte{0x00, 0x40}},
		{"UPCIoT5G", NetworkFeatureSupport{HasOctet4: true, UPCIoT5G: true}, []byte{0x00, 0x80}},
		{"LCS5G", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, LCS5G: true}, []byte{0x00, 0x00, 0x01}},
		{"ATSIND", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, ATSIND: true}, []byte{0x00, 0x00, 0x02}},
		{"EHCCPCIoT5G", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, EHCCPCIoT5G: true}, []byte{0x00, 0x00, 0x04}},
		{"NCR", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, NCR: true}, []byte{0x00, 0x00, 0x08}},
		{"PIV", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, PIV: true}, []byte{0x00, 0x00, 0x10}},
		{"RPR", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, RPR: true}, []byte{0x00, 0x00, 0x20}},
		{"PR", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, PR: true}, []byte{0x00, 0x00, 0x40}},
		{"UNPER", NetworkFeatureSupport{HasOctet4: true, HasOctet5: true, UNPER: true}, []byte{0x00, 0x00, 0x80}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := tc.in.MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(b, tc.want) {
				t.Fatalf("MarshalBinary = % x, want % x", b, tc.want)
			}

			out, err := ParseNetworkFeatureSupport(b)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(out, tc.in) {
				t.Fatalf("Parse = %+v, want %+v", out, tc.in)
			}
		})
	}
}

func TestNetworkFeatureSupportRoundTripsEveryOctet(t *testing.T) {
	for v := range 256 {
		for _, in := range [][]byte{{0x01, uint8(v)}, {0x01, uint8(v), uint8(v)}, {0x01, 0x00, uint8(v), 0x1f}} {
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
}

func TestNetworkFeatureSupportOctet5RequiresHasOctet5(t *testing.T) {
	if b, err := (NetworkFeatureSupport{HasOctet4: true, NCR: true}).MarshalBinary(); err == nil {
		t.Fatalf("MarshalBinary = % x, want an error", b)
	}
}
