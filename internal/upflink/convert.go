// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"fmt"
	"math"
	"net"
	"net/netip"
	"time"

	"github.com/ellanetworks/core/internal/models"
	pb "github.com/ellanetworks/core/internal/upflink/upflinkpb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type decoder struct{ err error }

func (d *decoder) fail(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf(format, args...)
	}
}

func (d *decoder) u8(v uint32, field string) uint8 {
	if v > math.MaxUint8 {
		d.fail("%s: %d exceeds 8 bits", field, v)
		return 0
	}

	return uint8(v)
}

func (d *decoder) u16(v uint32, field string) uint16 {
	if v > math.MaxUint16 {
		d.fail("%s: %d exceeds 16 bits", field, v)
		return 0
	}

	return uint16(v)
}

func addrBytes(a netip.Addr) []byte {
	if !a.IsValid() {
		return nil
	}

	return a.AsSlice()
}

func (d *decoder) addr(b []byte, field string) netip.Addr {
	if len(b) == 0 {
		return netip.Addr{}
	}

	a, ok := netip.AddrFromSlice(b)
	if !ok {
		d.fail("%s: %d-byte address", field, len(b))
	}

	return a
}

func (d *decoder) ip(b []byte, field string) net.IP {
	switch len(b) {
	case 0:
		return nil
	case net.IPv4len, net.IPv6len:
		return net.IP(append([]byte(nil), b...))
	default:
		d.fail("%s: %d-byte address", field, len(b))
		return nil
	}
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}

	return a.String()
}

func (d *decoder) addrText(s, field string) []byte {
	if s == "" {
		return nil
	}

	a, err := netip.ParseAddr(s)
	if err != nil {
		d.fail("%s: %v", field, err)
		return nil
	}

	return a.AsSlice()
}

func prefixToPB(p netip.Prefix) *pb.Prefix {
	if !p.IsValid() {
		return nil
	}

	return &pb.Prefix{Address: p.Addr().AsSlice(), Bits: uint32(p.Bits())}
}

func (d *decoder) prefix(p *pb.Prefix, field string) netip.Prefix {
	if p == nil {
		return netip.Prefix{}
	}

	a := d.addr(p.GetAddress(), field)
	if !a.IsValid() || p.GetBits() > uint32(a.BitLen()) {
		d.fail("%s: invalid prefix", field)
		return netip.Prefix{}
	}

	return netip.PrefixFrom(a, int(p.GetBits()))
}

func timeToPB(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}

	return timestamppb.New(t)
}

func (d *decoder) time(t *timestamppb.Timestamp, field string) time.Time {
	if t == nil {
		return time.Time{}
	}

	if err := t.CheckValid(); err != nil {
		d.fail("%s: %v", field, err)
		return time.Time{}
	}

	return t.AsTime()
}

func interfaceToPB(i models.Interface) pb.Interface {
	switch i {
	case models.InterfaceAccess:
		return pb.Interface_INTERFACE_ACCESS
	case models.InterfaceCore:
		return pb.Interface_INTERFACE_CORE
	default:
		return pb.Interface_INTERFACE_UNSPECIFIED
	}
}

func (d *decoder) iface(i pb.Interface, field string) models.Interface {
	switch i {
	case pb.Interface_INTERFACE_ACCESS:
		return models.InterfaceAccess
	case pb.Interface_INTERFACE_CORE:
		return models.InterfaceCore
	default:
		d.fail("%s: unknown interface %v", field, i)
		return 0
	}
}

func filterDirectionToPB(f models.FilterDirection) pb.FilterDirection {
	switch f {
	case models.FilterDownlink:
		return pb.FilterDirection_FILTER_DIRECTION_DOWNLINK
	case models.FilterUplink:
		return pb.FilterDirection_FILTER_DIRECTION_UPLINK
	case models.FilterBidirectional:
		return pb.FilterDirection_FILTER_DIRECTION_BIDIRECTIONAL
	default:
		return pb.FilterDirection_FILTER_DIRECTION_UNSPECIFIED
	}
}

