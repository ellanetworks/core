// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	pb "github.com/ellanetworks/core/internal/upflink/upflinkpb"
	"google.golang.org/protobuf/proto"
)

func wire[T proto.Message](t *testing.T, m T) T {
	t.Helper()

	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	out := m.ProtoReflect().New().Interface().(T)
	if err := proto.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}

	return out
}

func fullPDRs() []models.PDR {
	removal := models.OuterHeaderRemovalGtpUUdpIpv4

	return []models.PDR{
		{
			PDRID: 1, Precedence: 255, OuterHeaderRemoval: &removal, FARID: 2, QERID: 3, URRID: 4,
			PDI: models.PDI{
				SourceInterface: models.InterfaceAccess,
				LocalFTEID:      &models.FTEID{TEID: 0x1234, Addr: netip.MustParseAddr("192.0.2.1"), ChooseID: 7},
				UEIPAddress:     netip.MustParseAddr("10.45.0.2"),
				QFI:             9,
				SDFFilters: []models.SDFFilter{{
					ID: 1, Direction: models.FilterBidirectional, Precedence: 10, Protocol: 17,
					Remote: netip.MustParsePrefix("198.51.100.0/24"), LocalPort: 5060, RemotePort: 5061,
				}},
			},
		},
		{PDRID: 2, PDI: models.PDI{SourceInterface: models.InterfaceCore, UEIPAddress: netip.MustParseAddr("2001:db8:1::")}},
	}
}

func fullFARs() []models.FAR {
	return []models.FAR{
		{
			FARID: 2, ApplyAction: models.ApplyAction{Forw: true, Nocp: true},
			ForwardingParameters: &models.ForwardingParameters{
				DestinationInterface:  models.InterfaceAccess,
				TransportLevelMarking: 0xb8,
				OuterHeaderCreation: &models.OuterHeaderCreation{
					Description: models.OuterHeaderCreationGtpUUdpIpv4, TEID: 99,
					IPv4Address: net.ParseIP("192.0.2.9").To4(), IPv6Address: net.ParseIP("2001:db8::9"), S1U: true, RadioID: "gnb-1",
				},
			},
		},
		{FARID: 3, ApplyAction: models.ApplyAction{Drop: true, Buff: true, Dupl: true}},
	}
}

func fullQERs() []models.QER {
	window := 2 * time.Second

	return []models.QER{
		{QERID: 3, QFI: 9, FiveQI: 5, GateStatus: &models.GateStatus{ULGate: models.GateOpen, DLGate: models.GateClose}, MBR: &models.MBR{ULMBR: 1000, DLMBR: 2000}, AveragingWindow: &window},
		{QERID: 4},
	}
}

func fullUsage() []models.UsageReport {
	at := time.Unix(1_800_000_000, 123_000_000).UTC()

	return []models.UsageReport{
		{
			URRID: 4, SequenceNumber: 2, Trigger: models.UsageTriggerTermination,
			StartTime: at, EndTime: at.Add(time.Minute), FirstPacket: at.Add(time.Second), LastPacket: at.Add(50 * time.Second),
			UplinkVolume: 10, DownlinkVolume: 20, UplinkPackets: 1, DownlinkPackets: 2,
		},
		{URRID: 5, Trigger: models.UsageTriggerQuery},
	}
}

func TestEstablishRoundTrip(t *testing.T) {
	want := &models.EstablishRequest{
		SEID: 1<<54 | 17, IMSI: "001010000000001", PolicyID: "policy", Snssai: &models.Snssai{Sst: 1, Sd: "102030"}, DNN: "internet",
		PDRs: fullPDRs(), FARs: fullFARs(), QERs: fullQERs(), URRs: []models.URR{{URRID: 4}},
		FramedRoutes:     []netip.Prefix{netip.MustParsePrefix("10.200.0.0/16"), netip.MustParsePrefix("2001:db8:2::/48")},
		SliceDataNetwork: "slice/internet", NetworkInstance: "factory", LocalSwitch: true, NATExempt: true,
	}

	got, err := establishFromPB(wire(t, establishToPB(want)))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip: %v\n got %+v\nwant %+v", err, got, want)
	}

	minimal := &models.EstablishRequest{SEID: 1}
	if got, err := establishFromPB(wire(t, establishToPB(minimal))); err != nil || !reflect.DeepEqual(got, minimal) {
		t.Fatalf("minimal round trip: %v %+v", err, got)
	}

	response := &models.EstablishResponse{N3TEID: 5, N3IPv4: netip.MustParseAddr("192.0.2.1"), N3IPv6: netip.MustParseAddr("2001:db8::1")}
	if got, err := establishResponseFromPB(wire(t, establishResponseToPB(response))); err != nil || !reflect.DeepEqual(got, response) {
		t.Fatalf("response round trip: %v %+v", err, got)
	}
}

