// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package kernel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"testing"

	"github.com/ellanetworks/core/internal/netutil"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func TestGwOrVia_SameFamily(t *testing.T) {
	// IPv4 dst + IPv4 gw → Gw set, Via nil
	v4 := netip.MustParseAddr("192.168.1.1")
	p4 := netip.MustParsePrefix("10.0.0.0/24")

	gw, via := gwOrVia(p4, v4)
	if gw == nil {
		t.Fatal("expected non-nil Gw for matching families")
	}

	if via != nil {
		t.Error("expected nil Via for matching families")
	}

	// IPv6 dst + IPv6 gw → Gw set, Via nil
	v6 := netip.MustParseAddr("2001:db8::1")
	p6 := netip.MustParsePrefix("2001:db8::/32")

	gw, via = gwOrVia(p6, v6)
	if gw == nil {
		t.Fatal("expected non-nil Gw for matching families")
	}

	if via != nil {
		t.Error("expected nil Via for matching families")
	}
}

func TestGwOrVia_MixedFamily(t *testing.T) {
	// IPv4 dst + IPv6 gw → Gw nil, Via with FAMILY_V6
	v6 := netip.MustParseAddr("2001:db8::1")
	p4 := netip.MustParsePrefix("10.0.0.0/24")

	gw, via := gwOrVia(p4, v6)
	if gw != nil {
		t.Error("expected nil Gw for mismatched families")
	}

	if via == nil {
		t.Fatal("expected non-nil Via for mismatched families")
	}

	if via.AddrFamily != netlink.FAMILY_V6 {
		t.Errorf("expected FAMILY_V6, got %d", via.AddrFamily)
	}

	if len(via.Addr) != 16 {
		t.Errorf("expected 16-byte address, got %d", len(via.Addr))
	}

	// IPv6 dst + IPv4 gw → Gw nil, Via with FAMILY_V4
	v4 := netip.MustParseAddr("192.168.1.1")
	p6 := netip.MustParsePrefix("2001:db8::/32")

	gw, via = gwOrVia(p6, v4)
	if gw != nil {
		t.Error("expected nil Gw for mismatched families")
	}

	if via == nil {
		t.Fatal("expected non-nil Via for mismatched families")
	}

	if via.AddrFamily != netlink.FAMILY_V4 {
		t.Errorf("expected FAMILY_V4, got %d", via.AddrFamily)
	}

	if len(via.Addr) != 4 {
		t.Errorf("expected 4-byte address, got %d", len(via.Addr))
	}
}

func TestGwOrVia_Invalid(t *testing.T) {
	p4 := netip.MustParsePrefix("10.0.0.0/24")

	gw, via := gwOrVia(p4, netip.Addr{})
	if gw != nil {
		t.Error("expected nil Gw for invalid address")
	}

	if via != nil {
		t.Error("expected nil Via for invalid address")
	}
}

func TestPrefixToIPNet(t *testing.T) {
	p := netip.MustParsePrefix("10.0.0.0/24")

	ipNet := prefixToIPNet(p)
	if ipNet.String() != "10.0.0.0/24" {
		t.Errorf("got %q, want %q", ipNet.String(), "10.0.0.0/24")
	}

	p6 := netip.MustParsePrefix("2001:db8::/32")

	ipNet = prefixToIPNet(p6)
	if ipNet.String() != "2001:db8::/32" {
		t.Errorf("got %q, want %q", ipNet.String(), "2001:db8::/32")
	}

	// /0 prefix
	zero := netip.MustParsePrefix("0.0.0.0/0")

	ipNet = prefixToIPNet(zero)
	if ipNet.String() != "0.0.0.0/0" {
		t.Errorf("got %q, want %q", ipNet.String(), "0.0.0.0/0")
	}
}

