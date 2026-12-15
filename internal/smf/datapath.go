// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/radioctx"
)

type DownlinkState uint8

const (
	DownlinkDropping DownlinkState = iota
	DownlinkForwarding
	DownlinkBuffering
)

type dataPlane struct {
	UEIPv4   netip.Addr
	UEIPv6   netip.Addr
	AN       AnchorBinding
	Access   AccessType
	Downlink DownlinkState
	QFI      uint8
	FiveQI   uint8
	Arp      models.Arp
	AMBR     models.Ambr

	RatingGroup uint32
	DefaultURR  uint32
	LastURRID   uint32

	TargetUplink bool
	Forwarding   *AnchorBinding
	Bearers      []bearerLeg
	DefaultRules []ruleLeg
}

type bearerLeg struct {
	Slot         uint8
	QFI          uint8
	FiveQI       uint8
	Arp          models.Arp
	Admitted     bool
	TargetUplink bool
	Rules        []ruleLeg
	AN           AnchorBinding
	Forwarding   *AnchorBinding
}

type ruleLeg struct {
	Index       uint8
	Filters     []models.SDFFilter
	MBR         models.Ambr
	Gate        models.GateStatus
	RatingGroup uint32
	URRID       uint32
}

type chargingKey struct {
	Dedicated   bool
	Slot        uint8
	RatingGroup uint32
}

type urrUsage struct {
	Charging chargingKey
	models.UsageReport
}

const (
	pdrIDUplink     uint16 = 1
	pdrIDDownlink   uint16 = 2
	pdrIDSecond     uint16 = 3
	pdrIDForwarding uint16 = 4

	farIDUplink     uint32 = 1
	farIDDownlink   uint32 = 2
	farIDForwarding uint32 = 3

	qerIDDefault uint32 = 1

	pdrIDBearerForwardingBase uint16 = 64
	pdrIDRuleBase             uint16 = 256
	farIDBearerBase           uint32 = 16
	farIDBearerForwardingBase uint32 = 32
	farIDBearerDownlinkBase   uint32 = 48
	qerIDRuleBase             uint32 = 256

	chooseIDSession              uint8  = 1
	chooseIDForwarding           uint8  = 4
	chooseIDBearerBase           uint8  = 16
	chooseIDBearerForwardingBase uint8  = 32
	rulePDRsPerRule              uint16 = 4
	rulePDRTargetUplink          uint16 = 3
	rulePDRsPerBearer                   = rulePDRsPerRule * maxDedicatedFilters
	defaultRuleSlot              uint8  = maxDedicatedBearers
	pdrPrecedenceDefault         uint32 = 256

	averagingWindow = 2000 * time.Millisecond
)

func pdrIDRule(slot, index uint8, leg uint16) uint16 {
	return pdrIDRuleBase + uint16(slot)*rulePDRsPerBearer + uint16(index)*rulePDRsPerRule + leg
}

func ruleOfPDR(id uint16) (slot, index uint8, leg uint16, ok bool) {
	if id < pdrIDRuleBase || id >= pdrIDRuleBase+(uint16(defaultRuleSlot)+1)*rulePDRsPerBearer {
		return 0, 0, 0, false
	}

	off := id - pdrIDRuleBase

	return uint8(off / rulePDRsPerBearer), uint8(off % rulePDRsPerBearer / rulePDRsPerRule), off % rulePDRsPerRule, true
}

func qerIDRule(slot, index uint8) uint32 {
	return qerIDRuleBase + uint32(slot)*maxDedicatedFilters + uint32(index)
}

func farIDBearer(slot uint8) uint32 { return farIDBearerBase + uint32(slot) }

func farIDBearerDownlink(slot uint8) uint32 { return farIDBearerDownlinkBase + uint32(slot) }

func bearerDownlinkPDROfFAR(id uint32) uint16 {
	if id < farIDBearerBase || id >= farIDBearerBase+maxDedicatedBearers {
		return 0
	}

	return pdrIDRule(uint8(id-farIDBearerBase), 0, 1)
}

func pdrIDBearerForwarding(slot uint8) uint16 { return pdrIDBearerForwardingBase + uint16(slot) }

