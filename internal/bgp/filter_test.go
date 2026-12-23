// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/ellanetworks/core/internal/kernel"
	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	bgppacket "github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobgp "github.com/osrg/gobgp/v4/pkg/server"
	"go.uber.org/zap"
)

func mustParsePrefix(s string) netip.Prefix {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		panic(err)
	}

	return p
}

func TestPrefixLenFor(t *testing.T) {
	if got := prefixLenFor(netip.MustParseAddr("10.0.0.1")); got != 32 {
		t.Errorf("prefixLenFor(10.0.0.1) = %d, want 32", got)
	}

	if got := prefixLenFor(netip.MustParseAddr("2001:db8::1")); got != 128 {
		t.Errorf("prefixLenFor(2001:db8::1) = %d, want 128", got)
	}
}

func TestBuildRouteFilterRequiresN6Subnets(t *testing.T) {
	previous := listInterfaceAddrs

	t.Cleanup(func() { listInterfaceAddrs = previous })

	wantErr := errors.New("interface lookup failed")
	listInterfaceAddrs = func(string) ([]net.Addr, error) { return nil, wantErr }

	filter, err := BuildRouteFilter(nil, netip.Addr{}, "n6")
	if !errors.Is(err, wantErr) || filter != nil {
		t.Fatalf("filter = %v, error = %v, want no filter and lookup error", filter, err)
	}

	listInterfaceAddrs = func(string) ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("10.60.0.1"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("2001:db8:60::1"), Mask: net.CIDRMask(64, 128)},
		}, nil
	}

	filter, err = BuildRouteFilter(nil, netip.Addr{}, "n6")
	if err != nil {
		t.Fatal(err)
	}

	for _, prefix := range []string{"10.60.0.2/32", "2001:db8:60::2/128"} {
		if !filter.overlapsAny(netip.MustParsePrefix(prefix)) {
			t.Fatalf("%s is not protected by the N6 subnets", prefix)
		}
	}
}

func TestN6ProtectionSurvivesAnOlderFilterUpdate(t *testing.T) {
	base := &RouteFilter{RejectPrefixes: []netip.Prefix{netip.MustParsePrefix("10.45.0.0/16")}}
	b := New(netip.Addr{}, netip.Addr{}, zap.NewNop(), WithRouteFilter(base))
	b.ProtectN6Subnets(t.Context(), []netip.Prefix{netip.MustParsePrefix("10.60.0.0/24")})
	b.UpdateFilter(t.Context(), base)

	for _, prefix := range []string{"10.45.0.2/32", "10.60.0.2/32"} {
		if !b.filter.overlapsAny(netip.MustParsePrefix(prefix)) {
			t.Fatalf("%s lost safety protection", prefix)
		}
	}

	b.BlockRouteImports(t.Context())

	if !b.filter.overlapsAny(netip.MustParsePrefix("192.0.2.2/32")) {
		t.Fatal("imports were not blocked after N6 lookup failure")
	}

	b.UpdateFilter(t.Context(), base)

	if !b.filter.overlapsAny(netip.MustParsePrefix("192.0.2.2/32")) {
		t.Fatal("a settings refresh bypassed the N6 lookup failure")
	}

	b.ProtectN6Subnets(t.Context(), []netip.Prefix{netip.MustParsePrefix("10.61.0.0/24")})

	if b.filter.overlapsAny(netip.MustParsePrefix("192.0.2.2/32")) || !b.filter.overlapsAny(netip.MustParsePrefix("10.61.0.2/32")) {
		t.Fatal("imports did not recover with the new N6 subnet")
	}
}

func TestN6LookupFailureRemovesLearnedKernelRoutes(t *testing.T) {
	b, k := newRouteLimitService()
	route := limitTestRoute("192.0.2.2", false, 0)
	seedLimitRoute(b, k, route)

	b.BlockRouteImports(t.Context())

	if len(b.learnedRoutes) != 0 || len(k.routes) != 0 {
		t.Fatalf("learned route remained after N6 lookup failed: learned=%v kernel=%v", b.learnedRoutes, k.routes)
	}
}