func TestPrefixFromIPNet_V4Default(t *testing.T) {
	tests := []struct {
		name  string
		ipNet *net.IPNet
		want  string
	}{
		{
			name:  "v4 default as netlink synthesises it",
			ipNet: &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
			want:  "0.0.0.0/0",
		},
		{
			name:  "v6 default",
			ipNet: &net.IPNet{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
			want:  "::/0",
		},
		{
			name:  "non-default v4 via RTA_DST, 4-byte",
			ipNet: &net.IPNet{IP: net.IP{10, 0, 0, 0}, Mask: net.CIDRMask(8, 32)},
			want:  "10.0.0.0/8",
		},
		{
			name:  "v4-mapped with a v6-relative prefix length",
			ipNet: &net.IPNet{IP: net.IPv4(10, 0, 0, 0), Mask: net.CIDRMask(104, 128)},
			want:  "10.0.0.0/8",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := prefixFromIPNet(tt.ipNet)
			if !ok {
				t.Fatalf("prefixFromIPNet(%v) returned !ok", tt.ipNet)
			}

			if got.String() != tt.want {
				t.Errorf("got %q, want %q", got.String(), tt.want)
			}

			if got.Addr().Is4In6() {
				t.Errorf("got an IPv4-mapped address: %q", got.String())
			}
		})
	}
}

func TestPrefixFromIPNet_RejectsAbsentMask(t *testing.T) {
	if p, ok := prefixFromIPNet(&net.IPNet{IP: net.IP{10, 0, 0, 1}}); ok {
		t.Errorf("expected !ok for absent mask, got %q", p.String())
	}
}

func TestAddrFromNetIP_Unmaps(t *testing.T) {
	got, ok := addrFromNetIP(net.IPv4(10, 0, 20, 129))
	if !ok {
		t.Fatal("addrFromNetIP returned !ok")
	}

	if !got.Is4() || got.String() != "10.0.20.129" {
		t.Errorf("got %q (Is4=%v), want 10.0.20.129 (Is4=true)", got.String(), got.Is4())
	}
}

func TestPrefixToIPNet_V4Mapped(t *testing.T) {
	p := netip.PrefixFrom(netip.MustParseAddr("::ffff:0.0.0.0"), 0)

	ipNet := prefixToIPNet(p)
	if len(ipNet.IP) != net.IPv4len {
		t.Errorf("got a %d-byte IP, want %d", len(ipNet.IP), net.IPv4len)
	}

	if len(ipNet.Mask) != net.IPv4len {
		t.Errorf("got a %d-byte mask, want %d", len(ipNet.Mask), net.IPv4len)
	}

	if ipNet.String() != "0.0.0.0/0" {
		t.Errorf("got %q, want %q", ipNet.String(), "0.0.0.0/0")
	}
}

func TestGwOrVia_V4MappedDestination(t *testing.T) {
	p := netip.PrefixFrom(netip.MustParseAddr("::ffff:0.0.0.0"), 0)

	gw, via := gwOrVia(p, netip.MustParseAddr("10.0.20.129"))
	if via != nil {
		t.Errorf("expected nil Via for an IPv4-mapped dst with an IPv4 gw, got %+v", via)
	}

	if gw == nil {
		t.Fatal("expected non-nil Gw")
	}

	if len(gw) != net.IPv4len {
		t.Errorf("got a %d-byte Gw, want %d", len(gw), net.IPv4len)
	}
}

func TestEnsureGatewaysSeedsVRFTableRoutes(t *testing.T) {
	upVRF := &netlink.Vrf{LinkAttrs: netlink.LinkAttrs{Name: "up-vrf", Index: 10}, Table: 1001}
	n6 := &netlink.Device{LinkAttrs: netlink.LinkAttrs{Name: "n6", Index: 6, MasterIndex: 10}}
	gw := net.ParseIP("10.6.0.3")

	oldByName, oldByIndex, oldListFiltered, oldNeighSet, oldNeighGet := kernelLinkByName, netutil.LinkByIndex, kernelRouteListFiltered, neighSet, neighGet

	t.Cleanup(func() {
		kernelLinkByName, netutil.LinkByIndex, kernelRouteListFiltered, neighSet, neighGet = oldByName, oldByIndex, oldListFiltered, oldNeighSet, oldNeighGet
	})

	neighGet = func(int, net.IP) (*netlink.Neigh, error) { return nil, nil }

	kernelLinkByName = func(name string) (netlink.Link, error) {
		if name == "n6" {
			return n6, nil
		}

		return nil, errors.New("not found: " + name)
	}

	netutil.LinkByIndex = func(index int) (netlink.Link, error) {
		if index == 10 {
			return upVRF, nil
		}

		return nil, errors.New("no such index")
	}

	var gotTable int

	var gotFilter uint64

	kernelRouteListFiltered = func(family int, filter *netlink.Route, filterMask uint64) ([]netlink.Route, error) {
		gotTable = filter.Table
		gotFilter = filterMask

		return []netlink.Route{{LinkIndex: 6, Gw: gw, Table: filter.Table}}, nil
	}

	var seeded []netlink.Neigh

	neighSet = func(n *netlink.Neigh) error {
		seeded = append(seeded, *n)
		return nil
	}

	rk := NewRealKernel("n3", "n6")

	if err := rk.EnsureGatewaysOnInterfaceInNeighTable(context.Background(), N6); err != nil {
		t.Fatalf("EnsureGatewaysOnInterfaceInNeighTable: %v", err)
	}

	if gotTable != 1001 {
		t.Errorf("route listing used table %d, want 1001 (the interface's VRF table)", gotTable)
	}

	if gotFilter&netlink.RT_FILTER_TABLE == 0 {
		t.Errorf("route listing filter mask %#x missing RT_FILTER_TABLE", gotFilter)
	}

	if len(seeded) != 2 || seeded[0].LinkIndex != 6 || !seeded[0].IP.Equal(gw) {
		t.Errorf("expected gateway %s seeded on link 6 for both address families, got %+v", gw, seeded)
	}
}

