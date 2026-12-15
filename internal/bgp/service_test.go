// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp_test

import (
	"context"
	"net/netip"
	"testing"

	"github.com/ellanetworks/core/internal/bgp"
	"go.uber.org/zap"
)

func newTestService(t *testing.T) *bgp.BGPService {
	t.Helper()

	n6AddrV4 := netip.MustParseAddr("10.0.0.1")
	n6AddrV6 := netip.MustParseAddr("fc02:80:0e::1")
	logger := zap.NewNop()
	svc := bgp.New(n6AddrV4, n6AddrV6, logger)
	// Use ListenPort -1 to avoid binding to port 179 in tests
	svc.SetListenPort(-1)

	return svc
}

func TestNew(t *testing.T) {
	svc := newTestService(t)
	if svc.IsRunning() {
		t.Fatal("new service should not be running")
	}
}

func TestStartStop(t *testing.T) {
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

	if !svc.IsRunning() {
		t.Fatal("service should be running after Start")
	}

	err = svc.Stop()
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	if svc.IsRunning() {
		t.Fatal("service should not be running after Stop")
	}
}

func TestStartDoesNotReplayRoutesFromBeforeStop(t *testing.T) {
	svc := newTestService(t)
	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	if err := svc.Start(t.Context(), settings, nil, true); err != nil {
		t.Fatal(err)
	}

	stale := netip.MustParsePrefix("10.45.0.1/32")
	if err := svc.Announce(stale, "imsi-released"); err != nil {
		t.Fatal(err)
	}

	if err := svc.Stop(); err != nil {
		t.Fatal(err)
	}

	if _, ok := svc.Paths()[stale.String()]; !ok {
		t.Fatal("stopped service did not retain the route needed for the regression setup")
	}

	if err := svc.Start(t.Context(), settings, nil, true); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = svc.Stop() })

	if paths := svc.Paths(); len(paths) != 0 {
		t.Fatalf("stale paths retained after start: %v", paths)
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatal(err)
	}

	if len(routes) != 0 {
		t.Fatalf("stale paths replayed on start: %v", routes)
	}
}

func TestStartAlreadyRunning(t *testing.T) {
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

	err = svc.Start(ctx, settings, nil, true)
	if err == nil {
		t.Fatal("expected error when starting already running service")
	}
}

func TestStopWhenNotRunning(t *testing.T) {
	svc := newTestService(t)

	err := svc.Stop()
	if err != nil {
		t.Fatalf("Stop on non-running service should succeed, got: %v", err)
	}
}

// hostPfx wraps a UE address as its host route (/32 or /64) for the prefix-based
// Announce/Withdraw API.
func hostPfx(addr netip.Addr) netip.Prefix {
	bits := 32
	if addr.Is6() {
		bits = 64
	}

	return netip.PrefixFrom(addr, bits).Masked()
}

func TestAnnounceWithdraw(t *testing.T) {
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

	ip := netip.MustParseAddr("10.1.1.1")

	err = svc.Announce(hostPfx(ip), "001010000000001")
	if err != nil {
		t.Fatalf("Announce failed: %v", err)
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}

	if routes[0].Prefix != "10.1.1.1/32" {
		t.Fatalf("expected prefix 10.1.1.1/32, got %s", routes[0].Prefix)
	}

	if routes[0].NextHop != "10.0.0.1" {
		t.Fatalf("expected next-hop 10.0.0.1, got %s", routes[0].NextHop)
	}

	if routes[0].Subscriber != "001010000000001" {
		t.Fatalf("expected subscriber 001010000000001, got %s", routes[0].Subscriber)
	}

	err = svc.Withdraw(hostPfx(ip))
	if err != nil {
		t.Fatalf("Withdraw failed: %v", err)
	}

	routes, err = svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 0 {
		t.Fatalf("expected 0 routes after withdraw, got %d", len(routes))
	}
}

func TestAnnounceWhenNotRunning(t *testing.T) {
	svc := newTestService(t)

	// Should be a no-op, not an error
	err := svc.Announce(hostPfx(netip.MustParseAddr("10.1.1.1")), "001010000000001")
	if err != nil {
		t.Fatalf("Announce on non-running service should succeed (no-op), got: %v", err)
	}

	err = svc.Withdraw(hostPfx(netip.MustParseAddr("10.1.1.1")))
	if err != nil {
		t.Fatalf("Withdraw on non-running service should succeed (no-op), got: %v", err)
	}
}

