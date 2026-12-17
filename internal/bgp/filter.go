// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"fmt"
	"net"
	"net/netip"
)

var listInterfaceAddrs = func(name string) ([]net.Addr, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}

	return iface.Addrs()
}

// RouteFilter holds hard-coded safety rejection prefixes.
// Any received route that overlaps with a reject prefix is dropped
// before per-peer prefix list evaluation.
type RouteFilter struct {
	RejectPrefixes []netip.Prefix
}

// ImportPrefix represents a single import prefix list entry for a peer.
type ImportPrefix struct {
	Prefix    netip.Prefix
	MaxLength int
}

func validRoutePrefix(prefix netip.Prefix) bool {
	return prefix.IsValid() && !prefix.Addr().Is4In6()
}

// overlapsAny returns true if route is the same as, or more specific than,
// any entry in the reject list. A broad route (e.g. 0.0.0.0/0) is NOT
// rejected just because it contains a reject prefix — the kernel's
// longest-prefix-match ensures traffic for reject prefixes still uses
// more-specific local routes.
func (f *RouteFilter) overlapsAny(route netip.Prefix) bool {
	if !validRoutePrefix(route) {
		return true
	}

	routeBits := route.Bits()

	for _, reject := range f.RejectPrefixes {
		rejectBits := reject.Bits()

		// Route falls within (or equals) a reject prefix:
		// the reject prefix contains the route's address
		// and the route is at least as specific.
		if reject.Contains(route.Addr()) && routeBits >= rejectBits {
			return true
		}
	}

	return false
}

// matchesPrefixList returns true if route matches any entry in the import prefix list.
// A route matches an entry when:
//   - The route's network address is contained within the entry's prefix
//   - The route's mask length is >= the entry's prefix length (route is same or more specific)
//   - The route's mask length is <= the entry's maxLength
//
// An empty entries list means "accept nothing".
func matchesPrefixList(route netip.Prefix, entries []ImportPrefix) bool {
	if !validRoutePrefix(route) {
		return false
	}

	routeBits := route.Bits()

	for _, e := range entries {
		if !validRoutePrefix(e.Prefix) {
			continue
		}

		entryBits := e.Prefix.Bits()

		if e.Prefix.Contains(route.Addr()) && routeBits >= entryBits && routeBits <= e.MaxLength {
			return true
		}
	}

	return false
}

// BuildRejectPrefixes constructs the safety rejection list by prepending
// hard-coded prefixes (link-local, multicast, loopback) to the caller-supplied
// subnets (UE IP pools, interface addresses). These are always enforced
// regardless of per-peer prefix list configuration.
func BuildRejectPrefixes(subnets []netip.Prefix) []netip.Prefix {
	hardCoded := []string{
		"169.254.0.0/16", // IPv4 link-local
		"224.0.0.0/4",    // IPv4 multicast
		"127.0.0.0/8",    // IPv4 loopback
		"fe80::/10",      // IPv6 link-local
		"ff00::/8",       // IPv6 multicast
		"::1/128",        // IPv6 loopback
	}

	var prefixes []netip.Prefix

	for _, cidr := range hardCoded {
		p, err := netip.ParsePrefix(cidr)
		if err != nil {
			continue
		}

		prefixes = append(prefixes, p)
	}

	prefixes = append(prefixes, subnets...)

	return prefixes
}

// BuildRouteFilter constructs a RouteFilter from UE IP pool subnets and
// network interface configuration. This is the single source of truth for
// filter construction — used at startup and when data networks change.
//
// Parameters:
//   - uePools: UE IP pool CIDRs from all data networks
//   - n3Addr: N3 interface IP address (added as /32 for IPv4, /128 for IPv6), may be invalid
//   - n6IfName: N6 interface name (its IPv4 and IPv6 subnets are added)
func BuildRouteFilter(uePools []netip.Prefix, n3Addr netip.Addr, n6IfName string) (*RouteFilter, error) {
	n6Subnets, err := InterfaceSubnets(n6IfName)
	if err != nil {
		return nil, err
	}

	var subnets []netip.Prefix

	subnets = append(subnets, uePools...)

	if n3Addr.IsValid() {
		subnets = append(subnets, netip.PrefixFrom(n3Addr, prefixLenFor(n3Addr)))
	}

	subnets = append(subnets, n6Subnets...)

	return &RouteFilter{RejectPrefixes: BuildRejectPrefixes(subnets)}, nil
}

func InterfaceSubnets(ifName string) ([]netip.Prefix, error) {
	if ifName == "" {
		return nil, nil
	}

	addrs, err := listInterfaceAddrs(ifName)
	if err != nil {
		return nil, fmt.Errorf("list addresses on %s: %w", ifName, err)
	}

	subnets := make([]netip.Prefix, 0, len(addrs))
	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			return nil, fmt.Errorf("parse address %s on %s: %w", addr, ifName, err)
		}

		subnets = append(subnets, prefix.Masked())
	}

	return subnets, nil
}

// prefixLenFor returns the appropriate prefix length for an address:
// 32 for IPv4, 128 for IPv6.
func prefixLenFor(addr netip.Addr) int {
	if addr.Is4() {
		return 32
	}

	return 128
}

// InterfaceIPv6Subnets returns the IPv6 subnets configured on the named
// network interface.
func InterfaceIPv6Subnets(ifName string) []netip.Prefix {
	all, err := InterfaceSubnets(ifName)
	if err != nil {
		return nil
	}

	var subnets []netip.Prefix

	for _, p := range all {
		if p.Addr().Is6() {
			subnets = append(subnets, p)
		}
	}

	return subnets
}

// InterfaceIPv4Subnets returns the IPv4 subnets configured on the named
// network interface.
func InterfaceIPv4Subnets(ifName string) []netip.Prefix {
	all, err := InterfaceSubnets(ifName)
	if err != nil {
		return nil
	}

	var subnets []netip.Prefix

	for _, p := range all {
		if p.Addr().Is4() {
			subnets = append(subnets, p)
		}
	}

	return subnets
}