func TestRouteOperationsUseVRFTable(t *testing.T) {
	upVRF := &netlink.Vrf{LinkAttrs: netlink.LinkAttrs{Name: "up-vrf", Index: 10}, Table: 1001}
	n6 := &netlink.Device{LinkAttrs: netlink.LinkAttrs{Name: "n6", Index: 6, MasterIndex: 10}}

	oldByName, oldByIndex := kernelLinkByName, netutil.LinkByIndex
	oldAdd, oldDel, oldReplace, oldListFiltered, oldNeighSet, oldNeighGet := kernelRouteAdd, kernelRouteDel, kernelRouteReplace, kernelRouteListFiltered, neighSet, neighGet

	t.Cleanup(func() {
		kernelLinkByName, netutil.LinkByIndex = oldByName, oldByIndex
		kernelRouteAdd, kernelRouteDel, kernelRouteReplace, kernelRouteListFiltered, neighSet, neighGet = oldAdd, oldDel, oldReplace, oldListFiltered, oldNeighSet, oldNeighGet
	})

	neighGet = func(int, net.IP) (*netlink.Neigh, error) { return nil, nil }

	kernelLinkByName = func(name string) (netlink.Link, error) {
		if name == "n6" {
			return n6, nil
		}

		return nil, errors.New("not found: " + name)
	}

	netutil.LinkByIndex = func(index int) (netlink.Link, error) {
		if index == 10 {
			return upVRF, nil
		}

		return nil, errors.New("no such index")
	}

	tables := map[string]int{}

	kernelRouteAdd = func(route *netlink.Route) error {
		tables["add"] = route.Table
		return nil
	}

	kernelRouteDel = func(route *netlink.Route) error {
		tables["del"] = route.Table
		return nil
	}

	kernelRouteReplace = func(route *netlink.Route) error {
		tables["replace"] = route.Table
		return nil
	}

	kernelRouteListFiltered = func(family int, filter *netlink.Route, filterMask uint64) ([]netlink.Route, error) {
		tables["list"] = filter.Table
		return nil, nil
	}

	neighSet = func(n *netlink.Neigh) error {
		return nil
	}

	rk := NewRealKernel("n3", "n6")
	dst := netip.MustParsePrefix("10.45.0.0/22")
	gw := netip.MustParseAddr("10.6.0.3")

	if err := rk.CreateRoute(context.Background(), dst, gw, 100, N6); err != nil {
		t.Fatalf("CreateRoute: %v", err)
	}

	if err := rk.DeleteRoute(context.Background(), dst, gw, 100, N6); err != nil {
		t.Fatalf("DeleteRoute: %v", err)
	}

	if err := rk.ReplaceRoute(context.Background(), dst, gw, 100, N6); err != nil {
		t.Fatalf("ReplaceRoute: %v", err)
	}

	if _, err := rk.ListManagedRoutes(context.Background(), N6); err != nil {
		t.Fatalf("ListManagedRoutes: %v", err)
	}

	for _, op := range []string{"add", "del", "replace", "list"} {
		if tables[op] != 1001 {
			t.Errorf("%s used table %d, want 1001 (the interface's VRF table)", op, tables[op])
		}
	}
}

type routeOperationRecorder struct {
	routes      []netlink.Route
	linkLookups int
}

