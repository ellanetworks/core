// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/nasreply"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/per/ap"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// esmRequestHeaderCause validates the ESM header of a UE-requested message not
// associated with a bearer context — a PDN Connectivity or PDN Disconnect Request
// (TS 24.301 §7.3). The PTI must be assigned (1..254) and the header EPS bearer
// identity must be 0 ("no EPS bearer identity assigned"). It returns the reject
// cause #81 or #43, or 0 when the header is valid.
func esmRequestHeaderCause(pti, headerEBI uint8) eps.ESMCause {
	if pti == 0 || pti == 255 {
		return eps.ESMCauseInvalidPTIValue
	}

	if headerEBI != 0 {
		return eps.ESMCauseInvalidEPSBearerIdentity
	}

	return 0
}

// handlePDNConnectivityRequest opens an additional PDN connection (a second default
// bearer to the APN the UE names) for an already EMM-REGISTERED UE, authorised
// against the subscriber's profile (TS 24.301 §6.5.1; TS 23.401 §5.10.2).
func handlePDNConnectivityRequest(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, req *eps.PDNConnectivityRequest) nasreply.Disposition {
	pti := req.PTI

	if cause := esmRequestHeaderCause(uint8(pti), uint8(req.EPSBearerIdentity)); cause != 0 {
		logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: invalid ESM header", zap.Uint8("pti", uint8(pti)),
			zap.Uint8("header_ebi", uint8(req.EPSBearerIdentity)), logger.ESMCause(cause.String()))
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), cause)

		return nasreply.Handled()
	}

	if ue.EMMState() != mme.EMMRegistered || !ue.Connected() {
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseRequestRejectedUnspecified)
		return nasreply.Handled()
	}

	apn := ""

	if req.AccessPointName != nil {
		apn = strings.ToLower(string(*req.AccessPointName))
	}

	if cause, refused := pdnRequestTypeRefusal(req.RequestType); refused {
		logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: request type not served", zap.Stringer("request_type", req.RequestType))
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), cause)

		return nasreply.Handled()
	}

	ueConn.ESMRequest.PDUSessionID = pduSessionIDFromPCOs(req.ProtocolConfigurationOptions, req.ExtendedProtocolConfigurationOptions)
	ueConn.ESMRequest.ProtocolOpts, _ = protocolOptionsFromPCOs(req.ProtocolConfigurationOptions, req.ExtendedProtocolConfigurationOptions)
	ueConn.ESMRequest.PCSCF, _ = pcscfRequestFromPCOs(req.ProtocolConfigurationOptions, req.ExtendedProtocolConfigurationOptions)
	ueConn.ESMRequest.Type = req.RequestType

	request, err := req.MarshalBinary()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("failed to re-encode PDN Connectivity Request", zap.Error(err))
	}

	if req.ESMInformationTransferFlag != nil && *req.ESMInformationTransferFlag {
		ueConn.ESMRequest.APN = apn
		ueConn.AwaitESMInformation(uint8(pti), &mme.PendingPDNConnectivity{
			PTI:     uint8(pti),
			PDNType: uint8(req.PDNType),
			Request: request,
		})

		requestESMInformation(ctx, ueConn, func(ctx context.Context, abortedPTI uint8) {
			rejectPDNConnectivity(ctx, ueConn, abortedPTI, eps.ESMCauseESMInformationNotReceived)
		})

		return nasreply.Handled()
	}

	return openPDNConnection(ctx, m, ue, ueConn, apn, uint8(pti), req.PDNType, request)
}

