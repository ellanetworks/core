// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"bytes"
	"context"
	"testing"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

var testCIoTPacket = []byte{0x45, 0x00, 0x00, 0x14, 0x00, 0x00}

func controlPlaneAMFUE(t *testing.T) (*amf.AMF, *amf.UeContext, *fakeNGAPSender, *fakeSmf) {
	t.Helper()

	amfInstance, ue, ngapSender, _, _ := standaloneBufferUE(t)
	ue.SetCIoT(amf.CIoT{ControlPlane: true})

	if err := ue.CreateSmContext(1, "ref-1", &models.Snssai{Sst: 1}, "internet"); err != nil {
		t.Fatal(err)
	}

	smf, ok := amfInstance.Session.(*fakeSmf)
	if !ok {
		t.Fatalf("session manager is %T, want *fakeSmf", amfInstance.Session)
	}

	return amfInstance, ue, ngapSender, smf
}

func smallDataRequest(ddx fgs.DownlinkDataExpected) *fgs.ControlPlaneServiceRequest {
	return &fgs.ControlPlaneServiceRequest{
		ControlPlaneServiceType: fgs.ControlPlaneServiceTypeMobileOriginating,
		CIoTSmallDataContainer: &fgs.CIoTSmallDataContainer{
			DataType:     fgs.CIoTSmallDataTypeControlPlaneUserData,
			DDX:          ddx,
			PDUSessionID: 1,
			Data:         testCIoTPacket,
		},
	}
}

func TestControlPlaneServiceRequestAcceptsAndForwardsSmallData(t *testing.T) {
	amfInstance, ue, ngapSender, smf := controlPlaneAMFUE(t)

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, smallDataRequest(fgs.DDXNoInformation), true)

	if len(ngapSender.SentDownlinkNASTransport) != 1 {
		t.Fatalf("DL NAS Transports sent = %d, want 1", len(ngapSender.SentDownlinkNASTransport))
	}

	decipherGmm(t, ue, ngapSender.SentDownlinkNASTransport[0].NASPDU, uint8(fgs.MsgServiceAccept))

	if len(smf.BoundControlPlane) != 1 || smf.BoundControlPlane[0] != "ref-1" {
		t.Fatalf("bound = %v, want ref-1 bound to the control plane", smf.BoundControlPlane)
	}

	if len(smf.UplinkData) != 1 || smf.UplinkData[0].Ref != "ref-1" || !bytes.Equal(smf.UplinkData[0].Packet, testCIoTPacket) {
		t.Fatalf("uplink data = %+v, want the packet forwarded on ref-1", smf.UplinkData)
	}
}

func TestControlPlaneServiceRequestWithoutFurtherDataReleases(t *testing.T) {
	amfInstance, ue, ngapSender, smf := controlPlaneAMFUE(t)

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, smallDataRequest(fgs.DDXNoFurtherData), true)

	if len(ngapSender.SentDownlinkNASTransport) != 0 {
		t.Fatalf("DL NAS Transports sent = %d, want no Service Accept", len(ngapSender.SentDownlinkNASTransport))
	}

	if len(ngapSender.SentConnectionEstablishmentIndication) != 1 {
		t.Fatalf("Connection Establishment Indications sent = %d, want 1", len(ngapSender.SentConnectionEstablishmentIndication))
	}

	if len(ngapSender.SentUEContextReleaseCommand) != 1 {
		t.Fatalf("UE Context Release Commands sent = %d, want 1", len(ngapSender.SentUEContextReleaseCommand))
	}

	if len(smf.UplinkData) != 1 {
		t.Fatalf("uplink data = %+v, want the packet forwarded before the release", smf.UplinkData)
	}
}

