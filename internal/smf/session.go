// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// establishSession failure classes, so an adapter can map a failure to the NAS
// cause its access uses.
var (
	errUEAddressAllocation = errors.New("UE address allocation failed")
	errFramedRouteResolve  = errors.New("framed route resolution failed")
	errStaticIPResolve     = errors.New("static IP resolution failed")
	errUPFSession          = errors.New("UPF session establishment failed")
	errSessionIdentity     = errors.New("session identity is unusable")
	errPolicyAssociation   = errors.New("SM policy association failed")
)

// SessionRequest is the RAT-agnostic input to establishSession, common to the
// 5G and 4G paths.
type SessionRequest struct {
	Supi              etsi.SUPI
	Identity          SessionIdentity
	Dnn               string
	Snssai            *models.Snssai
	Access            AccessType
	PDUType           uint8 // the negotiated PDU/PDN type
	Policy            *Policy
	DN                DNNStore
	Subscribed        SubscribedQoS
	HomePLMN          models.PlmnID
	HPLMNSubscription HPLMNSubscription
	APN               *models.APNSubscription

	MaxPacketFilters uint16
	BackoffAllowed   bool
	ControlPlaneOnly bool
}

// ueAddresses is the address set allocated for a session; the IPv6 prefix is the
// /64 base. An invalid Addr means that family was not allocated.
type ueAddresses struct {
	IPv4       netip.Addr
	IPv6Prefix netip.Addr
	IPv6IID    [8]byte
}

// establishSession is the shared create core of the 5G and 4G paths (the SMF as
// combined SMF+PGW-C, TS 23.501 §4.3): it allocates the UE address(es), programs
// the data path, and establishes the UPF (PFCP) session. On failure it rolls the
// partial session back and wraps a sentinel error for the adapter to map to its
// NAS cause.
func (s *SMF) establishSession(ctx context.Context, req SessionRequest) (*SMContext, error) {
	dn := req.DN

	sc, err := s.newSession(req.Supi, req.Access, req.Identity, req.Dnn, req.Snssai, req.Policy != nil && req.Policy.Emergency)
	if errors.Is(err, ErrDatapathCapacity) {
		return nil, err
	}

	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSessionIdentity, err)
	}

	committed := false

	defer func() {
		if !committed {
			s.abortSession(ctx, sc)
		}
	}()

	if err := s.awaitStaleLeaseRelease(ctx, req.Supi, sc.sessionKey()); err != nil {
		return nil, fmt.Errorf("%w: wait for stale UE address release: %v", errUEAddressAllocation, err)
	}

	// Build under the session lock so a concurrent reader for the same key never
	// sees a half-built context.
	sc.Mutex.Lock()
	sc.PDUSessionType = req.PDUType
	sc.PolicyData = req.Policy
	sc.roamingHPLMN = req.HomePLMN
	sc.apnSubscription = req.APN

	if req.HPLMNSubscription != nil {
		sc.hplmn.Store(&hplmnBinding{session: req.HPLMNSubscription})
	}

	addrs, err := s.allocateUEAddresses(ctx, dn, sc)
	if err != nil {
		sc.Mutex.Unlock()
		return nil, fmt.Errorf("%w: %v", errUEAddressAllocation, err)
	}

	// Framed routes are per-subscriber subscription data (TS 23.501 §5.6.14): they
	// attach to the session context, not the profile-shared Policy. A resolution
	// failure rejects establishment, fail-closed.
	framed, err := s.subscriptions.FramedRoutes(ctx, req.Supi.IMSI(), req.Dnn)
	if err != nil {
		sc.Mutex.Unlock()
		return nil, fmt.Errorf("%w: %v", errFramedRouteResolve, err)
	}

	sc.FramedRoutes = framed

	// Cache the reserved static address per family so a reconcile can detect a
	// reservation change; fail-closed on error.
	if sc.PDUIPV4Address != nil {
		addr, ok, err := s.subscriptions.StaticIP(ctx, req.Supi.IMSI(), req.Dnn, false)
		if err != nil {
			sc.Mutex.Unlock()
			return nil, fmt.Errorf("%w: %v", errStaticIPResolve, err)
		}

		if ok {
			sc.StaticIPv4 = addr
		}
	}

	if sc.PDUIPV6Prefix != nil {
		addr, ok, err := s.subscriptions.StaticIP(ctx, req.Supi.IMSI(), req.Dnn, true)
		if err != nil {
			sc.Mutex.Unlock()
			return nil, fmt.Errorf("%w: %v", errStaticIPResolve, err)
		}

		if ok {
			sc.StaticIPv6 = addr
		}
	}

	decision, err := s.createAssociation(ctx, sc, PolicyContext{
		Supi:         req.Supi,
		PDUSessionID: req.Identity.PDUSessionID,
		Dnn:          req.Dnn,
		Snssai:       *req.Snssai,
		Access:       req.Access,
		IPv4:         addrs.IPv4,
		IPv6Prefix:   ipv6Prefix(addrs.IPv6Prefix),
		IMS:          req.Policy.IMS,
		Emergency:    req.Policy.Emergency,
		Subscribed:   req.Subscribed,
	})
	if err != nil {
		sc.Mutex.Unlock()
		return nil, fmt.Errorf("%w: %v", errPolicyAssociation, err)
	}

	applyDecision(req.Policy, decision)
	sc.subscribedQoS, sc.policyDecision = req.Subscribed, decision
	sc.maxPacketFilters = req.MaxPacketFilters
	sc.backoffAllowed = req.BackoffAllowed
	sc.ControlPlaneOnly = req.ControlPlaneOnly

	sc.Tunnel = &UPTunnel{dataPlane: dataPlane{
		UEIPv4:      addrs.IPv4,
		UEIPv6:      addrs.IPv6Prefix,
		Access:      req.Access,
		QFI:         req.Policy.QosData.QFI,
		FiveQI:      uint8(req.Policy.QosData.Var5qi),
		Arp:         arpValue(req.Policy.QosData.Arp),
		AMBR:        req.Policy.Ambr,
		RatingGroup: req.Policy.RatingGroup,
	}}

	seid := s.AllocateSEID()
	sc.SetPFCPSession(seid)

	sc.Mutex.Unlock() // establishPFCPSession re-acquires it

	s.indexSEID(sc, seid)

	if err := s.establishPFCPSession(ctx, sc); err != nil {
		if errors.Is(err, ErrDatapathCapacity) || errors.Is(err, models.ErrNetworkInstanceUnavailable) {
			return nil, fmt.Errorf("%w: %w", errUPFSession, err)
		}

		return nil, fmt.Errorf("%w: %v", errUPFSession, err)
	}

	committed = true

	sc.Mutex.Lock()
	sc.EstablishedAt = time.Now()
	sc.Mutex.Unlock()

	return sc, nil
}

