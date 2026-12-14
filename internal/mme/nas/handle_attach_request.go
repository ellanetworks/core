// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/nasreply"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"go.uber.org/zap"
)

// plain is the message as it arrived, kept for the byte-exact comparison that
// recognises a retransmitted ATTACH REQUEST (TS 24.301 §5.5.1.2.7 d).
func handleAttachRequest(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, req *eps.AttachRequest, plain []byte, integrityVerified bool) nasreply.Disposition {
	// A network-initiated detach is in progress ("re-attach not required", no EMM
	// cause): ignore a colliding ATTACH REQUEST, leaving the detach in progress
	// (TS 24.301 §5.5.2.3.4 case d). The MME's only network-initiated detach is
	// subscriber deletion, so a re-attach would fail authentication regardless.
	if ue.EMMState() == mme.EMMDeregistrationInitiated {
		logger.From(ctx, logger.MmeLog).Info("ignoring Attach Request during network-initiated detach")

		return nasreply.Silent(nasreply.ReasonOutOfState)
	}

	// An ATTACH REQUEST received after the ATTACH ACCEPT was sent and before ATTACH
	// COMPLETE arrives (TS 24.301 §5.5.1.2.7 case d): if its IEs are identical to the
	// one being served, it is a retransmission — resend the ATTACH ACCEPT and restart
	// T3450 without re-authenticating. Differing IEs fall through to supersede the
	// earlier attach with the new one.
	if ue.RegStep() == mme.RegStepContextSetup && bytes.Equal(plain, ueConn.AttachRequestPlain) {
		logger.From(ctx, logger.MmeLog).Info("duplicate Attach Request with identical IEs; resending Attach Accept")
		ueConn.ResendAttachAccept(ctx)

		return nasreply.Handled()
	}

	// TS 24.301 §5.5.1.2.7 case e: an identical retransmission before the accept is ignored.
	if step := ue.RegStep(); step == mme.RegStepAuthenticating || step == mme.RegStepSecurityMode {
		if len(plain) > 0 && bytes.Equal(plain, ueConn.AttachRequestPlain) {
			logger.From(ctx, logger.MmeLog).Info("duplicate Attach Request with identical IEs before Attach Accept; ignoring (TS 24.301 §5.5.1.2.7 case e)")

			return nasreply.Handled()
		}
	}

	operator, err := m.Operator(ctx)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to read the operator configuration for attach", zap.Error(err))
		return nasreply.Handled()
	}

	// The UE's serving cell must be in this MME's served area, or ATTACH REJECT #12
	// (ServesTAI, TS 24.301 §5.5.1.2.5).
	if served, err := operator.ServesTAI(ueConn.ServingTAI); err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to evaluate serving TAI for attach", zap.Error(err))
		return nasreply.Handled()
	} else if !served {
		logger.From(ctx, logger.MmeLog).Info("Attach rejected [Tracking area not allowed]")
		rejectAttach(ctx, m, ue, ueConn, eps.EMMCauseTrackingAreaNotAllowed)

		return nasreply.Handled()
	}

	if req.EPSAttachType == eps.AttachTypeEPSEmergency {
		logger.From(ctx, logger.MmeLog).Info("Attach rejected [emergency attach not supported]")
		rejectAttach(ctx, m, ue, ueConn, eps.EMMCauseNoSuitableCellsInTrackingArea)

		return nasreply.Handled()
	}

	// An Attach without verified integrity is replayed to the UE as a HashMME in
	// the SECURITY MODE COMMAND, so the UE can detect tampering (TS 24.301 §5.4.3.2).
	ueConn.HashMMERequired = !integrityVerified

	ingestAttachRequest(ctx, ue, ueConn, req)

	ueConn.AttachRequestPlain = plain

	// The attach procedure is under way until ATTACH COMPLETE (TS 24.301 §5.1.3.2):
	// EMM-REGISTERED-INITIATED. An attach supersedes any prior state.
	ue.TransitionTo(ctx, mme.EMMRegistrationInitiated)

	// An adopted native-GUTI re-attach reuses the held EPS security context, so
	// authentication and the security mode procedure are skipped (TS 24.301 §4.4.3,
	// §5.4.3.3). Its old EPS bearers are deleted (§5.5.1.2.7 f) before the new
	// default bearer is activated.
	if ue.Secured() && integrityVerified {
		ue.PinKeNBFreshness()
		m.ReleaseAllSessions(ctx, ue, models.ReleaseFor(models.ReleaseDeregistration))
		activateDefaultBearer(ctx, m, ue, ueConn)

		return nasreply.Handled()
	}

	if imsi := req.EPSMobileIdentity.IMSI; imsi != nil {
		m.SetIMSI(ue, string(*imsi))
		startAuthentication(ctx, m, ue, ueConn, operator.PLMN())

		return nasreply.Handled()
	}

	// A foreign or unknown GUTI cannot be resolved locally, so ask the UE for its
	// IMSI.
	ueConn.SendGuardedMessage(ctx, "Identity Request", &eps.IdentityRequest{IdentityType: 1})

	return nasreply.Handled()
}