func TestControlPlaneServiceRequestRejectedWithoutIntegrity(t *testing.T) {
	amfInstance, ue, ngapSender, smf := controlPlaneAMFUE(t)

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, smallDataRequest(fgs.DDXNoInformation), false)

	if len(smf.UplinkData) != 0 || len(smf.BoundControlPlane) != 0 {
		t.Fatal("an unverified Control Plane Service Request was processed")
	}

	if len(ngapSender.SentDownlinkNASTransport) != 1 {
		t.Fatalf("DL NAS Transports sent = %d, want a Service Reject", len(ngapSender.SentDownlinkNASTransport))
	}
}

func TestULNASTransportForwardsCIoTUserData(t *testing.T) {
	amfInstance, ue, ngapSender, smf := controlPlaneAMFUE(t)

	handleULNASTransport(t.Context(), amfInstance, ue, &fgs.ULNASTransport{
		PayloadContainerType:        fgs.PayloadContainerTypeCIoTUserData,
		PayloadContainer:            testCIoTPacket,
		PDUSessionID:                new(fgs.PDUSessionID(1)),
		ReleaseAssistanceIndication: new(fgs.DDXNoFurtherData),
	})

	if len(smf.UplinkData) != 1 || !bytes.Equal(smf.UplinkData[0].Packet, testCIoTPacket) {
		t.Fatalf("uplink data = %+v, want the packet forwarded", smf.UplinkData)
	}

	if len(ngapSender.SentUEContextReleaseCommand) != 1 {
		t.Fatalf("UE Context Release Commands sent = %d, want 1", len(ngapSender.SentUEContextReleaseCommand))
	}
}

func TestULNASTransportIgnoresCIoTUserDataForUserPlaneSession(t *testing.T) {
	amfInstance, ue, _, smf := controlPlaneAMFUE(t)
	ue.SetCIoT(amf.CIoT{})

	if err := ue.CreateSmContext(2, "ref-2", &models.Snssai{Sst: 1}, "internet"); err != nil {
		t.Fatal(err)
	}

	handleULNASTransport(t.Context(), amfInstance, ue, &fgs.ULNASTransport{
		PayloadContainerType: fgs.PayloadContainerTypeCIoTUserData,
		PayloadContainer:     testCIoTPacket,
		PDUSessionID:         new(fgs.PDUSessionID(2)),
	})

	if len(smf.UplinkData) != 0 {
		t.Fatalf("uplink data = %+v, want none for a session using the user plane", smf.UplinkData)
	}
}

func TestMobileTerminatingControlPlaneServiceRequestIsNotReleased(t *testing.T) {
	amfInstance, ue, ngapSender, _ := controlPlaneAMFUE(t)

	req := smallDataRequest(fgs.DDXNoFurtherData)
	req.ControlPlaneServiceType = fgs.ControlPlaneServiceTypeMobileTerminating

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, req, true)

	if len(ngapSender.SentUEContextReleaseCommand) != 0 || len(ngapSender.SentConnectionEstablishmentIndication) != 0 {
		t.Fatal("the connection answering a page was released")
	}

	if len(ngapSender.SentDownlinkNASTransport) == 0 {
		t.Fatal("no Service Accept")
	}

	decipherGmm(t, ue, ngapSender.SentDownlinkNASTransport[0].NASPDU, uint8(fgs.MsgServiceAccept))
}

func TestControlPlaneServiceRequestReportsUserPlaneNotReestablished(t *testing.T) {
	amfInstance, ue, ngapSender, _ := controlPlaneAMFUE(t)

	req := smallDataRequest(fgs.DDXNoFurtherData)
	req.UplinkDataStatus = &fgs.PSIBitmap{}
	req.UplinkDataStatus.PSI[1] = true

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, req, true)

	if len(ngapSender.SentDownlinkNASTransport) == 0 {
		t.Fatal("no Service Accept")
	}

	accept, err := fgs.ParseServiceAccept(decipherGmm(t, ue, ngapSender.SentDownlinkNASTransport[0].NASPDU, uint8(fgs.MsgServiceAccept)))
	if err != nil {
		t.Fatal(err)
	}

	if accept.PDUSessionReactivationResult == nil || !accept.PDUSessionReactivationResult.PSI[1] {
		t.Fatalf("PDU session reactivation result = %+v, want PDU session 1 not re-established", accept.PDUSessionReactivationResult)
	}
}

