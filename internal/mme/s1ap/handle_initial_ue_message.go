// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"context"
	"encoding/binary"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// HandleInitialUEMessage routes a UE's first NAS message on a new S1 association
// (TS 36.413). A SERVICE REQUEST re-establishes an existing EMM-IDLE context
// (resolved by S-TMSI); anything else starts a new one.
func HandleInitialUEMessage(ctx context.Context, m *mme.MME, radio *mme.Radio, value []byte) {
	msg, err := s1ap.ParseInitialUEMessage(value)
	if err != nil {
		handleParseError(ctx, m, radio.Conn, s1ap.ProcInitialUEMessage, s1ap.TriggeringInitiatingMessage, err)
		return
	}

	if !m.ClaimENBUES1APID(ctx, radio.Conn, msg.ENBUES1APID) {
		logger.From(ctx, logger.MmeLog).Warn("Initial UE Message with an eNB-UE-S1AP-ID already allocated to another connection",
			logger.ENBUeS1apID(uint32(msg.ENBUES1APID)))
		sendErrorIndication(ctx, m, radio.Conn, nil, &msg.ENBUES1APID, causeUnknownENBUES1APID)

		return
	}

	reportDiagnostics(ctx, m, radio.Conn, s1ap.ProcInitialUEMessage, s1ap.TriggeringInitiatingMessage, ueIDs{enb: &msg.ENBUES1APID}, msg.Diagnostics())

	nas := []byte(msg.NASPDU)
	if len(nas) > 0 && nas[0]>>4 == uint8(eps.SHTServiceRequest) {
		m.NAS.HandleServiceRequest(ctx, radio.Conn, msg)
		return
	}

	// A bare UE-associated S1-connection tracks the message. The NAS layer binds a
	// persistent context only for an ATTACH REQUEST; a recognised resume is bound
	// below. Anything else leaves the connection bare and releases it so an
	// unauthenticated peer cannot exhaust UE contexts.
	c := m.NewUeConn(radio.Conn, msg.ENBUES1APID)
	if c == nil {
		return
	}

	c.OpenedBy(ctx)

	c.ServingTAI = msg.TAI
	c.SetRRCEstablishmentCause(msg.RRCEstablishmentCause)
	c.CEModeBSupported = msg.CEmodeBSupportIndicator != nil
	c.CEModeBReported = true
	c.EDTSession = msg.EDTSession != nil
	c.NBIoT = m.NBIoTTAI(msg.TAI)

	if msg.EUTRANCGI != nil {
		c.UpdateLocation(*msg.EUTRANCGI, msg.TAI)
	}

	c.Log(ctx).Info("Initial UE Message")

	// Optimistic S-TMSI resume: a security-protected message whose S-TMSI resolves a
	// held, secured context is bound to that context only after the message verifies
	// against it (a pure check, not committed here) (TS 24.301 §4.4.4.3). An unverified
	// message cannot move the UE; the NAS layer re-decodes against the bound context to
	// commit the uplink NAS COUNT, so this hint is not authoritative.
	if len(nas) > 0 && nas[0]>>4 != uint8(eps.SHTPlain) {
		if mtmsi, ok := resumeMTMSI(ctx, m, msg.STMSI, nas); ok {
			if ue, ok := m.LookupUeByMTMSI(mtmsi); ok && ue.EMMState() == mme.EMMRegistered && ue.Secured() {
				if _, _, err := ue.TryUnprotectUplink(nas); err == nil {
					c.Log(ctx).Debug("Initial UE Message: resuming held context",
						zap.Uint32("m_tmsi", mtmsi), zap.Bool("from_old_guti", msg.STMSI == nil))
					m.AttachUeConn(ctx, ue, c)
				}
			}
		}
	}

	c.Serialize(func() { m.NAS.HandleNAS(ctx, c, nas) })

	if c.UeContext() != nil {
		return
	}

	// No context was bound. A protected TRACKING AREA UPDATE the MME cannot resolve is
	// rejected so the UE re-attaches at once without waiting out T3430 (TS 24.301
	// §5.5.3.2.5), carrying the cause the NAS layer recorded for the connection or #9
	// when it recorded none; any other message is dropped. The bare connection is
	// released either way.
	if isTrackingAreaUpdate(nas) {
		cause := eps.EMMCauseUEIdentityCannotBeDerived
		if c.TauRejectCause != nil {
			cause = *c.TauRejectCause
		}

		logger.LogRegistrationAttempt(ctx, logger.MmeLog, metrics.RAT4G, c.RadioID(), "Tracking Area Update", false, logger.RegistrationRejected,
			logger.ENBUeS1apID(uint32(msg.ENBUES1APID)), logger.Cause(cause.String()))
		c.SendDownlinkMessage(ctx, &eps.TrackingAreaUpdateReject{Cause: cause})

		m.ReleaseAnsweredBareConn(ctx, c, mme.CauseNASUnspecified)

		return
	}

	if initialEMMMessageIs(nas, eps.MsgControlPlaneServiceRequest) {
		c.SendDownlinkMessage(ctx, &eps.ServiceReject{Cause: eps.EMMCauseUEIdentityCannotBeDerived})
		m.ReleaseAnsweredBareConn(ctx, c, mme.CauseNASUnspecified)

		return
	}

	logger.From(ctx, logger.MmeLog).Debug("dropping non-Attach Initial UE Message",
		logger.ENBUeS1apID(uint32(msg.ENBUES1APID)))

	m.ReleaseBareConn(c)
}

func resumeMTMSI(ctx context.Context, m *mme.MME, stmsi *s1ap.STMSI, nas []byte) (uint32, bool) {
	if stmsi != nil {
		return uint32(stmsi.MTMSI), true
	}

	return ownOldGUTIMTMSI(ctx, m, nas)
}

func ownOldGUTIMTMSI(ctx context.Context, m *mme.MME, nas []byte) (uint32, bool) {
	if !isTrackingAreaUpdate(nas) || nas[0]>>4 == uint8(eps.SHTPlain) {
		return 0, false
	}

	req, err := eps.ParseTrackingAreaUpdateRequest(nas[6:])
	if err != nil || req.OldGUTI.GUTI == nil {
		return 0, false
	}

	if req.OldGUTIType != nil && *req.OldGUTIType != eps.GUTITypeNative {
		return 0, false
	}

	plmn, err := m.OperatorPLMN(ctx)
	if err != nil {
		return 0, false
	}

	group, code, err := m.MmeIdentity(ctx)
	if err != nil {
		return 0, false
	}

	guti := req.OldGUTI.GUTI
	if guti.PLMN.MCC != plmn.Mcc || guti.PLMN.MNC != plmn.Mnc || guti.MMEGroupID != group || guti.MMECode != code {
		return 0, false
	}

	return binary.BigEndian.Uint32(guti.TMSI[:]), true
}

func isTrackingAreaUpdate(nas []byte) bool {
	return initialEMMMessageIs(nas, eps.MsgTrackingAreaUpdateRequest)
}

func initialEMMMessageIs(nas []byte, want eps.MessageType) bool {
	if len(nas) < 2 {
		return false
	}

	pd, err := eps.PeekProtocolDiscriminator(nas)
	if err != nil || pd != eps.PDEMM {
		return false
	}

	body := nas

	switch nas[0] >> 4 {
	case uint8(eps.SHTPlain):
	case uint8(eps.SHTIntegrityProtected), uint8(eps.SHTIntegrityProtectedPartiallyCiphered):
		if len(nas) < 6 {
			return false
		}

		body = nas[6:]
	default:
		return false
	}

	mt, err := eps.PeekMessageType(body)

	return err == nil && mt == want
}
