// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/interworking"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

var (
	ErrUnknownTargetENB     = fmt.Errorf("%w: mme: the target eNB is not connected", interworking.ErrUnknownTarget)
	ErrNoRelocatablePDN     = errors.New("mme: no PDN connection could be opened for the relocated UE")
	ErrRelocationInProgress = errors.New("mme: a handover to EPS is already in progress for this subscriber")
	ErrNoRelocation         = errors.New("mme: no handover to EPS is in progress for this subscriber")
	ErrRelocationTooLate    = fmt.Errorf("%w: mme", interworking.ErrRelocationTooLate)
)

func (m *MME) ForwardRelocation(ctx context.Context, req interworking.ForwardRelocationRequest) (interworking.ForwardRelocationResponse, error) {
	var none interworking.ForwardRelocationResponse

	globalENBID, err := targetGlobalENBID(req.Target)
	if err != nil {
		return none, err
	}

	ranID, err := RanNodeID(globalENBID)
	if err != nil {
		return none, fmt.Errorf("mme: target eNB: %w", err)
	}

	target, ok := m.FindConnectedRadioByRanID(ranID)
	if !ok {
		return none, fmt.Errorf("%w: %s", ErrUnknownTargetENB, ranID.String())
	}

	// The tracking area is the one the source RAN selected, PLMN included — on a
	// shared RAN that is not the eNB's own PLMN.
	selectedPLMN, err := EncodePLMN(req.Target.SelectedEPSTAI.PlmnID)
	if err != nil {
		return none, err
	}

	targetTAI := s1ap.TAI{PLMNIdentity: selectedPLMN, TAC: s1ap.TAC(req.Target.SelectedEPSTAI.TAC)}

	served, err := m.ServesTAI(ctx, targetTAI)
	if err != nil {
		return none, fmt.Errorf("mme: evaluate the target tracking area: %w", err)
	}

	if !served {
		return none, fmt.Errorf("%w: tracking area %s-%d is not served", ErrUnknownTargetENB,
			req.Target.SelectedEPSTAI.PlmnID, req.Target.SelectedEPSTAI.TAC)
	}

	allowed, err := m.N26Allowed(ctx, req.SUPI.IMSI())
	if err != nil {
		return none, fmt.Errorf("mme: resolve the subscriber: %w", err)
	}

	if !allowed {
		return none, interworking.RefuseN26Relocation()
	}

	access, err := ResolveAccess(ctx, m, req.SUPI.IMSI())
	if err != nil {
		return none, fmt.Errorf("mme: resolve the subscriber's access: %w", err)
	}

	if !access.Allow4G {
		return none, interworking.TargetRefusal{Cause: s1ap.CauseRadioNetworkHOTargetNotAllowed.Cause()}
	}

	ue := NewUeContext()
	ue.SetSupi(req.SUPI)
	ue.SetAccess(access)

	if err := m.admitArrivingVisitor(ctx, ue); err != nil {
		return none, err
	}

	if err := ue.InstallRelocatedSecurityContext(req.SecurityContext, MintAuthProofForInterworking()); err != nil {
		return none, err
	}

	if req.UENetworkCapability != nil {
		ue.SetUESecurityCapability(relocatedFeatures(*req.UENetworkCapability, req.SecurityContext.UESecurityCapability), nil, MintAuthProofForInterworking())
	}

	ue.mu.Lock()
	ue.Ambr = &models.Ambr{Uplink: req.UEAMBRUplink, Downlink: req.UEAMBRDownlink}
	ue.mu.Unlock()

	ue.TransitionTo(ctx, EMMRegistrationInitiated)

	if !m.beginRelocation(req.SUPI, req.ID, ue) {
		return none, ErrRelocationInProgress
	}

	if plmn, err := m.OperatorPLMN(ctx); err == nil {
		m.activateTraceSession(ctx, ue, plmn)
	}

	resp, err := m.relocate(ctx, ue, target, ranID.String(), req)
	if err != nil {
		m.dropRelocation(ctx, ue)

		return none, err
	}

	return resp, nil
}

func (m *MME) dropRelocation(ctx context.Context, ue *UeContext) {
	ctx = context.WithoutCancel(ctx)

	m.ReleaseAllSessions(ctx, ue, models.ReleaseFor(models.ReleaseHandoverFailure))
	m.RemoveUe(ctx, ue)
	m.endRelocation(ue.Supi(), ue)
}

