// SPDX-FileCopyrightText: Ella Networks Inc.
// Copyright 2019 free5GC.org
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"context"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/models"
	smfNas "github.com/ellanetworks/core/internal/smf/nas"
	"github.com/ellanetworks/core/internal/smf/ngap"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	libngap "github.com/ellanetworks/core/ngap"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func nasToNgapPDUSessionType(nasType uint8) libngap.PDUSessionType {
	switch nasType {
	case uint8(fgs.PDUSessionTypeIPv6):
		return libngap.PDUSessionTypeIPv6
	case uint8(fgs.PDUSessionTypeIPv4v6):
		return libngap.PDUSessionTypeIPv4v6
	default:
		return libngap.PDUSessionTypeIPv4
	}
}

// CreateSmContext establishes a new 5G PDU session from the UE's NAS
// establishment request, returning the SM context ref or a NAS reject message.
func (s *SMF) CreateSmContext(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, dnn string, snssai *models.Snssai, requestType fgs.RequestType, n1Msg []byte, epsBearerIdentity uint8, target *HPLMNTarget) (string, []byte, error) {
	ctx, span := tracer.Start(ctx, "smf/create_session",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attrs.SUPI(supi.String()),
			attrs.PDUSessionID(pduSessionID),
			attrs.DNN(dnn),
		),
	)
	defer span.End()

	// UE-assignable PDU session identity values are 1..15 (TS 24.007
	// §11.2.3.1b); larger values would alias the converged-id range that names
	// 4G PDN connections (AccessType.keyID).
	if pduSessionID < 1 || pduSessionID > 15 {
		return "", nil, fmt.Errorf("PDU session id %d out of range (1..15)", pduSessionID)
	}

	// Decode before any state changes so a failure can still build a reject. A
	// message that will not decode draws a protocol error; a well-formed message
	// of the wrong type is a protocol-state mismatch.
	msg, err := fgs.ParseMessage(n1Msg)
	if err != nil && !nas.SoftOnly(err) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to decode NAS message")

		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentReject(fgs.PDUSessionID(pduSessionID), 0, fgs.GSMCauseProtocolErrorUnspecified)
		if buildErr != nil {
			return "", nil, fmt.Errorf("error decoding NAS message: %v (build reject failed: %v)", err, buildErr)
		}

		return "", rsp, fmt.Errorf("error decoding NAS message: %v", err)
	}

	// A message type this codec does not model draws a 5GSM STATUS naming that,
	// not a reject of a procedure the UE never started: TS 24.501 §7.4 has the
	// network ignore such a message except to return a STATUS with cause #97,
	// where #98 reports a message the receiver does understand arriving in the
	// wrong state.
	if unknown, isUnknown := msg.(*fgs.UnknownGSMMessage); isUnknown {
		rsp, buildErr := smfNas.BuildGSM5GSMStatus(unknown.PDUSessionID, unknown.PTI,
			fgs.GSMCauseMessageTypeNonExistentOrNotImplemented)
		if buildErr != nil {
			return "", nil, fmt.Errorf("unimplemented 5GSM message type %#02x (build 5GSM STATUS failed: %v)", uint8(unknown.Type), buildErr)
		}

		return "", rsp, fmt.Errorf("unimplemented 5GSM message type %#02x", uint8(unknown.Type))
	}

	req, ok := msg.(*fgs.PDUSessionEstablishmentRequest)
	if !ok {
		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentReject(fgs.PDUSessionID(pduSessionID), 0, fgs.GSMCauseMessageTypeNotCompatibleWithTheProtocolState)
		if buildErr != nil {
			return "", nil, fmt.Errorf("unexpected NAS message %T (build reject failed: %v)", msg, buildErr)
		}

		return "", rsp, fmt.Errorf("unexpected NAS message: %T", msg)
	}

	// Police the PTI before allocating any state (TS 24.501 §7.3.1): an
	// unassigned PTI yields a 5GSM STATUS (#81); a reserved PTI is ignored —
	// no context and no response.
	reqPTI := req.PTI

	switch verdict, cause := smfNas.PolicePTI(fgs.MsgPDUSessionEstablishmentRequest, uint8(reqPTI), func(uint8) bool { return false }); verdict {
	case smfNas.PTIIgnore:
		return "", nil, nil
	case smfNas.PTIRespondStatus:
		rsp, buildErr := smfNas.BuildGSM5GSMStatus(fgs.PDUSessionID(pduSessionID), reqPTI, cause)
		if buildErr != nil {
			return "", nil, fmt.Errorf("build 5GSM STATUS failed: %v", buildErr)
		}

		return "", rsp, nil
	}

	// Record exactly one establishment outcome per attempt; the returns above are
	// not establishment attempts, so they precede this defer.
	var establishmentResult string

	defer func() {
		recordSessionEstablishmentResult(ctx, metrics.RAT5G, target != nil, establishmentResult,
			logger.DNN(dnn), logger.PDUSessionID(pduSessionID))
	}()

	if isTransferRequest(requestType) {
		establishmentResult = metrics.ResultAccept

		ref, rsp, err := s.transferTo5GS(ctx, supi, pduSessionID, dnn, snssai, requestType, req, uint8(reqPTI), epsBearerIdentity, target)
		if err != nil {
			establishmentResult = metrics.ResultReject
		}

		return ref, rsp, err
	}

	s.supersedeIdentityHolders(ctx, supi, SessionIdentity{PDUSessionID: pduSessionID, EBI: epsBearerIdentity}, Access5G)

	if emergencyRequest(requestType) {
		s.replaceEmergencySessions(ctx, supi, Access5G)
	}

	inputs, err := s.prepareSession(ctx, supi, snssai, dnn, sessionRequestOf(requestType))
	if err != nil {
		establishmentResult = metrics.ResultReject

		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentReject(fgs.PDUSessionID(pduSessionID), reqPTI, establishmentRejectCause(err))
		if buildErr != nil {
			return "", nil, fmt.Errorf("failed to find subscriber policy: %v (build reject failed: %v)", err, buildErr)
		}

		return "", rsp, fmt.Errorf("failed to find subscriber policy: %v", err)
	}

	hplmnSub, err := s.openHPLMNSubscription(ctx, supi, pduSessionID, dnn, inputs.visitor, target)
	if err != nil {
		establishmentResult = metrics.ResultReject

		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentReject(fgs.PDUSessionID(pduSessionID), reqPTI, hplmnRejectCause(err))
		if buildErr != nil {
			return "", nil, fmt.Errorf("home network refused the session: %v (build reject failed: %v)", err, buildErr)
		}

		return "", rsp, fmt.Errorf("home network refused the session: %w", err)
	}

	hplmnBound := false

	var (
		rules    *HPLMNRules
		homePLMN models.PlmnID
	)

	if hplmnSub != nil {
		defer func() {
			if !hplmnBound {
				hplmnSub.Close()
			}
		}()

		r := hplmnSub.Rules()
		rules, homePLMN = &r, target.HPLMN
		inputs.subscribed = rules.capQoS(inputs.subscribed)
	}

	policy := inputs.policy

	requestedType := fgs.PDUSessionTypeIPv4
	if req.PDUSessionType != nil {
		requestedType = fgs.PDUSessionType(normalisePDUSessionType(uint8(*req.PDUSessionType)))
	}

	typePolicy, singleAddress := restrictToHPLMN(policy, uint8(requestedType), rules)

	negotiatedType, err := s.negotiatePDUSessionType(ctx, uint8(requestedType), typePolicy)
	if err != nil {
		establishmentResult = metrics.ResultReject

		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentReject(fgs.PDUSessionID(pduSessionID), reqPTI, pduSessionTypeRejectCause(uint8(requestedType), typePolicy))
		if buildErr != nil {
			return "", nil, fmt.Errorf("PDU session type negotiation failed: %v (build reject failed: %v)", err, buildErr)
		}

		return "", rsp, fmt.Errorf("PDU session type negotiation failed: %v", err)
	}

	pco, err := parsePDUSessionRequest(req)
	if err != nil {
		establishmentResult = metrics.ResultReject

		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentReject(fgs.PDUSessionID(pduSessionID), reqPTI, fgs.GSMCauseRequestRejectedUnspecified)
		if buildErr != nil {
			return "", nil, fmt.Errorf("parse PDU session request failed: %v (build reject failed: %v)", err, buildErr)
		}

		return "", rsp, fmt.Errorf("parse PDU session request failed: %v", err)
	}

	sc, err := s.establishSession(ctx, SessionRequest{
		Supi:              supi,
		Identity:          SessionIdentity{PDUSessionID: pduSessionID, EBI: epsBearerIdentity},
		Dnn:               dnn,
		Snssai:            snssai,
		Access:            Access5G,
		PDUType:           negotiatedType,
		Policy:            policy,
		DN:                inputs.dn,
		Subscribed:        inputs.subscribed,
		HomePLMN:          homePLMN,
		HPLMNSubscription: hplmnSub,

		MaxPacketFilters: requestedMaxPacketFilters(req),
		BackoffAllowed:   !emergencyRequest(requestType) && !highPriorityAccess(ctx),
		ControlPlaneOnly: s.amf != nil && s.amf.ControlPlaneOnly(supi),
	})
	hplmnBound = hplmnSub != nil && sc != nil

	if err != nil {
		establishmentResult = metrics.ResultReject

		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to create SM context")

		cause := fgs.GSMCauseRequestRejectedUnspecified

		switch {
		case errors.Is(err, models.ErrNetworkInstanceUnavailable):
			cause = fgs.GSMCauseInsufficientResourcesForSpecificSliceAndDNN
		case errors.Is(err, ErrDatapathCapacity), errors.Is(err, errUEAddressAllocation):
			cause = fgs.GSMCauseInsufficientResources
		case errors.Is(err, errSessionIdentity):
			cause = fgs.GSMCauseInvalidPDUSessionIdentity
		}

		rsp, buildErr := smfNas.BuildGSMPDUSessionEstablishmentRejectWithBackoff(fgs.PDUSessionID(pduSessionID), reqPTI, cause, capacityBackoff(ctx, err, requestType))
		if buildErr != nil {
			return "", nil, fmt.Errorf("failed to create SM Context: %v (build reject failed: %v)", err, buildErr)
		}

		return "", rsp, fmt.Errorf("failed to create SM Context: %w", err)
	}

	// IPv4v6 narrowed to a single family is signalled in the accept with 5GSM
	// cause #50/#51 (TS 24.501 §6.4.1.3).
	var cause *fgs.GSMCause

	switch narrowPDUType(uint8(requestedType), sc.PDUSessionType) {
	case narrowIPv4Only:
		if !singleAddress {
			cause = new(fgs.GSMCausePDUSessionTypeIPv4OnlyAllowed)
		}
	case narrowIPv6Only:
		cause = new(fgs.GSMCausePDUSessionTypeIPv6OnlyAllowed)
	}

	addrs := &smfNas.PDUSessionAddresses{
		PDUSessionType: fgs.PDUSessionType(sc.PDUSessionType),
		IPv4Address:    sc.PDUIPV4Address,
		IPv6IID:        sc.IPv6IID,
	}

	// The PFCP session is up, so the establishment counts as an accept even if
	// the N1N2 delivery below fails.
	establishmentResult = metrics.ResultAccept

	if err := s.sendPduSessionEstablishmentAccept(ctx, sc, policy, pco, addrs, uint8(reqPTI), cause, alwaysOnIndication(req.AlwaysOnRequested), sc.EBI); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to send PDU session establishment accept")

		s.abortSession(ctx, sc)

		return "", nil, fmt.Errorf("failed to send pdu session establishment accept n1 message: %v", err)
	}

	return sc.Ref, nil, nil
}