func farIDBearerForwarding(slot uint8) uint32 { return farIDBearerForwardingBase + uint32(slot) }

func chooseIDBearer(slot uint8) uint8 { return chooseIDBearerBase + slot }

func chooseIDBearerForwarding(slot uint8) uint8 { return chooseIDBearerForwardingBase + slot }

func directionFilters(filters []models.SDFFilter, dir models.FilterDirection) []models.SDFFilter {
	var out []models.SDFFilter

	for _, f := range filters {
		if f.Direction == dir || f.Direction == models.FilterBidirectional {
			out = append(out, f)
		}
	}

	return out
}

func filtersPrecedence(filters []models.SDFFilter) uint32 {
	if len(filters) == 0 {
		return pdrPrecedenceDefault
	}

	return uint32(slices.MinFunc(filters, func(a, b models.SDFFilter) int { return cmp.Compare(a.Precedence, b.Precedence) }).Precedence)
}

func (d dataPlane) ueAddresses() []netip.Addr {
	var out []netip.Addr

	for _, a := range []netip.Addr{d.UEIPv4, d.UEIPv6} {
		if a.IsValid() {
			out = append(out, a)
		}
	}

	return out
}

func (d dataPlane) checkSDFCapacity() error {
	ues := d.ueAddresses()

	var rules, pdrs int

	qers := 1

	for _, b := range append(slices.Clone(d.Bearers), bearerLeg{Slot: defaultRuleSlot, Rules: d.DefaultRules}) {
		qers += len(b.Rules)
		for _, r := range b.Rules {
			uplink := directionFilters(r.Filters, models.FilterUplink)
			rules += len(uplink)

			if len(uplink) > 0 {
				pdrs++
			}

			if b.TargetUplink && len(uplink) > 0 {
				rules += len(uplink)
				pdrs++
			}

			downlink := directionFilters(r.Filters, models.FilterDownlink)

			for _, ue := range ues {
				matching := slices.DeleteFunc(slices.Clone(downlink), func(f models.SDFFilter) bool { return !sameFamily(f, ue) })
				if len(matching) > 0 {
					rules += len(matching)
					pdrs++
				}
			}
		}
	}

	if rules > models.MaxSessionSDFRules || pdrs > models.MaxSessionSDFPDRs {
		return fmt.Errorf("the session's bearers need %d SDF filters in %d PDRs, the user plane holds %d in %d", rules, pdrs, models.MaxSessionSDFRules, models.MaxSessionSDFPDRs)
	}

	if qers > models.MaxSessionQERs {
		return fmt.Errorf("the session's bearers need %d QERs, the user plane holds %d", qers, models.MaxSessionQERs)
	}

	return nil
}

func (d dataPlane) accessSwitchedFrom(prev dataPlane) bool {
	if d.AN.switchedFrom(prev.AN) {
		return true
	}

	return slices.ContainsFunc(d.Bearers, func(l bearerLeg) bool {
		i := slices.IndexFunc(prev.Bearers, func(p bearerLeg) bool { return p.Slot == l.Slot })
		return i >= 0 && l.AN.switchedFrom(prev.Bearers[i].AN)
	})
}

func (r ruleLeg) policedGate() models.GateStatus {
	g := r.Gate

	if r.MBR.Uplink.IsZero() {
		g.ULGate = models.GateClose
	}

	if r.MBR.Downlink.IsZero() {
		g.DLGate = models.GateClose
	}

	return g
}

func sameFamily(f models.SDFFilter, ue netip.Addr) bool {
	return !f.Remote.IsValid() || f.Remote.Addr().Is4() == ue.Is4()
}

func (d dataPlane) uplinkQFI() uint8 {
	if d.Access == Access5G && !d.TargetUplink {
		return d.QFI
	}

	return 0
}