func TestModifyRoundTrip(t *testing.T) {
	want := &models.ModifyRequest{
		SEID: 7, PolicyID: "policy", UpdatePDRs: fullPDRs(), UpdateFARs: fullFARs(), UpdateQERs: fullQERs(), UpdateURRs: []models.URR{{URRID: 4}},
		RemovePDRs: []uint16{1, 65535}, RemoveFARs: []uint32{2}, RemoveQERs: []uint32{3}, RemoveURRs: []uint32{4},
		SendEndMarkers: true, Forwarding: &models.SessionForwarding{NATExempt: true, LocalSwitch: true, NetworkInstance: "ims"},
	}

	got, err := modifyFromPB(wire(t, modifyToPB(want)))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip: %v\n got %+v\nwant %+v", err, got, want)
	}

	response := &models.ModifyResponse{ChosenTEIDs: map[uint8]uint32{1: 10, 255: 11}, Usage: fullUsage()}
	if got, err := modifyResponseFromPB(wire(t, modifyResponseToPB(response))); err != nil || !reflect.DeepEqual(got, response) {
		t.Fatalf("response round trip: %v\n got %+v\nwant %+v", err, got, response)
	}
}

func TestReportsAndSettingsRoundTrip(t *testing.T) {
	usage := fullUsage()
	if got, err := usageFromPB(wire(t, &pb.UsageReports{Usage: usageToPB(usage)}).GetUsage()); err != nil || !reflect.DeepEqual(got, usage) {
		t.Fatalf("usage: %v %+v", err, got)
	}

	ipv6 := &models.IPv6SessionRegistration{SEID: 3, UplinkTEID: 4, Prefix: netip.MustParsePrefix("2001:db8:3::/64"), MTU: 1400}
	if got, err := ipv6FromPB(wire(t, ipv6ToPB(ipv6))); err != nil || !reflect.DeepEqual(got, ipv6) {
		t.Fatalf("ipv6: %v %+v", err, got)
	}

	rules := []models.FilterRule{{RemotePrefix: "198.51.100.0/24", Protocol: 6, PortLow: 80, PortHigh: 443, Action: models.Deny}, {Action: models.Allow}}
	if policy, direction, got, err := filtersFromPB(wire(t, filtersToPB("p", models.DirectionDownlink, rules))); err != nil || policy != "p" || direction != models.DirectionDownlink || !reflect.DeepEqual(got, rules) {
		t.Fatalf("filters: %v %v %+v", err, direction, got)
	}

	if _, direction, got, err := filtersFromPB(wire(t, filtersToPB("p", models.DirectionUplink, nil))); err != nil || direction != models.DirectionUplink || got != nil {
		t.Fatalf("filter removal: %v %v %+v", err, direction, got)
	}

	downlink := &models.DownlinkDataReport{SEID: 1, PDRID: 2, QFI: 3}
	if got, err := downlinkFromPB(wire(t, downlinkToPB(downlink))); err != nil || !reflect.DeepEqual(got, downlink) {
		t.Fatalf("downlink: %v %+v", err, got)
	}

	indication := &models.ErrorIndicationReport{SEID: 1, FARID: 2, RemoteFTEID: models.FTEID{TEID: 3, Addr: netip.MustParseAddr("192.0.2.3")}}
	if got, err := errorIndicationFromPB(wire(t, errorIndicationToPB(indication))); err != nil || !reflect.DeepEqual(got, indication) {
		t.Fatalf("error indication: %v %+v", err, got)
	}

	flows := []*models.FlowReportRequest{{
		IMSI: "001010000000001", SourceIP: "10.45.0.2", DestinationIP: "invalid IP", SourcePort: 1, DestinationPort: 2,
		Protocol: 17, Packets: 3, Bytes: 4, StartTime: 5, EndTime: 6, Direction: models.DirectionDownlink, Action: models.Deny,
	}}
	if got, err := flowsFromPB(wire(t, flowsToPB(flows))); err != nil || !reflect.DeepEqual(got, flows) {
		t.Fatalf("flows: %v %+v", err, got)
	}

	status := Status{
		Name: "edge", Boot: "boot", Capacity: 10, Instances: []string{"default", "ims"}, N6v4: "198.51.100.1", N6v6: "2001:db8::6",
		N3: []string{"192.0.2.1", "2001:db8::3"}, OwnerGeneration: 2, TotalSessions: 3, OwnedSessions: 1, SettingsWriter: true, SettingsReady: true, Shared: true,
	}

	encoded, err := statusToPB(&status)
	if err != nil {
		t.Fatal(err)
	}

	if got, err := statusFromPB(wire(t, encoded)); err != nil || !reflect.DeepEqual(got, status) {
		t.Fatalf("status: %v\n got %+v\nwant %+v", err, got, status)
	}

	set := ControllerSet{Version: 4, Pins: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}}
	if got, err := controllersFromPB(wire(t, controllersToPB(set))); err != nil || !reflect.DeepEqual(got, set) {
		t.Fatalf("controllers: %v %+v", err, got)
	}
}