func openPDNConnection(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, apn string, ptiValue uint8, pdnType eps.PDNType, request []byte) nasreply.Disposition {
	pti := nas.ProcedureTransactionIdentity(ptiValue)

	// Re-checked: a resumed request arrives after a detach or S1 release may have
	// intervened.
	if ue.EMMState() != mme.EMMRegistered || !ue.Connected() {
		rejectPDNConnectivity(ctx, ueConn, ptiValue, eps.ESMCauseRequestRejectedUnspecified)
		return nasreply.Handled()
	}

	if ueConn.ESMRequest.Type == eps.RequestTypeEmergency {
		if ue.NBIoT() {
			logger.From(ctx, logger.MmeLog).Info("emergency PDN connectivity rejected: emergency bearer services are not available in NB-S1 mode")
			rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseServiceOptionNotSupported)

			return nasreply.Handled()
		}

		config, ok := m.EmergencyConfig(ctx)
		if !ok {
			logger.From(ctx, logger.MmeLog).Info("emergency PDN connectivity rejected: no data network serves emergency calls")
			rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseServiceOptionNotSupported)

			return nasreply.Handled()
		}

		return openEmergencyPDNConnection(ctx, m, ue, ueConn, config, uint8(pti), pdnType, request)
	}

	subscribed, err := mme.SubscribedAPN(ctx, m, ue.IMSI(), apn)
	if err != nil {
		if cause, ok := roamingAPNRejectCause(err); ok {
			logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: the APN cannot be broken out locally", zap.String("apn", apn),
				logger.ESMCause(cause.String()), zap.Error(err))
			rejectPDNConnectivity(ctx, ueConn, uint8(pti), cause)

			return nasreply.Handled()
		}

		if errors.Is(err, mme.ErrUnknownAPN) {
			logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: APN not in subscriber profile", zap.String("apn", apn))
			rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseMissingOrUnknownAPN)

			return nasreply.Handled()
		}

		logger.From(ctx, logger.MmeLog).Warn("failed to resolve the subscribed APN for additional PDN", zap.String("apn", apn), zap.Error(err))
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseRequestRejectedUnspecified)

		return nasreply.Handled()
	}

	apn = subscribed

	subscription, err := m.APNSubscription(ue, apn)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("failed to resolve the home APN subscription for additional PDN", zap.String("apn", apn), zap.Error(err))
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseRequestRejectedUnspecified)

		return nasreply.Handled()
	}

	return activatePDNConnection(ctx, m, ue, ueConn, apn, nil, subscription, uint8(pti), pdnType, request, false)
}

func openEmergencyPDNConnection(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, config models.EmergencyConfig, ptiValue uint8, pdnType eps.PDNType, request []byte) nasreply.Disposition {
	snssai := config.Snssai

	logger.From(ctx, logger.MmeLog).Info("opening an emergency PDN connection", zap.String("apn", config.DataNetwork))

	return activatePDNConnection(ctx, m, ue, ueConn, config.DataNetwork, &snssai, nil, ptiValue, pdnType, request, true)
}