func recordRouteOperations(t *testing.T) *routeOperationRecorder {
	t.Helper()

	oldLink, oldAdd, oldReplace, oldDelete, oldList := kernelLinkByName, kernelRouteAdd, kernelRouteReplace, kernelRouteDel, kernelRouteListFiltered
	oldNeighGet, oldNeighSet := neighGet, neighSet

	t.Cleanup(func() {
		kernelLinkByName, kernelRouteAdd, kernelRouteReplace, kernelRouteDel, kernelRouteListFiltered = oldLink, oldAdd, oldReplace, oldDelete, oldList
		neighGet, neighSet = oldNeighGet, oldNeighSet
	})

	recorder := &routeOperationRecorder{}
	kernelLinkByName = func(name string) (netlink.Link, error) {
		recorder.linkLookups++

		return &netlink.Device{LinkAttrs: netlink.LinkAttrs{Name: name, Index: 6}}, nil
	}
	record := func(route *netlink.Route) error {
		recorder.routes = append(recorder.routes, *route)

		return nil
	}
	kernelRouteAdd = record
	kernelRouteReplace = record
	kernelRouteDel = record
	kernelRouteListFiltered = func(int, *netlink.Route, uint64) ([]netlink.Route, error) { return nil, nil }
	neighGet = func(int, net.IP) (*netlink.Neigh, error) { return nil, nil }
	neighSet = func(*netlink.Neigh) error { return nil }

	return recorder
}

func TestReplaceRouteNeighbourFailureLeavesRouteUntouched(t *testing.T) {
	recorder := recordRouteOperations(t)
	rk := NewRealKernel("n3", "n6")
	wantErr := errors.New("neighbour setup failed")

	for _, test := range []struct {
		destination string
		gateway     string
	}{
		{destination: "10.45.0.0/24", gateway: "192.0.2.2"},
		{destination: "10.45.0.0/24", gateway: "2001:db8::2"},
	} {
		t.Run(test.gateway, func(t *testing.T) {
			recorder.routes = nil
			neighSet = func(*netlink.Neigh) error { return wantErr }

			dst := netip.MustParsePrefix(test.destination)
			gw := netip.MustParseAddr(test.gateway)

			if err := rk.ReplaceRoute(t.Context(), dst, gw, 200, N6); !errors.Is(err, wantErr) {
				t.Fatalf("replace error = %v, want %v", err, wantErr)
			}

			if len(recorder.routes) != 0 {
				t.Fatalf("neighbour failure still replaced the route: %v", recorder.routes)
			}

			neighSet = func(*netlink.Neigh) error { return nil }

			if err := rk.ReplaceRoute(t.Context(), dst, gw, 200, N6); err != nil {
				t.Fatal(err)
			}

			if len(recorder.routes) != 1 {
				t.Fatalf("retry replaced %d routes, want 1", len(recorder.routes))
			}
		})
	}
}

func TestReplaceBGPRouteDoesNotReplaceOtherOwners(t *testing.T) {
	recorder := recordRouteOperations(t)
	rk := NewRealKernel("n3", "n6")
	reserved := netip.MustParsePrefix("10.45.0.0/24")

	for _, protocol := range []netlink.RouteProtocol{rtProtoElla, netlink.RouteProtocol(4)} {
		t.Run(fmt.Sprint(protocol), func(t *testing.T) {
			recorder.routes = nil
			kernelRouteListFiltered = func(family int, _ *netlink.Route, _ uint64) ([]netlink.Route, error) {
				if family != unix.AF_INET {
					return nil, nil
				}

				return []netlink.Route{{Dst: prefixToIPNet(reserved), Priority: 200, Protocol: protocol}}, nil
			}

			err := rk.ReplaceRoute(t.Context(), reserved, netip.MustParseAddr("192.0.2.2"), 200, N6)
			if !errors.Is(err, ErrRouteConflict) || len(recorder.routes) != 0 {
				t.Fatalf("replaced a route owned by protocol %d: error=%v writes=%v", protocol, err, recorder.routes)
			}

			if err := rk.ReplaceRoute(t.Context(), reserved, netip.MustParseAddr("192.0.2.2"), 201, N6); err != nil {
				t.Fatal(err)
			}

			if len(recorder.routes) != 1 || recorder.routes[0].Protocol != rtProtoEllaBGP {
				t.Fatalf("BGP route was not installed with its own protocol: %v", recorder.routes)
			}
		})
	}
}