func TestMatchesPrefixList_DefaultRouteOnly(t *testing.T) {
	entries := []ImportPrefix{
		{Prefix: mustParsePrefix("0.0.0.0/0"), MaxLength: 0},
	}

	// Exact match: default route
	if !matchesPrefixList(mustParsePrefix("0.0.0.0/0"), entries) {
		t.Fatal("expected default route to match")
	}

	// More specific route should not match (maxLength=0 means only /0)
	if matchesPrefixList(mustParsePrefix("10.0.0.0/8"), entries) {
		t.Fatal("expected /8 to not match default-route-only entry")
	}
}

func TestMatchesPrefixList_AcceptAll(t *testing.T) {
	entries := []ImportPrefix{
		{Prefix: mustParsePrefix("0.0.0.0/0"), MaxLength: 32},
	}

	testCases := []struct {
		prefix string
		match  bool
	}{
		{"0.0.0.0/0", true},
		{"10.0.0.0/8", true},
		{"192.168.1.0/24", true},
		{"10.1.2.3/32", true},
	}

	for _, tc := range testCases {
		got := matchesPrefixList(mustParsePrefix(tc.prefix), entries)
		if got != tc.match {
			t.Errorf("prefix %s: expected match=%v, got %v", tc.prefix, tc.match, got)
		}
	}
}

func TestMatchesPrefixList_CorporateSubnet(t *testing.T) {
	entries := []ImportPrefix{
		{Prefix: mustParsePrefix("10.100.0.0/16"), MaxLength: 24},
	}

	testCases := []struct {
		prefix string
		match  bool
	}{
		{"10.100.0.0/16", true},   // exact match
		{"10.100.1.0/24", true},   // within range
		{"10.100.50.0/24", true},  // within range
		{"10.100.1.0/25", false},  // too specific (25 > maxLength 24)
		{"10.100.1.1/32", false},  // too specific
		{"10.0.0.0/8", false},     // wider than entry
		{"10.101.0.0/16", false},  // different subnet
		{"192.168.0.0/16", false}, // completely different
		{"0.0.0.0/0", false},      // default route
		{"10.100.0.0/15", false},  // wider than the entry prefix itself
	}

	for _, tc := range testCases {
		got := matchesPrefixList(mustParsePrefix(tc.prefix), entries)
		if got != tc.match {
			t.Errorf("prefix %s: expected match=%v, got %v", tc.prefix, tc.match, got)
		}
	}
}

func TestMatchesPrefixList_EmptyRejectsAll(t *testing.T) {
	if matchesPrefixList(mustParsePrefix("0.0.0.0/0"), nil) {
		t.Fatal("empty prefix list should reject all routes")
	}

	if matchesPrefixList(mustParsePrefix("10.0.0.0/8"), []ImportPrefix{}) {
		t.Fatal("empty prefix list should reject all routes")
	}
}

func TestMatchesPrefixList_MultipleEntries(t *testing.T) {
	entries := []ImportPrefix{
		{Prefix: mustParsePrefix("0.0.0.0/0"), MaxLength: 0},
		{Prefix: mustParsePrefix("10.100.0.0/16"), MaxLength: 24},
	}

	testCases := []struct {
		prefix string
		match  bool
	}{
		{"0.0.0.0/0", true},       // matches first entry
		{"10.100.1.0/24", true},   // matches second entry
		{"192.168.0.0/16", false}, // matches neither
	}

	for _, tc := range testCases {
		got := matchesPrefixList(mustParsePrefix(tc.prefix), entries)
		if got != tc.match {
			t.Errorf("prefix %s: expected match=%v, got %v", tc.prefix, tc.match, got)
		}
	}
}

func TestMatchesPrefixList_IPv6(t *testing.T) {
	entries := []ImportPrefix{
		{Prefix: mustParsePrefix("::/0"), MaxLength: 0},
		{Prefix: mustParsePrefix("2001:db8::/32"), MaxLength: 48},
	}

	testCases := []struct {
		prefix string
		match  bool
	}{
		{"::/0", true},               // matches first entry
		{"2001:db8:1::/48", true},    // matches second entry
		{"2001:db8:1:2::/64", false}, // too specific (64 > maxLength 48)
		{"fe80::/10", false},         // different prefix
		{"::1/128", false},           // loopback, not in import list
	}

	for _, tc := range testCases {
		got := matchesPrefixList(mustParsePrefix(tc.prefix), entries)
		if got != tc.match {
			t.Errorf("prefix %s: expected match=%v, got %v", tc.prefix, tc.match, got)
		}
	}
}

