// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/nasreply"
	"github.com/ellanetworks/core/nas/fgs"
	"go.uber.org/zap"
)

type controlPlaneUplink struct {
	pduSessionID   *fgs.PDUSessionID
	data           []byte
	sms            []byte
	lpp            []byte
	lppCorrelation []byte
	ddx            *fgs.DownlinkDataExpected
}

func controlPlaneUplinkOf(msg *fgs.ControlPlaneServiceRequest) controlPlaneUplink {
	if c := msg.CIoTSmallDataContainer; c != nil {
		switch c.DataType {
		case fgs.CIoTSmallDataTypeControlPlaneUserData:
			return controlPlaneUplink{pduSessionID: &c.PDUSessionID, data: c.Data, ddx: &c.DDX}
		case fgs.CIoTSmallDataTypeSMS:
			return controlPlaneUplink{sms: c.Data}
		case fgs.CIoTSmallDataTypeLocationServices:
			return controlPlaneUplink{lpp: c.Data, lppCorrelation: c.AdditionalInformation}
		}

		return controlPlaneUplink{}
	}

	out := controlPlaneUplink{ddx: msg.ReleaseAssistanceIndication}

	if msg.PayloadContainerType != nil {
		switch *msg.PayloadContainerType {
		case fgs.PayloadContainerTypeCIoTUserData:
			out.pduSessionID, out.data = msg.PDUSessionID, msg.PayloadContainer
		case fgs.PayloadContainerTypeSMS:
			out.sms = msg.PayloadContainer
		case fgs.PayloadContainerTypeLPP, fgs.PayloadContainerTypeLocationServices:
			out.lpp, out.lppCorrelation = msg.PayloadContainer, msg.AdditionalInformation
		}
	}

	return out
}

func handleControlPlaneServiceRequest(ctx context.Context, amfInstance *amf.AMF, ue *amf.UeContext, msg *fgs.ControlPlaneServiceRequest, integrityVerified bool) nasreply.Disposition {
	ueConn := ue.Conn()
	if ueConn == nil {
		return nasreply.Silent(nasreply.ReasonNoContext)
	}

	if !ue.SecurityContextIsValid() || !integrityVerified || ue.State() != amf.Registered {
		logger.From(ctx, logger.AmfLog).Warn("rejecting Control Plane Service Request outside a verified registered context")
		rejectService(ctx, ueConn, fgs.GMMCauseUEIdentityCannotBeDerived)

		return nasreply.Handled()
	}

	if msg.ControlPlaneServiceType == fgs.ControlPlaneServiceTypeEmergencyServicesFallback {
		logger.From(ctx, logger.AmfLog).Warn("emergency services fallback is not supported; rejecting control plane service request")
		rejectService(ctx, ueConn, fgs.GMMCauseServicesNotAllowed)

		return nasreply.Handled()
	}

	ueConn.StopNASGuard(ctx)
	ueConn.MarkCipheringStarted()

	logger.From(ctx, logger.AmfLog).Info("Control Plane Service Request accepted",
		zap.Stringer("service_type", msg.ControlPlaneServiceType))

	var status *[16]bool

	if msg.PDUSessionStatus != nil {
		status = new([16]bool)

		for pduSessionID, smContext := range ue.SmContextSnapshot() {
			if int(pduSessionID) < len(msg.PDUSessionStatus.PSI) && msg.PDUSessionStatus.PSI[pduSessionID] {
				status[pduSessionID] = true

				continue
			}

			if err := amfInstance.Session.ReleaseSmContext(ctx, smContext.Ref, models.ReleaseFor(models.ReleaseStatusMismatch).WithLocation(ue.GetUserLocation())); err != nil {
				logger.From(ctx, logger.AmfLog).Error("failed to release a PDU session the UE reports inactive", zap.Error(err))
			}

			ue.DeleteSmContext(pduSessionID)
		}
	}

	uplink := controlPlaneUplinkOf(msg)

	inactive := false

	if uplink.data != nil && uplink.pduSessionID != nil {
		if _, ok := ue.SmContextFindByPDUSessionID(uint8(*uplink.pduSessionID)); !ok {
			logger.From(ctx, logger.AmfLog).Warn("discarding control plane user data for an inactive PDU session",
				logger.PDUSessionID(uint8(*uplink.pduSessionID)))

			inactive, uplink.data = true, nil

			if status == nil {
				status = activeSessions(ue)
			}
		}
	}

	release := !inactive && !ueConn.UeContextRequest && msg.ControlPlaneServiceType != fgs.ControlPlaneServiceTypeMobileTerminating &&
		msg.UplinkDataStatus == nil && !ue.DownlinkPending() &&
		uplink.ddx != nil && *uplink.ddx == fgs.DDXNoFurtherData

	switch {
	case ueConn.UeContextRequest:
		operator, err := amfInstance.Operator(ctx)
		if err != nil {
			logger.From(ctx, logger.AmfLog).Warn("error getting operator info", zap.Error(err))
			return nasreply.Silent(nasreply.ReasonUnspecified)
		}

		proc, initialContextSetup := ueConn.ClaimN2Setup(false)

		if err := sendServiceAccept(ctx, amfInstance.N2SetupGuardCfg, ue, ueConn, initialContextSetup, proc, nil, nil, status,
			userPlaneNotReestablished(ue, msg.UplinkDataStatus), nil, nil, operator.Info().Guami, nil); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("error sending service accept", zap.Error(err))

			if initialContextSetup {
				ueConn.AbortICS(ctx)
			}

			return nasreply.Handled()
		}
	case release:
		if err := ueConn.SendConnectionEstablishmentIndication(ctx, ue.RadioCapability()); err != nil {
			logger.From(ctx, logger.AmfLog).Error("failed to send Connection Establishment Indication", zap.Error(err))
		}
	default:
		if err := sendControlPlaneServiceAccept(ctx, ue, ueConn, status, userPlaneNotReestablished(ue, msg.UplinkDataStatus)); err != nil {
			return nasreply.Handled()
		}
	}

	buffered := resolveBufferedSM(ue)
	if buffered.present || ue.PagingPending().SignallingOnly() {
		ue.PagingDelivered(ctx)
	}

	if buffered.n1Only != nil && !buffered.stale {
		amf.SendDLNASTransport(ctx, ueConn, fgs.PayloadContainerTypeN1SMInfo, buffered.n1Only, fgs.PDUSessionID(buffered.pduSessionID), 0)
	}

	amfInstance.BindControlPlaneSessions(ctx, ue)
	amfInstance.DeliverBufferedControlPlaneData(ctx, ueConn)

	if uplink.sms != nil {
		amfInstance.ForwardSMS(ctx, ue, uplink.sms)
	}

	if uplink.lpp != nil {
		forwardLPP(ctx, amfInstance, ue, uplink.lppCorrelation, uplink.lpp)
	}

	if uplink.data != nil {
		amf.ExpectSingleDownlink(ueConn, uplink.ddx)
		forwardControlPlaneData(ctx, amfInstance, ue, uplink.pduSessionID, uplink.data)
	}

	amfInstance.ApplyReleaseAssistance(ctx, ueConn, uplink.ddx, release)

	return nasreply.Handled()
}