// TS 23.501 clause 5.16.4.9
func (s *SMF) replaceEmergencySessions(ctx context.Context, supi etsi.SUPI, by AccessType) {
	s.mu.RLock()

	var held []*SMContext

	for _, sc := range s.pool {
		if sc.Supi == supi && sc.Emergency {
			held = append(held, sc)
		}
	}

	s.mu.RUnlock()

	for _, sc := range held {
		logger.From(ctx, logger.SmfLog).Info("new emergency session replaces the existing one",
			logger.SUPI(supi.String()), logger.SMContextRef(sc.Ref))
		s.replaceSessionContext(ctx, sc, by, true)
	}
}

func (s *SMF) handlePduSessionContextReplacement(ctx context.Context, smCtxt *SMContext, by AccessType) {
	s.replaceSessionContext(ctx, smCtxt, by, false)
}

func (s *SMF) replaceSessionContext(ctx context.Context, smCtxt *SMContext, by AccessType, clearResources bool) {
	smCtxt.Mutex.Lock()

	var dropped *droppedSource
	if smCtxt.Access != by || clearResources {
		dropped = &droppedSource{
			supi:     smCtxt.Supi,
			access:   smCtxt.Access,
			id:       smCtxt.SessionIdentity,
			upActive: smCtxt.upConnectionActive(),
		}
	}

	// Stop the superseded context's outstanding procedure retransmission.
	smCtxt.stopProcedureTimer()
	smCtxt.abandonPendingLocked()

	if dropped != nil && dropped.access == Access5G && s.amf != nil {
		s.amf.SMContextStatusNotifyRelease(ctx, dropped.supi, dropped.id.PDUSessionID, smCtxt.Ref, sourceN2Release(ctx, dropped))
	}

	s.RemoveSession(ctx, smCtxt.Ref, models.ReleaseFor(models.ReleaseDuplicateSessionID))
	smCtxt.Mutex.Unlock()

	if dropped != nil && dropped.access == Access4G {
		s.dropSourceRouting(ctx, smCtxt.Ref, dropped)
	}
}

