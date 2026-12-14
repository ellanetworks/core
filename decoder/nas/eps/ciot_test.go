// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	"testing"

	"github.com/ellanetworks/core/nas/eps"
)

func TestDecodeControlPlaneServiceRequest(t *testing.T) {
	msg := decodeHex(t, "074d19"+"780005"+"5200eb0000"+"57022000"+"d1")

	req := msg.EMMMessage.ControlPlaneServiceRequest
	if req == nil {
		t.Fatalf("CONTROL PLANE SERVICE REQUEST not decoded: %+v", msg.EMMMessage)
	}

	if req.ControlPlaneServiceType.Value != int64(eps.ControlPlaneServiceTypeMobileTerminating) || !req.Active {
		t.Errorf("service type = %+v, active = %t", req.ControlPlaneServiceType, req.Active)
	}

	if req.ESMContainer == nil || req.ESMContainer.ESMDataTransport == nil {
		t.Fatalf("ESM container = %+v", req.ESMContainer)
	}

	if len(req.EPSBearerContextStatus) == 0 || !req.EPSBearerContextStatus[4].Active {
		t.Errorf("EPS bearer context status = %+v", req.EPSBearerContextStatus)
	}

	if req.DeviceProperties == nil || !*req.DeviceProperties {
		t.Errorf("device properties = %v", req.DeviceProperties)
	}
}

func TestDecodePartiallyCipheredControlPlaneServiceRequest(t *testing.T) {
	msg := decodeHex(t, "57"+"01020304"+"07"+"074d10"+"780008"+"5200eb0002aabbf1")

	if msg.Encrypted || msg.Error != "" {
		t.Fatalf("encrypted = %t, error = %q", msg.Encrypted, msg.Error)
	}

	req := msg.EMMMessage.ControlPlaneServiceRequest
	if req == nil || req.ESMMessageContainer == nil || req.ESMMessageContainer.Hex != "5200eb0002aabbf1" {
		t.Fatalf("CONTROL PLANE SERVICE REQUEST = %+v", req)
	}

	dt := req.ESMContainer.ESMDataTransport
	if dt == nil || dt.UserDataContainer == nil || dt.UserDataContainer.Hex != "aabb" {
		t.Fatalf("ESM DATA TRANSPORT = %+v", dt)
	}

	if dt.ReleaseAssistanceIndication == nil || dt.ReleaseAssistanceIndication.Value != int64(eps.DDXNoFurtherData) {
		t.Errorf("release assistance indication = %+v", dt.ReleaseAssistanceIndication)
	}
}

func TestDecodeActivateDefaultBearerControlPlaneOnly(t *testing.T) {
	in := &eps.ActivateDefaultEPSBearerContextRequest{
		EPSBearerIdentity: 5,
		AccessPointName:   eps.APN("iot"),
		ControlPlaneOnly:  true,
	}

	raw, err := in.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	msg := DecodeEPSNASMessage(raw)
	if msg.ESMMessage == nil || msg.ESMMessage.ActivateDefaultBearer == nil || !msg.ESMMessage.ActivateDefaultBearer.ControlPlaneOnly {
		t.Fatalf("control plane only indication not rendered: %+v", msg.ESMMessage)
	}
}

func TestNetworkFeatureSupportRendersCIoTBits(t *testing.T) {
	out := networkFeatureSupport(&eps.NetworkFeatureSupport{CPCIoT: true, UPCIoT: true, S1UData: true, HCCPCIoT: true})
	if !out.CPCIoT || !out.UPCIoT || !out.S1UData || !out.HCCPCIoT {
		t.Fatalf("network feature support = %+v", out)
	}
}
