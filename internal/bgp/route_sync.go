// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"

	"github.com/ellanetworks/core/internal/kernel"
	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	bgppacket "github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobgp "github.com/osrg/gobgp/v4/pkg/server"
	"go.uber.org/zap"
)

func (b *BGPService) collectRIBRoutes(ctx context.Context, server *gobgp.BgpServer, peers []BGPPeer, filter *RouteFilter, ownedPaths map[string]ownedPath, n6AddrV4 netip.Addr) (map[string][]learnedRoute, error) {
	b.learnedMu.RLock()
	staticPolicyVersion := b.staticPolicyVersion
	b.learnedMu.RUnlock()

	staticRoutes, err := b.loadN6StaticRoutes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list N6 static routes: %w", err)
	}

	staticPrefixes := make(map[string]struct{}, len(staticRoutes))
	for _, route := range staticRoutes {
		if route.Metric == RouteMetric {
			staticPrefixes[route.Prefix.String()] = struct{}{}
		}
	}

	b.learnedMu.Lock()
	if staticPolicyVersion == b.staticPolicyVersion {
		b.staticBlocked = staticPrefixes
	} else {
		for prefix := range b.staticBlocked {
			staticPrefixes[prefix] = struct{}{}
		}
	}
	b.learnedMu.Unlock()

	prefixCache := b.preloadImportPrefixes(ctx, peers)
	routes := make(map[string][]learnedRoute)

	for _, family := range []bgppacket.Family{bgppacket.RF_IPv4_UC, bgppacket.RF_IPv6_UC} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		peerCounts := make(map[string]int, len(peers))

		var collectionErr error

		err := server.ListPath(apiutil.ListPathRequest{
			TableType: api.TableType_TABLE_TYPE_GLOBAL,
			Family:    family,
		}, func(_ bgppacket.NLRI, paths []*apiutil.Path) {
			for _, path := range paths {
				if collectionErr != nil || ctx.Err() != nil {
					return
				}

				if path == nil || path.Withdrawal {
					continue
				}

				prefix, ok := extractPrefix(path, family)
				if !ok {
					continue
				}

				prefixStr := prefix.String()
				if _, blocked := staticPrefixes[prefixStr]; blocked {
					continue
				}

				peerAddr := path.PeerAddress.String()

				// Skip locally-originated routes.
				if _, owned := ownedPaths[prefixStr]; owned {
					b.logger.Debug("skipping route: locally originated",
						zap.String("prefix", prefixStr), zap.String("peer", peerAddr))

					continue
				}

				nextHop := extractNextHop(path)
				// Skip routes with our own next-hop.
				if !nextHop.IsValid() || nextHop == n6AddrV4 {
					continue
				}

				// Safety filter.
				if filter.overlapsAny(prefix) {
					b.logger.Debug("skipping route: rejected by safety filter",
						zap.String("prefix", prefixStr), zap.String("peer", peerAddr))

					continue
				}

				peerID := findPeerID(peers, peerAddr)
				if peerID == 0 {
					continue
				}

				// Check per-peer import prefix list.
				if !matchesPrefixList(prefix, prefixCache[peerID]) {
					b.logger.Debug("skipping route: not permitted by import policy",
						zap.String("prefix", prefixStr), zap.String("peer", peerAddr))

					continue
				}

				if peerCounts[peerAddr] >= maxReceivedPrefixesPerPeerFamily {
					collectionErr = fmt.Errorf("peer %s exceeds the %s RIB collection limit of %d", peerAddr, family, maxReceivedPrefixesPerPeerFamily)

					return
				}

				peerCounts[peerAddr]++
				routes[prefixStr] = append(routes[prefixStr], learnedRoute{prefix: prefix, gateway: nextHop, peer: peerAddr})
			}
		})
		if err != nil {
			return nil, err
		}

		if collectionErr != nil {
			return nil, collectionErr
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return routes, nil
}

