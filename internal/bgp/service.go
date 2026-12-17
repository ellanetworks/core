// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/netutil"
	api "github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	"github.com/osrg/gobgp/v4/pkg/config/oc"
	bgppacket "github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobgp "github.com/osrg/gobgp/v4/pkg/server"
	"github.com/vishvananda/netlink"
	"go.uber.org/zap"
)

const defaultListenPort int32 = 179

const RouteMetric = 200

// MaxLearnedRoutesPerPeer is the maximum number of BGP-learned routes installed
// in the kernel for a single peer, across both address families.
// This prevents a misconfigured or malicious peer from flooding the kernel
// routing table.
const MaxLearnedRoutesPerPeer = 1000

const maxReceivedPrefixesPerPeerFamily = 1000

// ownedPath tracks an advertised prefix and its owner.
type ownedPath struct {
	prefix netip.Prefix
	owner  string
}

// learnedRoute tracks a BGP-learned route installed in the kernel.
type learnedRoute struct {
	prefix  netip.Prefix
	gateway netip.Addr
	peer    string // peer address that advertised this route
}

type StaticRoute struct {
	Prefix  netip.Prefix
	Gateway netip.Addr
	Metric  int
}

type StaticRouteStore interface {
	ListN6StaticRoutes(ctx context.Context) ([]StaticRoute, error)
}

// BGPService manages the embedded BGP speaker.
//
// Lock hierarchy (acquire in this order to avoid deadlocks):
//
//	mu          — protects server, running, advertising, settings, peers, paths
//	learnedMu   — protects learnedRoutes
//
// Never acquire mu while holding learnedMu. Code that needs both must acquire
// mu first, then learnedMu. syncRoutes snapshots mu-protected fields
// under mu.TryRLock, releases it, then acquires learnedMu alone.
type BGPService struct {
	server      *gobgp.BgpServer
	mu          sync.RWMutex
	running     bool
	advertising bool // false when NAT is enabled — suppresses route announcements
	settings    BGPSettings
	peers       []BGPPeer
	paths       map[string]ownedPath // keyed by IP string e.g. "10.45.0.3"
	n6AddrV4    netip.Addr           // IPv4 address of N6 interface
	n6AddrV6    netip.Addr           // IPv6 address of N6 interface
	n6Interface string               // name of the N6 interface, for VRF resolution
	bindDevice  string
	logger      *zap.Logger
	listenPort  int32

	// Route learning dependencies (optional — nil means route learning is disabled)
	kernel          kernel.BGPKernel
	staticStore     StaticRouteStore
	importStore     ImportPrefixStore
	filter          *RouteFilter
	baseFilter      *RouteFilter
	n6SafetySubnets []netip.Prefix
	blockImports    bool

	// learnedMu protects learnedRoutes. Acquired after mu when both are needed.
	learnedMu           sync.RWMutex
	learnedRoutes       map[string]learnedRoute // keyed by prefix string e.g. "0.0.0.0/0"
	staticBlocked       map[string]struct{}
	staticPolicyVersion uint64
	cancelPoller        context.CancelFunc
	pollerDone          chan struct{}
}

// Option configures the BGP service.
type Option func(*BGPService)

// WithKernel sets the kernel interface for installing learned routes.
func WithKernel(k kernel.BGPKernel) Option {
	return func(b *BGPService) { b.kernel = k }
}

func WithStaticRouteStore(s StaticRouteStore) Option {
	return func(b *BGPService) { b.staticStore = s }
}

// WithImportPrefixStore sets the store for loading per-peer import prefix lists.
func WithImportPrefixStore(s ImportPrefixStore) Option {
	return func(b *BGPService) { b.importStore = s }
}

// WithRouteFilter sets the safety rejection filter for learned routes.
func WithRouteFilter(f *RouteFilter) Option {
	return func(b *BGPService) { b.filter, b.baseFilter = f, f }
}

func WithN6Interface(name string) Option {
	return func(b *BGPService) { b.n6Interface = name }
}

// UpdateFilter replaces the safety rejection filter and re-evaluates all
// learned routes against the new filter. Routes that now match a reject
// prefix are immediately removed from the kernel.
func (b *BGPService) UpdateFilter(ctx context.Context, f *RouteFilter) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.baseFilter = f
	b.applyFilterLocked(ctx)
}

func (b *BGPService) ProtectN6Subnets(ctx context.Context, subnets []netip.Prefix) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.n6SafetySubnets = slices.Clone(subnets)
	b.blockImports = false
	b.applyFilterLocked(ctx)
}

func (b *BGPService) BlockRouteImports(ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.blockImports = true
	b.applyFilterLocked(ctx)
}

