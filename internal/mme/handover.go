// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"errors"
	"time"

	"github.com/ellanetworks/core/internal/epskeys"
	"github.com/ellanetworks/core/internal/interworking"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme/procedure"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// hoState tracks where an S1 handover is in its preparation (TS 36.413 §8.4).
type hoState uint8

const (
	hoPreparing  hoState = iota // HANDOVER REQUEST sent, awaiting acknowledge
	hoPrepared                  // HANDOVER COMMAND sent, awaiting notify
	hoCommitting                // HANDOVER NOTIFY received, the user-plane switch is in progress
)

type AdmittedERAB struct {
	Ebi      uint8
	EnbFTEID models.FTEID

	DLForwardingAddr *s1ap.TransportLayerAddress
	DLForwardingTEID *s1ap.GTPTEID
	ULForwardingAddr *s1ap.TransportLayerAddress
	ULForwardingTEID *s1ap.GTPTEID
}

func (a AdmittedERAB) Forwards() bool {
	return validForwardingPair(a.DLForwardingAddr, a.DLForwardingTEID) ||
		validForwardingPair(a.ULForwardingAddr, a.ULForwardingTEID)
}

func validForwardingPair(addr *s1ap.TransportLayerAddress, teid *s1ap.GTPTEID) bool {
	return addr != nil && addr.Valid() && teid != nil
}

type HandoverCandidate struct {
	Ebi   uint8
	Cause *s1ap.Cause
}

type handoverContext struct {
	state            hoState
	source           *UeConn
	target           *UeConn
	candidates       []HandoverCandidate
	admitted         []AdmittedERAB
	relocation       chan relocationOutcome
	directForwarding bool
	toFiveGS         bool
	relocationID     interworking.RelocationID
}

type relocationOutcome struct {
	targetToSource []byte
	unadmitted     []HandoverCandidate
	err            error
}

var ErrRelocationAbandoned = errors.New("mme: handover preparation abandoned")

func (m *MME) PrepareHandover(ue *UeContext, target S1APWriter, reqMMEID s1ap.MMEUES1APID, candidates []HandoverCandidate, direct bool, ueAMBR s1ap.UEAggregateMaximumBitRate) (targetMMEID s1ap.MMEUES1APID, newNH [32]byte, newNCC uint8, ok bool) {
	m.mu.Lock()

	if !ue.BeginKeyChainProc(procedure.S1Handover) {
		m.mu.Unlock()
		logger.MmeLog.Warn("Handover Required while a key-changing procedure is in progress",
			logger.MMEUeS1apID(uint32(reqMMEID)))

		return 0, [32]byte{}, 0, false
	}

	ue.mu.Lock()

	err := ue.advanceNextHopLocked()
	if err == nil {
		newNH, newNCC = ue.nh, ue.ncc
	}
	ue.mu.Unlock()

	if err != nil {
		ue.EndKeyChainProc(procedure.S1Handover)
		m.mu.Unlock()
		logger.MmeLog.Error("failed to advance NH for handover", zap.Error(err))

		return 0, [32]byte{}, 0, false
	}

	tid, idOK := m.allocConnIDLocked()
	if !idOK {
		ue.EndKeyChainProc(procedure.S1Handover)
		m.mu.Unlock()

		return 0, [32]byte{}, 0, false
	}

	targetConn := &UeConn{m: m, MMEUES1APID: s1ap.MMEUES1APID(tid)}
	targetConn.ue.Store(ue)
	targetConn.setENBUES1APID(enbUES1APIDUnspecified)
	targetConn.setConn(target)
	targetConn.bindLogFields(m.nodeLogFieldsLocked(target))
	targetConn.holdUEAMBR(&ueAMBR)

	if source := ue.Conn(); source != nil {
		targetConn.SetRRCEstablishmentCause(source.rrcCause.Load())
		targetConn.trace.Inherit(&source.trace)
	}

	m.registerConnLocked(tid, targetConn)

	ho := &handoverContext{
		state:            hoPreparing,
		source:           ue.Conn(),
		target:           targetConn,
		candidates:       candidates,
		directForwarding: direct,
	}
	ue.handover = ho

	targetMMEID = targetConn.MMEUES1APID
	m.mu.Unlock()

	return targetMMEID, newNH, newNCC, true
}