// establishmentRejectCause maps a session-policy lookup failure to the 5GSM
// cause of the PDU Session Establishment Reject (TS 24.501 §9.11.4.2): #70 when
// the slice is served but not the DNN, #27 when the DNN is unknown, and the
// generic #31 otherwise.
func establishmentRejectCause(err error) fgs.GSMCause {
	switch {
	case errors.Is(err, ErrDNNNotInSlice):
		return fgs.GSMCauseMissingOrUnknownDNNInASlice
	case errors.Is(err, ErrDNNNotFound):
		return fgs.GSMCauseMissingOrUnknownDNN
	default:
		return fgs.GSMCauseRequestRejectedUnspecified
	}
}

func parsePDUSessionRequest(req *fgs.PDUSessionEstablishmentRequest) (*smfNas.ProtocolConfigurationOptions, error) {
	if req.PDUSessionType != nil {
		t := *req.PDUSessionType
		if t != fgs.PDUSessionTypeIPv4 && t != fgs.PDUSessionTypeIPv6 && t != fgs.PDUSessionTypeIPv4v6 {
			return nil, fmt.Errorf("requested PDUSessionType is invalid: %d", t)
		}
	}

	pco := &smfNas.ProtocolConfigurationOptions{}

	if req.ExtendedPCO != nil {
		pco.IPv4LinkMTURequest = true
		pco.ProtocolRequests = req.ExtendedPCO.ProtocolOptions()
		pco.PCSCFRequest = req.ExtendedPCO.PCSCFRequest()

		for _, id := range req.ExtendedPCO.ContainerIDs() {
			switch id {
			case nas.PCOContainerDNSServerIPv6Address:
				pco.DNSIPv6Request = true
			case nas.PCOContainerDNSServerIPv4Address:
				pco.DNSIPv4Request = true
			}
		}
	}

	return pco, nil
}

