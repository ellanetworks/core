// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	api "github.com/osrg/gobgp/v4/api"
	"go.uber.org/zap"
)

func newPeerActivationService(t *testing.T) (*BGPService, BGPSettings) {
	t.Helper()

	service := New(netip.MustParseAddr("127.0.0.1"), netip.Addr{}, zap.NewNop())
	service.SetListenPort(-1)
	t.Cleanup(func() {
		if err := service.Stop(); err != nil {
			t.Error(err)
		}
	})

	return service, BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "192.0.2.1"}
}

func TestStartPeerPasswordBytes(t *testing.T) {
	for _, test := range []struct {
		name     string
		password string
		valid    bool
	}{
		{name: "empty", valid: true},
		{name: "80 bytes", password: strings.Repeat("x", 80), valid: true},
		{name: "81 bytes", password: strings.Repeat("x", 81)},
		{name: "40 runes 80 bytes", password: strings.Repeat("é", 40), valid: true},
		{name: "41 runes 82 bytes", password: strings.Repeat("é", 41)},
		{name: "uint16 overflow", password: strings.Repeat("x", 65536)},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, settings := newPeerActivationService(t)
			peer := BGPPeer{Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90, Password: test.password}
			err := service.Start(t.Context(), settings, []BGPPeer{peer}, true)

			if test.valid {
				if err != nil {
					t.Fatal(err)
				}

				if len(addresses(t, service)) != 1 {
					t.Fatal("valid peer was not activated")
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), "80 bytes") {
				t.Fatalf("expected password validation error, got %v", err)
			}

			if service.IsRunning() || service.server != nil || len(service.peers) != 0 {
				t.Fatal("service activated after rejecting password")
			}
		})
	}
}

func TestAddPeerRejectsOversizedPassword(t *testing.T) {
	service, _ := newPeerActivationService(t)
	peer := BGPPeer{Address: "127.0.0.2", Password: strings.Repeat("x", 81)}

	if err := service.addPeer(t.Context(), nil, peer); err == nil {
		t.Fatal("expected rejection before accessing GoBGP")
	}
}

