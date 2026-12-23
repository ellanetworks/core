// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/nasreply"
	"github.com/ellanetworks/core/internal/roaming"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/per/ap"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

// registrationAreaTAIList builds a UE's registration area as the TAI list IE for
// ATTACH/TAU ACCEPT (TS 24.301 §9.9.3.33).
func registrationAreaTAIList(area []models.Tai) (eps.TAIList, error) {
	tais := make([]eps.TAI, 0, len(area))

	for _, t := range area {
		if t.PlmnID == nil {
			return nil, fmt.Errorf("tai has no PLMN ID")
		}

		tac, err := strconv.ParseUint(t.Tac, 16, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid TAC %q: %w", t.Tac, err)
		}

		tais = append(tais, eps.TAI{PLMN: nas.PLMN{MCC: t.PlmnID.Mcc, MNC: t.PlmnID.Mnc}, TAC: uint16(tac)})
	}

	return eps.NewTAIList(tais...)
}

func activateDefaultBearer(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn) {
	if requestESMInformation(ctx, ueConn, func(ctx context.Context, pti uint8) {
		rejectAttachESM(ctx, m, ue, ueConn, pti, eps.ESMCauseESMInformationNotReceived)
	}) {
		return
	}

	if !ue.IsVisitor() {
		continueDefaultBearer(ctx, m, ue, ueConn, false)
		return
	}

	updateLocation(ctx, m, ue, ueConn, func(ctx context.Context) {
		continueDefaultBearer(ctx, m, ue, ueConn, true)
	})
}