func (m *MME) stageRelocationToFiveGS(ue *UeContext, source *UeConn, candidates []HandoverCandidate) (interworking.RelocationID, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !ue.BeginKeyChainProc(procedure.S1Handover) {
		return 0, false
	}

	id := interworking.RelocationID(m.relocationIDs.Add(1))

	ue.handover = &handoverContext{
		state:        hoPreparing,
		source:       source,
		candidates:   candidates,
		toFiveGS:     true,
		relocationID: id,
	}

	return id, true
}

func (m *MME) RelocationToFiveGS(ue *UeContext) (interworking.RelocationID, bool) {
	if ue == nil {
		return 0, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if ue.handover == nil || !ue.handover.toFiveGS {
		return 0, false
	}

	return ue.handover.relocationID, true
}

func (m *MME) ClearRelocationToFiveGS(ue *UeContext, id interworking.RelocationID) (source *UeConn, ok bool) {
	if ue == nil {
		return nil, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || !ho.toFiveGS || ho.relocationID != id {
		return nil, false
	}

	source = ho.source

	m.clearHandoverLocked(ue)

	return source, true
}

func (m *MME) MarkRelocationToFiveGSPrepared(ue *UeContext, accepted map[uint8]struct{}) (unadmitted []HandoverCandidate, ok bool) {
	if ue == nil {
		return nil, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || !ho.toFiveGS || ho.state != hoPreparing {
		return nil, false
	}

	reported := make(map[uint8]struct{}, len(ho.candidates))

	for _, c := range ho.candidates {
		if _, isAccepted := accepted[c.Ebi]; isAccepted {
			continue
		}

		if _, dup := reported[c.Ebi]; dup {
			continue
		}

		reported[c.Ebi] = struct{}{}
		unadmitted = append(unadmitted, c)
	}

	ho.state = hoPrepared

	return unadmitted, true
}

func (m *MME) prepareRelocation(ue *UeContext, target S1APWriter, candidates []HandoverCandidate, ueAMBR s1ap.UEAggregateMaximumBitRate) (targetMMEID s1ap.MMEUES1APID, outcome <-chan relocationOutcome, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	held, heldOK := m.relocating[ue.Supi()]
	if !heldOK || held.ue != ue || held.cancelled {
		return 0, nil, false
	}

	if !ue.BeginKeyChainProc(procedure.S1Handover) {
		return 0, nil, false
	}

	tid, idOK := m.allocConnIDLocked()
	if !idOK {
		ue.EndKeyChainProc(procedure.S1Handover)

		return 0, nil, false
	}

	held.prepared = true

	targetConn := &UeConn{m: m, MMEUES1APID: s1ap.MMEUES1APID(tid)}
	targetConn.ue.Store(ue)
	targetConn.setENBUES1APID(enbUES1APIDUnspecified)
	targetConn.setConn(target)
	targetConn.bindLogFields(m.nodeLogFieldsLocked(target))
	targetConn.holdUEAMBR(&ueAMBR)
	ue.traceRelocationTarget(targetConn)
	m.registerConnLocked(tid, targetConn)

	delivery := make(chan relocationOutcome, 1)
	ue.handover = &handoverContext{
		state:      hoPreparing,
		target:     targetConn,
		candidates: candidates,
		relocation: delivery,
	}

	return targetConn.MMEUES1APID, delivery, true
}

func (m *MME) FinishRelocationPreparation(ue *UeContext, targetToSource []byte, unadmitted []HandoverCandidate) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ho := ue.handover; ho != nil {
		deliverRelocationLocked(ho, relocationOutcome{targetToSource: targetToSource, unadmitted: unadmitted})
	}
}

func deliverRelocationLocked(ho *handoverContext, out relocationOutcome) {
	if ho.relocation == nil {
		return
	}

	ho.relocation <- out

	ho.relocation = nil
}

func (m *MME) SuperviseHandover(ue *UeContext) {
	ue.SuperviseKeyChainProc(procedure.S1Handover, time.Now().Add(m.handoverGuardTimeout),
		func(cctx context.Context) (procedure.Disposition, error) {
			if m.unwindHandover(cctx, ue, causeHandoverTS1relocExpiry) == handoverCommitting {
				return procedure.Retain, nil
			}

			return procedure.Release, nil
		})
}

func (ho *handoverContext) targetIs(mmeID s1ap.MMEUES1APID, conn S1APWriter) bool {
	return ho.target != nil && ho.target.MMEUES1APID == mmeID && ho.target.Conn() == conn
}

func (ho *handoverContext) targetNotifiedBy(conn S1APWriter, enbUEID s1ap.ENBUES1APID) bool {
	return ho.target != nil && ho.target.Conn() == conn && ho.target.ENBUES1APID() == enbUEID
}

func (m *MME) MatchAndSetTargetENB(ue *UeContext, ackMMEID s1ap.MMEUES1APID, ackENBID s1ap.ENBUES1APID, conn S1APWriter) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || ho.state != hoPreparing || !ho.targetIs(ackMMEID, conn) {
		return false
	}

	m.setConnENBUES1APIDLocked(ho.target, ackENBID)
	ho.target.refreshLog()

	return true
}

func (m *MME) SetHandoverTargetCEModeB(ue *UeContext, supported bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ho := ue.handover; ho != nil && ho.target != nil {
		ho.target.CEModeBSupported = supported
		ho.target.CEModeBReported = true
	}
}

type HandoverPreparation struct {
	Unadmitted       []HandoverCandidate
	DirectForwarding bool
	SourceConn       S1APWriter
	SourceMMEID      s1ap.MMEUES1APID
	SourceENBID      s1ap.ENBUES1APID
}

func (m *MME) MarkHandoverPrepared(ue *UeContext, ackMMEID s1ap.MMEUES1APID, conn S1APWriter, admitted []AdmittedERAB) (prep HandoverPreparation, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || ho.state != hoPreparing || !ho.targetIs(ackMMEID, conn) {
		return HandoverPreparation{}, false
	}

	var unadmitted []HandoverCandidate

	admittedSet := make(map[uint8]struct{}, len(admitted))
	for _, a := range admitted {
		admittedSet[a.Ebi] = struct{}{}
	}

	reported := make(map[uint8]struct{}, len(ho.candidates))

	for _, c := range ho.candidates {
		if _, isAdmitted := admittedSet[c.Ebi]; isAdmitted {
			continue
		}

		if _, dup := reported[c.Ebi]; dup {
			continue
		}

		reported[c.Ebi] = struct{}{}
		unadmitted = append(unadmitted, c)
	}

	ho.admitted = admitted
	ho.state = hoPrepared

	prep = HandoverPreparation{Unadmitted: unadmitted, DirectForwarding: ho.directForwarding}

	if ho.source == nil {
		return prep, true
	}

	prep.SourceConn, prep.SourceMMEID, prep.SourceENBID = ho.source.Conn(), ho.source.MMEUES1APID, ho.source.ENBUES1APID()

	return prep, true
}

// HandoverTargetMatches reports whether an in-flight handover's target association
// matches the given MME-UE-S1AP-ID and connection (TS 36.413 §8.4.2.3).
func (m *MME) HandoverTargetMatches(ue *UeContext, mmeID s1ap.MMEUES1APID, conn S1APWriter) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover

	return ho != nil && ho.targetIs(mmeID, conn)
}