func (b *BGPService) applyFilterLocked(ctx context.Context) {
	base := b.baseFilter
	if base == nil {
		base = b.filter
	}

	var prefixes []netip.Prefix
	if base != nil {
		prefixes = append(prefixes, base.RejectPrefixes...)
	}

	prefixes = append(prefixes, b.n6SafetySubnets...)
	if b.blockImports {
		prefixes = append(prefixes, netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0"))
	}

	if base == nil && len(prefixes) == 0 {
		b.filter = nil
		return
	}

	b.filter = &RouteFilter{RejectPrefixes: prefixes}

	if !b.running || !b.routeLearningEnabled() {
		return
	}

	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	removed := 0

	for prefixStr, lr := range b.learnedRoutes {
		dst := lr.prefix

		if b.filter.overlapsAny(dst) {
			err := b.kernel.DeleteBGPRoute(ctx, dst, lr.gateway, RouteMetric, kernel.N6)
			if err != nil {
				b.logger.Warn("failed to remove route rejected by updated filter",
					zap.String("prefix", prefixStr), zap.Error(err))

				continue
			}

			delete(b.learnedRoutes, prefixStr)

			removed++
		}
	}

	if removed > 0 {
		b.logger.Info("removed learned routes after filter update",
			zap.Int("removed", removed), zap.Int("remaining", len(b.learnedRoutes)))
	}
}

// New creates a BGPService. Does not start the speaker.
func New(n6AddrV4 netip.Addr, n6AddrV6 netip.Addr, logger *zap.Logger, opts ...Option) *BGPService {
	b := &BGPService{
		n6AddrV4:      n6AddrV4,
		n6AddrV6:      n6AddrV6,
		logger:        logger,
		listenPort:    defaultListenPort,
		paths:         make(map[string]ownedPath),
		learnedRoutes: make(map[string]learnedRoute),
		staticBlocked: make(map[string]struct{}),
	}

	for _, opt := range opts {
		opt(b)
	}

	return b
}

// SetListenPort overrides the BGP listen port. Use -1 in tests to disable TCP listening.
func (b *BGPService) SetListenPort(port int32) {
	b.listenPort = port
}

// InjectLearnedRouteForTest adds a learned route to the in-memory map without
// actually installing it in the kernel. Used by tests to set up state before
// testing reconfiguration and cleanup methods.
func (b *BGPService) InjectLearnedRouteForTest(prefix netip.Prefix, gateway netip.Addr, peer string) {
	b.learnedMu.Lock()
	defer b.learnedMu.Unlock()

	b.learnedRoutes[prefix.String()] = learnedRoute{
		prefix:  prefix,
		gateway: gateway,
		peer:    peer,
	}
}

// Start initializes the GoBGP server with the given settings and peers.
// The RIB starts empty; subscriber /32 routes are populated by the
// Reconciler (see reconciler.go), which is the single authority on
// which leases this node advertises. When advertising is false (NAT
// enabled), the BGP speaker starts but subsequent Announce calls are
// no-ops.
func (b *BGPService) Start(ctx context.Context, settings BGPSettings, peers []BGPPeer, advertising bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.running {
		return fmt.Errorf("BGP service is already running")
	}

	b.paths = make(map[string]ownedPath)
	b.advertising = advertising

	return b.startLocked(ctx, settings, b.withAvailablePasswords(peers))
}

func (b *BGPService) withAvailablePasswords(desired []BGPPeer) []BGPPeer {
	current := make(map[string]BGPPeer, len(b.peers))
	for _, p := range b.peers {
		current[p.Address] = p
	}

	out := make([]BGPPeer, 0, len(desired))

	for _, p := range desired {
		if !p.PasswordUnavailable {
			out = append(out, p)
			continue
		}

		if kept, ok := current[p.Address]; ok && kept.ID == p.ID && kept.RemoteAS == p.RemoteAS && kept.HoldTime == p.HoldTime &&
			kept.Description == p.Description {
			out = append(out, kept)
			continue
		}

		b.logger.Warn("Not adding a BGP peer until this node can decrypt its password", zap.Int("id", p.ID), zap.String("address", p.Address))
	}

	return out
}

// resolveListenPort returns the TCP port for the BGP speaker.
// If a test override is set (listenPort != defaultListenPort), it takes precedence.
// Otherwise, the port is parsed from settings.ListenAddress (e.g. ":179", "0.0.0.0:1179").
func (b *BGPService) resolveListenPort(settings BGPSettings) int32 {
	if b.listenPort != defaultListenPort {
		return b.listenPort
	}

	if settings.ListenAddress != "" {
		_, portStr, err := net.SplitHostPort(settings.ListenAddress)
		if err == nil {
			port, err := strconv.ParseInt(portStr, 10, 32)
			if err == nil {
				return int32(port)
			}
		}
	}

	return defaultListenPort
}

// resolveListenAddresses returns the local addresses the speaker accepts
// sessions on, taken from the host part of settings.ListenAddress. A nil result
// means every address, which is what GoBGP defaults to.
func resolveListenAddresses(settings BGPSettings) []string {
	if settings.ListenAddress == "" {
		return nil
	}

	host, _, err := net.SplitHostPort(settings.ListenAddress)
	if err != nil || host == "" {
		return nil
	}

	addr, err := netip.ParseAddr(host)
	if err != nil || addr.IsUnspecified() {
		return nil
	}

	return []string{addr.String()}
}

// routeLearningEnabled returns true if the service has all dependencies
// needed to learn routes from peers and install them in the kernel.
func (b *BGPService) routeLearningEnabled() bool {
	return b.kernel != nil && b.importStore != nil && b.filter != nil
}

func (b *BGPService) vrfContext(settings BGPSettings) (string, error) {
	if settings.ListenAddress != "" {
		host, _, err := net.SplitHostPort(settings.ListenAddress)
		if err != nil {
			return "", fmt.Errorf("parse BGP listen address: %w", err)
		}

		if host != "" {
			addr, err := netip.ParseAddr(host)
			if err != nil {
				return "", fmt.Errorf("parse BGP listen host: %w", err)
			}

			if !addr.IsUnspecified() {
				return vrfDeviceForLocalAddress(addr)
			}
		}
	}

	if b.n6Interface == "" {
		return "", nil
	}

	device, err := netutil.VRFDeviceForInterface(b.n6Interface)
	if err != nil {
		return "", fmt.Errorf("resolve VRF for BGP interface %s: %w", b.n6Interface, err)
	}

	return device, nil
}

func vrfDeviceForLocalAddress(addr netip.Addr) (string, error) {
	if addr.IsLoopback() {
		return "", nil
	}

	addrs, err := netutil.AddrList(nil, netlink.FAMILY_ALL)
	if err != nil {
		return "", fmt.Errorf("list addresses for BGP listen host %s: %w", addr, err)
	}

	for _, entry := range addrs {
		if !entry.IP.Equal(net.IP(addr.AsSlice())) {
			continue
		}

		link, err := netutil.LinkByIndex(entry.LinkIndex)
		if err != nil {
			return "", fmt.Errorf("resolve interface for BGP listen host %s: %w", addr, err)
		}

		master, err := netutil.VRFMasterOf(link)
		if err != nil {
			return "", err
		}

		if master == nil {
			return "", nil
		}

		return master.Attrs().Name, nil
	}

	return "", fmt.Errorf("BGP listen host %s is not assigned to a local interface", addr)
}

func (b *BGPService) ReconcileVRF(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.running {
		return nil
	}

	device, resolveErr := b.vrfContext(b.settings)
	if resolveErr == nil && device == b.bindDevice {
		return nil
	}

	if err := b.stopLocked(ctx); err != nil {
		return fmt.Errorf("stop BGP after routing domain change: %w", err)
	}

	if resolveErr != nil {
		return fmt.Errorf("resolve active BGP routing domain: %w", resolveErr)
	}

	return fmt.Errorf("BGP routing domain changed to %q; stopped until it can restart with the new binding", device)
}

// startLocked starts the GoBGP server. Must be called with mu held.
// The RIB starts empty (or replays the existing in-memory paths map on a
// reconfigure-restart). Subscriber routes are populated by the Reconciler.
func (b *BGPService) startLocked(ctx context.Context, settings BGPSettings, peers []BGPPeer) error {
	if err := validatePeerPasswords(peers); err != nil {
		return err
	}

	routerID := settings.RouterID
	if routerID == "" {
		return fmt.Errorf("no router ID configured")
	}

	listenPort := b.resolveListenPort(settings)
	listenAddresses := resolveListenAddresses(settings)

	bindDevice, err := b.vrfContext(settings)
	if err != nil {
		return fmt.Errorf("resolve BGP routing domain: %w", err)
	}

	// Clean stale BGP routes from a prior crash before starting the speaker.
	if b.routeLearningEnabled() {
		if err := b.cleanStaleRoutes(ctx); err != nil {
			return fmt.Errorf("clean stale BGP routes: %w", err)
		}
	}

	s := gobgp.NewBgpServer(gobgp.GrpcListenAddress(""))
	go s.Serve()

	// Families restricts which address families GoBGP allocates routing
	// tables for.
	families := []uint32{
		uint32(oc.AfiSafiTypeToIntMap[oc.AFI_SAFI_TYPE_IPV4_UNICAST]),
		uint32(oc.AfiSafiTypeToIntMap[oc.AFI_SAFI_TYPE_IPV6_UNICAST]),
	}

	b.bindDevice = bindDevice

	err = s.StartBgp(ctx, &api.StartBgpRequest{
		Global: &api.Global{
			Asn:             uint32(settings.LocalAS),
			RouterId:        routerID,
			ListenPort:      listenPort,
			ListenAddresses: listenAddresses,
			Families:        families,
			BindToDevice:    b.bindDevice,
		},
	})
	if err != nil {
		s.Stop()

		return fmt.Errorf("failed to start BGP speaker: %w", err)
	}

	if err := configureExportPolicy(ctx, s); err != nil {
		s.Stop()

		return err
	}

	for _, peer := range peers {
		if err := b.addPeer(ctx, s, peer); err != nil {
			s.Stop()

			return fmt.Errorf("failed to add BGP peer %s: %w", peer.Address, err)
		}
	}

	if b.paths == nil {
		b.paths = make(map[string]ownedPath)
	}

	if !b.advertising {
		b.logger.Info("Route advertisement suppressed (NAT is enabled)")
	} else {
		for _, op := range b.paths {
			if !b.nextHopValidFor(op.prefix) {
				continue
			}

			if err := b.announcePathPrefix(s, op.prefix); err != nil {
				b.logger.Warn("failed to re-announce route after restart",
					zap.String("prefix", op.prefix.String()), zap.Error(err))
			}
		}
	}

	b.server = s
	b.running = true
	b.settings = settings
	b.peers = clonePeers(peers)

	// Start RIB polling for route learning. This replaces the event-driven
	// WatchEvent approach which has an unavoidable shutdown deadlock.
	if b.routeLearningEnabled() {
		pollCtx, cancel := context.WithCancel(context.Background())
		b.cancelPoller = cancel

		done := make(chan struct{})
		b.pollerDone = done

		go func() {
			defer close(done)

			b.startRIBPoller(pollCtx)
		}()
	}

	listen := "all addresses"
	if len(listenAddresses) == 1 {
		listen = listenAddresses[0]
	}

	b.logger.Info("BGP service started",
		zap.Int("local_as", settings.LocalAS),
		zap.String("router_id", routerID),
		zap.Int("peer_count", len(peers)),
		zap.String("listening", listen),
		zap.Int("routes", len(b.paths)),
	)

	return nil
}

// stopLocked shuts down the GoBGP server. Must be called with mu held.
//
// The poller must fully exit before StopBgp is called, because any in-flight
// mgmtOperation (e.g. ListPath) would block forever once Serve() exits.
// This is safe because syncRoutes uses TryRLock — it never blocks on mu,
// so waiting here (with mu write-locked) cannot deadlock.
func (b *BGPService) stopLocked(ctx context.Context) error {
	if !b.running {
		return nil
	}

	b.running = false

	// Stop the RIB poller and wait for it to exit before stopping GoBGP.
	if b.cancelPoller != nil {
		b.cancelPoller()
		b.cancelPoller = nil
		<-b.pollerDone
		b.pollerDone = nil
	}

	// Remove all learned routes from the kernel.
	b.removeAllLearnedRoutes(ctx)

	err := b.server.StopBgp(ctx, &api.StopBgpRequest{})
	if err != nil {
		return fmt.Errorf("failed to stop BGP speaker: %w", err)
	}

	b.server = nil
	b.logger.Info("BGP service stopped")

	return nil
}

// Stop gracefully shuts down the BGP speaker.
func (b *BGPService) Stop() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.stopLocked(context.Background())
}