func continueDefaultBearer(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, visitor bool) {
	access, err := mme.ResolveAccess(ctx, m, ue.IMSI())
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to resolve the subscriber's access", zap.Error(err))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), eps.ESMCauseRequestRejectedUnspecified)

		return
	}

	if !access.Allow4G {
		logger.From(ctx, logger.MmeLog).Info("attach rejected: 4G not allowed for subscriber")
		rejectAttach(ctx, m, ue, ueConn, eps.EMMCauseEPSServicesNotAllowed)

		return
	}

	ue.SetAccess(access)

	m.ActivateTrace(ctx, ue)

	if !visitor {
		if err := m.RegisterUE(ctx, ue); err != nil {
			logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to register the UE", zap.Error(err))
			rejectAttach(ctx, m, ue, ueConn, eps.EMMCauseNetworkFailure)

			return
		}
	}

	apn, err := mme.SubscribedAPN(ctx, m, ue.IMSI(), ueConn.ESMRequest.APN)
	if cause, ok := roamingAPNRejectCause(err); ok {
		logger.From(ctx, logger.MmeLog).Info("attach rejected: the APN cannot be broken out locally", zap.String("apn", ueConn.ESMRequest.APN),
			logger.ESMCause(cause.String()), zap.Error(err))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), cause)

		return
	}

	if errors.Is(err, mme.ErrUnknownAPN) {
		// The requested APN is not bound to any policy in the subscriber's profile
		// (TS 24.301 §6.5.1.4, ESM cause #27).
		logger.From(ctx, logger.MmeLog).Info("attach rejected: requested APN not in subscriber profile", zap.String("apn", ueConn.ESMRequest.APN))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), eps.ESMCauseMissingOrUnknownAPN)

		return
	}

	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to resolve the subscribed APN", zap.Error(err))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), eps.ESMCauseRequestRejectedUnspecified)

		return
	}

	ueAmbr, err := mme.SubscribedUEAMBR(ctx, m, ue.IMSI())
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to resolve the subscribed UE-AMBR", zap.Error(err))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), eps.ESMCauseRequestRejectedUnspecified)

		return
	}

	if cause, refused := requestTypeRefusal(ueConn.ESMRequest.Type); refused {
		logger.From(ctx, logger.MmeLog).Info("attach rejected: request type not served", zap.Stringer("request_type", ueConn.ESMRequest.Type))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), cause)

		return
	}

	subscription, err := m.APNSubscription(ue, apn)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to resolve the home APN subscription", zap.Error(err))
		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), eps.ESMCauseRequestRejectedUnspecified)

		return
	}

	bearer, err := m.Session.CreateEPSSession(ctx, models.EPSBearerRequest{
		IMSI:              ue.IMSI(),
		EPSBearerIdentity: mme.DefaultERABID,
		PDUSessionID:      interworkingPDUSessionID(m, ue, apn, ueConn.ESMRequest.PDUSessionID),
		APN:               apn,
		RequestedPDNType:  ueConn.ESMRequest.PDNType,
		RequestType:       ueConn.ESMRequest.Type,
		Subscription:      subscription,
		ControlPlaneOnly:  ue.CIoT().ControlPlane,
	})
	if err != nil {
		logger.From(ctx, logger.MmeLog).Info("attach rejected: default bearer setup failed", zap.Error(err))
		rejectAttachESMWithBackoff(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), attachBearerRejectCause(ueConn.ESMRequest.Type, err),
			capacityBackoff(ueConn, ueConn.ESMRequest.Type, err))

		return
	}

	pdnType, dns, esmCause := m.InstallDefaultBearer(ue, ueAmbr, apn, bearer)

	logger.From(ctx, logger.MmeLog).Info("EPS default bearer established",
		zap.Uint8("pdn_type", pdnType),
		zap.String("dns", dns),
		logger.ESMCause(esmCause.String()),
	)

	plain, err := buildAttachAccept(ctx, m, ue, ueConn, bearer)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to build Attach Accept", zap.Error(err))

		rejectAttachESM(ctx, m, ue, ueConn, uint8(ueConn.ESMRequest.PTI), eps.ESMCauseRequestRejectedUnspecified)

		if p := m.DefaultPDN(ue); p != nil {
			m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))
		}

		return
	}

	// Drop any stored UE Radio Capability and omit it from the Initial Context
	// Setup, so the eNB re-fetches it from the UE (TS 23.401).
	ue.DeleteRadioCapability()

	if p := m.DefaultPDN(ue); p != nil && p.ControlPlaneOnly {
		sendControlPlaneAttachAccept(ctx, m, ue, ueConn, p, plain)

		return
	}

	ics, carrier, ok := buildInitialContextSetup(ctx, m, ue, ueConn, ue.RANUEAMBR())
	if !ok {
		if p := m.DefaultPDN(ue); p != nil {
			m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))
		}

		return
	}

	if err := ueConn.SendProtected(plain, eps.SHTIntegrityProtectedCiphered, func(wire []byte) error {
		return sendInitialContextSetup(ctx, ueConn, ics, carrier, wire)
	}); err != nil {
		mme.ReportProtectFailure(ctx, ueConn, "Attach Accept", err)

		if p := m.DefaultPDN(ue); p != nil {
			m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))
		}

		return
	}

	ue.AdvanceRegStep(mme.RegStepContextSetup)

	// Keep the sent Attach Accept so a duplicate Attach Request with identical IEs
	// can be answered by resending it (TS 24.301 §5.5.1.2.7 case d).
	ueConn.AttachAcceptPlain = plain

	// T3450 retransmits the Attach Accept, then releases the UE, if no Attach
	// Complete arrives (TS 24.301).
	ueConn.ArmNASGuard(ctx, "Attach Accept", plain, eps.SHTIntegrityProtectedCiphered)
}

func updateLocation(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, accepted func(context.Context)) {
	plmn, err := m.OperatorPLMN(ctx)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to resolve the serving PLMN", zap.Error(err))
		rejectAttach(ctx, m, ue, ueConn, eps.EMMCauseNetworkFailure)

		return
	}

	m.RequestUpdateLocation(ctx, ue, ueConn, plmn, func(ctx context.Context, err error) {
		if err != nil {
			r := mme.HPLMNRejection(err)
			logger.From(ctx, logger.MmeLog).Info("attach rejected: update location with the home HSS failed", logger.Cause(r.Reason), zap.Error(err))
			sendAttachRejection(ctx, m, ue, ueConn, r, nil)

			return
		}

		if err := m.RegisterUE(ctx, ue); err != nil {
			var r *mme.Rejection
			if errors.As(err, &r) {
				logger.From(ctx, logger.MmeLog).Info("attach rejected: the visitor cannot be registered", logger.Cause(r.Reason))
				sendAttachRejection(ctx, m, ue, ueConn, r, nil)

				return
			}

			logger.From(ctx, logger.MmeLog).Error("attach rejected: failed to register the visitor", zap.Error(err))
			rejectAttach(ctx, m, ue, ueConn, eps.EMMCauseNetworkFailure)

			return
		}

		accepted(ctx)
	})
}

