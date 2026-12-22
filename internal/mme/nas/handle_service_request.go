// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// HandleServiceRequest handles a mobile-originated SERVICE REQUEST, re-establishing
// the S1 context (ECM-IDLE → ECM-CONNECTED) once the short MAC verifies against the
// stored NAS context (TS 24.301).
func HandleServiceRequest(ctx context.Context, m *mme.MME, conn mme.S1APWriter, msg *s1ap.InitialUEMessage) {
	metrics.NASPDU4G(metrics.DirectionInbound, msg.NASPDU)

	if msg.STMSI == nil {
		logger.From(ctx, logger.MmeLog).Warn("Service Request without an S-TMSI")
		sendServiceReject(ctx, m, conn, msg.ENBUES1APID, eps.EMMCauseUEIdentityCannotBeDerived)

		return
	}

	ue, ok := m.LookupUeByMTMSI(uint32(msg.STMSI.MTMSI))
	if !ok || ue.EMMState() != mme.EMMRegistered {
		logger.From(ctx, logger.MmeLog).Info("Service Request for an unknown or deregistered UE",
			zap.Uint32("m_tmsi", uint32(msg.STMSI.MTMSI)))
		sendServiceReject(ctx, m, conn, msg.ENBUES1APID, eps.EMMCauseUEIdentityCannotBeDerived)

		return
	}

	ctx = logger.Into(ctx, m.RadioLogFields(conn)...)
	ctx = logger.Into(ctx,
		logger.SUPI(ue.Supi().String()),
		logger.ENBUeS1apID(uint32(msg.ENBUES1APID)),
	)
	attrs.IdentifyUE(ctx, ue.Supi().String())

	sr, err := eps.ParseServiceRequest([]byte(msg.NASPDU))
	if !decoded(ctx, "ServiceRequest", err) {
		// Protocol error: a malformed SERVICE REQUEST is answered with EMM cause #96
		// "invalid mandatory information", not #9 (TS 24.301 §5.6.1.7 b).
		logger.From(ctx, logger.MmeLog).Warn("failed to decode Service Request", zap.Error(err))
		sendServiceReject(ctx, m, conn, msg.ENBUES1APID, eps.EMMCauseInvalidMandatoryInformation)

		return
	}

	// An unverified Service Request must not move the UE's S1 connection
	// (TS 24.301 §5.6.1).
	expSeq, ul, err := ue.VerifyServiceRequest(sr)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("Service Request verification failed",
			zap.Uint32("m_tmsi", uint32(msg.STMSI.MTMSI)),
			zap.Uint8("expected_sequence", expSeq),
			zap.Uint8("received_sequence", sr.SeqShort),
			zap.Uint32("stored_ul_count", ul),
			zap.Error(err))

		sendServiceReject(ctx, m, conn, msg.ENBUES1APID, eps.EMMCauseUEIdentityCannotBeDerived)

		return
	}

	c := m.NewUeConn(conn, msg.ENBUES1APID)
	if c == nil {
		return
	}

	c.OpenedBy(ctx)

	c.CEModeBSupported = msg.CEmodeBSupportIndicator != nil
	c.CEModeBReported = true
	c.NBIoT = m.NBIoTTAI(msg.TAI)

	// A resume reaches here only after its message was integrity-verified against the
	// held context, so secure exchange is established on the new connection from the
	// outset.
	m.AttachUeConn(ctx, ue, c)

	ctx = logger.Into(ctx, c.LogFields()...)

	c.MarkSecureExchangeEstablished()
	c.MarkCipheringStarted()

	c.ServingTAI = msg.TAI
	c.SetRRCEstablishmentCause(msg.RRCEstablishmentCause)

	if msg.EUTRANCGI != nil {
		c.UpdateLocation(*msg.EUTRANCGI, msg.TAI)
	}

	ue.PinKeNBFreshness()

	logger.From(ctx, logger.MmeLog).Info("Service Request accepted")

	m.ConfirmHPLMNLocation(ctx, ue)

	ueAmbr, err := mme.SubscribedUEAMBR(ctx, m, ue.IMSI())
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to resolve the subscribed UE-AMBR", zap.Error(err))
		return
	}

	ics, carrier, ok := buildInitialContextSetup(ctx, m, ue, c, ue.SetSubscribedUEAMBR(ueAmbr))
	if !ok {
		rejectService(ctx, m, ue, c, eps.EMMCauseNoEPSBearerContextActivated)

		return
	}

	_ = sendInitialContextSetup(ctx, c, ics, carrier, nil)

	// The SERVICE REQUEST carries no accept message to convey a fresh GUTI, so reassign
	// one with the standalone reallocation procedure — identity confidentiality on return
	// from idle (TS 24.301 §5.4.1).
	m.SendGUTIReallocationCommand(ctx, ue)
}

// rejectService answers a service request the MME cannot accept (TS 24.301 §5.6.1.5).
func rejectService(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, cause eps.EMMCause) {
	ueConn.StopNASGuard(ctx)

	reject := &eps.ServiceReject{Cause: cause}
	ueConn.SendDownlink(ctx, reject)

	m.ReleaseUEContext(ctx, ue, ueConn, mme.CauseNASDetach)
}

// sendServiceReject sends a SERVICE REJECT with the given EMM cause over a bare connection,
// so a rejected request never touches a resolved UE (TS 24.301 §5.6.1.5, §5.6.1.7).
func sendServiceReject(ctx context.Context, m *mme.MME, conn mme.S1APWriter, enbUEID s1ap.ENBUES1APID, cause eps.EMMCause) {
	c := m.NewUeConn(conn, enbUEID)
	if c == nil {
		return
	}

	c.SendDownlinkMessage(ctx, &eps.ServiceReject{Cause: cause})

	m.ReleaseAnsweredBareConn(ctx, c, mme.CauseNASUnspecified)
}