func activatePDNConnection(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, apn string, snssai *models.Snssai, subscription *models.APNSubscription, ptiValue uint8, pdnType eps.PDNType, request []byte, emergency bool) nasreply.Disposition {
	pti := nas.ProcedureTransactionIdentity(ptiValue)

	if existing := m.FindPDNByAPN(ue, apn); existing != nil {
		if m.ResendPDNActivation(ctx, ue, existing, request) {
			logger.From(ctx, logger.MmeLog).Info("PDN connectivity request retransmitted; resending Activate Default EPS Bearer Context Request",
				zap.String("apn", apn), zap.Uint8("ebi", existing.Ebi))

			return nasreply.Handled()
		}

		logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: APN already connected", zap.String("apn", apn))
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseMultiplePDNNotAllowed)

		return nasreply.Handled()
	}

	ueAmbr, err := mme.SubscribedUEAMBR(ctx, m, ue.IMSI())
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("failed to resolve the subscribed UE-AMBR for additional PDN", zap.String("apn", apn), zap.Error(err))
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseRequestRejectedUnspecified)

		return nasreply.Handled()
	}

	p := m.AddPDN(ue)
	if p == nil {
		logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: no free EPS bearer identity")
		rejectPDNConnectivity(ctx, ueConn, uint8(pti), eps.ESMCauseMaxEPSBearersReached)

		return nasreply.Handled()
	}

	bearer, err := m.Session.CreateEPSSession(ctx, models.EPSBearerRequest{
		IMSI:              ue.IMSI(),
		EPSBearerIdentity: p.Ebi,
		PDUSessionID:      interworkingPDUSessionID(m, ue, apn, ueConn.ESMRequest.PDUSessionID),
		Snssai:            snssai,
		APN:               apn,
		RequestedPDNType:  uint8(pdnType),
		RequestType:       ueConn.ESMRequest.Type,
		Subscription:      subscription,
		ControlPlaneOnly:  ue.CIoT().ControlPlane,
	})
	if err != nil {
		logger.From(ctx, logger.MmeLog).Info("PDN connectivity rejected: session setup failed", zap.String("apn", apn), zap.Error(err))
		m.DropPDN(ue, p.Ebi)
		rejectPDNConnectivityWithBackoff(ctx, ueConn, uint8(pti), attachBearerRejectCause(ueConn.ESMRequest.Type, err),
			capacityBackoff(ueConn, ueConn.ESMRequest.Type, err))

		return nasreply.Handled()
	}

	filled := m.FillBearer(ue, p, apn, bearer)
	if filled == nil {
		logger.From(ctx, logger.MmeLog).Info("PDN connectivity abandoned: the UE context was released during session setup", zap.String("apn", apn))

		if err := m.Session.ReleaseEPSSession(ctx, bearer.Ref, models.ReleaseFor(models.ReleaseEstablishmentFailure)); err != nil {
			logger.From(ctx, logger.MmeLog).Warn("failed to release the session of an abandoned PDN connection", zap.String("apn", apn), zap.Error(err))
		}

		return nasreply.Handled()
	}

	p = filled

	if emergency {
		m.MarkEmergencyPDN(ue, p)
	}

	plmn, err := m.OperatorPLMN(ctx)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to resolve the serving PLMN", zap.Error(err))
		m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))

		return nasreply.Handled()
	}

	esm, err := buildActivateDefaultESM(ctx, p, bearer, uint8(pti), plmn, ue.UsesEPCO(p), ueConn.ESMRequest.ProtocolOpts, ueConn.ESMRequest.PCSCF)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to build Activate Default EPS Bearer Context Request", zap.Error(err))
		m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))

		return nasreply.Handled()
	}

	if p.ControlPlaneOnly {
		logger.From(ctx, logger.MmeLog).Info("opening additional PDN connection", zap.String("apn", apn), zap.Uint8("ebi", p.Ebi))

		m.BeginPDNActivation(ctx, ue, p, uint8(pti), request, esm)

		if err := ueConn.SendProtectedNASTransport(ctx, esm, eps.SHTIntegrityProtectedCiphered); err != nil {
			mme.ReportProtectFailure(ctx, ueConn, "Activate Default EPS Bearer Context Request", err)
			m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))
		}

		return nasreply.Handled()
	}

	req, err := buildERABSetup(p, ue.SetSubscribedUEAMBR(ueAmbr))
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to build E-RAB Setup Request", zap.Error(err))
		m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))

		return nasreply.Handled()
	}

	logger.From(ctx, logger.MmeLog).Info("opening additional PDN connection", zap.String("apn", apn), zap.Uint8("ebi", p.Ebi))

	m.BeginPDNActivation(ctx, ue, p, uint8(pti), request, esm)

	var writeErr error

	if err := ueConn.SendProtected(esm, eps.SHTIntegrityProtectedCiphered, func(wire []byte) error {
		req.ERABToBeSetup[0].NASPDU = s1ap.NASPDU(wire)
		writeErr = ueConn.SendERABSetup(ctx, req)

		return writeErr
	}); err != nil {
		if writeErr == nil {
			mme.ReportProtectFailure(ctx, ueConn, "Activate Default EPS Bearer Context Request", err)
		} else {
			logger.From(ctx, logger.MmeLog).Error("failed to send E-RAB Setup Request", zap.Error(writeErr))
		}

		m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))

		return nasreply.Handled()
	}

	return nasreply.Handled()
}

