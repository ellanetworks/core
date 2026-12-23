// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"context"
	"slices"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/per/ap"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// handleHandoverRequestAcknowledge records the target's downlink endpoints and
// sends a HANDOVER COMMAND to the source, or fails the handover when no usable
// bearer was admitted (TS 36.413 §8.4.2).
func handleHandoverRequestAcknowledge(ctx context.Context, m *mme.MME, radio *mme.Radio, value []byte) {
	ack, err := s1ap.ParseHandoverRequestAcknowledge(value)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("failed to decode Handover Request Acknowledge", zap.Error(err))
		return
	}

	reportDiagnostics(ctx, m, radio.Conn, s1ap.ProcHandoverResourceAllocation, s1ap.TriggeringSuccessfulOutcome, nodeLevel(), ack.Diagnostics())

	if ack.MMEUES1APID == nil || ack.ENBUES1APID == nil {
		logger.From(ctx, logger.MmeLog).Warn("Handover Request Acknowledge without both UE S1AP IDs")
		sendErrorIndication(ctx, m, radio.Conn, ack.MMEUES1APID, ack.ENBUES1APID, causeMissingUES1APID)

		return
	}

	mmeUEID, enbUEID := *ack.MMEUES1APID, *ack.ENBUES1APID

	ue, ok := m.LookupUe(mmeUEID)
	if !ok {
		rejectErroneousAPIDs(ctx, m, radio.Conn, mmeUEID, enbUEID, causeUnknownMMEUES1APID)
		return
	}

	ue.TouchLastSeen()

	if !m.MatchAndSetTargetENB(ue, mmeUEID, enbUEID, radio.Conn) {
		logger.From(ctx, logger.MmeLog).Warn("Handover Request Acknowledge with no matching preparation; dropping",
			zap.Uint32("target_mme_ue_s1ap_id", uint32(mmeUEID)))

		return
	}

	m.SetHandoverTargetCEModeB(ue, ack.CEmodeBSupportIndicator != nil)

	if !m.ClaimENBUES1APIDFor(ctx, radio.Conn, enbUEID, ue, "Handover Request Acknowledge reusing an allocated eNB-UE-S1AP-ID") {
		logger.From(ctx, logger.MmeLog).Warn("Handover Request Acknowledge with an eNB-UE-S1AP-ID already allocated to another connection",
			zap.Uint32("target_mme_ue_s1ap_id", uint32(mmeUEID)), logger.ENBUeS1apID(uint32(enbUEID)))
		sendErrorIndication(ctx, m, radio.Conn, &mmeUEID, &enbUEID, causeUnknownENBUES1APID)
		m.FailHandoverToSource(ctx, ue, causeHOFailureInTarget)
		m.ResumeBearerReconfigurationAfterHandover(ctx, ue)

		return
	}

	admitted := make([]mme.AdmittedERAB, 0, len(ack.ERABAdmitted))

	for _, it := range ack.ERABAdmitted {
		addr, ok := enbTransportAddress(it.TransportLayerAddress)
		if !ok {
			logger.From(ctx, logger.MmeLog).Warn("Handover Request Acknowledge E-RAB has an invalid target address; treating as failed",
				zap.Uint32("target_mme_ue_s1ap_id", uint32(mmeUEID)), logger.ERABID(uint8(it.ERABID)))

			continue
		}

		dlAddr, dlTEID := forwardingPair(it.DLTransportLayerAddr, it.DLGTPTEID)
		ulAddr, ulTEID := forwardingPair(it.ULTransportLayerAddr, it.ULGTPTEID)

		admitted = append(admitted, mme.AdmittedERAB{
			Ebi:              uint8(it.ERABID),
			EnbFTEID:         models.FTEID{TEID: uint32(it.GTPTEID), Addr: addr},
			DLForwardingAddr: dlAddr,
			DLForwardingTEID: dlTEID,
			ULForwardingAddr: ulAddr,
			ULForwardingTEID: ulTEID,
		})
	}

	targetCauses := failedERABCauses(ack.ERABFailedToSetup)

	if !slices.ContainsFunc(admitted, func(a mme.AdmittedERAB) bool { return m.LookupPDN(ue, a.Ebi) != nil }) {
		logger.From(ctx, logger.MmeLog).Warn("Handover Request Acknowledge admitted no default bearer; rejecting handover (TS 23.401 §5.5.1.2.2)",
			zap.Uint32("target_mme_ue_s1ap_id", uint32(mmeUEID)), zap.Int("admitted", len(admitted)))
		mme.SendUEContextRelease(ctx, m, radio.Conn, mmeUEID, enbUEID, true, causeHOFailureInTarget)
		m.FailHandoverToSource(ctx, ue, causeHOFailureInTarget)
		m.ResumeBearerReconfigurationAfterHandover(ctx, ue)

		return
	}

	prep, ok := m.MarkHandoverPrepared(ue, mmeUEID, radio.Conn, admitted)
	if !ok {
		return
	}

	if prep.SourceConn == nil {
		logger.From(ctx, logger.MmeLog).Info("Forward Relocation Response",
			zap.Uint32("target_mme_ue_s1ap_id", uint32(mmeUEID)),
			zap.Int("admitted", len(admitted)),
			zap.Int("not_admitted", len(prep.Unadmitted)))
		m.FinishRelocationPreparation(ue, ack.TargetToSource, prep.Unadmitted)

		return
	}

	var forwarding []s1ap.ERABDataForwardingItem
	if prep.DirectForwarding {
		forwarding = forwardingItems(admitted)
	} else {
		forwarding = forwardingItems(relayForwardingThroughUPF(ctx, m, ue, admitted))
	}

	cmd := &s1ap.HandoverCommand{
		MMEUES1APID:                 prep.SourceMMEID,
		ENBUES1APID:                 prep.SourceENBID,
		HandoverType:                s1ap.HandoverTypeIntraLTE,
		ERABSubjecttoDataForwarding: forwarding,
		ERABToRelease:               releaseItems(prep.Unadmitted, targetCauses),
		TargetToSource:              ack.TargetToSource,
	}

	b, err := cmd.Marshal()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to marshal Handover Command", zap.Error(err))
		return
	}

	logger.From(ctx, logger.MmeLog).Info("Handover Command",
		logger.MMEUeS1apID(uint32(prep.SourceMMEID)),
		zap.Int("admitted", len(admitted)),
		zap.Int("released", len(prep.Unadmitted)),
		zap.Bool("data_forwarding", len(forwarding) > 0))
	_ = m.SendToRadio(ctx, prep.SourceConn, mme.S1APProcedureHandoverCommand, b)
}