func (m *MME) relocate(ctx context.Context, ue *UeContext, target *Radio, targetID string, req interworking.ForwardRelocationRequest) (interworking.ForwardRelocationResponse, error) {
	var none interworking.ForwardRelocationResponse

	ctx = logger.Into(ctx, logger.SUPI(ue.Supi().String()))

	accepted, err := m.openRelocatedPDNs(ctx, ue, req.PDNConnections)
	if err != nil {
		return none, err
	}

	bearers, candidates, ok := HandoverBearers(ue, false)
	if !ok {
		return none, ErrNoRelocatablePDN
	}

	restriction, err := m.handoverRestrictionList(ctx)
	if err != nil {
		return none, err
	}

	ueAMBR := S1APUEAMBR(ue.RANUEAMBR())

	targetMMEID, outcome, ok := m.prepareRelocation(ue, target.Conn, candidates, ueAMBR)
	if !ok {
		return none, fmt.Errorf("mme: could not prepare a handover to eNB %s", targetID)
	}

	hoReq := &s1ap.HandoverRequest{
		MMEUES1APID:             targetMMEID,
		HandoverType:            s1ap.HandoverTypeFiveGSToEPS,
		Cause:                   s1ap.Ptr(req.Cause),
		UEAMBR:                  ueAMBR,
		ERABToBeSetup:           bearers,
		SourceToTarget:          s1ap.TransparentContainer(req.SourceToTarget),
		UESecurityCapabilities:  S1apSecurityCapabilities(ue.UeNetCap()),
		HandoverRestrictionList: restriction,
		SecurityContext: s1ap.SecurityContext{
			NextHopChainingCount: req.SecurityContext.NCC,
			NextHopParameter:     s1ap.SecurityKey(req.SecurityContext.NH),
		},
		CEModeBRestricted: ue.CEModeBRestricted(),
	}

	traceActivation, err := m.HandoverTraceActivation(ue)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("could not build Trace Activation for the Handover Request", zap.Error(err))
	}

	hoReq.TraceActivation = traceActivation

	b, err := hoReq.Marshal()
	if err != nil {
		m.ClearHandover(ue)

		return none, fmt.Errorf("mme: marshal inter-system Handover Request: %w", err)
	}

	logger.From(ctx, logger.MmeLog).Info("Handover Request (5GS to EPS)",
		logger.SUPI(ue.Supi().String()),
		zap.Uint32("target_mme_ue_s1ap_id", uint32(targetMMEID)),
		zap.String("target_enb", targetID),
		zap.Int("e_rabs", len(bearers)))
	_ = m.SendToRadio(ctx, target.Conn, S1APProcedureHandoverRequest, b)
	m.SuperviseHandover(ue)

	select {
	case out := <-outcome:
		if out.err != nil {
			return none, out.err
		}

		m.SuperviseHandover(ue)

		return interworking.ForwardRelocationResponse{
			TargetToSource:      out.targetToSource,
			AcceptedPDUSessions: m.dropUnadmittedPDNs(ctx, ue, accepted, out.unadmitted),
		}, nil
	case <-ctx.Done():
		m.abandonHandover(context.WithoutCancel(ctx), ue, causeHandoverTS1relocExpiry)

		return none, ctx.Err()
	}
}

func (m *MME) openRelocatedPDNs(ctx context.Context, ue *UeContext, conns []interworking.PDNConnection) (map[uint8]uint8, error) {
	accepted := make(map[uint8]uint8, len(conns))

	for _, c := range conns {
		subscription, _ := m.APNSubscription(ue, c.APN)

		bearer, err := m.Session.CreateEPSSession(ctx, models.EPSBearerRequest{
			IMSI:              ue.IMSI(),
			EPSBearerIdentity: c.EPSBearerIdentity,
			PDUSessionID:      c.PDUSessionID,
			Snssai:            &c.Snssai,
			APN:               c.APN,
			RequestType:       eps.RequestTypeHandover,
			Subscription:      subscription,
		})
		if err != nil {
			logger.From(ctx, logger.MmeLog).Warn("failed to take over a PDU session as a PDN connection; leaving it behind",
				logger.SUPI(ue.Supi().String()), zap.String("apn", c.APN),
				zap.Uint8("ebi", c.EPSBearerIdentity), zap.Error(err))

			continue
		}

		m.publishRelocatedPDN(ue, c.EPSBearerIdentity, c.APN, bearer)

		accepted[c.EPSBearerIdentity] = c.PDUSessionID
	}

	if len(accepted) == 0 {
		return nil, ErrNoRelocatablePDN
	}

	return accepted, nil
}

func (m *MME) publishRelocatedPDN(ue *UeContext, ebi uint8, apn string, bearer models.EPSBearer) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.publishPDNLocked(ebi, apn, bearer)
}

func (m *MME) dropUnadmittedPDNs(ctx context.Context, ue *UeContext, accepted map[uint8]uint8, unadmitted []HandoverCandidate) []uint8 {
	for _, c := range unadmitted {
		if p := m.LookupPDN(ue, c.Ebi); p != nil {
			m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseHandoverFailure))
		}

		delete(accepted, c.Ebi)
	}

	out := make([]uint8, 0, len(accepted))
	for _, pduSessionID := range accepted {
		out = append(out, pduSessionID)
	}

	slices.Sort(out)

	return out
}

