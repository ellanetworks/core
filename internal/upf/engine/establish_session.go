// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package engine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

var tracer = otel.Tracer("ella-core/upf")

// ohcNoPSC mirrors the C OHC_NO_PSC modifier bit (utils/pdr.h): ORed onto a
// GTP-U outer-header-creation value to emit a plain G-PDU with no PDU Session
// Container, as required on 4G S1-U.
const ohcNoPSC uint8 = 0x10

// EstablishSession creates a new UPF session from typed Go structs,
// bypassing PFCP message encoding/decoding.
func (conn *SessionEngine) EstablishSession(ctx context.Context, req *models.EstablishRequest) (*models.EstablishResponse, error) {
	ctx, span := tracer.Start(ctx, "upf/establish_session",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attrs.SessionOperation("establish"),
			attrs.SEID(req.SEID),
			attrs.SUPIFromIMSI(req.IMSI),
		),
	)
	defer span.End()

	seid := req.SEID

	// Defensive: a re-establish over a live SEID would orphan the old session's
	// datapath state. Not normally reached (SMF allocates a fresh SEID per session).
	if conn.GetSession(seid) != nil {
		resp, err := conn.DeleteSession(ctx, &models.DeleteRequest{SEID: seid})
		if err != nil {
			return nil, fmt.Errorf("could not tear down existing session before re-establish: %w", err)
		}

		if resp != nil {
			if uplink, downlink := models.UsageVolume(resp.Usage); uplink+downlink > 0 {
				logger.From(ctx, logger.UpfLog).Error("usage bytes lost: re-establish over a live session dropped its remaining usage",
					logger.SEID(seid), logger.UplinkVolume(uplink), logger.DownlinkVolume(downlink))
				metrics.DroppedUsage(metrics.UsageDropStaleSession, uplink+downlink)
			}
		}
	}

	niID, niErr := conn.networkInstanceID(req.NetworkInstance)
	if niErr != nil {
		span.RecordError(niErr)

		return nil, niErr
	}

	dnTag, tagErr := conn.acquireDataNetworkTag(req.SliceDataNetwork)
	if tagErr != nil {
		span.RecordError(tagErr)

		return nil, tagErr
	}

	sess := NewSession(seid)
	sess.unpublished = true
	sess.SetIMSI(req.IMSI)
	sess.SetTrafficClass(req.Snssai, req.DNN)
	sess.SetLocalSwitch(req.LocalSwitch)
	sess.SetNATExempt(req.NATExempt)
	sess.SetDataNetworkTag(req.SliceDataNetwork, dnTag)
	sess.SetNetworkInstance(niID)
	span.AddEvent("session_created", trace.WithAttributes(attrs.SEID(seid)))

	logger.From(ctx, logger.UpfLog).Debug("Tracking new session", logger.SEID(seid))

	var createdPDRs []SPDRInfo

	pdrContext := NewPDRCreationContext(sess, conn.FteIDResourceManager)

	farMap := make(map[uint32]ebpf.FarInfo)
	qerMap := make(map[uint32]ebpf.QerInfo)

	bpfObjects := conn.BpfObjects

	var (
		txn           sessionTxn
		createdURRs   []uint32
		createdMeters []uint32
		attemptedPDRs []SPDRInfo
	)

	fail := func(err error) (*models.EstablishResponse, error) {
		sess.clearPDRs()

		refErr := txn.rollback(ctx)

		cleanupErr := refErr
		if cleanupErr == nil && !sess.unpublished {
			cleanupErr = conn.waitForPrograms(sess)
		}

		if cleanupErr == nil {
			cleanupErr = conn.deleteQERMeters(sess, createdMeters)

			for _, id := range createdURRs {
				if bpfObjects != nil {
					if err := bpfObjects.DeleteUrr(seid, id); err != nil {
						cleanupErr = errors.Join(cleanupErr, err)
						continue
					}
				}

				sess.usage.untrack(id)
			}
		}

		if cleanupErr != nil {
			if refErr != nil {
				sess.addCleanupPDRs(attemptedPDRs...)
			}

			sess.deleted = true
			conn.AddSession(seid, sess)

			err = errors.Join(err, fmt.Errorf("establishment cleanup incomplete: %w", cleanupErr))
		} else {
			conn.ReleaseResources(seid)
			conn.releaseDataNetworkTag(req.SliceDataNetwork)
		}

		span.RecordError(err)

		return nil, err
	}

	for _, far := range req.FARs {
		farInfo := farInfoFromMerge(far, conn.n3AddressIPv4, conn.n3AddressIPv6, ebpf.FarInfo{})
		farInfo.RadioID = conn.radioID(far, 0)

		go conn.addRemoteIPToNeigh(ctx, farInfo.RemoteIP)

		sess.PutFar(far.FARID, farInfo)
		farMap[far.FARID] = farInfo

		logger.From(ctx, logger.UpfLog).Debug("Created Forwarding Action Rule",
			logger.FARID(far.FARID), zap.Any("far_info", farInfo))
	}

	for _, qer := range req.QERs {
		qerInfo := qerInfoFromMerge(qer, ebpf.QerInfo{})
		qerInfo.ClassID = conn.trafficClassID(sess, qer.FiveQI)

		sess.PutQer(qer.QERID, qerInfo)
		qerMap[qer.QERID] = qerInfo

		logger.From(ctx, logger.UpfLog).Debug("Created QoS Enforcement Rule",
			logger.QERID(qer.QERID), zap.Any("qer_info", qerInfo))
	}

	if err := checkSessionQERCount(sess); err != nil {
		return fail(err)
	}

	if err := checkURRReferences(req.PDRs, req.URRs); err != nil {
		return fail(err)
	}

	for _, urr := range req.URRs {
		if bpfObjects != nil {
			if err := bpfObjects.NewUrr(seid, urr.URRID); err != nil {
				return fail(fmt.Errorf("can't put URR: %w", err))
			}
		}

		createdURRs = append(createdURRs, urr.URRID)
		sess.usage.track(urr.URRID, time.Now())

		logger.From(ctx, logger.UpfLog).Debug("Created Usage Reporting Rule",
			logger.URRID(urr.URRID),
		)
	}

	// Hold filterMu across resolve → apply → register (below) so the filter slot
	// can't be released and reassigned to another policy before this session is
	// visible to propagateFilterIndex. UpdateFilters holds filterMu for writing
	// across its own propagation, so it either waits for this session to be
	// registered or completes before this resolves the index.
	if req.PolicyID != "" {
		conn.filterMu.RLock()
		defer conn.filterMu.RUnlock()
	}

	// Pre-scan for UE addresses: the IPv6 /64 arrives on a separate downlink PDR
	// that may be ordered after the uplink PDR, so per-PDR capture would miss it.
	var ueV4, ueV6 netip.Addr

	destinations := farDestinations(req.FARs)

	for _, pdr := range req.PDRs {
		if pdr.PDI.LocalFTEID != nil || !pdr.PDI.UEIPAddress.IsValid() {
			continue
		}

		if pdr.PDI.UEIPAddress.Is4() {
			ueV4 = pdr.PDI.UEIPAddress
		} else {
			ueV6 = pdr.PDI.UEIPAddress
		}
	}

	sess.SetUEAddresses(ueV4, ueV6)

	extracted := make([]SPDRInfo, 0, len(req.PDRs))

	for _, pdr := range req.PDRs {
		spdrInfo := SPDRInfo{
			PdrID: uint32(pdr.PDRID),
			PdrInfo: ebpf.PdrInfo{
				SEID:  seid,
				PdrID: uint32(pdr.PDRID),
				IMSI:  req.IMSI,
			},
		}

		_, err := pdrContext.ExtractPDR(pdr, &spdrInfo, farMap, destinations, qerMap)
		if err != nil {
			return fail(fmt.Errorf("couldn't extract PDR info: %w", err))
		}

		if req.PolicyID != "" {
			spdrInfo.PdrInfo.FilterMapIndex = policyFilterIndex(req.PolicyID, spdrInfo, conn.resolveFilterIndexLocked(req.PolicyID, pdrDirection(spdrInfo)))
		}

		sess.PutPDR(spdrInfo.PdrID, spdrInfo)
		extracted = append(extracted, spdrInfo)
	}

	if err := checkSessionQERReferences(sess); err != nil {
		return fail(err)
	}

	var err error

	createdMeters, err = conn.createQERMeters(sess, nil)
	if err != nil {
		return fail(fmt.Errorf("couldn't provision QER meters: %w", err))
	}

	if len(extracted) > 0 {
		sess.unpublished = false

		txn.onRollback(func() error {
			if bpfObjects == nil {
				return nil
			}

			return bpfObjects.DeleteClassifier(seid)
		})
	}

	if err := conn.writeClassifier(sess, false); err != nil {
		return fail(err)
	}

	for _, spdrInfo := range extracted {
		attemptedPDRs = append(attemptedPDRs, spdrInfo)

		txn.onRollback(func() error {
			return unapplyPDR(spdrInfo, sess, bpfObjects)
		})

		if err := applyPDR(spdrInfo, sess, bpfObjects); err != nil {
			return fail(fmt.Errorf("couldn't apply PDR: %w", err))
		}

		logger.From(ctx, logger.UpfLog).Debug("Applied packet detection rule",
			logger.PDRID(spdrInfo.PdrID))

		createdPDRs = append(createdPDRs, spdrInfo)

		bpfObjects.ClearNotified(seid, uint16(spdrInfo.PdrID))
	}

	span.AddEvent("pdrs_processed", trace.WithAttributes(attribute.Int("upf.pdr.count", len(createdPDRs))))
	span.AddEvent("ebpf_maps_updated")

	// Framed routes (TS 23.501 §5.6.14, TS 29.244 §5.16) redirect to the
	// session's downlink PDR, matched by LPM.
	if len(req.FramedRoutes) > 0 {
		installed := make([]netip.Prefix, 0, len(req.FramedRoutes))

		for _, fr := range req.FramedRoutes {
			ueAddr := ueV6
			if fr.Addr().Is4() {
				ueAddr = ueV4
			}

			if !ueAddr.IsValid() {
				// No same-family downlink PDR (e.g. an IPv6 framed route on an
				// IPv4-only session): the route cannot apply here, so skip it. A
				// dormant route must not deny the UE all connectivity.
				logger.From(ctx, logger.UpfLog).Warn("Skipping framed route with no same-family downlink PDR",
					logger.SEID(seid), zap.String("prefix", fr.String()))

				continue
			}

			if err := bpfObjects.PutFramedDownlink(fr, ueAddr); err != nil {
				return fail(fmt.Errorf("couldn't apply framed route %s: %w", fr, err))
			}

			txn.onRollback(func() error { return bpfObjects.DeleteFramedDownlink(fr) })

			installed = append(installed, fr)
			sess.SetFramedRoutes(installed)
		}

		logger.From(ctx, logger.UpfLog).Info("Applied framed routes",
			logger.SEID(seid), zap.Int("count", len(installed)))
	}

	if req.PolicyID != "" {
		sess.SetPolicyID(req.PolicyID)
	}

	conn.mu.Lock()
	conn.sessions[seid] = sess
	conn.registerPolicy(req.PolicyID, seid)
	conn.mu.Unlock()

	logger.From(ctx, logger.UpfLog).Debug("Accepted Session Establishment Request")

	advertisedN3IPv4, advertisedN3IPv6 := conn.GetAdvertisedN3Addresses()

	return &models.EstablishResponse{
		N3TEID: uplinkTEID(createdPDRs),
		N3IPv4: advertisedN3IPv4,
		N3IPv6: advertisedN3IPv6,
	}, nil
}