// Restart starts the BGP speaker again after a prior Stop, reusing the last
// settings and peers captured by Start. The RIB is cleared before restart so
// the reconciler's next tick is the authoritative source of advertised /32s —
// leases may have shifted to other nodes while this node was stopped, and
// replaying stale paths would briefly mis-advertise.
//
// Idempotent: a no-op if the speaker is already running, and also a no-op if
// Start was never called successfully.
func (b *BGPService) Restart(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.running {
		return nil
	}

	if b.settings.LocalAS == 0 {
		return nil
	}

	b.paths = make(map[string]ownedPath)

	return b.startLocked(ctx, b.settings, b.peers)
}

// Announce adds a /32 route for the given IP to the BGP RIB.
// It is a no-op if the service is not running or not advertising (NAT enabled).
// Announce advertises a route for the given prefix (a per-UE /32 or /64, or an
// operator-provisioned framed route; TS 23.501 §5.6.14). It is a no-op if the
// service is not running or not advertising (NAT enabled).
func (b *BGPService) Announce(prefix netip.Prefix, owner string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.running || !b.advertising {
		return nil
	}

	prefix = prefix.Masked()

	if err := b.announcePathPrefix(b.server, prefix); err != nil {
		return err
	}

	b.paths[prefix.String()] = ownedPath{prefix: prefix, owner: owner}

	return nil
}