func (d dataPlane) bearerRules(b bearerLeg) (pdrs []models.PDR, fars []models.FAR, qers []models.QER) {
	ohr := models.OuterHeaderRemovalGtpUUdpIP
	downlinkProgrammed := d.Downlink != DownlinkDropping && (d.Downlink != DownlinkForwarding || b.AN.bound())
	chooseID, downlinkFAR, qfi := chooseIDBearer(b.Slot), farIDBearer(b.Slot), uint8(0)
	marking := transportLevelMarking(b.FiveQI, b.Arp)

	if d.Access == Access5G {
		downlinkProgrammed = d.Downlink != DownlinkDropping && b.Admitted
		chooseID, downlinkFAR, qfi = chooseIDSession, farIDBearerDownlink(b.Slot), b.QFI
	}

	for _, r := range b.Rules {
		qerID := qerIDRule(b.Slot, r.Index)

		qers = append(qers, models.QER{
			QERID:           qerID,
			QFI:             qfi,
			FiveQI:          b.FiveQI,
			GateStatus:      new(r.policedGate()),
			MBR:             &models.MBR{ULMBR: r.MBR.Uplink.Kbps(), DLMBR: r.MBR.Downlink.Kbps()},
			AveragingWindow: new(averagingWindow),
		})

		if uplink := directionFilters(r.Filters, models.FilterUplink); len(uplink) > 0 {
			pdrs = append(pdrs, models.PDR{
				PDRID:              pdrIDRule(b.Slot, r.Index, 0),
				Precedence:         filtersPrecedence(uplink),
				OuterHeaderRemoval: &ohr,
				FARID:              farIDUplink,
				QERID:              qerID,
				URRID:              r.URRID,
				PDI: models.PDI{
					SourceInterface: models.InterfaceAccess,
					LocalFTEID:      &models.FTEID{ChooseID: chooseID},
					QFI:             qfi,
					SDFFilters:      uplink,
				},
			})

			if b.TargetUplink {
				pdrs = append(pdrs, models.PDR{
					PDRID:              pdrIDRule(b.Slot, r.Index, rulePDRTargetUplink),
					Precedence:         filtersPrecedence(uplink),
					OuterHeaderRemoval: &ohr,
					FARID:              farIDUplink,
					QERID:              qerID,
					URRID:              r.URRID,
					PDI:                d.targetUplinkPDI(b, uplink),
				})
			}
		}

		if !downlinkProgrammed {
			continue
		}

		downlink := directionFilters(r.Filters, models.FilterDownlink)

		for i, ue := range d.ueAddresses() {
			matching := slices.DeleteFunc(slices.Clone(downlink), func(f models.SDFFilter) bool { return !sameFamily(f, ue) })
			if len(matching) == 0 {
				continue
			}

			pdrs = append(pdrs, models.PDR{
				PDRID:      pdrIDRule(b.Slot, r.Index, uint16(i)+1),
				Precedence: filtersPrecedence(matching),
				FARID:      downlinkFAR,
				QERID:      qerID,
				URRID:      r.URRID,
				PDI: models.PDI{
					SourceInterface: models.InterfaceCore,
					UEIPAddress:     ue,
					SDFFilters:      matching,
				},
			})
		}
	}

	if b.Forwarding != nil && d.Access != Access5G {
		pdrs = append(pdrs, models.PDR{
			PDRID:              pdrIDBearerForwarding(b.Slot),
			Precedence:         pdrPrecedenceDefault,
			OuterHeaderRemoval: &ohr,
			FARID:              farIDBearerForwarding(b.Slot),
			PDI: models.PDI{
				SourceInterface: models.InterfaceAccess,
				LocalFTEID:      &models.FTEID{ChooseID: chooseIDBearerForwarding(b.Slot)},
			},
		})

		fars = append(fars, models.FAR{
			FARID:                farIDBearerForwarding(b.Slot),
			ApplyAction:          models.ApplyAction{Forw: true},
			ForwardingParameters: forwardingTunnelParameters(*b.Forwarding, d.Access, marking),
		})
	}

	if downlinkProgrammed && slices.ContainsFunc(pdrs, func(p models.PDR) bool { return p.FARID == downlinkFAR }) {
		anchor := b.AN

		if d.Access == Access5G {
			anchor = d.AN
		}

		fars = append(fars, models.FAR{
			FARID:                downlinkFAR,
			ApplyAction:          d.bearerDownlinkAction(),
			ForwardingParameters: accessForwardingParameters(anchor, d.Access, marking),
		})
	}

	return pdrs, fars, qers
}

