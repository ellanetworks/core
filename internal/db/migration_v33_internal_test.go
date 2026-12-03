// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"errors"
	"testing"
)

func TestMigrationV33ReservesARPOneAndAddsEmergency(t *testing.T) {
	database := newDatabaseAtVersion(t, emergencySchema-1)
	ctx := t.Context()

	if err := database.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	policy, err := database.GetPolicy(ctx, InitialPolicyName)
	if err != nil {
		t.Fatalf("GetPolicy: %v", err)
	}

	policy.Arp = EmergencyARP
	if err := database.UpdatePolicy(ctx, policy); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}

	if err := database.CreateDataNetwork(ctx, &DataNetwork{Name: "sos", IPv4Pool: "10.45.0.0/24", DNS: "8.8.8.8", MTU: 1400, Emergency: EmergencySIMRequired}); !errors.Is(err, ErrMigrationPending) {
		t.Fatalf("CreateDataNetwork(emergency) before the migration = %v, want ErrMigrationPending", err)
	}

	if err := database.CreateDataNetwork(ctx, &DataNetwork{Name: "sos", IPv4Pool: "10.45.0.0/24", DNS: "8.8.8.8", MTU: 1400}); err != nil {
		t.Fatalf("CreateDataNetwork before the migration: %v", err)
	}

	if dn, err := database.GetDataNetwork(ctx, "sos"); err != nil || dn.Emergency != EmergencyOff {
		t.Fatalf("GetDataNetwork before the migration = %+v, %v, want emergency off", dn, err)
	}

	if _, err := opMigrateShared.Invoke(ctx, database, &migrateSharedPayload{TargetVersion: emergencySchema}); err != nil {
		t.Fatalf("migrate to %d: %v", emergencySchema, err)
	}

	if policy, err := database.GetPolicy(ctx, InitialPolicyName); err != nil || policy.Arp != LowestPolicyARP {
		t.Fatalf("policy after the migration = %+v, %v, want ARP %d", policy, err, LowestPolicyARP)
	}

	dn, err := database.GetDataNetwork(ctx, "sos")
	if err != nil {
		t.Fatalf("GetDataNetwork: %v", err)
	}

	dn.Emergency = EmergencyAnyPhone
	if err := database.UpdateDataNetwork(ctx, dn); err != nil {
		t.Fatalf("UpdateDataNetwork(emergency): %v", err)
	}

	if dn, err := database.GetDataNetwork(ctx, "sos"); err != nil || dn.Emergency != EmergencyAnyPhone {
		t.Fatalf("GetDataNetwork = %+v, %v, want any_phone", dn, err)
	}

	err = database.CreateDataNetwork(ctx, &DataNetwork{Name: "sos2", IPv4Pool: "10.46.0.0/24", DNS: "8.8.8.8", MTU: 1400, Emergency: EmergencySIMRequired})
	if !errors.Is(err, ErrEmergencyDataNetworkExists) {
		t.Fatalf("second emergency data network = %v, want ErrEmergencyDataNetworkExists", err)
	}
}