func TestOverlapsAny_UEPool(t *testing.T) {
	filter := &RouteFilter{
		RejectPrefixes: []netip.Prefix{
			mustParsePrefix("10.45.0.0/16"),
		},
	}

	testCases := []struct {
		prefix  string
		overlap bool
	}{
		{"10.45.0.0/16", true},    // exact match
		{"10.45.1.0/24", true},    // within UE pool
		{"10.45.0.1/32", true},    // host within UE pool
		{"10.0.0.0/8", false},     // wider prefix — not rejected (kernel LPM handles it)
		{"10.44.0.0/16", false},   // adjacent but not overlapping
		{"192.168.0.0/16", false}, // completely different
		{"0.0.0.0/0", false},      // default route — not rejected (kernel LPM handles it)
	}

	for _, tc := range testCases {
		got := filter.overlapsAny(mustParsePrefix(tc.prefix))
		if got != tc.overlap {
			t.Errorf("prefix %s: expected overlap=%v, got %v", tc.prefix, tc.overlap, got)
		}
	}
}

func TestOverlapsAny_HardcodedRejections(t *testing.T) {
	filter := &RouteFilter{
		RejectPrefixes: BuildRejectPrefixes(nil),
	}

	testCases := []struct {
		prefix  string
		overlap bool
	}{
		{"169.254.0.0/16", true}, // link-local
		{"169.254.1.0/24", true}, // within link-local
		{"224.0.0.0/4", true},    // multicast
		{"224.0.0.1/32", true},   // within multicast
		{"127.0.0.0/8", true},    // loopback
		{"127.0.0.1/32", true},   // within loopback
		{"10.0.0.0/8", false},    // normal prefix
		{"0.0.0.0/0", false},     // default route — not rejected (kernel LPM handles it)
	}

	for _, tc := range testCases {
		got := filter.overlapsAny(mustParsePrefix(tc.prefix))
		if got != tc.overlap {
			t.Errorf("prefix %s: expected overlap=%v, got %v", tc.prefix, tc.overlap, got)
		}
	}
}

func TestBuildRejectPrefixes_IncludesAllSources(t *testing.T) {
	subnets := []netip.Prefix{
		mustParsePrefix("10.45.0.0/16"),
		mustParsePrefix("192.168.1.0/24"),
	}

	prefixes := BuildRejectPrefixes(subnets)

	// Should contain: 3 IPv4 builtins + 3 IPv6 builtins + 2 UE pools
	if len(prefixes) != 8 {
		t.Fatalf("expected 8 reject prefixes, got %d", len(prefixes))
	}

	// Verify the UE pool is included
	filter := &RouteFilter{RejectPrefixes: prefixes}

	if !filter.overlapsAny(mustParsePrefix("10.45.1.0/24")) {
		t.Fatal("expected UE pool subnet to be rejected")
	}

	if !filter.overlapsAny(mustParsePrefix("192.168.1.128/25")) {
		t.Fatal("expected extra subnet to be rejected")
	}
}

func TestBuildRejectPrefixes_Empty(t *testing.T) {
	prefixes := BuildRejectPrefixes(nil)

	// Should still have the 3 IPv4 + 3 IPv6 hard-coded rejections
	if len(prefixes) != 6 {
		t.Fatalf("expected 6 reject prefixes, got %d", len(prefixes))
	}
}

func TestOverlapsAny_IPv6BuiltinRejections(t *testing.T) {
	filter := &RouteFilter{
		RejectPrefixes: BuildRejectPrefixes(nil),
	}

	testCases := []struct {
		prefix  string
		overlap bool
	}{
		{"fe80::/10", true},      // link-local
		{"fe80::1/128", true},    // within link-local
		{"ff00::/8", true},       // multicast
		{"ff02::1/128", true},    // within multicast
		{"::1/128", true},        // loopback
		{"2001:db8::/32", false}, // normal prefix
		{"::/0", false},          // default route — not rejected (kernel LPM handles it)
	}

	for _, tc := range testCases {
		got := filter.overlapsAny(mustParsePrefix(tc.prefix))
		if got != tc.overlap {
			t.Errorf("prefix %s: expected overlap=%v, got %v", tc.prefix, tc.overlap, got)
		}
	}
}