func roamingAPNRejectCause(err error) (eps.ESMCause, bool) {
	switch {
	case err == nil:
		return 0, false
	case errors.Is(err, roaming.ErrBarred):
		return eps.ESMCauseOperatorDeterminedBarring, true
	case errors.Is(err, roaming.ErrAPNNotSubscribed), errors.Is(err, roaming.ErrHomeRouted), errors.Is(err, roaming.ErrIMSAPN):
		return eps.ESMCauseServiceOptionNotSubscribed, true
	default:
		return 0, false
	}
}

func buildInitialContextSetup(ctx context.Context, m *mme.MME, ue *mme.UeContext, _ *mme.UeConn, ueAmbr models.Ambr) (*s1ap.InitialContextSetupRequest, uint8, bool) {
	kenb, kenbCount, err := ue.DeriveInitialKeNB()
	if err != nil {
		logger.From(ctx, logger.MmeLog).Error("failed to derive AS keys", zap.Error(err))
		return nil, 0, false
	}

	uecap := ue.UeNetCap()
	pdns := m.SnapshotPDNs(ue)
	erabs := make([]s1ap.ERABToBeSetupItemCtxtSUReq, 0, len(pdns))

	carrier := uint8(0)

	pdns = slices.DeleteFunc(pdns, func(p *mme.PdnConnection) bool { return p.ControlPlaneOnly })

	for _, p := range pdns {
		if carrier == 0 || p.Ebi < carrier {
			carrier = p.Ebi
		}
	}

	for _, p := range pdns {
		// The S1-U endpoint advertises whichever transport address family the N3 has
		// (TS 36.413).
		sgwTLA, err := ap.TransportLayerAddressFromAddrs(p.SgwFTEID.Addr, p.SgwN3IPv6)
		if err != nil {
			logger.From(ctx, logger.MmeLog).Error("failed to encode S-GW transport layer address", logger.ERABID(p.Ebi), zap.Error(err))

			continue
		}

		erabs = append(erabs, s1ap.ERABToBeSetupItemCtxtSUReq{
			ERABID: s1ap.ERABID(p.Ebi),
			QoS: s1ap.ERABLevelQoSParameters{
				QCI: s1ap.QCI(p.Qci),
				ARP: mme.BearerARP(p.Arp),
			},
			TransportLayerAddress: sgwTLA,
			GTPTEID:               s1ap.GTPTEID(p.SgwFTEID.TEID),
		})
	}

	for _, d := range m.SnapshotDedicated(ue) {
		if d.ESM != mme.ESMActive {
			continue
		}

		sgwTLA, err := ap.TransportLayerAddressFromAddrs(d.SGW.Addr, d.SGWN3IPv6)
		if err != nil {
			logger.From(ctx, logger.MmeLog).Error("failed to encode S-GW transport layer address", logger.ERABID(d.EBI), zap.Error(err))

			continue
		}

		erabs = append(erabs, s1ap.ERABToBeSetupItemCtxtSUReq{
			ERABID:                s1ap.ERABID(d.EBI),
			QoS:                   mme.DedicatedERABQoS(&d),
			TransportLayerAddress: sgwTLA,
			GTPTEID:               s1ap.GTPTEID(d.SGW.TEID),
		})
	}

	if len(erabs) == 0 {
		logger.From(ctx, logger.MmeLog).Error("Initial Context Setup with no encodable E-RAB")
		return nil, 0, false
	}

	ics := &s1ap.InitialContextSetupRequest{
		UEAggregateMaximumBitRate: s1ap.UEAggregateMaximumBitRate{DL: s1ap.BitRate(ueAmbr.Downlink.Bps()), UL: s1ap.BitRate(ueAmbr.Uplink.Bps())},
		ERABToBeSetup:             erabs,
		UESecurityCapabilities:    mme.S1apSecurityCapabilities(uecap),
		SecurityKey:               kenb,
		UERadioCapability:         ue.CurrentRadioCapability(),
		CEModeBRestricted:         ue.CEModeBRestricted(),
	}

	// Log the AS-key inputs so an eNB RRC-reconfiguration failure from a key or
	// algorithm mismatch can be told apart from a radio-side release (TS 33.401).
	logger.From(ctx, logger.MmeLog).Debug("Initial Context Setup Request",
		zap.Uint8("nas_pdu_bearer", carrier),
		zap.Int("bearers", len(erabs)),
		zap.Uint32("kenb_ul_count", kenbCount),
		zap.Stringer("eea", ue.EEA()),
		zap.Stringer("eia", ue.EIA()),
	)

	return ics, carrier, true
}

