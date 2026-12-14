// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
)

func nbIoTServiceRequest(t *testing.T, f connectedModeFixture) []byte {
	t.Helper()

	inner := &fgs.ServiceRequest{
		ServiceType:      fgs.ServiceTypeData,
		NgKSI:            nas.KeySetIdentifier{Value: 1},
		MobileIdentity:   serviceRequest5GSTMSI(),
		UplinkDataStatus: mustBitmap([]byte{0x00, 0x30}),
		PDUSessionStatus: mustBitmap([]byte{0x00, 0x30}),
	}

	innerBytes, err := inner.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	ciph, err := nas.CipherFor(f.algo)
	if err != nil {
		t.Fatal(err)
	}

	container, err := ciph.Apply(f.key, f.ue.ULCount(), nas.Bearer3GPP, nas.DirectionUplink, innerBytes)
	if err != nil {
		t.Fatal(err)
	}

	return encSR(t, &fgs.ServiceRequest{
		ServiceType:         fgs.ServiceTypeData,
		NgKSI:               nas.KeySetIdentifier{Value: 1},
		MobileIdentity:      serviceRequest5GSTMSI(),
		UplinkDataStatus:    mustBitmap([]byte{0x00, 0x30}),
		PDUSessionStatus:    mustBitmap([]byte{0x00, 0x30}),
		NASMessageContainer: container,
	})
}

func TestHandleServiceRequest_NBN1CapsUserPlaneResources(t *testing.T) {
	for _, tc := range []struct {
		name        string
		capability  fgs.GMMCapability
		wantSetup   int
		wantRefused bool
	}{
		{name: "multiple user-plane resources not supported", capability: fgs.GMMCapability{}, wantSetup: 1, wantRefused: true},
		{name: "multiple user-plane resources supported", capability: fgs.GMMCapability{Rest: []byte{0x00, 0x04}}, wantSetup: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := connectedModeUe(t, &fakeSmf{})

			snssai := models.Snssai{Sst: 1, Sd: "102030"}
			if err := f.ue.CreateSmContext(13, "testrefsecond", &snssai, "internet"); err != nil {
				t.Fatal(err)
			}

			capability := tc.capability
			f.ue.SetUECapabilities(&capability, nil)
			f.ue.SetNBIoTForTest(true)

			handleServiceRequest(t.Context(), f.amf, f.ue, nbIoTServiceRequest(t, f), true)

			if len(f.ngapSender.SentInitialContextSetupRequest) != 1 {
				t.Fatalf("initial context setup requests = %d, want 1", len(f.ngapSender.SentInitialContextSetupRequest))
			}

			ics := f.ngapSender.SentInitialContextSetupRequest[0]
			if len(ics.PDUSessionResourceSetup) != tc.wantSetup {
				t.Fatalf("PDU sessions set up = %d, want %d", len(ics.PDUSessionResourceSetup), tc.wantSetup)
			}

			plain := decipherGmm(t, f.ue, *ics.NASPDU, uint8(fgs.MsgServiceAccept))

			accept, err := fgs.ParseServiceAccept(plain)
			if err != nil {
				t.Fatal(err)
			}

			if refused := psiSet(accept.PDUSessionReactivationResult, 13); refused != tc.wantRefused {
				t.Fatalf("PDU session 13 refused %t, want %t", refused, tc.wantRefused)
			}

			if !tc.wantRefused {
				return
			}

			causes := accept.ReactivationResultErrorCause
			if len(causes) != 1 || causes[0].PDUSessionID != 13 || uint8(causes[0].Cause) != uint8(fgs.GMMCauseInsufficientUserPlaneResources) {
				t.Fatalf("reactivation result error causes %+v, want #92 for PDU session 13 (TS 24.501 §5.6.1.4.1)", causes)
			}
		})
	}
}
