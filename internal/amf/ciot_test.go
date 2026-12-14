// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"bytes"
	"context"
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"go.opentelemetry.io/otel/trace"
)

func TestDecideCIoT(t *testing.T) {
	preferCP := &fgs.UpdateType5GS{PNBCIoT5GS: fgs.CIoTControlPlane}

	cases := []struct {
		name   string
		gmm    *fgs.GMMCapability
		update *fgs.UpdateType5GS
		eutra  bool
		want   CIoT
	}{
		{"no 5GMM capability", nil, nil, true, CIoT{N3Data: true}},
		{"no CIoT", &fgs.GMMCapability{N3Data: true}, nil, true, CIoT{N3Data: true}},
		{"control plane only device", &fgs.GMMCapability{CPCIoT: true}, nil, true, CIoT{ControlPlane: true}},
		{"N3 capable device preferring the control plane", &fgs.GMMCapability{CPCIoT: true, N3Data: true}, preferCP, true, CIoT{ControlPlane: true, N3Data: true}},
		{"N3 capable device without a preference", &fgs.GMMCapability{CPCIoT: true, N3Data: true}, nil, true, CIoT{N3Data: true}},
		{"preference without control plane support", &fgs.GMMCapability{N3Data: true}, preferCP, true, CIoT{N3Data: true}},
		{"control plane only device on NR", &fgs.GMMCapability{CPCIoT: true}, nil, false, CIoT{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideCIoT(tc.gmm, tc.update, tc.eutra); got != tc.want {
				t.Fatalf("DecideCIoT = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func newCipheringUE(t *testing.T) *UeContext {
	t.Helper()

	ue := newDecoderTestUE(t)
	ue.integrityAlg = nas.IntegrityAES
	ue.cipheringAlg = nas.CipheringAES
	ue.knasInt = [16]uint8{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	ue.knasEnc = [16]uint8{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}

	if err := ue.installSecurityContextLocked(); err != nil {
		t.Fatalf("install security context: %v", err)
	}

	ue.SetULCountForTest(0)

	return ue
}

func cipherUplink(t *testing.T, ue *UeContext, value []byte) []byte {
	t.Helper()

	cnt, err := ue.ulCount.Estimate(0)
	if err != nil {
		t.Fatal(err)
	}

	out, err := ue.sc.Cipher(bytes.Clone(value), cnt, nas.Bearer3GPP, nas.DirectionUplink)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(out, value) {
		t.Fatal("the test cipher left the value unchanged")
	}

	return out
}

func TestDecodeDeciphersCIoTSmallDataContainer(t *testing.T) {
	ue := newCipheringUE(t)

	container := &fgs.CIoTSmallDataContainer{
		DataType:     fgs.CIoTSmallDataTypeControlPlaneUserData,
		DDX:          fgs.DDXNoFurtherData,
		PDUSessionID: 1,
		Data:         []byte{0x45, 0x00, 0x00, 0x14},
	}

	value, err := container.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	plain, err := (&fgs.ControlPlaneServiceRequest{}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	ciphered := cipherUplink(t, ue, value)
	plain = append(plain, ieiCIoTSmallDataContainer, byte(len(ciphered)))
	plain = append(plain, ciphered...)

	res, err := DecodeNASMessage(ue, wrapIntegrityProtected(t, ue, plain, 0))
	if err != nil {
		t.Fatalf("DecodeNASMessage = %v", err)
	}

	req, err := fgs.ParseControlPlaneServiceRequest(res.Plain)
	if err != nil {
		t.Fatal(err)
	}

	got := req.CIoTSmallDataContainer
	if got == nil || got.PDUSessionID != 1 || got.DDX != fgs.DDXNoFurtherData || !bytes.Equal(got.Data, container.Data) {
		t.Fatalf("CIoT small data container = %+v, want the deciphered %+v", got, container)
	}
}

func TestDecodeDeciphersNASMessageContainerOfControlPlaneServiceRequest(t *testing.T) {
	ue := newCipheringUE(t)

	inner := &fgs.ControlPlaneServiceRequest{
		PayloadContainerType: new(fgs.PayloadContainerTypeCIoTUserData),
		PayloadContainer:     []byte{0x60, 0x00, 0x00, 0x00},
		PDUSessionID:         new(fgs.PDUSessionID(2)),
	}

	full, err := inner.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	outer, err := (&fgs.ControlPlaneServiceRequest{NASMessageContainer: cipherUplink(t, ue, full[4:])}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	res, err := DecodeNASMessage(ue, wrapIntegrityProtected(t, ue, outer, 0))
	if err != nil {
		t.Fatalf("DecodeNASMessage = %v", err)
	}

	req, err := fgs.ParseControlPlaneServiceRequest(res.Plain)
	if err != nil {
		t.Fatal(err)
	}

	if req.PDUSessionID == nil || *req.PDUSessionID != 2 || !bytes.Equal(req.PayloadContainer, inner.PayloadContainer) {
		t.Fatalf("decoded = %+v, want the non-cleartext IEs of %+v", req, inner)
	}
}

type reactivationRecordingSmf struct {
	*deregisterTestSmf
	released []string
}

func (s *reactivationRecordingSmf) ReleaseForReactivation(_ context.Context, ref string) error {
	s.released = append(s.released, ref)

	return nil
}

func TestUpdateCIoTFollowsExistingPDUSessions(t *testing.T) {
	preferN3 := &fgs.UpdateType5GS{PNBCIoT5GS: fgs.CIoTUserPlane}
	preferCP := &fgs.UpdateType5GS{PNBCIoT5GS: fgs.CIoTControlPlane}

	cases := []struct {
		name             string
		controlPlaneOnly *bool
		eutra            bool
		update           *fgs.UpdateType5GS
		wantControlPlane bool
	}{
		{"no PDU session, N3 preferred", nil, true, preferN3, false},
		{"no PDU session, control plane preferred", nil, true, preferCP, true},
		{"control plane only PDU session, N3 preferred", new(true), true, preferN3, true},
		{"N3 PDU session, control plane preferred", new(false), true, preferCP, false},
		{"control plane only PDU session on NR", new(true), false, preferCP, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ue := NewUeContext()
			ue.gmmCapability = &fgs.GMMCapability{CPCIoT: true, N3Data: true}

			if tc.eutra {
				ue.SetLocation(models.UserLocation{EutraLocation: &models.EutraLocation{}}, models.Tai{})
			}

			if tc.controlPlaneOnly != nil {
				ue.SmContextList[1] = &SmContext{Ref: "ref-1", ControlPlane: *tc.controlPlaneOnly}
			}

			ue.UpdateCIoT(tc.update)

			if got := ue.CIoT().ControlPlane; got != tc.wantControlPlane {
				t.Fatalf("control plane CIoT = %v, want %v", got, tc.wantControlPlane)
			}
		})
	}
}

func TestControlPlaneOnlySessionOnNRIsReleasedForReactivation(t *testing.T) {
	fake := &reactivationRecordingSmf{deregisterTestSmf: &deregisterTestSmf{}}
	a := New(nil, nil, nil)
	a.Session = fake

	ue := NewUeContext()
	ue.gmmCapability = &fgs.GMMCapability{CPCIoT: true, N3Data: true}
	ue.SmContextList[1] = &SmContext{Ref: "ref-cp", ControlPlane: true}
	ue.SmContextList[2] = &SmContext{Ref: "ref-n3"}

	ue.UpdateCIoT(&fgs.UpdateType5GS{PNBCIoT5GS: fgs.CIoTControlPlane})
	a.ReleaseInapplicableControlPlaneSessions(t.Context(), ue)

	if len(fake.released) != 1 || fake.released[0] != "ref-cp" {
		t.Fatalf("released = %v, want [ref-cp]", fake.released)
	}
}

func TestAbandonedPageForControlPlaneDataDiscardsTheBufferedData(t *testing.T) {
	fake := &deregisterTestSmf{}
	a := New(nil, nil, nil)
	a.Session = fake

	ue := NewUeContext()
	ue.SmContextList[1] = &SmContext{Ref: "ref-1", ControlPlane: true}
	ue.SmContextList[2] = &SmContext{Ref: "ref-2", ControlPlane: true}

	if _, err := ue.beginPaging(t.Context(), &MTRequest{Req: models.N1N2MessageTransferRequest{N1Class: models.N1ClassSM, PduSessionID: 1}, Signalling: true}); err != nil {
		t.Fatal(err)
	}

	a.abandonPaging(trace.SpanContext{}, ue, ue.paging.attempt)

	if len(fake.failedSessions) != 1 || fake.failedSessions[0] != 1 {
		t.Fatalf("transfer failures for PDU sessions %v, want [1]", fake.failedSessions)
	}
}