func (s *SMF) createAssociation(ctx context.Context, sc *SMContext, c PolicyContext) (*PolicyDecision, error) {
	if !s.pooled(sc) {
		return nil, fmt.Errorf("session %q was removed before its policy association", sc.Ref)
	}

	d, err := s.pcf.CreateAssociation(ctx, sc.Ref, c)
	if err != nil {
		return nil, err
	}

	if !s.pooled(sc) {
		s.pcf.TerminateAssociation(sc.Ref)

		return nil, fmt.Errorf("session %q was removed during its policy association", sc.Ref)
	}

	return d, nil
}

func (s *SMF) pooled(sc *SMContext) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.pool[sc.Ref] == sc
}

func ipv6Prefix(base netip.Addr) netip.Prefix {
	if !base.IsValid() {
		return netip.Prefix{}
	}

	return netip.PrefixFrom(base, 64)
}

// abortSession rolls back a partially-created session sc: it releases the UPF
// session if one was established, frees whichever address leases were taken, and
// removes the context from the pool only if it still maps to sc (so a concurrent
// create that replaced the entry keeps its live session). The caller must not
// hold sc.Mutex.
func (s *SMF) abortSession(ctx context.Context, sc *SMContext) {
	if sc == nil {
		return
	}

	imsi := sc.Supi.IMSI()

	sc.Mutex.Lock()
	defer sc.Mutex.Unlock()

	cause := models.ReleaseFor(models.ReleaseEstablishmentFailure)

	if sc.Tunnel != nil {
		if err := s.releaseTunnel(ctx, sc); err != nil {
			// Keep the lease so the address is not reused before its NAT conntrack is
			// purged (see releaseUserPlaneThenAddresses).
			logger.SmfLog.Warn("failed to release tunnel for aborted session; keeping IP lease", logger.SUPIFromIMSI(imsi), zap.Error(err))
			s.dropFromPool(ctx, sc, cause)

			return
		}
	}

	if sc.PDUIPV4Address != nil || sc.PDUIPV6Prefix != nil {
		dn, err := s.store.ResolveDNN(ctx, sc.Dnn)
		if err != nil {
			logger.SmfLog.Warn("failed to resolve data network to release UE addresses after aborted session", logger.SUPIFromIMSI(imsi), zap.Error(err))
		} else {
			s.releaseAllocatedAddresses(ctx, dn, sc)
		}
	}

	s.dropFromPool(ctx, sc, cause)
}

