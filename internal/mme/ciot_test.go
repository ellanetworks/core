// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"bytes"
	"testing"

	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
)

func ciotCapability(cp, s1u bool) eps.UENetworkCapability {
	var octet byte
	if cp {
		octet |= 1 << 2
	}

	if s1u {
		octet |= 1 << 4
	}

	return eps.UENetworkCapability{Rest: []byte{0x00, octet}}
}

func TestDecideCIoT(t *testing.T) {
	preferCP := &eps.AdditionalUpdateType{PNBCIoT: eps.CIoTControlPlane}

	cases := []struct {
		name string
		cap  eps.UENetworkCapability
		aut  *eps.AdditionalUpdateType
		want CIoT
	}{
		{"no CIoT", ciotCapability(false, true), nil, CIoT{S1UData: true}},
		{"control plane only device", ciotCapability(true, false), nil, CIoT{ControlPlane: true}},
		{"S1-U capable device preferring the control plane", ciotCapability(true, true), preferCP, CIoT{ControlPlane: true, S1UData: true}},
		{"S1-U capable device without a preference", ciotCapability(true, true), nil, CIoT{S1UData: true}},
		{"preference without control plane support", ciotCapability(false, true), preferCP, CIoT{S1UData: true}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideCIoT(tc.cap, tc.aut); got != tc.want {
				t.Fatalf("DecideCIoT = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNetworkFeatureSupportAdvertisesAcceptedCIoT(t *testing.T) {
	m := newTestMME(t)

	nfs := m.NetworkFeatureSupport(eps.UENetworkCapability{}, CIoT{ControlPlane: true, S1UData: true}, false, false)
	if !nfs.CPCIoT || !nfs.S1UData || nfs.UPCIoT {
		t.Fatalf("NFS = %+v, want CP CIoT and S1-U data without UP CIoT", nfs)
	}

	if nfs := m.NetworkFeatureSupport(eps.UENetworkCapability{}, CIoT{}, false, false); nfs.CPCIoT || nfs.S1UData {
		t.Fatalf("NFS = %+v, want no CIoT bits for a UE without CIoT", nfs)
	}
}

func TestAcceptUplinkDeciphersControlPlaneServiceRequestContainer(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	esm, err := (&eps.ESMDataTransport{EPSBearerIdentity: 5, UserDataContainer: []byte{0x45, 0x00, 0x00, 0x14}}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	sc := mustSecurityContext(t, ue.EIA(), ue.EEA(), ue.KnasIntForTest(), ue.KnasEncForTest())
	count := nas.MakeCount(0, 0)

	ciphered, err := sc.Cipher(bytes.Clone(esm), count, nas.BearerEPS, nas.DirectionUplink)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(ciphered, esm) {
		t.Fatal("the test cipher left the container unchanged")
	}

	plain, err := (&eps.ControlPlaneServiceRequest{ESMMessageContainer: ciphered}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	res, err := DecodeNASMessage(ue, uplinkOn(t, ue, plain, eps.SHTIntegrityProtected))
	if err != nil {
		t.Fatalf("DecodeNASMessage = %v", err)
	}

	req, err := eps.ParseControlPlaneServiceRequest(res.Plain)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(req.ESMMessageContainer, esm) {
		t.Fatalf("ESM message container = %x, want the deciphered %x", req.ESMMessageContainer, esm)
	}
}

func TestDecodeDiscardsFullyCipheredControlPlaneServiceRequestWithContainer(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	esm, err := (&eps.ESMDataTransport{EPSBearerIdentity: 5, UserDataContainer: []byte{0x45, 0x00, 0x00, 0x14}}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	plain, err := (&eps.ControlPlaneServiceRequest{ESMMessageContainer: esm}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	if res, err := DecodeNASMessage(ue, uplinkOn(t, ue, plain, eps.SHTIntegrityProtectedCiphered)); err == nil {
		t.Fatalf("DecodeNASMessage = %+v, want the request discarded", res)
	}
}