// HandoverStatusTarget returns the target association of an in-flight handover so
// the source's status container can be relayed (TS 36.413 §8.4.6/§8.4.7).
func (m *MME) HandoverStatusTarget(ue *UeContext) (targetConn S1APWriter, targetMMEID s1ap.MMEUES1APID, targetENBID s1ap.ENBUES1APID, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || ho.target == nil {
		return nil, 0, 0, false
	}

	return ho.target.Conn(), ho.target.MMEUES1APID, ho.target.ENBUES1APID(), true
}

func (m *MME) MarkHandoverCommitting(ue *UeContext, conn S1APWriter, notifyENBID s1ap.ENBUES1APID) (admitted []AdmittedERAB, source *UeConn, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || ho.state != hoPrepared || !ho.targetNotifiedBy(conn, notifyENBID) {
		return nil, nil, false
	}

	ho.state = hoCommitting

	return ho.admitted, ho.source, true
}

func (m *MME) FinishHandoverCommit(ue *UeContext, conn S1APWriter, notifyENBID s1ap.ENBUES1APID) (source *UeConn, targetMMEID s1ap.MMEUES1APID, ok bool) {
	ue.connMu.Lock()
	defer ue.connMu.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	if ho == nil || ho.state != hoCommitting || !ho.targetNotifiedBy(conn, notifyENBID) {
		return nil, 0, false
	}

	source = ho.source
	if source != nil && (ue.Conn() != source || source.releasing) {
		return nil, 0, false
	}

	target := ho.target

	target.SetICS(ICSCompleted)

	if target.CEModeBReported {
		ue.mu.Lock()
		ue.setCEModeBSupportedLocked(target.CEModeBSupported)
		ue.mu.Unlock()
	}

	ue.active.Store(target)
	m.refreshLastSeenLocked(ue, target)

	if source == nil {
		m.clearHandoverLocked(ue)

		return nil, target.MMEUES1APID, true
	}

	source.ue.Store(nil) // its Release Complete removes the connection
	source.releaseCommanded.Store(true)
	m.clearHandoverLocked(ue)

	return source, target.MMEUES1APID, true
}

