// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"bytes"
	"context"
	"testing"

	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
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
	ue, cc := connectedBearerUE(t, m)
	sm := m.Session.(*fakeSessionManager)
	sent := len(cc.sent)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), esmDataTransport(t, nil), true)

	if len(sm.uplinkData) != 0 {
		t.Fatalf("uplink data = %+v, want none for a PDN connection without control plane only indication", sm.uplinkData)
	}

	if len(cc.sent) != sent {
		t.Fatalf("sent %d messages, want the data discarded without an ESM Status for an existing EPS bearer", len(cc.sent)-sent)
	}
}

func TestESMDataTransportForUnknownEPSBearerGetsESMStatus(t *testing.T) {
	m := newTestMME(t)
	ue, cc := connectedBearerUE(t, m)
	m.DropPDN(ue, mme.DefaultERABID)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), esmDataTransport(t, nil), true)

	status, err := eps.ParseESMStatus(lastDownlinkESM(t, ue, cc))
	if err != nil {
		t.Fatalf("expected an ESM Status: %v", err)
	}

	if status.Cause != eps.ESMCauseInvalidEPSBearerIdentity || status.EPSBearerIdentity != eps.EPSBearerIdentity(mme.DefaultERABID) {
		t.Fatalf("ESM Status = %+v, want cause #43 for EBI %d", status, mme.DefaultERABID)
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
	for _, serviceType := range []eps.ControlPlaneServiceType{eps.ControlPlaneServiceTypeMobileOriginating, 2, 7} {
		t.Run(serviceType.String(), func(t *testing.T) {
			m := newTestMME(t)
			ue, cc := controlPlaneUE(t, m)

			req, err := (&eps.ControlPlaneServiceRequest{
				ControlPlaneServiceType: serviceType,
				ESMMessageContainer:     esmDataTransport(t, new(eps.DDXNoFurtherData)),
			}).MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}

			HandleEmmMessage(context.Background(), m, ue, ue.Conn(), req, true)

			got := sentProcedures(t, cc)
			if len(got) != 2 || got[0] != s1ap.ProcConnectionEstablishmentIndication || got[1] != s1ap.ProcUEContextRelease {
				t.Fatalf("sent %v, want Connection Establishment Indication then UE Context Release Command", got)
			}
		})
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

func TestESMDataTransportKeepsTheConnectionWhileDownlinkIsPending(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	m.RegisterUEForTest(ue, "001010000000001")

	m.ReleaseUEContext(context.Background(), ue, ue.Conn(), mme.CauseNASNormalRelease)

	if err := m.DeliverDownlinkData(context.Background(), "001010000000001", mme.DefaultERABID, testUplinkPacket); err != nil {
		t.Fatalf("DeliverDownlinkData = %v", err)
	}

	if !m.DownlinkPending(ue) {
		t.Fatal("downlink data for a connection being released was not buffered")
	}

	for _, pc := range sentProcedures(t, cc) {
		if pc == s1ap.ProcDownlinkNASTransport {
			t.Fatal("downlink data was sent on a connection being released")
		}
	}
}

func TestMobileTerminatingControlPlaneServiceRequestIsNotReleased(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)

	req, err := (&eps.ControlPlaneServiceRequest{
		ControlPlaneServiceType: eps.ControlPlaneServiceTypeMobileTerminating,
		ESMMessageContainer:     esmDataTransport(t, new(eps.DDXNoFurtherData)),
	}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), req, true)

	for _, pc := range sentProcedures(t, cc) {
		if pc == s1ap.ProcUEContextRelease || pc == s1ap.ProcConnectionEstablishmentIndication {
			t.Fatalf("sent %v, want the connection kept for the paged downlink data", sentProcedures(t, cc))
		}
	}

	if _, err := eps.ParseServiceAccept(lastDownlinkESM(t, ue, cc)); err != nil {
		t.Fatalf("expected a Service Accept: %v", err)
	}
}

func controlPlaneTAU(t *testing.T, ue *mme.UeContext, active bool, aut *eps.AdditionalUpdateType) []byte {
	t.Helper()

	return protectUplink(t, ue, controlPlaneTAURequest(t, ue, active, aut))
}

func protectUplink(t *testing.T, ue *mme.UeContext, req *eps.TrackingAreaUpdateRequest) []byte {
	t.Helper()

	b, err := req.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	wire, err := eps.Protect(b, eps.SHTIntegrityProtectedCiphered, nas.MakeCount(0, uint8(ue.ULCount())), nas.DirectionUplink, mustSecurityContext(t, ue.EIA(), ue.EEA(), ue.KnasIntForTest(), ue.KnasEncForTest()))
	if err != nil {
		t.Fatal(err)
	}

	return wire
}