// Withdraw removes the route for the given prefix from the BGP RIB.
// It is a no-op if the service is not running or not advertising (NAT enabled).
func (b *BGPService) Withdraw(prefix netip.Prefix) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.running || !b.advertising {
		return nil
	}

	prefix = prefix.Masked()

	if err := b.withdrawPathPrefix(b.server, prefix); err != nil {
		return err
	}

	delete(b.paths, prefix.String())

	return nil
}

// Reconfigure applies new settings/peers. If the local AS, router ID, or listen
// address changed, a full restart is required. On failure, the previous working
// config is restored (reverter pattern).
func (b *BGPService) Reconfigure(ctx context.Context, settings BGPSettings, peers []BGPPeer) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.running {
		return nil
	}

	peers = b.withAvailablePasswords(peers)

	if err := validatePeerPasswords(peers); err != nil {
		return err
	}

	needsRestart := settings.LocalAS != b.settings.LocalAS ||
		settings.RouterID != b.settings.RouterID ||
		settings.ListenAddress != b.settings.ListenAddress

	if needsRestart {
		oldSettings := b.settings
		oldPeers := b.peers

		if err := b.stopLocked(ctx); err != nil {
			return fmt.Errorf("failed to stop BGP for reconfigure: %w", err)
		}

		// Try starting with new settings (replays paths from in-memory map).
		err := b.startLocked(ctx, settings, peers)
		if err != nil {
			// Rollback: restore previous working config.
			rollbackErr := b.startLocked(ctx, oldSettings, oldPeers)
			if rollbackErr != nil {
				return fmt.Errorf("reconfigure failed: %w; rollback also failed: %w", err, rollbackErr)
			}

			return fmt.Errorf("reconfigure failed, rolled back to previous config: %w", err)
		}
	} else {
		err := b.reconcilePeers(ctx, peers)

		if b.routeLearningEnabled() {
			b.reEvaluateLearnedRoutes(ctx, b.peers)
			b.replayGlobalRIB(ctx, b.peers)
		}

		if err != nil {
			return err
		}

		b.settings = settings
	}

	return nil
}

