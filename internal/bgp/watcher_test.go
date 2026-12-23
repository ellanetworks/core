// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/bgp"
	"github.com/ellanetworks/core/internal/kernel"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// fakeKernel records route operations for test assertions.
type fakeKernel struct {
	mu         sync.Mutex
	replaced   []fakeRoute
	deleted    []fakeRoute
	managed    []kernel.ManagedRoute // routes returned by ListManagedRoutes
	bgpManaged []kernel.ManagedRoute
}

type fakeRoute struct {
	destination string
	gateway     string
	priority    int
}

func (fk *fakeKernel) CreateRoute(_ context.Context, dst netip.Prefix, gw netip.Addr, priority int, _ kernel.NetworkInterface) error {
	return nil
}

func (fk *fakeKernel) DeleteRoute(_ context.Context, dst netip.Prefix, gw netip.Addr, priority int, _ kernel.NetworkInterface) error {
	fk.mu.Lock()
	defer fk.mu.Unlock()

	gwStr := ""
	if gw.IsValid() {
		gwStr = gw.String()
	}

	fk.deleted = append(fk.deleted, fakeRoute{
		destination: dst.String(),
		gateway:     gwStr,
		priority:    priority,
	})

	return nil
}

func (fk *fakeKernel) ReplaceRoute(_ context.Context, dst netip.Prefix, gw netip.Addr, priority int, _ kernel.NetworkInterface) error {
	fk.mu.Lock()
	defer fk.mu.Unlock()

	fk.replaced = append(fk.replaced, fakeRoute{
		destination: dst.String(),
		gateway:     gw.String(),
		priority:    priority,
	})

	return nil
}

func (fk *fakeKernel) ListManagedRoutes(_ context.Context, _ kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	fk.mu.Lock()
	defer fk.mu.Unlock()

	return fk.managed, nil
}

func (fk *fakeKernel) ListBGPRoutes(_ context.Context, _ kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return fk.bgpManaged, nil
}

func (fk *fakeKernel) ListRoutes(_ context.Context, _ kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return nil, nil
}

func (fk *fakeKernel) DeleteBGPRoute(ctx context.Context, dst netip.Prefix, gw netip.Addr, priority int, ifKey kernel.NetworkInterface) error {
	return fk.DeleteRoute(ctx, dst, gw, priority, ifKey)
}

func (fk *fakeKernel) InterfaceExists(_ context.Context, _ kernel.NetworkInterface) (bool, error) {
	return true, nil
}

func (fk *fakeKernel) RouteExists(_ context.Context, _ netip.Prefix, _ netip.Addr, _ int, _ kernel.NetworkInterface) (bool, error) {
	return false, nil
}

func (fk *fakeKernel) EnableIPForwarding(_ context.Context) error            { return nil }
func (fk *fakeKernel) IsIPForwardingEnabled(_ context.Context) (bool, error) { return true, nil }
func (fk *fakeKernel) EnsureGatewaysOnInterfaceInNeighTable(_ context.Context, _ kernel.NetworkInterface) error {
	return nil
}

// fakeImportStore returns configurable import prefix entries per peer.
type fakeImportStore struct {
	entries map[int][]bgp.ImportPrefixEntry
}

type fakeStaticRouteStore struct {
	routes []bgp.StaticRoute
	err    error
}

type failingLegacyKernel struct {
	*fakeKernel
	err error
}

func (k *failingLegacyKernel) DeleteRoute(context.Context, netip.Prefix, netip.Addr, int, kernel.NetworkInterface) error {
	return k.err
}

func (s *fakeStaticRouteStore) ListN6StaticRoutes(context.Context) ([]bgp.StaticRoute, error) {
	return s.routes, s.err
}

func (f *fakeImportStore) ListImportPrefixes(_ context.Context, peerID int) ([]bgp.ImportPrefixEntry, error) {
	return f.entries[peerID], nil
}