func (d *decoder) filterDirection(f pb.FilterDirection, field string) models.FilterDirection {
	switch f {
	case pb.FilterDirection_FILTER_DIRECTION_DOWNLINK:
		return models.FilterDownlink
	case pb.FilterDirection_FILTER_DIRECTION_UPLINK:
		return models.FilterUplink
	case pb.FilterDirection_FILTER_DIRECTION_BIDIRECTIONAL:
		return models.FilterBidirectional
	default:
		d.fail("%s: unknown filter direction %v", field, f)
		return 0
	}
}

func ruleDirectionToPB(r models.Direction) pb.RuleDirection {
	switch r {
	case models.DirectionUplink:
		return pb.RuleDirection_RULE_DIRECTION_UPLINK
	case models.DirectionDownlink:
		return pb.RuleDirection_RULE_DIRECTION_DOWNLINK
	default:
		return pb.RuleDirection_RULE_DIRECTION_UNSPECIFIED
	}
}

func (d *decoder) ruleDirection(r pb.RuleDirection, field string) models.Direction {
	switch r {
	case pb.RuleDirection_RULE_DIRECTION_UPLINK:
		return models.DirectionUplink
	case pb.RuleDirection_RULE_DIRECTION_DOWNLINK:
		return models.DirectionDownlink
	default:
		d.fail("%s: unknown direction %v", field, r)
		return 0
	}
}

func ruleActionToPB(a models.Action) pb.RuleAction {
	switch a {
	case models.Allow:
		return pb.RuleAction_RULE_ACTION_ALLOW
	case models.Deny:
		return pb.RuleAction_RULE_ACTION_DENY
	default:
		return pb.RuleAction_RULE_ACTION_UNSPECIFIED
	}
}

func (d *decoder) ruleAction(a pb.RuleAction, field string) models.Action {
	switch a {
	case pb.RuleAction_RULE_ACTION_ALLOW:
		return models.Allow
	case pb.RuleAction_RULE_ACTION_DENY:
		return models.Deny
	default:
		d.fail("%s: unknown action %v", field, a)
		return 0
	}
}

func usageTriggerToPB(t models.UsageReportTrigger) pb.UsageTrigger {
	switch t {
	case models.UsageTriggerPeriodic:
		return pb.UsageTrigger_USAGE_TRIGGER_PERIODIC
	case models.UsageTriggerQuery:
		return pb.UsageTrigger_USAGE_TRIGGER_QUERY
	case models.UsageTriggerTermination:
		return pb.UsageTrigger_USAGE_TRIGGER_TERMINATION
	default:
		return pb.UsageTrigger_USAGE_TRIGGER_UNSPECIFIED
	}
}

func (d *decoder) usageTrigger(t pb.UsageTrigger, field string) models.UsageReportTrigger {
	switch t {
	case pb.UsageTrigger_USAGE_TRIGGER_PERIODIC:
		return models.UsageTriggerPeriodic
	case pb.UsageTrigger_USAGE_TRIGGER_QUERY:
		return models.UsageTriggerQuery
	case pb.UsageTrigger_USAGE_TRIGGER_TERMINATION:
		return models.UsageTriggerTermination
	default:
		d.fail("%s: unknown usage trigger %v", field, t)
		return 0
	}
}

func fteidToPB(f *models.FTEID) *pb.FTEID {
	if f == nil {
		return nil
	}

	return &pb.FTEID{Teid: f.TEID, Address: addrBytes(f.Addr), ChooseId: uint32(f.ChooseID)}
}

func (d *decoder) fteid(f *pb.FTEID, field string) models.FTEID {
	return models.FTEID{TEID: f.GetTeid(), Addr: d.addr(f.GetAddress(), field+".address"), ChooseID: d.u8(f.GetChooseId(), field+".choose_id")}
}