func sendInitialContextSetup(ctx context.Context, ueConn *mme.UeConn, ics *s1ap.InitialContextSetupRequest, carrier uint8, wire []byte) error {
	if len(wire) > 0 {
		for i := range ics.ERABToBeSetup {
			if uint8(ics.ERABToBeSetup[i].ERABID) == carrier {
				ics.ERABToBeSetup[i].NASPDU = s1ap.NASPDU(wire)
			}
		}
	}

	ueConn.SetICS(mme.ICSPending)
	ueConn.SuperviseICS(ctx)

	if err := ueConn.SendInitialContextSetup(ctx, ics); err != nil {
		ueConn.SetICS(mme.ICSNotStarted)
		logger.From(ctx, logger.MmeLog).Error("failed to send Initial Context Setup Request", zap.Error(err))

		return err
	}

	return nil
}

func buildAttachAccept(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, bearer models.EPSBearer) ([]byte, error) {
	if !m.ServesUeContext(ue) {
		return nil, fmt.Errorf("refusing to build attach accept: UE context is not indexed by IMSI")
	}

	p := m.DefaultPDN(ue)
	if p == nil {
		return nil, fmt.Errorf("attach accept with no active PDN")
	}

	operator, err := m.Operator(ctx)
	if err != nil {
		return nil, err
	}

	plmn := operator.PLMN()

	esm, err := buildActivateDefaultESM(ctx, p, bearer, uint8(ueConn.ESMRequest.PTI), plmn, ue.UsesEPCO(p), ueConn.ESMRequest.ProtocolOpts, ueConn.ESMRequest.PCSCF)
	if err != nil {
		return nil, err
	}

	served, err := operator.ServedTAIs()
	if err != nil {
		return nil, err
	}

	ue.AllocateRegistrationArea(m.RegistrationAreaFor(ue, served))

	taiList, err := registrationAreaTAIList(ue.RegistrationArea())
	if err != nil {
		return nil, err
	}

	mmeGroupID, mmeCode := operator.GUMMEI()

	guti, err := m.ReallocateGUTI(ctx, ue, plmn, mmeGroupID, mmeCode)
	if err != nil {
		return nil, err
	}

	t3412, err := nas.GPRSTimer2FromDuration(mme.T3412PeriodicTAU)
	if err != nil {
		return nil, fmt.Errorf("encode T3412: %w", err)
	}

	nfs := m.NetworkFeatureSupport(ue.UeNetCap(), ue.CIoT(), m.DecideIMSVoPS(ctx, ue), m.DecideEmergencySupport(ctx, ue))

	powerSaving, grant := mme.DecidePowerSaving(ueConn.PowerSavingRequest, ue.PowerSaving().NBS1DRX, p.Emergency, ue.NBIoT())
	ue.SetPowerSaving(powerSaving)

	accept := &eps.AttachAccept{
		EPSAttachResult:       eps.AttachResultEPS,
		T3412:                 t3412,
		TAIList:               taiList,
		ESMMessageContainer:   esm,
		GUTI:                  &guti,
		NetworkFeatureSupport: nfs,
		PowerSavingGrant:      grant,
	}

	switch {
	case ue.CombinedAttach:
		accept.EPSAttachResult, accept.NonEPSServices, accept.Cause = combinedResult(ctx, m, ue, plmn, eps.AttachResultCombined, eps.AttachResultEPS)
	case ue.NBIoT() && ueConn.SMSOnlyRequested:
		accept.NonEPSServices = nbIoTSMSOnlyResult(ctx, m, ue)
	default:
		m.DecideSMS(ctx, ue, false)
	}

	return accept.MarshalBinary()
}

