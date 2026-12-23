// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp_test

import (
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/bgp"
	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	bgppacket "github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobgp "github.com/osrg/gobgp/v4/pkg/server"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestExportPolicyBlocksLearnedRoutes(t *testing.T) {
	for _, test := range []struct {
		name               string
		prefix             string
		imports            []bgp.ImportPrefixEntry
		rejection          string
		disableAdvertising bool
		sourceAS           uint32
	}{
		{
			name:      "deny_all_ipv4",
			prefix:    "203.0.113.0/24",
			rejection: "skipping route: not permitted by import policy",
		},
		{
			name:      "deny_all_ipv6",
			prefix:    "2001:db8:100::/48",
			rejection: "skipping route: not permitted by import policy",
		},
		{
			name:      "outside_allow_list",
			prefix:    "203.0.113.0/24",
			imports:   []bgp.ImportPrefixEntry{{Prefix: "0.0.0.0/0", MaxLength: 0}},
			rejection: "skipping route: not permitted by import policy",
		},
		{
			name:      "safety_rejected_subscriber_pool",
			prefix:    "10.45.0.0/24",
			imports:   []bgp.ImportPrefixEntry{{Prefix: "0.0.0.0/0", MaxLength: 32}},
			rejection: "skipping route: rejected by safety filter",
		},
		{
			name:      "safety_rejected_link_local",
			prefix:    "169.254.42.0/24",
			imports:   []bgp.ImportPrefixEntry{{Prefix: "0.0.0.0/0", MaxLength: 32}},
			rejection: "skipping route: rejected by safety filter",
		},
		{
			name:               "deny_all_advertising_disabled",
			prefix:             "203.0.113.0/24",
			rejection:          "skipping route: not permitted by import policy",
			disableAdvertising: true,
		},
		{
			name:    "permitted_route_control",
			prefix:  "203.0.113.0/24",
			imports: []bgp.ImportPrefixEntry{{Prefix: "203.0.113.0/24", MaxLength: 24}},
		},
		{
			name:    "permitted_ipv6_route",
			prefix:  "2001:db8:100::/48",
			imports: []bgp.ImportPrefixEntry{{Prefix: "2001:db8:100::/48", MaxLength: 48}},
		},
		{
			name:               "permitted_route_advertising_disabled",
			prefix:             "203.0.113.0/24",
			imports:            []bgp.ImportPrefixEntry{{Prefix: "203.0.113.0/24", MaxLength: 24}},
			disableAdvertising: true,
		},
		{
			name:      "ibgp_learned_route",
			prefix:    "203.0.113.0/24",
			rejection: "skipping route: not permitted by import policy",
			sourceAS:  65000,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fk := &fakeKernel{}
			store := &fakeImportStore{entries: map[int][]bgp.ImportPrefixEntry{1: test.imports}}
			logCore, logs := observer.New(zap.DebugLevel)
			network := newExportPolicyNetwork(t, !test.disableAdvertising, test.sourceAS, zap.New(logCore),
				bgp.WithKernel(fk), bgp.WithImportPrefixStore(store),
				bgp.WithStaticRouteStore(&fakeStaticRouteStore{}),
				bgp.WithRouteFilter(&bgp.RouteFilter{RejectPrefixes: bgp.BuildRejectPrefixes([]netip.Prefix{
					netip.MustParsePrefix("10.45.0.0/16"),
				})}),
			)

			svc := network.service
			peerA := network.sender
			peerB := network.receiver

			prefix := netip.MustParsePrefix(test.prefix)
			path := routeLeakPath(t, prefix)

			if _, err := peerA.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{path}}); err != nil {
				t.Fatal(err)
			}

			if test.rejection != "" {
				waitForRouteLeakCondition(t, "Ella rejects the route during kernel reconciliation", func() bool {
					return logs.FilterMessage(test.rejection).FilterField(zap.String("prefix", test.prefix)).
						FilterField(zap.String("peer", "127.0.0.2")).Len() > 0
				})

				if routes := svc.GetLearnedRoutes(); len(routes) != 0 {
					t.Fatalf("denied route was recorded as kernel-installed: %+v", routes)
				}

				fk.mu.Lock()
				replaced := slices.Clone(fk.replaced)
				fk.mu.Unlock()

				if len(replaced) != 0 {
					t.Fatalf("denied route reached the kernel: %+v", replaced)
				}
			} else {
				waitForRouteLeakCondition(t, "permitted control route is installed in the kernel", func() bool {
					routes := svc.GetLearnedRoutes()

					return len(routes) == 1 && routes[0].Prefix == test.prefix && routes[0].Peer == "127.0.0.2"
				})

				fk.mu.Lock()
				replaced := slices.Clone(fk.replaced)
				fk.mu.Unlock()

				gateway := "127.0.0.2"
				if prefix.Addr().Is6() {
					gateway = "2001:db8::2"
				}

				if len(replaced) != 1 || replaced[0].destination != test.prefix || replaced[0].gateway != gateway {
					t.Fatalf("unexpected kernel operations for permitted control: %+v", replaced)
				}
			}

			if received := findRouteLeakPath(t, peerB, prefix); received != nil {
				t.Fatalf("peer B received learned route %s through Ella: %+v", prefix, received)
			}

			if routes, err := svc.GetRoutes(); err != nil || len(routes) != 0 {
				t.Fatalf("expected no locally advertised routes: routes=%+v err=%v", routes, err)
			}

			if !test.disableAdvertising {
				local := netip.MustParsePrefix("10.45.0.1/32")
				if prefix.Addr().Is6() {
					local = netip.MustParsePrefix("2001:db8:45::/64")
				}

				if err := svc.Announce(local, "001010000000001"); err != nil {
					t.Fatal(err)
				}

				waitForLocalExport(t, peerB, local)

				if received := findRouteLeakPath(t, peerB, prefix); received != nil {
					t.Fatalf("peer B received learned route %s alongside a UE route", prefix)
				}

				if err := svc.Withdraw(local); err != nil {
					t.Fatal(err)
				}

				waitForRouteLeakCondition(t, "UE withdrawal reaches peer B", func() bool {
					return findRouteLeakPath(t, peerB, local) == nil
				})
			}

			if err := peerA.DeletePath(apiutil.DeletePathRequest{Paths: []*apiutil.Path{path}}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExportPolicyLocalRouteLifecycle(t *testing.T) {
	network := newExportPolicyNetwork(t, true, 65001, zap.NewNop())
	service := network.service
	learned := netip.MustParsePrefix("203.0.113.0/24")

	if _, err := network.sender.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{routeLeakPath(t, learned)}}); err != nil {
		t.Fatal(err)
	}

	local := []netip.Prefix{
		netip.MustParsePrefix("10.45.0.1/32"),
		netip.MustParsePrefix("2001:db8:45::/64"),
		netip.MustParsePrefix("10.46.0.0/24"),
		netip.MustParsePrefix("2001:db8:46::/48"),
	}
	announce := func() {
		for _, prefix := range local {
			if err := service.Announce(prefix, "001010000000001"); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func() {
		waitForPeerReceived(t, service, 1)

		for _, prefix := range local {
			waitForLocalExport(t, network.receiver, prefix)
		}

		if path := findRouteLeakPath(t, network.receiver, learned); path != nil {
			t.Fatalf("learned route was exported: %+v", path)
		}
	}

	announce()
	check()

	for _, prefix := range local {
		waitForLocalExport(t, network.sender, prefix)
	}

	if err := service.Reconfigure(t.Context(), network.settings, network.peers[:1]); err != nil {
		t.Fatal(err)
	}

	if err := service.Reconfigure(t.Context(), network.settings, network.peers); err != nil {
		t.Fatal(err)
	}

	check()

	network.settings.RouterID = "192.0.2.4"
	if err := service.Reconfigure(t.Context(), network.settings, network.peers); err != nil {
		t.Fatal(err)
	}

	check()

	if err := service.Stop(); err != nil {
		t.Fatal(err)
	}

	if err := service.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}

	announce()
	check()

	if _, err := network.sender.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{routeLeakPath(t, local[0])}}); err != nil {
		t.Fatal(err)
	}

	waitForPeerReceived(t, service, 2)

	if err := service.Withdraw(local[0]); err != nil {
		t.Fatal(err)
	}

	waitForRouteLeakCondition(t, "UE withdrawal without exporting the peer's competing route", func() bool {
		return findRouteLeakPath(t, network.receiver, local[0]) == nil
	})

	service.SetAdvertising(false)

	waitForRouteLeakCondition(t, "all UE and framed routes withdrawn when advertising is disabled", func() bool {
		for _, prefix := range local {
			if findRouteLeakPath(t, network.receiver, prefix) != nil {
				return false
			}
		}

		return true
	})

	announce()

	if paths := service.Paths(); len(paths) != 0 {
		t.Fatalf("routes originated while advertising was disabled: %+v", paths)
	}

	if path := findRouteLeakPath(t, network.receiver, learned); path != nil {
		t.Fatalf("learned route was exported while advertising was disabled: %+v", path)
	}

	service.SetAdvertising(true)
	announce()
	check()
}

