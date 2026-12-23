// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs_test

import (
	"encoding/hex"
	"testing"

	fgsdec "github.com/ellanetworks/core/decoder/nas/fgs"
	"github.com/ellanetworks/core/nas/fgs"
)

func decodeCIoTHex(t *testing.T, s string) *fgsdec.NASMessage {
	t.Helper()

	raw, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}

	return fgsdec.DecodeNASMessage(raw)
}

func TestDecodeControlPlaneServiceRequest(t *testing.T) {
	msg := decodeCIoTHex(t, "7e004f10"+"6f030daabb"+"50022000"+"f1")

	if msg.GmmMessage == nil || msg.GmmMessage.ControlPlaneServiceRequest == nil {
		t.Fatalf("CONTROL PLANE SERVICE REQUEST not decoded: %+v", msg)
	}

	req := msg.GmmMessage.ControlPlaneServiceRequest

	if req.ControlPlaneServiceType.Value != int64(fgs.ControlPlaneServiceTypeMobileOriginating) || req.ControlPlaneServiceType.Unknown {
		t.Errorf("service type = %+v", req.ControlPlaneServiceType)
	}

	if req.NgKSI.Value != 1 {
		t.Errorf("ngKSI = %+v", req.NgKSI)
	}

	c := req.CIoTSmallDataContainer
	if c == nil || c.PDUSessionID == nil || *c.PDUSessionID != 5 || c.DDX == nil ||
		c.DDX.Value != int64(fgs.DDXNoFurtherData) || c.Data == nil || c.Data.Hex != "aabb" {
		t.Errorf("CIoT small data container = %+v", c)
	}

	if req.ReleaseAssistanceIndication == nil || req.ReleaseAssistanceIndication.Value != int64(fgs.DDXNoFurtherData) {
		t.Errorf("release assistance indication = %+v", req.ReleaseAssistanceIndication)
	}

	if len(req.PDUSessionStatus) == 0 || !req.PDUSessionStatus[4].Active || req.PDUSessionStatus[4].PDUSessionID != 5 {
		t.Errorf("PDU session status = %+v", req.PDUSessionStatus)
	}
}

func TestDecodeProtectedControlPlaneServiceRequestKeepsTheContainerOpaque(t *testing.T) {
	msg := decodeCIoTHex(t, "7e01"+"01020304"+"07"+"7e004f10"+"6f030daabb"+"f1")

	req := msg.GmmMessage.ControlPlaneServiceRequest
	if req == nil {
		t.Fatal("CONTROL PLANE SERVICE REQUEST not decoded")
	}

	c := req.CIoTSmallDataContainer
	if c == nil || c.Ciphered == nil || c.Ciphered.Hex != "0daabb" {
		t.Fatalf("CIoT small data container = %+v, want only the ciphered value", c)
	}

	if c.DataType != nil || c.DDX != nil || c.PDUSessionID != nil || c.Data != nil {
		t.Errorf("the ciphered CIoT small data container was decoded as plaintext: %+v", c)
	}
}

func TestDecodeControlPlaneServiceRequestPayloadContainer(t *testing.T) {
	msg := decodeCIoTHex(t, "7e004f21"+"88"+"7b0002dead"+"1201")

	req := msg.GmmMessage.ControlPlaneServiceRequest
	if req == nil {
		t.Fatal("CONTROL PLANE SERVICE REQUEST not decoded")
	}

	if req.PayloadContainerType == nil || req.PayloadContainerType.Label != "CIoT user data container" {
		t.Errorf("payload container type = %+v", req.PayloadContainerType)
	}

	if req.PayloadContainer == nil || req.PayloadContainer.RawHex != "dead" || req.PayloadContainer.Error != "" {
		t.Errorf("payload container = %+v", req.PayloadContainer)
	}

	if req.PDUSessionID == nil || *req.PDUSessionID != 1 {
		t.Errorf("PDU session ID = %v", req.PDUSessionID)
	}
}

func TestDecodeULNASTransportReleaseAssistanceIndication(t *testing.T) {
	msg := decodeCIoTHex(t, "7e0067080001011205f2")

	ul := msg.GmmMessage.ULNASTransport
	if ul == nil {
		t.Fatal("UL NAS TRANSPORT not decoded")
	}

	if ul.ReleaseAssistanceIndication == nil || ul.ReleaseAssistanceIndication.Value != int64(fgs.DDXSingleDownlinkTransmission) {
		t.Errorf("release assistance indication = %+v", ul.ReleaseAssistanceIndication)
	}

	if ul.PayloadContainer.Error != "" {
		t.Errorf("payload container error = %q", ul.PayloadContainer.Error)
	}
}