func handleAttachComplete(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, msg *eps.AttachComplete) nasreply.Disposition {
	if ue.RegStep() != mme.RegStepContextSetup {
		logger.From(ctx, logger.MmeLog).Warn("ignoring Attach Complete outside the context-setup sub-phase")

		return nasreply.Silent(nasreply.ReasonOutOfState)
	}

	ueConn.StopNASGuard(ctx)

	m.CommitGUTIRealloc(ue)

	ue.TransitionTo(ctx, mme.EMMRegistered)

	m.SupersedeFiveGSRegistration(ctx, ue)

	logger.LogRegistrationAttempt(ctx, logger.MmeLog, metrics.RAT4G, ueConn.RadioID(), attachTypeName(ue), ue.IsVisitor(), logger.RegistrationAccepted)

	acceptDefaultBearerFromAttach(ctx, m, ue, msg.ESMMessageContainer)

	sendNITZ(ctx, m, ue, ueConn)

	m.SMSReachable(ctx, ue)

	return nasreply.Handled()
}

func acceptDefaultBearerFromAttach(ctx context.Context, m *mme.MME, ue *mme.UeContext, container []byte) {
	accept, err := eps.ParseActivateDefaultEPSBearerContextAccept(container)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("ignoring the ESM message container of the Attach Complete", zap.Error(err))

		return
	}

	handleActivateDefaultBearerAccept(ctx, m, ue, accept)
}

func sendNITZ(ctx context.Context, m *mme.MME, _ *mme.UeContext, ueConn *mme.UeConn) {
	info := &eps.EMMInformation{}

	op, err := m.Bearer.GetOperator(ctx)
	if err != nil {
		logger.From(ctx, logger.MmeLog).Warn("failed to get operator for network name", zap.Error(err))
	}

	if op != nil {
		if op.SpnFullName != "" {
			info.FullNameForNetwork = new(nas.NewNetworkName(op.SpnFullName))
		}

		if op.SpnShortName != "" {
			info.ShortNameForNetwork = new(nas.NewNetworkName(op.SpnShortName))
		}
	}

	if networkTime, err := nas.NewNetworkTime(time.Now()); err != nil {
		logger.From(ctx, logger.MmeLog).Warn("omitting the time from EMM INFORMATION", zap.Error(err))
	} else {
		info.LocalTimeZone = &networkTime.LocalTimeZone
		info.UniversalTime = &networkTime.UniversalTime
		info.DaylightSavingTime = &networkTime.DaylightSavingTime
	}

	if info.FullNameForNetwork == nil && info.ShortNameForNetwork == nil && info.UniversalTime == nil {
		return
	}

	ueConn.SendDownlinkProtected(ctx, info)
}