func TestDownlinkDataDuringReleaseIsHeldForPaging(t *testing.T) {
	_, ue, ngapSender, _ := controlPlaneAMFUE(t)
	ue.SetSupiForTest(mustSUPIFromPrefixed("imsi-001019756139935"))

	connAMF := ue.Conn().AMFForTest()
	if err := connAMF.AddUeContextToPoolForTest(ue); err != nil {
		t.Fatal(err)
	}

	connAMF.ReleaseAfterControlPlaneData(t.Context(), ue.Conn())

	if err := connAMF.DeliverDownlinkData(t.Context(), ue.Supi(), 1, testCIoTPacket); err != nil {
		t.Fatalf("DeliverDownlinkData = %v", err)
	}

	if len(ngapSender.SentDownlinkNASTransport) != 0 {
		t.Fatal("downlink data was sent on a connection being released")
	}

	if !ue.DownlinkPending() {
		t.Fatal("downlink data for a connection being released was not buffered")
	}
}

func TestDownlinkNotificationForConnectedControlPlaneUEResumesData(t *testing.T) {
	_, ue, _, smf := controlPlaneAMFUE(t)
	ue.SetSupiForTest(mustSUPIFromPrefixed("imsi-001019756139935"))

	connAMF := ue.Conn().AMFForTest()
	connAMF.Session = smf

	if err := connAMF.AddUeContextToPoolForTest(ue); err != nil {
		t.Fatal(err)
	}

	if err := connAMF.PageForControlPlaneData(t.Context(), ue.Supi(), 1); err != nil {
		t.Fatalf("PageForControlPlaneData = %v", err)
	}

	if len(smf.BoundControlPlane) != 1 || smf.BoundControlPlane[0] != "ref-1" {
		t.Fatalf("bound = %v, want the buffered data released to the control plane", smf.BoundControlPlane)
	}
}

func TestControlPlaneDataForInactivePDUSessionIsDiscardedWithSessionStatus(t *testing.T) {
	amfInstance, ue, ngapSender, smf := controlPlaneAMFUE(t)

	req := smallDataRequest(fgs.DDXNoFurtherData)
	req.CIoTSmallDataContainer.PDUSessionID = 5

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, req, true)

	if len(smf.UplinkData) != 0 {
		t.Fatalf("uplink data = %+v, want the data for an inactive PDU session discarded", smf.UplinkData)
	}

	if len(ngapSender.SentDownlinkNASTransport) == 0 {
		t.Fatal("no Service Accept")
	}

	accept, err := fgs.ParseServiceAccept(decipherGmm(t, ue, ngapSender.SentDownlinkNASTransport[0].NASPDU, uint8(fgs.MsgServiceAccept)))
	if err != nil {
		t.Fatal(err)
	}

	if accept.PDUSessionStatus == nil || accept.PDUSessionStatus.PSI[5] || !accept.PDUSessionStatus.PSI[1] {
		t.Fatalf("PDU session status = %+v, want PDU session 1 active and 5 inactive", accept.PDUSessionStatus)
	}
}

func TestEarlyDataReleaseCarriesEndIndicationAndRadioCapability(t *testing.T) {
	amfInstance, ue, ngapSender, _ := controlPlaneAMFUE(t)
	ue.Conn().EDTSession = true
	ue.SetRadioCapability([]byte{0x01, 0x02})

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, smallDataRequest(fgs.DDXNoFurtherData), true)

	if len(ngapSender.SentConnectionEstablishmentIndication) != 1 {
		t.Fatalf("Connection Establishment Indications sent = %d, want 1", len(ngapSender.SentConnectionEstablishmentIndication))
	}

	cei := ngapSender.SentConnectionEstablishmentIndication[0]

	if cei.EndIndication == nil || *cei.EndIndication != ngap.EndIndicationNoFurtherData {
		t.Fatalf("End Indication = %v, want no further data", cei.EndIndication)
	}

	if !bytes.Equal(cei.UERadioCapability, []byte{0x01, 0x02}) {
		t.Fatalf("UE Radio Capability = %x, want the stored capability", cei.UERadioCapability)
	}
}