func pdrsToPB(pdrs []models.PDR) []*pb.PDR {
	out := make([]*pb.PDR, 0, len(pdrs))

	for i := range pdrs {
		p := &pdrs[i]

		var ohr *uint32

		if p.OuterHeaderRemoval != nil {
			v := uint32(*p.OuterHeaderRemoval)
			ohr = &v
		}

		filters := make([]*pb.SDFFilter, 0, len(p.PDI.SDFFilters))
		for _, f := range p.PDI.SDFFilters {
			filters = append(filters, &pb.SDFFilter{Id: uint32(f.ID), Direction: filterDirectionToPB(f.Direction), Precedence: uint32(f.Precedence), Protocol: uint32(f.Protocol), Remote: prefixToPB(f.Remote), LocalPort: uint32(f.LocalPort), RemotePort: uint32(f.RemotePort)})
		}

		out = append(out, &pb.PDR{
			PdrId: uint32(p.PDRID), Precedence: p.Precedence, OuterHeaderRemoval: ohr, FarId: p.FARID, QerId: p.QERID, UrrId: p.URRID,
			Pdi: &pb.PDI{SourceInterface: interfaceToPB(p.PDI.SourceInterface), LocalFteid: fteidToPB(p.PDI.LocalFTEID), UeIpAddress: addrBytes(p.PDI.UEIPAddress), Qfi: uint32(p.PDI.QFI), SdfFilters: filters},
		})
	}

	return out
}

func (d *decoder) pdrs(in []*pb.PDR) []models.PDR {
	if len(in) == 0 {
		return nil
	}

	out := make([]models.PDR, 0, len(in))

	for _, p := range in {
		pdi := p.GetPdi()
		if pdi == nil {
			d.fail("pdr %d: missing pdi", p.GetPdrId())
			return nil
		}

		var ohr *uint8

		if p.OuterHeaderRemoval != nil {
			v := d.u8(p.GetOuterHeaderRemoval(), "pdr.outer_header_removal")
			ohr = &v
		}

		var local *models.FTEID

		if pdi.GetLocalFteid() != nil {
			f := d.fteid(pdi.GetLocalFteid(), "pdr.pdi.local_fteid")
			local = &f
		}

		var filters []models.SDFFilter

		for _, f := range pdi.GetSdfFilters() {
			filters = append(filters, models.SDFFilter{
				ID: d.u8(f.GetId(), "sdf.id"), Direction: d.filterDirection(f.GetDirection(), "sdf.direction"), Precedence: d.u8(f.GetPrecedence(), "sdf.precedence"),
				Protocol: d.u8(f.GetProtocol(), "sdf.protocol"), Remote: d.prefix(f.GetRemote(), "sdf.remote"),
				LocalPort: d.u16(f.GetLocalPort(), "sdf.local_port"), RemotePort: d.u16(f.GetRemotePort(), "sdf.remote_port"),
			})
		}

		out = append(out, models.PDR{
			PDRID: d.u16(p.GetPdrId(), "pdr.pdr_id"), Precedence: p.GetPrecedence(), OuterHeaderRemoval: ohr, FARID: p.GetFarId(), QERID: p.GetQerId(), URRID: p.GetUrrId(),
			PDI: models.PDI{SourceInterface: d.iface(pdi.GetSourceInterface(), "pdr.pdi.source_interface"), LocalFTEID: local, UEIPAddress: d.addr(pdi.GetUeIpAddress(), "pdr.pdi.ue_ip_address"), QFI: d.u8(pdi.GetQfi(), "pdr.pdi.qfi"), SDFFilters: filters},
		})
	}

	return out
}

func farsToPB(fars []models.FAR) []*pb.FAR {
	out := make([]*pb.FAR, 0, len(fars))

	for _, f := range fars {
		a := f.ApplyAction
		far := &pb.FAR{FarId: f.FARID, ApplyAction: &pb.ApplyAction{Drop: a.Drop, Forward: a.Forw, Buffer: a.Buff, NotifyCp: a.Nocp, Duplicate: a.Dupl}}

		if fp := f.ForwardingParameters; fp != nil {
			far.ForwardingParameters = &pb.ForwardingParameters{DestinationInterface: interfaceToPB(fp.DestinationInterface), TransportLevelMarking: uint32(fp.TransportLevelMarking)}

			if o := fp.OuterHeaderCreation; o != nil {
				far.ForwardingParameters.OuterHeaderCreation = &pb.OuterHeaderCreation{Description: uint32(o.Description), Teid: o.TEID, Ipv4Address: o.IPv4Address, Ipv6Address: o.IPv6Address, S1U: o.S1U, RadioId: o.RadioID}
			}
		}

		out = append(out, far)
	}

	return out
}