func buildActivateDefaultESM(ctx context.Context, p *mme.PdnConnection, bearer models.EPSBearer, pti uint8, plmn models.PlmnID, useEPCO bool, protocolRequests []nas.PCOContainer, pcscf nas.PCSCFRequest) ([]byte, error) {
	apn := eps.APN(p.Apn)

	// PDN Address per the negotiated type (TS 24.301): IPv4 carries the
	// address; IPv6 carries the SLAAC interface identifier (the prefix reaches the
	// UE via Router Advertisement); IPv4v6 carries both.
	var pdnAddr eps.PDNAddress

	switch p.PdnType {
	case eps.PDNTypeIPv6:
		pdnAddr = eps.PDNAddress{PDNType: eps.PDNTypeIPv6, IPv6IID: p.UeIPv6IID}
	case eps.PDNTypeIPv4v6:
		pdnAddr = eps.PDNAddress{PDNType: eps.PDNTypeIPv4v6, IPv4: p.UeIP.As4(), IPv6IID: p.UeIPv6IID}
	default:
		pdnAddr = eps.PDNAddress{PDNType: eps.PDNTypeIPv4, IPv4: p.UeIP.As4()}
	}

	apnAMBR, err := eps.APNAMBRFromKbps(bearer.QoS.APNAMBR.Downlink.Bps()/1000, bearer.QoS.APNAMBR.Uplink.Bps()/1000)
	if err != nil {
		return nil, fmt.Errorf("failed to encode APN-AMBR: %w", err)
	}

	activate := &eps.ActivateDefaultEPSBearerContextRequest{
		EPSBearerIdentity: eps.EPSBearerIdentity(p.Ebi),
		PTI:               nas.ProcedureTransactionIdentity(pti),
		EPSQoS:            eps.EPSQoS{QCI: bearer.QoS.QCI},
		AccessPointName:   apn,
		PDNAddress:        pdnAddr,
		// Signal the per-APN Session-AMBR so the UE can enforce its uplink share
		// (TS 24.301 §8.3.6.7; the P-GW/UPF also enforces both directions).
		APNAMBR:          &apnAMBR,
		ControlPlaneOnly: p.ControlPlaneOnly,
	}

	// Advertise DNS and, for IPv4-capable bearers, the IPv4 Link MTU in the PCO
	// (TS 24.008): SLAAC carries no DNS, so the PCO is the only way an IPv6 UE learns
	// its resolver; the IPv6 link MTU rides the Router Advertisement.
	dnsServers := nas.DNSServers(p.Dns)

	var ipv4LinkMTU uint16
	if p.PdnType == eps.PDNTypeIPv4 || p.PdnType == eps.PDNTypeIPv4v6 {
		ipv4LinkMTU = bearer.MTU
	}

	pco := nas.NewProtocolConfigurationOptions(dnsServers, ipv4LinkMTU)

	if snssai := p.Snssai; snssai != nil && p.PDUSessionID != 0 {
		container, err := snssaiPCOContainer(*snssai, p.HPLMNSnssai, plmn)
		if err != nil {
			return nil, err
		}

		pco.Containers = append(pco.Containers, container)
		pco.Containers = append(pco.Containers, bearer.MappedFiveGSQoS...)
	}

	pco = mme.WithPCSCF(ctx, pco, bearer.PCSCF, pcscf, p.PdnType, useEPCO)

	if answers := nas.AnswerProtocolOptions(protocolRequests, p.Dns, p.UeIP); len(answers) > 0 {
		with := pco
		with.PrependProtocolOptions(answers)

		if useEPCO || with.FitsUnextended() {
			pco = with
		}
	}

	if useEPCO {
		activate.ExtendedProtocolConfigurationOptions = &pco
	} else {
		activate.ProtocolConfigurationOptions = &pco
	}

	// On an IPv4v6→single-stack downgrade, tell the UE which family was allowed
	// (#50/#51) so it does not retry the other on this APN (TS 24.301).
	if p.EsmCause != 0 {
		cause := p.EsmCause
		activate.Cause = &cause
	}

	return activate.MarshalBinary()
}

func sendControlPlaneAttachAccept(ctx context.Context, m *mme.MME, ue *mme.UeContext, ueConn *mme.UeConn, p *mme.PdnConnection, plain []byte) {
	if err := ueConn.SendProtectedNASTransport(ctx, plain, eps.SHTIntegrityProtectedCiphered); err != nil {
		mme.ReportProtectFailure(ctx, ueConn, "Attach Accept", err)
		m.ReleasePDN(ctx, ue, p, models.ReleaseFor(models.ReleaseEstablishmentFailure))

		return
	}

	ue.AdvanceRegStep(mme.RegStepContextSetup)

	ueConn.AttachAcceptPlain = plain

	ueConn.ArmNASGuard(ctx, "Attach Accept", plain, eps.SHTIntegrityProtectedCiphered)
}
