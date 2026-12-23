// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// ModifySession modifies an existing UPF session from typed Go structs.
func (conn *SessionEngine) ModifySession(ctx context.Context, req *models.ModifyRequest) (*models.ModifyResponse, error) {
	ctx, span := tracer.Start(ctx, "upf/modify_session",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attrs.SessionOperation("modify"),
			attrs.SEID(req.SEID),
		),
	)
	defer span.End()

	session := conn.GetSession(req.SEID)
	if session == nil {
		err := fmt.Errorf("%w: SEID %d", models.ErrSessionNotFound, req.SEID)
		span.RecordError(err)
		span.SetStatus(codes.Error, "session not found")

		return nil, err
	}

	// Held across resolve → apply, and before opMu (filterMu is the outermost
	// engine lock), so the slot resolved here cannot be freed and reissued under it.
	conn.filterMu.RLock()

	session.opMu.Lock()

	drain, endMarkers, resp, err := conn.modifySessionLocked(ctx, span, req, session)

	session.opMu.Unlock()
	conn.filterMu.RUnlock()

	if err != nil {
		return nil, err
	}

	conn.sendEndMarkers(endMarkers)

	if drain {
		if b := conn.downlinkBuffer(); b != nil {
			b.Drain(req.SEID)
		}
	}

	return resp, nil
}

