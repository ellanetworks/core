// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"maps"
	"net/netip"
	"time"

	"github.com/ellanetworks/core/internal/kernel"
	api "github.com/osrg/gobgp/v4/api"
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

	prefixCache := b.preloadImportPrefixes(ctx, peers)

	if ctx.Err() != nil {
		return
	}

	type ribEntry struct {
		prefix  netip.Prefix
		nextHop netip.Addr
		peer    string
	}

	var ribRoutes []ribEntry

	for _, family := range []bgppacket.Family{bgppacket.RF_IPv4_UC, bgppacket.RF_IPv6_UC} {
		err := server.ListPath(apiutil.ListPathRequest{
			TableType: api.TableType_TABLE_TYPE_GLOBAL,
			Family:    family,
		}, func(_ bgppacket.NLRI, paths []*apiutil.Path) {
			for _, path := range paths {
				if path.Withdrawal {
					continue
				}

				prefix, ok := extractPrefix(path, family)
				if !ok {
					b.logger.Debug("skipping route: invalid destination or address family",
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				if _, owned := ownedPaths[prefix.Masked().String()]; owned {
					b.logger.Debug("skipping route: locally originated",
						zap.String("prefix", prefix.String()),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				nextHop := extractNextHop(path)
				if !nextHop.IsValid() || nextHop == n6AddrV4 {
					b.logger.Debug("skipping route: invalid or own next-hop",
						zap.String("prefix", prefix.String()),
						zap.String("next_hop", nextHop.String()),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				if filter.overlapsAny(prefix) {
					b.logger.Debug("skipping route: rejected by safety filter",
						zap.String("prefix", prefix.String()),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				peerAddr := path.PeerAddress.String()
				peerID := findPeerID(peers, peerAddr)

				if peerID == 0 {
					b.logger.Debug("skipping route: peer not found",
						zap.String("prefix", prefix.String()),
						zap.String("peer", peerAddr))

					continue
				}

				entries := prefixCache[peerID]
				if len(entries) == 0 || !matchesPrefixList(prefix, entries) {
					b.logger.Debug("skipping route: not permitted by import policy",
						zap.String("prefix", prefix.String()),
						zap.String("peer", peerAddr))

					continue
				}

				b.logger.Debug("accepting route from peer",
					zap.String("prefix", prefix.String()),
					zap.String("next_hop", nextHop.String()),
					zap.String("peer", peerAddr))

				ribRoutes = append(ribRoutes, ribEntry{
					prefix:  prefix,
					nextHop: nextHop,
					peer:    peerAddr,
				})
			}
		})
		if err != nil {
			b.logger.Warn("failed to list global RIB for route sync", zap.Error(err))

			return
		}
	}

	if ctx.Err() != nil {
		return
	}

	ribSet := make(map[string]ribEntry, len(ribRoutes))
	for _, r := range ribRoutes {
		ribSet[r.prefix.String()] = r
	}

	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	// Remove routes no longer in the RIB.
	for prefixStr, lr := range b.learnedRoutes {
		if _, inRIB := ribSet[prefixStr]; !inRIB {
			b.logger.Debug("route withdrawn from RIB, removing from kernel",
				zap.String("prefix", prefixStr), zap.String("peer", lr.peer))

			err := b.kernel.DeleteRoute(ctx, lr.prefix, lr.gateway, bgpRouteMetric, kernel.N6)
			if err != nil {
				b.logger.Warn("failed to remove withdrawn BGP route",
					zap.String("prefix", prefixStr), zap.Error(err))
			}

			delete(b.learnedRoutes, prefixStr)

			b.logger.Info("removed BGP route (withdrawn)",
				zap.String("prefix", prefixStr), zap.String("peer", lr.peer))
		}
	}

	// Update routes whose gateway or peer changed.
	for prefixStr, lr := range b.learnedRoutes {
		r, ok := ribSet[prefixStr]
		if !ok {
			continue
		}

		if lr.gateway == r.nextHop && lr.peer == r.peer {
			continue
		}

		b.logger.Debug("route changed, updating in kernel",
			zap.String("prefix", prefixStr),
			zap.String("old_next_hop", lr.gateway.String()),
			zap.String("new_next_hop", r.nextHop.String()),
			zap.String("peer", r.peer))

		err := b.kernel.ReplaceRoute(ctx, r.prefix, r.nextHop, bgpRouteMetric, kernel.N6)
		if err != nil {
			b.logger.Warn("failed to update BGP route",
				zap.String("prefix", prefixStr), zap.Error(err))

			continue
		}

		b.learnedRoutes[prefixStr] = learnedRoute{
			prefix:  r.prefix,
			gateway: r.nextHop,
			peer:    r.peer,
		}

		b.logger.Info("updated BGP route",
			zap.String("prefix", prefixStr),
			zap.String("next_hop", r.nextHop.String()),
			zap.String("peer", r.peer),
		)
	}

	// Install new routes, respecting per-peer limits.
	peerCounts := make(map[string]int)
	for _, lr := range b.learnedRoutes {
		peerCounts[lr.peer]++
	}

	for _, r := range ribRoutes {
		prefixStr := r.prefix.String()

		if _, exists := b.learnedRoutes[prefixStr]; exists {
			continue
		}

		if peerCounts[r.peer] >= MaxLearnedRoutesPerPeer {
			b.logger.Debug("skipping route: peer limit reached",
				zap.String("prefix", prefixStr),
				zap.String("peer", r.peer),
				zap.Int("count", peerCounts[r.peer]))

			continue
		}

		b.logger.Debug("installing new route to kernel",
			zap.String("prefix", prefixStr),
			zap.String("next_hop", r.nextHop.String()),
			zap.String("peer", r.peer))

		err := b.kernel.ReplaceRoute(ctx, r.prefix, r.nextHop, bgpRouteMetric, kernel.N6)
		if err != nil {
			b.logger.Warn("failed to install BGP route",
				zap.String("prefix", prefixStr), zap.Error(err))

			continue
		}

		b.learnedRoutes[prefixStr] = learnedRoute{
			prefix:  r.prefix,
			gateway: r.nextHop,
			peer:    r.peer,
		}

		peerCounts[r.peer]++

		b.logger.Info("installed BGP route",
			zap.String("prefix", prefixStr),
			zap.String("next_hop", r.nextHop.String()),
			zap.String("peer", r.peer),
		)
	}
}

// cleanStaleRoutes removes leftover metric-200 routes from a prior crash.
// Called before the BGP speaker starts so we begin with a clean slate.
func (b *BGPService) cleanStaleRoutes(ctx context.Context) {
	managed, err := b.kernel.ListManagedRoutes(ctx, kernel.N6)
	if err != nil {
		b.logger.Warn("failed to list stale BGP routes", zap.Error(err))

		return
	}

	var count int

	for _, r := range managed {
		if r.Priority != bgpRouteMetric {
			continue
		}

		err := b.kernel.DeleteRoute(ctx, r.Destination, r.Gateway, r.Priority, kernel.N6)
		if err != nil {
			b.logger.Warn("failed to remove stale BGP route",
				zap.String("prefix", r.Destination.String()),
				zap.String("gateway", r.Gateway.String()), zap.Error(err))

			continue
		}

		count++
	}

	if count > 0 {
		b.logger.Info("cleaned stale BGP routes from prior run",
			zap.Int("count", count))
	}
}

// removeAllLearnedRoutes removes all learned routes from the kernel and
// clears the in-memory map. Called during Stop().
func (b *BGPService) removeAllLearnedRoutes(ctx context.Context) {
	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	for prefixStr, lr := range b.learnedRoutes {
		dst := lr.prefix

		err := b.kernel.DeleteRoute(ctx, dst, lr.gateway, bgpRouteMetric, kernel.N6)
		if err != nil {
			b.logger.Warn("failed to remove learned BGP route on stop",
				zap.String("prefix", prefixStr), zap.Error(err))
		}
	}

	if len(b.learnedRoutes) > 0 {
		b.logger.Info("removed all BGP-learned routes",
			zap.Int("count", len(b.learnedRoutes)))
	}

	b.learnedRoutes = make(map[string]learnedRoute)
}

// removeLearnedRoutesForPeer removes all learned routes from the kernel
// that were advertised by the given peer address and removes them from
// the in-memory map. Called when a peer is removed during reconciliation.
func (b *BGPService) removeLearnedRoutesForPeer(ctx context.Context, peerAddr string) {
	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	removed := 0

	for prefixStr, lr := range b.learnedRoutes {
		if lr.peer != peerAddr {
			continue
		}

		dst := lr.prefix

		err := b.kernel.DeleteRoute(ctx, dst, lr.gateway, bgpRouteMetric, kernel.N6)
		if err != nil {
			b.logger.Warn("failed to remove learned BGP route for deleted peer",
				zap.String("prefix", prefixStr), zap.String("peer", peerAddr), zap.Error(err))
		}

		delete(b.learnedRoutes, prefixStr)

		removed++
	}

	if removed > 0 {
		b.logger.Info("removed BGP-learned routes for deleted peer",
			zap.String("peer", peerAddr), zap.Int("count", removed))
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

	removed := 0

	for prefixStr, lr := range b.learnedRoutes {
		// Check safety filter first.
		dst := lr.prefix

		if b.filter.overlapsAny(dst) {
			err := b.kernel.DeleteRoute(ctx, dst, lr.gateway, bgpRouteMetric, kernel.N6)
			if err != nil {
				b.logger.Warn("failed to remove route rejected by updated filter",
					zap.String("prefix", prefixStr), zap.Error(err))
			}

			delete(b.learnedRoutes, prefixStr)

			removed++

			continue
		}

		// Check per-peer import prefix list.
		peerID := findPeerID(peers, lr.peer)
		entries := prefixCache[peerID]

		if len(entries) == 0 || !matchesPrefixList(dst, entries) {
			err := b.kernel.DeleteRoute(ctx, dst, lr.gateway, bgpRouteMetric, kernel.N6)
			if err != nil {
				b.logger.Warn("failed to remove route no longer matching import policy",
					zap.String("prefix", prefixStr), zap.Error(err))
			}

			delete(b.learnedRoutes, prefixStr)

			removed++
		}
	}

	if removed > 0 {
		b.logger.Info("re-evaluated learned routes after reconfigure",
			zap.Int("removed", removed), zap.Int("remaining", len(b.learnedRoutes)))
	}
}

// replayGlobalRIB iterates the GoBGP global RIB and installs any routes that
// now pass the import policy but were not previously learned. This handles the
// case where an import policy is widened (e.g. from "default route only" to
// "permit all"), which reEvaluateLearnedRoutes alone cannot handle because it
// only removes routes.
// Must be called with mu held (for server, peers, filter, paths access).
func (b *BGPService) replayGlobalRIB(ctx context.Context, peers []BGPPeer) {
	prefixCache := b.preloadImportPrefixes(ctx, peers)

	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	// Build per-peer counts from existing learned routes for limit enforcement.
	peerCounts := make(map[string]int)

	for _, lr := range b.learnedRoutes {
		peerCounts[lr.peer]++
	}

	installed := 0

	for _, family := range []bgppacket.Family{bgppacket.RF_IPv4_UC, bgppacket.RF_IPv6_UC} {
		err := b.server.ListPath(apiutil.ListPathRequest{
			TableType: api.TableType_TABLE_TYPE_GLOBAL,
			Family:    family,
		}, func(nlri bgppacket.NLRI, paths []*apiutil.Path) {
			for _, path := range paths {
				if path.Withdrawal {
					continue
				}

				prefix, ok := extractPrefix(path, family)
				if !ok {
					b.logger.Debug("skipping route during replay: invalid destination or address family",
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				prefixStr := prefix.String()

				// Skip if already learned.
				if _, exists := b.learnedRoutes[prefixStr]; exists {
					continue
				}

				// Skip locally-originated routes.
				if _, owned := b.paths[prefix.Masked().String()]; owned {
					b.logger.Debug("skipping route during replay: locally originated",
						zap.String("prefix", prefixStr),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				nextHop := extractNextHop(path)
				if !nextHop.IsValid() {
					b.logger.Debug("skipping route during replay: invalid next-hop",
						zap.String("prefix", prefixStr),
						zap.String("next_hop", nextHop.String()),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				// Skip routes with our own next-hop.
				if nextHop == b.n6AddrV4 {
					b.logger.Debug("skipping route during replay: own next-hop",
						zap.String("prefix", prefixStr),
						zap.String("next_hop", nextHop.String()),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				// Safety filter.
				if b.filter.overlapsAny(prefix) {
					b.logger.Debug("skipping route during replay: rejected by safety filter",
						zap.String("prefix", prefixStr),
						zap.String("peer", path.PeerAddress.String()))

					continue
				}

				peerAddr := path.PeerAddress.String()
				peerID := findPeerID(peers, peerAddr)

				if peerID == 0 {
					b.logger.Debug("skipping route during replay: peer not found",
						zap.String("prefix", prefixStr),
						zap.String("peer", peerAddr))

					continue
				}

				entries := prefixCache[peerID]

				if len(entries) == 0 || !matchesPrefixList(prefix, entries) {
					b.logger.Debug("skipping route during replay: not permitted by import policy",
						zap.String("prefix", prefixStr),
						zap.String("peer", peerAddr))

					continue
				}

				if peerCounts[peerAddr] >= MaxLearnedRoutesPerPeer {
					b.logger.Debug("skipping route during replay: peer limit reached",
						zap.String("prefix", prefixStr),
						zap.String("peer", peerAddr),
						zap.Int("count", peerCounts[peerAddr]))

					continue
				}

				b.logger.Debug("installing route during RIB replay",
					zap.String("prefix", prefixStr),
					zap.String("next_hop", nextHop.String()),
					zap.String("peer", peerAddr))

				err := b.kernel.ReplaceRoute(ctx, prefix, nextHop, bgpRouteMetric, kernel.N6)
				if err != nil {
					b.logger.Warn("failed to install route during RIB replay",
						zap.String("prefix", prefixStr), zap.Error(err))

					continue
				}

				b.learnedRoutes[prefixStr] = learnedRoute{
					prefix:  prefix,
					gateway: nextHop,
					peer:    peerAddr,
				}

				peerCounts[peerAddr]++
				installed++
			}
		})
		if err != nil {
			b.logger.Warn("failed to list global RIB for replay", zap.Error(err))

			return
		}
	}

	if installed > 0 {
		b.logger.Info("installed routes from RIB replay after policy change",
			zap.Int("installed", installed), zap.Int("total", len(b.learnedRoutes)))
	}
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
			b.logger.Warn("skipping invalid import prefix",
				zap.String("prefix", raw.Prefix), zap.Error(err))

			continue
		}

		if !validRoutePrefix(network) {
			b.logger.Warn("skipping IPv4-mapped IPv6 import prefix",
				zap.String("prefix", raw.Prefix))

			continue
		}

		entries = append(entries, ImportPrefix{
			Prefix:    network.Masked(),
			MaxLength: raw.MaxLength,
		})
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