func (m *MME) ReleaseHandoverSource(ctx context.Context, source *UeConn) {
	m.guardDetachedRelease(ctx, source)
	SendUEContextRelease(ctx, m, source.Conn(), source.MMEUES1APID, source.ENBUES1APID(), true, CauseHandoverSuccess)
}

func (m *MME) CancelHandover(ue *UeContext) (releaseConn S1APWriter, releaseMMEID s1ap.MMEUES1APID, releaseENBID s1ap.ENBUES1APID, pair, hasTarget, aborted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ho := ue.handover
	switch {
	case ho == nil:
		// Nothing to cancel; the caller still acknowledges (TS 36.413 §8.4.5.4).
	case ho.state == hoCommitting:
		// Too late to cancel: acknowledge but let the in-flight move finish.
	default:
		if ho.target != nil {
			releaseConn, releaseMMEID, releaseENBID = ho.target.Conn(), ho.target.MMEUES1APID, ho.target.ENBUES1APID()
			pair = ho.state == hoPrepared
			hasTarget = true
		}

		aborted = true

		m.clearHandoverLocked(ue)
	}

	return releaseConn, releaseMMEID, releaseENBID, pair, hasTarget, aborted
}

func (m *MME) BeginPathSwitch(ue *UeContext) (curNH [32]byte, curNCC uint8, mmeID s1ap.MMEUES1APID, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ue.Conn() != nil {
		mmeID = ue.Conn().MMEUES1APID
	}

	if !ue.BeginKeyChainProc(procedure.PathSwitch) {
		return curNH, curNCC, mmeID, false
	}

	ue.mu.Lock()
	curNH, curNCC = ue.nh, ue.ncc
	ue.mu.Unlock()

	return curNH, curNCC, mmeID, true
}

func (m *MME) ClearKeyChainBusy(ue *UeContext) {
	m.mu.Lock()
	ue.clearKeyChainProc()
	m.mu.Unlock()
}

func (m *MME) TryClaimKeyChain(ue *UeContext) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return ue.BeginKeyChainProc(procedure.SecurityMode)
}