func TestDecodingRejectsInvalidMessages(t *testing.T) {
	valid := func() *pb.EstablishRequest {
		return establishToPB(&models.EstablishRequest{SEID: 1, PDRs: fullPDRs(), FARs: fullFARs(), QERs: fullQERs()})
	}

	for name, corrupt := range map[string]func(*pb.EstablishRequest){
		"pdr id over 16 bits":   func(m *pb.EstablishRequest) { m.Pdrs[0].PdrId = 1 << 16 },
		"qfi over 8 bits":       func(m *pb.EstablishRequest) { m.Pdrs[0].Pdi.Qfi = 256 },
		"missing pdi":           func(m *pb.EstablishRequest) { m.Pdrs[0].Pdi = nil },
		"unspecified interface": func(m *pb.EstablishRequest) { m.Pdrs[0].Pdi.SourceInterface = pb.Interface_INTERFACE_UNSPECIFIED },
		"unknown interface":     func(m *pb.EstablishRequest) { m.Fars[0].ForwardingParameters.DestinationInterface = 9 },
		"5-byte ue address":     func(m *pb.EstablishRequest) { m.Pdrs[0].Pdi.UeIpAddress = []byte{1, 2, 3, 4, 5} },
		"5-byte tunnel address": func(m *pb.EstablishRequest) {
			m.Fars[0].ForwardingParameters.OuterHeaderCreation.Ipv4Address = []byte{1, 2, 3, 4, 5}
		},
		"prefix too long": func(m *pb.EstablishRequest) { m.Pdrs[0].Pdi.SdfFilters[0].Remote.Bits = 33 },
		"prefix without address": func(m *pb.EstablishRequest) {
			m.FramedRoutes = []*pb.Prefix{{Bits: 8}}
		},
		"unknown filter direction": func(m *pb.EstablishRequest) {
			m.Pdrs[0].Pdi.SdfFilters[0].Direction = pb.FilterDirection_FILTER_DIRECTION_UNSPECIFIED
		},
		"gate over 8 bits": func(m *pb.EstablishRequest) { m.Qers[0].GateStatus.Uplink = 300 },
	} {
		t.Run(name, func(t *testing.T) {
			m := valid()
			corrupt(m)

			if _, err := establishFromPB(wire(t, m)); err == nil {
				t.Fatal("invalid message accepted")
			}
		})
	}

	if _, err := usageFromPB([]*pb.UsageReport{{Trigger: pb.UsageTrigger_USAGE_TRIGGER_UNSPECIFIED}}); err == nil {
		t.Fatal("usage without a trigger accepted")
	}

	if _, err := controllersFromPB(&pb.ControllerSet{Pins: []string{"short"}}); err == nil {
		t.Fatal("invalid controller pin accepted")
	}

	if _, err := statusToPB(&Status{N6v4: "not-an-address"}); err == nil {
		t.Fatal("invalid status address encoded")
	}
}