func TestGetLearnedRoutes_EmptyByDefault(t *testing.T) {
	svc := newTestServiceWithLearning(t, &fakeKernel{}, &fakeImportStore{})

	routes := svc.GetLearnedRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 learned routes, got %d", len(routes))
	}
}

func TestCleanStaleRoutes(t *testing.T) {
	fk := &fakeKernel{
		managed: []kernel.ManagedRoute{
			{
				Destination: netip.MustParsePrefix("0.0.0.0/0"),
				Gateway:     netip.MustParseAddr("10.0.20.129"),
				Priority:    200,
			},
			{
				Destination: netip.MustParsePrefix("10.100.0.0/16"),
				Gateway:     netip.MustParseAddr("10.0.20.130"),
				Priority:    200,
			},
			// A route at the reconciler's metric, not BGP's. Must survive.
			{
				Destination: netip.MustParsePrefix("::/0"),
				Gateway:     netip.MustParseAddr("2001:db8::2"),
				Priority:    100,
			},
		},
	}

	svc := newTestServiceWithLearning(t, fk, &fakeImportStore{})
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	fk.mu.Lock()
	deleted := append([]fakeRoute(nil), fk.deleted...)
	fk.mu.Unlock()

	want := []fakeRoute{
		{destination: "0.0.0.0/0", gateway: "10.0.20.129", priority: 200},
		{destination: "10.100.0.0/16", gateway: "10.0.20.130", priority: 200},
	}

	if len(deleted) != len(want) {
		t.Fatalf("expected %d stale routes deleted, got %d: %+v", len(want), len(deleted), deleted)
	}

	for i, w := range want {
		if deleted[i] != w {
			t.Errorf("delete %d: got %+v, want %+v", i, deleted[i], w)
		}
	}
}

func TestStartupPreservesStaticMetric200AndLogsLegacyCleanup(t *testing.T) {
	static := kernel.ManagedRoute{Destination: netip.MustParsePrefix("10.45.0.0/24"), Gateway: netip.MustParseAddr("192.0.2.2"), Priority: bgp.RouteMetric, Table: 1001}
	legacy := kernel.ManagedRoute{Destination: netip.MustParsePrefix("0.0.0.0/0"), Gateway: netip.MustParseAddr("192.0.2.3"), Priority: bgp.RouteMetric, Table: 1001}
	staleBGP := kernel.ManagedRoute{Destination: netip.MustParsePrefix("10.46.0.0/24"), Gateway: netip.MustParseAddr("192.0.2.4"), Priority: bgp.RouteMetric, Table: 1001}
	fk := &fakeKernel{managed: []kernel.ManagedRoute{static, legacy}, bgpManaged: []kernel.ManagedRoute{staleBGP}}
	store := &fakeStaticRouteStore{routes: []bgp.StaticRoute{{Prefix: static.Destination, Gateway: static.Gateway, Metric: static.Priority}}}
	core, logs := observer.New(zap.InfoLevel)
	svc := bgp.New(netip.MustParseAddr("192.0.2.1"), netip.Addr{}, zap.New(core),
		bgp.WithKernel(fk), bgp.WithImportPrefixStore(&fakeImportStore{}),
		bgp.WithRouteFilter(&bgp.RouteFilter{}), bgp.WithStaticRouteStore(store))
	svc.SetListenPort(-1)

	if err := svc.Start(t.Context(), bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "192.0.2.1"}, nil, true); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = svc.Stop() })

	fk.mu.Lock()
	deleted := append([]fakeRoute(nil), fk.deleted...)
	fk.mu.Unlock()

	if len(deleted) != 2 {
		t.Fatalf("deleted %d routes, want only unmatched legacy and stale BGP: %v", len(deleted), deleted)
	}

	for _, route := range deleted {
		if route.destination == static.Destination.String() {
			t.Fatalf("deleted the DB-backed static metric-200 route: %v", route)
		}
	}

	if logs.FilterMessage("removed unmatched legacy Ella route").Len() != 1 || logs.FilterMessage("removed stale BGP route").Len() != 1 {
		t.Fatalf("cleanup did not log each deleted route: %v", logs.All())
	}

	fields := logs.FilterMessage("removed unmatched legacy Ella route").All()[0].ContextMap()
	if fields["prefix"] != legacy.Destination.String() || fields["gateway"] != legacy.Gateway.String() || fields["metric"] != int64(200) || fields["interface"] != "n6" {
		t.Fatalf("legacy cleanup log is missing route identity: %v", fields)
	}
}