func (m *MME) CompleteRelocation(ctx context.Context, ue *UeContext) {
	supi := ue.Supi()

	m.mu.Lock()
	held := m.relocating[supi]
	m.mu.Unlock()

	if held == nil || held.ue != ue {
		logger.From(ctx, logger.MmeLog).Warn("completing a relocation the MME no longer holds",
			logger.SUPI(supi.String()))

		return
	}

	id := held.id

	ue.TransitionTo(ctx, EMMRegistered)
	ue.arrivedByHandoverFrom5GS.Store(ue.IsVisitor())

	if err := m.CommitUEIdentity(ctx, ue, MintAuthProofForInterworking()); err != nil {
		logger.From(ctx, logger.MmeLog).Error("could not index a UE that arrived from 5GS",
			logger.SUPI(supi.String()), zap.Error(err))
	}

	if err := m.RegisterUE(ctx, ue); err != nil {
		logger.From(ctx, logger.MmeLog).Warn("failed to register a UE that arrived from 5GS",
			logger.SUPI(supi.String()), zap.Error(err))
	}

	m.endRelocation(supi, ue)

	logger.From(ctx, logger.MmeLog).Info("handover from 5GS complete", logger.SUPI(supi.String()))

	if m.FiveGS == nil {
		return
	}

	if err := m.FiveGS.RelocationComplete(ctx, supi, id); err != nil {
		logger.From(ctx, logger.MmeLog).Warn("the 5GS peer refused the relocation completion notification",
			logger.SUPI(supi.String()), zap.Error(err))
	}
}

func (m *MME) RelocationCancel(ctx context.Context, supi etsi.SUPI, id interworking.RelocationID) error {
	m.mu.Lock()

	held, ok := m.relocating[supi]
	if !ok {
		m.mu.Unlock()

		return ErrNoRelocation
	}

	if held.id != id {
		m.mu.Unlock()

		return fmt.Errorf("%w: %s is on relocation %d, not %d", ErrNoRelocation, supi, held.id, id)
	}

	if !held.prepared {
		held.cancelled = true
		m.mu.Unlock()

		logger.From(ctx, logger.MmeLog).Info("Relocation Cancel", logger.SUPI(supi.String()))

		return nil
	}

	ue := held.ue
	m.mu.Unlock()

	logger.From(ctx, logger.MmeLog).Info("Relocation Cancel", logger.SUPI(supi.String()))

	if !m.abandonHandover(ctx, ue, causeHandoverCancelled) {
		return fmt.Errorf("%w: %s", ErrRelocationTooLate, supi)
	}

	return nil
}

type relocation struct {
	id interworking.RelocationID
	ue *UeContext
	// prepared and cancelled are read and written under MME.mu, which is also
	// what installs ue.handover. A cancel that lands before the handover context
	// exists is still a cancel the target must honour (TS 23.502 §4.11.1.2.3).
	prepared  bool
	cancelled bool
}

func (m *MME) beginRelocation(supi etsi.SUPI, id interworking.RelocationID, ue *UeContext) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, busy := m.relocating[supi]; busy {
		return false
	}

	m.relocating[supi] = &relocation{id: id, ue: ue}

	return true
}

func (m *MME) endRelocation(supi etsi.SUPI, ue *UeContext) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.endRelocationLocked(supi, ue)
}

func (m *MME) endRelocationLocked(supi etsi.SUPI, ue *UeContext) {
	if held, ok := m.relocating[supi]; ok && held.ue == ue {
		delete(m.relocating, supi)
	}
}

func (m *MME) handoverRestrictionList(ctx context.Context) (*s1ap.HandoverRestrictionList, error) {
	plmn, err := m.OperatorPLMN(ctx)
	if err != nil {
		return nil, fmt.Errorf("mme: resolve the serving PLMN: %w", err)
	}

	encoded, err := EncodePLMN(plmn)
	if err != nil {
		return nil, err
	}

	return &s1ap.HandoverRestrictionList{ServingPLMN: encoded}, nil
}

func targetGlobalENBID(target interworking.ENBIdentity) (s1ap.GlobalENBID, error) {
	var enbID s1ap.ENBID

	switch target.Bits {
	case 18:
		enbID.ShortMacroENBID = s1ap.Ptr(s1ap.ShortMacroENBID(target.ID))
	case 20:
		enbID.MacroENBID = s1ap.Ptr(s1ap.MacroENBID(target.ID))
	case 21:
		enbID.LongMacroENBID = s1ap.Ptr(s1ap.LongMacroENBID(target.ID))
	case 28:
		enbID.HomeENBID = s1ap.Ptr(s1ap.HomeENBID(target.ID))
	default:
		return s1ap.GlobalENBID{}, fmt.Errorf("mme: no eNB identity is %d bits wide", target.Bits)
	}

	plmn, err := EncodePLMN(target.PlmnID)
	if err != nil {
		return s1ap.GlobalENBID{}, err
	}

	return s1ap.GlobalENBID{
		PLMNIdentity: plmn,
		ENBID:        enbID,
	}, nil
}