func TestExtractPrefix_AddressFamily(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		family bgppacket.Family
		want   string
	}{
		{"ipv4", "192.0.2.99/24", bgppacket.RF_IPv4_UC, "192.0.2.0/24"},
		{"ipv4_default", "0.0.0.0/0", bgppacket.RF_IPv4_UC, "0.0.0.0/0"},
		{"ipv6", "2001:db8::99/64", bgppacket.RF_IPv6_UC, "2001:db8::/64"},
		{"ipv6_default", "::/0", bgppacket.RF_IPv6_UC, "::/0"},
		{"ipv6_mapped_supernet", "::fffe:0:0/95", bgppacket.RF_IPv6_UC, "::fffe:0:0/95"},
		{"ipv6_translation", "64:ff9b::192.0.2.99/128", bgppacket.RF_IPv6_UC, "64:ff9b::c000:263/128"},
		{"ipv4_in_ipv6", "192.0.2.99/32", bgppacket.RF_IPv6_UC, ""},
		{"ipv6_in_ipv4", "2001:db8::99/128", bgppacket.RF_IPv4_UC, ""},
		{"mapped_host", "::ffff:192.0.2.99/128", bgppacket.RF_IPv6_UC, ""},
		{"mapped_hex", "::ffff:c000:263/128", bgppacket.RF_IPv6_UC, ""},
		{"mapped_default", "::ffff:0:0/96", bgppacket.RF_IPv6_UC, ""},
		{"mapped_half", "::ffff:128.0.0.0/97", bgppacket.RF_IPv6_UC, ""},
		{"mapped_subnet", "::ffff:192.0.2.0/120", bgppacket.RF_IPv6_UC, ""},
		{"mapped_unmasked", "::ffff:192.0.2.99/95", bgppacket.RF_IPv6_UC, ""},
		{"mapped_zero_length", "::ffff:192.0.2.99/0", bgppacket.RF_IPv6_UC, ""},
		{"mapped_in_ipv4", "::ffff:192.0.2.99/32", bgppacket.RF_IPv4_UC, ""},
		{"invalid", "", bgppacket.RF_IPv6_UC, ""},
		{"unsupported_family", "2001:db8::/32", bgppacket.RF_IPv6_MC, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var prefix netip.Prefix
			if tt.prefix != "" {
				prefix = netip.MustParsePrefix(tt.prefix)
			}

			path := &apiutil.Path{
				Family: tt.family,
				Nlri:   &bgppacket.IPAddrPrefix{IPAddrPrefixDefault: bgppacket.IPAddrPrefixDefault{Prefix: prefix}},
			}

			got, ok := extractPrefix(path, tt.family)
			if tt.want == "" {
				if ok || got.IsValid() {
					t.Fatalf("accepted invalid destination: %s", got)
				}

				return
			}

			if !ok || got.String() != tt.want {
				t.Fatalf("got %s, %v; want %s", got, ok, tt.want)
			}

			otherFamily := bgppacket.RF_IPv4_UC
			if tt.family == otherFamily {
				otherFamily = bgppacket.RF_IPv6_UC
			}

			if got, ok := extractPrefix(path, otherFamily); ok || got.IsValid() {
				t.Fatalf("accepted destination from wrong RIB family: %s", got)
			}
		})
	}

	for _, path := range []*apiutil.Path{
		nil,
		{Family: bgppacket.RF_IPv6_UC},
		{Family: bgppacket.RF_IPv6_UC, Nlri: (*bgppacket.IPAddrPrefix)(nil)},
	} {
		if got, ok := extractPrefix(path, bgppacket.RF_IPv6_UC); ok || got.IsValid() {
			t.Fatalf("accepted absent NLRI: %s", got)
		}
	}
}