func controlPlaneTAURequest(t *testing.T, ue *mme.UeContext, active bool, aut *eps.AdditionalUpdateType) *eps.TrackingAreaUpdateRequest {
	t.Helper()

	plain := []byte{0x07, byte(eps.MsgTrackingAreaUpdateRequest), 0x00}
	plain = append(plain, tauOldGUTI...)

	req, err := eps.ParseTrackingAreaUpdateRequest(plain)
	if err != nil {
		t.Fatal(err)
	}

	netCap := ue.UeNetCap()
	netCap.HasUMTS = true
	netCap.Rest = []byte{0x00, 0x04}
	req.UENetworkCapability = &netCap
	req.ActiveFlag = active
	req.AdditionalUpdateType = aut

	return req
}

func TestTrackingAreaUpdateDecidesControlPlaneCIoT(t *testing.T) {
	m := newTestMME(t)
	ue, cc := connectedBearerUE(t, m)
	testPDN(ue).ControlPlaneOnly = true

	HandleNAS(context.Background(), m, ue.Conn(), controlPlaneTAU(t, ue, false, &eps.AdditionalUpdateType{PNBCIoT: eps.CIoTControlPlane}))

	if !ue.CIoT().ControlPlane {
		t.Fatal("control plane CIoT was not accepted in the Tracking Area Update")
	}

	accept, err := eps.ParseTrackingAreaUpdateAccept(decodeProtectedDownlink(t, ue, cc.sent[len(cc.sent)-1]))
	if err != nil {
		t.Fatalf("expected a Tracking Area Update Accept: %v", err)
	}

	if accept.NetworkFeatureSupport == nil || !accept.NetworkFeatureSupport.CPCIoT {
		t.Fatalf("network feature support = %+v, want control plane CIoT", accept.NetworkFeatureSupport)
	}
}

func TestPeriodicTrackingAreaUpdateKeepsControlPlaneCIoT(t *testing.T) {
	m := newTestMME(t)
	ue, cc := connectedBearerUE(t, m)
	testPDN(ue).ControlPlaneOnly = true
	ue.SetCIoT(mme.CIoT{ControlPlane: true, S1UData: true})

	req := controlPlaneTAURequest(t, ue, false, nil)
	req.UENetworkCapability.Rest = []byte{0x00, 0x14}
	req.EPSUpdateType = eps.EPSUpdateTypePeriodic

	HandleNAS(context.Background(), m, ue.Conn(), protectUplink(t, ue, req))

	if !ue.CIoT().ControlPlane {
		t.Fatal("a periodic Tracking Area Update withdrew control plane CIoT")
	}

	accept, err := eps.ParseTrackingAreaUpdateAccept(decodeProtectedDownlink(t, ue, cc.sent[len(cc.sent)-1]))
	if err != nil {
		t.Fatalf("expected a Tracking Area Update Accept: %v", err)
	}

	if accept.NetworkFeatureSupport == nil || !accept.NetworkFeatureSupport.CPCIoT {
		t.Fatalf("network feature support = %+v, want control plane CIoT", accept.NetworkFeatureSupport)
	}
}

func TestTrackingAreaUpdateKeepsTheConnectionForControlPlaneCIoT(t *testing.T) {
	cases := []struct {
		name   string
		active bool
		aut    *eps.AdditionalUpdateType
	}{
		{"active flag", true, &eps.AdditionalUpdateType{PNBCIoT: eps.CIoTControlPlane}},
		{"signalling active flag", false, &eps.AdditionalUpdateType{PNBCIoT: eps.CIoTControlPlane, SAF: true}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestMME(t)
			ue, cc := connectedBearerUE(t, m)
			testPDN(ue).ControlPlaneOnly = true

			HandleNAS(context.Background(), m, ue.Conn(), controlPlaneTAU(t, ue, tc.active, tc.aut))

			if len(cc.sent) == 0 {
				t.Fatal("no Tracking Area Update Accept")
			}

			if _, err := eps.ParseTrackingAreaUpdateAccept(decodeProtectedDownlink(t, ue, cc.sent[len(cc.sent)-1])); err != nil {
				t.Fatalf("expected a Tracking Area Update Accept: %v", err)
			}

			if ue.Conn().TauReleaseOnComplete {
				t.Fatal("the NAS signalling connection would be released after the Tracking Area Update")
			}
		})
	}
}

func TestDownlinkNotificationForConnectedControlPlaneUEResumesData(t *testing.T) {
	m := newTestMME(t)
	ue, _ := controlPlaneUE(t, m)
	m.RegisterUEForTest(ue, "001010000000001")

	sm := m.Session.(*fakeSessionManager)

	if err := m.NotifyDownlinkData(context.Background(), "001010000000001", mme.DefaultERABID, models.DownlinkDataArrived); err != nil {
		t.Fatalf("NotifyDownlinkData = %v", err)
	}

	if len(sm.boundControlPlane) != 1 || sm.boundControlPlane[0] != "ref-internet" {
		t.Fatalf("bound = %v, want the buffered data released to the control plane", sm.boundControlPlane)
	}
}