func (d *decoder) fars(in []*pb.FAR) []models.FAR {
	if len(in) == 0 {
		return nil
	}

	out := make([]models.FAR, 0, len(in))

	for _, f := range in {
		a := f.GetApplyAction()
		far := models.FAR{FARID: f.GetFarId(), ApplyAction: models.ApplyAction{Drop: a.GetDrop(), Forw: a.GetForward(), Buff: a.GetBuffer(), Nocp: a.GetNotifyCp(), Dupl: a.GetDuplicate()}}

		if fp := f.GetForwardingParameters(); fp != nil {
			far.ForwardingParameters = &models.ForwardingParameters{DestinationInterface: d.iface(fp.GetDestinationInterface(), "far.destination_interface"), TransportLevelMarking: d.u16(fp.GetTransportLevelMarking(), "far.transport_level_marking")}

			if o := fp.GetOuterHeaderCreation(); o != nil {
				far.ForwardingParameters.OuterHeaderCreation = &models.OuterHeaderCreation{Description: d.u16(o.GetDescription(), "far.ohc.description"), TEID: o.GetTeid(), IPv4Address: d.ip(o.GetIpv4Address(), "far.ohc.ipv4_address"), IPv6Address: d.ip(o.GetIpv6Address(), "far.ohc.ipv6_address"), S1U: o.GetS1U(), RadioID: o.GetRadioId()}
			}
		}

		out = append(out, far)
	}

	return out
}

func qersToPB(qers []models.QER) []*pb.QER {
	out := make([]*pb.QER, 0, len(qers))

	for _, q := range qers {
		qer := &pb.QER{QerId: q.QERID, Qfi: uint32(q.QFI), FiveQi: uint32(q.FiveQI)}

		if q.GateStatus != nil {
			qer.GateStatus = &pb.GateStatus{Uplink: uint32(q.GateStatus.ULGate), Downlink: uint32(q.GateStatus.DLGate)}
		}

		if q.MBR != nil {
			qer.Mbr = &pb.MBR{UplinkKbps: q.MBR.ULMBR, DownlinkKbps: q.MBR.DLMBR}
		}

		if q.AveragingWindow != nil {
			qer.AveragingWindow = durationpb.New(*q.AveragingWindow)
		}

		out = append(out, qer)
	}

	return out
}

func (d *decoder) qers(in []*pb.QER) []models.QER {
	if len(in) == 0 {
		return nil
	}

	out := make([]models.QER, 0, len(in))

	for _, q := range in {
		qer := models.QER{QERID: q.GetQerId(), QFI: d.u8(q.GetQfi(), "qer.qfi"), FiveQI: d.u8(q.GetFiveQi(), "qer.five_qi")}

		if g := q.GetGateStatus(); g != nil {
			qer.GateStatus = &models.GateStatus{ULGate: d.u8(g.GetUplink(), "qer.gate.uplink"), DLGate: d.u8(g.GetDownlink(), "qer.gate.downlink")}
		}

		if m := q.GetMbr(); m != nil {
			qer.MBR = &models.MBR{ULMBR: m.GetUplinkKbps(), DLMBR: m.GetDownlinkKbps()}
		}

		if w := q.GetAveragingWindow(); w != nil {
			if err := w.CheckValid(); err != nil {
				d.fail("qer.averaging_window: %v", err)
			}

			v := w.AsDuration()
			qer.AveragingWindow = &v
		}

		out = append(out, qer)
	}

	return out
}

func urrsToPB(urrs []models.URR) []*pb.URR {
	out := make([]*pb.URR, 0, len(urrs))
	for _, u := range urrs {
		out = append(out, &pb.URR{UrrId: u.URRID})
	}

	return out
}

