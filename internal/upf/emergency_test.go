// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/ellanetworks/core/internal/models"
)

type emergencyStore struct {
	fakeStore
}

func (*emergencyStore) EmergencyIsolation(context.Context) ([]string, string, bool, error) {
	return []string{"10.0.0.10"}, "10.0.0.53", true, nil
}

func TestReconcile_EmergencySessionsReachOnlyThePCSCFAndDNS(t *testing.T) {
	updater := &fakeUpdater{}
	r := newReconciler(updater, &emergencyStore{}, advertisedN3Addresses{v4: netip.MustParseAddr("10.0.0.5")})

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	want := []models.FilterRule{
		{RemotePrefix: "10.0.0.10/32", Action: models.Allow},
		{RemotePrefix: "10.0.0.53/32", Action: models.Allow},
		{Action: models.Deny},
	}

	got := 0

	for _, c := range updater.filterCalls {
		if c.policyID != models.EmergencyPolicyID {
			continue
		}

		got++

		if !slices.Equal(c.rules, want) {
			t.Errorf("%s filters %+v, want %+v", c.direction, c.rules, want)
		}
	}

	if got != 2 {
		t.Fatalf("emergency filter calls = %d, want uplink and downlink", got)
	}
}

type crowdedEmergencyStore struct {
	fakeStore
}

func (*crowdedEmergencyStore) EmergencyIsolation(context.Context) ([]string, string, bool, error) {
	peers := []string{"10.0.0.10", "10.0.0.10"}
	for i := 1; i <= 20; i++ {
		peers = append(peers, netip.AddrFrom4([4]byte{10, 0, 1, byte(i)}).String())
	}

	return peers, "10.0.0.53", true, nil
}

func TestReconcile_EmergencyFilterFitsTheDatapath(t *testing.T) {
	updater := &fakeUpdater{}
	r := newReconciler(updater, &crowdedEmergencyStore{}, advertisedN3Addresses{v4: netip.MustParseAddr("10.0.0.5")})

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	for _, c := range updater.filterCalls {
		if c.policyID != models.EmergencyPolicyID {
			continue
		}

		if len(c.rules) != maxEmergencyPeers+1 || c.rules[len(c.rules)-1].Action != models.Deny {
			t.Fatalf("%s filters: %d rules ending with %+v, want %d allowed peers then deny", c.direction, len(c.rules), c.rules[len(c.rules)-1], maxEmergencyPeers)
		}

		if c.rules[0].RemotePrefix != "10.0.0.10/32" || c.rules[1].RemotePrefix == "10.0.0.10/32" {
			t.Fatalf("%s filters %+v, want duplicates removed", c.direction, c.rules[:2])
		}
	}
}
