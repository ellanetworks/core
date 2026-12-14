// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ue

import (
	"bytes"
	"testing"

	"github.com/ellanetworks/core/internal/tester/air"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

type initialNASCapture struct {
	nas   []byte
	cause ngap.RRCEstablishmentCause
}

func (c *initialNASCapture) SendUplinkNAS([]byte, int64, int64) error { return nil }

func (c *initialNASCapture) SendInitialUEMessage(pdu []byte, _ int64, _ []byte, cause ngap.RRCEstablishmentCause) error {
	c.nas, c.cause = pdu, cause

	return nil
}

func (c *initialNASCapture) RAT() air.RAT { return air.RATEUTRA }

func TestControlPlaneServiceRequestCiphersOnlyTheSmallDataContainer(t *testing.T) {
	sec := goldenUESecurity()
	sec.CipheringAlg = AlgCiphering128NEA2
	radio := &initialNASCapture{}
	u := &UE{UeSecurity: sec, Gnb: radio}
	count := sec.ULCount
	data := []byte("uplink user data")

	if err := u.SendControlPlaneServiceRequest(1, ControlPlaneServiceRequestOpts{
		PDUSessionID: 5,
		Data:         data,
		DDX:          fgs.DDXNoFurtherData,
	}); err != nil {
		t.Fatalf("send Control Plane Service Request: %v", err)
	}

	if u.UeSecurity.ULCount != count.Next() {
		t.Fatalf("uplink NAS COUNT %v, want %v", u.UeSecurity.ULCount, count.Next())
	}

	if radio.cause != ngap.RRCCauseMOData {
		t.Errorf("cause %d, want mo-Data", radio.cause)
	}

	sc := mustSecurityContext(t, nas.IntegrityAlgorithm(sec.IntegrityAlg), nas.CipheringAlgorithm(sec.CipheringAlg), sec.KnasInt, sec.KnasEnc)

	plain, sht, err := fgs.Unprotect(radio.nas, count, nas.DirectionUplink, sc)
	if err != nil {
		t.Fatalf("unprotect: %v", err)
	}

	if sht != fgs.SHTIntegrityProtected {
		t.Fatalf("security header type %s, want integrity protected", sht)
	}

	const headerLen = 4

	if plain[headerLen] != ieiCIoTSmallDataContainer {
		t.Fatalf("first IE %#x, want the CIoT small data container", plain[headerLen])
	}

	value := plain[headerLen+2 : headerLen+2+int(plain[headerLen+1])]
	if bytes.Contains(value, data) {
		t.Fatal("the CIoT small data container value was sent in clear")
	}

	deciphered, err := sc.Cipher(bytes.Clone(value), count, nas.Bearer3GPP, nas.DirectionUplink)
	if err != nil {
		t.Fatalf("decipher: %v", err)
	}

	c, err := fgs.ParseCIoTSmallDataContainer(deciphered)
	if err != nil {
		t.Fatalf("parse CIoT small data container: %v", err)
	}

	if c.DataType != fgs.CIoTSmallDataTypeControlPlaneUserData || c.PDUSessionID != 5 || c.DDX != fgs.DDXNoFurtherData || !bytes.Equal(c.Data, data) {
		t.Fatalf("container = %+v", c)
	}
}

func TestControlPlaneServiceRequestAnsweringAPage(t *testing.T) {
	radio := &initialNASCapture{}
	u := &UE{UeSecurity: goldenUESecurity(), Gnb: radio}

	if err := u.SendControlPlaneServiceRequest(1, ControlPlaneServiceRequestOpts{ServiceType: fgs.ControlPlaneServiceTypeMobileTerminating}); err != nil {
		t.Fatalf("send Control Plane Service Request: %v", err)
	}

	if radio.cause != ngap.RRCCauseMTAccess {
		t.Errorf("cause %d, want mt-Access", radio.cause)
	}

	spm, err := fgs.ParseSecurityProtectedMessage(radio.nas)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	req, err := fgs.ParseControlPlaneServiceRequest(spm.UnverifiedPayload)
	if err != nil {
		t.Fatalf("parse Control Plane Service Request: %v", err)
	}

	if req.ControlPlaneServiceType != fgs.ControlPlaneServiceTypeMobileTerminating || req.CIoTSmallDataContainer != nil {
		t.Fatalf("request = %+v", req)
	}
}

func TestRegistrationRequestAsksForControlPlaneCIoT(t *testing.T) {
	m, err := registrationRequestMessage(&RegistrationRequestOpts{
		IncludeCapability: true,
		UESecurity:        goldenUESecurity(),
		ControlPlaneCIoT:  true,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	if m.GMMCapability == nil || !m.GMMCapability.CPCIoT || !m.GMMCapability.N3Data {
		t.Errorf("5GMM capability = %+v, want CP CIoT and N3 data", m.GMMCapability)
	}

	if m.UpdateType5GS == nil || m.UpdateType5GS.PNBCIoT5GS != fgs.CIoTControlPlane {
		t.Errorf("5GS update type = %+v, want control plane CIoT preferred", m.UpdateType5GS)
	}
}