func TestListRoutesIncludesDefaultRoutesAndFiltersOwnership(t *testing.T) {
	recordRouteOperations(t)

	rk := NewRealKernel("n3", "n6")
	kernelRouteListFiltered = func(family int, filter *netlink.Route, mask uint64) ([]netlink.Route, error) {
		if family != unix.AF_INET || filter.Table != 254 {
			return nil, nil
		}

		all := []netlink.Route{
			{Family: unix.AF_INET, Dst: nil, Protocol: rtProtoElla, Priority: 200, Table: 254, LinkIndex: 6},
			{Family: unix.AF_INET, Dst: prefixToIPNet(netip.MustParsePrefix("10.46.0.0/24")), Protocol: rtProtoEllaBGP, Priority: 200, Table: 254, LinkIndex: 6},
			{Family: unix.AF_INET, Dst: prefixToIPNet(netip.MustParsePrefix("10.47.0.0/24")), Protocol: netlink.RouteProtocol(4), Priority: 200, Table: 254, LinkIndex: 7},
		}

		var out []netlink.Route

		for _, route := range all {
			if mask&netlink.RT_FILTER_PROTOCOL != 0 && route.Protocol != filter.Protocol {
				continue
			}

			if mask&netlink.RT_FILTER_OIF != 0 && route.LinkIndex != filter.LinkIndex {
				continue
			}

			out = append(out, route)
		}

		return out, nil
	}

	legacy, err := rk.ListManagedRoutes(t.Context(), N6)
	if err != nil || len(legacy) != 1 || legacy[0].Destination.String() != "0.0.0.0/0" {
		t.Fatalf("legacy routes = %v, error = %v", legacy, err)
	}

	bgpRoutes, err := rk.ListBGPRoutes(t.Context(), N6)
	if err != nil || len(bgpRoutes) != 1 || bgpRoutes[0].Destination.String() != "10.46.0.0/24" {
		t.Fatalf("BGP routes = %v, error = %v", bgpRoutes, err)
	}

	all, err := rk.ListRoutes(t.Context(), N6)
	if err != nil || len(all) != 3 {
		t.Fatalf("all routes in table = %v, error = %v", all, err)
	}
}

func TestRouteExistsRequiresMatchingMetric(t *testing.T) {
	recordRouteOperations(t)

	rk := NewRealKernel("n3", "n6")
	prefix := netip.MustParsePrefix("10.45.0.0/24")
	gw := netip.MustParseAddr("192.0.2.2")
	kernelRouteListFiltered = func(family int, _ *netlink.Route, _ uint64) ([]netlink.Route, error) {
		if family != unix.AF_INET {
			return nil, nil
		}

		return []netlink.Route{{Dst: prefixToIPNet(prefix), Gw: net.IP(gw.AsSlice()), Priority: 100, Protocol: rtProtoElla}}, nil
	}

	if exists, err := rk.RouteExists(t.Context(), prefix, gw, 200, N6); err != nil || exists {
		t.Fatalf("metric-200 route exists = %t, error = %v; only metric 100 was installed", exists, err)
	}

	if exists, err := rk.RouteExists(t.Context(), prefix, gw, 100, N6); err != nil || !exists {
		t.Fatalf("metric-100 route exists = %t, error = %v", exists, err)
	}
}

func TestRouteWrites_RejectMappedDestinations(t *testing.T) {
	recorder := recordRouteOperations(t)
	rk := NewRealKernel("n3", "n6")

	for _, operation := range []struct {
		name string
		call func(context.Context, netip.Prefix, netip.Addr, int, NetworkInterface) error
	}{
		{"create", rk.CreateRoute},
		{"replace", rk.ReplaceRoute},
	} {
		for _, prefix := range []netip.Prefix{
			{},
			netip.MustParsePrefix("::ffff:192.0.2.99/128"),
			netip.MustParsePrefix("::ffff:c000:263/128"),
			netip.MustParsePrefix("::ffff:192.0.2.0/120"),
			netip.MustParsePrefix("::ffff:128.0.0.0/97"),
			netip.MustParsePrefix("::ffff:0:0/96"),
			netip.MustParsePrefix("::ffff:192.0.2.99/95"),
			netip.MustParsePrefix("::ffff:192.0.2.99/32"),
			netip.MustParsePrefix("::ffff:192.0.2.99/0"),
		} {
			for _, gateway := range []string{"192.0.2.2", "2001:db8::2"} {
				t.Run(operation.name+"/"+prefix.String()+"/"+gateway, func(t *testing.T) {
					if err := operation.call(t.Context(), prefix, netip.MustParseAddr(gateway), 200, N6); err == nil {
						t.Error("expected invalid route destination to be rejected")
					}

					if len(recorder.routes) != 0 || recorder.linkLookups != 0 {
						t.Fatalf("invalid destination reached netlink: routes=%v lookups=%d", recorder.routes, recorder.linkLookups)
					}
				})
			}
		}
	}
}