func TestStartupWaitsForStaticRouteListBeforeLegacyCleanup(t *testing.T) {
	fk := &fakeKernel{managed: []kernel.ManagedRoute{{Destination: netip.MustParsePrefix("0.0.0.0/0"), Gateway: netip.MustParseAddr("192.0.2.3"), Priority: bgp.RouteMetric}}}
	store := &fakeStaticRouteStore{err: errors.New("static routes unavailable")}
	svc := bgp.New(netip.MustParseAddr("192.0.2.1"), netip.Addr{}, zap.NewNop(),
		bgp.WithKernel(fk), bgp.WithImportPrefixStore(&fakeImportStore{}),
		bgp.WithRouteFilter(&bgp.RouteFilter{}), bgp.WithStaticRouteStore(store))
	svc.SetListenPort(-1)

	if err := svc.Start(t.Context(), bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "192.0.2.1"}, nil, true); err == nil || svc.IsRunning() || len(fk.deleted) != 0 {
		t.Fatalf("started or deleted legacy routes without the static route list: error=%v deleted=%v", err, fk.deleted)
	}
}

func TestStartupRetriesFailedLegacyDeletionBeforeBGPActivation(t *testing.T) {
	legacy := kernel.ManagedRoute{Destination: netip.MustParsePrefix("0.0.0.0/0"), Gateway: netip.MustParseAddr("192.0.2.3"), Priority: bgp.RouteMetric}
	fk := &failingLegacyKernel{fakeKernel: &fakeKernel{managed: []kernel.ManagedRoute{legacy}}, err: errors.New("kernel deletion failed")}
	svc := bgp.New(netip.MustParseAddr("192.0.2.1"), netip.Addr{}, zap.NewNop(),
		bgp.WithKernel(fk), bgp.WithImportPrefixStore(&fakeImportStore{}),
		bgp.WithRouteFilter(&bgp.RouteFilter{}), bgp.WithStaticRouteStore(&fakeStaticRouteStore{}))
	svc.SetListenPort(-1)

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "192.0.2.1"}

	if err := svc.Start(t.Context(), settings, nil, true); err == nil || svc.IsRunning() {
		t.Fatalf("BGP started despite failed legacy deletion: %v", err)
	}

	fk.err = nil
	if err := svc.Start(t.Context(), settings, nil, true); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = svc.Stop() })
}

func TestStopRemovesLearnedRoutes(t *testing.T) {
	fk := &fakeKernel{}

	svc := newTestServiceWithLearning(t, fk, &fakeImportStore{})
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Verify service starts cleanly
	if !svc.IsRunning() {
		t.Fatal("expected service to be running")
	}

	err = svc.Stop()
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	// After stop, learned routes should be empty
	routes := svc.GetLearnedRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 learned routes after stop, got %d", len(routes))
	}
}

func TestRouteLearningDisabledWithoutDeps(t *testing.T) {
	// Service without learning dependencies should still work
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Should return empty (not panic)
	routes := svc.GetLearnedRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 learned routes without deps, got %d", len(routes))
	}
}