func TestEarlyDataSingleDownlinkCarriesEndIndication(t *testing.T) {
	amfInstance, ue, ngapSender, _ := controlPlaneAMFUE(t)
	ue.SetSupiForTest(mustSUPIFromPrefixed("imsi-001019756139935"))
	ue.Conn().EDTSession = true

	if err := amfInstance.AddUeContextToPoolForTest(ue); err != nil {
		t.Fatal(err)
	}

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, smallDataRequest(fgs.DDXSingleDownlinkTransmission), true)

	sent := len(ngapSender.SentDownlinkNASTransport)

	if err := amfInstance.DeliverDownlinkData(t.Context(), ue.Supi(), 1, testCIoTPacket); err != nil {
		t.Fatalf("DeliverDownlinkData = %v", err)
	}

	if len(ngapSender.SentDownlinkNASTransport) != sent+1 {
		t.Fatalf("Downlink NAS Transports sent = %d, want the downlink data", len(ngapSender.SentDownlinkNASTransport)-sent)
	}

	dl := ngapSender.SentDownlinkNASTransport[sent]
	if dl.EndIndication == nil || *dl.EndIndication != ngap.EndIndicationNoFurtherData {
		t.Fatalf("End Indication = %v, want no further data on the single expected downlink", dl.EndIndication)
	}
}

func TestControlPlaneServiceRequestWithUEContextRequestSetsUpTheContext(t *testing.T) {
	amfInstance, ue, ngapSender, _ := controlPlaneAMFUE(t)
	ue.Conn().UeContextRequest = true
	ue.SetUESecurityCapabilityForTest(&fgs.UESecurityCapability{EA: 0xE0, IA: 0xE0})
	ue.SetAllowedNssai([]models.Snssai{{Sst: 1}})

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, smallDataRequest(fgs.DDXNoFurtherData), true)

	if len(ngapSender.SentInitialContextSetupRequest) != 1 {
		t.Fatalf("Initial Context Setup Requests sent = %d, want 1", len(ngapSender.SentInitialContextSetupRequest))
	}

	if len(ngapSender.SentConnectionEstablishmentIndication) != 0 || len(ngapSender.SentUEContextReleaseCommand) != 0 {
		t.Fatal("the connection was released although the NG-RAN node asked for a UE context")
	}

	ics := ngapSender.SentInitialContextSetupRequest[0]
	if ics.NASPDU == nil {
		t.Fatal("the Initial Context Setup Request carries no Service Accept")
	}

	decipherGmm(t, ue, *ics.NASPDU, uint8(fgs.MsgServiceAccept))
}

func TestControlPlaneServiceRequestForEmergencyServicesFallbackIsRejected(t *testing.T) {
	amfInstance, ue, ngapSender, smf := controlPlaneAMFUE(t)

	req := smallDataRequest(fgs.DDXNoInformation)
	req.ControlPlaneServiceType = fgs.ControlPlaneServiceTypeEmergencyServicesFallback

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, req, true)

	if len(smf.UplinkData) != 0 {
		t.Fatal("the data of a rejected Control Plane Service Request was forwarded")
	}

	if len(ngapSender.SentDownlinkNASTransport) != 1 {
		t.Fatalf("DL NAS Transports sent = %d, want a Service Reject", len(ngapSender.SentDownlinkNASTransport))
	}

	reject, err := fgs.ParseServiceReject(ngapSender.SentDownlinkNASTransport[0].NASPDU)
	if err != nil {
		t.Fatal(err)
	}

	if reject.Cause != fgs.GMMCauseServicesNotAllowed {
		t.Fatalf("cause = %v, want #7", reject.Cause)
	}
}

