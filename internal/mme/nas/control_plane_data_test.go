// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"bytes"
	"context"
	"testing"

	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

var testUplinkPacket = []byte{0x45, 0x00, 0x00, 0x14, 0x00, 0x00, 0x00, 0x00, 0x40, 0x01}

func controlPlaneUE(t *testing.T, m *mme.MME) (*mme.UeContext, *captureConn) {
	t.Helper()

	ue, cc := connectedBearerUE(t, m)
	testPDN(ue).ControlPlaneOnly = true
	ue.TransitionTo(context.Background(), mme.EMMRegistered)

	return ue, cc
}

func esmDataTransport(t *testing.T, rai *eps.DownlinkDataExpected) []byte {
	t.Helper()

	b, err := (&eps.ESMDataTransport{
		EPSBearerIdentity:           eps.EPSBearerIdentity(mme.DefaultERABID),
		UserDataContainer:           testUplinkPacket,
		ReleaseAssistanceIndication: rai,
	}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func sentProcedures(t *testing.T, cc *captureConn) []s1ap.ProcedureCode {
	t.Helper()

	cc.mu.Lock()
	defer cc.mu.Unlock()

	out := make([]s1ap.ProcedureCode, 0, len(cc.sent))

	for _, pdu := range cc.sent {
		msg, err := s1ap.Unmarshal(pdu)
		if err != nil {
			t.Fatalf("unmarshal: %v", err)
		}

		if im, ok := msg.(*s1ap.InitiatingMessage); ok {
			out = append(out, im.ProcedureCode)
		}
	}

	return out
}

func TestESMDataTransportForwardsUplinkData(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	sm := m.Session.(*fakeSessionManager)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), esmDataTransport(t, nil), true)

	if len(sm.uplinkData) != 1 || sm.uplinkData[0].ref != "ref-internet" || !bytes.Equal(sm.uplinkData[0].packet, testUplinkPacket) {
		t.Fatalf("uplink data = %+v, want the packet forwarded on ref-internet", sm.uplinkData)
	}

	if got := sentProcedures(t, cc); len(got) != 0 {
		t.Fatalf("sent %v, want nothing without release assistance", got)
	}
}

func TestESMDataTransportReleasesWhenNoFurtherDataIsExpected(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), esmDataTransport(t, new(eps.DDXNoFurtherData)), true)

	got := sentProcedures(t, cc)
	if len(got) != 1 || got[0] != s1ap.ProcUEContextRelease {
		t.Fatalf("sent %v, want a UE Context Release Command", got)
	}
}

func TestESMDataTransportIgnoresUserPlanePDNConnection(t *testing.T) {
	m := newTestMME(t)
	ue, _ := connectedBearerUE(t, m)
	sm := m.Session.(*fakeSessionManager)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), esmDataTransport(t, nil), true)

	if len(sm.uplinkData) != 0 {
		t.Fatalf("uplink data = %+v, want none for a PDN connection without control plane only indication", sm.uplinkData)
	}
}

func controlPlaneServiceRequest(t *testing.T, esm []byte) []byte {
	t.Helper()

	b, err := (&eps.ControlPlaneServiceRequest{ESMMessageContainer: esm}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func TestControlPlaneServiceRequestAcceptsAndForwardsData(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	sm := m.Session.(*fakeSessionManager)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, nil)), true)

	if _, err := eps.ParseServiceAccept(lastDownlinkESM(t, ue, cc)); err != nil {
		t.Fatalf("expected a Service Accept: %v", err)
	}

	if len(sm.boundControlPlane) != 1 || sm.boundControlPlane[0] != "ref-internet" {
		t.Fatalf("bound = %v, want the PDN connection bound to the control plane", sm.boundControlPlane)
	}

	if len(sm.uplinkData) != 1 || !bytes.Equal(sm.uplinkData[0].packet, testUplinkPacket) {
		t.Fatalf("uplink data = %+v, want the piggybacked packet forwarded", sm.uplinkData)
	}
}

func TestControlPlaneServiceRequestWithoutFurtherDataSkipsServiceAccept(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, new(eps.DDXNoFurtherData))), true)

	got := sentProcedures(t, cc)
	if len(got) != 2 || got[0] != s1ap.ProcConnectionEstablishmentIndication || got[1] != s1ap.ProcUEContextRelease {
		t.Fatalf("sent %v, want Connection Establishment Indication then UE Context Release Command", got)
	}
}

func TestControlPlaneServiceRequestRequiresIntegrity(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	sm := m.Session.(*fakeSessionManager)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, nil)), false)

	if len(sentProcedures(t, cc)) != 0 || len(sm.uplinkData) != 0 {
		t.Fatal("an unverified Control Plane Service Request was processed")
	}
}

func TestControlPlaneOnlyAttachAcceptSkipsInitialContextSetup(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)
	ue.SetCIoT(mme.CIoT{ControlPlane: true})

	sm := m.Session.(*fakeSessionManager)

	activateDefaultBearer(context.Background(), m, ue, ue.Conn())

	if !sm.lastRequest.ControlPlaneOnly {
		t.Fatal("the session was not requested as control plane only")
	}

	if got := sentProcedures(t, cc); len(got) != 1 || got[0] != s1ap.ProcDownlinkNASTransport {
		t.Fatalf("sent %v, want only a Downlink NAS Transport", got)
	}

	accept, err := eps.ParseAttachAccept(decodeProtectedDownlink(t, ue, cc.sent[0]))
	if err != nil {
		t.Fatalf("not an Attach Accept: %v", err)
	}

	if accept.NetworkFeatureSupport == nil || !accept.NetworkFeatureSupport.CPCIoT {
		t.Fatalf("network feature support = %+v, want control plane CIoT", accept.NetworkFeatureSupport)
	}

	activate, err := eps.ParseActivateDefaultEPSBearerContextRequest(accept.ESMMessageContainer)
	if err != nil {
		t.Fatal(err)
	}

	if !activate.ControlPlaneOnly {
		t.Fatal("the default bearer lacks the control plane only indication")
	}
}