// modifySessionLocked applies the modification and reports whether any PDR's
// FAR transitioned into forwarding. The caller holds filterMu (read) and
// session.opMu.
func (conn *SessionEngine) modifySessionLocked(ctx context.Context, span trace.Span, req *models.ModifyRequest, session *Session) (bool, []endMarkerTarget, *models.ModifyResponse, error) {
	if session.deleted {
		err := fmt.Errorf("session %d is being deleted: %w", req.SEID, models.ErrSessionUnrecoverable)
		span.RecordError(err)

		return false, nil, nil, err
	}

	oldNIID := session.networkInstance()
	newNIID := oldNIID

	if req.Forwarding != nil {
		id, err := conn.networkInstanceID(req.Forwarding.NetworkInstance)
		if err != nil {
			span.RecordError(err)
			return false, nil, nil, fmt.Errorf("session %d: %w", req.SEID, err)
		}

		newNIID = id
	}

	if err := conn.retireQERMeters(session); err != nil {
		span.RecordError(err)
		return false, nil, nil, fmt.Errorf("could not retire QER meters awaiting cleanup: %w", err)
	}

	bpfObjects := conn.BpfObjects

	pdrContext := NewPDRCreationContext(session, conn.FteIDResourceManager)

	snapPDRs, snapFARs, snapQERs := session.snapshot()

	var (
		txn, stateTxn  sessionTxn
		createdMeters  []uint32
		allocatedTEIDs []uint32
		published      bool
	)

	fail := func(err error) (bool, []endMarkerTarget, *models.ModifyResponse, error) {
		attemptedPDRs := session.ListPDRs()
		session.restore(snapPDRs, snapFARs, snapQERs)

		refErr := txn.rollback(ctx)

		if published {
			if syncErr := conn.syncClassifier(session); syncErr != nil {
				refErr = errors.Join(refErr, syncErr)
			}
		}

		cleanupErr := refErr
		if cleanupErr == nil && published && (len(createdMeters) > 0 || len(stateTxn.undo) > 0) {
			cleanupErr = conn.waitForPrograms(session)
		}

		if cleanupErr == nil {
			cleanupErr = errors.Join(conn.deleteQERMeters(session, createdMeters), stateTxn.rollback(ctx))
			for _, teid := range allocatedTEIDs {
				pdrContext.FteIDResourceManager.ReleaseTEID(session.SEID, teid)
			}
		}

		if refErr != nil {
			session.deleted = true
			session.addCleanupPDRs(slices.Collect(maps.Values(attemptedPDRs))...)

			err = fmt.Errorf("%w: %w", models.ErrSessionUnrecoverable, err)
		}

		if cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("modification cleanup incomplete: %w", cleanupErr))
		}

		span.RecordError(err)

		return false, nil, nil, err
	}

	if err := conn.createURRsLocked(ctx, &stateTxn, session, req.UpdateURRs); err != nil {
		return fail(err)
	}

	touched := make(map[uint32]struct{}, len(req.UpdatePDRs))

	drain := false

	var endMarkers []endMarkerTarget

	accessRadio := session.accessRadio()

	for _, far := range req.UpdateFARs {
		oldFarInfo := session.GetFar(far.FARID)

		sFarInfo := farInfoFromMerge(far, conn.n3AddressIPv4, conn.n3AddressIPv6, oldFarInfo)
		sFarInfo.RadioID = conn.radioID(far, oldFarInfo.RadioID)

		if req.SendEndMarkers {
			if target, ok := endMarkerTargetFor(oldFarInfo, sFarInfo); ok {
				endMarkers = appendEndMarkerTarget(endMarkers, target)
			}
		}

		go conn.addRemoteIPToNeigh(ctx, sFarInfo.RemoteIP)

		session.PutFar(far.FARID, sFarInfo)

		restampReferencingPDRs(session, touched, func(p SPDRInfo) bool { return p.PdrInfo.FarID == far.FARID },
			func(p *SPDRInfo) { p.PdrInfo.Far = sFarInfo })

		logger.From(ctx, logger.UpfLog).Debug("Updated Forwarding Action Rule",
			logger.FARID(far.FARID), zap.Any("far_info", sFarInfo))
	}

	for _, qer := range req.UpdateQERs {
		qerInfo := qerInfoFromMerge(qer, session.GetQer(qer.QERID))
		if qer.FiveQI != 0 {
			qerInfo.ClassID = conn.trafficClassID(session, qer.FiveQI)
		}

		session.PutQer(qer.QERID, qerInfo)

		restampReferencingPDRs(session, touched, func(p SPDRInfo) bool { return p.PdrInfo.QerID == qer.QERID },
			func(p *SPDRInfo) { p.PdrInfo.Qer = qerInfo })

		logger.From(ctx, logger.UpfLog).Debug("Updated QoS Enforcement Rule",
			logger.QERID(qer.QERID), zap.Any("qer_info", qerInfo))
	}

	farMap := make(map[uint32]ebpf.FarInfo)
	maps.Copy(farMap, session.ListFARs())

	destinations := farDestinations(req.UpdateFARs)

	qerMap := make(map[uint32]ebpf.QerInfo)
	maps.Copy(qerMap, session.ListQERs())

	var releasable []uint32

	for _, pdr := range req.UpdatePDRs {
		old, hadOld := session.LookupPDR(uint32(pdr.PDRID))

		spdrInfo := old
		if !hadOld {
			spdrInfo.PdrID = uint32(pdr.PDRID)
			spdrInfo.PdrInfo.SEID = req.SEID
			spdrInfo.PdrInfo.PdrID = uint32(pdr.PDRID)
			spdrInfo.PdrInfo.IMSI = session.IMSI()
		}

		allocated, err := pdrContext.ExtractPDR(pdr, &spdrInfo, farMap, destinations, qerMap)
		if err != nil {
			return fail(fmt.Errorf("couldn't extract PDR info: %w", err))
		}

		if allocated {
			allocatedTEIDs = append(allocatedTEIDs, spdrInfo.TeID)
		}

		if hadOld && old.TeID != 0 && !old.UEIP.IsValid() && old.TeID != spdrInfo.TeID {
			releasable = append(releasable, old.TeID)
		}

		if policyID := modifyPolicyID(req, session); policyID != "" {
			spdrInfo.PdrInfo.FilterMapIndex = policyFilterIndex(policyID, spdrInfo, conn.resolveFilterIndexLocked(policyID, pdrDirection(spdrInfo)))
		}

		session.PutPDR(uint32(pdr.PDRID), spdrInfo)

		touched[uint32(pdr.PDRID)] = struct{}{}
	}

	var removedPDRs []SPDRInfo

	for _, pdrID := range req.RemovePDRs {
		removed, ok := session.RemovePDR(uint32(pdrID))
		if !ok {
			continue
		}

		delete(touched, uint32(pdrID))

		if removed.TeID != 0 && !removed.UEIP.IsValid() {
			releasable = append(releasable, removed.TeID)
		}

		if old, ok := snapPDRs[uint32(pdrID)]; ok {
			removedPDRs = append(removedPDRs, old)
			if old.TeID != 0 && !old.UEIP.IsValid() {
				releasable = append(releasable, old.TeID)
			}
		}
	}

	for _, qerID := range req.RemoveQERs {
		if _, installed := session.ListQERs()[qerID]; installed {
			for _, pdr := range session.ListPDRs() {
				if pdr.PdrInfo.QerID == qerID {
					return fail(fmt.Errorf("PDR %d still references removed QER %d", pdr.PdrID, qerID))
				}
			}
		}

		session.RemoveQer(qerID)
	}

	if err := checkSessionQERReferences(session); err != nil {
		return fail(err)
	}

	if err := checkSessionURRReferences(session, req.RemoveURRs); err != nil {
		return fail(err)
	}

	var err error

	createdMeters, err = conn.createQERMeters(session, snapQERs)
	if err != nil {
		return fail(fmt.Errorf("couldn't provision QER meters: %w", err))
	}

	for _, pdrID := range slices.Sorted(maps.Keys(touched)) {
		spdrInfo := session.GetPDR(pdrID)
		old, hadOld := snapPDRs[pdrID]

		txn.onRollback(func() error {
			if err := unapplyPDR(spdrInfo, session, bpfObjects); err != nil {
				return err
			}

			if hadOld {
				return applyPDR(old, session, bpfObjects)
			}

			return nil
		})
	}

	oldNATExempt, oldLocalSwitch := session.forwarding()
	forwardingChanged := req.Forwarding != nil &&
		(req.Forwarding.NATExempt != oldNATExempt || req.Forwarding.LocalSwitch != oldLocalSwitch || newNIID != oldNIID)

	restoreForwarding := func() {
		session.SetNATExempt(oldNATExempt)
		session.SetLocalSwitch(oldLocalSwitch)
		session.SetNetworkInstance(oldNIID)
	}

	if forwardingChanged {
		session.SetNATExempt(req.Forwarding.NATExempt)
		session.SetLocalSwitch(req.Forwarding.LocalSwitch)
		session.SetNetworkInstance(newNIID)
		txn.onRollback(func() error {
			restoreForwarding()
			return nil
		})
	}

	published = len(session.ListPDRs()) > 0 || len(snapPDRs) > 0

	session.unpublished = session.unpublished && !published
	if err := conn.syncClassifier(session); err != nil {
		return fail(err)
	}

	supersededTEIDs := make(map[uint32]struct{})

	if session.accessRadio() != accessRadio {
		restampReferencingPDRs(session, touched, func(p SPDRInfo) bool { return !p.UEIP.IsValid() && p.TeID != 0 },
			func(*SPDRInfo) {})
	}

	for _, pdrID := range slices.Sorted(maps.Keys(touched)) {
		spdrInfo := session.GetPDR(pdrID)
		old, hadOld := snapPDRs[pdrID]

		if err := applyPDR(spdrInfo, session, bpfObjects); err != nil {
			return fail(fmt.Errorf("couldn't apply PDR: %w", err))
		}

		if hadOld && pdrKeyChanged(old, spdrInfo) {
			_, removed := supersededTEIDs[old.TeID]

			if old.UEIP.IsValid() || !removed {
				if err := unapplyPDR(old, session, bpfObjects); err != nil {
					return fail(fmt.Errorf("couldn't remove the superseded PDR entry: %w", err))
				}
			}

			if !old.UEIP.IsValid() {
				supersededTEIDs[old.TeID] = struct{}{}
			}
		}

		if spdrInfo.PdrInfo.Far.Action&farForward != 0 {
			bpfObjects.ClearNotified(req.SEID, uint16(pdrID))

			if !hadOld || old.PdrInfo.Far.Action&farForward == 0 {
				drain = true
			}
		}
	}

	for _, removed := range removedPDRs {
		txn.onRollback(func() error {
			return applyPDR(removed, session, bpfObjects)
		})

		if err := pdrContext.deletePDR(removed, bpfObjects); err != nil {
			return fail(fmt.Errorf("couldn't remove PDR %d: %w", removed.PdrID, err))
		}
	}

	for _, farID := range req.RemoveFARs {
		session.RemoveFar(farID)
	}

	if forwardingChanged && !session.unpublished {
		for _, pdrID := range slices.Sorted(maps.Keys(session.ListPDRs())) {
			if _, done := touched[pdrID]; done {
				continue
			}

			pdr := session.GetPDR(pdrID)

			txn.onRollback(func() error {
				restoreForwarding()
				return applyPDR(pdr, session, bpfObjects)
			})

			if err := applyPDR(pdr, session, bpfObjects); err != nil {
				return fail(fmt.Errorf("apply forwarding to PDR %d: %w", pdrID, err))
			}
		}
	}

	if err := conn.syncClassifier(session); err != nil {
		return fail(err)
	}

	if req.PolicyID != "" && req.PolicyID != session.PolicyID() {
		oldPolicyID := session.PolicyID()
		session.SetPolicyID(req.PolicyID)

		conn.mu.Lock()
		conn.deregisterPolicy(oldPolicyID, session.SEID)
		conn.registerPolicy(req.PolicyID, session.SEID)
		conn.mu.Unlock()
	}

	for _, teid := range releasable {
		if !session.holdsTEID(teid) {
			pdrContext.FteIDResourceManager.ReleaseTEID(session.SEID, teid)
		}
	}

	retired := retiredQERMeters(session)

	var barrierErr error
	if len(req.RemoveURRs) > 0 || (len(retired) > 0 && !session.unpublished) {
		barrierErr = conn.waitForPrograms(session)
	}

	usage := conn.removeURRsLocked(ctx, session, req.RemoveURRs, barrierErr)

	if len(retired) > 0 {
		retireErr := barrierErr
		if retireErr == nil {
			retireErr = conn.deleteQERMeters(session, retired)
		}

		if retireErr != nil {
			logger.From(ctx, logger.UpfLog).Warn("could not retire QER meters after session modification",
				logger.SEID(session.SEID), zap.Error(retireErr))
		}
	}

	logger.From(ctx, logger.UpfLog).Debug("Session modification successful")

	return drain, endMarkers, &models.ModifyResponse{ChosenTEIDs: chosenTEIDs(session), Usage: usage}, nil
}