func (m *MME) AdvancePathSwitchNH(ue *UeContext, curNH [32]byte) ([32]byte, error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return epskeys.DeriveNH(ue.kasme, curNH[:])
}

func (m *MME) CommitPathSwitch(ue *UeContext, expected *UeConn, conn S1APWriter, enbUEID s1ap.ENBUES1APID, newNH [32]byte, curNCC uint8) (ncc uint8, ok bool) {
	ue.connMu.Lock()
	defer ue.connMu.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()

	if expected == nil || ue.Conn() != expected || expected.releasing {
		return 0, false
	}

	m.rebindConnLocked(expected, conn, enbUEID)
	expected.bindLogFields(m.nodeLogFieldsLocked(conn))

	m.refreshLastSeenLocked(ue, expected)

	ue.mu.Lock()
	ue.nh = newNH
	ue.ncc = (curNCC + 1) & 0x07
	newNCC := ue.ncc
	ue.mu.Unlock()

	return newNCC, true
}

func (m *MME) clearHandoverLocked(ue *UeContext) {
	ho := ue.handover
	if ho == nil {
		return
	}

	deliverRelocationLocked(ho, relocationOutcome{err: ErrRelocationAbandoned})

	if ho.target != nil && ho.target != ue.Conn() {
		ho.target.ue.Store(nil)
		m.releaseConnIDLocked(uint32(ho.target.MMEUES1APID))
	}

	ue.handover = nil
	ue.EndKeyChainProc(procedure.S1Handover)
}

// ClearHandover drops the UE's in-flight handover context under MME.mu.
func (m *MME) ClearHandover(ue *UeContext) {
	m.mu.Lock()
	m.clearHandoverLocked(ue)
	m.mu.Unlock()
}

func (m *MME) FailHandoverToSource(ctx context.Context, ue *UeContext, cause s1ap.Cause) {
	m.mu.Lock()
	ho := ue.handover

	if ho == nil {
		m.mu.Unlock()
		return
	}

	if ho.source == nil {
		deliverRelocationLocked(ho, relocationOutcome{err: interworking.TargetRefusal{Cause: cause}})
		m.clearHandoverLocked(ue)
		m.mu.Unlock()

		return
	}

	sourceConn := ho.source.Conn()
	sourceMMEID := ho.source.MMEUES1APID
	sourceENBID := ho.source.ENBUES1APID()

	m.clearHandoverLocked(ue)
	m.mu.Unlock()

	SendHandoverPreparationFailure(ctx, m, sourceConn, sourceMMEID, sourceENBID, cause)
}

// TS 36.413 §8.4.5.1
type handoverUnwind uint8

const (
	handoverAbandoned handoverUnwind = iota
	handoverCommitting
	handoverNotInProgress
)

func (m *MME) abandonHandover(ctx context.Context, ue *UeContext, cause s1ap.Cause) bool {
	return m.unwindHandover(ctx, ue, cause) == handoverAbandoned
}

func (m *MME) unwindHandover(ctx context.Context, ue *UeContext, cause s1ap.Cause) handoverUnwind {
	m.mu.Lock()

	ho := ue.handover

	switch {
	case ho == nil:
		m.mu.Unlock()
		return handoverNotInProgress
	case ho.state == hoCommitting:
		m.mu.Unlock()
		return handoverCommitting
	}

	releaseTarget := ho.target
	releasePair := ho.state == hoPrepared
	relocated := ho.source == nil

	m.clearHandoverLocked(ue)
	m.mu.Unlock()

	m.CloseForwardingTunnels(ctx, ue)

	if relocated {
		m.dropRelocation(ctx, ue)
	} else {
		defer m.ResumeBearerReconfigurationAfterHandover(ctx, ue)
	}

	if releaseTarget == nil {
		return handoverAbandoned
	}

	logger.From(ctx, logger.MmeLog).Warn("S1 handover abandoned",
		zap.Uint32("target_mme_ue_s1ap_id", uint32(releaseTarget.MMEUES1APID)))

	SendUEContextRelease(ctx, m, releaseTarget.Conn(), releaseTarget.MMEUES1APID, releaseTarget.ENBUES1APID(), releasePair, cause)

	return handoverAbandoned
}