// AnchorBinding is the access-network tunnel endpoint learned from the RAN: the
// eNB S1-U endpoint (4G, via the MME) or the gNB N3 endpoint (5G, from an N2
// transfer). Exactly one of IPv4/IPv6 is set.
type AnchorBinding struct {
	TEID         uint32
	IPv4         net.IP
	IPv6         net.IP
	RadioID      string
	ControlPlane bool
}

func (a AnchorBinding) bound() bool {
	return a.IPv4 != nil || a.IPv6 != nil || a.ControlPlane
}

func (a AnchorBinding) equal(b AnchorBinding) bool {
	return a.TEID == b.TEID && a.IPv4.Equal(b.IPv4) && a.IPv6.Equal(b.IPv6) && a.ControlPlane == b.ControlPlane
}

func (a AnchorBinding) switchedFrom(prev AnchorBinding) bool {
	return prev.bound() && a.bound() && !prev.equal(a)
}

func (s *SMF) establishPFCPSession(ctx context.Context, smContext *SMContext) error {
	ctx, span := tracer.Start(ctx, "smf/send_pfcp_rules",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	smContext.Mutex.Lock()
	defer smContext.Mutex.Unlock()

	tunnel := smContext.Tunnel
	if tunnel == nil {
		return fmt.Errorf("session %q has no user plane", smContext.Ref)
	}

	if smContext.PFCPContext == nil {
		span.RecordError(fmt.Errorf("PFCP context not initialized"))
		span.SetStatus(codes.Error, "PFCP context not initialized")

		return fmt.Errorf("PFCP context not initialized")
	}

	var policyID string
	if smContext.PolicyData != nil {
		policyID = smContext.PolicyData.PolicyID
	}

	if smContext.PFCPContext.Established {
		return fmt.Errorf("PFCP session already established")
	}

	if err := tunnel.assignURRs(dataPlane{}); err != nil {
		return err
	}

	req := tunnel.establishRequest(smContext.PFCPContext.SEID, smContext.Supi.IMSI(), policyID, smContext.Snssai, smContext.Dnn, smContext.FramedRoutes, smContext.PolicyData)

	resp, err := s.upf.EstablishSession(ctx, req)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to establish PFCP session")

		if datapathFull(err) {
			return fmt.Errorf("%w: failed to send PFCP session establishment request: %w", ErrDatapathCapacity, err)
		}

		if errors.Is(err, models.ErrNetworkInstanceUnavailable) {
			return fmt.Errorf("failed to send PFCP session establishment request: %w", err)
		}

		return fmt.Errorf("failed to send PFCP session establishment request: %v", err)
	}

	// Before this the UPF has never heard of the SEID.
	smContext.PFCPContext.Established = true

	tunnel.N3TEID, tunnel.N3IPv4, tunnel.N3IPv6 = resp.N3TEID, resp.N3IPv4, resp.N3IPv6

	return nil
}