func TestRouteFilters_RejectMappedDestinations(t *testing.T) {
	entries := []ImportPrefix{
		{Prefix: netip.MustParsePrefix("0.0.0.0/0"), MaxLength: 32},
		{Prefix: netip.MustParsePrefix("::/0"), MaxLength: 128},
	}
	filter := &RouteFilter{}

	for _, prefix := range []netip.Prefix{
		{},
		netip.MustParsePrefix("::ffff:192.0.2.99/128"),
		netip.MustParsePrefix("::ffff:192.0.2.99/32"),
		netip.MustParsePrefix("::ffff:192.0.2.99/0"),
		netip.MustParsePrefix("::ffff:0:0/96"),
	} {
		t.Run(prefix.String(), func(t *testing.T) {
			if !filter.overlapsAny(prefix) {
				t.Error("empty safety filter accepted invalid destination")
			}

			if matchesPrefixList(prefix, entries) {
				t.Error("permit-all import policy accepted invalid destination")
			}
		})
	}

	if matchesPrefixList(netip.MustParsePrefix("2001:db8::/32"), []ImportPrefix{
		{Prefix: netip.MustParsePrefix("::ffff:192.0.2.99/0"), MaxLength: 128},
	}) {
		t.Error("noncanonical mapped import entry permitted a native IPv6 route")
	}
}

type destinationTestKernel struct {
	kernel.Kernel
	replaced []netip.Prefix
	deleted  []netip.Prefix
	managed  []kernel.ManagedRoute
}

func (k *destinationTestKernel) ReplaceRoute(_ context.Context, dst netip.Prefix, _ netip.Addr, _ int, _ kernel.NetworkInterface) error {
	k.replaced = append(k.replaced, dst)

	return nil
}

func (k *destinationTestKernel) DeleteRoute(_ context.Context, dst netip.Prefix, _ netip.Addr, _ int, _ kernel.NetworkInterface) error {
	k.deleted = append(k.deleted, dst)

	return nil
}

func (k *destinationTestKernel) ListManagedRoutes(context.Context, kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return k.managed, nil
}

func (k *destinationTestKernel) ListBGPRoutes(context.Context, kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return nil, nil
}

func (k *destinationTestKernel) ListRoutes(context.Context, kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return nil, nil
}

func (k *destinationTestKernel) DeleteBGPRoute(ctx context.Context, dst netip.Prefix, gw netip.Addr, metric int, ifKey kernel.NetworkInterface) error {
	return k.DeleteRoute(ctx, dst, gw, metric, ifKey)
}

type destinationTestStore []ImportPrefixEntry

func (s destinationTestStore) ListImportPrefixes(context.Context, int) ([]ImportPrefixEntry, error) {
	return s, nil
}

func decodedDestinationPath(t *testing.T, prefix netip.Prefix, gateway netip.Addr) *apiutil.Path {
	t.Helper()

	family := bgppacket.RF_IPv6_UC
	if prefix.Addr().Is4() {
		family = bgppacket.RF_IPv4_UC
	}

	nlri, err := bgppacket.NewIPAddrPrefix(prefix)
	if err != nil {
		t.Fatal(err)
	}

	mp, err := bgppacket.NewPathAttributeMpReachNLRI(family, []bgppacket.PathNLRI{{NLRI: nlri}}, gateway)
	if err != nil {
		t.Fatal(err)
	}

	msg := bgppacket.NewBGPUpdateMessage(nil, []bgppacket.PathAttributeInterface{
		bgppacket.NewPathAttributeOrigin(0),
		bgppacket.NewPathAttributeAsPath([]bgppacket.AsPathParamInterface{
			bgppacket.NewAs4PathParam(bgppacket.BGP_ASPATH_ATTR_TYPE_SEQ, []uint32{65001}),
		}),
		mp,
	}, nil)

	wire, err := msg.Serialize()
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := bgppacket.ParseBGPMessage(wire)
	if err != nil {
		t.Fatal(err)
	}

	update := decoded.Body.(*bgppacket.BGPUpdate)

	valid, err := bgppacket.ValidateUpdateMsg(update, map[bgppacket.Family]bgppacket.BGPAddPathMode{family: bgppacket.BGP_ADD_PATH_NONE}, true, false, false)
	if !valid || err != nil {
		t.Fatalf("UPDATE validation: valid=%v err=%v", valid, err)
	}

	for _, attr := range update.PathAttributes {
		if decodedMP, ok := attr.(*bgppacket.PathAttributeMpReachNLRI); ok {
			got := decodedMP.Value[0].NLRI.(*bgppacket.IPAddrPrefix).Prefix
			if got != prefix.Masked() {
				t.Fatalf("wire changed prefix: got %s want %s", got, prefix.Masked())
			}

			return &apiutil.Path{
				Family:      family,
				Nlri:        decodedMP.Value[0].NLRI,
				Attrs:       update.PathAttributes,
				PeerASN:     65001,
				PeerID:      netip.MustParseAddr("192.0.2.2"),
				PeerAddress: netip.MustParseAddr("192.0.2.2"),
			}
		}
	}

	t.Fatal("decoded UPDATE has no MP_REACH_NLRI")

	return nil
}