type recordingLPPHandler struct {
	correlationID, data []byte
}

func (h *recordingLPPHandler) ForwardLPP(_ context.Context, _ etsi.SUPI, correlationID, lppData []byte) error {
	h.correlationID, h.data = correlationID, lppData

	return nil
}

func TestControlPlaneServiceRequestForwardsLocationServicesData(t *testing.T) {
	amfInstance, ue, _, _ := controlPlaneAMFUE(t)
	lmf := &recordingLPPHandler{}
	amfInstance.LPPHandler = lmf

	req := &fgs.ControlPlaneServiceRequest{
		ControlPlaneServiceType: fgs.ControlPlaneServiceTypeMobileOriginating,
		CIoTSmallDataContainer: &fgs.CIoTSmallDataContainer{
			DataType:              fgs.CIoTSmallDataTypeLocationServices,
			AdditionalInformation: []byte{0x0A},
			Data:                  []byte{0x92, 0x2B},
		},
	}

	handleControlPlaneServiceRequest(t.Context(), amfInstance, ue, req, true)

	if !bytes.Equal(lmf.data, []byte{0x92, 0x2B}) || !bytes.Equal(lmf.correlationID, []byte{0x0A}) {
		t.Fatalf("LMF received %x with correlation %x, want the location services data", lmf.data, lmf.correlationID)
	}
}

func TestBufferedDownlinkForAReplacedPDUSessionIsNotDelivered(t *testing.T) {
	_, ue, ngapSender, _ := controlPlaneAMFUE(t)
	ue.SetSupiForTest(mustSUPIFromPrefixed("imsi-001019756139935"))

	connAMF := ue.Conn().AMFForTest()
	if err := connAMF.AddUeContextToPoolForTest(ue); err != nil {
		t.Fatal(err)
	}

	connAMF.ReleaseAfterControlPlaneData(t.Context(), ue.Conn())

	if err := connAMF.DeliverDownlinkData(t.Context(), ue.Supi(), 1, testCIoTPacket); err != nil {
		t.Fatalf("DeliverDownlinkData = %v", err)
	}

	ue.DeleteSmContext(1)

	if err := ue.CreateSmContext(1, "ref-new", &models.Snssai{Sst: 1}, "internet"); err != nil {
		t.Fatal(err)
	}

	connAMF.DeliverBufferedControlPlaneData(t.Context(), ue.Conn())

	if len(ngapSender.SentDownlinkNASTransport) != 0 {
		t.Fatal("data buffered for a released PDU session was delivered on its replacement")
	}
}

func TestSingleDownlinkAnsweredBeforeTheUplinkReturnsStillReleases(t *testing.T) {
	_, ue, ngapSender, smf := controlPlaneAMFUE(t)
	ue.SetSupiForTest(mustSUPIFromPrefixed("imsi-001019756139935"))

	connAMF := ue.Conn().AMFForTest()
	connAMF.Session = smf

	if err := connAMF.AddUeContextToPoolForTest(ue); err != nil {
		t.Fatal(err)
	}

	smf.OnUplink = func() {
		if err := connAMF.DeliverDownlinkData(t.Context(), ue.Supi(), 1, testCIoTPacket); err != nil {
			t.Errorf("DeliverDownlinkData = %v", err)
		}
	}

	handleControlPlaneServiceRequest(t.Context(), connAMF, ue, smallDataRequest(fgs.DDXSingleDownlinkTransmission), true)

	if len(ngapSender.SentUEContextReleaseCommand) != 1 {
		t.Fatalf("UE Context Release Commands sent = %d, want the release after the single downlink", len(ngapSender.SentUEContextReleaseCommand))
	}
}