func waitForPeerReceived(t *testing.T, service *bgp.BGPService, count int) {
	t.Helper()

	waitForRouteLeakCondition(t, "established peers and received routes from peer A", func() bool {
		status, err := service.GetStatus(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if len(status.Peers) != 2 {
			return false
		}

		for _, peer := range status.Peers {
			if peer.State != "established" || (peer.Address == "127.0.0.2" && peer.PrefixesReceived < count) {
				return false
			}
		}

		return true
	})
}

type exportPolicyNetwork struct {
	service  *bgp.BGPService
	settings bgp.BGPSettings
	peers    []bgp.BGPPeer
	sender   *gobgp.BgpServer
	receiver *gobgp.BgpServer
}

func newExportPolicyNetwork(t *testing.T, advertising bool, sourceAS uint32, logger *zap.Logger, opts ...bgp.Option) *exportPolicyNetwork {
	t.Helper()

	reservation, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}

	address := reservation.Addr().String()
	port := uint32(reservation.Addr().(*net.TCPAddr).Port)

	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}

	if sourceAS == 0 {
		sourceAS = 65001
	}

	network := &exportPolicyNetwork{
		service:  bgp.New(netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("2001:db8::1"), logger, opts...),
		settings: bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "192.0.2.1", ListenAddress: address},
		peers: []bgp.BGPPeer{
			{ID: 1, Address: "127.0.0.2", RemoteAS: int(sourceAS), HoldTime: 90},
			{ID: 2, Address: "127.0.0.3", RemoteAS: 65002, HoldTime: 90},
		},
	}

	t.Cleanup(func() {
		if err := network.service.Stop(); err != nil {
			t.Error(err)
		}
	})

	if err := network.service.Start(t.Context(), network.settings, network.peers, advertising); err != nil {
		t.Fatal(err)
	}

	network.sender = newRouteLeakPeer(t, "127.0.0.2", sourceAS, port)
	network.receiver = newRouteLeakPeer(t, "127.0.0.3", 65002, port)

	waitForRouteLeakCondition(t, "both BGP sessions established", func() bool {
		status, err := network.service.GetStatus(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		return len(status.Peers) == 2 && status.Peers[0].State == "established" && status.Peers[1].State == "established"
	})

	return network
}