func urrsFromPB(in []*pb.URR) []models.URR {
	if len(in) == 0 {
		return nil
	}

	out := make([]models.URR, 0, len(in))
	for _, u := range in {
		out = append(out, models.URR{URRID: u.GetUrrId()})
	}

	return out
}

func prefixesToPB(in []netip.Prefix) []*pb.Prefix {
	out := make([]*pb.Prefix, 0, len(in))
	for _, p := range in {
		out = append(out, prefixToPB(p))
	}

	return out
}

func (d *decoder) prefixes(in []*pb.Prefix, field string) []netip.Prefix {
	if len(in) == 0 {
		return nil
	}

	out := make([]netip.Prefix, 0, len(in))
	for _, p := range in {
		out = append(out, d.prefix(p, field))
	}

	return out
}

func establishToPB(r *models.EstablishRequest) *pb.EstablishRequest {
	m := &pb.EstablishRequest{
		Seid: r.SEID, Imsi: r.IMSI, PolicyId: r.PolicyID, Dnn: r.DNN,
		Pdrs: pdrsToPB(r.PDRs), Fars: farsToPB(r.FARs), Qers: qersToPB(r.QERs), Urrs: urrsToPB(r.URRs),
		FramedRoutes: prefixesToPB(r.FramedRoutes), SliceDataNetwork: r.SliceDataNetwork, NetworkInstance: r.NetworkInstance,
		LocalSwitch: r.LocalSwitch, NatExempt: r.NATExempt,
	}

	if r.Snssai != nil {
		m.Snssai = &pb.Snssai{Sst: r.Snssai.Sst, Sd: r.Snssai.Sd}
	}

	return m
}

func establishFromPB(m *pb.EstablishRequest) (*models.EstablishRequest, error) {
	var d decoder

	r := &models.EstablishRequest{
		SEID: m.GetSeid(), IMSI: m.GetImsi(), PolicyID: m.GetPolicyId(), DNN: m.GetDnn(),
		PDRs: d.pdrs(m.GetPdrs()), FARs: d.fars(m.GetFars()), QERs: d.qers(m.GetQers()), URRs: urrsFromPB(m.GetUrrs()),
		FramedRoutes: d.prefixes(m.GetFramedRoutes(), "framed_routes"), SliceDataNetwork: m.GetSliceDataNetwork(), NetworkInstance: m.GetNetworkInstance(),
		LocalSwitch: m.GetLocalSwitch(), NATExempt: m.GetNatExempt(),
	}

	if s := m.GetSnssai(); s != nil {
		r.Snssai = &models.Snssai{Sst: s.GetSst(), Sd: s.GetSd()}
	}

	return r, d.err
}

func establishResponseToPB(r *models.EstablishResponse) *pb.EstablishResponse {
	return &pb.EstablishResponse{N3Teid: r.N3TEID, N3Ipv4: addrBytes(r.N3IPv4), N3Ipv6: addrBytes(r.N3IPv6)}
}

func establishResponseFromPB(m *pb.EstablishResponse) (*models.EstablishResponse, error) {
	var d decoder

	r := &models.EstablishResponse{N3TEID: m.GetN3Teid(), N3IPv4: d.addr(m.GetN3Ipv4(), "n3_ipv4"), N3IPv6: d.addr(m.GetN3Ipv6(), "n3_ipv6")}

	return r, d.err
}

func ids16ToPB(in []uint16) []uint32 {
	out := make([]uint32, 0, len(in))
	for _, v := range in {
		out = append(out, uint32(v))
	}

	return out
}

func (d *decoder) ids16(in []uint32, field string) []uint16 {
	if len(in) == 0 {
		return nil
	}

	out := make([]uint16, 0, len(in))
	for _, v := range in {
		out = append(out, d.u16(v, field))
	}

	return out
}

func ids32(in []uint32) []uint32 {
	if len(in) == 0 {
		return nil
	}

	return append([]uint32(nil), in...)
}

