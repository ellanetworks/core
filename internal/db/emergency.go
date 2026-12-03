// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"fmt"

	"github.com/ellanetworks/core/internal/models"
)

func (db *Database) EmergencyConfig(ctx context.Context) (models.EmergencyConfig, bool, error) {
	if !db.EmergencySupported() {
		return models.EmergencyConfig{}, false, nil
	}

	dataNetworks, err := db.ListAllDataNetworks(ctx)
	if err != nil {
		return models.EmergencyConfig{}, false, err
	}

	for _, dn := range dataNetworks {
		if !dn.EmergencyEnabled() {
			continue
		}

		pairs, err := db.ListSliceDataNetworks(ctx)
		if err != nil {
			return models.EmergencyConfig{}, false, err
		}

		for _, p := range pairs {
			if p.DataNetworkID != dn.ID {
				continue
			}

			slice, err := db.GetNetworkSliceByID(ctx, p.SliceID)
			if err != nil {
				return models.EmergencyConfig{}, false, fmt.Errorf("slice of emergency data network %s: %w", dn.Name, err)
			}

			snssai := models.Snssai{Sst: slice.Sst}
			if slice.Sd != nil {
				snssai.Sd = *slice.Sd
			}

			return models.EmergencyConfig{DataNetwork: dn.Name, Snssai: snssai, SIMRequired: dn.Emergency == EmergencySIMRequired}, true, nil
		}

		return models.EmergencyConfig{}, false, nil
	}

	return models.EmergencyConfig{}, false, nil
}

func (db *Database) EmergencyIsolation(ctx context.Context) ([]string, string, bool, error) {
	if !db.EmergencySupported() {
		return nil, "", false, nil
	}

	dataNetworks, err := db.ListAllDataNetworks(ctx)
	if err != nil {
		return nil, "", false, err
	}

	for _, dn := range dataNetworks {
		if !dn.EmergencyEnabled() {
			continue
		}

		pcscf, err := db.ListPCSCFAddresses(ctx)
		if err != nil {
			return nil, "", false, err
		}

		return pcscf, dn.DNS, true, nil
	}

	return nil, "", false, nil
}