func (conn *SessionEngine) createURRsLocked(ctx context.Context, txn *sessionTxn, session *Session, urrs []models.URR) error {
	var created []uint32

	for _, urr := range urrs {
		if session.usage.tracks(urr.URRID) || slices.Contains(created, urr.URRID) {
			continue
		}

		if len(session.usage.trackedIDs()) >= models.MaxSessionURRs {
			return fmt.Errorf("the session needs more than %d URRs", models.MaxSessionURRs)
		}

		if conn.BpfObjects != nil {
			if err := conn.BpfObjects.NewUrr(session.SEID, urr.URRID); err != nil {
				return fmt.Errorf("can't put URR %d: %w", urr.URRID, err)
			}
		}

		session.usage.track(urr.URRID, time.Now())
		created = append(created, urr.URRID)

		txn.onRollback(func() error {
			reports, err := conn.removeURRs(ctx, session, []uint32{urr.URRID})
			if uplink, downlink := models.UsageVolume(reports); uplink+downlink > 0 {
				logger.From(ctx, logger.UpfLog).Error("usage bytes lost: a failed modification removed a URR that had measured traffic",
					logger.SEID(session.SEID), logger.URRID(urr.URRID), logger.UplinkVolume(uplink), logger.DownlinkVolume(downlink))
			}

			return err
		})

		logger.From(ctx, logger.UpfLog).Debug("Created Usage Reporting Rule", logger.URRID(urr.URRID))
	}

	return nil
}

