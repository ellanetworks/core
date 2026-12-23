// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"net/netip"
	"testing"

	"go.uber.org/zap"
)

func addresses(t *testing.T, b *BGPService) map[string]BGPPeer {
	t.Helper()

	status, err := b.GetStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	out := map[string]BGPPeer{}

	for _, s := range status.Peers {
		for _, p := range b.peers {
			if p.Address == s.Address {
				out[p.Address] = p
			}
		}
	}

	return out
}

func TestAPeerWhosePasswordBecomesUnavailableKeepsItsSession(t *testing.T) {
	b := New(netip.MustParseAddr("10.0.0.1"), netip.Addr{}, zap.NewNop())
	b.SetListenPort(-1)

	settings := BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}
	peer := BGPPeer{ID: 1, Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: "pw"}

	if err := b.Start(t.Context(), settings, []BGPPeer{peer}, true); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = b.Stop() })

	locked := peer
	locked.Password, locked.PasswordUnavailable = "", true

	if err := b.Reconfigure(t.Context(), settings, []BGPPeer{locked}); err != nil {
		t.Fatal(err)
	}

	if got, ok := addresses(t, b)[peer.Address]; !ok || got.Password != "pw" || got.PasswordUnavailable {
		t.Fatalf("after the node locked, the peer is %+v, %v; want it kept with its password", got, ok)
	}

	restart := settings
	restart.LocalAS = 65010

	if err := b.Reconfigure(t.Context(), restart, []BGPPeer{locked}); err != nil {
		t.Fatal(err)
	}

	if got, ok := addresses(t, b)[peer.Address]; !ok || got.Password != "pw" {
		t.Fatalf("after a restart while locked, the peer is %+v, %v; want it kept with its password", got, ok)
	}
}

func TestAPeerWhosePasswordIsUnavailableIsAddedOnceItIs(t *testing.T) {
	b := New(netip.MustParseAddr("10.0.0.1"), netip.Addr{}, zap.NewNop())
	b.SetListenPort(-1)

	settings := BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}
	locked := BGPPeer{ID: 1, Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, PasswordUnavailable: true}
	open := BGPPeer{ID: 2, Address: "192.0.2.2", RemoteAS: 65002, HoldTime: 90}

	if err := b.Start(t.Context(), settings, []BGPPeer{locked, open}, true); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = b.Stop() })

	if got := addresses(t, b); len(got) != 1 || got[open.Address].ID != open.ID {
		t.Fatalf("peers while locked = %+v, want only the peer without a password", got)
	}

	unlocked := locked
	unlocked.Password, unlocked.PasswordUnavailable = "pw", false

	if err := b.Reconfigure(t.Context(), settings, []BGPPeer{unlocked, open}); err != nil {
		t.Fatal(err)
	}

	if got := addresses(t, b); len(got) != 2 || got[locked.Address].Password != "pw" {
		t.Fatalf("peers after unlocking = %+v, want both with the password", got)
	}
}
