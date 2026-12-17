// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"time"

	"github.com/ellanetworks/core/internal/kernel"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	bgppacket "github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"go.uber.org/zap"
)

// ribPollInterval is the interval between RIB polling cycles.
const ribPollInterval = 3 * time.Second

// startRIBPoller periodically syncs kernel routes with the GoBGP global RIB.
// It replaces the event-driven WatchEvent approach, which has an unavoidable
// deadlock on shutdown (see https://github.com/osrg/gobgp/issues/3366).
// It exits when ctx is cancelled.
func (b *BGPService) startRIBPoller(ctx context.Context) {
	ticker := time.NewTicker(ribPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.syncRoutes(ctx)
		}
	}
}

// syncRoutes performs a full reconciliation of kernel routes against the GoBGP
// global RIB. Routes present in the RIB that pass all filters are installed;
// previously learned routes no longer in the RIB are removed.
func (b *BGPService) syncRoutes(ctx context.Context) {
	// TryRLock so we never block a concurrent stopLocked (which holds mu
	// write-lock and waits for the poller to exit). If mu is write-locked we
	// simply skip this cycle; the next tick will retry.
	if !b.mu.TryRLock() {
		return
	}

	if !b.running || !b.routeLearningEnabled() {
		b.mu.RUnlock()

		return
	}

	server := b.server
	peers := b.peers
	filter := b.filter
	ownedPaths := maps.Clone(b.paths)
	n6AddrV4 := b.n6AddrV4
	b.mu.RUnlock()

	routes, err := b.collectRIBRoutes(ctx, server, peers, filter, ownedPaths, n6AddrV4)
	if err != nil {
		b.logger.Warn("failed to collect global RIB for route sync", zap.Error(err))

		return
	}

	b.reconcileRIBRoutes(ctx, routes, true)
}

// cleanStaleRoutes removes leftover metric-200 routes from a prior crash.
// Called before the BGP speaker starts so we begin with a clean slate.
func (b *BGPService) cleanStaleRoutes(ctx context.Context) error {
	staticRoutes, err := b.loadN6StaticRoutes(ctx)
	if err != nil {
		return fmt.Errorf("list N6 static routes: %w", err)
	}

	staticSet := make(map[StaticRoute]struct{}, len(staticRoutes))
	for _, route := range staticRoutes {
		staticSet[route] = struct{}{}
	}

	legacy, err := b.kernel.ListManagedRoutes(ctx, kernel.N6)
	if err != nil {
		return fmt.Errorf("list legacy Ella routes: %w", err)
	}

	for _, r := range legacy {
		if r.Priority != RouteMetric {
			continue
		}

		if _, static := staticSet[StaticRoute{Prefix: r.Destination, Gateway: r.Gateway, Metric: r.Priority}]; static {
			continue
		}

		if err := b.kernel.DeleteRoute(ctx, r.Destination, r.Gateway, r.Priority, kernel.N6); err != nil {
			return fmt.Errorf("delete legacy route %s via %s metric %d on N6: %w", r.Destination, r.Gateway, r.Priority, err)
		}

		b.logger.Info("removed unmatched legacy Ella route",
			zap.String("prefix", r.Destination.String()), zap.String("gateway", r.Gateway.String()),
			zap.Int("metric", r.Priority), zap.String("interface", "n6"), zap.Int("table", r.Table))
	}

	managed, err := b.kernel.ListBGPRoutes(ctx, kernel.N6)
	if err != nil {
		return fmt.Errorf("list stale BGP routes: %w", err)
	}

	for _, r := range managed {
		if err := b.kernel.DeleteBGPRoute(ctx, r.Destination, r.Gateway, r.Priority, kernel.N6); err != nil {
			return fmt.Errorf("delete BGP route %s via %s metric %d on N6: %w", r.Destination, r.Gateway, r.Priority, err)
		}

		b.learnedMu.Lock()

		prefix := r.Destination.String()
		if route, ok := b.learnedRoutes[prefix]; ok && route.gateway == r.Gateway {
			delete(b.learnedRoutes, prefix)
		}
		b.learnedMu.Unlock()

		b.logger.Info("removed stale BGP route",
			zap.String("prefix", r.Destination.String()), zap.String("gateway", r.Gateway.String()),
			zap.Int("metric", r.Priority), zap.String("interface", "n6"), zap.Int("table", r.Table))
	}

	return nil
}

func (b *BGPService) loadN6StaticRoutes(ctx context.Context) ([]StaticRoute, error) {
	if b.staticStore == nil {
		return nil, fmt.Errorf("N6 static route store is not configured")
	}

	return b.staticStore.ListN6StaticRoutes(ctx)
}

// removeAllLearnedRoutes removes learned routes from the kernel during Stop().
// Failed deletions remain in the in-memory map for retry.
func (b *BGPService) removeAllLearnedRoutes(ctx context.Context) {
	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	for prefix, route := range b.learnedRoutes {
		b.deleteLearnedRoute(ctx, prefix, route)
	}
}

func (b *BGPService) CleanupStoppedRoutes(ctx context.Context) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if b.running || b.kernel == nil {
		return
	}

	b.removeAllLearnedRoutes(ctx)
}

