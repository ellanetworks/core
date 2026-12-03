// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/ellanetworks/core/internal/models"
)

const emergencyLookupTimeout = 2 * time.Second

type emergencyIsolationStore interface {
	EmergencyIsolation(ctx context.Context) (pcscf []string, dns string, ok bool, err error)
}

func (r *SettingsReconciler) emergencyFilters(ctx context.Context, desired map[string]filterSnapshot) error {
	store, ok := r.store.(emergencyIsolationStore)
	if !ok {
		return nil
	}

	pcscf, dns, ok, err := store.EmergencyIsolation(ctx)
	if err != nil || !ok {
		return err
	}

	peers := resolveEmergencyPeers(ctx, append(pcscf, dns))

	desired[models.EmergencyPolicyID] = filterSnapshot{
		uplink:   isolationRules(peers),
		downlink: isolationRules(peers),
	}

	return nil
}

func isolationRules(peers []netip.Prefix) []models.FilterRule {
	rules := make([]models.FilterRule, 0, len(peers)+1)

	for _, p := range peers {
		rules = append(rules, models.FilterRule{RemotePrefix: p.String(), Action: models.Allow})
	}

	return append(rules, models.FilterRule{Action: models.Deny})
}

func resolveEmergencyPeers(ctx context.Context, entries []string) []netip.Prefix {
	ctx, cancel := context.WithTimeout(ctx, emergencyLookupTimeout)
	defer cancel()

	var out []netip.Prefix

	for _, e := range entries {
		if e == "" {
			continue
		}

		if a, err := netip.ParseAddr(e); err == nil {
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}

		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", e)
		if err != nil {
			continue
		}

		for _, a := range addrs {
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
		}
	}

	return out
}