func checkURRReferences(pdrs []models.PDR, urrs []models.URR) error {
	if len(urrs) > models.MaxSessionURRs {
		return fmt.Errorf("the session needs %d URRs, the user plane holds %d", len(urrs), models.MaxSessionURRs)
	}

	for _, pdr := range pdrs {
		if pdr.URRID != 0 && !slices.ContainsFunc(urrs, func(u models.URR) bool { return u.URRID == pdr.URRID }) {
			return fmt.Errorf("PDR %d references URR %d, which the session does not have", pdr.PDRID, pdr.URRID)
		}
	}

	return nil
}

const (
	farDrop uint8 = 1 << iota
	farForward
	farBuffer
	farNotifyCP
	farDuplicate
)

// encodeApplyAction packs ApplyAction bools into the uint8 bit layout
// expected by the eBPF data plane.
func encodeApplyAction(a models.ApplyAction) uint8 {
	var v uint8
	if a.Drop {
		v |= farDrop
	}

	if a.Forw {
		v |= farForward
	}

	if a.Buff {
		v |= farBuffer
	}

	if a.Nocp {
		v |= farNotifyCP
	}

	if a.Dupl {
		v |= farDuplicate
	}

	return v
}

// A session has exactly one uplink PDR that asks for an F-TEID; 0 means none
// was requested.
func uplinkTEID(createdPDRs []SPDRInfo) uint32 {
	for _, pdr := range createdPDRs {
		if pdr.TeID != 0 && !pdr.UEIP.IsValid() {
			return pdr.TeID
		}
	}

	return 0
}

// addRemoteIPToNeigh adds the given remote IP (as an in6_addr [16]byte) to the kernel
// neighbour table so that GTP encapsulated packets can be forwarded.
func (conn *SessionEngine) addRemoteIPToNeigh(ctx context.Context, remoteIP [16]byte) {
	var zero [16]byte
	if remoteIP == zero {
		return
	}

	ip := ebpf.In6AddrToIP(remoteIP)
	if !ip.IsValid() {
		return
	}

	if err := kernel.AddNeighbour(ctx, ip, conn.N3VRFDevice()); err != nil {
		logger.UpfLog.Warn("could not add gnb IP to neighbour list", logger.IPAddress(ip.String()), zap.Error(err))
	}
}