// GetStatus returns the live peer session states of the BGP speaker.
func (b *BGPService) GetStatus(ctx context.Context) (*BGPStatus, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if !b.running {
		return &BGPStatus{}, nil
	}

	peerStatuses, err := b.listPeerStatusesLocked(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get peer statuses: %w", err)
	}

	return &BGPStatus{
		Peers: peerStatuses,
	}, nil
}

// GetRoutes returns the currently advertised routes, sorted by prefix.
func (b *BGPService) GetRoutes() ([]BGPRoute, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if !b.running {
		return nil, nil
	}

	routes, err := b.listRoutesLocked()
	if err != nil {
		return nil, err
	}

	sort.Slice(routes, func(i, j int) bool {
		return routes[i].Prefix < routes[j].Prefix
	})

	return routes, nil
}

// GetLearnedRoutes returns the currently installed BGP-learned routes, sorted by prefix.
func (b *BGPService) GetLearnedRoutes() []LearnedRoute {
	b.learnedMu.RLock()
	defer b.learnedMu.RUnlock()

	routes := make([]LearnedRoute, 0, len(b.learnedRoutes))

	for _, lr := range b.learnedRoutes {
		routes = append(routes, LearnedRoute{
			Prefix:  lr.prefix.String(),
			NextHop: lr.gateway.String(),
			Peer:    lr.peer,
		})
	}

	sort.Slice(routes, func(i, j int) bool {
		return routes[i].Prefix < routes[j].Prefix
	})

	return routes
}

// CountLearnedRoutesByPeer returns the number of learned routes from a specific peer address.
func (b *BGPService) CountLearnedRoutesByPeer(peerAddr string) int {
	b.learnedMu.RLock()
	defer b.learnedMu.RUnlock()

	count := 0

	for _, lr := range b.learnedRoutes {
		if lr.peer == peerAddr {
			count++
		}
	}

	return count
}

// LearnedRouteCountsByPeer returns a map from peer address to learned route count.
// More efficient than calling CountLearnedRoutesByPeer per peer.
func (b *BGPService) LearnedRouteCountsByPeer() map[string]int {
	b.learnedMu.RLock()
	defer b.learnedMu.RUnlock()

	counts := make(map[string]int, len(b.learnedRoutes))

	for _, lr := range b.learnedRoutes {
		counts[lr.peer]++
	}

	return counts
}

// N6Addresses returns the cached N6 next-hop addresses.
func (b *BGPService) N6Addresses() (netip.Addr, netip.Addr) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return b.n6AddrV4, b.n6AddrV6
}

// UpdateN6Addresses refreshes the cached N6 next-hops and re-announces live
// routes with them. Paths whose family no longer has a next-hop are withdrawn
// from the RIB but kept in the paths map, so they are announced again once
// an address returns.
func (b *BGPService) UpdateN6Addresses(v4, v6 netip.Addr) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.n6AddrV4 == v4 && b.n6AddrV6 == v6 {
		return nil
	}

	v4Lost := b.n6AddrV4.IsValid() && !v4.IsValid()
	v6Lost := b.n6AddrV6.IsValid() && !v6.IsValid()

	if !b.running {
		b.n6AddrV4 = v4
		b.n6AddrV6 = v6

		return nil
	}

	if v4Lost || v6Lost {
		b.withdrawPathsLosingNextHop(v4Lost, v6Lost)
	}

	b.n6AddrV4 = v4
	b.n6AddrV6 = v6

	for _, op := range b.paths {
		if !b.nextHopValidFor(op.prefix) {
			continue
		}

		if err := b.announcePathPrefix(b.server, op.prefix); err != nil {
			b.logger.Warn("failed to re-announce route with new N6 address",
				zap.String("prefix", op.prefix.String()), zap.Error(err))
		}
	}

	return nil
}