// ingestAttachRequest records the attach parameters the rest of the procedure
// needs.
func ingestAttachRequest(ctx context.Context, ue *mme.UeContext, ueConn *mme.UeConn, req *eps.AttachRequest) {
	ue.SetUESecurityCapability(req.UENetworkCapability, req.MSNetworkCapability, mme.MintAuthProofForAttachRequest())
	ue.CombinedAttach = req.EPSAttachType == eps.AttachTypeCombined
	ueConn.SMSOnlyRequested = req.AdditionalUpdateType != nil && req.AdditionalUpdateType.AUTV
	ue.SetCIoT(mme.DecideCIoT(req.UENetworkCapability, req.AdditionalUpdateType))
	// The DRX parameter is not modelled by the codec, so it arrives among the
	// message's preserved elements (TS 24.301 §8.2.4.5).
	ue.DRXParameter = preservedValue(req.Unrecognized, ieiDRXParameter)
	ueConn.PowerSavingRequest = mme.PowerSavingRequest{
		PowerSavingRequest:    req.PowerSavingRequest,
		ExtendedPeriodicTimer: req.MSNetworkFeatureSupport != nil && *req.MSNetworkFeatureSupport,
	}

	if req.VoiceDomainPreference != nil {
		ue.SetUsageSetting(req.VoiceDomainPreference.UsageSetting)
	}

	// The requested PDN type, APN and transaction identity ride in the PDN
	// Connectivity Request inside the ESM container; absent or unparsable, the PDN
	// type defaults to IPv4 and the APN stays empty (the default policy).
	ueConn.ESMRequest.PDNType = uint8(eps.PDNTypeIPv4)
	ueConn.ESMRequest.APN = ""
	ueConn.ESMRequest.PTI = 0
	ueConn.ESMRequest.PDUSessionID = 0
	ueConn.ESMRequest.Type = eps.RequestTypeInitialRequest
	ueConn.ESMRequest.PCSCF = nas.PCSCFRequest{}
	// An abandoned deferral's abort would otherwise emit a reject naming the
	// earlier transaction.
	ueConn.StopESMInfoGuard()
	ueConn.TakeESMInfoWait()

	// A syntactically incorrect optional element leaves the rest of the message
	// usable (TS 24.301 §7.7.1), so only a hard failure falls back to the
	// defaults above.
	if pc, err := eps.ParsePDNConnectivityRequest(req.ESMMessageContainer); decoded(ctx, "PDNConnectivityRequest", err) && pc != nil {
		ueConn.ESMRequest.PTI = pc.PTI

		if pc.PDNType != 0 {
			ueConn.ESMRequest.PDNType = uint8(pc.PDNType)
		}

		if pc.AccessPointName != nil {
			ueConn.ESMRequest.APN = strings.ToLower(string(*pc.AccessPointName))
		}

		ueConn.ESMRequest.PDUSessionID = pduSessionIDFromPCOs(pc.ProtocolConfigurationOptions, pc.ExtendedProtocolConfigurationOptions)
		ueConn.ESMRequest.ProtocolOpts, _ = protocolOptionsFromPCOs(pc.ProtocolConfigurationOptions, pc.ExtendedProtocolConfigurationOptions)
		ueConn.ESMRequest.PCSCF, _ = pcscfRequestFromPCOs(pc.ProtocolConfigurationOptions, pc.ExtendedProtocolConfigurationOptions)

		if pc.RequestType != 0 {
			ueConn.ESMRequest.Type = pc.RequestType
		}

		if pc.ESMInformationTransferFlag != nil && *pc.ESMInformationTransferFlag {
			ueConn.AwaitESMInformation(uint8(pc.PTI), nil)
		}
	}
}