func resumePDNConnectivity(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, pending *mme.PendingPDNConnectivity) {
	openPDNConnection(ctx, m, ue, ueConn, ueConn.ESMRequest.APN, pending.PTI, eps.PDNType(pending.PDNType), pending.Request)
}

func buildERABSetup(p *mme.PdnConnection, ueAmbr models.Ambr) (*s1ap.ERABSetupRequest, error) {
	sgwTLA, err := ap.TransportLayerAddressFromAddrs(p.SgwFTEID.Addr, p.SgwN3IPv6)
	if err != nil {
		return nil, fmt.Errorf("failed to encode S-GW transport layer address: %w", err)
	}

	ambr := s1ap.UEAggregateMaximumBitRate{DL: s1ap.BitRate(ueAmbr.Downlink.Bps()), UL: s1ap.BitRate(ueAmbr.Uplink.Bps())}

	return &s1ap.ERABSetupRequest{
		UEAggregateMaximumBitRate: &ambr,
		ERABToBeSetup: []s1ap.ERABToBeSetupItemBearerSUReq{{
			ERABID: s1ap.ERABID(p.Ebi),
			QoS: s1ap.ERABLevelQoSParameters{
				QCI: s1ap.QCI(p.Qci),
				ARP: mme.BearerARP(p.Arp),
			},
			TransportLayerAddress: sgwTLA,
			GTPTEID:               s1ap.GTPTEID(p.SgwFTEID.TEID),
		}},
	}, nil
}

// handlePDNDisconnectRequest releases one of a UE's PDN connections at its request
// (TS 24.301 §6.5.2; TS 23.401 §5.10.3). The UE names the PDN by its default
// bearer's Linked EPS Bearer Identity. The last PDN connection cannot be
// disconnected this way — the UE detaches instead (ESM cause #49).
func handlePDNDisconnectRequest(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, req *eps.PDNDisconnectRequest) nasreply.Disposition {
	pti := req.PTI

	if cause := esmRequestHeaderCause(uint8(pti), uint8(req.EPSBearerIdentity)); cause != 0 {
		logger.From(ctx, logger.MmeLog).Info("PDN disconnect rejected: invalid ESM header", zap.Uint8("pti", uint8(pti)),
			zap.Uint8("header_ebi", uint8(req.EPSBearerIdentity)), logger.ESMCause(cause.String()))
		rejectPDNDisconnect(ctx, ueConn, uint8(pti), cause)

		return nasreply.Handled()
	}

	p := m.LookupPDN(ue, uint8(req.LinkedEPSBearerIdentity))
	if p == nil {
		logger.From(ctx, logger.MmeLog).Info("PDN disconnect rejected: unknown linked EPS bearer", zap.Uint8("linked_ebi", uint8(req.LinkedEPSBearerIdentity)))
		rejectPDNDisconnect(ctx, ueConn, uint8(pti), eps.ESMCauseRequestRejectedUnspecified)

		return nasreply.Handled()
	}

	numPDNs := ue.PDNCount()

	if numPDNs <= 1 {
		logger.From(ctx, logger.MmeLog).Info("PDN disconnect rejected: last PDN connection", zap.Uint8("linked_ebi", uint8(req.LinkedEPSBearerIdentity)))
		rejectPDNDisconnect(ctx, ueConn, uint8(pti), eps.ESMCauseLastPDNDisconnectionNotAllow)

		return nasreply.Handled()
	}

	logger.From(ctx, logger.MmeLog).Info("disconnecting PDN connection", zap.String("apn", p.Apn), zap.Uint8("ebi", p.Ebi))
	m.DisconnectBearer(ctx, ue, p, eps.ESMCauseRegularDeactivation, uint8(pti), models.ReleaseFor(models.ReleaseUERequested))

	return nasreply.Handled()
}