func (d dataPlane) defaultBearerRules() (pdrs []models.PDR, qers []models.QER) {
	ohr := models.OuterHeaderRemovalGtpUUdpIP

	for _, r := range d.DefaultRules {
		qerID := qerIDRule(defaultRuleSlot, r.Index)

		qers = append(qers, models.QER{
			QERID:           qerID,
			QFI:             d.QFI,
			FiveQI:          d.FiveQI,
			GateStatus:      new(r.policedGate()),
			MBR:             &models.MBR{ULMBR: r.MBR.Uplink.Kbps(), DLMBR: r.MBR.Downlink.Kbps()},
			AveragingWindow: new(averagingWindow),
		})

		if uplink := directionFilters(r.Filters, models.FilterUplink); len(uplink) > 0 {
			pdrs = append(pdrs, models.PDR{
				PDRID:              pdrIDRule(defaultRuleSlot, r.Index, 0),
				Precedence:         filtersPrecedence(uplink),
				OuterHeaderRemoval: &ohr,
				FARID:              farIDUplink,
				QERID:              qerID,
				URRID:              r.URRID,
				PDI: models.PDI{
					SourceInterface: models.InterfaceAccess,
					LocalFTEID:      &models.FTEID{ChooseID: chooseIDSession},
					QFI:             d.uplinkQFI(),
					SDFFilters:      uplink,
				},
			})
		}

		downlink := directionFilters(r.Filters, models.FilterDownlink)

		for i, ue := range d.ueAddresses() {
			matching := slices.DeleteFunc(slices.Clone(downlink), func(f models.SDFFilter) bool { return !sameFamily(f, ue) })
			if len(matching) == 0 {
				continue
			}

			pdrs = append(pdrs, models.PDR{
				PDRID:      pdrIDRule(defaultRuleSlot, r.Index, uint16(i)+1),
				Precedence: filtersPrecedence(matching),
				FARID:      farIDDownlink,
				QERID:      qerID,
				URRID:      r.URRID,
				PDI: models.PDI{
					SourceInterface: models.InterfaceCore,
					UEIPAddress:     ue,
					SDFFilters:      matching,
				},
			})
		}
	}

	return pdrs, qers
}

func (d dataPlane) targetUplinkPDI(b bearerLeg, uplink []models.SDFFilter) models.PDI {
	if d.Access == Access5G {
		return models.PDI{
			SourceInterface: models.InterfaceAccess,
			LocalFTEID:      &models.FTEID{ChooseID: chooseIDBearer(b.Slot)},
			SDFFilters:      uplink,
		}
	}

	return models.PDI{
		SourceInterface: models.InterfaceAccess,
		LocalFTEID:      &models.FTEID{ChooseID: chooseIDSession},
		QFI:             b.QFI,
		SDFFilters:      uplink,
	}
}

func (d dataPlane) bearerDownlinkAction() models.ApplyAction {
	if d.Downlink == DownlinkBuffering {
		return models.ApplyAction{Buff: true, Nocp: true}
	}

	return models.ApplyAction{Forw: true}
}

func (d dataPlane) bearerOfDownlinkPDR(id uint16) (uint8, bool) {
	slot, _, leg, ok := ruleOfPDR(id)
	if !ok || leg == 0 || leg == rulePDRTargetUplink {
		return 0, false
	}

	return slot, slices.ContainsFunc(d.Bearers, func(b bearerLeg) bool { return b.Slot == slot })
}

func (d dataPlane) valid() error {
	if d.Downlink == DownlinkForwarding && !d.AN.bound() {
		return fmt.Errorf("the downlink cannot forward with no access-network endpoint")
	}

	return nil
}