// nextHopValidFor reports whether a next-hop address is currently cached for
// the address family of prefix.
func (b *BGPService) nextHopValidFor(prefix netip.Prefix) bool {
	if prefix.Addr().Is6() {
		return b.n6AddrV6.IsValid()
	}

	return b.n6AddrV4.IsValid()
}

// withdrawPathsLosingNextHop withdraws every advertised path whose family is
// about to lose its next-hop. Must be called with mu held, before the cached
// addresses are replaced, and only while the speaker is running.
func (b *BGPService) withdrawPathsLosingNextHop(v4Lost, v6Lost bool) {
	withdrawn := 0

	for _, op := range b.paths {
		lost := v4Lost
		if op.prefix.Addr().Is6() {
			lost = v6Lost
		}

		if !lost {
			continue
		}

		if err := b.withdrawPathPrefix(b.server, op.prefix); err != nil {
			b.logger.Warn("failed to withdraw route whose N6 next-hop disappeared",
				zap.String("prefix", op.prefix.String()), zap.Error(err))

			continue
		}

		withdrawn++
	}

	if withdrawn > 0 {
		b.logger.Warn("withdrew routes that lost their N6 next-hop; they are re-announced when an address returns",
			zap.Int("routes", withdrawn))
	}
}

// IsRunning returns true if the BGP speaker is currently active.
func (b *BGPService) IsRunning() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return b.running
}

// IsAdvertising returns true if the BGP speaker is running and advertising
// subscriber routes. Returns false when NAT is enabled.
func (b *BGPService) IsAdvertising() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return b.running && b.advertising
}

// SetAdvertising toggles whether the BGP speaker advertises subscriber /32
// routes. On disable, all paths are withdrawn immediately and the map is
// cleared (no waiting for the reconciler). On enable, the flag flips and
// the reconciler's next tick populates the RIB from the lease table. It
// is a no-op if the service is not running or the flag is unchanged.
func (b *BGPService) SetAdvertising(advertising bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.running || b.advertising == advertising {
		return
	}

	b.advertising = advertising

	if advertising {
		b.logger.Info("BGP route advertising enabled; reconciler will repopulate RIB")
		return
	}

	for _, op := range b.paths {
		if err := b.withdrawPathPrefix(b.server, op.prefix); err != nil {
			b.logger.Warn("failed to withdraw route after disabling advertising",
				zap.String("prefix", op.prefix.String()), zap.Error(err))
		}
	}

	b.paths = make(map[string]ownedPath)

	b.logger.Info("BGP route advertising suppressed (NAT enabled)")
}

// Paths returns a snapshot of the current BGP RIB keyed by prefix string.
// Each value is the subscriber IMSI that owns that prefix. Used by the
// Reconciler to diff against the desired lease set.
func (b *BGPService) Paths() map[string]string {
	b.mu.RLock()
	defer b.mu.RUnlock()

	out := make(map[string]string, len(b.paths))
	for prefix, op := range b.paths {
		out[prefix] = op.owner
	}

	return out
}

// addPeer adds a single peer to the GoBGP server.
func (b *BGPService) addPeer(ctx context.Context, s *gobgp.BgpServer, peer BGPPeer) error {
	if err := ValidatePassword(peer.Password); err != nil {
		return err
	}

	var transport *api.Transport

	if device := b.bindDevice; device != "" {
		transport = &api.Transport{BindInterface: device}
	}

	p := &api.Peer{
		Conf: &api.PeerConf{
			NeighborAddress: peer.Address,
			PeerAsn:         uint32(peer.RemoteAS),
			Description:     peer.Description,
			AuthPassword:    peer.Password,
		},
		Transport: transport,
		EbgpMultihop: &api.EbgpMultihop{
			Enabled:     true,
			MultihopTtl: 255,
		},
		GracefulRestart: &api.GracefulRestart{
			Enabled:     true,
			RestartTime: 300,
		},
		Timers: &api.Timers{
			Config: &api.TimersConfig{
				HoldTime:                     uint64(peer.HoldTime),
				MinimumAdvertisementInterval: 0,
			},
		},
		AfiSafis: []*api.AfiSafi{
			{
				Config: &api.AfiSafiConfig{
					Family: &api.Family{
						Afi:  api.Family_AFI_IP,
						Safi: api.Family_SAFI_UNICAST,
					},
					Enabled: true,
				},
				MpGracefulRestart: &api.MpGracefulRestart{
					Config: &api.MpGracefulRestartConfig{Enabled: true},
				},
				PrefixLimits: &api.PrefixLimit{MaxPrefixes: maxReceivedPrefixesPerPeerFamily},
			},
			{
				Config: &api.AfiSafiConfig{
					Family: &api.Family{
						Afi:  api.Family_AFI_IP6,
						Safi: api.Family_SAFI_UNICAST,
					},
					Enabled: true,
				},
				MpGracefulRestart: &api.MpGracefulRestart{
					Config: &api.MpGracefulRestartConfig{Enabled: true},
				},
				PrefixLimits: &api.PrefixLimit{MaxPrefixes: maxReceivedPrefixesPerPeerFamily},
			},
		},
	}

	return s.AddPeer(ctx, &api.AddPeerRequest{Peer: p})
}

