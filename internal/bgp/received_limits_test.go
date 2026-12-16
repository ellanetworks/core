// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp_test

import (
	"net/netip"
	"testing"

	"github.com/ellanetworks/core/internal/bgp"
	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	"go.uber.org/zap"
)

func TestReceivedPrefixLimitsOnBGPSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ipv6     bool
		learning bool
		permit   bool
	}{
		{name: "ipv4_rejected", learning: true},
		{name: "ipv6_rejected", ipv6: true, learning: true},
		{name: "ipv4_permitted", learning: true, permit: true},
		{name: "ipv6_permitted", ipv6: true, learning: true, permit: true},
		{name: "learning_disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []bgp.Option

			if tc.learning {
				store := &fakeImportStore{}
				if tc.permit {
					store.entries = map[int][]bgp.ImportPrefixEntry{
						1: {{Prefix: "0.0.0.0/0", MaxLength: 32}, {Prefix: "::/0", MaxLength: 128}},
					}
				}

				opts = []bgp.Option{
					bgp.WithKernel(&fakeKernel{}), bgp.WithImportPrefixStore(store), bgp.WithRouteFilter(&bgp.RouteFilter{}),
					bgp.WithStaticRouteStore(&fakeStaticRouteStore{}),
				}
			}

			network := newExportPolicyNetwork(t, false, 65001, zap.NewNop(), opts...)

			var senderPeer *api.Peer

			if err := network.sender.ListPeer(t.Context(), &api.ListPeerRequest{}, func(peer *api.Peer) {
				senderPeer = peer
			}); err != nil {
				t.Fatal(err)
			}

			if senderPeer == nil {
				t.Fatal("missing sender peer")
			}

			senderPeer.GracefulRestart = &api.GracefulRestart{Enabled: true, RestartTime: 300}
			for _, family := range senderPeer.AfiSafis {
				family.MpGracefulRestart = &api.MpGracefulRestart{Config: &api.MpGracefulRestartConfig{Enabled: true}}
			}

			if err := network.sender.DeletePeer(t.Context(), &api.DeletePeerRequest{Address: "127.0.0.1"}); err != nil {
				t.Fatal(err)
			}

			if err := network.sender.AddPeer(t.Context(), &api.AddPeerRequest{Peer: senderPeer}); err != nil {
				t.Fatal(err)
			}

			v4 := netip.MustParseAddr("10.100.0.0")
			v6 := netip.MustParseAddr("2001:db8:100::")
			paths := make([]*apiutil.Path, 0, 2000)

			for range 1000 {
				paths = append(paths, routeLeakPath(t, netip.PrefixFrom(v4, 32)), routeLeakPath(t, netip.PrefixFrom(v6, 128)))
				v4 = v4.Next()
				v6 = v6.Next()
			}

			if _, err := network.sender.AddPath(apiutil.AddPathRequest{Paths: paths}); err != nil {
				t.Fatal(err)
			}

			waitForPeerReceived(t, network.service, 2000)

			if tc.permit {
				waitForRouteLeakCondition(t, "combined kernel route limit", func() bool {
					return network.service.CountLearnedRoutesByPeer("127.0.0.2") == bgp.MaxLearnedRoutesPerPeer
				})
			} else if routes := network.service.GetLearnedRoutes(); len(routes) != 0 {
				t.Fatalf("rejected routes were installed: %d", len(routes))
			}

			extra := netip.PrefixFrom(v4, 32)
			if tc.ipv6 {
				extra = netip.PrefixFrom(v6, 128)
			}

			if _, err := network.sender.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{routeLeakPath(t, extra)}}); err != nil {
				t.Fatal(err)
			}

			waitForRouteLeakCondition(t, "prefix-limit shutdown and received-route cleanup", func() bool {
				status, err := network.service.GetStatus(t.Context())
				if err != nil {
					t.Fatal(err)
				}

				for _, peer := range status.Peers {
					if peer.Address == "127.0.0.2" {
						return peer.State == "prefix-limit-exceeded" && peer.PrefixesReceived == 0
					}
				}

				return false
			})

			waitForRouteLeakCondition(t, "kernel cleanup after maximum-prefix shutdown", func() bool {
				return len(network.service.GetLearnedRoutes()) == 0
			})
		})
	}
}