func (d dataPlane) rules() (pdrs []models.PDR, fars []models.FAR, qers []models.QER, urrs []models.URR) {
	ohr := models.OuterHeaderRemovalGtpUUdpIP

	pdrs = []models.PDR{{
		PDRID:              pdrIDUplink,
		Precedence:         pdrPrecedenceDefault,
		OuterHeaderRemoval: &ohr,
		FARID:              farIDUplink,
		QERID:              qerIDDefault,
		URRID:              d.DefaultURR,
		PDI: models.PDI{
			SourceInterface: models.InterfaceAccess,
			LocalFTEID:      &models.FTEID{ChooseID: chooseIDSession},
			QFI:             d.uplinkQFI(),
		},
	}}

	if d.UEIPv4.IsValid() {
		pdrs = append(pdrs, downlinkPDR(pdrIDDownlink, d.UEIPv4, d.DefaultURR))
	}

	if d.UEIPv6.IsValid() {
		id := pdrIDDownlink
		if d.UEIPv4.IsValid() {
			id = pdrIDSecond
		}

		pdrs = append(pdrs, downlinkPDR(id, d.UEIPv6, d.DefaultURR))
	}

	fars = []models.FAR{
		{
			FARID:       farIDUplink,
			ApplyAction: models.ApplyAction{Forw: true},
			ForwardingParameters: &models.ForwardingParameters{
				DestinationInterface: models.InterfaceCore,
			},
		},
		{
			FARID:                farIDDownlink,
			ApplyAction:          d.Downlink.applyAction(),
			ForwardingParameters: d.forwardingParameters(),
		},
	}

	qers = []models.QER{{
		QERID:  qerIDDefault,
		QFI:    d.QFI,
		FiveQI: d.FiveQI,
		GateStatus: &models.GateStatus{
			ULGate: models.GateOpen,
			DLGate: models.GateOpen,
		},
		MBR: &models.MBR{
			ULMBR: d.AMBR.Uplink.Kbps(),
			DLMBR: d.AMBR.Downlink.Kbps(),
		},
		AveragingWindow: new(averagingWindow),
	}}

	for _, id := range slices.Sorted(maps.Keys(d.urrKeys())) {
		urrs = append(urrs, models.URR{URRID: id})
	}

	for _, b := range d.Bearers {
		bp, bf, bq := d.bearerRules(b)
		pdrs = append(pdrs, bp...)
		fars = append(fars, bf...)
		qers = append(qers, bq...)
	}

	dp, dq := d.defaultBearerRules()
	pdrs = append(pdrs, dp...)
	qers = append(qers, dq...)

	if d.Forwarding != nil {
		forwardingMarking := transportLevelMarking(d.FiveQI, d.Arp)
		if d.Access == Access5G {
			forwardingMarking = 0
		}

		pdrs = append(pdrs, models.PDR{
			PDRID:              pdrIDForwarding,
			Precedence:         pdrPrecedenceDefault,
			OuterHeaderRemoval: &ohr,
			FARID:              farIDForwarding,
			PDI: models.PDI{
				SourceInterface: models.InterfaceAccess,
				LocalFTEID:      &models.FTEID{ChooseID: chooseIDForwarding},
			},
		})

		fars = append(fars, models.FAR{
			FARID:                farIDForwarding,
			ApplyAction:          models.ApplyAction{Forw: true},
			ForwardingParameters: forwardingTunnelParameters(*d.Forwarding, d.Access, forwardingMarking),
		})
	}

	return pdrs, fars, qers, urrs
}

func forwardingTunnelParameters(an AnchorBinding, access AccessType, marking uint16) *models.ForwardingParameters {
	s1u := access == Access4G

	switch {
	case an.IPv6 != nil:
		return &models.ForwardingParameters{
			DestinationInterface:  models.InterfaceAccess,
			TransportLevelMarking: marking,
			OuterHeaderCreation: &models.OuterHeaderCreation{
				Description: models.OuterHeaderCreationGtpUUdpIpv6,
				TEID:        an.TEID,
				IPv6Address: an.IPv6,
				S1U:         s1u,
			},
		}
	case an.IPv4 != nil:
		return &models.ForwardingParameters{
			OuterHeaderCreation: &models.OuterHeaderCreation{
				Description: models.OuterHeaderCreationGtpUUdpIpv4,
				TEID:        an.TEID,
				IPv4Address: an.IPv4.To4(),
				S1U:         s1u,
			},
			TransportLevelMarking: marking,
		}
	default:
		return &models.ForwardingParameters{}
	}
}