func TestAnnounceAfterStartPopulatesRIB(t *testing.T) {
	// The service RIB starts empty. This mirrors how the Reconciler
	// populates it after Start: call Announce for each desired lease.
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

	for ipStr, owner := range map[string]string{
		"10.1.1.1": "imsi-001010000000001",
		"10.1.1.2": "imsi-001010000000002",
		"10.1.1.3": "imsi-001010000000003",
	} {
		ip, _ := netip.ParseAddr(ipStr)
		if err := svc.Announce(hostPfx(ip), owner); err != nil {
			t.Fatalf("Announce %s failed: %v", ipStr, err)
		}
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 3 {
		t.Fatalf("expected 3 routes, got %d", len(routes))
	}
}

func TestStartWithPeers(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	peers := []bgp.BGPPeer{
		{
			Address:  "192.168.1.1",
			RemoteAS: 65001,
			HoldTime: 90,
		},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if len(status.Peers) != 1 {
		t.Fatalf("expected 1 peer, got %d", len(status.Peers))
	}

	if status.Peers[0].Address != "192.168.1.1" {
		t.Fatalf("expected peer address 192.168.1.1, got %s", status.Peers[0].Address)
	}

	if status.Peers[0].RemoteAS != 65001 {
		t.Fatalf("expected peer remote AS 65001, got %d", status.Peers[0].RemoteAS)
	}
}

func TestGetStatusStopped(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if len(status.Peers) != 0 {
		t.Fatalf("expected no peers when stopped, got %d", len(status.Peers))
	}
}

func TestGetRoutesWhenNotRunning(t *testing.T) {
	svc := newTestService(t)

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if routes != nil {
		t.Fatalf("expected nil routes when not running, got %v", routes)
	}
}

func TestReconfigureHotPeerAdd(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Start with one peer
	peers := []bgp.BGPPeer{
		{Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Reconfigure with two peers (same AS/RouterID so no restart)
	newPeers := []bgp.BGPPeer{
		{Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
		{Address: "192.168.1.2", RemoteAS: 65002, HoldTime: 90},
	}

	err = svc.Reconfigure(ctx, settings, newPeers)
	if err != nil {
		t.Fatalf("Reconfigure failed: %v", err)
	}

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if len(status.Peers) != 2 {
		t.Fatalf("expected 2 peers after reconfigure, got %d", len(status.Peers))
	}
}

func TestReconfigureHotPeerRemove(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	peers := []bgp.BGPPeer{
		{Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
		{Address: "192.168.1.2", RemoteAS: 65002, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Remove one peer
	newPeers := []bgp.BGPPeer{
		{Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
	}

	err = svc.Reconfigure(ctx, settings, newPeers)
	if err != nil {
		t.Fatalf("Reconfigure failed: %v", err)
	}

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if len(status.Peers) != 1 {
		t.Fatalf("expected 1 peer after reconfigure, got %d", len(status.Peers))
	}
}

func TestReconfigureWithRestart(t *testing.T) {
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

	ip := netip.MustParseAddr("10.1.1.1")
	if err := svc.Announce(hostPfx(ip), "imsi-001010000000001"); err != nil {
		t.Fatalf("Announce failed: %v", err)
	}

	// Change AS number → triggers full restart
	newSettings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65001,
		RouterID: "10.0.0.1",
	}

	err = svc.Reconfigure(ctx, newSettings, nil)
	if err != nil {
		t.Fatalf("Reconfigure failed: %v", err)
	}

	if !svc.IsRunning() {
		t.Fatal("service should still be running after restart reconfigure")
	}

	// Routes should be re-announced after restart
	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 1 {
		t.Fatalf("expected 1 route after restart, got %d", len(routes))
	}
}

func TestReconfigureWhenNotRunning(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Should be a no-op
	err := svc.Reconfigure(ctx, settings, nil)
	if err != nil {
		t.Fatalf("Reconfigure on non-running service should succeed (no-op), got: %v", err)
	}
}

func TestAnnounce_IPv6(t *testing.T) {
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

	ip := netip.MustParseAddr("2001:db8::1")

	err = svc.Announce(hostPfx(ip), "imsi-ipv6")
	if err != nil {
		t.Fatalf("Announce IPv6 failed: %v", err)
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}

	if routes[0].Prefix != "2001:db8::/64" {
		t.Fatalf("expected prefix 2001:db8::/64, got %s", routes[0].Prefix)
	}

	if routes[0].NextHop != "fc02:80:e::1" {
		t.Fatalf("expected next-hop fc02:80:e::1, got %s", routes[0].NextHop)
	}

	if routes[0].Subscriber != "imsi-ipv6" {
		t.Fatalf("expected subscriber imsi-ipv6, got %s", routes[0].Subscriber)
	}

	err = svc.Withdraw(hostPfx(ip))
	if err != nil {
		t.Fatalf("Withdraw failed: %v", err)
	}

	routes, err = svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 0 {
		t.Fatalf("expected 0 routes after withdraw, got %d", len(routes))
	}
}

func TestAnnounceBothIPv4AndIPv6(t *testing.T) {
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

	ips := []struct {
		addr   string
		expect string
	}{
		{"10.1.1.1", "10.1.1.1/32"},
		{"2001:db8::1", "2001:db8::/64"},
		{"::1", "::/64"},
	}

	for _, ipStr := range ips {
		ip, _ := netip.ParseAddr(ipStr.addr)
		if err := svc.Announce(hostPfx(ip), "test"); err != nil {
			t.Fatalf("Announce %s failed: %v", ipStr.addr, err)
		}
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 3 {
		t.Fatalf("expected 3 routes, got %d", len(routes))
	}

	prefixes := make(map[string]bool)
	for _, r := range routes {
		prefixes[r.Prefix] = true
	}

	for _, expected := range ips {
		if !prefixes[expected.expect] {
			t.Errorf("expected prefix %s not found in routes", expected.expect)
		}
	}
}

func TestWithdraw_IPv6(t *testing.T) {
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

	ipv6 := netip.MustParseAddr("2001:db8::1")
	ipv4 := netip.MustParseAddr("10.1.1.1")

	if err := svc.Announce(hostPfx(ipv6), "imsi-v6"); err != nil {
		t.Fatalf("Announce IPv6 failed: %v", err)
	}

	if err := svc.Announce(hostPfx(ipv4), "imsi-v4"); err != nil {
		t.Fatalf("Announce IPv4 failed: %v", err)
	}

	routes, _ := svc.GetRoutes()
	if len(routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(routes))
	}

	if err := svc.Withdraw(hostPfx(ipv6)); err != nil {
		t.Fatalf("Withdraw IPv6 failed: %v", err)
	}

	routes, _ = svc.GetRoutes()
	if len(routes) != 1 {
		t.Fatalf("expected 1 route after IPv6 withdraw, got %d", len(routes))
	}

	if routes[0].Prefix != "10.1.1.1/32" {
		t.Fatalf("expected remaining route 10.1.1.1/32, got %s", routes[0].Prefix)
	}
}

func TestStartWithIPv6Peer(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	peers := []bgp.BGPPeer{
		{Address: "2001:db8::100", RemoteAS: 65001, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if len(status.Peers) != 1 {
		t.Fatalf("expected 1 peer, got %d", len(status.Peers))
	}

	if status.Peers[0].Address != "2001:db8::100" {
		t.Fatalf("expected peer address 2001:db8::100, got %s", status.Peers[0].Address)
	}

	if status.Peers[0].RemoteAS != 65001 {
		t.Fatalf("expected peer remote AS 65001, got %d", status.Peers[0].RemoteAS)
	}
}

func TestReconfigureHotPeerPropertyChange(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Start with one peer
	peers := []bgp.BGPPeer{
		{Address: "192.168.1.1", RemoteAS: 65001, HoldTime: 90},
	}

	err := svc.Start(ctx, settings, peers, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Reconfigure with same address but different remoteAS and holdTime
	newPeers := []bgp.BGPPeer{
		{Address: "192.168.1.1", RemoteAS: 65099, HoldTime: 30},
	}

	err = svc.Reconfigure(ctx, settings, newPeers)
	if err != nil {
		t.Fatalf("Reconfigure failed: %v", err)
	}

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if len(status.Peers) != 1 {
		t.Fatalf("expected 1 peer after reconfigure, got %d", len(status.Peers))
	}

	if status.Peers[0].RemoteAS != 65099 {
		t.Fatalf("expected peer remote AS 65099 after property change, got %d", status.Peers[0].RemoteAS)
	}
}

func TestMultipleAnnounceWithdraw(t *testing.T) {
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

	ips := []netip.Addr{
		netip.MustParseAddr("10.1.1.1"),
		netip.MustParseAddr("10.1.1.2"),
		netip.MustParseAddr("10.1.1.3"),
	}

	for _, ip := range ips {
		if err := svc.Announce(hostPfx(ip), "test-owner"); err != nil {
			t.Fatalf("Announce %s failed: %v", ip, err)
		}
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 3 {
		t.Fatalf("expected 3 routes, got %d", len(routes))
	}

	// Withdraw one
	if err := svc.Withdraw(hostPfx(ips[1])); err != nil {
		t.Fatalf("Withdraw failed: %v", err)
	}

	routes, err = svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 2 {
		t.Fatalf("expected 2 routes after withdraw, got %d", len(routes))
	}
}

func TestIsAdvertising(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Start with advertising enabled
	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	if !svc.IsAdvertising() {
		t.Fatal("expected IsAdvertising() to be true when started with advertising=true")
	}

	if !svc.IsRunning() {
		t.Fatal("expected IsRunning() to be true")
	}
}

func TestIsAdvertisingFalseWhenNATEnabled(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Start with advertising disabled (NAT enabled)
	err := svc.Start(ctx, settings, nil, false)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	if svc.IsAdvertising() {
		t.Fatal("expected IsAdvertising() to be false when started with advertising=false")
	}

	if !svc.IsRunning() {
		t.Fatal("expected IsRunning() to be true even when not advertising")
	}
}

func TestAnnounceNoOpWhenNotAdvertising(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Start with advertising disabled (NAT enabled)
	err := svc.Start(ctx, settings, nil, false)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	// Announce should be a no-op
	err = svc.Announce(hostPfx(netip.MustParseAddr("10.1.1.1")), "test")
	if err != nil {
		t.Fatalf("Announce should succeed as no-op, got: %v", err)
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 0 {
		t.Fatalf("expected 0 routes when not advertising, got %d", len(routes))
	}
}

func TestAnnounceNoOpWhenNATEnabled(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{
		Enabled:  true,
		LocalAS:  65000,
		RouterID: "10.0.0.1",
	}

	// Start with advertising disabled (NAT on) — subsequent Announce
	// calls must be no-ops. This is how the reconciler's output is
	// neutralised without it needing to check the advertising flag.
	err := svc.Start(ctx, settings, nil, false)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	for _, ipStr := range []string{"10.1.1.1", "10.1.1.2"} {
		ip, _ := netip.ParseAddr(ipStr)
		if err := svc.Announce(hostPfx(ip), "imsi"); err != nil {
			t.Fatalf("Announce(%s) should be a no-op when !advertising, got %v", ipStr, err)
		}
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatalf("GetRoutes failed: %v", err)
	}

	if len(routes) != 0 {
		t.Fatalf("expected 0 routes when NAT suppresses advertising, got %d", len(routes))
	}
}

func TestIsAdvertisingFalseWhenNotRunning(t *testing.T) {
	svc := newTestService(t)

	if svc.IsAdvertising() {
		t.Fatal("expected IsAdvertising() to be false when not running")
	}
}

func TestSetAdvertisingEnableIsFlagFlipOnly(t *testing.T) {
	// New contract: SetAdvertising(true) flips the flag and leaves the
	// RIB empty. Repopulation is the reconciler's job.
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	err := svc.Start(ctx, settings, nil, false)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	if svc.IsAdvertising() {
		t.Fatal("expected advertising=false after Start(..., false)")
	}

	svc.SetAdvertising(true)

	if !svc.IsAdvertising() {
		t.Fatal("expected advertising=true after SetAdvertising(true)")
	}

	routes, _ := svc.GetRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected empty RIB after enabling (reconciler fills it), got %d", len(routes))
	}

	// Announce is now a working operation; emulate a reconciler tick.
	ip := netip.MustParseAddr("10.9.9.9")
	if err := svc.Announce(hostPfx(ip), "imsi-9"); err != nil {
		t.Fatalf("Announce failed: %v", err)
	}

	routes, _ = svc.GetRoutes()
	if len(routes) != 1 {
		t.Fatalf("expected 1 route after reconciler-style announce, got %d", len(routes))
	}
}

func TestSetAdvertisingDisableWithdrawsAllImmediately(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	settings := bgp.BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}

	err := svc.Start(ctx, settings, nil, true)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	defer func() { _ = svc.Stop() }()

	for _, ipStr := range []string{"10.1.1.1", "10.1.1.2"} {
		ip, _ := netip.ParseAddr(ipStr)
		if err := svc.Announce(hostPfx(ip), "imsi"); err != nil {
			t.Fatalf("Announce(%s) failed: %v", ipStr, err)
		}
	}

	if got := len(svc.Paths()); got != 2 {
		t.Fatalf("expected 2 announced paths, got %d", got)
	}

	svc.SetAdvertising(false)

	if svc.IsAdvertising() {
		t.Fatal("expected advertising=false after SetAdvertising(false)")
	}

	if got := len(svc.Paths()); got != 0 {
		t.Fatalf("expected empty Paths() after SetAdvertising(false), got %d", got)
	}

	routes, _ := svc.GetRoutes()
	if len(routes) != 0 {
		t.Fatalf("expected 0 routes after disabling advertising, got %d", len(routes))
	}
}