func failedERABCauses(failed []s1ap.ERABItem) map[uint8]s1ap.Cause {
	causes := make(map[uint8]s1ap.Cause, len(failed))

	for _, it := range failed {
		causes[uint8(it.ERABID)] = it.Cause
	}

	return causes
}

func releaseItems(unadmitted []mme.HandoverCandidate, targetCauses map[uint8]s1ap.Cause) []s1ap.ERABItem {
	if len(unadmitted) == 0 {
		return nil
	}

	out := make([]s1ap.ERABItem, 0, len(unadmitted))

	for _, c := range unadmitted {
		cause := causeHOFailureInTarget

		switch {
		case c.Cause != nil:
			cause = *c.Cause
		default:
			if reported, ok := targetCauses[c.Ebi]; ok {
				cause = reported
			}
		}

		out = append(out, s1ap.ERABItem{ERABID: s1ap.ERABID(c.Ebi), Cause: cause})
	}

	return out
}

func relayForwardingThroughUPF(ctx context.Context, m *mme.MME, ue *mme.UeContext, admitted []mme.AdmittedERAB) []mme.AdmittedERAB {
	out := make([]mme.AdmittedERAB, 0, len(admitted))

	for _, a := range admitted {
		a.ULForwardingAddr, a.ULForwardingTEID = nil, nil

		if dlAddr, dlTEID := forwardingPair(a.DLForwardingAddr, a.DLForwardingTEID); dlAddr == nil || dlTEID == nil {
			a.DLForwardingAddr, a.DLForwardingTEID = nil, nil
			out = append(out, a)

			continue
		}

		addr, ok := enbTransportAddress(*a.DLForwardingAddr)
		if !ok {
			a.DLForwardingAddr, a.DLForwardingTEID = nil, nil
			out = append(out, a)

			continue
		}

		local, ok := m.OpenForwardingTunnel(ctx, ue, a.Ebi, models.FTEID{TEID: uint32(*a.DLForwardingTEID), Addr: addr})
		if !ok {
			a.DLForwardingAddr, a.DLForwardingTEID = nil, nil
			out = append(out, a)

			continue
		}

		tla, err := ap.TransportLayerAddressFromAddrs(local.IPv4, local.IPv6)
		if err != nil {
			logger.From(ctx, logger.MmeLog).Warn("could not encode the forwarding tunnel's transport address",
				logger.ERABID(a.Ebi), zap.Error(err))

			a.DLForwardingAddr, a.DLForwardingTEID = nil, nil
			out = append(out, a)

			continue
		}

		a.DLForwardingAddr = &tla
		a.DLForwardingTEID = s1ap.Ptr(s1ap.GTPTEID(local.TEID))

		out = append(out, a)
	}

	return out
}

func forwardingItems(admitted []mme.AdmittedERAB) []s1ap.ERABDataForwardingItem {
	out := make([]s1ap.ERABDataForwardingItem, 0, len(admitted))

	for _, a := range admitted {
		if !a.Forwards() {
			continue
		}

		out = append(out, s1ap.ERABDataForwardingItem{
			ERABID:               s1ap.ERABID(a.Ebi),
			DLTransportLayerAddr: a.DLForwardingAddr,
			DLGTPTEID:            a.DLForwardingTEID,
			ULTransportLayerAddr: a.ULForwardingAddr,
			ULGTPTEID:            a.ULForwardingTEID,
		})
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

func forwardingPair(addr *s1ap.TransportLayerAddress, teid *s1ap.GTPTEID) (*s1ap.TransportLayerAddress, *s1ap.GTPTEID) {
	if addr == nil || !addr.Valid() || teid == nil {
		return nil, nil
	}

	return addr, teid
}