func downlinkPDR(pdrID uint16, ueIP netip.Addr, urrID uint32) models.PDR {
	return models.PDR{
		PDRID:      pdrID,
		Precedence: pdrPrecedenceDefault,
		FARID:      farIDDownlink,
		QERID:      qerIDDefault,
		URRID:      urrID,
		PDI: models.PDI{
			SourceInterface: models.InterfaceCore,
			UEIPAddress:     ueIP,
		},
	}
}

func (s DownlinkState) applyAction() models.ApplyAction {
	switch s {
	case DownlinkForwarding:
		return models.ApplyAction{Forw: true}
	case DownlinkBuffering:
		return models.ApplyAction{Buff: true, Nocp: true}
	default:
		return models.ApplyAction{Drop: true}
	}
}

func (an AnchorBinding) withServingRadio(ctx context.Context, prev AnchorBinding) AnchorBinding {
	switch {
	case !an.bound():
		an.RadioID = ""
	case an.equal(prev):
		if an.RadioID == "" {
			an.RadioID = prev.RadioID
		}
	default:
		an.RadioID, _ = radioctx.From(ctx)
	}

	return an
}

func (d dataPlane) withServingRadios(ctx context.Context, prev dataPlane) dataPlane {
	d.AN = d.AN.withServingRadio(ctx, prev.AN)
	d.Bearers = slices.Clone(d.Bearers)

	for i, b := range d.Bearers {
		var before AnchorBinding

		if j := slices.IndexFunc(prev.Bearers, func(p bearerLeg) bool { return p.Slot == b.Slot }); j >= 0 {
			before = prev.Bearers[j].AN
		}

		d.Bearers[i].AN = b.AN.withServingRadio(ctx, before)
	}

	return d
}

func (d dataPlane) forwardingParameters() *models.ForwardingParameters {
	return accessForwardingParameters(d.AN, d.Access, transportLevelMarking(d.FiveQI, d.Arp))
}

func accessForwardingParameters(an AnchorBinding, access AccessType, marking uint16) *models.ForwardingParameters {
	if an.ControlPlane {
		return &models.ForwardingParameters{DestinationInterface: models.InterfaceCPFunction}
	}

	params := &models.ForwardingParameters{DestinationInterface: models.InterfaceAccess}

	params.TransportLevelMarking = marking

	s1u := access == Access4G

	switch {
	case an.IPv6 != nil:
		params.OuterHeaderCreation = &models.OuterHeaderCreation{
			Description: models.OuterHeaderCreationGtpUUdpIpv6,
			TEID:        an.TEID,
			IPv6Address: an.IPv6,
			S1U:         s1u,
			RadioID:     an.RadioID,
		}
	case an.IPv4 != nil:
		params.OuterHeaderCreation = &models.OuterHeaderCreation{
			Description: models.OuterHeaderCreationGtpUUdpIpv4,
			TEID:        an.TEID,
			IPv4Address: an.IPv4.To4(),
			S1U:         s1u,
			RadioID:     an.RadioID,
		}
	}

	return params
}

func (d dataPlane) establishRequest(seid uint64, imsi, policyID string, snssai *models.Snssai, dnn string, framedRoutes []netip.Prefix, policy *Policy) *models.EstablishRequest {
	pdrs, fars, qers, urrs := d.rules()

	return &models.EstablishRequest{
		SEID:             seid,
		IMSI:             imsi,
		PolicyID:         policyID,
		Snssai:           snssai,
		DNN:              dnn,
		PDRs:             pdrs,
		FARs:             fars,
		QERs:             qers,
		URRs:             urrs,
		FramedRoutes:     framedRoutes,
		SliceDataNetwork: policy.SliceDataNetwork,
		NetworkInstance:  policy.NetworkInstance,
		LocalSwitch:      policy.localSwitch(),
		NATExempt:        policy.natExempt(),
	}
}

