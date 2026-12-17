// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"testing"

	"github.com/ellanetworks/core/internal/kernel"
	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	"go.uber.org/zap"
)

type routeLimitKernel struct {
	kernel.Kernel
	routes     map[string]netip.Addr
	failDelete map[string]bool
	failUpdate map[string]bool
	updates    int
	deletions  int
}

type routeLimitStaticStore struct {
	routes []StaticRoute
	err    error
}

func (s *routeLimitStaticStore) ListN6StaticRoutes(context.Context) ([]StaticRoute, error) {
	return s.routes, s.err
}

func (k *routeLimitKernel) ReplaceRoute(_ context.Context, prefix netip.Prefix, gateway netip.Addr, _ int, _ kernel.NetworkInterface) error {
	if k.failUpdate[prefix.String()] {
		return errors.New("replace failed")
	}

	k.routes[prefix.String()] = gateway
	k.updates++

	return nil
}

func (k *routeLimitKernel) DeleteRoute(_ context.Context, prefix netip.Prefix, _ netip.Addr, _ int, _ kernel.NetworkInterface) error {
	if k.failDelete[prefix.String()] {
		return errors.New("delete failed")
	}

	delete(k.routes, prefix.String())
	k.deletions++

	return nil
}

func (k *routeLimitKernel) ListManagedRoutes(context.Context, kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return nil, nil
}

func (k *routeLimitKernel) ListBGPRoutes(context.Context, kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	routes := make([]kernel.ManagedRoute, 0, len(k.routes))
	for prefix, gateway := range k.routes {
		routes = append(routes, kernel.ManagedRoute{
			Destination: netip.MustParsePrefix(prefix), Gateway: gateway, Priority: RouteMetric,
		})
	}

	return routes, nil
}

func (k *routeLimitKernel) ListRoutes(ctx context.Context, ifKey kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return k.ListBGPRoutes(ctx, ifKey)
}

func (k *routeLimitKernel) DeleteBGPRoute(ctx context.Context, prefix netip.Prefix, gateway netip.Addr, metric int, ifKey kernel.NetworkInterface) error {
	return k.DeleteRoute(ctx, prefix, gateway, metric, ifKey)
}

func newRouteLimitService() (*BGPService, *routeLimitKernel) {
	k := &routeLimitKernel{
		routes: make(map[string]netip.Addr), failDelete: make(map[string]bool), failUpdate: make(map[string]bool),
	}
	b := New(netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1"), zap.NewNop(),
		WithKernel(k), WithImportPrefixStore(destinationTestStore{
			{Prefix: "0.0.0.0/0", MaxLength: 32}, {Prefix: "::/0", MaxLength: 128},
		}), WithRouteFilter(&RouteFilter{}), WithStaticRouteStore(&routeLimitStaticStore{}))
	b.peers = []BGPPeer{{ID: 1, Address: "192.0.2.2", RemoteAS: 65001}, {ID: 2, Address: "192.0.2.3", RemoteAS: 65002}}
	b.running = true

	return b, k
}

func limitTestRoute(peer string, ipv6 bool, index int) learnedRoute {
	prefix := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 100, byte(index >> 8), byte(index)}), 32)
	if ipv6 {
		prefix = netip.MustParsePrefix(fmt.Sprintf("2001:db8:100::%x/128", index))
	}

	return learnedRoute{prefix: prefix, gateway: netip.MustParseAddr(peer), peer: peer}
}

func seedLimitRoute(b *BGPService, k *routeLimitKernel, route learnedRoute) {
	b.learnedRoutes[route.prefix.String()] = route
	k.routes[route.prefix.String()] = route.gateway
}

func assertLimitKernel(t *testing.T, b *BGPService, k *routeLimitKernel) {
	t.Helper()

	if len(k.routes) != len(b.learnedRoutes) {
		t.Fatalf("kernel has %d routes, tracking has %d", len(k.routes), len(b.learnedRoutes))
	}

	for prefix, route := range b.learnedRoutes {
		if gateway, ok := k.routes[prefix]; !ok || gateway != route.gateway {
			t.Fatalf("kernel route %s = %s, want %s", prefix, gateway, route.gateway)
		}
	}

	for peer, count := range b.LearnedRouteCountsByPeer() {
		if count > MaxLearnedRoutesPerPeer {
			t.Fatalf("peer %s owns %d routes", peer, count)
		}
	}
}