func checkSessionURRReferences(session *Session, removing []uint32) error {
	for _, pdr := range session.ListPDRs() {
		id := pdr.PdrInfo.UrrID
		if id == 0 {
			continue
		}

		if !session.usage.tracks(id) || slices.Contains(removing, id) {
			return fmt.Errorf("PDR %d references URR %d, which the session does not keep", pdr.PdrID, id)
		}
	}

	return nil
}

func (conn *SessionEngine) removeURRsLocked(ctx context.Context, session *Session, ids []uint32, barrierErr error) []models.UsageReport {
	if len(ids) == 0 {
		return nil
	}

	if barrierErr != nil {
		logger.From(ctx, logger.UpfLog).Error("usage bytes lost: could not wait for running datapath programs before the final reading",
			logger.SEID(session.SEID), zap.Error(barrierErr))
	}

	reports, err := conn.removeURRs(ctx, session, ids)
	if err != nil {
		logger.From(ctx, logger.UpfLog).Warn("could not remove every URR of the session",
			logger.SEID(session.SEID), zap.Error(err))
	}

	return reports
}

func chosenTEIDs(session *Session) map[uint8]uint32 {
	teids := make(map[uint8]uint32)

	for _, pdr := range session.ListPDRs() {
		if pdr.ChooseID != 0 && pdr.TeID != 0 {
			teids[pdr.ChooseID] = pdr.TeID
		}
	}

	return teids
}