func waitForLocalExport(t *testing.T, peer *gobgp.BgpServer, prefix netip.Prefix) {
	t.Helper()

	waitForRouteLeakCondition(t, "locally originated route reaches peer", func() bool {
		return findRouteLeakPath(t, peer, prefix) != nil
	})

	path := findRouteLeakPath(t, peer, prefix)
	if path.PeerAddress.String() != "127.0.0.1" || path.PeerASN != 65000 {
		t.Fatalf("route %s was not received from Ella: %+v", prefix, path)
	}

	var asPath []uint32

	for _, attr := range path.Attrs {
		if attr, ok := attr.(*bgppacket.PathAttributeAsPath); ok {
			for _, segment := range attr.Value {
				asPath = append(asPath, segment.GetAS()...)
			}
		}
	}

	if !slices.Equal(asPath, []uint32{65000}) {
		t.Fatalf("route %s AS_PATH = %v, want [65000]", prefix, asPath)
	}
}

func newRouteLeakPeer(t *testing.T, address string, asn, ellaPort uint32) *gobgp.BgpServer {
	t.Helper()

	s := gobgp.NewBgpServer()
	go s.Serve()

	t.Cleanup(s.Stop)

	if err := s.StartBgp(t.Context(), &api.StartBgpRequest{Global: &api.Global{
		Asn: asn, RouterId: address, ListenPort: -1,
	}}); err != nil {
		t.Fatal(err)
	}

	if err := s.AddPeer(t.Context(), &api.AddPeerRequest{Peer: &api.Peer{
		Conf:         &api.PeerConf{NeighborAddress: "127.0.0.1", PeerAsn: 65000},
		Transport:    &api.Transport{LocalAddress: address, RemotePort: ellaPort},
		EbgpMultihop: &api.EbgpMultihop{Enabled: true, MultihopTtl: 255},
		Timers: &api.Timers{Config: &api.TimersConfig{
			ConnectRetry: 1, IdleHoldTimeAfterReset: 1, HoldTime: 90,
		}},
		AfiSafis: []*api.AfiSafi{
			{Config: &api.AfiSafiConfig{Family: &api.Family{Afi: api.Family_AFI_IP, Safi: api.Family_SAFI_UNICAST}, Enabled: true}},
			{Config: &api.AfiSafiConfig{Family: &api.Family{Afi: api.Family_AFI_IP6, Safi: api.Family_SAFI_UNICAST}, Enabled: true}},
		},
	}}); err != nil {
		t.Fatal(err)
	}

	return s
}