func TestRIBOwnershipLimits(t *testing.T) {
	for _, tc := range []struct {
		name          string
		initial       int
		fallback      bool
		failFirst     bool
		sameGateway   bool
		wantRecipient int
		wantDonor     int
	}{
		{name: "full", initial: 1000, wantRecipient: 1000},
		{name: "one_slot_two_transfers", initial: 999, wantRecipient: 1000},
		{name: "eligible_old_path", initial: 1000, fallback: true, wantRecipient: 1000, wantDonor: 2},
		{name: "failed_transfer", initial: 999, failFirst: true, wantRecipient: 1000, wantDonor: 1},
		{name: "same_gateway_new_owner", initial: 1000, sameGateway: true, wantRecipient: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, k := newRouteLimitService()
			routes := make(map[string][]learnedRoute)

			for i := range tc.initial {
				route := limitTestRoute("192.0.2.2", true, i)
				seedLimitRoute(b, k, route)
				routes[route.prefix.String()] = []learnedRoute{route}
			}

			for i := range 2 {
				old := limitTestRoute("192.0.2.3", false, i)
				seedLimitRoute(b, k, old)
				next := old
				next.peer = "192.0.2.2"

				if !tc.sameGateway {
					next.gateway = netip.MustParseAddr(next.peer)
				}

				routes[old.prefix.String()] = []learnedRoute{next}

				if tc.fallback {
					routes[old.prefix.String()] = append(routes[old.prefix.String()], old)
				}

				if tc.failFirst && i == 0 {
					k.failUpdate[old.prefix.String()] = true
				}
			}

			b.reconcileRIBRoutes(t.Context(), routes, true)
			assertLimitKernel(t, b, k)

			if got := b.CountLearnedRoutesByPeer("192.0.2.2"); got != tc.wantRecipient {
				t.Fatalf("recipient owns %d routes, want %d", got, tc.wantRecipient)
			}

			if got := b.CountLearnedRoutesByPeer("192.0.2.3"); got != tc.wantDonor {
				t.Fatalf("donor owns %d routes, want %d", got, tc.wantDonor)
			}
		})
	}
}

func TestSameOwnerNextHopUpdateAtLimit(t *testing.T) {
	b, k := newRouteLimitService()
	routes := make(map[string][]learnedRoute)

	for i := range MaxLearnedRoutesPerPeer {
		route := limitTestRoute("192.0.2.2", false, i)
		seedLimitRoute(b, k, route)
		route.gateway = netip.MustParseAddr("192.0.2.99")
		routes[route.prefix.String()] = []learnedRoute{route}
	}

	b.reconcileRIBRoutes(t.Context(), routes, true)
	assertLimitKernel(t, b, k)

	if k.updates != MaxLearnedRoutesPerPeer {
		t.Fatalf("updated %d next hops, want %d", k.updates, MaxLearnedRoutesPerPeer)
	}

	b.reconcileRIBRoutes(t.Context(), routes, true)

	if k.updates != MaxLearnedRoutesPerPeer || k.deletions != 0 {
		t.Fatalf("unchanged RIB caused churn: updates=%d deletions=%d", k.updates, k.deletions)
	}
}

func TestFailedKernelOperationRetainsCapacity(t *testing.T) {
	for _, transfer := range []bool{false, true} {
		t.Run(fmt.Sprintf("transfer=%v", transfer), func(t *testing.T) {
			b, k := newRouteLimitService()
			routes := make(map[string][]learnedRoute)

			for i := range MaxLearnedRoutesPerPeer {
				route := limitTestRoute("192.0.2.2", true, i)
				seedLimitRoute(b, k, route)
				routes[route.prefix.String()] = []learnedRoute{route}
			}

			old := limitTestRoute("192.0.2.2", true, 0)
			if transfer {
				next := old
				next.peer = "192.0.2.3"
				next.gateway = netip.MustParseAddr(next.peer)
				routes[old.prefix.String()] = []learnedRoute{next}
				k.failUpdate[old.prefix.String()] = true
			} else {
				delete(routes, old.prefix.String())
				k.failDelete[old.prefix.String()] = true
			}

			extra := limitTestRoute("192.0.2.2", false, 0)
			routes[extra.prefix.String()] = []learnedRoute{extra}
			b.reconcileRIBRoutes(t.Context(), routes, true)
			assertLimitKernel(t, b, k)

			if b.learnedRoutes[old.prefix.String()] != old || k.updates != 0 || k.deletions != 0 {
				t.Fatal("failed kernel operation changed ownership or freed capacity")
			}

			clear(k.failDelete)
			clear(k.failUpdate)
			b.reconcileRIBRoutes(t.Context(), routes, true)
			assertLimitKernel(t, b, k)

			if b.learnedRoutes[extra.prefix.String()] != extra || b.CountLearnedRoutesByPeer(extra.peer) != MaxLearnedRoutesPerPeer {
				t.Fatal("successful retry did not release capacity for the new route")
			}
		})
	}
}