// rejectPDNDisconnect refuses a PDN DISCONNECT REQUEST with an ESM cause
// (TS 24.301 §6.5.2.4).
func rejectPDNDisconnect(ctx context.Context, ueConn *mme.UeConn, pti uint8, cause eps.ESMCause) {
	ueConn.SendDownlinkProtected(ctx, &eps.PDNDisconnectReject{
		PTI:   nas.ProcedureTransactionIdentity(pti),
		Cause: cause,
	})
}

// handleActivateDefaultBearerAccept confirms a PDN connection once the UE
// accepts the network's ACTIVATE DEFAULT EPS BEARER CONTEXT REQUEST (TS 24.301
// §6.4.1).
func handleActivateDefaultBearerAccept(ctx context.Context, m *mme.MME, ue *mme.UeContext, accept *eps.ActivateDefaultEPSBearerContextAccept) nasreply.Disposition {
	p := m.LookupPDN(ue, uint8(accept.EPSBearerIdentity))
	if p == nil {
		logger.From(ctx, logger.MmeLog).Warn("Activate Default Accept for an unknown EPS bearer", zap.Uint8("ebi", uint8(accept.EPSBearerIdentity)))

		return nasreply.Silent(nasreply.ReasonNoContext)
	}

	m.CompletePDNActivation(ue, p)

	if p.ControlPlaneOnly {
		if err := m.Session.BindControlPlane(ctx, p.SessionRef); err != nil {
			logger.From(ctx, logger.MmeLog).Warn("could not bind the PDN connection to the control plane", zap.Uint8("ebi", p.Ebi), zap.Error(err))
		}
	}

	if cause, ok := fiveGSMCauseFromPCOs(accept.ProtocolConfigurationOptions, accept.ExtendedProtocolConfigurationOptions); ok {
		logger.From(ctx, logger.MmeLog).Warn("UE discarded the mapped 5GS QoS parameters of the PDN connection", zap.String("apn", p.Apn), logger.FiveGSMCause(cause))
	}

	logger.From(ctx, logger.MmeLog).Info("PDN connection active", zap.String("apn", p.Apn), zap.Uint8("ebi", p.Ebi))

	return nasreply.Handled()
}

// handleActivateDefaultBearerReject releases an additional PDN connection the UE
// refused (TS 24.301 §6.4.1.5).
func handleActivateDefaultBearerReject(ctx context.Context, m *mme.MME, ue *mme.UeContext, rej *eps.ActivateDefaultEPSBearerContextReject) nasreply.Disposition {
	if p := m.LookupPDN(ue, uint8(rej.EPSBearerIdentity)); p != nil {
		logger.From(ctx, logger.MmeLog).Info("UE rejected an additional PDN connection; releasing it", zap.Uint8("ebi", p.Ebi), logger.ESMCause(rej.Cause.String()))
		m.StopESMGuard(p)
		m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure).WithRanNas(models.ReceivedESMCause(uint8(rej.Cause))))
	}

	return nasreply.Handled()
}

// rejectPDNConnectivity refuses a PDN CONNECTIVITY REQUEST with an ESM cause
// (TS 24.301 §6.5.1.4).
func rejectPDNConnectivity(ctx context.Context, ueConn *mme.UeConn, pti uint8, cause eps.ESMCause) {
	rejectPDNConnectivityWithBackoff(ctx, ueConn, pti, cause, nil)
}

func rejectPDNConnectivityWithBackoff(ctx context.Context, ueConn *mme.UeConn, pti uint8, cause eps.ESMCause, backoff *nas.GPRSTimer3) {
	ueConn.SendDownlinkProtected(ctx, &eps.PDNConnectivityReject{
		PTI:          nas.ProcedureTransactionIdentity(pti),
		Cause:        cause,
		BackoffTimer: backoff,
	})
}