func modifyToPB(r *models.ModifyRequest) *pb.ModifyRequest {
	m := &pb.ModifyRequest{
		Seid: r.SEID, PolicyId: r.PolicyID,
		UpdatePdrs: pdrsToPB(r.UpdatePDRs), UpdateFars: farsToPB(r.UpdateFARs), UpdateQers: qersToPB(r.UpdateQERs), UpdateUrrs: urrsToPB(r.UpdateURRs),
		RemovePdrs: ids16ToPB(r.RemovePDRs), RemoveFars: ids32(r.RemoveFARs), RemoveQers: ids32(r.RemoveQERs), RemoveUrrs: ids32(r.RemoveURRs),
		SendEndMarkers: r.SendEndMarkers,
	}

	if f := r.Forwarding; f != nil {
		m.Forwarding = &pb.SessionForwarding{NatExempt: f.NATExempt, LocalSwitch: f.LocalSwitch, NetworkInstance: f.NetworkInstance}
	}

	return m
}

func modifyFromPB(m *pb.ModifyRequest) (*models.ModifyRequest, error) {
	var d decoder

	r := &models.ModifyRequest{
		SEID: m.GetSeid(), PolicyID: m.GetPolicyId(),
		UpdatePDRs: d.pdrs(m.GetUpdatePdrs()), UpdateFARs: d.fars(m.GetUpdateFars()), UpdateQERs: d.qers(m.GetUpdateQers()), UpdateURRs: urrsFromPB(m.GetUpdateUrrs()),
		RemovePDRs: d.ids16(m.GetRemovePdrs(), "remove_pdrs"), RemoveFARs: ids32(m.GetRemoveFars()), RemoveQERs: ids32(m.GetRemoveQers()), RemoveURRs: ids32(m.GetRemoveUrrs()),
		SendEndMarkers: m.GetSendEndMarkers(),
	}

	if f := m.GetForwarding(); f != nil {
		r.Forwarding = &models.SessionForwarding{NATExempt: f.GetNatExempt(), LocalSwitch: f.GetLocalSwitch(), NetworkInstance: f.GetNetworkInstance()}
	}

	return r, d.err
}

func usageToPB(in []models.UsageReport) []*pb.UsageReport {
	out := make([]*pb.UsageReport, 0, len(in))
	for _, u := range in {
		out = append(out, &pb.UsageReport{
			UrrId: u.URRID, SequenceNumber: u.SequenceNumber, Trigger: usageTriggerToPB(u.Trigger),
			StartTime: timeToPB(u.StartTime), EndTime: timeToPB(u.EndTime), FirstPacket: timeToPB(u.FirstPacket), LastPacket: timeToPB(u.LastPacket),
			UplinkVolume: u.UplinkVolume, DownlinkVolume: u.DownlinkVolume, UplinkPackets: u.UplinkPackets, DownlinkPackets: u.DownlinkPackets,
		})
	}

	return out
}

func (d *decoder) usage(in []*pb.UsageReport) []models.UsageReport {
	if len(in) == 0 {
		return nil
	}

	out := make([]models.UsageReport, 0, len(in))
	for _, u := range in {
		out = append(out, models.UsageReport{
			URRID: u.GetUrrId(), SequenceNumber: u.GetSequenceNumber(), Trigger: d.usageTrigger(u.GetTrigger(), "usage.trigger"),
			StartTime: d.time(u.GetStartTime(), "usage.start_time"), EndTime: d.time(u.GetEndTime(), "usage.end_time"),
			FirstPacket: d.time(u.GetFirstPacket(), "usage.first_packet"), LastPacket: d.time(u.GetLastPacket(), "usage.last_packet"),
			UplinkVolume: u.GetUplinkVolume(), DownlinkVolume: u.GetDownlinkVolume(), UplinkPackets: u.GetUplinkPackets(), DownlinkPackets: u.GetDownlinkPackets(),
		})
	}

	return out
}

func usageFromPB(in []*pb.UsageReport) ([]models.UsageReport, error) {
	var d decoder

	out := d.usage(in)

	return out, d.err
}

