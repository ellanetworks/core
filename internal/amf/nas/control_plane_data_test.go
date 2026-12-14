// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"bytes"
	"testing"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/fgs"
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