func TestRouteCleanupRetainsFailedDeletions(t *testing.T) {
	for _, mode := range []string{"stop", "peer_removal", "filter", "import_policy"} {
		t.Run(mode, func(t *testing.T) {
			b, k := newRouteLimitService()
			route := limitTestRoute("192.0.2.2", false, 0)
			seedLimitRoute(b, k, route)
			k.failDelete[route.prefix.String()] = true
			remove := func() {
				switch mode {
				case "stop":
					b.removeAllLearnedRoutes(t.Context())
				case "peer_removal":
					b.removeLearnedRoutesForPeer(t.Context(), route.peer)
				case "filter":
					b.UpdateFilter(t.Context(), &RouteFilter{RejectPrefixes: []netip.Prefix{route.prefix}})
				case "import_policy":
					b.importStore = destinationTestStore{}
					b.reEvaluateLearnedRoutes(t.Context(), b.peers)
				}
			}
			remove()
			assertLimitKernel(t, b, k)

			if len(b.learnedRoutes) != 1 {
				t.Fatal("failed deletion was forgotten")
			}

			clear(k.failDelete)
			remove()
			assertLimitKernel(t, b, k)

			if len(b.learnedRoutes) != 0 {
				t.Fatal("successful retry retained ownership")
			}
		})
	}
}

func TestStoppedRouteCleanupRetriesFailedDeletion(t *testing.T) {
	b, k := newRouteLimitService()
	route := limitTestRoute("192.0.2.2", false, 0)
	seedLimitRoute(b, k, route)
	b.running = false
	k.failDelete[route.prefix.String()] = true

	b.CleanupStoppedRoutes(t.Context())
	assertLimitKernel(t, b, k)

	delete(k.failDelete, route.prefix.String())

	b.filter = nil
	b.CleanupStoppedRoutes(t.Context())
	assertLimitKernel(t, b, k)

	if len(b.learnedRoutes) != 0 || len(k.routes) != 0 {
		t.Fatal("failed deletion was not retried after BGP stopped")
	}

	b.running = true
	seedLimitRoute(b, k, route)
	b.CleanupStoppedRoutes(t.Context())
	assertLimitKernel(t, b, k)

	if len(b.learnedRoutes) != 1 {
		t.Fatal("stopped-state cleanup removed a route from a running speaker")
	}
}

func TestStaticMetric200RoutePreemptsLearnedRoute(t *testing.T) {
	b, k := newRouteLimitService()
	route := limitTestRoute("192.0.2.2", false, 0)
	seedLimitRoute(b, k, route)

	store := &routeLimitStaticStore{routes: []StaticRoute{{Prefix: route.prefix, Gateway: netip.MustParseAddr("192.0.2.9"), Metric: RouteMetric}}}
	b.staticStore = store

	if err := b.ReleaseStaticConflicts(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(k.routes) != 0 || len(b.learnedRoutes) != 0 {
		t.Fatalf("learned route survived a static-route conflict: kernel=%v learned=%v", k.routes, b.learnedRoutes)
	}

	routes := map[string][]learnedRoute{route.prefix.String(): {route}}
	b.reconcileRIBRoutes(t.Context(), routes, true)

	if len(k.routes) != 0 {
		t.Fatal("an in-flight poll reinstalled a route reserved by a static route")
	}

	store.routes = nil

	if err := b.ReleaseStaticConflicts(t.Context()); err != nil {
		t.Fatal(err)
	}

	b.reconcileRIBRoutes(t.Context(), routes, true)
	assertLimitKernel(t, b, k)

	if len(b.learnedRoutes) != 1 {
		t.Fatal("BGP learning did not resume after deleting the static route")
	}
}

func TestStaleCleanupReleasesRetainedOwnership(t *testing.T) {
	b, k := newRouteLimitService()
	seedLimitRoute(b, k, limitTestRoute("192.0.2.2", false, 0))

	if err := b.cleanStaleRoutes(t.Context()); err != nil {
		t.Fatal(err)
	}

	assertLimitKernel(t, b, k)

	if len(b.learnedRoutes) != 0 {
		t.Fatal("stale cleanup did not release ownership")
	}
}

func limitTestSync(t *testing.T, b *BGPService, mode string) {
	t.Helper()

	if mode == "sync" {
		b.syncRoutes(t.Context())
	} else {
		b.mu.Lock()
		b.replayGlobalRIB(t.Context(), b.peers)
		b.mu.Unlock()
	}
}

func TestRIBCollectionOverflowDoesNotReconcilePartialSnapshot(t *testing.T) {
	for _, mode := range []string{"sync", "replay"} {
		for _, ipv6 := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ipv6=%v", mode, ipv6), func(t *testing.T) {
				b, k := newRouteLimitService()
				server, _ := newDestinationTestService(t)
				b.server = server.server
				paths := make([]*apiutil.Path, 0, maxReceivedPrefixesPerPeerFamily+1)

				for i := range maxReceivedPrefixesPerPeerFamily + 1 {
					route := limitTestRoute("192.0.2.2", ipv6, i)
					paths = append(paths, decodedDestinationPath(t, route.prefix, route.gateway))
				}

				if _, err := b.server.AddPath(apiutil.AddPathRequest{Paths: paths[:maxReceivedPrefixesPerPeerFamily]}); err != nil {
					t.Fatal(err)
				}

				limitTestSync(t, b, mode)
				assertLimitKernel(t, b, k)

				if len(b.learnedRoutes) != MaxLearnedRoutesPerPeer {
					t.Fatalf("installed %d routes at the boundary", len(b.learnedRoutes))
				}

				before := maps.Clone(b.learnedRoutes)
				if _, err := b.server.AddPath(apiutil.AddPathRequest{Paths: paths[maxReceivedPrefixesPerPeerFamily:]}); err != nil {
					t.Fatal(err)
				}

				routes, err := b.collectRIBRoutes(t.Context(), b.server, b.peers, b.filter, b.paths, b.n6AddrV4)
				if err == nil || routes != nil {
					t.Fatalf("oversized snapshot was returned: routes=%d err=%v", len(routes), err)
				}

				limitTestSync(t, b, mode)

				if !maps.Equal(before, b.learnedRoutes) || k.deletions != 0 || k.updates != MaxLearnedRoutesPerPeer {
					t.Fatal("incomplete snapshot changed installed routes")
				}

				if err := b.server.DeletePath(apiutil.DeletePathRequest{Paths: paths[:1]}); err != nil {
					t.Fatal(err)
				}

				b.syncRoutes(t.Context())
				assertLimitKernel(t, b, k)

				if len(b.learnedRoutes) != MaxLearnedRoutesPerPeer || k.deletions != 1 || k.updates != MaxLearnedRoutesPerPeer+1 {
					t.Fatal("complete snapshot did not reconcile the withdrawal and replacement")
				}
			})
		}
	}
}