func newDestinationTestService(t *testing.T) (*BGPService, *destinationTestKernel) {
	t.Helper()

	k := &destinationTestKernel{}
	b := New(netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1"), zap.NewNop(),
		WithKernel(k),
		WithStaticRouteStore(&routeLimitStaticStore{}),
		WithImportPrefixStore(destinationTestStore{{Prefix: "::/0", MaxLength: 128}}),
		WithRouteFilter(&RouteFilter{
			RejectPrefixes: BuildRejectPrefixes([]netip.Prefix{
				netip.MustParsePrefix("192.0.2.0/24"),
				netip.MustParsePrefix("10.45.0.0/16"),
				netip.MustParsePrefix("198.51.100.1/32"),
			}),
		}),
	)
	b.running = true
	b.peers = []BGPPeer{{ID: 1, Address: "192.0.2.2", RemoteAS: 65001}}
	owned := netip.MustParsePrefix("198.51.100.9/32")
	b.paths[owned.String()] = ownedPath{prefix: owned, owner: "test"}

	s := gobgp.NewBgpServer()
	go s.Serve()

	t.Cleanup(s.Stop)

	if err := s.StartBgp(t.Context(), &api.StartBgpRequest{Global: &api.Global{
		Asn:        65000,
		RouterId:   "192.0.2.1",
		ListenPort: -1,
		Families:   []uint32{uint32(bgppacket.RF_IPv4_UC), uint32(bgppacket.RF_IPv6_UC)},
	}}); err != nil {
		t.Fatal(err)
	}

	b.server = s

	return b, k
}

func TestRouteLearning_RejectsMappedDestinations(t *testing.T) {
	cases := []struct {
		name      string
		prefix    string
		allowIPv4 bool
		want      int
	}{
		{"mapped_connected_host", "::ffff:192.0.2.99/128", false, 0},
		{"mapped_connected_subnet", "::ffff:192.0.2.128/121", false, 0},
		{"mapped_ue_pool", "::ffff:10.45.0.99/128", false, 0},
		{"mapped_n3", "::ffff:198.51.100.1/128", false, 0},
		{"mapped_owned_only", "::ffff:198.51.100.9/128", false, 0},
		{"mapped_loopback", "::ffff:127.0.0.2/128", false, 0},
		{"mapped_link_local", "::ffff:169.254.1.2/128", false, 0},
		{"mapped_multicast", "::ffff:224.0.0.1/128", false, 0},
		{"mapped_default", "::ffff:0.0.0.0/96", false, 0},
		{"mapped_half", "::ffff:128.0.0.0/97", false, 0},
		{"mapped_with_ipv4_permission", "::ffff:203.0.113.99/128", true, 0},
		{"native_ipv4_denied", "203.0.113.99/32", false, 0},
		{"native_ipv4_allowed", "203.0.113.99/32", true, 1},
		{"native_ipv4_default", "0.0.0.0/0", true, 1},
		{"native_owned", "198.51.100.9/32", true, 0},
		{"native_ipv6_allowed", "2001:db8:1::99/128", false, 1},
		{"native_ipv6_default", "::/0", false, 1},
	}

	for _, mode := range []string{"sync", "replay"} {
		for _, gateway := range []string{"2001:db8::2", "::ffff:192.0.2.2"} {
			for _, tc := range cases {
				t.Run(mode+"/"+gateway+"/"+tc.name, func(t *testing.T) {
					b, k := newDestinationTestService(t)
					if tc.allowIPv4 {
						b.importStore = destinationTestStore{
							{Prefix: "::/0", MaxLength: 128},
							{Prefix: "0.0.0.0/0", MaxLength: 32},
						}
					}

					prefix := netip.MustParsePrefix(tc.prefix)
					path := decodedDestinationPath(t, prefix, netip.MustParseAddr(gateway))

					if _, err := b.server.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{path}}); err != nil {
						t.Fatal(err)
					}

					if mode == "sync" {
						b.syncRoutes(t.Context())
					} else {
						b.mu.Lock()
						b.replayGlobalRIB(t.Context(), b.peers)
						b.mu.Unlock()
					}

					if len(k.replaced) != tc.want || len(b.GetLearnedRoutes()) != tc.want || b.CountLearnedRoutesByPeer("192.0.2.2") != tc.want {
						t.Fatalf("expected %d installed and learned routes; got installed=%v learned=%v", tc.want, k.replaced, b.GetLearnedRoutes())
					}

					if tc.want == 1 && k.replaced[0] != prefix {
						t.Fatalf("destination changed: got %s want %s", k.replaced[0], prefix)
					}
				})
			}
		}
	}
}