func routeLeakPath(t *testing.T, prefix netip.Prefix) *apiutil.Path {
	t.Helper()

	nlri, err := bgppacket.NewIPAddrPrefix(prefix)
	if err != nil {
		t.Fatal(err)
	}

	path := &apiutil.Path{
		Family: bgppacket.RF_IPv4_UC,
		Nlri:   nlri,
		Attrs:  []bgppacket.PathAttributeInterface{bgppacket.NewPathAttributeOrigin(0)},
	}

	if prefix.Addr().Is6() {
		path.Family = bgppacket.RF_IPv6_UC

		nextHop, err := bgppacket.NewPathAttributeMpReachNLRI(path.Family,
			[]bgppacket.PathNLRI{{NLRI: nlri}}, netip.MustParseAddr("2001:db8::2"))
		if err != nil {
			t.Fatal(err)
		}

		path.Attrs = append(path.Attrs, nextHop)
	} else {
		nextHop, err := bgppacket.NewPathAttributeNextHop(netip.MustParseAddr("127.0.0.2"))
		if err != nil {
			t.Fatal(err)
		}

		path.Attrs = append(path.Attrs, nextHop)
	}

	return path
}

func findRouteLeakPath(t *testing.T, server *gobgp.BgpServer, prefix netip.Prefix) *apiutil.Path {
	t.Helper()

	family := bgppacket.RF_IPv4_UC
	if prefix.Addr().Is6() {
		family = bgppacket.RF_IPv6_UC
	}

	var found *apiutil.Path

	if err := server.ListPath(apiutil.ListPathRequest{TableType: api.TableType_TABLE_TYPE_GLOBAL, Family: family},
		func(nlri bgppacket.NLRI, paths []*apiutil.Path) {
			if nlri.String() == prefix.String() {
				for _, path := range paths {
					if !path.Withdrawal && !path.Filtered {
						found = path
					}
				}
			}
		}); err != nil {
		t.Fatal(err)
	}

	return found
}

func waitForRouteLeakCondition(t *testing.T, description string, condition func() bool) {
	t.Helper()

	timeout := time.NewTimer(15 * time.Second)
	defer timeout.Stop()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for !condition() {
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", description)
		case <-t.Context().Done():
			t.Fatalf("cancelled while waiting for %s", description)
		}
	}
}
