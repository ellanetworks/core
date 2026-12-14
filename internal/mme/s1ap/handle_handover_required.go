// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"context"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// handleHandoverRequired starts S1 handover preparation toward the target eNB,
// or replies HANDOVER PREPARATION FAILURE (TS 36.413 §8.4.1).
func handleHandoverRequired(ctx context.Context, m *mme.MME, radio *mme.Radio, value []byte) {
	req, err := s1ap.ParseHandoverRequired(value)
	if err != nil {
		rejectWithFailure(ctx, m, radio.Conn, s1ap.ProcHandoverPreparation, err,
			func(cause s1ap.Cause, diag *s1ap.CriticalityDiagnostics) ([]byte, error) {
				mmeID, enbID := rejectedUEIDs(err)

				return (&s1ap.HandoverPreparationFailure{
					MMEUES1APID: mmeID, ENBUES1APID: enbID, Cause: &cause, CriticalityDiagnostics: diag,
				}).Marshal()
			}, mme.S1APProcedureHandoverPreparationFailure)

		return
	}

	ue, ueConn, ok := resolveUE(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID)
	if !ok {
		return
	}

	reportDiagnostics(ctx, m, radio.Conn, s1ap.ProcHandoverPreparation, s1ap.TriggeringInitiatingMessage, ueAssociated(ueConn.MMEUES1APID, ueConn.ENBUES1APID()), req.Diagnostics())

	ue.TouchLastSeen()

	if !ue.Secured() || !ue.HasKASME() {
		logger.From(ctx, logger.MmeLog).Warn("Handover Required for a UE without a security context",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHandoverNoSecurity)

		return
	}

	if ue.NBIoT() || (req.TargetID.TargeteNBID != nil && m.NBIoTTAI(req.TargetID.TargeteNBID.SelectedTAI)) {
		logger.From(ctx, logger.MmeLog).Warn("Handover Required to or from NB-IoT",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHOTargetNotAllowed)

		return
	}

	if req.HandoverType == s1ap.HandoverTypeEPSToFiveGS {
		handoverRequiredToFiveGS(ctx, m, radio, req, ue, ueConn)

		return
	}

	if req.HandoverType != s1ap.HandoverTypeIntraLTE {
		logger.From(ctx, logger.MmeLog).Warn("Handover Required for an unsupported handover type",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)), zap.Uint8("handover_type", uint8(req.HandoverType)))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHOTargetNotAllowed)

		return
	}

	if req.TargetID.TargeteNBID == nil {
		logger.From(ctx, logger.MmeLog).Warn("intra-LTE Handover Required whose target is not an eNB",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeUnknownTargetID)

		return
	}

	targetID, err := mme.RanNodeID(req.TargetID.TargeteNBID.GlobalENBID)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("Handover Required for a target eNB that cannot be decoded",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)), zap.Error(err))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeUnknownTargetID)

		return
	}

	target, ok := m.FindConnectedRadioByRanID(targetID)
	if !ok {
		logger.From(ctx, logger.MmeLog).Warn("Handover Required for an unknown target eNB",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)), zap.Stringer("target_enb", targetID))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeUnknownTargetID)

		return
	}

	if target.Conn == radio.Conn {
		logger.From(ctx, logger.MmeLog).Warn("Handover Required targets the source eNB",
			logger.MMEUeS1apID(uint32(req.MMEUES1APID)))
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHOTargetNotAllowed)

		return
	}

	direct := req.DirectForwardingPathAvailability != nil

	bearers, candidates, ok := mme.HandoverBearers(ue, true)
	if !ok {
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHandoverPrepUnspecific)
		return
	}

	ueAMBR := handoverUEAMBR(ue)

	targetMMEID, newNH, newNCC, ok := m.PrepareHandover(ue, target.Conn, req.MMEUES1APID, candidates, direct, ueAMBR)
	if !ok {
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHandoverPrepUnspecific)
		return
	}

	// Relay the source's Cause to the target. Cause is mandatory in a HANDOVER REQUEST,
	// so an omitted one is replaced here (TS 36.413 §9.1.5.5).
	cause := req.Cause
	if cause == nil {
		cause = s1ap.Ptr(causeHandoverPrepUnspecific)
	}

	hoReq := &s1ap.HandoverRequest{
		MMEUES1APID:            targetMMEID,
		HandoverType:           s1ap.HandoverTypeIntraLTE,
		Cause:                  cause,
		UEAMBR:                 ueAMBR,
		ERABToBeSetup:          bearers,
		SourceToTarget:         req.SourceToTarget,
		UESecurityCapabilities: handoverSecurityCapabilities(ue),
		SecurityContext:        s1ap.SecurityContext{NextHopChainingCount: newNCC, NextHopParameter: s1ap.SecurityKey(newNH)},
		CEModeBRestricted:      ue.CEModeBRestricted(),
	}

	traceActivation, err := m.HandoverTraceActivation(ue)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("could not build Trace Activation for the Handover Request", zap.Error(err))
	}

	hoReq.TraceActivation = traceActivation

	b, err := hoReq.Marshal()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to marshal Handover Request", zap.Error(err))
		m.ClearHandover(ue)
		mme.SendHandoverPreparationFailure(ctx, m, radio.Conn, req.MMEUES1APID, req.ENBUES1APID, causeHandoverPrepUnspecific)

		return
	}

	logger.From(ctx, logger.MmeLog).Info("Handover Request",
		zap.Uint32("target_mme_ue_s1ap_id", uint32(targetMMEID)),
		zap.Stringer("target_enb", targetID),
		zap.Int("e_rabs", len(bearers)),
		zap.Bool("direct_forwarding", direct))
	_ = m.SendToRadio(ctx, target.Conn, mme.S1APProcedureHandoverRequest, b)

	// Arm the guard after the HANDOVER REQUEST is sent, so the timer cannot race the
	// outbound request (TS 36.413 §8.4).
	m.SuperviseHandover(ue)
}

func handoverUEAMBR(ue *mme.UeContext) s1ap.UEAggregateMaximumBitRate {
	return mme.S1APUEAMBR(ue.RANUEAMBR())
}

func handoverSecurityCapabilities(ue *mme.UeContext) s1ap.UESecurityCapabilities {
	uecap := ue.UeNetCap()

	return mme.S1apSecurityCapabilities(uecap)
}