func TestRouteWrites_PreserveDestinationFamily(t *testing.T) {
	recorder := recordRouteOperations(t)
	rk := NewRealKernel("n3", "n6")

	for _, operation := range []struct {
		name     string
		protocol netlink.RouteProtocol
		call     func(context.Context, netip.Prefix, netip.Addr, int, NetworkInterface) error
	}{
		{"create", rtProtoElla, rk.CreateRoute},
		{"replace", rtProtoEllaBGP, rk.ReplaceRoute},
	} {
		for _, cidr := range []string{"192.0.2.99/24", "0.0.0.0/0", "2001:db8::99/64", "::/0", "64:ff9b::192.0.2.99/128"} {
			for _, gateway := range []string{"192.0.2.2", "::ffff:192.0.2.2", "2001:db8::2"} {
				t.Run(operation.name+"/"+cidr+"/"+gateway, func(t *testing.T) {
					recorder.routes = nil
					prefix := netip.MustParsePrefix(cidr)
					nextHop := netip.MustParseAddr(gateway)

					if err := operation.call(t.Context(), prefix, nextHop, 200, N6); err != nil {
						t.Fatal(err)
					}

					if len(recorder.routes) != 1 {
						t.Fatalf("expected one netlink write, got %d", len(recorder.routes))
					}

					route := recorder.routes[0]

					bits, width := route.Dst.Mask.Size()
					if route.Dst.String() != prefix.Masked().String() || bits != prefix.Bits() || width != prefix.Addr().BitLen() || len(route.Dst.IP)*8 != width {
						t.Fatalf("destination family or prefix changed: input=%s output=%v", prefix, route.Dst)
					}

					if route.Priority != 200 || route.Protocol != operation.protocol || route.LinkIndex != 6 {
						t.Fatalf("unexpected route ownership: %+v", route)
					}

					if prefix.Addr().Is4() == nextHop.Unmap().Is4() {
						if route.Via != nil || !route.Gw.Equal(net.IP(nextHop.Unmap().AsSlice())) {
							t.Fatalf("unexpected same-family gateway: %+v", route)
						}
					} else {
						via, ok := route.Via.(*netlink.Via)
						if !ok || route.Gw != nil || !via.Addr.Equal(net.IP(nextHop.Unmap().AsSlice())) {
							t.Fatalf("unexpected cross-family gateway: %+v", route)
						}

						family := netlink.FAMILY_V6
						if nextHop.Unmap().Is4() {
							family = netlink.FAMILY_V4
						}

						if via.AddrFamily != family {
							t.Fatalf("gateway family = %d, want %d", via.AddrFamily, family)
						}
					}
				})
			}
		}
	}
}

func TestDeleteRoute_PreviouslyMappedDestination(t *testing.T) {
	recorder := recordRouteOperations(t)
	rk := NewRealKernel("n3", "n6")

	for _, cidr := range []string{"::ffff:192.0.2.99/128", "::ffff:0:0/96"} {
		t.Run(cidr, func(t *testing.T) {
			recorder.routes = nil
			prefix := netip.MustParsePrefix(cidr)

			if err := rk.DeleteRoute(t.Context(), prefix, netip.MustParseAddr("192.0.2.2"), 200, N6); err != nil {
				t.Fatal(err)
			}

			if len(recorder.routes) != 1 {
				t.Fatalf("expected one netlink deletion, got %d", len(recorder.routes))
			}

			route := recorder.routes[0]
			if route.Dst.String() != UnmapPrefix(prefix).String() || len(route.Dst.IP) != net.IPv4len || route.Protocol != rtProtoElla || route.Priority != 200 {
				t.Fatalf("could not clean up previously mapped IPv4 route: %+v", route)
			}
		})
	}
}
