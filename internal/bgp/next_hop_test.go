// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"net/netip"
	"testing"

	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	bgppacket "github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"go.uber.org/zap"
)

func TestBuildPathRejectsIPv6PrefixWithoutIPv6NextHop(t *testing.T) {
	b := &BGPService{n6AddrV4: netip.MustParseAddr("10.0.0.1")}

	if _, err := b.buildPath(netip.MustParsePrefix("2001:db8:cafe::/48")); err == nil {
		t.Fatal("expected an error when the N6 interface has no global IPv6 address")
	}
}

func TestBuildPathRejectsIPv4PrefixWithoutIPv4NextHop(t *testing.T) {
	b := &BGPService{n6AddrV6: netip.MustParseAddr("2001:db8::1")}

	if _, err := b.buildPath(netip.MustParsePrefix("10.45.0.0/16")); err == nil {
		t.Fatal("expected an error when the N6 interface has no IPv4 address")
	}
}

func TestBuildPathUsesN6AddressesAsNextHop(t *testing.T) {
	b := &BGPService{
		n6AddrV4: netip.MustParseAddr("10.0.0.1"),
		n6AddrV6: netip.MustParseAddr("2001:db8::1"),
	}

	v4, err := b.buildPath(netip.MustParsePrefix("10.45.0.0/16"))
	if err != nil {
		t.Fatalf("ipv4 path: %v", err)
	}

	if got := v4.Attrs[1].String(); got != "{Nexthop: 10.0.0.1}" {
		t.Fatalf("ipv4 next-hop = %s", got)
	}

	v6, err := b.buildPath(netip.MustParsePrefix("2001:db8:cafe::/48"))
	if err != nil {
		t.Fatalf("ipv6 path: %v", err)
	}

	if got := v6.Attrs[1].String(); got != "{MpReach(ipv6-unicast): {Nexthop: 2001:db8::1, NLRIs: [2001:db8:cafe::/48:0]}}" {
		t.Fatalf("ipv6 next-hop = %s", got)
	}
}

func TestWithdrawRemovesRIBPathWithoutCurrentNextHop(t *testing.T) {
	for _, prefix := range []netip.Prefix{
		netip.MustParsePrefix("10.45.0.2/32"),
		netip.MustParsePrefix("2001:db8:45::/64"),
	} {
		t.Run(prefix.String(), func(t *testing.T) {
			svc := New(netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("2001:db8::1"), zap.NewNop())
			svc.SetListenPort(-1)

			if err := svc.Start(t.Context(), BGPSettings{LocalAS: 65000, RouterID: "10.0.0.1"}, nil, true); err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = svc.Stop() })

			if err := svc.Announce(prefix, "imsi-released"); err != nil {
				t.Fatal(err)
			}

			family := bgppacket.RF_IPv4_UC
			if prefix.Addr().Is6() {
				family = bgppacket.RF_IPv6_UC
			}

			inRIB := func() bool {
				t.Helper()

				found := false

				err := svc.server.ListPath(apiutil.ListPathRequest{
					TableType: api.TableType_TABLE_TYPE_GLOBAL,
					Family:    family,
				}, func(nlri bgppacket.NLRI, paths []*apiutil.Path) {
					if nlri.String() == prefix.String() {
						for _, path := range paths {
							if !path.Withdrawal {
								found = true
							}
						}
					}
				})
				if err != nil {
					t.Fatal(err)
				}

				return found
			}

			if !inRIB() {
				t.Fatal("announced path not found in GoBGP's global RIB")
			}

			svc.mu.Lock()
			if prefix.Addr().Is6() {
				svc.n6AddrV6 = netip.Addr{}
			} else {
				svc.n6AddrV4 = netip.Addr{}
			}
			svc.mu.Unlock()

			if err := svc.Withdraw(prefix); err != nil {
				t.Fatal(err)
			}

			if inRIB() {
				t.Fatal("withdrawn path remains in GoBGP's global RIB")
			}
		})
	}
}
