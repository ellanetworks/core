// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"fmt"
	"testing"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

type transientCredStore struct{ err error }

func (s transientCredStore) AdvanceSequenceNumber(_ context.Context, _, _, _ string) (*udm.AdvancedCredentials, error) {
	return nil, s.err
}

func TestAttachTransientCredentialFailureReleasesWithoutRejecting(t *testing.T) {
	store := transientCredStore{err: fmt.Errorf("advance sqn: %w", db.ErrProposeTimeout)}

	m := mme.New(udm.New(store, noopKeyResolver), fakeBearerStore{}, &fakeSessionManager{})
	m.NAS = &nasHandler{m: m}

	cc := &captureConn{}
	ue := newAttachUe(m, cc, 7)

	esm, err := (&eps.PDNConnectivityRequest{PTI: 1, RequestType: 1, PDNType: 1}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	attach := &eps.AttachRequest{
		EPSAttachType:       eps.AttachTypeEPS,
		NASKeySetIdentifier: nas.KeySetIdentifier{Value: 7},
		EPSMobileIdentity:   eps.IMSIIdentity(eps.IMSI(testSubscriber.IMSI)),
		UENetworkCapability: eps.UENetworkCapability{EEA: 0xf0, EIA: 0x70},
		ESMMessageContainer: esm,
	}

	b, err := attach.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	HandleNAS(context.Background(), m, ue.Conn(), b)

	if len(cc.sent) != 1 {
		t.Fatalf("expected only a UE Context Release Command, got %d S1AP messages", len(cc.sent))
	}

	parseUEContextReleaseCommand(t, cc.sent[0])
}

// TS 24.301 §5.5.1.2.5
func TestAttachTrackingAreaNotAllowed(t *testing.T) {
	m := newTestMME(t)
	cc := &captureConn{}
	ue := newAttachUe(m, cc, 7)

	ue.Conn().ServingTAI = s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 2}

	esm, err := (&eps.PDNConnectivityRequest{PTI: 1, RequestType: 1, PDNType: 1}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	attach := &eps.AttachRequest{
		EPSAttachType:       eps.AttachTypeEPS,
		NASKeySetIdentifier: nas.KeySetIdentifier{Value: 7},
		EPSMobileIdentity:   eps.IMSIIdentity(eps.IMSI(testSubscriber.IMSI)),
		UENetworkCapability: eps.UENetworkCapability{EEA: 0xf0, EIA: 0x70},
		ESMMessageContainer: esm,
	}

	b, err := attach.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	HandleNAS(context.Background(), m, ue.Conn(), b)

	if len(cc.sent) != 2 {
		t.Fatalf("expected Attach Reject + Release Command, got %d S1AP messages", len(cc.sent))
	}

	rej, err := eps.ParseAttachReject(decodeDownlinkNAS(t, cc.sent[0]))
	if err != nil {
		t.Fatalf("not an Attach Reject: %v", err)
	}

	if rej.Cause != eps.EMMCauseTrackingAreaNotAllowed {
		t.Fatalf("Attach Reject cause = %d, want %d", rej.Cause, eps.EMMCauseTrackingAreaNotAllowed)
	}

	parseUEContextReleaseCommand(t, cc.sent[1])
}

// TS 24.301 §5.5.1.2.7
func TestAttachProtocolError(t *testing.T) {
	for _, tc := range []struct {
		name string
		nas  []byte
	}{
		{name: "header only", nas: []byte{0x07, 0x41}},
		{name: "malformed mandatory IE", nas: []byte{0x07, 0x41, 0xff, 0xff, 0xff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestMME(t)
			cc := &captureConn{}
			ue := newAttachUe(m, cc, 7)

			HandleNAS(context.Background(), m, ue.Conn(), tc.nas)

			if len(cc.sent) != 2 {
				t.Fatalf("expected Attach Reject + Release Command, got %d S1AP messages", len(cc.sent))
			}

			rej, err := eps.ParseAttachReject(decodeDownlinkNAS(t, cc.sent[0]))
			if err != nil {
				t.Fatalf("not an Attach Reject: %v", err)
			}

			if rej.Cause != eps.EMMCauseInvalidMandatoryInformation {
				t.Fatalf("Attach Reject cause = %d, want %d", rej.Cause, eps.EMMCauseInvalidMandatoryInformation)
			}

			parseUEContextReleaseCommand(t, cc.sent[1])
		})
	}
}

func TestAttachUnknownIMSI(t *testing.T) {
	m := newTestMME(t)
	cc := &captureConn{}
	ue := newAttachUe(m, cc, 7)

	esm, err := (&eps.PDNConnectivityRequest{PTI: 1, RequestType: 1, PDNType: 1}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	attach := &eps.AttachRequest{
		EPSAttachType:       eps.AttachTypeEPS,
		NASKeySetIdentifier: nas.KeySetIdentifier{Value: 7},
		EPSMobileIdentity:   eps.IMSIIdentity(eps.IMSI("001010000000999")),
		UENetworkCapability: eps.UENetworkCapability{EEA: 0xf0, EIA: 0x70},
		ESMMessageContainer: esm,
	}

	b, err := attach.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	HandleNAS(context.Background(), m, ue.Conn(), b)

	if len(cc.sent) != 2 {
		t.Fatalf("expected Attach Reject + Release Command, got %d S1AP messages", len(cc.sent))
	}

	rej, err := eps.ParseAttachReject(decodeDownlinkNAS(t, cc.sent[0]))
	if err != nil {
		t.Fatalf("not an Attach Reject: %v", err)
	}

	if rej.Cause != eps.EMMCauseIllegalUE {
		t.Fatalf("Attach Reject cause = %d, want %d", rej.Cause, eps.EMMCauseIllegalUE)
	}

	wantT3402, err := nas.GPRSTimer2FromDuration(mme.T3402Backoff)
	if err != nil {
		t.Fatal(err)
	}

	if rej.T3402 == nil || *rej.T3402 != wantT3402 {
		t.Fatalf("Attach Reject T3402 = %v, want %v (12 min)", rej.T3402, wantT3402)
	}

	parseUEContextReleaseCommand(t, cc.sent[1])
}

func TestEmergencyAttachRejected(t *testing.T) {
	m := newTestMME(t)
	cc := &captureConn{}
	ue := newAttachUe(m, cc, 7)

	esm, err := (&eps.PDNConnectivityRequest{PTI: 1, RequestType: eps.RequestTypeEmergency, PDNType: 1}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	attach := &eps.AttachRequest{
		EPSAttachType:       eps.AttachTypeEPSEmergency,
		NASKeySetIdentifier: nas.KeySetIdentifier{Value: 7},
		EPSMobileIdentity:   eps.IMSIIdentity(eps.IMSI(testSubscriber.IMSI)),
		UENetworkCapability: eps.UENetworkCapability{EEA: 0xf0, EIA: 0x70},
		ESMMessageContainer: esm,
	}

	b, err := attach.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	HandleNAS(context.Background(), m, ue.Conn(), b)

	if len(cc.sent) == 0 {
		t.Fatal("no answer to the emergency attach")
	}

	rej, err := eps.ParseAttachReject(decodeDownlinkNAS(t, cc.sent[0]))
	if err != nil {
		t.Fatalf("not an Attach Reject: %v", err)
	}

	if rej.Cause != eps.EMMCauseNoSuitableCellsInTrackingArea {
		t.Fatalf("Attach Reject cause = %d, want #15", rej.Cause)
	}
}