func (s *SMF) applyDataPlane(ctx context.Context, sc *SMContext, next dataPlane, policyID string) error {
	if sc.Tunnel == nil {
		return fmt.Errorf("session %q has no user plane", sc.Ref)
	}

	if sc.PFCPContext == nil {
		return fmt.Errorf("pfcp session context not found for %q", sc.Ref)
	}

	if err := next.valid(); err != nil {
		return fmt.Errorf("session %q: %w", sc.Ref, err)
	}

	if next.Downlink != DownlinkForwarding {
		next.Bearers = slices.Clone(next.Bearers)

		for i := range next.Bearers {
			next.Bearers[i].AN = AnchorBinding{}
		}
	}

	if err := next.assignURRs(sc.Tunnel.dataPlane); err != nil {
		return fmt.Errorf("session %q: %w", sc.Ref, err)
	}

	next = next.withServingRadios(ctx, sc.Tunnel.dataPlane)

	req := next.modifyRequest(sc.Tunnel.dataPlane, sc.PFCPContext.SEID, policyID)
	req.SendEndMarkers = next.accessSwitchedFrom(sc.Tunnel.dataPlane)

	resp, err := s.upf.ModifySession(ctx, req)
	if err != nil {
		if errors.Is(err, models.ErrSessionUnrecoverable) {
			s.scheduleUnrecoverableReleaseLocked(ctx, sc)
		}

		return fmt.Errorf("failed to send PFCP session modification request: %w", err)
	}

	prev := sc.Tunnel.dataPlane
	sc.Tunnel.dataPlane = next

	if resp != nil {
		sc.Tunnel.ChosenTEIDs = resp.ChosenTEIDs
		s.deliverUsage(ctx, sc, prev.chargedUsage(resp.Usage))
	}

	return nil
}

func (s *SMF) bindDownlink(ctx context.Context, sc *SMContext, access AccessType, an AnchorBinding, dedicated []models.DedicatedBearerEndpoint) (*droppedSource, error) {
	commit, err := s.beginTransferCommit(ctx, sc, access)
	if err != nil {
		return nil, fmt.Errorf("failed to move session %q to %s: %w", sc.Ref, access, err)
	}

	if commit == nil && sc.Access != access {
		return nil, fmt.Errorf("session %q is on %s, not %s", sc.Ref, sc.Access, access)
	}

	next := sc.Tunnel.dataPlane
	next.AN, next.Access, next.Downlink = an, access, DownlinkForwarding

	policyID := sc.policyID()

	var flows movingFlows

	if commit != nil {
		next.TargetUplink = false
		next.QFI, next.FiveQI, next.Arp = sc.PolicyData.QosData.QFI, uint8(sc.PolicyData.QosData.Var5qi), arpValue(sc.PolicyData.QosData.Arp)
		next.AMBR, next.RatingGroup = sc.PolicyData.Ambr, sc.PolicyData.RatingGroup
		flows = sc.movingFlowsLocked(access, true)
		next.Bearers = flows.legs
	}

	sc.bindBearerEndpointsLocked(&next, dedicated)

	if err := s.applyDataPlane(ctx, sc, next, policyID); err != nil {
		if commit == nil {
			return nil, err
		}

		commit.restore()

		sc.releasing = true

		return nil, fmt.Errorf("%w: %v", errTransferRolledBack, err)
	}

	if commit != nil {
		s.adoptMovedFlowsLocked(ctx, sc, flows, true)
	}

	if commit == nil {
		return nil, nil
	}

	return sc.finishTransferCommit(commit), nil
}

func (s *SMF) finishBinding(ctx context.Context, sc *SMContext, dropped *droppedSource, err error) error {
	if err != nil {
		if errors.Is(err, errTransferRolledBack) {
			s.reportSessionNotMovedTo5GS(ctx, sc)

			if releaseErr := s.releaseSession(ctx, sc.Ref, models.ReleaseFor(models.ReleaseHandoverFailure)); releaseErr != nil {
				logger.From(ctx, logger.SmfLog).Warn("failed to release a session whose move was rolled back",
					zap.Error(releaseErr), zap.String("ref", sc.Ref))
			}
		}

		return err
	}

	s.dropSourceRouting(ctx, sc.Ref, dropped)

	return nil
}

func (sc *SMContext) policyID() string {
	if sc.PolicyData == nil {
		return ""
	}

	return sc.PolicyData.PolicyID
}

func (sc *SMContext) bindBearerEndpointsLocked(next *dataPlane, endpoints []models.DedicatedBearerEndpoint) {
	if len(endpoints) == 0 {
		return
	}

	next.Bearers = slices.Clone(next.Bearers)

	for i, l := range next.Bearers {
		teid := sc.Tunnel.bearerTEID(l.Slot)

		e := slices.IndexFunc(endpoints, func(e models.DedicatedBearerEndpoint) bool { return teid != 0 && e.SGWTEID == teid })
		b := slices.IndexFunc(sc.dedicated, func(b *dedicatedBearer) bool { return b.slot == l.Slot && b.state != dedicatedReleasing })

		if e < 0 || b < 0 {
			continue
		}

		next.Bearers[i].AN = anchorFromFTEID(endpoints[e].ENB)
	}
}