func (b *BGPService) buildPath(prefix netip.Prefix) (*apiutil.Path, error) {
	family := bgppacket.RF_IPv4_UC

	if prefix.Addr().Is6() {
		family = bgppacket.RF_IPv6_UC
	}

	nlri, err := bgppacket.NewIPAddrPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to create NLRI: %w", err)
	}

	origin := bgppacket.NewPathAttributeOrigin(0) // IGP

	if prefix.Addr().Is6() {
		if !b.n6AddrV6.IsValid() {
			return nil, fmt.Errorf("no IPv6 next-hop: the N6 interface has no global IPv6 address")
		}

		mpReach, err := bgppacket.NewPathAttributeMpReachNLRI(
			family,
			[]bgppacket.PathNLRI{{NLRI: nlri}},
			b.n6AddrV6,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to create MP_REACH_NLRI attribute: %w", err)
		}

		return &apiutil.Path{
			Family: family,
			Nlri:   nlri,
			Attrs:  []bgppacket.PathAttributeInterface{origin, mpReach},
		}, nil
	}

	if !b.n6AddrV4.IsValid() {
		return nil, fmt.Errorf("no IPv4 next-hop: the N6 interface has no IPv4 address")
	}

	nextHop, err := bgppacket.NewPathAttributeNextHop(b.n6AddrV4)
	if err != nil {
		return nil, fmt.Errorf("failed to create next-hop attribute: %w", err)
	}

	return &apiutil.Path{
		Family: family,
		Nlri:   nlri,
		Attrs:  []bgppacket.PathAttributeInterface{origin, nextHop},
	}, nil
}

// announcePathPrefix adds a route with the given prefix to the GoBGP RIB.
func (b *BGPService) announcePathPrefix(s *gobgp.BgpServer, prefix netip.Prefix) error {
	path, err := b.buildPath(prefix)
	if err != nil {
		return err
	}

	_, err = s.AddPath(apiutil.AddPathRequest{
		Paths: []*apiutil.Path{path},
	})

	return err
}

// withdrawPathPrefix removes a route with the given prefix from the GoBGP RIB.
func (b *BGPService) withdrawPathPrefix(s *gobgp.BgpServer, prefix netip.Prefix) error {
	family := bgppacket.RF_IPv4_UC
	if prefix.Addr().Is6() {
		family = bgppacket.RF_IPv6_UC
	}

	nlri, err := bgppacket.NewIPAddrPrefix(prefix)
	if err != nil {
		return fmt.Errorf("failed to create NLRI: %w", err)
	}

	return s.DeletePath(apiutil.DeletePathRequest{
		Paths: []*apiutil.Path{{Family: family, Nlri: nlri, Withdrawal: true}},
	})
}

// listPeerStatusesLocked returns the live state of all peers. Must be called with mu held.
func (b *BGPService) listPeerStatusesLocked(ctx context.Context) ([]BGPPeerStatus, error) {
	var statuses []BGPPeerStatus

	err := b.server.ListPeer(ctx, &api.ListPeerRequest{EnableAdvertised: true}, func(peer *api.Peer) {
		ps := BGPPeerStatus{
			Address:  peer.GetConf().GetNeighborAddress(),
			RemoteAS: int(peer.GetConf().GetPeerAsn()),
		}

		state := peer.GetState()
		if state != nil {
			ps.State = sessionStateString(state.GetSessionState())

			if state.GetAdminState() == api.PeerState_ADMIN_STATE_PFX_CT {
				ps.State = "prefix-limit-exceeded"
			}
		}

		timers := peer.GetTimers()
		if timers != nil && timers.GetState() != nil {
			uptime := timers.GetState().GetUptime()
			if uptime != nil && state != nil && state.GetSessionState() == api.PeerState_SESSION_STATE_ESTABLISHED {
				uptimeTime := uptime.AsTime()
				ps.Uptime = time.Since(uptimeTime).Truncate(time.Second).String()
			}
		}

		// Count prefixes sent/received from AfiSafi state
		for _, afiSafi := range peer.GetAfiSafis() {
			afiState := afiSafi.GetState()
			if afiState != nil {
				ps.PrefixesSent += int(afiState.GetAdvertised())
				ps.PrefixesReceived += int(afiState.GetReceived())
			}
		}

		statuses = append(statuses, ps)
	})
	if err != nil {
		return nil, err
	}

	return statuses, nil
}