// alwaysOnIndication resolves the Always-on PDU session indication for an
// Establishment Accept (TS 24.501 §6.4.1): "not allowed" (APSI 0) when the UE
// requested an always-on session, or omitted (nil) otherwise. The "required"
// value (§6.4.1 a) is not produced because no PDU session is established as
// always-on.
// alwaysOnIndication answers a UE that asked for an always-on PDU session. The
// element is absent unless the UE asked, and TS 24.501 table 9.11.4.3.1 codes the
// answer as "not allowed" — this core grants none (§6.4.1.3).
func alwaysOnIndication(requested *bool) *bool {
	if requested != nil && *requested {
		notAllowed := false
		return &notAllowed
	}

	return nil
}

func (s *SMF) sendPduSessionEstablishmentAccept(
	ctx context.Context,
	smContext *SMContext,
	policy *Policy,
	pco *smfNas.ProtocolConfigurationOptions,
	addrs *smfNas.PDUSessionAddresses,
	pti uint8,
	cause *fgs.GSMCause,
	alwaysOn *bool,
	epsBearerIdentity uint8,
) error {
	ctx, span := tracer.Start(ctx, "smf/send_pdu_session_establishment_accept",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	smContext.Mutex.Lock()
	smContext.establishmentPTI = pti
	smContext.establishmentOutstanding = !smContext.ControlPlaneOnly
	smContext.Mutex.Unlock()

	smContext.Mutex.Lock()
	mapped := smContext.hplmnSnssaiLocked()
	smContext.Mutex.Unlock()

	n1Msg, err := smfNas.BuildGSMPDUSessionEstablishmentAccept(&policy.Ambr, &policy.QosData, smContext.PDUSessionID, pti, smContext.Snssai, mapped, smContext.Dnn, pco, policy.DNS, policy.PCSCF, policy.MTU, cause, addrs, alwaysOn, epsBearerIdentity, smContext.ControlPlaneOnly)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to build PDU session establishment accept")

		return fmt.Errorf("build GSM PDUSessionEstablishmentAccept failed: %v", err)
	}

	if smContext.ControlPlaneOnly {
		if err := s.BindControlPlane(ctx, smContext.Ref); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "failed to bind the session to the control plane")

			return fmt.Errorf("failed to bind the session to the control plane: %v", err)
		}

		if err := s.amf.TransferN1(ctx, smContext.Supi, n1Msg, smContext.PDUSessionID); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "failed to transfer N1 message")

			return fmt.Errorf("failed to send the PDU session establishment accept: %v", err)
		}

		return nil
	}

	ngapPDUType := nasToNgapPDUSessionType(smContext.PDUSessionType)

	n2Msg, err := ngap.BuildPDUSessionResourceSetupRequestTransfer(&policy.Ambr, &policy.QosData, smContext.Tunnel.N3TEID, smContext.Tunnel.N3IPv4, smContext.Tunnel.N3IPv6, ngapPDUType, smContext.EBI, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to build PDU session resource setup request transfer")

		return fmt.Errorf("build PDUSessionResourceSetupRequestTransfer failed: %v", err)
	}

	_, err = s.amf.TransferN1N2(ctx, smContext.Supi, smContext.PDUSessionID, smContext.Snssai, n1Msg, n2Msg)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to transfer N1N2 message")

		return fmt.Errorf("failed to send n1 n2 transfer request: %v", err)
	}

	logger.From(ctx, logger.SmfLog).Debug("Sent n1 n2 transfer request", logger.SUPI(smContext.Supi.String()), logger.PDUSessionID(smContext.PDUSessionID))

	return nil
}

func requestedMaxPacketFilters(req *fgs.PDUSessionEstablishmentRequest) uint16 {
	if req.MaxPacketFilters == nil || *req.MaxPacketFilters < minSignalledMaxPacketFilters {
		return defaultMaxPacketFilters
	}

	return *req.MaxPacketFilters
}