func modifyResponseToPB(r *models.ModifyResponse) *pb.ModifyResponse {
	m := &pb.ModifyResponse{Usage: usageToPB(r.Usage)}

	if len(r.ChosenTEIDs) > 0 {
		m.ChosenTeids = make(map[uint32]uint32, len(r.ChosenTEIDs))
		for k, v := range r.ChosenTEIDs {
			m.ChosenTeids[uint32(k)] = v
		}
	}

	return m
}

func modifyResponseFromPB(m *pb.ModifyResponse) (*models.ModifyResponse, error) {
	var d decoder

	r := &models.ModifyResponse{Usage: d.usage(m.GetUsage())}

	if len(m.GetChosenTeids()) > 0 {
		r.ChosenTEIDs = make(map[uint8]uint32, len(m.GetChosenTeids()))
		for k, v := range m.GetChosenTeids() {
			r.ChosenTEIDs[d.u8(k, "chosen_teids")] = v
		}
	}

	return r, d.err
}

func ipv6ToPB(r *models.IPv6SessionRegistration) *pb.IPv6SessionRegistration {
	return &pb.IPv6SessionRegistration{Seid: r.SEID, UplinkTeid: r.UplinkTEID, Prefix: prefixToPB(r.Prefix), Mtu: r.MTU}
}

func ipv6FromPB(m *pb.IPv6SessionRegistration) (*models.IPv6SessionRegistration, error) {
	var d decoder

	r := &models.IPv6SessionRegistration{SEID: m.GetSeid(), UplinkTEID: m.GetUplinkTeid(), Prefix: d.prefix(m.GetPrefix(), "prefix"), MTU: m.GetMtu()}

	return r, d.err
}

func filtersToPB(policy string, direction models.Direction, rules []models.FilterRule) *pb.UpdateFiltersRequest {
	m := &pb.UpdateFiltersRequest{PolicyId: policy, Direction: ruleDirectionToPB(direction), Rules: make([]*pb.FilterRule, 0, len(rules))}
	for _, r := range rules {
		m.Rules = append(m.Rules, &pb.FilterRule{RemotePrefix: r.RemotePrefix, Protocol: r.Protocol, PortLow: r.PortLow, PortHigh: r.PortHigh, Action: ruleActionToPB(r.Action)})
	}

	return m
}

func filtersFromPB(m *pb.UpdateFiltersRequest) (string, models.Direction, []models.FilterRule, error) {
	var d decoder

	direction := d.ruleDirection(m.GetDirection(), "direction")

	var rules []models.FilterRule

	for _, r := range m.GetRules() {
		rules = append(rules, models.FilterRule{RemotePrefix: r.GetRemotePrefix(), Protocol: r.GetProtocol(), PortLow: r.GetPortLow(), PortHigh: r.GetPortHigh(), Action: d.ruleAction(r.GetAction(), "rule.action")})
	}

	return m.GetPolicyId(), direction, rules, d.err
}

func downlinkToPB(r *models.DownlinkDataReport) *pb.DownlinkDataReport {
	return &pb.DownlinkDataReport{Seid: r.SEID, PdrId: uint32(r.PDRID), Qfi: uint32(r.QFI)}
}

func downlinkFromPB(m *pb.DownlinkDataReport) (*models.DownlinkDataReport, error) {
	var d decoder

	r := &models.DownlinkDataReport{SEID: m.GetSeid(), PDRID: d.u16(m.GetPdrId(), "pdr_id"), QFI: d.u8(m.GetQfi(), "qfi")}

	return r, d.err
}

func errorIndicationToPB(r *models.ErrorIndicationReport) *pb.ErrorIndicationReport {
	return &pb.ErrorIndicationReport{Seid: r.SEID, FarId: r.FARID, RemoteFteid: fteidToPB(&r.RemoteFTEID)}
}

func errorIndicationFromPB(m *pb.ErrorIndicationReport) (*models.ErrorIndicationReport, error) {
	var d decoder

	r := &models.ErrorIndicationReport{SEID: m.GetSeid(), FARID: m.GetFarId(), RemoteFTEID: d.fteid(m.GetRemoteFteid(), "remote_fteid")}

	return r, d.err
}