// listRoutesLocked returns all advertised routes from the global RIB. Must be called with mu held.
func (b *BGPService) listRoutesLocked() ([]BGPRoute, error) {
	var routes []BGPRoute

	for _, family := range []bgppacket.Family{bgppacket.RF_IPv4_UC, bgppacket.RF_IPv6_UC} {
		err := b.server.ListPath(apiutil.ListPathRequest{
			TableType: api.TableType_TABLE_TYPE_GLOBAL,
			Family:    family,
		}, func(nlri bgppacket.NLRI, paths []*apiutil.Path) {
			for _, path := range paths {
				if path.Withdrawal {
					continue
				}

				route := BGPRoute{
					Prefix: nlri.String(),
				}

				// Extract next-hop from path attributes (IPv4 uses NextHop, IPv6 uses MpReachNLRI).
				for _, attr := range path.Attrs {
					if nh, ok := attr.(*bgppacket.PathAttributeNextHop); ok {
						route.NextHop = nh.Value.String()

						break
					}

					if mp, ok := attr.(*bgppacket.PathAttributeMpReachNLRI); ok {
						route.NextHop = mp.Nexthop.String()

						break
					}
				}

				// Only include locally-originated routes (those we announced).
				// The global RIB may also contain routes learned from peers,
				// which are not relevant to the advertised-routes view.
				prefix, err := netip.ParsePrefix(route.Prefix)
				if err != nil {
					continue
				}

				owned, ok := b.paths[prefix.Masked().String()]
				if !ok {
					continue
				}

				route.Subscriber = owned.owner
				routes = append(routes, route)
			}
		})
		if err != nil {
			return nil, err
		}
	}

	return routes, nil
}

// peerPropertiesMatch returns true if two peers have the same configuration
// (ignoring the ID field which is a DB artifact).
// Note: Address is intentionally not compared here because reconcilePeers uses
// the address as the map key. An address change appears as a remove + add,
// which correctly triggers learned route cleanup for the old address.
func peerPropertiesMatch(a, b BGPPeer) bool {
	return a.RemoteAS == b.RemoteAS &&
		a.HoldTime == b.HoldTime &&
		a.Password == b.Password &&
		a.Description == b.Description
}

func (b *BGPService) reconcilePeers(ctx context.Context, desired []BGPPeer) error {
	desiredMap := make(map[string]BGPPeer)
	for _, p := range desired {
		desiredMap[p.Address] = p
	}

	currentMap := make(map[string]BGPPeer)
	for _, p := range b.peers {
		currentMap[p.Address] = p
	}

	defer func() {
		b.peers = make([]BGPPeer, 0, len(currentMap))
		for _, peer := range currentMap {
			b.peers = append(b.peers, peer)
		}

		sort.Slice(b.peers, func(i, j int) bool { return b.peers[i].Address < b.peers[j].Address })
	}()

	for _, peer := range b.peers {
		addr := peer.Address
		if _, ok := desiredMap[addr]; !ok {
			err := b.server.DeletePeer(ctx, &api.DeletePeerRequest{
				Address: addr,
			})
			if err != nil {
				return fmt.Errorf("failed to delete BGP peer %s: %w", addr, err)
			}

			delete(currentMap, addr)
			b.removeLearnedRoutesForPeer(ctx, addr)
		}
	}

	for _, peer := range desired {
		addr := peer.Address
		current, exists := currentMap[addr]

		if exists && peerPropertiesMatch(current, peer) {
			currentMap[addr] = peer

			continue
		}

		if exists {
			err := b.server.DeletePeer(ctx, &api.DeletePeerRequest{Address: addr})
			if err != nil {
				return fmt.Errorf("failed to delete BGP peer %s for update: %w", addr, err)
			}

			delete(currentMap, addr)
			b.removeLearnedRoutesForPeer(ctx, addr)
		}

		if err := b.addPeer(ctx, b.server, peer); err != nil {
			return fmt.Errorf("failed to add BGP peer %s: %w", addr, err)
		}

		currentMap[addr] = peer
	}

	return nil
}

func sessionStateString(state api.PeerState_SessionState) string {
	switch state {
	case api.PeerState_SESSION_STATE_ESTABLISHED:
		return "established"
	case api.PeerState_SESSION_STATE_ACTIVE:
		return "active"
	case api.PeerState_SESSION_STATE_CONNECT:
		return "connect"
	case api.PeerState_SESSION_STATE_IDLE:
		return "idle"
	case api.PeerState_SESSION_STATE_OPENSENT:
		return "opensent"
	case api.PeerState_SESSION_STATE_OPENCONFIRM:
		return "openconfirm"
	default:
		return "unknown"
	}
}