func activeSessions(ue *amf.UeContext) *[16]bool {
	status := new([16]bool)

	for pduSessionID := range ue.SmContextSnapshot() {
		if int(pduSessionID) < len(status) {
			status[pduSessionID] = true
		}
	}

	return status
}

func userPlaneNotReestablished(ue *amf.UeContext, uplinkDataStatus *fgs.PSIBitmap) *[16]bool {
	if uplinkDataStatus == nil {
		return nil
	}

	result := new([16]bool)

	for pduSessionID := range ue.SmContextSnapshot() {
		if pduSessionID > 0 && int(pduSessionID) < len(uplinkDataStatus.PSI) && uplinkDataStatus.PSI[pduSessionID] {
			result[pduSessionID] = true
		}
	}

	return result
}

func sendControlPlaneServiceAccept(ctx context.Context, ue *amf.UeContext, ueConn *amf.UeConn, status, reactivationResult *[16]bool) error {
	plain, err := amf.BuildServiceAccept(status, reactivationResult, nil, nil)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Error("failed to build Service Accept", zap.Error(err))

		return err
	}

	if err := ue.SendDownlinkNAS(plain, uint8(fgs.SHTIntegrityProtectedCiphered), func(wire []byte) error {
		return ueConn.SendDownlinkNASTransport(ctx, wire)
	}); err != nil {
		amf.ReportProtectFailure(ctx, ue, "service accept", err)

		return err
	}

	return nil
}

func forwardControlPlaneData(ctx context.Context, amfInstance *amf.AMF, ue *amf.UeContext, pduSessionID *fgs.PDUSessionID, data []byte) {
	if pduSessionID == nil {
		logger.From(ctx, logger.AmfLog).Warn("discarding control plane user data without a PDU session ID")

		return
	}

	_ = amfInstance.SendUplinkData(ctx, ue, uint8(*pduSessionID), data)
}