func newTestServiceWithLearning(t *testing.T, k kernel.BGPKernel, store bgp.ImportPrefixStore) *bgp.BGPService {
	t.Helper()

	n6AddrV4 := netip.MustParseAddr("10.0.0.1")
	n6AddrV6 := netip.MustParseAddr("fc02:80:0e::1")
	logger := zap.NewNop()

	filter := &bgp.RouteFilter{
		RejectPrefixes: bgp.BuildRejectPrefixes(nil),
	}

	svc := bgp.New(n6AddrV4, n6AddrV6, logger,
		bgp.WithKernel(k),
		bgp.WithImportPrefixStore(store),
		bgp.WithStaticRouteStore(&fakeStaticRouteStore{}),
		bgp.WithRouteFilter(filter),
	)
	svc.SetListenPort(-1)

	return svc
}

func TestReconfigurePeerRemovalCleansLearnedRoutes(t *testing.T) {
	fk := &fakeKernel{}

	store := &fakeImportStore{
		entries: map[int][]bgp.ImportPrefixEntry{
			1: {{Prefix: "0.0.0.0/0", MaxLength: 32}},
		},
	}

	svc := newTestServiceWithLearning(t, fk, store)
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}
	peers := []bgp.BGPPeer{
		{ID: 1, Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
		{ID: 2, Address: "192.168.1.2", RemoteAS: 65002, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Inject learned routes from both peers.
	net1 := netip.MustParsePrefix("10.100.0.0/16")
	net2 := netip.MustParsePrefix("10.200.0.0/16")

	svc.InjectLearnedRouteForTest(net1, netip.MustParseAddr("192.168.1.1"), "192.168.1.1")
	svc.InjectLearnedRouteForTest(net2, netip.MustParseAddr("192.168.1.2"), "192.168.1.2")

	if len(svc.GetLearnedRoutes()) != 2 {
		t.Fatalf("expected 2 learned routes, got %d", len(svc.GetLearnedRoutes()))
	}

	// Remove peer 192.168.1.2 via reconfigure.
	remainingPeers := []bgp.BGPPeer{
		{ID: 1, Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
	}

	err = svc.Reconfigure(ctx, settings, remainingPeers)
	if err != nil {
		t.Fatalf("Reconfigure failed: %v", err)
	}

	// Routes from the removed peer should be gone.
	routes := svc.GetLearnedRoutes()
	if len(routes) != 1 {
		t.Fatalf("expected 1 learned route after removing peer, got %d", len(routes))
	}

	if routes[0].Peer != "192.168.1.1" {
		t.Fatalf("expected remaining route from 192.168.1.1, got %s", routes[0].Peer)
	}

	// Verify kernel DeleteRoute was called for the removed route.
	fk.mu.Lock()
	deletedCount := len(fk.deleted)
	fk.mu.Unlock()

	if deletedCount < 1 {
		t.Fatalf("expected at least 1 kernel route deletion, got %d", deletedCount)
	}
}

func TestReconfigureImportPolicyChangeRemovesRoutes(t *testing.T) {
	fk := &fakeKernel{}

	// Start with "accept all" for peer 1.
	store := &fakeImportStore{
		entries: map[int][]bgp.ImportPrefixEntry{
			1: {{Prefix: "0.0.0.0/0", MaxLength: 32}},
		},
	}

	svc := newTestServiceWithLearning(t, fk, store)
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}
	peers := []bgp.BGPPeer{
		{ID: 1, Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Inject a learned route.
	net1 := netip.MustParsePrefix("10.100.0.0/16")
	svc.InjectLearnedRouteForTest(net1, netip.MustParseAddr("192.168.1.1"), "192.168.1.1")

	if len(svc.GetLearnedRoutes()) != 1 {
		t.Fatalf("expected 1 learned route, got %d", len(svc.GetLearnedRoutes()))
	}

	// Change import policy to "accept nothing" (empty entries).
	store.entries = map[int][]bgp.ImportPrefixEntry{}

	err = svc.Reconfigure(ctx, settings, peers)
	if err != nil {
		t.Fatalf("Reconfigure failed: %v", err)
	}

	// The route should be removed because the import policy now rejects it.
	routes := svc.GetLearnedRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 learned routes after policy change, got %d", len(routes))
	}
}

func TestSetAdvertisingToggle(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Reconciler-style: populate the RIB via Announce.
	for _, ipStr := range []string{"10.1.1.1", "10.1.1.2"} {
		ip := netip.MustParseAddr(ipStr)
		if err := svc.Announce(hostPfx(ip), "imsi"); err != nil {
			t.Fatalf("Announce(%s) failed: %v", ipStr, err)
		}
	}

	if !svc.IsAdvertising() {
		t.Fatal("expected advertising=true after start")
	}

	routes, _ := svc.GetRoutes()
	if len(routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(routes))
	}

	// Disable advertising (simulate NAT enabled): immediate withdraw, map cleared.
	svc.SetAdvertising(false)

	if svc.IsAdvertising() {
		t.Fatal("expected advertising=false after SetAdvertising(false)")
	}

	routes, _ = svc.GetRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 advertised routes after disabling, got %d", len(routes))
	}

	// Re-enable: flag flips but RIB stays empty. Reconciler repopulates
	// on its next tick (emulated here by explicit Announce calls).
	svc.SetAdvertising(true)

	if !svc.IsAdvertising() {
		t.Fatal("expected advertising=true after SetAdvertising(true)")
	}

	if got := len(svc.Paths()); got != 0 {
		t.Fatalf("expected empty RIB immediately after re-enable (reconciler fills it), got %d paths", got)
	}

	for _, ipStr := range []string{"10.1.1.1", "10.1.1.2"} {
		ip := netip.MustParseAddr(ipStr)
		if err := svc.Announce(hostPfx(ip), "imsi"); err != nil {
			t.Fatalf("Announce(%s) failed: %v", ipStr, err)
		}
	}

	routes, _ = svc.GetRoutes()
	if len(routes) != 2 {
		t.Fatalf("expected 2 routes after re-enabling and reconcile, got %d", len(routes))
	}
}

func TestSetAdvertisingNoOpWhenNotRunning(t *testing.T) {
	svc := newTestService(t)

	// Should not panic or error.
	svc.SetAdvertising(true)
	svc.SetAdvertising(false)
}

func TestUpdateFilterRemovesNewlyRejectedRoutes(t *testing.T) {
	fk := &fakeKernel{}

	store := &fakeImportStore{
		entries: map[int][]bgp.ImportPrefixEntry{
			1: {{Prefix: "0.0.0.0/0", MaxLength: 32}},
		},
	}

	svc := newTestServiceWithLearning(t, fk, store)
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}
	peers := []bgp.BGPPeer{
		{ID: 1, Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Inject a learned route in 10.45.0.0/16 (not yet rejected).
	net1 := netip.MustParsePrefix("10.45.0.5/32")
	svc.InjectLearnedRouteForTest(net1, netip.MustParseAddr("192.168.1.1"), "192.168.1.1")

	if len(svc.GetLearnedRoutes()) != 1 {
		t.Fatalf("expected 1 learned route, got %d", len(svc.GetLearnedRoutes()))
	}

	// Update the filter to reject 10.45.0.0/16 (new data network added).
	uePool := netip.MustParsePrefix("10.45.0.0/16")
	newFilter := &bgp.RouteFilter{
		RejectPrefixes: bgp.BuildRejectPrefixes([]netip.Prefix{uePool}),
	}

	svc.UpdateFilter(ctx, newFilter)

	// The route in 10.45.0.0/16 should now be rejected and removed.
	routes := svc.GetLearnedRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 learned routes after filter update, got %d", len(routes))
	}

	// Verify kernel route was deleted.
	fk.mu.Lock()
	deletedCount := len(fk.deleted)
	fk.mu.Unlock()

	if deletedCount < 1 {
		t.Fatalf("expected at least 1 kernel route deletion, got %d", deletedCount)
	}
}

func TestRIBPollerSnapshotsOwnedPaths(t *testing.T) {
	// Pause the poller after its first ownership check, while ListPath still
	// has another route from the same RIB snapshot to process.
	checks := make(chan string, 2)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	core, _ := observer.New(zap.DebugLevel)
	logger := zap.New(core, zap.Hooks(func(entry zapcore.Entry) error {
		if strings.HasPrefix(entry.Message, "skipping route:") {
			select {
			case checks <- entry.Message:
			default:
			}

			<-resume
		}

		return nil
	}))

	svc := bgp.New(netip.MustParseAddr("10.0.0.1"), netip.Addr{}, logger,
		bgp.WithKernel(&fakeKernel{}),
		bgp.WithImportPrefixStore(&fakeImportStore{}),
		bgp.WithStaticRouteStore(&fakeStaticRouteStore{}),
		bgp.WithRouteFilter(&bgp.RouteFilter{}),
	)
	svc.SetListenPort(-1)

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}
	if err := svc.Start(t.Context(), settings, nil, true); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	t.Cleanup(func() { _ = svc.Stop() })
	t.Cleanup(release)

	prefixes := []netip.Prefix{
		netip.MustParsePrefix("10.45.0.1/32"),
		netip.MustParsePrefix("10.45.0.2/32"),
	}
	for _, prefix := range prefixes {
		if err := svc.Announce(prefix, "imsi"); err != nil {
			t.Fatalf("Announce failed: %v", err)
		}
	}

	waitForOwnedCheck := func() {
		t.Helper()

		select {
		case message := <-checks:
			if message != "skipping route: locally originated" {
				t.Fatalf("ownership snapshot changed during route sync: %s", message)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("poller did not check route ownership within 5 seconds")
		}
	}
	waitForOwnedCheck()

	// Subscriber churn must not change the poller's ownership snapshot or
	// require it to hold mu throughout the RIB walk.
	if err := svc.Announce(netip.MustParsePrefix("10.45.0.3/32"), "new-imsi"); err != nil {
		t.Fatalf("concurrent Announce failed: %v", err)
	}

	for _, prefix := range prefixes {
		if err := svc.Withdraw(prefix); err != nil {
			t.Fatalf("concurrent Withdraw failed: %v", err)
		}
	}

	release()
	waitForOwnedCheck()

	if routes := svc.GetLearnedRoutes(); len(routes) != 0 {
		t.Fatalf("locally originated routes must not be learned: %+v", routes)
	}
}

func TestStopWithPollerDoesNotDeadlock(t *testing.T) {
	svc := newTestServiceWithLearning(t, &fakeKernel{}, &fakeImportStore{})
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	done := make(chan error, 1)

	go func() {
		done <- svc.Stop()
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop deadlocked — did not complete within 5 seconds")
	}

	if svc.IsRunning() {
		t.Fatal("expected service to not be running after Stop")
	}
}

func TestStartStopCyclesWithPoller(t *testing.T) {
	svc := newTestServiceWithLearning(t, &fakeKernel{}, &fakeImportStore{})
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	for i := range 10 {
		err := svc.Start(ctx, settings, nil, true)
		if err != nil {
			t.Fatalf("Start cycle %d failed: %v", i, err)
		}

		err = svc.Stop()
		if err != nil {
			t.Fatalf("Stop cycle %d failed: %v", i, err)
		}
	}

	if svc.IsRunning() {
		t.Fatal("expected service to not be running after final Stop")
	}
}

func TestReconfigureRestartWithPollerDoesNotDeadlock(t *testing.T) {
	svc := newTestServiceWithLearning(t, &fakeKernel{}, &fakeImportStore{})
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Change AS number → triggers full restart (stopLocked + startLocked).
	newSettings := bgp.BGPSettings{Enabled: true, LocalAS: 65001, RouterID: "10.0.0.1"}

	done := make(chan error, 1)

	go func() {
		done <- svc.Reconfigure(ctx, newSettings, nil)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Reconfigure failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Reconfigure deadlocked — did not complete within 5 seconds")
	}

	if !svc.IsRunning() {
		t.Fatal("expected service to be running after reconfigure restart")
	}
}