func (b *BGPService) reconcileRIBRoutes(ctx context.Context, routes map[string][]learnedRoute, removeWithdrawn bool) {
	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	if ctx.Err() != nil {
		return
	}

	// Build per-peer counts from existing learned routes for limit enforcement.
	peerCounts := make(map[string]int)
	for _, route := range b.learnedRoutes {
		peerCounts[route.peer]++
	}

	// Remove routes no longer in the RIB.
	if removeWithdrawn {
		for _, prefix := range slices.Sorted(maps.Keys(b.learnedRoutes)) {
			if len(routes[prefix]) == 0 {
				route := b.learnedRoutes[prefix]
				if b.deleteLearnedRoute(ctx, prefix, route) {
					peerCounts[route.peer]--
				}
			}
		}
	}

	// Update routes whose gateway or peer changed.
	for _, prefix := range slices.Sorted(maps.Keys(b.learnedRoutes)) {
		if len(routes[prefix]) == 0 {
			continue
		}

		current := b.learnedRoutes[prefix]

		route, ok := selectRIBRoute(routes[prefix], current.peer, peerCounts)
		if !ok {
			if b.deleteLearnedRoute(ctx, prefix, current) {
				peerCounts[current.peer]--
			}

			continue
		}

		b.installRIBRoute(ctx, route, peerCounts)
	}

	// Install new routes, respecting per-peer limits.
	for _, prefix := range slices.Sorted(maps.Keys(routes)) {
		// Skip if already learned.
		if _, exists := b.learnedRoutes[prefix]; exists {
			continue
		}

		if route, ok := selectRIBRoute(routes[prefix], "", peerCounts); ok {
			b.installRIBRoute(ctx, route, peerCounts)
		}
	}
}

func selectRIBRoute(routes []learnedRoute, currentPeer string, peerCounts map[string]int) (learnedRoute, bool) {
	for _, route := range routes {
		if route.peer == currentPeer || peerCounts[route.peer] < MaxLearnedRoutesPerPeer {
			return route, true
		}
	}

	return learnedRoute{}, false
}

func (b *BGPService) installRIBRoute(ctx context.Context, route learnedRoute, peerCounts map[string]int) {
	prefix := route.prefix.String()
	current, exists := b.learnedRoutes[prefix]

	if current == route || ctx.Err() != nil {
		return
	}

	if _, blocked := b.staticBlocked[prefix]; blocked {
		return
	}

	if (!exists || current.peer != route.peer) && peerCounts[route.peer] >= MaxLearnedRoutesPerPeer {
		return
	}

	if err := b.kernel.ReplaceRoute(ctx, route.prefix, route.gateway, RouteMetric, kernel.N6); err != nil {
		b.logger.Warn("failed to install BGP route", zap.String("prefix", prefix), zap.Error(err))

		return
	}

	if exists {
		peerCounts[current.peer]--
	}

	peerCounts[route.peer]++
	b.learnedRoutes[prefix] = route

	b.logger.Info("installed BGP route", zap.String("prefix", prefix),
		zap.String("next_hop", route.gateway.String()), zap.String("peer", route.peer))
}

func (b *BGPService) deleteLearnedRoute(ctx context.Context, prefix string, route learnedRoute) bool {
	if ctx.Err() != nil {
		return false
	}

	if err := b.kernel.DeleteBGPRoute(ctx, route.prefix, route.gateway, RouteMetric, kernel.N6); err != nil {
		b.logger.Warn("failed to remove BGP route", zap.String("prefix", prefix), zap.Error(err))

		return false
	}

	delete(b.learnedRoutes, prefix)

	b.logger.Info("removed BGP route", zap.String("prefix", prefix), zap.String("peer", route.peer))

	return true
}

func (b *BGPService) ReleaseStaticConflicts(ctx context.Context) error {
	staticRoutes, err := b.loadN6StaticRoutes(ctx)
	if err != nil {
		return fmt.Errorf("list N6 static routes: %w", err)
	}

	blocked := make(map[string]struct{}, len(staticRoutes))
	for _, route := range staticRoutes {
		if route.Metric == RouteMetric {
			blocked[route.Prefix.String()] = struct{}{}
		}
	}

	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	b.staticBlocked = blocked
	b.staticPolicyVersion++

	for prefix, route := range b.learnedRoutes {
		if _, conflict := blocked[prefix]; conflict && !b.deleteLearnedRoute(ctx, prefix, route) {
			return fmt.Errorf("remove BGP route %s conflicting with static route", prefix)
		}
	}

	return nil
}