// resolveAttachContext resolves the UE context an ATTACH REQUEST runs on BEFORE the
// message is decoded, so the decode verifies against the right keys and integrity is
// settled once. A native GUTI whose MAC verifies against a held EPS security
// context adopts it (authentication and the
// security mode procedure are then skipped, TS 24.301 §4.4.3); any other Attach stays
// on the fresh context ue. It returns drop=true only for a colliding Attach during a
// network-initiated detach (TS 24.301 §5.5.2.3.4 case d), which the caller drops.
func resolveAttachContext(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, nas []byte) (*mme.UeContext, bool) {
	body := nas
	if sht, err := eps.PeekSecurityHeaderType(nas); err == nil && sht != eps.SHTPlain {
		if len(nas) < 6 {
			return ue, false
		}

		body = nas[6:]
	}

	req, err := eps.ParseAttachRequest(body)
	if !decoded(ctx, "AttachRequest", err) {
		return ue, false
	}

	guti := req.EPSMobileIdentity.GUTI
	if guti == nil || !m.ServesGUTI(ctx, *guti) {
		return ue, false
	}

	existing, ok := m.LookupUeByMTMSI(binary.BigEndian.Uint32(guti.TMSI[:]))
	if !ok || !existing.Secured() || existing == ue {
		return ue, false
	}

	// A native-GUTI re-attach for a UE being network-detached is ignored, not reused
	// (TS 24.301 §5.5.2.3.4 case d).
	if existing.EMMState() == mme.EMMDeregistrationInitiated {
		logger.From(ctx, logger.MmeLog).Info("ignoring native-GUTI Attach during network-initiated detach")

		return nil, true
	}

	// Verify the Attach MAC against the held context BEFORE adopting it (TS 24.301):
	// only the genuine holder of the keys reuses the context, so an unverified Attach
	// citing a victim's GUTI stays on the fresh context and never moves the victim.
	if _, _, err := existing.TryUnprotectUplink(nas); err != nil {
		return ue, false
	}

	// Authentic returning UE: rebind the connection onto the held context (the same
	// AttachUeConn primitive the S-TMSI resume uses; it detaches the discarded transient
	// context). The uplink NAS COUNT and secure exchange are committed by the subsequent
	// decode against this context, not here (TS 24.301 §4.4.3, §5.4.3.3).
	m.AttachUeConn(ctx, existing, ueConn)

	logger.From(ctx, logger.MmeLog).Info("Attach with valid native GUTI: reusing security context, skipping authentication")

	return existing, false
}

// rejectAttach sends ATTACH REJECT (TS 24.301) with the given EMM
// cause, then releases the UE's S1 context.
func rejectAttach(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, cause eps.EMMCause) {
	sendAttachReject(ctx, m, ue, ueConn, cause, nil)
}

func rejectAttachESM(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, pti uint8, esmCause eps.ESMCause) {
	rejectAttachESMWithBackoff(ctx, m, ue, ueConn, pti, esmCause, nil)
}

func rejectAttachESMWithBackoff(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, pti uint8, esmCause eps.ESMCause, backoff *nas.GPRSTimer3) {
	esm, err := (&eps.PDNConnectivityReject{PTI: nas.ProcedureTransactionIdentity(pti), Cause: esmCause, BackoffTimer: backoff}).MarshalBinary()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to build the PDN Connectivity Reject carried by an Attach Reject", zap.Error(err))

		esm = nil
	}

	sendAttachReject(ctx, m, ue, ueConn, eps.EMMCauseESMFailure, esm)
}

func sendAttachReject(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, cause eps.EMMCause, esm []byte) {
	sendAttachRejection(ctx, m, ue, ueConn, &mme.Rejection{Cause: cause}, esm)
}

func sendAttachRejection(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, r *mme.Rejection, esm []byte) {
	logger.LogRegistrationAttempt(ctx, logger.MmeLog, metrics.RAT4G, ueConn.RadioID(), attachTypeName(ue), m.IsRoamer(ctx, ue), logger.RegistrationRejected,
		logger.Cause(r.Cause.String()))
	ueConn.StopNASGuard(ctx)

	reject := &eps.AttachReject{Cause: r.Cause, ESMMessageContainer: esm, ExtendedEMMCause: r.Extended}

	if timer, err := nas.GPRSTimer2FromDuration(mme.T3402Backoff); err == nil {
		reject.T3402 = &timer
	}

	if r.BackOff > 0 {
		if timer, err := nas.GPRSTimer2FromDuration(r.BackOff); err == nil {
			reject.T3346 = &timer
		}
	}

	// A secured UE discards an unprotected downlink (TS 24.301 §4.4.4.2); the
	// plain form is for the rejects preceding security activation.
	ueConn.SendDownlink(ctx, reject)

	m.ReleaseUEContext(ctx, ue, ueConn, mme.CauseNASUnspecified)
}

// attachTypeName is the registration-metric type label for a UE's attach (TS 24.301).
func attachTypeName(ue *mme.UeContext) string {
	if ue.CombinedAttach {
		return "Combined Attach"
	}

	return "Attach"
}

// ieiDRXParameter is the DRX parameter's IEI in an ATTACH REQUEST
// (TS 24.301 table 8.2.4.1).
const ieiDRXParameter uint8 = 0x5C

// preservedValue returns the value of the preserved element with this IEI, or
// nil when the message carried none.
func preservedValue(unrec []nas.RawIE, iei uint8) []byte {
	for _, ie := range unrec {
		if ie.IEI == iei {
			return ie.Value
		}
	}

	return nil
}
