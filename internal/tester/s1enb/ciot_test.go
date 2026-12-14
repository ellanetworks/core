// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"bytes"
	"testing"

	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
)

func TestControlPlaneServiceRequestCiphersOnlyTheESMContainer(t *testing.T) {
	sc := mustSecurityContext(t, nas.IntegritySNOW3G, nas.CipheringSNOW3G,
		nas.IntegrityKey{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		nas.CipherKey{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1})
	ue := &UE{sc: sc, ulCount: 4, eksi: 2}
	count := nas.MakeCount(0, 4)
	data := []byte("uplink user data")
	rai := eps.DDXNoFurtherData

	wire, err := ue.buildControlPlaneServiceRequest(eps.ControlPlaneServiceTypeMobileOriginating,
		ControlPlaneServiceRequestOpts{EBI: 5, Data: data, RAI: &rai})
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	if ue.ulCount != 5 {
		t.Fatalf("uplink NAS COUNT %d, want 5", ue.ulCount)
	}

	plain, sht, err := eps.Unprotect(wire, count, nas.DirectionUplink, sc)
	if err != nil {
		t.Fatalf("unprotect: %v", err)
	}

	if sht != eps.SHTIntegrityProtectedPartiallyCiphered {
		t.Fatalf("security header type %s, want integrity protected and partially ciphered", sht)
	}

	req, err := eps.ParseControlPlaneServiceRequest(plain)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if req.NASKeySetIdentifier.Value != 2 || req.Active {
		t.Fatalf("request = %+v", req)
	}

	if bytes.Contains(req.ESMMessageContainer, data) {
		t.Fatal("the ESM message container was sent in clear")
	}

	deciphered, err := sc.Cipher(bytes.Clone(req.ESMMessageContainer), count, nas.BearerEPS, nas.DirectionUplink)
	if err != nil {
		t.Fatalf("decipher: %v", err)
	}

	dt, err := eps.ParseESMDataTransport(deciphered)
	if err != nil {
		t.Fatalf("parse ESM Data Transport: %v", err)
	}

	if dt.EPSBearerIdentity != 5 || !bytes.Equal(dt.UserDataContainer, data) || dt.ReleaseAssistanceIndication == nil || *dt.ReleaseAssistanceIndication != rai {
		t.Fatalf("ESM Data Transport = %+v", dt)
	}
}

func TestControlPlaneCIoTAttachRequest(t *testing.T) {
	ue := &UE{IMSI: "001010000000001", pdnType: eps.PDNTypeIPv4, pti: 1}
	ue.RequestControlPlaneCIoT()

	attach, err := ue.attachRequest()
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	c := attach.UENetworkCapability
	if !c.SupportsCPCIoT() || !c.SupportsS1UData() {
		t.Errorf("UE network capability %s: CP CIoT %t, S1-U data %t, want both", c, c.SupportsCPCIoT(), c.SupportsS1UData())
	}

	if attach.AdditionalUpdateType == nil || attach.AdditionalUpdateType.PNBCIoT != eps.CIoTControlPlane {
		t.Errorf("additional update type = %+v, want control plane CIoT preferred", attach.AdditionalUpdateType)
	}
}