func flowsToPB(in []*models.FlowReportRequest) *pb.FlowReports {
	m := &pb.FlowReports{Flows: make([]*pb.FlowReport, 0, len(in))}
	for _, f := range in {
		if f == nil {
			continue
		}

		m.Flows = append(m.Flows, &pb.FlowReport{
			Imsi: f.IMSI, SourceIp: f.SourceIP, DestinationIp: f.DestinationIP, SourcePort: uint32(f.SourcePort), DestinationPort: uint32(f.DestinationPort),
			Protocol: uint32(f.Protocol), Packets: f.Packets, Bytes: f.Bytes, StartTimeMs: f.StartTime, EndTimeMs: f.EndTime,
			Direction: ruleDirectionToPB(f.Direction), Action: ruleActionToPB(f.Action),
		})
	}

	return m
}

func flowsFromPB(m *pb.FlowReports) ([]*models.FlowReportRequest, error) {
	var d decoder

	out := make([]*models.FlowReportRequest, 0, len(m.GetFlows()))
	for _, f := range m.GetFlows() {
		out = append(out, &models.FlowReportRequest{
			IMSI: f.GetImsi(), SourceIP: f.GetSourceIp(), DestinationIP: f.GetDestinationIp(),
			SourcePort: d.u16(f.GetSourcePort(), "flow.source_port"), DestinationPort: d.u16(f.GetDestinationPort(), "flow.destination_port"),
			Protocol: d.u8(f.GetProtocol(), "flow.protocol"), Packets: f.GetPackets(), Bytes: f.GetBytes(), StartTime: f.GetStartTimeMs(), EndTime: f.GetEndTimeMs(),
			Direction: d.ruleDirection(f.GetDirection(), "flow.direction"), Action: d.ruleAction(f.GetAction(), "flow.action"),
		})
	}

	return out, d.err
}

func statusToPB(s *Status) (*pb.Status, error) {
	var d decoder

	m := &pb.Status{
		Name: s.Name, Boot: s.Boot, Capacity: s.Capacity, NetworkInstances: append([]string(nil), s.Instances...),
		N6Ipv4: d.addrText(s.N6v4, "n6_ipv4"), N6Ipv6: d.addrText(s.N6v6, "n6_ipv6"),
		OwnerGeneration: s.OwnerGeneration, TotalSessions: s.TotalSessions, OwnedSessions: s.OwnedSessions,
		SettingsWriter: s.SettingsWriter, SettingsReady: s.SettingsReady,
	}

	for _, a := range s.N3 {
		m.AdvertisedN3 = append(m.AdvertisedN3, d.addrText(a, "advertised_n3"))
	}

	return m, d.err
}

func statusFromPB(m *pb.Status) (Status, error) {
	var d decoder

	s := Status{
		Name: m.GetName(), Boot: m.GetBoot(), Capacity: m.GetCapacity(), Instances: append([]string(nil), m.GetNetworkInstances()...),
		N6v4: addrString(d.addr(m.GetN6Ipv4(), "n6_ipv4")), N6v6: addrString(d.addr(m.GetN6Ipv6(), "n6_ipv6")),
		OwnerGeneration: m.GetOwnerGeneration(), TotalSessions: m.GetTotalSessions(), OwnedSessions: m.GetOwnedSessions(),
		SettingsWriter: m.GetSettingsWriter(), SettingsReady: m.GetSettingsReady(), Shared: true,
	}

	for _, a := range m.GetAdvertisedN3() {
		s.N3 = append(s.N3, addrString(d.addr(a, "advertised_n3")))
	}

	return s, d.err
}

func controllersToPB(c ControllerSet) *pb.ControllerSet {
	return &pb.ControllerSet{Version: c.Version, Pins: append([]string(nil), c.Pins...)}
}

func controllersFromPB(m *pb.ControllerSet) (ControllerSet, error) {
	c := ControllerSet{Version: m.GetVersion(), Pins: append([]string(nil), m.GetPins()...)}

	return c, c.validate()
}
