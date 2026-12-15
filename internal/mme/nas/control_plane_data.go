// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/nasreply"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"go.uber.org/zap"
)

func handleESMDataTransport(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, msg *eps.ESMDataTransport) nasreply.Disposition {
	return forwardESMData(ctx, m, ue, ueConn, msg, !m.DownlinkPending(ue))
}

func forwardESMData(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, msg *eps.ESMDataTransport, mayRelease bool) nasreply.Disposition {
	if msg.ReleaseAssistanceIndication != nil && *msg.ReleaseAssistanceIndication == eps.DDXSingleDownlinkTransmission {
		ueConn.SetReleaseAfterDownlink(true)
	}

	switch p := m.LookupPDN(ue, uint8(msg.EPSBearerIdentity)); {
	case p == nil:
		logger.From(ctx, logger.MmeLog).Warn("ESM Data Transport for an unknown EPS bearer",
			zap.Uint8("ebi", uint8(msg.EPSBearerIdentity)))
		egress{conn: ueConn}.SendSMStatusFor(ctx, uint8(eps.ESMCauseInvalidEPSBearerIdentity), uint8(msg.PTI), uint8(msg.EPSBearerIdentity))
	case !p.ControlPlaneOnly:
		logger.From(ctx, logger.MmeLog).Warn("discarding ESM Data Transport for an EPS bearer without control plane only indication",
			zap.Uint8("ebi", p.Ebi))
	default:
		if err := m.Session.SendUplinkData(ctx, p.SessionRef, msg.UserDataContainer); err != nil {
			logger.From(ctx, logger.MmeLog).Debug("could not forward uplink data received over the control plane",
				zap.Uint8("ebi", p.Ebi), zap.Error(err))
		}
	}

	if msg.ReleaseAssistanceIndication != nil && *msg.ReleaseAssistanceIndication == eps.DDXNoFurtherData && mayRelease {
		m.ReleaseUEContext(ctx, ue, ueConn, mme.CauseNASNormalRelease)
	}

	return nasreply.Handled()
}

func handleControlPlaneServiceRequest(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, msg *eps.ControlPlaneServiceRequest, integrityVerified bool) nasreply.Disposition {
	if !integrityVerified || ue.EMMState() != mme.EMMRegistered {
		logger.From(ctx, logger.MmeLog).Warn("ignoring Control Plane Service Request outside a verified registered context")

		return nasreply.Silent(nasreply.ReasonOutOfState)
	}

	ueConn.MarkCipheringStarted()

	logger.From(ctx, logger.MmeLog).Info("Control Plane Service Request accepted",
		zap.Stringer("service_type", msg.ControlPlaneServiceType))

	m.ConfirmHPLMNLocation(ctx, ue)

	var (
		esm    eps.Message
		noMore bool
	)

	if msg.ESMMessageContainer != nil {
		parsed, err := eps.ParseMessage(msg.ESMMessageContainer, nas.DirectionUplink)
		if err != nil {
			logger.From(ctx, logger.MmeLog).Warn("discarding the undecodable ESM message container of a Control Plane Service Request", zap.Error(err))
		} else {
			esm = parsed

			if dt, ok := parsed.(*eps.ESMDataTransport); ok && dt.ReleaseAssistanceIndication != nil {
				noMore = *dt.ReleaseAssistanceIndication == eps.DDXNoFurtherData
			}
		}
	}

	release := noMore && msg.ControlPlaneServiceType != eps.ControlPlaneServiceTypeMobileTerminating && !m.DownlinkPending(ue)

	switch {
	case msg.EPSBearerContextStatus != nil:
		reconcileBearerContextStatus(ctx, m, ue, *msg.EPSBearerContextStatus)

		accept := &eps.ServiceAccept{}
		if status := bearerContextStatus(m, ue); len(m.SnapshotPDNs(ue)) > 0 {
			accept.EPSBearerContextStatus = &status
		}

		ueConn.SendDownlinkProtected(ctx, accept)
	case release:
		if err := ueConn.SendConnectionEstablishmentIndication(ctx, ue.CurrentRadioCapability()); err != nil {
			logger.From(ctx, logger.MmeLog).Error("failed to send Connection Establishment Indication", zap.Error(err))
		}
	default:
		ueConn.SendDownlinkProtected(ctx, &eps.ServiceAccept{})
	}

	m.BindControlPlaneSessions(ctx, ue)
	m.DeliverBufferedControlPlaneData(ctx, ue, ueConn)
	m.ControlPlanePagingDelivered(ctx, ue)

	if msg.NASMessageContainer != nil {
		handleUplinkNASTransport(ctx, m, ue, &eps.UplinkNASTransport{NASMessageContainer: msg.NASMessageContainer})
	}

	if dt, ok := esm.(*eps.ESMDataTransport); ok {
		return forwardESMData(ctx, m, ue, ueConn, dt, release)
	}

	if esm != nil {
		return handleESMMessage(ctx, m, ue, ueConn, esm)
	}

	return nasreply.Handled()
}