func TestDualStackKernelLimitPreservesInstalledRoutes(t *testing.T) {
	for _, mode := range []string{"sync", "replay"} {
		t.Run(mode, func(t *testing.T) {
			b, k := newRouteLimitService()
			server, _ := newDestinationTestService(t)
			b.server = server.server
			paths := make([]*apiutil.Path, 0, 2*maxReceivedPrefixesPerPeerFamily)

			for _, ipv6 := range []bool{false, true} {
				for i := range maxReceivedPrefixesPerPeerFamily {
					route := limitTestRoute("192.0.2.2", ipv6, i)
					paths = append(paths, decodedDestinationPath(t, route.prefix, route.gateway))

					if ipv6 {
						seedLimitRoute(b, k, route)
					}
				}
			}

			if _, err := b.server.AddPath(apiutil.AddPathRequest{Paths: paths}); err != nil {
				t.Fatal(err)
			}

			before := maps.Clone(b.learnedRoutes)

			for range 2 {
				limitTestSync(t, b, mode)
				assertLimitKernel(t, b, k)

				if !maps.Equal(before, b.learnedRoutes) || k.updates != 0 || k.deletions != 0 {
					t.Fatal("dual-stack candidate budget displaced valid installed routes")
				}
			}
		})
	}
}

func TestReceivedPrefixLimitsSurvivePeerLifecycle(t *testing.T) {
	b := New(netip.MustParseAddr("192.0.2.1"), netip.Addr{}, zap.NewNop())
	b.SetListenPort(-1)

	settings := BGPSettings{LocalAS: 65000, RouterID: "192.0.2.1"}
	peers := []BGPPeer{{ID: 1, Address: "192.0.2.2", RemoteAS: 65001, HoldTime: 90}}

	if err := b.Start(t.Context(), settings, peers, true); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = b.Stop() })

	check := func() {
		t.Helper()

		seen := 0

		if err := b.server.ListPeer(t.Context(), &api.ListPeerRequest{}, func(peer *api.Peer) {
			for _, family := range peer.GetAfiSafis() {
				seen++

				if got := family.GetPrefixLimits().GetMaxPrefixes(); got != maxReceivedPrefixesPerPeerFamily {
					t.Errorf("received limit = %d, want %d", got, maxReceivedPrefixesPerPeerFamily)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}

		if seen != 2 {
			t.Fatalf("checked %d families, want 2", seen)
		}
	}
	check()

	peers[0].Description = "updated"
	if err := b.Reconfigure(t.Context(), settings, peers); err != nil {
		t.Fatal(err)
	}

	check()

	settings.RouterID = "192.0.2.4"
	if err := b.Reconfigure(t.Context(), settings, peers); err != nil {
		t.Fatal(err)
	}

	check()

	if err := b.Stop(); err != nil {
		t.Fatal(err)
	}

	if err := b.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}

	check()
}