func modifyPolicyID(req *models.ModifyRequest, session *Session) string {
	if req.PolicyID != "" {
		return req.PolicyID
	}

	return session.PolicyID()
}

func restampReferencingPDRs(session *Session, touched map[uint32]struct{}, matches func(SPDRInfo) bool, mutate func(*SPDRInfo)) {
	for _, spdrInfo := range session.ListPDRs() {
		if !matches(spdrInfo) {
			continue
		}

		mutate(&spdrInfo)
		session.PutPDR(spdrInfo.PdrID, spdrInfo)

		touched[spdrInfo.PdrID] = struct{}{}
	}
}

// farInfoFromMerge merges a models.FAR into an existing ebpf.FarInfo.
func farInfoFromMerge(far models.FAR, localIPv4 netip.Addr, localIPv6 netip.Addr, existing ebpf.FarInfo) ebpf.FarInfo {
	existing.Action = encodeApplyAction(far.ApplyAction)

	if fp := far.ForwardingParameters; fp != nil && fp.DestinationInterface == models.InterfaceCPFunction {
		existing.OuterHeaderCreation = uint8(models.OuterHeaderCreationGtpUUdpIpv4>>8) | ohcToCP
		existing.TeID = 0
		existing.RemoteIP = [16]byte{}
		existing.LocalIP = [16]byte{}
		existing.TransportLevelMarking = 0

		return existing
	}

	if fp := far.ForwardingParameters; fp != nil {
		existing.TransportLevelMarking = fp.TransportLevelMarking

		if ohc := fp.OuterHeaderCreation; ohc != nil {
			existing.OuterHeaderCreation = uint8(ohc.Description >> 8)
			if ohc.S1U {
				existing.OuterHeaderCreation |= ohcNoPSC
			}

			existing.TeID = ohc.TEID

			if ohc.Description == models.OuterHeaderCreationGtpUUdpIpv6 && ohc.IPv6Address != nil {
				existing.LocalIP = ebpf.IPToIn6Addr(localIPv6)

				v6 := ohc.IPv6Address.To16()
				if v6 != nil {
					var v6arr [16]byte
					copy(v6arr[:], v6)
					existing.RemoteIP = v6arr
				}
			} else if ohc.IPv4Address != nil {
				existing.LocalIP = ebpf.IPToIn6Addr(localIPv4)

				ip4 := ohc.IPv4Address.To4()
				if ip4 != nil {
					var ip4arr [4]byte
					copy(ip4arr[:], ip4)
					existing.RemoteIP = ebpf.IPToIn6Addr(netip.AddrFrom4(ip4arr))
				}
			} else {
				existing.LocalIP = ebpf.IPToIn6Addr(localIPv4)
			}
		}
	}

	return existing
}

// qerInfoFromMerge merges a models.QER into an existing ebpf.QerInfo.
func qerInfoFromMerge(qer models.QER, existing ebpf.QerInfo) ebpf.QerInfo {
	existing.Qfi = qer.QFI

	if qer.GateStatus != nil {
		existing.GateStatusDL = qer.GateStatus.DLGate
		existing.GateStatusUL = qer.GateStatus.ULGate
	}

	if qer.MBR != nil {
		existing.MaxBitrateDL = qer.MBR.DLMBR * 1000
		existing.MaxBitrateUL = qer.MBR.ULMBR * 1000
	}

	if qer.AveragingWindow != nil {
		existing.AveragingWindowMs = uint32(qer.AveragingWindow.Milliseconds())
	}

	return existing
}