func TestReconfigureRejectsPasswordBeforeChangingPeers(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "hot"
		if restart {
			name = "restart"
		}

		t.Run(name, func(t *testing.T) {
			service, settings := newPeerActivationService(t)
			peer := BGPPeer{ID: 1, Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90, Password: strings.Repeat("x", 80)}

			if err := service.Start(t.Context(), settings, []BGPPeer{peer}, true); err != nil {
				t.Fatal(err)
			}

			originalServer := service.server

			desiredSettings := settings
			if restart {
				desiredSettings.LocalAS++
			}

			invalid := peer
			invalid.Password = strings.Repeat("x", 81)
			desired := []BGPPeer{{ID: 2, Address: "127.0.0.3", RemoteAS: 65002, HoldTime: 90}, invalid}

			if err := service.Reconfigure(t.Context(), desiredSettings, desired); err == nil {
				t.Fatal("expected oversized password rejection")
			}

			if service.server != originalServer || service.settings != settings {
				t.Fatal("invalid configuration changed the running speaker")
			}

			if got := addresses(t, service); len(got) != 1 || got[peer.Address] != peer {
				t.Fatal("invalid configuration changed applied peers")
			}

			if err := service.server.ListPeer(t.Context(), &api.ListPeerRequest{}, func(actual *api.Peer) {
				if actual.GetConf().GetAuthPassword() != peer.Password {
					t.Error("existing GoBGP password was changed")
				}
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStartPeerFailureClosesListener(t *testing.T) {
	service, settings := newPeerActivationService(t)

	reservation, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}

	settings.ListenAddress = reservation.Addr().String()

	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}

	service.SetListenPort(defaultListenPort)

	valid := BGPPeer{Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90}
	invalid := BGPPeer{Address: "invalid-address", RemoteAS: 65002, HoldTime: 90}

	if err := service.Start(t.Context(), settings, []BGPPeer{valid, invalid}, true); err == nil {
		t.Fatal("expected GoBGP peer activation failure")
	}

	if service.IsRunning() || service.server != nil || len(service.peers) != 0 {
		t.Fatal("failed startup was recorded as running")
	}

	config := net.ListenConfig{}

	listener, err := config.Listen(t.Context(), "tcp4", settings.ListenAddress)
	if err != nil {
		t.Fatalf("failed startup left listener open: %v", err)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	if err := service.Start(t.Context(), settings, []BGPPeer{valid}, true); err != nil {
		t.Fatalf("corrected startup failed: %v", err)
	}
}

func TestReconfigureTracksOnlyActivatedPeers(t *testing.T) {
	service, settings := newPeerActivationService(t)
	original := BGPPeer{ID: 1, Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90}
	removed := BGPPeer{ID: 2, Address: "127.0.0.3", RemoteAS: 65002, HoldTime: 90}

	if err := service.Start(t.Context(), settings, []BGPPeer{original, removed}, true); err != nil {
		t.Fatal(err)
	}

	updated := original
	updated.Description = "updated"
	added := BGPPeer{ID: 3, Address: "127.0.0.4", RemoteAS: 65003, HoldTime: 90}
	invalid := BGPPeer{ID: 4, Address: "invalid-address", RemoteAS: 65004, HoldTime: 90}
	desired := []BGPPeer{updated, added, invalid}

	for range 2 {
		if err := service.Reconfigure(t.Context(), settings, desired); err == nil {
			t.Fatal("failed peer activation was reported as successful")
		}

		want := []BGPPeer{updated, added}
		if !reflect.DeepEqual(service.peers, want) {
			t.Fatal("applied peer snapshot differs from successfully activated peers")
		}

		if got := addresses(t, service); len(got) != 2 || got[updated.Address] != updated || got[added.Address] != added {
			t.Fatal("live peers do not match applied snapshot")
		}
	}

	if err := service.Reconfigure(t.Context(), settings, []BGPPeer{original, removed}); err != nil {
		t.Fatalf("restoring original peers failed: %v", err)
	}

	if got := addresses(t, service); len(got) != 2 || got[original.Address] != original || got[removed.Address] != removed {
		t.Fatal("original peers were not restored")
	}
}

func TestReconfigurePeerFailureRestoresPreviousSpeaker(t *testing.T) {
	service, settings := newPeerActivationService(t)
	peer := BGPPeer{ID: 1, Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90, Password: "secret"}

	if err := service.Start(t.Context(), settings, []BGPPeer{peer}, true); err != nil {
		t.Fatal(err)
	}

	changed := settings
	changed.LocalAS++
	invalid := BGPPeer{ID: 2, Address: "invalid-address", RemoteAS: 65002, HoldTime: 90}

	if err := service.Reconfigure(t.Context(), changed, []BGPPeer{peer, invalid}); err == nil {
		t.Fatal("expected restart failure")
	}

	if !service.IsRunning() || service.settings != settings {
		t.Fatal("previous speaker configuration was not restored")
	}

	if got := addresses(t, service); len(got) != 1 || got[peer.Address] != peer {
		t.Fatal("previous peer configuration was not restored")
	}
}

func TestFailedPeerActivationStillReevaluatesImportPolicy(t *testing.T) {
	service, settings := newPeerActivationService(t)
	peer := BGPPeer{ID: 1, Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90}

	if err := service.Start(t.Context(), settings, []BGPPeer{peer}, true); err != nil {
		t.Fatal(err)
	}

	kernel := &destinationTestKernel{}
	service.kernel = kernel
	service.importStore = destinationTestStore{}
	service.filter = &RouteFilter{}
	prefix := netip.MustParsePrefix("203.0.113.0/24")
	service.InjectLearnedRouteForTest(prefix, netip.MustParseAddr(peer.Address), peer.Address)
	invalid := BGPPeer{ID: 2, Address: "invalid-address", RemoteAS: 65002, HoldTime: 90}

	if err := service.Reconfigure(t.Context(), settings, []BGPPeer{peer, invalid}); err == nil {
		t.Fatal("expected peer activation failure")
	}

	if len(service.GetLearnedRoutes()) != 0 || len(kernel.deleted) != 1 || kernel.deleted[0] != prefix {
		t.Fatal("peer activation failure prevented removal of a route denied by import policy")
	}
}

func TestSettingsReconcileRetriesAfterPartialPeerFailure(t *testing.T) {
	for _, revert := range []bool{false, true} {
		name := "correct"
		if revert {
			name = "revert"
		}

		t.Run(name, func(t *testing.T) {
			service, settings := newPeerActivationService(t)
			original := BGPPeer{ID: 1, Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90}
			store := &fakeSettingsStore{settings: settings, peers: []BGPPeer{original}}
			reconciler := NewSettingsReconciler(service, store, nil, nil)

			if err := reconciler.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}

			added := BGPPeer{ID: 2, Address: "127.0.0.3", RemoteAS: 65002, HoldTime: 90}
			invalid := BGPPeer{ID: 3, Address: "invalid-address", RemoteAS: 65003, HoldTime: 90}
			store.peers = []BGPPeer{added, invalid}

			for range 2 {
				if err := reconciler.Reconcile(t.Context()); err == nil {
					t.Fatal("failed configuration was not retried and reported")
				}
			}

			if reconciler.hasApplied {
				t.Fatal("partially applied configuration was marked successful")
			}

			want := added
			if revert {
				want = original
			}

			store.peers = []BGPPeer{want}

			if err := reconciler.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}

			if got := addresses(t, service); len(got) != 1 || got[want.Address] != want {
				t.Fatal("reconciler failed to apply corrected or reverted configuration")
			}

			if !reconciler.hasApplied || !reflect.DeepEqual(reconciler.appliedPeers, store.peers) {
				t.Fatal("successful configuration was not recorded")
			}
		})
	}
}