func TestRouteLearning_RemovesMappedState(t *testing.T) {
	for _, mode := range []string{"sync", "reconfigure", "filter_update", "stop", "peer_removal"} {
		t.Run(mode, func(t *testing.T) {
			b, k := newDestinationTestService(t)
			prefix := netip.MustParsePrefix("::ffff:192.0.2.99/128")
			path := decodedDestinationPath(t, prefix, netip.MustParseAddr("2001:db8::2"))

			if _, err := b.server.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{path}}); err != nil {
				t.Fatal(err)
			}

			b.learnedRoutes[prefix.String()] = learnedRoute{
				prefix: prefix, gateway: netip.MustParseAddr("2001:db8::2"), peer: "192.0.2.2",
			}
			b.filter = &RouteFilter{}

			switch mode {
			case "sync":
				b.syncRoutes(t.Context())
			case "reconfigure":
				b.mu.Lock()
				b.reEvaluateLearnedRoutes(t.Context(), b.peers)
				b.replayGlobalRIB(t.Context(), b.peers)
				b.mu.Unlock()
			case "filter_update":
				b.UpdateFilter(t.Context(), b.filter)
			case "stop":
				b.removeAllLearnedRoutes(t.Context())
			case "peer_removal":
				b.removeLearnedRoutesForPeer(t.Context(), "192.0.2.2")
			}

			if len(k.deleted) != 1 || k.deleted[0] != prefix || len(b.GetLearnedRoutes()) != 0 || len(k.replaced) != 0 {
				t.Fatalf("mapped state survived or was reinstalled: deleted=%v learned=%v replaced=%v", k.deleted, b.GetLearnedRoutes(), k.replaced)
			}
		})
	}
}

func TestLoadImportPrefixes_RejectsMappedEntries(t *testing.T) {
	b, _ := newDestinationTestService(t)
	b.importStore = destinationTestStore{
		{Prefix: "::ffff:0:0/96", MaxLength: 128},
		{Prefix: "::ffff:192.0.2.99/0", MaxLength: 128},
		{Prefix: "::ffff:c000:263/128", MaxLength: 128},
		{Prefix: "::/0", MaxLength: 128},
		{Prefix: "192.0.2.99/24", MaxLength: 32},
	}

	entries, err := b.loadImportPrefixes(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 2 || entries[0].Prefix.String() != "::/0" || entries[1].Prefix.String() != "192.0.2.0/24" {
		t.Fatalf("unexpected import entries: %+v", entries)
	}
}

func TestCleanStaleRoutes_PreviouslyMappedDestinations(t *testing.T) {
	b, k := newDestinationTestService(t)
	prefix := netip.MustParsePrefix("192.0.2.99/32")
	k.managed = []kernel.ManagedRoute{
		{Destination: prefix, Gateway: netip.MustParseAddr("2001:db8::2"), Priority: RouteMetric},
		{Destination: netip.MustParsePrefix("192.0.2.0/24"), Priority: 100},
	}

	if err := b.cleanStaleRoutes(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(k.deleted) != 1 || k.deleted[0] != prefix {
		t.Fatalf("unexpected stale route deletions: %v", k.deleted)
	}
}