// removeLearnedRoutesForPeer removes learned routes from the kernel
// that were advertised by the given peer address and removes successfully
// deleted routes from the in-memory map. Called when a peer is removed during reconciliation.
func (b *BGPService) removeLearnedRoutesForPeer(ctx context.Context, peerAddr string) {
	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	for prefix, route := range b.learnedRoutes {
		if route.peer == peerAddr {
			b.deleteLearnedRoute(ctx, prefix, route)
		}
	}
}

// reEvaluateLearnedRoutes checks all currently learned routes against the
// current import prefix lists and safety filter, removing any that no longer
// match. Called after hot reconfiguration to enforce import policy changes.
// Must be called with mu held (for peers access).
func (b *BGPService) reEvaluateLearnedRoutes(ctx context.Context, peers []BGPPeer) {
	// Pre-load import prefixes for all peers outside learnedMu to avoid
	// holding the lock during DB queries.
	prefixCache := b.preloadImportPrefixes(ctx, peers)

	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	for prefix, route := range b.learnedRoutes {
		peerID := findPeerID(peers, route.peer)
		// Check safety filter first.
		if b.filter.overlapsAny(route.prefix) || !matchesPrefixList(route.prefix, prefixCache[peerID]) {
			b.deleteLearnedRoute(ctx, prefix, route)
		}
	}
}

// replayGlobalRIB iterates the GoBGP global RIB and installs any routes that
// now pass the import policy but were not previously learned. This handles the
// case where an import policy is widened (e.g. from "default route only" to
// "permit all"), which reEvaluateLearnedRoutes alone cannot handle because it
// only removes routes.
// Must be called with mu held (for server, peers, filter, paths access).
func (b *BGPService) replayGlobalRIB(ctx context.Context, peers []BGPPeer) {
	routes, err := b.collectRIBRoutes(ctx, b.server, peers, b.filter, b.paths, b.n6AddrV4)
	if err != nil {
		b.logger.Warn("failed to collect global RIB for replay", zap.Error(err))

		return
	}

	b.reconcileRIBRoutes(ctx, routes, false)
}

// preloadImportPrefixes loads and parses import prefix lists for all peers
// before acquiring learnedMu, so DB queries don't block route processing.
func (b *BGPService) preloadImportPrefixes(ctx context.Context, peers []BGPPeer) map[int][]ImportPrefix {
	cache := make(map[int][]ImportPrefix, len(peers))

	for _, p := range peers {
		entries, err := b.loadImportPrefixes(ctx, p.ID)
		if err != nil {
			b.logger.Warn("failed to preload import prefixes",
				zap.String("peer", p.Address), zap.Error(err))

			continue
		}

		cache[p.ID] = entries
	}

	return cache
}

// loadImportPrefixes fetches and parses the import prefix list for a peer.
func (b *BGPService) loadImportPrefixes(ctx context.Context, peerID int) ([]ImportPrefix, error) {
	rawEntries, err := b.importStore.ListImportPrefixes(ctx, peerID)
	if err != nil {
		return nil, err
	}

	entries := make([]ImportPrefix, 0, len(rawEntries))

	for _, raw := range rawEntries {
		network, err := netip.ParsePrefix(raw.Prefix)
		if err != nil {
			b.logger.Warn("skipping invalid import prefix", zap.String("prefix", raw.Prefix), zap.Error(err))

			continue
		}

		if !validRoutePrefix(network) {
			b.logger.Warn("skipping IPv4-mapped IPv6 import prefix", zap.String("prefix", raw.Prefix))

			continue
		}

		entries = append(entries, ImportPrefix{Prefix: network.Masked(), MaxLength: raw.MaxLength})
	}

	return entries, nil
}

// findPeerID returns the DB ID for the peer with the given address, or 0 if not found.
func findPeerID(peers []BGPPeer, address string) int {
	for _, p := range peers {
		if p.Address == address {
			return p.ID
		}
	}

	return 0
}

// extractPrefix returns the route destination from a path's NLRI.
func extractPrefix(path *apiutil.Path, family bgppacket.Family) (netip.Prefix, bool) {
	if path == nil || path.Family != family {
		return netip.Prefix{}, false
	}

	ipPrefix, ok := path.Nlri.(*bgppacket.IPAddrPrefix)
	if !ok || ipPrefix == nil || !validRoutePrefix(ipPrefix.Prefix) {
		return netip.Prefix{}, false
	}

	prefix := ipPrefix.Prefix

	switch family {
	case bgppacket.RF_IPv4_UC:
		if !prefix.Addr().Is4() {
			return netip.Prefix{}, false
		}
	case bgppacket.RF_IPv6_UC:
		if !prefix.Addr().Is6() {
			return netip.Prefix{}, false
		}
	default:
		return netip.Prefix{}, false
	}

	return prefix.Masked(), true
}

// extractNextHop returns the next-hop address from a path's attributes.
func extractNextHop(path *apiutil.Path) netip.Addr {
	for _, attr := range path.Attrs {
		if nh, ok := attr.(*bgppacket.PathAttributeNextHop); ok {
			return nh.Value
		}

		if mp, ok := attr.(*bgppacket.PathAttributeMpReachNLRI); ok {
			return mp.Nexthop
		}
	}

	return netip.Addr{}
}