func (d dataPlane) modifyRequest(prev dataPlane, seid uint64, policyID string) *models.ModifyRequest {
	pdrs, fars, qers, urrs := d.rules()
	prevPDRs, prevFARs, prevQERs, prevURRs := prev.rules()

	return &models.ModifyRequest{
		SEID:       seid,
		PolicyID:   policyID,
		UpdatePDRs: pdrs,
		UpdateFARs: fars,
		UpdateQERs: qers,
		UpdateURRs: urrs,
		RemovePDRs: removedIDs(prevPDRs, pdrs, func(p models.PDR) uint16 { return p.PDRID }),
		RemoveFARs: removedIDs(prevFARs, fars, func(f models.FAR) uint32 { return f.FARID }),
		RemoveQERs: removedIDs(prevQERs, qers, func(q models.QER) uint32 { return q.QERID }),
		RemoveURRs: removedIDs(prevURRs, urrs, func(u models.URR) uint32 { return u.URRID }),
	}
}

func (d dataPlane) ruleCharging(b bearerLeg, r ruleLeg) chargingKey {
	rg := r.RatingGroup
	if rg == 0 {
		rg = d.RatingGroup
	}

	return chargingKey{Dedicated: true, Slot: b.Slot, RatingGroup: rg}
}

func (d dataPlane) defaultRuleCharging(r ruleLeg) chargingKey {
	if r.RatingGroup == 0 {
		return chargingKey{RatingGroup: d.RatingGroup}
	}

	return chargingKey{RatingGroup: r.RatingGroup}
}

func (d dataPlane) urrKeys() map[uint32]chargingKey {
	keys := make(map[uint32]chargingKey)

	if d.DefaultURR != 0 {
		keys[d.DefaultURR] = chargingKey{RatingGroup: d.RatingGroup}
	}

	for _, b := range d.Bearers {
		for _, r := range b.Rules {
			if r.URRID != 0 {
				keys[r.URRID] = d.ruleCharging(b, r)
			}
		}
	}

	for _, r := range d.DefaultRules {
		if r.URRID != 0 {
			keys[r.URRID] = d.defaultRuleCharging(r)
		}
	}

	return keys
}

func (d *dataPlane) assignURRs(prev dataPlane) error {
	ids := make(map[chargingKey]uint32)

	for id, k := range prev.urrKeys() {
		ids[k] = id
	}

	last := max(prev.LastURRID, d.LastURRID)

	assign := func(k chargingKey) uint32 {
		if id, ok := ids[k]; ok {
			return id
		}

		last++
		ids[k] = last

		return last
	}

	d.DefaultURR = assign(chargingKey{RatingGroup: d.RatingGroup})
	d.Bearers = slices.Clone(d.Bearers)

	for i, b := range d.Bearers {
		b.Rules = slices.Clone(b.Rules)

		for j := range b.Rules {
			b.Rules[j].URRID = assign(d.ruleCharging(b, b.Rules[j]))
		}

		d.Bearers[i] = b
	}

	d.DefaultRules = slices.Clone(d.DefaultRules)

	for i := range d.DefaultRules {
		d.DefaultRules[i].URRID = assign(d.defaultRuleCharging(d.DefaultRules[i]))
	}

	d.LastURRID = last

	if n := len(d.urrKeys()); n > models.MaxSessionURRs {
		return fmt.Errorf("the session's charging keys need %d URRs, the user plane holds %d", n, models.MaxSessionURRs)
	}

	return nil
}

func (d dataPlane) chargedUsage(reports []models.UsageReport) []urrUsage {
	if len(reports) == 0 {
		return nil
	}

	keys := d.urrKeys()
	out := make([]urrUsage, 0, len(reports))

	for _, r := range reports {
		out = append(out, urrUsage{Charging: keys[r.URRID], UsageReport: r})
	}

	return out
}

func removedIDs[T any, ID comparable](prev, next []T, id func(T) ID) []ID {
	var out []ID

	for _, p := range prev {
		if !slices.ContainsFunc(next, func(n T) bool { return id(n) == id(p) }) {
			out = append(out, id(p))
		}
	}

	return out
}