func (m *MME) ReleaseDetachedConn(conn S1APWriter, mmeUEID s1ap.MMEUES1APID, enbUEID s1ap.ENBUES1APID) bool {
	m.mu.Lock()

	c, ok := m.conns[uint32(mmeUEID)]
	if !ok || c.ue.Load() != nil || c.Conn() != conn || c.ENBUES1APID() != enbUEID {
		m.mu.Unlock()

		return false
	}

	m.releaseConnIDLocked(uint32(mmeUEID))

	m.mu.Unlock()

	return true
}

func (m *MME) releaseDetachedConnIfHeld(c *UeConn) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if held, ok := m.conns[uint32(c.MMEUES1APID)]; !ok || held != c || c.ue.Load() != nil {
		return false
	}

	m.releaseConnIDLocked(uint32(c.MMEUES1APID))

	return true
}

func SendHandoverPreparationFailure(ctx context.Context, m *MME, conn S1APWriter, mmeUEID s1ap.MMEUES1APID, enbUEID s1ap.ENBUES1APID, cause s1ap.Cause) {
	fail := &s1ap.HandoverPreparationFailure{MMEUES1APID: s1ap.Ptr(mmeUEID), ENBUES1APID: s1ap.Ptr(enbUEID), Cause: s1ap.Ptr(cause)}

	b, err := fail.Marshal()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to marshal Handover Preparation Failure", zap.Error(err))
		return
	}

	_ = m.SendToRadio(ctx, conn, S1APProcedureHandoverPreparationFailure, b)
}

func SendUEContextRelease(ctx context.Context, m *MME, conn S1APWriter, mmeUEID s1ap.MMEUES1APID, enbUEID s1ap.ENBUES1APID, pair bool, cause s1ap.Cause) {
	cmd := &s1ap.UEContextReleaseCommand{
		UES1APIDs: ueS1APIDs(mmeUEID, enbUEID, pair),
		Cause:     s1ap.Ptr(cause),
	}

	b, err := cmd.Marshal()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to marshal handover UE Context Release Command", zap.Error(err))
		return
	}

	logger.From(ctx, logger.MmeLog).Debug("UE Context Release Command", logger.MMEUeS1apID(uint32(mmeUEID)))
	_ = m.SendToRadio(ctx, conn, S1APProcedureUEContextReleaseCommand, b)
}

var (
	CauseHandoverSuccess              = s1ap.CauseRadioNetworkSuccessfulHandover.Cause()
	causeHandoverTS1relocExpiry       = s1ap.CauseRadioNetworkTS1RelocOverallExpiry.Cause()
	causeHandoverCancelled            = s1ap.CauseRadioNetworkHandoverCancelled.Cause()
	causeHandoverEUTRANReason         = s1ap.CauseRadioNetworkReleaseDueToEUTRANGeneratedReason.Cause()
	causeHandoverInterSystemTriggered = s1ap.CauseRadioNetworkS1InterSystemHandoverTriggered.Cause()
	causeHandoverUnspecified          = s1ap.CauseRadioNetworkUnspecified.Cause()
)

func (ue *UeContext) advanceNextHop() error {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.advanceNextHopLocked()
}

func (ue *UeContext) advanceNextHopLocked() error {
	nh, err := epskeys.DeriveNH(ue.kasme, ue.nh[:])
	if err != nil {
		return err
	}

	ue.nh = nh
	ue.ncc = (ue.ncc + 1) & 0x07

	return nil
}

func (m *MME) HandoverTraceActivation(ue *UeContext) (*s1ap.TraceActivation, error) {
	m.mu.Lock()

	var target *UeConn
	if ue != nil && ue.handover != nil {
		target = ue.handover.target
	}

	m.mu.Unlock()

	return target.HandoverTraceActivation()
}