func TestControlPlaneServiceRequestAnsweringAPageIsNotReleased(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	ue.SetPagedBearerForTest(mme.DefaultERABID)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, new(eps.DDXNoFurtherData))), true)

	for _, pc := range sentProcedures(t, cc) {
		if pc == s1ap.ProcUEContextRelease {
			t.Fatalf("sent %v, want the connection kept for the paged downlink data", sentProcedures(t, cc))
		}
	}

	if ue.PagingPending() != nil {
		t.Fatal("the page for control plane data is still pending after the Control Plane Service Request")
	}
}

func sentInitiating(t *testing.T, cc *captureConn, proc s1ap.ProcedureCode) [][]byte {
	t.Helper()

	cc.mu.Lock()
	defer cc.mu.Unlock()

	var out [][]byte

	for _, pdu := range cc.sent {
		msg, err := s1ap.Unmarshal(pdu)
		if err != nil {
			t.Fatalf("unmarshal: %v", err)
		}

		if im, ok := msg.(*s1ap.InitiatingMessage); ok && im.ProcedureCode == proc {
			out = append(out, im.Value)
		}
	}

	return out
}

func TestEarlyDataReleaseCarriesEndIndicationAndRadioCapability(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	ue.Conn().EDTSession = true
	ue.StoreRadioCapability([]byte{0x01, 0x02}, nil)

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, new(eps.DDXNoFurtherData))), true)

	ceis := sentInitiating(t, cc, s1ap.ProcConnectionEstablishmentIndication)
	if len(ceis) != 1 {
		t.Fatalf("Connection Establishment Indications sent = %d, want 1", len(ceis))
	}

	cei, err := s1ap.ParseConnectionEstablishmentIndication(ceis[0])
	if err != nil {
		t.Fatal(err)
	}

	if cei.EndIndication == nil || *cei.EndIndication != s1ap.EndIndicationNoFurtherData {
		t.Fatalf("End Indication = %v, want no further data", cei.EndIndication)
	}

	if cei.UERadioCapability == nil || !bytes.Equal(*cei.UERadioCapability, []byte{0x01, 0x02}) {
		t.Fatalf("UE Radio Capability = %v, want the stored capability", cei.UERadioCapability)
	}
}

func TestEarlyDataSingleDownlinkCarriesEndIndication(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	m.RegisterUEForTest(ue, "001010000000001")
	ue.Conn().EDTSession = true

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, new(eps.DDXSingleDownlinkTransmission))), true)

	sent := len(sentInitiating(t, cc, s1ap.ProcDownlinkNASTransport))

	if err := m.DeliverDownlinkData(context.Background(), "001010000000001", mme.DefaultERABID, testUplinkPacket); err != nil {
		t.Fatalf("DeliverDownlinkData = %v", err)
	}

	dls := sentInitiating(t, cc, s1ap.ProcDownlinkNASTransport)
	if len(dls) != sent+1 {
		t.Fatalf("Downlink NAS Transports sent = %d, want the downlink data", len(dls)-sent)
	}

	dl, err := s1ap.ParseDownlinkNASTransport(dls[len(dls)-1])
	if err != nil {
		t.Fatal(err)
	}

	if dl.EndIndication == nil || *dl.EndIndication != s1ap.EndIndicationNoFurtherData {
		t.Fatalf("End Indication = %v, want no further data on the single expected downlink", dl.EndIndication)
	}
}

func TestBufferedDownlinkForAReleasedPDNConnectionIsNotDelivered(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	m.RegisterUEForTest(ue, "001010000000001")
	conn := ue.Conn()

	m.ReleaseUEContext(context.Background(), ue, conn, mme.CauseNASNormalRelease)

	if err := m.DeliverDownlinkData(context.Background(), "001010000000001", mme.DefaultERABID, testUplinkPacket); err != nil {
		t.Fatalf("DeliverDownlinkData = %v", err)
	}

	m.DropPDN(ue, mme.DefaultERABID)
	m.DeliverBufferedControlPlaneData(context.Background(), ue, conn)

	for _, pc := range sentProcedures(t, cc) {
		if pc == s1ap.ProcDownlinkNASTransport {
			t.Fatal("data buffered for a released PDN connection was delivered")
		}
	}
}

func TestSingleDownlinkAnsweredBeforeTheUplinkReturnsStillReleases(t *testing.T) {
	m := newTestMME(t)
	ue, cc := controlPlaneUE(t, m)
	m.RegisterUEForTest(ue, "001010000000001")

	m.Session.(*fakeSessionManager).onUplink = func() {
		if err := m.DeliverDownlinkData(context.Background(), "001010000000001", mme.DefaultERABID, testUplinkPacket); err != nil {
			t.Errorf("DeliverDownlinkData = %v", err)
		}
	}

	HandleEmmMessage(context.Background(), m, ue, ue.Conn(), controlPlaneServiceRequest(t, esmDataTransport(t, new(eps.DDXSingleDownlinkTransmission))), true)

	if len(sentInitiating(t, cc, s1ap.ProcUEContextRelease)) != 1 {
		t.Fatal("the connection was not released after the single downlink transmission")
	}
}
