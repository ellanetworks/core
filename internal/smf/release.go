// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"context"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// ReleaseSmContext tears down a PDU session entirely
func (s *SMF) ReleaseSmContext(ctx context.Context, smContextRef string, cause models.SessionReleaseRequest) error {
	if s.dropHalf(ctx, smContextRef, Access5G) {
		return nil
	}

	return s.releaseSession(ctx, smContextRef, cause)
}

func (s *SMF) releaseSession(ctx context.Context, smContextRef string, cause models.SessionReleaseRequest) error {
	ctx, span := tracer.Start(ctx, "smf/release_session",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attrs.SMContextRef(smContextRef),
		),
	)
	defer span.End()

	smContext := s.GetSession(smContextRef)
	if smContext == nil {
		// Releasing an already-released session is a no-op success: the release is
		// idempotent, so a caller that tears down the user plane up front and again on
		// completion (e.g. the 4G deactivation handshake) does not see a spurious error.
		logger.SmfLog.Debug("release: sm context already released", logger.SMContextRef(smContextRef))

		return nil
	}

	smContext.Mutex.Lock()
	defer smContext.Mutex.Unlock()

	// Stop any outstanding network-requested procedure retransmission so it does
	// not keep firing against a released session.
	smContext.stopProcedureTimer()
	smContext.forwardingRelease.Stop()

	err := s.releaseUserPlaneThenAddresses(ctx, smContext)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to release user plane")
	}

	// Remove from pool after all network I/O is complete.
	s.dropFromPool(ctx, smContext, cause)

	return err
}

func (s *SMF) releaseUserPlaneThenAddresses(ctx context.Context, sc *SMContext) error {
	if err := s.releaseTunnel(ctx, sc); err != nil {
		logger.From(ctx, logger.SmfLog).Warn("user-plane teardown failed; keeping IP lease to prevent reuse with stale NAT conntrack",
			zap.Error(err), logger.SUPI(sc.Supi.String()), logger.PDUSessionID(sc.PDUSessionID), logger.DNN(sc.Dnn))

		return err
	}

	if sc.PDUIPV4Address == nil && sc.PDUIPV6Prefix == nil {
		return nil
	}

	dn, err := s.store.ResolveDNN(ctx, sc.Dnn)
	if err != nil {
		logger.From(ctx, logger.SmfLog).Warn("resolve data network for UE address release failed; keeping IP lease",
			zap.Error(err), logger.SUPI(sc.Supi.String()), logger.PDUSessionID(sc.PDUSessionID), logger.DNN(sc.Dnn))

		return fmt.Errorf("resolve data network for address release: %w", err)
	}

	s.releaseAllocatedAddresses(ctx, dn, sc)

	return nil
}

func (s *SMF) unregisterIPv6Session(ctx context.Context, smContext *SMContext) {
	if smContext.Tunnel == nil || smContext.PDUIPV6Prefix == nil || smContext.PFCPContext == nil {
		return
	}

	ulTEID := smContext.Tunnel.N3TEID
	if ulTEID == 0 {
		return
	}

	if err := s.upf.UnregisterIPv6Session(ctx, smContext.PFCPContext.SEID, ulTEID); err != nil {
		logger.SmfLog.Warn("failed to unregister IPv6 session for RA",
			zap.Error(err),
			logger.SUPI(smContext.Supi.String()),
			logger.PDUSessionID(smContext.PDUSessionID),
		)
	}
}

func (s *SMF) releaseTunnel(ctx context.Context, smContext *SMContext) error {
	if smContext.Tunnel == nil {
		return nil
	}

	// Before the teardown, so in-flight RS events are dropped cleanly.
	s.unregisterIPv6Session(ctx, smContext)

	if smContext.PFCPContext == nil {
		smContext.Tunnel = nil
		return nil
	}

	seid := smContext.PFCPContext.SEID

	usage, err := s.upf.DeleteSession(ctx, seid)
	s.deliverUsage(ctx, smContext, smContext.dataPlane().chargedUsage(usage))
	s.requestUsageFlush()

	switch {
	case errors.Is(err, models.ErrSessionNotFound):
		logger.From(ctx, logger.SmfLog).Info("PFCP session already gone on the UPF",
			logger.SUPI(smContext.Supi.String()), logger.SEID(seid))
	case err != nil:
		s.recordOrphanedLease(smContext)

		return fmt.Errorf("send PFCP session deletion request failed: %v", err)
	}

	s.forgetOrphanedLease(seid)

	smContext.Tunnel = nil
	smContext.PFCPContext = nil

	return nil
}

// removeSessionUnlocked removes a session from the pool without releasing the IP
// (caller has already released it or does not want to). ref is the session's unique
// Ref; a no-op if it is already gone.
func (s *SMF) removeSessionUnlocked(ctx context.Context, ref string, cause models.SessionReleaseRequest) {
	sc := s.GetSession(ref)
	if sc == nil {
		return
	}

	s.dropFromPool(ctx, sc, cause)
}
